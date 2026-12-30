// cspell:ignore jsxdev
package nodeutil

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
	"github.com/web-infra-dev/rslint/internal/utils/moduleresolver"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
	"github.com/web-infra-dev/rslint/internal/utils/tsconfig"
)

var npmSpecifier = esregexp.MustCompile(`^(@[\w~-][\w.~-]*/)?[\w~-][\w.~-]*`, "")

// ImportVisitorOptions selects which literal imports the rule checks.
// IgnoreTypeImport applies to import declarations, not type-only re-exports.
type ImportVisitorOptions struct {
	IncludeCore      bool
	IgnoreTypeImport bool
}

// VisitImports shares the literal import/export shapes used by the Node rules.
func VisitImports(ctx rule.RuleContext, options ImportVisitorOptions, check func(*ast.Node, string, bool)) rule.RuleListeners {
	visit := func(source *ast.Node, typeOnly bool) {
		if source == nil {
			return
		}
		switch source.Kind {
		case ast.KindStringLiteral, ast.KindBigIntLiteral, ast.KindNumericLiteral,
			ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword, ast.KindRegularExpressionLiteral:
			// Only ESTree literals qualify. The shared helper preserves JS
			// number rounding, BigInt values and canonical regexp flags.
		default:
			return
		}
		specifier, _ := utils.GetStaticExpressionValue(source)
		specifier, _, _ = strings.Cut(specifier, "!")
		if !options.IncludeCore && modules.IsNodeBuiltin(specifier) {
			return
		}
		check(source, specifier, typeOnly)
	}
	return rule.RuleListeners{
		rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
			for _, source := range modules.Collect(ctx.SourceFile, modules.ESModuleReferences) {
				node, specifier := source.Declaration(), source.Specifier()
				typeOnly := false
				switch node.Kind {
				case ast.KindImportDeclaration:
					declaration := node.AsImportDeclaration()
					typeOnly = declaration.ImportClause != nil && declaration.ImportClause.AsImportClause().IsTypeOnly()
					if options.IgnoreTypeImport && typeOnly {
						continue
					}
				case ast.KindExportDeclaration:
					typeOnly = node.AsExportDeclaration().IsTypeOnly
				case ast.KindCallExpression:
					// ESTree removes parentheses and JSDoc casts, but retains TS wrappers.
					specifier = utils.ESTreeRuntimeExpression(specifier)
				default:
					continue
				}
				visit(specifier, typeOnly)
			}
		},
	}
}

// isImportURL identifies the URL imports exempted by eslint-plugin-n.
func isImportURL(specifier string) bool {
	return strings.HasPrefix(specifier, "data:") || strings.HasPrefix(specifier, "http://") || strings.HasPrefix(specifier, "https://")
}

