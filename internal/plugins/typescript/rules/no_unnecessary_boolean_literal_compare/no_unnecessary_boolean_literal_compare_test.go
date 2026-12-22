package no_unnecessary_boolean_literal_compare

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoUnnecessaryBooleanLiteralCompareRule(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnnecessaryBooleanLiteralCompareRule, []rule_tester.ValidTestCase{
		{Code: `
      declare const varAny: any;
      varAny === true;
    `},
		{Code: `
      declare const varAny: any;
      varAny == false;
    `},
		{Code: `
      declare const varString: string;
      varString === false;
    `},
		{Code: `
      declare const varString: string;
      varString === true;
    `},
		{Code: `
      declare const varObject: {};
      varObject === true;
    `},
		{Code: `
      declare const varObject: {};
      varObject == false;
    `},
		{Code: `
      declare const varNullOrUndefined: null | undefined;
      varNullOrUndefined === false;
    `},
		{Code: `
      declare const varBooleanOrString: boolean | string;
      varBooleanOrString === false;
    `},
		{Code: `
      declare const varBooleanOrString: boolean | string;
      varBooleanOrString == true;
    `},
		{Code: `
      declare const varTrueOrStringOrUndefined: true | string | undefined;
      varTrueOrStringOrUndefined == true;
    `},
		{Code: `
      const test: <T>(someCondition: T) => void = someCondition => {
        if (someCondition === true) {
        }
      };
    `},
		{Code: `
      const test: <T>(someCondition: boolean | string) => void = someCondition => {
        if (someCondition === true) {
        }
      };
    `},
		{Code: `
      declare const varBooleanOrUndefined: boolean | undefined;
      varBooleanOrUndefined === true;
    `},
		{
			Code: `
        declare const varBooleanOrUndefined: boolean | undefined;
        varBooleanOrUndefined === true;
      `,
			Options: map[string]interface{}{"allowComparingNullableBooleansToFalse": false},
		},
		{
			Code: `
        declare const varBooleanOrUndefined: boolean | undefined;
        varBooleanOrUndefined === false;
      `,
			Options: map[string]interface{}{"allowComparingNullableBooleansToTrue": false},
		},
		{
			Code: `
        const test: <T extends boolean | undefined>(
          someCondition: T,
        ) => void = someCondition => {
          if (someCondition === true) {
          }
        };
      `,
			Options: map[string]interface{}{"allowComparingNullableBooleansToFalse": false},
		},
		{
			Code: `
        const test: <T extends boolean | undefined>(
          someCondition: T,
        ) => void = someCondition => {
          if (someCondition === false) {
          }
        };
      `,
			Options: map[string]interface{}{"allowComparingNullableBooleansToTrue": false},
		},
		{Code: "'false' === true;"},
		{Code: "'true' === false;"},
		{Code: `
const unconstrained: <T>(someCondition: T) => void = someCondition => {
  if (someCondition === true) {
  }
};
    `},
		{Code: `
const extendsUnknown: <T extends unknown>(
  someCondition: T,
) => void = someCondition => {
  if (someCondition === true) {
  }
};
    `},
		{
			Code: `
function test(a?: boolean): boolean {
  // eslint-disable-next-line
  return a !== false;
}
      `,
			Options: map[string]interface{}{"allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing": true},
		},
	}, []rule_tester.InvalidTestCase{
		{
			Code:   "true === true;",
			Output: []string{"true;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		{
			Code:   "false !== true;",
			Output: []string{"!false;"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "negated",
				},
			},
		},
		{
			Code: `
        declare const varBoolean: boolean;
        if (varBoolean !== false) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (varBoolean) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "negated",
				},
			},
		},
		{
			Code: `
        declare const varTrue: true;
        if (varTrue !== true) {
        }
      `,
			Output: []string{`
        declare const varTrue: true;
        if (!varTrue) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "negated",
				},
			},
		},
		{
			Code: `
        declare const varTrueOrUndefined: true | undefined;
        if (varTrueOrUndefined === true) {
        }
      `,
			Output: []string{`
        declare const varTrueOrUndefined: true | undefined;
        if (varTrueOrUndefined) {
        }
      `,
			},
			Options: map[string]interface{}{"allowComparingNullableBooleansToTrue": false},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "comparingNullableToTrueDirect",
				},
			},
		},
		{
			Code: `
        declare const varFalseOrNull: false | null;
        if (varFalseOrNull !== true) {
        }
      `,
			Output: []string{`
        declare const varFalseOrNull: false | null;
        if (!varFalseOrNull) {
        }
      `,
			},
			Options: map[string]interface{}{"allowComparingNullableBooleansToTrue": false},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "comparingNullableToTrueNegated",
				},
			},
		},
		{
			Code: `
        declare const varBooleanOrNull: boolean | null;
        declare const otherBoolean: boolean;
        if (varBooleanOrNull === false && otherBoolean) {
        }
      `,
			Output: []string{`
        declare const varBooleanOrNull: boolean | null;
        declare const otherBoolean: boolean;
        if (!(varBooleanOrNull ?? true) && otherBoolean) {
        }
      `,
			},
			Options: map[string]interface{}{"allowComparingNullableBooleansToFalse": false},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "comparingNullableToFalse",
				},
			},
		},
		{
			Code: `
        declare const varBooleanOrNull: boolean | null;
        declare const otherBoolean: boolean;
        if (!(varBooleanOrNull === false) || otherBoolean) {
        }
      `,
			Output: []string{`
        declare const varBooleanOrNull: boolean | null;
        declare const otherBoolean: boolean;
        if ((varBooleanOrNull ?? true) || otherBoolean) {
        }
      `,
			},
			Options: map[string]interface{}{"allowComparingNullableBooleansToFalse": false},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "comparingNullableToFalse",
				},
			},
		},
		{
			Code: `
        declare const varTrueOrFalseOrUndefined: true | false | undefined;
        declare const otherBoolean: boolean;
        if (varTrueOrFalseOrUndefined !== false && !otherBoolean) {
        }
      `,
			Output: []string{`
        declare const varTrueOrFalseOrUndefined: true | false | undefined;
        declare const otherBoolean: boolean;
        if ((varTrueOrFalseOrUndefined ?? true) && !otherBoolean) {
        }
      `,
			},
			Options: map[string]interface{}{"allowComparingNullableBooleansToFalse": false},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "comparingNullableToFalse",
				},
			},
		},
		{
			Code: `
        declare const varBoolean: boolean;
        if (false !== varBoolean) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (varBoolean) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "negated",
				},
			},
		},
		{
			Code: `
        declare const varBoolean: boolean;
        if (true !== varBoolean) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (!varBoolean) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "negated",
				},
			},
		},
		{
			Code: `
        declare const x;
        if ((x instanceof Error) === false) {
        }
      `,
			Output: []string{`
        declare const x;
        if (!(x instanceof Error)) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		{
			Code: `
        declare const x;
        if (false === (x instanceof Error)) {
        }
      `,
			Output: []string{`
        declare const x;
        if (!(x instanceof Error)) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		{
			Code: `
        declare const x;
        if (x instanceof Error === false) {
        }
      `,
			Output: []string{`
        declare const x;
        if (!(x instanceof Error)) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		{
			Code: `
        declare const x;
        if (typeof x === 'string' === false) {
        }
      `,
			Output: []string{`
        declare const x;
        if (!(typeof x === 'string')) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		{
			Code: `
        declare const x;
        if (x instanceof Error === (false)) {
        }
      `,
			Output: []string{`
        declare const x;
        if (!(x instanceof Error)) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		{
			Code: `
        declare const x;
        if ((false) === x instanceof Error) {
        }
      `,
			Output: []string{`
        declare const x;
        if (!(x instanceof Error)) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		{
			Code: `
        declare const varBoolean: boolean;
        if (!(varBoolean !== false)) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (!varBoolean) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "negated",
				},
			},
		},
		{
			Code: `
        declare const varBoolean: boolean;
        if (!(varBoolean === false)) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (varBoolean) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		{
			Code: `
        declare const varBoolean: boolean;
        if (!(varBoolean instanceof Event == false)) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (varBoolean instanceof Event) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		{
			Code: `
        declare const varBoolean: boolean;
        if (varBoolean instanceof Event == false) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (!(varBoolean instanceof Event)) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		{
			Code: `
        declare const varBoolean: boolean;
        if (!((varBoolean ?? false) !== false)) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (!(varBoolean ?? false)) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "negated",
				},
			},
		},
		{
			Code: `
        declare const varBoolean: boolean;
        if (!((varBoolean ?? false) === false)) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (varBoolean ?? false) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		{
			Code: `
        declare const varBoolean: boolean;
        if (!((varBoolean ?? true) !== false)) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (!(varBoolean ?? true)) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "negated",
				},
			},
		},
		{
			Code: `
        const test: <T extends boolean>(someCondition: T) => void = someCondition => {
          if (someCondition === true) {
          }
        };
      `,
			Output: []string{`
        const test: <T extends boolean>(someCondition: T) => void = someCondition => {
          if (someCondition) {
          }
        };
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		{
			Code: `
        const test: <T extends boolean>(someCondition: T) => void = someCondition => {
          if (!(someCondition !== false)) {
          }
        };
      `,
			Output: []string{`
        const test: <T extends boolean>(someCondition: T) => void = someCondition => {
          if (!someCondition) {
          }
        };
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "negated",
				},
			},
		},
		{
			Code: `
        const test: <T extends boolean>(someCondition: T) => void = someCondition => {
          if (!((someCondition ?? true) !== false)) {
          }
        };
      `,
			Output: []string{`
        const test: <T extends boolean>(someCondition: T) => void = someCondition => {
          if (!(someCondition ?? true)) {
          }
        };
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "negated",
				},
			},
		},
		// basic === true (most fundamental case)
		{
			Code: `
        declare const varBoolean: boolean;
        if (varBoolean === true) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (varBoolean) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		// basic === false
		{
			Code: `
        declare const varBoolean: boolean;
        if (varBoolean === false) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (!varBoolean) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		// basic !== true
		{
			Code: `
        declare const varBoolean: boolean;
        if (varBoolean !== true) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (!varBoolean) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "negated",
				},
			},
		},
		// loose == true
		{
			Code: `
        declare const varBoolean: boolean;
        if (varBoolean == true) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (varBoolean) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		// loose == false
		{
			Code: `
        declare const varBoolean: boolean;
        if (varBoolean == false) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (!varBoolean) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		// loose != true
		{
			Code: `
        declare const varBoolean: boolean;
        if (varBoolean != true) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (!varBoolean) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "negated",
				},
			},
		},
		// loose != false
		{
			Code: `
        declare const varBoolean: boolean;
        if (varBoolean != false) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (varBoolean) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "negated",
				},
			},
		},
		// loose == with literal on left
		{
			Code: `
        declare const varBoolean: boolean;
        if (true == varBoolean) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (varBoolean) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		// strict === with true literal on left
		{
			Code: `
        declare const varBoolean: boolean;
        if (true === varBoolean) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (varBoolean) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		// strict === with false literal on left
		{
			Code: `
        declare const varBoolean: boolean;
        if (false === varBoolean) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (!varBoolean) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		// loose == with false literal on left
		{
			Code: `
        declare const varBoolean: boolean;
        if (false == varBoolean) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (!varBoolean) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		// loose != with true literal on left
		{
			Code: `
        declare const varBoolean: boolean;
        if (true != varBoolean) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (!varBoolean) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "negated",
				},
			},
		},
		// loose != with false literal on left
		{
			Code: `
        declare const varBoolean: boolean;
        if (false != varBoolean) {
        }
      `,
			Output: []string{`
        declare const varBoolean: boolean;
        if (varBoolean) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "negated",
				},
			},
		},
		// literal false type
		{
			Code: `
        declare const varFalse: false;
        if (varFalse === false) {
        }
      `,
			Output: []string{`
        declare const varFalse: false;
        if (!varFalse) {
        }
      `,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "direct",
				},
			},
		},
		// both nullable options false — comparing to true
		{
			Code: `
        declare const varBooleanOrNull: boolean | null;
        if (varBooleanOrNull === true) {
        }
      `,
			Output: []string{`
        declare const varBooleanOrNull: boolean | null;
        if (varBooleanOrNull) {
        }
      `,
			},
			Options: map[string]interface{}{
				"allowComparingNullableBooleansToTrue":  false,
				"allowComparingNullableBooleansToFalse": false,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "comparingNullableToTrueDirect",
				},
			},
		},
		// both nullable options false — comparing to false
		{
			Code: `
        declare const varBooleanOrNull: boolean | null;
        if (varBooleanOrNull === false) {
        }
      `,
			Output: []string{`
        declare const varBooleanOrNull: boolean | null;
        if (!(varBooleanOrNull ?? true)) {
        }
      `,
			},
			Options: map[string]interface{}{
				"allowComparingNullableBooleansToTrue":  false,
				"allowComparingNullableBooleansToFalse": false,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "comparingNullableToFalse",
				},
			},
		},
		// nullable with literal on left side
		{
			Code: `
        declare const varBooleanOrUndefined: boolean | undefined;
        if (true === varBooleanOrUndefined) {
        }
      `,
			Output: []string{`
        declare const varBooleanOrUndefined: boolean | undefined;
        if (varBooleanOrUndefined) {
        }
      `,
			},
			Options: map[string]interface{}{"allowComparingNullableBooleansToTrue": false},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "comparingNullableToTrueDirect",
				},
			},
		},
		// nullable with false literal on left side
		{
			Code: `
        declare const varBooleanOrNull: boolean | null;
        if (false === varBooleanOrNull) {
        }
      `,
			Output: []string{`
        declare const varBooleanOrNull: boolean | null;
        if (!(varBooleanOrNull ?? true)) {
        }
      `,
			},
			Options: map[string]interface{}{"allowComparingNullableBooleansToFalse": false},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "comparingNullableToFalse",
				},
			},
		},
		// nullable + unary negation + !== false: both ! and ?? true blocks fire
		{
			Code: `
        declare const varBooleanOrNull: boolean | null;
        if (!(varBooleanOrNull !== false)) {
        }
      `,
			Output: []string{`
        declare const varBooleanOrNull: boolean | null;
        if (!(varBooleanOrNull ?? true)) {
        }
      `,
			},
			Options: map[string]interface{}{"allowComparingNullableBooleansToFalse": false},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "comparingNullableToFalse",
				},
			},
		},
		{
			Code: `
function foo(): boolean {}
      `,
			Options:  map[string]interface{}{"allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing": false},
			TSConfig: "tsconfig.unstrict.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noStrictNullCheck",
				},
			},
		},
		// Weak-precedence parent preserves parens around logical expression
		{
			Code: `
declare const p: boolean;
declare const q: boolean;
declare const r: boolean;
const x = (p || q) === true && r;
      `,
			Output: []string{`
declare const p: boolean;
declare const q: boolean;
declare const r: boolean;
const x = (p || q) && r;
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		// Nullish coalescing cannot mix unparenthesized with || or &&
		{
			Code: `
declare const u: boolean | undefined;
declare const q: boolean;
declare const r: boolean;
const x = (u ?? q) === true || r;
      `,
			Output: []string{`
declare const u: boolean | undefined;
declare const q: boolean;
declare const r: boolean;
const x = (u ?? q) || r;
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		// Nullable boolean compared to false: parenthesize inner expression before ?? true
		{
			Code: `
declare const a: boolean | null;
declare const b: boolean | null;
if ((a || b) !== false) {}
      `,
			Output: []string{`
declare const a: boolean | null;
declare const b: boolean | null;
if ((a || b) ?? true) {}
      `},
			Options: map[string]interface{}{"allowComparingNullableBooleansToFalse": false},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "comparingNullableToFalse"},
			},
		},
		// Nullable boolean compared to false inside && needs both inner and outer parens
		{
			Code: `
declare const a: boolean | null;
declare const b: boolean | null;
declare const r: boolean;
const x = (a || b) !== false && r;
      `,
			Output: []string{`
declare const a: boolean | null;
declare const b: boolean | null;
declare const r: boolean;
const x = ((a || b) ?? true) && r;
      `},
			Options: map[string]interface{}{"allowComparingNullableBooleansToFalse": false},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "comparingNullableToFalse"},
			},
		},
		// Nullable conditional compared to false: parenthesize ternary before ?? true
		{
			Code: `
declare const c: boolean;
declare const a: boolean | null;
declare const b: boolean | null;
const x = (c ? a : b) !== false;
      `,
			Output: []string{`
declare const c: boolean;
declare const a: boolean | null;
declare const b: boolean | null;
const x = (c ? a : b) ?? true;
      `},
			Options: map[string]interface{}{"allowComparingNullableBooleansToFalse": false},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "comparingNullableToFalse"},
			},
		},
		// Nullable conditional compared to === false: negate wrapped ?? true
		{
			Code: `
declare const c: boolean;
declare const a: boolean | null;
declare const b: boolean | null;
const x = (c ? a : b) === false;
      `,
			Output: []string{`
declare const c: boolean;
declare const a: boolean | null;
declare const b: boolean | null;
const x = !((c ? a : b) ?? true);
      `},
			Options: map[string]interface{}{"allowComparingNullableBooleansToFalse": false},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "comparingNullableToFalse"},
			},
		},
		// Double unary negation keeps parens when outer ! remains
		{
			Code: `
declare const p: boolean;
declare const q: boolean;
const x = !!((p || q) === false);
      `,
			Output: []string{`
declare const p: boolean;
declare const q: boolean;
const x = !(p || q);
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		// Comma expression inside call argument must keep parentheses
		{
			Code: `
declare function fn(arg: boolean): void;
declare const a: number;
declare const b: boolean;
fn((a, b) === true);
      `,
			Output: []string{`
declare function fn(arg: boolean): void;
declare const a: number;
declare const b: boolean;
fn((a, b));
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		// Already-parenthesized comparison does not emit redundant outer parens
		{
			Code: `
declare const p: boolean;
declare const q: boolean;
declare const r: boolean;
const x = ((p || q) === true) && r;
      `,
			Output: []string{`
declare const p: boolean;
declare const q: boolean;
declare const r: boolean;
const x = (p || q) && r;
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		// Negated comparison under `as` preserves parens around logical expression
		{
			Code: `
declare const p: boolean;
declare const q: boolean;
const x = !((p || q) === false) as boolean;
      `,
			Output: []string{`
declare const p: boolean;
declare const q: boolean;
const x = (p || q) as boolean;
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		// Concise arrow body starting with `{` must stay parenthesized
		{
			Code: `
const f = () => ({ a: true }.a) === true;
      `,
			Output: []string{`
const f = () => ({ a: true }.a);
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		// Concise arrow body starting with `{` inside leading binary operand
		{
			Code: `
declare const r: boolean;
const f = () => ({ a: true }.a) === true && r;
      `,
			Output: []string{`
declare const r: boolean;
const f = () => ({ a: true }.a) && r;
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		// ExpressionStatement starting with `{`, `function`, `class`, `async function`, `let [`, or comma starting with `{`
		{
			Code: `
({ a: true }.a) === true;
      `,
			Output: []string{`
({ a: true }.a);
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		{
			Code: `
(function () { return true; }()) === true;
      `,
			Output: []string{`
(function () { return true; }());
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		{
			Code: `
(class { static ok = true; }.ok) === true;
      `,
			Output: []string{`
(class { static ok = true; }.ok);
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		{
			Code: `
(async function () { return true; } as unknown as boolean) === true;
      `,
			Output: []string{`
(async function () { return true; } as unknown as boolean);
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		{
			Code: `
declare const b: boolean;
({ a: 1 }, b) === true;
      `,
			Output: []string{`
declare const b: boolean;
({ a: 1 }, b);
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		{
			Code: `
declare const r: boolean;
({ a: true }.a) === true && r;
      `,
			Output: []string{`
declare const r: boolean;
({ a: true }.a) && r;
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		{
			Code: `
declare function dec(target: unknown): void;
(@dec class { static ok = true; }.ok) === true;
      `,
			Output: []string{`
declare function dec(target: unknown): void;
(@dec class { static ok = true; }.ok);
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		{
			Code: `
var let: boolean[] = [true];
(let[0]) === true;
      `,
			Output: []string{`
var let: boolean[] = [true];
(let[0]);
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		{
			Code: `
const f = () => ({ a: null as boolean | null }.a) !== false;
      `,
			Output: []string{`
const f = () => ({ a: null as boolean | null }.a ?? true);
      `},
			Options: map[string]interface{}{"allowComparingNullableBooleansToFalse": false},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "comparingNullableToFalse"},
			},
		},
		// ASI hazards: replacement starting an ExpressionStatement with (, [, `, /, +, - after unterminated statement
		{
			Code: `
function check(a: boolean, b: boolean) {
  console.log("check")
  true === (a && b) || console.log("retry")
}
      `,
			Output: []string{`
function check(a: boolean, b: boolean) {
  console.log("check")
  ;(a && b) || console.log("retry")
}
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		{
			Code: `
function check(a: boolean, b: boolean) {
  console.log("check")
  !((a && b) === false) || console.log("retry")
}
      `,
			Output: []string{`
function check(a: boolean, b: boolean) {
  console.log("check")
  ;(a && b) || console.log("retry")
}
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		{
			Code: `
function check() {
  console.log("check")
  true === ({ a: true }.a)
}
      `,
			Output: []string{`
function check() {
  console.log("check")
  ;({ a: true }.a)
}
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		{
			Code: `
function check(a: boolean) {
  console.log("check")
  true === [a][0]
}
      `,
			Output: []string{`
function check(a: boolean) {
  console.log("check")
  ;[a][0]
}
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		{
			Code: `
function check(s: string) {
  console.log("check")
  true === /a/.test(s)
}
      `,
			Output: []string{`
function check(s: string) {
  console.log("check")
  ;/a/.test(s)
}
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		{
			Code: "function check() {\n  console.log(\"check\")\n  true === (`a` as unknown as boolean)\n}\n",
			Output: []string{
				"function check() {\n  console.log(\"check\")\n  ;`a` as unknown as boolean\n}\n",
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		{
			Code: `
function check(x: number) {
  console.log("check")
  true === (+x as unknown as boolean)
}
      `,
			Output: []string{`
function check(x: number) {
  console.log("check")
  ;+x as unknown as boolean
}
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		// Angle-bracket type assertion (`<`) ASI hazard: without `;`, `fn\n<boolean>(x)` parses as generic call `fn<boolean>(x)`
		{
			Code: `
function check(fn: <T>(v: T) => void, x: unknown) {
  fn
  true === (<boolean>(x))
}
      `,
			Output: []string{`
function check(fn: <T>(v: T) => void, x: unknown) {
  fn
  ;<boolean>(x)
}
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		{
			Code: `
function check(x: unknown) {
  console.log("check")
  true === (<boolean>x)
}
      `,
			Output: []string{`
function check(x: unknown) {
  console.log("check")
  ;<boolean>x
}
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		// Postfix ++/-- before binary-operator continuation tokens (/, +, -, <)
		{
			Code: `
function check(i: number, s: string) {
  i++
  true === /a/.test(s)
}
      `,
			Output: []string{`
function check(i: number, s: string) {
  i++
  ;/a/.test(s)
}
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		{
			Code: `
function check(i: number, x: number) {
  i--
  true === (+x as unknown as boolean)
}
      `,
			Output: []string{`
function check(i: number, x: number) {
  i--
  ;+x as unknown as boolean
}
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		{
			Code: `
function check(i: number, x: unknown) {
  i++
  true === (<boolean>x)
}
      `,
			Output: []string{`
function check(i: number, x: unknown) {
  i++
  ;<boolean>x
}
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		// No spurious semicolon when previous statement is terminated or expects a body
		{
			Code: `
function check(a: boolean, b: boolean) {
  console.log("check");
  true === (a && b) || console.log("retry")
}
      `,
			Output: []string{`
function check(a: boolean, b: boolean) {
  console.log("check");
  (a && b) || console.log("retry")
}
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		{
			Code: `
function check(cond: boolean, a: boolean, b: boolean) {
  if (cond)
    true === (a && b) || console.log("retry")
}
      `,
			Output: []string{`
function check(cond: boolean, a: boolean, b: boolean) {
  if (cond)
    (a && b) || console.log("retry")
}
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
		{
			Code: `
function check(a: boolean, b: boolean) {
  console.log("check")
  true === (a && b)
}
      `,
			Output: []string{`
function check(a: boolean, b: boolean) {
  console.log("check")
  a && b
}
      `},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "direct"},
			},
		},
	})
}
