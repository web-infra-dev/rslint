package no_misleading_character_class

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoMisleadingCharacterClassExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoMisleadingCharacterClassRule, []rule_tester.ValidTestCase{
		// Evaluating the computed method first must not hide the array mutation.
		{Code: `const method = ["reverse"];
const patterns = ["[👍]", "a"];
RegExp(method[0]);
patterns[method[0]]();
RegExp(patterns[0]);`},
	}, nil)
}

func TestSourceMayUseDeclaredRegExp(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		code    string
		globals map[string]rule.GlobalAccess
		want    bool
	}{
		{name: "ordinary calls", code: `fn(); other();`},
		{name: "undeclared global object", code: `const value = global; fn();`},
		{name: "declared global object", code: `const value = global; fn();`, globals: map[string]rule.GlobalAccess{"global": rule.GlobalAccessReadonly}, want: true},
		{name: "disabled constructor", code: `RegExp("x")`, globals: map[string]rule.GlobalAccess{"RegExp": rule.GlobalAccessOff}},
		{name: "direct constructor", code: `RegExp("x")`, want: true},
		{name: "escaped constructor identifier", code: `R\u0065gExp("x")`, want: true},
		{name: "computed global member", code: `globalThis["RegExp"]("x")`, want: true},
		{name: "global property with disabled constructor", code: `globalThis.RegExp("x")`, globals: map[string]rule.GlobalAccess{"RegExp": rule.GlobalAccessOff}, want: true},
		{name: "folded computed global member", code: `globalThis["Reg" + "Exp"]("x")`, want: true},
		{name: "escaped computed global member", code: `globalThis["\u0052egExp"]("x")`, want: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/source-gate.ts",
				PathKey:  "/source-gate.ts",
			}, testCase.code, core.ScriptKindTS)
			ctx := rule.RuleContext{
				SourceFile: sourceFile,
				Globals:    rule.NewGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, testCase.globals, nil, nil),
			}
			if got := sourceMayUseDeclaredRegExp(ctx); got != testCase.want {
				t.Fatalf("sourceMayUseDeclaredRegExp(%q) = %v, want %v", testCase.code, got, testCase.want)
			}
		})
	}
}
