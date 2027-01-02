// Additional scope, AST, mutation, safe-fix and edit-demand cases.
package explicit_length_check_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/explicit_length_check"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestExplicitLengthCheckExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &explicit_length_check.ExplicitLengthCheckRule, []rule_tester.ValidTestCase{
		// Other unknown properties must not hide a known non-collection value.
		{Code: "const box = {length: -1, other: unknown}; if (box.length) {}", FileName: "case.js"},
		{Code: "const box = {other: unknown, [\"size\"]: -1}; if (box.size) {}", FileName: "case.js"},
		{Code: "const length = -1; const box = {other: unknown, length}; if (box.length) {}", FileName: "case.js"},
		{Code: "const box = {length: 2, length: -1, other: unknown}; if (box.length) {}", FileName: "case.js"},
		{Code: "const box = {...unknown, length: -1}; if (box.length) {}", FileName: "case.js"},
		{Code: "if (({length: -1, other: unknown}).length) {}", FileName: "case.js"},

		// Local object writes/escapes are deliberately not evaluated by this rule.
		{Code: "const box = {length: 2}; if (box.length) {} box.length = -1;", FileName: "case.js"},
		{Code: "const box = {length: 2}; const alias = box; alias.length = -1; if (box.length) {}", FileName: "case.js"},
		{Code: "const box = {length: {size: 2}}; box.length.size = -1; if (box.length) {}", FileName: "case.js"},
		{Code: "const box = {length: 2}; delete (box.length as number); if (box.length) {}", FileName: "case.ts"},

		// Unicorn folds constant receiver keys when recognizing shape/non-zero guards.
		{Code: `if (groups["a" + "b"].width && groups.ab.length) {}`, FileName: "case.js"},
		{Code: `if (groups[1 + 1].size && groups[2].size > 0) {}`, FileName: "case.js"},

		{Code: "if (foo?.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "if (foo?.bar.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "if (foo[\"length\"]) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "class Box { #length = 0; check() { if (this.#length) {} } }", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "class Box { check() { if ((this).length) {} } }", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Tsx: true, Code: "const x = <foo.length />;", FileName: "case.tsx", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "interface Box extends foo.length {}", FileName: "case.ts", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "type T = typeof foo.length;", FileName: "case.ts", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "if (Boolean?.(foo.length)) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "if (Boolean(...foo.length)) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "function f(Boolean) { if ((Boolean)(foo.length)) {} }", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "if (foo.length as number) {}", FileName: "case.ts", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "if ((foo.length satisfies number)) {}", FileName: "case.ts", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "if (foo.length! >= 1) {}", FileName: "case.ts", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const n = foo.length ?? bar.length;", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "if (foo.length === 0n) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "if (foo.length === -0) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "if (foo.length === ZERO) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "if (box.width && !box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "if (box.length && box.depth) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "if (boxes[0].width && boxes[\"0\"].length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "if ((box.length > 0 && ready) && box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "if (({length: -1}).length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "let box = {length: -1}; if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: 9007199254740992}; if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {size: 1n}; if (box.size) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {size: undefined}; if (box.size) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {}; if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; box.length++; if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; box.length += 2; if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; delete box.length; if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; Object.defineProperty(box, \"length\", {get() {return 2}}); if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; Object.defineProperty(box, \"height\", {value: 2}); if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; Object.defineProperties(box, {height: {value: 2}}); if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; Object.assign(box, {[key]: 2}); if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; Object.assign(box, {...values}); if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; let n = 2; box.length = n; if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; for (box.length of []) {} if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; for (box.length of [1, \"x\"]) {} if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; [box.length = 2] = []; if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; ({length: box.length} = {[key]: 2}); if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; class A { static { box.length = 2; } } if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: 2}; class A { get field() { box.length = \"x\"; } } if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},

		// Calls and property writes make a local object's initial value unreliable.
		// Tagged templates use Tag in tsgo, including when checking receiver uses.
		{Code: "const box = {length: -1}; box.length`x`; if (box.length) {}", FileName: "case.js"},
		{Code: "const box = {size: -1}; (box.size)`x`; if (box.size) {}", FileName: "case.js"},
		{Code: "const box = {length: -1}; if (box.length) {} box.length = 2; if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; consume(box); if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; Object.defineProperties(box, {length: {value: 2}}); if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; const n = 2; box.length = n; if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; const values = [1, 2]; for (box.length of values) {} if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; ({a: [box.length]} = {a: [2]}); if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; do {box.length = 2;} while (false); if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: "const box = {length: -1}; try {} finally {box.length = 2;} if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		// Plain object literals fail closed on getters, dynamic values, and call-mutated keys.
		{Code: "const box = {get length() { return -1; }}; if (box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: `const model = { get size() { return -1; } }; const box = { size: model.size }; if (box.size) {}`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: `function setKey(c) { c.key = "size"; } const config = { key: "other" }; setKey(config); const box = { size: 2, [config.key]: -1 }; if (box.size) {}`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: `const escaped = { size: 2 }; globalThis.ref = escaped; const panel = { ...escaped }; if (panel.size) {}`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: `const escaped = { size: 2 }; function leak() { return escaped; } const panel = { ...escaped }; if (panel.size) {}`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: `const box = { size: 2, get other() { this.size = -1; return 0; } }; void box.other; if (box.size) {}`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: `const box = { get other() { this.size = -1; return 0; }, size: 2 }; void box.other; if (box.size) {}`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: `const escaped = { size: 2 }; globalThis.ref = escaped; const mid = { size: escaped.size }; const panel = { size: mid.size }; if (panel.size) {}`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: `const escaped = { key: "other" }; globalThis.ref = escaped; const mid = { key: escaped.key }; const panel = { size: 2, [mid.key]: -1 }; if (panel.size) {}`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		// Call-escaped non-object-literal receivers initialized with non-cardinality values stay skipped.
		{Code: `const panel = Object.freeze({ size: -1 }); const selected = []; if (panel.size) selected.push(panel);`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: `const settings = { panel: { size: -1 } }; const selected = []; if (settings.panel.size) selected.push(settings);`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: `const panels = [{ size: -1 }]; const selected = []; if (panels[0].size) selected.push(panels);`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		{Code: `declare function computeSize(prefix: string): number; const config = { prefix: "item-" }; const box = { size: computeSize(config.prefix) }; if (box.size) {}`, FileName: "case.ts", LanguageOptions: rule.LanguageOptions{SourceType: "module"}},
		// Disabling built-in globals must also disable their static values.
		{Code: "const foo = {length: NaN}; if (foo.length) {}", FileName: "case.js", Globals: map[string]any{"NaN": "off"}},
		{Code: "const foo = {length: Infinity}; if (foo.length) {}", FileName: "case.js", Globals: map[string]any{"Infinity": "off"}},
		{Code: "const foo = {length: Number.isNaN(NaN) ? 2 : -1}; if (foo.length) {}", FileName: "case.js", Globals: map[string]any{"NaN": "off"}},
		{Code: "const foo = {length: Number.isFinite(Infinity) ? -1 : 2}; if (foo.length) {}", FileName: "case.js", Globals: map[string]any{"Infinity": "off"}},
		// Non-boolean, comparison-between-lengths, already-explicit, and optional-chain fast-path cases.
		{Code: "if ((a.length) === (0)) {}", FileName: "case.js"},
		{Code: "if (a.length === b.length) {}", FileName: "case.js"},
		{Code: "if (a.length > b.length) {}", FileName: "case.js"},
		{Code: "if (a?.length === 0) {}", FileName: "case.js"},
		{Code: "const x = a.length || b.length;", FileName: "case.js"},
		{Code: "const x = cond ? a.length : b.length;", FileName: "case.js"},
		{Code: "const x = +a.length;", FileName: "case.js"},
		{Code: "foo(a.length);", FileName: "case.js"},
		{Code: "for (let i = 0; i < a.length; i++) {}", FileName: "case.js"},
		{Code: "const x = a.length - 1;", FileName: "case.js"},
	}, []rule_tester.InvalidTestCase{
		// Nested parens, logical OR/AND, double negation, negated comparisons, and Boolean(...).
		{Code: "if ((((a.length)))) {}", FileName: "case.js", Output: []string{"if ((((a.length > 0)))) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 8, EndLine: 1, EndColumn: 16}}},
		{Code: "if (((!(a.length)))) {}", FileName: "case.js", Output: []string{"if (((a.length === 0))) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 1, Column: 7, EndLine: 1, EndColumn: 18}}},
		{Code: "if ((a.length) == (0)) {}", FileName: "case.js", Output: []string{"if (a.length === 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 22}}},
		{Code: "if ((0) === (a.length)) {}", FileName: "case.js", Output: []string{"if (a.length === 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 23}}},
		{Code: "if (a.length || b.length) {}", FileName: "case.js", Output: []string{"if (a.length > 0 || b.length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 13}, {MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 17, EndLine: 1, EndColumn: 25}}},
		{Code: "const ok = !!a.length;", FileName: "case.js", Output: []string{"const ok = a.length > 0;"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 12, EndLine: 1, EndColumn: 22}}},
		{Code: "const empty = !!!a.length;", FileName: "case.js", Output: []string{"const empty = a.length === 0;"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 1, Column: 15, EndLine: 1, EndColumn: 26}}},
		{Code: "const ok = Boolean(a.length);", FileName: "case.js", Output: []string{"const ok = a.length > 0;"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 12, EndLine: 1, EndColumn: 29}}},
		{Code: "if (!(a.length > 0)) {}", FileName: "case.js", Output: []string{"if (a.length === 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 20}}},
		{Code: "if (Boolean(a.length === 0)) {}", FileName: "case.js", Output: []string{"if (a.length === 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 28}}},
		// Keep the diagnostic without an edit when replacing a wrapper would erase a comment.
		{Code: "if (items.length /* keep */ !== 0) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 34}}},
		{Code: "if (Boolean(/* keep */ items.length)) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 37}}},
		{Code: "if (! // keep\nitems.length) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 1, Column: 5, EndLine: 2, EndColumn: 13}}},
		{Code: "if (0 /* keep */ != items.length) {}", FileName: "case.js", Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 33}}},
		{Code: "/* before */ if (items.length) {} // after", FileName: "case.js", Output: []string{"/* before */ if (items.length > 0) {} // after"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 18, EndLine: 1, EndColumn: 30}}},

		// Reading an object without passing on its value does not make it escape.
		{Code: "const box = {length: 2}; typeof box; if (box.length) {}", FileName: "case.js", Output: []string{"const box = {length: 2}; typeof box; if (box.length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 42, EndLine: 1, EndColumn: 52}}},
		{Code: "const box = {length: 2}; typeof (box as object); if (box.length) {}", FileName: "case.ts", Output: []string{"const box = {length: 2}; typeof (box as object); if (box.length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 54, EndLine: 1, EndColumn: 64}}},
		{Code: "const box = {length: 2}; void box; !box; Boolean(box); box; if (box && box.length) {}", FileName: "case.js", Output: []string{"const box = {length: 2}; void box; !box; Boolean(box); box; if (box && box.length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 72, EndLine: 1, EndColumn: 82}}},

		// The final selected property wins, including computed names.
		{Code: "const box = {length: -1, length: 2, other: unknown}; if (box.length) {}", FileName: "case.js", Output: []string{"const box = {length: -1, length: 2, other: unknown}; if (box.length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 58, EndLine: 1, EndColumn: 68}}},
		{Code: "const key = \"length\"; const box = {length: -1, [key]: 2, other: unknown}; if (box.length) {}", FileName: "case.js", Output: []string{"const key = \"length\"; const box = {length: -1, [key]: 2, other: unknown}; if (box.length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 79, EndLine: 1, EndColumn: 89}}},

		// Runtime wrappers and type-only references do not turn reads into escapes.
		{Code: "const box = {length: 2}; if ((box as {length: number}).length) {}", FileName: "case.ts", Output: []string{"const box = {length: 2}; if ((box as {length: number}).length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 30, EndLine: 1, EndColumn: 62}}},
		{Code: "const box = {length: 2}; type T = typeof box; if (box.length) {}", FileName: "case.ts", Output: []string{"const box = {length: 2}; type T = typeof box; if (box.length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 51, EndLine: 1, EndColumn: 61}}},
		// Preserve grouping and statement boundaries, including safer fixes than upstream.
		{Code: "const x = 1 + !items.length;", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"const x = 1 + (items.length === 0);"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 1, Column: 15, EndLine: 1, EndColumn: 28}}},
		{Code: "const x = Boolean(items.length) + 1;", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"const x = (items.length > 0) + 1;"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 11, EndLine: 1, EndColumn: 32}}},
		{Code: "const x = 1 === !items.length;", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"const x = 1 === (items.length === 0);"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 1, Column: 17, EndLine: 1, EndColumn: 30}}},
		{Code: "const x = Boolean(items.length).valueOf();", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"const x = (items.length > 0).valueOf();"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 11, EndLine: 1, EndColumn: 32}}},
		{Code: "const x = Boolean(items.length)[key];", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"const x = (items.length > 0)[key];"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 11, EndLine: 1, EndColumn: 32}}},
		{Code: "const x = +Boolean(items.length);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"const x = +(items.length > 0);"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 12, EndLine: 1, EndColumn: 33}}},
		{Code: "async function f(){return await Boolean(items.length);}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"async function f(){return await (items.length > 0);}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 33, EndLine: 1, EndColumn: 54}}},
		{Code: "const x = Boolean(items.length)();", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"const x = (items.length > 0)();"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 11, EndLine: 1, EndColumn: 32}}},
		{Code: "const x = new (Boolean(items.length))();", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"const x = new (items.length > 0)();"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 16, EndLine: 1, EndColumn: 37}}},
		{Code: "const x = Boolean(items.length)`x`;", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"const x = (items.length > 0)`x`;"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 11, EndLine: 1, EndColumn: 32}}},
		{Code: "const x = Boolean(items.length)!;", FileName: "case.ts", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"const x = (items.length > 0)!;"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 11, EndLine: 1, EndColumn: 32}}},
		{Code: "const x = <boolean>Boolean(items.length);", FileName: "case.ts", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"const x = <boolean>(items.length > 0);"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 20, EndLine: 1, EndColumn: 41}}},
		{Code: "const x = items.length > 0 > 1;", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Options: []any{map[string]any{"non-zero": "not-equal"}}, Output: []string{"const x = (items.length !== 0) > 1;"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length !== 0` when checking length is not zero.", Line: 1, Column: 11, EndLine: 1, EndColumn: 27}}},
		{Code: "foo()\n![].length", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"foo()\n;[].length === 0"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 2, Column: 1, EndLine: 2, EndColumn: 11}}},
		{Code: "foo()\n!({length:1}).length", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"foo()\n;({length:1}).length === 0"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 2, Column: 1, EndLine: 2, EndColumn: 21}}},
		{Code: "foo()\n!`x`.length", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"foo()\n;`x`.length === 0"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 2, Column: 1, EndLine: 2, EndColumn: 12}}},
		{Code: "foo();\n![].length", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"foo();\n[].length === 0"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 2, Column: 1, EndLine: 2, EndColumn: 11}}},
		{Code: "if (ready) ![].length;", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"if (ready) [].length === 0;"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 1, Column: 12, EndLine: 1, EndColumn: 22}}},
		{Code: "function f(){return !\n[].length;}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"function f(){return [].length === 0;}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 1, Column: 21, EndLine: 2, EndColumn: 10}}},
		{Code: "if (Boolean(items.length)) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"if (items.length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 26}}},
		{Code: "consume(Boolean(items.length));", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"consume(items.length > 0);"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 9, EndLine: 1, EndColumn: 30}}},
		{Code: "consume(object[Boolean(items.length)]);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"consume(object[items.length > 0]);"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 16, EndLine: 1, EndColumn: 37}}},
		{Code: "const x = Boolean(items.length) && ready;", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"const x = items.length > 0 && ready;"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 11, EndLine: 1, EndColumn: 32}}},
		{Code: "const x = (1 + Boolean(items.length));", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"const x = (1 + (items.length > 0));"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 16, EndLine: 1, EndColumn: 37}}},
		{Code: "const x = 1 + (Boolean(items.length));", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"const x = 1 + (items.length > 0);"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 16, EndLine: 1, EndColumn: 37}}},
		{Code: "const box = {length: -1, size: 2}; if (box.length) {} if (box.size) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"const box = {length: -1, size: 2}; if (box.length) {} if (box.size > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.size > 0` when checking size is not zero.", Line: 1, Column: 59, EndLine: 1, EndColumn: 67}}},

		// Built-in globals fold to known cardinalities when enabled.
		{Code: "const foo = {length: Number.isNaN(NaN) ? 2 : -1}; if (foo.length) {}", FileName: "case.js", Output: []string{"const foo = {length: Number.isNaN(NaN) ? 2 : -1}; if (foo.length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 55, EndLine: 1, EndColumn: 65}}},
		{Code: "const foo = {length: Number.isFinite(Infinity) ? -1 : 2}; if (foo.length) {}", FileName: "case.js", Output: []string{"const foo = {length: Number.isFinite(Infinity) ? -1 : 2}; if (foo.length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 63, EndLine: 1, EndColumn: 73}}},

		{Code: "if (box.width || box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"if (box.width || box.length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 18, EndLine: 1, EndColumn: 28}}},
		{Code: "if (box?.width && box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"if (box?.width && box.length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 19, EndLine: 1, EndColumn: 29}}},
		{Code: "if (box[\"width\"] && box.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"if (box[\"width\"] && box.length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 21, EndLine: 1, EndColumn: 31}}},
		{Code: "if (box.length && (box.length !== 0 || ready)) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"if (box.length > 0 && (box.length > 0 || ready)) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 15}, {MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 20, EndLine: 1, EndColumn: 36}}},
		{Code: "if (box.length && Boolean?.(box.length > 0)) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"if (box.length > 0 && Boolean?.(box.length > 0)) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 15}}},
		{Code: "function f(Boolean) { return box.length && Boolean(box.length > 0); }", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 30, EndLine: 1, EndColumn: 40, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "function f(Boolean) { return box.length > 0 && Boolean(box.length > 0); }"}}}}},
		{Code: "if (getBox().width && getBox().length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"if (getBox().width && getBox().length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 23, EndLine: 1, EndColumn: 38}}},
		{Code: "if (getBox().length && getBox().length > 0) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"if (getBox().length > 0 && getBox().length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 20}}},
		{Code: "\"😀\";\nif (\n  !items /* keep */.length\n) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"\"😀\";\nif (\n  items /* keep */.length === 0\n) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 3, Column: 3, EndLine: 3, EndColumn: 27}}},
		{Code: "if (!/* removed upstream */(items.length)) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 42}}},
		{Code: "if ((items.length) >= (0x1)) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"if (items.length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 28}}},
		{Code: "if (items.length == 0x0) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"if (items.length === 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 24}}},
		{Code: "if (1e0 <= items.size) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"if (items.size > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.size > 0` when checking size is not zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 22}}},
		{Code: "if ((items.length)) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Options: []any{map[string]any{}}, Output: []string{"if ((items.length > 0)) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 6, EndLine: 1, EndColumn: 18}}},
		{Code: "if (items.length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Options: []any{map[string]any{"non-zero": "greater-than"}}, Output: []string{"if (items.length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 17}}},
		{Code: "const n = items.size && ready;", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Options: []any{map[string]any{"non-zero": "not-equal"}}, Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.size !== 0` when checking size is not zero.", Line: 1, Column: 11, EndLine: 1, EndColumn: 21, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const n = items.size !== 0 && ready;"}}}}},
		{Code: "const n = !Boolean(!Boolean(items.size));", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"const n = items.size > 0;"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.size > 0` when checking size is not zero.", Line: 1, Column: 11, EndLine: 1, EndColumn: 41}}},
		{Code: "const n = void (!items.length);", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"const n = void (items.length === 0);"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 1, Column: 17, EndLine: 1, EndColumn: 30}}},
		{Code: "async function f() { return await (!items.length); }", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"async function f() { return await (items.length === 0); }"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 1, Column: 36, EndLine: 1, EndColumn: 49}}},
		{Code: "if ((!items.length) === true) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 1, Column: 6, EndLine: 1, EndColumn: 19}}},
		{Code: "const n = !items.length + 1;", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 1, Column: 11, EndLine: 1, EndColumn: 24}}},
		{Code: "const n = 1 + !items.length;", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"const n = 1 + (items.length === 0);"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "zero", Message: "Use `.length === 0` when checking length is zero.", Line: 1, Column: 15, EndLine: 1, EndColumn: 28}}},
		{Code: "if ((items as string[]).length) {}", FileName: "case.ts", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"if ((items as string[]).length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 31}}},
		{Code: "if (items!.length) {}", FileName: "case.ts", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"if (items!.length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 18}}},
		{Code: "if (/** @type {number} */ (items.length)) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"if (/** @type {number} */ (items.length > 0)) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 28, EndLine: 1, EndColumn: 40}}},
		{Code: "if (/** @type {unknown[]} */ (items).length) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{"if (/** @type {unknown[]} */ (items).length > 0) {}"}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 30, EndLine: 1, EndColumn: 44}}},
		{Code: "if (Boolean(/** @type {number} */ (items.length))) {}", FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 5, EndLine: 1, EndColumn: 50}}},
		{Tsx: true, Code: "const view = <div>{items.length && <span />}</div>;", FileName: "case.tsx", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 20, EndLine: 1, EndColumn: 32, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "suggestion", Output: "const view = <div>{items.length > 0 && <span />}</div>;"}}}}},
		{Code: `const box = { length: 2, other: unknown }; if (box.length) {}`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{`const box = { length: 2, other: unknown }; if (box.length > 0) {}`}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 48, EndLine: 1, EndColumn: 58}}},
		{Code: `const box = { size: -1, ...Object.freeze({ size: 2 }) }; if (box.size) {}`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{`const box = { size: -1, ...Object.freeze({ size: 2 }) }; if (box.size > 0) {}`}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.size > 0` when checking size is not zero.", Line: 1, Column: 62, EndLine: 1, EndColumn: 70}}},
		{Code: `const config = { mode: "dark" }; if (getItems(config.mode).length) {}`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{`const config = { mode: "dark" }; if (getItems(config.mode).length > 0) {}`}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 38, EndLine: 1, EndColumn: 66}}},
		{Code: `const keys = { users: "users" }; if (store[keys.users].length) {}`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{`const keys = { users: "users" }; if (store[keys.users].length > 0) {}`}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 38, EndLine: 1, EndColumn: 62}}},
		{Code: `function getItems(x) { return x.items; } const params = { items: [1, 2] }; const config = { params }; if (getItems(config.params).length) {}`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{`function getItems(x) { return x.items; } const params = { items: [1, 2] }; const config = { params }; if (getItems(config.params).length > 0) {}`}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 107, EndLine: 1, EndColumn: 137}}},
		{Code: `const panel = Object.freeze({ size: 2 }); const selected = []; if (panel.size) selected.push(panel);`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{`const panel = Object.freeze({ size: 2 }); const selected = []; if (panel.size > 0) selected.push(panel);`}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.size > 0` when checking size is not zero.", Line: 1, Column: 68, EndLine: 1, EndColumn: 78}}},
		{Code: `const items = [1, 2]; const selected = []; if (items.length) selected.push(items);`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{`const items = [1, 2]; const selected = []; if (items.length > 0) selected.push(items);`}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.length > 0` when checking length is not zero.", Line: 1, Column: 48, EndLine: 1, EndColumn: 60}}},
		{Code: `const set = new Set([1]); const selected = []; if (set.size) selected.push(set);`, FileName: "case.js", LanguageOptions: rule.LanguageOptions{SourceType: "module"}, Output: []string{`const set = new Set([1]); const selected = []; if (set.size > 0) selected.push(set);`}, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "non-zero", Message: "Use `.size > 0` when checking size is not zero.", Line: 1, Column: 52, EndLine: 1, EndColumn: 60}}},
	})
}

