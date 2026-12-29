package use_unknown_in_catch_callback_variable

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

// These cases were independently checked against typescript-eslint v8.67.0.
// Cover computed catch/then keys, variable aliases and shadowing, optional and
// parenthesized calls, and rejection of reassigned or runtime-only keys.
func TestUseUnknownInCatchCallbackVariableComputedKeys(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &UseUnknownInCatchCallbackVariableRule, []rule_tester.ValidTestCase{
		{Code: "let method = 'catch'; method = 'then'; Promise.resolve()[method](() => {}, (error: Error) => {});"},
		{Code: "let method = 'catch'; Promise.resolve()[method](error => {}); method = 'then';"},
		{Code: "declare const method: 'catch'; Promise.resolve()[method](error => {});"},
		{Code: "let method = Math.random() ? 'catch' : 'then'; Promise.resolve()[method](error => {});"},
		{Code: "let method = 'finally'; Promise.resolve()[method]((error: Error) => {});"},
		{Code: "let method = 'catch'; Promise.resolve()[method]((error: unknown) => {});"},
		{Code: "let method = 'catch'; declare const other: { catch: (f: Function) => void }; other[method]((error: Error) => {});"},
		{Code: "let method = 'then'; Promise.resolve()[method]((error: Error) => {});"},
		{Code: "let method = 'then'; const args: [() => void] = [() => {}]; Promise.resolve()[method](...args, error => {});"},
		{Code: "let method = 'catch'; const handler = (error: Error) => {}; Promise.resolve()[method](handler);"},
	}, []rule_tester.InvalidTestCase{
		{Code: "let method = 'then'; Promise.resolve()[method]((value: any) => {}, (error: Error) => {});", Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "useUnknown", Message: "Prefer the safe `: unknown` for a `then` rejection callback variable.", Line: 1, Column: 69, EndLine: 1, EndColumn: 81, Suggestions: []rule_tester.InvalidTestCaseSuggestion{
				{MessageId: "wrongTypeAnnotationSuggestion", Output: "let method = 'then'; Promise.resolve()[method]((value: any) => {}, (error: unknown) => {});"},
			}},
		}},
		{Code: "Promise.resolve()['ca' + 'tch']((error: Error) => {});", Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "useUnknown", Message: "Prefer the safe `: unknown` for a `catch` callback variable.", Line: 1, Column: 34, EndLine: 1, EndColumn: 46, Suggestions: []rule_tester.InvalidTestCaseSuggestion{
				{MessageId: "wrongTypeAnnotationSuggestion", Output: "Promise.resolve()['ca' + 'tch']((error: unknown) => {});"},
			}},
		}},
		{Code: "const suffix = 'tch'; Promise.resolve()[`ca${suffix}`]((error: Error) => {});", Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "useUnknown", Message: "Prefer the safe `: unknown` for a `catch` callback variable.", Line: 1, Column: 57, EndLine: 1, EndColumn: 69, Suggestions: []rule_tester.InvalidTestCaseSuggestion{
				{MessageId: "wrongTypeAnnotationSuggestion", Output: "const suffix = 'tch'; Promise.resolve()[`ca${suffix}`]((error: unknown) => {});"},
			}},
		}},
		{Code: "let key = 'catch'; const alias = key; Promise.resolve()[alias](error => {});", Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "useUnknown", Message: "Prefer the safe `: unknown` for a `catch` callback variable.", Line: 1, Column: 64, EndLine: 1, EndColumn: 69, Suggestions: []rule_tester.InvalidTestCaseSuggestion{
				{MessageId: "addUnknownTypeAnnotationSuggestion", Output: "let key = 'catch'; const alias = key; Promise.resolve()[alias]((error: unknown) => {});"},
			}},
		}},
		{Code: "let key = 'catch'; Promise.resolve()?.[key]?.(error => {});", Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "useUnknown", Message: "Prefer the safe `: unknown` for a `catch` callback variable.", Line: 1, Column: 47, EndLine: 1, EndColumn: 52, Suggestions: []rule_tester.InvalidTestCaseSuggestion{
				{MessageId: "addUnknownTypeAnnotationSuggestion", Output: "let key = 'catch'; Promise.resolve()?.[key]?.((error: unknown) => {});"},
			}},
		}},
		{Code: "let key = 'catch'; (Promise.resolve()[key])(error => {});", Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "useUnknown", Message: "Prefer the safe `: unknown` for a `catch` callback variable.", Line: 1, Column: 45, EndLine: 1, EndColumn: 50, Suggestions: []rule_tester.InvalidTestCaseSuggestion{
				{MessageId: "addUnknownTypeAnnotationSuggestion", Output: "let key = 'catch'; (Promise.resolve()[key])((error: unknown) => {});"},
			}},
		}},
		{Code: "let key = 'catch'; Promise.resolve()[key](error => {}, ...[]);", Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "useUnknown", Message: "Prefer the safe `: unknown` for a `catch` callback variable.", Line: 1, Column: 43, EndLine: 1, EndColumn: 48, Suggestions: []rule_tester.InvalidTestCaseSuggestion{
				{MessageId: "addUnknownTypeAnnotationSuggestion", Output: "let key = 'catch'; Promise.resolve()[key]((error: unknown) => {}, ...[]);"},
			}},
		}},
		{Code: "const key = 'catch'; { let key = 'then'; Promise.resolve()[key](() => {}, error => {}); } Promise.resolve()[key](error => {});", Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "useUnknown", Message: "Prefer the safe `: unknown` for a `then` rejection callback variable.", Line: 1, Column: 75, EndLine: 1, EndColumn: 80, Suggestions: []rule_tester.InvalidTestCaseSuggestion{
				{MessageId: "addUnknownTypeAnnotationSuggestion", Output: "const key = 'catch'; { let key = 'then'; Promise.resolve()[key](() => {}, (error: unknown) => {}); } Promise.resolve()[key](error => {});"},
			}},
			{MessageId: "useUnknown", Message: "Prefer the safe `: unknown` for a `catch` callback variable.", Line: 1, Column: 114, EndLine: 1, EndColumn: 119, Suggestions: []rule_tester.InvalidTestCaseSuggestion{
				{MessageId: "addUnknownTypeAnnotationSuggestion", Output: "const key = 'catch'; { let key = 'then'; Promise.resolve()[key](() => {}, error => {}); } Promise.resolve()[key]((error: unknown) => {});"},
			}},
		}},
		{Code: "const method = 'catch'; Promise.resolve()[method as string](error => {});", Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "useUnknown", Message: "Prefer the safe `: unknown` for a `catch` callback variable.", Line: 1, Column: 61, EndLine: 1, EndColumn: 66, Suggestions: []rule_tester.InvalidTestCaseSuggestion{
				{MessageId: "addUnknownTypeAnnotationSuggestion", Output: "const method = 'catch'; Promise.resolve()[method as string]((error: unknown) => {});"},
			}},
		}},
		{Code: "const method = 'catch'; Promise.resolve()[method!](error => {});", Errors: []rule_tester.InvalidTestCaseError{
			{MessageId: "useUnknown", Message: "Prefer the safe `: unknown` for a `catch` callback variable.", Line: 1, Column: 52, EndLine: 1, EndColumn: 57, Suggestions: []rule_tester.InvalidTestCaseSuggestion{
				{MessageId: "addUnknownTypeAnnotationSuggestion", Output: "const method = 'catch'; Promise.resolve()[method!]((error: unknown) => {});"},
			}},
		}},
		// Sloppy script/commonjs mode: a later `var` initializer unconditionally determines
		// the computed key even when an earlier block function shares the same name.
		{
			Code: `function demo(flag: boolean) {
  if (flag) {
    function method() {}
  }
  var method = 'catch' as const;
  return Promise.resolve()[method](err => console.log(err));
}`,
			LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "useUnknown",
				Message:   "Prefer the safe `: unknown` for a `catch` callback variable.",
				Line:      6,
				Column:    36,
				EndLine:   6,
				EndColumn: 39,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "addUnknownTypeAnnotationSuggestion",
					Output: `function demo(flag: boolean) {
  if (flag) {
    function method() {}
  }
  var method = 'catch' as const;
  return Promise.resolve()[method]((err: unknown) => console.log(err));
}`,
				}},
			}},
		},
		{
			Code: `function demo(flag) {
  if (flag) {
    function method() {}
  }
  var method = 'catch';
  return Promise.resolve()[method](err => console.log(err));
}`,
			LanguageOptions: rule.LanguageOptions{SourceType: "commonjs"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "useUnknown",
				Message:   "Prefer the safe `: unknown` for a `catch` callback variable.",
				Line:      6,
				Column:    36,
				EndLine:   6,
				EndColumn: 39,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "addUnknownTypeAnnotationSuggestion",
					Output: `function demo(flag) {
  if (flag) {
    function method() {}
  }
  var method = 'catch';
  return Promise.resolve()[method]((err: unknown) => console.log(err));
}`,
				}},
			}},
		},
	})
}

