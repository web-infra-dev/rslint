package rule

import (
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/core"
)

func TestGlobalsCopiedViewsKeepFileConfiguration(t *testing.T) {
	t.Parallel()

	options := LanguageOptions{ECMAVersion: 5, SourceType: "commonjs"}
	init := CommonJSGlobalsInit()
	declarations := []InlineGlobal{{
		Name: "custom", Access: GlobalAccessOff,
		NameRanges: []core.TextRange{core.NewTextRange(10, 16), core.NewTextRange(30, 36)},
	}}
	original := NewGlobals(options, init,
		map[string]GlobalAccess{"custom": GlobalAccessReadonly},
		map[string]GlobalAccess{"custom": GlobalAccessOff}, declarations)
	copied := original
	access := original.Access
	options = LanguageOptions{ECMAVersion: 2026, SourceType: "module"}
	init = GlobalsInit{}
	original = NewGlobals(options, init,
		map[string]GlobalAccess{"custom": GlobalAccessWritable}, nil, nil)
	if access("custom") != GlobalAccessOff {
		t.Fatal("a captured view changed when the original was reassigned")
	}

	for _, test := range []struct {
		name         string
		view         Globals
		version      int
		require      GlobalAccess
		custom       GlobalAccess
		declarations []InlineGlobal
	}{
		{"zero", Globals{}, LatestECMAScriptVersion, GlobalAccessUnset, GlobalAccessUnset, nil},
		{"first file", copied, 5, GlobalAccessReadonly, GlobalAccessOff, declarations},
		{"another rule in first file", copied, 5, GlobalAccessReadonly, GlobalAccessOff, declarations},
		{"second file", original, 2026, GlobalAccessUnset, GlobalAccessWritable, nil},
		{"empty declarations", NewGlobals(LanguageOptions{}, GlobalsInit{}, nil, nil, []InlineGlobal{}), LatestECMAScriptVersion, GlobalAccessUnset, GlobalAccessUnset, []InlineGlobal{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := test.view.EffectiveECMAVersion(); got != test.version {
				t.Errorf("EffectiveECMAVersion() = %d, want %d", got, test.version)
			}
			if got := test.view.LanguageAccess("require"); got != test.require {
				t.Errorf("LanguageAccess(require) = %s, want %s", got, test.require)
			}
			if got := test.view.Access("custom"); got != test.custom {
				t.Errorf("Access(custom) = %s, want %s", got, test.custom)
			}
			if got := test.view.InlineDeclarations(); !reflect.DeepEqual(got, test.declarations) {
				t.Errorf("InlineDeclarations() = %#v, want %#v", got, test.declarations)
			}
			seed := map[string]bool{"custom": true, "require": true, "unrelated": true}
			test.view.ApplyTo(seed)
			// An unmentioned custom name remains part of the caller's seed.
			wantCustom := test.custom != GlobalAccessOff
			if seed["custom"] != wantCustom || seed["require"] != test.require.IsDeclared() || !seed["unrelated"] {
				t.Errorf("ApplyTo() did not preserve the file's globals: %v", seed)
			}
		})
	}
}

