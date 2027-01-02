// Select Go test or lint targets from changed repository files and a
// `go list -test -json` stream.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

type goPackage struct {
	ImportPath      string   `json:"ImportPath"`
	ForTest         string   `json:"ForTest"`
	Dir             string   `json:"Dir"`
	Match           []string `json:"Match"`
	Deps            []string `json:"Deps"`
	Imports         []string `json:"Imports"`
	TestImports     []string `json:"TestImports"`
	XTestImports    []string `json:"XTestImports"`
	TestGoFiles     []string `json:"TestGoFiles"`
	XTestGoFiles    []string `json:"XTestGoFiles"`
	EmbedFiles      []string `json:"EmbedFiles"`
	TestEmbedFiles  []string `json:"TestEmbedFiles"`
	XTestEmbedFiles []string `json:"XTestEmbedFiles"`
	Module          *struct {
		Dir string `json:"Dir"`
	} `json:"Module"`
}

type packageGraph struct {
	dirToImport  map[string]string
	importToDir  map[string]string
	fixtures     map[string]string
	prodEmbedded map[string][]string
	testEmbedded map[string][]string
	allDeps      map[string][]string
	revProd      map[string][]string
	revTest      map[string][]string
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, output io.Writer) error {
	fs := flag.NewFlagSet("select-go-packages", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	mode := fs.String("mode", "", "selection mode: test or lint")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if (*mode != "test" && *mode != "lint") || len(rest) != 2 {
		return errors.New("usage: select-go-packages -mode=<test|lint> changed-files metadata-json")
	}

	changed, err := os.ReadFile(rest[0])
	if err != nil {
		return err
	}
	metadata, err := os.Open(rest[1])
	if err != nil {
		return err
	}
	defer metadata.Close()

	files := strings.Split(strings.ReplaceAll(string(changed), "\r\n", "\n"), "\n")
	targets, err := selectPackages(*mode, files, metadata, os.Stat)
	if err != nil {
		return err
	}
	for _, target := range targets {
		if _, err := fmt.Fprintln(output, target); err != nil {
			return err
		}
	}
	return nil
}

func parsePackageGraph(metadata io.Reader) (*packageGraph, error) {
	graph := &packageGraph{
		dirToImport:  map[string]string{},
		importToDir:  map[string]string{},
		fixtures:     map[string]string{},
		prodEmbedded: map[string][]string{},
		testEmbedded: map[string][]string{},
		allDeps:      map[string][]string{},
		revProd:      map[string][]string{},
		revTest:      map[string][]string{},
	}

	decoder := json.NewDecoder(metadata)
	for {
		var pkg goPackage
		if err := decoder.Decode(&pkg); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("read Go package metadata: %w", err)
		}
		// A generated test binary has neither a matching pattern nor ForTest.
		// Its name can collide with a real package ending in .test.
		if pkg.ForTest == "" && len(pkg.Match) == 0 {
			continue
		}
		owner := pkg.ImportPath
		if pkg.ForTest != "" {
			owner = pkg.ForTest
		}
		graph.allDeps[owner] = append(graph.allDeps[owner], pkg.Deps...)

		// Test variants contribute transitive test dependencies. Only the
		// original packages matched by ./cmd/... and ./internal/... own files
		// and define canonical Imports/TestImports/XTestImports and embeds.
		if pkg.ForTest != "" {
			continue
		}
		if pkg.Module == nil || pkg.Module.Dir == "" || pkg.Dir == "" || pkg.ImportPath == "" {
			return nil, errors.New("missing Go package path or directory in metadata")
		}
		directory, err := filepath.Rel(pkg.Module.Dir, pkg.Dir)
		if err != nil {
			return nil, err
		}
		directory = filepath.ToSlash(directory)
		if directory != "cmd" && directory != "internal" && !isGoPath(directory) {
			return nil, fmt.Errorf("package is outside the Go suite: %s", directory)
		}
		if !isSafeTargetDir(directory) {
			return nil, fmt.Errorf("unsafe package directory: %s", directory)
		}

		graph.dirToImport[directory] = pkg.ImportPath
		graph.importToDir[pkg.ImportPath] = directory

		if len(pkg.TestGoFiles)+len(pkg.XTestGoFiles) > 0 {
			graph.fixtures[directory+"/testdata/"] = pkg.ImportPath
		}
		for _, file := range pkg.EmbedFiles {
			key := directory + "/" + filepath.ToSlash(file)
			graph.prodEmbedded[key] = append(graph.prodEmbedded[key], pkg.ImportPath)
		}
		for _, file := range slices.Concat(pkg.TestEmbedFiles, pkg.XTestEmbedFiles) {
			key := directory + "/" + filepath.ToSlash(file)
			graph.testEmbedded[key] = append(graph.testEmbedded[key], pkg.ImportPath)
		}
		for _, imp := range pkg.Imports {
			graph.revProd[imp] = append(graph.revProd[imp], pkg.ImportPath)
		}
		for _, imp := range slices.Concat(pkg.TestImports, pkg.XTestImports) {
			if imp != pkg.ImportPath {
				graph.revTest[imp] = append(graph.revTest[imp], pkg.ImportPath)
			}
		}
	}
	if len(graph.dirToImport) == 0 {
		return nil, errors.New("no Go packages found in metadata")
	}
	return graph, nil
}

