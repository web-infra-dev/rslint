package lsp

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/linter"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/rules"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// newTestServer creates a minimal Server for handler unit tests.
// The server has not received the initialized notification.
func newTestServer() *Server {
	return &Server{
		jsConfigs:              make(map[string]config.RslintConfig),
		positionEncoding:       lsproto.PositionEncodingKindUTF16,
		documents:              make(map[lsproto.DocumentUri]string),
		diagnostics:            make(map[lsproto.DocumentUri][]rule.RuleDiagnostic),
		refreshCh:              make(chan struct{}, 1),
		ruleCatalog:            rules.All(),
		pluginResultCh:         make(chan pluginLintResult, 16),
		docGeneration:          make(map[lsproto.DocumentUri]uint64),
		inflightPluginDispatch: make(map[lsproto.DocumentUri]*pluginDispatchHandle),
	}
}

func TestCurrentRuleCatalogRequiresInitialization(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected uninitialized rule catalog to panic")
		}
	}()
	(&Server{}).currentRuleCatalog()
}

func TestNewServerInitializesRuleCatalog(t *testing.T) {
	server := NewServer(&ServerOptions{Cwd: t.TempDir()})
	if server.currentRuleCatalog() != rules.All() {
		t.Fatal("NewServer did not install the shared Go rule catalog")
	}
}

func installJSConfigsForTest(s *Server, configs map[string]config.RslintConfig) {
	s.jsConfigs = configs
	s.jsConfigOwnerIndex = target.NewOwnerIndex(configs, s.fs)
	s.jsUnavailableConfigs = make(map[string]struct{})
	var entries []config.RslintConfig
	for _, configEntries := range configs {
		entries = append(entries, configEntries)
	}
	installRuleCatalogForTest(s, entries...)
	s.jsFileConfigResolvers = make(map[string]*config.FileConfigResolver, len(configs))
	for configDirectory, configEntries := range configs {
		resolver, err := config.NewFileConfigResolverWithPathSpaces(
			configEntries,
			configDirectory,
			s.fs,
			s.jsConfigOwnerIndex.PathSpaces(),
			s.currentRuleCatalog(),
			s.gitPolicy,
		)
		if err != nil {
			panic(err)
		}
		s.jsFileConfigResolvers[configDirectory] = resolver
	}
}

func gitPolicyForLSPTest(s *Server) *config.GitPolicy {
	directories := []string{s.cwd}
	for directory := range s.jsConfigs {
		directories = append(directories, directory)
	}
	return config.CollectGitPolicy(nil, s.cwd, s.fs, nil, config.ResolveDirectoryIdentities(directories, s.fs))
}

func installRuleCatalogForTest(s *Server, configs ...config.RslintConfig) {
	base := rules.All()
	pluginsByPrefix := make(map[string]map[string]struct{})
	for _, entries := range configs {
		for _, entry := range entries {
			for ruleName := range entry.Rules {
				if _, builtIn := base.Lookup(ruleName); builtIn {
					continue
				}
				prefix := ruleruntime.Namespace(ruleName)
				if prefix == "" {
					continue
				}
				ruleName = strings.TrimPrefix(ruleName, prefix+"/")
				if pluginsByPrefix[prefix] == nil {
					pluginsByPrefix[prefix] = make(map[string]struct{})
				}
				pluginsByPrefix[prefix][ruleName] = struct{}{}
			}
		}
	}
	plugins := make([]ruleruntime.ESLintPluginMetadata, 0, len(pluginsByPrefix))
	for prefix, names := range pluginsByPrefix {
		plugin := ruleruntime.ESLintPluginMetadata{Prefix: prefix, RuleNames: make([]string, 0, len(names))}
		for name := range names {
			plugin.RuleNames = append(plugin.RuleNames, name)
		}
		plugins = append(plugins, plugin)
	}
	s.ruleCatalog, _ = base.ForESLintPlugins(plugins)
}

func configuredRulesForLSPTest(
	entries config.RslintConfig,
	target target.File,
	configDirectory string,
	hasTypeInfo bool,
) []rule.ConfiguredRule {
	testServer := newTestServer()
	installRuleCatalogForTest(testServer, entries)
	rules, _ := config.NewFileConfigResolver(entries, configDirectory, testServer.ruleCatalog).
		EnabledRulesForTarget(target.Path, target.CanonicalPath)
	if !hasTypeInfo {
		return rule.FilterNonTypeAwareRules(rules)
	}
	return rules
}

func documentLintSnapshotForTest(
	s *Server,
	uri lsproto.DocumentUri,
	entries config.RslintConfig,
	configDirectory string,
	usesConfigCatalog bool,
	typeScriptConfigPaths []string,
) documentLintSnapshot {
	if typeScriptConfigPaths != nil {
		entries = append(append(config.RslintConfig(nil), entries...), config.ConfigEntry{
			LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{
				Project: config.ProjectPaths(typeScriptConfigPaths),
			}},
		})
	}
	ruleCatalog := rules.All()
	if usesConfigCatalog {
		ruleCatalog = s.currentRuleCatalog()
	}
	target := lspConfigTarget(uriToPath(uri), configDirectory, s.fs)
	gitPolicy := s.gitPolicy
	if gitPolicy == nil {
		gitPolicy = config.CollectGitPolicy(entries, configDirectory, s.fs, []config.PathIdentity{target.Identity()}, nil)
	}
	snapshot := documentLintSnapshot{
		target: target,
		config: entries,
		pathSpaces: config.NewPathSpaceSnapshot(
			map[string]config.RslintConfig{target.ConfigDirectory: entries},
			s.fs,
		),
		ruleCatalog:      ruleCatalog,
		gitPolicy:        gitPolicy,
		pluginGeneration: s.eslintPluginConfigGeneration,
	}
	snapshot.defaultRootDirectory = s.documentWorkspaceDirectory(target, snapshot.pathSpaces)
	if usesConfigCatalog {
		snapshot.configKey = target.ConfigDirectory
	}
	return snapshot
}

func documentURIFromPath(filePath string) lsproto.DocumentUri {
	uriPath := filepath.ToSlash(filePath)
	if len(uriPath) >= 2 && uriPath[1] == ':' {
		uriPath = "/" + uriPath
	}
	return lsproto.DocumentUri((&url.URL{Scheme: "file", Path: uriPath}).String())
}

// helper to build a whole-document didChange. Incremental-sync servers must
// still accept this change shape because it is part of the protocol union.
func makeDidChangeParams(uri lsproto.DocumentUri, version int32, text string) *lsproto.DidChangeTextDocumentParams {
	return &lsproto.DidChangeTextDocumentParams{
		TextDocument: lsproto.VersionedTextDocumentIdentifier{
			Uri:     uri,
			Version: version,
		},
		ContentChanges: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
			{WholeDocument: &lsproto.TextDocumentContentChangeWholeDocument{Text: text}},
		},
	}
}

func makePartialDidChangeParams(
	uri lsproto.DocumentUri,
	version int32,
	startLine uint32,
	startCharacter uint32,
	endLine uint32,
	endCharacter uint32,
	text string,
) *lsproto.DidChangeTextDocumentParams {
	return &lsproto.DidChangeTextDocumentParams{
		TextDocument: lsproto.VersionedTextDocumentIdentifier{Uri: uri, Version: version},
		ContentChanges: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
			partialDocumentChange(startLine, startCharacter, endLine, endCharacter, text),
		},
	}
}

func TestHandleInitializeAdvertisesIncrementalSync(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		encodings    *[]lsproto.PositionEncodingKind
		wantEncoding lsproto.PositionEncodingKind
	}{
		{name: "defaults to UTF-16", wantEncoding: lsproto.PositionEncodingKindUTF16},
		{
			name:         "keeps UTF-16 when UTF-8 is offered",
			encodings:    &[]lsproto.PositionEncodingKind{lsproto.PositionEncodingKindUTF16, lsproto.PositionEncodingKindUTF8},
			wantEncoding: lsproto.PositionEncodingKindUTF16,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer()
			response, err := s.handleInitialize(context.Background(), &lsproto.InitializeParams{
				Capabilities: &lsproto.ClientCapabilities{
					General: &lsproto.GeneralClientCapabilities{PositionEncodings: tt.encodings},
				},
			})
			if err != nil {
				t.Fatalf("handleInitialize failed: %v", err)
			}

			options := response.Capabilities.TextDocumentSync.Options
			if options == nil || options.Change == nil {
				t.Fatal("initialize response omitted text document sync change capability")
			}
			if *options.Change != lsproto.TextDocumentSyncKindIncremental {
				t.Fatalf("text document sync = %v, want incremental", *options.Change)
			}
			if response.Capabilities.PositionEncoding == nil || *response.Capabilities.PositionEncoding != tt.wantEncoding {
				t.Fatalf("response position encoding = %v, want %v", response.Capabilities.PositionEncoding, tt.wantEncoding)
			}
			if s.positionEncoding != tt.wantEncoding {
				t.Fatalf("server position encoding = %v, want %v", s.positionEncoding, tt.wantEncoding)
			}
		})
	}
}

// ======== handleDidOpen tests ========

func TestHandleDidOpen(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/test.ts")

	err := s.handleDidOpen(ctx, &lsproto.DidOpenTextDocumentParams{
		TextDocument: &lsproto.TextDocumentItem{
			Uri:  uri,
			Text: "const x = 1;",
		},
	})
	if err != nil {
		t.Fatalf("handleDidOpen failed: %v", err)
	}

	content, ok := s.documents[uri]
	if !ok {
		t.Fatal("document not stored after didOpen")
	}
	if content != "const x = 1;" {
		t.Errorf("document content = %q, want %q", content, "const x = 1;")
	}
}

func TestHandleDidOpen_Reopen(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/test.ts")

	// First open
	_ = s.handleDidOpen(ctx, &lsproto.DidOpenTextDocumentParams{
		TextDocument: &lsproto.TextDocumentItem{Uri: uri, Text: "old", Version: 1},
	})

	// Re-open with new content (e.g. closed and opened again)
	_ = s.handleDidOpen(ctx, &lsproto.DidOpenTextDocumentParams{
		TextDocument: &lsproto.TextDocumentItem{Uri: uri, Text: "new", Version: 1},
	})

	if s.documents[uri] != "new" {
		t.Errorf("re-open should overwrite content, got %q", s.documents[uri])
	}
}

// ======== handleDidChange tests ========

func TestHandleDidChange(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/test.ts")
	s.documents[uri] = "const x = 1;"

	err := s.handleDidChange(ctx, makeDidChangeParams(uri, 2, "const x = 2;"))
	if err != nil {
		t.Fatalf("handleDidChange failed: %v", err)
	}

	if s.documents[uri] != "const x = 2;" {
		t.Errorf("document content = %q, want %q", s.documents[uri], "const x = 2;")
	}
}

func TestHandleDidChange_AppliesIncrementalUTF16Change(t *testing.T) {
	s := newTestServer()
	uri := lsproto.DocumentUri("file:///project/test.ts")
	s.documents[uri] = "const marker = '😀'; const value = 1;"

	err := s.handleDidChange(
		context.Background(),
		makePartialDidChangeParams(uri, 2, 0, 27, 0, 32, "result"),
	)
	if err != nil {
		t.Fatalf("handleDidChange failed: %v", err)
	}

	want := "const marker = '😀'; const result = 1;"
	if s.documents[uri] != want {
		t.Fatalf("document content = %q, want %q", s.documents[uri], want)
	}
}

func TestHandleDidChange_InvalidIncrementalRangeDoesNotMutateState(t *testing.T) {
	s := newTestServer()
	uri := lsproto.DocumentUri("file:///project/test.ts")
	s.documents[uri] = "a\nb"
	s.docGeneration[uri] = 7
	s.diagnostics[uri] = []rule.RuleDiagnostic{{RuleName: "native/existing"}}

	if err := s.handleDidChange(
		context.Background(),
		makePartialDidChangeParams(uri, 2, 1, 0, 0, 0, "invalid"),
	); err != nil {
		t.Fatalf("handleDidChange failed: %v", err)
	}
	if s.documents[uri] != "a\nb" {
		t.Fatalf("invalid change mutated document to %q", s.documents[uri])
	}
	if s.docGeneration[uri] != 7 {
		t.Fatalf("invalid change advanced generation to %d", s.docGeneration[uri])
	}
	if len(s.diagnostics[uri]) != 1 {
		t.Fatal("invalid change cleared current diagnostics")
	}
}

func TestHandleDidChangeImmediatelyInvalidatesPluginWork(t *testing.T) {
	s, queue := newTestServerWithQueue()
	uri := lsproto.DocumentUri("file:///project/test.ts")
	s.documents[uri] = "const oldValue = 1;"
	s.docGeneration[uri] = 4
	s.diagnostics[uri] = []rule.RuleDiagnostic{{RuleName: "native/old"}}

	dispatchCtx, cancel := context.WithCancel(context.Background())
	s.inflightPluginDispatch[uri] = &pluginDispatchHandle{cancel: cancel}

	if err := s.handleDidChange(context.Background(), makeDidChangeParams(uri, 2, "const newValue = 2;")); err != nil {
		t.Fatalf("handleDidChange failed: %v", err)
	}
	if s.docGeneration[uri] != 5 {
		t.Fatalf("document generation = %d, want 5", s.docGeneration[uri])
	}
	select {
	case <-dispatchCtx.Done():
	default:
		t.Fatal("didChange did not cancel the previous plugin dispatch")
	}

	s.mergePluginDiagnostics(pluginLintResult{
		uri:        uri,
		generation: 4,
		diags:      []rule.RuleDiagnostic{{RuleName: "plugin/stale"}},
	})
	if _, cached := s.diagnostics[uri]; cached {
		t.Fatal("didChange retained diagnostics from the previous document version")
	}
	select {
	case <-queue:
		t.Fatal("stale plugin result published after didChange")
	default:
	}
}

func TestHandleDidChange_EmptyChanges(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/test.ts")
	s.documents[uri] = "original"

	err := s.handleDidChange(ctx, &lsproto.DidChangeTextDocumentParams{
		TextDocument:   lsproto.VersionedTextDocumentIdentifier{Uri: uri},
		ContentChanges: []lsproto.TextDocumentContentChangePartialOrWholeDocument{},
	})
	if err != nil {
		t.Fatalf("handleDidChange failed: %v", err)
	}

	if s.documents[uri] != "original" {
		t.Errorf("content changed unexpectedly to %q", s.documents[uri])
	}
}

func TestHandleDidChange_RapidSuccessiveChanges(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/test.ts")
	s.documents[uri] = "v0"

	// Simulate rapid typing — many didChange events in quick succession.
	// Each overwrites the previous content (full sync mode).
	// After all changes, only the last content should remain.
	for i := 1; i <= 20; i++ {
		text := fmt.Sprintf("version %d", i)
		err := s.handleDidChange(ctx, makeDidChangeParams(uri, int32(i), text))
		if err != nil {
			t.Fatalf("change %d failed: %v", i, err)
		}
	}

	if s.documents[uri] != "version 20" {
		t.Errorf("after rapid changes: content = %q, want %q", s.documents[uri], "version 20")
	}
}

func TestHandleDidChange_RapidSuccessiveIncrementalChanges(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/test.ts")
	s.documents[uri] = ""

	for i, character := range "hello" {
		err := s.handleDidChange(
			ctx,
			makePartialDidChangeParams(uri, int32(i+1), 0, uint32(i), 0, uint32(i), string(character)),
		)
		if err != nil {
			t.Fatalf("change %d failed: %v", i+1, err)
		}
	}

	if s.documents[uri] != "hello" {
		t.Fatalf("after rapid incremental changes: content = %q, want %q", s.documents[uri], "hello")
	}
}

func TestHandleDidChange_UnopenedDocument(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/unknown.ts")

	// didChange on a document that was never opened — should not panic,
	// should still store the content.
	err := s.handleDidChange(ctx, makeDidChangeParams(uri, 1, "new content"))
	if err != nil {
		t.Fatalf("handleDidChange failed: %v", err)
	}

	if s.documents[uri] != "new content" {
		t.Errorf("content = %q, want %q", s.documents[uri], "new content")
	}
}

func TestUnrelatedSourceOnlyDocumentsKeepDiagnostics(t *testing.T) {
	for _, options := range []struct {
		name   string
		parser *config.ParserOptions
	}{
		{"no project", nil},
		{"disabled project", &config.ParserOptions{ProjectDisabled: true}},
		{"disabled service", &config.ParserOptions{ProjectService: ptrTo(false)}},
	} {
		t.Run(options.name, func(t *testing.T) {
			s, uri, outgoing := newPushDiagnosticsPluginFixture(t, "var value = 1;\n", config.RslintConfig{{
				LanguageOptions: &config.LanguageOptions{ParserOptions: options.parser},
				Rules:           config.Rules{"no-var": "error"},
			}})
			if err := s.pushDiagnostics(context.Background(), uri); err != nil {
				t.Fatal(err)
			}
			<-outgoing
			s.scheduleLint(uri)
			scheduled := s.lintSchedule.pending[uri]
			result := s.prepareDiagnostics(context.Background(), uri)
			s.pendingDiagnosticResult = result
			generation := s.docGeneration[uri]
			otherPath := tspath.ResolvePath(s.cwd, "src/unrelated.ts")
			otherURI := documentURIFromPath(otherPath)
			if err := os.WriteFile(otherPath, []byte("const other = 1;\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, event := range []string{"open", "change", "close"} {
				var err error
				switch event {
				case "open":
					err = s.handleDidOpen(context.Background(), &lsproto.DidOpenTextDocumentParams{
						TextDocument: &lsproto.TextDocumentItem{Uri: otherURI, Text: "const other = 1;\n", Version: 1},
					})
				case "change":
					err = s.handleDidChange(context.Background(), makeDidChangeParams(otherURI, 2, "var other = 2;\n"))
				case "close":
					err = s.handleDidClose(context.Background(), &lsproto.DidCloseTextDocumentParams{
						TextDocument: lsproto.TextDocumentIdentifier{Uri: otherURI},
					})
				}
				if err != nil {
					t.Fatal(err)
				}
				if s.docGeneration[uri] != generation || len(s.diagnostics[uri]) != 1 || s.pendingDiagnosticResult != result {
					t.Fatalf("unrelated %s invalidated source-only diagnostics", event)
				}
				if s.lintSchedule.pending[uri] != scheduled {
					t.Fatalf("unrelated %s postponed source-only diagnostics", event)
				}
			}
			if err := s.handleDidChange(context.Background(), makeDidChangeParams(uri, 2, "var latest = 2;\n")); err != nil {
				t.Fatal(err)
			}
			scheduled = s.lintSchedule.pending[uri]
			if err := s.handleDidOpen(context.Background(), &lsproto.DidOpenTextDocumentParams{
				TextDocument: &lsproto.TextDocumentItem{Uri: otherURI, Text: "const other = 1;\n", Version: 1},
			}); err != nil {
				t.Fatal(err)
			}
			if s.lintSchedule.pending[uri] != scheduled {
				t.Fatal("unknown inputs postponed an already pending observation")
			}
		})
	}
}

func TestDiagnosticsUseEditorBOM(t *testing.T) {
	const content = "#!/usr/bin/env node\nexport {};\n"
	for _, test := range []struct {
		name, disk, editor string
		parser             *config.ParserOptions
	}{
		{name: "source only adds BOM", disk: content, editor: utils.BOM + content},
		{name: "source only removes BOM", disk: utils.BOM + content, editor: content},
		{name: "explicit project adds BOM", disk: content, editor: utils.BOM + content, parser: &config.ParserOptions{Project: config.ProjectPaths{"./tsconfig.json"}}},
		{name: "explicit project removes BOM", disk: utils.BOM + content, editor: content, parser: &config.ParserOptions{Project: config.ProjectPaths{"./tsconfig.json"}}},
		{name: "project service adds BOM", disk: content, editor: utils.BOM + content, parser: &config.ParserOptions{ProjectService: ptrTo(true)}},
		{name: "project service removes BOM", disk: utils.BOM + content, editor: content, parser: &config.ParserOptions{ProjectService: ptrTo(true)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, uri, outgoing := newPushDiagnosticsPluginFixture(t, test.disk, config.RslintConfig{{
				Plugins:         []string{"node"},
				Rules:           config.Rules{"node/hashbang": "error"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: test.parser},
			}})
			if err := os.WriteFile(tspath.ResolvePath(s.cwd, "package.json"), []byte(`{"bin":"src/index.ts"}`), 0o644); err != nil {
				t.Fatal(err)
			}
			var resident *lintProgramState
			for i, text := range []string{test.editor, test.disk} {
				if err := s.handleDidChange(context.Background(), makeDidChangeParams(uri, int32(i+1), text)); err != nil {
					t.Fatal(err)
				}
				var err error
				var response lsproto.CodeActionResponse
				if i == 0 {
					err = s.pushDiagnostics(context.Background(), uri)
				}
				if err == nil {
					response, err = s.handleCodeAction(context.Background(), &lsproto.CodeActionParams{
						TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
						Range:        lsproto.Range{End: lsproto.Position{Line: 1}},
					})
				}
				if err != nil {
					t.Fatal(err)
				}
				if test.parser != nil {
					key, owned := s.lintPrograms.documentPrograms[uri]
					state := s.lintPrograms.programs[key]
					if !owned || state == nil || resident != nil && state != resident {
						t.Fatal("BOM-only changes must retain the configured Program state")
					}
					resident = state
				}
				want := 0
				if strings.HasPrefix(text, utils.BOM) {
					want = 1
				}
				published := nextTestLSPMessage(t, outgoing).AsRequest().Params.(*lsproto.PublishDiagnosticsParams)
				if published.Uri != uri || len(published.Diagnostics) != want || len(s.diagnostics[uri]) != want {
					t.Fatalf("observation %d diagnostics = %+v, want %d from the editor BOM", i, published, want)
				}
				if want == 1 && s.diagnostics[uri][0].Message.Id != "unexpectedBOM" {
					t.Fatalf("unexpected diagnostic: %+v", s.diagnostics[uri][0])
				}
				action := codeActionsByTitle(response)["Fix: This file must not have Unicode BOM."]
				if want == 0 {
					if action != nil {
						t.Fatal("removed BOM still has a quick fix")
					}
					continue
				}
				if published.Diagnostics[0].Range.Start.Character != 1 || action == nil || action.Edit == nil || action.Edit.Changes == nil {
					t.Fatal("BOM diagnostic or quick fix does not describe the editor text")
				}
				edits := (*action.Edit.Changes)[uri]
				if len(edits) != 1 {
					t.Fatalf("BOM quick fix edits = %+v, want one removal", edits)
				}
				updated, err := applyDocumentChanges(text, []lsproto.TextDocumentContentChangePartialOrWholeDocument{{
					Partial: &lsproto.TextDocumentContentChangePartial{Range: edits[0].Range, Text: edits[0].NewText},
				}})
				if err != nil || updated != content {
					t.Fatalf("BOM quick fix produced %q, %v; want %q", updated, err, content)
				}
			}
		})
	}
}

func TestSourceOnlyImportObservesOverlayFiles(t *testing.T) {
	for _, scenario := range []struct {
		name, specifier                    string
		alias, external, nested, openAlias bool
	}{
		{name: "direct", specifier: "./missing.js"},
		{name: "directory alias", specifier: "./alias/missing.js", alias: true},
		{name: "external alias", specifier: "./alias/missing.js", alias: true, external: true},
		{name: "missing parents", specifier: "./alias/generated/deep/missing.js", alias: true, external: true, nested: true},
		{name: "open through alias", specifier: "../shared/missing.js", alias: true, openAlias: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			s, uri, outgoing := newPushDiagnosticsPluginFixture(t, "import '"+scenario.specifier+"';\n", config.RslintConfig{{
				Plugins: []string{"import"}, Rules: config.Rules{"import/no-unresolved": "error"},
			}})
			sourceDirectory := tspath.ResolvePath(s.cwd, "src")
			physicalDirectory, editorDirectory := sourceDirectory, sourceDirectory
			if scenario.alias {
				physicalDirectory = tspath.ResolvePath(s.cwd, "shared")
				if scenario.external {
					physicalDirectory = tspath.NormalizePath(t.TempDir())
				}
				if err := os.MkdirAll(physicalDirectory, 0o755); err != nil {
					t.Fatal(err)
				}
				alias := tspath.ResolvePath(sourceDirectory, "alias")
				if err := os.Symlink(physicalDirectory, alias); err != nil {
					t.Skipf("directory symlink unavailable: %v", err)
				}
				editorDirectory = physicalDirectory
				if scenario.openAlias {
					editorDirectory = alias
				}
				if scenario.nested {
					editorDirectory = tspath.ResolvePath(editorDirectory, "generated/deep")
				}
			}
			dependencyPath := tspath.ResolvePath(editorDirectory, "missing.js")
			dependency := documentURIFromPath(dependencyPath)
			// Pre-cover the source chains so an unrelated configuration refresh
			// cannot hide a missed dependency invalidation.
			s.gitPolicy = config.CollectGitPolicy(nil, s.cwd, s.fs, config.ResolveFileIdentities([]string{dependencyPath}, s.fs), config.ResolveDirectoryIdentities(
				[]string{s.cwd, sourceDirectory, physicalDirectory, editorDirectory}, s.fs))
			s.configDiscoveryActive = true
			installJSConfigsForTest(s, s.jsConfigs)
			if !s.gitPolicy.CoversDirectory(config.FreezeFileIdentity(dependencyPath, s.fs).CanonicalParentPath) {
				t.Fatal("dependency directory is not covered by the fixture")
			}
			if err := s.pushDiagnostics(context.Background(), uri); err != nil {
				t.Fatal(err)
			}
			if published := nextTestLSPMessage(t, outgoing).AsRequest().Params.(*lsproto.PublishDiagnosticsParams); len(published.Diagnostics) != 1 {
				t.Fatal("missing import did not produce a diagnostic")
			}
			for _, event := range []string{"open", "close"} {
				want := 0
				if event == "open" {
					if err := s.handleDidOpen(context.Background(), &lsproto.DidOpenTextDocumentParams{
						TextDocument: &lsproto.TextDocumentItem{Uri: dependency, Text: "export {};\n", Version: 1},
					}); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := s.handleDidClose(context.Background(), &lsproto.DidCloseTextDocumentParams{
						TextDocument: lsproto.TextDocumentIdentifier{Uri: dependency},
					}); err != nil {
						t.Fatal(err)
					}
					nextTestLSPMessage(t, outgoing) // Clear the closed dependency.
					want = 1
				}
				if _, pending := s.lintSchedule.pending[uri]; !pending {
					t.Fatalf("%s did not invalidate source-only import resolution", event)
				}
				if err := s.flushDocumentDiagnostics(context.Background(), uri); err != nil {
					t.Fatal(err)
				}
				published := nextTestLSPMessage(t, outgoing).AsRequest().Params.(*lsproto.PublishDiagnosticsParams)
				if published.Uri != uri || len(published.Diagnostics) != want {
					t.Fatalf("%s diagnostics = %+v, want %d", event, published, want)
				}
			}
		})
	}
}

