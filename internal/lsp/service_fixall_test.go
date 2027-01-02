package lsp

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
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

type fixAllReadAndRealpathRecordingFS struct {
	vfs.FS
	mu        sync.Mutex
	reads     map[tspath.PathKey]int
	realpaths []tspath.PathKey
}

func (f *fixAllReadAndRealpathRecordingFS) pathKey(path string) tspath.PathKey {
	return lintProgramLexicalPathID(path, f.FS)
}

func (f *fixAllReadAndRealpathRecordingFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	key := f.pathKey(path.AsString())
	f.mu.Lock()
	if f.reads == nil {
		f.reads = make(map[tspath.PathKey]int)
	}
	f.reads[key]++
	f.mu.Unlock()
	return f.FS.ReadFile(path)
}

func (f *fixAllReadAndRealpathRecordingFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	key := f.pathKey(path.AsString())
	f.mu.Lock()
	f.realpaths = append(f.realpaths, key)
	f.mu.Unlock()
	return f.FS.Realpath(path)
}

func (f *fixAllReadAndRealpathRecordingFS) countRead(path string) int {
	key := f.pathKey(path)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads[key]
}

func (f *fixAllReadAndRealpathRecordingFS) countBase(base string) int {
	caseSensitive := hostfs.VFSCaseSensitivity(f.FS).IsCaseSensitive()
	f.mu.Lock()
	defer f.mu.Unlock()
	total := 0
	for p, n := range f.reads {
		if pathStringsEqual(tspath.GetBaseFileName(string(p)), base, caseSensitive) {
			total += n
		}
	}
	return total
}

