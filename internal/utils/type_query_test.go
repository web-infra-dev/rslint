package utils

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

func TestTypeQueryThisRoot(t *testing.T) {
	t.Parallel()

	findFirstTypeQuery := func(t *testing.T, source string) (*ast.SourceFile, *ast.Node) {
		t.Helper()
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/type_query.ts",
			PathKey:  tspath.PathKey("/type_query.ts"),
		}, source, core.ScriptKindTS)
		var found *ast.Node
		var visit func(*ast.Node) bool
		visit = func(node *ast.Node) bool {
			if node.Kind == ast.KindTypeQuery {
				found = node
				return true
			}
			return node.ForEachChild(visit)
		}
		sf.AsNode().ForEachChild(visit)
		if found == nil {
			t.Fatalf("source %q produced no TypeQuery node", source)
		}
		return sf, found
	}

	t.Run("nil_and_non_type_query", func(t *testing.T) {
		t.Parallel()
		if got := TypeQueryThisRoot(nil); got != nil {
			t.Fatalf("TypeQueryThisRoot(nil) = %v, want nil", got)
		}
		factory := ast.NewNodeFactory(ast.NodeFactoryHooks{})
		for _, node := range []*ast.Node{
			factory.NewIdentifier("this"),
			factory.NewThisTypeNode(),
			factory.NewToken(ast.KindThisKeyword),
		} {
			if got := TypeQueryThisRoot(node); got != nil {
				t.Fatalf("TypeQueryThisRoot(%v) = %v, want nil", node.Kind, got)
			}
		}
	})

	parsedCases := []struct {
		name     string
		source   string
		wantThis bool
	}{
		{name: "bare_this", source: `type T = typeof this;`, wantThis: true},
		{name: "single_member", source: `type T = typeof this.foo;`, wantThis: true},
		{name: "nested_qualified", source: `type T = typeof this.foo.bar.baz;`, wantThis: true},
		{name: "plain_identifier", source: `type T = typeof foo;`, wantThis: false},
		{name: "property_named_this", source: `type T = typeof foo.this;`, wantThis: false},
		{name: "middle_segment_named_this", source: `type T = typeof foo.this.bar;`, wantThis: false},
	}

	for _, tc := range parsedCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf, tq := findFirstTypeQuery(t, tc.source)
			got := TypeQueryThisRoot(tq)
			if !tc.wantThis {
				if got != nil {
					t.Fatalf("TypeQueryThisRoot(%q) = %v, want nil", tc.source, got.Kind)
				}
				return
			}
			if got == nil {
				t.Fatalf("TypeQueryThisRoot(%q) = nil, want root this node", tc.source)
			}
			if text := TrimmedNodeText(sf, got); text != "this" {
				t.Fatalf("root text = %q, want %q", text, "this")
			}
		})
	}

	t.Run("synthetic_shapes", func(t *testing.T) {
		t.Parallel()
		factory := ast.NewNodeFactory(ast.NodeFactoryHooks{})

		// TypeQuery with nil ExprName.
		if got := TypeQueryThisRoot(factory.NewTypeQueryNode(nil, nil)); got != nil {
			t.Fatalf("nil ExprName: got %v, want nil", got)
		}

		// PropertyAccessExpression chain rooted at KindThisType.
		thisType := factory.NewThisTypeNode()
		pa1 := factory.NewPropertyAccessExpression(thisType, nil, factory.NewIdentifier("foo"), ast.NodeFlagsNone)
		pa2 := factory.NewPropertyAccessExpression(pa1, nil, factory.NewIdentifier("bar"), ast.NodeFlagsNone)
		tqThisType := factory.NewTypeQueryNode(pa2, nil)
		if got := TypeQueryThisRoot(tqThisType); got != thisType {
			t.Fatalf("PropertyAccess(ThisType) = %v, want thisType", got)
		}

		// PropertyAccessExpression chain rooted at KindIdentifier("this").
		thisIdent := factory.NewIdentifier("this")
		paIdent := factory.NewPropertyAccessExpression(thisIdent, nil, factory.NewIdentifier("foo"), ast.NodeFlagsNone)
		tqThisIdent := factory.NewTypeQueryNode(paIdent, nil)
		if got := TypeQueryThisRoot(tqThisIdent); got != thisIdent {
			t.Fatalf("PropertyAccess(Identifier(this)) = %v, want thisIdent", got)
		}

		// PropertyAccessExpression chain rooted at non-"this" identifier.
		fooIdent := factory.NewIdentifier("foo")
		paFoo := factory.NewPropertyAccessExpression(fooIdent, nil, factory.NewIdentifier("this"), ast.NodeFlagsNone)
		tqFoo := factory.NewTypeQueryNode(paFoo, nil)
		if got := TypeQueryThisRoot(tqFoo); got != nil {
			t.Fatalf("PropertyAccess(foo.this) = %v, want nil", got)
		}

		// QualifiedName chain rooted at KindThisType.
		thisType2 := factory.NewThisTypeNode()
		qn := factory.NewQualifiedName(thisType2, factory.NewIdentifier("bar"))
		tqQN := factory.NewTypeQueryNode(qn, nil)
		if got := TypeQueryThisRoot(tqQN); got != thisType2 {
			t.Fatalf("QualifiedName(ThisType) = %v, want thisType2", got)
		}
	})
}
