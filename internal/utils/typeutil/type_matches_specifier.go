package typeutil

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
	"github.com/web-infra-dev/rslint/internal/utils/minimatch3"
)

type TypeOrValueSpecifierFrom uint8

const (
	TypeOrValueSpecifierFromFile TypeOrValueSpecifierFrom = iota
	TypeOrValueSpecifierFromLib
	TypeOrValueSpecifierFromPackage
	// TypeOrValueSpecifierFromString represents the string shorthand form.
	// It matches any type with the given name regardless of origin.
	TypeOrValueSpecifierFromString
)

type NameList []string

type TypeOrValueSpecifier struct {
	From TypeOrValueSpecifierFrom
	Name NameList
	// Can be used when From == TypeOrValueSpecifierFromFile
	Path string
	// Can be used when From == TypeOrValueSpecifierFromPackage
	Package string
	// pathProvided distinguishes an omitted path from an explicitly empty one.
	// Both decode to Path == "", but upstream treats only the omitted form as
	// matching declarations anywhere in the current project.
	pathProvided    bool
	packageProvided bool
}

// ParseTypeOrValueSpecifier decodes one entry of a type specifier option from
// its configured value, handling both the string shorthand ("Promise") and the
// object form ({"from": "lib", "name": "Promise"}), matching the original
// TypeScript-ESLint TypeOrValueSpecifier union type. It reports false for a
// value that matches neither shape.
func ParseTypeOrValueSpecifier(raw any) (TypeOrValueSpecifier, bool) {
	if str, ok := raw.(string); ok {
		return TypeOrValueSpecifier{
			From: TypeOrValueSpecifierFromString,
			Name: NameList{str},
		}, true
	}

	fields, ok := raw.(map[string]any)
	if !ok {
		return TypeOrValueSpecifier{}, false
	}

	var specifier TypeOrValueSpecifier
	if raw, ok := fields["from"]; ok {
		str, ok := raw.(string)
		if !ok {
			return TypeOrValueSpecifier{}, false
		}
		switch str {
		case "file":
			specifier.From = TypeOrValueSpecifierFromFile
		case "lib":
			specifier.From = TypeOrValueSpecifierFromLib
		case "package":
			specifier.From = TypeOrValueSpecifierFromPackage
		default:
			return TypeOrValueSpecifier{}, false
		}
	}
	if raw, ok := fields["name"]; ok {
		names, ok := parseNameList(raw)
		if !ok {
			return TypeOrValueSpecifier{}, false
		}
		specifier.Name = names
	}
	if raw, ok := fields["path"]; ok {
		str, ok := raw.(string)
		if !ok {
			return TypeOrValueSpecifier{}, false
		}
		specifier.Path = str
		specifier.pathProvided = true
	}
	if raw, ok := fields["package"]; ok {
		str, ok := raw.(string)
		if !ok {
			return TypeOrValueSpecifier{}, false
		}
		specifier.Package = str
		specifier.packageProvided = true
	}
	return specifier, true
}

// ParseTypeOrValueSpecifiers decodes a list of type specifiers. It returns nil
// when the value is not a list or when any entry matches neither specifier
// shape, so a malformed option falls back to the rule's default.
func ParseTypeOrValueSpecifiers(raw any) []TypeOrValueSpecifier {
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	specifiers := make([]TypeOrValueSpecifier, 0, len(items))
	for _, item := range items {
		specifier, ok := ParseTypeOrValueSpecifier(item)
		if !ok {
			return nil
		}
		specifiers = append(specifiers, specifier)
	}
	return specifiers
}

// parseNameList decodes a specifier's `name`, written either as a single name
// or as a list of them.
func parseNameList(raw any) (NameList, bool) {
	if str, ok := raw.(string); ok {
		return NameList{str}, true
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, false
	}
	names := make(NameList, 0, len(items))
	for _, item := range items {
		str, ok := item.(string)
		if !ok {
			return nil, false
		}
		names = append(names, str)
	}
	return names, true
}

