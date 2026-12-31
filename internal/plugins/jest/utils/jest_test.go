package utils

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/iovfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestJestVersionPackageLookup(t *testing.T) {
	for _, test := range []struct{ metadata, want string }{
		{`{"dependencies":{"jest":"^29"},"devDependencies":{"jest":"^30"}}`, "^29"},
		{`{"devDependencies":{"jest":"^30"},"peerDependencies":{"jest":"^28"}}`, "^30"},
		{`{"peerDependencies":{"jest":"^28"},"optionalDependencies":{"jest":"^27"}}`, "^28"},
		{`{"optionalDependencies":{"jest":"^27"}}`, "^27"},
		{`{"dependencies":null,"devDependencies":{"jest":"^30"}}`, "^30"},
		{`{"dependencies":{"jest":null},"devDependencies":{"jest":"^30"}}`, ""},
		{`{"dependencies":{"jest":""},"devDependencies":{"jest":"^30"}}`, ""},
		{`{"dependencies":{"jest":29}}`, ""},
		{`{"dependencies":{"jest":"^29"},"devDependencies":{"other":42}}`, ""},
		{`{"dependencies":{"jest":"^29"},"optionalDependencies":{"other":true}}`, ""},
		{`{"dependencies":"^29"}`, ""},
		{`{"dependencies":["jest"]}`, ""},
		{`{}`, ""}, {`null`, ""}, {`["jest"]`, ""}, {`{`, ""},
	} {
		t.Run(test.metadata, func(t *testing.T) {
			fs := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), map[string]string{
				"/jest-metadata/nested/file.js":      "jest.resetModuleRegistry();",
				"/jest-metadata/nested/sibling.js":   "jest.resetModuleRegistry();",
				"/jest-metadata/package.json":        `{"dependencies":{"jest":"^20"}}`,
				"/jest-metadata/nested/package.json": test.metadata,
			})
			p, err := program.NewFromRoots(program.RootOptions{
				Host: hostfs.CreateCompilerHost("/jest-metadata", fs), CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue, AllowJs: core.TSTrue}, RootFileNames: []string{"/jest-metadata/nested/file.js", "/jest-metadata/nested/sibling.js"},
			})
			if err != nil {
				t.Fatal(err)
			}
			file := p.GetSourceFile("/jest-metadata/nested/file.js")
			sibling := p.GetSourceFile("/jest-metadata/nested/sibling.js")
			ctx := program.BindContext(rule.RuleContext{SourceFile: file}, p)
			siblingCtx := program.BindContext(rule.RuleContext{SourceFile: sibling}, p)
			if got := readJestVersionFromPackageJson(ctx); got != test.want {
				t.Fatalf("Jest version = %q, want %q", got, test.want)
			}
			// Cached hit on same and sibling files must return identical results concurrently.
			var wg sync.WaitGroup
			for range 8 {
				wg.Go(func() {
					if got := readJestVersionFromPackageJson(ctx); got != test.want {
						t.Errorf("cached Jest version = %q, want %q", got, test.want)
					}
					if got := readJestVersionFromPackageJson(siblingCtx); got != test.want {
						t.Errorf("sibling cached Jest version = %q, want %q", got, test.want)
					}
				})
			}
			wg.Wait()
		})
	}

	t.Run("nil source file and invalid program", func(t *testing.T) {
		if got := readJestVersionFromPackageJson(rule.RuleContext{}); got != "" {
			t.Fatalf("nil SourceFile = %q, want empty", got)
		}
		if got := GetJestVersion(rule.RuleContext{}); got != DefaultJestVersion {
			t.Fatalf("GetJestVersion(empty) = %q, want %q", got, DefaultJestVersion)
		}
	})

	t.Run("SharedFSCache reuses across sibling programs and isolates separate VFS", func(t *testing.T) {
		overlay := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), map[string]string{
			"/jest-shared/nested/a.js":         "jest.fn();",
			"/jest-shared/nested/b.js":         "jest.fn();",
			"/jest-shared/nested/package.json": `{"devDependencies":{"jest":"^29.7.0"}}`,
		})
		newProg := func(cwd, rootFile string) *program.Program {
			p, err := program.NewFromRoots(program.RootOptions{
				Host:            hostfs.CreateCompilerHost(cwd, overlay),
				CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue, AllowJs: core.TSTrue},
				RootFileNames:   []string{rootFile},
				SingleThreaded:  true,
			})
			if err != nil {
				t.Fatal(err)
			}
			return p
		}

		sharedFS := program.NewSharedFSCache()
		var t1, t2 program.ExternalReadTracker
		p1 := newProg("/jest-shared", "/jest-shared/nested/a.js").WithSharedFSCache(sharedFS).WithExternalReadTracker(&t1)
		p2 := newProg("/other-cwd", "/jest-shared/nested/b.js").WithSharedFSCache(sharedFS).WithExternalReadTracker(&t2)

		ctx1 := program.BindContext(rule.RuleContext{SourceFile: p1.GetSourceFile("/jest-shared/nested/a.js")}, p1)
		ctx2 := program.BindContext(rule.RuleContext{SourceFile: p2.GetSourceFile("/jest-shared/nested/b.js")}, p2)

		if got := readJestVersionFromPackageJson(ctx1); got != "^29.7.0" {
			t.Fatalf("p1 Jest version = %q, want ^29.7.0", got)
		}
		if !t1.ObservedExternalFS() {
			t.Fatal("p1 did not record external FS read")
		}
		// Probe the shared key directly on p2 before FindNearest can mask a
		// bypassed version cache. jestVersionFromPackage itself is pure over pkg,
		// so ObservedExternalFS is recorded by FindNearest inside the helper.
		cached := program.CachedByFS(p2, jestVersionKey("/jest-shared/nested"), func() string {
			t.Fatal("sibling missed the Jest version cached by p1")
			return ""
		})
		if cached != "^29.7.0" {
			t.Fatalf("unexpected shared version %q", cached)
		}
		if got := readJestVersionFromPackageJson(ctx2); got != "^29.7.0" {
			t.Fatalf("p2 Jest version = %q, want ^29.7.0", got)
		}
		if !t2.ObservedExternalFS() {
			t.Fatal("p2 did not record external FS read via FindNearest")
		}

		isolatedFS := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), map[string]string{
			"/jest-shared/nested/a.js":         "jest.fn();",
			"/jest-shared/nested/package.json": `{"devDependencies":{"jest":"^30.0.0"}}`,
		})
		isolated, err := program.NewFromRoots(program.RootOptions{
			Host:            hostfs.CreateCompilerHost("/jest-shared", isolatedFS),
			CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue, AllowJs: core.TSTrue},
			RootFileNames:   []string{"/jest-shared/nested/a.js"},
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		isoCtx := program.BindContext(rule.RuleContext{SourceFile: isolated.GetSourceFile("/jest-shared/nested/a.js")}, isolated)
		if got := readJestVersionFromPackageJson(isoCtx); got != "^30.0.0" {
			t.Fatalf("isolated Jest version = %q, want ^30.0.0", got)
		}
	})
}