func resolveSeeds(graph *packageGraph, changed []string, statFn func(string) (os.FileInfo, error)) (prodSeeds, testSeeds map[string]bool, err error) {
	prodSeeds = map[string]bool{}
	testSeeds = map[string]bool{}
	hasChanges := false

	for _, file := range changed {
		if file == "" {
			continue
		}
		hasChanges = true
		if !isGoPath(file) {
			return nil, nil, fmt.Errorf("invalid changed Go input: %s", file)
		}

		found := false
		for _, owner := range graph.prodEmbedded[file] {
			prodSeeds[owner], found = true, true
		}
		for _, owner := range graph.testEmbedded[file] {
			testSeeds[owner], found = true, true
		}
		// Fixtures belong to the package beside testdata, including deleted
		// fixtures and .go files that are data for a test project.
		for prefix, owner := range graph.fixtures {
			if strings.HasPrefix(file, prefix) {
				testSeeds[owner], found = true, true
			}
		}
		if strings.HasSuffix(file, ".go") {
			if owner := graph.dirToImport[path.Dir(file)]; owner != "" {
				if strings.HasSuffix(file, "_test.go") {
					testSeeds[owner], found = true, true
				} else {
					prodSeeds[owner], found = true, true
				}
			}
		}
		if found {
			continue
		}
		if isDocumentation(file) {
			// Existing unowned docs are excluded. Removed docs may previously
			// have been embedded, which current metadata cannot establish.
			if info, statErr := statFn(filepath.FromSlash(file)); statErr == nil && info.Mode().IsRegular() {
				continue
			}
		}
		return nil, nil, fmt.Errorf("no Go package owns changed file: %s", file)
	}
	if !hasChanges {
		return nil, nil, errors.New("changed file list is empty")
	}
	return prodSeeds, testSeeds, nil
}

func selectPackages(mode string, changed []string, metadata io.Reader, statFn func(string) (os.FileInfo, error)) ([]string, error) {
	graph, err := parsePackageGraph(metadata)
	if err != nil {
		return nil, err
	}
	prodSeeds, testSeeds, err := resolveSeeds(graph, changed, statFn)
	if err != nil {
		return nil, err
	}

	switch mode {
	case "test":
		return selectTestTargets(graph, prodSeeds, testSeeds), nil
	case "lint":
		return selectLintTargets(graph, prodSeeds, testSeeds), nil
	default:
		return nil, fmt.Errorf("unsupported selection mode: %s", mode)
	}
}

