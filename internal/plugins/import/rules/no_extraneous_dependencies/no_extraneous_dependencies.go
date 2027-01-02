package no_extraneous_dependencies

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	import_utils "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/minimatch3"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
	"github.com/web-infra-dev/rslint/internal/utils/packagejson"
)

//go:embed no_extraneous_dependencies.schema.json
var schemaJSON []byte

var dependencyFields = [...]string{"dependencies", "devDependencies", "optionalDependencies", "peerDependencies", "bundledDependencies"}

type dependencySet [5]map[string]bool

var emptyDependencySet dependencySet

type allowRule struct {
	isStatic  bool
	staticVal bool
	patterns  []string
	rawGlobs  []import_utils.CompiledGlob
}

type cwdAllowGlobs struct {
	globs [5][]import_utils.CompiledGlob
}

type compiledOptions struct {
	packageDirs     []string
	hasPackageDirs  bool
	includeTypes    bool
	includeInternal bool
	allow           [5]allowRule
	cwdCache        import_utils.StringKeyCache[*cwdAllowGlobs]
}

var defaultCompiledOptions = &compiledOptions{
	allow: [5]allowRule{
		{isStatic: true, staticVal: true},
		{isStatic: true, staticVal: true},
		{isStatic: true, staticVal: true},
		{isStatic: true, staticVal: true},
		{isStatic: true, staticVal: true},
	},
}

func parseCompiledOptions(raw []any) *compiledOptions {
	if len(raw) == 0 {
		return defaultCompiledOptions
	}
	opts, _ := raw[0].(map[string]any)
	if len(opts) == 0 {
		return defaultCompiledOptions
	}
	compiled := &compiledOptions{
		includeTypes:    opts["includeTypes"] == true,
		includeInternal: opts["includeInternal"] == true,
	}
	dirs := stringList(opts["packageDir"])
	if opts["packageDir"] == "" {
		dirs = nil
	}
	compiled.packageDirs = dirs
	compiled.hasPackageDirs = len(dirs) > 0

	compiled.allow[0] = allowRule{isStatic: true, staticVal: true}
	for i := 1; i < 5; i++ {
		value := opts[dependencyFields[i]]
		switch typed := value.(type) {
		case nil:
			compiled.allow[i] = allowRule{isStatic: true, staticVal: true}
		case bool:
			compiled.allow[i] = allowRule{isStatic: true, staticVal: typed}
		default:
			patterns := stringList(value)
			if len(patterns) == 0 {
				compiled.allow[i] = allowRule{isStatic: true, staticVal: false}
				continue
			}
			rawGlobs := make([]import_utils.CompiledGlob, len(patterns))
			for j, pattern := range patterns {
				rawGlobs[j] = import_utils.CompileGlob(pattern, minimatch3.Options{})
			}
			compiled.allow[i] = allowRule{
				patterns: patterns,
				rawGlobs: rawGlobs,
			}
		}
	}
	return compiled
}

func getCompiledOptions(ctx rule.RuleContext, options []any) *compiledOptions {
	if len(options) == 0 {
		return defaultCompiledOptions
	}
	return rule.CachedByOptions(ctx, options, func() *compiledOptions {
		return parseCompiledOptions(options)
	})
}

func (c *compiledOptions) cwdGlobs(cwd string) *cwdAllowGlobs {
	return c.cwdCache.GetOrBuild(cwd, func() *cwdAllowGlobs {
		entry := &cwdAllowGlobs{}
		for i := 1; i < 5; i++ {
			if c.allow[i].isStatic || len(c.allow[i].patterns) == 0 {
				continue
			}
			globs := make([]import_utils.CompiledGlob, len(c.allow[i].patterns))
			for j, pattern := range c.allow[i].patterns {
				globs[j] = import_utils.CompileGlob(tspath.NormalizePath(filepath.Join(cwd, pattern)), minimatch3.Options{})
			}
			entry.globs[i] = globs
		}
		return entry
	})
}

