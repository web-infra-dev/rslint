package prefer_event_target_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_event_target"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestPreferEventTargetExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&prefer_event_target.PreferEventTargetRule,
		[]rule_tester.ValidTestCase{
			// Files without any EventEmitter identifier hit the fast pre-filter.
			{Code: `const x = 1; class Foo extends Bar {} new Baz();`, FileName: "file.js"},

			// Parentheses and JS JSDoc casts around require / await import / member access.
			{Code: `const {EventEmitter} = (require("eventemitter3")); new EventEmitter();`, FileName: "file.js"},
			{Code: `const {EventEmitter} = (require)("eventemitter3"); new EventEmitter();`, FileName: "file.js"},
			{Code: `const {EventEmitter} = require(("eventemitter3")); new EventEmitter();`, FileName: "file.js"},
			{Code: `const {EventEmitter} = /** @type {any} */ (require("eventemitter3")); new EventEmitter();`, FileName: "file.js"},
			{Code: `const {EventEmitter} = /** @satisfies {any} */ (require("eventemitter3")); new EventEmitter();`, FileName: "file.js"},
			{Code: `const EventEmitter = (require("eventemitter3")).EventEmitter; new EventEmitter();`, FileName: "file.js"},
			{Code: `const EventEmitter = (require("eventemitter3").EventEmitter); new EventEmitter();`, FileName: "file.js"},
			{Code: `const EventEmitter = (require)("eventemitter3").EventEmitter; new EventEmitter();`, FileName: "file.js"},
			{Code: `const EventEmitter = ((await import("eventemitter3"))).EventEmitter; new EventEmitter();`, FileName: "file.js"},
			{Code: `const {EventEmitter} = (await import("eventemitter3")); new EventEmitter();`, FileName: "file.js"},
			{Code: `const {EventEmitter} = await import(("eventemitter3")); new EventEmitter();`, FileName: "file.js"},
			{Code: `const {EventEmitter} = await import("eventemitter3", { with: { type: "json" } }); new EventEmitter();`, FileName: "file.js"},
			{Code: `async function f() { const {EventEmitter} = await (import("eventemitter3")); new EventEmitter(); }`, FileName: "file.js"},
			{Code: `async function f() { const EventEmitter = (await (import("eventemitter3"))).EventEmitter; new EventEmitter(); }`, FileName: "file.js"},
			{Code: `export {}; const {EventEmitter} = await (import("eventemitter3")); new EventEmitter();`, FileName: "file.js"},
			{Code: `const {EventEmitter} = await (import("eventemitter3")); new EventEmitter(); export {};`, FileName: "file.js"},
			{Code: `export {}; const EventEmitter = (await (import("eventemitter3"))).EventEmitter; new EventEmitter();`, FileName: "file.js"},
			{Code: "export {};\nconst {EventEmitter} = await\n  import(\"eventemitter3\");\nnew EventEmitter();", FileName: "file.js"},
			{Code: "async function f() {\n  const {EventEmitter} = await\n    import(\"eventemitter3\");\n  new EventEmitter();\n}", FileName: "file.js"},
			{Code: `const {EventEmitter} = await (import("eventemitter3")); new EventEmitter();`, FileName: "file.mjs"},
			{Code: "const {EventEmitter} = await\n  import(\"eventemitter3\");\nnew EventEmitter();", FileName: "file.mjs"},
			{Code: `const {EventEmitter} = require("eventemitter3"); new (EventEmitter);`, FileName: "file.js"},
			{Code: `const {EventEmitter} = require("eventemitter3"); class Foo extends (EventEmitter) {}`, FileName: "file.js"},

			// Import and destructuring variations from ignored packages.
			{Code: `import * as EventEmitter from "eventemitter3"; new EventEmitter();`, FileName: "file.js"},
			{Code: `import EventEmitter, { Other } from "eventemitter3"; new EventEmitter();`, FileName: "file.js"},
			{Code: `import { Foo as EventEmitter } from "@angular/core"; new EventEmitter();`, FileName: "file.js"},
			{Code: `import { "Foo" as EventEmitter } from "@angular/core"; class Foo extends EventEmitter {}`, FileName: "file.js"},
			{Code: "import { EventEmitter } from \"eventemitter\\u{33}\"; new EventEmitter();", FileName: "file.js"},
			{Code: `const {EventEmitter: EventEmitter} = require("eventemitter3"); new EventEmitter();`, FileName: "file.js"},
			{Code: `const {a, EventEmitter} = require("eventemitter3"); new EventEmitter();`, FileName: "file.js"},
			{Code: `const x = 1, {EventEmitter} = require("eventemitter3"); new EventEmitter();`, FileName: "file.js"},
			{Code: `const x = 1, EventEmitter = require("eventemitter3").EventEmitter; new EventEmitter();`, FileName: "file.js"},
			{Code: `export const {EventEmitter} = require("eventemitter3"); new EventEmitter();`, FileName: "file.js"},
			{Code: `export const EventEmitter = require("eventemitter3").EventEmitter; new EventEmitter();`, FileName: "file.js"},
			{Code: `const {EventEmitter} = require("eventemitter3"); export {EventEmitter}; new EventEmitter();`, FileName: "file.js"},
			{Code: `for (const {EventEmitter} = require("eventemitter3"); ;) { new EventEmitter(); }`, FileName: "file.js"},
			{Code: `for (const EventEmitter = require("eventemitter3").EventEmitter; ;) { new EventEmitter(); }`, FileName: "file.js"},
			{Code: `function f() { new EventEmitter(); } const {EventEmitter} = require("eventemitter3");`, FileName: "file.js"},
			{Code: `const {EventEmitter} = require("eventemitter3"); export default class extends EventEmitter {}`, FileName: "file.js"},
			{Code: `class Outer { static { const {EventEmitter} = require("eventemitter3"); new EventEmitter(); } }`, FileName: "file.js"},
			{Code: "const {\\u0045ventEmitter} = require(\"eventemitter3\"); new EventEmitter();", FileName: "file.js"},
			{Code: "const EventEmitter = require(\"eventemitter3\").\\u0045ventEmitter; new EventEmitter();", FileName: "file.js"},
			{
				Code:            `const {EventEmitter} = require("eventemitter3"); with (obj) { new EventEmitter(); }`,
				FileName:        "file.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},

			// JS block-scoped const destructuring from require() must shadow outer bindings without leaking.
			{Code: `import { EventEmitter } from "node:events"; { const { EventEmitter } = require("eventemitter3"); new EventEmitter(); }`, FileName: "file.js"},
			{Code: `const { EventEmitter } = require("node:events"); if (cond) { const { EventEmitter } = require("eventemitter3"); new EventEmitter(); }`, FileName: "file.js"},
			{Code: `const EventEmitter = require("node:events").EventEmitter; { const { EventEmitter } = require("eventemitter3"); new EventEmitter(); }`, FileName: "file.js"},
			{Code: `class EventEmitter {} { const { EventEmitter } = require("eventemitter3"); new EventEmitter(); }`, FileName: "file.js"},
			{Code: `{ const { EventEmitter } = require("node:events"); } const EventEmitter = require("eventemitter3").EventEmitter; new EventEmitter();`, FileName: "file.js"},
			{Code: `let { EventEmitter } = require("eventemitter3"); { const { EventEmitter } = require("eventemitter3"); new EventEmitter(); }`, FileName: "file.js"},

			// JSDoc @typedef and @import preceding an ignored binding in JS must not hide the runtime binding.
			{Code: "/** @typedef {object} EventEmitter */\nconst { EventEmitter } = require(\"eventemitter3\");\nnew EventEmitter();", FileName: "file.js"},
			{Code: "/** @import { EventEmitter } from \"node:events\" */\nimport { EventEmitter } from \"eventemitter3\";\nnew EventEmitter();", FileName: "file.js"},
			{Code: "/** @import { EventEmitter } from \"eventemitter3\" */\nconst { EventEmitter } = require(\"eventemitter3\");\nnew EventEmitter();", FileName: "file.js"},

			// TypeScript-specific valid cases.
			{Code: `interface Foo extends EventEmitter {}`, FileName: "file.ts"},
			{Code: `class Foo implements EventEmitter {}`, FileName: "file.ts"},
			{Code: `new (EventEmitter as any)()`, FileName: "file.ts"},
			{Code: `class Foo extends (EventEmitter as any) {}`, FileName: "file.ts"},
			{Code: `new EventEmitter!()`, FileName: "file.ts"},
			{Code: `class Foo extends EventEmitter! {}`, FileName: "file.ts"},
			{Code: `new (EventEmitter satisfies any)()`, FileName: "file.ts"},
			{Code: `new (<any>EventEmitter)()`, FileName: "file.ts"},
			{Code: `new (EventEmitter<string>)()`, FileName: "file.ts"},
			{Code: `import type { EventEmitter } from "eventemitter3"; declare class Foo extends EventEmitter {}`, FileName: "file.ts"},
			{Code: `import { type EventEmitter } from "@angular/core"; declare class Foo extends EventEmitter {}`, FileName: "file.ts"},
			{Code: `const { EventEmitter }: any = require("eventemitter3"); new EventEmitter();`, FileName: "file.ts"},
			{Code: `const EventEmitter: any = require("eventemitter3").EventEmitter; new EventEmitter();`, FileName: "file.ts"},
			{Code: `namespace Foo { const { EventEmitter } = require("eventemitter3"); export class Bar extends EventEmitter {} }`, FileName: "file.ts"},

			// TypeScript type-only declarations do not hide runtime ignored imports (merging and nested shadowing).
			{Code: `import { EventEmitter } from "eventemitter3"; interface EventEmitter {} new EventEmitter();`, FileName: "file.ts"},
			{Code: `interface EventEmitter { custom?: boolean; } import { EventEmitter } from "eventemitter3"; new EventEmitter();`, FileName: "file.ts"},
			{Code: `interface EventEmitter {} const { EventEmitter } = require("eventemitter3"); new EventEmitter();`, FileName: "file.ts"},
			{Code: `type EventEmitter = unknown; const { EventEmitter } = require("eventemitter3"); new EventEmitter();`, FileName: "file.ts"},
			{Code: `namespace EventEmitter { export type T = number; } import { EventEmitter } from "eventemitter3"; new EventEmitter();`, FileName: "file.ts"},
			{Code: `import { EventEmitter } from "eventemitter3"; function f<EventEmitter>() { new EventEmitter(); }`, FileName: "file.ts"},
			{Code: `import { EventEmitter } from "eventemitter3"; function f() { interface EventEmitter {} new EventEmitter(); }`, FileName: "file.ts"},
			{Code: `import { EventEmitter } from "eventemitter3"; namespace Outer { namespace EventEmitter { export type T = number; } export const x = new EventEmitter(); }`, FileName: "file.ts"},

			// Outer-scope evaluation: parameter defaults, switch discriminants, and parameter decorators.
			{Code: `import { EventEmitter } from "eventemitter3"; function create(emitter = new EventEmitter()) { const EventEmitter = require("node:events").EventEmitter; return emitter; }`, FileName: "file.js"},
			{Code: "import { EventEmitter } from \"eventemitter3\";\nswitch (new EventEmitter().listenerCount(\"ready\")) {\n  case 0:\n    const { EventEmitter } = require(\"node:events\");\n    break;\n}", FileName: "file.js"},
			{Code: "import { EventEmitter, Inject } from \"@angular/core\";\nclass C {\n  constructor(@Inject(new EventEmitter()) EventEmitter: unknown) {}\n}", FileName: "file.ts"},

			// Inner ignored binding shadows outer node:events import.
			{Code: `import { EventEmitter } from "node:events"; function create() { const { EventEmitter } = require("eventemitter3"); return new EventEmitter(); }`, FileName: "file.js"},
		},
		[]rule_tester.InvalidTestCase{
			// Parenthesized and JS JSDoc-cast targets.
			{
				Code:     `class Foo extends (EventEmitter) {}`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 20, 1, 32),
			},
			{
				Code:     `new (EventEmitter)()`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 6, 1, 18),
			},
			{
				Code:     `new (EventEmitter)`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 6, 1, 18),
			},
			{
				Code:     `new (/** @type {any} */ (EventEmitter))()`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 26, 1, 38),
			},
			{
				Code:     `new (/** @satisfies {any} */ (EventEmitter))()`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 31, 1, 43),
			},
			{
				Code:     `class Foo extends /** @type {any} */ (EventEmitter) {}`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 39, 1, 51),
			},
			{
				Code:     `export default class extends EventEmitter {}`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 30, 1, 42),
			},
			// Multiple diagnostics in one file.
			{
				Code:     "import { EventEmitter } from \"node:events\";\nclass Foo extends EventEmitter {}\nconst e = new EventEmitter();",
				FileName: "file.js",
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "prefer-event-target",
						Message:   preferEventTargetMessage,
						Line:      2,
						Column:    19,
						EndLine:   2,
						EndColumn: 31,
					},
					{
						MessageId: "prefer-event-target",
						Message:   preferEventTargetMessage,
						Line:      3,
						Column:    15,
						EndLine:   3,
						EndColumn: 27,
					},
				},
			},

			// Non-ignored packages and non-binding imports.
			{
				Code:     `import { EventEmitter } from "node:events"; new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 49, 1, 61),
			},
			{
				Code:     `import { EventEmitter } from "events"; new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 44, 1, 56),
			},
			{
				Code:     `import { EventEmitter } from "@angular/core/testing"; new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 59, 1, 71),
			},
			{
				Code:     `import { EventEmitter } from "eventemitter2"; new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 51, 1, 63),
			},
			{
				Code:     `import { EventEmitter as EE } from "eventemitter3"; new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 57, 1, 69),
			},
			{
				Code:     `import "eventemitter3"; new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 29, 1, 41),
			},
			{
				Code:     "/** @import { EventEmitter } from \"eventemitter3\" */\nnew EventEmitter();",
				FileName: "file.js",
				Errors:   preferEventTargetError(2, 5, 2, 17),
			},
			// Direct require / await import without destructuring or .EventEmitter (intentionally reported upstream).
			{
				Code:     `const EventEmitter = require("eventemitter3"); new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 52, 1, 64),
			},
			{
				Code:     `const EventEmitter = await import("eventemitter3"); new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 57, 1, 69),
			},

			// JS block-scoped require() must not leak out of blocks or fail to be shadowed inside inner blocks.
			{
				Code:     `{ const { EventEmitter } = require("eventemitter3"); } new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 60, 1, 72),
			},
			{
				Code:     `function f(cond) { if (cond) { const { EventEmitter } = require("eventemitter3"); } new EventEmitter(); }`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 89, 1, 101),
			},
			{
				Code:     `for (const { EventEmitter } = require("eventemitter3"); ;) {} new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 67, 1, 79),
			},
			{
				Code:     `try { const { EventEmitter } = require("eventemitter3"); } catch (e) { new EventEmitter(); }`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 76, 1, 88),
			},
			{
				Code:     `if (cond) { const { EventEmitter } = require("eventemitter3"); new EventEmitter(); } else { const { EventEmitter } = require("node:events"); new EventEmitter(); }`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 146, 1, 158),
			},
			{
				Code:     `{ const { EventEmitter } = require("eventemitter3"); } class EventEmitter {} new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 82, 1, 94),
			},
			{
				Code:     `const { EventEmitter } = require("eventemitter3"); { const { EventEmitter } = require("node:events"); new EventEmitter(); }`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 107, 1, 119),
			},

			// Non-const, optional chaining, computed/default/rest/nested destructuring, wrong calls.
			{
				Code:     `let {EventEmitter} = require("eventemitter3"); new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 52, 1, 64),
			},
			{
				Code:     `var {EventEmitter} = require("eventemitter3"); new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 52, 1, 64),
			},
			{
				Code:     `let EventEmitter = require("eventemitter3").EventEmitter; new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 63, 1, 75),
			},
			{
				Code:     `var EventEmitter = require("eventemitter3").EventEmitter; new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 63, 1, 75),
			},
			{
				Code:     `const {EventEmitter} = require?.("eventemitter3"); new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 56, 1, 68),
			},
			{
				Code:     `const EventEmitter = require("eventemitter3")?.EventEmitter; new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 66, 1, 78),
			},
			{
				Code:     `const EventEmitter = require?.("eventemitter3").EventEmitter; new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 67, 1, 79),
			},
			{
				Code:     `const EventEmitter = (require?.("eventemitter3")).EventEmitter; new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 69, 1, 81),
			},
			{
				Code:     `const {"EventEmitter": EventEmitter} = require("eventemitter3"); new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 70, 1, 82),
			},
			{
				Code:     `const {["EventEmitter"]: EventEmitter} = require("eventemitter3"); new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 72, 1, 84),
			},
			{
				Code:     `const {[EventEmitter]: EventEmitter} = require("eventemitter3"); new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 70, 1, 82),
			},
			{
				Code:     `const {EventEmitter = Fallback} = require("eventemitter3"); new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 65, 1, 77),
			},
			{
				Code:     `const {...EventEmitter} = require("eventemitter3"); new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 57, 1, 69),
			},
			{
				Code:     `const [EventEmitter] = require("eventemitter3"); new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 54, 1, 66),
			},
			{
				Code:     `const {Other: EventEmitter} = require("eventemitter3"); new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 61, 1, 73),
			},
			{
				Code:     `const {a: {EventEmitter}} = require("eventemitter3"); new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 59, 1, 71),
			},
			{
				Code:     `const EventEmitter = require("eventemitter3")["EventEmitter"]; new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 68, 1, 80),
			},
			{
				Code:     `const EventEmitter = require("eventemitter3").default; new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 60, 1, 72),
			},
			{
				Code:     `const {EventEmitter} = require("eventemitter3", extra); new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 61, 1, 73),
			},
			{
				Code:     `const {EventEmitter} = require(...["eventemitter3"]); new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 59, 1, 71),
			},
			{
				Code:     `const {EventEmitter} = import("eventemitter3"); new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 53, 1, 65),
			},
			{
				Code:     `const {EventEmitter} = await require("eventemitter3"); new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 60, 1, 72),
			},
			{
				Code:     `const {EventEmitter} = (0, require)("eventemitter3"); new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 59, 1, 71),
			},
			// Top-level await with parentheses or a line break before import(...) without module syntax (documented difference).
			{
				Code:     `const {EventEmitter} = await (import("eventemitter3")); new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 61, 1, 73),
			},
			{
				Code:     `const EventEmitter = (await (import("eventemitter3"))).EventEmitter; new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 74, 1, 86),
			},
			{
				Code:     "const {EventEmitter} = await\n  import(\"eventemitter3\");\nnew EventEmitter();",
				FileName: "file.js",
				Errors:   preferEventTargetError(3, 5, 3, 17),
			},

			// Scoping & shadowing regressions.
			{
				Code:     `import {EventEmitter} from "eventemitter3"; function f() { class EventEmitter {} new EventEmitter(); }`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 86, 1, 98),
			},
			{
				Code:     `import {EventEmitter} from "eventemitter3"; const X = class EventEmitter extends EventEmitter {};`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 82, 1, 94),
			},
			{
				Code:     `function f() { const {EventEmitter} = require("eventemitter3"); } new EventEmitter();`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 71, 1, 83),
			},
			// Outer-scope evaluation (documented differences): resolves to outer node:events import.
			{
				Code:     `import { EventEmitter } from "node:events"; function create(emitter = new EventEmitter()) { const { EventEmitter } = require("eventemitter3"); return emitter; }`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 75, 1, 87),
			},
			{
				Code:     "import { EventEmitter } from \"node:events\";\nswitch (new EventEmitter().listenerCount(\"ready\")) {\n  case 0:\n    const { EventEmitter } = require(\"eventemitter3\");\n    break;\n}",
				FileName: "file.js",
				Errors:   preferEventTargetError(2, 13, 2, 25),
			},
			{
				Code:     "import { EventEmitter } from \"node:events\";\nclass C {\n  constructor(@Inject(new EventEmitter()) EventEmitter: unknown) {}\n}",
				FileName: "file.ts",
				Errors:   preferEventTargetError(3, 27, 3, 39),
			},

			// TypeScript-specific invalid cases.
			{
				Code:     `class Foo extends EventEmitter<string> {}`,
				FileName: "file.ts",
				Errors:   preferEventTargetError(1, 19, 1, 31),
			},
			{
				Code:     `new EventEmitter<string>()`,
				FileName: "file.ts",
				Errors:   preferEventTargetError(1, 5, 1, 17),
			},
			{
				Code:     `declare class Foo extends EventEmitter {}`,
				FileName: "file.ts",
				Errors:   preferEventTargetError(1, 27, 1, 39),
			},
			{
				Code:     `abstract class Foo extends EventEmitter {}`,
				FileName: "file.ts",
				Errors:   preferEventTargetError(1, 28, 1, 40),
			},
			{
				Code:     `import EventEmitter = require("eventemitter3"); new EventEmitter();`,
				FileName: "file.ts",
				Errors:   preferEventTargetError(1, 53, 1, 65),
			},
			{
				Code:     `const { EventEmitter } = require("eventemitter3") as any; new EventEmitter();`,
				FileName: "file.ts",
				Errors:   preferEventTargetError(1, 63, 1, 75),
			},
			{
				Code:     `const EventEmitter = (require("eventemitter3") as any).EventEmitter; new EventEmitter();`,
				FileName: "file.ts",
				Errors:   preferEventTargetError(1, 74, 1, 86),
			},
			{
				Code:     `const { EventEmitter } = require("eventemitter3" as const); new EventEmitter();`,
				FileName: "file.ts",
				Errors:   preferEventTargetError(1, 65, 1, 77),
			},
			{
				Code:     `using EventEmitter = require("eventemitter3").EventEmitter; new EventEmitter();`,
				FileName: "file.ts",
				Errors:   preferEventTargetError(1, 65, 1, 77),
			},
			{
				Code:     `await using EventEmitter = require("eventemitter3").EventEmitter; new EventEmitter();`,
				FileName: "file.ts",
				Errors:   preferEventTargetError(1, 71, 1, 83),
			},
			{
				Code:     `declare const EventEmitter: typeof import("eventemitter3").EventEmitter; new EventEmitter();`,
				FileName: "file.ts",
				Errors:   preferEventTargetError(1, 78, 1, 90),
			},
			{
				Code:     `namespace EventEmitter { export const x = 1; } import { EventEmitter } from "eventemitter3"; new EventEmitter();`,
				FileName: "file.ts",
				Errors:   preferEventTargetError(1, 98, 1, 110),
			},

			// Unicode escape & UTF-16 column positions.
			{
				Code:     "new \\u0045ventEmitter();",
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 5, 1, 22),
			},
			{
				Code:     "const emoji = \"😀\"; new EventEmitter();",
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 25, 1, 37),
			},
		},
	)
}

