package modules

import (
	"reflect"
	"strings"
	"testing"
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
)

func TestCollectEmptyStaticSources(t *testing.T) {
	file := parseModuleSpecifierCacheFile("import 'first'; import ''; export * from ''; export {x} from 'last';")
	for _, kinds := range []ReferenceKinds{ESModuleReferences, AllModuleReferences} {
		var names []string
		for _, source := range Collect(file, kinds) {
			names = append(names, source.Specifier().Text())
		}
		if want := []string{"first", "", "", "last"}; !reflect.DeepEqual(names, want) {
			t.Fatalf("kinds %d: sources = %q, want %q", kinds, names, want)
		}
	}
}

func TestCollectKeepsSourceExpressions(t *testing.T) {
	file := parseModuleSpecifierCacheFile("import type {X} from 'types'; import {type Y} from 'named'; export type * from 'exported'; import(('dep')); import('typed' as string); import(1); import(`template`); import(dynamic);")
	sources := Collect(file, ESModuleReferences)
	var expressions []string
	var types []bool
	for _, source := range sources {
		expressions = append(expressions, strings.TrimSpace(file.Text()[source.Specifier().Pos():source.Specifier().End()]))
		types = append(types, source.TypeOnly())
	}
	want := []string{"'types'", "'named'", "'exported'", "('dep')", "'typed' as string", "1", "`template`", "dynamic"}
	if !reflect.DeepEqual(expressions, want) {
		t.Fatalf("source expressions = %q, want %q", expressions, want)
	}
	if !reflect.DeepEqual(types, []bool{true, true, true, false, false, false, false, false}) {
		t.Fatalf("type-only flags = %v", types)
	}
}

func TestCollectNestedAndNonLiteralSources(t *testing.T) {
	file := parseModuleSpecifierCacheFile("declare module 'outer' { import x from 'inner'; } require(name); define(['amd', dynamic]);")
	sources := Collect(file, AllModuleReferences)
	var expressions []string
	for _, source := range sources {
		expressions = append(expressions, strings.TrimSpace(file.Text()[source.Specifier().Pos():source.Specifier().End()]))
	}
	if want := []string{"'inner'", "name", "'amd'", "dynamic"}; !reflect.DeepEqual(expressions, want) {
		t.Fatalf("sources = %q, want %q", expressions, want)
	}
	if Collect(nil, AllModuleReferences) != nil || Collect(file, 0) != nil {
		t.Fatal("empty selection returned sources")
	}
}

func TestCollectParenthesizedRequire(t *testing.T) {
	file := parseModuleSpecifierCacheFile(`(require)('parenthesized'); require?.('optional'); require('two', 'args'); (require as any)('asserted');`)
	var names []string
	for _, source := range Collect(file, CommonJSReferences) {
		names = append(names, source.Specifier().Text())
	}
	if want := []string{"parenthesized", "optional"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("require sources = %q, want %q", names, want)
	}
}

func TestCollectImportAttributes(t *testing.T) {
	file := parseModuleSpecifierCacheFile(`
		import first from "./data.json" with { type: "json", mode: "strict" };
		import second from "./data.json" with { "mode": "strict", "type": "json" };
		export { value } from "./data.json" with { type: "text" };
		import("./data.json", { with: { type: "json" } });
		import("./data.json", options);
		import duplicate from "./data.json" with { type: "json", type: "text" };
	`)
	sources := Collect(file, ESModuleReferences)
	if len(sources) != 6 {
		t.Fatalf("collected %d sources, want 6", len(sources))
	}
	if sources[0].Attributes().Key() == "" || sources[0].Attributes().Key() != sources[1].Attributes().Key() {
		t.Fatalf("reordered attributes have keys %q and %q", sources[0].Attributes().Key(), sources[1].Attributes().Key())
	}
	if value, ok := sources[2].Attributes().Value("type"); !ok || value != "text" {
		t.Fatalf("export type attribute = (%q, %v), want (text, true)", value, ok)
	}
	if value, ok := sources[3].Attributes().Value("type"); !ok || value != "json" {
		t.Fatalf("dynamic import type attribute = (%q, %v), want (json, true)", value, ok)
	}
	if sources[4].Attributes().State != AttributesDynamic {
		t.Fatalf("dynamic options state = %v, want AttributesDynamic", sources[4].Attributes().State)
	}
	if sources[0].Attributes().Key() == sources[2].Attributes().Key() {
		t.Fatal("different attribute values produced the same key")
	}
	if sources[5].Attributes().State != AttributesInvalid {
		t.Fatalf("duplicate attributes state = %v, want AttributesInvalid", sources[5].Attributes().State)
	}
}

