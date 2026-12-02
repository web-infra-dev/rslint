package utils

import (
	"encoding/json"
	"maps"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/moduleresolver"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
	"github.com/web-infra-dev/rslint/internal/utils/packagejson"
)

type importResolver struct {
	name          string
	options       *moduleresolver.PreparedOptions
	defaultConfig bool
}

type importResolverConfig struct {
	resolvers []importResolver
	core      []string
	err       string
}

// ImportResolver adapts import/resolver settings to existing resolution
// services. Configuration policy stays here; filesystem lookup stays in the
// shared resolver and the Program. Immutable configuration is shared within a
// generation; the instance keeps the current file and request context.
type ImportResolver struct {
	*importResolverConfig
	ctx rule.RuleContext
}

type importResolverConfigKey struct{ settings, cwd string }
type importResolverEnvironmentKey struct{ cwd string }
type importResolverPresetKey struct{ preset, cwd string }

func NewImportResolver(ctx rule.RuleContext) *ImportResolver {
	cwd := ctx.ProcessCurrentDirectory()
	if cwd == "" {
		cwd = ctx.Program().CurrentDirectory()
	}
	settings := ctx.Settings
	config := rule.CachedByEnvironment(ctx, importResolverEnvironmentKey{cwd}, func() *importResolverConfig {
		build := func() *importResolverConfig { return compileImportResolverConfig(settings, cwd) }
		// Only the first file for an immutable environment prepares this key.
		// Unbound Go contexts retain content-based caching and observe settings
		// mutations when constructing another resolver.
		if preset := resolverConfigPreset(settings); preset != "" {
			return rule.CachedByProgram(ctx, importResolverPresetKey{preset, cwd}, build)
		}
		identity := resolverConfigIdentity(configuredResolvers(settings))
		core := settings["import/core-modules"]
		encoded, err := json.Marshal([2]any{identity, core})
		if err == nil && resolverConfigCacheable(identity) && resolverSettingCacheable(core) {
			return rule.CachedByProgram(ctx, importResolverConfigKey{string(encoded), cwd}, build)
		}
		// Preserve non-JSON and custom Go representations without caching an
		// incomplete identity.
		return build()
	})
	return &ImportResolver{ctx: ctx, importResolverConfig: config}
}

// HasExplicitResolverSettings reports whether settings explicitly select one
// or more resolvers via `import/resolver` or legacy `import/resolve`.
func HasExplicitResolverSettings(settings map[string]any) bool {
	if settings == nil {
		return false
	}
	if raw := settings["import/resolver"]; raw != nil && raw != false && raw != "" {
		return true
	}
	return settings["import/resolve"] != nil
}

// Common option-free configurations have a fixed identity. Direct Go callers
// need not allocate an equivalent JSON key on every rule invocation either.
func resolverConfigPreset(settings map[string]any) string {
	if settings["import/core-modules"] != nil {
		return ""
	}
	if !HasExplicitResolverSettings(settings) {
		return "default"
	}
	switch value := settings["import/resolver"].(type) {
	case string:
		if value == "typescript" || value == "eslint-import-resolver-typescript" {
			return value
		}
	case map[string]any:
		if len(value) == 1 {
			for _, preset := range [...]struct{ name, configured string }{
				{"typescript", "typescript configured"},
				{"eslint-import-resolver-typescript", "eslint-import-resolver-typescript configured"},
			} {
				if rawConfig, ok := value[preset.name]; ok {
					// Keep defaultConfig in the identity without traversing options.
					if config, _ := rawConfig.(map[string]any); len(config) != 0 {
						return preset.configured
					}
					return preset.name
				}
			}
		}
	}
	return ""
}

// resolverConfigIdentity retains resolver order, whether each resolver has any
// options, and the Node options actually read by the native adapter. The values
// of TypeScript project lists and unknown resolver options do not affect native
// resolution and need not be traversed.
func resolverConfigIdentity(raw any) any {
	switch value := raw.(type) {
	case []any:
		if value == nil {
			return value
		}
		entries := make([]any, len(value))
		for i, entry := range value {
			entries[i] = resolverConfigIdentity(entry)
		}
		return entries
	case map[string]any:
		if value == nil {
			return value
		}
		entries := make(map[string]any, len(value))
		for name, rawConfig := range value {
			config, _ := rawConfig.(map[string]any)
			// Whether any option is present controls suggestion eligibility
			// (importResolver.defaultConfig), even when the options themselves
			// do not affect lookup.
			defaultConfig := len(config) == 0
			if name != "node" && name != "eslint-import-resolver-node" {
				entries[name] = defaultConfig
				continue
			}
			relevant := make(map[string]any)
			for _, option := range [...]string{"extensions", "preserveSymlinks", "moduleDirectory", "paths"} {
				if setting, ok := config[option]; ok {
					relevant[option] = setting
				}
			}
			entries[name] = []any{defaultConfig, relevant}
		}
		return entries
	default:
		return raw
	}
}