func TestMayContainJestKindPredicates(t *testing.T) {
	t.Parallel()
	makeCtx := func(code string, settings map[string]interface{}) rule.RuleContext {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/a.ts", PathKey: "/a.ts"}, code, core.ScriptKindTS)
		return rule.RuleContext{SourceFile: sf, Settings: settings}
	}

	plain := makeCtx(`export const x = 1;`, nil)
	if MayContainJestCall(plain) || MayContainJestBlock(plain) || MayContainJestTest(plain) ||
		MayContainJestDescribe(plain) || MayContainJestHook(plain) || MayContainJestExpect(plain) ||
		MayContainJestUtilities(plain) {
		t.Fatal("plain file unexpectedly matched a Jest gate")
	}

	settings := map[string]interface{}{
		"jest": map[string]interface{}{
			"globalAliases": map[string]interface{}{
				"describe":   []interface{}{"context"},
				"it":         []interface{}{"spec"},
				"beforeEach": []interface{}{"setup"},
				"expect":     []interface{}{"assertThat"},
				"jest":       []interface{}{"runner"},
			},
		},
	}
	if !MayContainJestDescribe(makeCtx(`context('a', () => {});`, settings)) {
		t.Fatal("expected describe alias to pass MayContainJestDescribe")
	}
	if !MayContainJestTest(makeCtx(`spec('a', () => {});`, settings)) {
		t.Fatal("expected test alias to pass MayContainJestTest")
	}
	if !MayContainJestHook(makeCtx(`setup(() => {});`, settings)) {
		t.Fatal("expected hook alias to pass MayContainJestHook")
	}
	if !MayContainJestExpect(makeCtx(`assertThat(1).toBe(1);`, settings)) {
		t.Fatal("expected expect alias to pass MayContainJestExpect")
	}
	if !MayContainJestUtilities(makeCtx(`runner.fn();`, settings)) {
		t.Fatal("expected jest alias to pass MayContainJestUtilities")
	}

	imported := makeCtx(`import { test as myCase } from '@jest/globals'; myCase('x', () => {});`, nil)
	if !MayContainJestTest(imported) || !MayContainJestDescribe(imported) || !MayContainJestExpect(imported) || !MayContainJestHook(imported) || !MayContainJestUtilities(imported) {
		t.Fatal("@jest/globals import must pass all Jest gates")
	}

	// Repeated aliases deduplicate and stay under the pre-filter cap.
	repeatedAliases := make([]interface{}, 64)
	for i := range repeatedAliases {
		repeatedAliases[i] = "mySpec"
	}
	repeatedSettings := map[string]interface{}{
		"jest": map[string]interface{}{
			"globalAliases": map[string]interface{}{
				"it": repeatedAliases,
			},
		},
	}
	idx := buildGlobalJestAliasIndex(repeatedSettings)
	if idx.testAliases.tooLarge || len(idx.testAliases.names) != 1 || idx.testAliases.names[0] != "mySpec" {
		t.Fatalf("repeated aliases were not deduplicated: %+v", idx.testAliases)
	}
	if MayContainJestTest(makeCtx(`export const x = 1;`, repeatedSettings)) {
		t.Fatal("deduplicated single alias should still skip plain file")
	}
	if !MayContainJestTest(makeCtx(`mySpec('a', () => {});`, repeatedSettings)) {
		t.Fatal("deduplicated alias should match file using it")
	}

	// Alias groups exceeding maxGlobalAliasPreFilterNames skip per-alias text
	// scans and conservatively return true without affecting other families.
	manyAliases := make([]interface{}, maxGlobalAliasPreFilterNames+4)
	for i := range manyAliases {
		manyAliases[i] = fmt.Sprintf("customDescribe%d", i)
	}
	largeSettings := map[string]interface{}{
		"jest": map[string]interface{}{
			"globalAliases": map[string]interface{}{
				"describe": manyAliases,
			},
		},
	}
	largeIdx := buildGlobalJestAliasIndex(largeSettings)
	if !largeIdx.describeAliases.tooLarge || largeIdx.describeAliases.names != nil ||
		!largeIdx.blockAliases.tooLarge || !largeIdx.allAliases.tooLarge {
		t.Fatalf("large alias group should disable upfront alias scan: %+v", largeIdx)
	}
	if largeIdx.testAliases.tooLarge || largeIdx.hookAliases.tooLarge ||
		largeIdx.expectAliases.tooLarge || largeIdx.jestAliases.tooLarge {
		t.Fatalf("unrelated alias groups must remain bounded: %+v", largeIdx)
	}
	plainLarge := makeCtx(`export const x = 1;`, largeSettings)
	if !MayContainJestDescribe(plainLarge) || !MayContainJestBlock(plainLarge) || !MayContainJestCall(plainLarge) {
		t.Fatal("over-cap describe alias group must conservatively pass describe/block/call gates")
	}
	if MayContainJestTest(plainLarge) || MayContainJestHook(plainLarge) ||
		MayContainJestExpect(plainLarge) || MayContainJestUtilities(plainLarge) {
		t.Fatal("over-cap describe alias group must not affect unrelated gates")
	}

	// Cross-kind alias (e.g. mapping `it` to `describe`) must still pass MayContainJestDescribe.
	crossKindSettings := map[string]interface{}{
		"jest": map[string]interface{}{
			"globalAliases": map[string]interface{}{
				"describe": []interface{}{"it"},
			},
		},
	}
	if !MayContainJestDescribe(makeCtx(`it('suite', () => {});`, crossKindSettings)) {
		t.Fatal("cross-kind alias must pass MayContainJestDescribe")
	}

	// Unicode-escaped Jest identifiers must never produce false negatives.
	// cspell:ignore expec
	escapedExpect := makeCtx("expec\\u0074(1).toBe(1);", nil)
	if !MayContainJestExpect(escapedExpect) || !MayContainJestCall(escapedExpect) {
		t.Fatal("escaped expect identifier must pass MayContainJestExpect and MayContainJestCall")
	}
}

