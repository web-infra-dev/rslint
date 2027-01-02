package no_useless_rename

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoUselessRenameRule(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUselessRenameRule,
		[]rule_tester.ValidTestCase{
			// ---- Destructuring (declarations) ----
			{Code: `let {foo} = obj;`},
			{Code: `let {foo: bar} = obj;`},
			{Code: `let {foo: bar, baz: qux} = obj;`},
			{Code: `let {foo: {bar: baz}} = obj;`},
			{Code: `let {foo, bar: {baz: qux}} = obj;`},
			{Code: `let {'foo': bar} = obj;`},
			{Code: `let {'foo': bar, 'baz': qux} = obj;`},
			{Code: `let {'foo': {'bar': baz}} = obj;`},
			{Code: `let {foo, 'bar': {'baz': qux}} = obj;`},
			{Code: `let {['foo']: bar} = obj;`},
			{Code: `let {['foo']: bar, ['baz']: qux} = obj;`},
			{Code: `let {['foo']: {['bar']: baz}} = obj;`},
			{Code: `let {foo, ['bar']: {['baz']: qux}} = obj;`},
			{Code: `let {[foo]: foo} = obj;`},
			{Code: `let {['foo']: foo} = obj;`},
			{Code: `let {[foo]: bar} = obj;`},
			{Code: `function func({foo}) {}`},
			{Code: `function func({foo: bar}) {}`},
			{Code: `function func({foo: bar, baz: qux}) {}`},
			{Code: `({foo}) => {}`},
			{Code: `({foo: bar}) => {}`},
			{Code: `({foo: bar, baz: qui}) => {}`},

			// ---- Imports ----
			{Code: `import * as foo from 'foo';`},
			{Code: `import foo from 'foo';`},
			{Code: `import {foo} from 'foo';`},
			{Code: `import {foo as bar} from 'foo';`},
			{Code: `import {foo as bar, baz as qux} from 'foo';`},
			{Code: `import {'foo' as bar} from 'baz';`},

			// ---- Exports ----
			{Code: `export {foo} from 'foo';`},
			{Code: `var foo = 0;export {foo as bar};`},
			{Code: `var foo = 0; var baz = 0; export {foo as bar, baz as qux};`},
			{Code: `export {foo as bar} from 'foo';`},
			{Code: `export {foo as bar, baz as qux} from 'foo';`},
			{Code: `var foo = 0; export {foo as 'bar'};`},
			{Code: `export {foo as 'bar'} from 'baz';`},
			{Code: `export {'foo' as bar} from 'baz';`},
			{Code: `export {'foo' as 'bar'} from 'baz';`},
			{Code: `export {'' as ' '} from 'baz';`},
			{Code: `export {' ' as ''} from 'baz';`},
			{Code: `export {'foo'} from 'bar';`},

			// ---- Rest elements ----
			{Code: `const {...stuff} = myObject;`},
			{Code: `const {foo, ...stuff} = myObject;`},
			{Code: `const {foo: bar, ...stuff} = myObject;`},

			// ---- { ignoreDestructuring: true } ----
			{Code: `let {foo: foo} = obj;`, Options: []any{map[string]interface{}{"ignoreDestructuring": true}}},
			{Code: `let {foo: foo, bar: baz} = obj;`, Options: []any{map[string]interface{}{"ignoreDestructuring": true}}},
			{Code: `let {foo: foo, bar: bar} = obj;`, Options: []any{map[string]interface{}{"ignoreDestructuring": true}}},
			{Code: `({foo: foo} = obj); for ({bar: bar} of values) {}`, Options: []any{map[string]interface{}{"ignoreDestructuring": true}}},

			// ---- { ignoreImport: true } ----
			{Code: `import {foo as foo} from 'foo';`, Options: []any{map[string]interface{}{"ignoreImport": true}}},
			{Code: `import {foo as foo, bar as baz} from 'foo';`, Options: []any{map[string]interface{}{"ignoreImport": true}}},
			{Code: `import {foo as foo, bar as bar} from 'foo';`, Options: []any{map[string]interface{}{"ignoreImport": true}}},

			// ---- { ignoreExport: true } ----
			{Code: `var foo = 0;export {foo as foo};`, Options: []any{map[string]interface{}{"ignoreExport": true}}},
			{Code: `var foo = 0;var bar = 0;export {foo as foo, bar as baz};`, Options: []any{map[string]interface{}{"ignoreExport": true}}},
			{Code: `var foo = 0;var bar = 0;export {foo as foo, bar as bar};`, Options: []any{map[string]interface{}{"ignoreExport": true}}},
			{Code: `export {foo as foo} from 'foo';`, Options: []any{map[string]interface{}{"ignoreExport": true}}},
			{Code: `export {foo as foo, bar as baz} from 'foo';`, Options: []any{map[string]interface{}{"ignoreExport": true}}},
			{Code: `export {foo as foo, bar as bar} from 'foo';`, Options: []any{map[string]interface{}{"ignoreExport": true}}},

			// When every category is ignored, Run returns no listeners.
			{
				Code: `import {foo as foo} from 'mod';
export {foo as foo};
const {foo: foo} = value;
({foo: foo} = value);`,
				Options: map[string]interface{}{
					"ignoreDestructuring": true,
					"ignoreImport":        true,
					"ignoreExport":        true,
				},
			},

			// ---- Extra coverage beyond ESLint's suite ----
			// Numeric keys can't collide with identifier bindings — no rename.
			{Code: `let {0: foo} = obj;`},
			// Empty options object behaves the same as no options at all —
			// all three flags default to false.
			{Code: `let {foo} = obj;`, Options: []any{map[string]interface{}{}}},
			// Options explicitly set to false — same as defaults.
			{
				Code: `let {foo: bar} = obj;`,
				Options: []any{map[string]interface{}{
					"ignoreDestructuring": false,
					"ignoreImport":        false,
					"ignoreExport":        false,
				}},
			},
			// Array destructuring has no propertyName, so never triggers.
			{Code: `let [foo, bar] = arr;`},
			{Code: `let [{foo}] = arr;`},
			// Plain object literal — not an assignment target, don't touch.
			{Code: `const x = {foo: foo};`},
			{Code: `const y = {foo: foo, bar: bar};`},
			{Code: `const z = {...obj, foo: foo};`},
			// RHS of assignment — not an assignment pattern.
			{Code: `x = {foo: foo};`},
			// Default initializers and iteration RHS expressions are ordinary expressions.
			{Code: `({foo = {bar: bar}} = obj);`},
			{Code: `for ({foo = {bar: bar}} of arr) {}`},
			{Code: `[{a: b} = {foo: foo}] = arr;`},
			{Code: `for (const x of [{foo: foo}]) {}`},
			// TS: destructuring with a type annotation still supports shorthand.
			{Code: `const {foo}: {foo: string} = obj;`},
			{Code: `function fn({foo: bar}: {foo: string}) {}`},
			// TS: type-only imports/exports without rename.
			{Code: `import type {foo as bar} from 'foo';`},
			{Code: `import {type foo as bar} from 'foo';`},
			{Code: `export type {foo as bar};`, Options: []any{map[string]interface{}{}}},
		},
		[]rule_tester.InvalidTestCase{
			// ---- Destructuring (declarations) — basic ----
			// Full Line/Column/EndLine/EndColumn position coverage for the
			// destructuring-declaration container.
			{
				Code:   `let {foo: foo} = obj;`,
				Output: []string{`let {foo} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 6, EndLine: 1, EndColumn: 14},
				},
			},
			// Assignment-pattern container — full position coverage.
			{
				Code:   `({foo: (foo)} = obj);`,
				Output: []string{`({foo} = obj);`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3, EndLine: 1, EndColumn: 13},
				},
			},
			{
				Code:   `let {\u0061: a} = obj;`,
				Output: []string{`let {a} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment a unnecessarily renamed.", Line: 1, Column: 6},
				},
			},
			{
				Code:   `let {a: \u0061} = obj;`,
				Output: []string{`let {\u0061} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment a unnecessarily renamed.", Line: 1, Column: 6},
				},
			},
			{
				Code:   `let {\u0061: \u0061} = obj;`,
				Output: []string{`let {\u0061} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment a unnecessarily renamed.", Line: 1, Column: 6},
				},
			},
			{
				// StringLiteral key with a unicode escape — decoded value is
				// "a", matches the identifier binding `a`.
				Code:   `let {'\u0061': a} = obj;`,
				Output: []string{`let {a} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment a unnecessarily renamed.", Line: 1, Column: 6},
				},
			},
			{
				Code:   `let {a, foo: foo} = obj;`,
				Output: []string{`let {a, foo} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code:   `let {foo: foo, bar: baz} = obj;`,
				Output: []string{`let {foo, bar: baz} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 6},
				},
			},
			{
				Code:   `let {foo: bar, baz: baz} = obj;`,
				Output: []string{`let {foo: bar, baz} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment baz unnecessarily renamed.", Line: 1, Column: 16},
				},
			},
			{
				Code:   `let {foo: foo, bar: bar} = obj;`,
				Output: []string{`let {foo, bar} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 6},
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment bar unnecessarily renamed.", Line: 1, Column: 16},
				},
			},
			{
				Code:   `let {foo: {bar: bar}} = obj;`,
				Output: []string{`let {foo: {bar}} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment bar unnecessarily renamed.", Line: 1, Column: 12},
				},
			},
			{
				Code:   `let {foo: {bar: bar}, baz: baz} = obj;`,
				Output: []string{`let {foo: {bar}, baz} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment bar unnecessarily renamed.", Line: 1, Column: 12},
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment baz unnecessarily renamed.", Line: 1, Column: 23},
				},
			},

			// ---- String-literal keys ----
			{
				Code:   `let {'foo': foo} = obj;`,
				Output: []string{`let {foo} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 6},
				},
			},
			{
				Code:   `let {'foo': foo, 'bar': baz} = obj;`,
				Output: []string{`let {foo, 'bar': baz} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 6},
				},
			},
			{
				Code:   `let {'foo': bar, 'baz': baz} = obj;`,
				Output: []string{`let {'foo': bar, baz} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment baz unnecessarily renamed.", Line: 1, Column: 18},
				},
			},
			{
				Code:   `let {'foo': foo, 'bar': bar} = obj;`,
				Output: []string{`let {foo, bar} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 6},
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment bar unnecessarily renamed.", Line: 1, Column: 18},
				},
			},
			{
				Code:   `let {'foo': {'bar': bar}} = obj;`,
				Output: []string{`let {'foo': {bar}} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment bar unnecessarily renamed.", Line: 1, Column: 14},
				},
			},
			{
				Code:   `let {'foo': {'bar': bar}, 'baz': baz} = obj;`,
				Output: []string{`let {'foo': {bar}, baz} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment bar unnecessarily renamed.", Line: 1, Column: 14},
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment baz unnecessarily renamed.", Line: 1, Column: 27},
				},
			},

			// ---- Destructuring with defaults ----
			{
				Code:   `let {foo: foo = 1, 'bar': bar = 1, baz: baz} = obj;`,
				Output: []string{`let {foo = 1, bar = 1, baz} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 6},
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment bar unnecessarily renamed.", Line: 1, Column: 20},
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment baz unnecessarily renamed.", Line: 1, Column: 36},
				},
			},
			{
				Code:   `let {foo: {bar: bar = 1, 'baz': baz = 1}} = obj;`,
				Output: []string{`let {foo: {bar = 1, baz = 1}} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment bar unnecessarily renamed.", Line: 1, Column: 12},
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment baz unnecessarily renamed.", Line: 1, Column: 26},
				},
			},
			{
				Code:   `let {foo: {bar: bar = {}} = {}} = obj;`,
				Output: []string{`let {foo: {bar = {}} = {}} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment bar unnecessarily renamed.", Line: 1, Column: 12},
				},
			},

			// ---- Assignment-pattern edge cases ----
			{
				// Parenthesised target of an assignment-pattern — shorthand
				// properties can't carry parens around an identifier, so no fix.
				Code: `({foo: (foo) = a} = obj);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				Code:   `let {foo: foo = (a)} = obj;`,
				Output: []string{`let {foo = (a)} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 6},
				},
			},
			{
				Code:   `let {foo: foo = (a, b)} = obj;`,
				Output: []string{`let {foo = (a, b)} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 6},
				},
			},

			// ---- Destructuring in function parameters ----
			{
				Code:   `function func({foo: foo}) {}`,
				Output: []string{`function func({foo}) {}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 16},
				},
			},
			{
				Code:   `function func({foo: foo, bar: baz}) {}`,
				Output: []string{`function func({foo, bar: baz}) {}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 16},
				},
			},
			{
				Code:   `function func({foo: bar, baz: baz}) {}`,
				Output: []string{`function func({foo: bar, baz}) {}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment baz unnecessarily renamed.", Line: 1, Column: 26},
				},
			},
			{
				Code:   `function func({foo: foo, bar: bar}) {}`,
				Output: []string{`function func({foo, bar}) {}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 16},
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment bar unnecessarily renamed.", Line: 1, Column: 26},
				},
			},
			{
				Code:   `function func({foo: foo = 1, 'bar': bar = 1, baz: baz}) {}`,
				Output: []string{`function func({foo = 1, bar = 1, baz}) {}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 16},
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment bar unnecessarily renamed.", Line: 1, Column: 30},
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment baz unnecessarily renamed.", Line: 1, Column: 46},
				},
			},
			{
				Code:   `function func({foo: {bar: bar = 1, 'baz': baz = 1}}) {}`,
				Output: []string{`function func({foo: {bar = 1, baz = 1}}) {}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment bar unnecessarily renamed.", Line: 1, Column: 22},
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment baz unnecessarily renamed.", Line: 1, Column: 36},
				},
			},
			{
				Code:   `function func({foo: {bar: bar = {}} = {}}) {}`,
				Output: []string{`function func({foo: {bar = {}} = {}}) {}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment bar unnecessarily renamed.", Line: 1, Column: 22},
				},
			},

			// ---- Destructuring in arrow parameters ----
			{
				Code:   `({foo: foo}) => {}`,
				Output: []string{`({foo}) => {}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				Code:   `({foo: foo, bar: baz}) => {}`,
				Output: []string{`({foo, bar: baz}) => {}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				Code:   `({foo: bar, baz: baz}) => {}`,
				Output: []string{`({foo: bar, baz}) => {}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment baz unnecessarily renamed.", Line: 1, Column: 13},
				},
			},
			{
				Code:   `({foo: foo, bar: bar}) => {}`,
				Output: []string{`({foo, bar}) => {}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment bar unnecessarily renamed.", Line: 1, Column: 13},
				},
			},
			{
				Code:   `({foo: foo = 1, 'bar': bar = 1, baz: baz}) => {}`,
				Output: []string{`({foo = 1, bar = 1, baz}) => {}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment bar unnecessarily renamed.", Line: 1, Column: 17},
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment baz unnecessarily renamed.", Line: 1, Column: 33},
				},
			},
			{
				Code:   `({foo: {bar: bar = 1, 'baz': baz = 1}}) => {}`,
				Output: []string{`({foo: {bar = 1, baz = 1}}) => {}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment bar unnecessarily renamed.", Line: 1, Column: 9},
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment baz unnecessarily renamed.", Line: 1, Column: 23},
				},
			},
			{
				Code:   `({foo: {bar: bar = {}} = {}}) => {}`,
				Output: []string{`({foo: {bar = {}} = {}}) => {}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment bar unnecessarily renamed.", Line: 1, Column: 9},
				},
			},

			// ---- Rest element mixed with renames ----
			{
				Code:   `const {foo: foo, ...stuff} = myObject;`,
				Output: []string{`const {foo, ...stuff} = myObject;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 8},
				},
			},
			{
				Code:   `const {foo: foo, bar: baz, ...stuff} = myObject;`,
				Output: []string{`const {foo, bar: baz, ...stuff} = myObject;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 8},
				},
			},
			{
				Code:   `const {foo: foo, bar: bar, ...stuff} = myObject;`,
				Output: []string{`const {foo, bar, ...stuff} = myObject;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 8},
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment bar unnecessarily renamed.", Line: 1, Column: 18},
				},
			},

			// ---- Imports ----
			// Import container — full position coverage.
			{
				Code:   `import {foo as foo} from 'foo';`,
				Output: []string{`import {foo} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 9, EndLine: 1, EndColumn: 19},
				},
			},
			{
				Code:   `import {'foo' as foo} from 'foo';`,
				Output: []string{`import {foo} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code:   `import {\u0061 as a} from 'foo';`,
				Output: []string{`import {a} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import a unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code:   `import {a as \u0061} from 'foo';`,
				Output: []string{`import {\u0061} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import a unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code:   `import {\u0061 as \u0061} from 'foo';`,
				Output: []string{`import {\u0061} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import a unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code:   `import {foo as foo, bar as baz} from 'foo';`,
				Output: []string{`import {foo, bar as baz} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code:   `import {foo as bar, baz as baz} from 'foo';`,
				Output: []string{`import {foo as bar, baz} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import baz unnecessarily renamed.", Line: 1, Column: 21},
				},
			},
			{
				Code:   `import {foo as foo, bar as bar} from 'foo';`,
				Output: []string{`import {foo, bar} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 9},
					{MessageId: "unnecessarilyRenamed", Message: "Import bar unnecessarily renamed.", Line: 1, Column: 21},
				},
			},

			// ---- Exports ----
			// Export container — full position coverage.
			{
				Code:   `var foo = 0; export {foo as foo};`,
				Output: []string{`var foo = 0; export {foo};`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 22, EndLine: 1, EndColumn: 32},
				},
			},
			{
				Code:   `var foo = 0; export {foo as 'foo'};`,
				Output: []string{`var foo = 0; export {foo};`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 22},
				},
			},
			{
				Code:   `export {foo as 'foo'} from 'bar';`,
				Output: []string{`export {foo} from 'bar';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code:   `export {'foo' as foo} from 'bar';`,
				Output: []string{`export {'foo'} from 'bar';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code:   `export {'foo' as 'foo'} from 'bar';`,
				Output: []string{`export {'foo'} from 'bar';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code:   `export {' 👍 ' as ' 👍 '} from 'bar';`,
				Output: []string{`export {' 👍 '} from 'bar';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export  👍  unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code:   `export {'' as ''} from 'bar';`,
				Output: []string{`export {''} from 'bar';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export  unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code:   `var a = 0; export {a as \u0061};`,
				Output: []string{`var a = 0; export {a};`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export a unnecessarily renamed.", Line: 1, Column: 20},
				},
			},
			{
				Code:   `var \u0061 = 0; export {\u0061 as a};`,
				Output: []string{`var \u0061 = 0; export {\u0061};`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export a unnecessarily renamed.", Line: 1, Column: 25},
				},
			},
			{
				Code:   `var \u0061 = 0; export {\u0061 as \u0061};`,
				Output: []string{`var \u0061 = 0; export {\u0061};`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export a unnecessarily renamed.", Line: 1, Column: 25},
				},
			},
			{
				Code:   `var foo = 0; var bar = 0; export {foo as foo, bar as baz};`,
				Output: []string{`var foo = 0; var bar = 0; export {foo, bar as baz};`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 35},
				},
			},
			{
				Code:   `var foo = 0; var baz = 0; export {foo as bar, baz as baz};`,
				Output: []string{`var foo = 0; var baz = 0; export {foo as bar, baz};`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export baz unnecessarily renamed.", Line: 1, Column: 47},
				},
			},
			{
				Code:   `var foo = 0; var bar = 0;export {foo as foo, bar as bar};`,
				Output: []string{`var foo = 0; var bar = 0;export {foo, bar};`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 34},
					{MessageId: "unnecessarilyRenamed", Message: "Export bar unnecessarily renamed.", Line: 1, Column: 46},
				},
			},
			{
				Code:   `export {foo as foo} from 'foo';`,
				Output: []string{`export {foo} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code:   `export {a as \u0061} from 'foo';`,
				Output: []string{`export {a} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export a unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code:   `export {\u0061 as a} from 'foo';`,
				Output: []string{`export {\u0061} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export a unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code:   `export {\u0061 as \u0061} from 'foo';`,
				Output: []string{`export {\u0061} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export a unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code:   `export {foo as foo, bar as baz} from 'foo';`,
				Output: []string{`export {foo, bar as baz} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code:   `var foo = 0; var bar = 0; export {foo as bar, baz as baz} from 'foo';`,
				Output: []string{`var foo = 0; var bar = 0; export {foo as bar, baz} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export baz unnecessarily renamed.", Line: 1, Column: 47},
				},
			},
			{
				Code:   `export {foo as foo, bar as bar} from 'foo';`,
				Output: []string{`export {foo, bar} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 9},
					{MessageId: "unnecessarilyRenamed", Message: "Export bar unnecessarily renamed.", Line: 1, Column: 21},
				},
			},

			// ---- Comment preservation: destructuring ----
			{
				// Comment before the key — outside the property assignment, so
				// the fix still runs.
				Code:   `({/* comment */foo: foo} = {});`,
				Output: []string{`({/* comment */foo} = {});`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 16},
				},
			},
			{
				Code:   `({/* comment */foo: foo = 1} = {});`,
				Output: []string{`({/* comment */foo = 1} = {});`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 16},
				},
			},
			{
				Code:   `({foo, /* comment */bar: bar} = {});`,
				Output: []string{`({foo, /* comment */bar} = {});`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment bar unnecessarily renamed.", Line: 1, Column: 21},
				},
			},
			{
				// Comment between key and colon — would be lost, reject fix.
				Code: `({foo/**/ : foo} = {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				Code: `({foo/**/ : foo = 1} = {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				Code: `({foo /**/: foo} = {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				Code: `({foo /**/: foo = 1} = {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				Code: "({foo://\nfoo} = {});",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				// Comment between colon and value — would be lost, reject fix.
				Code: `({foo: /**/foo} = {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				// Parenthesised value with leading comment inside parens — still lost.
				Code: `({foo: (/**/foo)} = {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				Code: `({foo: (foo/**/)} = {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				Code: "({foo: (foo //\n)} = {});",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				Code: `({foo: /**/foo = 1} = {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				Code: `({foo: (/**/foo) = 1} = {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				Code: `({foo: (foo/**/) = 1} = {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				// Comment after the value is outside the property range — fix applies.
				Code:   `({foo: foo/* comment */} = {});`,
				Output: []string{`({foo/* comment */} = {});`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				Code:   "({foo: foo//comment\n,bar} = {});",
				Output: []string{"({foo//comment\n,bar} = {});"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				// Comment inside the AssignmentPattern — preserved by the fix.
				Code:   `({foo: foo/* comment */ = 1} = {});`,
				Output: []string{`({foo/* comment */ = 1} = {});`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				Code:   "({foo: foo // comment\n = 1} = {});",
				Output: []string{"({foo // comment\n = 1} = {});"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				Code:   `({foo: foo = /* comment */ 1} = {});`,
				Output: []string{`({foo = /* comment */ 1} = {});`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				Code:   "({foo: foo = // comment\n 1} = {});",
				Output: []string{"({foo = // comment\n 1} = {});"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				Code:   `({foo: foo = (1/* comment */)} = {});`,
				Output: []string{`({foo = (1/* comment */)} = {});`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},

			// ---- Comment preservation: import specifiers ----
			{
				Code:   `import {/* comment */foo as foo} from 'foo';`,
				Output: []string{`import {/* comment */foo} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 22},
				},
			},
			{
				Code:   `import {foo,/* comment */bar as bar} from 'foo';`,
				Output: []string{`import {foo,/* comment */bar} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import bar unnecessarily renamed.", Line: 1, Column: 26},
				},
			},
			{
				Code: `import {foo/**/ as foo} from 'foo';`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code: `import {foo /**/as foo} from 'foo';`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code: "import {foo //\nas foo} from 'foo';",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code: `import {foo as/**/foo} from 'foo';`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code:   `import {foo as foo/* comment */} from 'foo';`,
				Output: []string{`import {foo/* comment */} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 9},
				},
			},
			{
				Code:   `import {foo as foo/* comment */,bar} from 'foo';`,
				Output: []string{`import {foo/* comment */,bar} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 9},
				},
			},

			// ---- Comment preservation: export specifiers ----
			{
				Code:   `let foo; export {/* comment */foo as foo};`,
				Output: []string{`let foo; export {/* comment */foo};`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 31},
				},
			},
			{
				Code:   `let foo, bar; export {foo,/* comment */bar as bar};`,
				Output: []string{`let foo, bar; export {foo,/* comment */bar};`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export bar unnecessarily renamed.", Line: 1, Column: 40},
				},
			},
			{
				Code: `let foo; export {foo/**/as foo};`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 18},
				},
			},
			{
				Code: `let foo; export {foo as/**/ foo};`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 18},
				},
			},
			{
				Code: `let foo; export {foo as /**/foo};`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 18},
				},
			},
			{
				Code: "let foo; export {foo as//comment\n foo};",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 18},
				},
			},
			{
				Code:   `let foo; export {foo as foo/* comment*/};`,
				Output: []string{`let foo; export {foo/* comment*/};`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 18},
				},
			},
			{
				Code:   `let foo, bar; export {foo as foo/* comment*/,bar};`,
				Output: []string{`let foo, bar; export {foo/* comment*/,bar};`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 23},
				},
			},
			{
				Code:   "let foo, bar; export {foo as foo//comment\n,bar};",
				Output: []string{"let foo, bar; export {foo//comment\n,bar};"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 23},
				},
			},

			// ---- Extra coverage: real-world scenarios beyond ESLint's suite ----

			// Multi-line destructuring — the report's position must track the
			// actual line the BindingElement sits on, not the enclosing
			// statement. Full position coverage (required per port-rule guide).
			{
				Code: `let {
  foo: foo,
  bar: baz
} = obj;`,
				Output: []string{`let {
  foo,
  bar: baz
} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 2, Column: 3, EndLine: 2, EndColumn: 11},
				},
			},
			// Multi-line assignment pattern.
			{
				Code: `({
  foo: foo,
  bar: baz
} = obj);`,
				Output: []string{`({
  foo,
  bar: baz
} = obj);`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 2, Column: 3},
				},
			},
			// Nested assignment pattern — the linter's allow-pattern traversal
			// propagates through the outer property into the inner object.
			{
				Code:   `({a: {foo: foo}} = obj);`,
				Output: []string{`({a: {foo}} = obj);`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 7},
				},
			},
			// Parentheses and TS non-null expressions can wrap a nested target.
			{
				Code:   `({a: (({foo: foo})!)} = obj);`,
				Output: []string{`({a: (({foo})!)} = obj);`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed."},
				},
			},
			// Array-containing-object assignment pattern.
			{
				Code:   `[{foo: foo}] = arr;`,
				Output: []string{`[{foo}] = arr;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			// `for-of` with object destructuring as the iteration target.
			{
				Code:   `for ({foo: foo} of arr) {}`,
				Output: []string{`for ({foo} of arr) {}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 7},
				},
			},
			// `for-in` can also use a nested assignment pattern as its target.
			{
				Code:   `for ([{foo: foo}] in arr) {}`,
				Output: []string{`for ([{foo}] in arr) {}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 8},
				},
			},
			// Only walk the iteration target. The object literal in the default
			// value is an expression and must not be treated as a nested pattern.
			{
				Code:   `for ({outer: {inner: inner}, kept: kept = {ignored: ignored}} of arr) {}`,
				Output: []string{`for ({outer: {inner}, kept = {ignored: ignored}} of arr) {}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment inner unnecessarily renamed."},
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment kept unnecessarily renamed."},
				},
			},
			// Default-value targets inside destructuring assignments and loops.
			{
				Code:   `[{foo: foo} = {bar: bar}] = arr;`,
				Output: []string{`[{foo} = {bar: bar}] = arr;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 3},
				},
			},
			{
				Code:   `({a: {foo: foo} = {bar: bar}} = obj);`,
				Output: []string{`({a: {foo} = {bar: bar}} = obj);`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 7},
				},
			},
			{
				Code:   `for ({a: {foo: foo} = {bar: bar}} of arr) {}`,
				Output: []string{`for ({a: {foo} = {bar: bar}} of arr) {}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 11},
				},
			},
			// Parenthesized and TS assertion wrappers propagate pattern context cleanly.
			{
				Code:   `for (({foo: foo}) of arr) {}`,
				Output: []string{`for (({foo}) of arr) {}`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 8},
				},
			},
			{
				Code:   `({a: ({foo: foo} as any)} = obj);`,
				Output: []string{`({a: ({foo} as any)} = obj);`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 8},
				},
			},
			{
				Code:   `({a: ({foo: foo} satisfies any)} = obj);`,
				Output: []string{`({a: ({foo} satisfies any)} = obj);`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 8},
				},
			},
			{
				Code:   `({a: (<any>{foo: foo})} = obj);`,
				Output: []string{`({a: (<any>{foo})} = obj);`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 13},
				},
			},
			// TS: destructuring with a type annotation — the annotation is
			// attached to the VariableDeclaration, not the BindingElement, so
			// the autofix range is unaffected.
			{
				Code:   `const {foo: foo}: {foo: string} = obj;`,
				Output: []string{`const {foo}: {foo: string} = obj;`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Destructuring assignment foo unnecessarily renamed.", Line: 1, Column: 8},
				},
			},
			// TS: type-only import with useless rename.
			{
				Code:   `import type {foo as foo} from 'foo';`,
				Output: []string{`import type {foo} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 14},
				},
			},
			// TS: inline `type` modifier on individual import/export specifiers
			// must be preserved in autofix (matching ESLint PR #21527).
			{
				Code:   `import {type foo as foo} from 'foo';`,
				Output: []string{`import {type foo} from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 9, EndLine: 1, EndColumn: 24},
				},
			},
			{
				Code:   `import { type foo as foo, type bar as baz } from 'foo';`,
				Output: []string{`import { type foo, type bar as baz } from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 10},
				},
			},
			{
				Code:   `import { type "foo" as foo } from 'foo';`,
				Output: []string{`import { type foo } from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 10},
				},
			},
			{
				// Without whitespace between `type` and string literal, keeping
				// the identifier must insert a space so `type` and `foo` do not
				// merge into a single identifier.
				Code:   `import { type"foo" as foo } from 'foo';`,
				Output: []string{`import { type foo } from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 10},
				},
			},
			{
				Code:   `import { type'foo' as \u0066oo } from 'foo';`,
				Output: []string{`import { type \u0066oo } from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 10},
				},
			},
			{
				// Comments between `type` and PropertyName sit before the fix
				// range and are preserved cleanly.
				Code:   `import { type /* comment */ foo as foo } from 'foo';`,
				Output: []string{`import { type /* comment */ foo } from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 10},
				},
			},
			{
				Code:   "import {\n  type // comment\n  foo as foo\n} from 'foo';",
				Output: []string{"import {\n  type // comment\n  foo\n} from 'foo';"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 2, Column: 3},
				},
			},
			{
				Code:   `import { type/* comment */"foo" as foo } from 'foo';`,
				Output: []string{`import { type/* comment */foo } from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 10},
				},
			},
			{
				// Comments between PropertyName and `as`/local would be lost,
				// so the fix is suppressed while the diagnostic still reports.
				Code: `import { type foo /* comment */ as foo } from 'foo';`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import foo unnecessarily renamed.", Line: 1, Column: 10},
				},
			},
			{
				Code:   `import { type as as as } from 'foo';`,
				Output: []string{`import { type as } from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import as unnecessarily renamed.", Line: 1, Column: 10},
				},
			},
			{
				Code:   `import { type type as type } from 'foo';`,
				Output: []string{`import { type type } from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Import type unnecessarily renamed.", Line: 1, Column: 10},
				},
			},
			{
				Code:   `type Foo = string; export { type Foo as Foo };`,
				Output: []string{`type Foo = string; export { type Foo };`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export Foo unnecessarily renamed.", Line: 1, Column: 29, EndLine: 1, EndColumn: 44},
				},
			},
			{
				Code:   `export { type foo as foo } from 'foo';`,
				Output: []string{`export { type foo } from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 10},
				},
			},
			{
				Code:   `type foo = string; export { type foo as "foo" };`,
				Output: []string{`type foo = string; export { type foo };`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 29},
				},
			},
			{
				Code:   `export { type "foo" as foo } from 'foo';`,
				Output: []string{`export { type "foo" } from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 10},
				},
			},
			{
				Code:   `export { type "foo" as "foo" } from 'foo';`,
				Output: []string{`export { type "foo" } from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 10},
				},
			},
			{
				Code:   `export { type /* comment */ foo as foo } from 'foo';`,
				Output: []string{`export { type /* comment */ foo } from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 10},
				},
			},
			{
				Code: `export { type foo as /* comment */ foo } from 'foo';`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export foo unnecessarily renamed.", Line: 1, Column: 10},
				},
			},
			{
				Code:   `export { type as as as } from 'foo';`,
				Output: []string{`export { type as } from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export as unnecessarily renamed.", Line: 1, Column: 10},
				},
			},
			{
				// Comment-like text inside string-literal export names must not
				// be mistaken for real comments.
				Code:   `export { '/*' as '/*' } from 'foo';`,
				Output: []string{`export { '/*' } from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export /* unnecessarily renamed.", Line: 1, Column: 10},
				},
			},
			{
				Code:   `export { type '/*' as '/*' } from 'foo';`,
				Output: []string{`export { type '/*' } from 'foo';`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export /* unnecessarily renamed.", Line: 1, Column: 10},
				},
			},
			// TS: type-only export with useless rename.
			{
				Code:   `type Foo = string; export type {Foo as Foo};`,
				Output: []string{`type Foo = string; export type {Foo};`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessarilyRenamed", Message: "Export Foo unnecessarily renamed.", Line: 1, Column: 33},
				},
			},
		},
	)
}

func TestNoUselessRenameEditDemand(t *testing.T) {
	t.Parallel()

	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	program, sourceFile, err := helper.CreateTestProgram(
		`import { imported as imported } from 'module';
export { imported as imported };
const { binding: binding = fallback } = input;
({ assigned: assigned = fallback, parenthesized: (parenthesized) = fallback } = input);
({ commented/**/: commented } = input);`,
		"no-useless-rename-edit-demand.ts",
		"tsconfig.json",
	)
	if err != nil {
		t.Fatal(err)
	}

	run := func(demand rule.EditDemand) []rule.RuleDiagnostic {
		t.Helper()
		var diagnostics []rule.RuleDiagnostic
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program:     lintprogram.NewFromCompiler(program),
			File:        sourceFile.FileName().AsString(),
			HasTypeInfo: true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     NoUselessRenameRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return NoUselessRenameRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: demand,
				Report: func(diagnostic rule.RuleDiagnostic) {
					diagnostics = append(diagnostics, diagnostic)
				},
			},
		})
		if len(diagnostics) != 6 {
			t.Fatalf("demand %d: diagnostics = %d, want 6", demand, len(diagnostics))
		}
		return diagnostics
	}

	diagnosticsOnly := run(rule.EditDemandNone)
	autofixOnly := run(rule.EditDemandAutofix)
	suggestionOnly := run(rule.EditDemandSuggestion)
	allEdits := run(rule.EditDemandAll)
	wantFixText := []string{"imported", "imported", "binding = fallback", "assigned = fallback", "", ""}

	withoutEdits := func(diagnostic rule.RuleDiagnostic) rule.RuleDiagnostic {
		diagnostic.FixesPtr = nil
		diagnostic.Suggestions = nil
		return diagnostic
	}
	for index, wantText := range wantFixText {
		wantIdentity := withoutEdits(allEdits[index])
		for demand, diagnostics := range map[rule.EditDemand][]rule.RuleDiagnostic{
			rule.EditDemandNone:       diagnosticsOnly,
			rule.EditDemandAutofix:    autofixOnly,
			rule.EditDemandSuggestion: suggestionOnly,
		} {
			if got := withoutEdits(diagnostics[index]); !reflect.DeepEqual(got, wantIdentity) {
				t.Errorf("demand %d changed diagnostic %d:\ngot  %#v\nwant %#v", demand, index, got, wantIdentity)
			}
		}

		if diagnosticsOnly[index].FixesPtr != nil || suggestionOnly[index].FixesPtr != nil {
			t.Fatalf("diagnostic %d: non-autofix demand materialized fixes", index)
		}
		for _, diagnostics := range [][]rule.RuleDiagnostic{
			diagnosticsOnly,
			autofixOnly,
			suggestionOnly,
			allEdits,
		} {
			if diagnostics[index].Suggestions != nil {
				t.Fatalf("diagnostic %d: autofix-only rule materialized suggestions", index)
			}
		}

		for demand, diagnostics := range map[rule.EditDemand][]rule.RuleDiagnostic{
			rule.EditDemandAutofix: autofixOnly,
			rule.EditDemandAll:     allEdits,
		} {
			fixes := diagnostics[index].FixesPtr
			if wantText == "" {
				if fixes != nil {
					t.Fatalf("demand %d diagnostic %d: unexpected fixes %#v", demand, index, *fixes)
				}
				continue
			}
			if fixes == nil || len(*fixes) != 1 || (*fixes)[0].Text != wantText {
				t.Fatalf("demand %d diagnostic %d: fixes = %#v, want one fix with text %q", demand, index, fixes, wantText)
			}
		}
		if !reflect.DeepEqual(autofixOnly[index].FixesPtr, allEdits[index].FixesPtr) {
			t.Errorf("diagnostic %d: autofix and all-edit fixes differ", index)
		}
	}
}
