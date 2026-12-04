// Select tests from changed repository files or partition a full Go test run
// into topology-aware shards from a `go list -test -json` stream.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// registryDepThreshold separates isolated rule packages from registry/consumer
// packages that pull in an entire plugin or the global rule catalog.
const registryDepThreshold = 10

type goPackage struct {
	ImportPath      string   `json:"ImportPath"`
	ForTest         string   `json:"ForTest"`
	Dir             string   `json:"Dir"`
	Match           []string `json:"Match"`
	Deps            []string `json:"Deps"`
	TestGoFiles     []string `json:"TestGoFiles"`
	XTestGoFiles    []string `json:"XTestGoFiles"`
	EmbedFiles      []string `json:"EmbedFiles"`
	TestEmbedFiles  []string `json:"TestEmbedFiles"`
	XTestEmbedFiles []string `json:"XTestEmbedFiles"`
	Module          *struct {
		Dir string `json:"Dir"`
	} `json:"Module"`
}

type packageInfo struct {
	importPath string
	relDir     string
	absDir     string
	hasTests   bool
	testFiles  []string
}

type suiteMetadata struct {
	byImportPath map[string]*packageInfo
	byRelDir     map[string]*packageInfo
	fixtures     map[string]string
	embedded     map[string][]string
	dependencies map[string]map[string]struct{}
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, output io.Writer) error {
	if len(args) == 3 && args[0] == "--shard" {
		metadata, err := os.Open(args[2])
		if err != nil {
			return err
		}
		defer metadata.Close()

		packages, err := selectShard(args[1], metadata)
		if err != nil {
			return err
		}
		return writeLines(output, packages)
	}

	if len(args) != 2 {
		return errors.New("usage: select_packages <changed-files> <metadata-json> | select_packages --shard <spec> <metadata-json>")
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
	packages, err := selectPackages(files, metadata)
	if err != nil {
		return err
	}
	return writeLines(output, packages)
}

func writeLines(output io.Writer, lines []string) error {
	for _, line := range lines {
		if _, err := fmt.Fprintln(output, line); err != nil {
			return err
		}
	}
	return nil
}

func parseSuiteMetadata(metadata io.Reader) (*suiteMetadata, error) {
	suite := &suiteMetadata{
		byImportPath: map[string]*packageInfo{},
		byRelDir:     map[string]*packageInfo{},
		fixtures:     map[string]string{},
		embedded:     map[string][]string{},
		dependencies: map[string]map[string]struct{}{},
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
		depSet := suite.dependencies[owner]
		if depSet == nil {
			depSet = map[string]struct{}{}
			suite.dependencies[owner] = depSet
		}
		for _, dep := range pkg.Deps {
			// Go may name a test dependency "package [owner.test]".
			dep, _, _ = strings.Cut(dep, " [")
			depSet[dep] = struct{}{}
		}
		// Test variants contribute dependencies. Only the original packages
		// matched by ./cmd/... and ./internal/... own files; test binaries do not.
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
			return nil, fmt.Errorf("package is outside the Go test suite: %s", directory)
		}
		testFiles := slices.Concat(pkg.TestGoFiles, pkg.XTestGoFiles)
		info := &packageInfo{
			importPath: pkg.ImportPath,
			relDir:     directory,
			absDir:     pkg.Dir,
			hasTests:   len(testFiles) > 0,
			testFiles:  testFiles,
		}
		suite.byImportPath[pkg.ImportPath] = info
		suite.byRelDir[directory] = info
		if info.hasTests {
			suite.fixtures[directory+"/testdata/"] = pkg.ImportPath
		}
		for _, file := range slices.Concat(pkg.EmbedFiles, pkg.TestEmbedFiles, pkg.XTestEmbedFiles) {
			file = directory + "/" + filepath.ToSlash(file)
			suite.embedded[file] = append(suite.embedded[file], pkg.ImportPath)
		}
	}
	if len(suite.byImportPath) == 0 {
		return nil, errors.New("no Go packages found in metadata")
	}
	return suite, nil
}