func TestProjectFallbackObservesEditorConfig(t *testing.T) {
	for _, options := range []struct {
		name   string
		parser *config.ParserOptions
	}{
		{"explicit project", &config.ParserOptions{Project: config.ProjectPaths{"./tsconfig.json"}}},
		{"project service", &config.ParserOptions{ProjectService: ptrTo(true)}},
	} {
		t.Run(options.name, func(t *testing.T) {
			s, uri, outgoing := newPushDiagnosticsPluginFixture(t, "const value: any = {}; value.member;\n", config.RslintConfig{{
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: options.parser},
				Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
			}})
			configPath := tspath.ResolvePath(s.cwd, "tsconfig.json")
			configURI := documentURIFromPath(configPath)
			if err := os.WriteFile(tspath.ResolvePath(s.cwd, "src/other.ts"), []byte("export {};\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(configPath, []byte(`{"compilerOptions":{"noLib":true},"files":["src/other.ts"]}`), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := s.pushDiagnostics(context.Background(), uri); err != nil {
				t.Fatal(err)
			}
			if published := (<-outgoing).AsRequest().Params.(*lsproto.PublishDiagnosticsParams); len(published.Diagnostics) != 0 {
				t.Fatal("unmatched project did not fall back to source-only diagnostics")
			}
			for _, event := range []string{"open", "close"} {
				want := 1
				if event == "open" {
					if err := s.handleDidOpen(context.Background(), &lsproto.DidOpenTextDocumentParams{
						TextDocument: &lsproto.TextDocumentItem{Uri: configURI, Text: `{"compilerOptions":{"noLib":true},"files":["src/index.ts"]}`, Version: 1},
					}); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := s.handleDidClose(context.Background(), &lsproto.DidCloseTextDocumentParams{
						TextDocument: lsproto.TextDocumentIdentifier{Uri: configURI},
					}); err != nil {
						t.Fatal(err)
					}
					<-outgoing
					want = 0
				}
				if _, pending := s.lintSchedule.pending[uri]; !pending {
					t.Fatalf("%s did not invalidate project selection", event)
				}
				if err := s.flushDocumentDiagnostics(context.Background(), uri); err != nil {
					t.Fatal(err)
				}
				published := (<-outgoing).AsRequest().Params.(*lsproto.PublishDiagnosticsParams)
				if published.Uri != uri || len(published.Diagnostics) != want {
					t.Fatalf("%s diagnostics = %+v, want %d", event, published, want)
				}
			}
		})
	}
}

type cancelingDiagnosticFS struct {
	vfs.FS
	path   string
	cancel context.CancelFunc
}

func (fs *cancelingDiagnosticFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	if lintProgramLexicalPathID(path.AsString(), fs.FS) == lintProgramLexicalPathID(fs.path, fs.FS) {
		fs.cancel()
	}
	return fs.FS.ReadFile(path)
}

func TestQuickFixCancellationPreservesPendingDiagnostics(t *testing.T) {
	s, uri, outgoing := newPushDiagnosticsPluginFixture(t, "var value = 1;\n", config.RslintConfig{{
		LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./tsconfig.json"}}},
		Rules:           config.Rules{"no-var": "error"},
	}})
	s.scheduleLint(uri)
	scheduled := s.lintSchedule.pending[uri]
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fs := s.fs
	s.fs = &cancelingDiagnosticFS{FS: fs, path: tspath.ResolvePath(s.cwd, "tsconfig.json"), cancel: cancel}
	_, err := s.handleCodeAction(ctx, &lsproto.CodeActionParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
		Range:        lsproto.Range{End: lsproto.Position{Line: 1}},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("quick fix error = %v, want cancellation during project loading", err)
	}
	if len(outgoing) != 0 || len(s.diagnostics[uri]) != 0 {
		t.Fatal("canceled quick fix published diagnostics")
	}
	if s.lintSchedule.pending[uri] != scheduled {
		t.Fatal("canceled quick fix consumed or postponed background diagnostics")
	}
	if !s.lintPrograms.Usable() {
		t.Fatal("canceled quick fix disabled Program caching")
	}
	s.fs = fs
	if err := s.pushDiagnostics(context.Background(), uri); err != nil {
		t.Fatal(err)
	}
	published := (<-outgoing).AsRequest().Params.(*lsproto.PublishDiagnosticsParams)
	if published.Uri != uri || len(published.Diagnostics) != 1 {
		t.Fatalf("background diagnostics after cancellation = %+v", published)
	}
}

// ======== handleDidSave tests ========

func TestEditorDependencyInvalidatesPendingDiagnostics(t *testing.T) {
	for _, resident := range []bool{true, false} {
		t.Run(fmt.Sprintf("resident=%t", resident), func(t *testing.T) {
			const consumer = "import { value } from './dependency';\nexport const result = value.member;\n"
			const typed = "export const value = { member: 1 };\n"
			const unsafe = "export const value: any = {};\n"
			s, uri, outgoing := newPushDiagnosticsPluginFixture(t, consumer, config.RslintConfig{{
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./tsconfig.json"}}},
				Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
			}})
			s.lintPrograms.coverage.disabled = !resident
			dependencyPath := tspath.ResolvePath(s.cwd, "src/dependency.ts")
			dependencyURI := documentURIFromPath(dependencyPath)
			if err := os.WriteFile(dependencyPath, []byte(typed), 0o644); err != nil {
				t.Fatal(err)
			}
			for index, step := range []struct {
				event   string
				content string
				want    int
			}{
				{"open", unsafe, 1},
				{"change", typed, 0},
				{"change", unsafe, 1},
				{"close", "", 0},
			} {
				previous := s.prepareDiagnostics(context.Background(), uri)
				s.pendingDiagnosticResult = previous
				var err error
				switch step.event {
				case "open":
					err = s.handleDidOpen(context.Background(), &lsproto.DidOpenTextDocumentParams{
						TextDocument: &lsproto.TextDocumentItem{Uri: dependencyURI, Text: step.content, Version: 1},
					})
				case "change":
					err = s.handleDidChange(context.Background(), makeDidChangeParams(dependencyURI, int32(index+1), step.content))
				case "close":
					err = s.handleDidClose(context.Background(), &lsproto.DidCloseTextDocumentParams{
						TextDocument: lsproto.TextDocumentIdentifier{Uri: dependencyURI},
					})
					closed := (<-outgoing).AsRequest().Params.(*lsproto.PublishDiagnosticsParams)
					if closed.Uri != dependencyURI || len(closed.Diagnostics) != 0 {
						t.Fatal("close did not clear dependency diagnostics")
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				if s.pendingDiagnosticResult != nil {
					t.Fatalf("%s retained the consumer's obsolete result", step.event)
				}
				if scheduled, queued := s.lintSchedule.pending[uri]; !queued || scheduled.due.IsZero() {
					t.Fatalf("%s did not debounce the affected consumer", step.event)
				}
				previous.publish()
				if len(outgoing) != 0 {
					t.Fatalf("%s published stale dependency diagnostics", step.event)
				}
				// A quick fix must observe the dependency update without waiting for
				// the consumer's debounce deadline.
				if err := s.flushDocumentDiagnostics(context.Background(), uri); err != nil {
					t.Fatal(err)
				}
				published := (<-outgoing).AsRequest().Params.(*lsproto.PublishDiagnosticsParams)
				if published.Uri != uri || len(published.Diagnostics) != step.want {
					t.Fatalf("%s consumer diagnostics = %+v, want %d", step.event, published, step.want)
				}
			}
		})
	}
}

func TestSavedDependencyRefreshesOpenConsumers(t *testing.T) {
	for _, event := range []string{"save", "watch"} {
		t.Run(event, func(t *testing.T) {
			const consumer = "import { value } from './dependency';\nexport const result = value.member;\n"
			const typed = "export const value = { member: 1 };\n"
			fixture := newLintProgramStoreFixture(t, consumer)
			s := fixture.server
			s.initialized = true
			s.backgroundCtx = context.Background()
			s.outgoingQueue = make(chan *lsproto.Message, 32)
			s.lintPrograms = fixture.store
			dependencyPath := tspath.ResolvePath(s.cwd, "src/dependency.ts")
			dependencyURI := documentURIFromPath(dependencyPath)
			if err := os.WriteFile(dependencyPath, []byte(typed), 0o644); err != nil {
				t.Fatal(err)
			}
			s.documents[dependencyURI] = typed
			installJSConfigsForTest(s, map[string]config.RslintConfig{s.cwd: {{
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./tsconfig.json"}}},
				Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
			}}})
			if err := s.pushDiagnostics(context.Background(), fixture.sourceURI); err != nil {
				t.Fatal(err)
			}
			if got := len(s.diagnostics[fixture.sourceURI]); got != 0 {
				t.Fatalf("initial consumer diagnostics=%d", got)
			}
			for step, content := range []string{"export const value: any = {};\n", typed} {
				if err := s.handleDidChange(context.Background(), makeDidChangeParams(dependencyURI, int32(step+2), content)); err != nil {
					t.Fatal(err)
				}
				// The dependency's own diagnostics already update the shared Program.
				// Consumers still need publication even if no cache is invalidated.
				if err := s.pushDiagnostics(context.Background(), dependencyURI); err != nil {
					t.Fatal(err)
				}
				program := fixture.load(t)
				if err := os.WriteFile(dependencyPath, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				select {
				case <-s.refreshCh:
				default:
				}
				delete(s.lintSchedule.pending, fixture.sourceURI)
				var err error
				if event == "save" {
					err = s.handleDidSave(context.Background(), &lsproto.DidSaveTextDocumentParams{
						TextDocument: lsproto.TextDocumentIdentifier{Uri: dependencyURI}, Text: &content,
					})
				} else {
					err = s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
						Changes: []*lsproto.FileEvent{{Uri: dependencyURI, Type: lsproto.FileChangeTypeChanged}},
					})
				}
				if err != nil {
					t.Fatal(err)
				}
				scheduled, queued := s.lintSchedule.pending[fixture.sourceURI]
				if !queued || !scheduled.due.IsZero() {
					t.Fatal("saved dependency did not schedule consumer diagnostics")
				}
				if err := s.pushDiagnostics(context.Background(), fixture.sourceURI); err != nil {
					t.Fatal(err)
				}
				if got, want := len(s.diagnostics[fixture.sourceURI]), 1-step; got != want {
					t.Fatalf("refreshed consumer diagnostics=%d, want %d", got, want)
				}
				if fixture.load(t) != program {
					t.Fatal("diagnostic refresh rebuilt an already current Program")
				}
			}
		})
	}
}

func TestHandleDidSaveScopesRefreshToAffectedProjects(t *testing.T) {
	f := newMultiProjectStoreFixture(t)
	s := f.server
	s.initialized = true
	s.backgroundCtx = context.Background()
	s.outgoingQueue = make(chan *lsproto.Message, 64)

	const consumerText = "import { value } from './dependency';\nexport const result = value.member;\n"
	const typedDep = "export const value = { member: 1 };\n"
	const unsafeDep = "export const value: any = {};\n"
	const unrelatedText = "export const ok = 1;\n"
	const plainText = "export const plain = 1;\n"

	cfgA := f.writeFile(t, "pkg-a/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
	consumerPath := f.writeFile(t, "pkg-a/src/consumer.ts", consumerText)
	depPath := f.writeFile(t, "pkg-a/src/dependency.ts", typedDep)
	f.writeFile(t, "pkg-b/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
	unrelatedPath := f.writeFile(t, "pkg-b/src/unrelated.ts", unrelatedText)
	plainPath := f.writeFile(t, "plain/index.ts", plainText)

	consumerURI := documentURIFromPath(consumerPath)
	depURI := documentURIFromPath(depPath)
	unrelatedURI := documentURIFromPath(unrelatedPath)
	plainURI := documentURIFromPath(plainPath)

	s.documents[consumerURI] = consumerText
	s.documents[depURI] = typedDep
	s.documents[unrelatedURI] = unrelatedText
	s.documents[plainURI] = plainText

	installJSConfigsForTest(s, map[string]config.RslintConfig{
		s.cwd: {
			{
				Files:           []string{"pkg-a/**/*.ts"},
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./pkg-a/tsconfig.json"}}},
				Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
			},
			{
				Files:           []string{"pkg-b/**/*.ts"},
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./pkg-b/tsconfig.json"}}},
				Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
			},
			{
				Files: []string{"plain/**/*.ts"},
				Rules: config.Rules{"no-debugger": "error"},
			},
		},
	})
	select {
	case <-s.refreshCh:
	default:
	}

	for _, uri := range []lsproto.DocumentUri{consumerURI, depURI, unrelatedURI, plainURI} {
		if err := s.pushDiagnostics(context.Background(), uri); err != nil {
			t.Fatalf("initial pushDiagnostics(%s): %v", uri, err)
		}
	}
	if len(s.diagnostics[consumerURI]) != 0 || len(s.diagnostics[unrelatedURI]) != 0 {
		t.Fatalf("unexpected initial diagnostics: consumer=%d unrelated=%d", len(s.diagnostics[consumerURI]), len(s.diagnostics[unrelatedURI]))
	}
	genUnrelated := s.docGeneration[unrelatedURI]
	genPlain := s.docGeneration[plainURI]

	// Edit dependency in pkg-a, push its own diagnostics (updating shared Program),
	// write to disk, and save.
	if err := s.handleDidChange(context.Background(), makeDidChangeParams(depURI, 2, unsafeDep)); err != nil {
		t.Fatal(err)
	}
	if err := s.pushDiagnostics(context.Background(), depURI); err != nil {
		t.Fatal(err)
	}
	f.writeFile(t, "pkg-a/src/dependency.ts", unsafeDep)
	delete(s.lintSchedule.pending, consumerURI)
	delete(s.lintSchedule.pending, unrelatedURI)
	delete(s.lintSchedule.pending, plainURI)

	saved := unsafeDep
	if err := s.handleDidSave(context.Background(), &lsproto.DidSaveTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: depURI},
		Text:         &saved,
	}); err != nil {
		t.Fatal(err)
	}

	// Affected consumer and saved doc must be invalidated and immediately queued.
	for _, uri := range []lsproto.DocumentUri{consumerURI, depURI} {
		if _, stale := s.diagnostics[uri]; stale {
			t.Fatalf("didSave retained stale diagnostics for %s", uri)
		}
		if scheduled, queued := s.lintSchedule.pending[uri]; !queued || !scheduled.due.IsZero() {
			t.Fatalf("didSave did not queue immediate refresh for %s: queued=%v due=%v", uri, queued, scheduled.due)
		}
	}
	// Unrelated project and unrelated source-only document must stay untouched.
	if s.docGeneration[unrelatedURI] != genUnrelated {
		t.Fatalf("didSave in pkg-a invalidated unrelated pkg-b document generation: %d -> %d", genUnrelated, s.docGeneration[unrelatedURI])
	}
	if _, ok := s.diagnostics[unrelatedURI]; !ok {
		t.Fatal("didSave in pkg-a cleared diagnostics for unrelated pkg-b document")
	}
	if _, queued := s.lintSchedule.pending[unrelatedURI]; queued {
		t.Fatal("didSave in pkg-a queued refresh for unrelated pkg-b document")
	}
	if s.docGeneration[plainURI] != genPlain {
		t.Fatalf("didSave in pkg-a invalidated unrelated source-only document: %d -> %d", genPlain, s.docGeneration[plainURI])
	}
	if _, queued := s.lintSchedule.pending[plainURI]; queued {
		t.Fatal("didSave in pkg-a queued refresh for unrelated source-only document")
	}
	select {
	case <-s.refreshCh:
		t.Fatal("scoped didSave unexpectedly triggered workspace-wide refreshCh")
	default:
	}

	if err := s.pushDiagnostics(context.Background(), consumerURI); err != nil {
		t.Fatal(err)
	}
	if got := len(s.diagnostics[consumerURI]); got != 1 {
		t.Fatalf("refreshed consumer diagnostics = %d, want 1", got)
	}

	// An open document with unknown project membership must still be conservatively refreshed.
	unknownPath := f.writeFile(t, "pkg-a/src/unknown.ts", "export const u = 1;\n")
	unknownURI := documentURIFromPath(unknownPath)
	s.documents[unknownURI] = "export const u = 1;\n"
	if err := s.handleDidSave(context.Background(), &lsproto.DidSaveTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: depURI},
		Text:         &saved,
	}); err != nil {
		t.Fatal(err)
	}
	if scheduled, queued := s.lintSchedule.pending[unknownURI]; !queued || !scheduled.due.IsZero() {
		t.Fatalf("didSave did not conservatively queue unowned document: queued=%v due=%v", queued, scheduled.due)
	}
	if _, queued := s.lintSchedule.pending[unrelatedURI]; queued {
		t.Fatal("didSave queued unrelated pkg-b document alongside unknown document")
	}

	// Saving an open .json, .jsonc, .gitignore, or closed file must trigger a full workspace refresh.
	fullRefreshCases := []struct {
		name string
		path string
		open bool
		text string
	}{
		{
			name: "tsconfig.json",
			path: cfgA,
			open: true,
			text: `{"compilerOptions":{"noLib":true,"strict":true},"include":["src/**/*.ts"]}`,
		},
		{
			name: "tsconfig.base.jsonc",
			path: f.writeFile(t, "pkg-a/tsconfig.base.jsonc", `{"compilerOptions":{"strict":true}}`),
			open: true,
			text: `{"compilerOptions":{"strict":true}}`,
		},
		{
			name: ".gitignore",
			path: f.writeFile(t, ".gitignore", "dist/\n"),
			open: true,
			text: "dist/\n",
		},
		{
			name: "closed script",
			path: f.writeFile(t, "pkg-a/src/closed.ts", "export const closed = 1;\n"),
			open: false,
			text: "export const closed = 1;\n",
		},
	}
	for _, tc := range fullRefreshCases {
		if err := s.pushDiagnostics(context.Background(), unrelatedURI); err != nil {
			t.Fatal(err)
		}
		saveURI := documentURIFromPath(tc.path)
		if tc.open {
			s.documents[saveURI] = tc.text
		} else {
			delete(s.documents, saveURI)
		}
		text := tc.text
		if err := s.handleDidSave(context.Background(), &lsproto.DidSaveTextDocumentParams{
			TextDocument: lsproto.TextDocumentIdentifier{Uri: saveURI},
			Text:         &text,
		}); err != nil {
			t.Fatalf("handleDidSave(%s): %v", tc.name, err)
		}
		select {
		case <-s.refreshCh:
		default:
			t.Fatalf("saving %s did not trigger full workspace refresh", tc.name)
		}
		if _, stale := s.diagnostics[unrelatedURI]; stale {
			t.Fatalf("saving %s did not invalidate open diagnostics", tc.name)
		}
	}
}

