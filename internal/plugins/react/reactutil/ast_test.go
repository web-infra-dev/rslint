package reactutil

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func TestParamListOpenParenPos(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		code   string
		kind   core.ScriptKind
		marker string // substring starting at the expected '('
	}{
		{
			name:   "plain shorthand method",
			code:   `const o = { Child(props) { return <div />; } };`,
			kind:   core.ScriptKindTSX,
			marker: `(props)`,
		},
		{
			name:   "generic constraint with parenthesized union",
			code:   `const o = { Child<T extends (string | number)>(props: T) { return <div />; } };`,
			kind:   core.ScriptKindTSX,
			marker: `(props: T)`,
		},
		{
			name:   "multiple type params with function type and trailing comma",
			code:   `const o = { Child<T extends (a: number) => void, U = (string | boolean),>(props: T) { return <div />; } };`,
			kind:   core.ScriptKindTSX,
			marker: `(props: T)`,
		},
		{
			name:   "comment with parens between type params and param list",
			code:   `const o = { Child<T extends (string | number)> /* (not this) */ (props: T) { return <div />; } };`,
			kind:   core.ScriptKindTSX,
			marker: `(props: T)`,
		},
		{
			name:   "computed method name with call and generic constraint",
			code:   `const o = { [foo()]<T extends (string | number)>(props: T) { return <div />; } };`,
			kind:   core.ScriptKindTSX,
			marker: `(props: T)`,
		},
		{
			name:   "JS JSDoc template with parenthesized type",
			code:   `const o = { /** @template {(string | number)} T */ Child(props) { return <div />; } };`,
			kind:   core.ScriptKindJSX,
			marker: `(props)`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/ast.tsx",
				PathKey:  "/ast.tsx",
			}, tc.code, tc.kind)
			var method *ast.Node
			utils.VisitDescendants(sf.AsNode(), func(node *ast.Node) bool {
				if node.Kind == ast.KindMethodDeclaration {
					method = node
					return false
				}
				return true
			})
			if method == nil {
				t.Fatalf("method not found in %q", tc.code)
			}
			want := strings.Index(tc.code, tc.marker)
			if want < 0 {
				t.Fatalf("marker %q not found in %q", tc.marker, tc.code)
			}
			if got := ParamListOpenParenPos(sf, method); got != want {
				t.Fatalf("ParamListOpenParenPos() = %d (%q), want %d (%q)", got, tc.code[max(got, 0):], want, tc.code[want:])
			}
		})
	}
}

func TestParamListOpenParenPosNonFunctionLikeReturnsNegativeOne(t *testing.T) {
	t.Parallel()

	code := `const obj = { prop: (1) };
class C { field = (2); }
const variable = (3);
enum E { Member = (4) }`
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/non_fn.tsx",
		PathKey:  "/non_fn.tsx",
	}, code, core.ScriptKindTSX)

	checked := 0
	utils.VisitDescendants(sf.AsNode(), func(node *ast.Node) bool {
		switch node.Kind {
		case ast.KindPropertyAssignment,
			ast.KindPropertyDeclaration,
			ast.KindVariableDeclaration,
			ast.KindEnumMember:
			checked++
			if got := ParamListOpenParenPos(sf, node); got != -1 {
				t.Fatalf("ParamListOpenParenPos(%v) = %d, want -1", node.Kind, got)
			}
		}
		return true
	})
	if checked != 5 {
		t.Fatalf("checked %d non-function-like nodes, want 5", checked)
	}
}

func TestObjectShorthandFunctionStartPos(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		code   string
		kind   core.ScriptKind
		marker string
	}{
		{
			name:   "plain shorthand method starts at open paren",
			code:   `const o = { Child(props) { return <div />; } };`,
			kind:   core.ScriptKindTSX,
			marker: `(props)`,
		},
		{
			name:   "generic shorthand method starts at opening angle bracket",
			code:   `const o = { Child<T extends (string | number)>(props: T) { return <div />; } };`,
			kind:   core.ScriptKindTSX,
			marker: `<T extends`,
		},
		{
			name:   "multiline generic shorthand method starts on generic line",
			code:   "const o = {\n  Child<T extends (string | number)>\n    (props: T) { return <div />; }\n};",
			kind:   core.ScriptKindTSX,
			marker: `<T extends`,
		},
		{
			name:   "comment with angle bracket before generic list is skipped",
			code:   `const o = { Child /* < */ <T>(props: T) { return <div />; } };`,
			kind:   core.ScriptKindTSX,
			marker: `<T>(props: T)`,
		},
		{
			name:   "computed method name with less-than before generic list",
			code:   `const o = { [a < b]<T>(props: T) { return <div />; } };`,
			kind:   core.ScriptKindTSX,
			marker: `<T>(props: T)`,
		},
		{
			name:   "JS JSDoc template method still starts at open paren",
			code:   `const o = { /** @template {(string | number)} T */ Child(props) { return <div />; } };`,
			kind:   core.ScriptKindJSX,
			marker: `(props)`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/shorthand.tsx",
				PathKey:  "/shorthand.tsx",
			}, tc.code, tc.kind)
			var method *ast.Node
			utils.VisitDescendants(sf.AsNode(), func(node *ast.Node) bool {
				if node.Kind == ast.KindMethodDeclaration {
					method = node
					return false
				}
				return true
			})
			if method == nil {
				t.Fatalf("method not found in %q", tc.code)
			}
			want := strings.Index(tc.code, tc.marker)
			if want < 0 {
				t.Fatalf("marker %q not found in %q", tc.marker, tc.code)
			}
			if got := ObjectShorthandFunctionStartPos(sf, method); got != want {
				t.Fatalf("ObjectShorthandFunctionStartPos() = %d (%q), want %d (%q)", got, tc.code[max(got, 0):], want, tc.code[want:])
			}
		})
	}
}
