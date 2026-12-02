package utils

import (
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/tailscale/hujson"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
	"github.com/web-infra-dev/rslint/internal/utils/packagejson"
)

type packageImportsKey string

type parsedPackageImports struct {
	entries *hujson.Object
	pkgName string
}

type importTargetState uint8

const (
	importTargetNone     importTargetState = iota // unmatched condition; continue in objects and arrays
	importTargetNull                              // null or non-string literal; stops objects, becomes none in arrays
	importTargetNotFound                          // bare package missing; stops objects, becomes none in arrays
	importTargetInvalid                           // invalid target or empty []; stops objects, kept as last error in arrays
	importTargetResolved                          // valid ./ target, broken dependency export, or found target; stops everywhere
)

type hashImportState struct {
	p                  *program.Program
	sourceFile         *ast.SourceFile
	options            *core.CompilerOptions
	fileName           string
	pkgDir             string
	hostPkgName        string
	subpath            string
	isPattern          bool
	conditions         []string
	tsConditions       []string
	compilerConditions []string
	versionedTypes     bool
	tsOnly             bool
	mode               core.ResolutionMode
	hasSpecifier       bool
}

type hideHostPackageFS struct {
	vfs.FS
	hostPackageJSON string
}

func (f hideHostPackageFS) ReadFile(p string) (string, bool) {
	if tspath.ComparePaths(p, f.hostPackageJSON, tspath.ComparePathsOptions{UseCaseSensitiveFileNames: f.UseCaseSensitiveFileNames()}) == 0 {
		return "{}", f.FileExists(p)
	}
	return f.FS.ReadFile(p)
}

func importMemberName(member hujson.ObjectMember) string {
	lit, ok := member.Name.Value.(hujson.Literal)
	if !ok {
		return ""
	}
	return lit.String()
}

func nearestPackageImports(p *program.Program, fileName string, options *core.CompilerOptions) (string, *parsedPackageImports) {
	containing := fileName
	if options != nil && !options.PreserveSymlinks.IsTrue() {
		containing = tsContainingFile(p, fileName)
	}
	pkg := packagejson.FindNearest(p, containing)
	if pkg == nil {
		return "", nil
	}
	parsed := program.Cached(p, packageImportsKey(pkg.Directory()), func() *parsedPackageImports {
		if pkg.Field("imports") == nil {
			return nil
		}
		doc, err := hujson.Parse([]byte(pkg.Text()))
		if err != nil {
			return nil
		}
		root, ok := doc.Value.(*hujson.Object)
		if !ok {
			return nil
		}
		// Match decoded member names so unicode escapes such as "im\u0070orts"
		// work identically to encoding/json while preserving member order.
		var entries *hujson.Object
		for _, member := range root.Members {
			if importMemberName(member) == "imports" {
				entries, _ = member.Value.Value.(*hujson.Object)
			}
		}
		if entries == nil {
			return nil
		}
		pkgName, _ := pkg.Field("name").(string)
		return &parsedPackageImports{entries: entries, pkgName: pkgName}
	})
	if parsed == nil {
		return "", nil
	}
	return pkg.Directory(), parsed
}

func matchImportKey(entries *hujson.Object, request string) (hujson.Value, string, bool, bool) {
	if request == "#" || request == "#/" {
		return hujson.Value{}, "", false, false
	}
	var (
		bestKey   string
		bestVal   hujson.Value
		bestSub   string
		bestPat   bool
		bestExact bool
	)
	for _, entry := range entries.Members {
		key := importMemberName(entry)
		if !strings.HasPrefix(key, "#") {
			continue
		}
		var subpath string
		var exact, isPattern bool
		switch {
		case key == request && !strings.HasSuffix(request, "/") && !strings.Contains(request, "*"):
			exact = true
		case strings.Count(key, "*") == 1:
			pattern := core.TryParsePattern(key)
			if !pattern.IsValid() || !pattern.Matches(request) {
				continue
			}
			subpath = pattern.MatchedText(request)
			isPattern = true
		case strings.HasSuffix(key, "/") && strings.HasPrefix(request, key):
			subpath = request[len(key):]
		default:
			continue
		}
		if bestKey != "" && !exact && (bestExact || (key != bestKey && module.ComparePatternKeys(key, bestKey) >= 0)) {
			continue
		}
		bestKey, bestVal, bestSub, bestPat, bestExact = key, entry.Value, subpath, isPattern, exact
	}
	if bestKey == "" {
		return hujson.Value{}, "", false, false
	}
	return bestVal, bestSub, bestPat, true
}