func TestHandleDidChangeWatchedFilesScopesOpenSaveEchoToAffectedProject(t *testing.T) {
	f := newMultiProjectStoreFixture(t)
	s := f.server
	s.initialized = true
	s.backgroundCtx = context.Background()
	s.outgoingQueue = make(chan *lsproto.Message, 64)

	const consumerText = "import { value } from './dependency';\nexport const result = value.member;\n"
	const typedDep = "export const value = { member: 1 };\n"
	const unsafeDep = "export const value: any = {};\n"
	const unrelatedText = "export const ok = 1;\n"

	f.writeFile(t, "pkg-a/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
	consumerPath := f.writeFile(t, "pkg-a/src/consumer.ts", consumerText)
	depPath := f.writeFile(t, "pkg-a/src/dependency.ts", typedDep)
	f.writeFile(t, "pkg-b/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
	unrelatedPath := f.writeFile(t, "pkg-b/src/unrelated.ts", unrelatedText)

	consumerURI := documentURIFromPath(consumerPath)
	depURI := documentURIFromPath(depPath)
	unrelatedURI := documentURIFromPath(unrelatedPath)
	s.documents[consumerURI] = consumerText
	s.documents[depURI] = typedDep
	s.documents[unrelatedURI] = unrelatedText

	installJSConfigsForTest(s, map[string]config.RslintConfig{
		s.cwd: {
			{
				Files:           []string{"pkg-a/**/*.ts"},
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./pkg-a/tsconfig.json"}}},
				Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
			},
			{
				Files:           []string{"pkg-b/**/*.ts"},
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./pkg-b/tsconfig.json"}}},
				Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
			},
		},
	})
	select {
	case <-s.refreshCh:
	default:
	}

	for _, uri := range []lsproto.DocumentUri{consumerURI, depURI, unrelatedURI} {
		if err := s.pushDiagnostics(context.Background(), uri); err != nil {
			t.Fatal(err)
		}
	}
	genUnrelated := s.docGeneration[unrelatedURI]
	keyB := s.lintPrograms.documentPrograms[unrelatedURI]
	programB := s.lintPrograms.programs[keyB].program

	// Edit open dependency in pkg-a, save to disk, and deliver the open-file
	// watcher Changed echo (Ctrl+S): must refresh pkg-a without touching pkg-b.
	s.documents[depURI] = unsafeDep
	f.writeFile(t, "pkg-a/src/dependency.ts", unsafeDep)
	clear(s.lintSchedule.pending)
	if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
		Changes: []*lsproto.FileEvent{{
			Uri:  depURI,
			Type: lsproto.FileChangeTypeChanged,
		}},
	}); err != nil {
		t.Fatal(err)
	}

	if scheduled, queued := s.lintSchedule.pending[consumerURI]; !queued || !scheduled.due.IsZero() {
		t.Fatalf("open save watcher echo did not queue consumer: queued=%v due=%v", queued, scheduled.due)
	}
	if s.docGeneration[unrelatedURI] != genUnrelated {
		t.Fatal("open save watcher echo in pkg-a invalidated unrelated pkg-b document")
	}
	if _, queued := s.lintSchedule.pending[unrelatedURI]; queued {
		t.Fatal("open save watcher echo in pkg-a queued unrelated pkg-b document")
	}
	if s.lintPrograms.programs[keyB] == nil || s.lintPrograms.programs[keyB].program != programB {
		t.Fatal("open save watcher echo in pkg-a disrupted pkg-b resident Program")
	}
	select {
	case <-s.refreshCh:
		t.Fatal("scoped open save watcher echo triggered workspace-wide refreshCh")
	default:
	}

	if err := s.pushDiagnostics(context.Background(), consumerURI); err != nil {
		t.Fatal(err)
	}
	if got := len(s.diagnostics[consumerURI]); got != 1 {
		t.Fatalf("consumer diagnostics after open save watcher echo = %d, want 1", got)
	}

	// A non-open script change inside pkg-a must invalidate only pkg-a while
	// keeping unrelated pkg-b resident and avoiding a workspace-wide refresh.
	externalPath := f.writeFile(t, "pkg-a/src/closed.ts", "export const closed = 1;\n")
	keyA := s.lintPrograms.documentPrograms[consumerURI]
	clear(s.lintSchedule.pending)
	if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
		Changes: []*lsproto.FileEvent{{
			Uri:  documentURIFromPath(externalPath),
			Type: lsproto.FileChangeTypeChanged,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if s.lintPrograms.programs[keyA] != nil {
		t.Fatal("non-open watched script change in pkg-a retained stale pkg-a Program")
	}
	if s.lintPrograms.programs[keyB] == nil || s.lintPrograms.programs[keyB].program != programB {
		t.Fatal("non-open watched script change in pkg-a disrupted unrelated pkg-b Program")
	}
	if _, queued := s.lintSchedule.pending[consumerURI]; !queued {
		t.Fatal("non-open watched script change in pkg-a did not queue consumer")
	}
	if s.docGeneration[unrelatedURI] != genUnrelated {
		t.Fatal("non-open watched script change in pkg-a invalidated unrelated pkg-b")
	}
	select {
	case <-s.refreshCh:
		t.Fatal("scoped non-open watched script change triggered workspace-wide refreshCh")
	default:
	}

	// Config/manifest changes conservatively trigger full invalidation.
	if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
		Changes: []*lsproto.FileEvent{{
			Uri:  documentURIFromPath(tspath.ResolvePath(s.cwd, "pkg-a/tsconfig.json")),
			Type: lsproto.FileChangeTypeChanged,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.refreshCh:
	default:
		t.Fatal("watched tsconfig change did not trigger RefreshDiagnostics")
	}
	if len(s.lintPrograms.programs) != 0 {
		t.Fatal("watched tsconfig change retained stale resident Programs")
	}
}

func TestHandleDidChangeWatchedFilesRefreshesSourceOnlyOnWatchedDirectoryCreateDelete(t *testing.T) {
	f := newMultiProjectStoreFixture(t)
	s := f.server
	s.initialized = true
	s.backgroundCtx = context.Background()
	s.outgoingQueue = make(chan *lsproto.Message, 64)

	const indexText = "import { helper } from './utils/helper.js';\nexport const out = helper;\n"
	const unrelatedText = "export const other = 1;\n"

	indexPath := f.writeFile(t, "src/index.js", indexText)
	utilsDir := tspath.ResolvePath(f.root, "src/utils")
	f.writeFile(t, "src/utils/helper.js", "export const helper = 1;\n")
	unrelatedPath := f.writeFile(t, "other/unrelated.js", unrelatedText)

	indexURI := documentURIFromPath(indexPath)
	unrelatedURI := documentURIFromPath(unrelatedPath)
	s.documents[indexURI] = indexText
	s.documents[unrelatedURI] = unrelatedText

	installJSConfigsForTest(s, map[string]config.RslintConfig{
		s.cwd: {{
			Files:   []string{"**/*.js"},
			Plugins: []string{"import"},
			Rules:   config.Rules{"import/no-unresolved": "error"},
		}},
	})
	select {
	case <-s.refreshCh:
	default:
	}

	if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
		t.Fatal(err)
	}
	if err := s.pushDiagnostics(context.Background(), unrelatedURI); err != nil {
		t.Fatal(err)
	}
	if got := len(s.diagnostics[indexURI]); got != 0 {
		t.Fatalf("initial source-only diagnostics = %d, want 0", got)
	}
	genIndex := s.docGeneration[indexURI]

	// Deleting directory src/utils must refresh src/index.js so unresolved
	// import diagnostics appear accurately.
	if err := os.RemoveAll(utilsDir); err != nil {
		t.Fatal(err)
	}
	if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
		Changes: []*lsproto.FileEvent{{
			Uri:  documentURIFromPath(utilsDir),
			Type: lsproto.FileChangeTypeDeleted,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.refreshCh:
	default:
		t.Fatal("deleting dependency dir did not trigger RefreshDiagnostics")
	}
	if s.docGeneration[indexURI] <= genIndex {
		t.Fatalf("source-only importer generation = %d, want > %d", s.docGeneration[indexURI], genIndex)
	}

	if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
		t.Fatal(err)
	}
	if got := len(s.diagnostics[indexURI]); got != 1 {
		t.Fatalf("source-only diagnostics after deleting utils dir = %d, want 1", got)
	}
	genIndex = s.docGeneration[indexURI]

	// Moving/creating directory src/utils back into place must refresh src/index.js
	// and clear the unresolved import.
	stagedDir := tspath.ResolvePath(f.root, "staged-utils")
	f.writeFile(t, "staged-utils/helper.js", "export const helper = 2;\n")
	if err := os.Rename(stagedDir, utilsDir); err != nil {
		t.Fatal(err)
	}
	if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
		Changes: []*lsproto.FileEvent{{
			Uri:  documentURIFromPath(utilsDir),
			Type: lsproto.FileChangeTypeCreated,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.refreshCh:
	default:
		t.Fatal("creating dependency dir did not trigger RefreshDiagnostics")
	}
	if s.docGeneration[indexURI] <= genIndex {
		t.Fatalf("source-only importer generation = %d, want > %d", s.docGeneration[indexURI], genIndex)
	}
	if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
		t.Fatal(err)
	}
	if got := len(s.diagnostics[indexURI]); got != 0 {
		t.Fatalf("source-only diagnostics after recreating utils dir = %d, want 0", got)
	}
}

func TestHandleDidSave_DoesNotOverwriteNewerDidChange(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/test.ts")

	if err := s.handleDidOpen(ctx, &lsproto.DidOpenTextDocumentParams{
		TextDocument: &lsproto.TextDocumentItem{
			Uri:     uri,
			Version: 1,
			Text:    "older saved content",
		},
	}); err != nil {
		t.Fatalf("handleDidOpen failed: %v", err)
	}
	if err := s.handleDidChange(ctx, makeDidChangeParams(uri, 2, "newer unsaved content")); err != nil {
		t.Fatalf("handleDidChange failed: %v", err)
	}

	savedText := "older saved content"
	err := s.handleDidSave(ctx, &lsproto.DidSaveTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
		Text:         &savedText,
	})
	if err != nil {
		t.Fatalf("handleDidSave failed: %v", err)
	}

	if s.documents[uri] != "newer unsaved content" {
		t.Errorf("document content = %q, want newer didChange content", s.documents[uri])
	}
}

func TestHandleDidSave_DoesNotOpenUntrackedDocument(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/untracked.ts")
	savedText := "saved content"

	if err := s.handleDidSave(ctx, &lsproto.DidSaveTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
		Text:         &savedText,
	}); err != nil {
		t.Fatalf("handleDidSave failed: %v", err)
	}

	if _, open := s.documents[uri]; open {
		t.Error("didSave must not add an untracked document to the open-document mirror")
	}
}

func TestShouldForwardDidSave(t *testing.T) {
	matchingText := "current content"
	staleText := "older content"
	tests := []struct {
		name           string
		currentContent string
		open           bool
		savedText      *string
		want           bool
	}{
		{
			name:           "matching open document",
			currentContent: matchingText,
			open:           true,
			savedText:      &matchingText,
			want:           true,
		},
		{
			name:           "stale open document",
			currentContent: matchingText,
			open:           true,
			savedText:      &staleText,
			want:           false,
		},
		{
			name:      "untracked document",
			open:      false,
			savedText: &staleText,
			want:      true,
		},
		{
			name:           "client omitted text",
			currentContent: matchingText,
			open:           true,
			savedText:      nil,
			want:           true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldForwardDidSave(tt.currentContent, tt.open, tt.savedText); got != tt.want {
				t.Fatalf("shouldForwardDidSave() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestHandleDidSave_NilText(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/test.ts")
	s.documents[uri] = "existing content"

	err := s.handleDidSave(ctx, &lsproto.DidSaveTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
		Text:         nil,
	})
	if err != nil {
		t.Fatalf("handleDidSave failed: %v", err)
	}

	// Content should remain unchanged when Text is nil
	if s.documents[uri] != "existing content" {
		t.Errorf("content changed unexpectedly to %q", s.documents[uri])
	}
}

// ======== handleDidClose tests ========

func TestHandleDidClose(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/test.ts")

	s.documents[uri] = "some content"
	s.diagnostics[uri] = []rule.RuleDiagnostic{{RuleName: "test-rule"}}

	err := s.handleDidClose(ctx, &lsproto.DidCloseTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
	})
	if err != nil {
		t.Fatalf("handleDidClose failed: %v", err)
	}

	if _, ok := s.documents[uri]; ok {
		t.Error("document should be removed after didClose")
	}
	if _, ok := s.diagnostics[uri]; ok {
		t.Error("diagnostics should be removed after didClose")
	}
}

func TestHandleDidClose_NonexistentDocument(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/never-opened.ts")

	// Closing a document that was never opened should not panic
	err := s.handleDidClose(ctx, &lsproto.DidCloseTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
	})
	if err != nil {
		t.Fatalf("handleDidClose failed: %v", err)
	}

	if len(s.documents) != 0 {
		t.Errorf("documents map should remain empty, got %d entries", len(s.documents))
	}
}

func TestHandleDidClose_OtherDocumentsUntouched(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri1 := lsproto.DocumentUri("file:///project/a.ts")
	uri2 := lsproto.DocumentUri("file:///project/b.ts")

	s.documents[uri1] = "content a"
	s.documents[uri2] = "content b"
	s.diagnostics[uri1] = []rule.RuleDiagnostic{{RuleName: "rule-a"}}
	s.diagnostics[uri2] = []rule.RuleDiagnostic{{RuleName: "rule-b"}}

	_ = s.handleDidClose(ctx, &lsproto.DidCloseTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri1},
	})

	if _, ok := s.documents[uri1]; ok {
		t.Error("uri1 document should be removed")
	}
	if s.documents[uri2] != "content b" {
		t.Error("uri2 document should be untouched")
	}
	if _, ok := s.diagnostics[uri1]; ok {
		t.Error("uri1 diagnostics should be removed")
	}
	if len(s.diagnostics[uri2]) != 1 {
		t.Error("uri2 diagnostics should be untouched")
	}
}

// ======== lifecycle / integration tests ========

func TestDocumentLifecycle_OpenChangeClose(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/test.ts")

	// Open
	_ = s.handleDidOpen(ctx, &lsproto.DidOpenTextDocumentParams{
		TextDocument: &lsproto.TextDocumentItem{Uri: uri, Text: "v1", Version: 1},
	})
	if s.documents[uri] != "v1" {
		t.Fatalf("after open: content = %q, want %q", s.documents[uri], "v1")
	}

	// Change
	_ = s.handleDidChange(ctx, makeDidChangeParams(uri, 2, "v2"))
	if s.documents[uri] != "v2" {
		t.Fatalf("after change: content = %q, want %q", s.documents[uri], "v2")
	}

	// Save
	saved := "v2"
	_ = s.handleDidSave(ctx, &lsproto.DidSaveTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
		Text:         &saved,
	})
	if s.documents[uri] != "v2" {
		t.Fatalf("after save: content = %q, want %q", s.documents[uri], "v2")
	}

	// Close
	_ = s.handleDidClose(ctx, &lsproto.DidCloseTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
	})
	if _, ok := s.documents[uri]; ok {
		t.Fatal("after close: document should be removed")
	}
}

func TestMultipleDocuments_IndependentLifecycles(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uriA := lsproto.DocumentUri("file:///project/a.ts")
	uriB := lsproto.DocumentUri("file:///project/b.ts")

	// Open both
	_ = s.handleDidOpen(ctx, &lsproto.DidOpenTextDocumentParams{
		TextDocument: &lsproto.TextDocumentItem{Uri: uriA, Text: "a-v1", Version: 1},
	})
	_ = s.handleDidOpen(ctx, &lsproto.DidOpenTextDocumentParams{
		TextDocument: &lsproto.TextDocumentItem{Uri: uriB, Text: "b-v1", Version: 1},
	})

	// Change A only
	_ = s.handleDidChange(ctx, makeDidChangeParams(uriA, 2, "a-v2"))

	if s.documents[uriA] != "a-v2" {
		t.Errorf("A should be updated, got %q", s.documents[uriA])
	}
	if s.documents[uriB] != "b-v1" {
		t.Errorf("B should be unchanged, got %q", s.documents[uriB])
	}

	// Change B only
	_ = s.handleDidChange(ctx, makeDidChangeParams(uriB, 2, "b-v2"))

	if s.documents[uriA] != "a-v2" {
		t.Errorf("A should still be a-v2, got %q", s.documents[uriA])
	}
	if s.documents[uriB] != "b-v2" {
		t.Errorf("B should be updated, got %q", s.documents[uriB])
	}

	// Close A, B should remain
	_ = s.handleDidClose(ctx, &lsproto.DidCloseTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uriA},
	})

	if _, ok := s.documents[uriA]; ok {
		t.Error("A should be removed")
	}
	if s.documents[uriB] != "b-v2" {
		t.Errorf("B should still be b-v2, got %q", s.documents[uriB])
	}
}

func TestRapidChanges_VersionTracking(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/test.ts")

	// Open
	_ = s.handleDidOpen(ctx, &lsproto.DidOpenTextDocumentParams{
		TextDocument: &lsproto.TextDocumentItem{Uri: uri, Text: "initial", Version: 1},
	})

	// Simulate typing "hello" character by character — 5 rapid didChange events
	texts := []string{"h", "he", "hel", "hell", "hello"}
	for i, text := range texts {
		_ = s.handleDidChange(ctx, makeDidChangeParams(uri, int32(i+2), text))
	}

	// Only the final content should matter
	if s.documents[uri] != "hello" {
		t.Errorf("after rapid typing: content = %q, want %q", s.documents[uri], "hello")
	}
}

// newTestServerWithQueue creates a Server with an outgoingQueue so that
// PublishDiagnostics calls can be verified via the returned channel.
func newTestServerWithQueue() (*Server, chan *lsproto.Message) {
	queue := make(chan *lsproto.Message, 10)
	return &Server{
		jsConfigs:              make(map[string]config.RslintConfig),
		ruleCatalog:            rules.All(),
		documents:              make(map[lsproto.DocumentUri]string),
		diagnostics:            make(map[lsproto.DocumentUri][]rule.RuleDiagnostic),
		outgoingQueue:          queue,
		backgroundCtx:          context.Background(),
		refreshCh:              make(chan struct{}, 1),
		pluginResultCh:         make(chan pluginLintResult, 16),
		docGeneration:          make(map[lsproto.DocumentUri]uint64),
		inflightPluginDispatch: make(map[lsproto.DocumentUri]*pluginDispatchHandle),
	}, queue
}

func TestHandleDidCloseNoPublishBeforeInitialization(t *testing.T) {
	s, queue := newTestServerWithQueue()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/test.ts")

	s.documents[uri] = "some content"
	s.diagnostics[uri] = []rule.RuleDiagnostic{{RuleName: "test-rule"}}

	err := s.handleDidClose(ctx, &lsproto.DidCloseTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
	})
	if err != nil {
		t.Fatalf("handleDidClose failed: %v", err)
	}

	// Before initialization, no PublishDiagnostics should be sent
	select {
	case msg := <-queue:
		t.Fatalf("unexpected message before initialization: %v", msg)
	default:
		// good — no message sent
	}

	// State should still be cleaned up
	if _, ok := s.documents[uri]; ok {
		t.Error("document should be removed after didClose")
	}
	if _, ok := s.diagnostics[uri]; ok {
		t.Error("diagnostics should be removed after didClose")
	}
}

func TestPublishDiagnostics_EmptySlice(t *testing.T) {
	s, queue := newTestServerWithQueue()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/test.ts")

	err := s.PublishDiagnostics(ctx, &lsproto.PublishDiagnosticsParams{
		Uri:         uri,
		Diagnostics: []*lsproto.Diagnostic{},
	})
	if err != nil {
		t.Fatalf("PublishDiagnostics failed: %v", err)
	}

	// Verify a message was sent to the queue
	select {
	case msg := <-queue:
		if msg == nil {
			t.Fatal("expected non-nil message")
		}
	default:
		t.Fatal("expected a message in the outgoing queue")
	}
}

// ======== debounce tests ========

func TestDiagnosticSchedulerIndependentDeadlines(t *testing.T) {
	now := time.Unix(1, 0)
	var q diagnosticScheduler
	const a = lsproto.DocumentUri("file:///project/a.ts")
	const b = lsproto.DocumentUri("file:///project/b.ts")
	q.schedule(a, now.Add(lintDebounceDelay))
	q.schedule(b, now.Add(lintDebounceDelay))
	q.schedule(a, now.Add(2*lintDebounceDelay))
	if len(q.pending) != 2 {
		t.Fatal("rescheduling duplicated a document")
	}
	if uri, delay, ok := q.next(now); !ok || uri != "" || delay != lintDebounceDelay {
		t.Fatalf("next deadline = %q, %v, %v", uri, delay, ok)
	}
	if uri, delay, ok := q.next(now.Add(lintDebounceDelay)); !ok || uri != b || delay != 0 {
		t.Fatalf("editing A postponed ready B: %q, %v, %v", uri, delay, ok)
	}
	delete(q.pending, b)
	q.schedule(b, time.Time{})
	if uri, _, _ := q.next(now.Add(2 * lintDebounceDelay)); uri != a {
		t.Fatalf("new work overtook the older ready document: %q", uri)
	}
}

func TestHandleDidClose_CleansPendingLint(t *testing.T) {
	s := newTestServer()
	uri := lsproto.DocumentUri("file:///project/test.ts")
	s.documents[uri] = "const x = 1;"
	s.scheduleLint(uri)
	if err := s.handleDidClose(context.Background(), &lsproto.DidCloseTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, pending := s.lintSchedule.next(time.Now().Add(time.Second)); pending {
		t.Fatal("closed document still has a scheduled diagnostic")
	}
	if _, open := s.documents[uri]; open {
		t.Fatal("closed document remained in the editor overlay")
	}
}

func TestHandleDidChange_UsesDebounce(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/test.ts")
	s.documents[uri] = "const x = 1;"

	_ = s.handleDidChange(ctx, makeDidChangeParams(uri, 2, "const x = 2;"))

	// Content should be updated immediately
	if s.documents[uri] != "const x = 2;" {
		t.Errorf("content = %q, want %q", s.documents[uri], "const x = 2;")
	}

	// With uninitialized server, no debounce should be scheduled
	if len(s.lintSchedule.pending) != 0 {
		t.Error("no pending URIs expected before initialization")
	}

}

// ======== getConfigForURI tests ========

func TestNearestJSConfigKey_UsesFilesystemCaseSensitivity(t *testing.T) {
	s := newTestServer()
	s.fs = &caseInsensitiveLSPTestFS{mockFS: mockFS{files: map[string]bool{}}}
	installJSConfigsForTest(s, map[string]config.RslintConfig{
		"C:/Repo":              {{Rules: config.Rules{"root": "error"}}},
		"C:/Repo/Packages/App": {{Rules: config.Rules{"nested": "error"}}},
	})

	key, ok := s.nearestJSConfigKey("file:///c:/repo/packages/app/src/index.ts")
	if !ok || key != "C:/Repo/Packages/App" {
		t.Fatalf("nearest key = %q, %v; want nested config", key, ok)
	}
	cfg, _, isJS := s.getConfigForURI("file:///c:/repo/packages/app/src/index.ts")
	if !isJS || cfg[0].Rules["nested"] != "error" {
		t.Fatalf("getConfigForURI selected %v, isJS=%v", cfg, isJS)
	}
}

func TestNearestJSConfigKey_HandlesUNCAndFilesystemRoot(t *testing.T) {
	s := newTestServer()
	s.fs = &caseInsensitiveLSPTestFS{mockFS: mockFS{files: map[string]bool{}}}
	installJSConfigsForTest(s, map[string]config.RslintConfig{
		"/":                         {{Rules: config.Rules{"root": "error"}}},
		"//Server/Share/Repository": {{Rules: config.Rules{"unc": "error"}}},
	})

	if key, ok := s.nearestJSConfigKey("file://server/share/repository/src/a.ts"); !ok || key != "//Server/Share/Repository" {
		t.Fatalf("UNC nearest key = %q, %v", key, ok)
	}
	if key, ok := s.nearestJSConfigKey("file:///outside.ts"); !ok || key != "/" {
		t.Fatalf("filesystem-root nearest key = %q, %v", key, ok)
	}
}

func TestGetConfigForURI_ClosestJSConfig(t *testing.T) {
	s := newTestServer()

	rootRule := config.ConfigEntry{Rules: map[string]any{"no-console": "error"}}
	fooRule := config.ConfigEntry{Rules: map[string]any{"no-console": "warn"}}
	installJSConfigsForTest(s, map[string]config.RslintConfig{
		"/project":              {rootRule},
		"/project/packages/foo": {fooRule},
	})

	// File in foo should use foo's config, cwd = foo's directory
	fooCfg, fooCwd, _ := s.getConfigForURI("file:///project/packages/foo/src/index.ts")
	if len(fooCfg) != 1 || fooCfg[0].Rules["no-console"] != "warn" {
		t.Errorf("foo file should use foo config, got %v", fooCfg)
	}
	if fooCwd != "/project/packages/foo" {
		t.Errorf("foo cwd should be /project/packages/foo, got %q", fooCwd)
	}

	// File in bar should use root config, cwd = root directory
	barCfg, barCwd, _ := s.getConfigForURI("file:///project/packages/bar/src/index.ts")
	if len(barCfg) != 1 || barCfg[0].Rules["no-console"] != "error" {
		t.Errorf("bar file should use root config, got %v", barCfg)
	}
	if barCwd != "/project" {
		t.Errorf("bar cwd should be /project, got %q", barCwd)
	}
}

func TestGetConfigForURI_EmptyRootBoundaryProtectsWorkspaceFallback(t *testing.T) {
	s := newTestServer()
	installJSConfigsForTest(s, map[string]config.RslintConfig{
		"/project": {},
		"/project/packages/app": {{
			Rules: map[string]any{"no-console": "error"},
		}},
	})

	rootCfg, rootCwd, rootIsJS := s.getConfigForURI("file:///project/src/index.ts")
	if len(rootCfg) != 0 || rootCwd != "/project" || !rootIsJS {
		t.Fatalf("root file must use empty JS boundary: cfg=%v cwd=%q isJS=%v", rootCfg, rootCwd, rootIsJS)
	}

	nestedCfg, nestedCwd, nestedIsJS := s.getConfigForURI("file:///project/packages/app/src/index.ts")
	if len(nestedCfg) != 1 || nestedCfg[0].Rules["no-console"] != "error" ||
		nestedCwd != "/project/packages/app" || !nestedIsJS {
		t.Fatalf("nested file must use nested JS config: cfg=%v cwd=%q isJS=%v", nestedCfg, nestedCwd, nestedIsJS)
	}

	outsideCfg, outsideCwd, outsideIsJS := s.getConfigForURI("file:///other/src/index.ts")
	if len(outsideCfg) != 0 || outsideCwd != s.cwd || outsideIsJS {
		t.Fatalf("file outside config boundaries must use empty workspace fallback: cfg=%v cwd=%q isCatalog=%v", outsideCfg, outsideCwd, outsideIsJS)
	}
}

func TestGetConfigForURI_NoConfig(t *testing.T) {
	s := newTestServer()

	cfg, _, _ := s.getConfigForURI("file:///project/src/index.ts")
	if cfg != nil {
		t.Errorf("should return nil when no config exists, got %v", cfg)
	}
}

func TestGetConfigForURI_DeeplyNestedFile(t *testing.T) {
	s := newTestServer()

	rootRule := config.ConfigEntry{Rules: map[string]any{"no-console": "error"}}
	installJSConfigsForTest(s, map[string]config.RslintConfig{
		"/project": {rootRule},
	})

	// Deeply nested file should still find root config
	cfg, _, _ := s.getConfigForURI("file:///project/a/b/c/d/e/f/index.ts")
	if len(cfg) != 1 || cfg[0].Rules["no-console"] != "error" {
		t.Errorf("deeply nested file should find root config, got %v", cfg)
	}
}

func TestGetConfigForURI_FileAtConfigDir(t *testing.T) {
	s := newTestServer()

	rootRule := config.ConfigEntry{Rules: map[string]any{"no-console": "error"}}
	installJSConfigsForTest(s, map[string]config.RslintConfig{
		"/project": {rootRule},
	})

	// File in the same directory as config
	cfg, _, _ := s.getConfigForURI("file:///project/index.ts")
	if len(cfg) != 1 || cfg[0].Rules["no-console"] != "error" {
		t.Errorf("file at config dir should use that config, got %v", cfg)
	}
}

func TestGetConfigForURI_MonorepoMultiplePackages(t *testing.T) {
	s := newTestServer()

	// Simulate a monorepo with root config + 3 sub-package configs
	rootRule := config.ConfigEntry{Rules: map[string]any{"no-console": "error", "no-debugger": "error"}}
	fooRule := config.ConfigEntry{Rules: map[string]any{"no-console": "warn"}}
	barRule := config.ConfigEntry{Rules: map[string]any{"no-console": "off"}}
	bazRule := config.ConfigEntry{Rules: map[string]any{"no-console": "error", "no-eval": "error"}}

	installJSConfigsForTest(s, map[string]config.RslintConfig{
		"/monorepo":              {rootRule},
		"/monorepo/packages/foo": {fooRule},
		"/monorepo/packages/bar": {barRule},
		"/monorepo/packages/baz": {bazRule},
	})

	tests := []struct {
		name     string
		uri      lsproto.DocumentUri
		wantRule string // expected value of "no-console"
		wantLen  int    // expected number of entries
	}{
		{"foo file uses foo config", "file:///monorepo/packages/foo/src/index.ts", "warn", 1},
		{"foo nested file uses foo config", "file:///monorepo/packages/foo/src/utils/helper.ts", "warn", 1},
		{"bar file uses bar config", "file:///monorepo/packages/bar/src/index.ts", "off", 1},
		{"baz file uses baz config", "file:///monorepo/packages/baz/src/index.ts", "error", 1},
		{"root file uses root config", "file:///monorepo/src/index.ts", "error", 1},
		{"unknown package uses root config", "file:///monorepo/packages/qux/src/index.ts", "error", 1},
		{"file outside monorepo has no config", "file:///other-project/src/index.ts", "", 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, _, _ := s.getConfigForURI(tt.uri)
			if tt.wantLen == 0 {
				if cfg != nil {
					t.Errorf("expected nil config, got %v", cfg)
				}
				return
			}
			if len(cfg) != tt.wantLen {
				t.Fatalf("expected %d entries, got %d", tt.wantLen, len(cfg))
			}
			if cfg[0].Rules["no-console"] != tt.wantRule {
				t.Errorf("no-console = %v, want %v", cfg[0].Rules["no-console"], tt.wantRule)
			}
		})
	}
}

