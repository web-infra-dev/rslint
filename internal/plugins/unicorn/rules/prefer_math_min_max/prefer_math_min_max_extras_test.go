package prefer_math_min_max_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_math_min_max"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/testutil"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestPreferMathMinMaxExtras(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// Non-ordering operators and mismatched operand spellings
		{FileName: "input.js", Code: `value === limit ? value : limit;`},
		{FileName: "input.js", Code: `value && limit ? value : limit;`},
		{FileName: "input.ts", Code: `((value > limit) as boolean) ? value : limit;`},
		{FileName: "input.js", Code: `obj["key"] < limit ? obj.key : limit;`},
		{FileName: "input.js", Code: `amount > 0 ? \u0061mount : 0;`},
		{FileName: "input.js", Code: `(obj?.key) < limit ? obj.key : limit;`},
		{FileName: "input.ts", Code: `function cap(source: number) { return (source satisfies number) > 0 ? source : 0; }`},

		// Explicit annotations, optional parameters, and boxed/casted types
		{FileName: "input.ts", Code: `function cap(n: Number) { return (n as Number) > 0 ? n : 0; }`},
		{FileName: "input.ts", Code: `function cap(n: number) { return (n as Number) > 0 ? n : 0; }`},
		{FileName: "input.ts", Code: `function cap(a: number, b: number) { return (a as any) > b ? a : b; }`},
		{FileName: "input.ts", Code: `function cap(a: number, b: number) { return (a as unknown) > b ? a : b; }`},
		{FileName: "input.ts", Code: `declare const value: unknown; declare const limit: number; (<(number)>value) < limit ? value : limit;`},
		{FileName: "input.ts", Code: `declare const a: unknown; declare const b: number; const v = (a as (number))! < b ? a : b;`},
		{FileName: "input.ts", Code: `function cap(value: (string)) { return value > 'a' ? value : 'a'; }`},
		{FileName: "input.ts", Code: `function cap(input?: number) { return input > 0 ? input : 0; }`},
		{FileName: "input.ts", Code: `function cap(input?: number) { const value = input && 0; return value > 0 ? value : 0; }`},
		{FileName: "input.ts", Code: `function cap(input?: string) { const value = input ?? 0; return value > 0 ? value : 0; }`},
		{FileName: "input.ts", Code: `function cap(input?: bigint) { const value = input ?? 0; return value > 0 ? value : 0; }`},
		{FileName: "input.ts", Code: `function cap(input?: number) { const value = input ?? undefined; return value > 0 ? value : 0; }`},
		{FileName: "input.ts", Code: `function cap(a?: number, b?: number) { const value = a ?? b; return value > 0 ? value : 0; }`},
		{FileName: "input.ts", Code: `function cap(flag: boolean) { const value = flag || 0; return value > 0 ? value : 0; }`},
		{FileName: "input.ts", Code: `function cap(text: string) { const value = text || 0; return value > 0 ? value : 0; }`},
		{FileName: "input.ts", Code: `function cap(input: number | string | undefined) { const value = input ?? 0; return value > 0 ? value : 0; }`},
		{FileName: "input.ts", Code: `function cap(input: undefined) { const value = input!; return value > 0 ? value : 0; }`},
		{FileName: "input.ts", Code: `function cap(input?: string) { const value = input!; return value > 0 ? value : 0; }`},
		{FileName: "input.ts", Code: `const value = "one"; try {} catch (value: unknown) { value > 0 ? value : 0; }`},
		{FileName: "input.ts", Code: `try {} catch ({value}: any) { value > limit ? value : limit; }`},

		// Optional chains, shadowed built-ins, and custom length/size properties
		{FileName: "input.ts", Code: `function cap(arr?: number[]) { return arr?.length > 0 ? arr?.length : 0; }`},
		{FileName: "input.ts", Code: `function cap(str?: string) { return str?.indexOf("a") > 0 ? str?.indexOf("a") : 0; }`},
		{FileName: "input.ts", Code: `function cap(obj: { length: string }) { return obj.length > 0 ? obj.length : 0; }`},
		{FileName: "input.ts", Code: `function cap(obj: { size: string }) { return obj.size > 0 ? obj.size : 0; }`},
		{FileName: "input.ts", Code: `export {}; const Math = { PI: "3" }; Math.PI > 0 ? Math.PI : 0;`},
		{FileName: "input.ts", Code: `export {}; function Number(x: string) { return x; } const v = Number("1"); v > 0 ? v : 0;`},
		{FileName: "input.ts", Code: `export {}; class Date { getTime() { return "noon"; } } const d = new Date(); d.getTime() > 0 ? d.getTime() : 0;`},
		{FileName: "input.ts", Code: `export {}; class Map { size = "big"; } const m = new Map(); m.size > 0 ? m.size : 0;`},
		{FileName: "input.ts", Code: `const a: unknown = b; const b: unknown = a; a > 0 ? a : 0;`},

		// Qualified JSDoc type names and dotted @param tags must not panic
		{FileName: "input.ts", Code: `/** @param {Intl.NumberFormat} input */ function cap(input) { const value = input ?? 0; return value > 0 ? value : 0; }`},
		{FileName: "input.js", Code: `/** @param {Intl.NumberFormat} input */ function cap(input) { const value = input ?? 0; return value > 0 ? value : 0; }`},
		{FileName: "input.ts", Code: `/** @param {() => number} opts.read */ function cap(opts, read) { const value = read(); return value > 0 ? value : 0; }`},

		// JavaScript JSDoc nullable/mixed, defaults, and BigInt edge cases
		{FileName: "input.js", Code: `/** @param {?number} value */ function cap(value) { return value > 0 ? value : 0; }`},
		{FileName: "input.js", Code: `/** @param {string} [input] */ function cap(input) { const value = input ?? 0; return value > 0 ? value : 0; }`},
		{FileName: "input.js", Code: `/** @param {?string} input */ function cap(input) { const value = input ?? 0; return value > 0 ? value : 0; }`},
		{FileName: "input.js", Code: `function pick({ value = "zero" }) { return value > 0 ? value : 0; }`},
		{FileName: "input.js", Code: `const limit = /foo/; limit > value ? limit : value;`},
		{FileName: "input.js", Code: `const v = BigInt.asUintN(64, raw); v > 0 ? v : 0;`},
		{FileName: "input.js", Code: `const v = flag ? BigInt(raw) : 0; v > 0 ? v : 0;`},
		{FileName: "input.js", Code: `const v = ({}) ?? 0; v > 0 ? v : 0;`},
		{FileName: "input.js", Code: `const v = input ?? "fallback"; v > 0 ? v : 0;`},
		{FileName: "input.js", Code: `const v = (a < b); v > 0 ? v : 0;`},
		{FileName: "input.js", Code: `const v = !flag; v > 0 ? v : 0;`},
		{FileName: "input.js", Code: `const v = typeof x; v > 0 ? v : 0;`},
		{FileName: "input.js", Code: `const v = delete obj.k; v > 0 ? v : 0;`},
		{FileName: "input.ts", Code: `const v = source satisfies bigint; v > 0 ? v : 0;`},
		{FileName: "input.ts", Code: `function pick<T extends number | bigint>(obj: { value: T }) { return obj.value > 0 ? obj.value : 0; }`},
	}

	disabledMath := minMaxCase("input.js", `height > 50 ? 50 : height;`, "min", 1, 1, 1, 26, "")
	disabledMath.Globals = map[string]any{"Math": "off"}
	invalid := []rule_tester.InvalidTestCase{
		// Nullish/logical fallback and non-null assertion narrowing to number
		minMaxCase("input.ts", `export function largest(input?: number) { const value = input ?? 0; return value > 0 ? value : 0; }`, "max", 1, 76, 1, 97,
			`export function largest(input?: number) { const value = input ?? 0; return Math.max(value, 0); }`),
		minMaxCase("input.ts", `export function largest(input?: number) { const value: number = input ?? 0; return value > 0 ? value : 0; }`, "max", 1, 84, 1, 105,
			`export function largest(input?: number) { const value: number = input ?? 0; return Math.max(value, 0); }`),
		minMaxCase("input.ts", `export function largest(input?: number) { return (input ?? 0) > 0 ? (input ?? 0) : 0; }`, "max", 1, 50, 1, 85,
			`export function largest(input?: number) { return Math.max(input ?? 0, 0); }`),
		minMaxCase("input.ts", `export function largest(input: number | null) { const value = input ?? 0; return value > 0 ? value : 0; }`, "max", 1, 82, 1, 103,
			`export function largest(input: number | null) { const value = input ?? 0; return Math.max(value, 0); }`),
		minMaxCase("input.ts", `export function largest(a?: number, b?: number) { const value = a ?? b ?? 0; return value > 0 ? value : 0; }`, "max", 1, 85, 1, 106,
			`export function largest(a?: number, b?: number) { const value = a ?? b ?? 0; return Math.max(value, 0); }`),
		minMaxCase("input.ts", `export function largest(input?: number) { const value = input || 0; return value > 0 ? value : 0; }`, "max", 1, 76, 1, 97,
			`export function largest(input?: number) { const value = input || 0; return Math.max(value, 0); }`),
		minMaxCase("input.ts", `export function largest(input?: number) { const value = input!; return value > 0 ? value : 0; }`, "max", 1, 72, 1, 93,
			`export function largest(input?: number) { const value = input!; return Math.max(value, 0); }`),
		minMaxCase("input.ts", `export function largest(input: undefined) { const value = input ?? 0; return value > 0 ? value : 0; }`, "max", 1, 78, 1, 99,
			`export function largest(input: undefined) { const value = input ?? 0; return Math.max(value, 0); }`),
		minMaxCase("input.ts", `export function discount(list: { orderFeeInfo?: { discountAmount?: number } }[]) { return list.reduce((max, item) => { const d = item.orderFeeInfo?.discountAmount ?? 0; return d > max ? d : max; }, 0); }`, "max", 1, 177, 1, 194,
			`export function discount(list: { orderFeeInfo?: { discountAmount?: number } }[]) { return list.reduce((max, item) => { const d = item.orderFeeInfo?.discountAmount ?? 0; return Math.max(d, max); }, 0); }`),
		minMaxCase("input.js", `/** @param {number} [input] */ function largest(input) { const value = input ?? 0; return value > 0 ? value : 0; }`, "max", 1, 91, 1, 112,
			`/** @param {number} [input] */ function largest(input) { const value = input ?? 0; return Math.max(value, 0); }`),
		minMaxCase("input.js", `/** @param {?number} input */ function largest(input) { const value = input ?? 0; return value > 0 ? value : 0; }`, "max", 1, 90, 1, 111,
			`/** @param {?number} input */ function largest(input) { const value = input ?? 0; return Math.max(value, 0); }`),
		minMaxCase("input.ts", `/** @param {number} opts.count
 * @param {number} limit */
function cap(opts, limit) { return limit > 0 ? limit : 0; }`, "max", 3, 36, 3, 57,
			`/** @param {number} opts.count
 * @param {number} limit */
function cap(opts, limit) { return Math.max(limit, 0); }`),
		minMaxCase("input.js", `/** @param {() => number} opts.read */ function cap(opts, read) { const value = read(); return value > 0 ? value : 0; }`, "max", 1, 96, 1, 117,
			`/** @param {() => number} opts.read */ function cap(opts, read) { const value = read(); return Math.max(value, 0); }`),

		// Known numeric expressions in TypeScript
		minMaxCase("input.ts", `function cap(x: unknown) { return +x > 0 ? +x : 0; }`, "max", 1, 35, 1, 50,
			`function cap(x: unknown) { return Math.max(+x, 0); }`),
		minMaxCase("input.ts", `function cap(x: number) { return (x >>> 0) > 0 ? (x >>> 0) : 0; }`, "max", 1, 34, 1, 63,
			`function cap(x: number) { return Math.max(x >>> 0, 0); }`),
		minMaxCase("input.ts", `function cap(arr: string[]) { return arr.length > 0 ? arr.length : 0; }`, "max", 1, 38, 1, 69,
			`function cap(arr: string[]) { return Math.max(arr.length, 0); }`),
		minMaxCase("input.ts", `function cap(m: Map<string, number>) { return m.size > 0 ? m.size : 0; }`, "max", 1, 47, 1, 70,
			`function cap(m: Map<string, number>) { return Math.max(m.size, 0); }`),
		minMaxCase("input.ts", `function cap(d: Date) { return d.getTime() > 0 ? d.getTime() : 0; }`, "max", 1, 32, 1, 65, ""),
		minMaxCase("input.ts", `function cap(s: string) { return s.indexOf("a") > 0 ? s.indexOf("a") : 0; }`, "max", 1, 34, 1, 73, ""),
		minMaxCase("input.ts", `function cap(arr: number[]) { return arr.push(1) > 0 ? arr.push(1) : 0; }`, "max", 1, 38, 1, 71, ""),
		minMaxCase("input.ts", `function cap(x: number) { return Math.floor(x) > 0 ? Math.floor(x) : 0; }`, "max", 1, 34, 1, 71, ""),
		minMaxCase("input.ts", `function cap(x: number) { return x > Math.PI ? Math.PI : x; }`, "min", 1, 34, 1, 59,
			`function cap(x: number) { return Math.min(x, Math.PI); }`),
		minMaxCase("input.ts", `function cap(x: number) { return x > Number.MAX_SAFE_INTEGER ? Number.MAX_SAFE_INTEGER : x; }`, "min", 1, 34, 1, 91,
			`function cap(x: number) { return Math.min(x, Number.MAX_SAFE_INTEGER); }`),
		minMaxCase("input.ts", `function cap(s: string) { return parseInt(s, 10) > 0 ? parseInt(s, 10) : 0; }`, "max", 1, 34, 1, 75, ""),
		minMaxCase("input.ts", `function cap() { return Date.now() > 0 ? Date.now() : 0; }`, "max", 1, 25, 1, 56, ""),
		minMaxCase("input.ts", `declare const source: { value: number }; const { value }: { value: number } = source; value < 0 ? value : 0;`, "min", 1, 87, 1, 108,
			`declare const source: { value: number }; const { value }: { value: number } = source; Math.min(value, 0);`),

		// Core syntax, spacing, and parenthesized type annotations
		minMaxCase("input.js", `value >= value ? value : value;`, "min", 1, 1, 1, 31, `Math.min(value, value);`),
		minMaxCase("input.js", `(obj?.size) <= limit ? obj?.size : limit;`, "min", 1, 1, 1, 41, `Math.min(obj?.size, limit);`),
		minMaxCase("input.js", `obj?.read() <= limit ? obj?.read() : limit;`, "min", 1, 1, 1, 43, ""),
		minMaxCase("input.ts", `class Box { #size = 1; min(limit: number) { return this.#size < limit ? this.#size : limit; } }`, "min", 1, 52, 1, 91,
			`class Box { #size = 1; min(limit: number) { return Math.min(this.#size, limit); } }`),
		minMaxCase("input.tsx", `const n: number = 1; const view = <span>🦄{n >= 0 ? n : 0}</span>;`, "max", 1, 44, 1, 58,
			`const n: number = 1; const view = <span>🦄{Math.max(n, 0)}</span>;`),
		minMaxCase("input.js", `function cap(height) { return (/** @type {number} */ (height)) > 50 ? 50 : height; }`, "min", 1, 31, 1, 82,
			`function cap(height) { return Math.min((/** @type {number} */ (height)), 50); }`),
		minMaxCase("input.js", `const value = "text"; function clamp(value) { return value < 0 ? 0 : value; }`, "max", 1, 54, 1, 75,
			`const value = "text"; function clamp(value) { return Math.max(value, 0); }`),
		minMaxCase("input.ts", `function pick({ value }: { value: number }, limit: number) { return value > limit ? value : limit; }`, "max", 1, 69, 1, 98,
			`function pick({ value }: { value: number }, limit: number) { return Math.max(value, limit); }`),
		minMaxCase("input.js", `for (const item of(+a > b ? +a : b)) use(item);`, "max", 1, 20, 1, 35,
			`for (const item of (Math.max(+a, b))) use(item);`),
		minMaxCase("input.ts", `declare const x: number; declare const y: number; const v = (x < y ? x : y)satisfies number;`, "min", 1, 62, 1, 75,
			`declare const x: number; declare const y: number; const v = (Math.min(x, y)) satisfies number;`),
		minMaxCase("input.ts", `function cap(value: ((number)), limit: number) { return value > limit ? value : limit; }`, "max", 1, 57, 1, 86,
			`function cap(value: ((number)), limit: number) { return Math.max(value, limit); }`),
		minMaxCase("input.ts", `declare const value: (number); value > 0 ? 0 : value;`, "min", 1, 32, 1, 53,
			`declare const value: (number); Math.min(value, 0);`),
		minMaxCase("input.ts", `function cap(value, limit: number) { return (<(number)>value) < limit ? value : limit; }`, "min", 1, 45, 1, 86,
			`function cap(value, limit: number) { return Math.min(<(number)>value, limit); }`),
		minMaxCase("input.ts", `function cap(a, b: number) { return (a as (number))! < b ? a : b; }`, "min", 1, 37, 1, 65,
			`function cap(a, b: number) { return Math.min((a as (number))!, b); }`),
		minMaxCase("input.ts", `/** @type {() => bigint} */
const read: { (): number } = () => 1;
const value = read();
value > 0 ? value : 0;`, "max", 4, 1, 4, 22,
			`/** @type {() => bigint} */
const read: { (): number } = () => 1;
const value = read();
Math.max(value, 0);`),
		minMaxCase("input.js", "const v = (obj[`a${index}`]) < limit ? obj[`a${index}`] : limit;", "min", 1, 11, 1, 64, ""),

		// Keep the diagnostic when the Math binding or repeated evaluation
		// would make the replacement unsafe.
		minMaxCase("input.js", `function cap(Math, height) { return height > 50 ? 50 : height; }`, "min", 1, 37, 1, 62, ""),
		disabledMath,
		minMaxCase("input.js", `const capped = (delete cache.key, height) > 50 ? 50 : (delete cache.key, height);`, "min", 1, 16, 1, 81, ""),
	}
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_math_min_max.PreferMathMinMaxRule, valid, invalid)
}

