// cspell:ignore fset elts

package rules_test

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/rules"
)

// bundledPluginDirNamespaces derives internal/plugins/<dir> -> "<namespace>/"
// directly from config.BundledPluginNamespaces() so adding a new native plugin
// requires updating only internal/config/plugin_declarations.go.
func bundledPluginDirNamespaces() map[string]string {
	m := make(map[string]string)
	for _, ns := range config.BundledPluginNamespaces() {
		dir := strings.ReplaceAll(ns, "-", "_")
		if ns == "@typescript-eslint" {
			dir = "typescript"
		}
		m[dir] = ns + "/"
	}
	return m
}

func expectedRuleDir(name string, dirNamespaces map[string]string) (relSlash, bareName string, ok bool) {
	if !strings.Contains(name, "/") {
		return "internal/rules/" + strings.ReplaceAll(name, "-", "_"), name, true
	}
	for pluginDir, prefix := range dirNamespaces {
		if rest, cut := strings.CutPrefix(name, prefix); cut {
			return "internal/plugins/" + pluginDir + "/rules/" + strings.ReplaceAll(rest, "-", "_"), rest, true
		}
	}
	return "", "", false
}

func dirHasNonTestGoFile(dirPath string) (bool, error) {
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			return true, nil
		}
	}
	return false, nil
}

// TestRuleSourceTreeMatchesCatalog enforces that every Go rule directory on
// disk is registered in rules.All(), matches its expected catalog name and
// plugin namespace, and ships a sibling markdown doc whose H1 matches the bare
// rule name (without plugin namespace prefix).
func TestRuleSourceTreeMatchesCatalog(t *testing.T) {
	t.Parallel()
	_, moduleRoot := findModule()
	if moduleRoot == "" {
		t.Fatal("could not locate module root")
	}

	dirNamespaces := bundledPluginDirNamespaces()
	catalog := rules.All().AllRules()
	registeredDirs := make(map[string]string, len(catalog))
	var violations []string

	keys := make([]string, 0, len(catalog))
	for k := range catalog {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, name := range keys {
		relSlash, bareName, ok := expectedRuleDir(name, dirNamespaces)
		if !ok {
			violations = append(violations, fmt.Sprintf("rule %q uses an unregistered plugin namespace (update internal/config/plugin_declarations.go)", name))
			continue
		}
		registeredDirs[relSlash] = name

		ruleDir := filepath.Join(moduleRoot, filepath.FromSlash(relSlash))
		if info, statErr := os.Stat(ruleDir); statErr != nil || !info.IsDir() {
			violations = append(violations, fmt.Sprintf("rule %q expected directory %s does not exist", name, relSlash))
			continue
		}

		// Verify sibling <leaf>.md exists and its H1 matches the bare catalog name.
		leaf := filepath.Base(ruleDir)
		mdPath := filepath.Join(ruleDir, leaf+".md")
		h1, mdErr := firstMarkdownH1(mdPath)
		if mdErr != nil {
			violations = append(violations, fmt.Sprintf("%s: missing or unreadable rule doc %s: %v", relSlash, leaf+".md", mdErr))
			continue
		}
		if h1 != bareName {
			violations = append(violations, fmt.Sprintf("%s/%s.md: H1 %q must match bare rule name %q", relSlash, leaf, h1, bareName))
		}
	}

	// Verify every Go rule package directory under rules/ is registered in rules.All(),
	// independent of how the rule value is constructed (direct literal, helper factory, or rule.go).
	scanRoots := []string{filepath.Join(moduleRoot, "internal", "rules")}
	pluginsDir := filepath.Join(moduleRoot, "internal", "plugins")
	pluginEntries, err := os.ReadDir(pluginsDir)
	if err != nil {
		t.Fatalf("read plugins dir: %v", err)
	}
	for _, entry := range pluginEntries {
		if !entry.IsDir() {
			continue
		}
		rulesSubdir := filepath.Join(pluginsDir, entry.Name(), "rules")
		if info, statErr := os.Stat(rulesSubdir); statErr == nil && info.IsDir() {
			scanRoots = append(scanRoots, rulesSubdir)
		}
	}

	for _, scanRoot := range scanRoots {
		walkErr := filepath.WalkDir(scanRoot, func(dirPath string, entry fs.DirEntry, err error) error {
			if err != nil || !entry.IsDir() {
				return err
			}
			if dirPath == scanRoot {
				return nil
			}
			leaf := entry.Name()
			if leaf == "fixtures" || leaf == "testdata" {
				return filepath.SkipDir
			}
			hasGo, checkErr := dirHasNonTestGoFile(dirPath)
			if checkErr != nil {
				return checkErr
			}
			if !hasGo {
				return nil
			}
			relDir, relErr := filepath.Rel(moduleRoot, dirPath)
			if relErr != nil {
				return relErr
			}
			relSlash := filepath.ToSlash(relDir)
			if _, ok := registeredDirs[relSlash]; !ok {
				violations = append(violations, relSlash+": rule directory defines a Go package but is not registered in rules.All()")
			}
			return nil
		})
		if walkErr != nil {
			t.Fatalf("walk %s: %v", scanRoot, walkErr)
		}
	}

	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("rule catalog/documentation contract violations:\n  %s", strings.Join(violations, "\n  "))
	}
}