func TestECMAScriptGlobalsMatchESLint10_8(t *testing.T) {
	t.Parallel()
	if LatestECMAScriptVersion != 2026 {
		t.Fatalf("ESLint 10.8 snapshot expects latest=2026, got %d; update the snapshot with the target ESLint version", LatestECMAScriptVersion)
	}

	// Snapshot of ESLint 10.8 conf/globals.js, grouped by first edition.
	additions := []struct {
		version int
		names   string
	}{
		{
			version: 3,
			names: "Array Boolean constructor Date decodeURI decodeURIComponent " +
				"encodeURI encodeURIComponent Error escape eval EvalError Function " +
				"hasOwnProperty Infinity isFinite isNaN isPrototypeOf Math NaN " +
				"Number Object parseFloat parseInt propertyIsEnumerable RangeError " +
				"ReferenceError RegExp String SyntaxError toLocaleString toString " +
				"TypeError undefined unescape URIError valueOf",
		},
		{version: 5, names: "JSON"},
		{
			version: 2015,
			names: "ArrayBuffer DataView Float32Array Float64Array Int16Array " +
				"Int32Array Int8Array Intl Map Promise Proxy Reflect Set Symbol " +
				"Uint16Array Uint32Array Uint8Array Uint8ClampedArray WeakMap WeakSet",
		},
		{version: 2017, names: "Atomics SharedArrayBuffer"},
		{version: 2020, names: "BigInt BigInt64Array BigUint64Array globalThis"},
		{version: 2021, names: "AggregateError FinalizationRegistry WeakRef"},
		{version: 2025, names: "Float16Array Iterator"},
		{
			version: 2026,
			names:   "AsyncDisposableStack DisposableStack SuppressedError Temporal",
		},
	}

	expected := map[string]bool{}
	groupIndex := 0
	for _, version := range []int{
		3, 5, 2015, 2016, 2017, 2018, 2019, 2020, 2021, 2022, 2023, 2024, 2025, 2026,
	} {
		for groupIndex < len(additions) && additions[groupIndex].version <= version {
			for _, name := range strings.Fields(additions[groupIndex].names) {
				expected[name] = true
			}
			groupIndex++
		}

		globals := NewGlobals(LanguageOptions{ECMAVersion: version}, GlobalsInit{}, nil, nil, nil)
		actualCount := 0
		for name := range ecmaScriptGlobalIntroducedIn {
			if globals.LanguageAccess(name).IsDeclared() {
				actualCount++
			}
		}
		if actualCount != len(expected) {
			t.Errorf("ES%d global count = %d, want %d", version, actualCount, len(expected))
		}
		for name := range expected {
			if !globals.LanguageAccess(name).IsDeclared() {
				t.Errorf("ES%d is missing ESLint global %q", version, name)
			}
		}
	}

	latest := Globals{}
	for name := range ecmaScriptGlobalIntroducedIn {
		if !expected[name] {
			t.Errorf("latest contains non-ESLint global %q", name)
		}
		if !latest.LanguageAccess(name).IsDeclared() {
			t.Errorf("latest unexpectedly excludes %q", name)
		}
	}
	if latest.Access("AsyncIterator").IsDeclared() {
		t.Fatal("AsyncIterator is TypeScript-only and must not be a runtime language global")
	}
}

func TestGlobalsPrecedenceMatrix(t *testing.T) {
	t.Parallel()

	levels := []GlobalAccess{
		GlobalAccessUnset,
		GlobalAccessOff,
		GlobalAccessReadonly,
		GlobalAccessWritable,
	}
	for _, name := range []string{"Promise", "customGlobal"} {
		language := GlobalAccessUnset
		if name == "Promise" {
			language = GlobalAccessReadonly
		}
		for _, configAccess := range levels {
			for _, inlineAccess := range levels {
				config := accessMap(name, configAccess)
				inline := accessMap(name, inlineAccess)
				globals := NewGlobals(LanguageOptions{ECMAVersion: 2015}, GlobalsInit{}, config, inline, nil)

				wantConfigured := language
				if configAccess != GlobalAccessUnset {
					wantConfigured = configAccess
				}
				wantFinal := wantConfigured
				if inlineAccess != GlobalAccessUnset {
					wantFinal = inlineAccess
				}
				wantOverride := configAccess
				if inlineAccess != GlobalAccessUnset {
					wantOverride = inlineAccess
				}

				if got := globals.LanguageAccess(name); got != language {
					t.Errorf("%s config=%s inline=%s: LanguageAccess=%s, want %s", name, configAccess, inlineAccess, got, language)
				}
				if got := globals.ConfigOverride(name); got != configAccess {
					t.Errorf("%s config=%s inline=%s: ConfigOverride=%s, want %s", name, configAccess, inlineAccess, got, configAccess)
				}
				if got := globals.ConfiguredAccess(name); got != wantConfigured {
					t.Errorf("%s config=%s inline=%s: ConfiguredAccess=%s, want %s", name, configAccess, inlineAccess, got, wantConfigured)
				}
				if got := globals.Access(name); got != wantFinal {
					t.Errorf("%s config=%s inline=%s: Access=%s, want %s", name, configAccess, inlineAccess, got, wantFinal)
				}
				if got := globals.Override(name); got != wantOverride {
					t.Errorf("%s config=%s inline=%s: Override=%s, want %s", name, configAccess, inlineAccess, got, wantOverride)
				}
			}
		}
	}
}