func hashImportConditions(options *core.CompilerOptions, mode core.ResolutionMode, hasSpecifier bool) (conditions, tsConditions, compilerConditions []string, versionedTypes bool) {
	if options == nil {
		return typescriptFallbackConditions, nil, nil, false
	}
	tsConditions = module.GetConditions(options, mode)
	var base []string
	if hasSpecifier {
		base = tsConditions
	}
	conditions = make([]string, 0, len(base)+8)
	add := func(cond string) {
		if !slices.Contains(conditions, cond) {
			conditions = append(conditions, cond)
		}
	}
	for _, cond := range base {
		switch cond {
		case "import", "require", "types", "node":
			add(cond)
		}
	}
	if !hasSpecifier {
		add("types")
		add("import")
		add("require")
	} else if mode == core.ResolutionModeNone && options.GetModuleResolutionKind() != core.ModuleResolutionKindBundler {
		add("import")
	}
	if slices.Contains(conditions, "import") {
		add("esm2020")
		add("es2020")
		add("es2015")
	}
	add("node")
	add("node-addons")
	add("browser")
	return conditions, tsConditions, options.CustomConditions, slices.Contains(conditions, "types")
}

// resolvePackageImport evaluates package.json `imports` directly so fallback
// arrays preserve earlier non-TypeScript assets ahead of later JS targets,
// conditional arrays fall back on missing packages while rejecting empty arrays
// and broken exports, and bare package targets resolve from `node_modules`
// without self-referencing the host package.
func resolvePackageImport(
	p *program.Program,
	sourceFile *ast.SourceFile,
	options *core.CompilerOptions,
	fileName, request string,
	source modules.Source,
) (string, bool) {
	pkgDir, parsed := nearestPackageImports(p, fileName, options)
	if parsed == nil {
		return "", false
	}
	entryVal, subpath, isPattern, ok := matchImportKey(parsed.entries, request)
	if !ok {
		return "", false
	}
	specifier := source.Specifier()
	hasSpecifier := specifier != nil && ast.IsStringLiteralLike(specifier)
	mode := core.ResolutionModeNone
	if hasSpecifier {
		mode = p.ResolutionMode(sourceFile, specifier)
	}
	conditions, tsConditions, compilerConditions, versionedTypes := hashImportConditions(options, mode, hasSpecifier)
	state := hashImportState{
		p:                  p,
		sourceFile:         sourceFile,
		options:            options,
		fileName:           fileName,
		pkgDir:             pkgDir,
		hostPkgName:        parsed.pkgName,
		subpath:            subpath,
		isPattern:          isPattern,
		conditions:         conditions,
		tsConditions:       tsConditions,
		compilerConditions: compilerConditions,
		versionedTypes:     versionedTypes,
		mode:               mode,
		hasSpecifier:       hasSpecifier,
	}
	resolved, outcome := state.eval(entryVal)
	if outcome == importTargetNone && hasSpecifier && options != nil {
		// When the importer's own mode (import vs require) matched no branch,
		// retry with ESLint's combined runtime conditions (without compiler-only
		// conditions) so asset-only imports specifying only the alternate
		// condition still resolve.
		state.conditions = typescriptFallbackConditions
		state.tsConditions = nil
		state.compilerConditions = nil
		state.versionedTypes = false
		resolved, outcome = state.eval(entryVal)
	}
	return resolved, outcome == importTargetResolved && resolved != ""
}