// ImportModuleName returns the npm package root after removing loader params.
// Builtins, relative/absolute paths, import maps and URL imports have no npm name.
func ImportModuleName(specifier string) (name, resource string) {
	resource, _, _ = strings.Cut(specifier, "!")
	if strings.HasPrefix(resource, ".") || strings.HasPrefix(resource, "/") || strings.HasPrefix(resource, `\`) || modules.IsNodeBuiltin(resource) || isImportURL(resource) || !npmSpecifier.Test(resource) {
		return "", resource
	}
	name, _ = module.ParsePackageName(resource)
	return name, resource
}

// HasTypeScriptAlias preserves upstream's prefix exemption for compiler paths.
// Config parsing reuses tsgo and reads through the Program's filesystem.
func HasTypeScriptAlias(p *program.Program, fileName, name string) bool {
	if !tspath.HasTSFileExtension(fileName) {
		return false
	}
	options := tsconfig.FindNearest(p, fileName)
	if options == nil || options.Paths == nil {
		return false
	}
	for alias := range options.Paths.Keys() {
		if strings.HasPrefix(name, strings.TrimRight(alias, `/\*`)) {
			return true
		}
	}
	return false
}

// ImportResolveError checks actual targets, including TypeScript path aliases.
// Extraneous-dependency rules intentionally use HasTypeScriptAlias instead:
// their upstream contract exempts an alias even when its target is missing.
func ImportResolveError(p *program.Program, name, fileName string, typeOnly bool, options moduleresolver.Options) string {
	return resolveImportWithPolicy(p, name, fileName, typeOnly, options, true).Error
}

// PreparedImportResolveError checks actual targets using an immutable
// *moduleresolver.PreparedOptions snapshot without re-validating Options fields.
func PreparedImportResolveError(p *program.Program, name, fileName string, typeOnly bool, options *moduleresolver.PreparedOptions) string {
	return resolvePreparedImport(p, name, fileName, typeOnly, options, true).Error
}

// RequireResolveError checks CommonJS targets, including directory entries and
// TypeScript aliases. Builtins are exempt even when resolver aliases are set.
func RequireResolveError(p *program.Program, name, fileName string, options moduleresolver.Options) string {
	if modules.IsNodeBuiltin(name) {
		return ""
	}
	return resolveWithTypeScriptAliases(p, name, fileName, options, true).Error
}

// PreparedRequireResolveError checks CommonJS targets using an immutable
// *moduleresolver.PreparedOptions snapshot without re-validating Options fields.
func PreparedRequireResolveError(p *program.Program, name, fileName string, options *moduleresolver.PreparedOptions) string {
	if modules.IsNodeBuiltin(name) {
		return ""
	}
	return resolvePrepared(p, options, name, fileName, false, true).Error
}

// ImportFilePath supplies the target for import rules. Missing
// local imports retain their lexical path; unresolved packages have no path.
func ImportFilePath(p *program.Program, name, fileName string, typeOnly bool, options moduleresolver.Options) string {
	resolved := resolveImportWithPolicy(p, name, fileName, typeOnly, options, false)
	return moduleFilePath(name, fileName, resolved)
}

// PreparedImportFilePath supplies the target for import rules using an
// immutable *moduleresolver.PreparedOptions snapshot.
func PreparedImportFilePath(p *program.Program, name, fileName string, typeOnly bool, options *moduleresolver.PreparedOptions) string {
	resolved := resolvePreparedImport(p, name, fileName, typeOnly, options, false)
	return moduleFilePath(name, fileName, resolved)
}

// RequireFilePath uses CommonJS directory and alias resolution for restrictions.
// Missing local targets share the import rule's lexical-path fallback.
func RequireFilePath(p *program.Program, name, fileName string, options moduleresolver.Options) string {
	resolved := resolveWithTypeScriptAliases(p, name, fileName, options, false)
	return moduleFilePath(name, fileName, resolved)
}

// PreparedRequireFilePath uses CommonJS directory and alias resolution with an
// immutable *moduleresolver.PreparedOptions snapshot.
func PreparedRequireFilePath(p *program.Program, name, fileName string, options *moduleresolver.PreparedOptions) string {
	resolved := resolvePrepared(p, options, name, fileName, false, false)
	return moduleFilePath(name, fileName, resolved)
}

func moduleFilePath(name, fileName string, resolved moduleresolver.Result) string {
	if resolved.Path != "" {
		if isImportURL(name) {
			return resolved.Path
		}
		// Only diagnostic matching uses host paths, never VFS lookups.
		return filepath.FromSlash(resolved.Path) + resolved.ResourceSuffix
	}
	if tspath.PathIsRelative(name) || strings.HasPrefix(name, "/") || strings.HasPrefix(name, `\`) {
		// Only the lexical fallback uses host paths, never VFS lookup keys.
		// A rooted Windows path without a drive inherits the importer's volume.
		directory := filepath.Dir(filepath.FromSlash(fileName))
		if filepath.Separator == '\\' && filepath.VolumeName(name) == "" && !tspath.PathIsRelative(name) {
			name = filepath.VolumeName(directory) + name
		}
		if IsAbsolutePath(name) {
			return filepath.Clean(name)
		}
		return filepath.Join(directory, name)
	}
	return ""
}

type tsconfigAliasesKey string

func tsconfigAliases(p *program.Program, config *core.CompilerOptions) []moduleresolver.Alias {
	if config == nil || config.Paths == nil || config.Paths.Size() == 0 {
		return nil
	}
	configPath := strings.Clone(config.ConfigFilePath.AsString())
	build := func() []moduleresolver.Alias {
		dir := tspath.GetDirectoryPath(configPath)
		aliases := make([]moduleresolver.Alias, 0, config.Paths.Size())
		for aliasName, targets := range config.Paths.Entries() {
			alias := moduleresolver.Alias{Name: strings.TrimRight(aliasName, `/\*`)}
			for _, target := range targets {
				alias.Targets = append(alias.Targets, tspath.ResolvePath(dir, strings.TrimRight(target, `/\*`)))
			}
			aliases = append(aliases, alias)
		}
		return aliases
	}
	if configPath == "" {
		return build()
	}
	return program.CachedByFS(p, tsconfigAliasesKey(configPath), build)
}

type derivedPreparedOptionsKey struct {
	baseDigest   moduleresolver.OptionsDigest
	tsconfigPath string
	local        bool
	skipRealpath bool
}

func resolvePreparedImport(p *program.Program, name, fileName string, typeOnly bool, base *moduleresolver.PreparedOptions, skipRealpath bool) moduleresolver.Result {
	if !typeOnly && isImportURL(name) {
		return moduleresolver.Result{Path: name}
	}
	moduleName, _ := ImportModuleName(name)
	local := moduleName == "" && !modules.IsNodeBuiltin(name)
	return resolvePrepared(p, base, name, fileName, local, skipRealpath)
}

func resolvePrepared(p *program.Program, base *moduleresolver.PreparedOptions, name, fileName string, local, skipRealpath bool) moduleresolver.Result {
	if p == nil || base == nil {
		return moduleresolver.Result{}
	}
	effectiveSkipRealpath := skipRealpath && !base.PreserveSymlinks()
	var config *core.CompilerOptions
	var tsconfigPath string
	if !base.HasExplicitAliases() && tspath.HasTSFileExtension(fileName) {
		if cfg := tsconfig.FindNearest(p, fileName); cfg != nil && cfg.Paths != nil && cfg.Paths.Size() > 0 {
			config = cfg
			tsconfigPath = cfg.ConfigFilePath.AsString()
		}
	}
	if !local && !effectiveSkipRealpath && tsconfigPath == "" {
		return base.Resolve(p, name, fileName)
	}
	key := derivedPreparedOptionsKey{
		baseDigest:   base.Digest(),
		tsconfigPath: strings.Clone(tsconfigPath),
		local:        local,
		skipRealpath: effectiveSkipRealpath,
	}
	derived := program.CachedByFS(p, key, func() *moduleresolver.PreparedOptions {
		opts := base.SnapshotOptions()
		if local {
			if opts.MainFields == nil {
				opts.MainFields = []moduleresolver.MainField{}
			}
			if opts.MainFiles == nil {
				opts.MainFiles = []string{}
			}
			opts.NoDirectory = len(opts.MainFields) == 0 && len(opts.MainFiles) == 0
		}
		if effectiveSkipRealpath {
			opts.PreserveSymlinks = true
		}
		if config != nil {
			opts.Aliases = tsconfigAliases(p, config)
		}
		return moduleresolver.PrepareOptions(opts)
	})
	return derived.Resolve(p, name, fileName)
}

func resolveImport(p *program.Program, name, fileName string, typeOnly bool, options moduleresolver.Options) moduleresolver.Result {
	return resolveImportWithPolicy(p, name, fileName, typeOnly, options, false)
}

func resolveImportWithPolicy(p *program.Program, name, fileName string, typeOnly bool, options moduleresolver.Options, skipRealpath bool) moduleresolver.Result {
	if !typeOnly && isImportURL(name) {
		return moduleresolver.Result{Path: name}
	}
	moduleName, _ := ImportModuleName(name)
	local := moduleName == "" && !modules.IsNodeBuiltin(name)
	if base := options.Prepared(); base != nil {
		return resolvePrepared(p, base, name, fileName, local, skipRealpath)
	}
	if local {
		if options.MainFields == nil {
			options.MainFields = []moduleresolver.MainField{}
		}
		if options.MainFiles == nil {
			options.MainFiles = []string{}
		}
		options.NoDirectory = len(options.MainFields) == 0 && len(options.MainFiles) == 0
	}
	return resolveWithTypeScriptAliases(p, name, fileName, options, skipRealpath)
}

func resolveWithTypeScriptAliases(p *program.Program, name, fileName string, options moduleresolver.Options, skipRealpath bool) moduleresolver.Result {
	if p == nil {
		return moduleresolver.Result{}
	}
	if base := options.Prepared(); base != nil {
		return resolvePrepared(p, base, name, fileName, false, skipRealpath)
	}
	if skipRealpath {
		options.PreserveSymlinks = true
	}
	if options.Aliases == nil && tspath.HasTSFileExtension(fileName) {
		if config := tsconfig.FindNearest(p, fileName); config != nil && config.Paths != nil && config.Paths.Size() > 0 {
			options.Aliases = tsconfigAliases(p, config)
		}
	}
	return moduleresolver.Resolve(p, name, fileName, options)
}

type resolutionKind uint8

const (
	resolutionKindImport resolutionKind = iota
	resolutionKindImportType
	resolutionKindRequire
)

type nodeResolutionOptionsKey struct {
	kind         resolutionKind
	cwd          string
	isTS         bool
	tsconfigPath string
}

func hasResolutionRuleOption(options map[string]any) bool {
	if len(options) == 0 {
		return false
	}
	for _, key := range []string{"tryExtensions", "resolvePaths", "resolverConfig", "typescriptExtensionMap", "tsconfigPath"} {
		if _, present := options[key]; present {
			return true
		}
	}
	return false
}

// ImportResolutionOptions implements the documented resolverConfig.modules
// option and the shared Node extension/lookup settings. convertPath is accepted
// by the extraneous rules' schemas but, as upstream, does not affect these checks.
func ImportResolutionOptions(ctx rule.RuleContext, typeOnly bool, options map[string]any) moduleresolver.Options {
	return PreparedImportResolutionOptions(ctx, typeOnly, options).SnapshotOptions()
}

// PreparedImportResolutionOptions returns the immutable prepared snapshot for
// import resolution so rules can reuse it directly without re-validating
// moduleresolver.Options headers on every import.
func PreparedImportResolutionOptions(ctx rule.RuleContext, typeOnly bool, options map[string]any) *moduleresolver.PreparedOptions {
	kind := resolutionKindImport
	if typeOnly {
		kind = resolutionKindImportType
	}
	return importPreparedResolutionOptions(ctx, kind, options)
}

func resolutionConditions(kind resolutionKind) []string {
	switch kind {
	case resolutionKindImportType:
		return []string{"node", "require", "import", "types"}
	case resolutionKindRequire:
		return []string{"node", "require"}
	default:
		return []string{"node", "require", "import"}
	}
}

func importPreparedResolutionOptions(ctx rule.RuleContext, kind resolutionKind, options map[string]any) *moduleresolver.PreparedOptions {
	p, fileName := program.FromContext(&ctx), ctx.SourceFile.FileName().AsString()
	cwd := ctx.ProcessCurrentDirectory()
	if cwd == "" && p != nil {
		cwd = p.CurrentDirectory()
	}
	isTS := tspath.HasTSFileExtension(fileName)
	var config *core.CompilerOptions
	var tsconfigPath string
	if isTS && p != nil {
		if config = tsconfig.FindNearest(p, fileName); config != nil {
			tsconfigPath = config.ConfigFilePath.AsString()
		}
	}
	if ctx.Environment() != nil && !hasResolutionRuleOption(options) {
		return program.CachedByEnvironment(ctx, nodeResolutionOptionsKey{
			kind:         kind,
			cwd:          cwd,
			isTS:         isTS,
			tsconfigPath: tsconfigPath,
		}, func() *moduleresolver.PreparedOptions {
			return moduleresolver.PrepareOptions(buildImportResolutionOptions(ctx, kind, cwd, isTS, config, nil))
		})
	}
	return moduleresolver.PrepareOptions(buildImportResolutionOptions(ctx, kind, cwd, isTS, config, options))
}

func buildImportResolutionOptions(ctx rule.RuleContext, kind resolutionKind, cwd string, isTS bool, config *core.CompilerOptions, options map[string]any) moduleresolver.Options {
	settings := ctx.Settings
	result := moduleresolver.Options{
		Extensions: StringListSetting("tryExtensions", options, settings),
		Paths:      StringListSetting("resolvePaths", options, settings),
		Conditions: resolutionConditions(kind),
	}

	resolveBase := cwd
	if configured, ok := settings["cwd"].(string); ok {
		resolveBase = tspath.ResolvePath(resolveBase, configured)
	}
	for i, base := range result.Paths {
		result.Paths[i] = tspath.ResolvePath(resolveBase, base)
	}
	if isTS {
		if config != nil && config.AllowImportingTsExtensions == core.TSTrue {
			if result.Extensions == nil {
				result.Extensions = []string{".js", ".ts", ".mjs", ".mts", ".cjs", ".cts", ".json", ".node"}
			}
		}
		result.ExtensionAliases = importExtensionMapping(ctx, options).aliases
	}
	if result.Extensions == nil {
		result.Extensions = moduleresolver.DefaultExtensions()
	}
	for _, value := range settingValues("resolverConfig", options, settings) {
		if resolverConfig, ok := value.(map[string]any); ok {
			applyResolverConfig(&result, resolverConfig)
			break
		}
	}
	return result
}

// RequireResolutionOptions uses the same lookup and TypeScript settings as
// imports, but CommonJS does not activate the import or types export conditions.
func RequireResolutionOptions(ctx rule.RuleContext, options map[string]any) moduleresolver.Options {
	return PreparedRequireResolutionOptions(ctx, options).SnapshotOptions()
}

// PreparedRequireResolutionOptions returns the immutable prepared snapshot for
// CommonJS require resolution.
func PreparedRequireResolutionOptions(ctx rule.RuleContext, options map[string]any) *moduleresolver.PreparedOptions {
	return importPreparedResolutionOptions(ctx, resolutionKindRequire, options)
}

// Explicit resolver options replace the corresponding defaults, including
// TypeScript aliases and extension mappings. An empty list remains meaningful.
func applyResolverConfig(options *moduleresolver.Options, config map[string]any) {
	options.FullySpecified, _ = config["fullySpecified"].(bool)
	for key, destination := range map[string]*[]string{
		"modules": &options.Modules, "extensions": &options.Extensions, "conditionNames": &options.Conditions,
		"mainFiles": &options.MainFiles,
	} {
		switch value := config[key].(type) {
		case []any, []string:
			*destination = stringArray(value)
		case string:
			if key == "modules" && value != "" {
				*destination = []string{value}
			}
		}
	}
	mainFields := config["mainFields"]
	if names, ok := mainFields.([]string); ok {
		mainFields = utils.Map(names, func(name string) any { return name })
	}
	if fields, ok := mainFields.([]any); ok {
		options.MainFields = []moduleresolver.MainField{}
		for _, value := range fields {
			field := moduleresolver.MainField{ForceRelative: true}
			if object, ok := value.(map[string]any); ok {
				value = object["name"]
				field.ForceRelative, _ = object["forceRelative"].(bool)
			}
			if name, ok := value.(string); ok {
				field.Name = []string{name}
			} else {
				field.Name = stringArray(value)
			}
			if len(field.Name) != 0 {
				options.MainFields = append(options.MainFields, field)
			}
		}
	}
	aliasFields := config["aliasFields"]
	if names, ok := aliasFields.([]string); ok {
		aliasFields = utils.Map(names, func(name string) any { return name })
	}
	if fields, ok := aliasFields.([]any); ok {
		options.AliasFields = nil
		for _, value := range fields {
			if name, ok := value.(string); ok {
				options.AliasFields = append(options.AliasFields, []string{name})
			} else if names := stringArray(value); len(names) != 0 {
				options.AliasFields = append(options.AliasFields, names)
			}
		}
	}
	if aliases, ok := config["extensionAlias"].(map[string]any); ok {
		options.ExtensionAliases = make(map[string][]string, len(aliases))
		for extension, targets := range aliases {
			if target, ok := targets.(string); ok {
				options.ExtensionAliases[extension] = []string{target}
			} else {
				options.ExtensionAliases[extension] = stringArray(targets)
			}
		}
	}
	if value, present := config["alias"]; present {
		// A configured empty list also disables the tsconfig fallback.
		options.Aliases = resolverAliases(value)
	}
	options.Fallbacks = resolverAliases(config["fallback"])
}

func resolverAliases(value any) []moduleresolver.Alias {
	aliases := []moduleresolver.Alias{}
	appendAlias := func(name string, targets any, exact bool) {
		alias := moduleresolver.Alias{Name: name, OnlyModule: exact}
		switch targets := targets.(type) {
		case string:
			alias.Targets = []string{targets}
		case []any, []string:
			alias.Targets = stringArray(targets)
		case bool:
			alias.Ignore = !targets
		}
		aliases = append(aliases, alias)
	}
	switch aliases := value.(type) {
	case map[string]any:
		// Settings maps have no declaration order. Array form preserves an
		// explicit priority when keys overlap; object form is deterministic.
		for _, name := range slices.Sorted(maps.Keys(aliases)) {
			key, exact := strings.CutSuffix(name, "$")
			appendAlias(key, aliases[name], exact)
		}
	case []any:
		for _, entry := range aliases {
			if alias, ok := entry.(map[string]any); ok {
				if name, ok := alias["name"].(string); ok {
					exact, _ := alias["onlyModule"].(bool)
					appendAlias(name, alias["alias"], exact)
				}
			}
		}
	}
	return aliases
}
