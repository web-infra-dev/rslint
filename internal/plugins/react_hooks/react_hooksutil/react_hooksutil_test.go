package react_hooksutil

import (
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestHookAndComponentNamePredicates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		wantHook       bool
		wantCompiler   bool
		wantComponent  bool
		wantEffectName bool
	}{
		{"", false, false, false, false},
		{"use", true, false, false, false},
		{"use0", true, true, false, false},
		{"useState", true, true, false, false},
		{"useEffect", true, true, false, true},
		{"useLayoutEffect", true, true, false, true},
		{"useEffectEvent", true, true, false, true},
		{"useMyEffect2", true, true, false, true},
		{"useEffect_custom", true, true, false, true},
		{"useEffective", true, true, false, false},
		{"useEffectiveEffect", true, true, false, true},
		{"user", false, false, false, false},
		{"use_foo", false, false, false, false},
		{"Component", false, false, true, false},
		{"A", false, false, true, false},
		{"aComponent", false, false, false, false},
	} {
		if got := IsHookName(tc.name); got != tc.wantHook {
			t.Errorf("IsHookName(%q) = %v, want %v", tc.name, got, tc.wantHook)
		}
		if got := IsCompilerHookName(tc.name); got != tc.wantCompiler {
			t.Errorf("IsCompilerHookName(%q) = %v, want %v", tc.name, got, tc.wantCompiler)
		}
		if got := IsComponentNameStr(tc.name); got != tc.wantComponent {
			t.Errorf("IsComponentNameStr(%q) = %v, want %v", tc.name, got, tc.wantComponent)
		}
		if got := IsEffectStyleHookName(tc.name); got != tc.wantEffectName {
			t.Errorf("IsEffectStyleHookName(%q) = %v, want %v", tc.name, got, tc.wantEffectName)
		}
	}
}

func TestParseAdditionalHooksOptionCaching(t *testing.T) {
	t.Parallel()
	cache := new(rule.OptionCache)
	opts := []any{map[string]any{"additionalHooks": "^(useCustomEffect|useOtherEffect)$"}}
	ctx1 := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: cache})
	ctx2 := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: cache})

	first := ParseAdditionalHooksOption(ctx1, opts)
	second := ParseAdditionalHooksOption(ctx2, opts)
	if !first.Configured || first.Regex == nil {
		t.Fatalf("expected compiled regex, got %+v", first)
	}
	if first.Regex != second.Regex {
		t.Fatal("ParseAdditionalHooksOption did not reuse compiled *RegExp across files in OptionCache")
	}
	if !first.Regex.Test("useCustomEffect") || first.Regex.Test("useOther") {
		t.Fatal("compiled additionalHooks regex matched unexpected inputs")
	}

	// Malformed regex must still report Configured=true so callers override settings fallback.
	badOpts := []any{map[string]any{"additionalHooks": "[unclosed"}}
	bad := ParseAdditionalHooksOption(ctx1, badOpts)
	if !bad.Configured || bad.Regex != nil {
		t.Fatalf("malformed additionalHooks = %+v, want Configured=true Regex=nil", bad)
	}

	// Distinct OptionCaches must not share state.
	otherCtx := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: new(rule.OptionCache)})
	if other := ParseAdditionalHooksOption(otherCtx, opts); other.Regex == first.Regex {
		t.Fatal("distinct OptionCaches unexpectedly shared compiled *RegExp")
	}
}

func TestAdditionalHooksFromContextCachingAndPurity(t *testing.T) {
	t.Parallel()
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		"/hooks-settings-purity/file.tsx": `export const x = 1;`,
	})
	host := hostfs.CreateCompilerHost("/", fs)
	raw, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{}, []string{"/hooks-settings-purity/file.tsx"}, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}
	sf := raw.GetSourceFile("/hooks-settings-purity/file.tsx")
	if sf == nil {
		t.Fatal("source file not found")
	}

	settings := map[string]any{
		"react-hooks": map[string]any{
			"additionalEffectHooks": "^useCustomEffect$",
		},
	}
	env := &rule.RuleEnvironment{Settings: settings}
	var tracker lintprogram.ExternalReadTracker
	p := lintprogram.NewFromCompiler(raw).WithExternalReadTracker(&tracker)

	ctx1 := lintprogram.BindContext(rule.RuleContext{SourceFile: sf, Settings: settings}, p).
		WithFileCache(rule.NewFileCacheWithEnvironment("/", env))
	ctx2 := lintprogram.BindContext(rule.RuleContext{SourceFile: sf, Settings: settings}, p).
		WithFileCache(rule.NewFileCacheWithEnvironment("/", env))

	r1 := AdditionalHooksFromContext(ctx1, "additionalEffectHooks")
	r2 := AdditionalHooksFromContext(ctx2, "additionalEffectHooks")
	if r1 == nil || r1 != r2 {
		t.Fatalf("expected cached non-nil regex reused across files, got r1=%v r2=%v", r1, r2)
	}
	if tracker.ObservedProgram() || tracker.ObservedExternalFS() {
		t.Fatalf("AdditionalHooksFromContext must not observe Program/FS: observedProgram=%v observedFS=%v",
			tracker.ObservedProgram(), tracker.ObservedExternalFS())
	}

	// Concurrent reads on shared environment must be race-free.
	sharedEnv := &rule.RuleEnvironment{Settings: settings}
	var wg sync.WaitGroup
	results := make([]any, 16)
	for i := range results {
		wg.Go(func() {
			c := rule.RuleContext{Settings: settings}.WithFileCache(rule.NewFileCacheWithEnvironment("/", sharedEnv))
			results[i] = AdditionalHooksFromContext(c, "additionalEffectHooks")
		})
	}
	wg.Wait()
	for i := 1; i < len(results); i++ {
		if results[i] != results[0] {
			t.Fatal("concurrent AdditionalHooksFromContext calls did not share one compiled regex")
		}
	}

	// Malformed settings regex returns nil cleanly and caches the miss.
	badSettings := map[string]any{
		"react-hooks": map[string]any{
			"additionalEffectHooks": "[invalid",
		},
	}
	badEnv := &rule.RuleEnvironment{Settings: badSettings}
	badCtx := rule.RuleContext{Settings: badSettings}.WithFileCache(rule.NewFileCacheWithEnvironment("/", badEnv))
	if got := AdditionalHooksFromContext(badCtx, "additionalEffectHooks"); got != nil {
		t.Fatalf("expected nil for malformed settings regex, got %v", got)
	}
}
