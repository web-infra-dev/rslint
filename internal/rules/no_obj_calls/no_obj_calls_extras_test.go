package no_obj_calls

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
)

func TestSourceMayUseDeclaredNonCallableGlobal(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		code    string
		globals map[string]rule.GlobalAccess
		want    bool
	}{
		{name: "ordinary method call", code: `service.method()`, want: false},
		{name: "global identifier", code: `JSON.parse("{}")`, want: true},
		{name: "disabled global identifier", code: `JSON.parse("{}")`, globals: map[string]rule.GlobalAccess{"JSON": rule.GlobalAccessOff}},
		{name: "undeclared global object", code: `window["Ma" + "th"]()`},
		{name: "declared global object", code: `window["Ma" + "th"]()`, globals: map[string]rule.GlobalAccess{"window": rule.GlobalAccessReadonly}, want: true},
		{name: "escaped global identifier", code: `M\u0061th()`, want: true},
		{name: "computed global object access", code: `globalThis["Math"]()`, want: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/source.ts",
				PathKey:  "/source.ts",
			}, testCase.code, core.ScriptKindTS)
			ctx := rule.RuleContext{
				SourceFile: sourceFile,
				Globals:    rule.NewGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, testCase.globals, nil, nil),
			}
			if got := sourceMayUseDeclaredNonCallableGlobal(ctx); got != testCase.want {
				t.Fatalf("sourceMayUseDeclaredNonCallableGlobal(%q) = %v, want %v", testCase.code, got, testCase.want)
			}
		})
	}
}