func selectTestTargets(graph *packageGraph, prodSeeds, testSeeds map[string]bool) []string {
	// Keep test-only seeds (*_test.go, test embeds, testdata) local to their
	// owning package; only production seeds (including shared non-test fixture
	// packages and their //go:embed files) propagate through transitive
	// production and test dependencies.
	selected := []string{}
	for _, pkg := range graph.dirToImport {
		affected := prodSeeds[pkg] || testSeeds[pkg]
		if !affected {
			for _, dep := range graph.allDeps[pkg] {
				// Go may name a test dependency "package [owner.test]".
				dep, _, _ = strings.Cut(dep, " [")
				if prodSeeds[dep] {
					affected = true
					break
				}
			}
		}
		if affected {
			selected = append(selected, pkg)
		}
	}
	slices.Sort(selected)
	return selected
}

func selectLintTargets(graph *packageGraph, prodSeeds, testSeeds map[string]bool) []string {
	selected := map[string]bool{}
	for pkg := range testSeeds {
		selected[pkg] = true
	}

	// Propagate production changes through reverse production imports and
	// 1-hop reverse test imports, stopping at rule-registration edges
	// (concrete rule package -> internal/rules or internal/plugins/<plugin>).
	// Those registry aggregators only collect []rule.Rule references; pulling
	// internal/rules into every rule PR forces go/packages to compile all ~915
	// rule packages. Test Go still compiles and tests the registries on PRs,
	// and main pushes run full-repo golangci-lint as the complete backstop
	// (including rare registration-site diagnostics such as staticcheck SA1019).
	queue := make([]string, 0, len(prodSeeds))
	visitedProd := map[string]bool{}
	for pkg := range prodSeeds {
		selected[pkg] = true
		visitedProd[pkg] = true
		queue = append(queue, pkg)
	}

	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		currIsRule := isRulePackage(graph.importToDir[curr])

		for _, importer := range graph.revTest[curr] {
			if currIsRule && isRuleAggregator(graph.importToDir[importer]) {
				continue
			}
			selected[importer] = true
		}
		for _, importer := range graph.revProd[curr] {
			if currIsRule && isRuleAggregator(graph.importToDir[importer]) {
				continue
			}
			selected[importer] = true
			if !visitedProd[importer] {
				visitedProd[importer] = true
				queue = append(queue, importer)
			}
		}
	}

	targets := make([]string, 0, len(selected))
	for pkg := range selected {
		dir, ok := graph.importToDir[pkg]
		if !ok {
			continue
		}
		targets = append(targets, "./"+dir)
	}
	slices.Sort(targets)
	return targets
}

func isRuleAggregator(relDir string) bool {
	if relDir == "internal/rules" {
		return true
	}
	return strings.HasPrefix(relDir, "internal/plugins/") && strings.Count(relDir, "/") == 2
}

func isRulePackage(relDir string) bool {
	if relDir == "" || path.Base(relDir) == "fixtures" {
		return false
	}
	if strings.HasPrefix(relDir, "internal/rules/") {
		return true
	}
	return strings.HasPrefix(relDir, "internal/plugins/") && strings.Contains(relDir, "/rules/")
}

func isGoPath(file string) bool {
	return path.Clean(file) == file && (strings.HasPrefix(file, "cmd/") || strings.HasPrefix(file, "internal/"))
}

func isSafeTargetDir(dir string) bool {
	if dir == "" || dir == "." || strings.HasPrefix(dir, "/") || strings.Contains(dir, "..") {
		return false
	}
	for i := range len(dir) {
		c := dir[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '.' || c == '/' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func isDocumentation(file string) bool {
	return strings.HasSuffix(file, ".md") || strings.HasSuffix(file, ".mdx") ||
		path.Base(file) == "_meta.json" || path.Base(file) == "dictionary.txt"
}
