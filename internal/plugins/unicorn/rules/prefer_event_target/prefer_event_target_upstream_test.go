// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/prefer-event-target.js
package prefer_event_target_test

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_event_target"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

const preferEventTargetMessage = "Prefer `EventTarget` over `EventEmitter`."

func preferEventTargetError(line, col, endLine, endCol int) []rule_tester.InvalidTestCaseError {
	return []rule_tester.InvalidTestCaseError{{
		MessageId: "prefer-event-target",
		Message:   preferEventTargetMessage,
		Line:      line,
		Column:    col,
		EndLine:   endLine,
		EndColumn: endCol,
	}}
}

func TestPreferEventTargetUpstream(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&prefer_event_target.PreferEventTargetRule,
		[]rule_tester.ValidTestCase{
			{Code: `class Foo {}`, FileName: "file.js"},
			{Code: `class Foo extends OtherClass {}`, FileName: "file.js"},
			{Code: `class Foo extends EventTarget {}`, FileName: "file.js"},
			{Code: `const Foo = class extends EventTarget {}`, FileName: "file.js"},
			{Code: `const Foo = class extends foo.EventTarget {}`, FileName: "file.js"},
			{Code: `const Foo = class extends foo.bar.EventTarget {}`, FileName: "file.js"},
			{Code: `class Foo extends foo.EventEmitter {}`, FileName: "file.js"},
			{Code: `class Foo extends foo.bar.EventEmitter {}`, FileName: "file.js"},
			{Code: `class EventEmitter extends Foo {}`, FileName: "file.js"},
			{Code: `const Foo = class EventEmitter extends Foo {}`, FileName: "file.js"},
			{Code: `new Foo(EventEmitter)`, FileName: "file.js"},
			{Code: `new foo.EventEmitter()`, FileName: "file.js"},
			{Code: "import {EventEmitter} from \"@angular/core\";\nclass Foo extends EventEmitter {}", FileName: "file.js"},
			{Code: "import EventEmitter from \"@angular/core\";\nclass Foo extends EventEmitter {}", FileName: "file.js"},
			{Code: "const {EventEmitter} = require(\"@angular/core\");\nclass Foo extends EventEmitter {}", FileName: "file.js"},
			{Code: "const EventEmitter = require(\"@angular/core\").EventEmitter;\nclass Foo extends EventEmitter {}", FileName: "file.js"},
			{Code: "import {EventEmitter} from \"eventemitter3\";\nclass Foo extends EventEmitter {}", FileName: "file.js"},
			{Code: "import EventEmitter from \"eventemitter3\";\nclass Foo extends EventEmitter {}", FileName: "file.js"},
			{Code: "const {EventEmitter} = await import(\"eventemitter3\");\nclass Foo extends EventEmitter {}", FileName: "file.js"},
			{Code: "const EventEmitter = (await import(\"eventemitter3\")).EventEmitter;\nclass Foo extends EventEmitter {}", FileName: "file.js"},
			{Code: "const {EventEmitter} = require(`@angular/core`);\nclass Foo extends EventEmitter {}", FileName: "file.js"},
			{Code: "const EventEmitter = require(`eventemitter3`).EventEmitter;\nclass Foo extends EventEmitter {}", FileName: "file.js"},
			{Code: "const {EventEmitter} = await import(`eventemitter3`);\nclass Foo extends EventEmitter {}", FileName: "file.js"},
			{Code: "const EventEmitter = (await import(`@angular/core`)).EventEmitter;\nclass Foo extends EventEmitter {}", FileName: "file.js"},
			{Code: "const {EventEmitter} = require(`eventemitter\\u{33}`);\nclass Foo extends EventEmitter {}", FileName: "file.js"},
			{Code: `EventTarget()`, FileName: "file.js"},
			{Code: `new EventTarget`, FileName: "file.js"},
			{Code: `const target = new EventTarget;`, FileName: "file.js"},
			{Code: `const target = EventTarget()`, FileName: "file.js"},
			{Code: `const target = new Foo(EventEmitter);`, FileName: "file.js"},
			{Code: `EventEmitter()`, FileName: "file.js"},
			{Code: `const emitter = EventEmitter()`, FileName: "file.js"},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:     `class Foo extends EventEmitter {}`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 19, 1, 31),
			},
			{
				Code:     `class Foo extends EventEmitter { someMethod() {} }`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 19, 1, 31),
			},
			{
				Code:     `const Foo = class extends EventEmitter {}`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 27, 1, 39),
			},
			{
				Code:     "class Foo extends EventEmitter {\n\taddListener() {}\n\tremoveListener() {}\n}",
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 19, 1, 31),
			},
			{
				Code:     `new EventEmitter`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 5, 1, 17),
			},
			{
				Code:     `new EventEmitter()`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 5, 1, 17),
			},
			{
				Code:     `new EventEmitter(options)`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 5, 1, 17),
			},
			{
				Code:     `const emitter = new EventEmitter;`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 21, 1, 33),
			},
			// For coverage
			{
				Code:     `for (const {EventEmitter} of []) {new EventEmitter}`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 39, 1, 51),
			},
			{
				Code:     `for (const EventEmitter of []) {new EventEmitter}`,
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 37, 1, 49),
			},
			{
				Code:     "const {EventEmitter} = require(``); new EventEmitter();",
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 41, 1, 53),
			},
			{
				Code:     "const {EventEmitter} = require(`eventemitter${version}`); new EventEmitter();",
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 63, 1, 75),
			},
			{
				Code:     "const {EventEmitter} = require(tag`eventemitter3`); new EventEmitter();",
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 57, 1, 69),
			},
			{
				Code:     "const {EventEmitter} = await import(`eventemitter${version}`); new EventEmitter();",
				FileName: "file.js",
				Errors:   preferEventTargetError(1, 68, 1, 80),
			},
		},
	)
}
