package lsp

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// fixGroup represents an atomic set of text edits from a single diagnostic.
// Used by mergeNonOverlappingFixGroups tests.
type fixGroup struct {
	edits    []*lsproto.TextEdit
	minStart int
	maxEnd   int
}

// mergeNonOverlappingFixGroups sorts fix groups by start position and returns
// the merged text edits from non-overlapping groups using a greedy algorithm.
func mergeNonOverlappingFixGroups(groups []fixGroup) []*lsproto.TextEdit {
	if len(groups) == 0 {
		return nil
	}
	sort.Slice(groups, func(i, j int) bool {
		return groups[i].minStart < groups[j].minStart
	})
	var allEdits []*lsproto.TextEdit
	lastEnd := 0
	for _, g := range groups {
		if g.minStart >= lastEnd {
			allEdits = append(allEdits, g.edits...)
			lastEnd = g.maxEnd
		}
	}
	return allEdits
}

// ======== isFixAllRequest tests ========

func TestIsFixAllRequest_Nil(t *testing.T) {
	if isFixAllRequest(nil) {
		t.Error("nil context should not be fixAll")
	}
}

func TestIsFixAllRequest_NoOnly(t *testing.T) {
	ctx := &lsproto.CodeActionContext{}
	if isFixAllRequest(ctx) {
		t.Error("context without Only should not be fixAll")
	}
}

func TestIsFixAllRequest_QuickFixOnly(t *testing.T) {
	only := []lsproto.CodeActionKind{lsproto.CodeActionKindQuickFix}
	ctx := &lsproto.CodeActionContext{Only: &only}
	if isFixAllRequest(ctx) {
		t.Error("quickfix-only context should not be fixAll")
	}
}

func TestIsFixAllRequest_SourceFixAll(t *testing.T) {
	only := []lsproto.CodeActionKind{lsproto.CodeActionKindSourceFixAll}
	ctx := &lsproto.CodeActionContext{Only: &only}
	if !isFixAllRequest(ctx) {
		t.Error("source.fixAll should be recognized as fixAll")
	}
}

func TestIsFixAllRequest_SourceFixAllRslint(t *testing.T) {
	only := []lsproto.CodeActionKind{"source.fixAll.rslint"}
	ctx := &lsproto.CodeActionContext{Only: &only}
	if !isFixAllRequest(ctx) {
		t.Error("source.fixAll.rslint should be recognized as fixAll")
	}
}

func TestIsFixAllRequest_MixedKinds(t *testing.T) {
	only := []lsproto.CodeActionKind{lsproto.CodeActionKindQuickFix, "source.fixAll.rslint"}
	ctx := &lsproto.CodeActionContext{Only: &only}
	if !isFixAllRequest(ctx) {
		t.Error("mixed kinds containing source.fixAll.rslint should be fixAll")
	}
}

func TestIsFixAllRequest_OtherSourceFixAll(t *testing.T) {
	only := []lsproto.CodeActionKind{"source.fixAll.eslint"}
	ctx := &lsproto.CodeActionContext{Only: &only}
	if isFixAllRequest(ctx) {
		t.Error("source.fixAll.eslint should not be recognized as rslint fixAll")
	}
}

func TestIsFixAllRequest_EmptyOnly(t *testing.T) {
	only := []lsproto.CodeActionKind{}
	ctx := &lsproto.CodeActionContext{Only: &only}
	if isFixAllRequest(ctx) {
		t.Error("empty Only array should not be fixAll")
	}
}

func TestIsFixAllRequest_SourceOrganizeImports(t *testing.T) {
	only := []lsproto.CodeActionKind{lsproto.CodeActionKindSourceOrganizeImports}
	ctx := &lsproto.CodeActionContext{Only: &only}
	if isFixAllRequest(ctx) {
		t.Error("source.organizeImports should not be fixAll")
	}
}

// ======== handleFixAllCodeAction tests ========

