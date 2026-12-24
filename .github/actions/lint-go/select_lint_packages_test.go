package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const testModRoot = "/repo"
const testModPath = "github.com/web-infra-dev/rslint"

func makeMetadata(t *testing.T, packages []goPackage) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, pkg := range packages {
		pkg.Module = &struct {
			Dir string `json:"Dir"`
		}{Dir: testModRoot}
		if err := enc.Encode(pkg); err != nil {
			t.Fatalf("encode package %s: %v", pkg.ImportPath, err)
		}
	}
	return &buf
}

func sampleGraph() []goPackage {
	pkg := func(rel string, opts ...func(*goPackage)) goPackage {
		p := goPackage{
			ImportPath: testModPath + "/" + rel,
			Dir:        filepath.Join(testModRoot, filepath.FromSlash(rel)),
		}
		for _, opt := range opts {
			opt(&p)
		}
		return p
	}
	withImports := func(dirs ...string) func(*goPackage) {
		return func(p *goPackage) {
			for _, dir := range dirs {
				p.Imports = append(p.Imports, testModPath+"/"+dir)
			}
		}
	}
	withTestImports := func(dirs ...string) func(*goPackage) {
		return func(p *goPackage) {
			p.TestGoFiles = []string{"foo_test.go"}
			for _, dir := range dirs {
				p.TestImports = append(p.TestImports, testModPath+"/"+dir)
			}
		}
	}
	withXTestImports := func(dirs ...string) func(*goPackage) {
		return func(p *goPackage) {
			p.XTestGoFiles = []string{"foo_ext_test.go"}
			for _, dir := range dirs {
				p.XTestImports = append(p.XTestImports, testModPath+"/"+dir)
			}
		}
	}
	withEmbeds := func(files ...string) func(*goPackage) {
		return func(p *goPackage) {
			p.EmbedFiles = append(p.EmbedFiles, files...)
		}
	}
	withTestEmbeds := func(files ...string) func(*goPackage) {
		return func(p *goPackage) {
			p.TestEmbedFiles = append(p.TestEmbedFiles, files...)
		}
	}

	return []goPackage{
		pkg("internal/rule"),
		pkg("internal/utils/regexputil", withImports("internal/rule")),
		pkg("internal/linter", withImports("internal/rule"), withTestImports("internal/plugins/import/rules/no_cycle")),
		pkg("internal/rule_tester", withImports("internal/linter", "internal/rule")),
		pkg("internal/plugins/typescript/rules/fixtures"),
		pkg("internal/rules/no_lonely_if",
			withImports("internal/rule"),
			withTestImports("internal/rule_tester", "internal/plugins/typescript/rules/fixtures"),
			withEmbeds("no_lonely_if.schema.json"),
		),
		pkg("internal/rules/no_shadow",
			withImports("internal/rule", "internal/utils/regexputil"),
			withTestImports("internal/rule_tester"),
		),
		pkg("internal/plugins/typescript/rules/no_shadow",
			withImports("internal/rule", "internal/rules/no_shadow"),
			withTestImports("internal/rule_tester", "internal/plugins/typescript/rules/fixtures"),
		),
		pkg("internal/plugins/typescript/rules/no_namespace",
			withImports("internal/rule"),
			withTestImports("internal/rule_tester", "internal/plugins/typescript/rules/fixtures"),
			withTestEmbeds("testdata/extra.txt"),
		),
		pkg("internal/plugins/import/rules/no_cycle",
			withImports("internal/rule"),
			withTestImports("internal/rule_tester"),
		),
		pkg("internal/plugins/typescript",
			withImports("internal/rule", "internal/plugins/typescript/rules/no_shadow", "internal/plugins/typescript/rules/no_namespace"),
		),
		pkg("internal/plugins/import",
			withImports("internal/rule", "internal/plugins/import/rules/no_cycle"),
		),
		pkg("internal/plugins/rstest/rules/valid_expect", withImports("internal/rule")),
		pkg("internal/plugins/rstest",
			withImports("internal/rule", "internal/plugins/rstest/rules/valid_expect"),
			withXTestImports("internal/plugins/rstest/rules/valid_expect", "internal/linter"),
		),
		pkg("internal/rules",
			withImports(
				"internal/rule",
				"internal/rules/no_lonely_if",
				"internal/rules/no_shadow",
				"internal/plugins/typescript",
				"internal/plugins/import",
				"internal/plugins/rstest",
			),
		),
		pkg("cmd/rslint", withImports("internal/rules", "internal/linter")),
	}
}

