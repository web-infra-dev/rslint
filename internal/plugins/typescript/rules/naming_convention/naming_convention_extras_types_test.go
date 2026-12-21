package naming_convention

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNamingConventionTypesMatchingRegressions(t *testing.T) {
	// Disjoint formats between typed selectors (`snake_case` with prefix) and the
	// fallback (`camelCase`) guarantee that positive type matches cannot silently
	// pass via the fallback, and negative controls cannot silently pass via a
	// typed selector.
	disjointTypesOpts := []any{
		map[string]any{"selector": []any{"variable", "parameter", "property", "parameterProperty", "accessor"}, "types": []any{"boolean"}, "format": []any{"snake_case"}, "prefix": []any{"bool_"}},
		map[string]any{"selector": []any{"variable", "parameter", "property", "parameterProperty", "accessor"}, "types": []any{"string"}, "format": []any{"snake_case"}, "prefix": []any{"str_"}},
		map[string]any{"selector": []any{"variable", "parameter", "property", "parameterProperty", "accessor"}, "types": []any{"number"}, "format": []any{"snake_case"}, "prefix": []any{"num_"}},
		map[string]any{"selector": []any{"variable", "parameter", "property", "parameterProperty", "accessor"}, "types": []any{"function"}, "format": []any{"snake_case"}, "prefix": []any{"fn_"}},
		map[string]any{"selector": []any{"variable", "parameter", "property", "parameterProperty", "accessor"}, "types": []any{"array"}, "format": []any{"snake_case"}, "prefix": []any{"arr_"}},
		map[string]any{"selector": "default", "format": []any{"camelCase"}},
		map[string]any{"selector": "typeLike", "format": []any{"PascalCase"}},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NamingConventionRule, []rule_tester.ValidTestCase{
		// Issue #2786 exact repro: null / undefined variables must not match types: ["boolean"].
		{
			Code: `
				export function check(): void {
					const nothing = undefined;
					const empty = null;
					const isReady = true;
					console.log(nothing, empty, isReady);
				}
			`,
			Options: []any{
				map[string]any{"selector": "variable", "types": []any{"boolean"}, "format": []any{"PascalCase"}, "prefix": []any{"is"}},
				map[string]any{"selector": "variable", "format": []any{"camelCase"}},
			},
		},
		// Null, undefined, null | undefined, never, void, any, unknown match none of the 5 types
		// across variables, destructuring, for-of loops, default/optional params, class properties,
		// object properties, type properties, parameter properties, classic accessors, and auto-accessors.
		{
			Code: `
				declare function each<T>(arr_cases: ReadonlyArray<T>): (name: string, fn: (value: T) => void) => void;
				each([null, undefined])('case', value => { void value; });

				const nothing = undefined;
				const empty = null;
				declare const bothNullish: null | undefined;
				declare const neverValue: never;
				declare const voidValue: void;
				declare const anyValue: any;
				declare const unknownValue: unknown;

				const { alpha, beta } = { alpha: null, beta: undefined };
				const [firstNull, secondUndef] = [null, undefined];
				for (const item of [null, undefined]) { void item; }
				function acceptNullish(
					defUndef = undefined,
					defNull = null,
					optionalUndef?: undefined,
					optionalNull?: null,
				) {
					void [defUndef, defNull, optionalUndef, optionalNull];
				}

				class Holder {
					readonly progress = undefined;
					readonly missing = null;
					optionalNull?: null;
					accessor accessorNull = null;
					accessor accessorUndef = undefined;
					accessor num_count = 1;
					constructor(public ctorNull: null, public ctorUndef: undefined) {}
					get emptyGetter(): null { return null; }
					set emptySetter(paramValue: undefined) {}
				}

				interface Shape {
					propNull: null;
					propUndef?: undefined;
					propBoth: null | undefined;
				}

				const obj = {
					litNull: null,
					litUndef: undefined,
				};
				void [nothing, empty, bothNullish, neverValue, voidValue, anyValue, unknownValue, alpha, beta, firstNull, secondUndef, acceptNullish, Holder, obj];
			`,
			Options: disjointTypesOpts,
		},
		// Nullable / void unions, aliases, template literals, string mappings, reduced never-intersections,
		// and callable type parameters must all match their respective typed selectors (snake_case fails camelCase fallback).
		{
			Code: `
				type MyBool = true | false;
				type MyStr = 'a' | 'b';
				type MyNum = 1 | 2;
				type NeverObj = { str_kind: 'a' } & { str_kind: 'b' };

				declare const bool_a: boolean | null;
				declare const bool_b: boolean | undefined;
				declare const bool_c: true | null | undefined;
				declare const bool_d: boolean | void;
				declare const bool_e: MyBool | null;
				declare const bool_f: boolean | NeverObj;

				declare const str_a: 'a' | 'b' | null | undefined;
				declare const str_b: ` + "`prefix_${string}`" + ` | null;
				declare const str_c: Uppercase<string> | undefined;
				declare const str_d: string | void;
				declare const str_e: MyStr | null;

				declare const num_a: 1 | 2 | null | undefined;
				declare const num_b: number | void;
				declare const num_c: MyNum | null;

				declare const fn_a: (() => void) | null | undefined;
				declare const fn_b: (() => void) | void;
				function withFnGeneric<T extends () => void>(fn_callback: T) { return fn_callback; }

				declare const arr_a: number[] | null | undefined;
				declare const arr_b: readonly [string, number] | void;
				declare const arr_c: number[] | [string] | null;

				void [bool_a, bool_b, bool_c, bool_d, bool_e, bool_f, str_a, str_b, str_c, str_d, str_e, num_a, num_b, num_c, fn_a, fn_b, withFnGeneric, arr_a, arr_b, arr_c];
			`,
			Options: disjointTypesOpts,
		},
		// Enums, enum members, branded types, wrapper objects, constructors, array subclasses,
		// and non-callable type parameters must NOT match primitive/function/array selectors,
		// whereas mixed enum-literal | literal unions widen to string/number upstream.
		{
			Code: `
				enum StrEnum { first = 'a', second = 'b' }
				enum NumEnum { first = 1, second = 2 }
				enum ComputedEnum { first = Math.random() }
				const enum ConstEnum { first = 'a' }
				interface CustomArray extends Array<number> {}
				class SampleClass {}

				declare const enumStrValue: StrEnum;
				declare const enumStrMember: StrEnum.first;
				declare const enumNumValue: NumEnum;
				declare const enumNumMember: NumEnum.first;
				declare const computedEnumValue: ComputedEnum;
				declare const constEnumValue: ConstEnum;
				declare const brandedStr: string & { str_tag: 's' };
				declare const brandedNum: number & { str_tag: 'n' };
				declare const brandedBool: boolean & { str_tag: 'b' };
				declare const boxedBool: Boolean;
				declare const boxedStr: String;
				declare const boxedNum: Number;
				declare const functionCtor: Function;
				declare const constructable: new () => void;
				declare const classRef: typeof SampleClass;
				declare const customArr: CustomArray;
				declare const typedArr: Int32Array;
				declare const bigIntValue: 1n;
				function withGenerics<TB extends boolean, TS extends string, TN extends number, TA extends number[]>(
					paramBool: TB,
					paramStr: TS,
					paramNum: TN,
					paramArr: TA,
				) { return [paramBool, paramStr, paramNum, paramArr]; }

				// Mixed enum literal + non-enum literal widens to string / number upstream.
				declare const str_mixed_enum: StrEnum.first | 'c';
				declare const num_mixed_enum: NumEnum.first | 3;

				void [
					enumStrValue, enumStrMember, enumNumValue, enumNumMember, computedEnumValue, constEnumValue,
					brandedStr, brandedNum, brandedBool, boxedBool, boxedStr, boxedNum,
					functionCtor, constructable, classRef, customArr, typedArr, bigIntValue,
					withGenerics, str_mixed_enum, num_mixed_enum,
				];
			`,
			Options: disjointTypesOpts,
		},
		// Conditional-type substitution types in true branches match upstream's TypeToString semantics
		// while preserving negative controls (aliased boolean and literal base types).
		{
			Code: `
				type NeverObj = { str_k: 'a' } & { str_k: 'b' };
				type MyBool = true | false;

				type CondStr<T> = string extends T ? { str_prop: string } : never;
				type CondNum<T> = number extends T ? { num_prop: number } : never;
				type CondBool<T> = boolean extends T ? { bool_prop: boolean } : never;
				type CondStrNever<T> = string extends T ? { str_never_prop: string | NeverObj } : never;
				type CondSubNever<T> = (string | NeverObj) extends T ? { str_sub_never: string | NeverObj } : never;
				type CondTrueFalse<T> = (true | false) extends T ? { bool_tf_prop: true | false } : never;
				type CondAliasBool<T> = MyBool extends T ? { aliasBoolProp: MyBool } : never;
				type CondLiteral<T> = 'a' extends T ? { literalProp: 'a' } : never;
				type KeepAll = [CondStr<string>, CondNum<number>, CondBool<boolean>, CondStrNever<string>, CondSubNever<string>, CondTrueFalse<boolean>, CondAliasBool<boolean>, CondLiteral<'a'>];
			`,
			Options: disjointTypesOpts,
		},
		// Empty types: [] matches nothing for type-supporting selectors and falls through.
		{
			Code: `const camelName = true; const anotherName = 'hi';`,
			Options: []any{
				map[string]any{"selector": "variable", "types": []any{}, "format": []any{"UPPER_CASE"}},
				map[string]any{"selector": "variable", "format": []any{"camelCase"}},
			},
		},
	}, []rule_tester.InvalidTestCase{
		// Actual boolean still triggers missing prefix, while null/undefined do not.
		{
			Code: `
				const nothing = undefined;
				const empty = null;
				const ready = true;
				void [nothing, empty, ready];
			`,
			Options: []any{
				map[string]any{"selector": "variable", "types": []any{"boolean"}, "format": []any{"PascalCase"}, "prefix": []any{"is"}},
				map[string]any{"selector": "variable", "format": []any{"camelCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingAffix", Line: 4, Column: 11},
			},
		},
		// Destructuring, for-of loop, default/optional parameter, and nullable/void unions report missingAffix.
		{
			Code: `
				const { flag } = { flag: true };
				for (const active of [true, false]) { void active; }
				function checkParams(enabled = true, maybeFlag?: boolean) { void [enabled, maybeFlag]; }
				declare const badBool: boolean | void;
				declare const badStr: 'a' | 'b' | null;
				declare const badNum: 1 | 2 | undefined;
				declare const badFn: (() => void) | void;
				declare const badArr: readonly [number] | null;
				void [flag, checkParams, badBool, badStr, badNum, badFn, badArr];
			`,
			Options: disjointTypesOpts,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingAffix", Line: 2, Column: 13},
				{MessageId: "missingAffix", Line: 2, Column: 24},
				{MessageId: "missingAffix", Line: 3, Column: 16},
				{MessageId: "missingAffix", Line: 4, Column: 26},
				{MessageId: "missingAffix", Line: 4, Column: 42},
				{MessageId: "missingAffix", Line: 5, Column: 19},
				{MessageId: "missingAffix", Line: 6, Column: 19},
				{MessageId: "missingAffix", Line: 7, Column: 19},
				{MessageId: "missingAffix", Line: 8, Column: 19},
				{MessageId: "missingAffix", Line: 9, Column: 19},
			},
		},
		// Conditional-type substitution types report missingAffix when matching string/number/boolean.
		{
			Code: `
				type NeverObj = { str_k: 'a' } & { str_k: 'b' };
				type C1<T> = string extends T ? { badStr: string } : never;
				type C2<T> = number extends T ? { badNum: number } : never;
				type C3<T> = boolean extends T ? { badBool: boolean } : never;
				type C4<T> = string extends T ? { badStrNever: string | NeverObj } : never;
				type C5<T> = (string | NeverObj) extends T ? { badSubNever: string | NeverObj } : never;
				type C6<T> = (true | false) extends T ? { badTf: true | false } : never;
				type Keep = [C1<string>, C2<number>, C3<boolean>, C4<string>, C5<string>, C6<boolean>];
			`,
			Options: disjointTypesOpts,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingAffix", Line: 3, Column: 39},
				{MessageId: "missingAffix", Line: 4, Column: 39},
				{MessageId: "missingAffix", Line: 5, Column: 40},
				{MessageId: "missingAffix", Line: 6, Column: 39},
				{MessageId: "missingAffix", Line: 7, Column: 52},
				{MessageId: "missingAffix", Line: 8, Column: 47},
			},
		},
		// Group selector `variableLike` with `types: ["string"]` and with `types: []`:
		// ignores `types` for `function`, while applying it to `variable` and `parameter`.
		{
			Code: `
				const numVar = 1;
				const strVar = 'hello';
				function badFunc() {}
				void [numVar, strVar, badFunc];
			`,
			Options: []any{
				map[string]any{"selector": []any{"variableLike"}, "types": []any{"string"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 3, Column: 11},
				{MessageId: "doesNotMatchFormat", Line: 4, Column: 14},
			},
		},
		{
			Code: `
				const camelVar = true;
				function badFunc() {}
				void [camelVar, badFunc];
			`,
			Options: []any{
				map[string]any{"selector": []any{"variableLike"}, "types": []any{}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 3, Column: 14},
			},
		},
	})
}

