package utils

import (
	"encoding/json"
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

type packageExportsKey string

type resolvedPackageImportKey struct {
	pkgDir       string
	request      string
	mode         core.ResolutionMode
	hasSpecifier bool
	isDeclFile   bool
}

type resolvedPackageImport struct {
	path string
	ok   bool
}

type parsedPackageImports struct {
	entries *hujson.Object
	pkgType string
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
	options            *core.CompilerOptions
	pkgDir             string
	pkgType            string
	request            string
	matchedKey         string
	subpath            string
	isPattern          bool
	isDeclFile         bool
	conditions         []string
	compilerConditions []string
	versionedTypes     bool
	mode               core.ResolutionMode
	hasSpecifier       bool
}

// singlePackageImportFS replaces only the host package.json with a single
// synthetic `imports` entry (omitting `name` and `exports` so host
// self-references are disabled), allowing tsgo's real module.Resolver to
// evaluate compiler-only subtrees, output-to-source remapping, moduleSuffixes,
// and bare package targets natively without duplicating TypeScript semantics.
type singlePackageImportFS struct {
	vfs.FS
	pkgJSONPath string
	pkgJSONText string
}

func (f singlePackageImportFS) ReadFile(p string) (string, bool) {
	if tspath.ComparePaths(p, f.pkgJSONPath, tspath.ComparePathsOptions{UseCaseSensitiveFileNames: f.UseCaseSensitiveFileNames()}) == 0 {
		return f.pkgJSONText, true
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
		pkgType, _ := pkg.Field("type").(string)
		return &parsedPackageImports{entries: entries, pkgType: pkgType}
	})
	if parsed == nil {
		return "", nil
	}
	return pkg.Directory(), parsed
}

func matchImportKey(entries *hujson.Object, request string) (string, hujson.Value, string, bool, bool) {
	if request == "#" || request == "#/" {
		return "", hujson.Value{}, "", false, false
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
		return "", hujson.Value{}, "", false, false
	}
	return bestKey, bestVal, bestSub, bestPat, true
}

func hashImportConditions(options *core.CompilerOptions, mode core.ResolutionMode, hasSpecifier bool) (conditions, compilerConditions []string, versionedTypes bool) {
	if options == nil {
		return typescriptFallbackConditions, nil, false
	}
	var base []string
	if hasSpecifier {
		base = module.GetConditions(options, mode)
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
	return conditions, options.CustomConditions, slices.Contains(conditions, "types")
}

// resolvePackageImport evaluates package.json `imports` directly so fallback
// arrays preserve earlier non-TypeScript assets ahead of later JS targets,
// conditional arrays fall back on missing packages while rejecting empty arrays
// and broken exports, and compiler-only conditions plus TypeScript target
// lookups delegate directly to tsgo's module.Resolver.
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
	specifier := source.Specifier()
	hasSpecifier := specifier != nil && ast.IsStringLiteralLike(specifier)
	mode := core.ResolutionModeNone
	if hasSpecifier {
		mode = p.ResolutionMode(sourceFile, specifier)
	}
	isDeclFile := sourceFile != nil && sourceFile.IsDeclarationFile
	cached := program.Cached(p, resolvedPackageImportKey{
		pkgDir:       pkgDir,
		request:      request,
		mode:         mode,
		hasSpecifier: hasSpecifier,
		isDeclFile:   isDeclFile,
	}, func() resolvedPackageImport {
		matchedKey, entryVal, subpath, isPattern, ok := matchImportKey(parsed.entries, request)
		if !ok {
			return resolvedPackageImport{}
		}
		conditions, compilerConditions, versionedTypes := hashImportConditions(options, mode, hasSpecifier)
		state := hashImportState{
			p:                  p,
			options:            options,
			pkgDir:             pkgDir,
			pkgType:            parsed.pkgType,
			request:            request,
			matchedKey:         matchedKey,
			subpath:            subpath,
			isPattern:          isPattern,
			isDeclFile:         isDeclFile,
			conditions:         conditions,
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
			state.compilerConditions = nil
			state.versionedTypes = false
			resolved, outcome = state.eval(entryVal)
		}
		if outcome == importTargetResolved && resolved != "" {
			return resolvedPackageImport{path: resolved, ok: true}
		}
		return resolvedPackageImport{}
	})
	return cached.path, cached.ok
}

