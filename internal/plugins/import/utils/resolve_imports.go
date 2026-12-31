package utils

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/diagnostics"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/tailscale/hujson"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/moduleresolver"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
	"github.com/web-infra-dev/rslint/internal/utils/packagejson"
)

type packageImportsKey string

type resolvedPackageImportKey struct {
	configPath   string
	pkgDir       string
	tsPkgDir     string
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
	fsys               vfs.FS
	redirect           module.ResolvedProjectReference
	options            *core.CompilerOptions
	pkgDir             string
	tsPkgDir           string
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

type packageHasExportsKey string

// singlePackageImportFS replaces only the host package.json with a single
// synthetic `imports` entry (omitting `name` and `exports` so host
// self-references are disabled), allowing tsgo's real module.Resolver to
// evaluate compiler-only subtrees, output-to-source remapping, moduleSuffixes,
// and bare package targets natively without duplicating TypeScript semantics.
type singlePackageImportFS struct {
	vfs.FS
	p                  *program.Program
	useProgramPkgCache bool
	pkgJSONPath        string
	pkgJSONText        string
	probedTSX          []string
}

func (f *singlePackageImportFS) ReadFile(p tspath.RootedFilePath) (string, bool) {
	if tspath.ComparePaths(p.AsString(), f.pkgJSONPath, f.CaseSensitivity()) == 0 {
		return f.pkgJSONText, true
	}
	if f.useProgramPkgCache && tspath.GetBaseFileName(p.AsString()) == "package.json" {
		return packagejson.ReadText(f.p, tspath.GetDirectoryPath(p.AsString()))
	}
	return f.FS.ReadFile(p)
}

func (f *singlePackageImportFS) FileExists(p tspath.RootedFilePath) bool {
	if tspath.FileExtensionIs(p.AsString(), tspath.ExtensionTsx) {
		f.probedTSX = append(f.probedTSX, p.AsString())
	}
	return f.FS.FileExists(p)
}

func (f *singlePackageImportFS) probedTSXForStem(stem string) bool {
	if len(f.probedTSX) == 0 {
		return false
	}
	target := stem + tspath.ExtensionTsx
	cs := f.CaseSensitivity()
	for _, p := range f.probedTSX {
		if tspath.ComparePaths(p, target, cs) == 0 {
			return true
		}
	}
	return false
}

func importMemberName(member hujson.ObjectMember) string {
	lit, ok := member.Name.Value.(hujson.Literal)
	if !ok {
		return ""
	}
	return lit.String()
}

func parsePackageImportsJSON(text string) *parsedPackageImports {
	var decoded map[string]any
	if json.Unmarshal([]byte(text), &decoded) != nil || decoded == nil || decoded["imports"] == nil {
		return nil
	}
	doc, err := hujson.Parse([]byte(text))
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
	pkgType, _ := decoded["type"].(string)
	return &parsedPackageImports{entries: entries, pkgType: pkgType}
}

func nearestPackageImports(ctx rule.RuleContext, p *program.Program, fsys vfs.FS, fileName string, options *core.CompilerOptions) (string, string, *parsedPackageImports) {
	activeFS := resolveFS(p, fsys)
	containing := fileName
	if options != nil && !options.PreserveSymlinks.IsTrue() {
		containing = tsContainingFileWithFS(ctx, p, fsys, options, fileName)
	}
	var pkgDir string
	var parsed *parsedPackageImports
	if fsys == nil {
		pkg := packagejson.FindNearest(p, containing)
		if pkg == nil {
			return "", "", nil
		}
		pkgDir = pkg.Directory()
		parsed = program.CachedByFS(p, packageImportsKey(pkgDir), func() *parsedPackageImports {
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
	} else {
		var pkgText string
		pkgDir, _ = tspath.ForEachAncestorDirectory(tspath.GetDirectoryPath(containing), func(dir string) (string, bool) {
			pkgFile, ok := tspath.TryRootedFilePathFromAbsolute(tspath.CombinePaths(dir, "package.json"))
			if !ok {
				return "", false
			}
			text, exists := activeFS.ReadFile(pkgFile)
			if !exists {
				return "", false
			}
			pkgText = text
			return dir, true
		})
		if pkgDir == "" {
			return "", "", nil
		}
		parsed = parsePackageImportsJSON(pkgText)
	}
	if parsed == nil {
		return "", "", nil
	}
	// Preserve the logical package directory for TypeScript's resolver when the
	// project root sits behind a symlink (such as macOS /var/folders or /tmp):
	// tsgo compiles ContentMapperFileMatcher and ProjectReferenceSources against
	// the logical tsconfig path, so anchoring resolveTSImportValue at realpath
	// would miss scoped contentMappers outside /node_modules/.
	tsPkgDir := pkgDir
	cs := activeFS.CaseSensitivity()
	if options != nil && !options.PreserveSymlinks.IsTrue() && tspath.ComparePaths(containing, fileName, cs) != 0 {
		if logicalDir, _ := tspath.ForEachAncestorDirectory(tspath.GetDirectoryPath(fileName), func(dir string) (string, bool) {
			pkgFile, ok := tspath.TryRootedFilePathFromAbsolute(tspath.CombinePaths(dir, "package.json"))
			if !ok || !activeFS.FileExists(pkgFile) {
				return "", false
			}
			return dir, true
		}); logicalDir != "" {
			if tspath.ComparePaths(resolveSymlinkPreservingCaseWithFS(p, activeFS, logicalDir), pkgDir, cs) == 0 {
				tsPkgDir = logicalDir
			}
		}
	}
	return pkgDir, tsPkgDir, parsed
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
	ctx rule.RuleContext,
	p *program.Program,
	fsys vfs.FS,
	sourceFile *ast.SourceFile,
	redirect module.ResolvedProjectReference,
	options *core.CompilerOptions,
	fileName, request string,
	source modules.Source,
) (string, bool) {
	pkgDir, tsPkgDir, parsed := nearestPackageImports(ctx, p, fsys, fileName, options)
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
	evaluate := func() resolvedPackageImport {
		matchedKey, entryVal, subpath, isPattern, ok := matchImportKey(parsed.entries, request)
		if !ok {
			return resolvedPackageImport{}
		}
		conditions, compilerConditions, versionedTypes := hashImportConditions(options, mode, hasSpecifier)
		state := hashImportState{
			p:                  p,
			fsys:               fsys,
			redirect:           redirect,
			options:            options,
			pkgDir:             pkgDir,
			tsPkgDir:           tsPkgDir,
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
	}
	if fsys != nil {
		result := evaluate()
		return result.path, result.ok
	}
	cached := program.Cached(p, resolvedPackageImportKey{
		configPath:   effectiveConfigPath(redirect, options),
		pkgDir:       pkgDir,
		tsPkgDir:     tsPkgDir,
		request:      request,
		mode:         mode,
		hasSpecifier: hasSpecifier,
		isDeclFile:   isDeclFile,
	}, evaluate)
	return cached.path, cached.ok
}

func (r *hashImportState) allowArbitraryExtensions() bool {
	return r.options != nil && (r.options.AllowArbitraryExtensions.IsTrue() || r.isDeclFile)
}

func (r *hashImportState) isDisallowedArbitraryExtension(ext string) bool {
	return !r.allowArbitraryExtensions() && tspath.ExtensionIsTs(ext) && !tspath.ExtensionIsOneOf(ext, tspath.SupportedTSExtensionsFlat)
}

func (r *hashImportState) resolveTSImportValue(anchorDir, request, key string, value hujson.Value, alignJSX bool) (string, string, bool) {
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
	tsFS := tsResolutionFS(r.p, r.fsys)
	if anchorDir == "" {
		anchorDir = r.pkgDir
	}
	importFS := &singlePackageImportFS{
		FS:                 tsFS,
		p:                  r.p,
		useProgramPkgCache: r.fsys == nil,
		pkgJSONPath:        tspath.CombinePaths(anchorDir, "package.json"),
		pkgJSONText:        buf.String(),
	}
	host := resolutionHost{
		fs:               importFS,
		currentDirectory: rootedDirectoryPath(r.p.CurrentDirectory()),
	}
	resolver := module.NewResolver(module.ResolverOptions{
		Host:            host,
		CompilerOptions: cloned,
		ContentMappers:  r.p.ContentMapperResolutionFor(r.redirect),
	})
	pkgAnchor, ok := tspath.TryRootedFilePathFromAbsolute(tspath.CombinePaths(anchorDir, "__rslint__.ts"))
	if !ok {
		return "", "", false
	}
	resolved, _, _ := resolver.ResolveModuleName(request, pkgAnchor, r.mode, nil)
	if resolved == nil || !resolved.IsResolved() || r.isDisallowedArbitraryExtension(resolved.Extension) {
		return "", "", false
	}
	logicalPath := resolved.OriginalPath.AsString()
	if logicalPath == "" {
		logicalPath = resolved.ResolvedFileName.AsString()
	}
	if alignJSX && len(importFS.probedTSX) > 0 && resolved.Extension == tspath.ExtensionTs && tspath.FileExtensionIs(logicalPath, tspath.ExtensionTs) && !tspath.FileExtensionIsOneOf(logicalPath, tspath.SupportedDeclarationExtensions) {
		stem := tspath.RemoveExtension(logicalPath, tspath.ExtensionTs)
		if importFS.probedTSXForStem(stem) {
			dtsSibling := stem + tspath.ExtensionDts
			jsxSibling := stem + tspath.ExtensionJsx
			hasDTS := false
			if rooted, ok := tspath.TryRootedFilePathFromAbsolute(dtsSibling); ok {
				hasDTS = tsFS.FileExists(rooted)
			}
			hasJSX := false
			if rooted, ok := tspath.TryRootedFilePathFromAbsolute(jsxSibling); ok {
				hasJSX = tsFS.FileExists(rooted)
			}
			if hasDTS || hasJSX {
				cloned.TraceResolution = core.TSTrue
				_, traces, _ := resolver.ResolveModuleName(request, pkgAnchor, r.mode, nil)
				if resolvedFromJSXTarget(traces, logicalPath, r.options.ModuleSuffixes, tsFS.CaseSensitivity()) {
					sibling := jsxSibling
					ext := tspath.ExtensionJsx
					if hasDTS {
						sibling = dtsSibling
						ext = tspath.ExtensionDts
					}
					if !r.options.PreserveSymlinks.IsTrue() {
						return resolveSymlinkPreservingCaseWithFS(r.p, tsFS, sibling), ext, true
					}
					return sibling, ext, true
				}
			}
		}
	}
	resolvedFileName := resolved.ResolvedFileName.AsString()
	if !r.options.PreserveSymlinks.IsTrue() {
		return resolveSymlinkPreservingCaseWithFS(r.p, tsFS, resolvedFileName), resolved.Extension, true
	}
	return resolvedFileName, resolved.Extension, true
}

func traceArgPath(arg any) string {
	switch v := arg.(type) {
	case string:
		return v
	case tspath.RootedFilePath:
		return v.AsString()
	case tspath.RootedPath:
		return v.AsString()
	case tspath.RootedDirectoryPath:
		return v.AsString()
	case fmt.Stringer:
		return v.String()
	}
	return ""
}

// resolvedFromJSXTarget reports whether tsgo resolved logicalPath by stripping
// a `.jsx` extension from that same file stem (covering direct paths, package
// exports, main, and typesVersions while excluding directory index lookups and
// appended extensions such as `view.jsx.ts`).
func resolvedFromJSXTarget(traces []module.DiagAndArgs, logicalPath string, moduleSuffixes []string, cs tspath.CaseSensitivity) bool {
	resolvedStem := tspath.RemoveExtension(logicalPath, tspath.ExtensionTs)
	matchesStem := func(strippedStem string) bool {
		if tspath.ComparePaths(resolvedStem, strippedStem, cs) == 0 {
			return true
		}
		for _, suffix := range moduleSuffixes {
			if suffix != "" && tspath.ComparePaths(resolvedStem, strippedStem+suffix, cs) == 0 {
				return true
			}
		}
		return false
	}
	var strippedExt, strippedStem string
	for _, entry := range traces {
		switch entry.Message {
		case diagnostics.File_name_0_has_a_1_extension_stripping_it:
			if len(entry.Args) >= 2 {
				candidate := traceArgPath(entry.Args[0])
				strippedExt, _ = entry.Args[1].(string)
				if strippedExt != "" && len(candidate) >= len(strippedExt) {
					strippedStem = tspath.RemoveExtension(candidate, strippedExt)
				} else {
					strippedExt, strippedStem = "", ""
				}
			}
		case diagnostics.File_0_does_not_exist:
			// Still probing extensions for the same stripped candidate.
		case diagnostics.File_0_exists_use_it_as_a_name_resolution_result:
			if len(entry.Args) >= 1 {
				if file := traceArgPath(entry.Args[0]); tspath.ComparePaths(file, logicalPath, cs) == 0 {
					return strippedExt == tspath.ExtensionJsx && matchesStem(strippedStem)
				}
			}
			strippedExt, strippedStem = "", ""
		default:
			strippedExt, strippedStem = "", ""
		}
	}
	return false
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
				if resolved, _, ok := r.resolveTSImportValue(r.tsPkgDir, r.request, r.matchedKey, member.Value, false); ok {
					return resolved, importTargetResolved
				}
				if r.tsPkgDir != r.pkgDir {
					if bareOnly, _, hasBare := pruneNonBareImportTargets(member.Value, r.isPattern, r.subpath); hasBare {
						if resolved, _, ok := r.resolveTSImportValue(r.pkgDir, r.request, r.matchedKey, bareOnly, false); ok {
							return resolved, importTargetResolved
						}
					}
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

// escapesNodeModules reports whether a bare package specifier traverses above
// its node_modules directory (e.g. "dep/../../assets/site.toml" or
// "dep/../../../node_modules/site.toml"). When true, tsgo resolves the escaped
// path outside the starting node_modules directory against the anchor's logical
// path rather than dereferencing a package symlink inside node_modules.
func escapesNodeModules(specifier string) bool {
	normalized := tspath.NormalizeSlashes(specifier)
	if tspath.GetRootLength(normalized) != 0 {
		return true
	}
	depth := 0
	for part := range strings.SplitSeq(normalized, "/") {
		switch part {
		case "", ".":
		case "..":
			depth--
			if depth < 0 {
				return true
			}
		default:
			depth++
		}
	}
	return depth <= 0
}

// pruneNonBareImportTargets strips relative and rooted path targets from a
// package.json `imports` value while retaining bare package targets and
// explicit `null` exclusions. When retrying a compiler-only condition branch
// from the physical package directory (to find hoisted node_modules under a
// symlinked package's real parent), relative targets must stay anchored to the
// logical directory so they cannot bypass scoped contentMapper include patterns.
func pruneNonBareImportTargets(value hujson.Value, isPattern bool, subpath string) (hujson.Value, bool, bool) {
	switch v := value.Value.(type) {
	case hujson.Literal:
		switch v.Kind() {
		case '"':
			target := v.String()
			if target == "" ||
				(!isPattern && subpath != "" && !strings.HasSuffix(target, "/")) ||
				strings.HasPrefix(target, "./") ||
				strings.HasPrefix(target, "../") ||
				strings.HasPrefix(target, "/") ||
				strings.HasPrefix(target, `\`) ||
				tspath.IsRootedDiskPath(target) {
				return hujson.Value{}, false, false
			}
			combined := target + subpath
			if isPattern {
				combined = strings.ReplaceAll(target, "*", subpath)
			}
			if combined == "" || strings.HasPrefix(combined, "#") || tspath.IsExternalModuleNameRelative(combined) || escapesNodeModules(combined) {
				return hujson.Value{}, false, false
			}
			return hujson.Value{Value: v}, true, true
		case 'n':
			return hujson.Value{Value: v}, true, false
		default:
			return hujson.Value{}, false, false
		}
	case *hujson.Array:
		if len(v.Elements) == 0 {
			return hujson.Value{}, false, false
		}
		kept := make([]hujson.Value, 0, len(v.Elements))
		anyBare := false
		for _, elem := range v.Elements {
			pruned, keep, hasBare := pruneNonBareImportTargets(elem, isPattern, subpath)
			if keep || hasBare {
				kept = append(kept, pruned)
				if hasBare {
					anyBare = true
				}
			}
		}
		if len(kept) == 0 {
			return hujson.Value{}, false, false
		}
		return hujson.Value{Value: &hujson.Array{Elements: kept}}, true, anyBare
	case *hujson.Object:
		// Deduplicate condition keys before pruning so a later duplicate key
		// overwrites earlier entries (matching tsgo's OrderedMap.Set) and cannot
		// resurrect shadowed bare targets or null exclusions.
		effective := make([]hujson.ObjectMember, 0, len(v.Members))
		keyIndex := make(map[string]int, len(v.Members))
		for _, member := range v.Members {
			name := importMemberName(member)
			if idx, dup := keyIndex[name]; dup {
				effective[idx].Value = member.Value
			} else {
				keyIndex[name] = len(effective)
				effective = append(effective, member)
			}
		}
		kept := make([]hujson.ObjectMember, 0, len(effective))
		anyBare := false
		for _, member := range effective {
			pruned, keep, hasBare := pruneNonBareImportTargets(member.Value, isPattern, subpath)
			if keep || hasBare {
				kept = append(kept, hujson.ObjectMember{
					Name:  hujson.Value{Value: member.Name.Value},
					Value: pruned,
				})
				if hasBare {
					anyBare = true
				}
			}
		}
		if len(kept) == 0 {
			return hujson.Value{}, false, false
		}
		return hujson.Value{Value: &hujson.Object{Members: kept}}, true, anyBare
	default:
		return hujson.Value{}, false, false
	}
}

func hasInvalidRelativeSegments(target string) bool {
	parts := tspath.GetPathComponents(target)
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
		subpathParts := tspath.GetPathComponents(stripFragment(stripQuery(r.subpath)))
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
	alignJSX := tspath.FileExtensionIs(relTarget, tspath.ExtensionJsx)
	if preferTS {
		if found, _, ok := r.resolveTSImportValue(r.tsPkgDir, "#__rslint__", "#__rslint__", hujson.Value{Value: hujson.String(relTarget)}, alignJSX); ok {
			return found
		}
	}
	if found, ok := resolveFallbackWithFS(r.p, r.fsys, r.options, pkgAnchor, relTarget); ok {
		return found
	}
	if !preferTS {
		if found, _, ok := r.resolveTSImportValue(r.tsPkgDir, "#__rslint__", "#__rslint__", hujson.Value{Value: hujson.String(relTarget)}, alignJSX); ok {
			return found
		}
	}
	return ""
}

func hasTruthyExports(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0
	case json.Number:
		f, _ := v.Float64()
		return f != 0
	default:
		return true
	}
}

func packageTextHasExports(text string) bool {
	if !strings.Contains(text, "exports") && !strings.Contains(text, `\u`) {
		return false
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &raw) != nil {
		return false
	}
	exportsRaw := bytes.TrimSpace(raw["exports"])
	if len(exportsRaw) == 0 {
		return false
	}
	if exportsRaw[0] == '{' || exportsRaw[0] == '[' {
		return true
	}
	dec := json.NewDecoder(bytes.NewReader(exportsRaw))
	dec.UseNumber()
	var exports any
	if dec.Decode(&exports) != nil {
		return false
	}
	return hasTruthyExports(exports)
}

func packageHasExports(p *program.Program, pkgRoot string) bool {
	pkgRoot = strings.Clone(tspath.ResolvePath(p.CurrentDirectory(), pkgRoot))
	return program.CachedByFS(p, packageHasExportsKey(pkgRoot), func() bool {
		pkg, decoded, text, ok := packagejson.ReadOrText(p, pkgRoot)
		if decoded && pkg != nil {
			return hasTruthyExports(pkg.Field("exports"))
		}
		if !ok {
			return false
		}
		return packageTextHasExports(text)
	})
}

func packageHasExportsWithFS(p *program.Program, fsys vfs.FS, pkgRoot string) bool {
	if fsys == nil {
		return packageHasExports(p, pkgRoot)
	}
	pkgFile, ok := tspath.TryRootedFilePathFromAbsolute(tspath.CombinePaths(pkgRoot, "package.json"))
	if !ok {
		return false
	}
	text, exists := fsys.ReadFile(pkgFile)
	if !exists {
		return false
	}
	return packageTextHasExports(text)
}

func resolveExactNodeModulesFile(p *program.Program, fsys vfs.FS, pkgDir, pkgReq string, options *core.CompilerOptions) (string, bool) {
	packageName, rest := module.ParsePackageName(pkgReq)
	if packageName == "" || rest == "" ||
		tspath.FileExtensionIsOneOf(pkgReq, tspath.SupportedTSExtensionsWithJsonFlat) ||
		tspath.FileExtensionIsOneOf(pkgReq, tspath.SupportedJSExtensionsFlat) {
		return "", false
	}
	activeFS := resolveFS(p, fsys)
	cs := activeFS.CaseSensitivity()
	found, _ := tspath.ForEachAncestorDirectory(pkgDir, func(dir string) (string, bool) {
		if tspath.GetBaseFileName(dir) == "node_modules" {
			return "", false
		}
		pkgRoot := tspath.NormalizePath(tspath.CombinePaths(dir, "node_modules", packageName))
		rootedPkgRoot, ok := tspath.TryRootedPathFromAbsolute(pkgRoot)
		if !ok || !activeFS.DirectoryExists(tspath.RootedDirectoryPath(rootedPkgRoot)) {
			return "", false
		}
		if packageHasExportsWithFS(p, fsys, pkgRoot) {
			return "", true
		}
		candidate := tspath.NormalizePath(tspath.CombinePaths(dir, "node_modules", pkgReq))
		if !tspath.ContainsPath(pkgRoot, candidate, cs) {
			return "", true
		}
		if rootedCandidate, ok := tspath.TryRootedFilePathFromAbsolute(candidate); ok && activeFS.FileExists(rootedCandidate) {
			if options != nil && options.PreserveSymlinks.IsTrue() {
				return candidate, true
			}
			return resolveSymlinkPreservingCaseWithFS(p, activeFS, candidate), true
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
	exactFile, _ := resolveExactNodeModulesFile(r.p, r.fsys, r.pkgDir, pkgReq, r.options)
	if exactFile != "" && !allowArbitrary {
		return exactFile, importTargetResolved
	}
	isDeclTarget := tspath.FileExtensionIsOneOf(pkgReq, tspath.SupportedDeclarationExtensions)
	bareAnchor := r.pkgDir
	if r.tsPkgDir != r.pkgDir && escapesNodeModules(pkgReq) {
		bareAnchor = r.tsPkgDir
	}
	if resolvedFile, ext, ok := r.resolveTSImportValue(bareAnchor, "#__rslint__", "#__rslint__", hujson.Value{Value: hujson.String(pkgReq)}, true); ok && (!isDeclTarget || tspath.FileExtensionIsOneOf(resolvedFile, tspath.SupportedDeclarationExtensions)) {
		isArbitraryDecl := tspath.ExtensionIsTs(ext) && !tspath.ExtensionIsOneOf(ext, tspath.SupportedTSExtensionsFlat)
		if exactFile != "" && !isArbitraryDecl {
			return exactFile, importTargetResolved
		}
		return resolvedFile, importTargetResolved
	}
	if exactFile != "" {
		return exactFile, importTargetResolved
	}
	pkgAnchor := tspath.CombinePaths(r.pkgDir, "__rslint__.ts")
	var result moduleresolver.Result
	if r.fsys == nil {
		result = typescriptNoSelfRefFallbackOptions.Resolve(r.p, pkgReq, pkgAnchor)
	} else {
		result = typescriptNoSelfRefFallbackOptions.ResolveWithFS(r.p, r.fsys, pkgReq, pkgAnchor)
	}
	if result.MissingExport() {
		return "", importTargetResolved
	}
	if result.Error != "" || result.Path == "" {
		return "", importTargetNotFound
	}
	if r.options != nil && r.options.PreserveSymlinks.IsTrue() {
		return tspath.NormalizePath(result.Path), importTargetResolved
	}
	return resolveSymlinkPreservingCaseWithFS(r.p, resolveFS(r.p, r.fsys), result.Path), importTargetResolved
}
