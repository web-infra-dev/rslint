// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/no-invalid-url-protocol-comparison.js
// Vue and Svelte cases share the embedded JavaScript input. Duplicate parser cases are combined.
import { RuleTester } from '../rule-tester';

const tester = new RuleTester();

// Only the type-aware upstream cases need the DOM declaration of URL.
const withDOM = (code: string) => `/// <reference lib="dom" />\n${code}`;

const invalidProtocol = (protocol: string) => ({
  messageId: 'no-invalid-url-protocol-comparison',
  message:
    '`URL#protocol` values are lowercase and end with `:`. Compare with `' +
    protocol +
    '`.',
});

tester.run('no-invalid-url-protocol-comparison', null as never, {
  valid: [
    ...[
      'const url = new URL(\'https://example.com\'); url.protocol === "https:"',
      'const url = new URL(\'https://example.com\'); url.protocol !== "http:"',
      'const url = new URL(\'https://example.com\'); url.protocol = "https"',
      'const url = new URL(\'https://example.com\'); url.protocol = "HTTPS"',
      'const url = new URL(\'https://example.com\'); url.protocol.startsWith("http")',
      'const url = new URL(\'https://example.com\'); url.protocol.includes("http")',
      'const url = new URL(\'https://example.com\'); "https:".includes(url.protocol)',
      'const url = new URL(\'https://example.com\'); url.protocol === ""',
      'const url = new URL(\'https://example.com\'); url.protocol === "https://"',
      'const url = new URL(\'https://example.com\'); url.protocol === " https"',
      'const url = new URL(\'https://example.com\'); url.protocol === "https\\n"',
      'const url = new URL(\'https://example.com\'); url.protocol === "https::"',
      'const url = new URL(\'https://example.com\'); url.protocol === "1http"',
      'const url = new URL(\'https://example.com\'); url.protocol === "web_demo"',
      'const url = new URL(\'https://example.com\'); url.protocol === "hKtp"',
      "const url = new URL('https://example.com'); url.protocol === value",
      'const url = new URL(\'https://example.com\'); const scheme = "https"; url.protocol === scheme',
      "const url = new URL('https://example.com'); url.protocol === `http${suffix}`",
      "const url = new URL('https://example.com'); url.protocol === tag`https`",
      'const url = new URL(\'https://example.com\'); url.protocol < "https"',
      'const url = new URL(\'https://example.com\'); url.hostname === "https"',
      'const url = new URL(\'https://example.com\'); url[property] === "https"',
      'const url = new URL(\'https://example.com\'); switch (url.protocol) {case "https:": break; default: break;}',
      'const url = new URL(\'https://example.com\'); switch (value) {case "https": break;}',
      'const url = new URL(\'https://example.com\'); ["http:", "https:"].includes(url.protocol)',
      'const url = new URL(\'https://example.com\'); const protocols = ["https"]; protocols.includes(url.protocol)',
      'const url = new URL(\'https://example.com\'); const protocols = new Set(["https"]); protocols.has(url.protocol)',
      'const url = new URL(\'https://example.com\'); new Set(["https:"]).has(url.protocol)',
      'const url = new URL(\'https://example.com\'); ["https"].includes(value)',
      'const url = new URL(\'https://example.com\'); ["https"].includes(...values)',
      'const url = new URL(\'https://example.com\'); ["https"].includes(url.protocol, 0, extra)',
      'const url = new URL(\'https://example.com\'); new Set(["https"]).has(url.protocol, extra)',
      'const url = new URL(\'https://example.com\'); new Set(["https"], extra).has(url.protocol)',
      'const url = new URL(\'https://example.com\'); const {protocol} = url; protocol === "https"',
      'const url = new URL(\'https://example.com\'); url.protocol.slice(0, -1) === "https"',
      'url.protocol === "https"',
      'const url = {protocol: "https"}; url.protocol === "https"',
      'const url = createUrl(); url.protocol === "https"',
      'let url = new URL(value); url.protocol === "https"',
      'const URL = class {}; new URL(value).protocol === "https"',
      'url.protocol === "https"; const url = new URL(value)',
      'const url = new URLSearchParams(); url.protocol === "https"',
      'const url = new CustomURL(value); url.protocol === "https"',
      'const {href: url} = new URL(value); url.protocol === "https"',
    ].map((code) => ({ code, filename: 'file.js' })),
    ...[
      'function example(url: {protocol: string}) {return url.protocol === "https";}',
      'function example(url: URL | string) {return url.protocol === "https";}',
      'function example(url: URL | undefined) {return url?.protocol === "https";}',
      'type URL = {protocol: string}; function example(url: URL) {return url.protocol === "https";}',
      'class URL {protocol = "https";} new URL().protocol === "https"',
      'function example<T extends URL>(url: T) {return url.protocol === "https";}',
      'type Url = URL; { const url: Url = {protocol: "https"}; url.protocol === "https"; type Url = {protocol: string}; }',
      withDOM(
        'type Url = URL; { function example(url: Url) { return url.protocol === "https"; } type Url = {protocol: string}; }',
      ),
      withDOM(
        'import type {URL as Url} from "node:url"; { declare const object: {url: Url}; object.url.protocol === "https"; type Url = {protocol: string}; }',
      ),
      withDOM('declare const value: unknown; value.protocol === "https"'),
      withDOM(
        'import {URL} from "node:url"; namespace Other {export class URL {protocol = "https";}} declare function getUrl(): Other.URL; getUrl().protocol === "https";',
      ),
      withDOM(
        'type URL = {protocol: string}; declare function getUrl(): URL; getUrl().protocol === "https"',
      ),
      withDOM(
        'declare const url: URL | {protocol: string}; url.protocol === "https"',
      ),
      withDOM(
        'class CustomURL extends URL {protocol = "https";} new CustomURL(value).protocol === "https"',
      ),
      'function example(url: URL | string) {if (url instanceof URL) {return url.protocol === "https";}}',
      withDOM(
        'function example(url: URL | {protocol: string}) {if (url instanceof URL) {url = {protocol: "https"}; return url.protocol === "https";}}',
      ),
      withDOM(
        'type URL = {protocol: string}; function example(url: URL | string) {if (typeof url !== "string") {return url.protocol === "https";}}',
      ),
      withDOM(
        'class CustomURL {protocol = "https";} function example(url: URL | CustomURL) {if (url instanceof CustomURL) {return url.protocol === "https";}}',
      ),
      'declare const url: any; (url satisfies URL).protocol === "https";',
      'const url = {protocol: "https"}; (url satisfies {protocol: string}).protocol === "https";',
    ].map((code) => ({ code, filename: 'file.ts' })),
  ],
  invalid: [
    {
      code: "const url = new URL('https://example.com'); url.protocol === 'https'",
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol == "https"',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); "HTTPS:" == url.protocol',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol === "https"',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); "HTTPS:" === url.protocol',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol != "https"',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); "HTTPS:" != url.protocol',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol !== "https"',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); "HTTPS:" !== url.protocol',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol === "http"',
      filename: 'file.js',
      errors: [invalidProtocol('http:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol === "ftp"',
      filename: 'file.js',
      errors: [invalidProtocol('ftp:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol === "file"',
      filename: 'file.js',
      errors: [invalidProtocol('file:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol === "ws"',
      filename: 'file.js',
      errors: [invalidProtocol('ws:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol === "wss"',
      filename: 'file.js',
      errors: [invalidProtocol('wss:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol === "mailto"',
      filename: 'file.js',
      errors: [invalidProtocol('mailto:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol === "data"',
      filename: 'file.js',
      errors: [invalidProtocol('data:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol === "blob"',
      filename: 'file.js',
      errors: [invalidProtocol('blob:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol === "web+demo"',
      filename: 'file.js',
      errors: [invalidProtocol('web+demo:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol === "x-v1.2"',
      filename: 'file.js',
      errors: [invalidProtocol('x-v1.2:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol === "a"',
      filename: 'file.js',
      errors: [invalidProtocol('a:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol === "HTTPS"',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol === "HtTp:"',
      filename: 'file.js',
      errors: [invalidProtocol('http:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url["protocol"] === "https"',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url[`protocol`] === "https"',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); (url).protocol === ("https")',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url?.protocol === "https"',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url?.["protocol"] === "https"',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); !(url.protocol === "https")',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol === "http" || url.protocol === "https"',
      filename: 'file.js',
      errors: [invalidProtocol('http:'), invalidProtocol('https:')],
    },
    {
      code: "const url = new URL('https://example.com'); url.protocol === `https`",
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol === "h\\u0074tps"',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol === "\\x48TTPS:"',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); url.protocol /* keep */ === /* keep */ "https"',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); switch (url.protocol) {case "http": break; case "HTTPS": break; default: break;}',
      filename: 'file.js',
      errors: [invalidProtocol('http:'), invalidProtocol('https:')],
    },
    {
      code: "const url = new URL('https://example.com'); switch (url?.protocol) {case `https`: break;}",
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); switch (url["protocol"]) {case /* keep */ "https": break;}',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); ["http", "https"].includes(url.protocol)',
      filename: 'file.js',
      errors: [invalidProtocol('http:'), invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); !["http", "HTTPS:"].includes(url.protocol)',
      filename: 'file.js',
      errors: [invalidProtocol('http:'), invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); ["http:", "https", value, ...values, , "FTP"].includes(url.protocol)',
      filename: 'file.js',
      errors: [invalidProtocol('https:'), invalidProtocol('ftp:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); ["https"].includes(url.protocol, start())',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); ["http", "HTTPS:"].indexOf(url.protocol) !== -1',
      errors: [invalidProtocol('http:'), invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); ["https"].indexOf(url.protocol)',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); ["https"].indexOf(url.protocol, 1) !== -1',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); ["https"].lastIndexOf(url.protocol, -1) >= 0',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); ["https"].includes(url?.protocol)',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); ["https"]?.includes?.(url.protocol)',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); (["https"]).includes(url.protocol)',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); new Set(["http", "HTTPS:"]).has(url.protocol)',
      filename: 'file.js',
      errors: [invalidProtocol('http:'), invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); new Set(["https", value, ...values]).has(url.protocol)',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); new Set([/* keep */ "https"]).has(/* keep */ url.protocol)',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); new Set(["https"])?.has?.(url?.protocol)',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); consume(url.protocol === "https")',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'new URL(value).protocol === "https"',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'import {URL} from "node:url"; new URL(value).protocol === "https"',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'import {URL as NodeURL} from "url"; const url = new NodeURL(value); url.protocol === "https"',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(value); const alias = url; alias.protocol === "https"',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: '(condition ? new URL(value) : new URL(other)).protocol === "https"',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: '(sideEffect(), new URL(value)).protocol === "https"',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(value);\r\nif (url.protocol === "https") {\r\n  consume(url);\r\n}',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); switch (url.protocol) {case "https": break; case "https:": break;}',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); switch (url.protocol) {case "HTTPS": break; case "https": break;}',
      filename: 'file.js',
      errors: [invalidProtocol('https:'), invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); switch (url.protocol) {case "HTTPS:": break; case "https:": break;}',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL("https://example.com"); url.protocol === "https";',
      filename: 'file.js',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); <div>{url.protocol === "https"}</div>',
      filename: 'file.jsx',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'function example(url: URL) {return url.protocol === "https";}',
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'type Url = URL; function example(url: Url) {return url.protocol === "https";}',
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'import type {URL as NodeURL} from "node:url"; function example(url: NodeURL) {return url.protocol === "https";}',
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'declare const url: import("url").URL; url.protocol === "https"',
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: '(value as URL).protocol === ("HTTPS" as const)',
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: '(<URL>value).protocol === "https"',
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(value); url!.protocol === "https"',
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(value); url["protocol" as const] === "https"',
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(value); url["protocol" satisfies string] === "https"',
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(value); (url.protocol satisfies string) === "https"',
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(value); (url satisfies URL).protocol === "https"',
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(value); (["https"] as const).includes(url.protocol)',
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(value); (new Set(["https"]) as Set<string>).has(url.protocol)',
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'function example(url: URL) {switch (url.protocol) {case ("HTTPS" as const): break;}}',
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL(\'https://example.com\'); switch (url.protocol) {case "HTTPS": break; case (`https:` as const): break; case "FTP": break;}',
      filename: 'file.ts',
      errors: [invalidProtocol('https:'), invalidProtocol('ftp:')],
    },
    {
      code: 'function example(url: Url) { return url.protocol === "https"; } type Url = URL;',
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: withDOM(
        'declare const object: {url: URL}; object.url.protocol === "https"',
      ),
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: withDOM(
        'declare function getUrl(): URL; getUrl().protocol === "https"',
      ),
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: withDOM(
        'declare function getObject(): {url: URL}; ["HTTPS:"].includes(getObject().url.protocol)',
      ),
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: withDOM(
        'const {url} = {url: new URL("https://example.com")}; url.protocol === "https";',
      ),
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'function example(url: URL) { type URL = {protocol: string}; return url.protocol === "https"; }',
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: withDOM(
        'function example(url: URL) { class URL {protocol = "https";} return url.protocol === "https"; }',
      ),
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'function getUrl(): URL { type URL = {protocol: string}; return undefined!; } getUrl().protocol === "https";',
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: withDOM(
        'function example(url: URL | {protocol: string}) {url.protocol === "https"; if (url instanceof URL) {return url.protocol === "https";} return url.protocol === "https";}',
      ),
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: withDOM(
        'declare function getUrl(): URL | {protocol: string}; const url = getUrl(); if (url instanceof URL) {url.protocol === "https";} url.protocol === "https";',
      ),
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: withDOM(
        'function example(url: URL | string) {if (typeof url === "string") {return;} return url.protocol === "https";}',
      ),
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: '(new URL("https://example.com") satisfies unknown).protocol === "https";',
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
    {
      code: 'const url = new URL("https://example.com"); (url satisfies {protocol: string}).protocol === "https";',
      filename: 'file.ts',
      errors: [invalidProtocol('https:')],
    },
  ],
});