func TestDynamicImportAttributePresence(t *testing.T) {
	file := parseModuleSpecifierCacheFile(`
		import("./b.js");
		import("./b.js", {});
		import("./b.js", { signal });
		import("./b.js", { signal: value });
		import("./b.js", { ["signal"]: value });
		import("./b.js", options);
		import("./b.js", { with: attrs });
		import("./b.js", { with: attrs, with: other });
		import("./b.js", { ...options });
		import("./b.js", { [key]: value });
	`)
	sources := Collect(file, ESModuleReferences)
	want := []AttributeState{
		AttributesNone,
		AttributesNone,
		AttributesNone,
		AttributesNone,
		AttributesNone,
		AttributesDynamic,
		AttributesDynamic,
		AttributesDynamic,
		AttributesDynamic,
		AttributesDynamic,
	}
	if len(sources) != len(want) {
		t.Fatalf("collected %d sources, want %d", len(sources), len(want))
	}
	for i, state := range want {
		if got := sources[i].Attributes().State; got != state {
			t.Errorf("source %d state = %v, want %v", i, got, state)
		}
	}
}

func TestImportAttributesIgnoreTypeScriptWrappers(t *testing.T) {
	file := parseModuleSpecifierCacheFile(`
		import("a", { with: { type: "json" } } as const);
		import("a", { with: { type: "json" } satisfies object });
		import("a", { with: ({ type: "json" } as const) });
		import("a", { with: { type: "json" as const } });
		import("a", { with: { type: ("json" satisfies string) } });
		import("a", {} as const);
		import("a", { with: { type: "json" } }!);
		import json from "a" with { type: "json" };
	`)
	sources := Collect(file, ESModuleReferences)
	if len(sources) != 8 {
		t.Fatalf("collected %d sources, want 8", len(sources))
	}
	want := sources[7].Attributes().Key()
	for i := range 5 {
		if got := sources[i].Attributes(); got.State != AttributesStatic || got.Key() != want {
			t.Errorf("source %d = (%v, %q), want static %q", i, got.State, got.Key(), want)
		}
	}
	if got := sources[5].Attributes(); got.State != AttributesNone {
		t.Errorf("empty options state = %v, want no attributes", got.State)
	}
	if got := sources[6].Attributes(); got.State != AttributesStatic || got.Key() != want {
		t.Errorf("non-null options = (%v, %q), want static %q", got.State, got.Key(), want)
	}
}

func TestImportAttributesPrototypeSetter(t *testing.T) {
	file := parseModuleSpecifierCacheFile(`
		import("./b", { with: { __proto__: null } });
		import("./b", { with: { "__proto__": null, type: "json" } });
		import("./b", { with: { ["__proto__"]: "x" } });
		import("./b", { __proto__: null, with: { type: "json" } });
		import("./b", { __proto__: proto, with: { type: "json" } });
		import json from "./b" with { type: "json" };
	`)
	sources := Collect(file, ESModuleReferences)
	if len(sources) != 6 {
		t.Fatalf("collected %d sources, want 6", len(sources))
	}
	if got := sources[0].Attributes(); got.State != AttributesStatic || got.Key() != "" || len(got.Entries()) != 0 {
		t.Errorf("proto-only set = (%v, %q), want empty static", got.State, got.Key())
	}
	json := sources[5].Attributes().Key()
	if got := sources[1].Attributes(); got.State != AttributesStatic || got.Key() != json {
		t.Errorf("proto plus type = (%v, %q), want static %q", got.State, got.Key(), json)
	}
	if value, ok := sources[2].Attributes().Value("__proto__"); !ok || value != "x" {
		t.Errorf("computed __proto__ = (%q, %v), want ordinary attribute (x, true)", value, ok)
	}
	if got := sources[3].Attributes(); got.State != AttributesStatic || got.Key() != json {
		t.Errorf("null-prototype options = (%v, %q), want static %q", got.State, got.Key(), json)
	}
	if got := sources[4].Attributes(); got.State != AttributesStatic || got.Key() != json {
		t.Errorf("own with beside object prototype = (%v, %q), want static %q", got.State, got.Key(), json)
	}
}

