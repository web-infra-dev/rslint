package no_require_imports

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	ruleschema "github.com/web-infra-dev/rslint/internal/rule/schema"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoRequireImportsRule(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoRequireImportsRule, []rule_tester.ValidTestCase{
		// ES6 imports are valid
		{Code: "import { l } from 'lib';"},
		{Code: "var lib3 = load('not_an_import');"},
		{Code: "var lib4 = lib2.subImport;"},
		{Code: "var lib7 = 700;"},
		{Code: "import lib9 = lib2.anotherSubImport;"},
		{Code: "import lib10 from 'lib10';"},
		{Code: "var lib3 = load?.('not_an_import');"},

		// Local require should be allowed
		{Code: `
import { createRequire } from 'module';
const require = createRequire();
require('remark-preset-prettier');
		`},
		{Code: `
function load(require: (id: string) => unknown) {
  return require('package');
}
		`},
		{Code: `
function load({ require }: { require: (id: string) => unknown }) {
  return require('package');
}
		`},
		{Code: `
try {
  run();
} catch (require) {
  require('package');
}
		`},
		{Code: `
import require from 'custom-loader';
require('package');
		`},
		{Code: `
function require(id: string): unknown {
  return id;
}
require('package');
		`},
		{Code: `
{
  require('package');
  const require = customRequire;
}
		`},
		{Code: `
const loader = function require() {
  return require('package');
};
		`},
		{Code: `
const Loader = class require {
  static load() {
    return require('package');
  }
};
		`},
		{Code: `
const require = customRequire;
function load(value = require('package')) {
  return value;
}
		`},
		{Code: `
function load(require = require('package')) {
  return require;
}
		`},

		// Allow patterns
		{
			Code:    "const pkg = require('./package.json');",
			Options: map[string]interface{}{"allow": []interface{}{"/package\\.json$"}},
		},
		{
			Code:    "const pkg = require('../package.json');",
			Options: map[string]interface{}{"allow": []interface{}{"/package\\.json$"}},
		},
		{
			Code:    "const pkg = require(`./package.json`);",
			Options: map[string]interface{}{"allow": []interface{}{"/package\\.json$"}},
		},
		{
			Code:    "const pkg = require('../packages/package.json');",
			Options: map[string]interface{}{"allow": []interface{}{"/package\\.json$"}},
		},
		{
			Code:    "import pkg = require('../packages/package.json');",
			Options: map[string]interface{}{"allow": []interface{}{"/package\\.json$"}},
		},
		{
			Code:    "import pkg = require('data.json');",
			Options: map[string]interface{}{"allow": []interface{}{"\\.json$"}},
		},
		{
			Code:    "import pkg = require('some-package');",
			Options: map[string]interface{}{"allow": []interface{}{"^some-package$"}},
		},

		// AllowAsImport option
		{
			Code:    "import foo = require('foo');",
			Options: map[string]interface{}{"allowAsImport": true},
		},
		{
			Code: `
let require = bazz;
trick(require('foo'));
			`,
			Options: map[string]interface{}{"allowAsImport": true},
		},
		{
			Code: `
let require = bazz;
const foo = require('./foo.json') as Foo;
			`,
			Options: map[string]interface{}{"allowAsImport": true},
		},
		{
			Code: `
let require = bazz;
const foo: Foo = require('./foo.json').default;
			`,
			Options: map[string]interface{}{"allowAsImport": true},
		},
		{
			Code: `
let require = bazz;
const foo = <Foo>require('./foo.json');
			`,
			Options: map[string]interface{}{"allowAsImport": true},
		},
		{
			Code: `
let require = bazz;
const configValidator = new Validator(require('./a.json'));
configValidator.addSchema(require('./a.json'));
			`,
			Options: map[string]interface{}{"allowAsImport": true},
		},
		{
			Code: `
let require = bazz;
require('foo');
			`,
			Options: map[string]interface{}{"allowAsImport": true},
		},
		{
			Code: `
let require = bazz;
require?.('foo');
			`,
			Options: map[string]interface{}{"allowAsImport": true},
		},
		{
			Code: `
import { createRequire } from 'module';
const require = createRequire();
require('remark-preset-prettier');
			`,
			Options: map[string]interface{}{"allowAsImport": true},
		},
	}, []rule_tester.InvalidTestCase{
		// Basic require() calls
		{
			Code: "var lib = require('lib');",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    11,
				},
			},
		},
		{
			Code: "let lib2 = require('lib2');",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    12,
				},
			},
		},
		{
			Code: `
var lib5 = require('lib5'),
  lib6 = require('lib6');
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      2,
					Column:    12,
				},
				{
					MessageId: "noRequireImports",
					Line:      3,
					Column:    10,
				},
			},
		},
		{
			Code: `
function load(require: (id: string) => unknown) {
  require('local');
}
require('global');
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      5,
					Column:    1,
				},
			},
		},
		{
			Code: `
{
  const require = customRequire;
  require('local');
}
require('global');
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      6,
					Column:    1,
				},
			},
		},
		{
			Code: `
type require = (id: string) => unknown;
require('global');
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      3,
					Column:    1,
				},
			},
		},
		{
			Code: `
function load(
  value = require('global'),
) {
  const require = customRequire;
  return value;
}
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      3,
					Column:    11,
				},
			},
		},
		{
			Code:    "require('global');",
			Globals: map[string]any{"require": "readonly"},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    1,
				},
			},
		},

		// import = require() style
		{
			Code: "import lib8 = require('lib8');",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    15,
				},
			},
		},

		// Optional chaining
		{
			Code: "var lib = require?.('lib');",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    11,
				},
			},
		},
		{
			Code: "let lib2 = require?.('lib2');",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    12,
				},
			},
		},
		{
			Code: `
var lib5 = require?.('lib5'),
  lib6 = require?.('lib6');
			`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      2,
					Column:    12,
				},
				{
					MessageId: "noRequireImports",
					Line:      3,
					Column:    10,
				},
			},
		},

		// Disallowed even with allow patterns that don't match
		{
			Code: "const pkg = require('./package.json');",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    13,
				},
			},
		},
		{
			Code:    "const pkg = require('./package.jsonc');",
			Options: map[string]interface{}{"allow": []interface{}{"/package\\.json$"}},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    13,
				},
			},
		},
		{
			Code:    "const pkg = require(`./package.jsonc`);",
			Options: map[string]interface{}{"allow": []interface{}{"/package\\.json$"}},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    13,
				},
			},
		},
		{
			Code: "import pkg = require('./package.json');",
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    14,
				},
			},
		},
		{
			Code:    "import pkg = require('./package.jsonc');",
			Options: map[string]interface{}{"allow": []interface{}{"/package\\.json$"}},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    14,
				},
			},
		},
		{
			Code:    "import pkg = require('./package.json');",
			Options: map[string]interface{}{"allow": []interface{}{"^some-package$"}},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    14,
				},
			},
		},

		// With allowAsImport but not import = require
		{
			Code:    "var foo = require?.('foo');",
			Options: map[string]interface{}{"allowAsImport": true},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    11,
				},
			},
		},
		{
			Code:    "let foo = trick(require?.('foo'));",
			Options: map[string]interface{}{"allowAsImport": true},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    17,
				},
			},
		},
		{
			Code:    "trick(require('foo'));",
			Options: map[string]interface{}{"allowAsImport": true},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    7,
				},
			},
		},
		{
			Code:    "const foo = require('./foo.json') as Foo;",
			Options: map[string]interface{}{"allowAsImport": true},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    13,
				},
			},
		},
		{
			Code:    "const foo: Foo = require('./foo.json').default;",
			Options: map[string]interface{}{"allowAsImport": true},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    18,
				},
			},
		},
		{
			Code:    "const foo = <Foo>require('./foo.json');",
			Options: map[string]interface{}{"allowAsImport": true},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    18,
				},
			},
		},
		{
			Code: `
const configValidator = new Validator(require('./a.json'));
configValidator.addSchema(require('./a.json'));
			`,
			Options: map[string]interface{}{"allowAsImport": true},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      2,
					Column:    39,
				},
				{
					MessageId: "noRequireImports",
					Line:      3,
					Column:    27,
				},
			},
		},
		{
			Code:    "require(foo);",
			Options: map[string]interface{}{"allowAsImport": true},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    1,
				},
			},
		},
		{
			Code:    "require?.(foo);",
			Options: map[string]interface{}{"allowAsImport": true},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    1,
				},
			},
		},
	})
}

// TestNoRequireImportsAllowSchema locks in that each `allow` entry is
// validated as a regex. The rule compiles every entry to match import paths,
// so an unparsable one would otherwise be dropped and that path would keep
// reporting. Upstream's schema declares a plain array of strings.
func TestNoRequireImportsAllowSchema(t *testing.T) {
	invalid := []any{map[string]any{"allow": []any{"("}}}
	if err := ruleschema.Validate(NoRequireImportsRule.Schema, invalid); err == nil {
		t.Error("expected an invalid allow pattern to fail schema validation")
	}
	valid := []any{map[string]any{"allow": []any{"/package\\.json$"}}}
	if err := ruleschema.Validate(NoRequireImportsRule.Schema, valid); err != nil {
		t.Errorf("expected a valid allow pattern to pass schema validation, got: %v", err)
	}
}

// TestNoRequireImportsAllowLookahead locks in that `allow` patterns are
// matched with the same ECMAScript regex engine the schema validates them
// against (regexp2), not Go's RE2. RE2 cannot compile lookahead, so a
// JS-only pattern that passes schema validation would otherwise silently
// fail to compile and never allow anything.
func TestNoRequireImportsAllowLookahead(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoRequireImportsRule, []rule_tester.ValidTestCase{
		{Code: "require('foo');", Options: map[string]interface{}{"allow": []interface{}{"^(?!bar)"}}},
	}, []rule_tester.InvalidTestCase{
		{
			Code:    "require('barbaz');",
			Options: map[string]interface{}{"allow": []interface{}{"^(?!bar)"}},
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noRequireImports",
					Line:      1,
					Column:    1,
				},
			},
		},
	})
}
