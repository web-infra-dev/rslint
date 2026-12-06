// cspell:ignore fset elts

package rules_test

import (
	"bufio"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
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

func expectedRuleDir(name string, dirNamespaces map[string]string) (string, bool) {
	if !strings.Contains(name, "/") {
		return "internal/rules/" + strings.ReplaceAll(name, "-", "_"), true
	}
	for pluginDir, prefix := range dirNamespaces {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			return "internal/plugins/" + pluginDir + "/rules/" + strings.ReplaceAll(rest, "-", "_"), true
		}
	}
	return "", false
}

// TestRuleSourceTreeMatchesCatalog enforces that every Go rule directory on
// disk is registered in rules.All(), matches its expected catalog name and
// plugin namespace, and ships a sibling markdown doc whose H1 omits the plugin
// namespace prefix.
func TestRuleSourceTreeMatchesCatalog(t *testing.T) {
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
		relSlash, ok := expectedRuleDir(name, dirNamespaces)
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

		// Verify sibling <leaf>.md exists and uses a bare rule name in its H1.
		leaf := filepath.Base(ruleDir)
		mdPath := filepath.Join(ruleDir, leaf+".md")
		h1, mdErr := firstMarkdownH1(mdPath)
		if mdErr != nil {
			violations = append(violations, fmt.Sprintf("%s: missing or unreadable rule doc %s: %v", relSlash, leaf+".md", mdErr))
			continue
		}
		for _, prefix := range dirNamespaces {
			if strings.Contains(h1, prefix) {
				violations = append(violations, fmt.Sprintf("%s/%s.md: H1 %q must use the bare rule name without plugin prefix %q", relSlash, leaf, h1, prefix))
			}
		}
	}

	// Verify every rule directory on disk defining a rule.Rule is registered.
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
			leaf := entry.Name()
			if leaf == "fixtures" || leaf == "testdata" {
				return filepath.SkipDir
			}
			candidate := filepath.Join(dirPath, leaf+".go")
			data, readErr := os.ReadFile(candidate)
			if errors.Is(readErr, os.ErrNotExist) {
				return nil
			}
			if readErr != nil {
				return readErr
			}
			src := string(data)
			if !strings.Contains(src, "rule.Rule{") && !strings.Contains(src, "rule.CreateRule(") {
				return nil
			}
			relDir, relErr := filepath.Rel(moduleRoot, dirPath)
			if relErr != nil {
				return relErr
			}
			relSlash := filepath.ToSlash(relDir)
			if _, ok := registeredDirs[relSlash]; !ok {
				violations = append(violations, relSlash+": rule directory defines a rule but is not registered in rules.All()")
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

// TestRuleStaticInvariants enforces rule implementation invariants via AST
// inspection across internal/rules and internal/plugins:
//   - rule.CreateRule is restricted to internal/plugins/typescript
//   - utils.ForEachComment is not called on SourceFile.AsNode() (use ctx.Comments.All())
//   - rule.NormalizeOptions is not called inside rules
//   - scope.Build is not called directly (use scopeanalysis)
//   - stdlib regexp is only used with static compile-time patterns (use esregexp for JS/dynamic patterns)
//   - new rules must use deferred edit reporting (Report*WithDeferredFixes/Suggestions), not eager Report*WithFixes/Suggestions
func TestRuleStaticInvariants(t *testing.T) {
	_, moduleRoot := findModule()
	if moduleRoot == "" {
		t.Fatal("could not locate module root")
	}

	legacyEagerEditFiles := loadRatchetList(t, filepath.Join(moduleRoot, "internal", "rules", "testdata", "legacy_eager_edit_files.txt"))
	seenLegacyEager := make(map[string]bool, len(legacyEagerEditFiles))

	var violations []string
	fset := token.NewFileSet()

	for _, relRoot := range []string{filepath.Join("internal", "rules"), filepath.Join("internal", "plugins")} {
		absRoot := filepath.Join(moduleRoot, relRoot)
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
			if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				return nil
			}

			relPath, err := filepath.Rel(moduleRoot, filePath)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(relPath)

			parsed, err := parser.ParseFile(fset, filePath, nil, parser.SkipObjectResolution)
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

			constNames := collectFileStringConsts(parsed)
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

				switch fnName {
				case "ReportNodeWithFixes", "ReportRangeWithFixes",
					"ReportNodeWithSuggestions", "ReportRangeWithSuggestions",
					"ReportNodeWithFixesAndSuggestions", "ReportRangeWithFixesAndSuggestions":
					fileUsesEagerEdits = true
					if !legacyEagerEditFiles[relSlash] {
						violations = append(violations, fmt.Sprintf("%s:%d: use Report*WithDeferredFixes/Suggestions instead of eager %s so diagnostics-only runs skip edit construction", relSlash, line, fnName))
					}
				}

				pkgIdent, ok := unwrapParens(sel.X).(*ast.Ident)
				if !ok {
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
					if fnName == "NormalizeOptions" {
						violations = append(violations, fmt.Sprintf("%s:%d: Rule.Run already receives normalized options []any; do not call rule.NormalizeOptions", relSlash, line))
					}
				case "github.com/web-infra-dev/rslint/internal/utils/scope":
					if fnName == "Build" {
						violations = append(violations, fmt.Sprintf("%s:%d: obtain scope managers through internal/utils/scopeanalysis instead of calling scope.Build", relSlash, line))
					}
				case "github.com/web-infra-dev/rslint/internal/utils":
					if fnName == "ForEachComment" && len(call.Args) > 0 && isSourceFileAsNodeCall(call.Args[0]) {
						violations = append(violations, fmt.Sprintf("%s:%d: do not call utils.ForEachComment on SourceFile.AsNode(); use ctx.Comments.All()", relSlash, line))
					}
				case "regexp":
					switch fnName {
					case "Compile", "CompilePOSIX", "Match", "MatchString", "MatchReader":
						violations = append(violations, fmt.Sprintf("%s:%d: use internal/utils/ecmascript/regexp (esregexp) instead of stdlib regexp.%s", relSlash, line, fnName))
					case "MustCompile", "MustCompilePOSIX":
						if len(call.Args) == 0 || !isStaticStringExpr(call.Args[0], constNames) {
							violations = append(violations, fmt.Sprintf("%s:%d: stdlib regexp.%s requires a static pattern literal; use esregexp for dynamic/user patterns", relSlash, line, fnName))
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
			leaf := entry.Name()
			if leaf == "fixtures" || leaf == "testdata" {
				return filepath.SkipDir
			}
			if _, statErr := os.Stat(filepath.Join(dirPath, leaf+".go")); errors.Is(statErr, os.ErrNotExist) {
				return nil
			} else if statErr != nil {
				return statErr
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

func isAdhocRegressionTestName(ruleLeaf, name string) bool {
	if strings.HasPrefix(name, ruleLeaf+"_extras_") {
		return false
	}
	stem := strings.TrimSuffix(name, "_test.go")
	for _, suffix := range []string{"_regression", "_regressions", "_fix", "_fixes", "_bug", "_bugs", "_repro", "_probe"} {
		if strings.HasSuffix(stem, suffix) {
			return true
		}
	}
	return stem == "regression" || stem == "regressions" || stem == "probe"
}

func collectFileStringConsts(file *ast.File) map[string]bool {
	consts := map[string]bool{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, name := range vs.Names {
				consts[name.Name] = true
			}
		}
	}
	return consts
}

func isStaticStringExpr(expr ast.Expr, consts map[string]bool) bool {
	switch e := unwrapParens(expr).(type) {
	case *ast.BasicLit:
		return e.Kind == token.STRING
	case *ast.Ident:
		return consts[e.Name]
	case *ast.BinaryExpr:
		return e.Op == token.ADD && isStaticStringExpr(e.X, consts) && isStaticStringExpr(e.Y, consts)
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

		parsed, err := parser.ParseFile(fset, filePath, nil, parser.SkipObjectResolution)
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
				sel, ok := unwrapParens(node.Fun).(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "GetSourceFile", "NewOverlayVFSForFile":
					if len(node.Args) > 0 && isRawFilepathJoin(node.Args[0]) {
						line := fset.Position(node.Pos()).Line
						violations = append(violations, fmt.Sprintf("%s:%d: pass tspath.NormalizePath(filepath.Join(...)) or tspath.ResolvePath(...) to %s", relSlash, line, sel.Sel.Name))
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