func TestGetConfigForURI_NestedConfigs(t *testing.T) {
	s := newTestServer()

	// 3-level nesting: root → packages/foo → packages/foo/sub
	installJSConfigsForTest(s, map[string]config.RslintConfig{
		"/project": {
			{Rules: map[string]any{"level": "root"}},
		},
		"/project/packages/foo": {
			{Rules: map[string]any{"level": "foo"}},
		},
		"/project/packages/foo/sub": {
			{Rules: map[string]any{"level": "sub"}},
		},
	})

	// File in sub should use sub's config (closest)
	cfg, cwd, _ := s.getConfigForURI("file:///project/packages/foo/sub/src/index.ts")
	if cfg[0].Rules["level"] != "sub" {
		t.Errorf("sub file should use sub config, got %v", cfg[0].Rules["level"])
	}
	if cwd != "/project/packages/foo/sub" {
		t.Errorf("sub cwd should be /project/packages/foo/sub, got %q", cwd)
	}

	// File in foo (but not in sub) should use foo's config
	cfg, cwd, _ = s.getConfigForURI("file:///project/packages/foo/src/index.ts")
	if cfg[0].Rules["level"] != "foo" {
		t.Errorf("foo file should use foo config, got %v", cfg[0].Rules["level"])
	}
	if cwd != "/project/packages/foo" {
		t.Errorf("foo cwd should be /project/packages/foo, got %q", cwd)
	}

	// File at root should use root config
	cfg, cwd, _ = s.getConfigForURI("file:///project/src/index.ts")
	if cfg[0].Rules["level"] != "root" {
		t.Errorf("root file should use root config, got %v", cfg[0].Rules["level"])
	}
	if cwd != "/project" {
		t.Errorf("root cwd should be /project, got %q", cwd)
	}
}

func TestGetConfigForURI_WindowsURI(t *testing.T) {
	s := newTestServer()
	s.fs = &caseInsensitiveLSPTestFS{}

	installJSConfigsForTest(s, map[string]config.RslintConfig{
		"C:/Users/project": {
			{Rules: map[string]any{"no-console": "error"}},
		},
	})

	cfg, cwd, _ := s.getConfigForURI("file:///C:/Users/project/src/index.ts")
	if len(cfg) != 1 || cfg[0].Rules["no-console"] != "error" {
		t.Errorf("Windows URI should match, got %v", cfg)
	}
	if cwd != "C:/Users/project" {
		t.Errorf("Windows cwd should be C:/Users/project, got %q", cwd)
	}
}

func TestGetConfigForURI_PercentEncodedPaths(t *testing.T) {
	s := newTestServer()

	installJSConfigsForTest(s, map[string]config.RslintConfig{
		"/Users/John Doe/my project": {
			{Rules: map[string]any{"no-console": "error"}},
		},
	})

	// File in a subdirectory — walk up should match the encoded config key
	cfg, cwd, _ := s.getConfigForURI("file:///Users/John%20Doe/my%20project/src/index.ts")
	if len(cfg) != 1 || cfg[0].Rules["no-console"] != "error" {
		t.Errorf("Percent-encoded URI should match config, got %v", cfg)
	}
	// cwd should be decoded for filesystem use
	if cwd != "/Users/John Doe/my project" {
		t.Errorf("cwd should be decoded path, got %q", cwd)
	}

	// Deeply nested file — walk must traverse multiple encoded segments
	cfg2, cwd2, _ := s.getConfigForURI("file:///Users/John%20Doe/my%20project/src/components/deep/file.ts")
	if len(cfg2) != 1 || cfg2[0].Rules["no-console"] != "error" {
		t.Errorf("Deeply nested file in encoded path should match config, got %v", cfg2)
	}
	if cwd2 != "/Users/John Doe/my project" {
		t.Errorf("deep file cwd should be decoded, got %q", cwd2)
	}

	// File outside the config dir should fallback
	cfg3, _, _ := s.getConfigForURI("file:///Users/John%20Doe/other%20project/src/file.ts")
	if len(cfg3) != 0 {
		t.Errorf("File outside config dir should use the empty workspace fallback, got %v", cfg3)
	}
}

func TestGetConfigForURI_ReportsCatalogOwnership(t *testing.T) {
	s := newTestServer()

	jsRule := config.ConfigEntry{Rules: map[string]any{"no-console": "warn"}}
	installJSConfigsForTest(s, map[string]config.RslintConfig{
		"/project": {jsRule},
	})

	_, _, catalogOwned := s.getConfigForURI("file:///project/src/index.ts")
	if !catalogOwned {
		t.Error("expected catalog ownership when a discovered config matches")
	}

	_, _, catalogOwned = s.getConfigForURI("file:///other/src/index.ts")
	if catalogOwned {
		t.Error("expected workspace fallback outside discovered config ownership")
	}
}

// ======== uriToPath tests ========

func TestDocumentURIFromPath_WindowsDriveRoundTrip(t *testing.T) {
	const filePath = "C:/Users/Test User/project/index.ts"
	uri := documentURIFromPath(filePath)
	if uri != "file:///C:/Users/Test%20User/project/index.ts" {
		t.Fatalf("documentURIFromPath(%q) = %q", filePath, uri)
	}
	if got := uriToPath(uri); got != uri.FileName().AsString() {
		t.Fatalf("uriToPath(%q) = %q, want tsgo filename %q", uri, got, uri.FileName())
	}
}

func TestUriToPath(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		// Unix
		{"file:///home/user/project", "/home/user/project"},
		{"file:///project/src/index.ts", "/project/src/index.ts"},
		// Windows (uppercase and lowercase drive letters preserve casing, matching tsgo v7.1+)
		{"file:///C:/Users/project", "C:/Users/project"},
		{"file:///D:/src/index.ts", "D:/src/index.ts"},
		{"file:///c:/Users/project", "c:/Users/project"},
		// Percent-encoded paths (spaces, CJK, VS Code colon encoding)
		{"file:///path%20with%20spaces/file.ts", "/path with spaces/file.ts"},
		{"file:///C%3A/Users/project", "C:/Users/project"},
		{"file:///project/%E4%B8%AD%E6%96%87/file.ts", "/project/中文/file.ts"},
		{"file:///Users/John%20Doe/my%20project/src/index.ts", "/Users/John Doe/my project/src/index.ts"},
		// Edge cases
		{"file:///", "/"},
		{"file://host/share", "//host/share"},
		{"file://server/share/project/src/index.ts", "//server/share/project/src/index.ts"},
		{"not-a-uri", "not-a-uri"},
		{"", ""},
	}

	for _, tt := range tests {
		got := uriToPath(lsproto.DocumentUri(tt.input))
		if got != tt.want {
			t.Errorf("uriToPath(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestCloseAndReopen(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/test.ts")

	// Open → change → close
	_ = s.handleDidOpen(ctx, &lsproto.DidOpenTextDocumentParams{
		TextDocument: &lsproto.TextDocumentItem{Uri: uri, Text: "v1", Version: 1},
	})
	_ = s.handleDidChange(ctx, makeDidChangeParams(uri, 2, "v2"))
	s.diagnostics[uri] = []rule.RuleDiagnostic{{RuleName: "some-rule"}}
	_ = s.handleDidClose(ctx, &lsproto.DidCloseTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
	})

	// Verify fully cleaned up
	if _, ok := s.documents[uri]; ok {
		t.Fatal("document should be gone after close")
	}
	if _, ok := s.diagnostics[uri]; ok {
		t.Fatal("diagnostics should be gone after close")
	}

	// Re-open with different content
	_ = s.handleDidOpen(ctx, &lsproto.DidOpenTextDocumentParams{
		TextDocument: &lsproto.TextDocumentItem{Uri: uri, Text: "fresh", Version: 1},
	})

	if s.documents[uri] != "fresh" {
		t.Errorf("after reopen: content = %q, want %q", s.documents[uri], "fresh")
	}
	// Diagnostics should not have carried over from previous session
	if _, ok := s.diagnostics[uri]; ok {
		t.Error("stale diagnostics should not reappear after reopen")
	}
}

// ======== per-document project paths ========

func TestDocumentProjectPaths_MixedConfigsWithAndWithoutProject(t *testing.T) {
	s := newTestServer()
	s.fs = &mockFS{files: map[string]bool{
		"/project-a/tsconfig.json": true,
		"/project-b/tsconfig.json": true,
	}}

	// Config A enables a project; Config B has a tsconfig but does not request
	// it. Each document must use only its own effective project declaration.
	installJSConfigsForTest(s, map[string]config.RslintConfig{
		"/project-a": {
			{
				LanguageOptions: &config.LanguageOptions{
					ParserOptions: &config.ParserOptions{
						Project: []string{"./tsconfig.json"},
					},
				},
			},
		},
		"/project-b": {
			{
				Rules: config.Rules{"no-console": "error"},
			},
		},
	})

	entryA := s.documentLintSnapshot("file:///project-a/target.ts").typeScriptConfigPaths
	if len(entryA) != 1 || entryA[0] != "/project-a/tsconfig.json" {
		t.Errorf("expected project-a to resolve to its tsconfig, got %v", entryA)
	}
	if entry := s.documentLintSnapshot("file:///project-b/target.ts").typeScriptConfigPaths; entry != nil {
		t.Errorf("expected project-b to have no tsconfig, got %v", entry)
	}
}

func TestDocumentProjectPaths_AllConfigsHaveProject(t *testing.T) {
	s := newTestServer()
	s.fs = &mockFS{files: map[string]bool{
		"/project-a/tsconfig.json": true,
		"/project-b/tsconfig.json": true,
	}}

	installJSConfigsForTest(s, map[string]config.RslintConfig{
		"/project-a": {
			{
				LanguageOptions: &config.LanguageOptions{
					ParserOptions: &config.ParserOptions{
						Project: []string{"./tsconfig.json"},
					},
				},
			},
		},
		"/project-b": {
			{
				LanguageOptions: &config.LanguageOptions{
					ParserOptions: &config.ParserOptions{
						Project: []string{"./tsconfig.json"},
					},
				},
			},
		},
	})

	entryA := s.documentLintSnapshot("file:///project-a/target.ts").typeScriptConfigPaths
	if len(entryA) != 1 || entryA[0] != "/project-a/tsconfig.json" {
		t.Errorf("expected project-a → /project-a/tsconfig.json, got %v", entryA)
	}
	entryB := s.documentLintSnapshot("file:///project-b/target.ts").typeScriptConfigPaths
	if len(entryB) != 1 || entryB[0] != "/project-b/tsconfig.json" {
		t.Errorf("expected project-b → /project-b/tsconfig.json, got %v", entryB)
	}
}

// Regression test: a nested config without any resolvable tsconfig must not
// affect type-info decisions for files under other configs.
// See https://github.com/web-infra-dev/rslint/issues/671 — the create-rstack
// workspace ships a `template-rslint/` starter directory with its own
// rslint.config.ts but no tsconfig.json, which used to flip the whole
// workspace's type-aware rules without checking the governing config's
// resolved tsconfigs.
func TestDocumentProjectPaths_NestedConfigWithoutTsconfigDoesNotLeak(t *testing.T) {
	s := newTestServer()
	s.fs = &mockFS{files: map[string]bool{"/project/tsconfig.json": true}}

	installJSConfigsForTest(s, map[string]config.RslintConfig{
		"/project": {
			{
				LanguageOptions: &config.LanguageOptions{
					ParserOptions: &config.ParserOptions{
						Project: []string{"./tsconfig.json"},
					},
				},
			},
		},
		"/project/template-rslint": {
			{
				Rules: config.Rules{"no-console": "error"},
			},
		},
	})

	// File under root config → root's resolved tsconfig.
	rootPaths := s.documentLintSnapshot("file:///project/test/skills.test.ts").typeScriptConfigPaths
	if len(rootPaths) != 1 || rootPaths[0] != "/project/tsconfig.json" {
		t.Errorf("expected root-config file to see [/project/tsconfig.json], got %v", rootPaths)
	}

	// File under nested template config -> nil (no type info), scoped to this
	// config only; the root config's list above must remain unaffected.
	nestedPaths := s.documentLintSnapshot("file:///project/template-rslint/foo.ts").typeScriptConfigPaths
	if nestedPaths != nil {
		t.Errorf("expected nested-config file to see nil tsconfig paths (no type info), got %v", nestedPaths)
	}
}

func TestDocumentProjectPaths_NoConfig(t *testing.T) {
	s := newTestServer()
	s.fs = &mockFS{files: map[string]bool{"/project/tsconfig.json": true}}

	s.cwd = "/project"
	if paths := s.documentLintSnapshot("file:///project/target.ts").typeScriptConfigPaths; paths != nil {
		t.Errorf("expected no implicit project paths when no config exists, got %v", paths)
	}
}

// ======== runLint: ignored-file short-circuit ========

func TestIsLintableScriptFile_UsesDefaultLintExtensions(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{"a.js", true},
		{"a.mjs", true},
		{"a.cjs", true},
		{"a.jsx", true},
		{"a.ts", true},
		{"a.mts", true},
		{"a.cts", true},
		{"a.tsx", true},
		{"style.css", false},
		{"data.json", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			uri := lsproto.DocumentUri("file:///project/" + tt.name)
			if got := isLintableScriptFile(uri); got != tt.want {
				t.Fatalf("isLintableScriptFile(%q) = %v, want %v", uri, got, tt.want)
			}
		})
	}
}

func TestLSPActiveRulesForFile_RespectsFiles(t *testing.T) {

	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	tsFile := tspath.NormalizePath(filepath.Join(srcDir, "matched.ts"))
	jsFile := tspath.NormalizePath(filepath.Join(srcDir, "outside.js"))
	for _, file := range []string{tsFile, jsFile} {
		if err := os.WriteFile(file, []byte("debugger;\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", file, err)
		}
	}

	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	host := hostfs.CreateCompilerHost(dir, fs)
	program, err := hostfs.CreateProgramFromOptionsLenient(true, &core.CompilerOptions{
		Target:  core.ScriptTargetESNext,
		Module:  core.ModuleKindESNext,
		AllowJs: core.TSTrue,
		CheckJs: core.TSTrue,
	}, []string{tsFile, jsFile}, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptionsLenient: %v", err)
	}

	cfg := config.RslintConfig{
		{
			Files: []string{"**/*.ts"},
			Rules: config.Rules{"no-debugger": "error"},
		},
	}
	collect := func(file string) []rule.RuleDiagnostic {
		t.Helper()
		var diags []rule.RuleDiagnostic
		linter.LintSingleFile(linter.LintSingleFileOptions{
			Program: lintprogram.NewFromCompiler(program),
			File:    file,
			GetRulesForFile: func(sourceFile *ast.SourceFile) []rule.ConfiguredRule {
				targetPath := sourceFile.FileName().AsString()
				return configuredRulesForLSPTest(
					cfg,
					target.File{
						PathIdentity: config.PathIdentity{
							Path:          targetPath,
							CanonicalPath: targetPath,
						},
						ConfigDirectory: dir,
					},
					dir,
					true,
				)
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandAll,
				Report: func(d rule.RuleDiagnostic) {
					diags = append(diags, d)
				},
			},
		})
		return diags
	}

	if got := collect(tsFile); len(got) != 1 {
		t.Fatalf("matching TS file should run no-debugger once, got %d diagnostics: %+v", len(got), got)
	}
	if got := collect(jsFile); len(got) != 0 {
		t.Fatalf("files-scope miss must not run LSP native rules, got %+v", got)
	}
}

func TestLSPFilesystemPathID_UsesCanonicalFilesystemIdentity(t *testing.T) {
	caseInsensitiveFS := &caseInsensitiveLSPTestFS{mockFS: mockFS{files: map[string]bool{}}}
	if lspFilesystemPathID("C:/Repo/TSConfig.json", caseInsensitiveFS) != lspFilesystemPathID("c:/repo/tsconfig.json", caseInsensitiveFS) {
		t.Fatal("case-insensitive filesystem path IDs must ignore casing")
	}
}

type exactCaseLSPProgramFS struct {
	vfs.FS
	files map[string]string
}

func (fs *exactCaseLSPProgramFS) CaseSensitivity() tspath.CaseSensitivity {
	return tspath.CaseInsensitive
}
func (fs *exactCaseLSPProgramFS) FileExists(filePath tspath.RootedFilePath) bool {
	if _, ok := fs.files[tspath.NormalizePath(filePath.AsString())]; ok {
		return true
	}
	return fs.FS.FileExists(filePath)
}
func (fs *exactCaseLSPProgramFS) ReadFile(filePath tspath.RootedFilePath) (string, bool) {
	if content, ok := fs.files[tspath.NormalizePath(filePath.AsString())]; ok {
		return content, true
	}
	return fs.FS.ReadFile(filePath)
}
func (fs *exactCaseLSPProgramFS) Realpath(filePath tspath.RootedPath) tspath.RootedPath {
	normalized := tspath.NormalizePath(filePath.AsString())
	if _, ok := fs.files[normalized]; ok {
		return tspath.RootedPath(normalized)
	}
	return fs.FS.Realpath(filePath)
}

func TestSourceFileForPath_RejectsCaseFoldedDifferentFile(t *testing.T) {
	upper := "/repo/Source.ts"
	lower := "/repo/source.ts"
	fsys := &exactCaseLSPProgramFS{
		FS: osvfs.FS(),
		files: map[string]string{
			upper: "export const upper = 1;\n",
			lower: "export const lower = 2;\n",
		},
	}
	program, err := hostfs.CreateProgramFromOptionsLenient(true, &core.CompilerOptions{
		NoLib:     core.TSTrue,
		NoResolve: core.TSTrue,
	}, []string{upper}, hostfs.CreateCompilerHost("/repo", fsys))
	if err != nil {
		t.Fatalf("CreateProgramFromOptionsLenient: %v", err)
	}
	if source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(lower)); source == nil || source.FileName().AsString() != upper {
		t.Fatalf("fixture must exercise case-folded Program lookup, got %v", source)
	}
	if source := sourceFileForPath(program, lower, fsys); source != nil {
		t.Fatalf("case-distinct target bound to %q", source.FileName())
	}
}