func TestGlobalsApplyToGatesSeededECMAScriptNames(t *testing.T) {
	t.Parallel()

	globals := NewGlobals(
		LanguageOptions{ECMAVersion: 5},
		GlobalsInit{},
		map[string]GlobalAccess{"customGlobal": GlobalAccessReadonly},
		map[string]GlobalAccess{"JSON": GlobalAccessOff},
		nil,
	)
	dst := map[string]bool{
		"Promise":  true,
		"Temporal": true,
		"window":   true,
	}
	globals.ApplyTo(dst)

	for _, name := range []string{"Promise", "Temporal", "JSON"} {
		if dst[name] {
			t.Errorf("ApplyTo retained unavailable or disabled ECMAScript global %q", name)
		}
	}
	for _, name := range []string{"Object", "customGlobal", "window"} {
		if !dst[name] {
			t.Errorf("ApplyTo removed declared or unrelated seeded global %q", name)
		}
	}
}

func TestGlobalsApplyToCanRestoreOlderEditionNameFromConfig(t *testing.T) {
	t.Parallel()

	globals := NewGlobals(
		LanguageOptions{ECMAVersion: 5},
		GlobalsInit{},
		map[string]GlobalAccess{"Promise": GlobalAccessReadonly},
		nil,
		nil,
	)
	dst := map[string]bool{"Promise": true, "Temporal": true}
	globals.ApplyTo(dst)

	if !dst["Promise"] {
		t.Error("ApplyTo removed Promise even though config explicitly restored it")
	}
	if dst["Temporal"] {
		t.Error("ApplyTo retained an unconfigured future-edition global")
	}
}

func TestLanguageDefaultsPrecedenceAndApplyTo(t *testing.T) {
	t.Parallel()

	globals := NewGlobals(
		LanguageOptions{},
		CommonJSGlobalsInit(),
		map[string]GlobalAccess{
			"exports": GlobalAccessReadonly,
			"require": GlobalAccessOff,
		},
		map[string]GlobalAccess{
			"module":  GlobalAccessWritable,
			"require": GlobalAccessWritable,
		},
		nil,
	)

	wantLanguage := map[string]GlobalAccess{
		"exports": GlobalAccessWritable,
		"global":  GlobalAccessReadonly,
		"module":  GlobalAccessReadonly,
		"require": GlobalAccessReadonly,
	}
	wantFinal := map[string]GlobalAccess{
		"exports": GlobalAccessReadonly,
		"global":  GlobalAccessReadonly,
		"module":  GlobalAccessWritable,
		"require": GlobalAccessWritable,
	}
	for name, want := range wantLanguage {
		if got := globals.LanguageAccess(name); got != want {
			t.Errorf("LanguageAccess(%q) = %s, want %s", name, got, want)
		}
		if got := globals.Access(name); got != wantFinal[name] {
			t.Errorf("Access(%q) = %s, want %s", name, got, wantFinal[name])
		}
		if globals.IsECMAScriptGlobalName(name) {
			t.Errorf("CommonJS name %q was classified as an ECMAScript global", name)
		}
	}

	dst := map[string]bool{
		"__dirname": true,
		"process":   true,
	}
	globals.ApplyTo(dst)
	for name := range wantFinal {
		if !dst[name] {
			t.Errorf("ApplyTo did not declare %q", name)
		}
	}
	for _, name := range []string{"__filename", "Buffer", "console"} {
		if dst[name] {
			t.Errorf("ApplyTo unexpectedly declared %q", name)
		}
	}
	// ApplyTo preserves unrelated seed data; the resolved defaults themselves must
	// not introduce any of these host names.
	if !dst["__dirname"] || !dst["process"] {
		t.Fatal("ApplyTo removed unrelated seed data")
	}
}

func TestLanguageDefaultsCanBeDisabled(t *testing.T) {
	t.Parallel()

	globals := NewGlobals(
		LanguageOptions{},
		CommonJSGlobalsInit(),
		map[string]GlobalAccess{"require": GlobalAccessReadonly},
		map[string]GlobalAccess{"require": GlobalAccessOff},
		nil,
	)
	dst := map[string]bool{"require": true}
	globals.ApplyTo(dst)
	if globals.Access("require") != GlobalAccessOff || dst["require"] {
		t.Fatal("final inline off did not remove the CommonJS require global")
	}
}

func TestLanguageDefaultsDoNotLeakThroughApplyToSeed(t *testing.T) {
	t.Parallel()

	globals := NewGlobals(LanguageOptions{}, GlobalsInit{}, nil, nil, nil)
	dst := map[string]bool{
		"exports": true,
		"global":  true,
		"module":  true,
		"require": true,
		"custom":  true,
	}

	globals.ApplyTo(dst)
	for _, entry := range languageGlobalCatalog {
		if dst[entry.name] {
			t.Errorf("ApplyTo retained inactive language-default global %q", entry.name)
		}
	}
	if !dst["custom"] {
		t.Fatal("ApplyTo removed an unrelated seed entry")
	}
}