func (r *hashImportState) eval(value hujson.Value) (string, importTargetState) {
	switch v := value.Value.(type) {
	case hujson.Literal:
		if v.Kind() != '"' {
			if r.tsOnly && string(v) != "null" {
				return "", importTargetInvalid
			}
			return "", importTargetNull
		}
		return r.evalString(v.String())
	case *hujson.Object:
		for _, member := range v.Members {
			cond := importMemberName(member)
			if r.tsOnly {
				// Inside a compiler-only subtree, match only TypeScript's own
				// conditions (module.GetConditions + versioned types) and
				// follow tsgo's continueSearching semantics: only a resolved
				// file or explicit null stops sibling conditions.
				tsMatch := cond == "default" || slices.Contains(r.tsConditions, cond) || (r.versionedTypes && module.IsApplicableVersionedTypesKey(cond))
				if !tsMatch {
					continue
				}
				resolved, state := r.eval(member.Value)
				if state == importTargetResolved && resolved != "" {
					return resolved, importTargetResolved
				}
				if state == importTargetNull {
					return "", importTargetNull
				}
				continue
			}
			runtimeMatch := cond == "default" || slices.Contains(r.conditions, cond)
			compilerMatch := !runtimeMatch && (slices.Contains(r.compilerConditions, cond) || (r.versionedTypes && module.IsApplicableVersionedTypesKey(cond)))
			if !runtimeMatch && !compilerMatch {
				continue
			}
			if compilerMatch {
				r.tsOnly = true
				resolved, state := r.eval(member.Value)
				r.tsOnly = false
				// Compiler-only conditions (types@ and tsconfig customConditions)
				// are inactive in Node and ESLint; only accept TypeScript
				// targets and fall through to later conditions otherwise.
				if state == importTargetResolved && resolved != "" {
					return resolved, importTargetResolved
				}
				continue
			}
			resolved, state := r.eval(member.Value)
			if state != importTargetNone {
				return resolved, state
			}
		}
		return "", importTargetNone
	case *hujson.Array:
		if len(v.Elements) == 0 {
			return "", importTargetInvalid
		}
		last := importTargetNone
		for _, elem := range v.Elements {
			resolved, state := r.eval(elem)
			switch state {
			case importTargetResolved:
				return resolved, importTargetResolved
			case importTargetNull:
				if r.tsOnly {
					return "", importTargetNull
				}
				last = importTargetNone
			case importTargetNotFound:
				last = importTargetNone
			default:
				last = state
			}
		}
		return "", last
	}
	return "", importTargetInvalid
}

func hasInvalidRelativeSegments(target string) bool {
	parts := tspath.GetPathComponents(target, "")
	return len(parts) > 2 && (slices.Contains(parts[2:], "..") || slices.Contains(parts[2:], ".") || slices.Contains(parts[2:], "node_modules"))
}

func (r *hashImportState) evalString(target string) (string, importTargetState) {
	if target == "" {
		return "", importTargetInvalid
	}
	if !r.isPattern && r.subpath != "" && !strings.HasSuffix(target, "/") {
		return "", importTargetInvalid
	}
	if strings.HasPrefix(target, "./") {
		if hasInvalidRelativeSegments(stripFragment(stripQuery(target))) {
			return "", importTargetInvalid
		}
		subpathParts := tspath.GetPathComponents(stripFragment(stripQuery(r.subpath)), "")
		if slices.Contains(subpathParts, "..") || slices.Contains(subpathParts, ".") || slices.Contains(subpathParts, "node_modules") {
			return "", importTargetInvalid
		}
		relTarget := target + r.subpath
		if r.isPattern {
			relTarget = strings.ReplaceAll(target, "*", r.subpath)
		}
		strippedTarget := stripFragment(stripQuery(relTarget))
		if hasInvalidRelativeSegments(strippedTarget) || strings.HasSuffix(strippedTarget, "/") {
			return "", importTargetInvalid
		}
		resolved := r.resolveRelativeTarget(relTarget)
		if r.tsOnly && resolved == "" {
			return "", importTargetNotFound
		}
		return resolved, importTargetResolved
	}
	if strings.HasPrefix(target, "../") || strings.HasPrefix(target, "/") || tspath.IsRootedDiskPath(target) {
		return "", importTargetInvalid
	}
	pkgReq := target + r.subpath
	if r.isPattern {
		pkgReq = strings.ReplaceAll(target, "*", r.subpath)
	}
	return r.resolveBareTarget(pkgReq)
}

var outputInputExtensions = []string{
	tspath.ExtensionMjs,
	tspath.ExtensionCjs,
	tspath.ExtensionJs,
	tspath.ExtensionDmts,
	tspath.ExtensionDcts,
	tspath.ExtensionDts,
}