func TestSourceFileForPath_FindsProgramFileSymlinkFromRealTarget(t *testing.T) {
	sharedDir := t.TempDir()
	repoDir := t.TempDir()
	realTarget := filepath.Join(sharedDir, "shared.ts")
	linkedPath := filepath.Join(repoDir, "linked.ts")
	if err := os.WriteFile(realTarget, []byte("export const value = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realTarget, linkedPath); err != nil {
		t.Skipf("file symlink unavailable: %v", err)
	}

	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	linkedPath = tspath.NormalizePath(linkedPath)
	realTarget = tspath.NormalizePath(realTarget)
	program, err := hostfs.CreateProgramFromOptionsLenient(true, &core.CompilerOptions{
		NoLib:     core.TSTrue,
		NoResolve: core.TSTrue,
	}, []string{linkedPath}, hostfs.CreateCompilerHost(repoDir, fsys))
	if err != nil {
		t.Fatalf("CreateProgramFromOptionsLenient: %v", err)
	}
	sourceName := ""
	for _, sourceFile := range program.GetSourceFiles() {
		name := sourceFile.FileName().AsString()
		if name == linkedPath || name == realTarget {
			sourceName = name
			break
		}
	}
	if sourceName == "" {
		t.Fatal("Program does not contain the symlinked source")
	}
	if sourceName == realTarget {
		t.Skip("compiler canonicalized the file symlink before Program lookup")
	}
	if source := sourceFileForPath(program, realTarget, fsys); source == nil || source.FileName().AsString() != sourceName {
		t.Fatalf("real target did not bind to Program source %q: %v", sourceName, source)
	}
}

func TestAcquireLintProgramUsesDeclaredProjectOrderAndGapFallback(t *testing.T) {
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "src", "index.ts")
	importerPath := filepath.Join(dir, "importer.ts")
	gapPath := filepath.Join(dir, "gap.ts")
	if err := os.MkdirAll(filepath.Dir(sourcePath), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{sourcePath, gapPath} {
		if err := os.WriteFile(file, []byte("export const value = 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(importerPath, []byte(`import "./src/index";`), 0o644); err != nil {
		t.Fatal(err)
	}
	firstConfig := filepath.Join(dir, "tsconfig.lint-first.json")
	secondConfig := filepath.Join(dir, "tsconfig.lint-second.json")
	for _, configPath := range []string{firstConfig, secondConfig} {
		if err := os.WriteFile(configPath, []byte(`{"files":["src/index.ts"]}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	importConfig := filepath.Join(dir, "tsconfig.lint-import.json")
	if err := os.WriteFile(importConfig, []byte(`{"files":["importer.ts"]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	s := NewServer(&ServerOptions{
		Cwd:                dir,
		FS:                 fsys,
		DefaultLibraryPath: bundled.LibPath().AsString(),
	})
	s.backgroundCtx = ctx
	s.initializeParams = &lsproto.InitializeParams{}
	if err := s.handleInitialized(ctx, &lsproto.InitializedParams{}); err != nil {
		t.Fatalf("initialize test server: %v", err)
	}

	toURI := func(filePath string) lsproto.DocumentUri {
		return documentURIFromPath(filePath)
	}
	for _, file := range []string{sourcePath, gapPath} {
		uri := toURI(file)
		if err := s.handleDidOpen(ctx, &lsproto.DidOpenTextDocumentParams{
			TextDocument: &lsproto.TextDocumentItem{
				Uri:     uri,
				Version: 1,
				Text:    "export const value = 1;\n",
			},
		}); err != nil {
			t.Fatalf("open %s: %v", file, err)
		}
	}

	sourceURI := toURI(sourcePath)
	standaloneLoaders := func(uri lsproto.DocumentUri) lintProjectLoaders {
		target := lspConfigTarget(uriToPath(uri), dir, fsys)
		return newStandaloneLintProjectRequest(
			target,
			func() vfs.FS { return s.currentEditorOverlayFSForTarget(uri, target) },
		).loaders()
	}
	sourceTarget := lspConfigTarget(sourcePath, dir, fsys)
	program, _, hasTypeInfo, err := acquireLintProgram(
		[]string{secondConfig, firstConfig},
		config.ProjectPolicy{},
		sourceTarget,
		fsys,
		standaloneLoaders(sourceURI),
	)
	if err != nil {
		t.Fatalf("select typed program: %v", err)
	}
	if !hasTypeInfo {
		t.Fatal("expected source to have type information")
	}
	if got := lspFilesystemPathID(program.Options().ConfigFilePath.AsString(), fsys); got != lspFilesystemPathID(secondConfig, fsys) {
		t.Fatalf("expected first declared containing project %q, got %q", secondConfig, program.Options().ConfigFilePath)
	}

	directProgram, _, directHasTypeInfo, err := acquireLintProgram(
		[]string{importConfig, firstConfig},
		config.ProjectPolicy{},
		sourceTarget,
		fsys,
		standaloneLoaders(sourceURI),
	)
	if err != nil {
		t.Fatalf("select direct project over import: %v", err)
	}
	if !directHasTypeInfo {
		t.Fatal("direct project lost type information")
	}
	if got := lspFilesystemPathID(directProgram.Options().ConfigFilePath.AsString(), fsys); got != lspFilesystemPathID(firstConfig, fsys) {
		t.Fatalf("expected direct project %q to outrank importing project %q, got %q", firstConfig, importConfig, directProgram.Options().ConfigFilePath)
	}
	if _, err := speculativePipelineResultForTest(
		s,
		ctx,
		toURI(sourcePath),
		"export const value = 2;\n",
		documentLintSnapshotForTest(
			s,
			toURI(sourcePath),
			config.RslintConfig{{}},
			dir,
			false,
			[]string{secondConfig},
		),
	); err != nil {
		t.Fatalf("isolated fix pass: %v", err)
	}
	if got := s.documents[sourceURI]; got != "export const value = 1;\n" {
		t.Fatalf("speculative fix polluted editor text: got %q", got)
	}

	gapURI := toURI(gapPath)
	gapTarget := lspConfigTarget(gapPath, dir, fsys)
	gapProgram, _, gapHasTypeInfo, err := acquireLintProgram(
		[]string{secondConfig, firstConfig},
		config.ProjectPolicy{},
		gapTarget,
		fsys,
		standaloneLoaders(gapURI),
	)
	if err != nil {
		t.Fatalf("select gap program: %v", err)
	}
	if gapHasTypeInfo {
		t.Fatal("file outside every declared project must not have type information")
	}
	if gapProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(gapPath)) == nil {
		t.Fatal("gap fallback program must contain the open file")
	}
}

func TestRunConfiguredLintForContent_SyntaxErrorSkipsRules(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "malformed.ts")
	const malformed = "debugger; const value = ;\n"
	if err := os.WriteFile(filePath, []byte(malformed), 0o644); err != nil {
		t.Fatal(err)
	}
	s := newTestServer()
	s.cwd = dir
	s.fs = bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	uri := documentURIFromPath(filePath)
	s.documents[uri] = malformed

	result, err := configuredSpeculativePipelineResultForTest(s,
		uri,
		context.Background(),
		malformed,
		config.RslintConfig{{Rules: config.Rules{"no-debugger": "error"}}},
		dir,
		false,
		nil,
	)
	if err != nil {
		t.Fatalf("run lint: %v", err)
	}
	if !result.Observation.Native.HasTargetSyntaxErrors {
		t.Fatal("malformed file was not marked as having syntax errors")
	}
	if len(result.Observation.Native.Diagnostics) == 0 || !strings.HasPrefix(result.Observation.Native.Diagnostics[0].RuleName, "TypeScript(TS") {
		t.Fatalf("expected a TypeScript syntax diagnostic, got %+v", result.Observation.Native.Diagnostics)
	}
	if result.Observation.Native.Diagnostics[0].Origin != rule.DiagnosticOriginTypeScript {
		t.Fatalf("TypeScript syntax diagnostic has wrong origin: %+v", result.Observation.Native.Diagnostics[0])
	}
	for _, diagnostic := range result.Observation.Native.Diagnostics {
		if diagnostic.RuleName == "no-debugger" {
			t.Fatalf("rules ran for malformed file: %+v", result.Observation.Native.Diagnostics)
		}
	}
	s.diagnostics[uri] = result.Observation.Native.Diagnostics
	response, err := s.handleCodeAction(context.Background(), &lsproto.CodeActionParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
		Range: lsproto.Range{
			Start: lsproto.Position{Line: 0, Character: 0},
			End:   lsproto.Position{Line: 0, Character: uint32(len(malformed))},
		},
		Context: &lsproto.CodeActionContext{},
	})
	if err != nil {
		t.Fatalf("get syntax diagnostic code actions: %v", err)
	}
	if actions := response.CommandOrCodeActionArray; actions == nil || len(*actions) != 0 {
		t.Fatalf("syntax diagnostic offered an inapplicable rule action: %+v", actions)
	}
}

func TestRunConfiguredLintForContent_ZeroRuleTargetsReportSyntaxErrors(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "malformed.js")
	const malformed = "debugger; const value = ;\n"
	if err := os.WriteFile(filePath, []byte(malformed), 0o644); err != nil {
		t.Fatal(err)
	}
	s := newTestServer()
	s.cwd = dir
	s.fs = bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	uri := documentURIFromPath(filePath)
	s.documents[uri] = malformed

	tests := []struct {
		name   string
		config config.RslintConfig
	}{
		{
			name: "no matching config entry",
			config: config.RslintConfig{{
				Files: []string{"**/*.ts"},
				Rules: config.Rules{"no-debugger": "error"},
			}},
		},
		{name: "valid empty config", config: config.RslintConfig{}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, err := configuredSpeculativePipelineResultForTest(s,
				uri,
				context.Background(),
				malformed,
				test.config,
				dir,
				false,
				nil,
			)
			if err != nil {
				t.Fatalf("run lint: %v", err)
			}
			if !result.Observation.Native.HasTargetSyntaxErrors || len(result.Observation.Native.Diagnostics) == 0 || !strings.HasPrefix(result.Observation.Native.Diagnostics[0].RuleName, "TypeScript(TS") {
				t.Fatalf("zero-rule target did not report its syntax error: %+v", result)
			}
			for _, diagnostic := range result.Observation.Native.Diagnostics {
				if diagnostic.RuleName == "no-debugger" {
					t.Fatalf("a rule ran outside its files selector: %+v", result.Observation.Native.Diagnostics)
				}
			}
		})
	}
}

type realpathAliasLSPTestFS struct {
	vfs.FS
	aliasRoot string
	realRoot  string
}

func (fs *realpathAliasLSPTestFS) Realpath(filePath tspath.RootedPath) tspath.RootedPath {
	normalized := tspath.NormalizePath(filePath.AsString())
	aliasRoot := tspath.NormalizePath(fs.aliasRoot)
	if relative, within := config.RelativePathWithinConfigRoot(normalized, aliasRoot, true); within {
		return tspath.RootedPath(tspath.ResolvePath(tspath.NormalizePath(fs.realRoot), relative))
	}
	return fs.FS.Realpath(filePath)
}

func TestRunConfiguredLintForContent_OverlaysLexicalTargetIntoDefaultExcludedRealpath(t *testing.T) {
	for _, portableWindows := range []bool{false, true} {
		name := "native paths"
		if portableWindows {
			name = "Windows drive aliases"
		}
		t.Run(name, func(t *testing.T) {
			root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
			if portableWindows {
				root = "C:/Repo"
			}
			realRoot := tspath.ResolvePath(root, "node_modules/real-workspace")
			aliasRoot := tspath.ResolvePath(root, "alias-workspace")
			realFile := tspath.ResolvePath(realRoot, "src/index.ts")
			tsConfigPath := tspath.ResolvePath(realRoot, "tsconfig.json")
			const diskContent = "const diskValue = 1;\n"
			const tsConfigContent = `{"compilerOptions":{"noLib":true},"files":["src/index.ts"]}`
			var baseFS vfs.FS
			if portableWindows {
				// Both drive spellings address the same physical files. Realpath may
				// preserve either spelling, while the incoming URIs retain uppercase C:.
				files := make(map[string]string)
				for _, drive := range []string{"C:", "c:"} {
					files[drive+strings.TrimPrefix(realFile, "C:")] = diskContent
					files[drive+strings.TrimPrefix(tsConfigPath, "C:")] = tsConfigContent
				}
				baseFS = &exactCaseLSPProgramFS{FS: hostfs.NewOverlayVFS(&mockFS{}, files), files: files}
			} else {
				if err := os.MkdirAll(tspath.GetDirectoryPath(realFile), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(realFile, []byte(diskContent), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(tsConfigPath, []byte(tsConfigContent), 0o644); err != nil {
					t.Fatal(err)
				}
				baseFS = bundled.WrapFS(cachedvfs.From(osvfs.FS()))
			}

			s := newTestServer()
			s.cwd = aliasRoot
			s.fs = &realpathAliasLSPTestFS{FS: baseFS, aliasRoot: aliasRoot, realRoot: realRoot}
			aliasFile := tspath.ResolvePath(aliasRoot, "src/index.ts")
			uri := documentURIFromPath(aliasFile)
			realURI := documentURIFromPath(realFile)
			const openContent = "const editorValue = 2;\n"
			s.documents[realURI] = "const competingAliasValue = 3;\n"
			s.documents[uri] = openContent

			editorOverlay := s.currentEditorOverlayFSForTarget(uri, lspConfigTarget(aliasFile, aliasRoot, s.fs))
			for _, filePath := range []string{aliasFile, realFile} {
				if got, ok := editorOverlay.ReadFile(tspath.RootedFilePathFromAbsolute(filePath)); !ok || got != openContent {
					t.Fatalf("editor overlay read %q = %q, %v; want open content", filePath, got, ok)
				}
			}

			const fixedContent = "debugger;\n"
			result, err := configuredSpeculativePipelineResultForTest(s,
				uri,
				context.Background(),
				fixedContent,
				config.RslintConfig{{Files: []string{"src/**/*.ts"}, Rules: config.Rules{"no-debugger": "error"}}},
				aliasRoot,
				false,
				[]string{tsConfigPath},
			)
			if err != nil {
				t.Fatalf("runConfiguredLintForContent failed: %v", err)
			}
			if len(result.Observation.Native.Diagnostics) != 1 || result.Observation.Native.Diagnostics[0].RuleName != "no-debugger" {
				t.Fatalf("canonical program read stale disk content: %+v", result.Observation.Native.Diagnostics)
			}
			if got := result.Observation.Native.Diagnostics[0].SourceFile.Text(); got != fixedContent {
				t.Fatalf("canonical diagnostic source = %q, want speculative content", got)
			}
		})
	}
}

func TestRunConfiguredLintForContent_SymlinkedConfigRootKeepsRulePathSpace(t *testing.T) {
	parent := t.TempDir()
	realRoot := filepath.Join(parent, "real-root")
	aliasRoot := filepath.Join(parent, "alias-root")
	realFile := filepath.Join(realRoot, "src", "index.ts")
	if err := os.MkdirAll(filepath.Dir(realFile), 0o755); err != nil {
		t.Fatal(err)
	}
	const source = "debugger;\n"
	if err := os.WriteFile(realFile, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realRoot, "tsconfig.json"), []byte(`{"include":["src"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realRoot, aliasRoot); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	s := newTestServer()
	s.cwd = aliasRoot
	s.fs = bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	aliasFile := filepath.Join(aliasRoot, "src", "index.ts")
	uri := documentURIFromPath(aliasFile)
	s.documents[uri] = source
	result, err := configuredSpeculativePipelineResultForTest(s,
		uri,
		context.Background(),
		source,
		config.RslintConfig{{
			Files: []string{"src/**/*.ts"},
			Rules: config.Rules{"no-debugger": "error"},
		}},
		aliasRoot,
		false,
		[]string{filepath.Join(aliasRoot, "tsconfig.json")},
	)
	if err != nil {
		t.Fatalf("run lint through symlinked root: %v", err)
	}
	if len(result.Observation.Native.Diagnostics) != 1 || result.Observation.Native.Diagnostics[0].RuleName != "no-debugger" {
		t.Fatalf("symlinked config path lost scoped rules: %+v", result.Observation.Native.Diagnostics)
	}
}

func TestConfigCatalog_SymlinkedOwnerMatchesPhysicalFile(t *testing.T) {
	parent := t.TempDir()
	realRoot := filepath.Join(parent, "real-root")
	aliasRoot := filepath.Join(parent, "alias-root")
	realFile := filepath.Join(realRoot, "src", "index.ts")
	if err := os.MkdirAll(filepath.Dir(realFile), 0o755); err != nil {
		t.Fatal(err)
	}
	const source = "debugger;\n"
	if err := os.WriteFile(realFile, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realRoot, aliasRoot); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	s := newTestServer()
	s.cwd = realRoot
	s.fs = bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	fileURI := documentURIFromPath(realFile)
	installJSConfigsForTest(s, map[string]config.RslintConfig{
		tspath.NormalizePath(aliasRoot): {{
			Files: []string{"src/**/*.ts"},
			Rules: config.Rules{"no-debugger": "error"},
		}},
	})

	cfg, configCwd, isJSConfig := s.getConfigForURI(fileURI)
	if !isJSConfig || tspath.NormalizePath(configCwd) != tspath.NormalizePath(aliasRoot) {
		t.Fatalf("physical file resolved to config cwd %q, JS=%v", configCwd, isJSConfig)
	}
	result, err := configuredSpeculativePipelineResultForTest(s,
		fileURI,
		context.Background(),
		source,
		cfg,
		configCwd,
		isJSConfig,
		nil,
	)
	if err != nil {
		t.Fatalf("runConfiguredLintForContent failed: %v", err)
	}
	if len(result.Observation.Native.Diagnostics) != 1 || result.Observation.Native.Diagnostics[0].RuleName != "no-debugger" {
		t.Fatalf("physical file lost aliased files selector: %+v", result.Observation.Native.Diagnostics)
	}

	if err := os.WriteFile(filepath.Join(realRoot, ".gitignore"), []byte("src/index.ts\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	effective, configCwd, isJSConfig := s.getLintConfigForURI(fileURI)
	result, err = configuredSpeculativePipelineResultForTest(s,
		fileURI,
		context.Background(),
		source,
		effective,
		configCwd,
		isJSConfig,
		nil,
	)
	if err != nil {
		t.Fatalf("runConfiguredLintForContent with .gitignore failed: %v", err)
	}
	if len(result.Observation.Native.Diagnostics) != 0 {
		t.Fatalf("physical file did not inherit aliased config .gitignore: %+v", result.Observation.Native.Diagnostics)
	}
}

func TestConfigCatalog_PrefersLexicalOwnerOverPhysicalConfig(t *testing.T) {
	root := t.TempDir()
	physicalDir := filepath.Join(root, "physical")
	physicalSubdir := filepath.Join(physicalDir, "sub")
	if err := os.MkdirAll(physicalSubdir, 0o755); err != nil {
		t.Fatal(err)
	}
	const source = "console.log('value');\ndebugger;\n"
	if err := os.WriteFile(filepath.Join(physicalSubdir, "index.ts"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	aliasDir := filepath.Join(root, "link")
	if err := os.Symlink(physicalSubdir, aliasDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	s := newTestServer()
	s.cwd = root
	s.fs = bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	installJSConfigsForTest(s, map[string]config.RslintConfig{
		tspath.NormalizePath(root): {{
			Rules: config.Rules{"no-console": "error"},
		}},
		tspath.NormalizePath(physicalDir): {{
			Rules: config.Rules{"no-debugger": "error"},
		}},
	})

	fileURI := documentURIFromPath(filepath.Join(aliasDir, "index.ts"))
	cfg, configCwd, isJSConfig := s.getConfigForURI(fileURI)
	if !isJSConfig || tspath.NormalizePath(configCwd) != tspath.NormalizePath(root) {
		t.Fatalf("lexical file resolved to config cwd %q, JS=%v", configCwd, isJSConfig)
	}
	result, err := configuredSpeculativePipelineResultForTest(s,
		fileURI,
		context.Background(),
		source,
		cfg,
		configCwd,
		isJSConfig,
		nil,
	)
	if err != nil {
		t.Fatalf("runConfiguredLintForContent failed: %v", err)
	}
	ruleNames := make(map[string]struct{}, len(result.Observation.Native.Diagnostics))
	for _, diagnostic := range result.Observation.Native.Diagnostics {
		ruleNames[diagnostic.RuleName] = struct{}{}
	}
	if _, ok := ruleNames["no-console"]; !ok {
		t.Fatalf("lexical owner rule missing: %+v", result.Observation.Native.Diagnostics)
	}
	if _, ok := ruleNames["no-debugger"]; ok {
		t.Fatalf("physical config replaced lexical owner: %+v", result.Observation.Native.Diagnostics)
	}
}

func TestConfiguredLintPreservesTargetIdentityAcrossAuthoredConfigBases(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	configDir := filepath.Join(root, "physical", "package")
	physicalSourceDir := filepath.Join(configDir, "src")
	aliasSourceDir := filepath.Join(workspace, "linked-src")
	if err := os.MkdirAll(physicalSourceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(physicalSourceDir, aliasSourceDir); err != nil {
		t.Skipf("directory symlink unavailable: %v", err)
	}
	const source = "export function f() {\n  debugger;\n  var value = 1;\n  return value;\n}\n"
	aliasFile := filepath.Join(aliasSourceDir, "index.ts")
	if err := os.WriteFile(aliasFile, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}

	effective := config.RslintConfig{{
		Files: []string{"src/**/*.ts"},
		Rules: config.Rules{"no-debugger": "error"},
	}}
	effective = append(effective, config.ConfigWithAuthoredPathBase(
		config.RslintConfig{{
			Files: []string{"linked-src/**/*.ts"},
			Rules: config.Rules{"no-var": "error"},
		}},
		workspace,
	)...)

	s := newTestServer()
	s.cwd = workspace
	s.fs = osvfs.FS()
	uri := documentURIFromPath(aliasFile)
	s.documents[uri] = source
	result, err := configuredSpeculativePipelineResultForTest(s,
		uri,
		context.Background(),
		source,
		effective,
		configDir,
		false,
		nil,
	)
	if err != nil {
		t.Fatalf("runConfiguredLintForContent failed: %v", err)
	}
	diagnosticsByRule := make(map[string]rule.RuleDiagnostic, len(result.Observation.Native.Diagnostics))
	for _, diagnostic := range result.Observation.Native.Diagnostics {
		diagnosticsByRule[diagnostic.RuleName] = diagnostic
	}
	if _, ok := diagnosticsByRule["no-debugger"]; !ok {
		t.Fatalf("config-directory rule did not match the shared target: %+v", result.Observation.Native.Diagnostics)
	}
	noVar, ok := diagnosticsByRule["no-var"]
	if !ok {
		t.Fatalf("workspace-authored rule lost the lexical symlink target: %+v", result.Observation.Native.Diagnostics)
	}
	if len(noVar.Fixes()) == 0 {
		t.Fatalf("workspace-authored fix was not preserved: %+v", noVar)
	}
}

func TestConfiguredLintExternalConfigPreservesGitignoreTargetIdentity(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	configDir := filepath.Join(root, "physical", "package")
	physicalSourceDir := filepath.Join(configDir, "src")
	aliasSourceDir := filepath.Join(workspace, "linked-src")
	for _, directory := range []string{workspace, physicalSourceDir} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(physicalSourceDir, aliasSourceDir); err != nil {
		t.Skipf("directory symlink unavailable: %v", err)
	}
	const source = "debugger;\n"
	aliasFile := filepath.Join(aliasSourceDir, "ignored.ts")
	if err := os.WriteFile(aliasFile, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(configDir, ".gitignore"),
		[]byte("src/ignored.ts\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	effective := config.RslintConfig{{
		Files: []string{"src/**/*.ts"},
		Rules: config.Rules{"no-debugger": "error"},
	}}

	s := newTestServer()
	s.cwd = workspace
	s.fs = osvfs.FS()
	uri := documentURIFromPath(aliasFile)
	s.documents[uri] = source
	result, err := configuredSpeculativePipelineResultForTest(s,
		uri,
		context.Background(),
		source,
		effective,
		configDir,
		false,
		nil,
	)
	if err != nil {
		t.Fatalf("runConfiguredLintForContent failed: %v", err)
	}
	if len(result.Observation.Native.Diagnostics) != 0 {
		t.Fatalf("external-config Git ignore lost the lexical symlink target: %+v", result.Observation.Native.Diagnostics)
	}
}

func TestComputeFixAllContent_DefaultExcludedFileIsUnchanged(t *testing.T) {
	root := t.TempDir()
	filePath := filepath.Join(root, ".git", "hooks", "check.ts")
	if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
		t.Fatal(err)
	}
	const source = "var value = 1;\n"
	if err := os.WriteFile(filePath, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}

	s := newTestServer()
	s.cwd = root
	s.fs = bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	uri := documentURIFromPath(filePath)
	s.documents[uri] = source
	got := runSpeculativeFixAllForTest(t, s,
		context.Background(),
		uri,
		source,
		documentLintSnapshotForTest(
			s,
			uri,
			config.RslintConfig{{Rules: config.Rules{"no-var": "error"}}},
			root,
			false,
			nil,
		),
	)
	if got != source {
		t.Fatalf("fixAll modified a default-excluded file: %q", got)
	}
}

func TestComputeFixAllContent_NoTsconfigKeepsNativeFixes(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "template-nested")
	filePath := filepath.Join(configDir, "orphan.ts")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const source = "export const orphan = (() => { var output = 1; return output; })();\n"
	if err := os.WriteFile(filePath, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}

	s := newTestServer()
	s.cwd = root
	s.fs = bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	uri := documentURIFromPath(filePath)
	s.documents[uri] = source
	cfg := config.RslintConfig{{
		Files: []string{"**/*.ts"},
		Rules: config.Rules{"no-var": "error"},
	}}
	result, err := configuredSpeculativePipelineResultForTest(s, uri, context.Background(), source, cfg, configDir, true, nil)
	if err != nil {
		t.Fatalf("lint without tsconfig: %v", err)
	}
	if len(result.Observation.Native.Diagnostics) != 1 || result.Observation.Native.Diagnostics[0].RuleName != "no-var" {
		t.Fatalf("lint without tsconfig lost native diagnostics: %+v", result.Observation.Native.Diagnostics)
	}
	got := runSpeculativeFixAllForTest(t, s,
		context.Background(),
		uri,
		source,
		documentLintSnapshotForTest(s, uri, cfg, configDir, true, nil),
	)
	const want = "export const orphan = (() => { let output = 1; return output; })();\n"
	if got != want {
		t.Fatalf("fixAll without tsconfig = %q, want %q", got, want)
	}
}

type caseInsensitiveLSPTestFS struct {
	mockFS
}

func (f *caseInsensitiveLSPTestFS) CaseSensitivity() tspath.CaseSensitivity {
	return tspath.CaseInsensitive
}
func (f *caseInsensitiveLSPTestFS) Realpath(filePath tspath.RootedPath) tspath.RootedPath {
	return tspath.RootedPath(strings.ToLower(tspath.NormalizePath(filePath.AsString())))
}

func TestLSPActiveRulesForFile_NoTsconfigFiltersTypeAwareNativeRules(t *testing.T) {
	cfg := config.RslintConfig{{
		Rules: config.Rules{
			"no-debugger": "error",
			"@typescript-eslint/no-unsafe-member-access": "error",
		},
		Plugins: []string{"@typescript-eslint"},
	}}

	target := target.File{
		PathIdentity: config.PathIdentity{
			Path:          "/project/index.ts",
			CanonicalPath: "/project/index.ts",
		},
		ConfigDirectory: "/project",
	}
	withoutTypeInfo := configuredRulesForLSPTest(cfg, target, "/project", false)
	if len(withoutTypeInfo) != 1 || withoutTypeInfo[0].Name != "no-debugger" {
		t.Fatalf("expected only non-type-aware native rule without tsconfig, got %+v", withoutTypeInfo)
	}

	withTypeInfo := configuredRulesForLSPTest(cfg, target, "/project", true)
	if len(withTypeInfo) != 2 {
		t.Fatalf("expected both native rules with type info, got %+v", withTypeInfo)
	}
	foundTypeAware := false
	for _, configuredRule := range withTypeInfo {
		if configuredRule.Name == "@typescript-eslint/no-unsafe-member-access" && configuredRule.RequiresTypeInfo {
			foundTypeAware = true
		}
	}
	if !foundTypeAware {
		t.Fatalf("expected configured type-aware rule, got %+v", withTypeInfo)
	}
}

// Ignored documents must return before requesting projects. The same source in
// a non-ignored file must reach project loading and produce a native diagnostic.
func TestRunLint_IgnoredFileShortCircuits(t *testing.T) {
	ctx := context.Background()
	archive := txtarfs.MustParseFile(t, "testdata/project_service.txtar")
	cwd := tspath.NormalizePath(archive.Materialize(t, "ignored-documents"))
	s := newTestServer()
	s.cwd = cwd
	s.fs = bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	cs := s.fs.CaseSensitivity()
	cfg := config.RslintConfig{
		// Global ignores entry: hides everything under lib/.
		{Ignores: []string{"lib/**"}},
		{Rules: config.Rules{"no-debugger": "error"}},
	}

	for _, tt := range []struct {
		name    string
		file    string
		ignored bool
	}{
		{name: "ignored file does not request projects", file: "lib/util.ts", ignored: true},
		{name: "non-ignored file produces a native diagnostic", file: "src/main.ts"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			filePath := tspath.ResolvePath(cwd, tt.file)
			uri := documentURIFromPath(filePath)
			projectRequests := 0
			provider := &documentGenerationProvider{
				server:   s,
				uri:      uri,
				snapshot: documentLintSnapshotForTest(s, uri, cfg, cwd, false, nil),
				requestPrograms: func(_ context.Context, _ lsproto.DocumentUri, lintTarget target.File) (lintProjectLoaders, linter.ReleaseFunc) {
					projectRequests++
					return newStandaloneLintProjectRequestWithFS(lintTarget, s.fs).loaders(), nil
				},
			}
			generation, release, err := provider.AcquireGeneration(ctx, linter.SourceSnapshot{})
			if err != nil {
				t.Fatalf("acquire document generation: %v", err)
			}
			result, err := runLSPGenerationForTest(ctx, generation, release, linter.ArtifactDemand{})
			if err != nil {
				t.Fatalf("lint document: %v", err)
			}
			diags := result.Observation.Native.Diagnostics
			if tt.ignored {
				if projectRequests != 0 || len(diags) != 0 {
					t.Fatalf("ignored file requested projects %d times and produced diagnostics: %+v", projectRequests, diags)
				}
				return
			}
			if projectRequests != 1 || len(diags) != 1 || diags[0].RuleName != "no-debugger" {
				t.Fatalf("non-ignored file requested projects %d times and produced diagnostics: %+v", projectRequests, diags)
			}
			if hostfs.PathKey(diags[0].FilePath, "", cs) != hostfs.PathKey(filePath, "", cs) {
				t.Fatalf("diagnostic path = %q, want %q", diags[0].FilePath, filePath)
			}
		})
	}
}

func TestRunLint_DefaultExcludedDirectoryShortCircuits(t *testing.T) {
	cfg := config.RslintConfig{{Rules: config.Rules{"no-debugger": "error"}}}
	s := newTestServer()
	s.cwd = "/project"
	for _, uri := range []lsproto.DocumentUri{
		"file:///project/node_modules/pkg/index.ts",
		"file:///project/.git/hooks/pre-commit.ts",
	} {
		t.Run(string(uri), func(t *testing.T) {
			defer func() {
				if recovered := recover(); recovered != nil {
					t.Fatalf("default-excluded file reached the uninitialized server: %v", recovered)
				}
			}()

			result, err := configuredDocumentPipelineResultForTest(s, context.Background(), uri, cfg, "/project", false, nil)
			if err != nil {
				t.Fatalf("document pipeline returned an error: %v", err)
			}
			diagnostics := result.Observation.Native.Diagnostics
			if len(diagnostics) != 0 {
				t.Fatalf("default-excluded file diagnostics = %+v, want empty", diagnostics)
			}
		})
	}
}

func TestLSPExplicitTargetIgnoreConformance(t *testing.T) {
	tests := []struct {
		name         string
		configDir    string
		relative     string
		config       config.RslintConfig
		gitignores   map[string]string
		symlinkDir   bool
		targetIgnore string
		wantLinted   bool
	}{
		{
			name:     "global config ignore suppresses explicit target",
			relative: "global.ts",
			config: config.RslintConfig{
				{Ignores: []string{"global.ts"}},
				{Files: []string{"**/*.ts"}, Rules: config.Rules{"no-debugger": "error"}},
			},
		},
		{
			name:     "entry ignore keeps target but removes rules",
			relative: "entry.ts",
			config: config.RslintConfig{{
				Files:   []string{"**/*.ts"},
				Ignores: []string{"entry.ts"},
				Rules:   config.Rules{"no-debugger": "error"},
			}},
			wantLinted: true,
		},
		{
			name:       "root gitignore suppresses explicit target",
			relative:   "ignored.ts",
			config:     config.RslintConfig{{Rules: config.Rules{"no-debugger": "error"}}},
			gitignores: map[string]string{".gitignore": "ignored.ts\n"},
		},
		{
			name:     "config negation restores gitignored explicit target",
			relative: "dist/important.ts",
			config: config.RslintConfig{
				{Ignores: []string{"!dist/important.ts"}},
				{Rules: config.Rules{"no-debugger": "error"}},
			},
			gitignores: map[string]string{".gitignore": "dist/\n"},
			wantLinted: true,
		},
		{
			name:     "nested negation restores explicit target",
			relative: "nested/keep.ts",
			config:   config.RslintConfig{{Rules: config.Rules{"no-debugger": "error"}}},
			gitignores: map[string]string{
				".gitignore":        "nested/*.ts\n",
				"nested/.gitignore": "!keep.ts\n",
			},
			wantLinted: true,
		},
		{
			name:     "ignored parent blocks nested source",
			relative: "blocked/keep.ts",
			config:   config.RslintConfig{{Rules: config.Rules{"no-debugger": "error"}}},
			gitignores: map[string]string{
				".gitignore":         "blocked/\n",
				"blocked/.gitignore": "!keep.ts\n",
			},
		},
		{
			name:      "parent ignore applies through nested config",
			configDir: "packages/app",
			relative:  "ignored/keep.ts",
			config:    config.RslintConfig{{Rules: config.Rules{"no-debugger": "error"}}},
			gitignores: map[string]string{
				".gitignore":                      "/packages/app/ignored/\n",
				"packages/app/ignored/.gitignore": "!keep.ts\n",
			},
		},
		{
			name:     "excluded parent keeps nested source unreachable",
			relative: "dist/types/private.ts",
			config:   config.RslintConfig{{Rules: config.Rules{"no-debugger": "error"}}},
			gitignores: map[string]string{
				".gitignore":            "dist/\n!dist/types/\n",
				"dist/types/.gitignore": "private.ts\n",
			},
		},
		{
			name:       "directory symlink remains lintable without ignore",
			relative:   "link/source.ts",
			config:     config.RslintConfig{{Rules: config.Rules{"no-debugger": "error"}}},
			symlinkDir: true,
			wantLinted: true,
		},
		{
			name:       "directory symlink uses physical Git chain",
			relative:   "link/source.ts",
			config:     config.RslintConfig{{Rules: config.Rules{"no-debugger": "error"}}},
			gitignores: map[string]string{".gitignore": "link/source.ts\n"},
			symlinkDir: true,
			wantLinted: true,
		},
		{
			name:         "directory symlink reads physical target Git source",
			relative:     "link/source.ts",
			config:       config.RslintConfig{{Rules: config.Rules{"no-debugger": "error"}}},
			symlinkDir:   true,
			targetIgnore: "source.ts\n",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			workspace := t.TempDir()
			configDir := workspace
			if test.configDir != "" {
				configDir = filepath.Join(workspace, test.configDir)
				if err := os.MkdirAll(configDir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if test.symlinkDir {
				targetDir := t.TempDir()
				if test.targetIgnore != "" {
					if err := os.WriteFile(filepath.Join(targetDir, ".gitignore"), []byte(test.targetIgnore), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink(targetDir, filepath.Join(configDir, "link")); err != nil {
					t.Skipf("directory symlink unavailable: %v", err)
				}
			}
			for relative, content := range test.gitignores {
				filePath := filepath.Join(workspace, relative)
				if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filePath, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			const malformed = "debugger; const value = ;\n"
			target := filepath.Join(configDir, test.relative)
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte(malformed), 0o644); err != nil {
				t.Fatal(err)
			}

			s := newTestServer()
			s.cwd = configDir
			s.fs = bundled.WrapFS(cachedvfs.From(osvfs.FS()))
			installJSConfigsForTest(s, map[string]config.RslintConfig{
				tspath.NormalizePath(configDir): test.config,
			})
			uri := documentURIFromPath(target)
			effective, configCwd, isJSConfig := s.getLintConfigForURI(uri)
			result, err := configuredSpeculativePipelineResultForTest(s,
				uri,
				context.Background(),
				malformed,
				effective,
				configCwd,
				isJSConfig,
				nil,
			)
			if err != nil {
				t.Fatalf("run lint: %v", err)
			}
			gotLinted := result.Observation.Native.HasTargetSyntaxErrors && len(result.Observation.Native.Diagnostics) > 0 &&
				strings.HasPrefix(result.Observation.Native.Diagnostics[0].RuleName, "TypeScript(TS")
			if gotLinted != test.wantLinted {
				t.Fatalf("linted=%v, want %v: diagnostics=%+v", gotLinted, test.wantLinted, result.Observation.Native.Diagnostics)
			}
		})
	}
}

func TestRunConfiguredLintForContent_VirtualProjectDirectoryAliases(t *testing.T) {
	for _, selector := range []string{`"files":["virtual/deep/new.ts"]`, `"include":["virtual/**/*.ts"]`} {
		for _, ownerAlias := range []bool{false, true} {
			for _, documentAlias := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/ownerAlias=%v/documentAlias=%v", selector, ownerAlias, documentAlias), func(t *testing.T) {
					root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
					physical := tspath.ResolvePath(root, "real")
					if err := os.MkdirAll(tspath.ResolvePath(physical, ".git"), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(tspath.ResolvePath(physical, "tsconfig.json"), []byte(`{"compilerOptions":{"noLib":true},`+selector+`}`), 0o644); err != nil {
						t.Fatal(err)
					}
					alias := func(name string) string {
						path := tspath.ResolvePath(root, name)
						if err := os.Symlink(physical, path); err != nil {
							t.Skipf("directory symlink unavailable: %v", err)
						}
						return path
					}
					owner, documentRoot := physical, physical
					if ownerAlias {
						owner = alias("owner")
					}
					if documentAlias {
						documentRoot = alias("document")
					}
					dependencyPath := tspath.ResolvePath(alias("dependency"), "virtual/dependency.ts")
					filePath := tspath.ResolvePath(documentRoot, "virtual/deep/new.ts")
					uri := documentURIFromPath(filePath)
					editorPath := uriToPath(uri)
					const content = "import { value } from '../dependency'; var result = value as number; debugger;\n"
					const dependency = "export declare const value: number;\n"
					s := newTestServer()
					s.cwd, s.fs = owner, bundled.WrapFS(osvfs.FS())
					s.documents[uri] = content
					s.documents[documentURIFromPath(dependencyPath)] = dependency
					entries := config.RslintConfig{{
						Plugins: []string{"@typescript-eslint"},
						Rules: config.Rules{
							"no-debugger": "error", "no-var": "error",
							"@typescript-eslint/no-unnecessary-type-assertion": "error",
						},
					}}
					projects := []string{tspath.ResolvePath(owner, "tsconfig.json")}
					result, err := configuredSpeculativePipelineResultForTest(s, uri, context.Background(), content, entries, owner, false, projects)
					if err != nil {
						t.Fatal(err)
					}
					if len(result.Observation.Native.Diagnostics) != 3 {
						t.Fatalf("virtual project aliases lost target or dependency type information: %+v", result.Observation.Native.Diagnostics)
					}
					for _, diagnostic := range result.Observation.Native.Diagnostics {
						if diagnostic.FilePath != editorPath {
							t.Fatalf("diagnostic path = %q, want editor path %q", diagnostic.FilePath, editorPath)
						}
					}
					fixed := runSpeculativeFixAllForTest(t, s, context.Background(), uri, content, documentLintSnapshotForTest(s, uri, entries, owner, false, projects))
					if strings.Contains(fixed, "var ") || strings.Contains(fixed, " as number") {
						t.Fatalf("virtual project aliases lost typed fixes: %q", fixed)
					}
					if s.documents[uri] != content || s.documents[documentURIFromPath(dependencyPath)] != dependency {
						t.Fatal("speculative fixes changed the editor buffers")
					}
					if _, err := os.Stat(tspath.ResolvePath(physical, "virtual")); !os.IsNotExist(err) {
						t.Fatalf("virtual directory was materialized: %v", err)
					}
				})
			}
		}
	}
}

func TestEditorOverlayKeepsMovedTargetAndIndependentAliases(t *testing.T) {
	for _, replacementExists := range []bool{false, true} {
		t.Run(fmt.Sprintf("replacementExists=%v", replacementExists), func(t *testing.T) {
			root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
			first, replacement := tspath.ResolvePath(root, "first"), tspath.ResolvePath(root, "replacement")
			for _, directory := range []string{first, tspath.ResolvePath(replacement, "virtual/deep")} {
				if err := os.MkdirAll(directory, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for name, content := range map[string]string{"first/first-only.ts": "first disk", "replacement/replacement-only.ts": "replacement disk", "replacement/virtual/deep/other.ts": "other disk"} {
				if err := os.WriteFile(tspath.ResolvePath(root, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if replacementExists {
				if err := os.WriteFile(tspath.ResolvePath(replacement, "virtual/deep/new.ts"), []byte("replacement target disk"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			alias := func(name, destination string) string {
				path := tspath.ResolvePath(root, name)
				if err := os.Symlink(destination, path); err != nil {
					t.Skipf("directory symlink unavailable: %v", err)
				}
				return path
			}
			moved, owner := alias("moved", first), alias("owner", first)
			dependency, alternate := alias("dependency", replacement), alias("alternate", replacement)
			s := newTestServer()
			s.cwd, s.fs = first, bundled.WrapFS(osvfs.FS())
			path := tspath.ResolvePath(moved, "virtual/deep/new.ts")
			uri := documentURIFromPath(path)
			const content = utils.BOM + "selected editor buffer"
			const dependencyContent = utils.BOM + "dependency editor buffer"
			s.documents[uri] = content
			s.documents[documentURIFromPath(tspath.ResolvePath(dependency, "virtual/deep/dependency.ts"))] = dependencyContent
			target := lspConfigTarget(path, first, s.fs)
			overlay := s.currentEditorOverlayFSForTarget(uri, target)
			if err := os.Remove(moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(replacement, moved); err != nil {
				t.Fatal(err)
			}
			for _, file := range []string{path, target.CanonicalPath, tspath.ResolvePath(owner, "virtual/deep/new.ts")} {
				rootedFile := tspath.RootedFilePathFromAbsolute(file)
				rootedPath := rootedFile.AsPath()
				rootedDir := rootedFile.Directory()
				if text, ok := overlay.ReadFile(rootedFile); !ok || text != strings.TrimPrefix(content, utils.BOM) {
					t.Fatalf("selected alias read %q = %q, %v", file, text, ok)
				}
				if !overlay.FileExists(rootedFile) || overlay.Stat(rootedPath) == nil || overlay.Stat(rootedPath).Size() != int64(len(strings.TrimPrefix(content, utils.BOM))) || !utils.SourceHasBOM(overlay, file) || overlay.Realpath(rootedPath).AsString() != target.CanonicalPath {
					t.Fatalf("selected alias metadata changed after retargeting: %q", file)
				}
				if !overlay.DirectoryExists(rootedDir) || !slices.Contains(overlay.GetAccessibleEntries(rootedDir).Files, "new.ts") {
					t.Fatalf("selected buffer disappeared from alias directory: %q", file)
				}
			}
			dependencyPath := tspath.ResolvePath(alternate, "virtual/deep/dependency.ts")
			rootedDependency := tspath.RootedFilePathFromAbsolute(dependencyPath)
			if text, ok := overlay.ReadFile(rootedDependency); !ok || text != strings.TrimPrefix(dependencyContent, utils.BOM) || !overlay.FileExists(rootedDependency) || overlay.Stat(rootedDependency.AsPath()) == nil || !utils.SourceHasBOM(overlay, dependencyPath) || overlay.Realpath(rootedDependency.AsPath()).AsString() != tspath.ResolvePath(replacement, "virtual/deep/dependency.ts") {
				t.Fatalf("independent dependency alias lost its own ancestry: %q, %v", text, ok)
			}
			if text, ok := overlay.ReadFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(moved, "virtual/deep/other.ts"))); !ok || text != "other disk" {
				t.Fatalf("other disk file was redirected to the selected target's old root: %q, %v", text, ok)
			}
			entries := overlay.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(moved))
			if slices.Contains(entries.Files, "first-only.ts") || !slices.Contains(entries.Files, "replacement-only.ts") || !slices.Contains(entries.Directories, "virtual") {
				t.Fatalf("directory projection mixed disk roots or lost the frozen buffer: %+v", entries)
			}
		})
	}
}

type sharedEditorEntriesFS struct {
	vfs.FS
	entries vfs.Entries
}

func (fs *sharedEditorEntriesFS) GetAccessibleEntries(tspath.RootedDirectoryPath) vfs.Entries {
	return fs.entries
}

func TestEditorOverlayAliasEntriesDoNotMutateSharedBacking(t *testing.T) {
	files, directories := make([]string, 16), make([]string, 16)
	for index := range files {
		files[index], directories[index] = "untouched", "untouched"
	}
	files[0], directories[0] = "z.ts", "z-directory"
	base := &configBoundaryIdentityFS{
		FS: &sharedEditorEntriesFS{FS: &mockFS{}, entries: vfs.Entries{
			Files: files[:1], Directories: directories[:1], Symlinks: map[string]struct{}{},
		}},
		caseSensitive: true,
		realPaths:     map[string]string{"/alias": "/physical"},
	}
	overlay := newFrozenLintTargetOverlayFS(base, map[string]string{
		"/document/a.ts": "editor", "/physical/a.ts": "editor", "/physical/extra/dependency.ts": "dependency",
	}, target.File{PathIdentity: config.PathIdentity{Path: "/document/a.ts", CanonicalPath: "/physical/a.ts", CanonicalParentPath: "/physical"}})
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			for range 32 {
				entries := overlay.GetAccessibleEntries("/alias")
				if strings.Join(entries.Files, ",") != "a.ts,z.ts" || strings.Join(entries.Directories, ",") != "extra,z-directory" {
					t.Errorf("alias entries are incomplete or unsorted: %+v", entries)
					return
				}
			}
		})
	}
	workers.Wait()
	for index := range files {
		wantFile, wantDirectory := "untouched", "untouched"
		if index == 0 {
			wantFile, wantDirectory = "z.ts", "z-directory"
		}
		if files[index] != wantFile || directories[index] != wantDirectory {
			t.Fatalf("shared backing changed at %d: files=%v directories=%v", index, files, directories)
		}
	}
}

func TestWatchedProjectGlobHigherPriorityDirectorySwitchesProject(t *testing.T) {
	f := newMultiProjectStoreFixture(t)
	s := f.server
	s.initialized = true
	s.backgroundCtx = context.Background()
	s.outgoingQueue = make(chan *lsproto.Message, 64)

	const indexText = "export const result = SHARED.member;\n"
	cfgB := f.writeFile(t, "configs/b/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["../../app/src/**/*.ts","../../types-b/**/*.d.ts"]}`)
	f.writeFile(t, "types-b/env.d.ts", "declare const SHARED: { member: string };\n")
	f.writeFile(t, "types-a/env.d.ts", "declare const SHARED: any;\n")
	indexPath := f.writeFile(t, "app/src/index.ts", indexText)
	indexURI := documentURIFromPath(indexPath)
	s.documents[indexURI] = indexText

	installJSConfigsForTest(s, map[string]config.RslintConfig{
		s.cwd: {
			{
				Files:           []string{"app/**/*.ts"},
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./configs/*/tsconfig.json"}}},
				Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
			},
		},
	})
	select {
	case <-s.refreshCh:
	default:
	}

	if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
		t.Fatalf("initial pushDiagnostics: %v", err)
	}
	if len(s.diagnostics[indexURI]) != 0 {
		t.Fatalf("initial diagnostics under configs/b = %+v, want 0", s.diagnostics[indexURI])
	}
	keyB := lintProgramLexicalPathID(cfgB, s.fs)
	if s.lintPrograms.programs[keyB] == nil {
		t.Fatal("expected configs/b resident before configs/a arrives")
	}

	// Move in higher-priority configs/a containing configs/a/tsconfig.json and
	// deliver only the directory Created event.
	stagedA := tspath.ResolvePath(f.root, "staged-a")
	f.writeFile(t, "staged-a/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["../../app/src/**/*.ts","../../types-a/**/*.d.ts"]}`)
	destA := tspath.ResolvePath(f.root, "configs/a")
	if err := os.Rename(stagedA, destA); err != nil {
		t.Fatal(err)
	}
	if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
		Changes: []*lsproto.FileEvent{{
			Uri:  documentURIFromPath(destA),
			Type: lsproto.FileChangeTypeCreated,
		}},
	}); err != nil {
		t.Fatalf("configs/a dir watch event: %v", err)
	}

	select {
	case <-s.refreshCh:
	default:
		t.Fatal("moving in higher-priority project glob directory did not trigger RefreshDiagnostics")
	}
	if len(s.lintPrograms.programs) != 0 {
		t.Fatal("moving in higher-priority project glob directory did not invalidate cached Programs")
	}

	if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
		t.Fatalf("refreshed pushDiagnostics: %v", err)
	}
	if len(s.diagnostics[indexURI]) != 1 || s.diagnostics[indexURI][0].RuleName != "@typescript-eslint/no-unsafe-member-access" {
		t.Fatalf("expected @typescript-eslint/no-unsafe-member-access after switching to configs/a, got %+v", s.diagnostics[indexURI])
	}
}

func TestWatchedProjectServiceSolutionReferenceDirectorySwitchesProject(t *testing.T) {
	f := newMultiProjectStoreFixture(t)
	s := f.server
	s.initialized = true
	s.backgroundCtx = context.Background()
	s.outgoingQueue = make(chan *lsproto.Message, 64)

	const indexText = "export const result = SHARED.member;\n"
	f.writeFile(t, "tsconfig.json", `{"files":[],"references":[{"path":"./configs/a"},{"path":"./configs/b"}]}`)
	cfgB := f.writeFile(t, "configs/b/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["../../app/src/**/*.ts","../../types-b/**/*.d.ts"]}`)
	f.writeFile(t, "types-b/env.d.ts", "declare const SHARED: { member: string };\n")
	f.writeFile(t, "types-a/env.d.ts", "declare const SHARED: any;\n")
	indexPath := f.writeFile(t, "app/src/index.ts", indexText)
	indexURI := documentURIFromPath(indexPath)
	s.documents[indexURI] = indexText

	projectService := true
	installJSConfigsForTest(s, map[string]config.RslintConfig{
		s.cwd: {
			{
				Files:           []string{"app/**/*.ts"},
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{ProjectService: &projectService}},
				Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
			},
		},
	})
	select {
	case <-s.refreshCh:
	default:
	}

	// First pass registers discovery watches and triggers refresh; second pass
	// settles with steady watcher coverage and records missing discovery probes.
	for range 2 {
		if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
			t.Fatalf("initial pushDiagnostics: %v", err)
		}
	}
	select {
	case <-s.refreshCh:
	default:
	}
	if len(s.diagnostics[indexURI]) != 0 {
		t.Fatalf("initial diagnostics under configs/b = %+v, want 0", s.diagnostics[indexURI])
	}
	keyB := lintProgramLexicalPathID(cfgB, s.fs)
	if s.lintPrograms.programs[keyB] == nil {
		t.Fatal("expected configs/b resident before configs/a arrives")
	}

	// Move in higher-priority solution reference configs/a and deliver only
	// the directory Created event.
	stagedA := tspath.ResolvePath(f.root, "staged-a")
	f.writeFile(t, "staged-a/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["../../app/src/**/*.ts","../../types-a/**/*.d.ts"]}`)
	destA := tspath.ResolvePath(f.root, "configs/a")
	if err := os.Rename(stagedA, destA); err != nil {
		t.Fatal(err)
	}
	if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
		Changes: []*lsproto.FileEvent{{
			Uri:  documentURIFromPath(destA),
			Type: lsproto.FileChangeTypeCreated,
		}},
	}); err != nil {
		t.Fatalf("configs/a dir watch event: %v", err)
	}

	select {
	case <-s.refreshCh:
	default:
		t.Fatal("moving in higher-priority solution reference directory did not trigger RefreshDiagnostics")
	}
	if len(s.lintPrograms.programs) != 0 {
		t.Fatal("moving in higher-priority solution reference directory did not invalidate cached Programs")
	}

	if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
		t.Fatalf("refreshed pushDiagnostics: %v", err)
	}
	if len(s.diagnostics[indexURI]) != 1 || s.diagnostics[indexURI][0].RuleName != "@typescript-eslint/no-unsafe-member-access" {
		t.Fatalf("expected @typescript-eslint/no-unsafe-member-access after switching to configs/a, got %+v", s.diagnostics[indexURI])
	}
}

func TestWatchedDeletingSiblingTypeScriptFileSwitchesProjectOwnership(t *testing.T) {
	for _, ext := range []string{"js", "tsx"} {
		t.Run(ext, func(t *testing.T) {
			f := newMultiProjectStoreFixture(t)
			s := f.server
			s.initialized = true
			s.backgroundCtx = context.Background()
			s.outgoingQueue = make(chan *lsproto.Message, 64)

			const targetText = "export const result = SHARED.member;\n"
			const unrelatedText = "export const ok = 1;\n"
			f.writeFile(t, "configs/a/tsconfig.json", `{"compilerOptions":{"noLib":true,"allowJs":true,"checkJs":true,"jsx":"preserve"},"include":["../../app/**/*","../../types-a/**/*.d.ts"]}`)
			f.writeFile(t, "configs/b/tsconfig.json", `{"compilerOptions":{"noLib":true,"allowJs":true,"checkJs":true,"jsx":"preserve"},"files":["../../app/index.`+ext+`","../../types-b/env.d.ts"]}`)
			f.writeFile(t, "types-a/env.d.ts", "declare const SHARED: any;\n")
			f.writeFile(t, "types-b/env.d.ts", "declare const SHARED: { member: string };\n")
			siblingTS := f.writeFile(t, "app/index.ts", "export const sibling = 1;\n")
			targetPath := f.writeFile(t, "app/index."+ext, targetText)
			f.writeFile(t, "pkg-c/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
			unrelatedPath := f.writeFile(t, "pkg-c/src/index.ts", unrelatedText)

			targetURI := documentURIFromPath(targetPath)
			unrelatedURI := documentURIFromPath(unrelatedPath)
			s.documents[targetURI] = targetText
			s.documents[unrelatedURI] = unrelatedText

			installJSConfigsForTest(s, map[string]config.RslintConfig{
				s.cwd: {
					{
						Files:           []string{"app/**/*"},
						Plugins:         []string{"@typescript-eslint"},
						LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./configs/a/tsconfig.json", "./configs/b/tsconfig.json"}}},
						Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
					},
					{
						Files:           []string{"pkg-c/**/*.ts"},
						Plugins:         []string{"@typescript-eslint"},
						LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./pkg-c/tsconfig.json"}}},
						Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
					},
				},
			})
			select {
			case <-s.refreshCh:
			default:
			}

			for _, uri := range []lsproto.DocumentUri{targetURI, unrelatedURI} {
				if err := s.pushDiagnostics(context.Background(), uri); err != nil {
					t.Fatalf("initial pushDiagnostics(%s): %v", uri, err)
				}
			}
			if len(s.diagnostics[targetURI]) != 0 {
				t.Fatalf("initial diagnostics under configs/b = %+v, want 0", s.diagnostics[targetURI])
			}
			targetGenBefore := s.docGeneration[targetURI]

			// Delete sibling app/index.ts: TypeScript now includes app/index.<ext>
			// in higher-priority project A.
			if err := os.Remove(siblingTS); err != nil {
				t.Fatal(err)
			}
			if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
				Changes: []*lsproto.FileEvent{{
					Uri:  documentURIFromPath(siblingTS),
					Type: lsproto.FileChangeTypeDeleted,
				}},
			}); err != nil {
				t.Fatalf("handleDidChangeWatchedFiles(delete index.ts): %v", err)
			}

			if s.docGeneration[targetURI] == targetGenBefore {
				t.Fatalf("deleting sibling app/index.ts did not invalidate open app/index.%s", ext)
			}

			if err := s.pushDiagnostics(context.Background(), targetURI); err != nil {
				t.Fatalf("refreshed pushDiagnostics: %v", err)
			}
			if len(s.diagnostics[targetURI]) != 1 || s.diagnostics[targetURI][0].RuleName != "@typescript-eslint/no-unsafe-member-access" {
				t.Fatalf("expected @typescript-eslint/no-unsafe-member-access after switching app/index.%s to configs/a, got %+v", ext, s.diagnostics[targetURI])
			}
		})
	}
}

func TestWatchedProjectGlobSymlinkedDirBelowSearchRootSwitchesProject(t *testing.T) {
	f := newMultiProjectStoreFixture(t)
	s := f.server
	s.initialized = true
	s.backgroundCtx = context.Background()
	s.outgoingQueue = make(chan *lsproto.Message, 64)

	const indexText = "export const result = SHARED.member;\n"
	realA := tspath.ResolvePath(f.root, "real/a")
	if err := os.MkdirAll(realA, 0o755); err != nil {
		t.Fatal(err)
	}
	configsDir := tspath.ResolvePath(f.root, "configs")
	if err := os.MkdirAll(configsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realA, tspath.ResolvePath(configsDir, "a")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	cfgB := f.writeFile(t, "configs/b/build/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["../../../app/src/**/*.ts","../../../types-b/**/*.d.ts"]}`)
	f.writeFile(t, "types-b/env.d.ts", "declare const SHARED: { member: string };\n")
	f.writeFile(t, "types-a/env.d.ts", "declare const SHARED: any;\n")
	indexPath := f.writeFile(t, "app/src/index.ts", indexText)
	indexURI := documentURIFromPath(indexPath)
	s.documents[indexURI] = indexText

	installJSConfigsForTest(s, map[string]config.RslintConfig{
		s.cwd: {
			{
				Files:           []string{"app/**/*.ts"},
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./configs/*/build/tsconfig.json"}}},
				Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
			},
		},
	})
	select {
	case <-s.refreshCh:
	default:
	}

	if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
		t.Fatalf("initial pushDiagnostics: %v", err)
	}
	if len(s.diagnostics[indexURI]) != 0 {
		t.Fatalf("initial diagnostics under configs/b = %+v, want 0", s.diagnostics[indexURI])
	}
	keyB := lintProgramLexicalPathID(cfgB, s.fs)
	if s.lintPrograms.programs[keyB] == nil {
		t.Fatal("expected configs/b/build resident before real/a/build arrives")
	}

	// Move build/ (containing tsconfig.json) into real/a/build and deliver only
	// the real-path directory Created event.
	stagedBuild := tspath.ResolvePath(f.root, "staged-build")
	f.writeFile(t, "staged-build/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["../../../app/src/**/*.ts","../../../types-a/**/*.d.ts"]}`)
	destBuild := tspath.ResolvePath(realA, "build")
	if err := os.Rename(stagedBuild, destBuild); err != nil {
		t.Fatal(err)
	}
	if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
		Changes: []*lsproto.FileEvent{{
			Uri:  documentURIFromPath(destBuild),
			Type: lsproto.FileChangeTypeCreated,
		}},
	}); err != nil {
		t.Fatalf("real/a/build dir watch event: %v", err)
	}

	select {
	case <-s.refreshCh:
	default:
		t.Fatal("moving build/ into symlink target real/a did not trigger RefreshDiagnostics")
	}
	if len(s.lintPrograms.programs) != 0 {
		t.Fatal("moving build/ into symlink target real/a did not invalidate cached Programs")
	}

	if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
		t.Fatalf("refreshed pushDiagnostics: %v", err)
	}
	if len(s.diagnostics[indexURI]) != 1 || s.diagnostics[indexURI][0].RuleName != "@typescript-eslint/no-unsafe-member-access" {
		t.Fatalf("expected @typescript-eslint/no-unsafe-member-access after switching to configs/a/build, got %+v", s.diagnostics[indexURI])
	}
}

func TestEvictedProjectContentEventsOnlyQueueDirectOwner(t *testing.T) {
	f := newMultiProjectStoreFixture(t)
	s := f.server
	s.initialized = true
	s.backgroundCtx = context.Background()
	s.outgoingQueue = make(chan *lsproto.Message, 128)
	s.lintPrograms.maxPrograms = 6

	const numProjects = 7
	cfgPaths := make([]string, numProjects)
	indexURIs := make([]lsproto.DocumentUri, numProjects)
	indexTexts := make([]string, numProjects)
	for i := range numProjects {
		pkg := fmt.Sprintf("packages/p%d", i)
		cfgPaths[i] = f.writeFile(t, pkg+"/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
		f.writeFile(t, pkg+"/src/dep.ts", fmt.Sprintf("export const value = { member: %d };\n", i))
		indexTexts[i] = "import { value } from './dep';\nexport const result = value.member;\n"
		indexPath := f.writeFile(t, pkg+"/src/index.ts", indexTexts[i])
		indexURIs[i] = documentURIFromPath(indexPath)
		s.documents[indexURIs[i]] = indexTexts[i]
	}

	installJSConfigsForTest(s, map[string]config.RslintConfig{
		s.cwd: {
			{
				Files:           []string{"packages/**/*.ts"},
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./packages/*/tsconfig.json"}}},
				Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
			},
		},
	})
	select {
	case <-s.refreshCh:
	default:
	}

	evictP0 := func() {
		t.Helper()
		for i := range numProjects {
			if err := s.pushDiagnostics(context.Background(), indexURIs[i]); err != nil {
				t.Fatalf("pushDiagnostics(p%d): %v", i, err)
			}
		}
		key0 := lintProgramLexicalPathID(cfgPaths[0], s.fs)
		if s.lintPrograms.programs[key0] != nil || s.lintPrograms.evictedPrograms[key0] == nil {
			t.Fatal("expected p0 evicted into evictedPrograms after linting p0..p6 with cap 6")
		}
		// Drain any pending schedule state before measuring affected documents.
		clear(s.lintSchedule.pending)
	}

	snapshotGenerations := func() []uint64 {
		gens := make([]uint64, numProjects)
		for i := range numProjects {
			gens[i] = s.docGeneration[indexURIs[i]]
		}
		return gens
	}

	assertOnlyP0Affected := func(label string, before []uint64) {
		t.Helper()
		if s.docGeneration[indexURIs[0]] == before[0] {
			t.Fatalf("%s did not invalidate p0/src/index.ts", label)
		}
		if _, pending := s.lintSchedule.pending[indexURIs[0]]; !pending {
			t.Fatalf("%s did not schedule p0/src/index.ts", label)
		}
		if len(s.lintSchedule.pending) != 1 {
			t.Fatalf("%s queued %d documents (%v), want exactly 1 (p0)", label, len(s.lintSchedule.pending), s.lintSchedule.pending)
		}
		for i := 1; i < numProjects; i++ {
			if s.docGeneration[indexURIs[i]] != before[i] {
				t.Fatalf("%s spuriously invalidated unrelated p%d/src/index.ts", label, i)
			}
		}
	}

	// 1. DidChange on evicted p0/src/index.ts must only affect p0.
	evictP0()
	before := snapshotGenerations()
	edited := indexTexts[0] + "// edit\n"
	if err := s.handleDidChange(context.Background(), &lsproto.DidChangeTextDocumentParams{
		TextDocument: lsproto.VersionedTextDocumentIdentifier{Uri: indexURIs[0], Version: 2},
		ContentChanges: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
			{WholeDocument: &lsproto.TextDocumentContentChangeWholeDocument{Text: edited}},
		},
	}); err != nil {
		t.Fatalf("handleDidChange(p0): %v", err)
	}
	assertOnlyP0Affected("DidChange(evicted p0)", before)

	// 2. Unchanged DidSave on evicted p0/src/index.ts must only affect p0.
	indexTexts[0] = edited
	evictP0()
	before = snapshotGenerations()
	if err := s.handleDidSave(context.Background(), &lsproto.DidSaveTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: indexURIs[0]},
	}); err != nil {
		t.Fatalf("handleDidSave(p0): %v", err)
	}
	assertOnlyP0Affected("DidSave(evicted p0)", before)

	// 3. Open-file save watcher echo on evicted p0/src/index.ts must only affect p0.
	evictP0()
	before = snapshotGenerations()
	if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
		Changes: []*lsproto.FileEvent{{
			Uri:  indexURIs[0],
			Type: lsproto.FileChangeTypeChanged,
		}},
	}); err != nil {
		t.Fatalf("handleDidChangeWatchedFiles(open p0/index.ts): %v", err)
	}
	assertOnlyP0Affected("WatchedOpenSaveEcho(evicted p0/index.ts)", before)
}

func TestWatchedRestoringDeletedSymlinkTargetAfterBrokenLintClearsDiagnostics(t *testing.T) {
	for _, kind := range []string{"file-symlink", "dir-symlink"} {
		t.Run(kind, func(t *testing.T) {
			f := newMultiProjectStoreFixture(t)
			s := f.server
			s.initialized = true
			s.backgroundCtx = context.Background()
			s.outgoingQueue = make(chan *lsproto.Message, 64)

			const indexText = "import { value } from './generated/dep';\nexport const result = value.member;\n"
			const depText = "export const value = { member: 'ok' };\n"

			sharedDir := tspath.ResolvePath(f.root, "shared")
			sharedDep := f.writeFile(t, "shared/dep.ts", depText)
			f.writeFile(t, "app/tsconfig.json", `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler"},"files":["index.ts"]}`)
			indexPath := f.writeFile(t, "app/index.ts", indexText)
			if kind == "file-symlink" {
				genDir := tspath.ResolvePath(f.root, "app/generated")
				if err := os.MkdirAll(genDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(sharedDep, tspath.ResolvePath(genDir, "dep.ts")); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			} else {
				if err := os.Symlink(sharedDir, tspath.ResolvePath(f.root, "app/generated")); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			}

			indexURI := documentURIFromPath(indexPath)
			s.documents[indexURI] = indexText
			installJSConfigsForTest(s, map[string]config.RslintConfig{
				s.cwd: {
					{
						Files:           []string{"app/**/*.ts"},
						Plugins:         []string{"@typescript-eslint"},
						LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./app/tsconfig.json"}}},
						Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
					},
				},
			})
			select {
			case <-s.refreshCh:
			default:
			}

			// 1. Initial lint succeeds cleanly with 0 diagnostics.
			if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
				t.Fatalf("initial pushDiagnostics: %v", err)
			}
			if len(s.diagnostics[indexURI]) != 0 {
				t.Fatalf("initial diagnostics = %+v, want 0", s.diagnostics[indexURI])
			}

			// 2. Delete the physical target, leaving the symlink dangling, and let
			// diagnostics finish while the link is broken.
			deletedPath := sharedDep
			if kind == "file-symlink" {
				if err := os.Remove(sharedDep); err != nil {
					t.Fatal(err)
				}
			} else {
				deletedPath = sharedDir
				if err := os.RemoveAll(sharedDir); err != nil {
					t.Fatal(err)
				}
			}
			genBeforeDelete := s.docGeneration[indexURI]
			if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
				Changes: []*lsproto.FileEvent{{
					Uri:  documentURIFromPath(deletedPath),
					Type: lsproto.FileChangeTypeDeleted,
				}},
			}); err != nil {
				t.Fatalf("delete target event: %v", err)
			}
			if s.docGeneration[indexURI] == genBeforeDelete {
				t.Fatalf("%s: deleting physical target did not invalidate app/index.ts", kind)
			}
			if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
				t.Fatalf("broken-link pushDiagnostics: %v", err)
			}
			if len(s.diagnostics[indexURI]) != 1 || s.diagnostics[indexURI][0].RuleName != "@typescript-eslint/no-unsafe-member-access" {
				t.Fatalf("%s: expected 1 diagnostic while link is broken, got %+v", kind, s.diagnostics[indexURI])
			}

			// 3. Restore the physical target and send Created for the physical path.
			restoredPath := sharedDep
			if kind == "file-symlink" {
				f.writeFile(t, "shared/dep.ts", depText)
			} else {
				f.writeFile(t, "shared/dep.ts", depText)
				restoredPath = sharedDir
			}
			genBeforeRestore := s.docGeneration[indexURI]
			if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
				Changes: []*lsproto.FileEvent{{
					Uri:  documentURIFromPath(restoredPath),
					Type: lsproto.FileChangeTypeCreated,
				}},
			}); err != nil {
				t.Fatalf("restore target event: %v", err)
			}
			if s.docGeneration[indexURI] == genBeforeRestore {
				t.Fatalf("%s: restoring physical target after broken lint did not invalidate app/index.ts", kind)
			}
			if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
				t.Fatalf("restored pushDiagnostics: %v", err)
			}
			if len(s.diagnostics[indexURI]) != 0 {
				t.Fatalf("%s: expected 0 diagnostics after restoring physical target, got %+v", kind, s.diagnostics[indexURI])
			}
		})
	}
}