func firstMarkdownH1(mdPath string) (string, error) {
	f, err := os.Open(mdPath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if title, ok := strings.CutPrefix(line, "# "); ok {
			return strings.TrimSpace(title), nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", errors.New("no '# ' H1 heading found")
}

// TestRuleStaticInvariants enforces structural and ratchet rule invariants
// that forbidigo cannot express (banned package functions like regexp.Compile,
// regexp.MatchString, rule.NormalizeOptions, and scope.Build are enforced with
// full Go type resolution by .golangci.yml's type-aware forbidigo):
//   - rule.CreateRule is restricted to internal/plugins/typescript
//   - utils.ForEachComment is not called on SourceFile.AsNode() (use ctx.Comments.All())
//   - stdlib regexp.MustCompile* requires a compile-time constant string pattern
//   - new/shared rules must use deferred edit reporting (Report*WithDeferredFixes/Suggestions)
func TestRuleStaticInvariants(t *testing.T) {
	t.Parallel()
	_, moduleRoot := findModule()
	if moduleRoot == "" {
		t.Fatal("could not locate module root")
	}

	legacyEagerEditFiles := loadRatchetList(t, filepath.Join(moduleRoot, "internal", "rules", "testdata", "legacy_eager_edit_files.txt"))
	seenLegacyEager := make(map[string]bool, len(legacyEagerEditFiles))
	// Pre-filter built once from QuoteMeta-escaped framework root names (not user input).
	allowedQuoteMetaMustCompile := map[string]bool{
		"internal/utils/test_framework/rules/no_commented_out_tests/no_commented_out_tests.go": true,
	}

	var violations []string
	fset := token.NewFileSet()
	pkgConstCache := map[string]map[constExprPos]bool{}

	for _, relRoot := range []string{
		filepath.Join("internal", "rules"),
		filepath.Join("internal", "plugins"),
		filepath.Join("internal", "utils"),
	} {
		absRoot := filepath.Join(moduleRoot, relRoot)
		err := filepath.WalkDir(absRoot, func(filePath string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() {
				if entry.Name() == "testdata" || entry.Name() == "fixtures" {
					return filepath.SkipDir
				}
				if relRoot == filepath.Join("internal", "utils") && (entry.Name() == "ecmascript" || entry.Name() == "minimatch3") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				return nil
			}

			src, err := os.ReadFile(filePath)
			if err != nil {
				return err
			}
			if !mightContainStaticInvariant(src) {
				return nil
			}

			relPath, err := filepath.Rel(moduleRoot, filePath)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(relPath)

			parsed, err := parser.ParseFile(fset, filePath, src, 0)
			if err != nil {
				return err
			}

			imports := map[string]string{}
			for _, spec := range parsed.Imports {
				impPath := unquoteImportPath(spec)
				alias := path.Base(impPath)
				if spec.Name != nil {
					if spec.Name.Name == "_" || spec.Name.Name == "." {
						continue
					}
					alias = spec.Name.Name
				}
				imports[alias] = impPath
			}

			inTypeScriptPlugin := strings.HasPrefix(relSlash, "internal/plugins/typescript/")
			fileUsesEagerEdits := false

			ast.Inspect(parsed, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := unwrapParens(call.Fun).(*ast.SelectorExpr)
				if !ok {
					return true
				}
				line := fset.Position(call.Pos()).Line
				fnName := sel.Sel.Name

				if isEagerEditReportCall(fnName) {
					fileUsesEagerEdits = true
					if !legacyEagerEditFiles[relSlash] {
						violations = append(violations, fmt.Sprintf("%s:%d: use Report*WithDeferredFixes/Suggestions instead of eager %s so diagnostics-only runs skip edit construction", relSlash, line, fnName))
					}
				}

				pkgIdent, ok := unwrapParens(sel.X).(*ast.Ident)
				// Non-nil Obj means a file/function-local binding (e.g. a variable or
				// parameter named `re`) shadows any import of the same name.
				if !ok || pkgIdent.Obj != nil {
					return true
				}
				impPath, known := imports[pkgIdent.Name]
				if !known {
					return true
				}

				switch impPath {
				case ruleImportPath:
					if fnName == "CreateRule" && !inTypeScriptPlugin {
						violations = append(violations, fmt.Sprintf("%s:%d: rule.CreateRule adds @typescript-eslint/ prefix and may only be used in internal/plugins/typescript", relSlash, line))
					}
				case "github.com/web-infra-dev/rslint/internal/utils":
					if fnName == "ForEachComment" && len(call.Args) > 0 && isSourceFileAsNodeCall(call.Args[0]) {
						violations = append(violations, fmt.Sprintf("%s:%d: do not call utils.ForEachComment on SourceFile.AsNode(); use ctx.Comments.All()", relSlash, line))
					}
				case "regexp":
					if fnName == "MustCompile" || fnName == "MustCompilePOSIX" {
						if !allowedQuoteMetaMustCompile[relSlash] && (len(call.Args) == 0 || !isStaticRegexpArg(filePath, fset, call.Args[0], pkgConstCache)) {
							violations = append(violations, fmt.Sprintf("%s:%d: stdlib regexp.%s requires a compile-time constant string pattern; use esregexp for dynamic/user patterns", relSlash, line, fnName))
						}
					}
				}
				return true
			})
			if fileUsesEagerEdits && legacyEagerEditFiles[relSlash] {
				seenLegacyEager[relSlash] = true
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", relRoot, err)
		}
	}

	for entry := range legacyEagerEditFiles {
		if !seenLegacyEager[entry] {
			violations = append(violations, entry+": migrated off eager edits; remove from internal/rules/testdata/legacy_eager_edit_files.txt")
		}
	}

	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("rule static invariant violations:\n  %s", strings.Join(violations, "\n  "))
	}
}

func loadRatchetList(t *testing.T, listPath string) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(listPath)
	if err != nil {
		t.Fatalf("read ratchet allowlist %s: %v", listPath, err)
	}
	entries := make(map[string]bool)
	for line := range strings.SplitSeq(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		entries[trimmed] = true
	}
	if len(entries) == 0 {
		t.Fatalf("ratchet allowlist %s is unexpectedly empty", listPath)
	}
	return entries
}

var legacyAdhocRuleTests = map[string]bool{
	"internal/plugins/react/rules/static_property_placement/static_property_placement_regressions_test.go": true,
	"internal/rules/no_restricted_syntax/probe_test.go":                                                    true,
	"internal/rules/no_restricted_syntax/review_regression_test.go":                                        true,
	"internal/rules/no_restricted_syntax/round3_probe_test.go":                                             true,
}

// TestRuleTestFileLayout enforces Go rule test organization as a shrink-only
// ratchet:
//   - No new ad-hoc *_regression*_test.go, *_fix*_test.go, *_bug*_test.go,
//     *_repro*_test.go, or *_probe*_test.go files in rule directories (extend
//     <rule>_extras_test.go instead).
//   - New rules must split Go tests into <rule>_upstream_test.go and
//     <rule>_extras_test.go rather than creating a bare <rule>_test.go.
func TestRuleTestFileLayout(t *testing.T) {
	t.Parallel()
	_, moduleRoot := findModule()
	if moduleRoot == "" {
		t.Fatal("could not locate module root")
	}

	legacySingleTests := loadRatchetList(t, filepath.Join(moduleRoot, "internal", "rules", "testdata", "legacy_single_test_rules.txt"))
	seenLegacySingle := make(map[string]bool, len(legacySingleTests))
	seenLegacyAdhoc := make(map[string]bool, len(legacyAdhocRuleTests))

	scanRoots := []string{filepath.Join(moduleRoot, "internal", "rules")}
	pluginsDir := filepath.Join(moduleRoot, "internal", "plugins")
	pluginEntries, err := os.ReadDir(pluginsDir)
	if err != nil {
		t.Fatalf("read plugins dir: %v", err)
	}
	for _, entry := range pluginEntries {
		if !entry.IsDir() {
			continue
		}
		rulesSubdir := filepath.Join(pluginsDir, entry.Name(), "rules")
		if info, statErr := os.Stat(rulesSubdir); statErr == nil && info.IsDir() {
			scanRoots = append(scanRoots, rulesSubdir)
		}
	}

	var violations []string
	for _, scanRoot := range scanRoots {
		walkErr := filepath.WalkDir(scanRoot, func(dirPath string, entry fs.DirEntry, err error) error {
			if err != nil || !entry.IsDir() {
				return err
			}
			if dirPath == scanRoot {
				return nil
			}
			leaf := entry.Name()
			if leaf == "fixtures" || leaf == "testdata" {
				return filepath.SkipDir
			}
			hasGo, checkErr := dirHasNonTestGoFile(dirPath)
			if checkErr != nil {
				return checkErr
			}
			if !hasGo {
				return nil
			}
			dirEntries, readErr := os.ReadDir(dirPath)
			if readErr != nil {
				return readErr
			}
			for _, f := range dirEntries {
				if f.IsDir() || !strings.HasSuffix(f.Name(), "_test.go") {
					continue
				}
				relPath, relErr := filepath.Rel(moduleRoot, filepath.Join(dirPath, f.Name()))
				if relErr != nil {
					return relErr
				}
				relSlash := filepath.ToSlash(relPath)

				if f.Name() == leaf+"_test.go" {
					if legacySingleTests[relSlash] {
						seenLegacySingle[relSlash] = true
					} else {
						violations = append(violations, relSlash+": new rules must split Go tests into "+leaf+"_upstream_test.go and "+leaf+"_extras_test.go instead of "+f.Name())
					}
				}

				if isAdhocRegressionTestName(leaf, f.Name()) {
					if legacyAdhocRuleTests[relSlash] {
						seenLegacyAdhoc[relSlash] = true
					} else {
						violations = append(violations, relSlash+": extend existing "+leaf+"_extras_test.go instead of creating an ad-hoc regression/fix test file")
					}
				}
			}
			return nil
		})
		if walkErr != nil {
			t.Fatalf("walk %s: %v", scanRoot, walkErr)
		}
	}

	for entry := range legacySingleTests {
		if !seenLegacySingle[entry] {
			violations = append(violations, entry+": removed or split; delete from internal/rules/testdata/legacy_single_test_rules.txt")
		}
	}
	for entry := range legacyAdhocRuleTests {
		if !seenLegacyAdhoc[entry] {
			violations = append(violations, entry+": removed; delete from legacyAdhocRuleTests")
		}
	}

	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("rule test file layout violations:\n  %s", strings.Join(violations, "\n  "))
	}
}