func TestMayContainJestFileCacheReuseAndZeroAllocs(t *testing.T) {
	sf := parser.ParseSourceFile(
		ast.SourceFileParseOptions{FileName: "/plain.ts", PathKey: "/plain.ts"},
		"export function add(a: number, b: number) { return a + b; }\n",
		core.ScriptKindTS,
	)
	cache := rule.NewFileCache()
	ctx := (rule.RuleContext{SourceFile: sf}).WithFileCache(cache)

	// Warm all signals in the per-file cache.
	if MayContainJestCall(ctx) || MayContainJestBlock(ctx) || MayContainJestTest(ctx) ||
		MayContainJestDescribe(ctx) || MayContainJestHook(ctx) || MayContainJestExpect(ctx) ||
		MayContainJestUtilities(ctx) {
		t.Fatal("plain file unexpectedly matched a Jest gate")
	}

	allocs := testing.AllocsPerRun(50, func() {
		if MayContainJestCall(ctx) || MayContainJestBlock(ctx) || MayContainJestTest(ctx) ||
			MayContainJestDescribe(ctx) || MayContainJestHook(ctx) || MayContainJestExpect(ctx) ||
			MayContainJestUtilities(ctx) {
			t.Fatal("warm cached file unexpectedly matched a Jest gate")
		}
	})
	if allocs != 0 {
		t.Fatalf("warm MayContainJest* calls allocated %v times, want 0", allocs)
	}
}