func TestHandleFixAllCodeActionBeforeInitialization(t *testing.T) {
	s := newTestServer()
	resp, err := s.handleFixAllCodeAction(context.Background(), "file:///project/test.ts")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.CommandOrCodeActionArray == nil || len(*resp.CommandOrCodeActionArray) != 0 {
		t.Error("expected empty code actions before initialization")
	}
}

func TestHandleFixAllCodeAction_NonTSFile(t *testing.T) {
	s := newTestServer()
	resp, err := s.handleFixAllCodeAction(context.Background(), "file:///project/styles.css")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.CommandOrCodeActionArray == nil || len(*resp.CommandOrCodeActionArray) != 0 {
		t.Error("expected empty code actions for non-TS file")
	}
}

func TestHandleFixAllCodeAction_GitignoredFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "source.ts")
	if err := os.WriteFile(target, []byte("var value = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("source.ts\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := newTestServer()
	s.cwd = dir
	s.fs = bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	s.initialized = true
	installJSConfigsForTest(s, map[string]config.RslintConfig{
		tspath.NormalizePath(dir): {{Rules: config.Rules{"no-var": "error"}}},
	})
	uri := documentURIFromPath(target)
	s.documents[uri] = "var value = 1;\n"

	resp, err := s.handleFixAllCodeAction(context.Background(), uri)
	if err != nil {
		t.Fatal(err)
	}
	if resp.CommandOrCodeActionArray == nil || len(*resp.CommandOrCodeActionArray) != 0 {
		t.Fatalf("gitignored file produced fix-all actions: %+v", resp)
	}
}

func TestHandleFixAllCodeActionUsesEditorBOM(t *testing.T) {
	const content = "#!/usr/bin/env node\nexport {};\n"
	for _, test := range []struct {
		name, disk, editor string
		wantActions        int
		project            bool
	}{
		{name: "project: editor adds BOM", disk: content, editor: utils.BOM + content, wantActions: 1, project: true},
		{name: "project: editor removes BOM", disk: utils.BOM + content, editor: content, project: true},
		{name: "source only: editor adds BOM", disk: content, editor: utils.BOM + content, wantActions: 1},
		{name: "source only: editor removes BOM", disk: utils.BOM + content, editor: content},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newLintProgramStoreFixture(t, test.disk)
			server := fixture.server
			server.lintPrograms = fixture.store
			server.initialized = true
			server.documents[fixture.sourceURI] = test.editor
			if err := os.WriteFile(tspath.ResolvePath(server.cwd, "package.json"), []byte(`{"bin":"src/index.ts"}`), 0o644); err != nil {
				t.Fatal(err)
			}
			entries := config.RslintConfig{{
				Plugins: []string{"node"},
				Rules:   config.Rules{"node/hashbang": "error"},
			}}
			if test.project {
				entries[0].LanguageOptions = &config.LanguageOptions{ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./tsconfig.json"}}}
			}
			installJSConfigsForTest(server, map[string]config.RslintConfig{tspath.NormalizePath(server.cwd): entries})
			response, err := server.handleFixAllCodeAction(context.Background(), fixture.sourceURI)
			if err != nil {
				t.Fatal(err)
			}
			actions := response.CommandOrCodeActionArray
			if actions == nil || len(*actions) != test.wantActions {
				t.Fatalf("fix-all actions = %+v, want %d", actions, test.wantActions)
			}
			if len(*actions) > 0 {
				action := (*actions)[0].CodeAction
				if action == nil || action.Edit == nil || action.Edit.Changes == nil {
					t.Fatal("fix-all action has no edit")
				}
				edits := (*action.Edit.Changes)[fixture.sourceURI]
				if len(edits) != 1 || edits[0].NewText != content {
					t.Fatalf("fix-all edits = %+v, want editor content without BOM", edits)
				}
			}
			if server.documents[fixture.sourceURI] != test.editor || len(fixture.store.programs) != 0 {
				t.Fatal("fix-all changed the open document or resident Programs")
			}
		})
	}
}

