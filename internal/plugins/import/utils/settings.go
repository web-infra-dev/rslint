package utils

import (
	"io/fs"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/plugins/node/nodeutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

// An explicit extension list restricts export inspection; alternate parser
// extensions also count upstream. Without a list, use the Program's native
// JavaScript/TypeScript support instead of requiring an ESLint parser setting.
func allowedExportExtensions(settings map[string]interface{}) ([]string, bool) {
	if settings == nil || settings["import/extensions"] == nil {
		return nil, false
	}
	var unique []string
	add := func(values []string) {
		for _, extension := range values {
			if !slices.Contains(unique, extension) {
				unique = append(unique, extension)
			}
		}
	}
	add(settingsStringList(settings, "import/extensions"))
	parsers, _ := settings["import/parsers"].(map[string]interface{})
	for parser := range parsers {
		add(settingsStringList(parsers, parser))
	}
	slices.Sort(unique)
	return unique, true
}

// FileExtensions combines import/extensions with alternate parser extensions.
// The default is the upstream JavaScript extension set, not resolver extensions.
func FileExtensions(settings map[string]interface{}) []string {
	extensions := settingsStringList(settings, "import/extensions")
	if settings["import/extensions"] == nil {
		extensions = []string{".js", ".mjs", ".cjs"}
	}
	unique := make([]string, 0, len(extensions))
	add := func(values []string) {
		for _, extension := range values {
			if !slices.Contains(unique, extension) {
				unique = append(unique, extension)
			}
		}
	}
	add(extensions)
	parsers, _ := settings["import/parsers"].(map[string]interface{})
	for parser := range parsers {
		add(settingsStringList(parsers, parser))
	}
	return unique
}

// ModuleSettings is the `import/` settings block compiled once per Program
// generation and configuration. The raw settings are re-read for every
// reference otherwise, which means recompiling the import/ignore patterns and
// re-deriving the external module folders each time.
type ModuleSettings struct {
	ignore             []*esregexp.RegExp
	internalRegex      *esregexp.RegExp
	coreModules        map[string]struct{}
	externalFolders    []string
	key                string
	docStyles          []string
	restrictExportExts bool
	allowedExportExts  []string
}

// settingsKey identifies one compiled ModuleSettings in the Program fallback cache.
type settingsKey struct {
	settings string
}

type moduleSettingsFileKey struct {
	env *rule.RuleEnvironment
}

var (
	defaultModuleSettings  = compileModuleSettings(nil)
	moduleSettingsEnvCache sync.Map // weak.Pointer[rule.RuleEnvironment] -> *ModuleSettings
	moduleSettingsKeys     = [...]string{
		"import/ignore",
		"import/docstyle",
		"import/external-module-folders",
		"import/extensions",
		"import/core-modules",
		"import/internal-regex",
	}
)

func hasRelevantModuleSettings(settings map[string]interface{}) bool {
	if len(settings) == 0 {
		return false
	}
	for _, key := range moduleSettingsKeys {
		if _, ok := settings[key]; ok {
			return true
		}
	}
	return false
}

// SettingsFor returns the compiled `import/` settings of this rule
// configuration:
//   - When ctx.Settings is empty or contains no relevant `import/` keys, returns
//     the shared read-only default singleton with zero allocations.
//   - When ctx has a bound [rule.RuleEnvironment] with non-nil Settings, caches
//     the compiled *ModuleSettings across files by weak environment identity
//     (with [runtime.AddCleanup] GC eviction) and per-file in [rule.FileCache],
//     without observing Program.
//   - For manually constructed contexts without a bound environment, falls back
//     to [program.CachedByProgram] keyed by the serialized `import/` settings.
func SettingsFor(ctx rule.RuleContext) *ModuleSettings {
	if len(ctx.Settings) == 0 {
		return defaultModuleSettings
	}
	if env := ctx.Environment(); env != nil && env.Settings != nil {
		return rule.CachedByFile(ctx, moduleSettingsFileKey{env: env}, func() *ModuleSettings {
			return cachedModuleSettingsForEnv(env)
		})
	}
	if !hasRelevantModuleSettings(ctx.Settings) {
		return defaultModuleSettings
	}
	key := compiledModuleSettingsCacheKey(ctx.Settings)
	settings := ctx.Settings
	return program.CachedByProgram(ctx, settingsKey{settings: key}, func() *ModuleSettings {
		return compileModuleSettings(settings)
	})
}

func cachedModuleSettingsForEnv(env *rule.RuleEnvironment) *ModuleSettings {
	key := weak.Make(env)
	if stored, ok := moduleSettingsEnvCache.Load(key); ok {
		if cached, ok := stored.(*ModuleSettings); ok {
			return cached
		}
	}
	var compiled *ModuleSettings
	if !hasRelevantModuleSettings(env.Settings) {
		compiled = defaultModuleSettings
	} else {
		compiled = compileModuleSettings(env.Settings)
	}
	if stored, loaded := moduleSettingsEnvCache.LoadOrStore(key, compiled); loaded {
		if existing, ok := stored.(*ModuleSettings); ok {
			return existing
		}
	}
	runtime.AddCleanup(env, func(dead weak.Pointer[rule.RuleEnvironment]) {
		moduleSettingsEnvCache.Delete(dead)
	}, key)
	return compiled
}

// compileModuleSettings compiles the `import/` settings that decide which
// references count and which resolved paths are external.
func compileModuleSettings(settings map[string]interface{}) *ModuleSettings {
	compiled := &ModuleSettings{
		externalFolders: externalModuleFolders(settings),
		key:             moduleSettingsKey(settings),
		docStyles:       settingsStringList(settings, "import/docstyle"),
	}
	compiled.allowedExportExts, compiled.restrictExportExts = allowedExportExtensions(settings)
	if settings["import/docstyle"] == nil {
		compiled.docStyles = []string{"jsdoc"}
	}
	if names := settingsStringList(settings, "import/core-modules"); len(names) != 0 {
		compiled.coreModules = make(map[string]struct{}, len(names))
		for _, name := range names {
			compiled.coreModules[name] = struct{}{}
		}
	}
	for _, pattern := range settingsStringList(settings, "import/ignore") {
		if expression, err := esregexp.Compile(pattern, ""); err == nil {
			compiled.ignore = append(compiled.ignore, expression)
		}
	}
	if pattern, ok := settingString(settings, "import/internal-regex"); ok && pattern != "" {
		if expression, err := esregexp.Compile(pattern, ""); err == nil {
			compiled.internalRegex = expression
		}
	}
	compiled.externalFolders = compiled.externalFolders[:len(compiled.externalFolders):len(compiled.externalFolders)]
	compiled.docStyles = compiled.docStyles[:len(compiled.docStyles):len(compiled.docStyles)]
	compiled.allowedExportExts = compiled.allowedExportExts[:len(compiled.allowedExportExts):len(compiled.allowedExportExts)]
	compiled.ignore = compiled.ignore[:len(compiled.ignore):len(compiled.ignore)]
	return compiled
}

// moduleSettingsKey encodes the settings used by shared module indexes. Every
// element is quoted so list boundaries survive the encoding. Classification-
// only settings are intentionally excluded because they do not change those
// indexes; compiledModuleSettingsCacheKey adds them for SettingsFor's cache.
func moduleSettingsKey(settings map[string]interface{}) string {
	var key strings.Builder
	for _, pattern := range settingsStringList(settings, "import/ignore") {
		key.WriteString(strconv.Quote(pattern))
	}
	key.WriteByte('\x00')
	for _, style := range settingsStringList(settings, "import/docstyle") {
		key.WriteString(strconv.Quote(style))
	}
	if settings["import/docstyle"] == nil {
		key.WriteString("default-jsdoc")
	}
	key.WriteByte('\x00')
	for _, folder := range externalModuleFolders(settings) {
		key.WriteString(strconv.Quote(folder))
	}
	key.WriteByte('\x00')
	if extensions, restricted := allowedExportExtensions(settings); restricted {
		key.WriteString("restricted")
		for _, extension := range extensions {
			key.WriteString(strconv.Quote(extension))
		}
	}
	return key.String()
}

func compiledModuleSettingsCacheKey(settings map[string]interface{}) string {
	var key strings.Builder
	key.WriteString(moduleSettingsKey(settings))
	key.WriteByte('\x00')
	for _, name := range settingsStringList(settings, "import/core-modules") {
		key.WriteString(strconv.Quote(name))
	}
	key.WriteByte('\x00')
	if pattern, ok := settingString(settings, "import/internal-regex"); ok {
		key.WriteString(strconv.Quote(pattern))
	}
	return key.String()
}

// Key identifies the settings these were compiled from, for callers that key
// their own derived state by them.
func (compiled *ModuleSettings) Key() string {
	if compiled == nil {
		return ""
	}
	return compiled.key
}

func (compiled *ModuleSettings) isExportExtensionAllowed(fileName string) bool {
	if compiled == nil || !compiled.restrictExportExts {
		return true
	}
	extension := tspath.GetAnyExtensionFromPath(fileName, nil, tspath.CaseSensitive)
	return slices.Contains(compiled.allowedExportExts, extension)
}

// IsIgnoredPath reports whether `import/ignore` covers a resolved import
// target path.
func (compiled *ModuleSettings) IsIgnoredPath(fileName string) bool {
	if compiled == nil {
		return false
	}
	for _, expression := range compiled.ignore {
		if expression.TestOrTimeout(fileName) {
			return true
		}
	}
	return false
}

// IsInternalSpecifier reports whether `import/internal-regex` classifies the
// written module specifier as internal.
func (compiled *ModuleSettings) IsInternalSpecifier(specifier string) bool {
	return compiled != nil && compiled.internalRegex != nil && compiled.internalRegex.TestOrTimeout(specifier)
}

// IsConfiguredCoreModule reports whether the complete written specifier is
// listed in `import/core-modules`. Upstream resolvers check this exact match
// before running any configured resolver, so an exact entry takes precedence
// over filesystem and TypeScript paths resolution.
func (compiled *ModuleSettings) IsConfiguredCoreModule(specifier string) bool {
	if compiled == nil {
		return false
	}
	_, configured := compiled.coreModules[specifier]
	return configured
}

// IsCoreModuleSpecifier reports whether the specifier's package root is a
// Node.js builtin or is listed by `import/core-modules`. Resolution remains a
// caller concern for non-exact subpath specifiers, because a resolved project
// module can override their lexical classification.
func (compiled *ModuleSettings) IsCoreModuleSpecifier(specifier string) bool {
	if specifier == "" {
		return false
	}
	base := baseModuleName(specifier)
	if modules.IsNodeBuiltin(base) {
		return true
	}
	if compiled == nil {
		return false
	}
	_, configured := compiled.coreModules[base]
	return configured
}

// IsBuiltinSpecifier applies importType's builtin classification after
// resolution. Internal patterns and absolute paths take precedence; a resolved
// project file also overrides the specifier's lexical core-module classification.
func (compiled *ModuleSettings) IsBuiltinSpecifier(specifier, resolvedPath string) bool {
	return resolvedPath == "" && !compiled.IsInternalSpecifier(specifier) &&
		!nodeutil.IsAbsolutePath(specifier) && compiled.IsCoreModuleSpecifier(specifier)
}

// IsScopedModuleSpecifier mirrors eslint-plugin-import's lexical scoped-name
// check. It counts UTF-16 code units, as JavaScript RegExp does without the
// Unicode flag; this matters for an astral character immediately after `@`.
func IsScopedModuleSpecifier(specifier string) bool {
	if len(specifier) < 2 || specifier[0] != '@' {
		return false
	}

	afterAt := specifier[1:]
	slash := strings.IndexByte(afterAt, '/')
	segment := afterAt
	if slash >= 0 {
		segment = afterAt[:slash]
	}
	segmentUnits := ecmascript.StringCodeUnitCount(segment)
	return segmentUnits >= 2 || segmentUnits == 1 && slash >= 0 && slash+1 < len(afterAt) && afterAt[slash+1] != '/'
}

// IsExternalPath reports whether a resolved path or unresolved bare specifier
// should be treated as external.
func (compiled *ModuleSettings) IsExternalPath(specifier string, resolvedPath string) bool {
	if compiled == nil {
		return false
	}
	for _, folder := range compiled.externalFolders {
		// Resolving an empty configured folder from the importing package
		// yields that package root. Together with the outside-package check in
		// eslint-plugin-import, it classifies every resolved target as external.
		if folder == "" && resolvedPath != "" {
			return true
		}
		if pathContainsSegment(resolvedPath, folder) {
			return true
		}
	}
	return specifier != "" && !tspath.IsExternalModuleNameRelative(specifier) && resolvedPath == ""
}

// IsExternalResolvedImport applies upstream importType's external classification
// to an already resolved import. Absolute/relative spellings and internal-regex
// take precedence over package boundaries. Unlike the module graph's workspace
// policy, upstream also treats bare aliases outside the importing package as
// external. Keep that distinction here, without changing graph classification.
func (compiled *ModuleSettings) IsExternalResolvedImport(ctx rule.RuleContext, specifier, resolvedPath string) bool {
	if compiled == nil || resolvedPath == "" || compiled.IsInternalSpecifier(specifier) ||
		tspath.PathIsRelative(specifier) || nodeutil.IsAbsolutePath(specifier) {
		return false
	}
	sourceProgram := program.FromContext(&ctx)
	var packagePath string
	if sourceProgram.IsValid() {
		if ctx.SourceFile != nil {
			packagePath = sourceProgram.NearestPackageJSONDirectory(tspath.GetDirectoryPath(ctx.SourceFile.FileName().AsString()))
		}
		if packagePath == "" {
			packagePath = sourceProgram.CurrentDirectory()
		}
	}
	return compiled.isExternalResolvedPathInPackage(packagePath, resolvedPath, hostfs.VFSCaseSensitivity(sourceProgram.FS()))
}

func (compiled *ModuleSettings) isExternalResolvedPathInPackage(packagePath, resolvedPath string, cs tspath.CaseSensitivity) bool {
	if packagePath != "" && !tspath.ContainsPath(packagePath, resolvedPath, cs) {
		return true
	}
	for _, folder := range compiled.externalFolders {
		folderPath := folder
		if !tspath.IsRootedDiskPath(folderPath) {
			if packagePath == "" {
				continue
			}
			folderPath = tspath.ResolvePath(packagePath, folderPath)
		}
		if tspath.ContainsPath(folderPath, resolvedPath, cs) {
			return true
		}
	}
	return false
}

// RelativePathFromDirectory returns targetPath relative to fromDirectory using
// forward slashes and the Program VFS's case sensitivity. It returns false when
// the paths do not share a root (such as different Windows drives or mixed
// absolute and relative paths).
func RelativePathFromDirectory(ctx rule.RuleContext, fromDirectory, targetPath string) (string, bool) {
	return relativePathFromDirectory(fromDirectory, targetPath, hostfs.VFSCaseSensitivity(program.FromContext(&ctx).FS()))
}

func relativePathFromDirectory(fromDirectory, targetPath string, cs tspath.CaseSensitivity) (string, bool) {
	if fromDirectory == "" || targetPath == "" {
		return "", false
	}
	fromNormalized := tspath.NormalizeSlashes(fromDirectory)
	targetNormalized := tspath.NormalizeSlashes(targetPath)
	fromRoot := tspath.GetRootLength(fromNormalized)
	targetRoot := tspath.GetRootLength(targetNormalized)
	if (fromRoot > 0) != (targetRoot > 0) {
		return "", false
	}
	if fromRoot > 0 && tspath.CaseInsensitive.Canonicalize(fromNormalized[:fromRoot]) != tspath.CaseInsensitive.Canonicalize(targetNormalized[:targetRoot]) {
		return "", false
	}
	return tspath.GetRelativePathFromDirectory(fromNormalized, targetNormalized, cs), true
}

// PlatformRelativePath converts a forward-slash relative path to use the path
// separator of its base directory: backslashes for Windows-rooted paths (drive
// or UNC) and for relative bases on Windows, forward slashes for POSIX roots.
func PlatformRelativePath(basePath, relativePath string) string {
	normalized := tspath.NormalizeSlashes(basePath)
	if isWindowsRootedPath(normalized) {
		return strings.ReplaceAll(relativePath, "/", `\`)
	}
	if tspath.GetRootLength(normalized) == 0 {
		return filepath.FromSlash(relativePath)
	}
	return relativePath
}

func isWindowsRootedPath(normalized string) bool {
	if _, rest, ok := tspath.SplitVolumePath(normalized); ok {
		return rest == "" || rest[0] == '/'
	}
	return strings.HasPrefix(normalized, "//")
}

// IsExternalModule adds importType's package-name filter and unresolved-module
// checks to the resolved import policy.
func (compiled *ModuleSettings) IsExternalModule(ctx rule.RuleContext, specifier, resolvedPath string) bool {
	if specifier == "" {
		return false
	}
	c := specifier[0]
	moduleName := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
	if !moduleName && !IsScopedModuleSpecifier(specifier) {
		return false
	}
	if resolvedPath != "" {
		return compiled.IsExternalResolvedImport(ctx, specifier, resolvedPath)
	}
	return !nodeutil.IsAbsolutePath(specifier) && !compiled.IsInternalSpecifier(specifier) && !compiled.IsCoreModuleSpecifier(specifier)
}

// IsExternalPathFromPackage classifies a resolved target relative to the
// importing package. Only configured external-module folders make a target
// external, including hoisted folders above the package. A sibling workspace
// reached through an alias remains internal.
func (compiled *ModuleSettings) IsExternalPathFromPackage(packagePath, resolvedPath string, caseSensitive bool) bool {
	if compiled == nil || resolvedPath == "" {
		return false
	}
	cs := hostfs.CaseSensitivityFromBool(caseSensitive)
	outsidePackage := packagePath != "" && !tspath.ContainsPath(packagePath, resolvedPath, cs)
	for _, folder := range compiled.externalFolders {
		folderPath := folder
		if !tspath.IsRootedDiskPath(folderPath) {
			if packagePath == "" {
				if pathContainsSegment(resolvedPath, folderPath) {
					return true
				}
				continue
			}
			folderPath = tspath.ResolvePath(packagePath, folderPath)
		}
		if tspath.ContainsPath(folderPath, resolvedPath, cs) {
			return true
		}
		if outsidePackage && !tspath.IsRootedDiskPath(folder) && pathContainsSegment(resolvedPath, folder) {
			return true
		}
	}
	return false
}

// ExternalResolutionCacheKey identifies the resolution context of one import so
// self-link re-resolution results can be shared across files within an
// immutable Program generation. Leave Resolver empty to bypass caching.
type ExternalResolutionCacheKey struct {
	Resolver       string
	SourceDir      string
	EffectiveDir   string
	ProjectConfig  string
	ResolutionMode core.ResolutionMode
	IsDeclaration  bool
}

// IsExternalModuleInFolder retains external classification for installed
// packages whose symlink target resolves outside an external-module folder.
// The caller first checks the resolved path and the written module-name shape.
// When a self-link exists and resolvedPath stays inside the importing package,
// resolveWithFS (if provided) re-runs the active resolver against a view that
// hides non-self external packages so shadowed or fallback installations stay
// external regardless of search paths, @types packages, or redirected types.
func (compiled *ModuleSettings) IsExternalModuleInFolder(
	sourceProgram *program.Program,
	packagePath, specifier, resolvedPath string,
	cacheKey ExternalResolutionCacheKey,
	resolveWithFS func(vfs.FS) string,
) bool {
	if compiled == nil || sourceProgram == nil || sourceProgram.FS() == nil ||
		packagePath == "" || specifier == "" || resolvedPath == "" {
		return false
	}
	normalizedPackagePath := tspath.GetNormalizedAbsolutePath(packagePath, "")
	normalizedResolvedPath := tspath.GetNormalizedAbsolutePath(resolvedPath, "")
	if !tspath.PathIsAbsolute(normalizedPackagePath) || !tspath.PathIsAbsolute(normalizedResolvedPath) {
		return false
	}
	base := baseModuleName(specifier)
	if !fs.ValidPath(base) || base == "." || strings.ContainsRune(base, '\\') || tspath.PathIsAbsolute(base) {
		return false
	}
	typesBase := ""
	if !strings.HasPrefix(base, "@types/") {
		typesBase = module.GetTypesPackageName(base)
	}
	fsys := sourceProgram.FS()
	cs := fsys.CaseSensitivity()
	caseSensitive := cs.IsCaseSensitive()
	toCanonicalPath := func(path string) tspath.PathKey {
		return tspath.PathKey(cs.Canonicalize(hostfs.NormalizeAbsoluteDrive(path)))
	}
	// Every subpath of one installed package shares the same external-folder
	// match. Share this filesystem lookup across files, scoped to the immutable
	// Program generation.
	entry := program.Cached(sourceProgram, externalModuleKey{compiled.key, normalizedPackagePath, base}, func() externalModuleMatch {
		var result externalModuleMatch
		check := func(directory, name string, sawSelfOrEnclosing *bool, recordSelf bool) bool {
			candidate := tspath.ResolvePath(directory, name)
			rootedCandidate, ok := tspath.TryRootedPathFromAbsolute(candidate)
			if !ok || (!fsys.DirectoryExists(tspath.RootedDirectoryPath(rootedCandidate)) && !fsys.FileExists(tspath.RootedFilePath(rootedCandidate))) {
				return false
			}
			if result.realPackage == "" {
				result.realPackage = toCanonicalPath(canonicalDiskPath(fsys, normalizedPackagePath))
			}
			target := toCanonicalPath(canonicalDiskPath(fsys, candidate))
			if target.ContainsPath(result.realPackage) {
				if recordSelf {
					*sawSelfOrEnclosing = true
					result.hasSelfOrEnclosing = true
				}
				return false
			}
			if !slices.Contains(result.externalTargets, target) {
				result.externalTargets = append(result.externalTargets, target)
			}
			// Stop walking this folder when the nearest hit is already an
			// external package; after a self-link (or while collecting @types
			// declaration targets), keep walking ancestors.
			return recordSelf && !*sawSelfOrEnclosing
		}
		for _, folder := range compiled.externalFolders {
			sawSelfOrEnclosing := false
			if tspath.IsRootedDiskPath(folder) {
				check(folder, base, &sawSelfOrEnclosing, true)
				continue
			}
			tspath.ForEachAncestorDirectory(normalizedPackagePath, func(directory string) (struct{}, bool) {
				return struct{}{}, check(tspath.ResolvePath(directory, folder), base, &sawSelfOrEnclosing, true)
			})
		}
		if result.hasSelfOrEnclosing && typesBase != "" {
			for _, folder := range compiled.externalFolders {
				if tspath.IsRootedDiskPath(folder) {
					check(folder, typesBase, nil, false)
					continue
				}
				tspath.ForEachAncestorDirectory(normalizedPackagePath, func(directory string) (struct{}, bool) {
					return struct{}{}, check(tspath.ResolvePath(directory, folder), typesBase, nil, false)
				})
			}
		}
		return result
	})
	if !entry.hasSelfOrEnclosing && len(entry.externalTargets) > 0 {
		return true
	}
	// Preserve external classification when the resolver itself returned a path
	// inside a configured external folder below the package (such as
	// src/node_modules/lib/index.js, tools/node_modules/lib/extra.js, or
	// tools/vendor/lib/extra.js) before dereferencing any symlinks.
	if compiled.hasExternalPackagePath(fsys, normalizedPackagePath, normalizedResolvedPath, base, typesBase, entry.realPackage, caseSensitive, toCanonicalPath) {
		return true
	}
	if !entry.hasSelfOrEnclosing {
		return false
	}
	checkSelf := func() bool {
		realResolved := toCanonicalPath(canonicalResolvedPath(fsys, normalizedResolvedPath))
		if !entry.realPackage.ContainsPath(realResolved) {
			return true
		}
		for _, target := range entry.externalTargets {
			if target.ContainsPath(realResolved) {
				return true
			}
		}
		if resolveWithFS == nil {
			return false
		}
		hiddenFS := compiled.cachedNonSelfHiddenFS(sourceProgram, fsys, normalizedPackagePath, entry.realPackage, caseSensitive)
		selfResolved := resolveWithFS(hiddenFS)
		if selfResolved == "" {
			return true
		}
		normalizedSelfResolved := tspath.GetNormalizedAbsolutePath(selfResolved, "")
		if !tspath.PathIsAbsolute(normalizedSelfResolved) {
			return true
		}
		return toCanonicalPath(canonicalResolvedPath(fsys, normalizedSelfResolved)) != realResolved
	}
	if cacheKey.Resolver != "" {
		return program.Cached(sourceProgram, selfExternalDecisionKey{
			settings:     compiled.key,
			packagePath:  normalizedPackagePath,
			specifier:    specifier,
			resolvedPath: normalizedResolvedPath,
			resolution:   cacheKey,
		}, checkSelf)
	}
	return checkSelf()
}

type externalModuleKey struct{ settings, packagePath, base string }
type nonSelfHiddenFSKey struct {
	settings    string
	packagePath string
	realPackage tspath.PathKey
}
type selfExternalDecisionKey struct {
	settings     string
	packagePath  string
	specifier    string
	resolvedPath string
	resolution   ExternalResolutionCacheKey
}

type externalModuleMatch struct {
	realPackage        tspath.PathKey
	hasSelfOrEnclosing bool
	externalTargets    []tspath.PathKey
}

// relativeExternalFolderParts normalizes a relative external-module folder
// (such as "./node_modules" or "vendor/") via tspath.NormalizePath into
// canonical path components for segment matching.
func relativeExternalFolderParts(folder string, caseSensitive bool) []string {
	if tspath.IsRootedDiskPath(folder) {
		return nil
	}
	normalized := strings.TrimRight(tspath.NormalizePath(folder), "/")
	if normalized == "" || normalized == "." || normalized == ".." || strings.HasPrefix(normalized, "../") {
		return nil
	}
	return strings.Split(hostfs.CaseSensitivityFromBool(caseSensitive).Canonicalize(normalized), "/")
}

func (compiled *ModuleSettings) hasExternalPackagePath(
	fsys vfs.FS,
	normalizedPackagePath, normalizedResolvedPath, base, typesBase string,
	realPackage tspath.PathKey,
	caseSensitive bool,
	toCanonicalPath func(string) tspath.PathKey,
) bool {
	cs := hostfs.CaseSensitivityFromBool(caseSensitive)
	var rel string
	if tspath.ContainsPath(normalizedPackagePath, normalizedResolvedPath, cs) {
		rel = tspath.GetRelativePathFromDirectory(normalizedPackagePath, normalizedResolvedPath, cs)
	} else {
		if realPackage == "" {
			realPackage = toCanonicalPath(canonicalDiskPath(fsys, normalizedPackagePath))
		}
		canonicalResolved := toCanonicalPath(normalizedResolvedPath)
		if !realPackage.ContainsPath(canonicalResolved) {
			return false
		}
		rel = tspath.GetRelativePathFromDirectory(string(realPackage), string(canonicalResolved), tspath.CaseSensitive)
	}
	if rel == "" || rel == "." || strings.HasPrefix(rel, "..") {
		return false
	}
	parts := strings.Split(rel, "/")
	canonParts := make([]string, len(parts))
	for i, part := range parts {
		canonParts[i] = cs.Canonicalize(part)
	}
	baseParts := strings.Split(cs.Canonicalize(base), "/")
	var typesParts []string
	if typesBase != "" {
		typesParts = strings.Split(cs.Canonicalize(typesBase), "/")
	}
	for _, folder := range compiled.externalFolders {
		folderParts := relativeExternalFolderParts(folder, caseSensitive)
		if len(folderParts) == 0 {
			continue
		}
		if hasFolderFollowedByPackage(canonParts, folderParts, baseParts) ||
			len(typesParts) > 0 && hasFolderFollowedByPackage(canonParts, folderParts, typesParts) {
			return true
		}
	}
	return false
}

func hasFolderFollowedByPackage(pathParts, folderParts, pkgParts []string) bool {
	total := len(folderParts) + len(pkgParts)
	if len(pathParts) < total {
		return false
	}
	for i := 0; i <= len(pathParts)-total; i++ {
		if slices.Equal(pathParts[i:i+len(folderParts)], folderParts) &&
			slices.Equal(pathParts[i+len(folderParts):i+total], pkgParts) {
			return true
		}
	}
	return false
}

// nonSelfHiddenFS hides non-self package directories inside configured
// external-module folders while keeping self-links, enclosing links, and
// ordinary package files visible. It is concurrency-safe and cached per
// Program generation without retaining a reference to *program.Program.
type nonSelfHiddenFS struct {
	vfs.FS
	key             nonSelfHiddenFSKey
	relativeFolders [][]string
	rootedFolders   []string
	realPackage     tspath.PathKey
	caseSensitive   bool
	hiddenCache     *collections.SyncMap[string, bool]
}

func (f *nonSelfHiddenFS) fsCacheKey() any { return f.key }

func (f *nonSelfHiddenFS) withBaseFS(base vfs.FS) vfs.FS {
	if base == nil || base == f.FS {
		return f
	}
	return &nonSelfHiddenFS{
		FS:              base,
		key:             f.key,
		relativeFolders: f.relativeFolders,
		rootedFolders:   f.rootedFolders,
		realPackage:     f.realPackage,
		caseSensitive:   f.caseSensitive,
		hiddenCache:     f.hiddenCache,
	}
}

func (compiled *ModuleSettings) cachedNonSelfHiddenFS(sourceProgram *program.Program, fsys vfs.FS, packagePath string, realPackage tspath.PathKey, caseSensitive bool) *nonSelfHiddenFS {
	key := nonSelfHiddenFSKey{settings: compiled.key, packagePath: packagePath, realPackage: realPackage}
	return program.Cached(sourceProgram, key, func() *nonSelfHiddenFS {
		var relativeFolders [][]string
		var rootedFolders []string
		addRooted := func(folder string) {
			norm := tspath.GetNormalizedAbsolutePath(folder, "")
			if norm == "" || slices.Contains(rootedFolders, norm) {
				return
			}
			rootedFolders = append(rootedFolders, norm)
			if realNorm := canonicalDiskPath(fsys, norm); realNorm != "" && !slices.Contains(rootedFolders, realNorm) {
				rootedFolders = append(rootedFolders, realNorm)
			}
		}
		cs := hostfs.CaseSensitivityFromBool(caseSensitive)
		var realPackageDir string
		for _, folder := range compiled.externalFolders {
			if tspath.IsRootedDiskPath(folder) {
				addRooted(folder)
				continue
			}
			if parts := relativeExternalFolderParts(folder, caseSensitive); len(parts) > 0 {
				relativeFolders = append(relativeFolders, parts)
				tspath.ForEachAncestorDirectory(packagePath, func(directory string) (struct{}, bool) {
					candidate := tspath.ResolvePath(directory, folder)
					rootedCandidate, ok := tspath.TryRootedPathFromAbsolute(candidate)
					if !ok || !fsys.DirectoryExists(tspath.RootedDirectoryPath(rootedCandidate)) {
						return struct{}{}, false
					}
					realTarget := canonicalDiskPath(fsys, candidate)
					if realTarget == "" || tspath.ComparePaths(realTarget, candidate, cs) == 0 {
						return struct{}{}, false
					}
					realDir := canonicalDiskPath(fsys, directory)
					if realDir != "" && tspath.ComparePaths(realDir, directory, cs) != 0 {
						rel := tspath.GetRelativePathFromDirectory(realDir, realTarget, cs)
						logicalTarget := tspath.ResolvePath(directory, rel)
						if tspath.ComparePaths(logicalTarget, candidate, cs) == 0 {
							return struct{}{}, false
						}
						addRooted(logicalTarget)
					}
					addRooted(realTarget)
					return struct{}{}, false
				})
				continue
			}
			normalized := strings.TrimRight(tspath.NormalizePath(folder), "/")
			if normalized == ".." || strings.HasPrefix(normalized, "../") {
				tspath.ForEachAncestorDirectory(packagePath, func(directory string) (struct{}, bool) {
					addRooted(tspath.ResolvePath(directory, normalized))
					return struct{}{}, false
				})
				if realPackageDir == "" {
					realPackageDir = canonicalDiskPath(fsys, packagePath)
				}
				if realPackageDir != "" && realPackageDir != packagePath {
					tspath.ForEachAncestorDirectory(realPackageDir, func(directory string) (struct{}, bool) {
						addRooted(tspath.ResolvePath(directory, normalized))
						return struct{}{}, false
					})
				}
			}
		}
		return &nonSelfHiddenFS{
			FS:              fsys,
			key:             key,
			relativeFolders: relativeFolders,
			rootedFolders:   rootedFolders,
			realPackage:     realPackage,
			caseSensitive:   caseSensitive,
			hiddenCache:     new(collections.SyncMap[string, bool]),
		}
	})
}

func (f *nonSelfHiddenFS) FileExists(path tspath.RootedFilePath) bool {
	if f.isHidden(path.AsString()) {
		return false
	}
	return f.FS.FileExists(path)
}

func (f *nonSelfHiddenFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	if f.isHidden(path.AsString()) {
		return false
	}
	return f.FS.DirectoryExists(path)
}

func (f *nonSelfHiddenFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	if f.isHidden(path.AsString()) {
		return "", false
	}
	return f.FS.ReadFile(path)
}

func (f *nonSelfHiddenFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	if f.isHidden(path.AsString()) {
		return nil
	}
	return f.FS.Stat(path)
}

func (f *nonSelfHiddenFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	if f.isHidden(path.AsString()) {
		return vfs.Entries{}
	}
	return f.FS.GetAccessibleEntries(path)
}

func (f *nonSelfHiddenFS) isHidden(path string) bool {
	normalized := tspath.GetNormalizedAbsolutePath(path, "")
	if !tspath.PathIsAbsolute(normalized) {
		return false
	}
	cs := hostfs.CaseSensitivityFromBool(f.caseSensitive)
	for _, folderNorm := range f.rootedFolders {
		if !tspath.ContainsPath(folderNorm, normalized, cs) {
			continue
		}
		rel := tspath.GetRelativePathFromDirectory(folderNorm, normalized, cs)
		if rel == "" || rel == "." || strings.HasPrefix(rel, "..") {
			continue
		}
		relParts := strings.Split(rel, "/")
		pkgEnd := 1
		if strings.HasPrefix(relParts[0], "@") {
			if len(relParts) < 2 || relParts[1] == "" {
				continue
			}
			pkgEnd = 2
		}
		pkgRoot := tspath.CombinePaths(folderNorm, strings.Join(relParts[:pkgEnd], "/"))
		if f.isNonSelfPackage(pkgRoot) {
			return true
		}
	}
	if len(f.relativeFolders) == 0 {
		return false
	}
	rootLen := tspath.GetRootLength(normalized)
	root := normalized[:rootLen]
	rest := normalized[rootLen:]
	if rest == "" {
		return false
	}
	parts := strings.Split(rest, "/")
	for _, folderParts := range f.relativeFolders {
		if f.hasHiddenRelativePackage(root, parts, folderParts) {
			return true
		}
	}
	return false
}

func (f *nonSelfHiddenFS) hasHiddenRelativePackage(root string, parts, folderParts []string) bool {
	if len(parts) <= len(folderParts) {
		return false
	}
	cs := hostfs.CaseSensitivityFromBool(f.caseSensitive)
	for i := 0; i <= len(parts)-len(folderParts)-1; i++ {
		matched := true
		for j, fp := range folderParts {
			if cs.Canonicalize(parts[i+j]) != fp {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		pkgIdx := i + len(folderParts)
		pkgEnd := pkgIdx + 1
		if strings.HasPrefix(parts[pkgIdx], "@") {
			if pkgEnd >= len(parts) || parts[pkgEnd] == "" {
				// Keep the @scope directory itself visible so scoped self-links
				// inside it remain discoverable.
				continue
			}
			pkgEnd++
		}
		pkgRoot := root + strings.Join(parts[:pkgEnd], "/")
		if f.isNonSelfPackage(pkgRoot) {
			return true
		}
	}
	return false
}

func (f *nonSelfHiddenFS) isNonSelfPackage(pkgRoot string) bool {
	if hidden, ok := f.hiddenCache.Load(pkgRoot); ok {
		return hidden
	}
	target := tspath.PathKey(hostfs.CaseSensitivityFromBool(f.caseSensitive).Canonicalize(hostfs.NormalizeAbsoluteDrive(canonicalDiskPath(f.FS, pkgRoot))))
	hidden := !target.ContainsPath(f.realPackage)
	f.hiddenCache.Store(pkgRoot, hidden)
	return hidden
}

func canonicalDiskPath(fsys vfs.FS, path string) string {
	if rooted, ok := tspath.TryRootedPathFromAbsolute(path); ok {
		if realPath := fsys.Realpath(rooted); realPath != "" {
			return tspath.GetNormalizedAbsolutePath(realPath.AsString(), "")
		}
	}
	return path
}

func canonicalResolvedPath(fsys vfs.FS, path string) string {
	canonical := canonicalDiskPath(fsys, path)
	// An unsaved OverlayVFS file (not yet on disk) causes Realpath to leave
	// symlinked ancestors unresolved. Resolve the nearest existing physical
	// parent directory and reattach the remaining suffix verbatim.
	if resolved, ok := tspath.ForEachAncestorDirectory(tspath.GetDirectoryPath(canonical), func(dir string) (string, bool) {
		rootedDir, ok := tspath.TryRootedPathFromAbsolute(dir)
		if !ok {
			return "", false
		}
		if info := fsys.Stat(rootedDir); info == nil || !info.IsDir() {
			return "", false
		}
		canonicalDir := canonicalDiskPath(fsys, dir)
		if canonicalDir == dir {
			return canonical, true
		}
		suffix := strings.TrimPrefix(canonical[len(dir):], "/")
		if suffix == "" {
			return canonicalDir, true
		}
		return tspath.EnsureTrailingDirectorySeparator(canonicalDir) + suffix, true
	}); ok {
		return resolved
	}
	return canonical
}

// externalModuleFolders returns eslint-plugin-import's configured external
// module folders. The default applies only when the setting is absent or not
// an array; an explicit empty array disables it, matching JavaScript truthiness.
func externalModuleFolders(settings map[string]interface{}) []string {
	if settings == nil {
		return []string{"node_modules"}
	}
	raw, configured := settings["import/external-module-folders"]
	if !configured {
		return []string{"node_modules"}
	}
	var values []string
	switch typed := raw.(type) {
	case []string:
		values = typed
	case []interface{}:
		values = make([]string, 0, len(typed))
		for _, item := range typed {
			if value, ok := item.(string); ok {
				values = append(values, value)
			}
		}
	default:
		return []string{"node_modules"}
	}
	// Keep empty strings: resolving one from packagePath yields the package
	// root, so this configuration classifies every resolved path below it as
	// external.
	return values
}

func settingsStringList(settings map[string]interface{}, name string) []string {
	if settings == nil {
		return nil
	}
	switch typed := settings[name].(type) {
	case []string:
		return typed
	case []interface{}:
		values := make([]string, 0, len(typed))
		for _, item := range typed {
			if value, ok := item.(string); ok {
				values = append(values, value)
			}
		}
		return values
	}
	return nil
}

func settingString(settings map[string]interface{}, name string) (string, bool) {
	if settings == nil {
		return "", false
	}
	value, ok := settings[name].(string)
	return value, ok
}

// baseModuleName mirrors eslint-plugin-import's package-root extraction,
// including its treatment of malformed scoped names such as `@scope`.
func baseModuleName(name string) string {
	if IsScopedModuleSpecifier(name) {
		firstSlash := strings.IndexByte(name, '/')
		if firstSlash < 0 {
			return name + "/undefined"
		}
		if nextSlash := strings.IndexByte(name[firstSlash+1:], '/'); nextSlash >= 0 {
			return name[:firstSlash+1+nextSlash]
		}
		return name
	}
	if slash := strings.IndexByte(name, '/'); slash >= 0 {
		return name[:slash]
	}
	return name
}

func pathContainsSegment(fileName string, segment string) bool {
	if fileName == "" || segment == "" {
		return false
	}
	normalizedSegment := strings.Trim(tspath.NormalizePath(segment), "/")
	if normalizedSegment == "" || normalizedSegment == "." {
		return false
	}
	normalizedFileName := "/" + strings.Trim(tspath.NormalizePath(fileName), "/") + "/"
	return strings.Contains(normalizedFileName, "/"+normalizedSegment+"/")
}