func TestSelectLintPackages(t *testing.T) {
	tmpDir := t.TempDir()
	existingDoc := filepath.Join(tmpDir, "internal/rules/no_lonely_if/no_lonely_if.md")
	if err := os.MkdirAll(filepath.Dir(existingDoc), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(existingDoc, []byte("# doc"), 0o644); err != nil {
		t.Fatal(err)
	}
	statInTmp := func(rel string) (os.FileInfo, error) {
		return os.Stat(filepath.Join(tmpDir, rel))
	}

	tests := []struct {
		name    string
		changed []string
		want    []string
		wantErr bool
	}{
		{
			name:    "leaf rule prod edit stops at plugin aggregator",
			changed: []string{"internal/plugins/typescript/rules/no_namespace/no_namespace.go"},
			want:    []string{"./internal/plugins/typescript/rules/no_namespace"},
		},
		{
			name:    "leaf core rule prod edit stops at internal/rules aggregator",
			changed: []string{"internal/rules/no_lonely_if/no_lonely_if.go"},
			want:    []string{"./internal/rules/no_lonely_if"},
		},
		{
			name:    "leaf rule embedded schema edit treated as prod change",
			changed: []string{"internal/rules/no_lonely_if/no_lonely_if.schema.json"},
			want:    []string{"./internal/rules/no_lonely_if"},
		},
		{
			name:    "cross-imported core rule propagates to extending plugin rule only",
			changed: []string{"internal/rules/no_shadow/no_shadow.go"},
			want: []string{
				"./internal/plugins/typescript/rules/no_shadow",
				"./internal/rules/no_shadow",
			},
		},
		{
			name:    "test-only edit in shared core rule does not propagate",
			changed: []string{"internal/rules/no_shadow/no_shadow_test.go"},
			want:    []string{"./internal/rules/no_shadow"},
		},
		{
			name:    "rule imported by linter test selects linter without fanning through linter",
			changed: []string{"internal/plugins/import/rules/no_cycle/no_cycle.go"},
			want: []string{
				"./internal/linter",
				"./internal/plugins/import/rules/no_cycle",
			},
		},
		{
			name:    "rule imported by aggregator xtest still cuts at aggregator",
			changed: []string{"internal/plugins/rstest/rules/valid_expect/valid_expect.go"},
			want:    []string{"./internal/plugins/rstest/rules/valid_expect"},
		},
		{
			name:    "shared util edit propagates through rules and stops at aggregators",
			changed: []string{"internal/utils/regexputil/regexputil.go"},
			want: []string{
				"./internal/plugins/typescript/rules/no_shadow",
				"./internal/rules/no_shadow",
				"./internal/utils/regexputil",
			},
		},
		{
			name:    "fixtures package edit is not cut as a rule package",
			changed: []string{"internal/plugins/typescript/rules/fixtures/fixtures.go"},
			want: []string{
				"./internal/plugins/typescript/rules/fixtures",
				"./internal/plugins/typescript/rules/no_namespace",
				"./internal/plugins/typescript/rules/no_shadow",
				"./internal/rules/no_lonely_if",
			},
		},
		{
			name:    "direct plugin aggregator edit propagates to internal/rules and cmd/rslint",
			changed: []string{"internal/plugins/typescript/plugin.go"},
			want: []string{
				"./cmd/rslint",
				"./internal/plugins/typescript",
				"./internal/rules",
			},
		},
		{
			name:    "internal/rule edit propagates everywhere including aggregators",
			changed: []string{"internal/rule/context.go"},
			want: []string{
				"./cmd/rslint",
				"./internal/linter",
				"./internal/plugins/import",
				"./internal/plugins/import/rules/no_cycle",
				"./internal/plugins/rstest",
				"./internal/plugins/rstest/rules/valid_expect",
				"./internal/plugins/typescript",
				"./internal/plugins/typescript/rules/no_namespace",
				"./internal/plugins/typescript/rules/no_shadow",
				"./internal/rule",
				"./internal/rule_tester",
				"./internal/rules",
				"./internal/rules/no_lonely_if",
				"./internal/rules/no_shadow",
				"./internal/utils/regexputil",
			},
		},
		{
			name:    "testdata fixture edit selects owning package only",
			changed: []string{"internal/plugins/typescript/rules/no_namespace/testdata/case.ts"},
			want:    []string{"./internal/plugins/typescript/rules/no_namespace"},
		},
		{
			name:    "platform-specific go file edit treated as prod change",
			changed: []string{"cmd/rslint/signal_windows.go"},
			want:    []string{"./cmd/rslint"},
		},
		{
			name:    "existing unowned doc edit returns empty list",
			changed: []string{"internal/rules/no_lonely_if/no_lonely_if.md"},
			want:    []string{},
		},
		{
			name:    "deleted doc errors to trigger full fallback",
			changed: []string{"internal/rules/no_lonely_if/deleted.md"},
			wantErr: true,
		},
		{
			name:    "deleted package errors to trigger full fallback",
			changed: []string{"internal/rules/removed_rule/removed_rule.go"},
			wantErr: true,
		},
		{
			name:    "path outside cmd/internal errors",
			changed: []string{"shim/ast/shim.go"},
			wantErr: true,
		},
	}

	packages := sampleGraph()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := selectLintPackages(tc.changed, makeMetadata(t, packages), statInTmp)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
