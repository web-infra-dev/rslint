// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/prefer-response-static-json.js
import { RuleTester } from '../rule-tester';

const tester = new RuleTester();

const diagnostic = {
  messageId: 'prefer-response-static-json',
  message: 'Prefer using `Response.json(…)` over `JSON.stringify()`.',
};

tester.run('prefer-response-static-json', null as never, {
  valid: [
    ...[
      'Response.json(data)',
      'Response(JSON.stringify(data))',
      'new Response()',
      'new NotResponse(JSON.stringify(data))',
      'new Response(JSON.stringify(...data))',
      'new Response(JSON.stringify())',
      'new Response(JSON.stringify(data, extraArgument))',
      'new Response(JSON.stringify?.(data))',
      'new Response(JSON?.stringify(data))',
      'new Response(new JSON.stringify(data))',
      'new Response(JSON.not_stringify(data))',
      'new Response(NOT_JSON.stringify(data))',
      'new Response(data(JSON.stringify))',
      'new Response("" + JSON.stringify(data))',
    ].map((code) => ({ code, filename: 'file.js' })),
  ],
  invalid: [
    {
      code: 'new Response(JSON.stringify(data))',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response(JSON.stringify(data), extraArgument)',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response( (( JSON.stringify( (( 0, data )), ) )), )',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'function foo() {\n\treturn new // comment\n\t\tResponse(JSON.stringify(data))\n}',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response(JSON.stringify(data), {status: 200})',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'foo\nnew (( Response ))(JSON.stringify(data))',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'foo;\nnew (( Response ))(JSON.stringify(data))',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'foo;\n(( new (( Response ))(JSON.stringify(data)) ))',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'foo\n(( new (( Response ))(JSON.stringify(data)) ))',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response(JSON.stringify(/* keep */ foo));',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response(JSON.stringify(foo /* keep */));',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response( ( /* keep */ ( JSON.stringify( (( 0, foo )), ) ) ) );',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response(JSON.stringify({a: 1 /* keep */}));',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response(JSON.stringify(undefined));',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response(JSON.stringify(void 0));',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response(JSON.stringify(() => {}));',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response(JSON.stringify(function () {}));',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response(JSON.stringify(class {}));',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response(JSON.stringify(null));',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'function create() {return new // keep\nResponse(JSON.stringify({})).ok}',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new new Response(JSON.stringify({value: 1})).constructor("text");',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new (new Response(JSON.stringify({value: 1}))).constructor("text");',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new new // keep\nResponse(JSON.stringify({value: 1})).constructor("text");',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response(JSON.stringify(data), makeOptions());',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response(JSON.stringify(data), {status: ++status});',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response(JSON.stringify(data), {[getKey()]: 200});',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response(JSON.stringify(data), {...options});',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response(JSON.stringify(data), ...options);',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response(JSON.stringify(data), {status: 200}, update());',
      filename: 'file.js',
      errors: [diagnostic],
    },
    {
      code: 'new Response(JSON.stringify((undefined as unknown)!));',
      filename: 'file.ts',
      errors: [diagnostic],
    },
    {
      code: 'new Response(JSON.stringify({value: 1} as const));',
      filename: 'file.ts',
      errors: [diagnostic],
    },
  ],
});