func TestOpeningExistingFileInEvictedProjectOnlyQueuesOwnProject(t *testing.T) {
	f := newMultiProjectStoreFixture(t)
	s := f.server
	s.initialized = true
	s.backgroundCtx = context.Background()
	s.outgoingQueue = make(chan *lsproto.Message, 128)
	s.lintPrograms.maxPrograms = 6

	const numProjects = 8
	cfgPaths := make([]string, numProjects)
	indexURIs := make([]lsproto.DocumentUri, numProjects)
	depPaths := make([]string, numProjects)
	depTexts := make([]string, numProjects)
	for i := range numProjects {
		pkg := fmt.Sprintf("packages/p%d", i)
		cfgPaths[i] = f.writeFile(t, pkg+"/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
		depTexts[i] = fmt.Sprintf("export const value = { member: %d };\n", i)
		depPaths[i] = f.writeFile(t, pkg+"/src/dep.ts", depTexts[i])
		indexText := "import { value } from './dep';\nexport const result = value.member;\n"
		indexPath := f.writeFile(t, pkg+"/src/index.ts", indexText)
		indexURIs[i] = documentURIFromPath(indexPath)
		s.documents[indexURIs[i]] = indexText
	}

	installJSConfigsForTest(s, map[string]config.RslintConfig{
		s.cwd: {
			{
				Files:           []string{"packages/**/*.ts"},
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./packages/*/tsconfig.json"}}},
				Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
			},
		},
	})
	select {
	case <-s.refreshCh:
	default:
	}

	for i := range numProjects {
		if err := s.pushDiagnostics(context.Background(), indexURIs[i]); err != nil {
			t.Fatalf("pushDiagnostics(p%d): %v", i, err)
		}
	}
	key0 := lintProgramLexicalPathID(cfgPaths[0], s.fs)
	if s.lintPrograms.programs[key0] != nil || s.lintPrograms.evictedPrograms[key0] == nil {
		t.Fatal("expected p0 evicted into evictedPrograms after linting p0..p7 with cap 6")
	}
	clear(s.lintSchedule.pending)

	before := make([]uint64, numProjects)
	for i := range numProjects {
		before[i] = s.docGeneration[indexURIs[i]]
	}

	// Open existing on-disk p0/src/dep.ts: must queue ONLY p0/src/index.ts and
	// p0/src/dep.ts (2 documents, never p1..p7).
	dep0URI := documentURIFromPath(depPaths[0])
	if err := s.handleDidOpen(context.Background(), &lsproto.DidOpenTextDocumentParams{
		TextDocument: &lsproto.TextDocumentItem{
			Uri:     dep0URI,
			Version: 1,
			Text:    depTexts[0],
		},
	}); err != nil {
		t.Fatalf("handleDidOpen(p0/dep.ts): %v", err)
	}

	if len(s.lintSchedule.pending) != 2 {
		t.Fatalf("opening existing p0/src/dep.ts queued %d documents (%v), want exactly 2 (p0/index.ts + p0/dep.ts)", len(s.lintSchedule.pending), s.lintSchedule.pending)
	}
	if _, ok := s.lintSchedule.pending[indexURIs[0]]; !ok {
		t.Fatal("opening existing p0/src/dep.ts did not schedule p0/src/index.ts")
	}
	if _, ok := s.lintSchedule.pending[dep0URI]; !ok {
		t.Fatal("opening existing p0/src/dep.ts did not queue p0/src/dep.ts")
	}
	for i := 1; i < numProjects; i++ {
		if s.docGeneration[indexURIs[i]] != before[i] {
			t.Fatalf("opening existing p0/src/dep.ts spuriously invalidated unrelated p%d/src/index.ts", i)
		}
	}
}

func TestWatchedBrokenSymlinkOnFirstLintResolvesOnTargetCreated(t *testing.T) {
	for _, kind := range []string{"file-symlink", "dir-symlink", "wildcard-dir-symlink"} {
		t.Run(kind, func(t *testing.T) {
			f := newMultiProjectStoreFixture(t)
			s := f.server
			s.initialized = true
			s.backgroundCtx = context.Background()
			s.outgoingQueue = make(chan *lsproto.Message, 64)

			sharedDir := tspath.ResolvePath(f.root, "shared")
			sharedDep := tspath.ResolvePath(sharedDir, "dep.ts")
			var indexText, indexPath string
			switch kind {
			case "file-symlink":
				indexText = "import { value } from './generated/dep';\nexport const result = value.member;\n"
				f.writeFile(t, "app/tsconfig.json", `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler"},"files":["index.ts"]}`)
				indexPath = f.writeFile(t, "app/index.ts", indexText)
				genDir := tspath.ResolvePath(f.root, "app/generated")
				if err := os.MkdirAll(genDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(sharedDep, tspath.ResolvePath(genDir, "dep.ts")); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			case "dir-symlink":
				indexText = "import { value } from './generated/dep';\nexport const result = value.member;\n"
				f.writeFile(t, "app/tsconfig.json", `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler"},"files":["index.ts"]}`)
				indexPath = f.writeFile(t, "app/index.ts", indexText)
				// Create sharedDir before os.Symlink so Windows sets
				// SYMBOLIC_LINK_FLAG_DIRECTORY, then remove it before first lint.
				if err := os.MkdirAll(sharedDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(sharedDir, tspath.ResolvePath(f.root, "app/generated")); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
				if err := os.Remove(sharedDir); err != nil {
					t.Fatal(err)
				}
			case "wildcard-dir-symlink":
				indexText = "export const result = GENERATED_GLOBAL.member;\n"
				f.writeFile(t, "app/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
				indexPath = f.writeFile(t, "app/src/index.ts", indexText)
				if err := os.MkdirAll(sharedDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(sharedDir, tspath.ResolvePath(f.root, "app/src/gen")); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
				if err := os.Remove(sharedDir); err != nil {
					t.Fatal(err)
				}
			}

			indexURI := documentURIFromPath(indexPath)
			s.documents[indexURI] = indexText
			installJSConfigsForTest(s, map[string]config.RslintConfig{
				s.cwd: {
					{
						Files:           []string{"app/**/*.ts"},
						Plugins:         []string{"@typescript-eslint"},
						LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./app/tsconfig.json"}}},
						Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
					},
				},
			})
			select {
			case <-s.refreshCh:
			default:
			}

			// First lint happens while symlink is ALREADY broken (never previously observed live).
			if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
				t.Fatalf("first broken pushDiagnostics: %v", err)
			}
			if len(s.diagnostics[indexURI]) != 1 || s.diagnostics[indexURI][0].RuleName != "@typescript-eslint/no-unsafe-member-access" {
				t.Fatalf("%s: expected 1 diagnostic on first broken lint, got %+v", kind, s.diagnostics[indexURI])
			}

			// Create physical target and send only its Created event.
			var createdPath string
			switch kind {
			case "file-symlink":
				f.writeFile(t, "shared/dep.ts", "export const value = { member: 'ok' };\n")
				createdPath = sharedDep
			case "dir-symlink":
				f.writeFile(t, "shared/dep.ts", "export const value = { member: 'ok' };\n")
				createdPath = sharedDir
			case "wildcard-dir-symlink":
				f.writeFile(t, "shared/globals.d.ts", "declare const GENERATED_GLOBAL: { member: string };\n")
				createdPath = sharedDir
			}
			if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
				Changes: []*lsproto.FileEvent{{
					Uri:  documentURIFromPath(createdPath),
					Type: lsproto.FileChangeTypeCreated,
				}},
			}); err != nil {
				t.Fatalf("handleDidChangeWatchedFiles(Created %s): %v", createdPath, err)
			}
			select {
			case <-s.refreshCh:
			default:
				t.Fatalf("%s: creating target of initially-broken symlink did not trigger RefreshDiagnostics", kind)
			}
			if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
				t.Fatalf("refreshed pushDiagnostics: %v", err)
			}
			if len(s.diagnostics[indexURI]) != 0 {
				t.Fatalf("%s: expected 0 diagnostics after creating target, got %+v", kind, s.diagnostics[indexURI])
			}
		})
	}
}