func specifierNameMatchesWithCalleeNames(
	t *checker.Type,
	names []string,
	calleeNames []string,
) bool {
	if len(names) == 0 {
		return false
	}
	alias := checker.Type_alias(t)
	var symbol *ast.Symbol
	if alias == nil {
		symbol = checker.Type_symbol(t)
	} else {
		symbol = alias.Symbol()
	}

	if symbol != nil && slices.Contains(names, symbol.Name()) {
		return true
	}

	// Also check against callee names (handles export aliases like `export { test as it }`)
	// where the type's symbol name is "test" but the callee identifier is "it"
	for _, calleeName := range calleeNames {
		if slices.Contains(names, calleeName) {
			return true
		}
	}

	if utils.IsIntrinsicType(t) && slices.Contains(names, t.AsIntrinsicType().IntrinsicName()) {
		return true
	}

	return false
}

func typeMatchesInlineSpecifierWithCalleeNames(
	t *checker.Type,
	names []string,
	calleeNames []string,
) bool {
	if len(names) == 0 {
		return false
	}
	if utils.IsUnionType(t) {
		if parts := t.AsUnionType().Types(); len(parts) > 1 {
			for _, part := range parts {
				if !typeMatchesInlineSpecifierWithCalleeNames(part, names, calleeNames) {
					return false
				}
			}
			return true
		}
	}
	if utils.IsIntrinsicErrorType(t) {
		return false
	}
	if specifierNameMatchesWithCalleeNames(t, names, calleeNames) {
		return true
	}
	if utils.IsIntersectionType(t) {
		if parts := t.Types(); len(parts) > 1 {
			for _, part := range parts {
				if typeMatchesInlineSpecifierWithCalleeNames(part, names, calleeNames) {
					return true
				}
			}
		}
	}
	return false
}

type fileMatchProgramInfo struct {
	caseSensitivity tspath.CaseSensitivity
	rootedCwd       tspath.RootedDirectoryPath
	canonicalCwd    string   // caseSensitivity.Canonicalize(cwd)
	normalizedCwd   string   // caseSensitivity.Canonicalize(tspath.NormalizePath(cwd))
	resolvedPaths   sync.Map // relativePath string -> canonical absPath string

	typeRootsOnce      sync.Once
	canonicalTypeRoots []string
}

type fileMatchProgramInfoKey struct{}

func getFileMatchProgramInfo(p *program.Program) *fileMatchProgramInfo {
	if !p.IsValid() {
		return nil
	}
	return program.Cached(p, fileMatchProgramInfoKey{}, func() *fileMatchProgramInfo {
		cwd := p.CurrentDirectory()
		caseSensitivity := tspath.CaseSensitive
		if fsys := p.FS(); fsys != nil {
			caseSensitivity = fsys.CaseSensitivity()
		}
		var rootedCwd tspath.RootedDirectoryPath
		if dir, ok := tspath.TryRootedPathFromAbsolute(cwd); ok {
			rootedCwd = tspath.RootedDirectoryPathFromPath(dir)
		}
		return &fileMatchProgramInfo{
			caseSensitivity: caseSensitivity,
			rootedCwd:       rootedCwd,
			canonicalCwd:    caseSensitivity.Canonicalize(cwd),
			normalizedCwd:   caseSensitivity.Canonicalize(tspath.NormalizePath(cwd)),
		}
	})
}

func (info *fileMatchProgramInfo) resolvedAbsolutePath(relativePath string) string {
	if cached, ok := info.resolvedPaths.Load(relativePath); ok {
		if absPath, ok := cached.(string); ok {
			return absPath
		}
	}
	absPath := info.caseSensitivity.Canonicalize(tspath.GetNormalizedAbsolutePath(relativePath, info.rootedCwd))
	if actual, loaded := info.resolvedPaths.LoadOrStore(relativePath, absPath); loaded {
		if stored, ok := actual.(string); ok {
			return stored
		}
	}
	return absPath
}

func (info *fileMatchProgramInfo) getCanonicalTypeRoots(p *program.Program) []string {
	info.typeRootsOnce.Do(func() {
		opts := p.Options()
		if opts == nil {
			return
		}
		typeRoots, _ := opts.GetEffectiveTypeRoots(info.rootedCwd)
		roots := make([]string, len(typeRoots))
		for i, root := range typeRoots {
			roots[i] = info.caseSensitivity.Canonicalize(tspath.NormalizePath(root.AsString()))
		}
		info.canonicalTypeRoots = roots
	})
	return info.canonicalTypeRoots
}

