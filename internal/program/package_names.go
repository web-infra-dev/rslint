package program

import (
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/packagejson"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

func packageNamesFromResolutions(
	getSourceFile func(string) *ast.SourceFile,
	moduleResolutions map[tspath.PathKey]module.ModeAwareCache[*module.ResolvedModule],
	typeResolutions map[tspath.PathKey]module.ModeAwareCache[*module.ResolvedTypeReferenceDirective],
	resolveModulePackageID func(tspath.PathKey, module.ModeAwareCacheKey, *module.ResolvedModule) module.PackageId,
	resolveTypePackageID func(tspath.PathKey, module.ModeAwareCacheKey, *module.ResolvedTypeReferenceDirective) module.PackageId,
) map[tspath.PathKey][]string {
	names := make(map[tspath.PathKey][]string)
	add := func(fileName string, packageID module.PackageId) {
		if packageID.Name == "" {
			return
		}
		file := getSourceFile(fileName)
		if file == nil {
			return
		}
		name := packageID.PackageName()
		if !slices.Contains(names[file.PathKey()], name) {
			names[file.PathKey()] = append(names[file.PathKey()], name)
		}
	}
	for containingPath, resolutions := range moduleResolutions {
		for key, resolution := range resolutions {
			if resolution != nil {
				pkgID := resolution.PackageId
				if resolveModulePackageID != nil {
					pkgID = resolveModulePackageID(containingPath, key, resolution)
				}
				add(resolution.ResolvedFileName.AsString(), pkgID)
			}
		}
	}
	for containingPath, resolutions := range typeResolutions {
		for key, resolution := range resolutions {
			if resolution != nil {
				pkgID := resolution.PackageId
				if resolveTypePackageID != nil {
					pkgID = resolveTypePackageID(containingPath, key, resolution)
				}
				add(resolution.ResolvedFileName.AsString(), pkgID)
			}
		}
	}
	return names
}

// packageIDLookup recovers PackageId for resolutions where tsgo's
// loadNodeModuleFromDirectory omits it (@types/*, custom typeRoots directory
// packages, and relative/paths directory packages), using only the
// compiler Program's frozen in-memory package.json cache (zero FS I/O).
type packageIDLookup struct {
	raw             *compiler.Program
	currDir         tspath.RootedDirectoryPath
	caseSensitivity tspath.CaseSensitivity
	pkgLoaded       bool
	pkgByPath       map[tspath.PathKey]*packagejson.InfoCacheEntry
	parsedPaths     map[*core.CompilerOptions]*module.ParsedPatterns
}

func newPackageIDLookup(raw *compiler.Program, currDir tspath.RootedDirectoryPath, caseSensitivity tspath.CaseSensitivity) *packageIDLookup {
	return &packageIDLookup{
		raw:             raw,
		currDir:         currDir,
		caseSensitivity: caseSensitivity,
	}
}

func rootedDir(dir string) tspath.RootedDirectoryPath {
	if rooted, ok := tspath.TryRootedPathFromAbsolute(dir); ok {
		return tspath.RootedDirectoryPathFromPath(rooted)
	}
	return ""
}

func (l *packageIDLookup) toPath(fileName string) tspath.PathKey {
	abs := tspath.GetNormalizedAbsolutePath(fileName, l.currDir)
	if rooted, ok := tspath.TryRootedPathFromAbsolute(abs); ok {
		return l.caseSensitivity.PathKey(rooted)
	}
	return tspath.PathKey(l.caseSensitivity.Canonicalize(abs))
}

func (l *packageIDLookup) load() {
	if l.pkgLoaded {
		return
	}
	l.pkgLoaded = true
	l.pkgByPath = make(map[tspath.PathKey]*packagejson.InfoCacheEntry)
	l.raw.PackageJsonCacheEntries(func(key tspath.PathKey, entry *packagejson.InfoCacheEntry) bool {
		if entry != nil && entry.Exists() {
			l.pkgByPath[key] = entry
		}
		return true
	})
}

func (l *packageIDLookup) patternsFor(opts *core.CompilerOptions) *module.ParsedPatterns {
	if l.parsedPaths == nil {
		l.parsedPaths = make(map[*core.CompilerOptions]*module.ParsedPatterns)
	}
	if cached, ok := l.parsedPaths[opts]; ok {
		return cached
	}
	parsed := module.TryParsePatterns(opts.Paths)
	l.parsedPaths[opts] = parsed
	return parsed
}

func resolvedTargetPath(resolvedFileName, originalPath tspath.RootedFilePath) string {
	if originalPath != "" {
		return originalPath.AsString()
	}
	return resolvedFileName.AsString()
}

func candidateFromTypeRoot(typeRoot tspath.RootedDirectoryPath, name string, currDir tspath.RootedDirectoryPath) string {
	normRoot := tspath.GetNormalizedAbsolutePath(typeRoot.AsString(), currDir)
	nameForLookup := name
	if strings.HasSuffix(normRoot, "/node_modules/@types") || strings.HasSuffix(normRoot, "/node_modules/@types/") {
		nameForLookup = module.MangleScopedPackageName(name)
	}
	return tspath.RemoveTrailingDirectorySeparator(tspath.CombinePaths(normRoot, nameForLookup))
}

func packageIDFromEntry(
	normTarget string,
	pkgDir string,
	entry *packagejson.InfoCacheEntry,
	cs tspath.CaseSensitivity,
) module.PackageId {
	if entry == nil || !entry.Exists() {
		return module.PackageId{}
	}
	name, okName := entry.Contents.Name.GetValue()
	version, okVer := entry.Contents.Version.GetValue()
	if !okName || !okVer || name == "" {
		return module.PackageId{}
	}
	var subModuleName string
	if targetPath, ok := tspath.TryRootedPathFromAbsolute(normTarget); ok {
		if dirPath, ok := tspath.TryRootedPathFromAbsolute(pkgDir); ok {
			if relative, ok := cs.RelativePathWithinDirectory(tspath.RootedDirectoryPathFromPath(dirPath), targetPath); ok {
				subModuleName = relative.AsString()
			}
		}
	}
	return module.PackageId{
		Name:          name,
		Version:       version,
		SubModuleName: subModuleName,
	}
}

func (l *packageIDLookup) stemMatches(targetStem, baseStem string, opts *core.CompilerOptions) bool {
	if opts == nil || len(opts.ModuleSuffixes) == 0 {
		return targetStem == baseStem
	}
	for _, suffix := range opts.ModuleSuffixes {
		if tspath.ComparePaths(targetStem, baseStem+suffix, l.caseSensitivity) == 0 {
			return true
		}
	}
	return false
}

func isESMResolutionMode(opts *core.CompilerOptions, mode core.ResolutionMode) bool {
	if opts == nil || mode != core.ResolutionModeESM {
		return false
	}
	switch opts.GetModuleResolutionKind() {
	case core.ModuleResolutionKindNode16, core.ModuleResolutionKindNodeNext:
		return true
	default:
		return false
	}
}

func extensionGroup(ext string) int {
	switch ext {
	case tspath.ExtensionMjs, tspath.ExtensionMts, tspath.ExtensionDmts:
		return 1
	case tspath.ExtensionCjs, tspath.ExtensionCts, tspath.ExtensionDcts:
		return 2
	case tspath.ExtensionTs, tspath.ExtensionTsx, tspath.ExtensionDts, tspath.ExtensionJs, tspath.ExtensionJsx:
		return 3
	case tspath.ExtensionJson:
		return 4
	default:
		return 0
	}
}

func (l *packageIDLookup) candidateFileMatches(opts *core.CompilerOptions, fileBase, normTarget string, esmMode bool) bool {
	if tspath.ComparePaths(tspath.GetDirectoryPath(normTarget), tspath.GetDirectoryPath(fileBase), l.caseSensitivity) != 0 {
		return false
	}
	targetPath := string(l.toPath(normTarget))
	basePath := string(l.toPath(fileBase))
	if targetPath == basePath && (opts == nil || len(opts.ModuleSuffixes) == 0 || slices.Contains(opts.ModuleSuffixes, "")) {
		return true
	}
	targetExt := tspath.TryGetExtensionFromPath(targetPath)
	targetStem := tspath.RemoveExtension(targetPath, targetExt)
	if baseExt := tspath.TryGetExtensionFromPath(basePath); baseExt != "" {
		baseStem := tspath.RemoveExtension(basePath, baseExt)
		if baseExt == tspath.ExtensionJson {
			if targetExt == tspath.ExtensionJson && l.stemMatches(targetStem, baseStem, opts) {
				return true
			}
			return targetExt == tspath.ExtensionTs && l.stemMatches(targetStem, baseStem+".d.json", opts)
		}
		baseGroup := extensionGroup(baseExt)
		return baseGroup != 0 && baseGroup == extensionGroup(targetExt) && l.stemMatches(targetStem, baseStem, opts)
	}
	if !esmMode && extensionGroup(targetExt) == 3 && l.stemMatches(targetStem, basePath, opts) {
		return true
	}
	if targetExt == tspath.ExtensionTs {
		baseName := tspath.GetBaseFileName(basePath)
		if dot := strings.LastIndexByte(baseName, '.'); dot > 0 && dot < len(baseName)-1 {
			arbBase := basePath[:len(basePath)-len(baseName)] + baseName[:dot] + ".d." + baseName[dot+1:]
			return l.stemMatches(targetStem, arbBase, opts)
		}
	}
	return false
}

func packageManifestFile(opts *core.CompilerOptions, entry *packagejson.InfoCacheEntry, isTypeRef bool) string {
	if isTypeRef || opts == nil || !opts.NoDtsResolution.IsTrue() {
		if v, ok := entry.Contents.Typings.GetValue(); ok && v != "" {
			return v
		}
		if v, ok := entry.Contents.Types.GetValue(); ok && v != "" {
			return v
		}
	}
	if v, ok := entry.Contents.Main.GetValue(); ok && v != "" {
		return v
	}
	return ""
}

func (l *packageIDLookup) fieldTargets(opts *core.CompilerOptions, candidate, rel, normTarget string, pkgESM bool) bool {
	dirOnly := tspath.HasTrailingDirectorySeparator(tspath.NormalizeSlashes(rel))
	resolved := tspath.RemoveTrailingDirectorySeparator(tspath.GetNormalizedAbsolutePath(rel, rootedDir(candidate)))
	if !dirOnly && l.candidateFileMatches(opts, resolved, normTarget, pkgESM) {
		return true
	}
	return !pkgESM && l.candidateFileMatches(opts, tspath.CombinePaths(resolved, "index"), normTarget, false)
}

func (l *packageIDLookup) manifestMayTarget(
	opts *core.CompilerOptions,
	candidate string,
	normTarget string,
	entry *packagejson.InfoCacheEntry,
	esmMode bool,
	isTypeRef bool,
) bool {
	if entry == nil || !entry.Exists() {
		return false
	}
	pkgESM := esmMode && entry.Contents.Type.Value == "module"
	pkgFile := packageManifestFile(opts, entry, isTypeRef)
	if vp := entry.Contents.GetVersionPaths(nil); vp.Exists() {
		if paths := vp.GetPaths(); paths != nil && paths.Size() > 0 {
			var absPkgFile string
			if pkgFile != "" {
				absPkgFile = tspath.GetNormalizedAbsolutePath(pkgFile, rootedDir(candidate))
			}
			if absPkgFile == "" || tspath.ContainsPath(candidate, absPkgFile, l.caseSensitivity) {
				modName := "index"
				if absPkgFile != "" {
					modName = tspath.GetRelativePathFromDirectory(candidate, absPkgFile, l.caseSensitivity)
				}
				if pattern := module.MatchPatternOrExact(module.TryParsePatterns(paths), modName); pattern.Text != "" {
					if subs, ok := paths.Get(pattern.Text); ok {
						matchedStar := pattern.MatchedText(modName)
						for _, sub := range subs {
							substituted := sub
							if pattern.StarIndex != -1 {
								substituted = strings.Replace(sub, "*", matchedStar, 1)
							}
							if l.fieldTargets(opts, candidate, substituted, normTarget, pkgESM) {
								return true
							}
						}
					}
				}
			}
		}
	}
	if pkgFile != "" {
		return l.fieldTargets(opts, candidate, pkgFile, normTarget, pkgESM)
	}
	return false
}

func (l *packageIDLookup) candidateDirectoryMatches(
	opts *core.CompilerOptions,
	candidate string,
	normTarget string,
	entry *packagejson.InfoCacheEntry,
	esmMode bool,
	isTypeRef bool,
) bool {
	if l.manifestMayTarget(opts, candidate, normTarget, entry, esmMode, isTypeRef) {
		return true
	}
	return !esmMode && (!isTypeRef || tspath.IsDeclarationFileName(normTarget)) &&
		l.candidateFileMatches(opts, tspath.CombinePaths(candidate, "index"), normTarget, false)
}

func (l *packageIDLookup) packageIDFromCandidate(
	opts *core.CompilerOptions,
	candidate string,
	normTarget string,
	checkDirectFile bool,
	allowDir bool,
	esmMode bool,
	isTypeRef bool,
) (module.PackageId, bool) {
	if checkDirectFile && (!isTypeRef || tspath.IsDeclarationFileName(normTarget)) &&
		l.candidateFileMatches(opts, candidate, normTarget, esmMode) {
		return module.PackageId{}, true
	}
	if !allowDir {
		return module.PackageId{}, false
	}
	entry := l.pkgByPath[l.toPath(candidate)]
	if l.candidateDirectoryMatches(opts, candidate, normTarget, entry, esmMode, isTypeRef) {
		return packageIDFromEntry(normTarget, candidate, entry, l.caseSensitivity), true
	}
	return module.PackageId{}, false
}

func matchedRootDir(rootDirs []tspath.RootedDirectoryPath, candidate string, currDir tspath.RootedDirectoryPath, cs tspath.CaseSensitivity) string {
	var best string
	for _, rootDir := range rootDirs {
		norm := tspath.RemoveTrailingDirectorySeparator(tspath.GetNormalizedAbsolutePath(rootDir.AsString(), currDir))
		if tspath.ContainsPath(norm, candidate, cs) &&
			tspath.ComparePaths(norm, candidate, cs) != 0 &&
			len(norm) > len(best) {
			best = norm
		}
	}
	return best
}

func (l *packageIDLookup) modulePackageID(
	opts *core.CompilerOptions,
	containingFile string,
	moduleName string,
	mode core.ResolutionMode,
	res *module.ResolvedModule,
) module.PackageId {
	if res == nil || !res.IsResolved() {
		return module.PackageId{}
	}
	if res.PackageId.Name != "" {
		return res.PackageId
	}
	l.load()
	if len(l.pkgByPath) == 0 {
		return module.PackageId{}
	}
	esmMode := isESMResolutionMode(opts, mode)
	normTarget := tspath.NormalizePath(resolvedTargetPath(res.ResolvedFileName, res.OriginalPath))
	containingDir := tspath.GetDirectoryPath(tspath.NormalizePath(containingFile))
	if tspath.IsExternalModuleNameRelative(moduleName) {
		dirOnly := tspath.HasTrailingDirectorySeparator(tspath.NormalizeSlashes(moduleName))
		cand := tspath.RemoveTrailingDirectorySeparator(tspath.GetNormalizedAbsolutePath(moduleName, rootedDir(containingDir)))
		if pkgID, matched := l.packageIDFromCandidate(opts, cand, normTarget, !dirOnly, !esmMode, esmMode, false); matched {
			return pkgID
		}
		if opts != nil && len(opts.RootDirs) > 0 {
			if matchedRoot := matchedRootDir(opts.RootDirs, cand, l.currDir, l.caseSensitivity); matchedRoot != "" {
				suffix := tspath.GetRelativePathFromDirectory(matchedRoot, cand, l.caseSensitivity)
				for _, rootDir := range opts.RootDirs {
					normRoot := tspath.RemoveTrailingDirectorySeparator(tspath.GetNormalizedAbsolutePath(rootDir.AsString(), l.currDir))
					if normRoot == matchedRoot {
						continue
					}
					altCand := tspath.RemoveTrailingDirectorySeparator(tspath.CombinePaths(normRoot, suffix))
					if pkgID, matched := l.packageIDFromCandidate(opts, altCand, normTarget, !dirOnly, !esmMode, esmMode, false); matched {
						return pkgID
					}
				}
			}
		}
		return module.PackageId{}
	}
	if opts != nil {
		if opts.Paths != nil && opts.Paths.Size() > 0 {
			if pattern := module.MatchPatternOrExact(l.patternsFor(opts), moduleName); pattern.Text != "" {
				if subs, ok := opts.Paths.Get(pattern.Text); ok {
					matchedStar := pattern.MatchedText(moduleName)
					pathsBase := opts.GetPathsBasePath(l.currDir)
					for _, sub := range subs {
						substituted := sub
						if pattern.StarIndex != -1 {
							substituted = strings.Replace(sub, "*", matchedStar, 1)
						}
						dirOnly := tspath.HasTrailingDirectorySeparator(tspath.NormalizeSlashes(substituted))
						cand := tspath.RemoveTrailingDirectorySeparator(tspath.GetNormalizedAbsolutePath(substituted, pathsBase))
						if pkgID, matched := l.packageIDFromCandidate(opts, cand, normTarget, !dirOnly, !esmMode, esmMode, false); matched {
							return pkgID
						}
					}
				}
			}
		}
		if opts.TypeRoots != nil && !opts.NoDtsResolution.IsTrue() {
			for _, tr := range opts.TypeRoots {
				cand := candidateFromTypeRoot(tr, moduleName, l.currDir)
				if pkgID, matched := l.packageIDFromCandidate(opts, cand, normTarget, true, true, esmMode, true); matched {
					return pkgID
				}
			}
		}
	}
	return module.PackageId{}
}

func (l *packageIDLookup) typeRefPackageID(
	opts *core.CompilerOptions,
	containingFile string,
	typeRefName string,
	mode core.ResolutionMode,
	res *module.ResolvedTypeReferenceDirective,
) module.PackageId {
	if res == nil || !res.IsResolved() {
		return module.PackageId{}
	}
	if res.PackageId.Name != "" {
		return res.PackageId
	}
	l.load()
	if len(l.pkgByPath) == 0 {
		return module.PackageId{}
	}
	esmMode := isESMResolutionMode(opts, mode)
	normTarget := tspath.NormalizePath(resolvedTargetPath(res.ResolvedFileName, res.OriginalPath))
	if res.Primary && opts != nil {
		typeRoots, fromConfig := opts.GetEffectiveTypeRoots(l.currDir)
		for _, tr := range typeRoots {
			cand := candidateFromTypeRoot(tr, typeRefName, l.currDir)
			if pkgID, matched := l.packageIDFromCandidate(opts, cand, normTarget, fromConfig, true, esmMode, true); matched {
				return pkgID
			}
		}
		return module.PackageId{}
	}
	if !res.Primary && tspath.IsExternalModuleNameRelative(typeRefName) {
		dirOnly := tspath.HasTrailingDirectorySeparator(tspath.NormalizeSlashes(typeRefName))
		containingDir := tspath.GetDirectoryPath(tspath.NormalizePath(containingFile))
		cand := tspath.RemoveTrailingDirectorySeparator(tspath.GetNormalizedAbsolutePath(typeRefName, rootedDir(containingDir)))
		if pkgID, matched := l.packageIDFromCandidate(opts, cand, normTarget, !dirOnly, !esmMode, esmMode, true); matched {
			return pkgID
		}
	}
	return module.PackageId{}
}

func isWildcardTypePackageName(name string) bool {
	return name != "" && !strings.HasPrefix(name, ".") && !strings.ContainsAny(name, "/\\")
}

func (l *packageIDLookup) orderedAutomaticTypeDirectiveNames(
	opts *core.CompilerOptions,
	autoRes module.ModeAwareCache[*module.ResolvedTypeReferenceDirective],
) []string {
	if opts == nil {
		return nil
	}
	if !opts.UsesWildcardTypes() {
		return opts.Types
	}
	l.load()
	typeRoots, fromConfig := opts.GetEffectiveTypeRoots(l.currDir)
	explicitNames := make(map[string]bool, len(opts.Types))
	for _, t := range opts.Types {
		if t != "*" {
			explicitNames[t] = true
		}
	}

	type autoCandidate struct {
		name    string
		rootIdx int
	}
	var wildcard []autoCandidate
	for key, res := range autoRes {
		if key.Mode != core.ResolutionModeNone || res == nil || !res.IsResolved() || !isWildcardTypePackageName(key.Name) {
			continue
		}
		normTarget := tspath.NormalizePath(resolvedTargetPath(res.ResolvedFileName, res.OriginalPath))
		rootIdx := len(typeRoots)
		for i, tr := range typeRoots {
			cand := candidateFromTypeRoot(tr, key.Name, l.currDir)
			entry := l.pkgByPath[l.toPath(cand)]
			if entry != nil && entry.Contents.Typings.Null {
				continue
			}
			// Wildcard "*" only discovers directories in typeRoots; a standalone
			// .d.ts file only belongs to "*" when not explicitly listed in types.
			if l.candidateDirectoryMatches(opts, cand, normTarget, entry, false, true) ||
				(fromConfig && !explicitNames[key.Name] && l.candidateFileMatches(opts, cand, normTarget, false)) {
				rootIdx = i
				break
			}
		}
		if rootIdx < len(typeRoots) {
			wildcard = append(wildcard, autoCandidate{name: key.Name, rootIdx: rootIdx})
		}
	}
	slices.SortFunc(wildcard, func(a, b autoCandidate) int {
		if a.rootIdx != b.rootIdx {
			return a.rootIdx - b.rootIdx
		}
		return ecmascript.CompareStrings(a.name, b.name)
	})
	if opts.Types == nil {
		out := make([]string, len(wildcard))
		for i, c := range wildcard {
			out[i] = c.name
		}
		return out
	}
	out := make([]string, 0, len(opts.Types)+len(wildcard))
	seen := make(map[string]bool, len(opts.Types)+len(wildcard))
	add := func(name string) {
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	for _, entry := range opts.Types {
		if entry == "*" {
			for _, c := range wildcard {
				add(c.name)
			}
		} else {
			add(entry)
		}
	}
	return out
}

func (b *compilerBackend) resolutionContextForPath(path tspath.PathKey, defaultFile string) (*core.CompilerOptions, string) {
	if sf := b.raw.GetSourceFileByPath(path); sf != nil {
		var redirect module.ResolvedProjectReference
		if r := b.raw.GetRedirectForResolution(sf); r != nil {
			redirect = r
		}
		containingFile := sf.FileName().AsString()
		if src := b.raw.GetSourceOfProjectReferenceIfOutputIncluded(sf); src != "" {
			containingFile = src.AsString()
		}
		return module.GetCompilerOptionsWithRedirect(b.raw.Options(), redirect), containingFile
	}
	return b.raw.Options(), defaultFile
}

func (b *compilerBackend) newPackageIDLookup() *packageIDLookup {
	return newPackageIDLookup(b.raw, b.raw.GetCurrentDirectory(), b.raw.Host().FS().CaseSensitivity())
}

func (b *compilerBackend) packageNamesBySourceFile(getSourceFile func(string) *ast.SourceFile) map[tspath.PathKey][]string {
	return b.packageNamesBySourceFileWithLookup(getSourceFile, b.newPackageIDLookup())
}

func (b *compilerBackend) packageNamesBySourceFileWithLookup(
	getSourceFile func(string) *ast.SourceFile,
	lookup *packageIDLookup,
) map[tspath.PathKey][]string {
	autoDir := lookup.currDir.AsString()
	if opts := b.raw.Options(); opts != nil && opts.ConfigFilePath != "" {
		autoDir = opts.ConfigFilePath.Directory().AsString()
	}
	autoContainingFile := tspath.CombinePaths(autoDir, module.InferredTypesContainingFile)
	return packageNamesFromResolutions(
		getSourceFile,
		b.raw.GetResolvedModules(),
		b.raw.GetResolvedTypeReferenceDirectives(),
		func(containingPath tspath.PathKey, key module.ModeAwareCacheKey, res *module.ResolvedModule) module.PackageId {
			opts, file := b.resolutionContextForPath(containingPath, autoContainingFile)
			return lookup.modulePackageID(opts, file, key.Name, key.Mode, res)
		},
		func(containingPath tspath.PathKey, key module.ModeAwareCacheKey, res *module.ResolvedTypeReferenceDirective) module.PackageId {
			opts, file := b.resolutionContextForPath(containingPath, autoContainingFile)
			return lookup.typeRefPackageID(opts, file, key.Name, key.Mode, res)
		},
	)
}

func (b *compilerBackend) packageNames(getSourceFile func(string) *ast.SourceFile) (map[tspath.PathKey][]string, []PackageNameEntry) {
	lookup := b.newPackageIDLookup()
	return b.packageNamesBySourceFileWithLookup(getSourceFile, lookup), b.sourceFilePackageNamesWithLookup(lookup)
}

func (b *compilerBackend) sourceFilePackageNames() []PackageNameEntry {
	return b.sourceFilePackageNamesWithLookup(b.newPackageIDLookup())
}

func (b *compilerBackend) sourceFilePackageNamesWithLookup(lookup *packageIDLookup) []PackageNameEntry {
	raw := b.raw
	resolvedModules := raw.GetResolvedModules()
	typeResolutions := raw.GetResolvedTypeReferenceDirectives()
	if len(resolvedModules) == 0 && len(typeResolutions) == 0 {
		return nil
	}

	var maxDepth int
	if opts := raw.Options(); opts != nil && opts.MaxNodeModuleJsDepth != nil {
		maxDepth = *opts.MaxNodeModuleJsDepth
	}

	currDir := lookup.currDir
	toPath := lookup.toPath
	autoDir := currDir.AsString()
	if opts := raw.Options(); opts != nil && opts.ConfigFilePath != "" {
		autoDir = opts.ConfigFilePath.Directory().AsString()
	}
	autoContainingFile := tspath.CombinePaths(autoDir, module.InferredTypesContainingFile)
	defaultLibDir := raw.Host().DefaultLibraryPath().AsString()

	libSourceFile := func(libFileName string) *ast.SourceFile {
		if libFileName == "" {
			return nil
		}
		if opts := raw.Options(); opts != nil && opts.LibReplacement.IsTrue() && libFileName != "lib.d.ts" {
			resolveFrom := tspath.CombinePaths(autoDir, "__lib_node_modules_lookup_"+libFileName+"__.ts")
			if fileMods := resolvedModules[toPath(resolveFrom)]; len(fileMods) > 0 {
				for _, res := range fileMods {
					if res != nil && res.IsResolved() {
						if sf := raw.GetSourceFileByPath(toPath(res.ResolvedFileName.AsString())); sf != nil {
							return sf
						}
					}
				}
			}
		}
		return raw.GetSourceFileByPath(toPath(tspath.CombinePaths(defaultLibDir, libFileName)))
	}

	fileHint := len(raw.SourceFiles())
	entries := make([]PackageNameEntry, 0, fileHint)
	seenPaths := make(map[tspath.PathKey]bool, fileHint)
	lowestDepth := make(map[*ast.SourceFile]int, fileHint)

	var visitFile func(file *ast.SourceFile, depth int)
	recordAndVisit := func(fileName string, pkgID module.PackageId, depth int) {
		if fileName == "" {
			return
		}
		path := toPath(fileName)
		// Only files actually admitted into the Program belong in
		// sourceFileToPackageName (excludes e.g. JS-only packages when allowJs
		// is false, elided imports, and unloaded files).
		target := raw.GetSourceFileByPath(path)
		if target == nil {
			return
		}
		if !seenPaths[path] {
			seenPaths[path] = true
			if pkgID.Name != "" {
				entries = append(entries, PackageNameEntry{
					Path: path,
					Name: pkgID.PackageName(),
				})
			}
		}
		// Redirected duplicate package installs share target's SourceFile with
		// target.PathKey() != path; neither TypeScript nor tsgo traverses subtasks
		// through a redirected duplicate.
		if target.PathKey() == path {
			visitFile(target, depth)
		}
	}
	visitModuleRes := func(
		file *ast.SourceFile,
		optionsForFile *core.CompilerOptions,
		containingFile string,
		moduleName string,
		mode core.ResolutionMode,
		res *module.ResolvedModule,
		depth int,
	) {
		if res == nil || !res.IsResolved() {
			return
		}
		resolvedFileName := res.ResolvedFileName.AsString()
		isJsFile := !res.ResolvedUsingExtraExtensions &&
			!tspath.FileExtensionIsOneOf(resolvedFileName, tspath.SupportedTSExtensionsWithJsonFlat) &&
			raw.GetRedirectForResolution(ast.NewHasFileName(res.ResolvedFileName, toPath(resolvedFileName))) == nil
		if isJsFile && (optionsForFile == nil || !optionsForFile.GetAllowJS()) {
			return
		}
		if optionsForFile != nil && module.GetResolutionDiagnostic(optionsForFile, res, file) != nil {
			return
		}
		nextDepth := depth
		if res.IsExternalLibraryImport {
			nextDepth++
		}
		isJsFileFromNodeModules := res.IsExternalLibraryImport && isJsFile && strings.Contains(resolvedFileName, "/node_modules/")
		if isJsFileFromNodeModules && nextDepth > maxDepth {
			return
		}
		pkgID := lookup.modulePackageID(optionsForFile, containingFile, moduleName, mode, res)
		recordAndVisit(resolvedFileName, pkgID, nextDepth)
	}
	visitTypeRes := func(
		optionsForFile *core.CompilerOptions,
		containingFile string,
		typeRefName string,
		mode core.ResolutionMode,
		res *module.ResolvedTypeReferenceDirective,
		depth int,
	) {
		if res == nil || !res.IsResolved() {
			return
		}
		nextDepth := depth
		if res.IsExternalLibraryImport {
			nextDepth++
		}
		pkgID := lookup.typeRefPackageID(optionsForFile, containingFile, typeRefName, mode, res)
		recordAndVisit(res.ResolvedFileName.AsString(), pkgID, nextDepth)
	}
	visitImplicit := func(
		file *ast.SourceFile,
		optionsForFile *core.CompilerOptions,
		containingFile string,
		name string,
		depth int,
	) {
		if name == "" {
			return
		}
		fileMods := resolvedModules[file.PathKey()]
		if len(fileMods) == 0 {
			return
		}
		mode := raw.GetDefaultResolutionModeForFile(file)
		if res := fileMods[module.ModeAwareCacheKey{Name: name, Mode: mode}]; res != nil {
			visitModuleRes(file, optionsForFile, containingFile, name, mode, res, depth)
			return
		}
		for _, fallbackMode := range [...]core.ResolutionMode{core.ResolutionModeCommonJS, core.ResolutionModeESM, core.ResolutionModeNone} {
			if fallbackMode == mode {
				continue
			}
			if res := fileMods[module.ModeAwareCacheKey{Name: name, Mode: fallbackMode}]; res != nil {
				visitModuleRes(file, optionsForFile, containingFile, name, fallbackMode, res, depth)
				return
			}
		}
	}

	visitFile = func(file *ast.SourceFile, depth int) {
		if file == nil {
			return
		}
		if prev, ok := lowestDepth[file]; ok && depth >= prev {
			return
		}
		lowestDepth[file] = depth
		seenPaths[file.PathKey()] = true

		var redirect module.ResolvedProjectReference
		if r := raw.GetRedirectForResolution(file); r != nil {
			redirect = r
		}
		optionsForFile := module.GetCompilerOptionsWithRedirect(raw.Options(), redirect)
		containingFile := file.FileName().AsString()
		if src := raw.GetSourceOfProjectReferenceIfOutputIncluded(file); src != "" {
			containingFile = src.AsString()
		}
		noResolve := optionsForFile != nil && optionsForFile.NoResolve.IsTrue()
		if !noResolve {
			for _, ref := range file.ReferencedFiles {
				visitFile(raw.GetSourceFileFromReference(file, ref), depth)
			}
			for _, ref := range file.TypeReferenceDirectives {
				mode := ref.ResolutionMode
				if mode == core.ResolutionModeNone {
					mode = raw.GetDefaultResolutionModeForFile(file)
				}
				visitTypeRes(optionsForFile, containingFile, ref.FileName, mode, raw.GetResolvedTypeReferenceDirectiveFromTypeReferenceDirective(ref, file), depth)
			}
		}
		// Triple-slash lib references run before module imports (and even under
		// `noResolve: true`), matching TypeScript's findSourceFileWorker order.
		if raw.Options() == nil || !raw.Options().NoLib.IsTrue() {
			for _, ref := range file.LibReferenceDirectives {
				if libFileName, ok := tsoptions.GetLibFileName(ref.FileName); ok {
					visitFile(libSourceFile(libFileName), depth)
				}
			}
		}
		if !noResolve {
			isJS := ast.IsSourceFileJS(file)
			if optionsForFile != nil && optionsForFile.ImportHelpers.IsTrue() &&
				(isJS || (!file.IsDeclarationFile && (optionsForFile.GetIsolatedModules() || ast.IsExternalModule(file)))) {
				visitImplicit(file, optionsForFile, containingFile, "tslib", depth)
			}
			if optionsForFile != nil && (isJS || file.ScriptKind == core.ScriptKindTSX) {
				if jsxImport := ast.GetJSXRuntimeImport(ast.GetJSXImplicitImportBase(optionsForFile, file), optionsForFile); jsxImport != "" {
					visitImplicit(file, optionsForFile, containingFile, jsxImport, depth)
				}
			}
			for _, imp := range file.Imports() {
				if !ast.IsInJSFile(imp) && imp.Flags&ast.NodeFlagsJSDoc != 0 {
					continue
				}
				mode := raw.GetModeForUsageLocation(file, imp)
				visitModuleRes(file, optionsForFile, containingFile, imp.Text(), mode, raw.GetResolvedModuleFromModuleSpecifier(file, imp), depth)
			}
		}
		for _, sup := range file.SupplementalSourceFiles() {
			visitFile(sup, depth)
		}
	}

	rootNames := raw.CommandLine().FileNames()
	for _, rootName := range rootNames {
		visitFile(raw.GetSourceFile(rootName), 0)
	}

	// Match TypeScript's createProgram order: root files -> automatic type
	// directives (`compilerOptions.types` / `@types/*`, even under `noResolve`)
	// -> program-level `compilerOptions.lib` / default lib files.
	if len(rootNames) > 0 {
		autoPath := toPath(autoContainingFile)
		if autoRes := typeResolutions[autoPath]; len(autoRes) > 0 && raw.Options() != nil {
			for _, name := range lookup.orderedAutomaticTypeDirectiveNames(raw.Options(), autoRes) {
				visitTypeRes(raw.Options(), autoContainingFile, name, core.ResolutionModeNone, autoRes[module.ModeAwareCacheKey{Name: name, Mode: core.ResolutionModeNone}], 0)
			}
		}
		if raw.Options() == nil || !raw.Options().NoLib.IsTrue() {
			opts := raw.Options()
			if opts == nil || opts.Lib == nil {
				visitFile(libSourceFile(tsoptions.GetDefaultLibFileName(opts)), 0)
			} else {
				for _, lib := range opts.Lib {
					if libFileName, ok := tsoptions.GetLibFileName(lib); ok {
						visitFile(libSourceFile(libFileName), 0)
					}
				}
			}
		}
	}

	return entries
}
