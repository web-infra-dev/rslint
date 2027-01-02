// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/prefer-string-repeat.js
package prefer_string_repeat_test

import (
	"strings"
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_string_repeat"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func expectedError(line, column, endLine, endColumn int) rule_tester.InvalidTestCaseError {
	return rule_tester.InvalidTestCaseError{MessageId: "prefer-string-repeat", Line: line, Column: column, EndLine: endLine, EndColumn: endColumn, Message: "Use `String#repeat()` for repeated whitespace."}
}

func TestPreferStringRepeatUpstream(t *testing.T) {
	r := prefer_string_repeat.PreferStringRepeatRule
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &r,
		[]rule_tester.ValidTestCase{
			{Code: "const string = \" \";", FileName: "file.js"},
			{Code: "const string = \"  \";", FileName: "file.js"},
			{Code: "const string = \"a\";", FileName: "file.js"},
			{Code: "const string = \"aaa\";", FileName: "file.js"},
			{Code: "const string = \"unicorn unicorn unicorn\";", FileName: "file.js"},
			{Code: "const string = \" \\t \";", FileName: "file.js"},
			{Code: "const string = \" \\n \";", FileName: "file.js"},
			{Code: "const string = \"\\r\\n\\r\\n\\r\\n\";", FileName: "file.js"},
			{Code: "const string = \" \".repeat(3);", FileName: "file.js"},
			{Code: "const string = `  `;", FileName: "file.js"},
			{Code: "const string = tag`   `;", FileName: "file.js"},
			{Code: "const string = `  ${value}`;", FileName: "file.js"},
			{Code: "const object = {\"   \": value};", FileName: "file.js"},
			{Code: "\"   \";", FileName: "file.js"},
			{Code: "expect(foo).toMatchInlineSnapshot(\"   \");", FileName: "file.js"},
			{Code: "expect(foo).toMatchInlineSnapshot(`   `);", FileName: "file.js"},
			{Code: "const string = \"   \"; // minimumRepetitions: 4", FileName: "file.js", Options: []any{map[string]any{"minimumRepetitions": 4}}},
			{Code: "import \"   \";", FileName: "file.ts"},
			{Code: "export {} from \"   \";", FileName: "file.ts"},
			{Code: "export * from \"   \";", FileName: "file.ts"},
			{Code: "import \"module\" with {\"   \": \"value\"};", FileName: "file.ts"},
			{Code: "export {} from \"module\" with {\"   \": \"value\"};", FileName: "file.ts"},
			{Code: "import \"module\" with {key: \"   \"};", FileName: "file.ts"},
			{Code: "export {} from \"module\" with {key: \"   \"};", FileName: "file.ts"},
			{Code: "import {\"   \" as string} from \"module\";", FileName: "file.ts"},
			{Code: "export {\"   \" as string} from \"module\";", FileName: "file.ts"},
			{Code: "export {string as \"   \"} from \"module\";", FileName: "file.ts"},
			{Code: "export * as \"   \" from \"module\";", FileName: "file.ts"},
			{Code: "enum Enum {\"   \" = 1}", FileName: "file.ts"},
			{Code: "enum Enum {Key = \"   \"}", FileName: "file.ts"},
			{Code: "module \"   \" {}", FileName: "file.ts"},
			{Code: "import type Type = require(\"   \");", FileName: "file.ts"},
			{Code: "type Type = \"   \";", FileName: "file.ts"},
			{Code: "type Type = `   `;", FileName: "file.ts"},
			{Code: "type Type = import(\"   \");", FileName: "file.ts"},
			{Code: "type Type = import(`   `);", FileName: "file.ts"},
			{Code: "abstract class Class { abstract \"   \" }", FileName: "file.ts"},
			{Code: "abstract class Class { abstract \"   \"() }", FileName: "file.ts"},
			{Code: "abstract class Class { abstract [`   `](): void }", FileName: "file.ts"},
			{Code: "abstract class Class { abstract accessor \"   \" }", FileName: "file.ts"},
			{Code: "abstract class Class { abstract accessor [`   `]: string }", FileName: "file.ts"},
			{Code: "interface Interface { \"   \" }", FileName: "file.ts"},
			{Code: "interface Interface { \"   \"(): void }", FileName: "file.ts"},
			{Code: "interface Interface { [`   `](): void }", FileName: "file.ts"},
			{Code: "interface Interface { readonly [`   `]: string }", FileName: "file.ts"},
			{Code: "type Type = { \"   \"(): void }", FileName: "file.ts"},
			{Code: "type Type = { [`   `](): void }", FileName: "file.ts"},
			{Code: "class Class { \"   \" = 1 }", FileName: "file.ts"},
			{Code: "class Class { \"   \"() {} }", FileName: "file.ts"},
			{Code: "class Class { accessor \"   \" = 1 }", FileName: "file.ts"},
			{Code: "enum OtherEnum {Key = `   `}", FileName: "file.ts"},
			{Code: "const value = \"   \" satisfies \"   \";", FileName: "file.ts"},
			{Code: "const value = \"   \"! satisfies \"   \";", FileName: "file.ts"},
			{Code: "const value = {prefix: \"   \"!} satisfies {prefix: \"   \"};", FileName: "file.ts"},
			{Code: "const value = {prefix: \"   \"} satisfies {prefix: \"   \"};", FileName: "file.ts"},
			{Code: "const value = [`   `] satisfies [\"   \"];", FileName: "file.ts"},
			{Code: "const value = \"   \" as const;", FileName: "file.ts"},
			{Code: "const value = <const>`   `;", FileName: "file.ts"},
			{Code: "const value = ((\"   \")) as const;", FileName: "file.ts"},
			{Code: "const prefixes = [\"   \"] as const; const [prefix] = prefixes; const literal: \"   \" = prefix;", FileName: "file.ts"},
			{Code: "const options = {prefix: `   `} as const; const literal: \"   \" = options.prefix;", FileName: "file.ts"},
			{Code: "const options = <const>[{prefixes: [\"   \"]}]; const literal: \"   \" = options[0].prefixes[0];", FileName: "file.ts"},
			{Code: "const prefixes = [...[\"   \"]] as const; const literal: \"   \" = prefixes[0];", FileName: "file.ts"},
			{Code: "const options = {[\"   \"]: 1} as const;", FileName: "file.ts"},
			{Code: "<Component attribute=\"   \" />", FileName: "file.jsx"},
		},
		[]rule_tester.InvalidTestCase{
			{Code: "// @ts-check\nexport const prefix = \"    \";", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{{Line: 2, Column: 23, EndLine: 2, EndColumn: 29, Message: "Use `String#repeat()` for repeated whitespace.", MessageId: "prefer-string-repeat", Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "replace", Output: "// @ts-check\nexport const prefix = ' '.repeat(4);"}}}}},
			{Code: "const prefix = \"    \"; const literal: \"    \" = prefix;", FileName: "file.ts", Errors: []rule_tester.InvalidTestCaseError{{Line: 1, Column: 16, EndLine: 1, EndColumn: 22, Message: "Use `String#repeat()` for repeated whitespace.", MessageId: "prefer-string-repeat", Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "replace", Output: "const prefix = ' '.repeat(4); const literal: \"    \" = prefix;"}}}}},
			{Code: "declare function input(value: \"    \"): void; input(\"    \");", FileName: "file.ts", Errors: []rule_tester.InvalidTestCaseError{{Line: 1, Column: 52, EndLine: 1, EndColumn: 58, Message: "Use `String#repeat()` for repeated whitespace.", MessageId: "prefer-string-repeat", Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "replace", Output: "declare function input(value: \"    \"): void; input(' '.repeat(4));"}}}}},
			{Code: "const string = \"   \";", FileName: "file.js", Output: []string{"const string = ' '.repeat(3);"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 21)}},
			{Code: "const string = \"    \";", FileName: "file.js", Output: []string{"const string = ' '.repeat(4);"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 22)}},
			{Code: "const string = \"\\t\\t\\t\";", FileName: "file.js", Output: []string{"const string = '\\t'.repeat(3);"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 24)}},
			{Code: "const string = \"\\n\\n\\n\";", FileName: "file.js", Output: []string{"const string = '\\n'.repeat(3);"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 24)}},
			{Code: "const string = \"\\r\\r\\r\";", FileName: "file.js", Output: []string{"const string = '\\r'.repeat(3);"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 24)}},
			{Code: "const string = \"\\v\\v\\v\";", FileName: "file.js", Output: []string{"const string = '\\u{B}'.repeat(3);"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 24)}},
			{Code: "const string = \"\\f\\f\\f\";", FileName: "file.js", Output: []string{"const string = '\\f'.repeat(3);"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 24)}},
			{Code: "const string = \"\\u00A0\\u00A0\\u00A0\";", FileName: "file.js", Output: []string{"const string = '\\u{A0}'.repeat(3);"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 36)}},
			{Code: "const string = \"\\u2003\\u2003\\u2003\";", FileName: "file.js", Output: []string{"const string = '\\u{2003}'.repeat(3);"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 36)}},
			{Code: "const string = \"\\uFEFF\\uFEFF\\uFEFF\";", FileName: "file.js", Output: []string{"const string = '\\u{FEFF}'.repeat(3);"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 36)}},
			{Code: "const string = `   `;", FileName: "file.js", Output: []string{"const string = ' '.repeat(3);"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 21)}},
			{Code: "const string = `\\t\\t\\t`;", FileName: "file.js", Output: []string{"const string = '\\t'.repeat(3);"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 24)}},
			{Code: "function foo() {return\"   \"}", FileName: "file.js", Output: []string{"function foo() {return ' '.repeat(3)}"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 23, 1, 28)}},
			{Code: "foo(); \"   \";", FileName: "file.js", Output: []string{"foo(); ' '.repeat(3);"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 8, 1, 13)}},
			{Code: "const object = {[\"   \"]: value};", FileName: "file.js", Output: []string{"const object = {[' '.repeat(3)]: value};"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 18, 1, 23)}},
			{Code: "const string = \"  \"; // minimumRepetitions: 2", FileName: "file.js", Options: []any{map[string]any{"minimumRepetitions": 2}}, Output: []string{"const string = ' '.repeat(2); // minimumRepetitions: 2"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 20)}},
			{Code: "const string = \"    \"; // minimumRepetitions: 4", FileName: "file.js", Options: []any{map[string]any{"minimumRepetitions": 4}}, Output: []string{"const string = ' '.repeat(4); // minimumRepetitions: 4"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 16, 1, 22)}},
			{Code: "class Class { [\"   \"] = 1 }", FileName: "file.ts", Errors: []rule_tester.InvalidTestCaseError{{Line: 1, Column: 16, EndLine: 1, EndColumn: 21, Message: "Use `String#repeat()` for repeated whitespace.", MessageId: "prefer-string-repeat", Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "replace", Output: "class Class { [' '.repeat(3)] = 1 }"}}}}},
			{Code: "class Class { [\"   \"]() {} }", FileName: "file.ts", Errors: []rule_tester.InvalidTestCaseError{{Line: 1, Column: 16, EndLine: 1, EndColumn: 21, Message: "Use `String#repeat()` for repeated whitespace.", MessageId: "prefer-string-repeat", Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "replace", Output: "class Class { [' '.repeat(3)]() {} }"}}}}},
			{Code: "class Class { accessor [\"   \"] = 1 }", FileName: "file.ts", Errors: []rule_tester.InvalidTestCaseError{{Line: 1, Column: 25, EndLine: 1, EndColumn: 30, Message: "Use `String#repeat()` for repeated whitespace.", MessageId: "prefer-string-repeat", Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "replace", Output: "class Class { accessor [' '.repeat(3)] = 1 }"}}}}},
			{Code: "declare function read(value: string): string; const options = [read(\"   \")] as const;", FileName: "file.ts", Errors: []rule_tester.InvalidTestCaseError{{Line: 1, Column: 69, EndLine: 1, EndColumn: 74, Message: "Use `String#repeat()` for repeated whitespace.", MessageId: "prefer-string-repeat", Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "replace", Output: "declare function read(value: string): string; const options = [read(' '.repeat(3))] as const;"}}}}},
			{Code: "const options = {...{prefix: \"   \"}} as const;", FileName: "file.ts", Errors: []rule_tester.InvalidTestCaseError{{Line: 1, Column: 30, EndLine: 1, EndColumn: 35, Message: "Use `String#repeat()` for repeated whitespace.", MessageId: "prefer-string-repeat", Suggestions: []rule_tester.InvalidTestCaseSuggestion{{MessageId: "replace", Output: "const options = {...{prefix: ' '.repeat(3)}} as const;"}}}}},
			{Code: "<Component attribute={\"   \"} />", FileName: "file.jsx", Output: []string{"<Component attribute={' '.repeat(3)} />"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 23, 1, 28)}},
			{Code: "function foo() {\n\treturn'   ';\n}", FileName: "file.js", Output: []string{"function foo() {\n\treturn ' '.repeat(3);\n}"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(2, 8, 2, 13)}},
			{Code: "new \"   \".constructor(\"text\").valueOf();", FileName: "file.js", Output: []string{"new (' '.repeat(3)).constructor(\"text\").valueOf();"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 5, 1, 10)}},
			{Code: "new `   `.constructor(\"text\").valueOf();", FileName: "file.js", Output: []string{"new (' '.repeat(3)).constructor(\"text\").valueOf();"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 5, 1, 10)}},
			{Code: "new (\"   \").constructor(\"text\").valueOf();", FileName: "file.js", Output: []string{"new (' '.repeat(3)).constructor(\"text\").valueOf();"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 6, 1, 11)}},
			{Code: "new \"   \" /* keep */ .constructor(\"text\").valueOf();", FileName: "file.js", Output: []string{"new (' '.repeat(3)) /* keep */ .constructor(\"text\").valueOf();"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 5, 1, 10)}},
			{Code: "\"   \".length;", FileName: "file.js", Output: []string{"' '.repeat(3).length;"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 1, 1, 6)}},
		},
	)
}

// The upstream runtime cases also cover long strings and line separators.
func TestPreferStringRepeatLongAndUnicode(t *testing.T) {
	spaces := strings.Repeat(" ", 4096)
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_string_repeat.PreferStringRepeatRule,
		[]rule_tester.ValidTestCase{
			{Code: "const s = '" + spaces + "😀';", FileName: "file.js"},
			{Code: "const s = '😀😀😀';", FileName: "file.js"},
		},
		[]rule_tester.InvalidTestCase{
			{Code: "const s = '" + spaces + "';", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 11, 1, 4109)}, Output: []string{"const s = ' '.repeat(4096);"}},
			{Code: "const s = '\u2028\u2028\u2028\u2028';", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 11, 5, 2)}, Output: []string{"const s = '\\u{2028}'.repeat(4);"}},
			{Code: "const s = '\u2029\u2029\u2029\u2029';", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 11, 5, 2)}, Output: []string{"const s = '\\u{2029}'.repeat(4);"}},
		})
}