func selectPackages(changed []string, metadata io.Reader) ([]string, error) {
	suite, err := parseSuiteMetadata(metadata)
	if err != nil {
		return nil, err
	}

	seeds := map[string]bool{}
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
		if strings.HasSuffix(file, ".go") {
			if info := suite.byRelDir[path.Dir(file)]; info != nil {
				seeds[info.importPath], found = true, true
			}
		}
		for _, owner := range suite.embedded[file] {
			seeds[owner], found = true, true
		}
		// Fixtures belong to the package beside testdata, including deleted
		// fixtures and .go files that are data for a test project.
		for prefix, owner := range suite.fixtures {
			if strings.HasPrefix(file, prefix) {
				seeds[owner], found = true, true
			}
		}
		if found {
			continue
		}
		if isDocumentation(file) {
			// Existing unowned docs are excluded. Removed docs may previously
			// have been embedded, which current metadata cannot establish.
			if info, err := os.Stat(filepath.FromSlash(file)); err == nil && info.Mode().IsRegular() {
				continue
			}
		}
		return nil, fmt.Errorf("no Go package owns changed file: %s", file)
	}
	if !hasChanges {
		return nil, errors.New("changed file list is empty")
	}

	selected := []string{}
	for importPath, info := range suite.byImportPath {
		affected := seeds[importPath]
		if !affected {
			for dep := range suite.dependencies[importPath] {
				if seeds[dep] {
					affected = true
					break
				}
			}
		}
		if affected {
			selected = append(selected, "./"+info.relDir)
		}
	}
	slices.Sort(selected)
	return selected, nil
}

// selectShard partitions the full ./cmd/... ./internal/... suite into disjoint,
// topology-aware shards whose union equals 100% of packages:
//   - "all": every package in the suite
//   - "core": non-rule packages, no-test packages, and any package whose
//     production or test dependency graph pulls in >= registryDepThreshold
//     other rule packages (keeping whole-registry compiles pinned to one shard)
//   - "rules" or "rules-<i>/<n>": balanced shard i (1-based) of n covering all
//     remaining isolated rule test packages ("rules" is shorthand for 1/1)
func selectShard(spec string, metadata io.Reader) ([]string, error) {
	suite, err := parseSuiteMetadata(metadata)
	if err != nil {
		return nil, err
	}
	if spec == "all" {
		all := make([]string, 0, len(suite.byImportPath))
		for _, info := range suite.byImportPath {
			all = append(all, "./"+info.relDir)
		}
		slices.Sort(all)
		return all, nil
	}

	var corePackages []*packageInfo
	var rulePackages []*packageInfo
	for _, info := range suite.byImportPath {
		if isIsolatedRulePackage(suite, info) {
			rulePackages = append(rulePackages, info)
		} else {
			corePackages = append(corePackages, info)
		}
	}

	if spec == "core" {
		if len(corePackages) == 0 {
			return nil, errors.New("core shard selected no Go packages")
		}
		if err := verifyCompletePartition(suite.byImportPath, corePackages, [][]*packageInfo{rulePackages}); err != nil {
			return nil, err
		}
		return sortedRelTargets(corePackages), nil
	}

	shardIndex, shardTotal, err := parseRuleShardSpec(spec)
	if err != nil {
		return nil, err
	}
	buckets, err := partitionRulePackages(rulePackages, shardTotal)
	if err != nil {
		return nil, err
	}

	// Self-verify exact partition completeness before emitting targets.
	if err := verifyCompletePartition(suite.byImportPath, corePackages, buckets); err != nil {
		return nil, err
	}

	selected := sortedRelTargets(buckets[shardIndex-1])
	if len(selected) == 0 {
		return nil, fmt.Errorf("shard %q selected no Go packages", spec)
	}
	return selected, nil
}

func isIsolatedRulePackage(suite *suiteMetadata, info *packageInfo) bool {
	if !info.hasTests || !isRuleDir(info.relDir) {
		return false
	}
	otherRuleDeps := 0
	for dep := range suite.dependencies[info.importPath] {
		if dep == info.importPath {
			continue
		}
		if depInfo := suite.byImportPath[dep]; depInfo != nil && isRuleDir(depInfo.relDir) {
			otherRuleDeps++
			if otherRuleDeps >= registryDepThreshold {
				return false
			}
		}
	}
	return true
}