func TestImportAttributesOwnWithShadowsPrototype(t *testing.T) {
	file := parseModuleSpecifierCacheFile(`
		import json from "a" with { type: "json" };
		import("a", { __proto__: {}, with: { type: "json" } });
		import("a", { with: { type: "json" }, __proto__: {} });
		import("a", { __proto__: {}, with: {} });
		import("a", { __proto__: { with: { type: "json" } } });
		import("a", { __proto__: {}, with: attrs });
	`)
	sources := Collect(file, ESModuleReferences)
	if len(sources) != 6 {
		t.Fatalf("collected %d sources, want 6", len(sources))
	}
	want := sources[0].Attributes().Key()
	for _, i := range []int{1, 2} {
		if got := sources[i].Attributes(); got.State != AttributesStatic || got.Key() != want {
			t.Errorf("source %d = (%v, %q), want static %q", i, got.State, got.Key(), want)
		}
	}
	if got := sources[3].Attributes(); got.State != AttributesStatic || got.Key() != "" {
		t.Errorf("empty own with = (%v, %q), want empty static", got.State, got.Key())
	}
	if got := sources[4].Attributes().State; got != AttributesDynamic {
		t.Errorf("inherited with state = %v, want AttributesDynamic", got)
	}
	if got := sources[5].Attributes().State; got != AttributesDynamic {
		t.Errorf("identifier with state = %v, want AttributesDynamic", got)
	}
}

func parseBoundModuleFile(source string) *ast.SourceFile {
	file := parseModuleSpecifierCacheFile(source)
	binder.BindSourceFile(file)
	return file
}

func TestImportAttributesUndefinedWith(t *testing.T) {
	file := parseBoundModuleFile(`
		import("./b", { with: undefined });
		import("./b", { with: void 0 });
		import("./b", { __proto__: undefined, with: { type: "json" } });
		import("./b", { __proto__: 1, with: { type: "json" } });
		import json from "./b" with { type: "json" };
		import("./b", { with: undefined, __proto__: {} });
	`)
	sources := Collect(file, ESModuleReferences)
	if len(sources) != 6 {
		t.Fatalf("collected %d sources, want 6", len(sources))
	}
	for _, i := range []int{0, 1, 5} {
		if got := sources[i].Attributes().State; got != AttributesNone {
			t.Errorf("source %d state = %v, want AttributesNone", i, got)
		}
	}
	want := sources[4].Attributes().Key()
	for _, i := range []int{2, 3} {
		if got := sources[i].Attributes(); got.State != AttributesStatic || got.Key() != want {
			t.Errorf("source %d = (%v, %q), want static %q", i, got.State, got.Key(), want)
		}
	}
}

func TestImportAttributesShadowedUndefined(t *testing.T) {
	file := parseBoundModuleFile(`
		import "a";
		function load(undefined) {
			return import("a", { with: undefined });
		}
		function local(value) {
			let undefined = value;
			return import("a", { with: undefined });
		}
		function proto(undefined) {
			return import("a", { __proto__: undefined });
		}
		import("a", { __proto__: undefined });
		import("a", { with: void 0 });
	`)
	sources := Collect(file, ESModuleReferences)
	if len(sources) != 6 {
		t.Fatalf("collected %d sources, want 6", len(sources))
	}
	for _, i := range []int{1, 2, 3} {
		if got := sources[i].Attributes().State; got != AttributesDynamic {
			t.Errorf("source %d state = %v, want AttributesDynamic", i, got)
		}
	}
	for _, i := range []int{4, 5} {
		if got := sources[i].Attributes().State; got != AttributesNone {
			t.Errorf("source %d state = %v, want AttributesNone", i, got)
		}
	}
}

