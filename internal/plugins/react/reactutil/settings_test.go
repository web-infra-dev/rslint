package reactutil

import (
	"reflect"
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestGetReactSettingsParityAndCaching(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		code     string
		settings map[string]interface{}
	}{
		{
			name:     "nil settings",
			code:     `const x = 1;`,
			settings: nil,
		},
		{
			name:     "non-react settings only",
			code:     `const x = 1;`,
			settings: map[string]interface{}{"jsx-a11y": map[string]interface{}{"components": map[string]interface{}{"Link": "a"}}},
		},
		{
			name: "configured version pragma fragment createClass and wrappers",
			code: `const x = 1;`,
			settings: map[string]interface{}{
				"react": map[string]interface{}{
					"version":        "18.2.0-rc.1",
					"defaultVersion": "17.0.2",
					"pragma":         "Preact",
					"fragment":       "Frag",
					"createClass":    "makeClass",
				},
				"componentWrapperFunctions": []interface{}{
					"observer",
					map[string]interface{}{"property": "styled", "object": "<pragma>"},
					map[string]interface{}{"property": "wrap", "object": "Lib"},
				},
				"propWrapperFunctions": []interface{}{
					"forbidExtraProps",
					"Object.assign",
					map[string]interface{}{"object": "Exact", "property": "wrap", "exact": true},
				},
			},
		},
		{
			name: "file-level @jsx overrides settings pragma and <pragma> placeholder",
			code: `/** @jsx Custom.h */ const x = <div />;`,
			settings: map[string]interface{}{
				"react": map[string]interface{}{
					"pragma":  "Preact",
					"version": "16.8",
				},
				"componentWrapperFunctions": []interface{}{
					map[string]interface{}{"property": "memo", "object": "<pragma>"},
				},
			},
		},
		{
			name: "invalid settings pragma falls back to React",
			code: `const x = 1;`,
			settings: map[string]interface{}{
				"react": map[string]interface{}{
					"pragma":  "123-invalid",
					"version": "detect",
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/settings.tsx", PathKey: "/settings.tsx"}, tc.code, core.ScriptKindTSX)
			env := &rule.RuleEnvironment{Settings: tc.settings}
			ctx1 := rule.RuleContext{SourceFile: sf, Settings: tc.settings}.WithFileCache(rule.NewFileCacheWithEnvironment("/", env))
			ctx2 := rule.RuleContext{SourceFile: sf, Settings: tc.settings}.WithFileCache(rule.NewFileCacheWithEnvironment("/", env))

			s1 := GetReactSettings(ctx1)
			s2 := GetReactSettings(ctx2)
			if s1 != s2 {
				t.Fatal("GetReactSettings did not reuse cached *ReactSettings across files sharing RuleEnvironment")
			}

			wantMaj, wantMin, wantPat := ParseReactVersion(tc.settings)
			if s1.Version != [3]int{wantMaj, wantMin, wantPat} {
				t.Fatalf("Version = %v, want [%d %d %d]", s1.Version, wantMaj, wantMin, wantPat)
			}
			for _, check := range [][3]int{{16, 1, 0}, {16, 4, 0}, {18, 2, 0}, {18, 3, 0}, {19, 0, 0}} {
				got := s1.VersionLessThan(check[0], check[1], check[2])
				want := ReactVersionLessThan(tc.settings, check[0], check[1], check[2])
				if got != want {
					t.Fatalf("VersionLessThan(%v) = %v, want %v", check, got, want)
				}
			}
			if s1.Pragma != GetReactPragma(tc.settings) {
				t.Fatalf("Pragma = %q, want %q", s1.Pragma, GetReactPragma(tc.settings))
			}
			if s1.Fragment != GetReactFragmentPragma(tc.settings) {
				t.Fatalf("Fragment = %q, want %q", s1.Fragment, GetReactFragmentPragma(tc.settings))
			}
			if s1.CreateClass != GetReactCreateClass(tc.settings) {
				t.Fatalf("CreateClass = %q, want %q", s1.CreateClass, GetReactCreateClass(tc.settings))
			}
			pragma := s1.EffectivePragma(ctx1)
			if !reflect.DeepEqual(s1.ComponentWrappers(pragma), GetComponentWrapperFunctions(tc.settings, pragma)) {
				t.Fatalf("ComponentWrappers(%q) = %+v, want %+v", pragma, s1.ComponentWrappers(pragma), GetComponentWrapperFunctions(tc.settings, pragma))
			}
			if !reflect.DeepEqual(s1.PropWrappers, GetPropWrapperFunctions(tc.settings)) {
				t.Fatalf("PropWrappers = %+v, want %+v", s1.PropWrappers, GetPropWrapperFunctions(tc.settings))
			}
		})
	}
}

func TestGetReactSettingsZeroAllocAndIsolation(t *testing.T) {
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/alloc.tsx", PathKey: "/alloc.tsx"}, `const x = 1;`, core.ScriptKindTSX)

	// Empty settings: zero allocations.
	emptyCtx := rule.RuleContext{SourceFile: sf}.WithFileCache(rule.NewFileCache())
	if allocs := testing.AllocsPerRun(50, func() {
		s := GetReactSettings(emptyCtx)
		_ = s.ComponentWrappers(s.EffectivePragma(emptyCtx))
	}); allocs != 0 {
		t.Fatalf("empty settings allocated %v times, want 0", allocs)
	}

	// Configured settings with bound RuleEnvironment: zero allocations on warm FileCache.
	settings := map[string]interface{}{
		"react": map[string]interface{}{
			"version": "18.2.0",
			"pragma":  "React",
		},
		"componentWrapperFunctions": []interface{}{"observer"},
		"propWrapperFunctions":      []interface{}{"forbidExtraProps"},
	}
	env := &rule.RuleEnvironment{Settings: settings}
	fc := rule.NewFileCacheWithEnvironment("/", env)
	ctx := rule.RuleContext{SourceFile: sf, Settings: settings}.WithFileCache(fc)
	warm := GetReactSettings(ctx)
	if allocs := testing.AllocsPerRun(50, func() {
		s := GetReactSettings(ctx)
		_ = s.ComponentWrappers(s.EffectivePragma(ctx))
	}); allocs != 0 {
		t.Fatalf("warm bound RuleEnvironment allocated %v times, want 0", allocs)
	}

	// Different environments must not share cached settings.
	otherEnv := &rule.RuleEnvironment{Settings: map[string]interface{}{
		"react": map[string]interface{}{"version": "16.0.0"},
	}}
	otherCtx := rule.RuleContext{SourceFile: sf, Settings: otherEnv.Settings}.WithFileCache(rule.NewFileCacheWithEnvironment("/", otherEnv))
	if other := GetReactSettings(otherCtx); other == warm || other.Version != [3]int{16, 0, 0} {
		t.Fatalf("distinct RuleEnvironment received wrong settings: %+v", other)
	}

	// Unbound context (env == nil) must parse freshly without aliasing mutable settings.
	mutable := map[string]interface{}{"react": map[string]interface{}{"version": "17.0.0"}}
	unboundCtx := rule.RuleContext{SourceFile: sf, Settings: mutable}.WithFileCache(rule.NewFileCache())
	if got := GetReactSettings(unboundCtx).Version; got != [3]int{17, 0, 0} {
		t.Fatalf("unbound version = %v, want [17 0 0]", got)
	}
	mutable["react"].(map[string]interface{})["version"] = "18.3.0"
	if got := GetReactSettings(unboundCtx).Version; got != [3]int{18, 3, 0} {
		t.Fatalf("mutated unbound version = %v, want [18 3 0]", got)
	}

	// Concurrent reads on a shared RuleEnvironment must be race-free and share one instance.
	sharedEnv := &rule.RuleEnvironment{Settings: settings}
	results := make([]*ReactSettings, 16)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			c := rule.RuleContext{SourceFile: sf, Settings: settings}.WithFileCache(rule.NewFileCacheWithEnvironment("/", sharedEnv))
			results[i] = GetReactSettings(c)
		})
	}
	wg.Wait()
	for i := 1; i < len(results); i++ {
		if results[i] != results[0] {
			t.Fatal("concurrent GetReactSettings calls returned different pointers for the same RuleEnvironment")
		}
	}
}