// tryTSFile mirrors tsgo's resolutionState.tryFile, applying moduleSuffixes
// to the target extension before returning the normalized/realpath match.
func tryTSFile(p *program.Program, options *core.CompilerOptions, fileName string) (string, bool) {
	resolve := func(candidate string) (string, bool) {
		if !p.FS().FileExists(candidate) {
			return "", false
		}
		if options != nil && options.PreserveSymlinks.IsTrue() {
			return candidate, true
		}
		return resolveSymlinkPreservingCase(p, candidate), true
	}
	if options == nil || len(options.ModuleSuffixes) == 0 {
		return resolve(fileName)
	}
	ext := tspath.TryGetExtensionFromPath(fileName)
	base := tspath.RemoveExtension(fileName, ext)
	for _, suffix := range options.ModuleSuffixes {
		if matched, ok := resolve(base + suffix + ext); ok {
			return matched, true
		}
	}
	return "", false
}

// resolveOutputInputFile mirrors tsgo's tryLoadInputFileForPath so local
// `#imports` pointing at outDir/declarationDir (e.g. `./dist/theme.js`) resolve
// back to their rootDir source (`./src/theme.ts`) without requiring a build.
func (r *hashImportState) resolveOutputInputFile(absTarget string) string {
	if r.options == nil || (r.options.OutDir == "" && r.options.DeclarationDir == "") || strings.Contains(absTarget, "/node_modules/") {
		return ""
	}
	compareOpts := tspath.ComparePathsOptions{
		UseCaseSensitiveFileNames: r.p.FS().UseCaseSensitiveFileNames(),
		CurrentDirectory:          r.p.CurrentDirectory(),
	}
	if r.options.ConfigFilePath != "" && !tspath.ContainsPath(r.pkgDir, r.options.ConfigFilePath, compareOpts) {
		return ""
	}
	rootDir := r.options.RootDir
	if rootDir == "" && r.options.ConfigFilePath != "" {
		rootDir = tspath.GetDirectoryPath(r.options.ConfigFilePath)
	}
	if rootDir == "" {
		return ""
	}
	rootDir = tspath.GetNormalizedAbsolutePath(rootDir, r.p.CurrentDirectory())
	baseDir := rootDir
	if r.options.ConfigFilePath != "" {
		baseDir = r.p.CurrentDirectory()
	}
	var outDirs []string
	if r.options.DeclarationDir != "" {
		outDirs = append(outDirs, tspath.GetNormalizedAbsolutePath(tspath.CombinePaths(baseDir, r.options.DeclarationDir), r.p.CurrentDirectory()))
	}
	if r.options.OutDir != "" && r.options.OutDir != r.options.DeclarationDir {
		outDirs = append(outDirs, tspath.GetNormalizedAbsolutePath(tspath.CombinePaths(baseDir, r.options.OutDir), r.p.CurrentDirectory()))
	}
	for _, outDir := range outDirs {
		if !tspath.ContainsPath(outDir, absTarget, compareOpts) {
			continue
		}
		trimmedOutDir := tspath.RemoveTrailingDirectorySeparator(outDir)
		var fragment string
		if len(absTarget) > len(trimmedOutDir) {
			fragment = strings.TrimPrefix(absTarget[len(trimmedOutDir):], "/")
		}
		possibleInputBase := tspath.CombinePaths(rootDir, fragment)
		if tspath.FileExtensionIs(possibleInputBase, tspath.ExtensionJson) {
			if r.options.GetResolveJsonModule() && r.p.FS().FileExists(possibleInputBase) {
				if matched, ok := tryTSFile(r.p, r.options, possibleInputBase); ok {
					return matched
				}
			}
			continue
		}
		if !tspath.FileExtensionIsOneOf(possibleInputBase, outputInputExtensions) {
			continue
		}
		for _, possibleExt := range tspath.GetPossibleOriginalInputExtensionForExtension(possibleInputBase) {
			candidate := tspath.ChangeExtension(possibleInputBase, possibleExt)
			if r.p.FS().FileExists(candidate) {
				if matched, ok := tryTSFile(r.p, r.options, candidate); ok {
					return matched
				}
			}
		}
	}
	return ""
}