func TestHandleFixAllCodeAction_PreservesPendingDiagnostics(t *testing.T) {
	s := newTestServer()
	uri := lsproto.DocumentUri("file:///project/test.ts")
	s.documents[uri] = "const x = 1;"
	s.queueDiagnostics(uri)

	_, _ = s.handleFixAllCodeAction(context.Background(), uri)

	if _, ok := s.lintSchedule.pending[uri]; !ok {
		t.Error("fixAll must retain unpublished diagnostics for the target URI")
	}
}

func TestHandleFixAllCodeAction_DoesNotUpdateDiagnosticsCache(t *testing.T) {
	s := newTestServer()
	uri := lsproto.DocumentUri("file:///project/test.ts")
	s.documents[uri] = "const x = 1;"

	oldDiags := []rule.RuleDiagnostic{{RuleName: "old-rule"}}
	s.diagnostics[uri] = oldDiags

	_, _ = s.handleFixAllCodeAction(context.Background(), uri)

	cachedDiags := s.diagnostics[uri]
	if len(cachedDiags) != 1 || cachedDiags[0].RuleName != "old-rule" {
		t.Errorf("fixAll should not modify s.diagnostics, got %v", cachedDiags)
	}
}

func TestHandleFixAllCodeAction_OtherPendingURIsPreserved(t *testing.T) {
	s := newTestServer()
	uriA := lsproto.DocumentUri("file:///project/a.ts")
	uriB := lsproto.DocumentUri("file:///project/b.ts")
	s.documents[uriA] = "const a = 1;"
	s.queueDiagnostics(uriA)
	s.queueDiagnostics(uriB)

	_, _ = s.handleFixAllCodeAction(context.Background(), uriA)

	if _, ok := s.lintSchedule.pending[uriA]; !ok {
		t.Error("fixAll must retain unpublished diagnostics for the target URI")
	}
	if _, ok := s.lintSchedule.pending[uriB]; !ok {
		t.Error("other URIs in pending diagnostics should be preserved")
	}
}

// ======== handleDidSave pending diagnostics optimization tests ========

func TestHandleDidSave_ClearsPendingLintURI(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/test.ts")
	s.documents[uri] = "const x = 1;"
	s.queueDiagnostics(uri)

	savedText := "const x = 1;"
	_ = s.handleDidSave(ctx, &lsproto.DidSaveTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
		Text:         &savedText,
	})

	if _, ok := s.lintSchedule.pending[uri]; ok {
		t.Error("didSave should clear pending diagnostics for the saved URI")
	}
}

func TestHandleDidSave_OtherPendingURIsPreserved(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uriA := lsproto.DocumentUri("file:///project/a.ts")
	uriB := lsproto.DocumentUri("file:///project/b.ts")
	s.documents[uriA] = "const a = 1;"
	s.documents[uriB] = "const b = 1;"
	s.queueDiagnostics(uriA)
	s.queueDiagnostics(uriB)

	savedText := "const a = 1;"
	_ = s.handleDidSave(ctx, &lsproto.DidSaveTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uriA},
		Text:         &savedText,
	})

	if _, ok := s.lintSchedule.pending[uriA]; ok {
		t.Error("saved URI should be removed from pending diagnostics")
	}
	if _, ok := s.lintSchedule.pending[uriB]; !ok {
		t.Error("other URIs should remain in pending diagnostics")
	}
}

// ======== mergeNonOverlappingFixGroups tests ========

func makeEdit(startLine, startChar, endLine, endChar uint32, text string) *lsproto.TextEdit {
	return &lsproto.TextEdit{
		Range: lsproto.Range{
			Start: lsproto.Position{Line: startLine, Character: startChar},
			End:   lsproto.Position{Line: endLine, Character: endChar},
		},
		NewText: text,
	}
}

func TestMergeFixGroups_Empty(t *testing.T) {
	result := mergeNonOverlappingFixGroups(nil)
	if result != nil {
		t.Errorf("expected nil for empty input, got %v", result)
	}
	result = mergeNonOverlappingFixGroups([]fixGroup{})
	if result != nil {
		t.Errorf("expected nil for empty slice, got %v", result)
	}
}