var adhocTestNameTokens = map[string]bool{
	"regression":  true,
	"regressions": true,
	"fix":         true,
	"fixes":       true,
	"bug":         true,
	"bugs":        true,
	"repro":       true,
	"probe":       true,
	"issue":       true,
	"pr":          true,
}

func isAdhocRegressionTestName(ruleLeaf, name string) bool {
	if strings.HasPrefix(name, ruleLeaf+"_extras_") {
		return false
	}
	stem := strings.TrimSuffix(name, "_test.go")
	rest := strings.TrimPrefix(stem, ruleLeaf+"_")
	for tok := range strings.SplitSeq(rest, "_") {
		if adhocTestNameTokens[tok] {
			return true
		}
	}
	return false
}

type constExprPos struct {
	file  string
	start int
	end   int
}

func isPureStringLiteralExpr(expr ast.Expr) bool {
	switch e := unwrapParens(expr).(type) {
	case *ast.BasicLit:
		return e.Kind == token.STRING
	case *ast.BinaryExpr:
		return e.Op == token.ADD && isPureStringLiteralExpr(e.X) && isPureStringLiteralExpr(e.Y)
	default:
		return false
	}
}

func isStaticRegexpArg(filePath string, fset *token.FileSet, arg ast.Expr, cache map[string]map[constExprPos]bool) bool {
	arg = unwrapParens(arg)
	if isPureStringLiteralExpr(arg) {
		return true
	}
	dir := filepath.Dir(filePath)
	constPositions, ok := cache[dir]
	if !ok {
		constPositions = collectDirStringConstExprs(dir)
		cache[dir] = constPositions
	}
	return constPositions[constExprPos{
		file:  filepath.Clean(filePath),
		start: fset.Position(arg.Pos()).Offset,
		end:   fset.Position(arg.End()).Offset,
	}]
}

