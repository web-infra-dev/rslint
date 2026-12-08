package no_deprecated

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
)

// These expectations preserve deprecated value reads; see Differences from
// upstream in the docs.
func TestNoDeprecatedComputedKeyReferences(t *testing.T) {
	type diagnostic struct {
		id, message string
		start, end  int
	}
	for _, tc := range []struct {
		name, code, filename, options string
		files                         map[string]string
		want                          []diagnostic
	}{
		{name: "key-plain-and-parenthesized", code: `/** @deprecated variable */
const key='old';
const obj={old:1};obj[key];obj[(key)];`, filename: "main.ts", want: []diagnostic{{"deprecatedWithReason", "`key` is deprecated. variable", 67, 70}, {"deprecatedWithReason", "`key` is deprecated. variable", 77, 80}}},
		{name: "key-wrapper-call-optional", code: `/** @deprecated variable */
const key='old';
const obj={old(){}};obj?.[key]();obj[((key))]();obj[key as 'old']();`, filename: "main.ts", want: []diagnostic{{"deprecatedWithReason", "`key` is deprecated. variable", 71, 74}, {"deprecatedWithReason", "`key` is deprecated. variable", 84, 87}, {"deprecatedWithReason", "`key` is deprecated. variable", 97, 100}}},
		{name: "key-and-property", code: `/** @deprecated variable */
const key='old';
const obj={
/** @deprecated property */ old:1
};
obj[key];obj[(key)];`, filename: "main.ts", want: []diagnostic{{"deprecatedWithReason", "`old` is deprecated. property", 98, 101}, {"deprecatedWithReason", "`key` is deprecated. variable", 98, 101}, {"deprecatedWithReason", "`old` is deprecated. property", 108, 111}, {"deprecatedWithReason", "`key` is deprecated. variable", 108, 111}}},
		{name: "property-only", code: `const key='old';
const obj={
/** @deprecated property */ old:1
};
obj[key];`, filename: "main.ts", want: []diagnostic{{"deprecatedWithReason", "`old` is deprecated. property", 70, 73}}},
		{name: "allow-key", code: `/** @deprecated variable */
const key='old';
const obj={
/** @deprecated property */ old:1
};
obj[key];`, filename: "main.ts", options: `[{"allow": ["key"]}]`, want: []diagnostic{{"deprecatedWithReason", "`old` is deprecated. property", 98, 101}}},
		{name: "allow-receiver", code: `/** @deprecated variable */
const key='old';
interface Holder {
/** @deprecated property */ old:number;
}
declare const obj:Holder;obj[key];`, filename: "main.ts", options: `[{"allow": ["Holder"]}]`, want: []diagnostic{{"deprecatedWithReason", "`key` is deprecated. variable", 135, 138}}},
		{name: "non-literal-key", code: `/** @deprecated variable */
declare const key:string;declare const obj:Record<string,number>;obj[key];`, filename: "main.ts", want: []diagnostic{{"deprecatedWithReason", "`key` is deprecated. variable", 97, 100}}},
		{name: "key-on-write-delete", code: `/** @deprecated variable */
const key='old';
const obj={old:1};obj[key]=2;delete obj[key];`, filename: "main.ts", want: []diagnostic{{"deprecatedWithReason", "`key` is deprecated. variable", 67, 70}, {"deprecatedWithReason", "`key` is deprecated. variable", 85, 88}}},
		{name: "key-shadowed", code: `/** @deprecated variable */
const key='old';
const obj={old:1};function f(key:'old'){return obj[key];}`, filename: "main.ts", want: []diagnostic{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{tc.filename: tc.code, "tsconfig.json": `{"compilerOptions":{"allowJs":true,"checkJs":true,"target":"esnext","module":"commonjs","strict":true,"types":[]}}`}
			for name, text := range tc.files {
				files[name] = text
			}
			var options any
			if tc.options != "" {
				if err := json.Unmarshal([]byte(tc.options), &options); err != nil {
					t.Fatal(err)
				}
			}
			got := runNoDeprecatedDiagnosticsForFiles(t, files, tc.filename, options)
			if len(got) != len(tc.want) {
				t.Fatalf("got %d diagnostics, want %d: %#v", len(got), len(tc.want), got)
			}
			for i, w := range tc.want {
				d := got[i]
				if d.Message.Id != w.id || d.Message.Description != w.message || d.Range.Pos() != w.start || d.Range.End() != w.end {
					t.Errorf("got %s %q [%d,%d), want %s %q [%d,%d)", d.Message.Id, d.Message.Description, d.Range.Pos(), d.Range.End(), w.id, w.message, w.start, w.end)
				}
				if d.FixesPtr != nil || d.Suggestions != nil {
					t.Error("unexpected fix or suggestion")
				}
			}
		})
	}
}

