package utils

import (
	"fmt"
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