// Resolver arrays accept []any, while option lists also accept []string.
// Custom Go types may encode as the same JSON but have a different meaning to
// the settings parser. Only cache the representations whose interpretation is
// preserved by JSON. Marshal has already rejected cyclic settings.
func resolverConfigCacheable(raw any) bool {
	switch value := raw.(type) {
	case nil, bool, float64:
		return true
	case string:
		return utf8.ValidString(value)
	case []any:
		if value == nil {
			return false
		}
		for _, entry := range value {
			if !resolverConfigCacheable(entry) {
				return false
			}
		}
		return true
	case map[string]any:
		return resolverSettingCacheable(value)
	default:
		return false
	}
}

func resolverSettingCacheable(raw any) bool {
	switch value := raw.(type) {
	case nil, bool, float64:
		return true
	case string:
		return utf8.ValidString(value)
	case []string:
		if value == nil {
			return false
		}
		for _, entry := range value {
			if !utf8.ValidString(entry) {
				return false
			}
		}
		return true
	case []any:
		if value == nil {
			return false
		}
		for _, entry := range value {
			if !resolverSettingCacheable(entry) {
				return false
			}
		}
		return true
	case map[string]any:
		if value == nil {
			return false
		}
		for key, entry := range value {
			if !utf8.ValidString(key) || !resolverSettingCacheable(entry) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func configuredResolvers(settings map[string]any) any {
	raw := settings["import/resolver"]
	if raw == nil || raw == false || raw == "" {
		if legacy := settings["import/resolve"]; legacy != nil {
			raw = map[string]any{"node": legacy}
		} else {
			// Unlike upstream's node-only default, let the TypeScript project
			// resolve what node cannot, such as tsconfig paths and `.js` -> `.ts`
			// imports. Node stays first so the paths it finds keep upstream's view.
			raw = []any{"node", "typescript"}
		}
	}
	return raw
}

func compileImportResolverConfig(settings map[string]any, cwd string) *importResolverConfig {
	r := &importResolverConfig{core: slices.Clone(settingsStringList(settings, "import/core-modules"))}
	raw := configuredResolvers(settings)
	set := func(name string, config map[string]any) {
		entry := importResolver{name: name, defaultConfig: len(config) == 0}
		if name == "node" || name == "eslint-import-resolver-node" {
			entry.options = moduleresolver.PrepareOptions(nodeResolveOptions(cwd, config))
		}
		// Upstream reduces settings into a Map: the last configuration wins
		// without changing the resolver's original position.
		for i := range r.resolvers {
			if r.resolvers[i].name == name {
				r.resolvers[i] = entry
				return
			}
		}
		r.resolvers = append(r.resolvers, entry)
	}
	var add func(any)
	add = func(raw any) {
		switch value := raw.(type) {
		case string:
			set(value, nil)
		case nil:
			// A null entry contributes no keys to the upstream resolver Map.
		case []any:
			for _, entry := range value {
				add(entry)
			}
		case map[string]any:
			// JSON object settings have no retained key order. Arrays preserve
			// resolver precedence when more than one resolver is configured.
			for _, name := range slices.Sorted(maps.Keys(value)) {
				config, _ := value[name].(map[string]any)
				set(name, config)
			}
		default:
			r.err = "invalid resolver config"
		}
	}
	add(raw)
	return r
}

// Resolve returns a path, success (including builtins), and a configuration
// error. A missing module is not a configuration error. JavaScript resolver
// plugins cannot execute in the native rule runtime.
func (r *ImportResolver) Resolve(source modules.Source) (string, bool, string) {
	return r.ResolveName(source.Specifier().Text(), source)
}

// ResolveName resolves a candidate spelling in the original reference's context.
// Rules comparing paths need this without constructing or mutating AST nodes.
func (r *ImportResolver) ResolveName(name string, source modules.Source) (string, bool, string) {
	if slices.Contains(r.core, name) {
		return "", true, ""
	}
	if r.err != "" {
		return "", false, r.err
	}
	for _, resolver := range r.resolvers {
		switch resolver.name {
		case "node", "eslint-import-resolver-node":
			if modules.IsNodeBuiltin(name) {
				return "", true, ""
			}
			fileName := r.ctx.SourceFile.FileName()
			if !resolver.options.PreserveSymlinks() {
				// Node resolves from the real importer directory as well as
				// returning the real target when symlink preservation is off.
				fileName = realContainingFile(r.ctx.Program(), fileName)
			}
			result := resolver.options.Resolve(r.ctx.Program(), name, fileName)
			if result.Error == "" {
				return result.Path, true, ""
			}
		case "typescript", "eslint-import-resolver-typescript":
			if modules.IsNodeBuiltin(name) {
				return "", true, ""
			}
			if path, ok := ResolveTypeScript(r.ctx, name, source); ok {
				return path, true, ""
			}
		default:
			return "", false, "unable to load resolver \"" + resolver.name + "\"."
		}
	}
	return "", false, ""
}

// cspell:ignore unrs fesm
// eslint-import-resolver-typescript v4.4.4 resolves with unrs-resolver: tsconfig
// paths first, then enhanced-resolve lookup with the options below. TypeScript
// only loads modules it can type, so it rejects targets such as `./style.css`
// or `@/style.css` that exist on disk; retry those as upstream does.
var typescriptFallbackOptions = moduleresolver.PrepareOptions(moduleresolver.Options{
	Extensions: []string{".ts", ".tsx", ".d.ts", ".js", ".jsx", ".json", ".node"},
	ExtensionAliases: map[string][]string{
		".js":  {".ts", ".tsx", ".d.ts", ".js"},
		".ts":  {".ts", ".d.ts", ".js"},
		".jsx": {".tsx", ".d.ts", ".jsx"},
		".tsx": {".tsx", ".d.ts", ".jsx", ".js"},
		".cjs": {".cts", ".d.cts", ".cjs"},
		".cts": {".cts", ".d.cts", ".cjs"},
		".mjs": {".mts", ".d.mts", ".mjs"},
		".mts": {".mts", ".d.mts", ".mjs"},
	},
	MainFields: []moduleresolver.MainField{
		{Name: []string{"types"}, ForceRelative: true},
		{Name: []string{"typings"}, ForceRelative: true},
		{Name: []string{"fesm2020"}, ForceRelative: true},
		{Name: []string{"fesm2015"}, ForceRelative: true},
		{Name: []string{"esm2020"}, ForceRelative: true},
		{Name: []string{"es2020"}, ForceRelative: true},
		{Name: []string{"module"}, ForceRelative: true},
		{Name: []string{"jsnext:main"}, ForceRelative: true},
		{Name: []string{"main"}, ForceRelative: true},
	},
	Conditions:          []string{"types", "import", "esm2020", "es2020", "es2015", "require", "node", "node-addons", "browser", "default"},
	Modules:             []string{"node_modules"},
	LiteralPaths:        true,
	PreserveSymlinks:    true,
	NodeMain:            true,
	AliasPackageTargets: true,
})

type parsedPathsKey struct{}
type noPathsResolverKey struct{}
type scopedImportsResolverKey struct {
	mode       core.ResolutionMode
	stripPaths bool
}

// scopedImportsFS wraps a VFS without retaining *program.Program so tsgo's
// module.Resolver sees conditional `imports` narrowed to the active branch.
type scopedImportsFS struct {
	vfs.FS
	conditions []string
}

func (f scopedImportsFS) ReadFile(path string) (string, bool) {
	text, ok := f.FS.ReadFile(path)
	if !ok || !strings.HasSuffix(path, "/package.json") {
		return text, ok
	}
	return moduleresolver.ScopePackageImportsJSON(text, f.conditions), true
}

func scopedImportsResolver(p *program.Program, options *core.CompilerOptions, mode core.ResolutionMode, stripPaths bool) *module.Resolver {
	return program.Cached(p, scopedImportsResolverKey{mode: mode, stripPaths: stripPaths}, func() *module.Resolver {
		cloned := options.Clone()
		cloned.TraceResolution = core.TSFalse
		if stripPaths {
			cloned.Paths = nil
			cloned.PathsBasePath = ""
			cloned.RootDirs = nil
		}
		return module.NewResolver(
			resolutionHost{
				fs:               scopedImportsFS{FS: p.FS(), conditions: module.GetConditions(cloned, mode)},
				currentDirectory: p.CurrentDirectory(),
			},
			cloned,
			"",
			"",
			nil,
		)
	})
}

func hasConditionalPackageImports(p *program.Program, fileName string, options *core.CompilerOptions) bool {
	if options == nil {
		return false
	}
	check := func(path string) bool {
		pkg := packagejson.FindNearest(p, path)
		if pkg == nil {
			return false
		}
		return containsConditionalImport(pkg.Field("imports"), true)
	}
	if check(fileName) {
		return true
	}
	if !options.PreserveSymlinks.IsTrue() {
		if realFile := tsContainingFile(p, fileName); realFile != fileName {
			return check(realFile)
		}
	}
	return false
}

func containsConditionalImport(raw any, topLevel bool) bool {
	switch value := raw.(type) {
	case map[string]any:
		if !topLevel {
			return true
		}
		for _, entry := range value {
			if containsConditionalImport(entry, false) {
				return true
			}
		}
	case []any:
		for _, elem := range value {
			if containsConditionalImport(elem, false) {
				return true
			}
		}
	}
	return false
}

func isDisallowedArbitraryExtension(options *core.CompilerOptions, sourceFile *ast.SourceFile, ext string) bool {
	allowArbitrary := options.AllowArbitraryExtensions.IsTrue() || sourceFile.IsDeclarationFile
	return !allowArbitrary && tspath.ExtensionIsTs(ext) && !tspath.ExtensionIsOneOf(ext, tspath.SupportedTSExtensionsFlat)
}

func resolveScopedHashImport(
	p *program.Program,
	sourceFile *ast.SourceFile,
	options *core.CompilerOptions,
	candidateName string,
	source modules.Source,
	stripPaths bool,
) (string, bool) {
	specifier := source.Specifier()
	if specifier == nil || !ast.IsStringLiteralLike(specifier) {
		return "", false
	}
	mode := p.ResolutionMode(sourceFile, specifier)
	resolved, _ := scopedImportsResolver(p, options, mode, stripPaths).ResolveModuleName(candidateName, sourceFile.FileName(), mode, nil)
	if resolved == nil || !resolved.IsResolved() || isDisallowedArbitraryExtension(options, sourceFile, resolved.Extension) {
		return "", false
	}
	return resolved.ResolvedFileName, true
}

// resolutionHost stores only filesystem and cwd so cached resolvers inside
// program.Cached never hold a strong reference back to *program.Program.
type resolutionHost struct {
	fs               vfs.FS
	currentDirectory string
}

func (h resolutionHost) FS() vfs.FS                  { return h.fs }
func (h resolutionHost) GetCurrentDirectory() string { return h.currentDirectory }

func parsedPathsPatterns(p *program.Program, options *core.CompilerOptions) *module.ParsedPatterns {
	return program.Cached(p, parsedPathsKey{}, func() *module.ParsedPatterns {
		return module.TryParsePatterns(options.Paths)
	})
}

func noPathsResolver(p *program.Program, options *core.CompilerOptions) *module.Resolver {
	return program.Cached(p, noPathsResolverKey{}, func() *module.Resolver {
		cloned := options.Clone()
		cloned.Paths = nil
		cloned.PathsBasePath = ""
		cloned.RootDirs = nil
		cloned.TraceResolution = core.TSFalse
		return module.NewResolver(
			resolutionHost{fs: p.FS(), currentDirectory: p.CurrentDirectory()},
			cloned,
			"",
			"",
			nil,
		)
	})
}

// resolveSymlinkPreservingCase resolves symlinks like tsgo's
// getOriginalAndResolvedFileName: when Realpath differs only in casing on a
// case-insensitive filesystem, retain the authored path so import/no-unresolved
// can still report case mismatches.
func resolveSymlinkPreservingCase(p *program.Program, filePath string) string {
	normalized := tspath.NormalizePath(filePath)
	realPath := p.FS().Realpath(filePath)
	if realPath == "" {
		return normalized
	}
	compareOpts := tspath.ComparePathsOptions{
		UseCaseSensitiveFileNames: p.FS().UseCaseSensitiveFileNames(),
		CurrentDirectory:          p.CurrentDirectory(),
	}
	if tspath.ComparePaths(filePath, realPath, compareOpts) == 0 {
		return normalized
	}
	return tspath.NormalizePath(realPath)
}

func realContainingFile(p *program.Program, fileName string) string {
	directory := p.FS().Realpath(tspath.GetDirectoryPath(fileName))
	return tspath.ResolvePath(directory, tspath.GetBaseFileName(fileName))
}

func hasPOSIXBackslash(baseDir, request string) bool {
	return strings.Contains(request, `\`) && tspath.GetRootLength(baseDir) == 1
}

func resolveBaseURL(p *program.Program, options *core.CompilerOptions) string {
	if options == nil {
		return ""
	}
	baseURL := options.BaseUrl //nolint:staticcheck // eslint-import-resolver-typescript still resolves baseUrl and expands paths relative to it.
	if baseURL == "" {
		return ""
	}
	if tspath.IsRootedDiskPath(baseURL) {
		return tspath.NormalizePath(baseURL)
	}
	base := ""
	if options.ConfigFilePath != "" {
		base = tspath.GetDirectoryPath(options.ConfigFilePath)
	} else if p.CurrentDirectory() != "" {
		base = p.CurrentDirectory()
	} else {
		base = options.PathsBasePath
	}
	if base == "" {
		return ""
	}
	resolved := tspath.ResolvePath(base, baseURL)
	if !tspath.IsRootedDiskPath(resolved) {
		return ""
	}
	return resolved
}

func stripQuery(name string) string {
	// eslint-import-resolver-typescript strips the querystring before matching
	// paths, while literal `#` characters in filenames are tried before treating
	// `#...` as a fragment.
	if i := strings.IndexByte(name, '?'); i >= 0 {
		return name[:i]
	}
	return name
}

func stripFragment(name string) string {
	// The leading `#` of package imports is part of the name, not a fragment.
	start := 0
	if strings.HasPrefix(name, "#") {
		start = 1
	}
	if i := strings.IndexByte(name[start:], '#'); i >= 0 {
		return name[:start+i]
	}
	return name
}

func tryWithFragment(queryStripped string, resolve func(string) (string, bool)) (string, bool) {
	if resolved, ok := resolve(queryStripped); ok {
		return resolved, true
	}
	if fragmentStripped := stripFragment(queryStripped); fragmentStripped != queryStripped && fragmentStripped != "" {
		return resolve(fragmentStripped)
	}
	return "", false
}

type pathsMatchInfo struct {
	matched     bool
	matchedDir  bool
	patternText string
	matchedText string
}

func tsContainingFile(p *program.Program, fileName string) string {
	if options := p.Options(); options != nil && options.PreserveSymlinks.IsTrue() {
		return fileName
	}
	return realContainingFile(p, fileName)
}

func resolveFallback(p *program.Program, containingFile, request string) (string, bool) {
	result := typescriptFallbackOptions.Resolve(p, request, containingFile)
	if result.Error != "" || result.Path == "" {
		return "", false
	}
	if options := p.Options(); options != nil && options.PreserveSymlinks.IsTrue() {
		return tspath.NormalizePath(result.Path), true
	}
	return resolveSymlinkPreservingCase(p, result.Path), true
}

func resolvePathsAlias(p *program.Program, options *core.CompilerOptions, base, candidateName string) (string, pathsMatchInfo) {
	if options == nil || options.Paths.Size() == 0 {
		return "", pathsMatchInfo{}
	}
	pattern := module.MatchPatternOrExact(parsedPathsPatterns(p, options), candidateName)
	if !pattern.IsValid() {
		return "", pathsMatchInfo{}
	}
	info := pathsMatchInfo{
		matched:     true,
		patternText: pattern.Text,
		matchedText: pattern.MatchedText(candidateName),
	}
	anchorFile := tspath.CombinePaths(base, "__rslint__.ts")
	for _, target := range options.Paths.GetOrZero(pattern.Text) {
		subst := strings.Replace(target, "*", info.matchedText, 1)
		if hasPOSIXBackslash(base, subst) {
			continue
		}
		candidate := tspath.NormalizePath(tspath.CombinePaths(base, subst))
		if found, ok := resolveFallback(p, anchorFile, candidate); ok {
			return found, info
		}
		dir := candidate
		if len(dir) > tspath.GetRootLength(dir) {
			dir = tspath.RemoveTrailingDirectorySeparator(dir)
		}
		if p.FS().DirectoryExists(dir) {
			info.matchedDir = true
		}
	}
	return "", info
}

// ResolveTypeScript resolves a specifier through the TypeScript project and
// eslint-import-resolver-typescript's fallback for non-TypeScript assets.
func ResolveTypeScript(ctx rule.RuleContext, name string, source modules.Source) (string, bool) {
	if ctx.SourceFile == nil || name == "" {
		return "", false
	}
	p := ctx.Program()
	if !p.IsValid() || p.FS() == nil || !p.OwnsSourceFile(ctx.SourceFile) {
		return "", false
	}
	fileName := ctx.SourceFile.FileName()
	options := p.Options()
	if baseURL := resolveBaseURL(p, options); baseURL != "" {
		queryStripped := stripQuery(name)
		if queryStripped == "" {
			return "", false
		}
		if !strings.HasPrefix(queryStripped, ".") && !tspath.IsExternalModuleNameRelative(queryStripped) {
			return resolveWithBaseURL(ctx, p, options, fileName, name, queryStripped, baseURL, source)
		}
	}
	if strings.HasPrefix(name, "#") && hasConditionalPackageImports(p, fileName, options) {
		if path, ok := resolveScopedHashImport(p, ctx.SourceFile, options, name, source, false); ok {
			return path, true
		}
	} else if path, _, ok := p.ResolveModuleNameAt(ctx.SourceFile, name, source); ok {
		return path, true
	}
	return resolveTypeScriptFallback(p, fileName, name)
}

// TypeScript 7 ignores compilerOptions.baseUrl for both paths expansion and
// direct baseUrl lookup, whereas eslint-import-resolver-typescript resolves
// query-stripped paths and baseUrl targets on disk (with extension aliases,
// mainFields, and symlink realpath resolution) before package / #imports /
// @types lookup. Try literal `#` filenames before falling back to stripping
// `#fragment`, then delegate remaining package and #imports lookups to
// TypeScript without re-running TS7's wrong-base paths.
func resolveWithBaseURL(
	ctx rule.RuleContext,
	p *program.Program,
	options *core.CompilerOptions,
	fileName, name, queryStripped, baseURL string,
	source modules.Source,
) (string, bool) {
	baseAnchor := tspath.CombinePaths(baseURL, "__rslint__.ts")
	tryLocal := func(candidateName string) (string, pathsMatchInfo, bool) {
		resolved, info := resolvePathsAlias(p, options, baseURL, candidateName)
		if resolved != "" {
			return resolved, info, true
		}
		if hasPOSIXBackslash(baseURL, candidateName) {
			return "", info, false
		}
		found, ok := resolveFallback(p, baseAnchor, tspath.NormalizePath(tspath.CombinePaths(baseURL, candidateName)))
		return found, info, ok
	}

	resolved, queryInfo, ok := tryLocal(queryStripped)
	if ok {
		// Match eslint-import-resolver-typescript: when a non-relative lookup lands
		// on a JS file (without a stripped #fragment), resolve `@types/<mangled>`
		// through paths/baseUrl first, then package lookup without typesVersions.
		if tspath.HasJSFileExtension(resolved) && !strings.HasPrefix(queryStripped, "@types/") && !strings.HasPrefix(queryStripped, `@types\`) && !strings.HasPrefix(queryStripped, "#") {
			typesName := module.GetTypesPackageName(queryStripped)
			if typesPath, _, ok := tryLocal(typesName); ok {
				return typesPath, true
			}
			if typesPath, ok := resolveFallback(p, tsContainingFile(p, fileName), typesName); ok {
				return typesPath, true
			}
		}
		return resolved, true
	}
	fragmentStripped := stripFragment(queryStripped)
	var fragInfo pathsMatchInfo
	if fragmentStripped != queryStripped && fragmentStripped != "" {
		if resolved, info, ok := tryLocal(fragmentStripped); ok {
			return resolved, true
		} else {
			fragInfo = info
		}
	}

	allowArbitrary := options.AllowArbitraryExtensions.IsTrue() || ctx.SourceFile.IsDeclarationFile
	isDisallowedArbitrary := func(ext string) bool {
		return isDisallowedArbitraryExtension(options, ctx.SourceFile, ext)
	}
	tryTS := func(candidateName string, info pathsMatchInfo) (string, bool) {
		specifier := source.Specifier()
		hasSpecifier := specifier != nil && ast.IsStringLiteralLike(specifier)
		// Preserve TS-only paths features (moduleSuffixes, allowArbitraryExtensions,
		// directory typesVersions) by resolving each substituted target directly
		// through noPathsResolver (Paths: nil, RootDirs: nil) so package.json #imports
		// can never re-enter paths and backslash-keyed aliases still work.
		if info.matched && hasSpecifier && (allowArbitrary || len(options.ModuleSuffixes) > 0 || info.matchedDir) {
			mode := p.ResolutionMode(ctx.SourceFile, specifier)
			resolver := noPathsResolver(p, options)
			for _, target := range options.Paths.GetOrZero(info.patternText) {
				subst := strings.Replace(target, "*", info.matchedText, 1)
				if hasPOSIXBackslash(baseURL, subst) {
					continue
				}
				candidate := tspath.NormalizePath(tspath.CombinePaths(baseURL, subst))
				// Match tsgo tryLoadModuleUsingPaths + tryFile: when the pattern target names
				// an explicit extension, probe moduleSuffixes using the expanded candidate's
				// full extension so `*.ts` + `card.d` -> `card.d.ts` inserts suffixes before `.d.ts`.
				if tspath.TryGetExtensionFromPath(target) != "" && len(options.ModuleSuffixes) > 0 {
					if ext := tspath.TryGetExtensionFromPath(candidate); ext != "" {
						stem := tspath.RemoveExtension(candidate, ext)
						for _, suffix := range options.ModuleSuffixes {
							if probe := stem + suffix + ext; p.FS().FileExists(probe) {
								if !options.PreserveSymlinks.IsTrue() {
									probe = resolveSymlinkPreservingCase(p, probe)
								}
								return probe, true
							}
						}
					}
				}
				if resolved, _ := resolver.ResolveModuleName(candidate, fileName, mode, nil); resolved != nil && resolved.IsResolved() && !isDisallowedArbitrary(resolved.Extension) {
					resolvedPath := resolved.ResolvedFileName
					if !options.PreserveSymlinks.IsTrue() {
						resolvedPath = resolveSymlinkPreservingCase(p, resolvedPath)
					}
					return resolvedPath, true
				}
			}
		}
		if hasPOSIXBackslash(baseURL, candidateName) {
			return "", false
		}
		if strings.HasPrefix(candidateName, "#") && hasConditionalPackageImports(p, fileName, options) {
			return resolveScopedHashImport(p, ctx.SourceFile, options, candidateName, source, true)
		}
		if options.Paths.Size() == 0 || (!info.matched && name == candidateName && !strings.HasPrefix(candidateName, "#")) {
			if resolved, _, ok := p.ResolveModuleNameAt(ctx.SourceFile, candidateName, source); ok {
				return resolved, true
			}
			return "", false
		}
		if !hasSpecifier {
			return "", false
		}
		if resolved, _ := noPathsResolver(p, options).ResolveModuleName(candidateName, fileName, p.ResolutionMode(ctx.SourceFile, specifier), nil); resolved != nil && resolved.IsResolved() && !isDisallowedArbitrary(resolved.Extension) {
			return resolved.ResolvedFileName, true
		}
		return "", false
	}

	if resolved, ok := tryTS(queryStripped, queryInfo); ok {
		return resolved, true
	}
	if fragmentStripped != queryStripped && fragmentStripped != "" {
		if resolved, ok := tryTS(fragmentStripped, fragInfo); ok {
			return resolved, true
		}
	}

	containingFile := tsContainingFile(p, fileName)
	return tryWithFragment(queryStripped, func(candidateName string) (string, bool) {
		return resolveFallback(p, containingFile, candidateName)
	})
}

func resolveTypeScriptFallback(p *program.Program, fileName, name string) (string, bool) {
	queryStripped := stripQuery(name)
	if queryStripped == "" {
		return "", false
	}
	options := p.Options()
	var cachedContainingFile string
	containingFile := func() string {
		if cachedContainingFile == "" {
			cachedContainingFile = tsContainingFile(p, fileName)
		}
		return cachedContainingFile
	}
	return tryWithFragment(queryStripped, func(candidateName string) (string, bool) {
		if options != nil && options.Paths.Size() > 0 && !strings.HasPrefix(candidateName, ".") && !tspath.IsExternalModuleNameRelative(candidateName) {
			// A matched pattern's targets are tried in order before package lookup.
			if resolved, _ := resolvePathsAlias(p, options, options.GetPathsBasePath(p.CurrentDirectory()), candidateName); resolved != "" {
				return resolved, true
			}
		}
		if tspath.IsExternalModuleNameRelative(candidateName) && hasPOSIXBackslash(tspath.GetDirectoryPath(fileName), candidateName) {
			return "", false
		}
		return resolveFallback(p, containingFile(), candidateName)
	})
}

func nodeResolveOptions(cwd string, config map[string]any) moduleresolver.Options {
	opts := moduleresolver.Options{
		Extensions:    []string{".mjs", ".js", ".json", ".node"},
		IgnoreExports: true, LiteralPaths: true, PreserveSymlinks: true,
		MainFields: []moduleresolver.MainField{
			{Name: []string{"module"}, ForceRelative: true},
			// cspell:ignore jsnext
			{Name: []string{"jsnext:main"}, ForceRelative: true},
			{Name: []string{"main"}, ForceRelative: true},
		},
	}
	if _, ok := config["extensions"]; ok {
		opts.Extensions = settingsStringList(config, "extensions")
	}
	if value, ok := config["preserveSymlinks"].(bool); ok {
		opts.PreserveSymlinks = value
	}
	opts.Modules = []string{"node_modules"}
	if value, ok := config["moduleDirectory"].(string); ok {
		opts.Modules = []string{value}
	} else if _, ok := config["moduleDirectory"]; ok {
		opts.Modules = slices.Clone(settingsStringList(config, "moduleDirectory"))
	}
	for _, path := range settingsStringList(config, "paths") {
		opts.Modules = append(opts.Modules, tspath.ResolvePath(cwd, path))
	}
	return opts
}

// EquivalentNodeCandidate verifies a plain JavaScript request under default
// Node resolution, independently of the legacy import resolver's exports-blind
// lookup. Unknown runtime policy is a reason to omit a suggestion, not to guess.
func (r *ImportResolver) EquivalentNodeCandidate(source modules.Source, candidate, packageRoot string) bool {
	// The implicit TypeScript fallback does not alter this independent Node
	// runtime check. Explicit resolver chains retain their unknown policy.
	defaults := !HasExplicitResolverSettings(r.ctx.Settings)
	if r.err != "" || len(r.resolvers) == 0 || !r.resolvers[0].defaultConfig || len(r.core) != 0 {
		return false
	}
	if len(r.resolvers) != 1 && !defaults {
		return false
	}
	switch r.resolvers[0].name {
	case "node", "eslint-import-resolver-node":
	default:
		return false
	}
	// A configured legacy resolver is also outside the default Node contract.
	if legacy := r.ctx.Settings["import/resolve"]; legacy != nil {
		config, ok := legacy.(map[string]any)
		if !ok || len(config) != 0 {
			return false
		}
	}
	switch path.Ext(r.ctx.SourceFile.FileName()) {
	case ".js", ".cjs", ".mjs":
	default:
		return false
	}
	if source.TypeOnly() || source.Kind() == modules.ModuleReferenceAMD || source.Attributes().State != modules.AttributesNone {
		return false
	}
	imported := source.Specifier().Text()
	if strings.ContainsAny(imported+candidate, `\%?#`) {
		return false
	}
	// Do not select a conditional or fallback export without the project's
	// runtime conditions. Flat string targets (including patterns) are verified
	// by the existing resolver; this does not invert exports into guessed aliases.
	pkg := packagejson.Read(r.ctx.Program(), packageRoot)
	if pkg == nil || !plainExports(pkg.Field("exports")) {
		return false
	}
	require := source.Kind() == modules.ModuleReferenceRequire
	if !require && path.Ext(r.ctx.SourceFile.FileName()) == ".cjs" {
		return false
	}
	if require {
		// tsgo can mark .cjs as an external module with a synthetic SourceFile
		// indicator. Only authored ESM syntax excludes Node's ordinary require.
		if path.Ext(r.ctx.SourceFile.FileName()) == ".mjs" || r.ctx.SourceFile.ExternalModuleIndicator != nil && r.ctx.SourceFile.ExternalModuleIndicator.Kind != ast.KindSourceFile {
			return false
		}
		if path.Ext(r.ctx.SourceFile.FileName()) == ".js" {
			owner := packagejson.FindNearest(r.ctx.Program(), r.ctx.SourceFile.FileName())
			if owner != nil && owner.Field("type") == "module" {
				return false
			}
		}
		callee := utils.ESTreeCallCallee(source.Declaration().AsCallExpression().Expression)
		if r.ctx.Refs.ResolveInFile(callee) != nil {
			return false
		}
	}
	condition := "import"
	if require {
		condition = "require"
	}
	options := moduleresolver.Options{
		Extensions: []string{".js", ".json", ".node"},
		Conditions: []string{"node", condition},
		MainFields: []moduleresolver.MainField{{Name: []string{"main"}, ForceRelative: true}},
		MainFiles:  []string{"index"}, NodeMain: true, NodeExports: true,
		FullySpecified: !require, NoDirectory: !require, LiteralPaths: require,
	}
	// Default Node resolves relative to the real importer directory and
	// canonicalizes symlinks. Do not compare two merely equal lexical spellings.
	fileName := realContainingFile(r.ctx.Program(), r.ctx.SourceFile.FileName())
	original := moduleresolver.Resolve(r.ctx.Program(), imported, fileName, options)
	if original.Error != "" || original.Path == "" || original.ResourceSuffix != "" {
		return false
	}
	switch path.Ext(original.Path) {
	case ".js", ".cjs", ".mjs":
	default:
		return false
	}
	proposed := moduleresolver.Resolve(r.ctx.Program(), candidate, fileName, options)
	return proposed.Error == "" && proposed.Path == original.Path && proposed.ResourceSuffix == ""
}

func plainExports(value any) bool {
	switch exports := value.(type) {
	case nil, string:
		return true
	case map[string]any:
		for subpath, target := range exports {
			if subpath != "." && !strings.HasPrefix(subpath, "./") {
				return false
			}
			if _, ok := target.(string); !ok {
				return false
			}
		}
		return true
	default:
		return false
	}
}
