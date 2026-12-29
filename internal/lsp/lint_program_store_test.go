package lsp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/shim/project"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/linter/sysmem"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

type lintProgramStoreFixture struct {
	server     *Server
	store      *lintProgramStore
	configPath string
	sourcePath string
	sourceURI  lsproto.DocumentUri
	watchCalls int
}

func TestDelayedProgramFinalizerPreservesNewSelection(t *testing.T) {
	fixture := newLintProgramStoreFixture(t, "export const value = 1;")
	key := lintProgramKey("/project/tsconfig.json")
	old, current := &lintProgramState{}, &lintProgramState{}
	fixture.store.programs[key] = current
	fixture.store.documentPrograms[fixture.sourceURI] = key
	request := &lintProgramRequest{store: fixture.store, storeGeneration: fixture.store.generation, uri: fixture.sourceURI, usedKey: key, usedState: old}
	request.finalize()
	if fixture.store.programs[key] != current || fixture.store.documentPrograms[fixture.sourceURI] != key || fixture.watchCalls != 0 {
		t.Fatal("old finalizer changed the replacement generation or its watcher coverage")
	}
}

func TestClosedFirstBorrowFinalizerDoesNotInvalidateOrWatch(t *testing.T) {
	fixture := newLintProgramStoreFixture(t, "export const value = 1;\n")
	// Start the first request for sourceURI while documentPrograms[sourceURI] is empty,
	// borrow the Program, record an uncovered discoveryFS probe, then close before finalize().
	request := fixture.store.request(
		context.Background(),
		fixture.sourceURI,
		lspConfigTarget(fixture.sourcePath, fixture.server.cwd, fixture.server.fs),
	)
	meta, _, err := request.loadMetadata(fixture.configPath)
	if err != nil {
		t.Fatalf("loadMetadata failed: %v", err)
	}
	if _, source, err := request.load(meta); err != nil || source == nil {
		t.Fatalf("initial load failed: %v", err)
	}
	// Record a missing-config probe on discoveryFS so finalize() would register a watcher
	// and invalidate the store if updateOwner did not check document openness.
	uncoveredProbe := tspath.ResolvePath(fixture.server.cwd, "uncovered-tsconfig.json")
	request.discoveryFS.FileExists(tspath.RootedFilePathFromAbsolute(uncoveredProbe))

	watchCallsBefore := fixture.watchCalls
	generationBefore := fixture.store.generation
	delete(fixture.server.documents, fixture.sourceURI)
	fixture.store.DidClose(fixture.sourceURI)

	request.finalize()

	if fixture.store.generation != generationBefore {
		t.Fatalf("closed first-borrow finalizer invalidated store: gen %d -> %d", generationBefore, fixture.store.generation)
	}
	if fixture.watchCalls != watchCallsBefore {
		t.Fatalf("closed first-borrow finalizer registered watchers: %d -> %d", watchCallsBefore, fixture.watchCalls)
	}
	if _, owned := fixture.store.documentPrograms[fixture.sourceURI]; owned {
		t.Fatal("closed first-borrow finalizer claimed document ownership")
	}
	if len(fixture.store.programs) != 0 {
		t.Fatalf("closed first-borrow finalizer retained %d program(s)", len(fixture.store.programs))
	}
}

func TestStaleGenerationFinalizerDoesNotClaimOwner(t *testing.T) {
	fixture := newLintProgramStoreFixture(t, "export const value = 1;\n")
	fixture.load(t)
	ownerKey := fixture.store.documentPrograms[fixture.sourceURI]
	if ownerKey == "" {
		t.Fatal("expected initial Program owner")
	}
	// Start r1 observing previousOwner == ownerKey, then invalidate the store and
	// re-establish ownerKey with a replacement request.
	r1 := fixture.store.request(
		context.Background(),
		fixture.sourceURI,
		lspConfigTarget(fixture.sourcePath, fixture.server.cwd, fixture.server.fs),
	)
	r1.prepareOverlay()
	r1.discoveryFS.FileExists(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(fixture.server.cwd, "stale-probe.json")))

	fixture.store.Invalidate()
	replacement := fixture.load(t)
	if fixture.store.documentPrograms[fixture.sourceURI] != ownerKey {
		t.Fatal("replacement request did not re-establish ownerKey")
	}
	watchCallsBefore := fixture.watchCalls

	// Without the storeGeneration guard, r1 would see documentPrograms[uri] == previousOwner,
	// delete the replacement owner, and register watchers for its stale discoveryFS probe.
	r1.finalize()

	if fixture.watchCalls != watchCallsBefore {
		t.Fatalf("stale-generation finalizer registered watchers: %d -> %d", watchCallsBefore, fixture.watchCalls)
	}
	if fixture.store.documentPrograms[fixture.sourceURI] != ownerKey {
		t.Fatal("stale-generation finalizer deleted replacement document ownership")
	}
	if state := fixture.store.programs[ownerKey]; state == nil || state.program != replacement {
		t.Fatal("stale-generation finalizer pruned replacement Program")
	}
}

