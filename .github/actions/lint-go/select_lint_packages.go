// Select Go lint targets from changed repository files and a go list -json stream.
package main

import (
	"encoding/json"
	"errors"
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
	Dir             string   `json:"Dir"`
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

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, output io.Writer) error {
	if len(args) != 2 {
		return errors.New("usage: select_lint_packages changed-files metadata-json")
	}
	changed, err := os.ReadFile(args[0])
	if err != nil {
		return err
	}
	metadata, err := os.Open(args[1])
	if err != nil {
		return err
	}
	defer metadata.Close()

	files := strings.Split(strings.ReplaceAll(string(changed), "\r\n", "\n"), "\n")
	targets, err := selectLintPackages(files, metadata, os.Stat)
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

func selectLintPackages(changed []string, metadata io.Reader, statFn func(string) (os.FileInfo, error)) ([]string, error) {
	dirToImport := map[string]string{}
	importToDir := map[string]string{}
	fixtures := map[string]string{}
	prodEmbedded := map[string][]string{}
	testEmbedded := map[string][]string{}
	revProd := map[string][]string{}
	revTest := map[string][]string{}

	decoder := json.NewDecoder(metadata)
	for {
		var pkg goPackage
		if err := decoder.Decode(&pkg); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("read Go package metadata: %w", err)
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
			return nil, fmt.Errorf("package is outside the Go lint suite: %s", directory)
		}
		if !isSafeTargetDir(directory) {
			return nil, fmt.Errorf("unsafe package directory: %s", directory)
		}

		dirToImport[directory] = pkg.ImportPath
		importToDir[pkg.ImportPath] = directory

		if len(pkg.TestGoFiles)+len(pkg.XTestGoFiles) > 0 {
			fixtures[directory+"/testdata/"] = pkg.ImportPath
		}
		for _, file := range pkg.EmbedFiles {
			key := directory + "/" + filepath.ToSlash(file)
			prodEmbedded[key] = append(prodEmbedded[key], pkg.ImportPath)
		}
		for _, file := range slices.Concat(pkg.TestEmbedFiles, pkg.XTestEmbedFiles) {
			key := directory + "/" + filepath.ToSlash(file)
			testEmbedded[key] = append(testEmbedded[key], pkg.ImportPath)
		}
		for _, imp := range pkg.Imports {
			revProd[imp] = append(revProd[imp], pkg.ImportPath)
		}
		for _, imp := range slices.Concat(pkg.TestImports, pkg.XTestImports) {
			if imp != pkg.ImportPath {
				revTest[imp] = append(revTest[imp], pkg.ImportPath)
			}
		}
	}
	if len(dirToImport) == 0 {
		return nil, errors.New("no Go packages found in metadata")
	}

	prodSeeds := map[string]bool{}
	testSeeds := map[string]bool{}
	hasChanges := false

	for _, file := range changed {
		if file == "" {
			continue
		}
		hasChanges = true
		if !isGoPath(file) {
			return nil, fmt.Errorf("invalid changed Go input: %s", file)
		}

		found := false
		for _, owner := range prodEmbedded[file] {
			prodSeeds[owner], found = true, true
		}
		for _, owner := range testEmbedded[file] {
			testSeeds[owner], found = true, true
		}
		for prefix, owner := range fixtures {
			if strings.HasPrefix(file, prefix) {
				testSeeds[owner], found = true, true
			}
		}
		if strings.HasSuffix(file, ".go") {
			if owner := dirToImport[path.Dir(file)]; owner != "" {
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
			if info, err := statFn(filepath.FromSlash(file)); err == nil && info.Mode().IsRegular() {
				continue
			}
		}
		return nil, fmt.Errorf("no Go package owns changed file: %s", file)
	}
	if !hasChanges {
		return nil, errors.New("changed file list is empty")
	}

	selected := map[string]bool{}
	for pkg := range testSeeds {
		selected[pkg] = true
	}

	// Propagate production changes through reverse production imports and
	// 1-hop reverse test imports, stopping at rule-registration edges
	// (concrete rule package -> internal/rules or internal/plugins/<plugin>).
	// Those aggregators only register []rule.Rule references; including
	// internal/rules would pull all ~915 rule packages into go/packages.Load.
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
		currIsRule := isRulePackage(importToDir[curr])

		for _, importer := range revTest[curr] {
			if currIsRule && isRuleAggregator(importToDir[importer]) {
				continue
			}
			selected[importer] = true
		}
		for _, importer := range revProd[curr] {
			if currIsRule && isRuleAggregator(importToDir[importer]) {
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
		dir, ok := importToDir[pkg]
		if !ok {
			continue
		}
		targets = append(targets, "./"+dir)
	}
	slices.Sort(targets)
	return targets, nil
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