func (r *hashImportState) resolveRelativeTarget(relTarget string) string {
	try := func(candidate string) string {
		if candidate == "" || hasInvalidRelativeSegments(candidate) || strings.HasSuffix(candidate, "/") {
			return ""
		}
		return r.resolveRelativeCandidate(candidate)
	}
	if found := try(relTarget); found != "" {
		return found
	}
	queryStripped := stripQuery(relTarget)
	if queryStripped != relTarget {
		if found := try(queryStripped); found != "" {
			return found
		}
	}
	if fragmentStripped := stripFragment(queryStripped); fragmentStripped != queryStripped && fragmentStripped != relTarget {
		return try(fragmentStripped)
	}
	return ""
}

func (r *hashImportState) resolveRelativeCandidate(relTarget string) string {
	if hasPOSIXBackslash(r.pkgDir, relTarget) {
		return ""
	}
	absTarget := tspath.ResolvePath(r.pkgDir, relTarget)
	if found := r.resolveOutputInputFile(absTarget); found != "" {
		return found
	}
	pkgAnchor := tspath.CombinePaths(r.pkgDir, "__rslint__.ts")
	tryTS := func() string {
		if !r.hasSpecifier || r.options == nil || tspath.FileExtensionIsOneOf(relTarget, tspath.SupportedDeclarationExtensions) {
			return ""
		}
		resolved, _ := noPathsResolver(r.p, r.options).ResolveModuleName(absTarget, r.fileName, r.mode, nil)
		if resolved == nil || !resolved.IsResolved() || isDisallowedArbitraryExtension(r.options, r.sourceFile, resolved.Extension) {
			return ""
		}
		if !r.options.PreserveSymlinks.IsTrue() {
			return resolveSymlinkPreservingCase(r.p, resolved.ResolvedFileName)
		}
		return resolved.ResolvedFileName
	}
	if r.tsOnly {
		if tspath.FileExtensionIsOneOf(relTarget, tspath.SupportedDeclarationExtensions) {
			if matched, ok := tryTSFile(r.p, r.options, absTarget); ok {
				return matched
			}
			return ""
		}
		return tryTS()
	}
	if r.options != nil && len(r.options.ModuleSuffixes) > 0 {
		if found := tryTS(); found != "" {
			return found
		}
	}
	if found, ok := resolveFallback(r.p, pkgAnchor, relTarget); ok {
		return found
	}
	if r.options == nil || len(r.options.ModuleSuffixes) == 0 {
		return tryTS()
	}
	return ""
}

func resolveExactNodeModulesFile(p *program.Program, pkgDir, pkgReq string, options *core.CompilerOptions) (string, bool) {
	packageName, rest := module.ParsePackageName(pkgReq)
	if packageName == "" || rest == "" ||
		tspath.FileExtensionIsOneOf(pkgReq, tspath.SupportedTSExtensionsWithJsonFlat) ||
		tspath.FileExtensionIsOneOf(pkgReq, tspath.SupportedJSExtensionsFlat) {
		return "", false
	}
	compareOpts := tspath.ComparePathsOptions{UseCaseSensitiveFileNames: p.FS().UseCaseSensitiveFileNames()}
	found, _ := tspath.ForEachAncestorDirectory(pkgDir, func(dir string) (string, bool) {
		if tspath.GetBaseFileName(dir) == "node_modules" {
			return "", false
		}
		pkgRoot := tspath.NormalizePath(tspath.CombinePaths(dir, "node_modules", packageName))
		if !p.FS().DirectoryExists(pkgRoot) {
			return "", false
		}
		if pkg := packagejson.Read(p, pkgRoot); pkg != nil {
			switch pkg.Field("exports") {
			case nil, false, "", float64(0):
			default:
				return "", true
			}
		}
		candidate := tspath.NormalizePath(tspath.CombinePaths(dir, "node_modules", pkgReq))
		if !tspath.ContainsPath(pkgRoot, candidate, compareOpts) {
			return "", true
		}
		if p.FS().FileExists(candidate) {
			if options != nil && options.PreserveSymlinks.IsTrue() {
				return candidate, true
			}
			return resolveSymlinkPreservingCase(p, candidate), true
		}
		// Stop at the nearest installed copy of packageName so a hoisted
		// extensionless file cannot shadow a nearer installation.
		return "", true
	})
	return found, found != ""
}

