package lsp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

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
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
	"github.com/web-infra-dev/rslint/internal/utils"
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
	request.discoveryFS.FileExists(uncoveredProbe)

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
	r1.discoveryFS.FileExists(tspath.ResolvePath(fixture.server.cwd, "stale-probe.json"))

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
	server.defaultLibraryPath = bundled.LibPath()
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
	sourceFile := updated.GetSourceFile(fixture.sourcePath)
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
	for _, check := range []struct {
		program *compiler.Program
		text    string
	}{{first, initial}, {current, changed}} {
		text, ok := check.program.Host().FS().ReadFile(otherPath)
		if !ok || text != check.text || check.program.GetSourceFile(otherPath).Text() != check.text {
			t.Fatal("a document observed another generation's source snapshot")
		}
	}
	if current.GetSourceFile(fixture.sourcePath) != first.GetSourceFile(fixture.sourcePath) {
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
				if diagnostics := first.GetSemanticDiagnostics(context.Background(), first.GetSourceFile(fixture.sourcePath)); len(diagnostics) != 0 {
					t.Fatalf("initial consumer diagnostics = %v", diagnostics)
				}
				const changed = "export const value = 123;\n"
				fixture.server.documents[virtualURI] = changed
				fixture.store.DidChange(virtualURI, changed)
				updated := load()
				foundMismatch := false
				for _, diagnostic := range updated.GetSemanticDiagnostics(context.Background(), updated.GetSourceFile(fixture.sourcePath)) {
					foundMismatch = foundMismatch || diagnostic.Code() == 2322
				}
				if !foundMismatch {
					t.Fatalf("consumer retained stale dependency types after alias edit (same Program=%t)", updated == first)
				}
				fixture.server.documents[virtualURI] = original
				fixture.store.DidChange(virtualURI, original)
				restored := load()
				if diagnostics := restored.GetSemanticDiagnostics(context.Background(), restored.GetSourceFile(fixture.sourcePath)); len(diagnostics) != 0 {
					t.Fatalf("consumer retained diagnostics after restoring dependency: %v", diagnostics)
				}
				delete(fixture.server.documents, virtualURI)
				fixture.store.DidClose(virtualURI)
				closed := load()
				foundMissing := false
				for _, diagnostic := range closed.GetSemanticDiagnostics(context.Background(), closed.GetSourceFile(fixture.sourcePath)) {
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
	sourceFile := updated.GetSourceFile(fixture.sourcePath)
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
	if updated == first || updated.GetSourceFile(fixture.sourcePath).Text() != changed {
		t.Fatal("service cache did not advance to the editor generation")
	}
	if first.GetSourceFile(fixture.sourcePath).Text() != original {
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
	if speculative.GetSourceFile(fileName).Text() != fixedContent || speculative.GetSourceFile(fileName) == first.GetSourceFile(fileName) {
		t.Fatal("speculative generation reused resident text")
	}
	if first.GetSourceFile(fileName).Text() != server.documents[uri] {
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
	server.documents[uri], _ = server.fs.ReadFile(fileName)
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
	selected.program.Host().FS().FileExists(tspath.NormalizePath(filepath.Join(t.TempDir(), "lazy.d.ts")))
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
	if first.GetSourceFile(referencePath).Text() != original {
		t.Fatal("initial service Program did not use referenced editor source")
	}
	if diagnostics := first.GetSemanticDiagnostics(context.Background(), first.GetSourceFile(fileName)); len(diagnostics) != 0 {
		t.Fatalf("initial semantic diagnostics=%v", diagnostics)
	}
	const changed = "export const value = false;\n"
	server.documents[referenceURI] = changed
	store.DidChange(referenceURI, changed)
	updated := load()
	if updated == first || updated.GetSourceFile(referencePath).Text() != changed {
		t.Fatal("referenced editor change did not advance the consuming Program")
	}
	if first.GetSourceFile(referencePath).Text() != original {
		t.Fatal("reference update mutated the prior Program")
	}
	if !updated.IsSourceFromProjectReference(updated.GetSourceFile(referencePath).Path()) ||
		updated.GetSourceFile(tspath.ResolvePath(directory, "lib/dist/value.d.ts")) != nil {
		t.Fatal("incremental update lost project source-reference semantics")
	}
	foundMismatch := false
	for _, diagnostic := range updated.GetSemanticDiagnostics(context.Background(), updated.GetSourceFile(fileName)) {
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
		server.documents[documentURIFromPath(fileName)], _ = server.fs.ReadFile(fileName)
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
	server.documents[uri], _ = server.fs.ReadFile(target.Path)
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
	second.RangeResolvedProjectReference(func(_ tspath.Path, parsed, _ *tsoptions.ParsedCommandLine, _ int) bool {
		if parsed != nil && lintProgramLexicalPathID(parsed.ConfigName(), server.fs) == lintProgramLexicalPathID(refPath, server.fs) {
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
		tspath.NormalizePath(dependencyPath),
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
	dependency := reloaded.GetSourceFile(tspath.NormalizePath(dependencyPath))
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
	if selected := load(); selected.program == nil || selected.program.GetSourceFile(fixture.sourcePath) == nil {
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
			server.fs = &exactCaseLSPProgramFS{FS: utils.NewOverlayVFS(&mockFS{}, files), files: files}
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
					if phase == "metadata" || project.FileSystemWatcherGlobString(watcher) == bundled.LibPath()+"/**/*" {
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
						shouldCancel = shouldCancel || project.FileSystemWatcherGlobString(watcher) == bundled.LibPath()+"/**/*"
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
				probe := tspath.ResolvePath(tspath.NormalizePath(t.TempDir()), "missing.ts")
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
	if sourceFile == nil || lintProgramLexicalPathID(sourceFile.FileName(), fixture.server.fs) != lintProgramLexicalPathID(newPath, fixture.server.fs) {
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
		lintProgramLexicalPathID(sourceFile.FileName(), fixture.server.fs) != lintProgramLexicalPathID(importedPath, fixture.server.fs) {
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
	calls int
}

func (fs *realpathCountingFS) Realpath(path string) string {
	fs.calls++
	return fs.FS.Realpath(path)
}

type retargetingLintProgramFS struct {
	vfs.FS
	targetPath string
	firstPath  string
	laterPath  string
	targetCall int
}

func (fs *retargetingLintProgramFS) Realpath(filePath string) string {
	if tspath.NormalizePath(filePath) != fs.targetPath {
		return fs.FS.Realpath(filePath)
	}
	fs.targetCall++
	if fs.targetCall == 1 {
		return fs.firstPath
	}
	return fs.laterPath
}

func TestLintProgramStoreReusesFrozenTargetForResidentAndRebuild(t *testing.T) {
	const content = "export const value = 1;\n"
	fixture := newLintProgramStoreFixture(t, content)
	fixture.load(t)
	canonicalPath := tspath.NormalizePath(fixture.server.fs.Realpath(fixture.sourcePath))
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
	firstCanonical := tspath.NormalizePath(fixture.server.fs.Realpath(firstPath))
	secondCanonical := tspath.NormalizePath(fixture.server.fs.Realpath(secondPath))
	for _, test := range []struct {
		configPath, own, other string
		program                *compiler.Program
	}{
		{fixture.configPath, firstCanonical, secondCanonical, first},
		{secondConfig, secondCanonical, firstCanonical, second},
	} {
		state := fixture.store.programs[lintProgramLexicalPathID(test.configPath, fixture.server.fs)]
		if state == nil || test.program.GetSourceFile(test.own) != nil {
			t.Fatal("fixture must retain the lexical source and require canonical lookup")
		}
		source := state.sources.CanonicalSourceFile(test.own)
		if source == nil || source != test.program.GetSourceFile(fixture.sourcePath) || source.Text() != content {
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
	countingFS.calls = 0
	unrelatedURI := documentURIFromPath(unrelatedPath)
	fixture.server.documents[unrelatedURI] = content
	fixture.store.DidOpen(unrelatedURI, content, true)
	if countingFS.calls > 3 {
		t.Fatalf("unrelated open performed %d realpath calls; want O(1)", countingFS.calls)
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
	countingFS.calls = 0
	fixture.store.DidChange(unrelatedURI, content+"// edit\n")
	// Allow the event target and directory identities as well as each unique
	// source. Repeated full source scans would exceed this bound.
	if limit := len(second.GetSourceFiles()) + 20; countingFS.calls > limit {
		t.Fatalf("cold edit performed %d realpath calls; want at most %d", countingFS.calls, limit)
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
	server.defaultLibraryPath = bundled.LibPath()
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
	if realPath := server.fs.Realpath(shared); realPath != "" {
		shared = realPath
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

func (fs *lintProgramSourceCountingFS) ReadFile(path string) (string, bool) {
	if lintProgramLexicalPathID(path, fs.FS) == lintProgramLexicalPathID(fs.source, fs.FS) {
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
			if project.FileSystemWatcherGlobString(watcher) == bundled.LibPath()+"/**/*" {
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
	source := program.GetSourceFile(dependency)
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
			source := program.GetSourceFile(external)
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
				if source := program.GetSourceFile(next); source == nil || source.Text() != changed {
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
				server.defaultLibraryPath = bundled.LibPath()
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
				want := []string{root + "/repo/**/*", root + "/node_modules/**/*", bundled.LibPath() + "/**/*"}
				switch root {
				case "/work":
					want = append(want, "/node_modules/**/*")
				case "C:/work":
					want = append(want, "C:/node_modules/**/*")
				default:
					want = append(want, "//server/share/node_modules/**/*", "//server/node_modules/**/*")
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
			if project.FileSystemWatcherGlobString(watcher) == bundled.LibPath()+"/**/*" {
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

func TestLintProgramStoreWildcardRebuildPreservesUTF16OrderAndFreshSnapshot(t *testing.T) {
	t.Run("Unicode typeRoot overload order survives graph-changing edit in editor store", func(t *testing.T) {
		root := t.TempDir()
		if realRoot, err := filepath.EvalSymlinks(root); err == nil {
			root = realRoot
		}
		write := func(rel, content string) string {
			full := filepath.Join(root, rel)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			return full
		}
		configPath := write("tsconfig.json", `{
			"compilerOptions": {
				"noLib": true,
				"module": "esnext",
				"moduleResolution": "bundler",
				"typeRoots": ["./types"],
				"types": ["*"]
			},
			"include": ["src/**/*.ts"]
		}`)
		write("types/𠀀/index.d.ts", "declare function pick(): { x: number };\n")
		write("types/Ａ/index.d.ts", "declare function pick(): any;\n")
		indexPath := write("src/index.ts", "export {};\nvoid pick().x;\n")
		write("src/other.ts", "export {};\n")

		server := newTestServer()
		server.cwd = tspath.NormalizePath(root)
		server.fs = bundled.WrapFS(osvfs.FS())
		server.defaultLibraryPath = bundled.LibPath()
		server.initializeParams = &lsproto.InitializeParams{}
		indexURI := documentURIFromPath(indexPath)
		server.documents[indexURI] = "export {};\nvoid pick().x;\n"

		store := newLintProgramStore(server)
		store.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error {
			return nil
		}
		load := func() *compiler.Program {
			t.Helper()
			target := lspConfigTarget(indexPath, server.cwd, server.fs)
			loader, loadMetadata, finalize := store.Request(context.Background(), indexURI, target)
			defer finalize()
			metadata, ok, err := loadMetadata(configPath)
			if err != nil || !ok {
				t.Fatalf("loadMetadata: ok=%v err=%v", ok, err)
			}
			prog, _, err := loader(metadata)
			if err != nil {
				t.Fatalf("loader: %v", err)
			}
			return prog
		}
		indexOf := func(p *compiler.Program, suffix string) int {
			for i, sf := range p.SourceFiles() {
				if strings.HasSuffix(sf.FileName(), suffix) {
					return i
				}
			}
			return -1
		}

		initial := load()
		if a, b := indexOf(initial, "/types/𠀀/index.d.ts"), indexOf(initial, "/types/Ａ/index.d.ts"); a < 0 || b < 0 || a >= b {
			t.Fatalf("initial editor build order: 𠀀=%d, Ａ=%d, want 𠀀 < Ａ", a, b)
		}

		// Graph-changing edit triggers program.UpdateProgram(..., program.Host(), nil).
		server.documents[indexURI] = "import './other';\nexport {};\nvoid pick().x;\n"

		rebuilt := load()
		if rebuilt == initial {
			t.Fatal("expected graph-changing edit to rebuild Program")
		}
		if a, b := indexOf(rebuilt, "/types/𠀀/index.d.ts"), indexOf(rebuilt, "/types/Ａ/index.d.ts"); a < 0 || b < 0 || a >= b {
			t.Fatalf("rebuilt editor build order: 𠀀=%d, Ａ=%d, want 𠀀 < Ａ", a, b)
		}
	})

	t.Run("graph-changing editor rebuild refreshes wildcard package owner after new typeRoot dir", func(t *testing.T) {
		root := t.TempDir()
		if realRoot, err := filepath.EvalSymlinks(root); err == nil {
			root = realRoot
		}
		write := func(rel, content string) string {
			full := filepath.Join(root, rel)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			return full
		}
		configPath := write("tsconfig.json", `{
			"compilerOptions": {
				"noLib": true,
				"module": "esnext",
				"moduleResolution": "bundler",
				"typeRoots": ["./node_modules/one", "./node_modules/two"],
				"types": ["*"]
			},
			"include": ["src/**/*.ts"]
		}`)
		write("node_modules/lib/safe/index.d.ts", "interface SafeTask extends Promise<void> {}\ndeclare function runSafe(): SafeTask;\n")
		write("node_modules/one/zeta/package.json", `{"name":"@types/zeta","version":"1.0.0","types":"../../lib/safe/index.d.ts"}`)
		write("node_modules/two/alfa/package.json", `{"name":"@types/alfa","version":"1.0.0","types":"../../lib/safe/index.d.ts"}`)
		indexPath := write("src/index.ts", "export const fn = runSafe;\n")
		write("src/other.ts", "export {};\n")

		server := newTestServer()
		server.cwd = tspath.NormalizePath(root)
		server.fs = bundled.WrapFS(osvfs.FS())
		server.defaultLibraryPath = bundled.LibPath()
		server.initializeParams = &lsproto.InitializeParams{}
		indexURI := documentURIFromPath(indexPath)
		server.documents[indexURI] = "export const fn = runSafe;\n"

		store := newLintProgramStore(server)
		store.coverage.watchFiles = func(context.Context, project.WatcherID, []*lsproto.FileSystemWatcher) error {
			return nil
		}
		load := func() *compiler.Program {
			t.Helper()
			target := lspConfigTarget(indexPath, server.cwd, server.fs)
			loader, loadMetadata, finalize := store.Request(context.Background(), indexURI, target)
			defer finalize()
			metadata, ok, err := loadMetadata(configPath)
			if err != nil || !ok {
				t.Fatalf("loadMetadata: ok=%v err=%v", ok, err)
			}
			prog, _, err := loader(metadata)
			if err != nil {
				t.Fatalf("loader: %v", err)
			}
			return prog
		}

		initial := load()
		initEntries := program.NewFromCompiler(initial).SourceFilePackageNames()
		if len(initEntries) != 1 || !strings.HasPrefix(initEntries[0].Name, "@types/zeta/") {
			t.Fatalf("initial editor package names = %+v, want @types/zeta/*", initEntries)
		}

		if err := os.MkdirAll(filepath.Join(root, "node_modules", "one", "alfa"), 0o755); err != nil {
			t.Fatal(err)
		}
		server.documents[indexURI] = "import './other';\nexport const fn = runSafe;\n"

		rebuilt := load()
		rebuiltEntries := program.NewFromCompiler(rebuilt).SourceFilePackageNames()
		if len(rebuiltEntries) != 1 || !strings.HasPrefix(rebuiltEntries[0].Name, "@types/alfa/") {
			t.Fatalf("rebuilt editor package names = %+v, want @types/alfa/*", rebuiltEntries)
		}
	})
}
