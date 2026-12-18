// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/prefer-response-static-json.js
package prefer_response_static_json_test

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_response_static_json"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func expectedError(line, column, endLine, endColumn int) rule_tester.InvalidTestCaseError {
	return rule_tester.InvalidTestCaseError{MessageId: "prefer-response-static-json", Line: line, Column: column, EndLine: endLine, EndColumn: endColumn, Message: "Prefer using `Response.json(…)` over `JSON.stringify()`."}
}

func TestPreferResponseStaticJSONUpstream(t *testing.T) {
	r := prefer_response_static_json.PreferResponseStaticJSONRule
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &r,
		[]rule_tester.ValidTestCase{
			{Code: "Response.json(data)", FileName: "file.js"},
			{Code: "Response(JSON.stringify(data))", FileName: "file.js"},
			{Code: "new Response()", FileName: "file.js"},
			{Code: "new NotResponse(JSON.stringify(data))", FileName: "file.js"},
			{Code: "new Response(JSON.stringify(...data))", FileName: "file.js"},
			{Code: "new Response(JSON.stringify())", FileName: "file.js"},
			{Code: "new Response(JSON.stringify(data, extraArgument))", FileName: "file.js"},
			{Code: "new Response(JSON.stringify?.(data))", FileName: "file.js"},
			{Code: "new Response(JSON?.stringify(data))", FileName: "file.js"},
			{Code: "new Response(new JSON.stringify(data))", FileName: "file.js"},
			{Code: "new Response(JSON.not_stringify(data))", FileName: "file.js"},
			{Code: "new Response(NOT_JSON.stringify(data))", FileName: "file.js"},
			{Code: "new Response(data(JSON.stringify))", FileName: "file.js"},
			{Code: "new Response(\"\" + JSON.stringify(data))", FileName: "file.js"},
		},
		[]rule_tester.InvalidTestCase{
			{Code: "new Response(JSON.stringify(data))", FileName: "file.js", Output: []string{"Response.json(data)"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
			{Code: "new Response(JSON.stringify(data), extraArgument)", FileName: "file.js", Output: []string{"Response.json(data, extraArgument)"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
			{Code: "new Response( (( JSON.stringify( (( 0, data )), ) )), )", FileName: "file.js", Output: []string{"Response.json( (( 0, data )), )"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 18, 1, 32)}},
			{Code: "function foo() {\n\treturn new // comment\n\t\tResponse(JSON.stringify(data))\n}", FileName: "file.js", Output: []string{"function foo() {\n\treturn (// comment\n\t\tResponse.json(data))\n}"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(3, 12, 3, 26)}},
			{Code: "new Response(JSON.stringify(data), {status: 200})", FileName: "file.js", Output: []string{"Response.json(data, {status: 200})"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
			{Code: "foo\nnew (( Response ))(JSON.stringify(data))", FileName: "file.js", Output: []string{"foo\n;(( Response.json ))(data)"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(2, 20, 2, 34)}},
			{Code: "foo;\nnew (( Response ))(JSON.stringify(data))", FileName: "file.js", Output: []string{"foo;\n(( Response.json ))(data)"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(2, 20, 2, 34)}},
			{Code: "foo;\n(( new (( Response ))(JSON.stringify(data)) ))", FileName: "file.js", Output: []string{"foo;\n(( (( Response.json ))(data) ))"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(2, 23, 2, 37)}},
			{Code: "foo\n(( new (( Response ))(JSON.stringify(data)) ))", FileName: "file.js", Output: []string{"foo\n(( (( Response.json ))(data) ))"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(2, 23, 2, 37)}},
			{Code: "new Response(JSON.stringify(/* keep */ foo));", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
			{Code: "new Response(JSON.stringify(foo /* keep */));", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
			{Code: "new Response( ( /* keep */ ( JSON.stringify( (( 0, foo )), ) ) ) );", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 30, 1, 44)}},
			{Code: "new Response(JSON.stringify({a: 1 /* keep */}));", FileName: "file.js", Output: []string{"Response.json({a: 1 /* keep */});"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
			{Code: "new Response(JSON.stringify(undefined));", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
			{Code: "new Response(JSON.stringify(void 0));", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
			{Code: "new Response(JSON.stringify(() => {}));", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
			{Code: "new Response(JSON.stringify(function () {}));", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
			{Code: "new Response(JSON.stringify(class {}));", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
			{Code: "new Response(JSON.stringify((undefined as unknown)!));", FileName: "file.ts", Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
			{Code: "new Response(JSON.stringify(null));", FileName: "file.js", Output: []string{"Response.json(null);"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
			{Code: "new Response(JSON.stringify({value: 1} as const));", FileName: "file.ts", Output: []string{"Response.json({value: 1} as const);"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
			{Code: "function create() {return new // keep\nResponse(JSON.stringify({})).ok}", FileName: "file.js", Output: []string{"function create() {return (// keep\nResponse.json({})).ok}"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(2, 10, 2, 24)}},
			{Code: "new new Response(JSON.stringify({value: 1})).constructor(\"text\");", FileName: "file.js", Output: []string{"new (Response.json({value: 1})).constructor(\"text\");"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 18, 1, 32)}},
			{Code: "new (new Response(JSON.stringify({value: 1}))).constructor(\"text\");", FileName: "file.js", Output: []string{"new (Response.json({value: 1})).constructor(\"text\");"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 19, 1, 33)}},
			{Code: "new new // keep\nResponse(JSON.stringify({value: 1})).constructor(\"text\");", FileName: "file.js", Output: []string{"new (// keep\nResponse.json({value: 1})).constructor(\"text\");"}, Errors: []rule_tester.InvalidTestCaseError{expectedError(2, 10, 2, 24)}},
			{Code: "new Response(JSON.stringify(data), makeOptions());", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
			{Code: "new Response(JSON.stringify(data), {status: ++status});", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
			{Code: "new Response(JSON.stringify(data), {[getKey()]: 200});", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
			{Code: "new Response(JSON.stringify(data), {...options});", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
			{Code: "new Response(JSON.stringify(data), ...options);", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
			{Code: "new Response(JSON.stringify(data), {status: 200}, update());", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)}},
		},
	)
}
