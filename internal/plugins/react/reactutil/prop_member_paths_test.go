package reactutil

import (
	"slices"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
)

func parseFirstExpression(t *testing.T, code string) *ast.Node {
	t.Helper()
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/member.tsx",
		PathKey:  "/member.tsx",
	}, code, core.ScriptKindTSX)
	if len(sf.Statements.Nodes) == 0 || sf.Statements.Nodes[0].Kind != ast.KindExpressionStatement {
		t.Fatalf("expected expression statement in %q", code)
	}
	return sf.Statements.Nodes[0].AsExpressionStatement().Expression
}

func TestPropMemberNamesLiteralElementKeys(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		code   string
		want   []string
		wantOK bool
	}{
		{name: "string literal", code: `props['foo']`, want: []string{"foo"}, wantOK: true},
		{name: "no-substitution template is computed", code: "props[`foo`]", want: []string{"__COMPUTED_PROP__"}, wantOK: true},
		{name: "boolean true is computed", code: `props[true]`, want: []string{"__COMPUTED_PROP__"}, wantOK: true},
		{name: "boolean false is computed", code: `props[false]`, want: []string{"__COMPUTED_PROP__"}, wantOK: true},
		{name: "null literal is computed", code: `props[null]`, want: []string{"__COMPUTED_PROP__"}, wantOK: true},
		{name: "regex literal is computed", code: `props[/foo/mi]`, want: []string{"__COMPUTED_PROP__"}, wantOK: true},
		{name: "numeric literal at root", code: `props[0]`, want: []string{"0"}, wantOK: true},
		{name: "numeric literal nested becomes computed", code: `props.a[0]`, want: []string{"a", "__COMPUTED_PROP__"}, wantOK: true},
		{name: "nested computed literal keys", code: "props[`a`][true][false][null][/x/g]", want: []string{"__COMPUTED_PROP__", "__COMPUTED_PROP__", "__COMPUTED_PROP__", "__COMPUTED_PROP__", "__COMPUTED_PROP__"}, wantOK: true},
		{name: "dynamic identifier becomes computed", code: `props[key]`, want: []string{"__COMPUTED_PROP__"}, wantOK: true},
		{name: "bigint literal rejected", code: `props[1n]`, wantOK: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			expr := parseFirstExpression(t, tc.code)
			_, names, ok := PropMemberNames(expr)
			if ok != tc.wantOK {
				t.Fatalf("PropMemberNames(%s) ok = %v, want %v", tc.code, ok, tc.wantOK)
			}
			if ok && !slices.Equal(names, tc.want) {
				t.Fatalf("PropMemberNames(%s) = %v, want %v", tc.code, names, tc.want)
			}
		})
	}
}

func TestStaticPropMemberNamesLiteralElementKeys(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		code   string
		want   []string
		wantOK bool
	}{
		{name: "string and template", code: "Foo[`propTypes`]['bar']", want: []string{"propTypes", "bar"}, wantOK: true},
		{name: "boolean true", code: `Foo.propTypes[true]`, want: []string{"propTypes", "true"}, wantOK: true},
		{name: "boolean false", code: `Foo.propTypes[false]`, want: []string{"propTypes", "false"}, wantOK: true},
		{name: "null literal", code: `Foo.propTypes[null]`, want: []string{"propTypes", "null"}, wantOK: true},
		{name: "regex literal", code: `Foo.propTypes[/re/mi]`, want: []string{"propTypes", "/re/im"}, wantOK: true},
		{name: "numeric literal", code: `Foo.propTypes[0x10]`, want: []string{"propTypes", "16"}, wantOK: true},
		{name: "bigint literal", code: `Foo.propTypes[1n]`, want: []string{"propTypes", "1"}, wantOK: true},
		{name: "dynamic identifier rejected", code: `Foo.propTypes[bar]`, wantOK: false},
		{name: "interpolated template rejected", code: "Foo.propTypes[`${bar}`]", wantOK: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			expr := parseFirstExpression(t, tc.code)
			_, names, ok := StaticPropMemberNames(expr)
			if ok != tc.wantOK {
				t.Fatalf("StaticPropMemberNames(%s) ok = %v, want %v", tc.code, ok, tc.wantOK)
			}
			if ok && !slices.Equal(names, tc.want) {
				t.Fatalf("StaticPropMemberNames(%s) = %v, want %v", tc.code, names, tc.want)
			}
		})
	}
}