func TestNamingConventionTypesStrictNullChecksOff(t *testing.T) {
	options := []any{
		map[string]any{"selector": []any{"variable", "parameter", "property"}, "types": []any{"boolean"}, "format": []any{"snake_case"}, "prefix": []any{"bool_"}},
		map[string]any{"selector": []any{"variable", "parameter", "property"}, "types": []any{"string"}, "format": []any{"snake_case"}, "prefix": []any{"str_"}},
		map[string]any{"selector": []any{"variable", "parameter", "property"}, "types": []any{"number"}, "format": []any{"snake_case"}, "prefix": []any{"num_"}},
		map[string]any{"selector": []any{"variable", "parameter", "property"}, "types": []any{"function"}, "format": []any{"snake_case"}, "prefix": []any{"fn_"}},
		map[string]any{"selector": []any{"variable", "parameter", "property"}, "types": []any{"array"}, "format": []any{"snake_case"}, "prefix": []any{"arr_"}},
		map[string]any{"selector": []any{"variable", "parameter", "property"}, "format": []any{"camelCase"}},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.unstrict.json", t, &NamingConventionRule, []rule_tester.ValidTestCase{
		{
			Code: `
				declare function each<T>(arr_cases: ReadonlyArray<T>): (name: string, fn: (value: T) => void) => void;
				each([null, undefined])('case', value => { void value; });

				const nothing = undefined;
				const empty = null;
				const explicitUndef: undefined = undefined;
				const explicitNull: null = null;
				declare const bothNullish: null | undefined;
				// Under strictNullChecks: false, GetNonNullableType is a no-op so boolean | void stays a union.
				declare const boolOrVoid: boolean | void;
				class Holder {
					readonly progress = undefined;
				}

				const bool_ready = true;
				declare const bool_maybe: boolean | null;
				declare const str_label: string | undefined;
				declare const num_count: number | null;
				declare const fn_callback: (() => void) | null;
				declare const arr_items: number[] | undefined;
				void [nothing, empty, explicitUndef, explicitNull, bothNullish, boolOrVoid, Holder, bool_ready, bool_maybe, str_label, num_count, fn_callback, arr_items];
			`,
			Options: options,
		},
	}, []rule_tester.InvalidTestCase{
		{
			Code: `
				const explicitNull: null = null;
				const ready = true;
				declare const maybeBool: boolean | null;
				declare const maybeStr: string | undefined;
				declare const maybeNum: number | null;
				declare const maybeFn: (() => void) | null;
				declare const maybeArr: number[] | undefined;
				void [explicitNull, ready, maybeBool, maybeStr, maybeNum, maybeFn, maybeArr];
			`,
			Options: options,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingAffix", Line: 3, Column: 11},
				{MessageId: "missingAffix", Line: 4, Column: 19},
				{MessageId: "missingAffix", Line: 5, Column: 19},
				{MessageId: "missingAffix", Line: 6, Column: 19},
				{MessageId: "missingAffix", Line: 7, Column: 19},
				{MessageId: "missingAffix", Line: 8, Column: 19},
			},
		},
	})
}

