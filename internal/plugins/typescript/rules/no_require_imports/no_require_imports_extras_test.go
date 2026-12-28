// cspell:ignore equire
package no_require_imports

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoRequireImportsExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoRequireImportsRule, []rule_tester.ValidTestCase{
		// Clean ESM file without any require mention.
		{Code: `
import { foo } from './foo';
export function run(x: number) {
  return foo(x) + String(x);
}
`},
		// Unicode-escaped shadowed require remains allowed.
		{Code: `
const r\u0065quire = (id: string) => id;
\u0072equire('local');
`},
		// Unicode-escaped require with allow pattern.
		{
			Code:    `const pkg = \u0072equire('./package.json');`,
			Options: map[string]any{"allow": []any{"/package\\.json$"}},
		},
	}, []rule_tester.InvalidTestCase{
		// Unicode-escaped require must NOT be skipped by SourceFileMayHaveIdentifier pre-filter.
		{
			Code:   `const mod = \u0072equire('foo');`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noRequireImports", Line: 1, Column: 13}},
		},
		{
			Code:   `const mod = r\u{65}quire('bar');`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "noRequireImports", Line: 1, Column: 13}},
		},
	})
}

func BenchmarkNoRequireImportsHot(b *testing.B) {
	options := []any{map[string]any{
		"allow": []any{"/package\\.json$", "^node:", "\\.css$", "\\.svg$"},
	}}

	b.Run("no-require-file", func(b *testing.B) {
		var sb strings.Builder
		sb.WriteString("declare function call(n: number): number;\nfunction work() {\n")
		for i := range 200 {
			fmt.Fprintf(&sb, "  call(%d);\n", i)
		}
		sb.WriteString("}\n")

		helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
		prog, sourceFile, err := helper.CreateTestProgram(sb.String(), "clean.ts", "tsconfig.json")
		if err != nil {
			b.Fatal(err)
		}
		lintProg := lintprogram.NewFromCompiler(prog)
		fileName := sourceFile.FileName().AsString()

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			linter.LintSingleFile(linter.LintSingleFileOptions{
				Program:     lintProg,
				File:        fileName,
				HasTypeInfo: true,
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{
						Name:     NoRequireImportsRule.Name,
						Severity: rule.SeverityError,
						Run: func(ctx rule.RuleContext) rule.RuleListeners {
							return NoRequireImportsRule.Run(ctx, options)
						},
					}}
				},
				Consumer: rule.DiagnosticConsumer{Demand: rule.EditDemandNone},
			})
		}
	})

	b.Run("cached-options-run", func(b *testing.B) {
		helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
		_, sourceFile, err := helper.CreateTestProgram("const x = require('./package.json');", "req.ts", "tsconfig.json")
		if err != nil {
			b.Fatal(err)
		}
		optCache := &rule.OptionCache{}
		fileCache := rule.NewFileCache()
		fileCache.Options = optCache
		ctx := (rule.RuleContext{SourceFile: sourceFile}).WithFileCache(fileCache)

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			_ = NoRequireImportsRule.Run(ctx, options)
		}
	})
}