func (c *compiledOptions) computeAllowed(filename, cwd string) [5]bool {
	var allowed [5]bool
	allowed[0] = true
	var cwdEntry *cwdAllowGlobs
	for i := 1; i < 5; i++ {
		ar := &c.allow[i]
		if ar.isStatic {
			allowed[i] = ar.staticVal
			continue
		}
		matched := false
		for _, g := range ar.rawGlobs {
			if g.Match(filename) {
				matched = true
				break
			}
		}
		if !matched {
			if cwdEntry == nil {
				cwdEntry = c.cwdGlobs(cwd)
			}
			for _, g := range cwdEntry.globs[i] {
				if g.Match(filename) {
					matched = true
					break
				}
			}
		}
		allowed[i] = matched
	}
	return allowed
}

type manifestDepsKey string
type multiManifestDepsKey string
type realPackageNameKey string

type manifestDeps struct {
	deps     dependencySet
	found    bool
	parseErr string
}

// https://github.com/import-js/eslint-plugin-import/blob/v2.32.0/src/rules/no-extraneous-dependencies.js
// Upstream uses literal messages, without message IDs or edits. Read manifests
// through the invocation's Program universe so edits and separate VFSs stay isolated.
var NoExtraneousDependenciesRule = rule.Rule{
	Name:                     "import/no-extraneous-dependencies",
	RequiresModuleResolution: true,
	Schema:                   rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		compiled := getCompiledOptions(ctx, options)
		var p *program.Program
		programChecked := false
		cwd := ctx.ProcessCurrentDirectory()
		ensureProgram := func() *program.Program {
			if !programChecked {
				programChecked = true
				p = program.FromContext(&ctx)
				if p.IsValid() && cwd == "" {
					cwd = p.CurrentDirectory()
				}
			}
			return p
		}

		// An explicit single packageDir reports missing or malformed manifests
		// even when the source file has no imports.
		var deps *dependencySet
		if compiled.hasPackageDirs && len(compiled.packageDirs) == 1 {
			if dir := compiled.packageDirs[0]; dir != "" {
				prog := ensureProgram()
				if !prog.IsValid() {
					return nil
				}
				entry := readSingleManifest(prog, tspath.ResolvePath(cwd, dir))
				if !entry.found {
					ctx.ReportRange(core.NewTextRange(0, 0), rule.RuleMessage{Description: "The package.json file could not be found."})
				} else if entry.parseErr != "" {
					ctx.ReportRange(core.NewTextRange(0, 0), rule.RuleMessage{Description: "The package.json file could not be parsed: " + entry.parseErr})
				}
				deps = &entry.deps
			} else {
				deps = &emptyDependencySet
			}
		}

		var allowed [5]bool
		allowedComputed := false
		var settings *import_utils.ModuleSettings
		var resolver *import_utils.ImportResolver
		reportedResolverError := false
		return import_utils.VisitModules(func(source modules.Source) {
			typeOnly := source.TypeOnly() || source.Declaration().Kind == ast.KindExportDeclaration && source.Declaration().IsTypeOnly()
			if !compiled.includeTypes && typeOnly {
				return
			}
			if resolver == nil {
				settings = import_utils.SettingsFor(ctx)
				resolver = import_utils.NewImportResolver(ctx)
			}
			name := source.Specifier().Text()
			resolved, found, resolveError := resolver.Resolve(source)
			if resolveError != "" && !reportedResolverError {
				if ensureProgram().IsValid() {
					ctx.ReportRange(core.NewTextRange(0, 0), rule.RuleMessage{Description: "Resolve error: " + resolveError})
					reportedResolverError = true
				}
			}
			if !found || resolved == "" {
				return
			}
			prog := ensureProgram()
			if !prog.IsValid() {
				return
			}
			// importType classifies resolved paths before checking lexical package
			// names. IsExternalModule adds a different leading-character filter.
			external := settings.IsExternalResolvedImport(ctx, name, resolved)
			// importType calls a bare, resolved alias internal after excluding builtin,
			// absolute and relative spellings. includeInternal does not include siblings.
			internal := settings.IsInternalSpecifier(name) || !tspath.IsExternalModuleNameRelative(name) && !tspath.IsRootedDiskPath(name) && !external
			if !external && (!compiled.includeInternal || !internal) {
				return
			}
			if deps == nil {
				deps = loadDependencies(prog, ctx.SourceFile.FileName().AsString(), compiled, cwd)
			}
			if !allowedComputed {
				allowed = compiled.computeAllowed(ctx.SourceFile.FileName().AsString(), cwd)
				allowedComputed = true
			}
			original := packageName(name)
			status := declared(deps, original)
			if permitted(status, allowed) {
				return
			}
			realName := realPackageName(prog, resolved)
			if realName != "" && realName != original {
				extra := declared(deps, realName)
				for i := range status {
					status[i] = status[i] || extra[i]
				}
				if permitted(status, allowed) {
					return
				}
			}
			if realName == "" {
				realName = original
			}
			message := fmt.Sprintf("'%s' should be listed in the project's dependencies. Run 'npm i -S %s' to add it", realName, realName)
			if status[1] && !allowed[1] {
				message = fmt.Sprintf("'%s' should be listed in the project's dependencies, not devDependencies.", realName)
			} else if status[2] && !allowed[2] {
				message = fmt.Sprintf("'%s' should be listed in the project's dependencies, not optionalDependencies.", realName)
			}
			ctx.ReportNode(source.Declaration(), rule.RuleMessage{Description: message})
		}, import_utils.VisitModulesOptions{Commonjs: true, ESModule: true, Context: ctx})
	},
}