func TestImportAttributesShadowedUndefinedImport(t *testing.T) {
	file := parseBoundModuleFile(`
		import { value as undefined } from "m";
		import("a", { with: undefined });
	`)
	sources := Collect(file, ESModuleReferences)
	if len(sources) != 2 {
		t.Fatalf("collected %d sources, want 2", len(sources))
	}
	if got := sources[1].Attributes().State; got != AttributesDynamic {
		t.Errorf("imported undefined state = %v, want AttributesDynamic", got)
	}
}

func TestImportAttributesUnboundUndefined(t *testing.T) {
	file := parseModuleSpecifierCacheFile(`
		import("a", { with: undefined });
		import("a", { with: void 0 });
	`)
	sources := Collect(file, ESModuleReferences)
	if len(sources) != 2 {
		t.Fatalf("collected %d sources, want 2", len(sources))
	}
	if got := sources[0].Attributes().State; got != AttributesDynamic {
		t.Errorf("unbound undefined state = %v, want AttributesDynamic", got)
	}
	if got := sources[1].Attributes().State; got != AttributesNone {
		t.Errorf("void state = %v, want AttributesNone", got)
	}
}

func TestImportAttributesRejectAssertKeyword(t *testing.T) {
	file := parseModuleSpecifierCacheFile(`
		import json from "./data.json" assert { type: "json" };
		import data from "./data.json" with { type: "json" };
	`)
	sources := Collect(file, ESModuleReferences)
	if len(sources) != 2 {
		t.Fatalf("collected %d sources, want 2", len(sources))
	}
	if got := sources[0].Attributes().State; got != AttributesInvalid {
		t.Errorf("assert state = %v, want AttributesInvalid", got)
	}
	if got := sources[1].Attributes(); got.State != AttributesStatic || got.Key() == sources[0].Attributes().Key() {
		t.Errorf("with state = (%v, %q), want static and distinct from assert", got.State, got.Key())
	}
}

