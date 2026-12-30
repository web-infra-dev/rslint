package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/bmatcuk/doublestar/v4"
)

const testModRoot = "/repo"
const testModPath = "github.com/web-infra-dev/rslint"

// makeMetadata emits a stream matching `go list -test -json`, including
// original matched packages, generated `.test` binaries, and test variants.
func makeMetadata(t *testing.T, packages []goPackage) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, pkg := range packages {
		pkg.Module = &struct {
			Dir string `json:"Dir"`
		}{Dir: testModRoot}
		if len(pkg.Match) == 0 && pkg.ForTest == "" {
			pkg.Match = []string{"./internal/..."}
		}
		if err := enc.Encode(pkg); err != nil {
			t.Fatalf("encode package %s: %v", pkg.ImportPath, err)
		}
		if len(pkg.TestGoFiles) > 0 || len(pkg.XTestGoFiles) > 0 {
			// Generated test binary record (ForTest == "" and Match == nil).
			if err := enc.Encode(goPackage{
				ImportPath: pkg.ImportPath + ".test",
			}); err != nil {
				t.Fatalf("encode test binary %s: %v", pkg.ImportPath, err)
			}
			// Test variant record contributing test dependencies.
			testDeps := slices.Concat(pkg.Deps, pkg.TestImports, pkg.XTestImports)
			if err := enc.Encode(goPackage{
				ImportPath: pkg.ImportPath + " [" + pkg.ImportPath + ".test]",
				ForTest:    pkg.ImportPath,
				Match:      pkg.Match,
				Deps:       testDeps,
			}); err != nil {
				t.Fatalf("encode test variant %s: %v", pkg.ImportPath, err)
			}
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
				imp := testModPath + "/" + dir
				p.Imports = append(p.Imports, imp)
				p.Deps = append(p.Deps, imp)
			}
		}
	}
	withExtraDeps := func(dirs ...string) func(*goPackage) {
		return func(p *goPackage) {
			for _, dir := range dirs {
				p.Deps = append(p.Deps, testModPath+"/"+dir)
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
	withXTestEmbeds := func(files ...string) func(*goPackage) {
		return func(p *goPackage) {
			p.XTestEmbedFiles = append(p.XTestEmbedFiles, files...)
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
		pkg("internal/rules/grouped_accessor_pairs",
			withImports("internal/rule"),
			withTestImports("internal/rule_tester"),
			withEmbeds("grouped_accessor_pairs.schema.json"),
			withTestEmbeds("grouped_accessor_pairs_upstream.json"),
		),
		pkg("internal/rules/no_shadow",
			withImports("internal/rule", "internal/utils/regexputil"),
			withTestImports("internal/rule_tester"),
		),
		pkg("internal/plugins/typescript/rules/no_shadow",
			withImports("internal/rule", "internal/rules/no_shadow"),
			withExtraDeps("internal/utils/regexputil"),
			withTestImports("internal/rule_tester", "internal/plugins/typescript/rules/fixtures"),
		),
		pkg("internal/plugins/typescript/rules/no_namespace",
			withImports("internal/rule"),
			withTestImports("internal/rule_tester", "internal/plugins/typescript/rules/fixtures"),
			withXTestImports("internal/rule_tester"),
			withXTestEmbeds("no_namespace_upstream.json"),
		),
		pkg("internal/plugins/import/rules/no_cycle",
			withImports("internal/rule"),
			withTestImports("internal/rule_tester"),
		),
		pkg("internal/plugins/typescript",
			withImports("internal/rule", "internal/plugins/typescript/rules/no_shadow", "internal/plugins/typescript/rules/no_namespace"),
			withExtraDeps("internal/rules/no_shadow", "internal/utils/regexputil"),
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
				"internal/rules/grouped_accessor_pairs",
				"internal/rules/no_shadow",
				"internal/plugins/typescript",
				"internal/plugins/import",
				"internal/plugins/rstest",
			),
			withExtraDeps(
				"internal/plugins/typescript/rules/no_shadow",
				"internal/plugins/typescript/rules/no_namespace",
				"internal/plugins/import/rules/no_cycle",
				"internal/plugins/rstest/rules/valid_expect",
				"internal/utils/regexputil",
			),
		),
		pkg("cmd/rslint",
			withImports("internal/rules", "internal/linter"),
			withExtraDeps(
				"internal/rule",
				"internal/rules/no_lonely_if",
				"internal/rules/grouped_accessor_pairs",
				"internal/rules/no_shadow",
				"internal/plugins/typescript",
				"internal/plugins/typescript/rules/no_shadow",
				"internal/plugins/typescript/rules/no_namespace",
				"internal/plugins/import",
				"internal/plugins/import/rules/no_cycle",
				"internal/plugins/rstest",
				"internal/plugins/rstest/rules/valid_expect",
				"internal/utils/regexputil",
			),
		),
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
			name:    "test embedded fixture outside testdata selects owning package only",
			changed: []string{"internal/rules/grouped_accessor_pairs/grouped_accessor_pairs_upstream.json"},
			want:    []string{"./internal/rules/grouped_accessor_pairs"},
		},
		{
			name:    "xtest embedded fixture outside testdata selects owning package only",
			changed: []string{"internal/plugins/typescript/rules/no_namespace/no_namespace_upstream.json"},
			want:    []string{"./internal/plugins/typescript/rules/no_namespace"},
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
				"./internal/rules/grouped_accessor_pairs",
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
			got, err := selectPackages("lint", tc.changed, makeMetadata(t, packages), statInTmp)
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

func TestSelectTestPackages(t *testing.T) {
	packages := sampleGraph()
	statNever := func(string) (os.FileInfo, error) {
		return nil, os.ErrNotExist
	}

	tests := []struct {
		name    string
		changed []string
		want    []string
	}{
		{
			name:    "leaf rule edit includes registries and cmd/rslint",
			changed: []string{"internal/plugins/typescript/rules/no_namespace/no_namespace.go"},
			want: []string{
				testModPath + "/cmd/rslint",
				testModPath + "/internal/plugins/typescript",
				testModPath + "/internal/plugins/typescript/rules/no_namespace",
				testModPath + "/internal/rules",
			},
		},
		{
			name:    "test embedded fixture outside testdata selects owning package and dependents",
			changed: []string{"internal/rules/grouped_accessor_pairs/grouped_accessor_pairs_upstream.json"},
			want: []string{
				testModPath + "/cmd/rslint",
				testModPath + "/internal/rules",
				testModPath + "/internal/rules/grouped_accessor_pairs",
			},
		},
		{
			name:    "fixtures package selects all test dependents via test variants",
			changed: []string{"internal/plugins/typescript/rules/fixtures/fixtures.go"},
			want: []string{
				testModPath + "/internal/plugins/typescript/rules/fixtures",
				testModPath + "/internal/plugins/typescript/rules/no_namespace",
				testModPath + "/internal/plugins/typescript/rules/no_shadow",
				testModPath + "/internal/rules/no_lonely_if",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := selectPackages("test", tc.changed, makeMetadata(t, packages), statNever)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func parseDetectChangesAction(t *testing.T) (filters map[string][]string, classifyScript string) {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	actionPath := filepath.Join(wd, "..", "detect-changes", "action.yml")
	raw, err := os.ReadFile(actionPath)
	if err != nil {
		t.Fatalf("read detect-changes action: %v", err)
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")

	filters = map[string][]string{}
	inFilters := false
	filtersIndent := 0
	currentFilter := ""
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if !inFilters {
			if trimmed == "filters: |" {
				inFilters = true
				filtersIndent = indent
			}
			continue
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if indent <= filtersIndent {
			break
		}
		if strings.HasSuffix(trimmed, ":") && !strings.HasPrefix(trimmed, "- ") {
			currentFilter = strings.TrimSuffix(trimmed, ":")
			continue
		}
		if strings.HasPrefix(trimmed, "- ") && currentFilter != "" {
			pat := strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))
			pat = strings.Trim(pat, "'\"")
			filters[currentFilter] = append(filters[currentFilter], pat)
		}
	}

	runStart := -1
	runIndent := 0
	for i, line := range lines {
		if strings.TrimSpace(line) == "run: |" {
			runStart = i + 1
			runIndent = len(line) - len(strings.TrimLeft(line, " "))
			break
		}
	}
	if runStart < 0 {
		t.Fatal("missing Classify changes run block in detect-changes/action.yml")
	}
	var scriptLines []string
	bodyIndent := -1
	for _, line := range lines[runStart:] {
		if strings.TrimSpace(line) == "" {
			scriptLines = append(scriptLines, "")
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if indent <= runIndent {
			break
		}
		if bodyIndent < 0 {
			bodyIndent = indent
		}
		if len(line) >= bodyIndent {
			scriptLines = append(scriptLines, line[bodyIndent:])
		} else {
			scriptLines = append(scriptLines, strings.TrimLeft(line, " "))
		}
	}
	return filters, strings.Join(scriptLines, "\n") + "\n"
}

func matchFilterEvery(t *testing.T, patterns []string, file string) bool {
	t.Helper()
	for _, pat := range patterns {
		neg := strings.HasPrefix(pat, "!")
		glob := strings.TrimPrefix(pat, "!")
		matched, err := doublestar.Match(glob, file)
		if err != nil {
			t.Fatalf("match %q against %q: %v", pat, file, err)
		}
		if neg && matched {
			return false
		}
		if !neg && !matched {
			return false
		}
	}
	return true
}

func TestDetectChangesActionGoMode(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not available")
	}

	filters, script := parseDetectChangesAction(t)
	for _, name := range []string{"go", "go_test_protocol", "go_test_fixtures"} {
		pats := filters[name]
		if len(pats) != 1 {
			t.Fatalf("filter %q has %d patterns (%v), want 1 (predicate-quantifier is every)", name, len(pats), pats)
		}
	}

	const validBefore = "1111111111111111111111111111111111111111"
	const zeroBefore = "0000000000000000000000000000000000000000"

	tests := []struct {
		name       string
		event      string
		ref        string
		headRef    string
		refName    string
		pushBefore string
		files      []string
		wantMode   string
	}{
		{
			name:       "main push changing only frame-schema.ts stays full",
			event:      "push",
			ref:        "refs/heads/main",
			refName:    "main",
			pushBefore: validBefore,
			files:      []string{"packages/rslint/src/languages/js/frame-schema.ts"},
			wantMode:   "full",
		},
		{
			name:       "main push changing only type-service-protocol.ts stays full",
			event:      "push",
			ref:        "refs/heads/main",
			refName:    "main",
			pushBefore: validBefore,
			files:      []string{"packages/rslint/src/languages/js/type-service-protocol.ts"},
			wantMode:   "full",
		},
		{
			name:       "main push changing only packages/rslint/fixtures stays full",
			event:      "push",
			ref:        "refs/heads/main",
			refName:    "main",
			pushBefore: validBefore,
			files:      []string{"packages/rslint/fixtures/src/extra.ts"},
			wantMode:   "full",
		},
		{
			name:     "PR changing only frame-schema.ts stays full",
			event:    "pull_request",
			ref:      "refs/pull/1/merge",
			headRef:  "feat/schema",
			files:    []string{"packages/rslint/src/languages/js/frame-schema.ts"},
			wantMode: "full",
		},
		{
			name:     "PR changing only type-service-protocol.ts stays full",
			event:    "pull_request",
			ref:      "refs/pull/1/merge",
			headRef:  "feat/protocol",
			files:    []string{"packages/rslint/src/languages/js/type-service-protocol.ts"},
			wantMode: "full",
		},
		{
			name:     "PR changing only packages/rslint/fixtures stays full",
			event:    "pull_request",
			ref:      "refs/pull/1/merge",
			headRef:  "feat/fixtures",
			files:    []string{"packages/rslint/fixtures/src/extra.ts"},
			wantMode: "full",
		},
		{
			name:       "main push changing only unrelated package file skips Go",
			event:      "push",
			ref:        "refs/heads/main",
			refName:    "main",
			pushBefore: validBefore,
			files:      []string{"packages/rslint/src/cli.ts"},
			wantMode:   "skip",
		},
		{
			name:       "main push changing only docs and website skips Go",
			event:      "push",
			ref:        "refs/heads/main",
			refName:    "main",
			pushBefore: validBefore,
			files:      []string{"README.md", "website/docs/guide.md"},
			wantMode:   "skip",
		},
		{
			name:       "main push changing internal Go file stays full",
			event:      "push",
			ref:        "refs/heads/main",
			refName:    "main",
			pushBefore: validBefore,
			files:      []string{"internal/rules/no_var/no_var.go"},
			wantMode:   "full",
		},
		{
			name:     "PR changing internal Go file stays affected",
			event:    "pull_request",
			ref:      "refs/pull/1/merge",
			headRef:  "fix/no-var",
			files:    []string{"internal/rules/no_var/no_var.go"},
			wantMode: "affected",
		},
		{
			name:       "main push with empty diff stays full",
			event:      "push",
			ref:        "refs/heads/main",
			refName:    "main",
			pushBefore: validBefore,
			files:      nil,
			wantMode:   "full",
		},
		{
			name:       "main push with zero before SHA stays full",
			event:      "push",
			ref:        "refs/heads/main",
			refName:    "main",
			pushBefore: zeroBefore,
			files:      []string{"packages/rslint/src/cli.ts"},
			wantMode:   "full",
		},
		{
			name:     "release branch PR stays full",
			event:    "pull_request",
			ref:      "refs/pull/1/merge",
			headRef:  "chore/release-1.0.0",
			files:    []string{"packages/rslint/src/cli.ts"},
			wantMode: "full",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			goFiles := []string{}
			externalInputs := false
			for _, file := range tc.files {
				if matchFilterEvery(t, filters["go"], file) {
					goFiles = append(goFiles, file)
				}
				if matchFilterEvery(t, filters["go_test_protocol"], file) ||
					matchFilterEvery(t, filters["go_test_fixtures"], file) {
					externalInputs = true
				}
			}
			goFilesJSON, err := json.Marshal(goFiles)
			if err != nil {
				t.Fatalf("marshal go_files: %v", err)
			}

			tmp := t.TempDir()
			ghOut := filepath.Join(tmp, "github_output")
			rendered := strings.ReplaceAll(
				script,
				"${{ steps.filter.outputs.go_files || 'null' }}",
				string(goFilesJSON),
			)
			// cspell:ignore pipefail
			cmd := exec.Command("bash", "-euo", "pipefail", "-c", rendered)
			cmd.Env = append(os.Environ(),
				"RUNNER_TEMP="+tmp,
				"GITHUB_OUTPUT="+ghOut,
				"GITHUB_EVENT_NAME="+tc.event,
				"GITHUB_REF="+tc.ref,
				"GITHUB_HEAD_REF="+tc.headRef,
				"GITHUB_REF_NAME="+tc.refName,
				"PUSH_BEFORE="+tc.pushBefore,
				"CHANGED=true",
				"FILE_COUNT="+strconv.Itoa(len(tc.files)),
				"UNSUPPORTED_FILE_COUNT=0",
				"GO_EXTERNAL_INPUTS_CHANGED="+strconv.FormatBool(externalInputs),
				"RUST_CHANGED=false",
			)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("classify script failed: %v\n%s", err, output)
			}

			outBytes, err := os.ReadFile(ghOut)
			if err != nil {
				t.Fatalf("read GITHUB_OUTPUT: %v", err)
			}
			var gotMode string
			for _, line := range strings.Split(string(outBytes), "\n") {
				if val, ok := strings.CutPrefix(line, "mode="); ok {
					gotMode = val
				}
			}
			if gotMode != tc.wantMode {
				t.Fatalf("mode = %q, want %q\nscript output:\n%s", gotMode, tc.wantMode, output)
			}
		})
	}
}