// collectDirStringConstExprs type-checks all non-test Go files in dir using
// go/types so package-level, cross-file, and function-local string constants
// are resolved in their true lexical scopes (rejecting runtime variables,
// concatenated runtime values, and shadowed parameters).
func collectDirStringConstExprs(dir string) map[constExprPos]bool {
	result := map[constExprPos]bool{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return result
	}
	pkgFset := token.NewFileSet()
	var files []*ast.File
	pkgName := ""
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		fp := filepath.Join(dir, entry.Name())
		parsed, parseErr := parser.ParseFile(pkgFset, fp, nil, 0)
		if parseErr != nil {
			continue
		}
		if pkgName == "" {
			pkgName = parsed.Name.Name
		}
		if parsed.Name.Name == pkgName {
			files = append(files, parsed)
		}
	}
	if len(files) == 0 {
		return result
	}
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{},
	}
	conf := types.Config{
		// External imports do not need to be resolved to evaluate intra-package
		// and function-local constant string expressions.
		Error: func(error) {},
	}
	_, _ = conf.Check(pkgName, pkgFset, files, info)
	for expr, tv := range info.Types {
		if tv.Value != nil && tv.Value.Kind() == constant.String {
			startPos := pkgFset.Position(expr.Pos())
			endPos := pkgFset.Position(expr.End())
			result[constExprPos{
				file:  filepath.Clean(startPos.Filename),
				start: startPos.Offset,
				end:   endPos.Offset,
			}] = true
		}
	}
	return result
}