func TestWatchedRestoringDeletedNodeModulesSymlinkTargetClearsDiagnostics(t *testing.T) {
	f := newMultiProjectStoreFixture(t)
	s := f.server
	s.initialized = true
	s.backgroundCtx = context.Background()
	s.outgoingQueue = make(chan *lsproto.Message, 64)

	const indexText = "import { value } from 'my-pkg';\nexport const result = value.member;\n"
	const pkgJSON = `{"name":"my-pkg","types":"./index.d.ts"}`
	const pkgTypes = "export declare const value: { member: string };\n"

	pkgDir := tspath.ResolvePath(f.root, "packages/my-pkg")
	f.writeFile(t, "packages/my-pkg/package.json", pkgJSON)
	f.writeFile(t, "packages/my-pkg/index.d.ts", pkgTypes)
	f.writeFile(t, "app/tsconfig.json", `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler"},"files":["index.ts"]}`)
	indexPath := f.writeFile(t, "app/index.ts", indexText)
	nodeModulesDir := tspath.ResolvePath(f.root, "app/node_modules")
	if err := os.MkdirAll(nodeModulesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(pkgDir, tspath.ResolvePath(nodeModulesDir, "my-pkg")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	indexURI := documentURIFromPath(indexPath)
	s.documents[indexURI] = indexText
	installJSConfigsForTest(s, map[string]config.RslintConfig{
		s.cwd: {
			{
				Files:           []string{"app/**/*.ts"},
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./app/tsconfig.json"}}},
				Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
			},
		},
	})
	select {
	case <-s.refreshCh:
	default:
	}

	// 1. Initial lint succeeds cleanly with 0 diagnostics.
	if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
		t.Fatalf("initial pushDiagnostics: %v", err)
	}
	if len(s.diagnostics[indexURI]) != 0 {
		t.Fatalf("initial diagnostics = %+v, want 0", s.diagnostics[indexURI])
	}

	// 2. Delete physical package directory, leaving node_modules/my-pkg dangling,
	// and let diagnostics finish while the link is broken.
	if err := os.RemoveAll(pkgDir); err != nil {
		t.Fatal(err)
	}
	genBeforeDelete := s.docGeneration[indexURI]
	if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
		Changes: []*lsproto.FileEvent{{
			Uri:  documentURIFromPath(pkgDir),
			Type: lsproto.FileChangeTypeDeleted,
		}},
	}); err != nil {
		t.Fatalf("delete packages/my-pkg event: %v", err)
	}
	if s.docGeneration[indexURI] == genBeforeDelete {
		t.Fatal("deleting packages/my-pkg did not invalidate app/index.ts")
	}
	if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
		t.Fatalf("broken-link pushDiagnostics: %v", err)
	}
	if len(s.diagnostics[indexURI]) != 1 || s.diagnostics[indexURI][0].RuleName != "@typescript-eslint/no-unsafe-member-access" {
		t.Fatalf("expected 1 diagnostic while node_modules/my-pkg is broken, got %+v", s.diagnostics[indexURI])
	}

	// 3. Restore packages/my-pkg and send only Created for packages/my-pkg.
	f.writeFile(t, "packages/my-pkg/package.json", pkgJSON)
	f.writeFile(t, "packages/my-pkg/index.d.ts", pkgTypes)
	genBeforeRestore := s.docGeneration[indexURI]
	if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
		Changes: []*lsproto.FileEvent{{
			Uri:  documentURIFromPath(pkgDir),
			Type: lsproto.FileChangeTypeCreated,
		}},
	}); err != nil {
		t.Fatalf("restore packages/my-pkg event: %v", err)
	}
	if s.docGeneration[indexURI] == genBeforeRestore {
		t.Fatal("restoring packages/my-pkg after broken lint did not invalidate app/index.ts")
	}
	if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
		t.Fatalf("restored pushDiagnostics: %v", err)
	}
	if len(s.diagnostics[indexURI]) != 0 {
		t.Fatalf("expected 0 diagnostics after restoring packages/my-pkg, got %+v", s.diagnostics[indexURI])
	}
}

