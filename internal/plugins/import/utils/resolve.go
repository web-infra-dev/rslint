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
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/programresolver"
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
	resolvers     []importResolver
	core          []string
	err           string
	cacheKey      string
	hasTSResolver bool
}

// ImportResolver adapts import/resolver settings to existing resolution
// services. Configuration policy stays here; filesystem lookup stays in the
// shared resolver and the Program. Immutable configuration is shared within a
// generation; the instance keeps the current file and request context.
type ImportResolver struct {
	*importResolverConfig
	ctx rule.RuleContext
}

// CacheKey returns a stable identity for this resolver's configuration within
// the Program generation, or "" when the configuration is not cacheable.
func (r *ImportResolver) CacheKey() string {
	if r == nil || r.importResolverConfig == nil {
		return ""
	}
	return r.cacheKey
}

type importResolverConfigKey struct{ settings, cwd string }
type importResolverEnvironmentKey struct{ cwd string }
type importResolverPresetKey struct{ preset, cwd string }

func resolverConfigCacheKey(settings map[string]any, cwd string) string {
	if preset := resolverConfigPreset(settings); preset != "" {
		return "preset:" + preset + "\x00" + cwd
	}
	identity := resolverConfigIdentity(configuredResolvers(settings))
	core := settings["import/core-modules"]
	encoded, err := json.Marshal([2]any{identity, core})
	if err == nil && resolverConfigCacheable(identity) && resolverSettingCacheable(core) {
		return "json:" + string(encoded) + "\x00" + cwd
	}
	return ""
}

func NewImportResolver(ctx rule.RuleContext) *ImportResolver {
	cwd := ctx.ProcessCurrentDirectory()
	if cwd == "" {
		cwd = program.FromContext(&ctx).CurrentDirectory()
	}
	if env := ctx.Environment(); env != nil && (env.Settings != nil || len(ctx.Settings) == 0) {
		config := rule.CachedByEnvironment(ctx, importResolverEnvironmentKey{cwd}, func() *importResolverConfig {
			// compileImportResolverConfig depends solely on (env.Settings, cwd);
			// cache it on RuleEnvironment so multi-project runs share one
			// compiled resolver config across Programs without observing Program.
			compiled := compileImportResolverConfig(env.Settings, cwd)
			compiled.cacheKey = resolverConfigCacheKey(env.Settings, cwd)
			return compiled
		})
		return &ImportResolver{ctx: ctx, importResolverConfig: config}
	}
	settings := ctx.Settings
	build := func(cacheKey string) func() *importResolverConfig {
		return func() *importResolverConfig {
			compiled := compileImportResolverConfig(settings, cwd)
			compiled.cacheKey = cacheKey
			return compiled
		}
	}
	// Unbound Go contexts retain content-based caching and observe settings
	// mutations when constructing another resolver.
	var config *importResolverConfig
	if preset := resolverConfigPreset(settings); preset != "" {
		config = program.CachedByProgram(ctx, importResolverPresetKey{preset, cwd}, build("preset:"+preset+"\x00"+cwd))
	} else {
		identity := resolverConfigIdentity(configuredResolvers(settings))
		core := settings["import/core-modules"]
		encoded, err := json.Marshal([2]any{identity, core})
		if err == nil && resolverConfigCacheable(identity) && resolverSettingCacheable(core) {
			key := string(encoded)
			config = program.CachedByProgram(ctx, importResolverConfigKey{key, cwd}, build("json:"+key+"\x00"+cwd))
		} else {
			// Preserve non-JSON and custom Go representations without caching an
			// incomplete identity.
			config = build("")()
		}
	}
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
	for _, entry := range r.resolvers {
		if entry.name == "typescript" || entry.name == "eslint-import-resolver-typescript" {
			r.hasTSResolver = true
			break
		}
	}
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
	return r.resolveName(nil, name, source)
}

// ResolveNameWithFS runs the same resolver chain against a custom filesystem
// view without consulting or populating the Program's resolution caches.
func (r *ImportResolver) ResolveNameWithFS(fsys vfs.FS, name string, source modules.Source) (string, bool, string) {
	return r.resolveName(fsys, name, source)
}

type resolvedNameCacheKey struct {
	prog           *program.Program
	cfg            *importResolverConfig
	name           string
	mode           core.ResolutionMode
	hasLiteralSpec bool
}

type resolvedNameDirCacheKey struct {
	cfgKey             string
	sourceDir          string
	resolvedDir        string
	redirectConfigPath string
	name               string
	mode               core.ResolutionMode
	hasLiteralSpec     bool
	isDeclFile         bool
	ownsFile           bool
}

type resolvedNameResult struct {
	path string
	ok   bool
	err  string
}

type resolvedTypeScriptCacheKey struct {
	prog           *program.Program
	name           string
	mode           core.ResolutionMode
	hasLiteralSpec bool
}

type resolvedTypeScriptDirCacheKey struct {
	sourceDir          string
	resolvedDir        string
	redirectConfigPath string
	name               string
	mode               core.ResolutionMode
	hasLiteralSpec     bool
	isDeclFile         bool
}

type resolvedTypeScriptResult struct {
	path string
	ok   bool
}

type realContainingFileCacheKey struct {
	prog     *program.Program
	fileName string
}

