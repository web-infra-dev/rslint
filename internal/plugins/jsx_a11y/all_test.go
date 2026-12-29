package jsx_a11y_plugin

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
)

func TestAllRulesFastSkipNonJSXZeroAllocs(t *testing.T) {
	tsFile := parser.ParseSourceFile(
		ast.SourceFileParseOptions{FileName: "/plain.ts", PathKey: "/plain.ts"},
		"export function cmp<T>(a: number, b: number): boolean { return a < b; }\n",
		core.ScriptKindTS,
	)
	tsxNoJSX := parser.ParseSourceFile(
		ast.SourceFileParseOptions{FileName: "/plain.tsx", PathKey: "/plain.tsx"},
		"export const sum = (a: number, b: number) => a + b;\n",
		core.ScriptKindTSX,
	)

	files := []struct {
		name string
		sf   *ast.SourceFile
	}{
		{name: "ts_with_angle_brackets", sf: tsFile},
		{name: "tsx_without_angle_brackets", sf: tsxNoJSX},
	}

	rules := GetAllRules()
	if len(rules) == 0 {
		t.Fatal("expected jsx_a11y rules")
	}

	for _, f := range files {
		ctx := (rule.RuleContext{SourceFile: f.sf}).WithFileCache(rule.NewFileCache())
		for _, r := range rules {
			if listeners := r.Run(ctx, nil); listeners != nil {
				t.Errorf("%s on %s: got non-nil listeners (%d), want nil", r.Name, f.name, len(listeners))
			}
			allocs := testing.AllocsPerRun(50, func() {
				_ = r.Run(ctx, nil)
			})
			if allocs != 0 {
				t.Errorf("%s on %s: got %.1f allocs/run, want 0", r.Name, f.name, allocs)
			}
		}
	}
}