func parseRuleShardSpec(spec string) (int, int, error) {
	if spec == "rules" {
		return 1, 1, nil
	}
	rest, ok := strings.CutPrefix(spec, "rules-")
	if !ok {
		return 0, 0, fmt.Errorf("invalid shard spec %q: expected all, core, rules, or rules-<i>/<n>", spec)
	}
	indexText, totalText, ok := strings.Cut(rest, "/")
	if !ok || indexText == "" || totalText == "" {
		return 0, 0, fmt.Errorf("invalid shard spec %q: expected rules-<i>/<n>", spec)
	}
	index, err := strconv.Atoi(indexText)
	if err != nil || strconv.Itoa(index) != indexText {
		return 0, 0, fmt.Errorf("invalid shard index in %q", spec)
	}
	total, err := strconv.Atoi(totalText)
	if err != nil || strconv.Itoa(total) != totalText {
		return 0, 0, fmt.Errorf("invalid shard total in %q", spec)
	}
	if total < 1 || index < 1 || index > total {
		return 0, 0, fmt.Errorf("shard %q out of range (require 1 <= index <= total)", spec)
	}
	return index, total, nil
}

type weightedPackage struct {
	info   *packageInfo
	weight int64
}

func partitionRulePackages(rulePackages []*packageInfo, shardTotal int) ([][]*packageInfo, error) {
	if len(rulePackages) < shardTotal {
		return nil, fmt.Errorf("cannot split %d rule packages across %d shards", len(rulePackages), shardTotal)
	}
	if shardTotal == 1 {
		bucket := append([]*packageInfo(nil), rulePackages...)
		return [][]*packageInfo{bucket}, nil
	}
	weighted := make([]weightedPackage, len(rulePackages))
	for i, info := range rulePackages {
		weight, err := packageTestWeight(info)
		if err != nil {
			return nil, err
		}
		weighted[i] = weightedPackage{
			info:   info,
			weight: weight,
		}
	}
	// Deterministic Longest-Processing-Time-first bin packing spreads large
	// rule test suites evenly across shards while remaining identical on every
	// shard invocation for the same checkout.
	slices.SortFunc(weighted, func(a, b weightedPackage) int {
		if a.weight != b.weight {
			if a.weight > b.weight {
				return -1
			}
			return 1
		}
		return strings.Compare(a.info.importPath, b.info.importPath)
	})

	buckets := make([][]*packageInfo, shardTotal)
	loads := make([]int64, shardTotal)
	for _, item := range weighted {
		best := 0
		for i := 1; i < shardTotal; i++ {
			if loads[i] < loads[best] {
				best = i
			}
		}
		buckets[best] = append(buckets[best], item.info)
		loads[best] += item.weight
	}
	return buckets, nil
}

// packageTestWeight computes an EOL-invariant weight (byte count excluding CR)
// across all test files in info so runners with different line endings produce
// the exact same shard partition. Read errors fail loudly rather than silently
// diverging across shards.
func packageTestWeight(info *packageInfo) (int64, error) {
	var total int64
	for _, name := range info.testFiles {
		filePath := filepath.Join(info.absDir, name)
		data, err := os.ReadFile(filePath)
		if err != nil {
			return 0, fmt.Errorf("read test file for shard weight %s: %w", filePath, err)
		}
		total += int64(len(data) - bytes.Count(data, []byte{'\r'}))
	}
	if total > 0 {
		return total, nil
	}
	return 1, nil
}

func verifyCompletePartition(all map[string]*packageInfo, core []*packageInfo, buckets [][]*packageInfo) error {
	seen := make(map[string]int, len(all))
	for _, info := range core {
		seen[info.importPath]++
	}
	for _, bucket := range buckets {
		for _, info := range bucket {
			seen[info.importPath]++
		}
	}
	if len(seen) != len(all) {
		return fmt.Errorf("shard partition coverage mismatch: covered %d of %d packages", len(seen), len(all))
	}
	for importPath := range all {
		if seen[importPath] != 1 {
			return fmt.Errorf("shard partition multiplicity for %s = %d, want 1", importPath, seen[importPath])
		}
	}
	return nil
}

func sortedRelTargets(packages []*packageInfo) []string {
	out := make([]string, len(packages))
	for i, info := range packages {
		out[i] = "./" + info.relDir
	}
	slices.Sort(out)
	return out
}

func isRuleDir(relDir string) bool {
	return strings.HasPrefix(relDir, "internal/rules/") ||
		(strings.HasPrefix(relDir, "internal/plugins/") && strings.Contains(relDir, "/rules/"))
}

func isGoPath(file string) bool {
	return path.Clean(file) == file && (strings.HasPrefix(file, "cmd/") || strings.HasPrefix(file, "internal/"))
}

func isDocumentation(file string) bool {
	return strings.HasSuffix(file, ".md") || strings.HasSuffix(file, ".mdx") ||
		path.Base(file) == "_meta.json" || path.Base(file) == "dictionary.txt"
}