func TestMergeFixGroups_SingleGroup(t *testing.T) {
	groups := []fixGroup{
		{edits: []*lsproto.TextEdit{makeEdit(0, 0, 0, 3, "let")}, minStart: 0, maxEnd: 3},
	}
	result := mergeNonOverlappingFixGroups(groups)
	if len(result) != 1 || result[0].NewText != "let" {
		t.Errorf("expected 1 edit 'let', got %v", result)
	}
}

func TestMergeFixGroups_NoOverlap(t *testing.T) {
	groups := []fixGroup{
		{edits: []*lsproto.TextEdit{makeEdit(0, 0, 0, 3, "let")}, minStart: 0, maxEnd: 3},
		{edits: []*lsproto.TextEdit{makeEdit(1, 0, 1, 3, "const")}, minStart: 10, maxEnd: 13},
		{edits: []*lsproto.TextEdit{makeEdit(2, 0, 2, 3, "var")}, minStart: 20, maxEnd: 23},
	}
	result := mergeNonOverlappingFixGroups(groups)
	if len(result) != 3 {
		t.Fatalf("expected 3 edits, got %d", len(result))
	}
}

func TestMergeFixGroups_FullOverlap(t *testing.T) {
	groups := []fixGroup{
		{edits: []*lsproto.TextEdit{makeEdit(0, 0, 0, 10, "A")}, minStart: 0, maxEnd: 10},
		{edits: []*lsproto.TextEdit{makeEdit(0, 5, 0, 15, "B")}, minStart: 5, maxEnd: 15},
	}
	result := mergeNonOverlappingFixGroups(groups)
	if len(result) != 1 || result[0].NewText != "A" {
		t.Errorf("expected 1 edit 'A', got %v", result)
	}
}

func TestMergeFixGroups_PartialOverlap(t *testing.T) {
	groups := []fixGroup{
		{edits: []*lsproto.TextEdit{makeEdit(0, 0, 0, 10, "A")}, minStart: 0, maxEnd: 10},
		{edits: []*lsproto.TextEdit{makeEdit(0, 8, 0, 20, "B")}, minStart: 8, maxEnd: 20},
		{edits: []*lsproto.TextEdit{makeEdit(1, 0, 1, 5, "C")}, minStart: 25, maxEnd: 30},
	}
	result := mergeNonOverlappingFixGroups(groups)
	if len(result) != 2 || result[0].NewText != "A" || result[1].NewText != "C" {
		t.Errorf("expected A,C, got %v", result)
	}
}

func TestMergeFixGroups_AdjacentNotOverlapping(t *testing.T) {
	groups := []fixGroup{
		{edits: []*lsproto.TextEdit{makeEdit(0, 0, 0, 10, "A")}, minStart: 0, maxEnd: 10},
		{edits: []*lsproto.TextEdit{makeEdit(0, 10, 0, 20, "B")}, minStart: 10, maxEnd: 20},
	}
	result := mergeNonOverlappingFixGroups(groups)
	if len(result) != 2 {
		t.Fatalf("expected 2 edits (adjacent OK), got %d", len(result))
	}
}

func TestMergeFixGroups_UnsortedInput(t *testing.T) {
	groups := []fixGroup{
		{edits: []*lsproto.TextEdit{makeEdit(2, 0, 2, 5, "C")}, minStart: 30, maxEnd: 35},
		{edits: []*lsproto.TextEdit{makeEdit(0, 0, 0, 5, "A")}, minStart: 0, maxEnd: 5},
		{edits: []*lsproto.TextEdit{makeEdit(1, 0, 1, 5, "B")}, minStart: 15, maxEnd: 20},
	}
	result := mergeNonOverlappingFixGroups(groups)
	if len(result) != 3 || result[0].NewText != "A" || result[1].NewText != "B" || result[2].NewText != "C" {
		t.Errorf("expected A,B,C, got %v", result)
	}
}