func TestPreferMathMinMaxSourceOnlyJSDoc(t *testing.T) {
	const code = `/** @type {function(): bigint} */
const readBig = source;
const first = readBig();
first > 0 ? first : 0;

/** @param {function(): bigint} read */
function cap(read) {
  const value = read();
  return value > 0 ? value : 0;
}

const zero = 0; /** @returns {bigint} */ function readInline() { return 1n; }
const inline = readInline();
inline > zero ? inline : zero;

/** @type {function(): bigint} */
let readMutable = source;
readMutable = () => 1;
const last = readMutable();
last > 0 ? last : 0;

/** @param {Intl.NumberFormat} formatter */
function formatValue(formatter) {
  const value = formatter ?? 0;
  return value > 0 ? value : 0;
}`
	sourceProgram, fileName := sourceOnlyMinMaxProgram(t, "jsdoc.js", code)
	target := prefer_math_min_max.PreferMathMinMaxRule
	var diagnostics []rule.RuleDiagnostic
	testutil.LintProgram(t, testutil.LintProgramOptions{
		Program: sourceProgram, Files: []string{fileName},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name: target.Name, Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners { return target.Run(ctx, nil) },
			}}
		},
		OnDiagnostic: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
	})
	if len(diagnostics) != 2 {
		t.Fatalf("got %d diagnostics, want two", len(diagnostics))
	}
	if text := code[diagnostics[0].Range.Pos():diagnostics[0].Range.End()]; text != "last > 0 ? last : 0" {
		t.Fatalf("reported %q, want the comparison using the reassigned callback", text)
	}
	if text := code[diagnostics[1].Range.Pos():diagnostics[1].Range.End()]; text != "value > 0 ? value : 0" {
		t.Fatalf("reported %q, want the qualified JSDoc fallback comparison", text)
	}
}