func BenchmarkReadJestVersionFromPackageJson(b *testing.B) {
	var pkgBuf strings.Builder
	pkgBuf.WriteString(`{"name":"bench-app","dependencies":{`)
	for i := range 80 {
		if i > 0 {
			pkgBuf.WriteByte(',')
		}
		fmt.Fprintf(&pkgBuf, `"pkg-%03d":"^1.0.%d"`, i, i)
	}
	pkgBuf.WriteString(`},"devDependencies":{"jest":"^29.7.0"`)
	for i := range 80 {
		fmt.Fprintf(&pkgBuf, `,"dev-pkg-%03d":"^2.0.%d"`, i, i)
	}
	pkgBuf.WriteString(`}}`)

	fs := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), map[string]string{
		"/jest-bench/src/a.test.js": "test('a', () => {});",
		"/jest-bench/package.json":  pkgBuf.String(),
	})
	p, err := program.NewFromRoots(program.RootOptions{
		Host:            hostfs.CreateCompilerHost("/jest-bench", fs),
		CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue, AllowJs: core.TSTrue},
		RootFileNames:   []string{"/jest-bench/src/a.test.js"},
	})
	if err != nil {
		b.Fatal(err)
	}
	file := p.GetSourceFile("/jest-bench/src/a.test.js")
	ctx := program.BindContext(rule.RuleContext{SourceFile: file}, p)
	if got := GetJestVersion(ctx); got != "^29.7.0" {
		b.Fatalf("GetJestVersion = %q, want ^29.7.0", got)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if got := GetJestVersion(ctx); got != "^29.7.0" {
			b.Fatal(got)
		}
	}
}

func TestGlobalJestAliasIndexEnvironmentCaching(t *testing.T) {
	t.Parallel()

	settings1 := map[string]any{
		"jest": map[string]any{
			"globalAliases": map[string]any{
				"describe": []any{"context"},
				"it":       []any{"specify"},
			},
		},
	}
	settings2 := map[string]any{
		"jest": map[string]any{
			"globalAliases": map[string]any{
				"describe": []any{"suite"},
			},
		},
	}
	env1 := &rule.RuleEnvironment{Settings: settings1}
	env2 := &rule.RuleEnvironment{Settings: settings2}

	ctx1a := rule.RuleContext{Settings: settings1}.WithFileCache(rule.NewFileCacheWithEnvironment("/", env1))
	ctx1b := rule.RuleContext{Settings: settings1}.WithFileCache(rule.NewFileCacheWithEnvironment("/", env1))
	ctx2 := rule.RuleContext{Settings: settings2}.WithFileCache(rule.NewFileCacheWithEnvironment("/", env2))

	idx1a := globalJestAliasIndexForContext(ctx1a)
	idx1b := globalJestAliasIndexForContext(ctx1b)
	idx2 := globalJestAliasIndexForContext(ctx2)

	if idx1a.aliasToCanon["context"] != "describe" || idx1a.aliasToCanon["specify"] != "it" {
		t.Fatalf("unexpected env1 alias map: %#v", idx1a.aliasToCanon)
	}
	if reflect.ValueOf(idx1a.aliasToCanon).Pointer() != reflect.ValueOf(idx1b.aliasToCanon).Pointer() {
		t.Fatal("globalJestAliasIndexForContext did not reuse alias index across files sharing RuleEnvironment")
	}
	if reflect.ValueOf(idx1a.aliasToCanon).Pointer() == reflect.ValueOf(idx2.aliasToCanon).Pointer() ||
		idx2.aliasToCanon["suite"] != "describe" || idx2.aliasToCanon["context"] != "" {
		t.Fatalf("distinct RuleEnvironments collided: %#v", idx2.aliasToCanon)
	}
}