type realDirCacheKey string

func (r *ImportResolver) resolveName(fsys vfs.FS, name string, source modules.Source) (string, bool, string) {
	if slices.Contains(r.core, name) {
		return "", true, ""
	}
	if r.err != "" {
		return "", false, r.err
	}
	if len(r.resolvers) == 0 {
		return "", false, ""
	}
	switch r.resolvers[0].name {
	case "node", "eslint-import-resolver-node", "typescript", "eslint-import-resolver-typescript":
		if modules.IsNodeBuiltin(name) {
			return "", true, ""
		}
	default:
		return "", false, "unable to load resolver \"" + r.resolvers[0].name + "\"."
	}
	if fsys != nil || r.ctx.SourceFile == nil || name == "" {
		return r.resolveNameUncached(fsys, name, source)
	}
	p := program.FromContext(&r.ctx)
	specifier := source.Specifier()
	hasLiteralSpec := specifier != nil && ast.IsStringLiteralLike(specifier)
	if p.IsValid() && r.cacheKey != "" && len(r.ctx.SourceFile.AmbientModuleNames) == 0 {
		sourceDir := r.ctx.SourceFile.FileName().Directory().AsString()
		resolvedDir := sourceDir
		var redirectConfigPath string
		var ownsFile bool
		var mode core.ResolutionMode
		var keyHasLiteralSpec bool
		var isDeclFile bool
		if r.hasTSResolver {
			ownsFile = p.OwnsSourceFile(r.ctx.SourceFile)
			isDeclFile = r.ctx.SourceFile.IsDeclarationFile
			keyHasLiteralSpec = hasLiteralSpec
			if hasLiteralSpec {
				mode = p.ResolutionMode(r.ctx.SourceFile, specifier)
			}
			if ownsFile {
				redirect, options, fileName := p.ResolutionProjectFor(r.ctx.SourceFile)
				if fileName != "" {
					resolvedDir = tspath.GetDirectoryPath(fileName)
				}
				redirectConfigPath = effectiveConfigPath(redirect, options)
			}
		}
		res := program.Cached(p, resolvedNameDirCacheKey{
			cfgKey:             r.cacheKey,
			sourceDir:          strings.Clone(sourceDir),
			resolvedDir:        strings.Clone(resolvedDir),
			redirectConfigPath: strings.Clone(redirectConfigPath),
			name:               strings.Clone(name),
			mode:               mode,
			hasLiteralSpec:     keyHasLiteralSpec,
			isDeclFile:         isDeclFile,
			ownsFile:           ownsFile,
		}, func() resolvedNameResult {
			resolvedPath, ok, errMsg := r.resolveNameUncached(nil, name, source)
			return resolvedNameResult{
				path: strings.Clone(resolvedPath),
				ok:   ok,
				err:  strings.Clone(errMsg),
			}
		})
		return res.path, res.ok, res.err
	}
	mode := core.ResolutionModeNone
	if hasLiteralSpec {
		mode = p.ResolutionMode(r.ctx.SourceFile, specifier)
	}
	res := rule.CachedByFile(r.ctx, resolvedNameCacheKey{
		prog:           p,
		cfg:            r.importResolverConfig,
		name:           name,
		mode:           mode,
		hasLiteralSpec: hasLiteralSpec,
	}, func() resolvedNameResult {
		resolvedPath, ok, errMsg := r.resolveNameUncached(nil, name, source)
		return resolvedNameResult{path: resolvedPath, ok: ok, err: errMsg}
	})
	return res.path, res.ok, res.err
}

