// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/prefer-string-match-all.js
import { RuleTester } from '../rule-tester';

const tester = new RuleTester();

const diagnostic = {
  messageId: 'prefer-string-match-all',
  message: 'Prefer `String#matchAll()` over a `RegExp#exec()` loop.',
};

tester.run('prefer-string-match-all', null as never, {
  valid: [
    ...[
      // No previous declaration
      'while ((match = regexp.exec(string)) !== null) {}',

      // Not `let match;`
      'var match;\nwhile ((match = regexp.exec(string)) !== null) {}',
      'let match = undefined;\nwhile ((match = regexp.exec(string)) !== null) {}',
      'let match, other;\nwhile ((match = regexp.exec(string)) !== null) {}',

      // Non-global or unknown regexp
      "const regexp = /foo/;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
      "const regexp = /foo/y;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
      "const regexp = new RegExp('foo', flags);\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
      "const options = {flags: 'g'};\nObject.defineProperty(options, 'flags', {get() { return ''; }});\nconst regexp = new RegExp('foo', options.flags);\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
      "const options = {flags: 'g'};\nObject.defineProperty(options, 'flags', {get() { return ''; }});\nconst flags = options.flags;\nconst regexp = new RegExp('foo', flags);\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
      "const object = {value: 'foo'};\nObject.defineProperty(object, 'value', {get() { return {toString() { return 'bar'; }}; }});\nconst regexp = /foo/g;\nconst string = object.value;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
      "const regexp = /(?:)/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
      "const regexp = /^/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
      "const regexp = new RegExp('', 'g');\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
      "const regexp = /(?=foo)/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
      "const regexp = /(?<=foo)/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
      "const regexp = /[\\q{}]/gv;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
      "const regexp = /[\\q{a|}]/gv;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
      "const regexp = /[\\q{a}]/gv;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
      "const regexp = /[[\\q{}]--[a]]/gv;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
      "const regexp = /foo/g;\nconst string = 'foofoo';\n\nfunction run() {\n\tlet match;\n\twhile ((match = regexp.exec(string)) !== null) {\n\t\treturn match.index;\n\t}\n}",
      'let match;\nwhile ((match = regexp.exec(string)) !== null) {}',
      'let match;\nwhile ((match = /foo/g.exec(string)) !== null) {\n\tconsole.log(match);\n}',

      // Unsupported `exec()` shapes
      "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp?.exec(string)) !== null) {}",
      "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp[exec](string)) !== null) {}",
      "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(...[string])) !== null) {}",

      // Behavior-sensitive cases
      "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}\nconsole.log(match);",
      "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tmatch = nextMatch;\n}",
      "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tcallbacks.push(() => match);\n}",
      "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(regexp);\n}",
      "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}\nconsole.log(regexp);",
      "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(regexp.lastIndex);\n}",
      'const regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(getString())) !== null) {}',
      'const regexp = getRegexp();\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}',
      'const alias = /foo/g;\nconst regexp = alias;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(alias.lastIndex);\n}',
      "const regexp = /foo/g;\nconst string = 'foofoo';\nconst alias = regexp;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
      'const regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(foo || bar)) !== null) {}',
      'const regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(object.string)) !== null) {}',
      'const regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(object?.string)) !== null) {}',
      "const regexp = /foo/g;\nlet string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tstring = '';\n}",
      "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tcallbacks.push(class {\n\t\tvalue = match.index;\n\t});\n}",
      'const regexp = /foo/g;\nconst value = 123_123;\nlet match;\nwhile ((match = regexp.exec(value)) !== null) {}',
      'const regexp = /foo/g;\nconst string = maybeNumber();\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}',
      "var regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(globalThis.regexp.lastIndex);\n}",
      'const regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(123_123)) !== null) {}',
      "const regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec('foofoo')) !== null) {\n\tconsole.log(match);\n}",
      "const string = 'foofoo';\nconst match = string.match(/foo/g);",

      // Not a matching condition
      'const regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(string)) === null) {}',
      // Labeled loop
      "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nloop: while ((match = regexp.exec(string)) !== null) {}",
      // Undeclared string
      'const regexp = /foo/g;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}',
      // String from a potentially mutable member
      "const regexp = /foo/g;\nconst object = {text: 'foofoo'};\nconst string = object.text;\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
      // Redeclared regexp
      "var regexp = /foo/g;\nvar regexp = /bar/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
      // Backreference can match an empty string
      "const regexp = /(a)|\\1/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
    ].map((code) => ({ code, filename: 'file.js' })),
  ],
  invalid: [
    ...[
      "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
      "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile (null !== (match = regexp.exec(string))) {\n\tconsole.log(match);\n}",
      "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) != null) {\n\tconsole.log(match);\n}",
      "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile (null != (match = regexp.exec(string))) {\n\tconsole.log(match);\n}",
      "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile (match = regexp.exec(string)) {\n\tconsole.log(match);\n}",
      "const regexp = new RegExp('foo', 'g');\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
      "const regexp = new RegExp('foo', 'gi');\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
      "const regexp = /(a+)+b/g;\nconst string = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaa';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
      "const regexp = /foo|bar/g;\nconst string = 'foobar';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
      "const regexp = /[a-z]+/g;\nconst string = 'foo bar';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
      // A property escape with the `v` flag
      "const regexp = /\\p{L}+/gv;\nconst string = 'foo bar';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
      // ES2025 inline modifier group (rslint analyzes inline modifiers directly)
      "const regexp = new RegExp('(?i:foo)', 'g');\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {}",
      // Comments in replaced ranges
      "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match; // Keep this\nwhile ((match = regexp.exec(string)) !== null) {}",
      "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== /* keep */ null) {}",
      "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match;\nwhile ((match = regexp.exec(string)) !== null) {\n\t// Keep this body comment.\n\tconsole.log(match);\n}",
    ].map((code) => ({
      code,
      filename: 'file.js',
      errors: [diagnostic],
    })),
    {
      code: "const regexp = /foo/g;\nconst string = 'foofoo';\nlet match: RegExpExecArray | null;\nwhile ((match = regexp.exec(string)) !== null) {\n\tconsole.log(match);\n}",
      filename: 'file.ts',
      errors: [diagnostic],
    },
  ],
});