// Bound process-wide retention for long-lived API and LSP hosts with a
// two-generation rotating cache (up to 2*fileGlobCacheMaxPerGen entries).
// Patterns whose brace expansions exceed the compiled limits still match
// normally, but are not retained in the global cache.
const (
	fileGlobCacheMaxPerGen      = 512
	maxCachedFileGlobBytes      = 4 << 10
	maxCachedFileGlobExpansions = 64
	maxCachedFileGlobParts      = 512
)

type fileGlobCache struct {
	cache     *utils.RotatingCache[string, *minimatch3.Matcher]
	initOnce  sync.Once
	initCache *utils.RotatingCache[string, *minimatch3.Matcher]
}

// fileGlobMatchers caches compiled minimatch3 matchers keyed by pattern for
// PreserveWhitespace: true (matching picomatch's literal whitespace behavior).
var fileGlobMatchers = fileGlobCache{
	cache: utils.NewRotatingCache[string, *minimatch3.Matcher](fileGlobCacheMaxPerGen),
}

func (c *fileGlobCache) rotating() *utils.RotatingCache[string, *minimatch3.Matcher] {
	if c.cache != nil {
		return c.cache
	}
	c.initOnce.Do(func() {
		c.initCache = utils.NewRotatingCache[string, *minimatch3.Matcher](fileGlobCacheMaxPerGen)
	})
	return c.initCache
}

func (c *fileGlobCache) get(pattern string) *minimatch3.Matcher {
	if len(pattern) > maxCachedFileGlobBytes {
		return minimatch3.New(pattern, minimatch3.Options{PreserveWhitespace: true})
	}
	cache := c.rotating()
	if matcher, ok := cache.Get(pattern); ok {
		return matcher
	}

	cloned := strings.Clone(pattern)
	matcher := minimatch3.New(cloned, minimatch3.Options{PreserveWhitespace: true})
	if matcher.ExpansionCount() > maxCachedFileGlobExpansions || matcher.CompiledPartCount() > maxCachedFileGlobParts {
		return matcher
	}

	actual, _ := cache.LoadOrStore(cloned, matcher)
	return actual
}

func fileGlobMatcher(pattern string) *minimatch3.Matcher {
	return fileGlobMatchers.get(pattern)
}

func typeDeclaredInFile(
	relativePath string,
	pathProvided bool,
	declarations []*ast.Node,
	program *program.Program,
) bool {
	if len(declarations) == 0 || !program.IsValid() {
		return false
	}
	info := getFileMatchProgramInfo(program)
	if info == nil {
		return false
	}
	if !pathProvided {
		var lastFile *ast.SourceFile
		for _, d := range declarations {
			sf := ast.GetSourceFileOfNode(d)
			if sf == nil || sf == lastFile {
				continue
			}
			lastFile = sf
			if strings.HasPrefix(info.caseSensitivity.Canonicalize(sf.FileName().AsString()), info.canonicalCwd) {
				return true
			}
		}
		return false
	}
	absPath := info.resolvedAbsolutePath(relativePath)
	var lastFile *ast.SourceFile
	for _, d := range declarations {
		sf := ast.GetSourceFileOfNode(d)
		if sf == nil || sf == lastFile {
			continue
		}
		lastFile = sf
		if info.caseSensitivity.Canonicalize(sf.FileName().AsString()) == absPath {
			return true
		}
	}
	return false
}

func typeDeclaredInLib(
	declarations []*ast.Node,
	program *program.Program,
) bool {
	// Assertion: The type is not an error type.

	// Intrinsic type (i.e. string, number, boolean, etc) - Treat it as if it's from lib.
	if len(declarations) == 0 {
		return true
	}
	var lastFile *ast.SourceFile
	for _, d := range declarations {
		sf := ast.GetSourceFileOfNode(d)
		if sf == nil || sf == lastFile {
			continue
		}
		lastFile = sf
		if sf.IsDeclarationFile && program.IsSourceFileDefaultLibrary(sf) {
			return true
		}
	}
	return false
}

func findParentModuleDeclaration(
	node *ast.Node,
	skipNamespaces bool,
) *ast.ModuleDeclaration {
	for node != nil {
		switch node.Kind {
		case ast.KindModuleDeclaration:
			decl := node.AsModuleDeclaration()
			// TypeScript-ESLint treats namespaces as transparent; declaration-location
			// matching instead stops at the nearest module or namespace.
			if !skipNamespaces || decl.Keyword != ast.KindNamespaceKeyword {
				if ast.IsStringLiteral(decl.Name()) {
					return decl
				}
				return nil
			}
		case ast.KindSourceFile:
			return nil
		}
		node = node.Parent
	}
	return nil
}