func TestImportAttributesRejectMalformedAndTemplateValues(t *testing.T) {
	cases := []struct {
		name string
		code string
		want AttributeState
	}{
		{
			name: "template literal value",
			code: "import a from './data.json' with { type: `json` };",
			want: AttributesInvalid,
		},
		{
			name: "missing opening brace",
			code: `import b from "./data.json" with;`,
			want: AttributesInvalid,
		},
		{
			name: "unclosed brace",
			code: `import c from "./data.json" with {;`,
			want: AttributesInvalid,
		},
		{
			name: "missing colon",
			code: `import d from "./data.json" with { type "json" };`,
			want: AttributesInvalid,
		},
		{
			name: "valid trailing comma",
			code: `import e from "./data.json" with { type: "json", };`,
			want: AttributesStatic,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := parseModuleSpecifierCacheFile(tc.code)
			sources := Collect(file, ESModuleReferences)
			if len(sources) != 1 {
				t.Fatalf("collected %d sources, want 1", len(sources))
			}
			if got := sources[0].Attributes().State; got != tc.want {
				t.Errorf("state = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestImportAttributesCanonicalizeLineContinuedSurrogatePairs(t *testing.T) {
	file := parseModuleSpecifierCacheFile(
		"import a from './m' with { '🚀': '🚀' };\n" +
			"import b from './m' with { '\\ud83d\\\n\\ude80': '\\ud83d\\\n\\ude80' };\n" +
			"import('./m', { with: { '\\ud83d\\\n\\ude80': '\\ud83d\\\n\\ude80' } });\n" +
			"import dup from './m' with { '🚀': 'a', '\\ud83d\\\n\\ude80': 'b' };\n",
	)
	sources := Collect(file, ESModuleReferences)
	if len(sources) != 4 {
		t.Fatalf("collected %d sources, want 4", len(sources))
	}
	wantKey := sources[0].Attributes().Key()
	for i := 1; i <= 2; i++ {
		got := sources[i].Attributes()
		if got.State != AttributesStatic || got.Key() != wantKey {
			t.Errorf("source %d = (%v, %q), want static %q", i, got.State, got.Key(), wantKey)
		}
		if val, ok := got.Value("🚀"); !ok || val != "🚀" {
			t.Errorf("source %d Value(\"🚀\") = (%q, %v), want (\"🚀\", true)", i, val, ok)
		}
	}
	if got := sources[3].Attributes().State; got != AttributesInvalid {
		t.Errorf("duplicate surrogate-split attribute state = %v, want AttributesInvalid", got)
	}
}

func stringAliasesBuffer(s, backing string) bool {
	if s == "" || backing == "" {
		return false
	}
	base := uintptr(unsafe.Pointer(unsafe.StringData(backing)))
	end := base + uintptr(len(backing))
	ptr := uintptr(unsafe.Pointer(unsafe.StringData(s)))
	return ptr >= base && ptr < end
}

func TestImportAttributesDetached(t *testing.T) {
	t.Parallel()

	file := parseModuleSpecifierCacheFile(`
		import none from "./a";
		import empty from "./a" with {};
		import staticAttrs from "./a" with { type: "json", mode: "strict" };
		import("./a", options);
		import invalid from "./a" with { type: "json", type: "text" };
	`)
	text := file.Text()
	sources := Collect(file, ESModuleReferences)
	if len(sources) != 5 {
		t.Fatalf("collected %d sources, want 5", len(sources))
	}

	var arenaBuf []byte
	intern := func(s string) string {
		if s == "" {
			return ""
		}
		if len(arenaBuf)+len(s) > cap(arenaBuf) {
			next := make([]byte, 0, max(256, len(s)))
			arenaBuf = next
		}
		start := len(arenaBuf)
		arenaBuf = append(arenaBuf, s...)
		return unsafe.String(&arenaBuf[start], len(s))
	}

	for i, src := range sources {
		orig := src.Attributes()
		for _, mode := range []struct {
			name   string
			intern func(string) string
		}{
			{name: "arena", intern: intern},
			{name: "nil-clone", intern: nil},
		} {
			detached := orig.Detached(mode.intern)
			if detached.Node != nil {
				t.Errorf("source %d (%s): Detached retained Node != nil", i, mode.name)
			}
			if detached.State != orig.State {
				t.Errorf("source %d (%s): State = %v, want %v", i, mode.name, detached.State, orig.State)
			}
			if detached.Key() != orig.Key() {
				t.Errorf("source %d (%s): Key() = %q, want %q", i, mode.name, detached.Key(), orig.Key())
			}
			if stringAliasesBuffer(detached.Key(), text) {
				t.Errorf("source %d (%s): Key() aliases file.Text()", i, mode.name)
			}
			if !reflect.DeepEqual(detached.Entries(), orig.Entries()) {
				t.Errorf("source %d (%s): Entries() = %+v, want %+v", i, mode.name, detached.Entries(), orig.Entries())
			}
			for _, entry := range detached.Entries() {
				if stringAliasesBuffer(entry.Name, text) {
					t.Errorf("source %d (%s): entry Name %q aliases file.Text()", i, mode.name, entry.Name)
				}
				if stringAliasesBuffer(entry.Value, text) {
					t.Errorf("source %d (%s): entry Value %q aliases file.Text()", i, mode.name, entry.Value)
				}
				if val, ok := detached.Value(entry.Name); !ok || val != entry.Value {
					t.Errorf("source %d (%s): Value(%q) = (%q, %v), want (%q, true)", i, mode.name, entry.Name, val, ok, entry.Value)
				}
			}
		}
	}
}
