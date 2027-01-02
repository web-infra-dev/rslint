package no_redundant_type_constituents

import (
	"slices"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestNoRedundantTypeConstituentsRule(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoRedundantTypeConstituentsRule, []rule_tester.ValidTestCase{
		{Code: `
      type T = any;
      type U = T;
    `},
		{Code: `
      type T = never;
      type U = T;
    `},
		{Code: `
      type T = 1 | 2;
      type U = T | 3;
      type V = U;
    `},
		{Code: "type T = () => never;"},
		{Code: "type T = () => never | string;"},
		{Code: `
      type B = never;
      type T = () => B | string;
    `},
		{Code: `
      type B = string;
      type T = () => B | never;
    `},
		{Code: "type T = () => string | never;"},
		{Code: "type T = { (): string | never };"},
		{Code: `
      function _(): string | never {
        return '';
      }
    `},
		{Code: `
      const _ = (): string | never => {
        return '';
      };
    `},
		{Code: `
      type B = string;
      type T = { (): B | never };
    `},
		{Code: "type T = { new (): string | never };"},
		{Code: `
      type B = never;
      type T = { new (): string | B };
    `},
		{Code: `
      type B = unknown;
      type T = B;
    `},
		{Code: "type T = bigint;"},
		{Code: `
      type B = bigint;
      type T = B;
    `},
		{Code: "type T = 1n | 2n;"},
		{Code: `
      type B = 1n;
      type T = B | 2n;
    `},
		{Code: "type T = boolean;"},
		{Code: `
      type B = boolean;
      type T = B;
    `},
		{Code: "type T = false | true;"},
		{Code: `
      type B = false;
      type T = B | true;
    `},
		{Code: `
      type B = true;
      type T = B | false;
    `},
		{Code: "type T = number;"},
		{Code: `
      type B = number;
      type T = B;
    `},
		{Code: "type T = 1 | 2;"},
		{Code: `
      type B = 1;
      type T = B | 2;
    `},
		{Code: "type T = 1 | false;"},
		{Code: `
      type B = 1;
      type T = B | false;
    `},
		{Code: "type T = string;"},
		{Code: `
      type B = string;
      type T = B;
    `},
		{Code: "type T = 'a' | 'b';"},
		{Code: `
      type B = 'b';
      type T = 'a' | B;
    `},
		{Code: `
      type B = 'a';
      type T = B | 'b';
    `},
		{Code: "type T = bigint | null;"},
		{Code: `
      type B = bigint;
      type T = B | null;
    `},
		{Code: "type T = boolean | null;"},
		{Code: `
      type B = boolean;
      type T = B | null;
    `},
		{Code: "type T = number | null;"},
		{Code: `
      type B = number;
      type T = B | null;
    `},
		{Code: "type T = string | null;"},
		{Code: `
      type B = string;
      type T = B | null;
    `},
		{Code: "type T = bigint & null;"},
		{Code: `
      type B = bigint;
      type T = B & null;
    `},
		{Code: "type T = boolean & null;"},
		{Code: `
      type B = boolean;
      type T = B & null;
    `},
		{Code: "type T = number & null;"},
		{Code: `
      type B = number;
      type T = B & null;
    `},
		{Code: "type T = string & null;"},
		{Code: `
      type B = string;
      type T = B & null;
    `},
		{Code: "type T = `${string}` & null;"},
		{Code: `
      type B = ` + "`" + `${string}` + "`" + `;
      type T = B & null;
    `},
		{Code: `
      type T = 'a' | 1 | 'b';
      type U = T & string;
    `},
		{Code: "declare function fn(): never | 'foo';"},
	}, []rule_tester.InvalidTestCase{
		{
			Code: "type T = number | any;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overrides",
					Column:    19,
				},
			},
		},
		{
			Code: `
        type B = number;
        type T = B | any;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overrides",
					Column:    22,
				},
			},
		},
		{
			Code: "type T = any | number;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overrides",
					Column:    10,
				},
			},
		},
		{
			Code: `
        type B = any;
        type T = B | number;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overrides",
					Column:    18,
				},
			},
		},
		{
			Code: "type T = number | never;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overridden",
					Column:    19,
				},
			},
		},
		{
			Code: `
        type B = number;
        type T = B | never;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overridden",
					Column:    22,
				},
			},
		},
		{
			Code: `
        type B = never;
        type T = B | number;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overridden",
					Column:    18,
				},
			},
		},
		{
			Code: "type T = never | number;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overridden",
					Column:    10,
				},
			},
		},
		{
			Code: "type T = number | unknown;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overrides",
					Column:    19,
				},
			},
		},
		{
			Code: "type T = unknown | number;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overrides",
					Column:    10,
				},
			},
		},
		{
			Code: "type ErrorTypes = NotKnown | 0;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "errorTypeOverrides",
					Column:    19,
				},
			},
		},
		{
			Code: "type T = number | 0;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Column:    19,
				},
			},
		},
		{
			Code: "type T = number | (0 | 1);",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Column:    20,
				},
			},
		},
		{
			Code: "type T = (0 | 0) | number;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Column:    11,
				},
			},
		},
		{
			Code: `
        type B = 0 | 1;
        type T = (2 | B) | number;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Column:    19,
				},
			},
		},
		{
			Code: "type T = (0 | (1 | 2)) | number;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Column:    11,
				},
			},
		},
		{
			Code: "type T = (0 | 1) | number;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Column:    11,
				},
			},
		},
		{
			Code: "type T = (0 | (0 | 1)) | number;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Column:    11,
				},
			},
		},
		{
			Code: "type T = (2 | 'other' | 3) | number;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Column:    11,
				},
			},
		},
		{
			Code: "type T = '' | string;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Column:    10,
				},
			},
		},
		{
			Code: `
        type B = 'b';
        type T = B | string;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Column:    18,
				},
			},
		},
		{
			Code: "type T = `a${number}c` | string;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Column:    10,
				},
			},
		},
		{
			Code: `
        type B = ` + "`" + `a${number}c` + "`" + `;
        type T = B | string;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Column:    18,
				},
			},
		},
		{
			Code: "type T = `${number}` | string;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Column:    10,
				},
			},
		},
		{
			Code: "type T = 0n | bigint;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Column:    10,
				},
			},
		},
		{
			Code: "type T = -1n | bigint;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Column:    10,
				},
			},
		},
		{
			Code: "type T = (-1n | 1n) | bigint;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Column:    11,
				},
			},
		},
		{
			Code: `
        type B = boolean;
        type T = B | false;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Column:    22,
				},
			},
		},
		{
			Code: "type T = false | boolean;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Column:    10,
				},
			},
		},
		{
			Code: "type T = true | boolean;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Column:    10,
				},
			},
		},
		{
			Code: "type T = false & boolean;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "primitiveOverridden",
					Column:    18,
				},
			},
		},
		{
			Code: `
        type B = false;
        type T = B & boolean;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "primitiveOverridden",
					Column:    22,
				},
			},
		},
		{
			Code: `
        type B = true;
        type T = B & boolean;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "primitiveOverridden",
					Column:    22,
				},
			},
		},
		{
			Code: "type T = true & boolean;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "primitiveOverridden",
					Column:    17,
				},
			},
		},
		{
			Code: "type T = number & any;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overrides",
					Column:    19,
				},
			},
		},
		{
			Code: "type T = any & number;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overrides",
					Column:    10,
				},
			},
		},
		{
			Code: "type ErrorTypes = NotKnown & 0;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "errorTypeOverrides",
					Column:    19,
				},
			},
		},
		{
			Code: "type T = number & never;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overrides",
					Column:    19,
				},
			},
		},
		{
			Code: `
        type B = never;
        type T = B & number;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overrides",
					Column:    18,
				},
			},
		},
		{
			Code: "type T = never & number;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overrides",
					Column:    10,
				},
			},
		},
		{
			Code: "type T = number & unknown;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overridden",
					Column:    19,
				},
			},
		},
		{
			Code: "type T = unknown & number;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overridden",
					Column:    10,
				},
			},
		},
		{
			Code: "type T = number & 0;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "primitiveOverridden",
					Column:    10,
				},
			},
		},
		{
			Code: "type T = '' & string;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "primitiveOverridden",
					Column:    15,
				},
			},
		},
		{
			Code: `
        type B = 0n;
        type T = B & bigint;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "primitiveOverridden",
					Column:    22,
				},
			},
		},
		{
			Code: "type T = 0n & bigint;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "primitiveOverridden",
					Column:    15,
				},
			},
		},
		{
			Code: "type T = -1n & bigint;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "primitiveOverridden",
					Column:    16,
				},
			},
		},
		{
			Code: `
        type T = 'a' | 'b';
        type U = T & string;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "primitiveOverridden",
					Column:    18,
				},
			},
		},
		{
			Code: `
        type S = 1 | 2;
        type T = 'a' | 'b';
        type U = S & T & string & number;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "primitiveOverridden",
					Column:    18,
				},
				{
					MessageId: "primitiveOverridden",
					Column:    22,
				},
			},
		},
		// Message-text assertions — pin exact output against typescript-eslint
		// reference. These guard rendering of the {{literal}}/{{typeName}}
		// substitutions (string-literal quoting, alias-name extraction, etc.).
		{
			Code: "type T = number | any;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overrides",
					Message:   "'any' overrides all other types in this union type.",
					Column:    19,
				},
			},
		},
		{
			Code: `
        type B = any;
        type T = B | number;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overrides",
					Message:   "'any' overrides all other types in this union type.",
					Column:    18,
				},
			},
		},
		{
			Code: "type ErrorTypes = NotKnown | 0;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "errorTypeOverrides",
					Message:   "'NotKnown' is an 'error' type that acts as 'any' and overrides all other types in this union type.",
					Column:    19,
				},
			},
		},
		{
			Code: "type ErrorTypes = NotKnown & 0;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "errorTypeOverrides",
					Message:   "'NotKnown' is an 'error' type that acts as 'any' and overrides all other types in this intersection type.",
					Column:    19,
				},
			},
		},
		{
			Code: "type T = number | unknown;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overrides",
					Message:   "'unknown' overrides all other types in this union type.",
					Column:    19,
				},
			},
		},
		{
			Code: "type T = number | never;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "overridden",
					Message:   "'never' is overridden by other types in this union type.",
					Column:    19,
				},
			},
		},
		{
			Code: "type T = '' | string;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Message:   `"" is overridden by string in this union type.`,
					Column:    10,
				},
			},
		},
		{
			Code: `
        type B = 'b';
        type T = B | string;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Message:   `"b" is overridden by string in this union type.`,
					Column:    18,
				},
			},
		},
		{
			Code: "type T = 0n | bigint;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Message:   "0n is overridden by bigint in this union type.",
					Column:    10,
				},
			},
		},
		{
			Code: "type T = -1n | bigint;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Message:   "-1n is overridden by bigint in this union type.",
					Column:    10,
				},
			},
		},
		{
			Code: "type T = number | 0;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Message:   "0 is overridden by number in this union type.",
					Column:    19,
				},
			},
		},
		{
			Code: "type T = '' & string;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "primitiveOverridden",
					Message:   `string is overridden by the "" in this intersection type.`,
					Column:    15,
				},
			},
		},
		{
			Code: `
        type B = '';
        type T = B & string;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "primitiveOverridden",
					Message:   `string is overridden by the "" in this intersection type.`,
					Column:    22,
				},
			},
		},
		{
			Code: `
        type B = -1n;
        type T = B | bigint;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Message:   "-1n is overridden by bigint in this union type.",
					Column:    18,
				},
			},
		},
		{
			Code: "type T = false | boolean;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Message:   "false is overridden by boolean in this union type.",
					Column:    10,
				},
			},
		},
		{
			Code: "type T = true | boolean;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Message:   "true is overridden by boolean in this union type.",
					Column:    10,
				},
			},
		},
		{
			Code: "type T = false & boolean;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "primitiveOverridden",
					Message:   "boolean is overridden by the false in this intersection type.",
					Column:    18,
				},
			},
		},
		// Multiple overridden literals of the same primitive type emit in source order.
		{
			Code: "type T = 1 | 2 | 3 | 4 | number;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Message:   "1 is overridden by number in this union type.",
					Line:      1,
					Column:    10,
				},
				{
					MessageId: "literalOverridden",
					Message:   "2 is overridden by number in this union type.",
					Line:      1,
					Column:    14,
				},
				{
					MessageId: "literalOverridden",
					Message:   "3 is overridden by number in this union type.",
					Line:      1,
					Column:    18,
				},
				{
					MessageId: "literalOverridden",
					Message:   "4 is overridden by number in this union type.",
					Line:      1,
					Column:    22,
				},
			},
		},
		{
			Code: "type A = 1 | 2;\ntype B = 3 | 4;\ntype T = A | B | number;",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "literalOverridden",
					Message:   "1 | 2 is overridden by number in this union type.",
					Line:      3,
					Column:    10,
				},
				{
					MessageId: "literalOverridden",
					Message:   "3 | 4 is overridden by number in this union type.",
					Line:      3,
					Column:    14,
				},
			},
		},
	})
}