func typeDeclaredInDeclareModule(
	packageName string,
	declarations []*ast.Node,
) bool {
	for _, d := range declarations {
		parentModule := findParentModuleDeclaration(d, true)
		if parentModule != nil && parentModule.Name().Text() == packageName {
			return true
		}
	}
	return false
}

// packageMatcher builds `new RegExp(`${packageName}|${typesPackageName}`)`. The
// pattern carries no anchors, so "demo" matches "demo-pkg" as well.
// Compiled regexes reuse esregexp's bounded global pattern cache so long-lived
// API and LSP hosts cannot retain unbounded compiled matchers.
func packageMatcher(packageName, flags string) *esregexp.RegExp {
	matcher, err := esregexp.Compile(packageName+"|"+module.MangleScopedPackageName(packageName), flags)
	if err != nil {
		return nil
	}
	return matcher
}

func typeDeclaredInDeclarationFile(
	packageName, flags string,
	declarations []*ast.Node,
	program *program.Program,
) bool {
	if len(declarations) == 0 {
		return false
	}
	var matcher *esregexp.RegExp
	matcherLoaded := false
	var lastFile *ast.SourceFile
	for _, d := range declarations {
		file := ast.GetSourceFileOfNode(d)
		if file == nil || file == lastFile {
			continue
		}
		lastFile = file
		if !program.IsSourceFileFromExternalLibrary(file) {
			continue
		}
		pkgNames := program.PackageNamesForSourceFile(file)
		if len(pkgNames) == 0 {
			continue
		}
		if packageName == "" {
			return true
		}
		if !matcherLoaded {
			matcherLoaded = true
			matcher = packageMatcher(packageName, flags)
			if matcher == nil {
				return false
			}
		}
		for _, name := range pkgNames {
			if matcher.TestOrTimeout(name) {
				return true
			}
		}
	}
	return false
}

func typeDeclaredInPackageDeclarationFile(
	packageName string,
	declarations []*ast.Node,
	program *program.Program,
) bool {
	return typeDeclaredInDeclareModule(packageName, declarations) ||
		typeDeclaredInDeclarationFile(packageName, "", declarations, program)
}

func typeMatchesSpecifier(
	t *checker.Type,
	specifier TypeOrValueSpecifier,
	program *program.Program,
	calleeNames []string,
) bool {
	if len(specifier.Name) == 0 {
		return false
	}
	// Handle union types: all constituents must match the specifier
	if utils.IsUnionType(t) {
		if parts := t.AsUnionType().Types(); len(parts) > 1 {
			for _, part := range parts {
				if !typeMatchesSpecifier(part, specifier, program, calleeNames) {
					return false
				}
			}
			return true
		}
	}
	if utils.IsIntrinsicErrorType(t) {
		return false
	}

	wholeTypeMatches := false
	if specifierNameMatchesWithCalleeNames(t, specifier.Name, calleeNames) {
		if specifier.From == TypeOrValueSpecifierFromString {
			return true
		}
		symbol := checker.Type_symbol(t)
		if symbol == nil {
			if alias := checker.Type_alias(t); alias != nil {
				symbol = alias.Symbol()
			}
		}
		var declarations []*ast.Node
		if symbol != nil {
			declarations = symbol.Declarations()
		}

		switch specifier.From {
		case TypeOrValueSpecifierFromFile:
			wholeTypeMatches = typeDeclaredInFile(
				specifier.Path,
				specifier.pathProvided || specifier.Path != "",
				declarations,
				program,
			)
		case TypeOrValueSpecifierFromLib:
			wholeTypeMatches = typeDeclaredInLib(declarations, program)
		case TypeOrValueSpecifierFromPackage:
			wholeTypeMatches = typeDeclaredInPackageDeclarationFile(specifier.Package, declarations, program)
		default:
			panic(fmt.Sprintf("unknown type specifier from: %v", specifier.From))
		}
	}
	if wholeTypeMatches {
		return true
	}
	if utils.IsIntersectionType(t) {
		if parts := t.Types(); len(parts) > 1 {
			for _, part := range parts {
				if typeMatchesSpecifier(part, specifier, program, calleeNames) {
					return true
				}
			}
		}
	}
	return false
}