func TestMergeFixGroups_AtomicGroup_MultipleEdits(t *testing.T) {
	groups := []fixGroup{
		{
			edits:    []*lsproto.TextEdit{makeEdit(0, 0, 0, 5, "A1"), makeEdit(1, 0, 1, 5, "A2")},
			minStart: 0, maxEnd: 25,
		},
		{edits: []*lsproto.TextEdit{makeEdit(0, 3, 0, 8, "B")}, minStart: 3, maxEnd: 8},
	}
	result := mergeNonOverlappingFixGroups(groups)
	if len(result) != 2 || result[0].NewText != "A1" || result[1].NewText != "A2" {
		t.Errorf("expected A1,A2, got %v", result)
	}
}

func TestMergeFixGroups_AllOverlapping(t *testing.T) {
	groups := []fixGroup{
		{edits: []*lsproto.TextEdit{makeEdit(0, 0, 0, 20, "A")}, minStart: 0, maxEnd: 20},
		{edits: []*lsproto.TextEdit{makeEdit(0, 5, 0, 10, "B")}, minStart: 5, maxEnd: 10},
		{edits: []*lsproto.TextEdit{makeEdit(0, 15, 0, 25, "C")}, minStart: 15, maxEnd: 25},
	}
	result := mergeNonOverlappingFixGroups(groups)
	if len(result) != 1 || result[0].NewText != "A" {
		t.Errorf("expected 'A' only, got %v", result)
	}
}

func TestMergeFixGroups_SameStartPosition(t *testing.T) {
	groups := []fixGroup{
		{edits: []*lsproto.TextEdit{makeEdit(0, 0, 0, 5, "A")}, minStart: 0, maxEnd: 5},
		{edits: []*lsproto.TextEdit{makeEdit(0, 0, 0, 10, "B")}, minStart: 0, maxEnd: 10},
	}
	result := mergeNonOverlappingFixGroups(groups)
	if len(result) != 1 {
		t.Fatalf("expected 1 edit, got %d", len(result))
	}
}

// ======== handleCodeAction routing tests ========