func stringList(value any) []string {
	if s, ok := value.(string); ok {
		return []string{s}
	}
	var result []string
	if values, ok := value.([]any); ok {
		for _, v := range values {
			if s, ok := v.(string); ok {
				result = append(result, s)
			}
		}
	}
	return result
}

func packageName(name string) string {
	firstSlash := strings.IndexByte(name, '/')
	if firstSlash < 0 {
		return name
	}
	if name[0] == '@' {
		if secondSlash := strings.IndexByte(name[firstSlash+1:], '/'); secondSlash >= 0 {
			return name[:firstSlash+1+secondSlash]
		}
		return name
	}
	return name[:firstSlash]
}

func declared(deps *dependencySet, name string) (status [5]bool) {
	if firstSlash := strings.IndexByte(name, '/'); firstSlash < 0 {
		if !strings.HasPrefix(name, "@") {
			for field := range status {
				status[field] = deps[field][name]
			}
		}
		return
	} else if name[0] == '@' && strings.IndexByte(name[firstSlash+1:], '/') < 0 {
		if !strings.HasPrefix(name[firstSlash+1:], "@") {
			for field := range status {
				status[field] = deps[field][name]
			}
		}
		return
	}
	parts := strings.Split(name, "/")
	for i, part := range parts {
		if strings.HasPrefix(part, "@") {
			continue
		}
		ancestor := strings.Join(parts[:i+1], "/")
		for field := range status {
			status[field] = status[field] || deps[field][ancestor]
		}
	}
	return
}

func permitted(status, allowed [5]bool) bool {
	for i := range status {
		if status[i] && allowed[i] {
			return true
		}
	}
	return false
}

func loadDependencies(p *program.Program, fileName string, compiled *compiledOptions, cwd string) *dependencySet {
	if !compiled.hasPackageDirs {
		dir := p.NearestPackageJSONDirectory(tspath.GetDirectoryPath(fileName))
		if dir == "" {
			return &emptyDependencySet
		}
		return &readSingleManifest(p, tspath.ResolvePath(cwd, dir)).deps
	}
	resolved := make([]string, 0, len(compiled.packageDirs))
	for _, dir := range compiled.packageDirs {
		if dir == "" {
			continue
		}
		resolved = append(resolved, tspath.ResolvePath(cwd, dir))
	}
	if len(resolved) == 0 {
		return &emptyDependencySet
	}
	if len(resolved) == 1 {
		return &readSingleManifest(p, resolved[0]).deps
	}
	key := multiManifestDepsKey(import_utils.EncodeStringSliceKey(resolved))
	return program.CachedByFS(p, key, func() *dependencySet {
		var merged dependencySet
		for _, dir := range resolved {
			entry := readSingleManifest(p, dir)
			for i := range merged {
				if len(entry.deps[i]) == 0 {
					continue
				}
				if merged[i] == nil {
					merged[i] = make(map[string]bool, len(entry.deps[i]))
				}
				for name := range entry.deps[i] {
					merged[i][name] = true
				}
			}
		}
		return &merged
	})
}