func TestGetReactSettingsDoesNotObserveProgram(t *testing.T) {
	t.Parallel()
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		"/react-settings-purity/file.tsx": `export const x = <div />;`,
	})
	host := hostfs.CreateCompilerHost("/", fs)
	raw, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{}, []string{"/react-settings-purity/file.tsx"}, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}
	sf := raw.GetSourceFile("/react-settings-purity/file.tsx")
	if sf == nil {
		t.Fatal("source file not found")
	}

	settings := map[string]interface{}{"react": map[string]interface{}{"version": "18.2.0"}}
	env := &rule.RuleEnvironment{Settings: settings}
	var tracker lintprogram.ExternalReadTracker
	p := lintprogram.NewFromCompiler(raw).WithExternalReadTracker(&tracker)
	ctx := lintprogram.BindContext(rule.RuleContext{SourceFile: sf, Settings: settings}, p).
		WithFileCache(rule.NewFileCacheWithEnvironment("/", env))

	got := GetReactSettings(ctx)
	if got.Version != [3]int{18, 2, 0} {
		t.Fatalf("Version = %v, want [18 2 0]", got.Version)
	}
	if tracker.ObservedProgram() || tracker.ObservedExternalFS() {
		t.Fatalf("GetReactSettings must not observe Program/FS: observedProgram=%v observedFS=%v",
			tracker.ObservedProgram(), tracker.ObservedExternalFS())
	}
}

func TestParseReactVersionStringEdgeCases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw    string
		want   [3]int
		wantOK bool
	}{
		{raw: "", wantOK: false},
		{raw: "detect", wantOK: false},
		{raw: "18", want: [3]int{18, 0, 0}, wantOK: true},
		{raw: "18.", want: [3]int{18, 0, 0}, wantOK: true},
		{raw: "18.x", want: [3]int{18, 0, 0}, wantOK: true},
		{raw: "16..3", want: [3]int{16, 0, 0}, wantOK: true},
		{raw: "^16.8.3-rc.1", want: [3]int{16, 8, 3}, wantOK: true},
		{raw: "v19.0.1+build.4", want: [3]int{19, 0, 1}, wantOK: true},
		{raw: "9999999999999999999999999.2.3", want: [3]int{0, 2, 3}, wantOK: true},
	} {
		got, ok := parseReactVersionString(tc.raw)
		if ok != tc.wantOK || got != tc.want {
			t.Fatalf("parseReactVersionString(%q) = (%v, %v), want (%v, %v)", tc.raw, got, ok, tc.want, tc.wantOK)
		}
	}
}