func TestExplicitLengthCheckArtifactsFollowDemand(t *testing.T) {
	for _, testCase := range []struct {
		source, output string
		options        []any
		suggestions    []struct{ messageID, description, output string }
	}{
		{source: "if (items.length) {}", output: "if (items.length > 0) {}"},
		{source: "const x = Boolean(items.length).valueOf();", output: "const x = (items.length > 0).valueOf();"},
		{source: "foo()\n![].length", output: "foo()\n;[].length === 0"},
		{source: "const x = !items.size;", output: "const x = items.size === 0;"},
		{source: "if (items.size) {}", output: "if (items.size !== 0) {}", options: []any{map[string]any{"non-zero": "not-equal"}}},
		{source: "const x = items.length && render();", output: "const x = items.length && render();", suggestions: []struct{ messageID, description, output string }{{"suggestion", "Replace `.length` with `.length > 0`.", "const x = items.length > 0 && render();"}}},
		{source: "const x = items.size && render();", output: "const x = items.size && render();", options: []any{map[string]any{"non-zero": "not-equal"}}, suggestions: []struct{ messageID, description, output string }{{"suggestion", "Replace `.size` with `.size !== 0`.", "const x = items.size !== 0 && render();"}}},
		{source: "if (!items.length > 0) {}", output: "if (!items.length > 0) {}"},
		{source: "if (items.length /* keep */ !== 0) {}", output: "if (items.length /* keep */ !== 0) {}"},
		{source: "if (Boolean(/* keep */ items.length)) {}", output: "if (Boolean(/* keep */ items.length)) {}"},
	} {
		t.Run(testCase.source, func(t *testing.T) {
			helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
			program, sourceFile, err := helper.CreateTestProgram(testCase.source, "edit-demand.js", "tsconfig.json")
			if err != nil {
				t.Fatal(err)
			}
			diagnostics := make(map[rule.EditDemand]rule.RuleDiagnostic, 4)
			for _, demand := range []rule.EditDemand{rule.EditDemandNone, rule.EditDemandAutofix, rule.EditDemandSuggestion, rule.EditDemandAll} {
				var got []rule.RuleDiagnostic
				engine.LintSingleFile(engine.LintSingleFileOptions{
					Program: lintprogram.NewFromCompiler(program), File: sourceFile.FileName().AsString(),
					GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{{Name: explicit_length_check.ExplicitLengthCheckRule.Name, Severity: rule.SeverityError,
							Run: func(ctx rule.RuleContext) rule.RuleListeners {
								return explicit_length_check.ExplicitLengthCheckRule.Run(ctx, testCase.options)
							},
						}}
					},
					Consumer: rule.DiagnosticConsumer{Demand: demand, Report: func(d rule.RuleDiagnostic) { got = append(got, d) }},
				})
				if len(got) != 1 {
					t.Fatalf("demand %d: got %d diagnostics", demand, len(got))
				}
				diagnostics[demand] = got[0]
			}
			baseline := diagnostics[rule.EditDemandNone]
			all := diagnostics[rule.EditDemandAll]
			for demand, diagnostic := range diagnostics {
				if diagnostic.Range != baseline.Range || !reflect.DeepEqual(diagnostic.Message, baseline.Message) || diagnostic.Severity != baseline.Severity {
					t.Errorf("demand %d changed diagnostic identity", demand)
				}
				wantFix := testCase.output != testCase.source && (demand == rule.EditDemandAutofix || demand == rule.EditDemandAll)
				if (diagnostic.FixesPtr != nil) != wantFix {
					t.Errorf("demand %d: unexpected autofix artifacts", demand)
				}
				if wantFix && !reflect.DeepEqual(diagnostic.FixesPtr, all.FixesPtr) {
					t.Errorf("demand %d changed autofix artifacts", demand)
				}
				expectedOutput := testCase.source
				if wantFix {
					expectedOutput = testCase.output
				}
				output, _, fixed := engine.ApplyRuleFixes(testCase.source, []rule.RuleDiagnostic{diagnostic})
				if output != expectedOutput || fixed != wantFix {
					t.Errorf("demand %d: unexpected autofix %q", demand, output)
				}
				wantSuggestions := len(testCase.suggestions) > 0 && (demand == rule.EditDemandSuggestion || demand == rule.EditDemandAll)
				if !wantSuggestions {
					if diagnostic.Suggestions != nil {
						t.Errorf("demand %d produced suggestions without demand", demand)
					}
					continue
				}
				if diagnostic.Suggestions == nil || len(*diagnostic.Suggestions) != len(testCase.suggestions) || !reflect.DeepEqual(diagnostic.Suggestions, all.Suggestions) {
					t.Fatalf("demand %d: inconsistent suggestions", demand)
				}
				for index, expected := range testCase.suggestions {
					suggestion := (*diagnostic.Suggestions)[index]
					if suggestion.Message.Id != expected.messageID || suggestion.Message.Description != expected.description {
						t.Errorf("demand %d: wrong suggestion message", demand)
					}
					output, _, fixed := engine.ApplyRuleFixes(testCase.source, (*diagnostic.Suggestions)[index:index+1])
					if !fixed || output != expected.output {
						t.Errorf("demand %d: unexpected suggestion %q", demand, output)
					}
				}
			}
		})
	}
}