func TestPreferMathMinMaxEditDemand(t *testing.T) {
	// Exercise source-only TypeScript mode across EditDemand variants,
	// including known numbers, nullable fallbacks, non-simple operands,
	// and non-number/BigInt skips.
	const code = `type Wide = number | bigint;
declare function readWide(): Wide;
const wide = readWide();
wide > 0 ? wide : 0;
type Branded = bigint & { tag: true };
declare function readBranded(): Branded;
const branded = readBranded();
branded > 0 ? branded : 0;
function outer<T extends bigint, U extends T>(input: U) {
  function read(): T { return input; }
  const constrained = read();
  constrained > 0 ? constrained : 0;
}
function readIntersection(): bigint & unknown { return 1n; }
const intersection = readIntersection();
intersection > 0 ? intersection : 0;
function capFallback(input?: number) {
  const value = input ?? 0;
  return value > 0 ? value : 0;
}
function readNumber(): number { return 1; }
const num = readNumber();
num > 0 ? num : 0;
readNumber() > 0 ? readNumber() : 0;
function capBuiltin(arr: string[], m: Map<string, number>, d: Date) {
  const a = arr.length > 0 ? arr.length : 0;
  const b = m.size > 0 ? m.size : 0;
  const c = d.getTime() > 0 ? d.getTime() : 0;
  return a + b + c;
}
type Cycle = Cycle;
declare function readCycle(): Cycle;
const uncertain = readCycle();
uncertain > 0 ? uncertain : 0;
` + "String.raw`value` > 0 ? String.raw`value` : 0;"
	comparisons := []string{
		"value > 0 ? value : 0",
		"num > 0 ? num : 0",
		"readNumber() > 0 ? readNumber() : 0",
		"arr.length > 0 ? arr.length : 0",
		"m.size > 0 ? m.size : 0",
		"d.getTime() > 0 ? d.getTime() : 0",
	}
	replacements := []string{
		"Math.max(value, 0)",
		"Math.max(num, 0)",
		"",
		"Math.max(arr.length, 0)",
		"Math.max(m.size, 0)",
		"",
	}
	sourceProgram, fileName := sourceOnlyMinMaxProgram(t, "edit-demand.ts", code)
	target := prefer_math_min_max.PreferMathMinMaxRule
	results := make(map[rule.EditDemand][]rule.RuleDiagnostic)
	for _, demand := range []rule.EditDemand{rule.EditDemandAll, rule.EditDemandNone, rule.EditDemandAutofix, rule.EditDemandSuggestion} {
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program: sourceProgram, File: fileName,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name: target.Name, Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						if ctx.TypeChecker != nil {
							t.Fatal("expected a project-free file")
						}
						return target.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{Demand: demand, Report: func(d rule.RuleDiagnostic) {
				results[demand] = append(results[demand], d)
			}},
		})
		if len(results[demand]) != len(comparisons) {
			t.Fatalf("demand %d: got %d diagnostics, want %d", demand, len(results[demand]), len(comparisons))
		}
		for i, got := range results[demand] {
			if comparison := code[got.Range.Pos():got.Range.End()]; comparison != comparisons[i] {
				t.Errorf("demand %d: got comparison %q, want %q", demand, comparison, comparisons[i])
			}
			want := results[rule.EditDemandAll][i]
			if demand&rule.EditDemandSuggestion == 0 {
				want.Suggestions = nil
			}
			if got.FixesPtr != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("demand %d: unexpected diagnostic or edits at index %d", demand, i)
			}
		}
	}
	all := results[rule.EditDemandAll]
	for i, diagnostic := range all {
		replacement := replacements[i]
		if replacement == "" {
			if diagnostic.Suggestions != nil {
				t.Errorf("unexpected suggestion for %q", comparisons[i])
			}
			continue
		}
		if diagnostic.Suggestions == nil || len(*diagnostic.Suggestions) != 1 {
			t.Fatalf("expected one suggestion for %q", comparisons[i])
		}
		output, _, _ := engine.ApplyRuleFixes(code, *diagnostic.Suggestions)
		if want := strings.Replace(code, comparisons[i], replacement, 1); output != want {
			t.Errorf("suggestion for %q produced %q, want %q", comparisons[i], output, want)
		}
	}
}

func sourceOnlyMinMaxProgram(t *testing.T, name, code string) (*program.Program, string) {
	t.Helper()
	root := fixtures.GetRootDir()
	fileName := tspath.ResolvePath(root.Dir, name)
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{fileName: code})
	sourceProgram, err := program.NewFromRoots(program.RootOptions{
		RootFileNames: []string{fileName}, Host: hostfs.CreateCompilerHost(root.Dir, fs),
		CompilerOptions: program.SourceOnlyCompilerOptions(), SingleThreaded: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return sourceProgram, fileName
}
