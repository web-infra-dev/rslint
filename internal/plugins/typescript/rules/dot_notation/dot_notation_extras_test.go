package dot_notation

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestDotNotationExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &DotNotationRule, []rule_tester.ValidTestCase{
		// Non-eligible computed accesses are filtered syntactically before TypeChecker queries,
		// even when all type-aware allowances are enabled.
		{
			Code: `
declare const arr: string[];
declare const i: number;
declare const key: string;
declare const obj: Record<string, string>;
arr[0];
arr[i];
obj['foo-bar'];
obj['has space'];
obj['123'];
obj[key];
obj[` + "`prefix_${key}`" + `];
obj[Symbol.iterator];
`,
			Options: map[string]any{
				"allowIndexSignaturePropertyAccess": true,
				"allowPrivateClassPropertyAccess":   true,
				"allowProtectedClassPropertyAccess": true,
			},
		},
		// Combined allowKeywords=false + allowIndexSignaturePropertyAccess=true.
		{
			Code: `
declare const m: { default: number; null: number; true: number; false: number };
m['default'];
m[null];
m[true];
m[false];
`,
			Options: map[string]any{
				"allowKeywords":                     false,
				"allowIndexSignaturePropertyAccess": true,
			},
		},
		// allowKeywords=true (default) + allowIndexSignaturePropertyAccess=true on keyword literal `null`.
		{
			Code: `
declare const m: Record<string, number>;
m[null];
m[true];
m[false];
`,
			Options: map[string]any{
				"allowIndexSignaturePropertyAccess": true,
			},
		},
		// Combined allowPattern + allowPrivate + allowProtected + allowIndexSignature.
		{
			Code: `
class Box {
  private secretProp = 1;
  protected hiddenProp = 2;
  public snake_case = 3;
}
declare const box: Box;
declare const dict: Record<string, number>;
box['secretProp'];
box[('secretProp')];
box['hiddenProp'];
box[('hiddenProp')];
box['snake_case'];
dict['dynamicKey'];
dict[('dynamicKey')];
`,
			Options: map[string]any{
				"allowPattern":                      "^[a-z]+_[a-z]+$",
				"allowPrivateClassPropertyAccess":   true,
				"allowProtectedClassPropertyAccess": true,
				"allowIndexSignaturePropertyAccess": true,
			},
		},
	}, []rule_tester.InvalidTestCase{
		// Concrete public property on class still reports even with all type-aware allowances enabled.
		{
			Code: `
class Box {
  private secretProp = 1;
  protected hiddenProp = 2;
  public openProp = 3;
}
declare const box: Box;
box['openProp'];
`,
			Output: []string{`
class Box {
  private secretProp = 1;
  protected hiddenProp = 2;
  public openProp = 3;
}
declare const box: Box;
box.openProp;
`},
			Options: map[string]any{
				"allowPattern":                      "^[a-z]+_[a-z]+$",
				"allowPrivateClassPropertyAccess":   true,
				"allowProtectedClassPropertyAccess": true,
				"allowIndexSignaturePropertyAccess": true,
			},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 8, Column: 5}},
		},
		// allowPrivate does NOT allow protected, and allowProtected does NOT allow private.
		{
			Code: `
class Box {
  protected hiddenProp = 1;
}
declare const box: Box;
box['hiddenProp'];
`,
			Output: []string{`
class Box {
  protected hiddenProp = 1;
}
declare const box: Box;
box.hiddenProp;
`},
			Options: map[string]any{"allowPrivateClassPropertyAccess": true},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 6, Column: 5}},
		},
		{
			Code: `
class Box {
  private secretProp = 1;
}
declare const box: Box;
box['secretProp'];
`,
			Output: []string{`
class Box {
  private secretProp = 1;
}
declare const box: Box;
box.secretProp;
`},
			Options: map[string]any{"allowProtectedClassPropertyAccess": true},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 6, Column: 5}},
		},
		// allowKeywords=false still reports dot-access keywords when type-aware allowances are enabled.
		{
			Code: `
declare const m: Record<string, number>;
m.default;
m?.while;
`,
			Output: []string{`
declare const m: Record<string, number>;
m["default"];
m?.["while"];
`},
			Options: map[string]any{
				"allowKeywords":                     false,
				"allowIndexSignaturePropertyAccess": true,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "useBrackets", Line: 3, Column: 3},
				{MessageId: "useBrackets", Line: 4, Column: 4},
			},
		},
		// Concrete property named `null` on object without index signature still reports when allowKeywords=true.
		{
			Code: `
declare const m: { null: number };
m[null];
`,
			Output: []string{`
declare const m: { null: number };
m.null;
`},
			Options: map[string]any{"allowIndexSignaturePropertyAccess": true},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "useDot", Line: 3, Column: 3}},
		},
	})
}