func (r *hashImportState) resolveBareTarget(pkgReq string) (string, importTargetState) {
	brokenExport := false
	try := func(candidate string) (string, bool) {
		resolved, state := r.resolveBareCandidate(candidate)
		if state == importTargetResolved {
			if resolved != "" {
				return resolved, true
			}
			brokenExport = true
		}
		return "", false
	}
	if found, ok := try(pkgReq); ok {
		return found, importTargetResolved
	}
	queryStripped := stripQuery(pkgReq)
	if queryStripped != "" && queryStripped != pkgReq {
		if found, ok := try(queryStripped); ok {
			return found, importTargetResolved
		}
	}
	if fragmentStripped := stripFragment(queryStripped); fragmentStripped != "" && fragmentStripped != queryStripped && fragmentStripped != pkgReq {
		if found, ok := try(fragmentStripped); ok {
			return found, importTargetResolved
		}
	}
	if brokenExport {
		return "", importTargetResolved
	}
	return "", importTargetNotFound
}

func (r *hashImportState) resolveBareCandidate(pkgReq string) (string, importTargetState) {
	if pkgReq == "" || strings.HasPrefix(pkgReq, "#") || tspath.IsExternalModuleNameRelative(pkgReq) || modules.IsNodeBuiltin(pkgReq) || hasPOSIXBackslash(r.pkgDir, pkgReq) {
		return "", importTargetNotFound
	}
	packageName, _ := module.ParsePackageName(pkgReq)
	if packageName == "" {
		return "", importTargetNotFound
	}
	allowArbitrary := r.options != nil && (r.options.AllowArbitraryExtensions.IsTrue() || (r.sourceFile != nil && r.sourceFile.IsDeclarationFile))
	exactFile := ""
	if !r.tsOnly {
		exactFile, _ = resolveExactNodeModulesFile(r.p, r.pkgDir, pkgReq, r.options)
		if exactFile != "" && !allowArbitrary {
			return exactFile, importTargetResolved
		}
	}
	pkgAnchor := tspath.CombinePaths(r.pkgDir, "__rslint__.ts")
	isDeclTarget := tspath.FileExtensionIsOneOf(pkgReq, tspath.SupportedDeclarationExtensions)
	if r.hasSpecifier && r.options != nil && !isDeclTarget {
		resolver := noPathsResolver(r.p, r.options)
		if packageName == r.hostPkgName {
			cloned := r.options.Clone()
			cloned.Paths = nil
			cloned.PathsBasePath = ""
			cloned.RootDirs = nil
			cloned.TraceResolution = core.TSFalse
			resolver = module.NewResolver(
				resolutionHost{
					fs:               hideHostPackageFS{FS: r.p.FS(), hostPackageJSON: tspath.CombinePaths(r.pkgDir, "package.json")},
					currentDirectory: r.p.CurrentDirectory(),
				},
				cloned,
				"",
				"",
				nil,
			)
		}
		if resolved, _ := resolver.ResolveModuleName(pkgReq, pkgAnchor, r.mode, nil); resolved != nil && resolved.IsResolved() && !isDisallowedArbitraryExtension(r.options, r.sourceFile, resolved.Extension) {
			isArbitraryDecl := tspath.ExtensionIsTs(resolved.Extension) && !tspath.ExtensionIsOneOf(resolved.Extension, tspath.SupportedTSExtensionsFlat)
			if exactFile != "" && !isArbitraryDecl {
				return exactFile, importTargetResolved
			}
			return resolved.ResolvedFileName, importTargetResolved
		}
	}
	if exactFile != "" {
		return exactFile, importTargetResolved
	}
	if r.tsOnly && !isDeclTarget {
		return "", importTargetNotFound
	}
	result := typescriptNoSelfRefFallbackOptions.Resolve(r.p, pkgReq, pkgAnchor)
	if result.MissingExport() && !r.tsOnly {
		return "", importTargetResolved
	}
	if result.Error != "" || result.Path == "" {
		return "", importTargetNotFound
	}
	if r.options != nil && r.options.PreserveSymlinks.IsTrue() {
		return tspath.NormalizePath(result.Path), importTargetResolved
	}
	return resolveSymlinkPreservingCase(r.p, result.Path), importTargetResolved
}
