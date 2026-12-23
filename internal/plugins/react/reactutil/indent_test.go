package reactutil

import (
	"slices"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func TestIsNodeFirstInLine(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		code string
		want []bool
	}{
		{
			name: "start of file and newline indented",
			code: "const a = [\n  <Foo />,\n  <Bar />,\n];",
			want: []bool{true, true},
		},
		{
			name: "comma-first element is not first in line",
			code: "const a = [\n  <Foo />\n  , <Bar />\n];",
			want: []bool{true, false},
		},
		{
			name: "same-line preceding token and inline comment",
			code: "const a = <Foo />;\nconst b = [\n  /* c */ <Bar />,\n];",
			want: []bool{false, false},
		},
		{
			name: "CR-only line terminator",
			code: "const a = [\r  <Foo />,\r<Bar />\r];",
			want: []bool{true, true},
		},
		{
			name: "CRLF line terminator",
			code: "const a = [\r\n  <Foo />,\r\n\t<Bar />\r\n];",
			want: []bool{true, true},
		},
		{
			name: "LS U+2028 line terminator",
			code: "const a = [\u2028  <Foo />,\u2028<Bar />\u2028];",
			want: []bool{true, true},
		},
		{
			name: "PS U+2029 line terminator",
			code: "const a = [\u2029  <Foo />,\u2029\t<Bar />\u2029];",
			want: []bool{true, true},
		},
		{
			name: "non-ASCII horizontal whitespace NBSP",
			code: "const a = [\n\u00A0<Foo />,\n];",
			want: []bool{true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/indent.tsx",
				PathKey:  "/indent.tsx",
			}, tc.code, core.ScriptKindTSX)
			var got []bool
			utils.VisitDescendants(sf.AsNode(), func(node *ast.Node) bool {
				if node.Kind == ast.KindJsxSelfClosingElement {
					got = append(got, IsNodeFirstInLine(sf, node))
				}
				return true
			})
			if !slices.Equal(got, tc.want) {
				t.Fatalf("IsNodeFirstInLine() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestIndentHelpersLineTerminators(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		sep      string
		wantCode string
	}{
		{name: "CR", sep: "\r", wantCode: "const a = [\r  <Foo />\r];"},
		{name: "LS", sep: "\u2028", wantCode: "const a = [\u2028  <Foo />\u2028];"},
		{name: "PS", sep: "\u2029", wantCode: "const a = [\u2029  <Foo />\u2029];"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code := "const a = [" + tc.sep + "    <Foo />" + tc.sep + "];"
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/indent_fix.tsx",
				PathKey:  "/indent_fix.tsx",
			}, code, core.ScriptKindTSX)
			var target *ast.Node
			utils.VisitDescendants(sf.AsNode(), func(node *ast.Node) bool {
				if node.Kind == ast.KindJsxSelfClosingElement {
					target = node
					return false
				}
				return true
			})
			if target == nil {
				t.Fatal("target JSX element not found")
			}
			if got := NodeStartIndent(sf, target, ' '); got != 4 {
				t.Fatalf("NodeStartIndent() = %d, want 4", got)
			}
			if got := NodeEndIndent(sf, target, ' '); got != 4 {
				t.Fatalf("NodeEndIndent() = %d, want 4", got)
			}
			var fixes []rule.RuleFix
			ctx := rule.RuleContext{
				SourceFile: sf,
			}.WithReporter("test", rule.SeverityError, func(d rule.RuleDiagnostic) {
				if d.FixesPtr != nil {
					fixes = append(fixes, (*d.FixesPtr)...)
				}
			})
			ReportIndentReplaceLeading(ctx, target, 2, 4, ' ', "space")
			if len(fixes) != 1 {
				t.Fatalf("got %d fixes, want 1", len(fixes))
			}
			fixed := code[:fixes[0].Range.Pos()] + fixes[0].Text + code[fixes[0].Range.End():]
			if fixed != tc.wantCode {
				t.Fatalf("fixed code = %q, want %q", fixed, tc.wantCode)
			}
		})
	}
}