func TestPlanARound5Regressions(t *testing.T) {
	t.Run("linked-declaration-backed-by-generated-file", func(t *testing.T) {
		f := newMultiProjectStoreFixture(t)
		s := f.server
		s.initialized = true
		s.backgroundCtx = context.Background()
		s.outgoingQueue = make(chan *lsproto.Message, 64)

		const indexText = "export const result = SHARED.member;\n"
		genPath := f.writeFile(t, "shared/env.d.ts.generated", "declare const SHARED: { member: string };\n")
		f.writeFile(t, "app/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["*.ts","*.d.ts"]}`)
		indexPath := f.writeFile(t, "app/index.ts", indexText)
		if err := os.Symlink(genPath, tspath.ResolvePath(f.root, "app/env.d.ts")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}

		indexURI := documentURIFromPath(indexPath)
		s.documents[indexURI] = indexText
		installJSConfigsForTest(s, map[string]config.RslintConfig{
			s.cwd: {{
				Files:           []string{"app/**/*.ts"},
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./app/tsconfig.json"}}},
				Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
			}},
		})
		select {
		case <-s.refreshCh:
		default:
		}

		if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
			t.Fatal(err)
		}
		if len(s.diagnostics[indexURI]) != 0 {
			t.Fatalf("initial diagnostics = %+v, want 0", s.diagnostics[indexURI])
		}

		f.writeFile(t, "shared/env.d.ts.generated", "declare const SHARED: any;\n")
		if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
			Changes: []*lsproto.FileEvent{{
				Uri:  documentURIFromPath(genPath),
				Type: lsproto.FileChangeTypeChanged,
			}},
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-s.refreshCh:
		default:
			t.Fatal("changing .generated symlink target did not trigger RefreshDiagnostics")
		}
		if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
			t.Fatal(err)
		}
		if len(s.diagnostics[indexURI]) != 1 || s.diagnostics[indexURI][0].RuleName != "@typescript-eslint/no-unsafe-member-access" {
			t.Fatalf("expected @typescript-eslint/no-unsafe-member-access after .generated change, got %+v", s.diagnostics[indexURI])
		}
	})

	for _, mode := range []string{"watched-changed", "did-open-resident", "did-open-evicted"} {
		t.Run("missing-import-under-linked-directory/"+mode, func(t *testing.T) {
			f := newMultiProjectStoreFixture(t)
			s := f.server
			s.initialized = true
			s.backgroundCtx = context.Background()
			s.outgoingQueue = make(chan *lsproto.Message, 64)
			if mode == "did-open-evicted" {
				s.lintPrograms.maxPrograms = 1
			}

			const indexText = "import { value } from './generated/dep';\nexport const result = value.member;\n"
			sharedDir := tspath.ResolvePath(f.root, "shared")
			if err := os.MkdirAll(sharedDir, 0o755); err != nil {
				t.Fatal(err)
			}
			f.writeFile(t, "app/tsconfig.json", `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler"},"files":["index.ts"]}`)
			indexPath := f.writeFile(t, "app/index.ts", indexText)
			if err := os.Symlink(sharedDir, tspath.ResolvePath(f.root, "app/generated")); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			f.writeFile(t, "pkg-b/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
			unrelatedPath := f.writeFile(t, "pkg-b/src/index.ts", "export const ok = 1;\n")

			indexURI := documentURIFromPath(indexPath)
			unrelatedURI := documentURIFromPath(unrelatedPath)
			s.documents[indexURI] = indexText
			s.documents[unrelatedURI] = "export const ok = 1;\n"
			installJSConfigsForTest(s, map[string]config.RslintConfig{
				s.cwd: {
					{
						Files:           []string{"app/**/*.ts"},
						Plugins:         []string{"@typescript-eslint"},
						LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./app/tsconfig.json"}}},
						Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
					},
					{
						Files:           []string{"pkg-b/**/*.ts"},
						Plugins:         []string{"@typescript-eslint"},
						LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./pkg-b/tsconfig.json"}}},
						Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
					},
				},
			})
			select {
			case <-s.refreshCh:
			default:
			}

			if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
				t.Fatal(err)
			}
			if len(s.diagnostics[indexURI]) != 1 {
				t.Fatalf("expected 1 initial diagnostic while shared/dep.ts is missing, got %+v", s.diagnostics[indexURI])
			}
			if err := s.pushDiagnostics(context.Background(), unrelatedURI); err != nil {
				t.Fatal(err)
			}
			genUnrelated := s.docGeneration[unrelatedURI]

			const depText = "export const value = { member: 'ok' };\n"
			depPath := f.writeFile(t, "shared/dep.ts", depText)
			depURI := documentURIFromPath(depPath)
			if mode == "watched-changed" {
				if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
					Changes: []*lsproto.FileEvent{{Uri: depURI, Type: lsproto.FileChangeTypeChanged}},
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				clear(s.lintSchedule.pending)
				if err := s.handleDidOpen(context.Background(), &lsproto.DidOpenTextDocumentParams{
					TextDocument: &lsproto.TextDocumentItem{Uri: depURI, Version: 1, Text: depText},
				}); err != nil {
					t.Fatal(err)
				}
				if _, ok := s.lintSchedule.pending[indexURI]; !ok {
					t.Fatalf("%s: opening shared/dep.ts did not schedule app/index.ts", mode)
				}
				if s.docGeneration[unrelatedURI] != genUnrelated {
					t.Fatalf("%s: opening shared/dep.ts invalidated unrelated pkg-b", mode)
				}
			}
			if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
				t.Fatal(err)
			}
			if len(s.diagnostics[indexURI]) != 0 {
				t.Fatalf("%s: expected 0 diagnostics after shared/dep.ts appeared, got %+v", mode, s.diagnostics[indexURI])
			}
		})
	}

	t.Run("higher-priority-jsonc-project", func(t *testing.T) {
		f := newMultiProjectStoreFixture(t)
		s := f.server
		s.initialized = true
		s.backgroundCtx = context.Background()
		s.outgoingQueue = make(chan *lsproto.Message, 64)

		const indexText = "export const result = SHARED.member;\n"
		f.writeFile(t, "configs/b/tsconfig.jsonc", `{"compilerOptions":{"noLib":true},"include":["../../app/src/**/*.ts","../../types-b/**/*.d.ts"]}`)
		f.writeFile(t, "types-b/env.d.ts", "declare const SHARED: { member: string };\n")
		f.writeFile(t, "types-a/env.d.ts", "declare const SHARED: any;\n")
		indexPath := f.writeFile(t, "app/src/index.ts", indexText)
		indexURI := documentURIFromPath(indexPath)
		s.documents[indexURI] = indexText

		installJSConfigsForTest(s, map[string]config.RslintConfig{
			s.cwd: {{
				Files:           []string{"app/**/*.ts"},
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./configs/*/tsconfig.jsonc"}}},
				Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
			}},
		})
		select {
		case <-s.refreshCh:
		default:
		}

		if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
			t.Fatal(err)
		}
		if len(s.diagnostics[indexURI]) != 0 {
			t.Fatalf("initial diagnostics under configs/b/tsconfig.jsonc = %+v, want 0", s.diagnostics[indexURI])
		}

		cfgA := f.writeFile(t, "configs/a/tsconfig.jsonc", `{"compilerOptions":{"noLib":true},"include":["../../app/src/**/*.ts","../../types-a/**/*.d.ts"]}`)
		if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
			Changes: []*lsproto.FileEvent{{Uri: documentURIFromPath(cfgA), Type: lsproto.FileChangeTypeCreated}},
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-s.refreshCh:
		default:
			t.Fatal("creating higher-priority configs/a/tsconfig.jsonc did not trigger RefreshDiagnostics")
		}
		if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
			t.Fatal(err)
		}
		if len(s.diagnostics[indexURI]) != 1 || s.diagnostics[indexURI][0].RuleName != "@typescript-eslint/no-unsafe-member-access" {
			t.Fatalf("expected @typescript-eslint/no-unsafe-member-access after configs/a/tsconfig.jsonc appeared, got %+v", s.diagnostics[indexURI])
		}
	})

	for _, mode := range []string{"watched-changed", "did-open"} {
		t.Run("missing-literal-include-after-eviction/"+mode, func(t *testing.T) {
			f := newMultiProjectStoreFixture(t)
			s := f.server
			s.initialized = true
			s.backgroundCtx = context.Background()
			s.outgoingQueue = make(chan *lsproto.Message, 64)
			s.lintPrograms.maxPrograms = 1

			const indexText = "export const result = LITERAL_GLOBAL.member;\n"
			cfgA := f.writeFile(t, "p0/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/index.ts","src/env.d.ts"]}`)
			indexPath := f.writeFile(t, "p0/src/index.ts", indexText)
			f.writeFile(t, "pkg-b/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
			unrelatedPath := f.writeFile(t, "pkg-b/src/index.ts", "export const ok = 1;\n")

			indexURI := documentURIFromPath(indexPath)
			unrelatedURI := documentURIFromPath(unrelatedPath)
			s.documents[indexURI] = indexText
			s.documents[unrelatedURI] = "export const ok = 1;\n"

			installJSConfigsForTest(s, map[string]config.RslintConfig{
				s.cwd: {
					{
						Files:           []string{"p0/**/*.ts"},
						Plugins:         []string{"@typescript-eslint"},
						LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./p0/tsconfig.json"}}},
						Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
					},
					{
						Files:           []string{"pkg-b/**/*.ts"},
						Plugins:         []string{"@typescript-eslint"},
						LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./pkg-b/tsconfig.json"}}},
						Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
					},
				},
			})
			select {
			case <-s.refreshCh:
			default:
			}

			if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
				t.Fatal(err)
			}
			if len(s.diagnostics[indexURI]) != 1 {
				t.Fatalf("expected 1 initial diagnostic before p0/src/env.d.ts exists, got %+v", s.diagnostics[indexURI])
			}
			if err := s.pushDiagnostics(context.Background(), unrelatedURI); err != nil {
				t.Fatal(err)
			}
			keyA := lintProgramLexicalPathID(cfgA, s.fs)
			if s.lintPrograms.programs[keyA] != nil || s.lintPrograms.evictedPrograms[keyA] == nil {
				t.Fatal("expected p0 evicted into evictedPrograms")
			}
			genUnrelated := s.docGeneration[unrelatedURI]

			const envText = "declare const LITERAL_GLOBAL: { member: string };\n"
			envPath := f.writeFile(t, "p0/src/env.d.ts", envText)
			envURI := documentURIFromPath(envPath)
			if mode == "watched-changed" {
				if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{
					Changes: []*lsproto.FileEvent{{Uri: envURI, Type: lsproto.FileChangeTypeChanged}},
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				clear(s.lintSchedule.pending)
				if err := s.handleDidOpen(context.Background(), &lsproto.DidOpenTextDocumentParams{
					TextDocument: &lsproto.TextDocumentItem{Uri: envURI, Version: 1, Text: envText},
				}); err != nil {
					t.Fatal(err)
				}
				if _, ok := s.lintSchedule.pending[indexURI]; !ok {
					t.Fatal("did-open on literal include p0/src/env.d.ts did not schedule evicted p0/src/index.ts")
				}
				if s.docGeneration[unrelatedURI] != genUnrelated {
					t.Fatal("did-open on literal include p0/src/env.d.ts invalidated unrelated pkg-b")
				}
			}
			if err := s.pushDiagnostics(context.Background(), indexURI); err != nil {
				t.Fatal(err)
			}
			if len(s.diagnostics[indexURI]) != 0 {
				t.Fatalf("%s: expected 0 diagnostics after p0/src/env.d.ts appeared, got %+v", mode, s.diagnostics[indexURI])
			}
		})
	}
}

func TestServerUntitledDraftsDoNotInvalidateOrConflictWithResidentPrograms(t *testing.T) {
	f := newMultiProjectStoreFixture(t)
	s := f.server
	s.initialized = true
	s.backgroundCtx = context.Background()
	s.outgoingQueue = make(chan *lsproto.Message, 128)

	cfgA := f.writeFile(t, "pkg-a/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
	indexAPath := f.writeFile(t, "pkg-a/src/index.ts", "export const a: number = 1;\n")
	cfgB := f.writeFile(t, "pkg-b/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
	indexBPath := f.writeFile(t, "pkg-b/src/index.ts", "export const b: number = 1;\n")

	indexAURI := documentURIFromPath(indexAPath)
	indexBURI := documentURIFromPath(indexBPath)
	s.documents[indexAURI] = "export const a: number = 1;\n"
	s.documents[indexBURI] = "export const b: number = 1;\n"

	installJSConfigsForTest(s, map[string]config.RslintConfig{
		s.cwd: {
			{
				Files:           []string{"pkg-a/**/*.ts"},
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./pkg-a/tsconfig.json"}}},
				Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
			},
			{
				Files:           []string{"pkg-b/**/*.ts"},
				Plugins:         []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./pkg-b/tsconfig.json"}}},
				Rules:           config.Rules{"@typescript-eslint/no-unsafe-member-access": "error"},
			},
		},
	})
	select {
	case <-s.refreshCh:
	default:
	}

	for _, uri := range []lsproto.DocumentUri{indexAURI, indexBURI} {
		if err := s.pushDiagnostics(context.Background(), uri); err != nil {
			t.Fatalf("initial pushDiagnostics(%s): %v", uri, err)
		}
	}
	keyA := lintProgramLexicalPathID(cfgA, s.fs)
	keyB := lintProgramLexicalPathID(cfgB, s.fs)
	hostA := s.lintPrograms.programs[keyA].program.Host()
	progB := s.lintPrograms.programs[keyB].program
	storeGen := s.lintPrograms.generation
	docGenB := s.docGeneration[indexBURI]

	assertRealFileEditsReuseResidentHost := func(label string, versionStart int32) {
		t.Helper()
		for i := range int32(2) {
			nextText := fmt.Sprintf("export const a: number = %d;\n", versionStart+i)
			if err := s.handleDidChange(context.Background(), makeDidChangeParams(indexAURI, versionStart+i, nextText)); err != nil {
				t.Fatalf("%s handleDidChange(pkg-a): %v", label, err)
			}
			if err := s.pushDiagnostics(context.Background(), indexAURI); err != nil {
				t.Fatalf("%s pushDiagnostics(pkg-a): %v", label, err)
			}
			if s.lintPrograms.generation != storeGen {
				t.Fatalf("%s: real-file edit incremented store generation %d -> %d (aliasesConflict or invalidation)", label, storeGen, s.lintPrograms.generation)
			}
			if s.lintPrograms.programs[keyA] == nil || s.lintPrograms.programs[keyA].program.Host() != hostA {
				t.Fatalf("%s: real-file edit did not reuse resident pkg-a host", label)
			}
			if s.lintPrograms.programs[keyB] == nil || s.lintPrograms.programs[keyB].program != progB {
				t.Fatalf("%s: disrupted unrelated pkg-b resident Program", label)
			}
			if s.docGeneration[indexBURI] != docGenB {
				t.Fatalf("%s: invalidated unrelated pkg-b document generation", label)
			}
		}
	}

	openUntitled := func(uri lsproto.DocumentUri, text string) {
		t.Helper()
		clear(s.lintSchedule.pending)
		if err := s.handleDidOpen(context.Background(), &lsproto.DidOpenTextDocumentParams{
			TextDocument: &lsproto.TextDocumentItem{Uri: uri, Version: 1, Text: text},
		}); err != nil {
			t.Fatalf("handleDidOpen(%s): %v", uri, err)
		}
		if s.lintPrograms.generation != storeGen {
			t.Fatalf("handleDidOpen(%s) invalidated lintProgramStore", uri)
		}
		if s.docGeneration[indexBURI] != docGenB {
			t.Fatalf("handleDidOpen(%s) invalidated unrelated pkg-b", uri)
		}
		if _, queuedB := s.lintSchedule.pending[indexBURI]; queuedB {
			t.Fatalf("handleDidOpen(%s) queued unrelated pkg-b", uri)
		}
	}

	// 1. Single opaque untitled draft.
	const draft1 = lsproto.DocumentUri("untitled:Untitled-1")
	const draft2 = lsproto.DocumentUri("untitled:Untitled-2")
	openUntitled(draft1, "export const d = 1;\n")
	assertRealFileEditsReuseResidentHost("single-opaque-draft", 2)

	// 2. Two opaque untitled drafts with identical text.
	openUntitled(draft2, "export const d = 1;\n")
	assertRealFileEditsReuseResidentHost("two-opaque-drafts-same-text", 4)

	// 3. Two opaque untitled drafts with DIFFERENT text (must NOT trigger aliasesConflict).
	if err := s.handleDidChange(context.Background(), makeDidChangeParams(draft2, 2, "export const d = 999;\n")); err != nil {
		t.Fatalf("handleDidChange(draft2): %v", err)
	}
	assertRealFileEditsReuseResidentHost("two-opaque-drafts-different-text", 6)

	// 4. Absolute-path untitled draft (untitled:/workspace/notes/draft.ts).
	absUntitled := lsproto.DocumentUri("untitled:" + tspath.ResolvePath(f.root, "notes/draft.ts"))
	openUntitled(absUntitled, "export const notes = 1;\n")
	if err := s.handleDidChange(context.Background(), makeDidChangeParams(absUntitled, 2, "export const notes = 2;\n")); err != nil {
		t.Fatalf("handleDidChange(absUntitled): %v", err)
	}
	if err := s.handleDidSave(context.Background(), &lsproto.DidSaveTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: absUntitled},
	}); err != nil {
		t.Fatalf("handleDidSave(absUntitled): %v", err)
	}
	assertRealFileEditsReuseResidentHost("absolute-path-untitled-draft", 8)
	for _, u := range []lsproto.DocumentUri{draft1, draft2, absUntitled} {
		if err := s.handleDidClose(context.Background(), &lsproto.DidCloseTextDocumentParams{
			TextDocument: lsproto.TextDocumentIdentifier{Uri: u},
		}); err != nil {
			t.Fatalf("handleDidClose(%s): %v", u, err)
		}
	}
	if s.lintPrograms.generation != storeGen || s.docGeneration[indexBURI] != docGenB {
		t.Fatal("closing untitled drafts invalidated resident Programs or unrelated pkg-b")
	}

	// 5. Linting an untitled URI colliding with an open resident file must not
	// trigger aliasesConflict or invalidate resident Programs.
	collidingUntitled := lsproto.DocumentUri("untitled:" + indexAPath)
	openUntitled(collidingUntitled, "export const a: string = 'virtual';\n")
	if err := s.pushDiagnostics(context.Background(), collidingUntitled); err != nil {
		t.Fatalf("pushDiagnostics(collidingUntitled): %v", err)
	}
	if s.lintPrograms.generation != storeGen {
		t.Fatalf("pushDiagnostics(collidingUntitled) invalidated lintProgramStore: %d -> %d", storeGen, s.lintPrograms.generation)
	}
	if s.lintPrograms.programs[keyA] == nil || s.lintPrograms.programs[keyA].program.Host() != hostA {
		t.Fatal("pushDiagnostics(collidingUntitled) disrupted resident pkg-a")
	}
	if s.lintPrograms.programs[keyB] == nil || s.lintPrograms.programs[keyB].program != progB {
		t.Fatal("pushDiagnostics(collidingUntitled) disrupted resident pkg-b")
	}
	if _, owned := s.lintPrograms.documentPrograms[collidingUntitled]; owned {
		t.Fatal("pushDiagnostics(collidingUntitled) registered untitled URI in documentPrograms")
	}
	if err := s.handleDidClose(context.Background(), &lsproto.DidCloseTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: collidingUntitled},
	}); err != nil {
		t.Fatalf("handleDidClose(collidingUntitled): %v", err)
	}

	// 6. Linting an untitled draft inside an evicted project must not build or
	// poison that project's resident Program.
	s.lintPrograms.maxPrograms = 1
	if err := s.pushDiagnostics(context.Background(), indexBURI); err != nil {
		t.Fatalf("pushDiagnostics(pkg-b) to evict pkg-a: %v", err)
	}
	if s.lintPrograms.programs[keyA] != nil {
		t.Fatal("expected pkg-a evicted before linting phantom untitled draft")
	}
	phantomUntitled := lsproto.DocumentUri("untitled:" + tspath.ResolvePath(f.root, "pkg-a/src/draft.ts"))
	if err := s.handleDidOpen(context.Background(), &lsproto.DidOpenTextDocumentParams{
		TextDocument: &lsproto.TextDocumentItem{
			Uri:     phantomUntitled,
			Version: 1,
			Text:    "declare const PHANTOM_GLOBAL: { member: string };\n",
		},
	}); err != nil {
		t.Fatalf("handleDidOpen(phantomUntitled): %v", err)
	}
	if err := s.pushDiagnostics(context.Background(), phantomUntitled); err != nil {
		t.Fatalf("pushDiagnostics(phantomUntitled): %v", err)
	}
	if s.lintPrograms.programs[keyA] != nil {
		t.Fatal("pushDiagnostics(phantomUntitled) materialized a resident Program for pkg-a")
	}
	if _, owned := s.lintPrograms.documentPrograms[phantomUntitled]; owned {
		t.Fatal("pushDiagnostics(phantomUntitled) registered untitled URI in documentPrograms")
	}
	if err := s.handleDidChange(context.Background(), makeDidChangeParams(phantomUntitled, 2, "declare const PHANTOM_GLOBAL: { member: number };\n")); err != nil {
		t.Fatalf("handleDidChange(phantomUntitled): %v", err)
	}
	if err := s.handleDidClose(context.Background(), &lsproto.DidCloseTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: phantomUntitled},
	}); err != nil {
		t.Fatalf("handleDidClose(phantomUntitled): %v", err)
	}
	if err := s.handleDidChange(context.Background(), makeDidChangeParams(indexAURI, 10, "export const result = PHANTOM_GLOBAL.member;\n")); err != nil {
		t.Fatalf("handleDidChange(pkg-a PHANTOM_GLOBAL): %v", err)
	}
	if err := s.pushDiagnostics(context.Background(), indexAURI); err != nil {
		t.Fatalf("pushDiagnostics(pkg-a PHANTOM_GLOBAL): %v", err)
	}
	if len(s.diagnostics[indexAURI]) != 1 || s.diagnostics[indexAURI][0].RuleName != "@typescript-eslint/no-unsafe-member-access" {
		t.Fatalf("pkg-a was poisoned by closed phantom untitled draft; got diagnostics %+v", s.diagnostics[indexAURI])
	}

	// 7. Unsaved file:// URI (existedOnDisk == false) MUST still invalidate.
	s.lintPrograms.maxPrograms = defaultMaxResidentPrograms
	storeGen = s.lintPrograms.generation
	unsavedFileURI := documentURIFromPath(tspath.ResolvePath(f.root, "pkg-a/src/draft.ts"))
	if err := s.handleDidOpen(context.Background(), &lsproto.DidOpenTextDocumentParams{
		TextDocument: &lsproto.TextDocumentItem{Uri: unsavedFileURI, Version: 1, Text: "export const unsaved = 1;\n"},
	}); err != nil {
		t.Fatalf("handleDidOpen(unsaved file://): %v", err)
	}
	if s.lintPrograms.generation == storeGen || len(s.lintPrograms.programs) != 0 {
		t.Fatal("unsaved file:// URI did not invalidate resident Programs")
	}
}