// The original review reproduction and related cases were checked against v8.67.0.
func TestUseUnknownInCatchCallbackVariableCallMutations(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &UseUnknownInCatchCallbackVariableRule, []rule_tester.ValidTestCase{
		// reviewer reproduction
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\nfunction changeMethod(holder: typeof methods) {\n  holder.current = 'then';\n}\nchangeMethod(methods);\n\nconst promise: Record<'then' | 'catch', (\n  callback: (value: number) => unknown,\n  onRejected?: (error: unknown) => unknown,\n) => unknown> = Promise.resolve(1);\n\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// alias
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\ndeclare const mutate: any;\nconst alias = methods; mutate(alias);\nconst promise: Record<'then' | 'catch', (callback: (value: number) => unknown, onRejected?: (error: unknown) => unknown) => unknown> = Promise.resolve(1);\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// nested container
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\ndeclare const mutate: any;\nmutate({nested: [methods]});\nconst promise: Record<'then' | 'catch', (callback: (value: number) => unknown, onRejected?: (error: unknown) => unknown) => unknown> = Promise.resolve(1);\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// apply
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\ndeclare const mutate: any;\nmutate.apply(null, [methods]);\nconst promise: Record<'then' | 'catch', (callback: (value: number) => unknown, onRejected?: (error: unknown) => unknown) => unknown> = Promise.resolve(1);\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// constructor
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\ndeclare const mutate: any;\nnew mutate(methods);\nconst promise: Record<'then' | 'catch', (callback: (value: number) => unknown, onRejected?: (error: unknown) => unknown) => unknown> = Promise.resolve(1);\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// optional call
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\ndeclare const mutate: any;\nmutate?.(methods);\nconst promise: Record<'then' | 'catch', (callback: (value: number) => unknown, onRejected?: (error: unknown) => unknown) => unknown> = Promise.resolve(1);\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// shallow freeze
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\ndeclare const mutate: any;\nmutate(Object.freeze({methods}));\nconst promise: Record<'then' | 'catch', (callback: (value: number) => unknown, onRejected?: (error: unknown) => unknown) => unknown> = Promise.resolve(1);\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// callback exposes object
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\ndeclare const mutate: any;\nmutate(() => methods);\nconst promise: Record<'then' | 'catch', (callback: (value: number) => unknown, onRejected?: (error: unknown) => unknown) => unknown> = Promise.resolve(1);\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
	}, []rule_tester.InvalidTestCase{
		{Code: "let method = 'catch';\nfunction change(value: string) { value = 'then'; }\nchange(method);\nPromise.resolve()[method]((error: Error) => {});\n", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useUnknown", Message: "Prefer the safe `: unknown` for a `catch` callback variable.", Line: 4, Column: 28, EndLine: 4, EndColumn: 40, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "wrongTypeAnnotationSuggestion", Output: "let method = 'catch';\nfunction change(value: string) { value = 'then'; }\nchange(method);\nPromise.resolve()[method]((error: unknown) => {});\n"}}}}},
	})
}