func TestLintProgramStoreFinalizesOwnerTransitions(t *testing.T) {
	fixture := newLintProgramStoreFixture(t, "export const value = 1;")
	fixture.load(t)
	previous := fixture.store.documentPrograms[fixture.sourceURI]
	if previous == "" {
		t.Fatal("initial document has no resident Program owner")
	}
	configPath := tspath.NormalizePath(filepath.Join(fixture.server.cwd, "other.json"))
	if err := os.WriteFile(configPath, []byte(`{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	load, _, finalize := fixture.request(fixture.sourceURI)
	if _, source, err := load(configPath); err != nil || source == nil {
		t.Fatalf("select replacement Program: %v", err)
	}
	finalize()
	replacement := lintProgramLexicalPathID(configPath, fixture.server.fs)
	if fixture.store.documentPrograms[fixture.sourceURI] != replacement || fixture.store.programs[previous] != nil {
		t.Fatal("replacement request did not transfer Program ownership")
	}
	// A request that falls back to source-only has no used key.
	_, _, finalize = fixture.request(fixture.sourceURI)
	finalize()
	if fixture.store.documentPrograms[fixture.sourceURI] != "" || fixture.store.programs[replacement] != nil {
		t.Fatal("source-only request retained its previous Program owner")
	}
}

func newLintProgramStoreFixture(t *testing.T, source string) *lintProgramStoreFixture {
	t.Helper()

	root := t.TempDir()
	sourcePath := filepath.Join(root, "src", "index.ts")
	if err := os.MkdirAll(filepath.Dir(sourcePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sourcePath, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "tsconfig.json")
	if err := os.WriteFile(
		configPath,
		[]byte(`{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	server := newTestServer()
	server.cwd = root
	server.fs = bundled.WrapFS(osvfs.FS())
	server.defaultLibraryPath = bundled.LibPath().AsString()
	server.initializeParams = &lsproto.InitializeParams{}
	sourceURI := documentURIFromPath(sourcePath)
	server.documents[sourceURI] = source

	fixture := &lintProgramStoreFixture{
		server:     server,
		configPath: configPath,
		sourcePath: tspath.NormalizePath(sourcePath),
		sourceURI:  sourceURI,
	}
	fixture.store = newLintProgramStore(server)
	fixture.store.coverage.watchFiles = func(
		context.Context,
		project.WatcherID,
		[]*lsproto.FileSystemWatcher,
	) error {
		fixture.watchCalls++
		return nil
	}
	return fixture
}

func (f *lintProgramStoreFixture) request(
	uri lsproto.DocumentUri,
) (func(string) (*compiler.Program, *ast.SourceFile, error), lintProjectMetadataLoader, func()) {
	loader, metadata, finalize := f.store.Request(
		context.Background(),
		uri,
		lspConfigTarget(uriToPath(uri), f.server.cwd, f.server.fs),
	)
	return func(path string) (*compiler.Program, *ast.SourceFile, error) {
		selected, _, err := metadata(path)
		if err != nil {
			return nil, nil, err
		}
		return loader(selected)
	}, metadata, finalize
}

func (f *lintProgramStoreFixture) load(t *testing.T) *compiler.Program {
	t.Helper()
	loader, _, finalize := f.request(f.sourceURI)
	program, _, err := loader(f.configPath)
	if err != nil {
		t.Fatalf("load lint Program: %v", err)
	}
	finalize()
	return program
}

func TestLintProgramStoreReusesAndUpdatesSource(t *testing.T) {
	const initial = "export const value = 1;\n"
	fixture := newLintProgramStoreFixture(t, initial)

	first := fixture.load(t)
	second := fixture.load(t)
	if second != first {
		t.Fatal("unchanged document rebuilt its standalone Program")
	}
	if fixture.watchCalls == 0 {
		t.Fatal("initial Program did not register dependency coverage")
	}
	for _, state := range fixture.store.programs {
		state.sources.CanonicalSourceFile(fixture.sourcePath)
	}

	const changed = "export const value = 2;\n"
	fixture.server.documents[fixture.sourceURI] = changed
	fixture.store.DidChange(fixture.sourceURI, changed)
	updated := fixture.load(t)
	if updated == first {
		t.Fatal("changed document did not advance the Program")
	}
	if updated.Host() != first.Host() {
		t.Fatal("source-only update replaced the stable compiler host")
	}
	sourceFile := updated.GetSourceFile(tspath.RootedFilePathFromAbsolute(fixture.sourcePath))
	if sourceFile == nil {
		t.Fatal("updated Program does not contain the lint target")
	}
	if sourceFile.Text() != changed {
		t.Fatalf("updated source text = %q, want %q", sourceFile.Text(), changed)
	}
	for _, state := range fixture.store.programs {
		if state.sources.CanonicalSourceFile(fixture.sourcePath) != sourceFile {
			t.Fatal("canonical source lookup retained an old source generation")
		}
	}
}

func TestLintProgramStorePreservesBorrowedDocumentSnapshot(t *testing.T) {
	fixture := newLintProgramStoreFixture(t, "export const first = 1;\n")
	otherPath := tspath.NormalizePath(filepath.Join(filepath.Dir(fixture.sourcePath), "other.ts"))
	otherURI := documentURIFromPath(otherPath)
	const initial = "export const value: string = 'first';\n"
	if err := os.WriteFile(otherPath, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}
	fixture.server.documents[otherURI] = initial
	first := fixture.load(t)
	key := lintProgramLexicalPathID(fixture.configPath, fixture.server.fs)
	oldState := fixture.store.programs[key]
	loadFirst, _, finalizeFirst := fixture.request(fixture.sourceURI)
	borrowed, _, err := loadFirst(fixture.configPath)
	if err != nil || borrowed != first || oldState.borrowers != 1 {
		t.Fatalf("could not borrow resident Program: %v", err)
	}
	oldTracker := oldState.tracker.FS
	oldView := oldState.tracker.Inner
	loadUnchanged, _, finalizeUnchanged := fixture.request(otherURI)
	unchanged, _, err := loadUnchanged(fixture.configPath)
	if err != nil || unchanged != first || oldState.borrowers != 2 {
		t.Fatalf("unchanged document did not share the borrowed Program: %v", err)
	}
	finalizeUnchanged()
	if oldState.tracker.FS != oldTracker || oldState.tracker.Inner != oldView || oldState.borrowers != 1 {
		t.Fatal("unchanged document load or finalization replaced the borrowed filesystem view")
	}

	const changed = "export const value: number = 42;\n"
	fixture.server.documents[otherURI] = changed
	fixture.store.DidChange(otherURI, changed)
	loadOther, _, finalizeOther := fixture.request(otherURI)
	current, _, err := loadOther(fixture.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if current == first || current.Host() == first.Host() {
		t.Fatal("a second document reused a borrowed Program or compiler host")
	}
	if oldState.tracker.FS != oldTracker {
		t.Fatal("a second document replaced the borrowed filesystem tracker")
	}
	otherFile := tspath.RootedFilePathFromAbsolute(otherPath)
	for _, check := range []struct {
		program *compiler.Program
		text    string
	}{{first, initial}, {current, changed}} {
		text, ok := check.program.Host().FS().ReadFile(otherFile)
		if !ok || text != check.text || check.program.GetSourceFile(otherFile).Text() != check.text {
			t.Fatal("a document observed another generation's source snapshot")
		}
	}
	sourceFile := tspath.RootedFilePathFromAbsolute(fixture.sourcePath)
	if current.GetSourceFile(sourceFile) != first.GetSourceFile(sourceFile) {
		t.Fatal("rebuilding the host discarded safe unchanged-AST sharing")
	}
	finalizeOther()
	finalizeFirst()
	if oldState.borrowers != 0 || fixture.store.programs[key].borrowers != 0 || fixture.store.programs[key].program != current {
		t.Fatal("a delayed finalizer retained a borrow or replaced the new Program")
	}
	loadAgain, _, finalizeAgain := fixture.request(otherURI)
	again, _, err := loadAgain(fixture.configPath)
	if err != nil || again != current {
		t.Fatalf("an unborrowed Program did not resume warm reuse: %v", err)
	}
	loadFirst, _, finalizeFirst = fixture.request(fixture.sourceURI)
	if borrowed, _, err := loadFirst(fixture.configPath); err != nil || borrowed != current {
		t.Fatalf("first document did not share the new Program: %v", err)
	}
	finalizeAgain()
	state := fixture.store.programs[key]
	if state == nil || state.program != current {
		t.Fatal("the remaining borrower lost its Program before close")
	}
	tracker := state.tracker.FS
	delete(fixture.server.documents, fixture.sourceURI)
	fixture.store.DidClose(fixture.sourceURI)
	finalizeFirst()
	if state.tracker.FS == tracker || state.borrowers != 0 || fixture.store.programs[key] != state || fixture.store.documentPrograms[otherURI] != key {
		t.Fatal("closing the last borrower did not cover the remaining document's Program")
	}
}

func TestLintProgramStorePruneRetainsPendingOwner(t *testing.T) {
	const sourceText = "export const value = 1;\n"
	fixture := newLintProgramStoreFixture(t, sourceText)
	otherPath := tspath.NormalizePath(filepath.Join(fixture.server.cwd, "other.ts"))
	otherConfig := tspath.NormalizePath(filepath.Join(fixture.server.cwd, "other.json"))
	if err := os.WriteFile(otherPath, []byte(sourceText), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherConfig, []byte(`{"compilerOptions":{"noLib":true},"files":["other.ts"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	otherURI := documentURIFromPath(otherPath)
	fixture.server.documents[otherURI] = sourceText
	loadFirst, _, finalizeFirst := fixture.request(fixture.sourceURI)
	if _, source, err := loadFirst(fixture.configPath); err != nil || source == nil {
		t.Fatalf("load first Program: %v", err)
	}
	loadOther, _, finalizeOther := fixture.request(otherURI)
	other, source, err := loadOther(otherConfig)
	if err != nil || source == nil {
		t.Fatalf("load other Program: %v", err)
	}
	key := lintProgramLexicalPathID(otherConfig, fixture.server.fs)
	state := fixture.store.programs[key]
	finalizeFirst()
	if state == nil || state.program != other || fixture.store.programs[key] != state || state.borrowers != 1 {
		t.Fatal("first finalizer pruned a Program with a pending borrower")
	}
	finalizeOther()
	if fixture.store.documentPrograms[otherURI] != key || state.borrowers != 0 {
		t.Fatal("pending borrower did not finalize its Program owner")
	}
	loadOther, _, finalizeOther = fixture.request(otherURI)
	if borrowed, _, err := loadOther(otherConfig); err != nil || borrowed != other {
		t.Fatalf("borrow resident Program before close: %v", err)
	}
	delete(fixture.server.documents, otherURI)
	fixture.store.DidClose(otherURI)
	if fixture.store.programs[key] != state || state.borrowers != 1 {
		t.Fatal("closing the document dropped its active borrow")
	}
	finalizeOther()
	if fixture.store.programs[key] != nil || state.borrowers != 0 {
		t.Fatal("stale finalizer retained a Program after the last borrower and owner left")
	}
}

func TestLintProgramStoreVirtualDependencyDirectoryAliasChangesTypes(t *testing.T) {
	for _, service := range []bool{false, true} {
		for _, editConsumerFirst := range []bool{false, true} {
			t.Run("service="+strconv.FormatBool(service)+"/updated="+strconv.FormatBool(editConsumerFirst), func(t *testing.T) {
				const consumer = "import { value } from './generated/dependency';\nexport const result: string = value;\n"
				fixture := newLintProgramStoreFixture(t, consumer)
				if err := os.WriteFile(fixture.configPath, []byte(`{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler"},"files":["src/index.ts"]}`), 0o644); err != nil {
					t.Fatal(err)
				}
				alias := tspath.NormalizePath(filepath.Join(filepath.Dir(fixture.configPath), "alias"))
				if err := os.Symlink(filepath.Dir(fixture.sourcePath), alias); err != nil {
					t.Skipf("directory symlink unavailable: %v", err)
				}
				virtualPath := tspath.ResolvePath(alias, "generated/dependency.ts")
				virtualURI := documentURIFromPath(virtualPath)
				const original = "export const value = 'initial';\n"
				fixture.server.documents[virtualURI] = original
				fixture.store.DidOpen(virtualURI, original, false)
				load := func() *compiler.Program {
					t.Helper()
					if !service {
						return fixture.load(t)
					}
					request := fixture.store.request(context.Background(), fixture.sourceURI,
						lspConfigTarget(fixture.sourcePath, fixture.server.cwd, fixture.server.fs))
					defer request.finalize()
					selected, err := selectLintProgramRequestForTest(request, fixture.server.cwd)
					if err != nil {
						t.Fatal(err)
					}
					return selected.program
				}
				first := load()
				if editConsumerFirst {
					text := consumer + "// consumer edit\n"
					fixture.server.documents[fixture.sourceURI] = text
					fixture.store.DidChange(fixture.sourceURI, text)
					first = load()
				}
				if len(fixture.store.programs) != 1 {
					t.Fatal("consumer Program was not resident")
				}
				for _, state := range fixture.store.programs {
					if _, selected := state.selectedSourceIdentities[lintProgramLexicalPathID(virtualPath, fixture.server.fs)]; selected {
						t.Fatal("virtual dependency was selected as a lint root")
					}
				}
				rootedSource := tspath.RootedFilePathFromAbsolute(fixture.sourcePath)
				if diagnostics := first.GetSemanticDiagnostics(context.Background(), first.GetSourceFile(rootedSource)); len(diagnostics) != 0 {
					t.Fatalf("initial consumer diagnostics = %v", diagnostics)
				}
				const changed = "export const value = 123;\n"
				fixture.server.documents[virtualURI] = changed
				fixture.store.DidChange(virtualURI, changed)
				updated := load()
				foundMismatch := false
				for _, diagnostic := range updated.GetSemanticDiagnostics(context.Background(), updated.GetSourceFile(rootedSource)) {
					foundMismatch = foundMismatch || diagnostic.Code() == 2322
				}
				if !foundMismatch {
					t.Fatalf("consumer retained stale dependency types after alias edit (same Program=%t)", updated == first)
				}
				fixture.server.documents[virtualURI] = original
				fixture.store.DidChange(virtualURI, original)
				restored := load()
				if diagnostics := restored.GetSemanticDiagnostics(context.Background(), restored.GetSourceFile(rootedSource)); len(diagnostics) != 0 {
					t.Fatalf("consumer retained diagnostics after restoring dependency: %v", diagnostics)
				}
				delete(fixture.server.documents, virtualURI)
				fixture.store.DidClose(virtualURI)
				closed := load()
				foundMissing := false
				for _, diagnostic := range closed.GetSemanticDiagnostics(context.Background(), closed.GetSourceFile(rootedSource)) {
					foundMissing = foundMissing || diagnostic.Code() == 2307
				}
				if !foundMissing {
					t.Fatal("consumer retained a virtual dependency after its editor buffer closed")
				}
			})
		}
	}
}

func TestLintProgramStoreVirtualTargetDirectoryAliasReusesHost(t *testing.T) {
	const original = "export const value = 1;\n"
	fixture := newLintProgramStoreFixture(t, original)
	alias := tspath.ResolvePath(fixture.server.cwd, "alias")
	if err := os.Symlink(filepath.Dir(fixture.sourcePath), alias); err != nil {
		t.Skipf("directory symlink unavailable: %v", err)
	}
	if err := os.Remove(fixture.sourcePath); err != nil {
		t.Fatal(err)
	}
	delete(fixture.server.documents, fixture.sourceURI)
	fixture.sourceURI = documentURIFromPath(tspath.ResolvePath(alias, "index.ts"))
	fixture.server.documents[fixture.sourceURI] = original
	fixture.store.DidOpen(fixture.sourceURI, original, false)
	first := fixture.load(t)
	if len(fixture.store.programs) != 1 {
		t.Fatal("virtual target Program was not resident")
	}
	const changed = "export const value = 2;\n"
	fixture.server.documents[fixture.sourceURI] = changed
	fixture.store.DidChange(fixture.sourceURI, changed)
	updated := fixture.load(t)
	if updated == first || updated.Host() != first.Host() {
		t.Fatal("virtual target edit did not update through the resident compiler host")
	}
	sourceFile := updated.GetSourceFile(tspath.RootedFilePathFromAbsolute(fixture.sourcePath))
	if sourceFile == nil || sourceFile.Text() != changed {
		t.Fatalf("virtual target source did not update: %v", sourceFile)
	}
}

func selectLintProgramRequestForTest(request *lintProgramRequest, rootDirectory string) (selectedLintProject, error) {
	request.prepareOverlay()
	selected, _, err := selectConfiguredLintProject(nil, rootDirectory, request.target, request.discoveryFS, lintProjectLoaders{
		program: request.load, metadata: request.loadMetadata,
	})
	return selected, err
}

func TestLintProgramStoreSharesEditorProgramAcrossSelectionModes(t *testing.T) {
	const original = "export const value = 1;\n"
	fixture := newLintProgramStoreFixture(t, original)
	loadService := func() *compiler.Program {
		t.Helper()
		request := fixture.store.request(context.Background(), fixture.sourceURI,
			lspConfigTarget(fixture.sourcePath, fixture.server.cwd, fixture.server.fs))
		selected, err := selectLintProgramRequestForTest(request, fixture.server.cwd)
		if err != nil {
			t.Fatal(err)
		}
		request.finalize()
		return selected.program
	}
	first := loadService()
	if second := loadService(); second != first {
		t.Fatal("unchanged service request rebuilt its configured Program")
	}
	explicit := fixture.load(t)
	if explicit != first {
		t.Fatal("explicit selection rebuilt the same editor Program")
	}
	if afterExplicit := loadService(); afterExplicit != first {
		t.Fatal("discovered selection rebuilt the same editor Program")
	}
	const changed = "export const value = 2;\n"
	fixture.server.documents[fixture.sourceURI] = changed
	fixture.store.DidChange(fixture.sourceURI, changed)
	updated := loadService()
	rootedSource := tspath.RootedFilePathFromAbsolute(fixture.sourcePath)
	if updated == first || updated.GetSourceFile(rootedSource).Text() != changed {
		t.Fatal("service cache did not advance to the editor generation")
	}
	if first.GetSourceFile(rootedSource).Text() != original {
		t.Fatal("updating the service cache mutated a previous Program")
	}
	if !fixture.store.Invalidate() || len(fixture.store.programs) != 0 {
		t.Fatal("invalidation did not discard the selected Program")
	}
}

func TestLintProgramStoreProjectServiceIgnoresPreviouslyLoadedReferences(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	directory := tspath.NormalizePath(archive.Materialize(t, "warm-references"))
	server := newTestServer()
	server.cwd = directory
	server.fs = bundled.WrapFS(osvfs.FS())
	store := newLintProgramStore(server)
	server.lintPrograms = store
	store.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error { return nil }
	load := func(relativePath string) (*compiler.Program, error) {
		fileName := tspath.ResolvePath(directory, relativePath)
		uri := documentURIFromPath(fileName)
		server.documents[uri] = "export const value = 1;\n"
		request := store.request(context.Background(), uri, lspConfigTarget(fileName, directory, server.fs))
		defer request.finalize()
		selected, err := selectLintProgramRequestForTest(request, directory)
		return selected.program, err
	}
	if program, err := load("app/second.ts"); err != nil || program != nil {
		t.Fatalf("cold reference should remain a project gap: program=%v error=%v", program, err)
	}
	explicitTarget := tspath.ResolvePath(directory, "shared/first.ts")
	explicitRequest := store.request(context.Background(), documentURIFromPath(explicitTarget), lspConfigTarget(explicitTarget, directory, server.fs))
	explicitMetadata, err := explicitRequest.metadata(tspath.ResolvePath(directory, "shared/tsconfig.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := explicitRequest.load(explicitMetadata); err != nil {
		t.Fatal(err)
	}
	explicitRequest.finalize()
	if program, err := load("app/second.ts"); err != nil || program != nil {
		t.Fatalf("explicit Program changed the service gap: program=%v error=%v", program, err)
	}
	first, err := load("shared/first.ts")
	if err != nil {
		t.Fatal(err)
	}
	second, err := load("app/second.ts")
	// rslint's direct-root discovery does not emulate TS Server's warm-project
	// exception to disableReferencedProjectLoad.
	if err != nil || second != nil || first == nil {
		t.Fatalf("loaded reference bypassed disabled traversal: program=%v error=%v", second, err)
	}
	fileName := tspath.ResolvePath(directory, "app/second.ts")
	uri := documentURIFromPath(fileName)
	entries := config.RslintConfig{{LanguageOptions: &config.LanguageOptions{
		ParserOptions: &config.ParserOptions{ProjectService: config.BoolPtr(true)},
	}}}
	snapshot := documentLintSnapshotForTest(server, uri, entries, directory, false, nil)
	environment := server.freezeSpeculativeLintEnvironment(uri, snapshot.target)
	const fixedContent = "export const fixed = 3;\n"
	generation, release, err := acquireSpeculativeGeneration(context.Background(), fixedContent, snapshot, environment)
	if release != nil {
		defer release()
	}
	if err != nil {
		t.Fatalf("speculative gap: %v", err)
	}
	if len(generation.Native.Programs) != 1 {
		t.Fatalf("speculative Programs=%d", len(generation.Native.Programs))
	}
	speculative := generation.Native.Programs[0]
	if speculative.Options().ConfigFilePath != "" || !speculative.Options().NoResolve.IsTrue() {
		t.Fatal("speculative generation bypassed disabled reference traversal")
	}
	rootedFile := tspath.RootedFilePathFromAbsolute(fileName)
	if speculative.GetSourceFile(fileName).Text() != fixedContent || speculative.GetSourceFile(fileName) == first.GetSourceFile(rootedFile) {
		t.Fatal("speculative generation reused resident text")
	}
	if first.GetSourceFile(rootedFile).Text() != server.documents[uri] {
		t.Fatal("speculative generation changed resident source text")
	}
}

func TestLintProgramStoreProjectServiceReselectsAfterConfigChanges(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	directory := tspath.NormalizePath(archive.Materialize(t, "ancestor"))
	fileName := tspath.ResolvePath(directory, "pkg/target.ts")
	uri := documentURIFromPath(fileName)
	server := newTestServer()
	server.cwd = directory
	server.fs = bundled.WrapFS(osvfs.FS())
	server.documents[uri], _ = server.fs.ReadFile(tspath.RootedFilePathFromAbsolute(fileName))
	store := newLintProgramStore(server)
	store.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error { return nil }
	load := func(rootDir string) (selectedLintProject, error) {
		request := store.request(context.Background(), uri, lspConfigTarget(fileName, directory, server.fs))
		defer request.finalize()
		return selectLintProgramRequestForTest(request, rootDir)
	}
	first, err := load(directory)
	if err != nil || first.configPath != tspath.ResolvePath(directory, "tsconfig.json") {
		t.Fatalf("initial selection=%s error=%v", first.configPath, err)
	}
	if selected, err := load(tspath.ResolvePath(directory, "pkg")); err != nil || selected.program != nil {
		t.Fatalf("root boundary should leave a project gap: config=%s error=%v", selected.configPath, err)
	}
	nearestConfig := tspath.ResolvePath(directory, "pkg/tsconfig.json")
	configURI := documentURIFromPath(nearestConfig)
	const nearestContent = `{"compilerOptions":{"noLib":true,"strict":true},"files":["target.ts"]}`
	server.documents[configURI] = nearestContent
	store.DidOpen(configURI, nearestContent, true)
	nearest, err := load(directory)
	if err != nil || nearest.configPath != nearestConfig || !nearest.program.Options().Strict.IsTrue() {
		t.Fatalf("unsaved nearest config selection=%s error=%v", nearest.configPath, err)
	}
	delete(server.documents, configURI)
	store.DidClose(configURI)
	restored, err := load(directory)
	if err != nil || restored.configPath != first.configPath {
		t.Fatalf("closed config selection=%s error=%v", restored.configPath, err)
	}
	const parentContent = `{"compilerOptions":{"noLib":true,"strict":true},"files":["pkg/target.ts"]}`
	if err := os.WriteFile(first.configPath, []byte(parentContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if !store.DidChangeWatchedFiles([]*lsproto.FileEvent{{Uri: documentURIFromPath(first.configPath), Type: lsproto.FileChangeTypeChanged}}) {
		t.Fatal("watched config change retained service state")
	}
	updated, err := load(directory)
	if err != nil || updated.program == restored.program || !updated.program.Options().Strict.IsTrue() {
		t.Fatalf("watched config did not update compiler options: %v", err)
	}
}

func TestLintProgramStoreProjectServiceFinalizesSelectedProject(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	directory := tspath.NormalizePath(archive.Materialize(t, "fallback-finalizer"))
	fileName := tspath.ResolvePath(directory, "target.ts")
	uri := documentURIFromPath(fileName)
	server := newTestServer()
	server.cwd = directory
	server.fs = bundled.WrapFS(osvfs.FS())
	store := newLintProgramStore(server)
	store.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error { return nil }
	request := store.request(context.Background(), uri, lspConfigTarget(fileName, directory, server.fs))
	selected, err := selectLintProgramRequestForTest(request, directory)
	if err != nil {
		t.Fatal(err)
	}
	selectedKey := request.key(tspath.ResolvePath(directory, "tsconfig.json"))
	laterKey := request.key(tspath.ResolvePath(directory, "jsconfig.json"))
	if selected.configPath != tspath.ResolvePath(directory, "tsconfig.json") || store.programs[selectedKey] == nil || store.programs[laterKey] != nil {
		t.Fatalf("built a Program beyond the metadata-selected project: selected=%s Programs=%v", selected.configPath, store.programs)
	}
	// Emulate a checker's lazy dependency read outside the existing coverage.
	selected.program.Host().FS().FileExists(tspath.RootedFilePathFromAbsolute(filepath.Join(t.TempDir(), "lazy.d.ts")))
	request.finalize()
	if store.programs[selectedKey] != nil {
		t.Fatal("selected fallback retained lazy reads predating watcher coverage")
	}
	if store.programs[laterKey] != nil {
		t.Fatal("finalization created an unrelated project")
	}
}

func TestLintProgramStoreProjectServiceUpdatesReferencedSources(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	directory := tspath.NormalizePath(archive.Materialize(t, "reference-sources"))
	fileName := tspath.ResolvePath(directory, "app/src/main.ts")
	referencePath := tspath.ResolvePath(directory, "lib/src/value.ts")
	uri := documentURIFromPath(fileName)
	referenceURI := documentURIFromPath(referencePath)
	server := newTestServer()
	server.cwd = directory
	server.fs = bundled.WrapFS(osvfs.FS())
	const original = "export const value = 42;\n"
	server.documents[referenceURI] = original
	store := newLintProgramStore(server)
	store.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error { return nil }
	load := func() *compiler.Program {
		request := store.request(context.Background(), uri, lspConfigTarget(fileName, directory, server.fs))
		defer request.finalize()
		selected, err := selectLintProgramRequestForTest(request, directory)
		if err != nil {
			t.Fatal(err)
		}
		return selected.program
	}
	first := load()
	rootedRef := tspath.RootedFilePathFromAbsolute(referencePath)
	rootedFile := tspath.RootedFilePathFromAbsolute(fileName)
	if first.GetSourceFile(rootedRef).Text() != original {
		t.Fatal("initial service Program did not use referenced editor source")
	}
	if diagnostics := first.GetSemanticDiagnostics(context.Background(), first.GetSourceFile(rootedFile)); len(diagnostics) != 0 {
		t.Fatalf("initial semantic diagnostics=%v", diagnostics)
	}
	const changed = "export const value = false;\n"
	server.documents[referenceURI] = changed
	store.DidChange(referenceURI, changed)
	updated := load()
	if updated == first || updated.GetSourceFile(rootedRef).Text() != changed {
		t.Fatal("referenced editor change did not advance the consuming Program")
	}
	if first.GetSourceFile(rootedRef).Text() != original {
		t.Fatal("reference update mutated the prior Program")
	}
	if !updated.IsSourceFromProjectReference(updated.GetSourceFile(rootedRef).PathKey()) ||
		updated.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(directory, "lib/dist/value.d.ts"))) != nil {
		t.Fatal("incremental update lost project source-reference semantics")
	}
	foundMismatch := false
	for _, diagnostic := range updated.GetSemanticDiagnostics(context.Background(), updated.GetSourceFile(rootedFile)) {
		foundMismatch = foundMismatch || diagnostic.Code() == 2322
	}
	if !foundMismatch {
		t.Fatal("updated consumer did not report the new referenced boolean-to-number mismatch")
	}
}

func TestLintProgramStoreProjectServiceKeepsDisabledReferencesColdAfterInvalidation(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	for _, event := range []string{"source", "config-options", "config-membership", "cache-disabled"} {
		t.Run(event, func(t *testing.T) {
			directory := tspath.NormalizePath(archive.Materialize(t, "warm-references"))
			server := newTestServer()
			server.cwd = directory
			server.fs = bundled.WrapFS(osvfs.FS())
			store := newLintProgramStore(server)
			store.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error { return nil }
			load := func(relativePath string) (selectedLintProject, error) {
				fileName := tspath.ResolvePath(directory, relativePath)
				request := store.request(context.Background(), documentURIFromPath(fileName), lspConfigTarget(fileName, directory, server.fs))
				defer request.finalize()
				return selectLintProgramRequestForTest(request, directory)
			}
			first, err := load("shared/first.ts")
			if err != nil {
				t.Fatal(err)
			}
			changedPath := tspath.ResolvePath(directory, "app/second.ts")
			content := "export const changed = 3;\n"
			switch event {
			case "config-options", "config-membership":
				changedPath = tspath.ResolvePath(directory, "shared/tsconfig.json")
				content = `{"compilerOptions":{"noLib":true,"composite":true,"strict":true},"files":["first.ts","../app/second.ts"]}`
				if event == "config-membership" {
					content = `{"compilerOptions":{"noLib":true,"composite":true},"files":["first.ts"]}`
				}
			case "cache-disabled":
				store.coverage.disabled = true
			}
			if err := os.WriteFile(changedPath, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			store.DidChangeWatchedFiles([]*lsproto.FileEvent{{Uri: documentURIFromPath(changedPath), Type: lsproto.FileChangeTypeChanged}})
			if len(store.programs) != 0 {
				t.Fatal("watch event retained a stale Program")
			}
			selected, err := load("app/second.ts")
			if err != nil || selected.program != nil {
				t.Fatalf("disabled reference traversal after %s: selected=%s error=%v", event, selected.configPath, err)
			}
			if len(store.programs) != 0 || first.program == nil {
				t.Fatal("unowned target constructed a Program or initial seed did not load")
			}
		})
	}
}

func TestLintProgramStoreProjectServiceDoesNotConstructUnownedProbes(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	directory := tspath.NormalizePath(archive.Materialize(t, "transient-service-project"))
	server := newTestServer()
	server.cwd = directory
	server.fs = bundled.WrapFS(osvfs.FS())
	store := newLintProgramStore(server)
	store.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error { return nil }
	load := func(relativePath string) (selectedLintProject, error) {
		fileName := tspath.ResolvePath(directory, relativePath)
		request := store.request(context.Background(), documentURIFromPath(fileName), lspConfigTarget(fileName, directory, server.fs))
		defer request.finalize()
		return selectLintProgramRequestForTest(request, directory)
	}
	if selected, err := load("app/second.ts"); err != nil || selected.program != nil {
		t.Fatalf("parsed reference should leave a project gap: config=%s error=%v", selected.configPath, err)
	}
	if selected, err := load("shared/unowned.ts"); err != nil || selected.program != nil {
		t.Fatalf("non-containing project should leave a gap: config=%s error=%v", selected.configPath, err)
	}
	if len(store.programs) != 0 {
		t.Fatal("non-containing probe retained its Program")
	}
	selected, err := load("app/second.ts")
	if err != nil || selected.program != nil || len(store.programs) != 0 {
		t.Fatalf("unowned probe changed later ownership: selected=%s error=%v", selected.configPath, err)
	}
}

func TestLintProgramStoreProjectServiceCaseInsensitiveIdentity(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	const directory = "/repo"
	files := make(map[string]string)
	names, err := archive.FileNames("warm-references")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		content, err := archive.ReadFile("warm-references/" + name)
		if err != nil {
			t.Fatal(err)
		}
		// Exercise path identity under ordinary reference traversal, independent
		// of historical project loading.
		content = []byte(strings.ReplaceAll(string(content), `"disableReferencedProjectLoad":true`, `"disableReferencedProjectLoad":false`))
		files[tspath.ResolvePath(directory, name)] = string(content)
		if strings.HasPrefix(name, "shared/") {
			files[tspath.ResolvePath(directory, "SHARED/"+strings.TrimPrefix(name, "shared/"))] = string(content)
		}
	}
	server := newTestServer()
	server.cwd = directory
	server.fs = &exactCaseLSPProgramFS{FS: bundled.WrapFS(osvfs.FS()), files: files}
	store := newLintProgramStore(server)
	server.lintPrograms = store
	store.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error { return nil }
	load := func(relativePath string) selectedLintProject {
		fileName := tspath.ResolvePath(directory, relativePath)
		server.documents[documentURIFromPath(fileName)], _ = server.fs.ReadFile(tspath.RootedFilePathFromAbsolute(fileName))
		request := store.request(context.Background(), documentURIFromPath(fileName), lspConfigTarget(fileName, directory, server.fs))
		defer request.finalize()
		selected, err := selectLintProgramRequestForTest(request, directory)
		if err != nil {
			t.Fatal(err)
		}
		return selected
	}
	first := load("SHARED/first.ts")
	second := load("app/second.ts")
	if second.program != first.program {
		t.Fatal("reference spelling changed the identity of a case-insensitive configured project")
	}
	fileName := tspath.ResolvePath(directory, "app/second.ts")
	target := lspConfigTarget(fileName, directory, server.fs)
	request := newStandaloneLintProjectRequestWithFS(target, server.fs)
	selected, _, err := selectConfiguredLintProject(nil, directory, target, server.fs, request.loaders())
	if err != nil || lintProgramLexicalPathID(selected.configPath, server.fs) != lintProgramLexicalPathID(first.configPath, server.fs) {
		t.Fatalf("speculative case-insensitive reference selection=%s error=%v", selected.configPath, err)
	}
}

func TestLintProgramStorePersistsWatcherProtectedProjectMetadata(t *testing.T) {
	fixture := newLintProgramStoreFixture(t, "export const value = 1;\n")
	load, loadMetadata, finalize := fixture.request(fixture.sourceURI)
	metadata, available, err := loadMetadata(fixture.configPath)
	if err != nil {
		t.Fatalf("load metadata: %v", err)
	}
	if !available {
		t.Fatal("project metadata was unavailable")
	}
	if _, _, err := load(fixture.configPath); err != nil {
		t.Fatal(err)
	}
	finalize()
	if metadata == nil || !metadata.Contains(fixture.sourcePath, fixture.sourcePath) {
		t.Fatalf("project metadata did not contain the configured source: %v", metadata)
	}
	load, loadMetadata, finalize = fixture.request(fixture.sourceURI)
	reused, available, err := loadMetadata(fixture.configPath)
	if err != nil {
		t.Fatalf("reuse metadata: %v", err)
	}
	if !available {
		t.Fatal("reused project metadata was unavailable")
	}
	if _, _, err := load(fixture.configPath); err != nil {
		t.Fatal(err)
	}
	finalize()
	if reused != metadata {
		t.Fatal("unchanged watcher-protected root metadata was reparsed")
	}
	if fixture.watchCalls == 0 {
		t.Fatal("resident root metadata has no watcher coverage")
	}
	if !fixture.store.Invalidate() {
		t.Fatal("a project-root change would not trigger diagnostics refresh")
	}

	if err := os.WriteFile(fixture.configPath, []byte(`{"files":[]}`), 0o644); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}
	_, loadMetadata, finalize = fixture.request(fixture.sourceURI)
	metadata, available, err = loadMetadata(fixture.configPath)
	if err != nil {
		t.Fatalf("reload metadata: %v", err)
	}
	if !available {
		t.Fatal("reloaded project metadata was unavailable")
	}
	finalize()
	if metadata == nil || metadata.Contains(fixture.sourcePath, fixture.sourcePath) {
		t.Fatalf("invalidated project metadata leaked across requests: %v", metadata)
	}
}

func TestLintProgramStoreOpeningNewIncludedFileInvalidatesProjectMetadata(t *testing.T) {
	const content = "export const value = 1;\n"
	fixture := newLintProgramStoreFixture(t, content)
	_, loadMetadata, finalize := fixture.request(fixture.sourceURI)
	before, available, err := loadMetadata(fixture.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !available {
		t.Fatal("initial project metadata was unavailable")
	}
	finalize()

	newPath := filepath.Join(filepath.Dir(fixture.sourcePath), "new.ts")
	if err := os.WriteFile(newPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	newURI := documentURIFromPath(newPath)
	fixture.server.documents[newURI] = content
	fixture.store.DidOpen(newURI, content, true)
	if len(fixture.store.projectMetadata) != 0 {
		t.Fatal("newly included source retained stale project metadata")
	}

	_, loadMetadata, finalize = fixture.request(newURI)
	after, available, err := loadMetadata(fixture.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !available {
		t.Fatal("refreshed project metadata was unavailable")
	}
	finalize()
	if after == before || !after.Contains(newPath, "") {
		t.Fatal("newly included source was absent from refreshed project metadata")
	}
}

func TestLintProgramStoreDoesNotRetainNonContainingFallbackProgram(t *testing.T) {
	fixture := newLintProgramStoreFixture(t, "export const value = 1;\n")
	outsidePath := filepath.Join(filepath.Dir(filepath.Dir(fixture.sourcePath)), "outside.ts")
	const outsideContent = "export const outside = 1;\n"
	if err := os.WriteFile(outsidePath, []byte(outsideContent), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideURI := documentURIFromPath(outsidePath)
	fixture.server.documents[outsideURI] = outsideContent

	loadProgram, loadMetadata, finalize := fixture.request(outsideURI)
	metadata, available, err := loadMetadata(fixture.configPath)
	if err != nil {
		t.Fatalf("load metadata: %v", err)
	}
	if !available {
		t.Fatal("project metadata was unavailable")
	}
	if metadata.Contains(outsidePath, "") {
		t.Fatal("outside target unexpectedly became a direct project root")
	}
	_, sourceFile, err := loadProgram(fixture.configPath)
	if err != nil {
		t.Fatalf("probe fallback Program: %v", err)
	}
	finalize()
	if sourceFile != nil {
		t.Fatalf("outside target unexpectedly entered the Program: %v", sourceFile)
	}
	if len(fixture.store.programs) != 0 {
		t.Fatal("non-containing fallback Program became resident")
	}
	if len(fixture.store.projectMetadata) != 0 {
		t.Fatal("unselected project metadata remained resident")
	}
}

func TestLintProgramStoreDoesNotRetainProgramWithTransientProjectMetadata(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	for _, transientReference := range []bool{false, true} {
		name := "root"
		if transientReference {
			name = "reference"
		}
		t.Run(name, func(t *testing.T) {
			directory := tspath.NormalizePath(archive.Materialize(t, "snapshot-references"))
			configPath := tspath.ResolvePath(directory, "app/tsconfig.json")
			refPath := tspath.ResolvePath(directory, "lib/tsconfig.json")
			server := newTestServer()
			server.cwd = tspath.ResolvePath(directory, "app")
			server.fs = bundled.WrapFS(osvfs.FS())
			store := newLintProgramStore(server)
			store.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error { return nil }
			metadata, err := parseStandaloneLintProject(configPath, server.fs, server.fs)
			if err != nil {
				t.Fatal(err)
			}
			reference, err := parseStandaloneLintProject(refPath, server.fs, server.fs)
			if err != nil {
				t.Fatal(err)
			}
			target := lspConfigTarget(tspath.ResolvePath(directory, "app/target.ts"), server.cwd, server.fs)
			request := store.request(context.Background(), documentURIFromPath(target.Path), target)
			request.projectMetadata[configPath] = metadata
			request.projectMetadata[refPath] = reference
			transientPath := configPath
			if transientReference {
				transientPath = refPath
			}
			request.transientMetadata[transientPath] = struct{}{}
			if _, sourceFile, err := request.load(metadata); err != nil || sourceFile == nil {
				t.Fatalf("transient Program source=%v error=%v", sourceFile, err)
			}
			request.finalize()
			if len(store.programs) != 0 {
				t.Fatal("Program retained metadata predating stable watcher coverage")
			}
		})
	}
}

func TestLintProgramStoreProjectServiceTracksMissingReferences(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	directory := tspath.NormalizePath(archive.Materialize(t, "snapshot-references"))
	rootPath := tspath.ResolvePath(directory, "app/tsconfig.json")
	refPath := tspath.ResolvePath(directory, "lib/tsconfig.json")
	reference, err := os.ReadFile(refPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(refPath); err != nil {
		t.Fatal(err)
	}
	server := newTestServer()
	server.cwd = tspath.ResolvePath(directory, "app")
	server.fs = bundled.WrapFS(osvfs.FS())
	store := newLintProgramStore(server)
	store.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error { return nil }
	target := lspConfigTarget(tspath.ResolvePath(directory, "app/target.ts"), server.cwd, server.fs)
	uri := documentURIFromPath(target.Path)
	server.documents[uri], _ = server.fs.ReadFile(tspath.RootedFilePathFromAbsolute(target.Path))
	load := func() (*compiler.Program, *lintProgramState) {
		t.Helper()
		request := store.request(context.Background(), uri, target)
		selected, err := selectLintProgramRequestForTest(request, server.cwd)
		if err != nil || selected.sourceFile == nil {
			t.Fatalf("selected source=%v error=%v", selected.sourceFile, err)
		}
		request.finalize()
		return selected.program, store.programs[request.key(rootPath)]
	}
	first, state := load()
	if state == nil {
		select {
		case <-server.refreshCh:
		default:
			t.Fatal("new discovery coverage did not request reselection")
		}
		first, state = load()
		if state == nil {
			t.Fatal("missing reference prevented resident Program creation")
		}
	}
	if _, tracked := state.failedLookups[lintProgramLexicalPathID(refPath, server.fs)]; !tracked {
		t.Fatal("missing external reference bypassed failed-lookup tracking")
	}
	if err := os.WriteFile(refPath, reference, 0o644); err != nil {
		t.Fatal(err)
	}
	// Discovery sees the new reference before its watcher event arrives. Its
	// snapshot must constrain the resident Program too, without a watcher event.
	second, _ := load()
	if second == first {
		t.Fatal("new reference reused the Program from its missing-config generation")
	}
	found := false
	second.RangeResolvedProjectReference(func(_ tspath.PathKey, parsed, _ *tsoptions.ParsedCommandLine, _ int) bool {
		if parsed != nil && lintProgramLexicalPathID(parsed.ConfigName().AsString(), server.fs) == lintProgramLexicalPathID(refPath, server.fs) {
			found = true
		}
		return true
	})
	if !found {
		t.Fatal("created reference did not enter the rebuilt Program")
	}
}

func TestLintProgramStoreRebuildsForGraphChange(t *testing.T) {
	const initial = "export const value = 1;\n"
	fixture := newLintProgramStoreFixture(t, initial)
	first := fixture.load(t)

	dependencyPath := filepath.Join(filepath.Dir(fixture.sourcePath), "dependency.ts")
	if err := os.WriteFile(
		dependencyPath,
		[]byte("export const dependency = 1;\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	const changed = "import { dependency } from './dependency';\nexport const value = dependency;\n"
	fixture.server.documents[fixture.sourceURI] = changed
	fixture.store.DidChange(fixture.sourceURI, changed)

	updated := fixture.load(t)
	if updated == first {
		t.Fatal("graph-changing edit retained the old Program")
	}
	if source := updated.GetSourceFile(
		tspath.RootedFilePathFromAbsolute(dependencyPath),
	); source == nil {
		t.Fatal("graph-changing edit did not load the new dependency")
	}

	const changedDependency = "export const dependency = 2;\n"
	if err := os.WriteFile(dependencyPath, []byte(changedDependency), 0o644); err != nil {
		t.Fatal(err)
	}
	fixture.store.DidChangeWatchedFiles([]*lsproto.FileEvent{{
		Uri:  documentURIFromPath(dependencyPath),
		Type: lsproto.FileChangeTypeChanged,
	}})
	reloaded := fixture.load(t)
	dependency := reloaded.GetSourceFile(tspath.RootedFilePathFromAbsolute(dependencyPath))
	if dependency == nil || dependency.Text() != changedDependency {
		t.Fatal("watched dependency change was not visible after rebuild")
	}
}

func TestLintProgramStoreReleasesClosedProject(t *testing.T) {
	const content = "export const value = 1;\n"
	fixture := newLintProgramStoreFixture(t, content)
	otherPath := tspath.ResolvePath(filepath.Dir(fixture.sourcePath), "other.ts")
	if err := os.WriteFile(otherPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	otherURI := documentURIFromPath(otherPath)
	fixture.server.documents[otherURI] = content
	first := fixture.load(t)
	load, _, finalize := fixture.request(otherURI)
	shared, _, err := load(fixture.configPath)
	if err != nil || shared != first {
		t.Fatalf("open documents must share their project: %v", err)
	}
	finalize()

	delete(fixture.server.documents, fixture.sourceURI)
	fixture.store.DidClose(fixture.sourceURI)
	if len(fixture.store.programs) != 1 {
		t.Fatal("closing one document released a project still in use")
	}
	delete(fixture.server.documents, otherURI)
	fixture.store.DidClose(otherURI)
	if len(fixture.store.programs) != 0 {
		t.Fatal("closing the final document retained its project")
	}
	fixture.server.documents[fixture.sourceURI] = content
	fixture.store.DidOpen(fixture.sourceURI, content, true)

	if reopened := fixture.load(t); reopened == first {
		t.Fatal("closed project remained resident")
	}
}

func TestLintProgramStoreWatchesMissingProjectConfig(t *testing.T) {
	fixture := newLintProgramStoreFixture(t, "export const value = 1;\n")
	if err := os.Remove(fixture.configPath); err != nil {
		t.Fatal(err)
	}
	load := func() selectedLintProject {
		t.Helper()
		request := fixture.store.request(context.Background(), fixture.sourceURI,
			lspConfigTarget(fixture.sourcePath, fixture.server.cwd, fixture.server.fs))
		defer request.finalize()
		selected, err := selectLintProgramRequestForTest(request, fixture.server.cwd)
		if err != nil {
			t.Fatal(err)
		}
		return selected
	}
	if selected := load(); selected.program != nil {
		t.Fatal("missing project must leave a selection gap")
	}
	if fixture.watchCalls == 0 {
		t.Fatal("missing config discovery did not register watchers")
	}
	select {
	case <-fixture.server.refreshCh:
	default:
		t.Fatal("watcher registration must recheck discovery across its registration interval")
	}
	if err := os.WriteFile(fixture.configPath, []byte(`{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if !fixture.store.DidChangeWatchedFiles([]*lsproto.FileEvent{{
		Uri: documentURIFromPath(fixture.configPath), Type: lsproto.FileChangeTypeCreated,
	}}) {
		t.Fatal("new config did not request a refresh")
	}
	if selected := load(); selected.program == nil || selected.program.GetSourceFile(tspath.RootedFilePathFromAbsolute(fixture.sourcePath)) == nil {
		t.Fatal("new project was not selected")
	}
}

func TestLintProgramStoreWindowsDriveURIs(t *testing.T) {
	for _, scenario := range []string{"unchanged reopen", "new included file", "unsaved included file", "unrelated edit"} {
		t.Run(scenario, func(t *testing.T) {
			const content = "export const value = 1;\n"
			// Model both drive spellings, including Realpath preserving C:.
			// Keep incoming editor URIs uppercase to exercise the protocol boundary.
			files := make(map[string]string)
			for _, drive := range []string{"C:", "c:"} {
				files[drive+"/repo/tsconfig.json"] = `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`
				files[drive+"/repo/src/index.ts"] = content
			}
			server := newTestServer()
			server.cwd = "C:/repo"
			server.fs = &exactCaseLSPProgramFS{FS: hostfs.NewOverlayVFS(&mockFS{}, files), files: files}
			server.initializeParams = &lsproto.InitializeParams{}
			fixture := &lintProgramStoreFixture{
				server: server, store: newLintProgramStore(server),
				configPath: "C:/repo/tsconfig.json", sourcePath: "C:/repo/src/index.ts",
				sourceURI: "file:///C:/repo/src/index.ts",
			}
			fixture.store.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error { return nil }
			server.documents[fixture.sourceURI] = content
			first := fixture.load(t)

			if scenario == "unrelated edit" {
				const outsideURI = lsproto.DocumentUri("file:///C%3A/repo/outside.ts")
				for _, drive := range []string{"C:", "c:"} {
					files[drive+"/repo/outside.ts"] = content
				}
				server.documents[outsideURI] = content
				fixture.store.DidChange(outsideURI, content+"// edit\n")
				if fixture.load(t) != first {
					t.Fatal("unrelated uppercase-drive edit invalidated the resident Program")
				}
				return
			}

			if scenario == "unchanged reopen" {
				delete(server.documents, fixture.sourceURI)
				fixture.store.DidClose(fixture.sourceURI)
				server.documents[fixture.sourceURI] = content
				fixture.store.DidOpen(fixture.sourceURI, content, true)
				if fixture.load(t) == first {
					t.Fatal("closed uppercase-drive project remained resident")
				}
				return
			}

			exists := scenario == "new included file"
			if exists {
				files["C:/repo/src/new.ts"] = content
				files["c:/repo/src/new.ts"] = content
			}
			const newURI = lsproto.DocumentUri("file:///C%3A/repo/src/new.ts")
			const editorContent = "export const value = 2;\n"
			server.documents[newURI] = editorContent
			fixture.store.DidOpen(newURI, editorContent, exists)
			if len(fixture.store.programs) != 0 || len(fixture.store.projectMetadata) != 0 {
				t.Fatal("new uppercase-drive URI retained stale project state")
			}
			load, _, finalize := fixture.request(newURI)
			program, source, err := load(fixture.configPath)
			finalize()
			if err != nil {
				t.Fatal(err)
			}
			if program == first || source == nil || source.Text() != editorContent {
				t.Fatal("new uppercase-drive URI did not bind its editor content")
			}
		})
	}
}

func TestLintProgramStoreUnsavedFileSaveRemainsIncremental(t *testing.T) {
	const content = "export const value = 1;\n"
	fixture := newLintProgramStoreFixture(t, content)
	newPath := filepath.Join(filepath.Dir(fixture.sourcePath), "new.ts")
	newURI := documentURIFromPath(newPath)
	fixture.server.documents[newURI] = content
	fixture.store.DidOpen(newURI, content, false)

	loader, _, finalize := fixture.request(newURI)
	first, sourceFile, err := loader(fixture.configPath)
	if err != nil {
		t.Fatal(err)
	}
	finalize()
	if sourceFile == nil {
		t.Fatal("unsaved included file was not loaded from the editor overlay")
	}

	identityBeforeSave := lspFilesystemPathID(newPath, fixture.server.fs)
	if err := os.WriteFile(newPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	identityAfterSave := lspFilesystemPathID(newPath, fixture.server.fs)
	fixture.store.DidSave(newURI, true)
	loader, _, finalize = fixture.request(newURI)
	saved, _, err := loader(fixture.configPath)
	if err != nil {
		t.Fatal(err)
	}
	finalize()
	if identityBeforeSave == identityAfterSave && saved != first {
		t.Fatal("saving an unchanged open file rebuilt its Program")
	}

	const changed = "export const value = 2;\n"
	fixture.server.documents[newURI] = changed
	fixture.store.DidChange(newURI, changed)
	loader, _, finalize = fixture.request(newURI)
	updated, updatedSource, err := loader(fixture.configPath)
	if err != nil {
		t.Fatal(err)
	}
	finalize()
	if updated == saved || updatedSource == nil || updatedSource.Text() != changed {
		t.Fatal("saved file did not remain incrementally updateable")
	}
}

func TestLintProgramStoreUnsavedFileCloseInvalidates(t *testing.T) {
	const content = "export const value = 1;\n"
	fixture := newLintProgramStoreFixture(t, content)
	newPath := filepath.Join(filepath.Dir(fixture.sourcePath), "new.ts")
	newURI := documentURIFromPath(newPath)
	fixture.server.documents[newURI] = content
	fixture.store.DidOpen(newURI, content, false)

	loader, _, finalize := fixture.request(newURI)
	if _, sourceFile, err := loader(fixture.configPath); err != nil {
		t.Fatal(err)
	} else if sourceFile == nil {
		t.Fatal("unsaved included file was not loaded from the editor overlay")
	}
	finalize()
	delete(fixture.server.documents, newURI)
	fixture.store.DidClose(newURI)
	if len(fixture.store.programs) != 0 {
		t.Fatal("closing an unsaved file retained a Program built with its overlay")
	}
}

func TestLintProgramStoreUnsavedConfigChangeRebuilds(t *testing.T) {
	const content = "export const value = 1;\n"
	fixture := newLintProgramStoreFixture(t, content)
	first := fixture.load(t)

	configURI := documentURIFromPath(fixture.configPath)
	const changedConfig = `{"compilerOptions":{"noLib":true},"files":[]}`
	fixture.server.documents[configURI] = changedConfig
	fixture.store.DidChange(configURI, changedConfig)
	if len(fixture.store.programs) != 0 {
		t.Fatal("unsaved tsconfig change retained a dependent Program")
	}
	if rebuilt := fixture.load(t); rebuilt == first {
		t.Fatal("unsaved tsconfig change did not rebuild the Program")
	}
}

func TestLintProgramStoreWatchedChangesInvalidateOnlyWhenNeeded(t *testing.T) {
	const content = "export const value = 1;\n"
	fixture := newLintProgramStoreFixture(t, content)
	first := fixture.load(t)

	fixture.store.DidChangeWatchedFiles([]*lsproto.FileEvent{{
		Uri:  fixture.sourceURI,
		Type: lsproto.FileChangeTypeChanged,
	}})
	if afterSave := fixture.load(t); afterSave != first {
		t.Fatal("open-file save discarded the resident Program")
	}

	dependencyURI := documentURIFromPath(filepath.Join(filepath.Dir(fixture.sourcePath), "dependency.ts"))
	fixture.store.DidChangeWatchedFiles([]*lsproto.FileEvent{{
		Uri:  dependencyURI,
		Type: lsproto.FileChangeTypeChanged,
	}})
	if len(fixture.store.programs) != 0 {
		t.Fatal("external filesystem change retained a resident Program")
	}
	if afterDependencyChange := fixture.load(t); afterDependencyChange == first {
		t.Fatal("external filesystem change retained the old Program")
	}
}

func TestLintProgramStoreWatchedSymlinkSourceChangeRebuilds(t *testing.T) {
	const content = "export const value = 1;\n"
	fixture := newLintProgramStoreFixture(t, content)
	firstTarget := filepath.Join(filepath.Dir(fixture.sourcePath), "first.ts")
	if err := os.Rename(fixture.sourcePath, firstTarget); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(firstTarget, fixture.sourcePath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	first := fixture.load(t)

	secondTarget := filepath.Join(filepath.Dir(fixture.sourcePath), "second.ts")
	if err := os.WriteFile(secondTarget, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(fixture.sourcePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secondTarget, fixture.sourcePath); err != nil {
		t.Fatal(err)
	}
	fixture.store.DidChangeWatchedFiles([]*lsproto.FileEvent{{
		Uri:  fixture.sourceURI,
		Type: lsproto.FileChangeTypeChanged,
	}})
	if len(fixture.store.programs) != 0 {
		t.Fatal("watched symlink source change retained a generation-bound Program")
	}
	if rebuilt := fixture.load(t); rebuilt == first {
		t.Fatal("watched symlink source change retained the old Program")
	}
}

func TestLintProgramStoreWatchedChangeRefreshesCustomProjectDiagnostics(t *testing.T) {
	for _, loaded := range []bool{false, true} {
		t.Run(strconv.FormatBool(loaded), func(t *testing.T) {
			fixture := newLintProgramStoreFixture(t, "export const value = 1;\n")
			if loaded {
				fixture.load(t)
			}
			fixture.server.lintPrograms = fixture.store
			// A missing explicit path/glob can fail policy resolution before a
			// Program is loaded. A delivered creation event must still relint.
			customURI := documentURIFromPath(tspath.ResolvePath(fixture.server.cwd, "custom.json"))
			if err := fixture.server.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
				Changes: []*lsproto.FileEvent{{Uri: customURI, Type: lsproto.FileChangeTypeCreated}},
			}); err != nil {
				t.Fatal(err)
			}
			select {
			case <-fixture.server.refreshCh:
			default:
				t.Fatal("custom-project watcher event did not schedule diagnostics")
			}
			delete(fixture.server.documents, fixture.sourceURI)
			if fixture.store.DidChangeWatchedFiles([]*lsproto.FileEvent{{Uri: customURI, Type: lsproto.FileChangeTypeChanged}}) {
				t.Fatal("empty store without open documents requested diagnostics")
			}
		})
	}
}

func TestLintProgramStoreWatcherFailureFallsBackToFreshPrograms(t *testing.T) {
	for _, phase := range []string{"metadata", "required dependency"} {
		t.Run(phase, func(t *testing.T) {
			fixture := newLintProgramStoreFixture(t, "export const value = 1;\n")
			if phase == "required dependency" {
				if err := os.WriteFile(fixture.configPath, []byte(`{"files":["src/index.ts"]}`), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			failed := false
			fixture.store.coverage.watchFiles = func(_ context.Context, _ project.WatcherID, watchers []*lsproto.FileSystemWatcher) error {
				for _, watcher := range watchers {
					if phase == "metadata" || project.FileSystemWatcherGlobString(watcher) == bundled.LibPath().AsString()+"/**/*" {
						failed = true
						return errors.New("watch registration failed")
					}
				}
				return nil
			}
			first := fixture.load(t)
			if !failed || fixture.store.Usable() {
				t.Fatal("store remained enabled after watcher failure")
			}
			if len(fixture.store.programs) != 0 {
				t.Fatal("store retained a Program after watcher failure")
			}
			if second := fixture.load(t); second == first {
				t.Fatal("disabled store did not fall back to fresh construction")
			}
		})
	}
}

func TestLintProgramStoreCancellationKeepsCacheRecoverable(t *testing.T) {
	for _, phase := range []string{"metadata", "preparation", "dependency", "discovery finalization", "dependency finalization"} {
		t.Run(phase, func(t *testing.T) {
			external := tspath.ResolvePath(tspath.NormalizePath(t.TempDir()), "external.ts")
			if err := os.WriteFile(external, []byte("export const value = 1;\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			fixture := newLintProgramStoreFixture(t, "import '"+external+"';\n")
			counted := &lintProgramSourceCountingFS{FS: fixture.server.fs, source: external}
			fixture.server.fs = counted
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			finalizing, canceled := false, false
			fixture.store.coverage.watchFiles = func(watchCtx context.Context, _ project.WatcherID, watchers []*lsproto.FileSystemWatcher) error {
				shouldCancel := phase == "metadata" || phase == "dependency" && counted.reads.Load() > 0 || finalizing
				if phase == "preparation" {
					for _, watcher := range watchers {
						shouldCancel = shouldCancel || project.FileSystemWatcherGlobString(watcher) == bundled.LibPath().AsString()+"/**/*"
					}
				}
				if shouldCancel {
					canceled = true
					cancel()
					return watchCtx.Err()
				}
				return nil
			}
			request := fixture.store.request(ctx, fixture.sourceURI,
				lspConfigTarget(fixture.sourcePath, fixture.server.cwd, fixture.server.fs))
			metadata, err := request.metadata(fixture.configPath)
			if err == nil {
				_, _, err = request.load(metadata)
			}
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if strings.HasSuffix(phase, "finalization") {
				probe := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(tspath.NormalizePath(t.TempDir()), "missing.ts"))
				if phase == "discovery finalization" {
					request.discoveryFS.FileExists(probe)
				} else {
					if request.usedState == nil {
						t.Fatal("request did not acquire a resident Program")
					}
					request.usedState.tracker.FileExists(probe)
				}
				finalizing = true
			}
			request.finalize()
			if !canceled || ctx.Err() == nil {
				t.Fatal("did not cancel during the selected watcher phase")
			}
			if !fixture.store.Usable() || len(fixture.store.programs) != 0 {
				t.Fatal("cancellation disabled caching or retained unverified state")
			}
			fixture.store.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error { return nil }
			recovered := fixture.load(t)
			if fixture.load(t) != recovered {
				t.Fatal("normal requests did not recover and reuse a watcher-protected Program")
			}
		})
	}
}

func TestLintProgramStoreOpeningUnrelatedFileKeepsResidentProgram(t *testing.T) {
	const content = "export const value = 1;\n"
	fixture := newLintProgramStoreFixture(t, content)
	first := fixture.load(t)

	unrelatedPath := filepath.Join(filepath.Dir(filepath.Dir(fixture.sourcePath)), "other.ts")
	if err := os.WriteFile(unrelatedPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	unrelatedURI := documentURIFromPath(unrelatedPath)
	fixture.server.documents[unrelatedURI] = content
	fixture.store.DidOpen(unrelatedURI, content, true)

	if len(fixture.store.programs) != 1 {
		t.Fatal("opening an unrelated existing file discarded a resident Program")
	}
	if afterOpen := fixture.load(t); afterOpen != first {
		t.Fatal("opening an unrelated existing file rebuilt a resident Program")
	}
}

func TestLintProgramStoreOpeningNewIncludedFileRebuilds(t *testing.T) {
	const content = "export const value = 1;\n"
	fixture := newLintProgramStoreFixture(t, content)
	first := fixture.load(t)

	newPath := filepath.Join(filepath.Dir(fixture.sourcePath), "new.ts")
	if err := os.WriteFile(newPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	newURI := documentURIFromPath(newPath)
	fixture.server.documents[newURI] = content
	fixture.store.DidOpen(newURI, content, true)
	if len(fixture.store.programs) != 0 {
		t.Fatal("newly included source retained a Program built before the file existed")
	}

	loader, _, finalize := fixture.request(newURI)
	defer finalize()
	rebuilt, sourceFile, err := loader(fixture.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if rebuilt == first {
		t.Fatal("newly included source did not rebuild the Program")
	}
	if sourceFile == nil || lintProgramLexicalPathID(sourceFile.FileName().AsString(), fixture.server.fs) != lintProgramLexicalPathID(newPath, fixture.server.fs) {
		t.Fatalf("newly included source missing from rebuilt Program: %v", sourceFile)
	}
}

func TestLintProgramStoreOpeningNewImportedFileRebuildsBeforeWatchEvent(t *testing.T) {
	const content = "import '../generated/value';\nexport const value = 1;\n"
	fixture := newLintProgramStoreFixture(t, content)
	if err := os.WriteFile(
		fixture.configPath,
		[]byte(`{"compilerOptions":{"noLib":true},"files":["src/index.ts"]}`),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	first := fixture.load(t)

	importedPath := filepath.Join(
		filepath.Dir(filepath.Dir(fixture.sourcePath)),
		"generated",
		"value.ts",
	)
	if err := os.MkdirAll(filepath.Dir(importedPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		importedPath,
		[]byte("export const generated = 1;\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	importedURI := documentURIFromPath(importedPath)
	fixture.server.documents[importedURI] = "export const generated = 1;\n"
	fixture.store.DidOpen(importedURI, fixture.server.documents[importedURI], true)
	if len(fixture.store.programs) != 0 {
		t.Fatal("newly resolved import retained a Program built while it was missing")
	}

	loader, _, finalize := fixture.request(importedURI)
	defer finalize()
	rebuilt, sourceFile, err := loader(fixture.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if rebuilt == first {
		t.Fatal("newly resolved import did not rebuild the Program")
	}
	if sourceFile == nil ||
		lintProgramLexicalPathID(sourceFile.FileName().AsString(), fixture.server.fs) != lintProgramLexicalPathID(importedPath, fixture.server.fs) {
		t.Fatalf("newly resolved import missing from rebuilt Program: %v", sourceFile)
	}
}

func TestLintProgramStoreConflictingAliasesUseFreshPrograms(t *testing.T) {
	const content = "export const value = 1;\n"
	fixture := newLintProgramStoreFixture(t, content)
	fixture.load(t)

	aliasPath := filepath.Join(filepath.Dir(fixture.sourcePath), "alias.ts")
	if err := os.Symlink(fixture.sourcePath, aliasPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	aliasURI := documentURIFromPath(aliasPath)
	fixture.server.documents[aliasURI] = "export const value = 2;\n"

	load := func() *compiler.Program {
		t.Helper()
		loader, _, finalize := fixture.request(fixture.sourceURI)
		defer finalize()
		program, _, err := loader(fixture.configPath)
		if err != nil {
			t.Fatal(err)
		}
		return program
	}
	first := load()
	if len(fixture.store.programs) != 0 {
		t.Fatal("conflicting alias buffers retained a resident Program")
	}
	if second := load(); second == first {
		t.Fatal("conflicting alias buffers did not use fresh Programs")
	}
}

type realpathCountingFS struct {
	vfs.FS
	calls atomic.Int64
}

func (fs *realpathCountingFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	fs.calls.Add(1)
	return fs.FS.Realpath(path)
}

type retargetingLintProgramFS struct {
	vfs.FS
	targetPath string
	firstPath  string
	laterPath  string
	targetCall int
}

func (fs *retargetingLintProgramFS) Realpath(filePath tspath.RootedPath) tspath.RootedPath {
	if tspath.NormalizePath(filePath.AsString()) != fs.targetPath {
		return fs.FS.Realpath(filePath)
	}
	fs.targetCall++
	if fs.targetCall == 1 {
		return tspath.RootedPath(fs.firstPath)
	}
	return tspath.RootedPath(fs.laterPath)
}

func TestLintProgramStoreReusesFrozenTargetForResidentAndRebuild(t *testing.T) {
	const content = "export const value = 1;\n"
	fixture := newLintProgramStoreFixture(t, content)
	fixture.load(t)
	canonicalPath := tspath.NormalizePath(fixture.server.fs.Realpath(tspath.RootedPathFromAbsolute(fixture.sourcePath)).AsString())
	laterPath := tspath.NormalizePath(filepath.Join(filepath.Dir(fixture.sourcePath), "moved.ts"))
	if err := os.WriteFile(laterPath, []byte("export const moved = 2;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	retargetingFS := &retargetingLintProgramFS{
		FS:         fixture.server.fs,
		targetPath: canonicalPath,
		firstPath:  canonicalPath,
		laterPath:  laterPath,
	}
	fixture.server.fs = retargetingFS
	target := lspConfigTarget(fixture.sourcePath, fixture.server.cwd, retargetingFS)

	load := func() *ast.SourceFile {
		t.Helper()
		loader, loadMetadata, finalize := fixture.store.Request(
			context.Background(),
			fixture.sourceURI,
			target,
		)
		defer finalize()
		metadata, _, err := loadMetadata(fixture.configPath)
		if err != nil {
			t.Fatal(err)
		}
		_, sourceFile, err := loader(metadata)
		if err != nil {
			t.Fatal(err)
		}
		return sourceFile
	}
	if sourceFile := load(); sourceFile == nil || sourceFile.Text() != content {
		t.Fatalf("resident Program source = %v", sourceFile)
	}
	fixture.store.Invalidate()
	if sourceFile := load(); sourceFile == nil || sourceFile.Text() != content {
		t.Fatalf("rebuilt Program source = %v", sourceFile)
	}
	if retargetingFS.targetCall != 1 {
		t.Fatalf("target Realpath calls = %d, want one frozen observation", retargetingFS.targetCall)
	}
}

func TestLintProgramStoreColdLookupsKeepFrozenOverlaysAndRefreshDisk(t *testing.T) {
	const content = "export const value = 1;\n"
	const otherContent = "export const other = 2;\n"
	fixture := newLintProgramStoreFixture(t, content)
	root := tspath.NormalizePath(fixture.server.cwd)
	firstPath := tspath.ResolvePath(root, "first.ts")
	secondPath := tspath.ResolvePath(root, "second.ts")
	otherPath := tspath.ResolvePath(root, "other.ts")
	secondConfig := tspath.ResolvePath(root, "tsconfig.other.json")
	queryPath := tspath.ResolvePath(root, "query.ts")
	outsidePath := tspath.ResolvePath(root, "outside.ts")
	for path, text := range map[string]string{
		fixture.configPath: `{"compilerOptions":{"noLib":true},"files":["src/index.ts"]}`,
		secondConfig:       `{"compilerOptions":{"noLib":true},"files":["other.ts","src/index.ts"]}`,
		secondPath:         content,
		otherPath:          otherContent,
		outsidePath:        content,
	} {
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(fixture.sourcePath, firstPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(firstPath, fixture.sourcePath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	first := fixture.load(t)
	// Before the watcher notification arrives, another project observes the
	// moved source while the first Program still owns its frozen target.
	if err := os.Remove(fixture.sourcePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secondPath, fixture.sourcePath); err != nil {
		t.Fatal(err)
	}
	otherURI := documentURIFromPath(otherPath)
	fixture.server.documents[otherURI] = otherContent
	loadSecond := func() *compiler.Program {
		t.Helper()
		load, _, finalize := fixture.request(otherURI)
		defer finalize()
		program, source, err := load(secondConfig)
		if err != nil {
			t.Fatal(err)
		}
		if source == nil || source.Text() != otherContent {
			t.Fatal("second project lost its selected editor source")
		}
		return program
	}
	second := loadSecond()
	if len(fixture.store.programs) != 2 {
		t.Fatal("fixture must retain both selected projects")
	}
	if err := os.Symlink(outsidePath, queryPath); err != nil {
		t.Fatal(err)
	}
	queryURI := documentURIFromPath(queryPath)
	fixture.server.documents[queryURI] = content
	fixture.store.DidOpen(queryURI, content, true)
	// An unrelated change takes the canonical fallback in both Programs. Their
	// disk cache is shared, but the moved source's frozen identities must differ.
	fixture.store.DidChange(queryURI, content)
	firstCanonical := tspath.NormalizePath(fixture.server.fs.Realpath(tspath.RootedPathFromAbsolute(firstPath)).AsString())
	secondCanonical := tspath.NormalizePath(fixture.server.fs.Realpath(tspath.RootedPathFromAbsolute(secondPath)).AsString())
	for _, test := range []struct {
		configPath, own, other string
		program                *compiler.Program
	}{
		{fixture.configPath, firstCanonical, secondCanonical, first},
		{secondConfig, secondCanonical, firstCanonical, second},
	} {
		state := fixture.store.programs[lintProgramLexicalPathID(test.configPath, fixture.server.fs)]
		if state == nil || test.program.GetSourceFile(tspath.RootedFilePathFromAbsolute(test.own)) != nil {
			t.Fatal("fixture must retain the lexical source and require canonical lookup")
		}
		source := state.sources.CanonicalSourceFile(test.own)
		if source == nil || source != test.program.GetSourceFile(tspath.RootedFilePathFromAbsolute(fixture.sourcePath)) || source.Text() != content {
			t.Fatalf("project %q lost its own frozen source binding", test.configPath)
		}
		if state.sources.CanonicalSourceFile(test.other) != nil {
			t.Fatalf("project %q borrowed the other Program's source identity", test.configPath)
		}
	}
	if err := os.Remove(queryPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secondPath, queryPath); err != nil {
		t.Fatal(err)
	}
	// The next event must observe the alias's new identity. It now addresses a
	// source in the second Program, so that Program must be refreshed.
	affected := fixture.store.DidChange(queryURI, content)
	if len(affected) != 1 || affected[0] != otherURI {
		t.Fatalf("alias update affected %v; want only the second Program's owner", affected)
	}
	if updated := loadSecond(); updated == second {
		t.Fatal("the next document event reused a cached unrelated alias identity")
	}
}

func TestLintProgramStoreUnrelatedEventsBoundSourceQueries(t *testing.T) {
	const content = "export const value = 1;\n"
	fixture := newLintProgramStoreFixture(t, content)
	for index := range 100 {
		path := filepath.Join(
			filepath.Dir(fixture.sourcePath),
			"file-"+strconv.Itoa(index)+".ts",
		)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	countingFS := &realpathCountingFS{FS: fixture.server.fs}
	fixture.server.fs = countingFS
	fixture.load(t)

	unrelatedPath := filepath.Join(filepath.Dir(filepath.Dir(fixture.sourcePath)), "outside.ts")
	if err := os.WriteFile(unrelatedPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	countingFS.calls.Store(0)
	unrelatedURI := documentURIFromPath(unrelatedPath)
	fixture.server.documents[unrelatedURI] = content
	fixture.store.DidOpen(unrelatedURI, content, true)
	if calls := countingFS.calls.Load(); calls > 3 {
		t.Fatalf("unrelated open performed %d realpath calls; want O(1)", calls)
	}

	// Retain a second Program with the same sources under another config.
	// Both cold negative lookups must share their disk identity queries.
	secondConfig := tspath.ResolvePath(fixture.server.cwd, "tsconfig.other.json")
	configText, err := os.ReadFile(fixture.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secondConfig, configText, 0o644); err != nil {
		t.Fatal(err)
	}
	secondURI := documentURIFromPath(tspath.ResolvePath(tspath.GetDirectoryPath(fixture.sourcePath), "file-0.ts"))
	fixture.server.documents[secondURI] = content
	load, _, finalize := fixture.request(secondURI)
	second, source, err := load(secondConfig)
	finalize()
	if err != nil || source == nil || len(fixture.store.programs) != 2 {
		t.Fatalf("expected two resident Programs: source=%v error=%v", source, err)
	}
	countingFS.calls.Store(0)
	fixture.store.DidChange(unrelatedURI, content+"// edit\n")
	// Allow the event target and directory identities as well as each unique
	// source. Repeated full source scans would exceed this bound.
	if calls, limit := countingFS.calls.Load(), int64(len(second.GetSourceFiles())+20); calls > limit {
		t.Fatalf("cold edit performed %d realpath calls; want at most %d", calls, limit)
	}
	for _, state := range fixture.store.programs {
		source := state.sources.SourceFileForPath(unrelatedPath, func() vfs.FS {
			t.Fatal("warm lookup requested a cold-index filesystem")
			return nil
		})
		if source != nil {
			t.Fatal("unrelated file resolved to a Program source")
		}
	}
}

func TestLintProgramStoreWatchesExternalEmptyIncludeDirectory(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "app")
	shared := filepath.Join(root, "shared")
	sourcePath := filepath.Join(workspace, "src", "index.ts")
	for _, directory := range []string{filepath.Dir(sourcePath), shared} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const content = "export const value = 1;\n"
	if err := os.WriteFile(sourcePath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(workspace, "tsconfig.json")
	if err := os.WriteFile(
		configPath,
		[]byte(`{"compilerOptions":{"noLib":true},"include":["src/**/*.ts","../shared/**/*.d.ts"]}`),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	server := newTestServer()
	server.cwd = workspace
	server.fs = bundled.WrapFS(osvfs.FS())
	server.defaultLibraryPath = bundled.LibPath().AsString()
	server.initializeParams = &lsproto.InitializeParams{}
	sourceURI := documentURIFromPath(sourcePath)
	server.documents[sourceURI] = content
	store := newLintProgramStore(server)
	var watcherGlobs []string
	store.coverage.watchFiles = func(
		_ context.Context,
		_ project.WatcherID,
		watchers []*lsproto.FileSystemWatcher,
	) error {
		for _, watcher := range watchers {
			watcherGlobs = append(
				watcherGlobs,
				project.FileSystemWatcherGlobString(watcher),
			)
		}
		return nil
	}

	loader, loadMetadata, finalize := store.Request(
		context.Background(),
		sourceURI,
		lspConfigTarget(sourcePath, workspace, server.fs),
	)
	metadata, _, err := loadMetadata(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := loader(metadata); err != nil {
		t.Fatal(err)
	}
	finalize()
	if realPath := server.fs.Realpath(tspath.RootedPathFromAbsolute(shared)); realPath != "" {
		shared = realPath.AsString()
	}
	shared = strings.ToLower(filepath.ToSlash(shared))
	for _, glob := range watcherGlobs {
		watchedRoot := strings.TrimSuffix(
			strings.ToLower(glob),
			"/**/*",
		)
		if shared == watchedRoot || strings.HasPrefix(shared, watchedRoot+"/") {
			return
		}
	}
	t.Fatalf("external empty include directory %q is not covered by %v", shared, watcherGlobs)
}

// Count a disk dependency read once per construction without observing editor
// overlay reads or adding a production-only construction hook.
type lintProgramSourceCountingFS struct {
	vfs.FS
	source string
	reads  atomic.Int32
}

func (fs *lintProgramSourceCountingFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	if lintProgramLexicalPathID(path.AsString(), fs.FS) == lintProgramLexicalPathID(fs.source, fs.FS) {
		fs.reads.Add(1)
	}
	return fs.FS.ReadFile(path)
}

func TestLintProgramStorePreparesBeforeSourceReads(t *testing.T) {
	fixture := newLintProgramStoreFixture(t, "export const value = 1;\n")
	dependency := tspath.ResolvePath(tspath.GetDirectoryPath(fixture.sourcePath), "dependency.ts")
	if err := os.WriteFile(dependency, []byte("export const value = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Keep package-scope discovery inside the covered source directory so this
	// case exercises one build instead of the ancestor package.json fallback.
	packageJSON := tspath.ResolvePath(tspath.GetDirectoryPath(dependency), "package.json")
	if err := os.WriteFile(packageJSON, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	counted := &lintProgramSourceCountingFS{FS: fixture.server.fs, source: dependency}
	fixture.server.fs = counted
	prepared := false
	fixture.store.coverage.watchFiles = func(_ context.Context, _ project.WatcherID, watchers []*lsproto.FileSystemWatcher) error {
		for _, watcher := range watchers {
			if project.FileSystemWatcherGlobString(watcher) == bundled.LibPath().AsString()+"/**/*" {
				if counted.reads.Load() != 0 {
					t.Fatal("prepared coverage after reading sources")
				}
				prepared = true
				return os.WriteFile(dependency, []byte("export const value = 2;\n"), 0o644)
			}
		}
		return nil
	}
	program := fixture.load(t)
	if !prepared {
		t.Fatal("did not prepare predictable coverage")
	}
	reads := counted.reads.Load()
	if reads != 1 {
		t.Fatalf("got %d source reads after first load; want 1", reads)
	}
	source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(dependency))
	if source == nil || source.Text() != "export const value = 2;\n" {
		t.Fatal("first build missed a change during preparation")
	}
	if fixture.load(t) != program || counted.reads.Load() != reads {
		t.Fatal("warm request rebuilt a covered Program")
	}
}

func TestLintProgramStoreUnpredictedCoverage(t *testing.T) {
	for _, scenario := range []string{"changed dependency", "missing dependency", "coverage expands again", "registration failure"} {
		t.Run(scenario, func(t *testing.T) {
			external := tspath.NormalizePath(filepath.Join(t.TempDir(), "value.ts"))
			next := tspath.NormalizePath(filepath.Join(t.TempDir(), "next.ts"))
			const initial = "export const value = 1;\n"
			const changed = "export const value = 2;\n"
			if scenario != "missing dependency" {
				if err := os.WriteFile(external, []byte(initial), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			fixture := newLintProgramStoreFixture(t, "import '"+external+"'; export const value = 0;\n")
			witness := tspath.ResolvePath(tspath.GetDirectoryPath(fixture.sourcePath), "witness.ts")
			if err := os.WriteFile(witness, []byte(initial), 0o644); err != nil {
				t.Fatal(err)
			}
			counted := &lintProgramSourceCountingFS{FS: fixture.server.fs, source: witness}
			fixture.server.fs = counted
			gap := false
			want := changed
			if scenario == "coverage expands again" {
				want = "import '" + next + "';\n" + changed
			}
			fixture.store.coverage.watchFiles = func(_ context.Context, _ project.WatcherID, _ []*lsproto.FileSystemWatcher) error {
				if counted.reads.Load() != 1 || gap {
					return nil
				}
				gap = true
				if scenario == "registration failure" {
					return errors.New("dependency registration failed")
				}
				if scenario == "coverage expands again" {
					if err := os.WriteFile(next, []byte(changed), 0o644); err != nil {
						return err
					}
				}
				return os.WriteFile(external, []byte(want), 0o644)
			}
			program := fixture.load(t)
			if !gap {
				t.Fatal("did not exercise uncovered dependency registration")
			}
			if scenario == "registration failure" {
				if fixture.store.Usable() || len(fixture.store.programs) != 0 {
					t.Fatal("failed registration retained a usable store")
				}
				return
			}
			source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(external))
			if source == nil || source.Text() != want {
				t.Fatal("retry did not observe the registration-gap change")
			}
			if counted.reads.Load() != 2 {
				t.Fatalf("got %d source reads; want two builds", counted.reads.Load())
			}
			if scenario == "coverage expands again" {
				if len(fixture.store.programs) != 0 {
					t.Fatal("retained a Program built before its final coverage")
				}
				if source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(next)); source == nil || source.Text() != changed {
					t.Fatal("second build omitted the new dependency")
				}
			} else if len(fixture.store.programs) != 1 {
				t.Fatal("stable coverage did not retain the Program")
			}
		})
	}
}

func TestLintProgramCoveragePreparationPaths(t *testing.T) {
	for _, root := range []string{"/work", "C:/work", "//server/share/work"} {
		for _, relative := range []bool{false, true} {
			t.Run(root+"/relative="+strconv.FormatBool(relative), func(t *testing.T) {
				server := newTestServer()
				server.cwd = root + "/repo"
				server.fs = &mockFS{}
				server.defaultLibraryPath = bundled.LibPath().AsString()
				coverage := newLintProgramCoverage(server)
				coverage.relativePatternSupport = relative
				calls := 0
				got := make(map[string]bool)
				coverage.watchFiles = func(_ context.Context, _ project.WatcherID, watchers []*lsproto.FileSystemWatcher) error {
					calls++
					for _, watcher := range watchers {
						got[project.FileSystemWatcherGlobString(watcher)] = true
					}
					return nil
				}
				for range 2 {
					coverage.prepareProgram(context.Background(), server.cwd+"/app")
				}
				if root == "//server/share/work" {
					// TypeScript 7.1+ blocks network/UNC paths from watcher registration.
					added, safe, err := coverage.ensure(context.Background(), []string{server.cwd + "/app/index.ts"}, server.cwd+"/app")
					if err != nil || added || safe || calls != 0 {
						t.Fatalf("network path ensure: added=%v safe=%v err=%v calls=%d patterns=%v", added, safe, err, calls, got)
					}
					return
				}
				want := []string{root + "/repo/**/*", root + "/node_modules/**/*", bundled.LibPath().AsString() + "/**/*"}
				switch root {
				case "/work":
					want = append(want, "/node_modules/**/*")
				case "C:/work":
					want = append(want, "C:/node_modules/**/*")
				}
				if calls != 1 || len(got) != len(want) {
					t.Fatalf("registrations=%d patterns=%v; want one registration of %v", calls, got, want)
				}
				for _, pattern := range want {
					if relative && !strings.HasPrefix(pattern, "bundled:") {
						pattern = string(documentURIFromPath(strings.TrimSuffix(pattern, "/**/*"))) + "/**/*"
					}
					if !got[pattern] {
						t.Errorf("missing %q in %v", pattern, got)
					}
				}
			})
		}
	}
}

func TestLintProgramStorePreparationFailureIsOptional(t *testing.T) {
	fixture := newLintProgramStoreFixture(t, "export const value = 1;\n")
	rejected := false
	fixture.store.coverage.watchFiles = func(_ context.Context, _ project.WatcherID, watchers []*lsproto.FileSystemWatcher) error {
		for _, watcher := range watchers {
			// This noLib project never reads the predicted default-library location.
			if project.FileSystemWatcherGlobString(watcher) == bundled.LibPath().AsString()+"/**/*" {
				rejected = true
				return errors.New("predicted location unavailable")
			}
		}
		return nil
	}
	first := fixture.load(t)
	if !rejected || !fixture.store.Usable() || len(fixture.store.programs) != 1 {
		t.Fatal("failure of unused speculative coverage disabled actual dependency coverage")
	}
	if fixture.load(t) != first {
		t.Fatal("failed prediction prevented safe Program reuse")
	}
}

type multiProjectStoreFixture struct {
	root   string
	server *Server
	store  *lintProgramStore
}

func newMultiProjectStoreFixture(t *testing.T) *multiProjectStoreFixture {
	t.Helper()
	root := tspath.NormalizePath(t.TempDir())
	server := newTestServer()
	server.cwd = root
	server.fs = bundled.WrapFS(osvfs.FS())
	server.defaultLibraryPath = bundled.LibPath().AsString()
	server.initializeParams = &lsproto.InitializeParams{}
	store := newLintProgramStore(server)
	store.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error {
		return nil
	}
	server.lintPrograms = store
	return &multiProjectStoreFixture{
		root:   root,
		server: server,
		store:  store,
	}
}

func (f *multiProjectStoreFixture) writeFile(t *testing.T, rel string, content string) string {
	t.Helper()
	full := tspath.ResolvePath(f.root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return full
}

func (f *multiProjectStoreFixture) load(t *testing.T, configPath string, sourcePath string) *compiler.Program {
	t.Helper()
	uri := documentURIFromPath(sourcePath)
	loader, loadMetadata, finalize := f.store.Request(
		context.Background(),
		uri,
		lspConfigTarget(sourcePath, f.root, f.server.fs),
	)
	defer finalize()
	metadata, available, err := loadMetadata(configPath)
	if err != nil || !available {
		t.Fatalf("loadMetadata(%s): available=%v err=%v", configPath, available, err)
	}
	program, sourceFile, err := loader(metadata)
	if err != nil || sourceFile == nil {
		t.Fatalf("load(%s, %s): source=%v err=%v", configPath, sourcePath, sourceFile, err)
	}
	return program
}

type statAndRealpathCountingFS struct {
	vfs.FS
	statCalls     atomic.Int64
	realpathCalls atomic.Int64
}

func (fs *statAndRealpathCountingFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	fs.statCalls.Add(1)
	return fs.FS.Stat(path)
}

func (fs *statAndRealpathCountingFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	fs.realpathCalls.Add(1)
	return fs.FS.Realpath(path)
}

func TestLintProgramStoreUntitledDidOpenChangeAndClosePreserveResidentPrograms(t *testing.T) {
	uriCases := []struct {
		uri  lsproto.DocumentUri
		want bool
	}{
		{"", false},
		{"file:///workspace/a.ts", true},
		{"FILE:///C:/repo/a.ts", true},
		{"/a/b.ts", true},
		{"/a/dir:name/b.ts", true},
		{"C:/a.ts", true},
		{"untitled:Untitled-1", false},
		{"untitled:/workspace/notes/draft.ts", false},
		{"untitled:/workspace/my notes/draft.ts", false},
		{"vscode-notebook-cell://local/nb.ipynb#cell1", false},
	}
	for _, tc := range uriCases {
		if got := isDiskDocumentURI(tc.uri); got != tc.want {
			t.Fatalf("isDiskDocumentURI(%q) = %v, want %v", tc.uri, got, tc.want)
		}
	}

	f := newMultiProjectStoreFixture(t)
	cfgA := f.writeFile(t, "pkg-a/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
	indexA := f.writeFile(t, "pkg-a/src/index.ts", "export const a = 1;\n")
	f.server.documents[documentURIFromPath(indexA)] = "export const a = 1;\n"

	progA1 := f.load(t, cfgA, indexA)

	// Opening, editing, saving, and closing both opaque and absolute-path
	// untitled drafts must not wipe resident Programs.
	for _, untitledURI := range []lsproto.DocumentUri{
		"untitled:Untitled-1",
		lsproto.DocumentUri("untitled:" + tspath.ResolvePath(f.root, "notes/draft.ts")),
	} {
		f.server.documents[untitledURI] = "export const draft = 1;\n"
		if affected := f.store.DidOpen(untitledURI, f.server.documents[untitledURI], false); len(affected) != 0 {
			t.Fatalf("untitled DidOpen(%s) returned unexpected affected owners: %v", untitledURI, affected)
		}
		if f.load(t, cfgA, indexA) != progA1 {
			t.Fatalf("untitled DidOpen(%s) evicted resident pkg-a", untitledURI)
		}
		f.server.documents[untitledURI] = "export const draft = 2;\n"
		if affected := f.store.DidChange(untitledURI, f.server.documents[untitledURI]); len(affected) != 0 {
			t.Fatalf("untitled DidChange(%s) returned unexpected affected owners: %v", untitledURI, affected)
		}
		if update := f.store.DidSave(untitledURI, true); update.fullRefresh || len(update.affectedOwners) != 0 {
			t.Fatalf("untitled DidSave(%s) returned unexpected update: %+v", untitledURI, update)
		}
		if f.load(t, cfgA, indexA) != progA1 {
			t.Fatalf("untitled DidChange/DidSave(%s) evicted resident pkg-a", untitledURI)
		}
		delete(f.server.documents, untitledURI)
		if affected := f.store.DidClose(untitledURI); len(affected) != 0 {
			t.Fatalf("untitled DidClose(%s) returned unexpected affected owners: %v", untitledURI, affected)
		}
		if f.load(t, cfgA, indexA) != progA1 {
			t.Fatalf("untitled DidClose(%s) evicted resident pkg-a", untitledURI)
		}
	}

	// Opening an unsaved rooted file:// disk path (!existedOnDisk) conservatively invalidates.
	unsavedPath := tspath.ResolvePath(f.root, "pkg-a/src/unsaved.ts")
	unsavedURI := documentURIFromPath(unsavedPath)
	f.server.documents[unsavedURI] = "export const unsaved = 1;\n"
	f.store.DidOpen(unsavedURI, f.server.documents[unsavedURI], false)
	if len(f.store.programs) != 0 {
		t.Fatal("unsaved rooted DidOpen did not invalidate resident Programs")
	}
}

func TestLintProgramStoreSharedSymlinkAndRealPathEditRefreshesBothImports(t *testing.T) {
	f := newMultiProjectStoreFixture(t)
	const indexText = "import { value as linkedValue } from './linked/value';\n" +
		"import { value as realValue } from './shared/value';\n" +
		"export const checkLinked: string = linkedValue;\n" +
		"export const checkReal: string = realValue;\n"

	cfgA := f.writeFile(t, "pkg-a/tsconfig.json", `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler"},"include":["src/**/*.ts"]}`)
	sharedVal := f.writeFile(t, "pkg-a/src/shared/value.ts", "export const value: string = 'ok';\n")
	linkedDir := tspath.ResolvePath(f.root, "pkg-a/src/linked")
	if err := os.Symlink(tspath.ResolvePath(f.root, "pkg-a/src/shared"), linkedDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	indexA := f.writeFile(t, "pkg-a/src/index.ts", indexText)
	cfgB := f.writeFile(t, "pkg-b/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
	indexB := f.writeFile(t, "pkg-b/src/index.ts", "export const b = 1;\n")

	indexAURI := documentURIFromPath(indexA)
	sharedValURI := documentURIFromPath(sharedVal)
	f.server.documents[indexAURI] = indexText
	f.server.documents[sharedValURI] = "export const value: string = 'ok';\n"
	f.server.documents[documentURIFromPath(indexB)] = "export const b = 1;\n"

	progA1 := f.load(t, cfgA, indexA)
	progB1 := f.load(t, cfgB, indexB)

	rootedIndexA := tspath.RootedFilePathFromAbsolute(indexA)
	if diags := progA1.GetSemanticDiagnostics(context.Background(), progA1.GetSourceFile(rootedIndexA)); len(diags) != 0 {
		t.Fatalf("initial diagnostics = %v, want 0", diags)
	}

	// Edit open shared/value.ts via DidChange at its real path; both linked and
	// real imports in pkg-a must refresh while unrelated pkg-b remains resident.
	const updatedShared = "export const value: number = 42;\n"
	f.server.documents[sharedValURI] = updatedShared
	owners := f.store.DidChange(sharedValURI, updatedShared)
	if !slices.Contains(owners, indexAURI) {
		t.Fatalf("editing shared physical source affected %v, want %s", owners, indexAURI)
	}

	keyA := lintProgramLexicalPathID(cfgA, f.server.fs)
	if f.store.programs[keyA] != nil {
		t.Fatal("editing shared physical source did not evict resident pkg-a")
	}
	if f.load(t, cfgB, indexB) != progB1 {
		t.Fatal("editing pkg-a shared physical source evicted unrelated pkg-b")
	}

	progA2 := f.load(t, cfgA, indexA)
	diags := progA2.GetSemanticDiagnostics(context.Background(), progA2.GetSourceFile(rootedIndexA))
	mismatchCount := 0
	for _, d := range diags {
		if d.Code() == 2322 {
			mismatchCount++
		}
	}
	if mismatchCount != 2 {
		t.Fatalf("expected 2 type-mismatch diagnostics (both linked and real imports), got %d: %v", mismatchCount, diags)
	}

	// If pkg-a's last owner closes while a borrower keeps state resident, a
	// subsequent aliased edit must not leave an orphaned evictedPrograms entry.
	loaderA, loadMetaA, finalizeA := f.store.Request(
		context.Background(),
		indexAURI,
		lspConfigTarget(indexA, f.root, f.server.fs),
	)
	metaA, ok, err := loadMetaA(cfgA)
	if err != nil || !ok {
		t.Fatalf("loadMetadata(pkg-a): ok=%v err=%v", ok, err)
	}
	if _, _, err := loaderA(metaA); err != nil {
		t.Fatalf("borrow pkg-a: %v", err)
	}
	delete(f.server.documents, indexAURI)
	f.store.DidClose(indexAURI)
	const thirdShared = "export const value: boolean = true;\n"
	f.server.documents[sharedValURI] = thirdShared
	f.store.DidChange(sharedValURI, thirdShared)
	if f.store.evictedPrograms[keyA] != nil {
		t.Fatal("aliased edit on unowned borrowed project left an orphaned evictedPrograms entry")
	}
	finalizeA()
	if f.store.evictedPrograms[keyA] != nil {
		t.Fatal("finalizing unowned borrowed project left an orphaned evictedPrograms entry")
	}
}

func TestLintProgramStoreDidOpenOnExternalFileSymlinkTargetInvalidatesResidentProgram(t *testing.T) {
	f := newMultiProjectStoreFixture(t)
	const indexText = "export const g: string = EXT_GLOBAL;\n"

	extTarget := f.writeFile(t, "external/global.d.ts", "declare const EXT_GLOBAL: string;\n")
	cfgA := f.writeFile(t, "pkg-a/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
	indexA := f.writeFile(t, "pkg-a/src/index.ts", indexText)
	if err := os.Symlink(extTarget, tspath.ResolvePath(f.root, "pkg-a/src/link.d.ts")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	cfgB := f.writeFile(t, "pkg-b/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
	indexB := f.writeFile(t, "pkg-b/src/index.ts", "export const b = 1;\n")

	indexAURI := documentURIFromPath(indexA)
	f.server.documents[indexAURI] = indexText
	f.server.documents[documentURIFromPath(indexB)] = "export const b = 1;\n"

	progA1 := f.load(t, cfgA, indexA)
	progB1 := f.load(t, cfgB, indexB)

	rootedIndexA := tspath.RootedFilePathFromAbsolute(indexA)
	if diags := progA1.GetSemanticDiagnostics(context.Background(), progA1.GetSourceFile(rootedIndexA)); len(diags) != 0 {
		t.Fatalf("initial diagnostics = %v, want 0", diags)
	}

	extURI := documentURIFromPath(extTarget)
	const changedGlobal = "declare const EXT_GLOBAL: number;\n"
	f.server.documents[extURI] = changedGlobal
	owners := f.store.DidOpen(extURI, changedGlobal, true)
	if !slices.Contains(owners, indexAURI) {
		t.Fatalf("DidOpen on external symlink target returned owners = %v, want %s", owners, indexAURI)
	}
	keyA := lintProgramLexicalPathID(cfgA, f.server.fs)
	if f.store.programs[keyA] != nil {
		t.Fatal("DidOpen on external symlink target did not invalidate resident pkg-a")
	}
	if f.load(t, cfgB, indexB) != progB1 {
		t.Fatal("DidOpen on pkg-a external symlink target evicted unrelated pkg-b")
	}

	progA2 := f.load(t, cfgA, indexA)
	foundMismatch := false
	for _, d := range progA2.GetSemanticDiagnostics(context.Background(), progA2.GetSourceFile(rootedIndexA)) {
		if d.Code() == 2322 {
			foundMismatch = true
		}
	}
	if !foundMismatch {
		t.Fatal("rebuilt pkg-a did not observe unsaved content opened at external symlink target")
	}
}

func TestLintProgramStoreBoundedResidencyLRUEvictionAndGC(t *testing.T) {
	f := newMultiProjectStoreFixture(t)
	countingFS := &statAndRealpathCountingFS{FS: f.server.fs}
	f.server.fs = countingFS
	f.store.maxPrograms = 3

	configs := make([]string, 5)
	sources := make([]string, 5)
	uris := make([]lsproto.DocumentUri, 5)
	keys := make([]lintProgramKey, 5)
	for i := range 5 {
		pkg := "pkg-" + strconv.Itoa(i)
		configs[i] = f.writeFile(t, pkg+"/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
		text := "export const value = " + strconv.Itoa(i) + ";\n"
		sources[i] = f.writeFile(t, pkg+"/src/index.ts", text)
		uris[i] = documentURIFromPath(sources[i])
		keys[i] = lintProgramLexicalPathID(configs[i], f.server.fs)
		f.server.documents[uris[i]] = text
	}

	// Load pkg-0, pkg-1, pkg-2, then touch pkg-0 so pkg-1 is LRU.
	_ = f.load(t, configs[0], sources[0])
	loadWeakRefs := func(idx int) (weak.Pointer[compiler.Program], weak.Pointer[ast.SourceFile]) {
		p := f.load(t, configs[idx], sources[idx])
		cl := p.CommandLine()
		if cl == nil || cl.ConfigFile == nil || cl.ConfigFile.SourceFile == nil {
			t.Fatal("expected parsed tsconfig AST on resident Program")
		}
		return weak.Make(p), weak.Make(cl.ConfigFile.SourceFile)
	}
	weakP1, weakConfigSF1 := loadWeakRefs(1)
	_ = f.load(t, configs[2], sources[2])
	_ = f.load(t, configs[0], sources[0])

	// Loading pkg-3 exceeds cap 3 and evicts LRU pkg-1 with zero disk I/O during eviction.
	_ = f.load(t, configs[3], sources[3])
	if len(f.store.programs) != 3 {
		t.Fatalf("resident count after 4th project = %d, want 3", len(f.store.programs))
	}
	if f.store.programs[keys[1]] != nil || f.store.evictedPrograms[keys[1]] == nil {
		t.Fatal("LRU pkg-1 was not evicted into evictedPrograms")
	}
	if f.store.programs[keys[0]] == nil || f.store.programs[keys[2]] == nil || f.store.programs[keys[3]] == nil {
		t.Fatal("expected pkg-0, pkg-2, pkg-3 to remain resident")
	}

	// Verify eviction itself performs zero Realpath/Stat calls.
	countingFS.realpathCalls.Store(0)
	countingFS.statCalls.Store(0)
	f.store.maxPrograms = 2
	f.store.prune()
	if calls := countingFS.realpathCalls.Load(); calls != 0 {
		t.Fatalf("LRU eviction performed %d Realpath calls, want 0", calls)
	}
	if calls := countingFS.statCalls.Load(); calls != 0 {
		t.Fatalf("LRU eviction performed %d Stat calls, want 0", calls)
	}
	f.store.maxPrograms = 3

	// Verify evicted *compiler.Program is immediately GC-reclaimable while the
	// evicted tab remains open (evictedProgramDeps retains only ParsedCommandLine).
	for range 15 {
		runtime.GC()
		if weakP1.Value() == nil {
			break
		}
	}
	if weakP1.Value() != nil {
		t.Fatal("evictedProgramDeps still retained evicted *compiler.Program")
	}

	// Active borrowed Programs must never be evicted early.
	loader4, loadMeta4, finalize4 := f.store.Request(
		context.Background(),
		uris[4],
		lspConfigTarget(sources[4], f.root, f.server.fs),
	)
	meta4, ok, err := loadMeta4(configs[4])
	if err != nil || !ok {
		t.Fatalf("loadMetadata(pkg-4): ok=%v err=%v", ok, err)
	}
	if _, _, err := loader4(meta4); err != nil {
		t.Fatalf("load(pkg-4): %v", err)
	}
	f.store.prune()
	if f.store.programs[keys[4]] == nil {
		t.Fatal("borrowed pkg-4 was evicted before finalizer completed")
	}
	finalize4()

	// Closing the evicted pkg-1 tab drops evictedProgramDeps and releases its
	// parsed tsconfig *ast.SourceFile for GC.
	delete(f.server.documents, uris[1])
	f.store.DidClose(uris[1])
	if f.store.evictedPrograms[keys[1]] != nil {
		t.Fatal("closing evicted pkg-1 leaked evictedPrograms entry")
	}
	for range 15 {
		runtime.GC()
		if weakConfigSF1.Value() == nil {
			break
		}
	}
	if weakConfigSF1.Value() != nil {
		t.Fatal("closing evicted tab still retained parsed tsconfig *ast.SourceFile")
	}

	// Reopening/reloading an evicted tab transitions it back from evicted to resident.
	for i := range 5 {
		if f.store.evictedPrograms[keys[i]] != nil {
			reloaded := f.load(t, configs[i], sources[i])
			if reloaded == nil || f.store.programs[keys[i]] == nil || f.store.evictedPrograms[keys[i]] != nil {
				t.Fatalf("reloaded pkg-%d did not transition back from evicted to resident", i)
			}
			break
		}
	}
}

func TestLintProgramStoreEvictedBackgroundTabStillInvalidatesOnCrossProjectDependencyEdit(t *testing.T) {
	f := newMultiProjectStoreFixture(t)
	f.store.maxPrograms = 2

	cfgConsumer := f.writeFile(t, "consumer/tsconfig.json", `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler"},"include":["src/**/*.ts"]}`)
	depFile := f.writeFile(t, "dep/src/shared.ts", "export const shared = 'ok';\n")
	cfgDep := f.writeFile(t, "dep/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
	consumerFile := f.writeFile(t, "consumer/src/index.ts", "import { shared } from '../../dep/src/shared';\nexport const out: string = shared;\n")
	cfgOther := f.writeFile(t, "other/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
	otherFile := f.writeFile(t, "other/src/index.ts", "export const other = 1;\n")

	consumerURI := documentURIFromPath(consumerFile)
	depURI := documentURIFromPath(depFile)
	otherURI := documentURIFromPath(otherFile)
	f.server.documents[consumerURI] = "import { shared } from '../../dep/src/shared';\nexport const out: string = shared;\n"
	f.server.documents[depURI] = "export const shared = 'ok';\n"
	f.server.documents[otherURI] = "export const other = 1;\n"

	f.load(t, cfgConsumer, consumerFile)
	f.load(t, cfgDep, depFile)
	f.load(t, cfgOther, otherFile)

	keyConsumer := lintProgramLexicalPathID(cfgConsumer, f.server.fs)
	if f.store.programs[keyConsumer] != nil || f.store.evictedPrograms[keyConsumer] == nil {
		t.Fatal("expected consumer project to be LRU-evicted")
	}

	const changedDep = "export const shared = 123;\n"
	f.server.documents[depURI] = changedDep
	affected := f.store.DidChange(depURI, changedDep)
	if !slices.Contains(affected, consumerURI) {
		t.Fatalf("editing dependency of evicted consumer affected %v, want to include %s", affected, consumerURI)
	}
	if slices.Contains(affected, otherURI) {
		t.Fatalf("editing dep unexpectedly affected unrelated %s", otherURI)
	}
	if f.store.evictedPrograms[keyConsumer] == nil {
		t.Fatal("non-structural content edit unexpectedly dropped evictedPrograms summary")
	}
}

func TestLintProgramStoreNonJSONExtendedTsconfigInvalidates(t *testing.T) {
	for _, evicted := range []bool{false, true} {
		for _, eventKind := range []string{"watched-changed", "did-save"} {
			name := "resident/" + eventKind
			if evicted {
				name = "evicted/" + eventKind
			}
			t.Run(name, func(t *testing.T) {
				f := newMultiProjectStoreFixture(t)
				if evicted {
					f.store.maxPrograms = 1
				}
				basePath := f.writeFile(t, "pkg-a/tsconfig.base.jsonc", `{"compilerOptions":{"noLib":true,"strictNullChecks":false}}`)
				cfgA := f.writeFile(t, "pkg-a/tsconfig.json", `{"extends":"./tsconfig.base.jsonc","include":["src/**/*.ts"]}`)
				const indexText = "export const x: string = null;\n"
				indexA := f.writeFile(t, "pkg-a/src/index.ts", indexText)
				cfgB := f.writeFile(t, "pkg-b/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
				indexB := f.writeFile(t, "pkg-b/src/index.ts", "export const b = 1;\n")

				f.server.documents[documentURIFromPath(indexA)] = indexText
				f.server.documents[documentURIFromPath(indexB)] = "export const b = 1;\n"

				progA1 := f.load(t, cfgA, indexA)
				rootedIndexA := tspath.RootedFilePathFromAbsolute(indexA)
				if diags := progA1.GetSemanticDiagnostics(context.Background(), progA1.GetSourceFile(rootedIndexA)); len(diags) != 0 {
					t.Fatalf("initial diagnostics = %v, want 0", diags)
				}
				_ = f.load(t, cfgB, indexB)

				keyA := lintProgramLexicalPathID(cfgA, f.server.fs)
				if evicted {
					if f.store.programs[keyA] != nil || f.store.evictedPrograms[keyA] == nil {
						t.Fatal("expected pkg-a evicted into evictedPrograms")
					}
				} else if f.store.programs[keyA] == nil {
					t.Fatal("expected pkg-a resident")
				}

				const strictBase = `{"compilerOptions":{"noLib":true,"strictNullChecks":true}}`
				f.writeFile(t, "pkg-a/tsconfig.base.jsonc", strictBase)
				canonicalBase := tspath.NormalizePath(f.server.fs.Realpath(tspath.RootedPathFromAbsolute(basePath)).AsString())
				if canonicalBase == "" {
					canonicalBase = basePath
				}

				if eventKind == "watched-changed" {
					update := f.store.didChangeWatchedFiles([]*lsproto.FileEvent{{
						Uri:  documentURIFromPath(canonicalBase),
						Type: lsproto.FileChangeTypeChanged,
					}})
					if !update.fullRefresh {
						t.Fatal("modifying extended .jsonc config via watched Changed did not trigger fullRefresh")
					}
				} else {
					baseURI := documentURIFromPath(canonicalBase)
					f.server.documents[baseURI] = strictBase
					update := f.store.DidSave(baseURI, true)
					if !update.fullRefresh {
						t.Fatal("saving extended .jsonc config via DidSave did not trigger fullRefresh")
					}
				}
				if len(f.store.programs) != 0 || len(f.store.evictedPrograms) != 0 {
					t.Fatal("extended .jsonc config change retained stale Programs")
				}

				progA2 := f.load(t, cfgA, indexA)
				foundNullError := false
				for _, d := range progA2.GetSemanticDiagnostics(context.Background(), progA2.GetSourceFile(rootedIndexA)) {
					if d.Code() == 2322 {
						foundNullError = true
					}
				}
				if !foundNullError {
					t.Fatal("reloaded pkg-a did not pick up strictNullChecks from updated tsconfig.base.jsonc")
				}
			})
		}
	}
}

func TestLintProgramStoreSymlinkedRootCanonicalDidOpen(t *testing.T) {
	for _, mode := range []string{"resident", "metadata"} {
		t.Run(mode, func(t *testing.T) {
			parent := tspath.NormalizePath(t.TempDir())
			realRoot := tspath.ResolvePath(parent, "real-ws")
			aliasRoot := tspath.ResolvePath(parent, "alias-ws")
			if err := os.MkdirAll(tspath.ResolvePath(realRoot, "src"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(realRoot, aliasRoot); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}

			const indexText = "export const out: string = EXTRA_GLOBAL;\n"
			if err := os.WriteFile(tspath.ResolvePath(realRoot, "tsconfig.json"), []byte(`{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(tspath.ResolvePath(realRoot, "src/index.ts"), []byte(indexText), 0o644); err != nil {
				t.Fatal(err)
			}

			server := newTestServer()
			server.cwd = aliasRoot
			server.fs = bundled.WrapFS(osvfs.FS())
			server.defaultLibraryPath = bundled.LibPath().AsString()
			server.initializeParams = &lsproto.InitializeParams{}
			store := newLintProgramStore(server)
			store.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error {
				return nil
			}
			server.lintPrograms = store

			aliasConfig := tspath.ResolvePath(aliasRoot, "tsconfig.json")
			aliasIndex := tspath.ResolvePath(aliasRoot, "src/index.ts")
			aliasIndexURI := documentURIFromPath(aliasIndex)
			server.documents[aliasIndexURI] = indexText

			loadMetadataOnly := func() *lintProjectMetadata {
				t.Helper()
				_, loadMeta, finalize := store.Request(
					context.Background(),
					aliasIndexURI,
					lspConfigTarget(aliasIndex, aliasRoot, server.fs),
				)
				defer finalize()
				meta, ok, err := loadMeta(aliasConfig)
				if err != nil || !ok {
					t.Fatalf("loadMetadata: ok=%v err=%v", ok, err)
				}
				return meta
			}
			loadProgram := func() *compiler.Program {
				t.Helper()
				loader, loadMeta, finalize := store.Request(
					context.Background(),
					aliasIndexURI,
					lspConfigTarget(aliasIndex, aliasRoot, server.fs),
				)
				defer finalize()
				meta, ok, err := loadMeta(aliasConfig)
				if err != nil || !ok {
					t.Fatalf("loadMetadata: ok=%v err=%v", ok, err)
				}
				prog, sf, err := loader(meta)
				if err != nil || sf == nil {
					t.Fatalf("load: sf=%v err=%v", sf, err)
				}
				return prog
			}

			if mode == "metadata" {
				otherURI := documentURIFromPath(tspath.ResolvePath(aliasRoot, "other.ts"))
				store.documentPrograms[otherURI] = lintProgramLexicalPathID(tspath.ResolvePath(aliasRoot, "other/tsconfig.json"), server.fs)
				beforeMeta := loadMetadataOnly()
				if len(store.projectMetadata) == 0 {
					t.Fatal("expected cached projectMetadata before canonical DidOpen")
				}
				realExtra := tspath.ResolvePath(realRoot, "src/extra.d.ts")
				const extraText = "declare const EXTRA_GLOBAL: string;\n"
				if err := os.WriteFile(realExtra, []byte(extraText), 0o644); err != nil {
					t.Fatal(err)
				}
				canonicalExtra := tspath.NormalizePath(server.fs.Realpath(tspath.RootedPathFromAbsolute(realExtra)).AsString())
				if canonicalExtra == "" {
					canonicalExtra = realExtra
				}
				extraURI := documentURIFromPath(canonicalExtra)
				server.documents[extraURI] = extraText
				store.DidOpen(extraURI, extraText, true)
				if len(store.projectMetadata) != 0 {
					t.Fatal("canonical-path DidOpen under symlinked root retained stale projectMetadata")
				}
				afterMeta := loadMetadataOnly()
				if afterMeta == beforeMeta || !afterMeta.Contains(canonicalExtra, canonicalExtra) {
					t.Fatal("refreshed projectMetadata did not include newly opened canonical-path source")
				}
				return
			}

			prog1 := loadProgram()
			rootedAliasIndex := tspath.RootedFilePathFromAbsolute(aliasIndex)
			if diags := prog1.GetSemanticDiagnostics(context.Background(), prog1.GetSourceFile(rootedAliasIndex)); len(diags) == 0 {
				t.Fatal("expected initial unresolved EXTRA_GLOBAL diagnostic")
			}

			realExtra := tspath.ResolvePath(realRoot, "src/extra.d.ts")
			const extraText = "declare const EXTRA_GLOBAL: string;\n"
			if err := os.WriteFile(realExtra, []byte(extraText), 0o644); err != nil {
				t.Fatal(err)
			}
			canonicalExtra := tspath.NormalizePath(server.fs.Realpath(tspath.RootedPathFromAbsolute(realExtra)).AsString())
			if canonicalExtra == "" {
				canonicalExtra = realExtra
			}
			extraURI := documentURIFromPath(canonicalExtra)
			server.documents[extraURI] = extraText
			owners := store.DidOpen(extraURI, extraText, true)
			if !slices.Contains(owners, aliasIndexURI) {
				t.Fatalf("canonical DidOpen owners = %v, want %s", owners, aliasIndexURI)
			}

			key := lintProgramLexicalPathID(aliasConfig, server.fs)
			if store.programs[key] != nil {
				t.Fatal("canonical-path DidOpen under symlinked root did not evict resident Program")
			}
			prog2 := loadProgram()
			if diags := prog2.GetSemanticDiagnostics(context.Background(), prog2.GetSourceFile(rootedAliasIndex)); len(diags) != 0 {
				t.Fatalf("expected 0 diagnostics after canonical-path src/extra.d.ts appeared, got %v", diags)
			}
		})
	}
}

func TestLintProgramStoreEvictedNewFilesOnDidOpen(t *testing.T) {
	scenarios := []string{
		"ambient-include",
		"literal-include",
		"project-reference",
		"missing-dir-failed-lookup",
		"linked-dir-failed-lookup",
	}
	for _, scenario := range scenarios {
		t.Run(scenario, func(t *testing.T) {
			f := newMultiProjectStoreFixture(t)
			f.store.maxPrograms = 1

			var cfgA, indexA, indexAText string
			switch scenario {
			case "ambient-include":
				cfgA = f.writeFile(t, "p0/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
				indexAText = "export const out: string = EXTRA_GLOBAL;\n"
				indexA = f.writeFile(t, "p0/src/index.ts", indexAText)
			case "literal-include":
				cfgA = f.writeFile(t, "p0/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/index.ts","src/env.d.ts"]}`)
				indexAText = "export const out: string = EXTRA_GLOBAL;\n"
				indexA = f.writeFile(t, "p0/src/index.ts", indexAText)
			case "project-reference":
				cfgA = f.writeFile(t, "app/tsconfig.json", `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler"},"include":["src/**/*.ts"],"references":[{"path":"../lib"}]}`)
				f.writeFile(t, "lib/tsconfig.json", `{"compilerOptions":{"noLib":true,"composite":true,"rootDir":"src","outDir":"dist","declaration":true,"module":"esnext","moduleResolution":"bundler"},"include":["src/**/*.ts"]}`)
				f.writeFile(t, "lib/src/index.ts", "export const base = 1;\n")
				indexAText = "import { extra } from '../../lib/dist/extra';\nexport const out: string = extra;\n"
				indexA = f.writeFile(t, "app/src/index.ts", indexAText)
			case "missing-dir-failed-lookup":
				cfgA = f.writeFile(t, "p0/tsconfig.json", `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler"},"files":["src/index.ts"]}`)
				indexAText = "import { dep } from './sub/dep';\nexport const out: string = dep;\n"
				indexA = f.writeFile(t, "p0/src/index.ts", indexAText)
			case "linked-dir-failed-lookup":
				sharedDir := tspath.ResolvePath(f.root, "shared")
				if err := os.MkdirAll(sharedDir, 0o755); err != nil {
					t.Fatal(err)
				}
				cfgA = f.writeFile(t, "app/tsconfig.json", `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler"},"files":["index.ts"]}`)
				indexAText = "import { dep } from './generated/dep';\nexport const out: string = dep;\n"
				indexA = f.writeFile(t, "app/index.ts", indexAText)
				if err := os.Symlink(sharedDir, tspath.ResolvePath(f.root, "app/generated")); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			}
			cfgB := f.writeFile(t, "pkg-b/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
			indexB := f.writeFile(t, "pkg-b/src/index.ts", "export const b = 1;\n")

			indexAURI := documentURIFromPath(indexA)
			indexBURI := documentURIFromPath(indexB)
			f.server.documents[indexAURI] = indexAText
			f.server.documents[indexBURI] = "export const b = 1;\n"

			progA1 := f.load(t, cfgA, indexA)
			rootedIndexA := tspath.RootedFilePathFromAbsolute(indexA)
			if diags := progA1.GetSemanticDiagnostics(context.Background(), progA1.GetSourceFile(rootedIndexA)); len(diags) == 0 {
				t.Fatalf("%s: expected initial unresolved diagnostic before new file appears", scenario)
			}
			progB1 := f.load(t, cfgB, indexB)

			keyA := lintProgramLexicalPathID(cfgA, f.server.fs)
			if f.store.programs[keyA] != nil || f.store.evictedPrograms[keyA] == nil {
				t.Fatalf("%s: expected primary project evicted into evictedPrograms", scenario)
			}

			var newFile, newText string
			switch scenario {
			case "ambient-include":
				newText = "declare const EXTRA_GLOBAL: string;\n"
				newFile = f.writeFile(t, "p0/src/extra.d.ts", newText)
			case "literal-include":
				newText = "declare const EXTRA_GLOBAL: string;\n"
				newFile = f.writeFile(t, "p0/src/env.d.ts", newText)
			case "project-reference":
				newText = "export const extra: string = 'ok';\n"
				newFile = f.writeFile(t, "lib/src/extra.ts", newText)
			case "missing-dir-failed-lookup":
				newText = "export const dep: string = 'ok';\n"
				newFile = f.writeFile(t, "p0/src/sub/dep.ts", newText)
			case "linked-dir-failed-lookup":
				newText = "export const dep: string = 'ok';\n"
				newFile = f.writeFile(t, "shared/dep.ts", newText)
			}
			canonicalNew := tspath.NormalizePath(f.server.fs.Realpath(tspath.RootedPathFromAbsolute(newFile)).AsString())
			if canonicalNew == "" {
				canonicalNew = newFile
			}
			newURI := documentURIFromPath(canonicalNew)
			f.server.documents[newURI] = newText
			affected := f.store.DidOpen(newURI, newText, true)

			if !slices.Contains(affected, indexAURI) {
				t.Fatalf("%s: affectedOwners = %v, want %s", scenario, affected, indexAURI)
			}
			if slices.Contains(affected, indexBURI) {
				t.Fatalf("%s: unrelated pkg-b included in affectedOwners: %v", scenario, affected)
			}
			if f.load(t, cfgB, indexB) != progB1 {
				t.Fatalf("%s: evicted unrelated pkg-b", scenario)
			}

			progA2 := f.load(t, cfgA, indexA)
			if diags := progA2.GetSemanticDiagnostics(context.Background(), progA2.GetSourceFile(rootedIndexA)); len(diags) != 0 {
				t.Fatalf("%s: expected 0 diagnostics after reloading, got %v", scenario, diags)
			}
		})
	}
}

func TestLintProgramStoreMissingNonJSONExtendedTsconfigCreatedInvalidates(t *testing.T) {
	f := newMultiProjectStoreFixture(t)
	cfgA := f.writeFile(t, "pkg-a/tsconfig.json", `{"extends":"./tsconfig.base.jsonc","compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
	const indexText = "export const x: string = null;\n"
	indexA := f.writeFile(t, "pkg-a/src/index.ts", indexText)
	f.server.documents[documentURIFromPath(indexA)] = indexText

	progA1 := f.load(t, cfgA, indexA)
	rootedIndexA := tspath.RootedFilePathFromAbsolute(indexA)
	foundInitialNullError := false
	for _, d := range progA1.GetSemanticDiagnostics(context.Background(), progA1.GetSourceFile(rootedIndexA)) {
		if d.Code() == 2322 {
			foundInitialNullError = true
		}
	}
	if !foundInitialNullError {
		t.Fatal("expected initial TS2322 diagnostic before tsconfig.base.jsonc exists")
	}

	basePath := f.writeFile(t, "pkg-a/tsconfig.base.jsonc", `{"compilerOptions":{"strictNullChecks":false}}`)
	canonicalBase := tspath.NormalizePath(f.server.fs.Realpath(tspath.RootedPathFromAbsolute(basePath)).AsString())
	if canonicalBase == "" {
		canonicalBase = basePath
	}
	update := f.store.didChangeWatchedFiles([]*lsproto.FileEvent{{
		Uri:  documentURIFromPath(canonicalBase),
		Type: lsproto.FileChangeTypeCreated,
	}})
	if !update.fullRefresh {
		t.Fatal("creating previously missing extended .jsonc config did not trigger fullRefresh")
	}
	if len(f.store.programs) != 0 {
		t.Fatal("creating previously missing extended .jsonc config retained stale Programs")
	}

	progA2 := f.load(t, cfgA, indexA)
	if diags := progA2.GetSemanticDiagnostics(context.Background(), progA2.GetSourceFile(rootedIndexA)); len(diags) != 0 {
		t.Fatalf("expected 0 diagnostics after creating tsconfig.base.jsonc with strictNullChecks=false, got %v", diags)
	}
}

func TestLintProgramStoreOpenSymlinkDepAndNonScriptEditsInvalidate(t *testing.T) {
	for _, eventKind := range []string{"watched-changed", "did-change", "did-save"} {
		t.Run("open-node-modules-symlink/"+eventKind, func(t *testing.T) {
			f := newMultiProjectStoreFixture(t)
			const pkgJSON = `{"name":"my-pkg","types":"./index.d.ts"}`
			const v1Types = "export declare const value: string;\n"
			const v2Types = "export declare const value: number;\n"
			v1Dir := tspath.ResolvePath(f.root, "packages/my-pkg-v1")
			v2Dir := tspath.ResolvePath(f.root, "packages/my-pkg-v2")
			f.writeFile(t, "packages/my-pkg-v1/package.json", pkgJSON)
			f.writeFile(t, "packages/my-pkg-v1/index.d.ts", v1Types)
			f.writeFile(t, "packages/my-pkg-v2/package.json", pkgJSON)
			f.writeFile(t, "packages/my-pkg-v2/index.d.ts", v2Types)

			const indexText = "import { value } from 'my-pkg';\nexport const out: string = value;\n"
			cfgA := f.writeFile(t, "app/tsconfig.json", `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler"},"files":["index.ts"]}`)
			indexA := f.writeFile(t, "app/index.ts", indexText)
			nodeModulesDir := tspath.ResolvePath(f.root, "app/node_modules")
			if err := os.MkdirAll(nodeModulesDir, 0o755); err != nil {
				t.Fatal(err)
			}
			linkDir := tspath.ResolvePath(nodeModulesDir, "my-pkg")
			if err := os.Symlink(v1Dir, linkDir); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			openDepPath := tspath.ResolvePath(linkDir, "index.d.ts")
			openDepURI := documentURIFromPath(openDepPath)

			cfgB := f.writeFile(t, "pkg-b/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
			indexB := f.writeFile(t, "pkg-b/src/index.ts", "export const b = 1;\n")

			indexAURI := documentURIFromPath(indexA)
			indexBURI := documentURIFromPath(indexB)
			f.server.documents[indexAURI] = indexText
			f.server.documents[openDepURI] = v1Types
			f.server.documents[indexBURI] = "export const b = 1;\n"

			_ = f.load(t, cfgA, indexA)
			progB1 := f.load(t, cfgB, indexB)

			// Redirect app/node_modules/my-pkg -> v2 while index.d.ts stays open.
			if err := os.Remove(linkDir); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(v2Dir, linkDir); err != nil {
				t.Fatal(err)
			}
			f.server.documents[openDepURI] = v2Types

			var affected []lsproto.DocumentUri
			switch eventKind {
			case "watched-changed":
				update := f.store.didChangeWatchedFiles([]*lsproto.FileEvent{{
					Uri:  openDepURI,
					Type: lsproto.FileChangeTypeChanged,
				}})
				affected = update.affectedOwners
			case "did-change":
				affected = f.store.DidChange(openDepURI, v2Types)
			case "did-save":
				update := f.store.DidSave(openDepURI, true)
				affected = update.affectedOwners
			}

			keyA := lintProgramLexicalPathID(cfgA, f.server.fs)
			if f.store.programs[keyA] != nil {
				t.Fatalf("%s: open redirected node_modules symlink did not evict resident app", eventKind)
			}
			if !slices.Contains(affected, indexAURI) {
				t.Fatalf("%s: affectedOwners = %v, want %s", eventKind, affected, indexAURI)
			}
			if slices.Contains(affected, indexBURI) {
				t.Fatalf("%s: unrelated pkg-b included in affectedOwners: %v", eventKind, affected)
			}
			if f.load(t, cfgB, indexB) != progB1 {
				t.Fatalf("%s: evicted unrelated pkg-b", eventKind)
			}

			progA2 := f.load(t, cfgA, indexA)
			rootedIndexA := tspath.RootedFilePathFromAbsolute(indexA)
			foundMismatch := false
			for _, d := range progA2.GetSemanticDiagnostics(context.Background(), progA2.GetSourceFile(rootedIndexA)) {
				if d.Code() == 2322 {
					foundMismatch = true
				}
			}
			if !foundMismatch {
				t.Fatalf("%s: reloaded app did not observe v2 types after open symlink redirect", eventKind)
			}
		})
	}

	for _, eventKind := range []string{"did-change", "did-save"} {
		t.Run("open-non-script/"+eventKind, func(t *testing.T) {
			f := newMultiProjectStoreFixture(t)
			f.writeFile(t, "pkg-a/node_modules/mapper/package.json", `{"name":"mapper","typescript":{"contentMapper":{"exec":["mapper"]}}}`)
			cfgA := f.writeFile(t, "pkg-a/tsconfig.json", `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler"},"contentMappers":[{"package":"mapper","extensions":[".toml"]}],"include":["src/**/*"]}`)
			existingToml := f.writeFile(t, "pkg-a/src/existing.toml", "name = 'v1'\n")
			indexA := f.writeFile(t, "pkg-a/src/index.ts", "export const a = 1;\n")

			indexAURI := documentURIFromPath(indexA)
			tomlURI := documentURIFromPath(existingToml)
			f.server.documents[indexAURI] = "export const a = 1;\n"
			f.server.documents[tomlURI] = "name = 'v1'\n"

			_ = f.load(t, cfgA, indexA)

			const updatedToml = "name = 'v2'\n"
			f.server.documents[tomlURI] = updatedToml
			if eventKind == "did-change" {
				f.store.DidChange(tomlURI, updatedToml)
			} else {
				update := f.store.DidSave(tomlURI, true)
				if !update.fullRefresh {
					t.Fatal("did-save on non-script .toml file did not trigger fullRefresh")
				}
			}
			if len(f.store.programs) != 0 {
				t.Fatalf("%s: non-script .toml edit retained stale Programs", eventKind)
			}
		})
	}
}

func TestComputeLSPResidentMemoryBudget(t *testing.T) {
	tests := []struct {
		name  string
		limit sysmem.MemoryLimit
		want  int
	}{
		{name: "unknown defaults", limit: sysmem.MemoryLimit{}, want: defaultLSPMemoryBudget},
		{name: "unresolved constraint", limit: sysmem.MemoryLimit{Bytes: 64 * lspMemoryGiB, Known: true, UnresolvedConstraint: true}, want: constrainedLSPMemoryBudget},
		{name: "4 GiB container", limit: sysmem.MemoryLimit{Bytes: 4 * lspMemoryGiB, Known: true}, want: constrainedLSPMemoryBudget},
		{name: "8 GiB laptop", limit: sysmem.MemoryLimit{Bytes: 8 * lspMemoryGiB, Known: true}, want: defaultLSPMemoryBudget},
		{name: "12 GiB interpolated", limit: sysmem.MemoryLimit{Bytes: 12 * lspMemoryGiB, Known: true}, want: (defaultLSPMemoryBudget + standardLSPMemoryBudget) / 2},
		{name: "16 GiB laptop", limit: sysmem.MemoryLimit{Bytes: 16 * lspMemoryGiB, Known: true}, want: standardLSPMemoryBudget},
		{name: "32 GiB workstation", limit: sysmem.MemoryLimit{Bytes: 32 * lspMemoryGiB, Known: true}, want: (standardLSPMemoryBudget + maxLSPMemoryBudget) / 2},
		{name: "48 GiB workstation", limit: sysmem.MemoryLimit{Bytes: 48 * lspMemoryGiB, Known: true}, want: maxLSPMemoryBudget},
		{name: "128 GiB capped", limit: sysmem.MemoryLimit{Bytes: 128 * lspMemoryGiB, Known: true}, want: maxLSPMemoryBudget},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := computeLSPResidentMemoryBudget(tc.limit); got != tc.want {
				t.Fatalf("computeLSPResidentMemoryBudget(%+v) = %d, want %d", tc.limit, got, tc.want)
			}
		})
	}
}

func TestLintProgramStoreMemoryWeightedResidencySmallAndLargeProjects(t *testing.T) {
	t.Run("many small packages stay resident beyond legacy 6-program cap", func(t *testing.T) {
		f := newMultiProjectStoreFixture(t)
		f.store.maxPrograms = defaultMaxResidentPrograms
		f.store.memoryBudget = defaultLSPMemoryBudget

		const numSmall = 10
		configs := make([]string, numSmall)
		sources := make([]string, numSmall)
		for i := range numSmall {
			pkg := "small-" + strconv.Itoa(i)
			configs[i] = f.writeFile(t, pkg+"/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
			text := "export const v = " + strconv.Itoa(i) + ";\n"
			sources[i] = f.writeFile(t, pkg+"/src/index.ts", text)
			f.server.documents[documentURIFromPath(sources[i])] = text
		}

		loaded := make([]*compiler.Program, numSmall)
		for i := range numSmall {
			loaded[i] = f.load(t, configs[i], sources[i])
		}
		if len(f.store.programs) != numSmall {
			t.Fatalf("resident small packages = %d, want all %d retained within budget %d", len(f.store.programs), numSmall, f.store.memoryBudget)
		}
		if len(f.store.evictedPrograms) != 0 {
			t.Fatalf("unexpected evictions for small packages: %d", len(f.store.evictedPrograms))
		}
		// Revisiting the oldest package hits the resident Program without rebuild.
		if again := f.load(t, configs[0], sources[0]); again != loaded[0] {
			t.Fatal("small-0 was rebuilt despite fitting inside memory-weighted budget")
		}
	})

	t.Run("large projects respect memory budget with 2-program residency floor", func(t *testing.T) {
		f := newMultiProjectStoreFixture(t)
		f.store.maxPrograms = defaultMaxResidentPrograms
		// Each project below has 10 non-lib files (weight = 150 + 10 = 160).
		// Budget 300 is exceeded by 2 projects (320), so the floor of 2 keeps
		// the 2 MRU projects resident and evicts older projects into evictedPrograms.
		f.store.memoryBudget = 300

		const numLarge = 4
		configs := make([]string, numLarge)
		sources := make([]string, numLarge)
		keys := make([]lintProgramKey, numLarge)
		for i := range numLarge {
			pkg := "large-" + strconv.Itoa(i)
			configs[i] = f.writeFile(t, pkg+"/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
			for j := range 9 {
				f.writeFile(t, pkg+"/src/mod"+strconv.Itoa(j)+".ts", "export const m = "+strconv.Itoa(j)+";\n")
			}
			text := "export const idx = " + strconv.Itoa(i) + ";\n"
			sources[i] = f.writeFile(t, pkg+"/src/index.ts", text)
			keys[i] = lintProgramLexicalPathID(configs[i], f.server.fs)
			f.server.documents[documentURIFromPath(sources[i])] = text
		}

		for i := range numLarge {
			_ = f.load(t, configs[i], sources[i])
		}
		if len(f.store.programs) != minResidentPrograms {
			t.Fatalf("resident large projects = %d, want floor %d", len(f.store.programs), minResidentPrograms)
		}
		if f.store.programs[keys[2]] == nil || f.store.programs[keys[3]] == nil {
			t.Fatal("expected the 2 MRU large projects (large-2, large-3) to remain resident")
		}
		if f.store.evictedPrograms[keys[0]] == nil || f.store.evictedPrograms[keys[1]] == nil {
			t.Fatal("expected LRU large-0 and large-1 to transition to evictedPrograms")
		}
	})

	t.Run("heavy cold project ages out without evicting small packages that fit", func(t *testing.T) {
		f := newMultiProjectStoreFixture(t)
		f.store.maxPrograms = defaultMaxResidentPrograms
		// s-0 has 1 file (weight 151), s-1 and s-2 have 50 files each (weight 200),
		// heavy has 250 files (weight 400). Budget 760 holds [s-1, heavy, s-0]
		// (200 + 400 + 151 = 751 <= 760), then loading s-2 pushes heavy to slot 3
		// where 200 + 200 + 400 = 800 > 760 evicts heavy while keeping s-0
		// (200 + 200 + 151 = 551 <= 760).
		f.store.memoryBudget = 760

		makeProject := func(name string, fileCount int) (string, string, lintProgramKey) {
			cfg := f.writeFile(t, name+"/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
			for j := range fileCount - 1 {
				f.writeFile(t, name+"/src/f"+strconv.Itoa(j)+".ts", "export const f = "+strconv.Itoa(j)+";\n")
			}
			text := "export const main = 1;\n"
			src := f.writeFile(t, name+"/src/index.ts", text)
			f.server.documents[documentURIFromPath(src)] = text
			return cfg, src, lintProgramLexicalPathID(cfg, f.server.fs)
		}

		s0Cfg, s0Src, s0Key := makeProject("s-0", 1)
		s1Cfg, s1Src, s1Key := makeProject("s-1", 50)
		s2Cfg, s2Src, s2Key := makeProject("s-2", 50)
		heavyCfg, heavySrc, heavyKey := makeProject("heavy", 250)

		_ = f.load(t, s0Cfg, s0Src)
		_ = f.load(t, heavyCfg, heavySrc)
		_ = f.load(t, s1Cfg, s1Src)
		if len(f.store.programs) != 3 {
			t.Fatalf("expected [s-1, heavy, s-0] all resident before s-2, got %d", len(f.store.programs))
		}

		_ = f.load(t, s2Cfg, s2Src)

		if f.store.programs[heavyKey] != nil || f.store.evictedPrograms[heavyKey] == nil {
			t.Fatal("expected cold heavy project to be evicted past the 2-program floor")
		}
		for name, key := range map[string]lintProgramKey{"s-0": s0Key, "s-1": s1Key, "s-2": s2Key} {
			if f.store.programs[key] == nil {
				t.Fatalf("small project %s was evicted despite fitting inside remaining budget", name)
			}
		}
	})
}

func TestLintProgramStoreScopedWatchedFilesInvalidation(t *testing.T) {
	f := newMultiProjectStoreFixture(t)

	// Enable default bundled lib (no noLib) so ParseCache bundled-lib retention is exercised.
	cfgA := f.writeFile(t, "pkg-a/tsconfig.json", `{"compilerOptions":{"target":"es5"},"include":["src/**/*.ts"]}`)
	helperA := f.writeFile(t, "pkg-a/src/helper.ts", "export const helper = 'ok';\n")
	indexA := f.writeFile(t, "pkg-a/src/index.ts", "import { helper } from './helper';\nexport const out: string = helper;\n")

	cfgB := f.writeFile(t, "pkg-b/tsconfig.json", `{"compilerOptions":{"target":"es5"},"include":["src/**/*.ts"]}`)
	indexB := f.writeFile(t, "pkg-b/src/index.ts", "export const b: number = 1;\n")

	uriA := documentURIFromPath(indexA)
	uriB := documentURIFromPath(indexB)
	f.server.documents[uriA] = "import { helper } from './helper';\nexport const out: string = helper;\n"
	f.server.documents[uriB] = "export const b: number = 1;\n"

	progA1 := f.load(t, cfgA, indexA)
	progB1 := f.load(t, cfgB, indexB)

	var bundledLibSF *ast.SourceFile
	for _, sf := range progA1.GetSourceFiles() {
		if bundled.IsBundled(sf.FileName().AsString()) {
			bundledLibSF = sf
			break
		}
	}
	if bundledLibSF == nil {
		t.Fatal("expected at least one bundled lib SourceFile in pkg-a Program")
	}

	keyA := lintProgramLexicalPathID(cfgA, f.server.fs)
	keyB := lintProgramLexicalPathID(cfgB, f.server.fs)

	// 1. Unrelated non-script files (README.md, dist/app.css, dist/bundle.map)
	// across Changed, Created, and Deleted must leave both Programs resident.
	readmePath := f.writeFile(t, "README.md", "# Docs\n")
	cssPath := f.writeFile(t, "dist/app.css", "body {}\n")
	mapPath := tspath.ResolvePath(f.root, "dist/bundle.map")
	for _, ev := range []*lsproto.FileEvent{
		{Uri: documentURIFromPath(readmePath), Type: lsproto.FileChangeTypeChanged},
		{Uri: documentURIFromPath(cssPath), Type: lsproto.FileChangeTypeCreated},
		{Uri: documentURIFromPath(mapPath), Type: lsproto.FileChangeTypeDeleted},
	} {
		update := f.store.didChangeWatchedFiles([]*lsproto.FileEvent{ev})
		if update.needsRefresh() {
			t.Fatalf("unrelated event %+v unexpectedly requested refresh: %+v", ev, update)
		}
		if f.store.programs[keyA] == nil || f.store.programs[keyA].program != progA1 {
			t.Fatalf("unrelated event %+v evicted pkg-a", ev)
		}
		if f.store.programs[keyB] == nil || f.store.programs[keyB].program != progB1 {
			t.Fatalf("unrelated event %+v evicted pkg-b", ev)
		}
	}

	// 2. Unrelated non-open script (dist/bundle.js) Changed/Deleted leaves both Programs resident.
	distJS := f.writeFile(t, "dist/bundle.js", "console.log(1);\n")
	for _, changeType := range []lsproto.FileChangeType{lsproto.FileChangeTypeChanged, lsproto.FileChangeTypeDeleted} {
		update := f.store.didChangeWatchedFiles([]*lsproto.FileEvent{{
			Uri:  documentURIFromPath(distJS),
			Type: changeType,
		}})
		if update.needsRefresh() {
			t.Fatalf("unrelated dist/bundle.js (%v) unexpectedly requested refresh: %+v", changeType, update)
		}
		if f.store.programs[keyA].program != progA1 || f.store.programs[keyB].program != progB1 {
			t.Fatalf("unrelated dist/bundle.js (%v) evicted resident Programs", changeType)
		}
	}

	// 3. Non-open script inside pkg-a (pkg-a/src/helper.ts) Changed evicts ONLY pkg-a
	// while keeping pkg-b resident and bundled lib ASTs warm in ParseCache.
	f.writeFile(t, "pkg-a/src/helper.ts", "export const helper = 42;\n")
	update := f.store.didChangeWatchedFiles([]*lsproto.FileEvent{{
		Uri:  documentURIFromPath(helperA),
		Type: lsproto.FileChangeTypeChanged,
	}})
	if update.fullRefresh {
		t.Fatal("scoped non-open script change in pkg-a triggered fullRefresh")
	}
	if !slices.Contains(update.affectedOwners, uriA) || slices.Contains(update.affectedOwners, uriB) {
		t.Fatalf("affectedOwners = %v, want only [%s]", update.affectedOwners, uriA)
	}
	if f.store.programs[keyA] != nil {
		t.Fatal("pkg-a was not evicted after pkg-a/src/helper.ts changed")
	}
	if f.store.programs[keyB] == nil || f.store.programs[keyB].program != progB1 {
		t.Fatal("unrelated pkg-b was evicted by pkg-a/src/helper.ts change")
	}

	// Rebuilding pkg-a observes the new helper type and reuses the bundled lib AST from ParseCache.
	progA2 := f.load(t, cfgA, indexA)
	if progA2 == progA1 {
		t.Fatal("pkg-a was not rebuilt")
	}
	if reusedLib := progA2.GetSourceFileByPath(bundledLibSF.PathKey()); reusedLib != bundledLibSF {
		t.Fatal("rebuilt pkg-a did not reuse bundled lib AST from ParseCache")
	}

	// 4. Config/manifest changes (package.json, tsconfig.json, rslint.config.mjs, .gitignore)
	// trigger full invalidation while keeping bundled lib ASTs warm in ParseCache.
	for _, rel := range []string{"package.json", "pkg-a/tsconfig.json", "rslint.config.mjs", ".gitignore"} {
		_ = f.load(t, cfgA, indexA)
		_ = f.load(t, cfgB, indexB)
		cfgUpdate := f.store.didChangeWatchedFiles([]*lsproto.FileEvent{{
			Uri:  documentURIFromPath(tspath.ResolvePath(f.root, rel)),
			Type: lsproto.FileChangeTypeChanged,
		}})
		if !cfgUpdate.fullRefresh {
			t.Fatalf("config/manifest event %q did not trigger fullRefresh", rel)
		}
		if len(f.store.programs) != 0 {
			t.Fatalf("config/manifest event %q retained stale Programs", rel)
		}
		rebuilt := f.load(t, cfgA, indexA)
		if reusedLib := rebuilt.GetSourceFileByPath(bundledLibSF.PathKey()); reusedLib != bundledLibSF {
			t.Fatalf("bundled lib AST was evicted from ParseCache by %q invalidation", rel)
		}
	}

	// 5. Directory Created and script Created trigger full invalidation accurately.
	newDir := tspath.ResolvePath(f.root, "packages/new-dir")
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if dirUpdate := f.store.didChangeWatchedFiles([]*lsproto.FileEvent{{
		Uri:  documentURIFromPath(newDir),
		Type: lsproto.FileChangeTypeCreated,
	}}); !dirUpdate.fullRefresh {
		t.Fatal("directory Created event did not trigger fullRefresh")
	}

	_ = f.load(t, cfgA, indexA)
	newScript := f.writeFile(t, "pkg-a/src/new.ts", "export const n = 1;\n")
	if scriptUpdate := f.store.didChangeWatchedFiles([]*lsproto.FileEvent{{
		Uri:  documentURIFromPath(newScript),
		Type: lsproto.FileChangeTypeCreated,
	}}); !scriptUpdate.fullRefresh {
		t.Fatal("script Created event did not trigger fullRefresh")
	}
}

func TestLintProgramStoreDirectoryGroupedAliasedSources(t *testing.T) {
	f := newMultiProjectStoreFixture(t)

	// External targets for a symlinked directory and an individual file symlink.
	extDir := tspath.ResolvePath(f.root, "external/pkg")
	for i := range 8 {
		f.writeFile(t, "external/pkg/ext"+strconv.Itoa(i)+".ts", "export const e"+strconv.Itoa(i)+" = "+strconv.Itoa(i)+";\n")
	}
	extSingle := f.writeFile(t, "external/single.d.ts", "export declare const linkedSingle: string;\n")

	// Project with bundled default libs + 20 regular files in one directory +
	// 1 file symlink inside that same directory + 1 symlinked directory.
	cfgPath := f.writeFile(t, "app/tsconfig.json", `{"compilerOptions":{"target":"es5","module":"esnext","moduleResolution":"bundler"},"include":["src/**/*.ts"]}`)
	var imports strings.Builder
	for i := range 20 {
		name := "reg" + strconv.Itoa(i)
		f.writeFile(t, "app/src/many/"+name+".ts", "export const "+name+" = "+strconv.Itoa(i)+";\n")
		imports.WriteString("import { " + name + " } from './many/" + name + "';\n")
	}
	for i := range 8 {
		name := "ext" + strconv.Itoa(i)
		imports.WriteString("import { e" + strconv.Itoa(i) + " } from './linked/" + name + "';\n")
	}
	imports.WriteString("import { linkedSingle } from './many/file_link';\n")
	imports.WriteString("export const summary = [reg0, e0, linkedSingle];\n")

	indexPath := f.writeFile(t, "app/src/index.ts", imports.String())
	if err := os.Symlink(extDir, tspath.ResolvePath(f.root, "app/src/linked")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := os.Symlink(extSingle, tspath.ResolvePath(f.root, "app/src/many/file_link.d.ts")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	f.server.documents[documentURIFromPath(indexPath)] = imports.String()
	_ = f.load(t, cfgPath, indexPath)

	key := lintProgramLexicalPathID(cfgPath, f.server.fs)
	state := f.store.programs[key]
	if state == nil {
		t.Fatal("expected app Program resident")
	}

	// Re-run recordAliasedSources against an uncached counting FS to assert
	// directory-grouped Realpath behavior (skips bundled libs and non-symlink files).
	countingFS := &statAndRealpathCountingFS{FS: f.server.fs}
	state.recordAliasedSources(countingFS, countingFS)

	totalSources := len(state.program.GetSourceFiles())
	realpaths := countingFS.realpathCalls.Load()
	// 3 unique project dirs (app/src, app/src/many, app/src/linked) + 1 individual file symlink = ~4 calls,
	// vastly below totalSources (30+ including bundled libs + 20 regular + 8 linked files).
	if realpaths >= 10 {
		t.Fatalf("directory-grouped recordAliasedSources made %d Realpath calls for %d source files, expected < 10", realpaths, totalSources)
	}

	// Individual file symlink target MUST be tracked in aliasedSourceKeys & aliasedPhysicalKeys.
	canonSingle := tspath.NormalizePath(f.server.fs.Realpath(tspath.RootedPathFromAbsolute(extSingle)).AsString())
	canonSingleKey := lintProgramLexicalPathID(canonSingle, f.server.fs)
	if _, ok := state.aliasedPhysicalKeys[canonSingleKey]; !ok {
		t.Fatalf("individual file symlink target %q missing from aliasedPhysicalKeys", canonSingle)
	}
	lexSingleKey := lintProgramLexicalPathID(tspath.ResolvePath(f.root, "app/src/many/file_link.d.ts"), f.server.fs)
	if got := state.aliasedSourceKeys[lexSingleKey]; got != canonSingleKey {
		t.Fatalf("aliasedSourceKeys[%q] = %q, want %q", lexSingleKey, got, canonSingleKey)
	}

	// Symlinked directory targets MUST all be tracked.
	for i := range 8 {
		extFile := tspath.ResolvePath(extDir, "ext"+strconv.Itoa(i)+".ts")
		canonExt := tspath.NormalizePath(f.server.fs.Realpath(tspath.RootedPathFromAbsolute(extFile)).AsString())
		canonExtKey := lintProgramLexicalPathID(canonExt, f.server.fs)
		if _, ok := state.aliasedPhysicalKeys[canonExtKey]; !ok {
			t.Fatalf("symlinked dir file %q missing from aliasedPhysicalKeys", canonExt)
		}
	}

	// Regular non-symlink files in app/src/many MUST NOT be marked aliased.
	reg0Key := lintProgramLexicalPathID(tspath.ResolvePath(f.root, "app/src/many/reg0.ts"), f.server.fs)
	if _, aliased := state.aliasedSourceKeys[reg0Key]; aliased {
		t.Fatalf("regular file %q was unexpectedly marked aliased", reg0Key)
	}
}

func TestLintProgramStoreWatchedSiblingNonScriptFileInListedDirInvalidates(t *testing.T) {
	// Mirrors node/file-extension-in-import: helper.js exists and linting
	// enumerates its directory; creating or deleting sibling helper.css must
	// invalidate the affected project (both resident and evicted) without
	// disrupting unrelated projects.
	for _, evicted := range []bool{false, true} {
		name := "resident"
		if evicted {
			name = "evicted"
		}
		t.Run(name, func(t *testing.T) {
			f := newMultiProjectStoreFixture(t)
			s := f.server
			s.initialized = true
			s.backgroundCtx = context.Background()
			s.outgoingQueue = make(chan *lsproto.Message, 64)
			if evicted {
				f.store.maxPrograms = 1
			}

			const indexText = "import './helper.js';\n"
			cfgA := f.writeFile(t, "pkg-a/tsconfig.json", `{"compilerOptions":{"noLib":true,"allowJs":true,"module":"esnext","moduleResolution":"bundler"},"files":["src/index.js","src/helper.js"]}`)
			f.writeFile(t, "pkg-a/src/helper.js", "export const x = 1;\n")
			indexA := f.writeFile(t, "pkg-a/src/index.js", indexText)

			cfgB := f.writeFile(t, "pkg-b/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
			indexB := f.writeFile(t, "pkg-b/src/index.ts", "export const b = 1;\n")

			uriA := documentURIFromPath(indexA)
			uriB := documentURIFromPath(indexB)
			s.documents[uriA] = indexText
			s.documents[uriB] = "export const b = 1;\n"

			installJSConfigsForTest(s, map[string]config.RslintConfig{
				s.cwd: {
					{
						Files:           []string{"pkg-a/**/*.js"},
						Plugins:         []string{"node"},
						LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./pkg-a/tsconfig.json"}}},
						Rules:           config.Rules{"node/file-extension-in-import": []any{"error", "never"}},
					},
					{
						Files:           []string{"pkg-b/**/*.ts"},
						LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./pkg-b/tsconfig.json"}}},
						Rules:           config.Rules{"no-debugger": "error"},
					},
				},
			})
			select {
			case <-s.refreshCh:
			default:
			}

			// Initial lint: only helper.js exists -> node/file-extension-in-import
			// flags ".js" as unnecessary and lists pkg-a/src via GetAccessibleEntries.
			// Because tsconfig uses explicit "files", the first lint registers the
			// lazy directory watcher for pkg-a/src (dropping the uncovered Program);
			// the second lint observes full coverage and retains pkg-a with
			// pkg-a/src recorded in seenDirs.
			if err := s.pushDiagnostics(context.Background(), uriA); err != nil {
				t.Fatalf("initial pushDiagnostics(pkg-a): %v", err)
			}
			if err := s.pushDiagnostics(context.Background(), uriA); err != nil {
				t.Fatalf("second pushDiagnostics(pkg-a): %v", err)
			}
			if len(s.diagnostics[uriA]) != 1 || s.diagnostics[uriA][0].RuleName != "node/file-extension-in-import" {
				t.Fatalf("initial pkg-a diagnostics = %+v, want 1 node/file-extension-in-import", s.diagnostics[uriA])
			}
			if len(s.diagnostics[uriA][0].Fixes()) != 1 {
				t.Fatalf("initial pkg-a fixes = %+v, want 1 fix removing .js when helper.js is unique", s.diagnostics[uriA][0].Fixes())
			}
			if err := s.pushDiagnostics(context.Background(), uriB); err != nil {
				t.Fatalf("initial pushDiagnostics(pkg-b): %v", err)
			}

			keyA := lintProgramLexicalPathID(cfgA, s.fs)
			keyB := lintProgramLexicalPathID(cfgB, s.fs)
			progB1 := f.store.programs[keyB].program
			if evicted {
				if f.store.programs[keyA] != nil || f.store.evictedPrograms[keyA] == nil {
					t.Fatal("expected pkg-a evicted into evictedPrograms")
				}
			} else if f.store.programs[keyA] == nil {
				t.Fatal("expected pkg-a resident")
			}

			// Creating sibling non-script helper.css makes the stem ambiguous so
			// node/file-extension-in-import suppresses its autofix; watched Created
			// must invalidate pkg-a while keeping unrelated pkg-b resident.
			cssPath := f.writeFile(t, "pkg-a/src/helper.css", "body {}\n")
			genA := s.docGeneration[uriA]
			genB := s.docGeneration[uriB]
			if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
				Changes: []*lsproto.FileEvent{{
					Uri:  documentURIFromPath(cssPath),
					Type: lsproto.FileChangeTypeCreated,
				}},
			}); err != nil {
				t.Fatalf("handleDidChangeWatchedFiles(Created helper.css): %v", err)
			}
			if s.docGeneration[uriA] == genA {
				t.Fatal("creating sibling helper.css did not invalidate pkg-a/src/index.js")
			}
			if f.store.programs[keyA] != nil {
				t.Fatal("creating sibling helper.css did not evict resident pkg-a")
			}
			if s.docGeneration[uriB] != genB || f.store.programs[keyB] == nil || f.store.programs[keyB].program != progB1 {
				t.Fatal("creating pkg-a/src/helper.css disrupted unrelated pkg-b")
			}

			if err := s.pushDiagnostics(context.Background(), uriA); err != nil {
				t.Fatalf("refreshed pushDiagnostics(pkg-a): %v", err)
			}
			if len(s.diagnostics[uriA]) != 1 || len(s.diagnostics[uriA][0].Fixes()) != 0 {
				t.Fatalf("expected autofix suppressed after helper.css appeared, got diagnostics=%+v fixes=%+v", s.diagnostics[uriA], s.diagnostics[uriA][0].Fixes())
			}

			// Deleting sibling helper.css restores the autofix.
			if evicted {
				if err := s.pushDiagnostics(context.Background(), uriB); err != nil {
					t.Fatal(err)
				}
				progB1 = f.store.programs[keyB].program
			}
			if err := os.Remove(cssPath); err != nil {
				t.Fatal(err)
			}
			genA = s.docGeneration[uriA]
			genB = s.docGeneration[uriB]
			if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
				Changes: []*lsproto.FileEvent{{
					Uri:  documentURIFromPath(cssPath),
					Type: lsproto.FileChangeTypeDeleted,
				}},
			}); err != nil {
				t.Fatalf("handleDidChangeWatchedFiles(Deleted helper.css): %v", err)
			}
			if s.docGeneration[uriA] == genA {
				t.Fatal("deleting sibling helper.css did not invalidate pkg-a/src/index.js")
			}
			if s.docGeneration[uriB] != genB || f.store.programs[keyB] == nil || f.store.programs[keyB].program != progB1 {
				t.Fatal("deleting pkg-a/src/helper.css disrupted unrelated pkg-b")
			}
			if err := s.pushDiagnostics(context.Background(), uriA); err != nil {
				t.Fatalf("post-delete pushDiagnostics(pkg-a): %v", err)
			}
			if len(s.diagnostics[uriA]) != 1 || s.diagnostics[uriA][0].RuleName != "node/file-extension-in-import" || len(s.diagnostics[uriA][0].Fixes()) != 1 {
				t.Fatalf("expected autofix restored after helper.css deleted, got diagnostics=%+v", s.diagnostics[uriA])
			}
		})
	}
}

func TestLintProgramStoreWatchedExtensionlessExtendedTsconfigInvalidates(t *testing.T) {
	for _, evicted := range []bool{false, true} {
		name := "resident"
		if evicted {
			name = "evicted"
		}
		t.Run(name, func(t *testing.T) {
			f := newMultiProjectStoreFixture(t)
			if evicted {
				f.store.maxPrograms = 1
			}
			basePath := f.writeFile(t, "pkg-a/tsconfig.base", `{"compilerOptions":{"noLib":true,"strictNullChecks":false}}`)
			cfgA := f.writeFile(t, "pkg-a/tsconfig.json", `{"extends":"./tsconfig.base","include":["src/**/*.ts"]}`)
			const indexText = "export const x: string = null;\n"
			indexA := f.writeFile(t, "pkg-a/src/index.ts", indexText)

			cfgB := f.writeFile(t, "pkg-b/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
			indexB := f.writeFile(t, "pkg-b/src/index.ts", "export const b = 1;\n")

			uriA := documentURIFromPath(indexA)
			uriB := documentURIFromPath(indexB)
			f.server.documents[uriA] = indexText
			f.server.documents[uriB] = "export const b = 1;\n"

			progA1 := f.load(t, cfgA, indexA)
			rootedIndexA := tspath.RootedFilePathFromAbsolute(indexA)
			if diags := progA1.GetSemanticDiagnostics(context.Background(), progA1.GetSourceFile(rootedIndexA)); len(diags) != 0 {
				t.Fatalf("initial diagnostics = %v, want 0", diags)
			}
			progB1 := f.load(t, cfgB, indexB)

			keyA := lintProgramLexicalPathID(cfgA, f.server.fs)
			keyB := lintProgramLexicalPathID(cfgB, f.server.fs)
			if evicted {
				if f.store.programs[keyA] != nil || f.store.evictedPrograms[keyA] == nil {
					t.Fatal("expected pkg-a evicted into evictedPrograms")
				}
			} else if f.store.programs[keyA] == nil {
				t.Fatal("expected pkg-a resident")
			}

			// Modify extensionless ./tsconfig.base and send Changed at canonical path.
			f.writeFile(t, "pkg-a/tsconfig.base", `{"compilerOptions":{"noLib":true,"strictNullChecks":true}}`)
			canonicalBase := tspath.NormalizePath(f.server.fs.Realpath(tspath.RootedPathFromAbsolute(basePath)).AsString())
			if canonicalBase == "" {
				canonicalBase = basePath
			}
			update := f.store.didChangeWatchedFiles([]*lsproto.FileEvent{{
				Uri:  documentURIFromPath(canonicalBase),
				Type: lsproto.FileChangeTypeChanged,
			}})
			if !slices.Contains(update.affectedOwners, uriA) {
				t.Fatalf("modifying extensionless tsconfig.base affected %v, want %s", update.affectedOwners, uriA)
			}
			if slices.Contains(update.affectedOwners, uriB) {
				t.Fatalf("modifying pkg-a/tsconfig.base spuriously affected unrelated %s", uriB)
			}
			if f.store.programs[keyA] != nil {
				t.Fatal("modifying extensionless tsconfig.base retained stale pkg-a Program")
			}
			if f.store.programs[keyB] == nil || f.store.programs[keyB].program != progB1 {
				t.Fatal("modifying pkg-a/tsconfig.base evicted unrelated pkg-b")
			}

			progA2 := f.load(t, cfgA, indexA)
			foundNullError := false
			for _, d := range progA2.GetSemanticDiagnostics(context.Background(), progA2.GetSourceFile(rootedIndexA)) {
				if d.Code() == 2322 {
					foundNullError = true
				}
			}
			if !foundNullError {
				t.Fatal("reloaded pkg-a did not pick up strictNullChecks from updated extensionless tsconfig.base")
			}
		})
	}
}

func TestLintProgramStoreWatchedBrokenDeclarationSymlinkNonScriptTargetCreated(t *testing.T) {
	for _, evicted := range []bool{false, true} {
		name := "resident"
		if evicted {
			name = "evicted"
		}
		t.Run(name, func(t *testing.T) {
			f := newMultiProjectStoreFixture(t)
			if evicted {
				f.store.maxPrograms = 1
			}

			sharedDir := tspath.ResolvePath(f.root, "shared")
			if err := os.MkdirAll(sharedDir, 0o755); err != nil {
				t.Fatal(err)
			}
			genDir := tspath.ResolvePath(f.root, "app/generated")
			if err := os.MkdirAll(genDir, 0o755); err != nil {
				t.Fatal(err)
			}
			// Broken declaration symlink targeting a non-script `.generated` path via relative target.
			if err := os.Symlink("../../shared/dep.generated", tspath.ResolvePath(genDir, "dep.d.ts")); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}

			const indexText = "import { value } from './generated/dep';\nexport const out: string = value;\n"
			cfgA := f.writeFile(t, "app/tsconfig.json", `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler"},"files":["index.ts"]}`)
			indexA := f.writeFile(t, "app/index.ts", indexText)

			cfgB := f.writeFile(t, "pkg-b/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
			indexB := f.writeFile(t, "pkg-b/src/index.ts", "export const b = 1;\n")

			uriA := documentURIFromPath(indexA)
			uriB := documentURIFromPath(indexB)
			f.server.documents[uriA] = indexText
			f.server.documents[uriB] = "export const b = 1;\n"

			progA1 := f.load(t, cfgA, indexA)
			rootedIndexA := tspath.RootedFilePathFromAbsolute(indexA)
			if diags := progA1.GetSemanticDiagnostics(context.Background(), progA1.GetSourceFile(rootedIndexA)); len(diags) == 0 {
				t.Fatal("expected initial unresolved module diagnostic while dep.d.ts symlink is broken")
			}
			progB1 := f.load(t, cfgB, indexB)

			keyA := lintProgramLexicalPathID(cfgA, f.server.fs)
			keyB := lintProgramLexicalPathID(cfgB, f.server.fs)
			if evicted {
				if f.store.programs[keyA] != nil || f.store.evictedPrograms[keyA] == nil {
					t.Fatal("expected app evicted into evictedPrograms")
				}
			} else if f.store.programs[keyA] == nil {
				t.Fatal("expected app resident")
			}

			// Create the non-script physical target and send Created for shared/dep.generated.
			targetPath := f.writeFile(t, "shared/dep.generated", "export declare const value: string;\n")
			update := f.store.didChangeWatchedFiles([]*lsproto.FileEvent{{
				Uri:  documentURIFromPath(targetPath),
				Type: lsproto.FileChangeTypeCreated,
			}})
			if !slices.Contains(update.affectedOwners, uriA) && !update.fullRefresh {
				t.Fatalf("creating non-script symlink target shared/dep.generated did not invalidate app: %+v", update)
			}
			if slices.Contains(update.affectedOwners, uriB) {
				t.Fatalf("creating shared/dep.generated spuriously affected unrelated %s", uriB)
			}
			if f.store.programs[keyA] != nil {
				t.Fatal("creating shared/dep.generated retained stale app Program")
			}
			if f.store.programs[keyB] == nil || f.store.programs[keyB].program != progB1 {
				t.Fatal("creating shared/dep.generated disrupted unrelated pkg-b")
			}

			progA2 := f.load(t, cfgA, indexA)
			if diags := progA2.GetSemanticDiagnostics(context.Background(), progA2.GetSourceFile(rootedIndexA)); len(diags) != 0 {
				t.Fatalf("expected 0 semantic diagnostics after shared/dep.generated appeared, got %v", diags)
			}
		})
	}
}

func TestLintProgramStoreWatchedExtendedConfigRechecksCandidateProjectPriority(t *testing.T) {
	// parserOptions.project: ["./app/tsconfig.a.json", "./app/tsconfig.b.json"].
	// When app/index.ts is owned by B while A's extended tsconfig.base initially
	// excludes index.ts (whether A is only in projectMetadata or already resident
	// for another file), updating tsconfig.base to include index.ts must trigger
	// an open-document refresh so index.ts switches from B to A.
	for _, aResident := range []bool{false, true} {
		name := "candidate-metadata-only"
		if aResident {
			name = "candidate-resident"
		}
		t.Run(name, func(t *testing.T) {
			f := newMultiProjectStoreFixture(t)
			s := f.server
			s.initialized = true
			s.backgroundCtx = context.Background()
			s.outgoingQueue = make(chan *lsproto.Message, 64)

			const indexText = "export function f(s: string | null) { return s!; }\n"
			const otherText = "export const other = 1;\n"
			basePath := f.writeFile(t, "app/tsconfig.base", `{"compilerOptions":{"noLib":true,"strictNullChecks":true},"files":["other.ts"]}`)
			cfgA := f.writeFile(t, "app/tsconfig.a.json", `{"extends":"./tsconfig.base"}`)
			cfgB := f.writeFile(t, "app/tsconfig.b.json", `{"compilerOptions":{"noLib":true,"strictNullChecks":false},"files":["index.ts"]}`)
			otherA := f.writeFile(t, "app/other.ts", otherText)
			indexA := f.writeFile(t, "app/index.ts", indexText)

			cfgUnrelated := f.writeFile(t, "pkg-other/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
			indexUnrelated := f.writeFile(t, "pkg-other/src/index.ts", "export const u = 1;\n")

			uriIndex := documentURIFromPath(indexA)
			uriOther := documentURIFromPath(otherA)
			uriUnrelated := documentURIFromPath(indexUnrelated)
			s.documents[uriIndex] = indexText
			s.documents[uriUnrelated] = "export const u = 1;\n"
			if aResident {
				s.documents[uriOther] = otherText
			}

			installJSConfigsForTest(s, map[string]config.RslintConfig{
				s.cwd: {
					{
						Files:           []string{"app/**/*.ts"},
						Plugins:         []string{"@typescript-eslint"},
						LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./app/tsconfig.a.json", "./app/tsconfig.b.json"}}},
						Rules:           config.Rules{"@typescript-eslint/no-unnecessary-type-assertion": "error"},
					},
					{
						Files:           []string{"pkg-other/**/*.ts"},
						LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./pkg-other/tsconfig.json"}}},
						Rules:           config.Rules{"no-debugger": "error"},
					},
				},
			})
			select {
			case <-s.refreshCh:
			default:
			}

			if aResident {
				if err := s.pushDiagnostics(context.Background(), uriOther); err != nil {
					t.Fatalf("initial pushDiagnostics(other.ts): %v", err)
				}
			}
			if err := s.pushDiagnostics(context.Background(), uriIndex); err != nil {
				t.Fatalf("initial pushDiagnostics(index.ts): %v", err)
			}
			if err := s.pushDiagnostics(context.Background(), uriUnrelated); err != nil {
				t.Fatalf("initial pushDiagnostics(pkg-other): %v", err)
			}

			keyA := lintProgramLexicalPathID(cfgA, s.fs)
			keyB := lintProgramLexicalPathID(cfgB, s.fs)
			keyUnrelated := lintProgramLexicalPathID(cfgUnrelated, s.fs)
			progUnrelated1 := f.store.programs[keyUnrelated].program

			if f.store.documentPrograms[uriIndex] != keyB {
				t.Fatalf("initial owner of index.ts = %q, want tsconfig.b.json (%q)", f.store.documentPrograms[uriIndex], keyB)
			}
			if len(s.diagnostics[uriIndex]) != 1 || s.diagnostics[uriIndex][0].RuleName != "@typescript-eslint/no-unnecessary-type-assertion" {
				t.Fatalf("initial index.ts diagnostics under B (strictNullChecks=false) = %+v, want 1 no-unnecessary-type-assertion", s.diagnostics[uriIndex])
			}
			if !aResident && f.store.projectMetadata[cfgA] == nil {
				t.Fatal("expected tsconfig.a.json cached in projectMetadata")
			}

			// Update tsconfig.base to include index.ts and send watched Changed.
			f.writeFile(t, "app/tsconfig.base", `{"compilerOptions":{"noLib":true,"strictNullChecks":true},"files":["other.ts","index.ts"]}`)
			genBefore := s.docGeneration[uriIndex]
			select {
			case <-s.refreshCh:
			default:
			}
			if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
				Changes: []*lsproto.FileEvent{{
					Uri:  documentURIFromPath(basePath),
					Type: lsproto.FileChangeTypeChanged,
				}},
			}); err != nil {
				t.Fatalf("handleDidChangeWatchedFiles(tsconfig.base): %v", err)
			}

			if s.docGeneration[uriIndex] == genBefore {
				t.Fatal("updating candidate A's extended tsconfig.base did not invalidate open index.ts owned by B")
			}
			select {
			case <-s.refreshCh:
			default:
				t.Fatal("updating candidate A's extended tsconfig.base did not signal RefreshDiagnostics")
			}
			if f.store.projectMetadata[cfgA] != nil {
				t.Fatal("stale tsconfig.a.json metadata was retained after tsconfig.base changed")
			}
			if f.store.programs[keyUnrelated] == nil || f.store.programs[keyUnrelated].program != progUnrelated1 {
				t.Fatal("updating app/tsconfig.base evicted unrelated pkg-other Program")
			}

			// Re-linting index.ts must switch ownership from B to A and clear the
			// strictNullChecks=false diagnostic.
			if err := s.pushDiagnostics(context.Background(), uriIndex); err != nil {
				t.Fatalf("refreshed pushDiagnostics(index.ts): %v", err)
			}
			if f.store.documentPrograms[uriIndex] != keyA {
				t.Fatalf("refreshed owner of index.ts = %q, want tsconfig.a.json (%q)", f.store.documentPrograms[uriIndex], keyA)
			}
			if len(s.diagnostics[uriIndex]) != 0 {
				t.Fatalf("expected 0 diagnostics under A (strictNullChecks=true), got %+v", s.diagnostics[uriIndex])
			}
		})
	}
}

func TestLintProgramStoreWatchedSymlinkedRootTsconfigPhysicalTargetInvalidates(t *testing.T) {
	for _, evicted := range []bool{false, true} {
		name := "resident"
		if evicted {
			name = "evicted"
		}
		t.Run(name, func(t *testing.T) {
			f := newMultiProjectStoreFixture(t)
			if evicted {
				f.store.maxPrograms = 1
			}

			templatePath := f.writeFile(t, "app/tsconfig.template", `{"compilerOptions":{"noLib":true,"strictNullChecks":false},"include":["src/**/*.ts"]}`)
			cfgPath := tspath.ResolvePath(f.root, "app/tsconfig.json")
			if err := os.Symlink("tsconfig.template", cfgPath); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			const indexText = "export const x: string = null;\n"
			indexPath := f.writeFile(t, "app/src/index.ts", indexText)

			cfgB := f.writeFile(t, "pkg-b/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
			indexB := f.writeFile(t, "pkg-b/src/index.ts", "export const b = 1;\n")

			f.server.documents[documentURIFromPath(indexPath)] = indexText
			f.server.documents[documentURIFromPath(indexB)] = "export const b = 1;\n"

			prog1 := f.load(t, cfgPath, indexPath)
			rootedIndex := tspath.RootedFilePathFromAbsolute(indexPath)
			if diags := prog1.GetSemanticDiagnostics(context.Background(), prog1.GetSourceFile(rootedIndex)); len(diags) != 0 {
				t.Fatalf("initial diagnostics = %v, want 0", diags)
			}
			_ = f.load(t, cfgB, indexB)

			keyA := lintProgramLexicalPathID(cfgPath, f.server.fs)
			if evicted {
				if f.store.programs[keyA] != nil || f.store.evictedPrograms[keyA] == nil {
					t.Fatal("expected app evicted into evictedPrograms")
				}
			} else if f.store.programs[keyA] == nil {
				t.Fatal("expected app resident")
			}

			// Modify the non-JSON physical symlink target app/tsconfig.template.
			f.writeFile(t, "app/tsconfig.template", `{"compilerOptions":{"noLib":true,"strictNullChecks":true},"include":["src/**/*.ts"]}`)
			update := f.store.didChangeWatchedFiles([]*lsproto.FileEvent{{
				Uri:  documentURIFromPath(templatePath),
				Type: lsproto.FileChangeTypeChanged,
			}})
			if !update.fullRefresh {
				t.Fatal("modifying physical symlink target app/tsconfig.template did not trigger fullRefresh")
			}
			if len(f.store.programs) != 0 || len(f.store.evictedPrograms) != 0 {
				t.Fatal("modifying symlinked root tsconfig physical target retained stale Programs")
			}

			prog2 := f.load(t, cfgPath, indexPath)
			foundNullError := false
			for _, d := range prog2.GetSemanticDiagnostics(context.Background(), prog2.GetSourceFile(rootedIndex)) {
				if d.Code() == 2322 {
					foundNullError = true
				}
			}
			if !foundNullError {
				t.Fatal("reloaded app did not pick up strictNullChecks from updated app/tsconfig.template")
			}
		})
	}
}

func TestLintProgramStoreWatchedDeletedDottedDirectoryContainingExtendedConfigInvalidates(t *testing.T) {
	for _, mode := range []string{"resident", "evicted", "metadata"} {
		t.Run(mode, func(t *testing.T) {
			f := newMultiProjectStoreFixture(t)
			if mode == "evicted" {
				f.store.maxPrograms = 1
			}

			f.writeFile(t, "config.v1/base.json", `{"compilerOptions":{"strictNullChecks":false}}`)
			cfgA := f.writeFile(t, "app/tsconfig.json", `{"extends":"../config.v1/base.json","compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
			const indexText = "export const x: string = null;\n"
			indexA := f.writeFile(t, "app/src/index.ts", indexText)

			cfgB := f.writeFile(t, "pkg-b/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
			indexB := f.writeFile(t, "pkg-b/src/index.ts", "export const b = 1;\n")

			uriA := documentURIFromPath(indexA)
			uriB := documentURIFromPath(indexB)
			f.server.documents[uriB] = "export const b = 1;\n"

			hasNullError := func(prog *compiler.Program) bool {
				rootedIndexA := tspath.RootedFilePathFromAbsolute(indexA)
				for _, d := range prog.GetSemanticDiagnostics(context.Background(), prog.GetSourceFile(rootedIndexA)) {
					if d.Code() == 2322 {
						return true
					}
				}
				return false
			}

			if mode == "metadata" {
				_ = f.load(t, cfgB, indexB)
				_, loadMeta, finalize := f.store.Request(
					context.Background(),
					uriA,
					lspConfigTarget(indexA, f.root, f.server.fs),
				)
				if _, ok, err := loadMeta(cfgA); err != nil || !ok {
					t.Fatalf("loadMetadata(app): ok=%v err=%v", ok, err)
				}
				finalize()
				if f.store.projectMetadata[cfgA] == nil {
					t.Fatal("expected app/tsconfig.json cached in projectMetadata")
				}
			} else {
				f.server.documents[uriA] = indexText
				progA1 := f.load(t, cfgA, indexA)
				if hasNullError(progA1) {
					t.Fatal("expected 0 TS2322 diagnostics while ../config.v1/base.json sets strictNullChecks=false")
				}
				_ = f.load(t, cfgB, indexB)
			}

			// Deleting an unrelated extensionless file (LICENSE) must not trigger invalidation.
			licensePath := f.writeFile(t, "LICENSE", "MIT\n")
			if err := os.Remove(licensePath); err != nil {
				t.Fatal(err)
			}
			unrelatedUpdate := f.store.didChangeWatchedFiles([]*lsproto.FileEvent{{
				Uri:  documentURIFromPath(licensePath),
				Type: lsproto.FileChangeTypeDeleted,
			}})
			if unrelatedUpdate.needsRefresh() {
				t.Fatalf("deleting unrelated extensionless LICENSE unexpectedly triggered refresh: %+v", unrelatedUpdate)
			}

			// Delete the dotted directory config.v1 and send only the directory-level Deleted event.
			configDir := tspath.ResolvePath(f.root, "config.v1")
			if err := os.RemoveAll(configDir); err != nil {
				t.Fatal(err)
			}
			update := f.store.didChangeWatchedFiles([]*lsproto.FileEvent{{
				Uri:  documentURIFromPath(configDir),
				Type: lsproto.FileChangeTypeDeleted,
			}})
			if !update.fullRefresh {
				t.Fatalf("%s: deleting dotted directory config.v1 containing extended base.json did not trigger fullRefresh", mode)
			}
			if len(f.store.programs) != 0 || len(f.store.evictedPrograms) != 0 || len(f.store.projectMetadata) != 0 {
				t.Fatalf("%s: deleting config.v1 retained stale store state", mode)
			}

			f.server.documents[uriA] = indexText
			progA2 := f.load(t, cfgA, indexA)
			if !hasNullError(progA2) {
				t.Fatalf("%s: reloaded app did not report TS2322 after config.v1 was deleted", mode)
			}
		})
	}
}