func TestPreferEventTargetMinimalContext(t *testing.T) {
	runWithMinimalContext := func(source string) []rule.RuleDiagnostic {
		sourceFile := parser.ParseSourceFile(
			ast.SourceFileParseOptions{
				FileName: tspath.RootedFilePath("/virtual.js"),
				PathKey:  tspath.PathKey("/virtual.js"),
			},
			source,
			core.ScriptKindJS,
		)

		var reported []rule.RuleDiagnostic
		ctx := rule.RuleContext{
			SourceFile: sourceFile,
		}.WithReporter(prefer_event_target.PreferEventTargetRule.Name, rule.SeverityError, func(d rule.RuleDiagnostic) {
			reported = append(reported, d)
		})

		listeners := prefer_event_target.PreferEventTargetRule.Run(ctx, nil)
		var walk ast.Visitor
		walk = func(node *ast.Node) bool {
			if listener, ok := listeners[node.Kind]; ok {
				listener(node)
			}
			node.ForEachChild(walk)
			return false
		}
		walk(sourceFile.AsNode())
		return reported
	}

	reported := runWithMinimalContext(`new EventEmitter();`)
	if len(reported) != 1 {
		t.Fatalf("expected 1 diagnostic with minimal context, got %d", len(reported))
	}
	if reported[0].Message.Id != "prefer-event-target" {
		t.Fatalf("expected messageId %q, got %q", "prefer-event-target", reported[0].Message.Id)
	}

	ignored := runWithMinimalContext(`const { EventEmitter } = require("eventemitter3"); new EventEmitter();`)
	if len(ignored) != 0 {
		t.Fatalf("expected 0 diagnostics for ignored package with minimal context, got %d", len(ignored))
	}
}