func (r *ImportResolver) resolveNameUncached(fsys vfs.FS, name string, source modules.Source) (string, bool, string) {
	for _, resolver := range r.resolvers {
		switch resolver.name {
		case "node", "eslint-import-resolver-node":
			if modules.IsNodeBuiltin(name) {
				return "", true, ""
			}
			p := program.FromContext(&r.ctx)
			fileName := r.ctx.SourceFile.FileName().AsString()
			if !resolver.options.PreserveSymlinks() {
				// Node resolves from the real importer directory as well as
				// returning the real target when symlink preservation is off.
				if fsys == nil {
					fileName = realContainingFileCached(r.ctx, p, fileName)
				} else {
					fileName = realContainingFileWithFS(fsys, fileName)
				}
			}
			var result moduleresolver.Result
			if fsys == nil {
				result = resolver.options.Resolve(p, name, fileName)
			} else {
				result = resolver.options.ResolveWithFS(p, fsys, name, fileName)
			}
			if result.Error == "" {
				return result.Path, true, ""
			}
		case "typescript", "eslint-import-resolver-typescript":
			if modules.IsNodeBuiltin(name) {
				return "", true, ""
			}
			if path, ok := resolveTypeScript(r.ctx, fsys, name, source); ok {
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
var typescriptFallbackConditions = []string{"types", "import", "esm2020", "es2020", "es2015", "require", "node", "node-addons", "browser", "default"}

func typescriptFallbackConfig(noSelfRef bool) moduleresolver.Options {
	return moduleresolver.Options{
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
		Conditions:          typescriptFallbackConditions,
		Modules:             []string{"node_modules"},
		LiteralPaths:        true,
		PreserveSymlinks:    true,
		NodeMain:            true,
		AliasPackageTargets: true,
		NoSelfReference:     noSelfRef,
	}
}

var (
	typescriptFallbackOptions          = moduleresolver.PrepareOptions(typescriptFallbackConfig(false))
	typescriptNoSelfRefFallbackOptions = moduleresolver.PrepareOptions(typescriptFallbackConfig(true))
)

type parsedPathsKey struct{ configPath string }
type noPathsResolverKey struct{ configPath string }
type fsNoPathsResolverKey struct {
	fsKey      any
	configPath string
}
type tsModuleResolverKey struct{ fsKey any }
type pathCandidateResolverKey struct{ configPath string }
type fsPathCandidateResolverKey struct {
	fsKey      any
	configPath string
}

// cacheableFS lets reusable filtered VFS views opt into generation-scoped
// resolver caching with a comparable key.
type cacheableFS interface {
	vfs.FS
	fsCacheKey() any
}

// rebasedFS lets a filtered VFS view swap its underlying filesystem (such as
// layering over Program.ResolutionFS for TypeScript project-reference
// declaration redirects) while retaining its filter and cache identity.
type rebasedFS interface {
	withBaseFS(base vfs.FS) vfs.FS
}

func optionsConfigPath(options *core.CompilerOptions) string {
	if options == nil {
		return ""
	}
	return options.ConfigFilePath.AsString()
}

func effectiveConfigPath(redirect module.ResolvedProjectReference, options *core.CompilerOptions) string {
	if redirect != nil && redirect.CompilerOptions() != nil {
		if cfg := redirect.ConfigName().AsString(); cfg != "" {
			return cfg
		}
	}
	return optionsConfigPath(options)
}

func isDisallowedArbitraryExtension(options *core.CompilerOptions, sourceFile *ast.SourceFile, ext string) bool {
	allowArbitrary := options.AllowArbitraryExtensions.IsTrue() || sourceFile.IsDeclarationFile
	return !allowArbitrary && tspath.ExtensionIsTs(ext) && !tspath.ExtensionIsOneOf(ext, tspath.SupportedTSExtensionsFlat)
}

// resolutionHost stores only filesystem and cwd so cached resolvers inside
// program.Cached never hold a strong reference back to *program.Program.
type resolutionHost struct {
	fs               vfs.FS
	currentDirectory tspath.RootedDirectoryPath
}

func (h resolutionHost) FS() vfs.FS                                      { return h.fs }
func (h resolutionHost) GetCurrentDirectory() tspath.RootedDirectoryPath { return h.currentDirectory }

func rootedDirectoryPath(dir string) tspath.RootedDirectoryPath {
	if rooted, ok := tspath.TryRootedPathFromAbsolute(dir); ok {
		return tspath.RootedDirectoryPath(rooted)
	}
	return ""
}

func parsedPathsPatterns(p *program.Program, redirect module.ResolvedProjectReference, options *core.CompilerOptions) *module.ParsedPatterns {
	return program.Cached(p, parsedPathsKey{effectiveConfigPath(redirect, options)}, func() *module.ParsedPatterns {
		return module.TryParsePatterns(options.Paths)
	})
}

func resolveFS(p *program.Program, fsys vfs.FS) vfs.FS {
	if fsys != nil {
		return fsys
	}
	return p.FS()
}

func tsResolutionFS(p *program.Program, fsys vfs.FS) vfs.FS {
	if fsys == nil {
		if resFS := p.ResolutionFS(); resFS != nil {
			return resFS
		}
		return p.FS()
	}
	if rf, ok := fsys.(rebasedFS); ok {
		if resFS := p.ResolutionFS(); resFS != nil && resFS != p.FS() {
			return rf.withBaseFS(resFS)
		}
	}
	return fsys
}

func newNoPathsResolver(fsys vfs.FS, currentDirectory string, options *core.CompilerOptions, contentMappers *module.ContentMapperResolution) module.Resolver {
	var cloned *core.CompilerOptions
	if options != nil {
		cloned = options.Clone()
	} else {
		cloned = &core.CompilerOptions{}
	}
	cloned.Paths = nil
	cloned.PathsBasePath = ""
	cloned.RootDirs = nil
	cloned.TraceResolution = core.TSFalse
	return programresolver.NewProgramModuleResolver(module.ResolverOptions{
		Host:            resolutionHost{fs: fsys, currentDirectory: rootedDirectoryPath(currentDirectory)},
		CompilerOptions: cloned,
		ContentMappers:  contentMappers,
	})
}

func noPathsResolver(p *program.Program, redirect module.ResolvedProjectReference, options *core.CompilerOptions) module.Resolver {
	return program.Cached(p, noPathsResolverKey{effectiveConfigPath(redirect, options)}, func() module.Resolver {
		return newNoPathsResolver(tsResolutionFS(p, nil), p.CurrentDirectory(), options, p.ContentMapperResolutionFor(redirect))
	})
}

func noPathsResolverWithFS(p *program.Program, fsys vfs.FS, redirect module.ResolvedProjectReference, options *core.CompilerOptions) module.Resolver {
	if fsys == nil {
		return noPathsResolver(p, redirect, options)
	}
	if cf, ok := fsys.(cacheableFS); ok {
		return program.Cached(p, fsNoPathsResolverKey{cf.fsCacheKey(), effectiveConfigPath(redirect, options)}, func() module.Resolver {
			return newNoPathsResolver(tsResolutionFS(p, fsys), p.CurrentDirectory(), options, p.ContentMapperResolutionFor(redirect))
		})
	}
	return newNoPathsResolver(tsResolutionFS(p, fsys), p.CurrentDirectory(), options, p.ContentMapperResolutionFor(redirect))
}

func pathCandidateResolver(p *program.Program, redirect module.ResolvedProjectReference, options *core.CompilerOptions) *module.DefaultResolver {
	return program.Cached(p, pathCandidateResolverKey{effectiveConfigPath(redirect, options)}, func() *module.DefaultResolver {
		return moduleresolver.NewPathAliasCandidateResolver(tsResolutionFS(p, nil), p.CurrentDirectory(), options, p.ContentMapperResolutionFor(redirect))
	})
}

func pathCandidateResolverWithFS(p *program.Program, fsys vfs.FS, redirect module.ResolvedProjectReference, options *core.CompilerOptions) *module.DefaultResolver {
	if fsys == nil {
		return pathCandidateResolver(p, redirect, options)
	}
	if cf, ok := fsys.(cacheableFS); ok {
		return program.Cached(p, fsPathCandidateResolverKey{cf.fsCacheKey(), effectiveConfigPath(redirect, options)}, func() *module.DefaultResolver {
			return moduleresolver.NewPathAliasCandidateResolver(tsResolutionFS(p, fsys), p.CurrentDirectory(), options, p.ContentMapperResolutionFor(redirect))
		})
	}
	return moduleresolver.NewPathAliasCandidateResolver(tsResolutionFS(p, fsys), p.CurrentDirectory(), options, p.ContentMapperResolutionFor(redirect))
}

func tsModuleResolverWithFS(p *program.Program, fsys vfs.FS) module.Resolver {
	build := func() module.Resolver {
		var cloned *core.CompilerOptions
		if rootOptions := p.Options(); rootOptions != nil {
			cloned = rootOptions.Clone()
		} else {
			cloned = &core.CompilerOptions{}
		}
		cloned.TraceResolution = core.TSFalse
		return programresolver.NewProgramModuleResolver(module.ResolverOptions{
			Host:            resolutionHost{fs: tsResolutionFS(p, fsys), currentDirectory: rootedDirectoryPath(p.CurrentDirectory())},
			CompilerOptions: cloned,
			ContentMappers:  p.ContentMapperResolutionFor(nil),
		})
	}
	if cf, ok := fsys.(cacheableFS); ok {
		return program.Cached(p, tsModuleResolverKey{cf.fsCacheKey()}, build)
	}
	return build()
}

func resolveTSModule(
	p *program.Program,
	fsys vfs.FS,
	sourceFile *ast.SourceFile,
	redirect module.ResolvedProjectReference,
	fileName, candidateName string,
	source modules.Source,
) (string, bool) {
	if fsys == nil {
		resolved, _, ok := p.ResolveModuleNameAt(sourceFile, candidateName, source)
		return resolved, ok
	}
	specifier := source.Specifier()
	if specifier == nil || !ast.IsStringLiteralLike(specifier) {
		return "", false
	}
	rootedFile, ok := tspath.TryRootedFilePathFromAbsolute(fileName)
	if !ok {
		return "", false
	}
	resolver := tsModuleResolverWithFS(p, fsys)
	resolved, _, _ := resolver.ResolveModuleName(candidateName, rootedFile, p.ResolutionMode(sourceFile, specifier), redirect)
	if resolved == nil || !resolved.IsResolved() {
		return "", false
	}
	return resolved.ResolvedFileName.AsString(), true
}

// resolveSymlinkPreservingCaseWithFS resolves symlinks like tsgo's
// getOriginalAndResolvedFileName: when Realpath differs only in casing on a
// case-insensitive filesystem, retain the authored path so import/no-unresolved
// can still report case mismatches.
func resolveSymlinkPreservingCaseWithFS(p *program.Program, fsys vfs.FS, filePath string) string {
	normalized := tspath.NormalizePath(filePath)
	rootedPath, ok := tspath.TryRootedPathFromAbsolute(filePath)
	if !ok {
		return normalized
	}
	realPath := fsys.Realpath(rootedPath).AsString()
	if realPath == "" {
		return normalized
	}
	if tspath.ComparePaths(filePath, realPath, fsys.CaseSensitivity()) == 0 {
		return normalized
	}
	return tspath.NormalizePath(realPath)
}

func realContainingFile(p *program.Program, fileName string) string {
	return realContainingFileWithFS(p.FS(), fileName)
}

func realContainingFileCached(ctx rule.RuleContext, p *program.Program, fileName string) string {
	if p.IsValid() && p.FS() != nil {
		dir := tspath.GetDirectoryPath(fileName)
		realDir := program.CachedByFS(p, realDirCacheKey(strings.Clone(dir)), func() string {
			if rootedDir, ok := tspath.TryRootedPathFromAbsolute(dir); ok {
				if rp := p.FS().Realpath(rootedDir).AsString(); rp != "" {
					return strings.Clone(rp)
				}
			}
			return strings.Clone(dir)
		})
		return tspath.ResolvePath(realDir, tspath.GetBaseFileName(fileName))
	}
	return rule.CachedByFile(ctx, realContainingFileCacheKey{prog: p, fileName: fileName}, func() string {
		return realContainingFile(p, fileName)
	})
}

func realContainingFileWithFS(fsys vfs.FS, fileName string) string {
	dir := tspath.GetDirectoryPath(fileName)
	if fsys != nil {
		if rootedDir, ok := tspath.TryRootedPathFromAbsolute(dir); ok {
			if realDir := fsys.Realpath(rootedDir).AsString(); realDir != "" {
				dir = realDir
			}
		}
	}
	return tspath.ResolvePath(dir, tspath.GetBaseFileName(fileName))
}

func hasPOSIXBackslash(baseDir, request string) bool {
	return strings.Contains(request, `\`) && tspath.GetRootLength(baseDir) == 1
}

func resolveBaseURL(p *program.Program, options *core.CompilerOptions) string {
	if options == nil {
		return ""
	}
	baseURL := options.BaseUrl.AsString() //nolint:staticcheck // eslint-import-resolver-typescript still resolves baseUrl and expands paths relative to it.
	if baseURL == "" {
		return ""
	}
	if tspath.IsRootedDiskPath(baseURL) {
		return tspath.NormalizePath(baseURL)
	}
	base := ""
	if options.ConfigFilePath != "" {
		base = tspath.GetDirectoryPath(options.ConfigFilePath.AsString())
	} else if p.CurrentDirectory() != "" {
		base = p.CurrentDirectory()
	} else {
		base = options.PathsBasePath.AsString()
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

func tsContainingFileWithFS(ctx rule.RuleContext, p *program.Program, fsys vfs.FS, options *core.CompilerOptions, fileName string) string {
	if options != nil && options.PreserveSymlinks.IsTrue() {
		return fileName
	}
	if fsys == nil {
		return realContainingFileCached(ctx, p, fileName)
	}
	return realContainingFileWithFS(fsys, fileName)
}

func resolveFallbackWithFS(p *program.Program, fsys vfs.FS, options *core.CompilerOptions, containingFile, request string) (string, bool) {
	return resolvePreparedFallbackWithFS(p, fsys, options, typescriptFallbackOptions, containingFile, request)
}

func resolvePreparedFallbackWithFS(p *program.Program, fsys vfs.FS, options *core.CompilerOptions, prepared *moduleresolver.PreparedOptions, containingFile, request string) (string, bool) {
	var result moduleresolver.Result
	if fsys == nil {
		result = prepared.Resolve(p, request, containingFile)
	} else {
		result = prepared.ResolveWithFS(p, fsys, request, containingFile)
	}
	if result.Error != "" || result.Path == "" {
		return "", false
	}
	if options != nil && options.PreserveSymlinks.IsTrue() {
		return tspath.NormalizePath(result.Path), true
	}
	return resolveSymlinkPreservingCaseWithFS(p, resolveFS(p, fsys), result.Path), true
}

func matchPathsPattern(p *program.Program, redirect module.ResolvedProjectReference, options *core.CompilerOptions, candidateName string) pathsMatchInfo {
	if options == nil || options.Paths.Size() == 0 {
		return pathsMatchInfo{}
	}
	pattern := module.MatchPatternOrExact(parsedPathsPatterns(p, redirect, options), candidateName)
	if !pattern.IsValid() {
		return pathsMatchInfo{}
	}
	return pathsMatchInfo{
		matched:     true,
		patternText: pattern.Text,
		matchedText: pattern.MatchedText(candidateName),
	}
}

func resolvePathsAlias(p *program.Program, fsys vfs.FS, redirect module.ResolvedProjectReference, options *core.CompilerOptions, base, candidateName string) (string, pathsMatchInfo) {
	info := matchPathsPattern(p, redirect, options, candidateName)
	if !info.matched {
		return "", info
	}
	activeFS := tsResolutionFS(p, fsys)
	anchorFile := tspath.CombinePaths(base, "__rslint__.ts")
	for _, target := range options.Paths.GetOrZero(info.patternText) {
		subst := strings.Replace(target, "*", info.matchedText, 1)
		if hasPOSIXBackslash(base, subst) {
			continue
		}
		candidate := tspath.NormalizePath(tspath.CombinePaths(base, subst))
		if found, ok := resolveFallbackWithFS(p, fsys, options, anchorFile, candidate); ok {
			return found, info
		}
		dir := candidate
		if len(dir) > tspath.GetRootLength(dir) {
			dir = tspath.RemoveTrailingDirectorySeparator(dir)
		}
		if rootedDir, ok := tspath.TryRootedPathFromAbsolute(dir); ok && activeFS.DirectoryExists(tspath.RootedDirectoryPath(rootedDir)) {
			info.matchedDir = true
		}
	}
	return "", info
}

// ResolveTypeScript resolves a specifier through the TypeScript project and
// eslint-import-resolver-typescript's fallback for non-TypeScript assets.
func ResolveTypeScript(ctx rule.RuleContext, name string, source modules.Source) (string, bool) {
	return resolveTypeScript(ctx, nil, name, source)
}

// ResolveTypeScriptWithFS runs TypeScript resolution against a custom
// filesystem view without consulting or populating the unfiltered Program
// resolution caches.
func ResolveTypeScriptWithFS(ctx rule.RuleContext, fsys vfs.FS, name string, source modules.Source) (string, bool) {
	return resolveTypeScript(ctx, fsys, name, source)
}

func resolveTypeScript(ctx rule.RuleContext, fsys vfs.FS, name string, source modules.Source) (string, bool) {
	if ctx.SourceFile == nil || name == "" {
		return "", false
	}
	p := program.FromContext(&ctx)
	if !p.IsValid() || p.FS() == nil || !p.OwnsSourceFile(ctx.SourceFile) {
		return "", false
	}
	if fsys != nil {
		return resolveTypeScriptUncached(ctx, p, fsys, name, source)
	}
	specifier := source.Specifier()
	hasLiteralSpec := specifier != nil && ast.IsStringLiteralLike(specifier)
	mode := core.ResolutionModeNone
	if hasLiteralSpec {
		mode = p.ResolutionMode(ctx.SourceFile, specifier)
	}
	if len(ctx.SourceFile.AmbientModuleNames) == 0 {
		sourceDir := ctx.SourceFile.FileName().Directory().AsString()
		redirect, options, fileName := p.ResolutionProjectFor(ctx.SourceFile)
		resolvedDir := sourceDir
		if fileName != "" {
			resolvedDir = tspath.GetDirectoryPath(fileName)
		}
		redirectConfigPath := effectiveConfigPath(redirect, options)
		res := program.Cached(p, resolvedTypeScriptDirCacheKey{
			sourceDir:          strings.Clone(sourceDir),
			resolvedDir:        strings.Clone(resolvedDir),
			redirectConfigPath: strings.Clone(redirectConfigPath),
			name:               strings.Clone(name),
			mode:               mode,
			hasLiteralSpec:     hasLiteralSpec,
			isDeclFile:         ctx.SourceFile.IsDeclarationFile,
		}, func() resolvedTypeScriptResult {
			resolvedPath, ok := resolveTypeScriptUncached(ctx, p, nil, name, source)
			return resolvedTypeScriptResult{path: strings.Clone(resolvedPath), ok: ok}
		})
		return res.path, res.ok
	}
	res := rule.CachedByFile(ctx, resolvedTypeScriptCacheKey{
		prog:           p,
		name:           name,
		mode:           mode,
		hasLiteralSpec: hasLiteralSpec,
	}, func() resolvedTypeScriptResult {
		resolvedPath, ok := resolveTypeScriptUncached(ctx, p, nil, name, source)
		return resolvedTypeScriptResult{path: resolvedPath, ok: ok}
	})
	return res.path, res.ok
}

func resolveTypeScriptUncached(ctx rule.RuleContext, p *program.Program, fsys vfs.FS, name string, source modules.Source) (string, bool) {
	redirect, options, fileName := p.ResolutionProjectFor(ctx.SourceFile)
	if baseURL := resolveBaseURL(p, options); baseURL != "" {
		queryStripped := stripQuery(name)
		if queryStripped == "" {
			return "", false
		}
		if !strings.HasPrefix(queryStripped, ".") && !tspath.IsExternalModuleNameRelative(queryStripped) {
			return resolveWithBaseURL(ctx, p, fsys, redirect, options, fileName, name, queryStripped, baseURL, source)
		}
	}
	if strings.HasPrefix(name, "#") {
		return resolveTypeScriptHash(ctx, p, fsys, redirect, options, fileName, name, source)
	}
	if path, ok := resolveTSModule(p, fsys, ctx.SourceFile, redirect, fileName, name, source); ok {
		return path, true
	}
	return resolveTypeScriptFallback(ctx, p, fsys, redirect, options, fileName, name)
}

func resolveTypeScriptHash(
	ctx rule.RuleContext,
	p *program.Program,
	fsys vfs.FS,
	redirect module.ResolvedProjectReference,
	options *core.CompilerOptions,
	fileName, name string,
	source modules.Source,
) (string, bool) {
	queryStripped := stripQuery(name)
	if queryStripped == "" {
		return "", false
	}
	if options != nil && options.Paths.Size() > 0 {
		pathsBase := options.GetPathsBasePath(rootedDirectoryPath(p.CurrentDirectory())).AsString()
		allowArbitrary := options.AllowArbitraryExtensions.IsTrue() || ctx.SourceFile.IsDeclarationFile
		preferTSPaths := len(options.ModuleSuffixes) > 0 || allowArbitrary || p.ContentMapperResolutionFor(redirect) != nil
		if resolved, ok := tryWithFragment(queryStripped, func(candidateName string) (string, bool) {
			triedTSPaths := false
			if preferTSPaths {
				if info := matchPathsPattern(p, redirect, options, candidateName); info.matched {
					triedTSPaths = true
					if resolved, ok := resolveMatchedPathsTS(p, fsys, ctx.SourceFile, redirect, options, fileName, pathsBase, info, source); ok {
						return resolved, true
					}
				}
			}
			resolved, info := resolvePathsAlias(p, fsys, redirect, options, pathsBase, candidateName)
			if resolved != "" {
				return resolved, true
			}
			if info.matched && !triedTSPaths {
				return resolveMatchedPathsTS(p, fsys, ctx.SourceFile, redirect, options, fileName, pathsBase, info, source)
			}
			return "", false
		}); ok {
			return resolved, true
		}
	}
	return tryWithFragment(queryStripped, func(candidateName string) (string, bool) {
		return resolvePackageImport(ctx, p, fsys, ctx.SourceFile, redirect, options, fileName, candidateName, source)
	})
}

func resolveMatchedPathsTS(
	p *program.Program,
	fsys vfs.FS,
	sourceFile *ast.SourceFile,
	redirect module.ResolvedProjectReference,
	options *core.CompilerOptions,
	fileName, pathsBase string,
	info pathsMatchInfo,
	source modules.Source,
) (string, bool) {
	specifier := source.Specifier()
	if !info.matched || specifier == nil || !ast.IsStringLiteralLike(specifier) {
		return "", false
	}
	allowArbitrary := options.AllowArbitraryExtensions.IsTrue() || sourceFile.IsDeclarationFile
	if !allowArbitrary && len(options.ModuleSuffixes) == 0 && !info.matchedDir && p.ContentMapperResolutionFor(redirect) == nil {
		return "", false
	}
	activeFS := tsResolutionFS(p, fsys)
	mode := p.ResolutionMode(sourceFile, specifier)
	resolver := pathCandidateResolverWithFS(p, fsys, redirect, options)
	for _, target := range options.Paths.GetOrZero(info.patternText) {
		subst := strings.Replace(target, "*", info.matchedText, 1)
		if hasPOSIXBackslash(pathsBase, subst) {
			continue
		}
		candidate := tspath.NormalizePath(tspath.CombinePaths(pathsBase, subst))
		// Match tsgo tryLoadModuleUsingPaths + tryFile: when the pattern target names
		// an explicit extension, probe moduleSuffixes using the expanded candidate's
		// full extension so `*.ts` + `card.d` -> `card.d.ts` inserts suffixes before `.d.ts`.
		if tspath.TryGetExtensionFromPath(target) != "" && len(options.ModuleSuffixes) > 0 {
			if ext := tspath.TryGetExtensionFromPath(candidate); ext != "" {
				stem := tspath.RemoveExtension(candidate, ext)
				for _, suffix := range options.ModuleSuffixes {
					probe := stem + suffix + ext
					if rootedProbe, ok := tspath.TryRootedFilePathFromAbsolute(probe); ok && activeFS.FileExists(rootedProbe) {
						if !options.PreserveSymlinks.IsTrue() {
							probe = resolveSymlinkPreservingCaseWithFS(p, activeFS, probe)
						}
						return probe, true
					}
				}
			}
		}
		if rootedFile, ok := tspath.TryRootedFilePathFromAbsolute(fileName); ok {
			if resolved := moduleresolver.ResolvePathAliasCandidate(resolver, candidate, rootedFile, mode); resolved != nil && resolved.IsResolved() && !isDisallowedArbitraryExtension(options, sourceFile, resolved.Extension) {
				resolvedPath := resolved.ResolvedFileName.AsString()
				if !options.PreserveSymlinks.IsTrue() {
					resolvedPath = resolveSymlinkPreservingCaseWithFS(p, activeFS, resolvedPath)
				}
				return resolvedPath, true
			}
		}
	}
	return "", false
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
	fsys vfs.FS,
	redirect module.ResolvedProjectReference,
	options *core.CompilerOptions,
	fileName, name, queryStripped, baseURL string,
	source modules.Source,
) (string, bool) {
	baseAnchor := tspath.CombinePaths(baseURL, "__rslint__.ts")
	tryLocal := func(candidateName string) (string, pathsMatchInfo, bool) {
		resolved, info := resolvePathsAlias(p, fsys, redirect, options, baseURL, candidateName)
		if resolved != "" {
			return resolved, info, true
		}
		if hasPOSIXBackslash(baseURL, candidateName) {
			return "", info, false
		}
		found, ok := resolveFallbackWithFS(p, fsys, options, baseAnchor, tspath.NormalizePath(tspath.CombinePaths(baseURL, candidateName)))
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
			if typesPath, ok := resolveFallbackWithFS(p, fsys, options, tsContainingFileWithFS(ctx, p, fsys, options, fileName), typesName); ok {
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
		if resolved, ok := resolveMatchedPathsTS(p, fsys, ctx.SourceFile, redirect, options, fileName, baseURL, info, source); ok {
			return resolved, true
		}
		if hasPOSIXBackslash(baseURL, candidateName) {
			return "", false
		}
		if strings.HasPrefix(candidateName, "#") {
			return resolvePackageImport(ctx, p, fsys, ctx.SourceFile, redirect, options, fileName, candidateName, source)
		}
		if options.Paths.Size() == 0 || (!info.matched && name == candidateName) {
			if resolved, ok := resolveTSModule(p, fsys, ctx.SourceFile, redirect, fileName, candidateName, source); ok {
				return resolved, true
			}
			return "", false
		}
		if !hasSpecifier {
			return "", false
		}
		if rootedFile, ok := tspath.TryRootedFilePathFromAbsolute(fileName); ok {
			if resolved, _, _ := noPathsResolverWithFS(p, fsys, redirect, options).ResolveModuleName(candidateName, rootedFile, p.ResolutionMode(ctx.SourceFile, specifier), nil); resolved != nil && resolved.IsResolved() && !isDisallowedArbitrary(resolved.Extension) {
				return resolved.ResolvedFileName.AsString(), true
			}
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
	if strings.HasPrefix(queryStripped, "#") {
		return "", false
	}

	containingFile := tsContainingFileWithFS(ctx, p, fsys, options, fileName)
	return tryWithFragment(queryStripped, func(candidateName string) (string, bool) {
		return resolveFallbackWithFS(p, fsys, options, containingFile, candidateName)
	})
}

func resolveTypeScriptFallback(ctx rule.RuleContext, p *program.Program, fsys vfs.FS, redirect module.ResolvedProjectReference, options *core.CompilerOptions, fileName, name string) (string, bool) {
	queryStripped := stripQuery(name)
	if queryStripped == "" {
		return "", false
	}
	var cachedContainingFile string
	containingFile := func() string {
		if cachedContainingFile == "" {
			cachedContainingFile = tsContainingFileWithFS(ctx, p, fsys, options, fileName)
		}
		return cachedContainingFile
	}
	return tryWithFragment(queryStripped, func(candidateName string) (string, bool) {
		if options != nil && options.Paths.Size() > 0 && !strings.HasPrefix(candidateName, ".") && !tspath.IsExternalModuleNameRelative(candidateName) {
			// A matched pattern's targets are tried in order before package lookup.
			if resolved, _ := resolvePathsAlias(p, fsys, redirect, options, options.GetPathsBasePath(rootedDirectoryPath(p.CurrentDirectory())).AsString(), candidateName); resolved != "" {
				return resolved, true
			}
		}
		if tspath.IsExternalModuleNameRelative(candidateName) && hasPOSIXBackslash(tspath.GetDirectoryPath(fileName), candidateName) {
			return "", false
		}
		return resolveFallbackWithFS(p, fsys, options, containingFile(), candidateName)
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
	sourceFileName := r.ctx.SourceFile.FileName().AsString()
	switch path.Ext(sourceFileName) {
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
	pkg := packagejson.Read(program.FromContext(&r.ctx), packageRoot)
	if pkg == nil || !plainExports(pkg.Field("exports")) {
		return false
	}
	require := source.Kind() == modules.ModuleReferenceRequire
	if !require && path.Ext(sourceFileName) == ".cjs" {
		return false
	}
	if require {
		// tsgo can mark .cjs as an external module with a synthetic SourceFile
		// indicator. Only authored ESM syntax excludes Node's ordinary require.
		if path.Ext(sourceFileName) == ".mjs" || r.ctx.SourceFile.ExternalModuleIndicator != nil && r.ctx.SourceFile.ExternalModuleIndicator.Kind != ast.KindSourceFile {
			return false
		}
		if path.Ext(sourceFileName) == ".js" {
			owner := packagejson.FindNearest(program.FromContext(&r.ctx), sourceFileName)
			if owner != nil && owner.Field("type") == "module" {
				return false
			}
		}
		callee := utils.ESTreeCallCallee(source.Declaration().AsCallExpression().Expression)
		if r.ctx.Refs != nil && r.ctx.Refs.ResolveInFile(callee) != nil {
			return false
		}
	}
	options := defaultNodeImportResolveOptions
	if require {
		options = defaultNodeRequireResolveOptions
	}
	// Default Node resolves relative to the real importer directory and
	// canonicalizes symlinks. Do not compare two merely equal lexical spellings.
	p := program.FromContext(&r.ctx)
	fileName := realContainingFileCached(r.ctx, p, sourceFileName)
	original := options.Resolve(p, imported, fileName)
	if original.Error != "" || original.Path == "" || original.ResourceSuffix != "" {
		return false
	}
	switch path.Ext(original.Path) {
	case ".js", ".cjs", ".mjs":
	default:
		return false
	}
	proposed := options.Resolve(p, candidate, fileName)
	return proposed.Error == "" && proposed.Path == original.Path && proposed.ResourceSuffix == ""
}

var (
	defaultNodeImportResolveOptions = moduleresolver.PrepareOptions(moduleresolver.Options{
		Extensions:     []string{".js", ".json", ".node"},
		Conditions:     []string{"node", "import"},
		MainFields:     []moduleresolver.MainField{{Name: []string{"main"}, ForceRelative: true}},
		MainFiles:      []string{"index"},
		NodeMain:       true,
		NodeExports:    true,
		FullySpecified: true,
		NoDirectory:    true,
	})
	defaultNodeRequireResolveOptions = moduleresolver.PrepareOptions(moduleresolver.Options{
		Extensions:   []string{".js", ".json", ".node"},
		Conditions:   []string{"node", "require"},
		MainFields:   []moduleresolver.MainField{{Name: []string{"main"}, ForceRelative: true}},
		MainFiles:    []string{"index"},
		NodeMain:     true,
		NodeExports:  true,
		LiteralPaths: true,
	})
)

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