func TestUseUnknownInCatchCallbackVariableCapturedValues(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &UseUnknownInCatchCallbackVariableRule, []rule_tester.ValidTestCase{
		// mutable prototype
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\nconst holder = { __proto__: methods } as unknown as typeof methods;\nfunction change(value: typeof methods) { value.current = 'then'; }\nchange(methods);\nconst promise: Record<\n  'then' | 'catch',\n  (callback: (value: number) => unknown,\n   onRejected?: (error: unknown) => unknown) => unknown\n> = Promise.resolve(1);\npromise[holder.current](value => value + 1, (error: unknown) => {});\n"},
		// modified array iterator
		// Upstream v8.67.0 also misreports this fulfillment callback.
		{Code: "Array.prototype[Symbol.iterator] = function* () { yield 'then'; return undefined; };\nconst names = [...['catch']];\nconst key = names[0];\nPromise.resolve(1)[key as 'then']((value: number) => value + 1, (error: unknown) => {});\n"},
		// argument-side assign
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\nconst holder: { methods?: typeof methods } = {};\nfunction change(value: typeof holder, ignored: number) { value.methods!.current = 'then'; }\nchange(holder, (Object.assign(holder, { methods }), 0));\nconst promise: Record<\n  'then' | 'catch',\n  (callback: (value: number) => unknown,\n   onRejected?: (error: unknown) => unknown) => unknown\n> = Promise.resolve(1);\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// quoted prototype
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\nconst holder = { \"__proto__\": methods } as unknown as typeof methods;\nfunction change(value: typeof methods) { value.current = 'then'; }\nchange(methods);\nconst promise: Record<\n  'then' | 'catch',\n  (callback: (value: number) => unknown,\n   onRejected?: (error: unknown) => unknown) => unknown\n> = Promise.resolve(1);\npromise[holder.current](value => value + 1, (error: unknown) => {});\n"},
		// nested prototype
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\nconst holder = { __proto__: { __proto__: methods } } as unknown as typeof methods;\nfunction change(value: typeof methods) { value.current = 'then'; }\nchange(methods);\nconst promise: Record<\n  'then' | 'catch',\n  (callback: (value: number) => unknown,\n   onRejected?: (error: unknown) => unknown) => unknown\n> = Promise.resolve(1);\npromise[holder.current](value => value + 1, (error: unknown) => {});\n"},
		// prototype alias
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\nconst proto = methods;\nconst holder = { __proto__: proto } as unknown as typeof methods;\nfunction change(value: typeof methods) { value.current = 'then'; }\nchange(methods);\nconst promise: Record<\n  'then' | 'catch',\n  (callback: (value: number) => unknown,\n   onRejected?: (error: unknown) => unknown) => unknown\n> = Promise.resolve(1);\npromise[holder.current](value => value + 1, (error: unknown) => {});\n"},
		// modified string iterator
		// Upstream v8.67.0 also misreports this fulfillment callback.
		{Code: "String.prototype[Symbol.iterator] = function* () { yield 'then'; return undefined; };\nconst names = [...'catch'];\nconst key = names.join('');\nPromise.resolve(1)[key as 'then']((value: number) => value + 1, (error: unknown) => {});\n"},
		// argument-side defineProperty
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\nconst holder: { methods?: typeof methods } = {};\nfunction change(value: typeof holder, ignored: number) { value.methods!.current = 'then'; }\nchange(holder, (Object.defineProperty(holder, 'methods', {value: methods}), 0));\nconst promise: Record<\n  'then' | 'catch',\n  (callback: (value: number) => unknown,\n   onRejected?: (error: unknown) => unknown) => unknown\n> = Promise.resolve(1);\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// argument-side defineProperties
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\nconst holder: { methods?: typeof methods } = {};\nfunction change(value: typeof holder, ignored: number) { value.methods!.current = 'then'; }\nchange(holder, (Object.defineProperties(holder, {methods: {value: methods}}), 0));\nconst promise: Record<\n  'then' | 'catch',\n  (callback: (value: number) => unknown,\n   onRejected?: (error: unknown) => unknown) => unknown\n> = Promise.resolve(1);\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// argument-side Reflect.set
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\nconst holder: { methods?: typeof methods } = {};\nfunction change(value: typeof holder, ignored: number) { value.methods!.current = 'then'; }\nchange(holder, (Reflect.set(holder, 'methods', methods), 0));\nconst promise: Record<\n  'then' | 'catch',\n  (callback: (value: number) => unknown,\n   onRejected?: (error: unknown) => unknown) => unknown\n> = Promise.resolve(1);\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// argument-side property assignment
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\nconst holder: { methods?: typeof methods } = {};\nfunction change(value: typeof holder, ignored: number) { value.methods!.current = 'then'; }\nchange(holder, (holder.methods = methods, 0));\nconst promise: Record<\n  'then' | 'catch',\n  (callback: (value: number) => unknown,\n   onRejected?: (error: unknown) => unknown) => unknown\n> = Promise.resolve(1);\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// callee-side assign
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\nconst holder: { methods?: typeof methods } = {};\nfunction change(value: typeof holder, ignored: number) { value.methods!.current = 'then'; }\n(Object.assign(holder, { methods }), change)(holder, 0);\nconst promise: Record<\n  'then' | 'catch',\n  (callback: (value: number) => unknown,\n   onRejected?: (error: unknown) => unknown) => unknown\n> = Promise.resolve(1);\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// argument-side setPrototypeOf
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\nconst holder: { methods?: typeof methods } = {};\nfunction change(value: typeof holder, ignored: number) { value.methods!.current = 'then'; }\nchange(holder, (Object.setPrototypeOf(holder, { methods }), 0));\nconst promise: Record<\n  'then' | 'catch',\n  (callback: (value: number) => unknown,\n   onRejected?: (error: unknown) => unknown) => unknown\n> = Promise.resolve(1);\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// argument-side Reflect.setPrototypeOf
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\nconst holder: { methods?: typeof methods } = {};\nfunction change(value: typeof holder, ignored: number) { value.methods!.current = 'then'; }\nchange(holder, (Reflect.setPrototypeOf(holder, { methods }), 0));\nconst promise: Record<\n  'then' | 'catch',\n  (callback: (value: number) => unknown,\n   onRejected?: (error: unknown) => unknown) => unknown\n> = Promise.resolve(1);\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// later alias
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\nlet alias: typeof methods = { current: 'then' };\nalias = methods;\nfunction change(value: typeof methods) {\n  value.current = 'then';\n}\nchange(alias);\n\nconst promise: Record<'then' | 'catch', (\n  callback: (value: number) => unknown,\n  onRejected?: (error: unknown) => unknown,\n) => unknown> = Promise.resolve(1);\n\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// Object.assign
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\nconst holder: { methods?: typeof methods } = {};\nObject.assign(holder, { methods });\nfunction change(value: typeof holder) {\n  value.methods!.current = 'then';\n}\nchange(holder);\n\nconst promise: Record<'then' | 'catch', (\n  callback: (value: number) => unknown,\n  onRejected?: (error: unknown) => unknown,\n) => unknown> = Promise.resolve(1);\n\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// Object.defineProperty
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\nconst holder: { methods?: typeof methods } = {};\nObject.defineProperty(holder, 'methods', { value: methods });\nfunction change(value: typeof holder) {\n  value.methods!.current = 'then';\n}\nchange(holder);\n\nconst promise: Record<'then' | 'catch', (\n  callback: (value: number) => unknown,\n  onRejected?: (error: unknown) => unknown,\n) => unknown> = Promise.resolve(1);\n\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// descriptor alias
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\nconst holder: { methods?: typeof methods } = {};\nconst descriptor = { value: methods };\nObject.defineProperty(holder, 'methods', descriptor);\nfunction change(value: typeof holder) {\n  value.methods!.current = 'then';\n}\nchange(holder);\n\nconst promise: Record<'then' | 'catch', (\n  callback: (value: number) => unknown,\n  onRejected?: (error: unknown) => unknown,\n) => unknown> = Promise.resolve(1);\n\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// defineProperties
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\nconst holder: { methods?: typeof methods } = {};\nObject.defineProperties(holder, { methods: { value: methods } });\nfunction change(value: typeof holder) {\n  value.methods!.current = 'then';\n}\nchange(holder);\n\nconst promise: Record<'then' | 'catch', (\n  callback: (value: number) => unknown,\n  onRejected?: (error: unknown) => unknown,\n) => unknown> = Promise.resolve(1);\n\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
		// Reflect.set
		{Code: "const methods: { current: 'catch' | 'then' } = { current: 'catch' };\nconst holder: { methods?: typeof methods } = {};\nReflect.set(holder, 'methods', methods);\nfunction change(value: typeof holder) {\n  value.methods!.current = 'then';\n}\nchange(holder);\n\nconst promise: Record<'then' | 'catch', (\n  callback: (value: number) => unknown,\n  onRejected?: (error: unknown) => unknown,\n) => unknown> = Promise.resolve(1);\n\npromise[methods.current](value => value + 1, (error: unknown) => {});\n"},
	}, []rule_tester.InvalidTestCase{
		// copied primitive
		{Code: "const methods = { current: 'catch' as const };\nconst key = methods.current;\nfunction change(value: { current: string }) {\n  value.current = 'then';\n}\nchange(methods);\nPromise.resolve(1)[key]((error: any) => {});\n", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useUnknown", Message: "Prefer the safe `: unknown` for a `catch` callback variable.", Line: 7, Column: 26, EndLine: 7, EndColumn: 36, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "wrongTypeAnnotationSuggestion", Output: "const methods = { current: 'catch' as const };\nconst key = methods.current;\nfunction change(value: { current: string }) {\n  value.current = 'then';\n}\nchange(methods);\nPromise.resolve(1)[key]((error: unknown) => {});\n"}}}}},
		// primitive alias
		{Code: "const methods = { current: 'catch' as const };\nconst key = methods.current;\nfunction change(value: { current: string }) {\n  value.current = 'then';\n}\nchange(methods);\nconst second = key;\nPromise.resolve(1)[second]((error: any) => {});\n", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useUnknown", Message: "Prefer the safe `: unknown` for a `catch` callback variable.", Line: 8, Column: 29, EndLine: 8, EndColumn: 39, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "wrongTypeAnnotationSuggestion", Output: "const methods = { current: 'catch' as const };\nconst key = methods.current;\nfunction change(value: { current: string }) {\n  value.current = 'then';\n}\nchange(methods);\nconst second = key;\nPromise.resolve(1)[second]((error: unknown) => {});\n"}}}}},
		// derived primitive
		{Code: "const methods = { current: 'catch' as const };\nconst key = methods.current;\nfunction change(value: { current: string }) {\n  value.current = 'then';\n}\nchange(methods);\nconst second = key + '';\nPromise.resolve(1)[second]((error: any) => {});\n", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "useUnknown", Message: "Prefer the safe `: unknown` for a `catch` callback variable.", Line: 8, Column: 29, EndLine: 8, EndColumn: 39, Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "wrongTypeAnnotationSuggestion", Output: "const methods = { current: 'catch' as const };\nconst key = methods.current;\nfunction change(value: { current: string }) {\n  value.current = 'then';\n}\nchange(methods);\nconst second = key + '';\nPromise.resolve(1)[second]((error: unknown) => {});\n"}}}}},
	})
}