func (r *hashImportState) allowArbitraryExtensions() bool {
	return r.options != nil && (r.options.AllowArbitraryExtensions.IsTrue() || r.isDeclFile)
}

func (r *hashImportState) isDisallowedArbitraryExtension(ext string) bool {
	return !r.allowArbitraryExtensions() && tspath.ExtensionIsTs(ext) && !tspath.ExtensionIsOneOf(ext, tspath.SupportedTSExtensionsFlat)
}

func (r *hashImportState) resolveTSImportValue(request, key string, value hujson.Value) (string, string, bool) {
	if !r.hasSpecifier || r.options == nil {
		return "", "", false
	}
	keyJSON, err := json.Marshal(key)
	if err != nil {
		return "", "", false
	}
	clonedVal := value.Clone()
	clonedVal.Standardize()

	var buf strings.Builder
	buf.WriteByte('{')
	if r.pkgType != "" {
		if typeJSON, err := json.Marshal(r.pkgType); err == nil {
			buf.WriteString(`"type":`)
			buf.Write(typeJSON)
			buf.WriteByte(',')
		}
	}
	buf.WriteString(`"imports":{`)
	buf.Write(keyJSON)
	buf.WriteByte(':')
	buf.Write(clonedVal.Pack())
	buf.WriteString("}}")

	cloned := r.options.Clone()
	cloned.BaseUrl = "" //nolint:staticcheck // Package #imports targets never resolve through tsconfig baseUrl.
	cloned.Paths = nil
	cloned.PathsBasePath = ""
	cloned.RootDirs = nil
	cloned.TraceResolution = core.TSFalse
	resolver := module.NewResolver(
		resolutionHost{
			fs: singlePackageImportFS{
				FS:          r.p.FS(),
				pkgJSONPath: tspath.CombinePaths(r.pkgDir, "package.json"),
				pkgJSONText: buf.String(),
			},
			currentDirectory: r.p.CurrentDirectory(),
		},
		cloned,
		"",
		"",
		nil,
	)
	pkgAnchor := tspath.CombinePaths(r.pkgDir, "__rslint__.ts")
	resolved, _ := resolver.ResolveModuleName(request, pkgAnchor, r.mode, nil)
	if resolved == nil || !resolved.IsResolved() || r.isDisallowedArbitraryExtension(resolved.Extension) {
		return "", "", false
	}
	if !r.options.PreserveSymlinks.IsTrue() {
		return resolveSymlinkPreservingCase(r.p, resolved.ResolvedFileName), resolved.Extension, true
	}
	return resolved.ResolvedFileName, resolved.Extension, true
}

// preferJSXSibling aligns a tsgo-resolved `<stem>.ts` file with ESLint's `.jsx`
// extension alias order ([.tsx, .d.ts, .jsx]) without interfering with tsgo's
// resolution search, hoisting, condition branches, or moduleSuffixes priority.
func (r *hashImportState) preferJSXSibling(resolvedFile, ext string, isJSXTarget func() bool) string {
	if ext != tspath.ExtensionTs || !tspath.FileExtensionIs(resolvedFile, tspath.ExtensionTs) || tspath.FileExtensionIsOneOf(resolvedFile, tspath.SupportedDeclarationExtensions) {
		return resolvedFile
	}
	stem := tspath.RemoveExtension(resolvedFile, tspath.ExtensionTs)
	dtsSibling := stem + tspath.ExtensionDts
	jsxSibling := stem + tspath.ExtensionJsx
	hasDTS := r.p.FS().FileExists(dtsSibling)
	hasJSX := r.p.FS().FileExists(jsxSibling)
	if (!hasDTS && !hasJSX) || !isJSXTarget() {
		return resolvedFile
	}
	sibling := jsxSibling
	if hasDTS {
		sibling = dtsSibling
	}
	if r.options != nil && r.options.PreserveSymlinks.IsTrue() {
		return sibling
	}
	return resolveSymlinkPreservingCase(r.p, sibling)
}