// JavaScript uses the same symbol/signature queries as TypeScript. Unresolved
// prototype assignments are a documented compiler limitation, not a reason to
// infer runtime object identity or scan other files for mutations.
func TestNoDeprecatedJavaScriptReferences(t *testing.T) {
	type report struct{ reference, span string }
	for _, tc := range []struct {
		name, code string
		want       []report
	}{
		{name: "function", code: `/** @deprecated old */
function legacy() {}
legacy();`, want: []report{{"legacy", "legacy"}}},
		{name: "class-method", code: `class Box {
/** @deprecated old */
legacy() {}
}
new Box().legacy();`, want: []report{{"legacy", "legacy"}}},
		{name: "object-method", code: `const box = {
/** @deprecated old */
legacy() {}
};
box.legacy();`, want: []report{{"legacy", "legacy"}}},
		{name: "computed-method", code: `class Box {
/** @deprecated old */
legacy() {}
}
new Box()['legacy']();`, want: []report{{"'legacy'", "'legacy'"}}},
		{name: "ordinary-property-named-prototype", code: `const box = {prototype: {
/** @deprecated old */
legacy() {}
}};
box.prototype.legacy();`, want: []report{{"legacy", "legacy"}}},
		{name: "unresolved-prototype-member", code: `function Box() {}
/** @deprecated old */
Box.prototype.legacy = function () {};
new Box().legacy();`},
		{name: "instance-method-shadows-prototype", code: `function Box() {
this.legacy = function () { return 'own'; };
}
/** @deprecated old */
Box.prototype.legacy = function () { return 'prototype'; };
new Box().legacy();
Box.prototype.legacy();`},
		{name: "existing-instance-before-and-after-replacement", code: `function Box() {}
/** @deprecated old */
Box.prototype.legacy = function () {};
const first = new Box();
first.legacy();
Box.prototype = {legacy() {}};
first.legacy();
new Box().legacy();`},
		// Both assignments share a checker symbol and its tags. They are
		// reported normally; neither instance call has a resolved member.
		{name: "replacement-does-not-deprecate-existing-instance", code: `function Box() {}
Box.prototype.legacy = function current() {};
const first = new Box();
Box.prototype = {};
/** @deprecated old */
Box.prototype.legacy = function old() {};
first.legacy();
new Box().legacy();`, want: []report{{"legacy = function current", "legacy"}, {"legacy = function old", "legacy"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{
				"main.js":       tc.code,
				"tsconfig.json": `{"compilerOptions":{"allowJs":true,"checkJs":true,"target":"esnext","module":"commonjs","strict":true,"types":[]}}`,
			}
			got := runNoDeprecatedDiagnosticsForFiles(t, files, "main.js", nil)
			if len(got) != len(tc.want) {
				t.Fatalf("got %d diagnostics, want %d: %#v", len(got), len(tc.want), got)
			}
			for i, want := range tc.want {
				start := strings.LastIndex(tc.code, want.reference)
				if start < 0 {
					t.Fatal("missing expected reference")
				}
				d := got[i]
				if d.Message.Id != "deprecatedWithReason" || d.Message.Description != "`legacy` is deprecated. old" || d.Range.Pos() != start || d.Range.End() != start+len(want.span) {
					t.Fatalf("unexpected diagnostic: %#v", d)
				}
				if d.FixesPtr != nil || d.Suggestions != nil {
					t.Error("unexpected fix or suggestion")
				}
			}
		})
	}
}

func TestNoDeprecatedPrototypePatchCallOrder(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/prototype-patch.txtar")
	names, err := archive.FileNames("")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, calls string }{
		{"before", "new Marker().ping(); new Box().legacy(); new Box().legacy();"},
		{"between", "new Box().legacy(); new Marker().ping(); new Box().legacy();"},
		{"after", "new Box().legacy(); new Box().legacy(); new Marker().ping();"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := make(map[string]string, len(names)+1)
			for _, name := range names {
				data, err := archive.ReadFile(name)
				if err != nil {
					t.Fatal(err)
				}
				files[name] = string(data)
			}
			files["main.js"] = "import { Box } from './box.js';\nimport { Marker } from './patch.js';\n" + tc.calls
			got := runNoDeprecatedDiagnosticsForFiles(t, files, "main.js", nil)
			// The patch's member is unresolved in all three orders. An unrelated
			// call must not change which files are searched for deprecations.
			if len(got) != 0 {
				t.Fatalf("unexpected diagnostics: %#v", got)
			}
		})
	}
}