func TestExplicitLengthCheckCrossFile(t *testing.T) {
	root := fixtures.GetRootDir()
	fileA := tspath.ResolvePath(root.Dir, "cross_len_a.ts")
	fileB := tspath.ResolvePath(root.Dir, "cross_len_b.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{
		fileA: `namespace Game { export interface Map { size: number } }
namespace Model { export interface Array { length: number } }
class GoodMap extends Map<string, number> {}
class BadMap extends Map<string, number> { get size() { return -1; } }
const state = { length: -1 };
const mutated = { length: 1 };
mutated.length = -1;
const getter = { get length() { return -1; } };
const foreignPingPong = localObj;
const defaults = { size: -1 };
const settings = { panel: { size: -1 }, items: [1, 2], tags: new Set([1]) };
const foreignPanel = settings.panel;
const panels = [{ size: -1 }];
const sizes = [-1];
let delta = 1;
let mutNeg = -1;
let foreignKey = "size";
let foreignColor = "blue";
const foreignPalette = { color: "blue" };
let foreignSize = -1;
declare function make<T>(): T;
const game: { map: Game.Map } = { map: { size: -1 } };
const model: { array: Model.Array } = { array: { length: -1 } };
const goodMap = new GoodMap();
const badMap = new BadMap();
const pickedSet: Pick<Set<number>, "size"> = make();
const mappedNeg: { [K in keyof Set<number>]: -1 } = make();
const arrayLike: ArrayLike<number> = make();
const roSetLike: ReadonlySetLike<number> = make();
const setOrObj: Set<number> | { size: number } = make();
const arrWithUserLen: number[] & { length: number } = Object.assign([1], { length: -1 });
const anyVal: any = make();
const unknownVal: unknown = make();
const nullishVal: null | undefined = null;
const neverVal: never = undefined as never;
const domItems = document.querySelectorAll("li");
const domCollection = document.getElementsByTagName("li");
const strOrArr: string | number[] = Math.random() > 0.5 ? "abc" : [1, 2];
const roArr: ReadonlyArray<number> = [1, 2];
const roSet: ReadonlySet<number> = new Set([1]);
const roMap: ReadonlyMap<string, number> = new Map([["a", 1]]);
const typedArr = new Int32Array(2);
const blob = new Blob(["a"]);
const searchParams = new URLSearchParams("a=1");
const nullableArr: number[] | null = Math.random() > 0.5 ? [1] : null;
const arr = [1, 2];
const str = "abc";
const set = new Set([1]);
declare const ext: { length: number };
declare const ambientNum: number;
`,
		fileB: `declare const unknownKey: string;
declare const unknownParam: Record<string, number>;
declare function mutate(obj: { size: number }): void;
const alias = state;
const localObj = { length: 1 };
const localWithMutNeg = { length: mutNeg };
const localPanel = settings.panel;
const style = { color: "blue" };
const localNeg = { size: -1 };
const badLocalWithUnknown = { size: -1, other: unknownKey };
const mutatedLocal = { size: 2 };
mutatedLocal.size = -1;
const escaped = { size: 2 };
mutate(escaped);
const escaped2 = { size: 2 };
(globalThis as any).ref = escaped2;
const safeLocalOverride = { size: 2 };
const getterSpreadObj = { get other() { this.size = -1; return 0; }, size: 2 };
const spreadPanel = { ...settings.panel };
const trailingStyleSpread = { ...defaults, ...style };
const trailingLiteralSpread = { size: defaults.size, ...{ color: "blue" } };
const localNegSpread = { size: 2, ...localNeg };
const spreadBadLocal = { ...badLocalWithUnknown };
const condNegSpread = { size: 2, ...(true ? { size: -1 } : {}) };
const frozenNegSpread = { size: 2, ...Object.freeze({ size: -1 }) };
const negPlusUnknownSpread = { size: -1, ...unknownParam };
const escapedSpread = { ...escaped };
const escapedOverCardSpread = { size: 2, ...escaped };
const escapedProto = { __proto__: escaped };
const escapedFreezeSpread = { size: -1, ...Object.freeze(escaped) };
const escapedCondSpread = { size: -1, ...(true ? escaped : {}) };
const escapedGlobalSpread = { ...escaped2 };
const escapedPlusFrozenColor = { ...escaped, ...Object.freeze({ color: "blue" }) };
const escapedProtoPlusFrozenColor = { __proto__: escaped, ...Object.freeze({ color: "blue" }) };
const localNegForOverride = { size: -1 };
const frozenPosOverrides = Object.freeze({ size: 2 });
const frozenNegOverrides = Object.freeze({ size: -2 });
const localNegPlusFrozenNeg = { ...localNegForOverride, ...frozenNegOverrides };
const localNegPlusFrozenPos = { ...localNegForOverride, ...frozenPosOverrides };
const localNegProtoPlusFrozenPos = { __proto__: { size: -1 }, ...frozenPosOverrides };
const siblingPalette = { color: "blue" };
const localDefaultsWithPalette = { size: 2, palette: siblingPalette };
const panelFromDefaultsSize = { size: localDefaultsWithPalette.size };
const defaultsWithEscapedSize = { size: escaped.size, other: 1 };
const panelFromEscapedDefaultsSize = { size: defaultsWithEscapedSize.size };
const negPalette = { size: -1 };
const defaultsWithNegPalette = { palette: negPalette };
const panelFromNestedPaletteSize = { size: defaultsWithNegPalette.palette.size };
const mutatedKeySource = { size: 2 };
mutatedKeySource.size = -1;
const defaultsForKeyLookup = { size: mutatedKeySource.size };
const sizeKeyName = "size";
const panelFromMutatedKeyLookup = { size: defaultsForKeyLookup[sizeKeyName] };
let selectedPanel: any = null;
const unrelatedKeyObj = { a: 1 };
const defaultsWithKeySibling = { size: 2, key: unrelatedKeyObj };
const key = "size";
const panelFromKeySibling = { size: defaultsWithKeySibling[key] };
const defaultsForDynKey = { size: mutatedKeySource.size, other: 2 };
const panelFromDynKey = { size: defaultsForDynKey[unknownKey] };
const defaultsWithForeignSibling = { size: 2, palette: foreignPalette };
const panelFromForeignSiblingDot = { size: defaultsWithForeignSibling.size };
const panelFromForeignSiblingKey = { size: defaultsWithForeignSibling[key] };
const defaultsNegWithForeignSibling = { size: -1, palette: foreignPalette };
const panelFromNegWithForeignSibling = { size: defaultsNegWithForeignSibling.size };
const defaultsWithForeignSize = { size: foreignSize, palette: foreignPalette };
const panelFromForeignSizeProp = { size: defaultsWithForeignSize.size };
const defaultsWithForeignSpread = { size: 2, ...defaults };
const panelFromForeignSpreadProp = { size: defaultsWithForeignSpread.size };
const defaultsWithForeignComputed = { size: 2, [foreignKey]: -1 };
const panelFromForeignComputedProp = { size: defaultsWithForeignComputed.size };
const panelFromForeignKeyIndex = { size: defaultsWithForeignSibling[foreignKey] };
const twoHopForeignD1 = { size: foreignSize };
const twoHopForeignD2 = { size: twoHopForeignD1.size };
const panelTwoHopForeign = { size: twoHopForeignD2.size };
const twoHopLocalNegD1 = { size: -1, other: unknownKey };
const twoHopLocalNegD2 = { size: twoHopLocalNegD1.size };
const panelTwoHopLocalNeg = { size: twoHopLocalNegD2.size };
const mutatedOverCardSpread = { size: 2, ...mutatedLocal };
const mutatedOnlySpread = { ...mutatedLocal };
const foreignPlusMutatedSpread = { ...defaults, ...mutatedLocal };
const foreignPlusNegInlineSpread = { ...defaults, ...{ size: -1 } };
const getterMutatedSpread = { ...getterSpreadObj };
const foreignPlusUnknownKey = { ...defaults, [unknownKey]: 1 };
const foreignPlusForeignKey = { ...defaults, [foreignKey]: 1 };
const cardPlusForeignKey = { size: 2, [foreignKey]: -1 };
const foreignColorSpread = { size: 2, ...{ color: foreignColor } };
const frozenPosSpread = { size: -1, ...Object.freeze({ size: 2 }) };
const condPosSpread = { size: -1, ...(true ? { size: 2 } : {}) };
const localPos = { size: 2 };
const localPosSpread = { size: -1, ...localPos };
const localPosWithUnknown = { size: 2, other: unknownKey };
const localPosUnknownSpread = { size: -1, ...localPosWithUnknown };
const spreadOverriddenSafeLocal = { ...defaults, ...safeLocalOverride };
const spreadOverriddenNested = { ...defaults, ...{ ...{ size: 2 } } };
const spreadOverriddenLiteral = { ...defaults, ...{ size: 2 } };
const spreadOverriddenDirect = { ...defaults, size: 2 };
const cyclicA: any = cyclicB;
const cyclicB: any = cyclicA;
const cyclicSpreadBox = { size: 2, ...cyclicA };
const boxProp = { size: defaults.size };
const boxIndex = { length: sizes[0] };
const boxUnary = { length: -delta };
const indirectSize = defaults.size;
const boxIndirect = { size: indirectSize };
const boxAmbient = { size: ambientNum };
let ran = false;
if (state.length) ran = true;
if (alias.length) ran = true;
if (mutated.length) ran = true;
if (getter.length) ran = true;
if (foreignPingPong.length) ran = true;
if (localWithMutNeg.length) ran = true;
if (({ length: mutNeg }).length) ran = true;
if (settings.panel.size) ran = true;
if (foreignPanel.size) ran = true;
if (localPanel.size) ran = true;
if (panels[0].size) ran = true;
if (spreadPanel.size) ran = true;
if (trailingStyleSpread.size) ran = true;
if (trailingLiteralSpread.size) ran = true;
if (localNegSpread.size) ran = true;
if (spreadBadLocal.size) ran = true;
if (condNegSpread.size) ran = true;
if (frozenNegSpread.size) ran = true;
if (negPlusUnknownSpread.size) ran = true;
if (escapedSpread.size) ran = true;
if (escapedOverCardSpread.size) ran = true;
if (escapedProto.size) ran = true;
if (escapedFreezeSpread.size) ran = true;
if (escapedCondSpread.size) ran = true;
if (escapedGlobalSpread.size) ran = true;
if (escapedPlusFrozenColor.size) ran = true;
if (escapedProtoPlusFrozenColor.size) ran = true;
if (localNegPlusFrozenNeg.size) ran = true;
if (panelFromEscapedDefaultsSize.size) ran = true;
if (panelFromNestedPaletteSize.size) ran = true;
if (panelFromMutatedKeyLookup.size) selectedPanel = { ...panelFromMutatedKeyLookup };
void selectedPanel;
if (panelFromDynKey.size) ran = true;
if (panelFromNegWithForeignSibling.size) ran = true;
if (panelFromForeignSizeProp.size) ran = true;
if (panelFromForeignSpreadProp.size) ran = true;
if (panelFromForeignComputedProp.size) ran = true;
if (panelFromForeignKeyIndex.size) ran = true;
if (panelTwoHopForeign.size) ran = true;
if (panelTwoHopLocalNeg.size) ran = true;
if (mutatedOverCardSpread.size) ran = true;
if (mutatedOnlySpread.size) ran = true;
if (foreignPlusMutatedSpread.size) ran = true;
if (foreignPlusNegInlineSpread.size) ran = true;
if (getterMutatedSpread.size) ran = true;
if (getterSpreadObj.size) ran = true;
if (foreignPlusUnknownKey.size) ran = true;
if (foreignPlusForeignKey.size) ran = true;
if (cardPlusForeignKey.size) ran = true;
if (game.map.size) ran = true;
if (model.array.length) ran = true;
if (badMap.size) ran = true;
if (pickedSet.size) ran = true;
if (mappedNeg.size) ran = true;
if (arrayLike.length) ran = true;
if (roSetLike.size) ran = true;
if (setOrObj.size) ran = true;
if (arrWithUserLen.length) ran = true;
if (anyVal.length) ran = true;
if (unknownVal.length) ran = true;
if (nullishVal.length) ran = true;
if (neverVal.length) ran = true;
if (boxProp.size) ran = true;
if (boxIndex.length) ran = true;
if (boxUnary.length) ran = true;
if (boxIndirect.size) ran = true;
if (foreignColorSpread.size) ran = true;
if (frozenPosSpread.size) ran = true;
if (condPosSpread.size) ran = true;
if (localPosSpread.size) ran = true;
if (localPosUnknownSpread.size) ran = true;
if (localNegPlusFrozenPos.size) ran = true;
if (localNegProtoPlusFrozenPos.size) ran = true;
if (panelFromDefaultsSize.size) ran = true;
if (panelFromKeySibling.size) ran = true;
if (panelFromForeignSiblingDot.size) ran = true;
if (panelFromForeignSiblingKey.size) ran = true;
if (spreadOverriddenSafeLocal.size) ran = true;
if (spreadOverriddenNested.size) ran = true;
if (spreadOverriddenLiteral.size) ran = true;
if (spreadOverriddenDirect.size) ran = true;
if (cyclicSpreadBox.size) ran = true;
if (boxAmbient.size) ran = true;
function checkParam(param: number) {
  const localBox = { size: param };
  if (localBox.size) ran = true;
}
function checkGenerics<T extends NodeListOf<Element>, U extends T, V extends T, W extends { items: T }>(
  single: T,
  diamond: U | V,
  indexed: W["items"],
) {
  if ((Math.random() > 0.5 ? domItems : single).length) ran = true;
  if ((Math.random() > 0.5 ? domItems : diamond).length) ran = true;
  if ((Math.random() > 0.5 ? domItems : indexed).length) ran = true;
}
function checkArgs() {
  const args: IArguments = arguments;
  if ((Math.random() > 0.5 ? domItems : args).length) ran = true;
}
void [checkParam, checkGenerics, checkArgs];
if (goodMap.size) ran = true;
if (domItems.length) ran = true;
if (domCollection.length) ran = true;
if (strOrArr.length) ran = true;
if (roArr.length) ran = true;
if (roSet.size) ran = true;
if (roMap.size) ran = true;
if (typedArr.length) ran = true;
if (blob.size) ran = true;
if (searchParams.size) ran = true;
if (nullableArr.length) ran = true;
if (settings.items.length) ran = true;
if (settings.tags.size) ran = true;
if (arr.length) ran = true;
if (str.length) ran = true;
if (set.size) ran = true;
if (ext.length) ran = true;
`,
	})
	tsProgram, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", hostfs.CreateCompilerHost(root.Dir, fs))
	if err != nil {
		t.Fatal(err)
	}
	prog := lintprogram.NewFromCompiler(tsProgram)
	sourceB := prog.GetSourceFile(fileB).Text()

	var diagnostics []rule.RuleDiagnostic
	engine.LintSingleFile(engine.LintSingleFileOptions{
		Program: prog,
		File:    fileB,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     explicit_length_check.ExplicitLengthCheckRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return explicit_length_check.ExplicitLengthCheckRule.Run(ctx, nil)
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAll,
			Report: func(d rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, d)
			},
		},
	})

	wantLines := []string{
		`if (frozenPosSpread.size) ran = true;`,
		`if (condPosSpread.size) ran = true;`,
		`if (localNegProtoPlusFrozenPos.size) ran = true;`,
		`if (spreadOverriddenDirect.size) ran = true;`,
		`  if ((Math.random() > 0.5 ? domItems : single).length) ran = true;`,
		`  if ((Math.random() > 0.5 ? domItems : diamond).length) ran = true;`,
		`  if ((Math.random() > 0.5 ? domItems : indexed).length) ran = true;`,
		`  if ((Math.random() > 0.5 ? domItems : args).length) ran = true;`,
		`if (goodMap.size) ran = true;`,
		`if (domItems.length) ran = true;`,
		`if (domCollection.length) ran = true;`,
		`if (strOrArr.length) ran = true;`,
		`if (roArr.length) ran = true;`,
		`if (roSet.size) ran = true;`,
		`if (roMap.size) ran = true;`,
		`if (typedArr.length) ran = true;`,
		`if (blob.size) ran = true;`,
		`if (searchParams.size) ran = true;`,
		`if (nullableArr.length) ran = true;`,
		`if (settings.items.length) ran = true;`,
		`if (settings.tags.size) ran = true;`,
		`if (arr.length) ran = true;`,
		`if (str.length) ran = true;`,
		`if (set.size) ran = true;`,
		`if (ext.length) ran = true;`,
	}
	if len(diagnostics) != len(wantLines) {
		t.Fatalf("got %d diagnostics, want %d: %+v", len(diagnostics), len(wantLines), diagnostics)
	}
	for i, d := range diagnostics {
		lineStart := strings.LastIndex(sourceB[:d.Range.Pos()], "\n") + 1
		lineEnd := strings.Index(sourceB[lineStart:], "\n")
		if lineEnd < 0 {
			lineEnd = len(sourceB) - lineStart
		}
		gotLine := sourceB[lineStart : lineStart+lineEnd]
		if gotLine != wantLines[i] {
			t.Fatalf("diagnostic %d on line %q, want %q", i, gotLine, wantLines[i])
		}
	}

	t.Run("strictNullChecks false rejects optional default-lib length", func(t *testing.T) {
		nonStrictConfig := tspath.ResolvePath(root.Dir, "tsconfig.non-strict.json")
		nonStrictA := tspath.ResolvePath(root.Dir, "non_strict_a.ts")
		nonStrictB := tspath.ResolvePath(root.Dir, "non_strict_b.ts")
		nonStrictFS := hostfs.NewOverlayVFS(root.FS, map[string]string{
			nonStrictConfig: `{"compilerOptions":{"target":"esnext","lib":["esnext","DOM"],"strictNullChecks":false}}`,
			nonStrictA:      `declare function make<T>(): T; const css: CSSNumericType = make();`,
			nonStrictB:      `let ran = false; if (css.length) ran = true;`,
		})
		nonStrictProg, err := hostfs.CreateProgram(true, nonStrictFS, root.Dir, "tsconfig.non-strict.json", hostfs.CreateCompilerHost(root.Dir, nonStrictFS))
		if err != nil {
			t.Fatal(err)
		}
		var nonStrictDiags []rule.RuleDiagnostic
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program: lintprogram.NewFromCompiler(nonStrictProg),
			File:    nonStrictB,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     explicit_length_check.ExplicitLengthCheckRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return explicit_length_check.ExplicitLengthCheckRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandAll,
				Report: func(d rule.RuleDiagnostic) {
					nonStrictDiags = append(nonStrictDiags, d)
				},
			},
		})
		if len(nonStrictDiags) != 0 {
			t.Fatalf("got %d diagnostics for optional CSSNumericType.length under strictNullChecks:false, want 0: %+v", len(nonStrictDiags), nonStrictDiags)
		}
	})

	t.Run("cross-file __proto__ in allowJs", func(t *testing.T) {
		jsConfig := tspath.ResolvePath(root.Dir, "tsconfig.allowjs.json")
		jsA := tspath.ResolvePath(root.Dir, "proto_a.js")
		jsB := tspath.ResolvePath(root.Dir, "proto_b.js")
		jsFS := hostfs.NewOverlayVFS(root.FS, map[string]string{
			jsConfig: `{"compilerOptions":{"target":"esnext","allowJs":true,"checkJs":false}}`,
			jsA: `const defaults = { size: -1 };
const palette = { color: "blue" };`,
			jsB: `const panel = { __proto__: defaults };
const nestedProto = { __proto__: { __proto__: defaults } };
const stringProto = { "__proto__": defaults };
const protoWithUnknownKey = { __proto__: defaults, [unknownKey]: 1 };
const inlineNegProto = { __proto__: { size: -1, other: unknownVal } };
const nullProto = { __proto__: null };
const protoSpreadSource = { __proto__: defaults };
const computedProtoUndefined = { ['__proto__']: defaults };
const computedProtoSpread = { ['__proto__']: defaults, ...unknownObj };
const spreadOfProtoVar = { size: 2, ...protoSpreadSource };
const protoOwnWins = { __proto__: defaults, size: 2 };
const protoSpreadWins = { __proto__: defaults, ...{ size: 2 } };
const ownBeforeProto = { size: 2, __proto__: defaults };
const nullProtoWithSize = { __proto__: null, size: 2 };
const nullProtoUndefined = { __proto__: null, other: unknownVal };
const nullProtoSpread = { __proto__: null, ...unknownObj };
const numProtoUndefined = { __proto__: 1, other: unknownVal };
const numProtoSpread = { __proto__: 1, ...unknownObj };
const strProtoUndefined = { __proto__: "str", other: unknownVal };
const strProtoSpread = { __proto__: "str", ...unknownObj };
const spreadProtoBefore = { ...{ __proto__: defaults }, size: 2 };
const spreadProtoAfter = { size: 2, ...{ __proto__: defaults } };
const jsDefaults = { size: 2, palette };
const jsKey = "size";
const jsPanelDot = { size: jsDefaults.size };
const jsPanelKey = { size: jsDefaults[jsKey] };
const jsNegDefaults = { size: -1, palette };
const jsNegSize = jsNegDefaults.size;
const jsPanelFromAlias = { size: jsNegSize };
const jsPosDefaults = { size: 2, palette };
const jsPanelNegUnary = { size: -jsPosDefaults.size };
const jsSettings = { panel: { size: -1 }, palette };
const jsPanelSpreadNeg = { ...jsSettings.panel };
const jsPanelSpreadOverride = { ...jsSettings.panel, size: 2 };
const jsPanelSpreadTrailingUnknown = { ...jsSettings.panel, other: unknownVal };
function getItems(x) { return x.items; }
const localParams = { items: [1, 2] };
const configWithForeignSibling = { params: localParams, palette };
const foreignParams = { items: palette };
const configWithForeignParams = { params: foreignParams };
let selected = null;
let ran = false;
if (panel.size) ran = true;
if (nestedProto.size) ran = true;
if (stringProto.size) ran = true;
if (protoWithUnknownKey.size) ran = true;
if (inlineNegProto.size) ran = true;
if (nullProto.size) ran = true;
if (computedProtoUndefined.size) ran = true;
if (nullProtoUndefined.size) ran = true;
if (numProtoUndefined.size) ran = true;
if (strProtoUndefined.size) ran = true;
if (protoSpreadSource.size) ran = true;
if (jsPanelFromAlias.size) selected = { ...jsPanelFromAlias };
if (jsPanelNegUnary.size) selected = { ...jsPanelNegUnary };
if (jsPanelSpreadNeg.size) selected = { ...jsPanelSpreadNeg };
if (jsPanelSpreadTrailingUnknown.size) selected = { ...jsPanelSpreadTrailingUnknown };
if (getItems(configWithForeignParams.params).length) ran = true;
void selected;
if (computedProtoSpread.size) ran = true;
if (spreadOfProtoVar.size) ran = true;
if (protoOwnWins.size) ran = true;
if (protoSpreadWins.size) ran = true;
if (ownBeforeProto.size) ran = true;
if (nullProtoWithSize.size) ran = true;
if (nullProtoSpread.size) ran = true;
if (numProtoSpread.size) ran = true;
if (strProtoSpread.size) ran = true;
if (spreadProtoBefore.size) ran = true;
if (spreadProtoAfter.size) ran = true;
if (jsPanelDot.size) ran = true;
if (jsPanelKey.size) ran = true;
if (jsPanelSpreadOverride.size) selected = { ...jsPanelSpreadOverride };
if (getItems(configWithForeignSibling.params).length) ran = true;
`,
		})
		jsProg, err := hostfs.CreateProgram(true, jsFS, root.Dir, "tsconfig.allowjs.json", hostfs.CreateCompilerHost(root.Dir, jsFS))
		if err != nil {
			t.Fatal(err)
		}
		progJS := lintprogram.NewFromCompiler(jsProg)
		sourceJSB := progJS.GetSourceFile(jsB).Text()
		var jsDiags []rule.RuleDiagnostic
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program: progJS,
			File:    jsB,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     explicit_length_check.ExplicitLengthCheckRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return explicit_length_check.ExplicitLengthCheckRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandAll,
				Report: func(d rule.RuleDiagnostic) {
					jsDiags = append(jsDiags, d)
				},
			},
		})
		wantJSLines := []string{
			`if (protoOwnWins.size) ran = true;`,
			`if (ownBeforeProto.size) ran = true;`,
			`if (nullProtoWithSize.size) ran = true;`,
			`if (spreadProtoBefore.size) ran = true;`,
		}
		if len(jsDiags) != len(wantJSLines) {
			t.Fatalf("got %d diagnostics for cross-file __proto__, want %d: %+v", len(jsDiags), len(wantJSLines), jsDiags)
		}
		for i, d := range jsDiags {
			lineStart := strings.LastIndex(sourceJSB[:d.Range.Pos()], "\n") + 1
			lineEnd := strings.Index(sourceJSB[lineStart:], "\n")
			if lineEnd < 0 {
				lineEnd = len(sourceJSB) - lineStart
			}
			gotLine := sourceJSB[lineStart : lineStart+lineEnd]
			if gotLine != wantJSLines[i] {
				t.Fatalf("diagnostic %d on line %q, want %q", i, gotLine, wantJSLines[i])
			}
		}
	})
}