func TestUseUnknownInCatchCallbackVariableEmptyTupleRest(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &UseUnknownInCatchCallbackVariableRule, []rule_tester.ValidTestCase{
		{Code: "Promise.reject(new Error('fail')).catch((...args: readonly [unknown]) => {});"},
		{Code: "Promise.reject(new Error('fail')).catch((...args: [...unknown[]]) => {});"},
		{Code: "Promise.reject('fail').catch(function (this: void) {});"},
		{Code: "Promise.reject('fail').catch(function (this: void, err: unknown) {});"},
		{Code: "Promise.reject('fail').catch(function (this: void, ...args: [unknown]) {});"},
	}, []rule_tester.InvalidTestCase{
		{
			Code: "Promise.reject(new Error('fail')).catch((...args: []) => {});",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "useUnknown",
				Message:   "Prefer the safe `: unknown` for a `catch` callback variable.",
				Line:      1,
				Column:    42,
				EndLine:   1,
				EndColumn: 53,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "wrongRestTypeAnnotationSuggestion",
					Output:    "Promise.reject(new Error('fail')).catch((...args: [unknown]) => {});",
				}},
			}},
		},
		{
			Code: "Promise.reject(new Error('fail')).catch((...args: readonly []) => {});",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "useUnknown",
				Message:   "Prefer the safe `: unknown` for a `catch` callback variable.",
				Line:      1,
				Column:    42,
				EndLine:   1,
				EndColumn: 62,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "wrongRestTypeAnnotationSuggestion",
					Output:    "Promise.reject(new Error('fail')).catch((...args: [unknown]) => {});",
				}},
			}},
		},
		{
			Code: "Promise.resolve().then(() => {}, (...args: []) => {});",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "useUnknown",
				Message:   "Prefer the safe `: unknown` for a `then` rejection callback variable.",
				Line:      1,
				Column:    35,
				EndLine:   1,
				EndColumn: 46,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "wrongRestTypeAnnotationSuggestion",
					Output:    "Promise.resolve().then(() => {}, (...args: [unknown]) => {});",
				}},
			}},
		},
		{
			Code: "Promise.reject('fail').catch(function (this: void, ...args: []) {});",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "useUnknown",
				Message:   "Prefer the safe `: unknown` for a `catch` callback variable.",
				Line:      1,
				Column:    52,
				EndLine:   1,
				EndColumn: 63,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "wrongRestTypeAnnotationSuggestion",
					Output:    "Promise.reject('fail').catch(function (this: void, ...args: [unknown]) {});",
				}},
			}},
		},
		{
			Code: "Promise.reject('fail').catch(function (this: void, err: Error) {});",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "useUnknown",
				Message:   "Prefer the safe `: unknown` for a `catch` callback variable.",
				Line:      1,
				Column:    52,
				EndLine:   1,
				EndColumn: 62,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "wrongTypeAnnotationSuggestion",
					Output:    "Promise.reject('fail').catch(function (this: void, err: unknown) {});",
				}},
			}},
		},
		{
			Code: "Promise.reject('fail').catch(function (this: void, err) {});",
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "useUnknown",
				Message:   "Prefer the safe `: unknown` for a `catch` callback variable.",
				Line:      1,
				Column:    52,
				EndLine:   1,
				EndColumn: 55,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "addUnknownTypeAnnotationSuggestion",
					Output:    "Promise.reject('fail').catch(function (this: void, err: unknown) {});",
				}},
			}},
		},
	})
}