func TestHandleCodeAction_RoutesToFixAll_WhenSourceFixAll(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/test.ts")
	s.documents[uri] = "const x = 1;"

	only := []lsproto.CodeActionKind{"source.fixAll.rslint"}
	resp, err := s.handleCodeAction(ctx, &lsproto.CodeActionParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
		Range:        lsproto.Range{},
		Context:      &lsproto.CodeActionContext{Only: &only},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.CommandOrCodeActionArray == nil {
		t.Fatal("expected non-nil response")
	}
}

func TestHandleCodeAction_RoutesToQuickFix_WhenNoOnly(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	uri := lsproto.DocumentUri("file:///project/test.ts")
	s.documents[uri] = "const x = 1;"

	resp, err := s.handleCodeAction(ctx, &lsproto.CodeActionParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
		Range:        lsproto.Range{},
		Context:      &lsproto.CodeActionContext{},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.CommandOrCodeActionArray == nil {
		t.Fatal("expected non-nil response")
	}
}

// ======== computeEndPosition tests ========

func TestComputeEndPosition_Empty(t *testing.T) {
	line, char := computeEndPosition("")
	if line != 0 || char != 0 {
		t.Errorf("empty: got (%d, %d), want (0, 0)", line, char)
	}
}

func TestComputeEndPosition_SingleLine(t *testing.T) {
	line, char := computeEndPosition("hello")
	if line != 0 || char != 5 {
		t.Errorf("single line: got (%d, %d), want (0, 5)", line, char)
	}
}

func TestComputeEndPosition_MultipleLines(t *testing.T) {
	line, char := computeEndPosition("line1\nline2\nline3")
	if line != 2 || char != 5 {
		t.Errorf("3 lines: got (%d, %d), want (2, 5)", line, char)
	}
}

func TestComputeEndPosition_TrailingNewline(t *testing.T) {
	line, char := computeEndPosition("line1\nline2\n")
	if line != 2 || char != 0 {
		t.Errorf("trailing newline: got (%d, %d), want (2, 0)", line, char)
	}
}

func TestComputeEndPosition_OnlyNewlines(t *testing.T) {
	line, char := computeEndPosition("\n\n\n")
	if line != 3 || char != 0 {
		t.Errorf("only newlines: got (%d, %d), want (3, 0)", line, char)
	}
}

func TestComputeEndPosition_WindowsLineEndings(t *testing.T) {
	line, char := computeEndPosition("line1\r\nline2\r\nline3")
	if line != 2 || char != 5 {
		t.Errorf("CRLF: got (%d, %d), want (2, 5)", line, char)
	}
}

func TestComputeEndPosition_WindowsTrailingCRLF(t *testing.T) {
	line, char := computeEndPosition("line1\r\nline2\r\n")
	if line != 2 || char != 0 {
		t.Errorf("CRLF trailing: got (%d, %d), want (2, 0)", line, char)
	}
}

func TestComputeEndPosition_SingleChar(t *testing.T) {
	line, char := computeEndPosition("a")
	if line != 0 || char != 1 {
		t.Errorf("single char: got (%d, %d), want (0, 1)", line, char)
	}
}

func TestComputeEndPosition_Emoji(t *testing.T) {
	// 😂 is U+1F602 — a surrogate pair in UTF-16, counts as 2 code units
	line, char := computeEndPosition("ab😂cd")
	// a(1) b(1) 😂(2) c(1) d(1) = 6
	if line != 0 || char != 6 {
		t.Errorf("emoji: got (%d, %d), want (0, 6)", line, char)
	}
}

func TestComputeEndPosition_EmojiOnSecondLine(t *testing.T) {
	line, char := computeEndPosition("abc\néf😂")
	// line 1: e(1) f(1) 😂(2) = 4
	if line != 1 || char != 4 {
		t.Errorf("emoji on second line: got (%d, %d), want (1, 4)", line, char)
	}
}

func TestComputeEndPosition_EmojiWithTrailingNewline(t *testing.T) {
	line, char := computeEndPosition("abc\néf😂\n")
	if line != 2 || char != 0 {
		t.Errorf("emoji trailing newline: got (%d, %d), want (2, 0)", line, char)
	}
}

func TestComputeEndPosition_CJKCharacters(t *testing.T) {
	// CJK characters are in the BMP (U+4E00-U+9FFF), count as 1 UTF-16 code unit each
	line, char := computeEndPosition("你好世界")
	if line != 0 || char != 4 {
		t.Errorf("CJK: got (%d, %d), want (0, 4)", line, char)
	}
}

func TestComputeEndPosition_MixedASCIIAndMultiByte(t *testing.T) {
	// "const x = '😂';\n" — line 0: c,o,n,s,t, ,x, ,=, ,'(1),😂(2),'(1),;(1) = 15
	line, char := computeEndPosition("const x = '😂';\n")
	if line != 1 || char != 0 {
		t.Errorf("mixed with trailing newline: got (%d, %d), want (1, 0)", line, char)
	}
}

func TestComputeEndPosition_MultipleEmoji(t *testing.T) {
	// Each emoji outside BMP counts as 2 UTF-16 code units
	line, char := computeEndPosition("😂🎉🔥")
	// 😂(2) + 🎉(2) + 🔥(2) = 6
	if line != 0 || char != 6 {
		t.Errorf("multiple emoji: got (%d, %d), want (0, 6)", line, char)
	}
}

// ======== handleFixAllCodeAction edge cases ========

func TestHandleFixAllCodeAction_DocumentNotInMap(t *testing.T) {
	s := newTestServer()
	uri := lsproto.DocumentUri("file:///project/unknown.ts")
	// uri is NOT in s.documents — s.documents[uri] returns ""

	resp, err := s.handleFixAllCodeAction(context.Background(), uri)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// The server is uninitialized, so it returns empty without panicking
	if resp.CommandOrCodeActionArray == nil || len(*resp.CommandOrCodeActionArray) != 0 {
		t.Error("expected empty code actions for document not in map")
	}
}

func TestHandleCodeAction_FastPathZeroDiagnosticsSkipsFilesystem(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	pkgDir := filepath.Join(dir, "packages", "a")
	if err := os.MkdirAll(filepath.Join(pkgDir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "tsconfig.json"), []byte(`{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(pkgDir, "src", "index.ts")
	const text = "var x = 1;\n"
	if err := os.WriteFile(filePath, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}

	baseFS := bundled.WrapFS(osvfs.FS())
	countingFS := &statAndRealpathCountingFS{FS: baseFS}
	s := newTestServer()
	s.cwd = dir
	s.fs = countingFS
	s.initialized = true
	installJSConfigsForTest(s, map[string]config.RslintConfig{
		dir: {{
			Files: []string{"packages/**/*.ts"},
			LanguageOptions: &config.LanguageOptions{
				ParserOptions: &config.ParserOptions{
					Project: config.ProjectPaths{"./packages/*/tsconfig.json"},
				},
			},
			Rules: config.Rules{"no-var": "error"},
		}},
	})
	uri := documentURIFromPath(filePath)
	s.documents[uri] = text
	s.diagnostics[uri] = []rule.RuleDiagnostic{}

	// Cursor move quick-fix request with zero stored diagnostics must perform
	// zero Realpath/Stat calls.
	countingFS.realpathCalls.Store(0)
	countingFS.statCalls.Store(0)
	resp, err := s.handleCodeAction(context.Background(), &lsproto.CodeActionParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
		Range:        lsproto.Range{},
		Context:      &lsproto.CodeActionContext{},
	})
	if err != nil {
		t.Fatalf("handleCodeAction(quickfix, zero diagnostics): %v", err)
	}
	if resp.CommandOrCodeActionArray == nil || len(*resp.CommandOrCodeActionArray) != 0 {
		t.Fatalf("expected empty actions, got %+v", resp.CommandOrCodeActionArray)
	}
	if got := countingFS.realpathCalls.Load(); got != 0 {
		t.Fatalf("zero-diagnostic quickfix called Realpath %d times, want 0", got)
	}
	if got := countingFS.statCalls.Load(); got != 0 {
		t.Fatalf("zero-diagnostic quickfix called Stat %d times, want 0", got)
	}

	// source.fixAll.rslint must still run full availability & speculative fix resolution.
	only := []lsproto.CodeActionKind{codeActionKindSourceFixAllRslint}
	fixAllResp, err := s.handleCodeAction(context.Background(), &lsproto.CodeActionParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
		Range:        lsproto.Range{},
		Context:      &lsproto.CodeActionContext{Only: &only},
	})
	if err != nil {
		t.Fatalf("handleCodeAction(source.fixAll.rslint): %v", err)
	}
	if fixAllResp.CommandOrCodeActionArray == nil || len(*fixAllResp.CommandOrCodeActionArray) != 1 {
		t.Fatalf("expected 1 fixAll action for no-var, got %+v", fixAllResp.CommandOrCodeActionArray)
	}
}

type projectGlobProbeRecordingFS struct {
	vfs.FS
	mu     sync.Mutex
	probes []string
}

func (fs *projectGlobProbeRecordingFS) record(path string) {
	fs.mu.Lock()
	fs.probes = append(fs.probes, tspath.NormalizePath(path))
	fs.mu.Unlock()
}

func (fs *projectGlobProbeRecordingFS) reset() {
	fs.mu.Lock()
	fs.probes = nil
	fs.mu.Unlock()
}

func (fs *projectGlobProbeRecordingFS) snapshot() []string {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	out := make([]string, len(fs.probes))
	copy(out, fs.probes)
	return out
}

func (fs *projectGlobProbeRecordingFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	fs.record(path.AsString())
	return fs.FS.Stat(path)
}

func (fs *projectGlobProbeRecordingFS) FileExists(path tspath.RootedFilePath) bool {
	fs.record(path.AsString())
	return fs.FS.FileExists(path)
}

func (fs *projectGlobProbeRecordingFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	fs.record(path.AsString())
	return fs.FS.DirectoryExists(path)
}

func (fs *projectGlobProbeRecordingFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	fs.record(path.AsString())
	return fs.FS.GetAccessibleEntries(path)
}

func TestHandleCodeAction_OverlappingDiagnosticSkipsProjectGlobsAndReusesLSPDiagnostic(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	// Bound CollectGitPolicy ancestor traversal at dir on every OS regardless of
	// temp-directory nesting depth.
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	pkgDir := filepath.Join(dir, "packages", "a")
	if err := os.MkdirAll(filepath.Join(pkgDir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Sibling package matching ./packages/*/tsconfig.json so any ResolveProjectPaths
	// glob walk would probe packages/b and tsconfig.json.
	siblingPkgDir := filepath.Join(dir, "packages", "b")
	if err := os.MkdirAll(siblingPkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(siblingPkgDir, "tsconfig.json"), []byte(`{"compilerOptions":{"noLib":true}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(pkgDir, "src", "index.ts")
	const text = "var x = 1;\n"
	if err := os.WriteFile(filePath, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}

	probeFS := &projectGlobProbeRecordingFS{FS: bundled.WrapFS(osvfs.FS())}
	s := newTestServer()
	s.cwd = dir
	s.fs = probeFS
	s.initialized = true
	installJSConfigsForTest(s, map[string]config.RslintConfig{
		dir: {{
			Files: []string{"packages/**/*.ts"},
			LanguageOptions: &config.LanguageOptions{
				ParserOptions: &config.ParserOptions{
					Project: config.ProjectPaths{"./packages/*/tsconfig.json"},
				},
			},
			Rules: config.Rules{"no-var": "error"},
		}},
	})
	uri := documentURIFromPath(filePath)
	s.documents[uri] = text
	s.diagnostics[uri] = []rule.RuleDiagnostic{{
		RuleName:   "no-var",
		Range:      core.NewTextRange(0, 3),
		Message:    rule.RuleMessage{Description: "Unexpected var, use let or const instead."},
		Severity:   rule.SeverityError,
		SourceFile: textOnlySourceFile{text: text},
		FixesPtr:   &[]rule.RuleFix{{Range: core.NewTextRange(0, 3), Text: "let"}},
		Suggestions: &[]rule.RuleSuggestion{{
			Message:  rule.RuleMessage{Description: "Use const instead."},
			FixesArr: []rule.RuleFix{{Range: core.NewTextRange(0, 3), Text: "const"}},
		}},
	}}

	probeFS.reset()
	resp, err := s.handleCodeAction(context.Background(), &lsproto.CodeActionParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
		Range:        lsproto.Range{Start: lsproto.Position{Line: 0, Character: 0}, End: lsproto.Position{Line: 0, Character: 3}},
		Context:      &lsproto.CodeActionContext{},
	})
	if err != nil {
		t.Fatalf("handleCodeAction: %v", err)
	}
	actions := resp.CommandOrCodeActionArray
	if actions == nil || len(*actions) != 4 {
		t.Fatalf("expected 4 code actions (fix + 2 disables + suggestion), got %+v", actions)
	}
	// All 4 actions for the same overlapping diagnostic must share the single
	// converted *lsproto.Diagnostic instance.
	firstDiag := (*(*actions)[0].CodeAction.Diagnostics)[0]
	for i := 1; i < len(*actions); i++ {
		got := (*(*actions)[i].CodeAction.Diagnostics)[0]
		if got != firstDiag {
			t.Fatalf("action[%d] created a duplicate *lsproto.Diagnostic instead of reusing the converted diagnostic", i)
		}
	}
	// Quick-fix suppression check must not run tsconfig glob resolution or walk
	// sibling packages under ./packages/*/tsconfig.json.
	for _, probed := range probeFS.snapshot() {
		lower := strings.ToLower(probed)
		if strings.Contains(lower, "tsconfig.json") || strings.Contains(lower, "/packages/b") {
			t.Fatalf("handleCodeAction unexpectedly probed %q (ResolveProjectPaths glob walk should be skipped)", probed)
		}
	}
}