func TestNoRedundantTypeConstituentsDeterministicOrder(t *testing.T) {
	t.Parallel()

	const code = "type T = 1 | 2 | 3 | 4 | number;\ntype S = 'a' | 'b' | 'c' | string;\n"
	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "determinism.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: code})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	compilerProgram, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", host)
	if err != nil {
		t.Fatalf("CreateProgram failed: %v", err)
	}
	prog := lintprogram.NewFromCompiler(compilerProgram)

	type diagSummary struct {
		line    int
		col     int
		id      string
		message string
	}
	expected := []diagSummary{
		{line: 1, col: 10, id: "literalOverridden", message: "1 is overridden by number in this union type."},
		{line: 1, col: 14, id: "literalOverridden", message: "2 is overridden by number in this union type."},
		{line: 1, col: 18, id: "literalOverridden", message: "3 is overridden by number in this union type."},
		{line: 1, col: 22, id: "literalOverridden", message: "4 is overridden by number in this union type."},
		{line: 2, col: 10, id: "literalOverridden", message: `"a" is overridden by string in this union type.`},
		{line: 2, col: 16, id: "literalOverridden", message: `"b" is overridden by string in this union type.`},
		{line: 2, col: 22, id: "literalOverridden", message: `"c" is overridden by string in this union type.`},
	}

	for iter := range 50 {
		var got []diagSummary
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program:     prog,
			File:        filePath,
			HasTypeInfo: true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     NoRedundantTypeConstituentsRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return NoRedundantTypeConstituentsRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(d rule.RuleDiagnostic) {
					lineIdx, colIdx := scanner.GetECMALineAndUTF16CharacterOfPosition(d.SourceFile, d.Range.Pos())
					got = append(got, diagSummary{
						line:    lineIdx + 1,
						col:     int(colIdx) + 1,
						id:      d.Message.Id,
						message: d.Message.Description,
					})
				},
			},
		})
		if !slices.Equal(got, expected) {
			t.Fatalf("iteration %d: diagnostics order mismatch\ngot:  %#v\nwant: %#v", iter, got, expected)
		}
	}
}