// TestNamingConventionAutoAccessorTypesDifference locks in that `autoAccessor`
// members enforce the `types` option (both via `autoAccessor` and via group
// selectors such as `accessor`), matching upstream's docs and JSON Schema.
// See "Differences from upstream" in naming_convention.md.
func TestNamingConventionAutoAccessorTypesDifference(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NamingConventionRule, []rule_tester.ValidTestCase{
		// Direct `autoAccessor` selector with `types: ["boolean"]`: non-boolean / null / undefined
		// auto-accessors skip the boolean rule and fall through to camelCase.
		{
			Code: `
				class AutoAccessorDirect {
					accessor isReady: boolean = true;
					accessor count: number = 1;
					accessor empty = null;
					accessor nothing = undefined;
				}
			`,
			Options: []any{
				map[string]any{"selector": "autoAccessor", "types": []any{"boolean"}, "format": []any{"PascalCase"}, "prefix": []any{"is"}},
				map[string]any{"selector": "autoAccessor", "format": []any{"camelCase"}},
			},
		},
		// Group `accessor` selector with `types: ["boolean"]`: both auto-accessors and classic
		// getters consistently skip non-boolean / null / undefined members.
		{
			Code: `
				class AccessorGroupValid {
					accessor Ready: boolean = true;
					accessor ready = undefined;
					accessor empty = null;
					accessor count: number = 1;
					get value() { return undefined; }
					get Active(): boolean { return true; }
				}
			`,
			Options: []any{
				map[string]any{"selector": "accessor", "types": []any{"boolean"}, "format": []any{"PascalCase"}},
			},
		},
		// Explicit empty `types: []` matches no auto-accessors (nor classic accessors),
		// whether configured via `autoAccessor` or `accessor`.
		{
			Code: `
				class AccessorEmptyTypes {
					accessor ready = true;
					accessor nothing = undefined;
					get value(): boolean { return true; }
				}
			`,
			Options: []any{
				map[string]any{"selector": "autoAccessor", "types": []any{}, "format": []any{"PascalCase"}},
				map[string]any{"selector": "accessor", "types": []any{}, "format": []any{"PascalCase"}},
			},
		},
	}, []rule_tester.InvalidTestCase{
		// Direct `autoAccessor` selector enforces `types: ["boolean"]` on boolean auto-accessors.
		{
			Code: `
				class AutoAccessorDirectInvalid {
					accessor enabled: boolean = true;
					accessor count: number = 1;
					accessor nothing = undefined;
				}
			`,
			Options: []any{
				map[string]any{"selector": "autoAccessor", "types": []any{"boolean"}, "format": []any{"PascalCase"}, "prefix": []any{"is"}},
				map[string]any{"selector": "autoAccessor", "format": []any{"camelCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingAffix", Line: 3, Column: 15},
			},
		},
		// Group `accessor` selector enforces `types: ["boolean"]` on both auto-accessors and classic accessors.
		{
			Code: `
				class AccessorGroupInvalid {
					accessor enabled: boolean = true;
					accessor ready = undefined;
					accessor count: number = 1;
					get active(): boolean { return true; }
					get value() { return undefined; }
				}
			`,
			Options: []any{
				map[string]any{"selector": "accessor", "types": []any{"boolean"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 3, Column: 15},
				{MessageId: "doesNotMatchFormat", Line: 6, Column: 10},
			},
		},
	})
}