func parsedPackageExports(p *program.Program, pkg *packagejson.Package) *hujson.Value {
	return program.Cached(p, packageExportsKey(pkg.Directory()), func() *hujson.Value {
		if pkg.Field("exports") == nil {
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
		var exportsVal *hujson.Value
		for _, member := range root.Members {
			if importMemberName(member) == "exports" {
				val := member.Value
				exportsVal = &val
			}
		}
		return exportsVal
	})
}

func matchExportKey(exports hujson.Value, subpath string) (hujson.Value, string, bool, bool) {
	obj, ok := exports.Value.(*hujson.Object)
	if !ok {
		if subpath == "." {
			return exports, "", false, true
		}
		return hujson.Value{}, "", false, false
	}
	hasDotKey := false
	for _, member := range obj.Members {
		if strings.HasPrefix(importMemberName(member), ".") {
			hasDotKey = true
			break
		}
	}
	if !hasDotKey {
		if subpath == "." {
			return exports, "", false, true
		}
		return hujson.Value{}, "", false, false
	}
	var (
		bestKey   string
		bestVal   hujson.Value
		bestSub   string
		bestPat   bool
		bestExact bool
	)
	for _, entry := range obj.Members {
		key := importMemberName(entry)
		if !strings.HasPrefix(key, ".") {
			continue
		}
		var sub string
		var exact, isPattern bool
		switch {
		case key == subpath && !strings.HasSuffix(subpath, "/") && !strings.Contains(subpath, "*"):
			exact = true
		case strings.Count(key, "*") == 1:
			pattern := core.TryParsePattern(key)
			if !pattern.IsValid() || !pattern.Matches(subpath) {
				continue
			}
			sub = pattern.MatchedText(subpath)
			isPattern = true
		case strings.HasSuffix(key, "/") && strings.HasPrefix(subpath, key):
			sub = subpath[len(key):]
		default:
			continue
		}
		if bestKey != "" && !exact && (bestExact || (key != bestKey && module.ComparePatternKeys(key, bestKey) >= 0)) {
			continue
		}
		bestKey, bestVal, bestSub, bestPat, bestExact = key, entry.Value, sub, isPattern, exact
	}
	if bestKey == "" {
		return hujson.Value{}, "", false, false
	}
	return bestVal, bestSub, bestPat, true
}

func (r *hashImportState) bareTargetIsJSX(pkgReq, resolvedFile string) bool {
	depPkg := packagejson.FindNearest(r.p, resolvedFile)
	if depPkg == nil || depPkg.Field("exports") == nil {
		return tspath.FileExtensionIs(pkgReq, tspath.ExtensionJsx)
	}
	exportsVal := parsedPackageExports(r.p, depPkg)
	if exportsVal == nil {
		return false
	}
	_, rest := module.ParsePackageName(pkgReq)
	subpath := "."
	if rest != "" {
		subpath = "./" + rest
	}
	entryVal, sub, isPattern, ok := matchExportKey(*exportsVal, subpath)
	if !ok {
		return false
	}
	tsConditions := module.GetConditions(r.options, r.mode)
	versionedTypes := slices.Contains(tsConditions, "types")
	resolvedBase := tspath.RemoveExtension(resolvedFile, tspath.ExtensionTs)
	compareOpts := tspath.ComparePathsOptions{UseCaseSensitiveFileNames: r.p.FS().UseCaseSensitiveFileNames()}
	matchesResolvedStem := func(targetBase string) bool {
		if tspath.ComparePaths(resolvedBase, targetBase, compareOpts) == 0 {
			return true
		}
		if r.options != nil {
			for _, suffix := range r.options.ModuleSuffixes {
				if tspath.ComparePaths(resolvedBase, targetBase+suffix, compareOpts) == 0 {
					return true
				}
			}
		}
		return false
	}
	var walk func(hujson.Value) (bool, bool)
	walk = func(val hujson.Value) (bool, bool) {
		switch v := val.Value.(type) {
		case hujson.Literal:
			if v.Kind() != '"' {
				return false, false
			}
			target := v.String()
			if !strings.HasPrefix(target, "./") {
				return false, false
			}
			substituted := target + sub
			if isPattern {
				substituted = strings.ReplaceAll(target, "*", sub)
			}
			// Explicit .tsx/.mts/.cts/.d.* targets cannot resolve to a .ts file.
			if tspath.FileExtensionIsOneOf(substituted, tspath.SupportedDeclarationExtensions) ||
				(tspath.FileExtensionIsOneOf(substituted, tspath.SupportedTSImplementationExtensions) && !tspath.FileExtensionIs(substituted, tspath.ExtensionTs)) {
				return false, false
			}
			targetAbs := tspath.ResolvePath(depPkg.Directory(), substituted)
			targetBase := tspath.RemoveExtension(targetAbs, tspath.TryGetExtensionFromPath(targetAbs))
			if matchesResolvedStem(targetBase) {
				return tspath.FileExtensionIs(substituted, tspath.ExtensionJsx), true
			}
			return false, false
		case *hujson.Object:
			for _, member := range v.Members {
				cond := importMemberName(member)
				if cond != "default" && !slices.Contains(tsConditions, cond) && (!versionedTypes || !module.IsApplicableVersionedTypesKey(cond)) {
					continue
				}
				if isJSX, matched := walk(member.Value); matched {
					return isJSX, true
				}
			}
		case *hujson.Array:
			for _, elem := range v.Elements {
				if isJSX, matched := walk(elem); matched {
					return isJSX, true
				}
			}
		}
		return false, false
	}
	isJSX, _ := walk(entryVal)
	return isJSX
}

func (r *hashImportState) eval(value hujson.Value) (string, importTargetState) {
	switch v := value.Value.(type) {
	case hujson.Literal:
		if v.Kind() != '"' {
			return "", importTargetNull
		}
		return r.evalString(v.String())
	case *hujson.Object:
		for _, member := range v.Members {
			cond := importMemberName(member)
			runtimeMatch := cond == "default" || slices.Contains(r.conditions, cond)
			compilerMatch := !runtimeMatch && (slices.Contains(r.compilerConditions, cond) || (r.versionedTypes && module.IsApplicableVersionedTypesKey(cond)))
			if !runtimeMatch && !compilerMatch {
				continue
			}
			if compilerMatch {
				// Compiler-only conditions (types@ and tsconfig customConditions)
				// are inactive in Node and ESLint; delegate the entire subtree
				// to tsgo and fall through to later conditions when unresolved.
				if resolved, _, ok := r.resolveTSImportValue(r.request, r.matchedKey, member.Value); ok {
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
			case importTargetNull, importTargetNotFound:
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
		return r.resolveRelativeTarget(relTarget), importTargetResolved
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
	pkgAnchor := tspath.CombinePaths(r.pkgDir, "__rslint__.ts")
	preferTS := r.options != nil && (len(r.options.ModuleSuffixes) > 0 || r.options.OutDir != "" || r.options.DeclarationDir != "" || r.allowArbitraryExtensions())
	isJSXTarget := func() bool { return tspath.FileExtensionIs(relTarget, tspath.ExtensionJsx) }
	if preferTS {
		if found, ext, ok := r.resolveTSImportValue("#__rslint__", "#__rslint__", hujson.Value{Value: hujson.String(relTarget)}); ok {
			return r.preferJSXSibling(found, ext, isJSXTarget)
		}
	}
	if found, ok := resolveFallback(r.p, pkgAnchor, relTarget); ok {
		return found
	}
	if !preferTS {
		if found, ext, ok := r.resolveTSImportValue("#__rslint__", "#__rslint__", hujson.Value{Value: hujson.String(relTarget)}); ok {
			return r.preferJSXSibling(found, ext, isJSXTarget)
		}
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
	allowArbitrary := r.allowArbitraryExtensions()
	exactFile, _ := resolveExactNodeModulesFile(r.p, r.pkgDir, pkgReq, r.options)
	if exactFile != "" && !allowArbitrary {
		return exactFile, importTargetResolved
	}
	isDeclTarget := tspath.FileExtensionIsOneOf(pkgReq, tspath.SupportedDeclarationExtensions)
	if resolvedFile, ext, ok := r.resolveTSImportValue("#__rslint__", "#__rslint__", hujson.Value{Value: hujson.String(pkgReq)}); ok && (!isDeclTarget || tspath.FileExtensionIsOneOf(resolvedFile, tspath.SupportedDeclarationExtensions)) {
		isArbitraryDecl := tspath.ExtensionIsTs(ext) && !tspath.ExtensionIsOneOf(ext, tspath.SupportedTSExtensionsFlat)
		if exactFile != "" && !isArbitraryDecl {
			return exactFile, importTargetResolved
		}
		return r.preferJSXSibling(resolvedFile, ext, func() bool {
			return r.bareTargetIsJSX(pkgReq, resolvedFile)
		}), importTargetResolved
	}
	if exactFile != "" {
		return exactFile, importTargetResolved
	}
	pkgAnchor := tspath.CombinePaths(r.pkgDir, "__rslint__.ts")
	result := typescriptNoSelfRefFallbackOptions.Resolve(r.p, pkgReq, pkgAnchor)
	if result.MissingExport() {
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