func TestUseUnknownInCatchCallbackVariableCallbackShapes(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &UseUnknownInCatchCallbackVariableRule, []rule_tester.ValidTestCase{
		// Conditional / logical / comma / parenthesized expressions with only valid or non-inline handlers.
		{Code: `declare const cond: boolean; Promise.resolve().catch(cond ? () => {} : (e: unknown) => {});`},
		{Code: `declare const cond: boolean; declare const h1: (e: any) => void; declare const h2: (e: any) => void; Promise.resolve().catch(cond ? h1 : h2);`},
		{Code: `Promise.resolve().catch(((e: Error) => {}, (e: unknown) => {}));`},
		{Code: `Promise.resolve().catch(((e: unknown) => {}));`},
		{Code: `Promise.resolve().catch((e?: unknown) => {});`},
		{Code: `Promise.resolve().catch((e: unknown = 1) => {});`},
		{Code: `Promise.resolve().then(() => {}, function (this: void, e: unknown) {});`},
		// Computed key with zero args or non-handler args.
		{Code: `declare const obj: Record<string, (...a: any[]) => void>; declare const key: string; obj[key](); obj[key](1, 2);`},
	}, []rule_tester.InvalidTestCase{
		// Conditional with one valid unknown branch and one invalid Error branch.
		{
			Code: `declare const cond: boolean; Promise.resolve().catch(cond ? (e: unknown) => {} : (e: Error) => {});`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "useUnknown",
				Line:      1,
				Column:    83,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "wrongTypeAnnotationSuggestion",
					Output:    `declare const cond: boolean; Promise.resolve().catch(cond ? (e: unknown) => {} : (e: unknown) => {});`,
				}},
			}},
		},
		// Parenthesized inline arrow.
		{
			Code: `Promise.resolve().catch((((e: Error) => {})));`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "useUnknown",
				Line:      1,
				Column:    28,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "wrongTypeAnnotationSuggestion",
					Output:    `Promise.resolve().catch((((e: unknown) => {})));`,
				}},
			}},
		},
		// Comma expression whose RHS is an inline handler.
		{
			Code: `Promise.resolve().catch((0, (e: Error) => {}));`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "useUnknown",
				Line:      1,
				Column:    30,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "wrongTypeAnnotationSuggestion",
					Output:    `Promise.resolve().catch((0, (e: unknown) => {}));`,
				}},
			}},
		},
		// Rest parameter explicitly typed as `unknown` (not `[unknown]`) must still report.
		{
			Code: `Promise.resolve().catch((...args: unknown) => {});`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "useUnknown",
				Line:      1,
				Column:    26,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "wrongRestTypeAnnotationSuggestion",
					Output:    `Promise.resolve().catch((...args: [unknown]) => {});`,
				}},
			}},
		},
	})
}