func TestRuleContractHelpers(t *testing.T) {
	t.Parallel()
	t.Run("static regexp constant scoping", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		helperPath := filepath.Join(dir, "constants.go")
		mainPath := filepath.Join(dir, "rule.go")
		if err := os.WriteFile(helperPath, []byte("package sample\nconst crossFilePattern = `^ok$`\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		src := `package sample

import (
	"regexp"
	"github.com/example/unresolved/ast"
)

const pkgPattern = "^pkg$"

func check(node *ast.Node, pkgPattern string, dynamic string) {
	_ = node
	const localPattern = "^local$"
	_ = regexp.MustCompile(localPattern)           // want: true
	_ = regexp.MustCompile((localPattern))         // want: true
	_ = regexp.MustCompile(crossFilePattern + "$") // want: true
	_ = regexp.MustCompile(pkgPattern)             // want: false (shadowed by param)
	_ = regexp.MustCompile("^" + dynamic)          // want: false (mixed literal + var)
	{
		localPattern := dynamic
		_ = regexp.MustCompile(localPattern) // want: false (shadowed by :=)
	}
}
`
		if err := os.WriteFile(mainPath, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, mainPath, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		cache := map[string]map[constExprPos]bool{}
		var got []bool
		ast.Inspect(parsed, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "MustCompile" {
				return true
			}
			got = append(got, isStaticRegexpArg(mainPath, fset, call.Args[0], cache))
			return true
		})
		want := []bool{true, true, true, false, false, false}
		if len(got) != len(want) {
			t.Fatalf("checked %d calls, want %d", len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("call[%d] static=%v, want %v", i, got[i], want[i])
			}
		}
	})

	t.Run("ad-hoc regression test filenames", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			leaf string
			name string
			want bool
		}{
			{"max_params", "regression_2710_test.go", true},
			{"max_params", "max_params_fix_123_test.go", true},
			{"max_params", "issue_42_test.go", true},
			{"max_params", "max_params_repro_test.go", true},
			{"max_params", "max_params_extras_regression_test.go", false},
			{"max_params", "max_params_upstream_test.go", false},
			{"max_params", "helpers_test.go", false},
			{"no_fix_bug", "no_fix_bug_upstream_test.go", false},
		} {
			if got := isAdhocRegressionTestName(tc.leaf, tc.name); got != tc.want {
				t.Errorf("isAdhocRegressionTestName(%q, %q) = %v, want %v", tc.leaf, tc.name, got, tc.want)
			}
		}
	})

	t.Run("byte pre-filters never miss contract triggers", func(t *testing.T) {
		t.Parallel()
		for _, sample := range []string{
			`ctx.ReportNodeWithFixes(node, msg, fix)`,
			`ctx.ReportRangeWithSuggestions(rng, msg, sug)`,
			`ctx.ReportNodeWithFixesOrSuggestions(node, msg, fix, sug)`,
			`rule.CreateRule(rule.Rule{})`,
			`utils.ForEachComment(sf.AsNode(), fn)`,
			`regexp.MustCompile(pattern)`,
			`regexp.MustCompilePOSIX(pattern)`,
		} {
			if !mightContainStaticInvariant([]byte(sample)) {
				t.Errorf("mightContainStaticInvariant(%q) = false, want true", sample)
			}
		}
		if mightContainStaticInvariant([]byte("package p\nfunc f() { _ = ctx.ReportNode(n, m) }\n")) {
			t.Errorf("mightContainStaticInvariant unexpectedly matched plain rule file")
		}
		for _, sample := range []string{
			"import \"path/filepath\"\nprog.GetSourceFile(filepath.Join(a, b))",
			"import fp `path/filepath`\nNewOverlayVFS(fs, map[string]string{fp.Join(a, b): ``})",
			"import \"path/filepath\"\nutils.NewOverlayVFSForFile(filepath.Join(a, b), ``)",
			"import \"path/filepath\"\nopts := RootOptions{RootFileNames: []string{filepath.Join(a, b)}}",
		} {
			if !mightContainUnnormalizedVFSPath([]byte(sample)) {
				t.Errorf("mightContainUnnormalizedVFSPath(%q) = false, want true", sample)
			}
		}
		if mightContainUnnormalizedVFSPath([]byte("import \"path/filepath\"\n_ = filepath.Join(a, b)\n")) {
			t.Errorf("mightContainUnnormalizedVFSPath unexpectedly matched file with no VFS/tsgo target")
		}
	})
}

var (
	staticInvariantNeedles = [][]byte{
		[]byte("WithFixes"),
		[]byte("WithSuggestions"),
		[]byte("CreateRule"),
		[]byte("ForEachComment"),
		[]byte("MustCompile"),
	}
	vfsPathImportNeedle = []byte("path/filepath")
	vfsPathJoinNeedle   = []byte("Join")
	vfsPathTargetNeedle = [][]byte{
		[]byte("GetSourceFile"),
		[]byte("NewOverlayVFS"),
		[]byte("RootFileNames"),
	}
)

func mightContainStaticInvariant(src []byte) bool {
	for _, needle := range staticInvariantNeedles {
		if bytes.Contains(src, needle) {
			return true
		}
	}
	return false
}

func mightContainUnnormalizedVFSPath(src []byte) bool {
	if !bytes.Contains(src, vfsPathImportNeedle) || !bytes.Contains(src, vfsPathJoinNeedle) {
		return false
	}
	for _, needle := range vfsPathTargetNeedle {
		if bytes.Contains(src, needle) {
			return true
		}
	}
	return false
}

func isEagerEditReportCall(fnName string) bool {
	switch fnName {
	case "ReportNodeWithFixes", "ReportRangeWithFixes",
		"ReportNodeWithSuggestions", "ReportRangeWithSuggestions",
		"ReportNodeWithFixesAndSuggestions", "ReportRangeWithFixesAndSuggestions",
		"ReportNodeWithFixesOrSuggestions":
		return true
	default:
		return false
	}
}

func isSourceFileAsNodeCall(expr ast.Expr) bool {
	call, ok := unwrapParens(expr).(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := unwrapParens(call.Fun).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "AsNode" {
		return false
	}
	switch recv := unwrapParens(sel.X).(type) {
	case *ast.SelectorExpr:
		return recv.Sel.Name == "SourceFile"
	case *ast.Ident:
		lower := strings.ToLower(recv.Name)
		return lower == "sourcefile" || lower == "sf"
	default:
		return false
	}
}

// TestVFSAndTsgoPathsNormalized enforces that raw filepath.Join results are
// not passed directly to tsgo/VFS path-keyed APIs without tspath.NormalizePath.
func TestVFSAndTsgoPathsNormalized(t *testing.T) {
	t.Parallel()
	_, moduleRoot := findModule()
	if moduleRoot == "" {
		t.Fatal("could not locate module root")
	}

	var violations []string
	fset := token.NewFileSet()
	absRoot := filepath.Join(moduleRoot, "internal")

	err := filepath.WalkDir(absRoot, func(filePath string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" || entry.Name() == "fixtures" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".go") {
			return nil
		}

		src, err := os.ReadFile(filePath)
		if err != nil {
			return err
		}
		if !mightContainUnnormalizedVFSPath(src) {
			return nil
		}

		parsed, err := parser.ParseFile(fset, filePath, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}

		filepathAlias := ""
		for _, spec := range parsed.Imports {
			if unquoteImportPath(spec) == "path/filepath" {
				filepathAlias = "filepath"
				if spec.Name != nil && spec.Name.Name != "_" && spec.Name.Name != "." {
					filepathAlias = spec.Name.Name
				}
			}
		}
		if filepathAlias == "" {
			return nil
		}

		relPath, err := filepath.Rel(moduleRoot, filePath)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(relPath)

		isRawFilepathJoin := func(expr ast.Expr) bool {
			call, ok := unwrapParens(expr).(*ast.CallExpr)
			if !ok {
				return false
			}
			sel, ok := unwrapParens(call.Fun).(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Join" {
				return false
			}
			id, ok := unwrapParens(sel.X).(*ast.Ident)
			return ok && id.Name == filepathAlias
		}

		ast.Inspect(parsed, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				var fnName string
				switch fun := unwrapParens(node.Fun).(type) {
				case *ast.SelectorExpr:
					fnName = fun.Sel.Name
				case *ast.Ident:
					// Match package-local calls like NewOverlayVFS inside package hostfs.
					fnName = fun.Name
				default:
					return true
				}
				switch fnName {
				case "GetSourceFile", "NewOverlayVFSForFile":
					if len(node.Args) > 0 && isRawFilepathJoin(node.Args[0]) {
						line := fset.Position(node.Pos()).Line
						violations = append(violations, fmt.Sprintf("%s:%d: pass tspath.NormalizePath(filepath.Join(...)) or tspath.ResolvePath(...) to %s", relSlash, line, fnName))
					}
				case "NewOverlayVFS":
					if len(node.Args) > 1 {
						if comp, ok := unwrapParens(node.Args[1]).(*ast.CompositeLit); ok {
							for _, elt := range comp.Elts {
								if kv, ok := elt.(*ast.KeyValueExpr); ok && isRawFilepathJoin(kv.Key) {
									line := fset.Position(kv.Pos()).Line
									violations = append(violations, fmt.Sprintf("%s:%d: normalize OverlayVFS key with tspath.NormalizePath(filepath.Join(...)) or tspath.ResolvePath(...)", relSlash, line))
								}
							}
						}
					}
				}
			case *ast.KeyValueExpr:
				id, ok := node.Key.(*ast.Ident)
				if !ok || id.Name != "RootFileNames" {
					return true
				}
				if comp, ok := unwrapParens(node.Value).(*ast.CompositeLit); ok {
					for _, elt := range comp.Elts {
						if isRawFilepathJoin(elt) {
							line := fset.Position(elt.Pos()).Line
							violations = append(violations, fmt.Sprintf("%s:%d: normalize RootFileNames entry with tspath.NormalizePath(filepath.Join(...)) or tspath.ResolvePath(...)", relSlash, line))
						}
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal: %v", err)
	}

	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("unnormalized tsgo/VFS paths (breaks Windows):\n  %s", strings.Join(violations, "\n  "))
	}
}