func readSingleManifest(p *program.Program, dir string) *manifestDeps {
	pkgPath, ok := tspath.TryRootedFilePathFromAbsolute(tspath.ResolvePath(dir, "package.json"))
	if !ok {
		return &manifestDeps{}
	}
	dir = strings.Clone(pkgPath.Directory().AsString())
	return program.CachedByFS(p, manifestDepsKey(dir), func() *manifestDeps {
		pkg := packagejson.Read(p, dir)
		if pkg == nil {
			text, ok := packagejson.ReadText(p, dir)
			if !ok {
				return &manifestDeps{}
			}
			var raw map[string]any
			if err := json.Unmarshal([]byte(text), &raw); err != nil {
				return &manifestDeps{found: true, parseErr: err.Error()}
			}
			return &manifestDeps{found: true}
		}
		var deps dependencySet
		for i, field := range dependencyFields {
			if i == 4 {
				value := pkg.Field("bundleDependencies")
				if !truthy(value) {
					value = pkg.Field("bundledDependencies")
				}
				// Combine package names across manifests; upstream assigns array
				// indices and can overwrite an earlier bundled declaration.
				if names := bundleNamesFromValue(value); len(names) > 0 {
					m := make(map[string]bool, len(names))
					for _, name := range names {
						m[name] = true
					}
					deps[i] = m
				}
			} else if obj, ok := pkg.Field(field).(map[string]any); ok && len(obj) > 0 {
				m := make(map[string]bool, len(obj))
				for name := range obj {
					m[name] = true
				}
				deps[i] = m
			}
		}
		return &manifestDeps{deps: deps, found: true}
	})
}

func realPackageName(p *program.Program, resolved string) string {
	dir := tspath.GetDirectoryPath(resolved)
	if dir == "" {
		return ""
	}
	dir = strings.Clone(tspath.ResolvePath(p.CurrentDirectory(), dir))
	return program.CachedByFS(p, realPackageNameKey(dir), func() string {
		cur := dir
		for cur != "" {
			root := p.NearestPackageJSONDirectory(cur)
			if root == "" {
				return ""
			}
			pkg, decoded, text, ok := packagejson.ReadOrText(p, root)
			if decoded && pkg != nil {
				if name, ok := pkg.Field("name").(string); ok && name != "" {
					return name
				}
			} else if ok {
				if name := decodePackageName(text); name != "" {
					return name
				}
			}
			parent := tspath.GetDirectoryPath(root)
			if parent == root {
				return ""
			}
			cur = parent
		}
		return ""
	})
}

// decodePackageName reads only the exact "name" string field from a manifest
// without decoding unrelated fields into float64 (so out-of-range numbers like
// 1e400 elsewhere in package.json do not hide the package's name).
func decodePackageName(text string) string {
	if !strings.Contains(text, "name") && !strings.Contains(text, `\u`) {
		return ""
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &fields) != nil {
		return ""
	}
	rawName, ok := fields["name"]
	if !ok {
		return ""
	}
	var name string
	if json.Unmarshal(rawName, &name) != nil {
		return ""
	}
	return name
}

// npm accepts bundled declarations as either an array or an object. Since
// manifests are combined by package name, object key order is irrelevant.
func bundleNamesFromValue(value any) []string {
	switch typed := value.(type) {
	case []any:
		values := make([]string, 0, len(typed))
		for _, item := range typed {
			if item == nil {
				values = append(values, "")
				continue
			}
			s, ok := item.(string)
			if !ok {
				return nil
			}
			values = append(values, s)
		}
		return values
	case map[string]any:
		values := make([]string, 0, len(typed))
		for name := range typed {
			values = append(values, name)
		}
		return values
	default:
		return nil
	}
}

func truthy(value any) bool {
	switch value := value.(type) {
	case nil:
		return false
	case bool:
		return value
	case string:
		return value != ""
	case float64:
		return value != 0
	default:
		return true
	}
}