// TypeMatchesDeclarationSpecifier matches only a type's declaration origin.
// Unlike TypeMatchesSomeSpecifier, it does not inspect names, aliases, or union
// constituents. File specifiers accept globs and exclude libraries/packages.
func TypeMatchesDeclarationSpecifier(t *checker.Type, specifier TypeOrValueSpecifier, program *program.Program) bool {
	if t == nil {
		return false
	}
	var declarations []*ast.Node
	if symbol := checker.Type_symbol(t); symbol != nil {
		declarations = symbol.Declarations()
	}
	isLib := typeDeclaredInLib(declarations, program)
	if specifier.From == TypeOrValueSpecifierFromLib {
		return isLib
	}
	if isLib {
		return false
	}
	// An empty package pattern matches every resolved external package. Ambient
	// module declarations also count when no particular package was requested.
	packageName := ""
	if specifier.From == TypeOrValueSpecifierFromPackage {
		packageName = specifier.Package
	}
	isPackage := typeDeclaredInDeclarationFile(packageName, "u", declarations, program)
	if !isPackage {
		for _, declaration := range declarations {
			mod := findParentModuleDeclaration(declaration, false)
			if mod != nil && (specifier.From != TypeOrValueSpecifierFromPackage || !specifier.packageProvided && specifier.Package == "" || mod.Name().Text() == packageName) {
				isPackage = true
				break
			}
		}
	}
	if specifier.From == TypeOrValueSpecifierFromPackage {
		return isPackage
	}
	if specifier.From != TypeOrValueSpecifierFromFile || isPackage || !program.IsValid() {
		return false
	}
	info := getFileMatchProgramInfo(program)
	if info == nil {
		return false
	}
	canonicalTypeRoots := info.getCanonicalTypeRoots(program)
	var globMatcher *minimatch3.Matcher
	var lastFile *ast.SourceFile
	for _, d := range declarations {
		sf := ast.GetSourceFileOfNode(d)
		if sf == nil || sf == lastFile {
			continue
		}
		lastFile = sf
		if declarationFileMatchesFileSpecifier(sf.FileName().AsString(), info.normalizedCwd, canonicalTypeRoots, info.caseSensitivity, specifier, &globMatcher) {
			return true
		}
	}
	return false
}

func isSimplePOSIXAbsolutePath(p string) bool {
	return len(p) > 0 && p[0] == '/' && (len(p) == 1 || p[1] != '/')
}

func isPureASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// containsCanonicalNormalizedPath matches tspath.ContainsPath for inputs that
// have already passed through caseSensitivity.Canonicalize(tspath.NormalizePath(...)).
func containsCanonicalNormalizedPath(parent, child string, caseSensitivity tspath.CaseSensitivity) bool {
	if isSimplePOSIXAbsolutePath(parent) && isSimplePOSIXAbsolutePath(child) &&
		(caseSensitivity.IsCaseSensitive() || (isPureASCII(parent) && isPureASCII(child))) {
		if len(parent) > 1 && parent[len(parent)-1] == '/' {
			parent = parent[:len(parent)-1]
		}
		if len(child) > 1 && child[len(child)-1] == '/' {
			child = child[:len(child)-1]
		}
		if parent == "/" {
			return true
		}
		if len(child) < len(parent) || !strings.HasPrefix(child, parent) {
			return false
		}
		return len(child) == len(parent) || child[len(parent)] == '/'
	}
	return tspath.ContainsPath(parent, child, caseSensitivity)
}

func declarationFileMatchesFileSpecifier(
	fileName string,
	canonicalCwd string,
	canonicalTypeRoots []string,
	caseSensitivity tspath.CaseSensitivity,
	specifier TypeOrValueSpecifier,
	globMatcher **minimatch3.Matcher,
) bool {
	name := caseSensitivity.Canonicalize(tspath.NormalizePath(fileName))
	for _, root := range canonicalTypeRoots {
		if containsCanonicalNormalizedPath(root, name, caseSensitivity) {
			return false
		}
	}
	if !specifier.pathProvided && specifier.Path == "" {
		return !strings.Contains(name, "/node_modules/")
	}
	if !containsCanonicalNormalizedPath(canonicalCwd, name, caseSensitivity) {
		return false
	}
	if *globMatcher == nil {
		*globMatcher = fileGlobMatcher(specifier.Path)
	}
	if (*globMatcher).Match(name) {
		return true
	}
	relative := tspath.GetRelativePathFromDirectory(canonicalCwd, name, caseSensitivity)
	return (*globMatcher).Match("./" + relative)
}