func accessMap(name string, access GlobalAccess) map[string]GlobalAccess {
	if access == GlobalAccessUnset {
		return nil
	}
	return map[string]GlobalAccess{name: access}
}

type countingInlineGlobalsLoader struct {
	calls        atomic.Int32
	overrides    map[string]GlobalAccess
	declarations []InlineGlobal
}

func (l *countingInlineGlobalsLoader) LoadInlineGlobals() (map[string]GlobalAccess, []InlineGlobal) {
	l.calls.Add(1)
	return l.overrides, l.declarations
}

func TestNewLazyGlobalsDefersAndLoadsOnceConcurrently(t *testing.T) {
	t.Parallel()

	declarations := []InlineGlobal{{
		Name:       "custom",
		Access:     GlobalAccessWritable,
		NameRanges: []core.TextRange{core.NewTextRange(10, 16)},
	}}
	loader := &countingInlineGlobalsLoader{
		overrides:    map[string]GlobalAccess{"custom": GlobalAccessWritable, "JSON": GlobalAccessOff},
		declarations: declarations,
	}
	globals := NewLazyGlobals(
		LanguageOptions{ECMAVersion: 2020},
		CommonJSGlobalsInit(),
		map[string]GlobalAccess{"fromConfig": GlobalAccessReadonly},
		loader,
	)

	// Non-inline queries must not invoke the inline loader.
	if got := globals.EffectiveECMAVersion(); got != 2020 {
		t.Fatalf("EffectiveECMAVersion() = %d, want 2020", got)
	}
	if got := globals.LanguageAccess("require"); got != GlobalAccessReadonly {
		t.Fatalf("LanguageAccess(require) = %s, want readonly", got)
	}
	if !globals.IsECMAScriptGlobalName("Promise") {
		t.Fatal("IsECMAScriptGlobalName(Promise) = false, want true")
	}
	if got := globals.ConfigOverride("fromConfig"); got != GlobalAccessReadonly {
		t.Fatalf("ConfigOverride(fromConfig) = %s, want readonly", got)
	}
	if got := globals.ConfiguredAccess("JSON"); got != GlobalAccessReadonly {
		t.Fatalf("ConfiguredAccess(JSON) = %s, want readonly", got)
	}
	if calls := loader.calls.Load(); calls != 0 {
		t.Fatalf("non-inline queries triggered %d loader calls, want 0", calls)
	}

	// Globals remains comparable as a map key across copies.
	copied := globals
	keyed := map[Globals]int{globals: 1}
	if keyed[copied] != 1 {
		t.Fatal("copied lazy Globals did not match original map key")
	}

	// Concurrent inline-sensitive queries trigger the loader exactly once.
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := copied.Access("custom"); got != GlobalAccessWritable {
				t.Errorf("Access(custom) = %s, want writable", got)
			}
			if got := copied.Access("JSON"); got != GlobalAccessOff {
				t.Errorf("Access(JSON) = %s, want off", got)
			}
			if got := copied.Override("custom"); got != GlobalAccessWritable {
				t.Errorf("Override(custom) = %s, want writable", got)
			}
			if got := copied.InlineDeclarations(); !reflect.DeepEqual(got, declarations) {
				t.Errorf("InlineDeclarations() = %#v, want %#v", got, declarations)
			}
			dst := map[string]bool{"JSON": true}
			copied.ApplyTo(dst)
			if dst["JSON"] || !dst["custom"] || !dst["fromConfig"] {
				t.Errorf("ApplyTo() = %#v, want JSON=false, custom=true, fromConfig=true", dst)
			}
		}()
	}
	wg.Wait()

	if calls := loader.calls.Load(); calls != 1 {
		t.Fatalf("inline loader called %d times, want 1", calls)
	}
	if globals.data.inlineLoader != nil {
		t.Fatal("inlineLoader was not released after loading")
	}

	// Nil loader behaves identically to empty inline globals without panicking.
	nilLoader := NewLazyGlobals(LanguageOptions{ECMAVersion: 5}, GlobalsInit{}, nil, nil)
	if nilLoader.Access("Promise").IsDeclared() || !nilLoader.Access("JSON").IsDeclared() {
		t.Fatal("nil-loader lazy Globals returned unexpected edition defaults")
	}
}