func (f *fixAllReadAndRealpathRecordingFS) realpathsUnder(dirs ...string) []string {
	dirKeys := make([]string, len(dirs))
	for i, dir := range dirs {
		dirKeys[i] = string(f.pathKey(dir))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var matched []string
	for _, p := range f.realpaths {
		ps := string(p)
		for _, norm := range dirKeys {
			prefix := strings.TrimSuffix(norm, "/") + "/"
			if strings.HasPrefix(ps, prefix) || ps == norm {
				matched = append(matched, ps)
				break
			}
		}
	}
	return matched
}

func (f *fixAllReadAndRealpathRecordingFS) reset() {
	f.mu.Lock()
	clear(f.reads)
	f.realpaths = nil
	f.mu.Unlock()
}

func TestHandleFixAllCodeActionReusesParseCacheAndReuseProgramSafely(t *testing.T) {
	// Cascading multi-round autofix:
	// Round 0: no-wrapper-object-types fixes `Number` -> `number`, no-var fixes `var` -> `let`
	// Round 1: no-inferrable-types fixes `: number = 1` -> ` = 1`
	// Round 2: clean, stops.
	const (
		initialCode = "import { helper } from './dep';\nexport function run() { var value: Number = 1; return value + helper; }\n"
		wantFixed   = "import { helper } from './dep';\nexport function run() { let value = 1; return value + helper; }\n"
		depCode     = "export const helper = 42;\n"
	)

	fixture := newLintProgramStoreFixture(t, initialCode)
	depPath := tspath.ResolvePath(tspath.GetDirectoryPath(fixture.sourcePath), "dep.ts")
	if err := os.WriteFile(depPath, []byte(depCode), 0o644); err != nil {
		t.Fatal(err)
	}
	readFS := &fixAllReadAndRealpathRecordingFS{FS: fixture.server.fs}
	server := fixture.server
	server.outgoingQueue = make(chan *lsproto.Message, 16)
	server.fs = readFS
	server.lintPrograms = fixture.store
	server.initialized = true
	server.backgroundCtx = context.Background()

	installJSConfigsForTest(server, map[string]config.RslintConfig{
		tspath.NormalizePath(server.cwd): {{
			Plugins: []string{"@typescript-eslint"},
			LanguageOptions: &config.LanguageOptions{
				ParserOptions: &config.ParserOptions{
					Project: config.ProjectPaths{"./tsconfig.json"},
				},
			},
			Rules: config.Rules{
				"no-var":                                     "error",
				"@typescript-eslint/no-wrapper-object-types": "error",
				"@typescript-eslint/no-inferrable-types":     "error",
			},
		}},
	})

	// Warm the resident Program and shared parseCache via normal diagnostics.
	if err := server.pushDiagnostics(context.Background(), fixture.sourceURI); err != nil {
		t.Fatalf("pushDiagnostics: %v", err)
	}
	key := lintProgramLexicalPathID(fixture.configPath, server.fs)
	residentState := fixture.store.programs[key]
	if residentState == nil || residentState.program == nil {
		t.Fatal("expected resident Program after pushDiagnostics")
	}
	residentProg := residentState.program
	residentDepSF := residentProg.GetSourceFile(tspath.RootedFilePathFromAbsolute(depPath))
	residentIndexSF := residentProg.GetSourceFile(tspath.RootedFilePathFromAbsolute(fixture.sourcePath))
	if residentDepSF == nil || residentIndexSF == nil {
		t.Fatal("expected resident source files for dep.ts and index.ts")
	}

	assertNoSpeculativeLeak := func(t *testing.T, label, filePath string, parseOpts ast.SourceFileParseOptions, speculativeText string) {
		t.Helper()
		probeFS := hostfs.NewOverlayVFS(server.fs, map[string]string{
			filePath: speculativeText,
		})
		probeHost := projectfs.WithReadThroughASTCache(
			hostfs.CreateCompilerHost(tspath.GetDirectoryPath(fixture.configPath), probeFS),
			fixture.store.parseCache,
			nil,
		)
		sf1 := probeHost.GetSourceFile(parseOpts)
		sf2 := probeHost.GetSourceFile(parseOpts)
		if sf1 == nil || sf2 == nil || sf1 == sf2 {
			t.Fatalf("%s: speculative buffer leaked into shared parseCache", label)
		}
		// Unmodified dep.ts must still hit shared parseCache.
		if gotDep := probeHost.GetSourceFile(residentDepSF.ParseOptions()); gotDep != residentDepSF {
			t.Fatalf("%s: unmodified dep.ts lost its shared parseCache entry", label)
		}
	}

	t.Run("round 0 reads through parseCache and cascading rounds reuse Program via ReuseProgram", func(t *testing.T) {
		readFS.reset()
		resp, err := server.handleFixAllCodeAction(context.Background(), fixture.sourceURI)
		if err != nil {
			t.Fatalf("handleFixAllCodeAction: %v", err)
		}
		actions := resp.CommandOrCodeActionArray
		if actions == nil || len(*actions) != 1 || (*actions)[0].CodeAction == nil || (*actions)[0].CodeAction.Edit == nil {
			t.Fatalf("expected 1 fixAll action, got %+v", actions)
		}
		edits := (*(*actions)[0].CodeAction.Edit.Changes)[fixture.sourceURI]
		if len(edits) != 1 || edits[0].NewText != wantFixed {
			t.Fatalf("fixAll NewText = %q, want %q", edits[0].NewText, wantFixed)
		}
		// Round 0 reads tsconfig.json and dep.ts once against the live filesystem
		// (so disk edits are always observed), while Round 1 and Round 2 reuse
		// Round 0's Program via ReuseProgram without re-reading tsconfig.json or dep.ts.
		if got := readFS.countRead(fixture.configPath); got != 1 {
			t.Fatalf("fixAll read tsconfig.json %d times across 3 rounds, want 1", got)
		}
		if got := readFS.countRead(depPath); got != 1 {
			t.Fatalf("fixAll read dep.ts %d times across 3 rounds, want 1", got)
		}
		// Resident Program, borrowers, and open document must remain untouched.
		if fixture.store.programs[key] != residentState || residentState.program != residentProg || residentState.borrowers != 0 {
			t.Fatalf("fixAll mutated resident Program state (borrowers=%d)", residentState.borrowers)
		}
		if server.documents[fixture.sourceURI] != initialCode {
			t.Fatal("fixAll mutated server.documents")
		}
		assertNoSpeculativeLeak(t, "cascading-fix", fixture.sourcePath, residentIndexSF.ParseOptions(), wantFixed)
	})

	t.Run("fallback rebuild after import change reads through shared parseCache without polluting it", func(t *testing.T) {
		otherDepPath := tspath.ResolvePath(tspath.GetDirectoryPath(fixture.sourcePath), "other.ts")
		if err := os.WriteFile(otherDepPath, []byte("export const other = 7;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		const withNewImport = "import { helper } from './dep';\nimport { other } from './other';\nexport let value = other;\nexport const used = helper;\n"
		snapshot := server.documentLintSnapshot(fixture.sourceURI)
		provider := server.newSpeculativeGenerationProvider(fixture.sourceURI, initialCode, snapshot)
		gen0, rel0, err := acquireSpeculativeGeneration(context.Background(), initialCode, snapshot, provider.environment)
		if err != nil {
			t.Fatalf("round 0: %v", err)
		}
		if rel0 != nil {
			rel0()
		}
		if len(gen0.Native.Programs) != 1 {
			t.Fatalf("round 0 programs = %d, want 1", len(gen0.Native.Programs))
		}
		if gotDep := gen0.Native.Programs[0].GetSourceFile(depPath); gotDep != residentDepSF {
			t.Fatal("round 0 did not reuse unmodified dep.ts AST from shared parseCache")
		}
		// Round 1 changes imports -> ReuseProgram declines -> fallback rebuild still
		// reads unmodified dep.ts through shared parseCache without leaking withNewImport.
		gen1, rel1, err := acquireSpeculativeGeneration(context.Background(), withNewImport, snapshot, provider.environment)
		if err != nil {
			t.Fatalf("round 1 (import change): %v", err)
		}
		if rel1 != nil {
			rel1()
		}
		if len(gen1.Native.Programs) != 1 {
			t.Fatalf("round 1 programs = %d, want 1", len(gen1.Native.Programs))
		}
		rebuiltProg := gen1.Native.Programs[0]
		if gotDep := rebuiltProg.GetSourceFile(depPath); gotDep != residentDepSF {
			t.Fatal("fallback rebuild after import change did not reuse dep.ts AST from shared parseCache")
		}
		if gotOther := rebuiltProg.GetSourceFile(otherDepPath); gotOther == nil {
			t.Fatal("fallback rebuild did not resolve newly added import ./other")
		}
		assertNoSpeculativeLeak(t, "import-change-fallback", fixture.sourcePath, residentIndexSF.ParseOptions(), withNewImport)
	})

	t.Run("closed dependency edited on disk before watcher event prevents stale type-aware autofix", func(t *testing.T) {
		const (
			indexSrc    = "import { value } from './dep';\nimport { keep } from './sibling';\nexport const out: string = value as string;\nexport const used = keep;\n"
			depString   = "export const value: string = 'ok';\n"
			depUnknown  = "export const value: unknown = 'ok';\n"
			siblingCode = "export const keep = 1;\n"
		)
		depFixture := newLintProgramStoreFixture(t, indexSrc)
		srcDir := tspath.GetDirectoryPath(depFixture.sourcePath)
		closedDepPath := tspath.ResolvePath(srcDir, "dep.ts")
		siblingPath := tspath.ResolvePath(srcDir, "sibling.ts")
		if err := os.WriteFile(closedDepPath, []byte(depString), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(siblingPath, []byte(siblingCode), 0o644); err != nil {
			t.Fatal(err)
		}

		srv := depFixture.server
		srv.outgoingQueue = make(chan *lsproto.Message, 16)
		srv.lintPrograms = depFixture.store
		srv.initialized = true
		srv.backgroundCtx = context.Background()
		installJSConfigsForTest(srv, map[string]config.RslintConfig{
			tspath.NormalizePath(srv.cwd): {{
				Plugins: []string{"@typescript-eslint"},
				LanguageOptions: &config.LanguageOptions{
					ParserOptions: &config.ParserOptions{
						Project: config.ProjectPaths{"./tsconfig.json"},
					},
				},
				Rules: config.Rules{
					"@typescript-eslint/no-unnecessary-type-assertion": "error",
				},
			}},
		})

		// Warm resident Program while closed dep.ts exports `value: string`.
		if err := srv.pushDiagnostics(context.Background(), depFixture.sourceURI); err != nil {
			t.Fatalf("pushDiagnostics: %v", err)
		}
		cfgKey := lintProgramLexicalPathID(depFixture.configPath, srv.fs)
		resState := depFixture.store.programs[cfgKey]
		if resState == nil || resState.program == nil {
			t.Fatal("expected resident Program after pushDiagnostics")
		}
		residentSiblingSF := resState.program.GetSourceFile(tspath.RootedFilePathFromAbsolute(siblingPath))
		residentDepOrigSF := resState.program.GetSourceFile(tspath.RootedFilePathFromAbsolute(closedDepPath))
		if residentSiblingSF == nil || residentDepOrigSF == nil {
			t.Fatal("expected resident source files for sibling.ts and dep.ts")
		}

		// Sanity check: while dep.ts exports string, fixAll strips `as string`.
		beforeResp, err := srv.handleFixAllCodeAction(context.Background(), depFixture.sourceURI)
		if err != nil {
			t.Fatalf("handleFixAllCodeAction (before disk edit): %v", err)
		}
		if beforeResp.CommandOrCodeActionArray == nil || len(*beforeResp.CommandOrCodeActionArray) != 1 {
			t.Fatalf("expected 1 fixAll action while dep.ts exports string, got %+v", beforeResp.CommandOrCodeActionArray)
		}

		// Edit closed dep.ts on disk to `unknown` WITHOUT sending a watcher event.
		if err := os.WriteFile(closedDepPath, []byte(depUnknown), 0o644); err != nil {
			t.Fatal(err)
		}

		// Round 0 must read dep.ts from the live filesystem so `value as string`
		// is preserved (never introducing TS2322).
		afterResp, err := srv.handleFixAllCodeAction(context.Background(), depFixture.sourceURI)
		if err != nil {
			t.Fatalf("handleFixAllCodeAction (after disk edit): %v", err)
		}
		if afterResp.CommandOrCodeActionArray == nil || len(*afterResp.CommandOrCodeActionArray) != 0 {
			t.Fatalf("fixAll stripped required `as string` assertion after closed dep.ts changed to unknown: %+v", afterResp.CommandOrCodeActionArray)
		}

		// Verify unmodified sibling.ts still hits shared parseCache, and the
		// edited dep.ts buffer did not leak into shared parseCache.
		probeFS := hostfs.NewOverlayVFS(srv.fs, map[string]string{
			closedDepPath: depUnknown,
		})
		probeHost := projectfs.WithReadThroughASTCache(
			hostfs.CreateCompilerHost(tspath.GetDirectoryPath(depFixture.configPath), probeFS),
			depFixture.store.parseCache,
			nil,
		)
		if gotSibling := probeHost.GetSourceFile(residentSiblingSF.ParseOptions()); gotSibling != residentSiblingSF {
			t.Fatal("unmodified sibling.ts did not reuse shared parseCache")
		}
		miss1 := probeHost.GetSourceFile(residentDepOrigSF.ParseOptions())
		miss2 := probeHost.GetSourceFile(residentDepOrigSF.ParseOptions())
		if miss1 == nil || miss2 == nil || miss1 == miss2 {
			t.Fatal("speculative read of edited dep.ts leaked into shared parseCache")
		}
	})

	t.Run("unrelated resident project incurs zero Realpath calls during sibling fixAll", func(t *testing.T) {
		f := newMultiProjectStoreFixture(t)
		const fileBody = "export const a = 1;\n"
		for i := range 50 {
			f.writeFile(t, "pkg-a/src/file-"+strconv.Itoa(i)+".ts", fileBody)
		}
		cfgA := f.writeFile(t, "pkg-a/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
		entryA := tspath.ResolvePath(f.root, "pkg-a/src/file-0.ts")
		uriA := documentURIFromPath(entryA)
		f.server.documents[uriA] = fileBody

		const bBody = "export function run() { var x = 1; return x; }\n"
		const bWant = "export function run() { let x = 1; return x; }\n"
		cfgB := f.writeFile(t, "pkg-b/tsconfig.json", `{"compilerOptions":{"noLib":true},"include":["src/**/*.ts"]}`)
		entryB := f.writeFile(t, "pkg-b/src/index.ts", bBody)
		uriB := documentURIFromPath(entryB)
		f.server.documents[uriB] = bBody

		recFS := &fixAllReadAndRealpathRecordingFS{FS: f.server.fs}
		f.server.fs = recFS
		f.server.lintPrograms = f.store
		f.server.initialized = true
		f.server.outgoingQueue = make(chan *lsproto.Message, 16)
		f.server.gitPolicy = config.CollectGitPolicy(nil, f.root, recFS, nil, config.ResolveDirectoryIdentities([]string{f.root}, recFS))
		installJSConfigsForTest(f.server, map[string]config.RslintConfig{
			tspath.ResolvePath(f.root, "pkg-a"): {{
				LanguageOptions: &config.LanguageOptions{
					ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./tsconfig.json"}},
				},
				Rules: config.Rules{"no-var": "error"},
			}},
			tspath.ResolvePath(f.root, "pkg-b"): {{
				LanguageOptions: &config.LanguageOptions{
					ParserOptions: &config.ParserOptions{Project: config.ProjectPaths{"./tsconfig.json"}},
				},
				Rules: config.Rules{"no-var": "error"},
			}},
		})

		// Make both Project A (50 files) and Project B resident, then keep Project A
		// resident in the store while closing its tab so only Project B is open.
		f.load(t, cfgA, entryA)
		f.load(t, cfgB, entryB)
		delete(f.server.documents, uriA)
		if len(f.store.programs) != 2 {
			t.Fatalf("expected 2 resident Programs, got %d", len(f.store.programs))
		}

		pkgALex := tspath.ResolvePath(f.root, "pkg-a")
		pkgACanon := tspath.NormalizePath(recFS.FS.Realpath(tspath.RootedPathFromAbsolute(pkgALex)).AsString())
		recFS.reset()
		resp, err := f.server.handleFixAllCodeAction(context.Background(), uriB)
		if err != nil {
			t.Fatalf("handleFixAllCodeAction (pkg-b): %v", err)
		}
		actions := resp.CommandOrCodeActionArray
		if actions == nil || len(*actions) != 1 {
			t.Fatalf("expected 1 fixAll action for pkg-b, got %+v", actions)
		}
		edits := (*(*actions)[0].CodeAction.Edit.Changes)[uriB]
		if len(edits) != 1 || edits[0].NewText != bWant {
			t.Fatalf("fixAll (pkg-b) NewText = %q, want %q", edits[0].NewText, bWant)
		}
		if pkgARealpaths := recFS.realpathsUnder(pkgALex, pkgACanon); len(pkgARealpaths) != 0 {
			t.Fatalf("fixAll for pkg-b performed %d Realpath calls under unrelated pkg-a: %v", len(pkgARealpaths), pkgARealpaths)
		}
	})

	t.Run("rewriting dynamic import string or template literal invalidates ReuseProgram and cascades typed autofix", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			initial string
			want    string
		}{
			{
				name:    "NoSubstitutionTemplateLiteral",
				initial: "export async function run() {\n  const mod = await import(`./old`);\n  const out: string = mod.value as string;\n  return out;\n}\n",
				want:    "export async function run() {\n  const mod = await import(`./new`);\n  const out: string = mod.value;\n  return out;\n}\n",
			},
			{
				name:    "StringLiteral",
				initial: "export async function run() {\n  const mod = await import('./old');\n  const out: string = mod.value as string;\n  return out;\n}\n",
				want:    "export async function run() {\n  const mod = await import('./new');\n  const out: string = mod.value;\n  return out;\n}\n",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				impFixture := newLintProgramStoreFixture(t, tc.initial)
				srcDir := tspath.GetDirectoryPath(impFixture.sourcePath)
				if err := os.WriteFile(
					impFixture.configPath,
					[]byte(`{"compilerOptions":{"target":"es2020","lib":["es2020"],"types":[],"module":"esnext","moduleResolution":"bundler"},"include":["src/**/*.ts"]}`),
					0o644,
				); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(tspath.ResolvePath(srcDir, "old.ts"), []byte("export const value: unknown = 'old';\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(tspath.ResolvePath(srcDir, "new.ts"), []byte("export const value: string = 'new';\n"), 0o644); err != nil {
					t.Fatal(err)
				}

				srv := impFixture.server
				srv.outgoingQueue = make(chan *lsproto.Message, 16)
				srv.lintPrograms = impFixture.store
				srv.initialized = true
				srv.backgroundCtx = context.Background()
				installJSConfigsForTest(srv, map[string]config.RslintConfig{
					tspath.NormalizePath(srv.cwd): {{
						Plugins: []string{"@typescript-eslint"},
						LanguageOptions: &config.LanguageOptions{
							ParserOptions: &config.ParserOptions{
								Project: config.ProjectPaths{"./tsconfig.json"},
							},
						},
						Rules: config.Rules{
							"@typescript-eslint/no-unnecessary-type-assertion": "error",
						},
					}},
				})

				// Inject a Round-0 native autofix rule rewriting `./old` -> `./new`
				// while running the production acquireSpeculativeGeneration pipeline
				// alongside @typescript-eslint/no-unnecessary-type-assertion.
				rewriteRule := rule.ConfiguredRule{
					Name:     "test/rewrite-dynamic-import",
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						check := func(node *ast.Node) {
							if node.Text() != "./old" {
								return
							}
							raw := ctx.SourceFile.Text()[node.Pos():node.End()]
							offset := strings.Index(raw, "./old")
							if offset < 0 {
								return
							}
							r := core.NewTextRange(node.Pos()+offset, node.Pos()+offset+len("./old"))
							ctx.ReportRangeWithDeferredFixes(r, rule.RuleMessage{
								Id:          "rewrite",
								Description: "Rewrite ./old to ./new",
							}, func() []rule.RuleFix {
								return []rule.RuleFix{rule.RuleFixReplaceRange(r, "./new")}
							})
						}
						return rule.RuleListeners{
							ast.KindStringLiteral:                 check,
							ast.KindNoSubstitutionTemplateLiteral: check,
						}
					},
				}
				srv.speculativeGeneration = func(
					ctx context.Context,
					content string,
					snapshot documentLintSnapshot,
					environment speculativeLintEnvironment,
				) (linter.Generation, linter.ReleaseFunc, error) {
					gen, release, err := acquireSpeculativeGeneration(ctx, content, snapshot, environment)
					if err != nil {
						return gen, release, err
					}
					origRules := gen.Native.RulesForFile
					gen.Native.RulesForFile = func(sf *ast.SourceFile) []rule.ConfiguredRule {
						return append(append([]rule.ConfiguredRule(nil), origRules(sf)...), rewriteRule)
					}
					return gen, release, nil
				}

				resp, err := srv.handleFixAllCodeAction(context.Background(), impFixture.sourceURI)
				if err != nil {
					t.Fatalf("handleFixAllCodeAction(%s): %v", tc.name, err)
				}
				actions := resp.CommandOrCodeActionArray
				if actions == nil || len(*actions) != 1 || (*actions)[0].CodeAction == nil || (*actions)[0].CodeAction.Edit == nil {
					t.Fatalf("%s: expected 1 fixAll action, got %+v", tc.name, actions)
				}
				edits := (*(*actions)[0].CodeAction.Edit.Changes)[impFixture.sourceURI]
				if len(edits) != 1 || edits[0].NewText != tc.want {
					t.Fatalf("%s: fixAll NewText =\n%s\nwant:\n%s", tc.name, edits[0].NewText, tc.want)
				}
			})
		}
	})

	t.Run("recording FS normalizes Windows drive and case on case-insensitive filesystems", func(t *testing.T) {
		ciFS := &fixAllReadAndRealpathRecordingFS{
			FS: &configBoundaryIdentityFS{
				FS:            &mockFS{files: map[string]bool{}},
				caseSensitive: false,
			},
		}
		_, _ = ciFS.ReadFile(tspath.RootedFilePath("c:/Users/runner/tsconfig.json"))
		if got := ciFS.countRead(`C:\Users\Runner\tsconfig.json`); got != 1 {
			t.Fatalf("countRead(Windows drive/case mismatch) = %d, want 1", got)
		}
		if got := ciFS.countBase("TSCONFIG.JSON"); got != 1 {
			t.Fatalf("countBase(case mismatch) = %d, want 1", got)
		}
		_ = ciFS.Realpath(tspath.RootedPath("c:/users/runner/pkg-a/src/file.ts"))
		if matched := ciFS.realpathsUnder(`C:\Users\Runner\Pkg-A`); len(matched) != 1 {
			t.Fatalf("realpathsUnder(Windows drive/case mismatch) = %v, want 1 match", matched)
		}
	})
}

func TestHandleCodeAction_CachesSuppressionAndSkipsNonOverlappingByByteOffset(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(dir, "index.ts")
	// Mix ASCII, CJK, surrogate-pair emoji, CRLF, and multiple lines.
	const rawBody = "const msg = '你好😂';\r\nvar a = 1;\r\nvar b = 2;\r\nvar c = 3;\n"

	for _, withBOM := range []bool{false, true} {
		name := "no-bom"
		docText := rawBody
		if withBOM {
			name = "with-bom"
			docText = utils.BOM + rawBody
		}
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(filePath, []byte(docText), 0o644); err != nil {
				t.Fatal(err)
			}
			// Bootstrap mode (s.gitPolicy == nil): uncached isDocumentCodeActionSuppressed
			// would call selectDocumentConfig -> CollectGitPolicy and read .gitignore.
			if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("ignored.ts\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			readFS := &fixAllReadAndRealpathRecordingFS{FS: bundled.WrapFS(osvfs.FS())}
			s := newTestServer()
			s.cwd = dir
			s.fs = readFS
			s.initialized = true
			installJSConfigsForTest(s, map[string]config.RslintConfig{
				dir: {{Rules: config.Rules{"no-var": "error"}}},
			})

			uri := documentURIFromPath(filePath)
			s.documents[uri] = docText
			sf := textOnlySourceFile{text: rawBody}

			varA := strings.Index(rawBody, "var a")
			varB := strings.Index(rawBody, "var b")
			varC := strings.Index(rawBody, "var c")
			diags := []rule.RuleDiagnostic{
				{
					RuleName:   "bom-rule",
					Range:      core.NewTextRange(-1, 0),
					Message:    rule.RuleMessage{Description: "BOM diagnostic"},
					Severity:   rule.SeverityWarning,
					SourceFile: sf,
				},
				{
					RuleName:   "emoji-rule",
					Range:      core.NewTextRange(strings.Index(rawBody, "😂"), strings.Index(rawBody, "😂")+len("😂")),
					Message:    rule.RuleMessage{Description: "Emoji diagnostic"},
					Severity:   rule.SeverityError,
					SourceFile: sf,
				},
				{
					RuleName:   "no-var-a",
					Range:      core.NewTextRange(varA, varA+3),
					Message:    rule.RuleMessage{Description: "Unexpected var a"},
					Severity:   rule.SeverityError,
					SourceFile: sf,
					FixesPtr:   &[]rule.RuleFix{{Range: core.NewTextRange(varA, varA+3), Text: "let"}},
				},
				{
					RuleName:   "no-var-b",
					Range:      core.NewTextRange(varB, varB+3),
					Message:    rule.RuleMessage{Description: "Unexpected var b"},
					Severity:   rule.SeverityError,
					SourceFile: sf,
				},
				{
					RuleName:   "no-var-c",
					Range:      core.NewTextRange(varC, varC+3),
					Message:    rule.RuleMessage{Description: "Unexpected var c"},
					Severity:   rule.SeverityError,
					SourceFile: sf,
				},
			}
			s.diagnostics[uri] = diags

			// Reference oracle using full sourcePositionToLSP + rangesOverlap.
			expectedRuleSet := func(r lsproto.Range) map[string]bool {
				want := make(map[string]bool)
				for _, d := range diags {
					dr := lsproto.Range{
						Start: sourcePositionToLSP(d.SourceFile, d.Range.Pos(), withBOM),
						End:   sourcePositionToLSP(d.SourceFile, d.Range.End(), withBOM),
					}
					if rangesOverlap(dr, r) {
						want[d.RuleName] = true
					}
				}
				return want
			}

			// First call warms the suppression cache (reading .gitignore via bootstrap CollectGitPolicy).
			readFS.reset()
			firstRange := lsproto.Range{
				Start: lsproto.Position{Line: 1, Character: 0},
				End:   lsproto.Position{Line: 1, Character: 3},
			}
			resp, err := s.handleCodeAction(context.Background(), &lsproto.CodeActionParams{
				TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
				Range:        firstRange,
				Context:      &lsproto.CodeActionContext{},
			})
			if err != nil {
				t.Fatalf("first handleCodeAction: %v", err)
			}
			if resp.CommandOrCodeActionArray == nil || len(*resp.CommandOrCodeActionArray) == 0 {
				t.Fatal("expected code actions for var a")
			}
			if got := readFS.countBase(".gitignore"); got == 0 {
				t.Fatal("expected initial handleCodeAction to compute suppression and read .gitignore")
			}

			// Subsequent cursor moves across diverse ranges must hit the cached
			// suppression entry (skipping selectDocumentConfig / .gitignore reads)
			// and match the exact oracle.
			readFS.reset()
			testRanges := []lsproto.Range{
				{Start: lsproto.Position{Line: 0, Character: 0}, End: lsproto.Position{Line: 0, Character: 0}},
				{Start: lsproto.Position{Line: 0, Character: 1}, End: lsproto.Position{Line: 0, Character: 1}},
				// Inside the surrogate pair for 😂
				{Start: lsproto.Position{Line: 0, Character: 16}, End: lsproto.Position{Line: 0, Character: 16}},
				// Past EOL on line 0 (must not falsely match line 1!)
				{Start: lsproto.Position{Line: 0, Character: 99}, End: lsproto.Position{Line: 0, Character: 99}},
				// Line 1 non-overlapping column
				{Start: lsproto.Position{Line: 1, Character: 5}, End: lsproto.Position{Line: 1, Character: 8}},
				// Line 2 exact overlap
				{Start: lsproto.Position{Line: 2, Character: 1}, End: lsproto.Position{Line: 2, Character: 2}},
				// Line 3 touching end
				{Start: lsproto.Position{Line: 3, Character: 3}, End: lsproto.Position{Line: 3, Character: 5}},
				// Multi-line selection spanning lines 1..3
				{Start: lsproto.Position{Line: 1, Character: 2}, End: lsproto.Position{Line: 3, Character: 1}},
				// Reversed range
				{Start: lsproto.Position{Line: 2, Character: 5}, End: lsproto.Position{Line: 1, Character: 0}},
				// Past EOF
				{Start: lsproto.Position{Line: 50, Character: 0}, End: lsproto.Position{Line: 50, Character: 0}},
			}
			for idx, r := range testRanges {
				res, err := s.handleCodeAction(context.Background(), &lsproto.CodeActionParams{
					TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
					Range:        r,
					Context:      &lsproto.CodeActionContext{},
				})
				if err != nil {
					t.Fatalf("range[%d] (%+v): %v", idx, r, err)
				}
				got := make(map[string]bool)
				if res.CommandOrCodeActionArray != nil {
					for _, item := range *res.CommandOrCodeActionArray {
						if item.CodeAction != nil && item.CodeAction.Diagnostics != nil {
							for _, d := range *item.CodeAction.Diagnostics {
								msg := *d.Message.String
								endBracket := strings.IndexByte(msg, ']')
								got[msg[1:endBracket]] = true
							}
						}
					}
				}
				want := expectedRuleSet(r)
				if len(got) != len(want) {
					t.Fatalf("range[%d] (%+v): matched rules = %v, want %v", idx, r, got, want)
				}
				for ruleName := range want {
					if !got[ruleName] {
						t.Fatalf("range[%d] (%+v): missing rule %q in %v", idx, r, ruleName, got)
					}
				}
			}
			if got := readFS.countBase(".gitignore"); got != 0 {
				t.Fatalf("cached handleCodeAction re-read .gitignore %d times, want 0", got)
			}

			// Invalidating config generation (e.g. watched-file change) must clear cache
			// so selectDocumentConfig re-runs and reads .gitignore again.
			if err := s.handleDidChangeWatchedFiles(context.Background(), &lsproto.DidChangeWatchedFilesParams{}); err != nil {
				t.Fatalf("handleDidChangeWatchedFiles: %v", err)
			}
			readFS.reset()
			if _, err := s.handleCodeAction(context.Background(), &lsproto.CodeActionParams{
				TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
				Range:        firstRange,
				Context:      &lsproto.CodeActionContext{},
			}); err != nil {
				t.Fatalf("handleCodeAction after watch: %v", err)
			}
			if got := readFS.countBase(".gitignore"); got == 0 {
				t.Fatal("expected handleCodeAction to recompute suppression after watched-file change")
			}
		})
	}

	t.Run("ECMA-only line separators fall back safely", func(t *testing.T) {
		const ecmaText = "var a = 1;\u2028var b = 2;\n"
		s := newTestServer()
		s.cwd = dir
		s.fs = bundled.WrapFS(osvfs.FS())
		s.initialized = true
		installJSConfigsForTest(s, map[string]config.RslintConfig{dir: {{}}})
		uri := documentURIFromPath(filepath.Join(dir, "ecma.ts"))
		s.documents[uri] = ecmaText
		sf := textOnlySourceFile{text: ecmaText}
		posB := strings.Index(ecmaText, "var b")
		s.diagnostics[uri] = []rule.RuleDiagnostic{{
			RuleName:   "no-var",
			Range:      core.NewTextRange(posB, posB+3),
			Message:    rule.RuleMessage{Description: "Unexpected var"},
			Severity:   rule.SeverityError,
			SourceFile: sf,
		}}
		// Line 1 in ECMA line starts is after \u2028.
		resp, err := s.handleCodeAction(context.Background(), &lsproto.CodeActionParams{
			TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
			Range:        lsproto.Range{Start: lsproto.Position{Line: 1, Character: 0}, End: lsproto.Position{Line: 1, Character: 3}},
			Context:      &lsproto.CodeActionContext{},
		})
		if err != nil {
			t.Fatalf("handleCodeAction(ECMA separator): %v", err)
		}
		if resp.CommandOrCodeActionArray == nil || len(*resp.CommandOrCodeActionArray) == 0 {
			t.Fatal("expected code action on line after U+2028")
		}
	})
}

func TestConvertRuleDiagnosticsToLSP_MonotonicCursorParity(t *testing.T) {
	// Long minified line with multi-byte UTF-8 CJK and emoji surrogate pairs,
	// plus multi-line CRLF and ECMA U+2028/U+2029 segments.
	var sb strings.Builder
	for i := range 200 {
		if i%5 == 0 {
			sb.WriteString("const e = '😂你好'; ")
		} else {
			sb.WriteString("var x = 1; ")
		}
	}
	sb.WriteString("\r\nvar y = '🎉';\u2028var z = 2;\n")
	text := sb.String()
	sf := textOnlySourceFile{text: text}

	// Build diagnostics in forward, overlapping, backward, and edge (-1 / EOF) order.
	var diags []rule.RuleDiagnostic
	for offset := 0; offset < len(text); offset += 17 {
		// Snap offset to a UTF-8 rune start for valid spans, plus include one mid-rune test below.
		for offset < len(text) && (text[offset]&0xc0) == 0x80 {
			offset++
		}
		if offset >= len(text) {
			break
		}
		end := min(offset+5, len(text))
		for end < len(text) && (text[end]&0xc0) == 0x80 {
			end++
		}
		diags = append(diags, rule.RuleDiagnostic{
			RuleName:   "test-rule",
			Range:      core.NewTextRange(offset, end),
			Message:    rule.RuleMessage{Description: "msg"},
			Severity:   rule.SeverityError,
			SourceFile: sf,
		})
	}
	// Add edge cases: -1 BOM range, backward jump on the same long line, and EOF.
	diags = append(diags,
		rule.RuleDiagnostic{RuleName: "bom", Range: core.NewTextRange(-1, 0), Message: rule.RuleMessage{Description: "bom"}, Severity: rule.SeverityError, SourceFile: sf},
		rule.RuleDiagnostic{RuleName: "back", Range: core.NewTextRange(10, 20), Message: rule.RuleMessage{Description: "back"}, Severity: rule.SeverityError, SourceFile: sf},
		rule.RuleDiagnostic{RuleName: "eof", Range: core.NewTextRange(len(text), len(text)), Message: rule.RuleMessage{Description: "eof"}, Severity: rule.SeverityError, SourceFile: sf},
	)

	for _, editorHasBOM := range []bool{false, true} {
		got := convertRuleDiagnosticsToLSP(diags, editorHasBOM)
		if len(got) != len(diags) {
			t.Fatalf("editorHasBOM=%v: len(got)=%d, want %d", editorHasBOM, len(got), len(diags))
		}
		for i, d := range diags {
			want := convertRuleDiagnosticToLSP(d, editorHasBOM)
			if got[i].Range != want.Range {
				t.Fatalf("editorHasBOM=%v diag[%d] (%s, [%d,%d)): got range %+v, want %+v",
					editorHasBOM, i, d.RuleName, d.Range.Pos(), d.Range.End(), got[i].Range, want.Range)
			}
		}
	}
	// Ensure empty SourceFile does not panic and matches direct conversion.
	emptySF := textOnlySourceFile{text: ""}
	emptyDiags := []rule.RuleDiagnostic{{
		RuleName:   "empty",
		Range:      core.NewTextRange(0, 0),
		Message:    rule.RuleMessage{Description: "empty"},
		Severity:   rule.SeverityWarning,
		SourceFile: emptySF,
	}}
	for _, editorHasBOM := range []bool{false, true} {
		got := convertRuleDiagnosticsToLSP(emptyDiags, editorHasBOM)
		want := convertRuleDiagnosticToLSP(emptyDiags[0], editorHasBOM)
		if got[0].Range != want.Range {
			t.Fatalf("empty editorHasBOM=%v: got %+v, want %+v", editorHasBOM, got[0].Range, want.Range)
		}
		_ = ast.SourceFileLike(emptySF)
	}
}