func declarationFilesMatchFileSpecifier(
	fileNames []string,
	currentDirectory string,
	typeRoots []tspath.RootedDirectoryPath,
	caseSensitivity tspath.CaseSensitivity,
	specifier TypeOrValueSpecifier,
) bool {
	cwd := caseSensitivity.Canonicalize(tspath.NormalizePath(currentDirectory))
	canonicalRoots := make([]string, len(typeRoots))
	for i, root := range typeRoots {
		canonicalRoots[i] = caseSensitivity.Canonicalize(tspath.NormalizePath(root.AsString()))
	}
	var globMatcher *minimatch3.Matcher
	for _, fileName := range fileNames {
		if declarationFileMatchesFileSpecifier(fileName, cwd, canonicalRoots, caseSensitivity, specifier, &globMatcher) {
			return true
		}
	}
	return false
}

func TypeMatchesSomeSpecifier(
	t *checker.Type,
	specifiers []TypeOrValueSpecifier,
	inlineSpecifiers []string,
	program *program.Program,
) bool {
	return TypeMatchesSomeSpecifierWithCalleeNames(t, specifiers, inlineSpecifiers, program, nil)
}

// TypeMatchesSomeSpecifierWithCalleeNames is like TypeMatchesSomeSpecifier but also accepts
// callee names for matching export aliases (e.g., `export { test as it }` where the type's
// symbol name is "test" but the callee identifier is "it")
func TypeMatchesSomeSpecifierWithCalleeNames(
	t *checker.Type,
	specifiers []TypeOrValueSpecifier,
	inlineSpecifiers []string,
	program *program.Program,
	calleeNames []string,
) bool {
	if t == nil {
		return false
	}
	for _, s := range specifiers {
		if typeMatchesSpecifier(t, s, program, calleeNames) {
			return true
		}
	}
	if len(inlineSpecifiers) == 0 {
		return false
	}
	return typeMatchesInlineSpecifierWithCalleeNames(t, inlineSpecifiers, calleeNames)
}

// specifierStaticName is the name a specifier compares against when it matches
// the referenced value rather than its type.
func specifierStaticName(node *ast.Node) string {
	if node == nil {
		return ""
	}
	switch node.Kind {
	case ast.KindIdentifier, ast.KindStringLiteral:
		return node.Text()
	case ast.KindPrivateIdentifier:
		// A specifier names the member, so `#value` is spelled `value`.
		return strings.TrimPrefix(node.Text(), "#")
	}
	return ""
}

func valueMatchesSpecifier(
	staticName string,
	specifier TypeOrValueSpecifier,
	program *program.Program,
	t *checker.Type,
) bool {
	if !slices.Contains(specifier.Name, staticName) {
		return false
	}
	if specifier.From != TypeOrValueSpecifierFromPackage {
		return true
	}
	if t == nil {
		return false
	}

	symbol := checker.Type_symbol(t)
	if symbol == nil {
		if alias := checker.Type_alias(t); alias != nil {
			symbol = alias.Symbol()
		}
	}
	var declarations []*ast.Node
	if symbol != nil {
		declarations = symbol.Declarations()
	}
	return typeDeclaredInPackageDeclarationFile(specifier.Package, declarations, program)
}

// ValueMatchesSomeSpecifier matches the value a node references instead of its
// type, so a specifier can name an export whose type carries a different name.
// Only `from: "package"` narrows further than the name; `file` and `lib` value
// specifiers match on the name alone.
func ValueMatchesSomeSpecifier(
	node *ast.Node,
	specifiers []TypeOrValueSpecifier,
	program *program.Program,
	t *checker.Type,
) bool {
	if len(specifiers) == 0 {
		return false
	}
	staticName := specifierStaticName(node)
	if staticName == "" {
		return false
	}
	for _, s := range specifiers {
		if valueMatchesSpecifier(staticName, s, program, t) {
			return true
		}
	}
	return false
}
