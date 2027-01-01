package moduleresolver

import (
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/tailscale/hujson"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
	"github.com/web-infra-dev/rslint/internal/utils/packagejson"
)

// Options selects runtime files independently of the compiler's
// declaration-file preference. Nil search lists use Node defaults; empty lists
// disable that search. Conditions selects active export conditions. Package
// traversal and export-path validation stay with tsgo.
type Options struct {
	Extensions       []string            `json:"extensions"`
	Modules          []string            `json:"modules"`
	Paths            []string            `json:"paths"`
	Conditions       []string            `json:"conditions"`
	ExtensionAliases map[string][]string `json:"extensionAliases"`
	Aliases          []Alias             `json:"aliases"`
	Fallbacks        []Alias             `json:"fallbacks,omitempty"`
	MainFields       []MainField         `json:"mainFields"`
	MainFiles        []string            `json:"mainFiles"`
	AliasFields      [][]string          `json:"aliasFields"`
	FullySpecified   bool                `json:"fullySpecified,omitempty"`
	// Legacy Node resolvers use literal filenames and main/index entries,
	// without package exports/imports or resource query handling.
	IgnoreExports    bool `json:"ignoreExports,omitempty"`
	LiteralPaths     bool `json:"literalPaths,omitempty"`
	PreserveSymlinks bool `json:"preserveSymlinks,omitempty"`
	// Local imports disable directory lookup unless entry options enable it.
	// Require callers retain the ordinary Node directory lookup.
	NoDirectory bool `json:"noDirectory"`
	// NodeMain stops configured main targets from following another package's
	// main field. Node tries the target as a file, then its directory index.
	NodeMain bool `json:"nodeMain,omitempty"`
	// NodeExports applies Node's own `exports`/`imports` target rules instead
	// of enhanced-resolve's: a target must name an existing file exactly, with
	// no extension or directory lookup, and is read as a URL after any pattern
	// is substituted. A fallback array skips every entry that is not a valid
	// target, including null and other non-string values.
	NodeExports bool `json:"nodeExports,omitempty"`
	// AliasPackageTargets applies TypeScript fallback semantics (matching
	// eslint-import-resolver-typescript): extension aliases on package `exports`
	// and `mainFields` targets, exact declaration (`.d.ts`/`.d.cts`/`.d.mts`)
	// preservation, and extension-first directory index probes.
	AliasPackageTargets bool `json:"aliasPackageTargets,omitempty"`
	// NoSelfReference hides the containing base directory's package.json so a
	// bare package lookup (such as a package target inside `imports`) resolves
	// from `node_modules` rather than self-referencing the host package.
	NoSelfReference bool `json:"noSelfReference,omitempty"`
}

// DefaultExtensions returns the runtime lookup defaults in search order.
func DefaultExtensions() []string { return []string{".js", ".json", ".node", ".mjs", ".cjs"} }

type resolutionKey struct {
	name, file, cwd string
	options         optionsDigest
}

// Result separates the filesystem path from resource suffixes and failures.
// Empty Path and Error can represent a builtin or an explicitly ignored alias.
type Result struct {
	Path, ResourceSuffix, Error string
	recursive                   bool
	terminal                    bool
	missingExport               bool
}

// MissingExport reports that a package matched a declared `exports` entry whose
// target file does not exist on disk.
func (r Result) MissingExport() bool { return r.missingExport }

// ResolveModule resolves a runtime package through this generation's FS.
// It does not load the result into the Program or fall back to @types packages.
func ResolveModule(p *program.Program, name, containingFile string, options Options) string {
	resolved, _ := ResolveModuleWithError(p, name, containingFile, options)
	return resolved
}

// ResolveModuleWithError also preserves the resolution failure for missing
// module diagnostics. Package traversal and exports selection still use tsgo.
func ResolveModuleWithError(p *program.Program, name, containingFile string, options Options) (string, string) {
	result := Resolve(p, name, containingFile, options)
	return result.Path, result.Error
}

// Resolve caches runtime lookup within the immutable Program generation.
// It neither loads source files nor consults plugin settings.
func Resolve(p *program.Program, name, containingFile string, options Options) Result {
	if p.FS() == nil {
		return Result{}
	}
	return resolveWithOptions(p, name, containingFile, options, encodeOptionsDigest(options), nil)
}

// isDirectoryInvariant reports whether resolution depends only on the
// importer's directory rather than its filename. AliasFields can call resolveAt
// with mainTarget=false and fileName="<pkg>/__import__.js", and MainFields with
// absolute-matching Aliases can transition from mainTarget=true back to
// mainTarget=false via aliasFile; in every other configuration recursive alias
// keys stay disjoint from "<dir>/__import__.js" across sibling files.
func isDirectoryInvariant(options Options, aliasesCanMatchAbsolute bool) bool {
	return len(options.AliasFields) == 0 && (len(options.MainFields) == 0 || !aliasesCanMatchAbsolute)
}

func pathsHaveRelativeEntry(paths []string) bool {
	for _, p := range paths {
		if !tspath.IsRootedDiskPath(p) {
			return true
		}
	}
	return false
}

var defaultBareBoundaryFolders = []string{"node_modules"}

type bareBoundaryCacheKey struct{}

type bareBoundaryEntryKey struct {
	dir        string
	foldersKey string
}

func isSingleSegmentRelativeFolder(folder string) bool {
	return folder != "" && folder != "." && folder != ".." && !strings.ContainsAny(folder, `/\`)
}

// bareBoundaryFolders validates options.Modules for bare-specifier boundary
// canonicalization and returns the single-segment relative module directory
// names to probe along with a canonical cache key. Multi-segment or traversal
// entries (such as "src/modules" or "../modules") return ok=false so callers
// fall back cleanly to exact-directory caching.
func bareBoundaryFolders(modules []string) (foldersKey string, relFolders []string, ok bool) {
	if modules == nil {
		return "node_modules", defaultBareBoundaryFolders, true
	}
	if len(modules) == 0 {
		return "", nil, true
	}
	if len(modules) == 1 {
		folder := modules[0]
		if folder == "node_modules" {
			return "node_modules", defaultBareBoundaryFolders, true
		}
		if tspath.IsRootedDiskPath(folder) {
			return "", nil, true
		}
		if isSingleSegmentRelativeFolder(folder) {
			return folder, modules, true
		}
		return "", nil, false
	}
	var collected []string
	for _, folder := range modules {
		if tspath.IsRootedDiskPath(folder) {
			continue
		}
		if !isSingleSegmentRelativeFolder(folder) {
			return "", nil, false
		}
		collected = append(collected, folder)
	}
	if len(collected) == 0 {
		return "", nil, true
	}
	if len(collected) == 1 {
		if collected[0] == "node_modules" {
			return "node_modules", defaultBareBoundaryFolders, true
		}
		return collected[0], collected, true
	}
	return strings.Join(collected, "\x00"), collected, true
}

func isPlainBareSpecifier(name string) bool {
	return name != "" &&
		!tspath.IsExternalModuleNameRelative(name) &&
		!tspath.PathIsRelative(name) &&
		!tspath.IsRootedDiskPath(name) &&
		!tspath.PathIsAbsolute(name) &&
		!strings.HasPrefix(name, "#") &&
		!strings.ContainsRune(name, '\\') &&
		utf8.ValidString(name)
}

func aliasesMayMatchRequest(request string, aliases []Alias, compiled *compiledAliasMatcher) bool {
	if len(aliases) == 0 {
		return false
	}
	if compiled != nil {
		var stackBuf [8]int
		matches, _, _ := compiled.collectMatches(request, stackBuf[:0])
		return len(matches) > 0
	}
	for _, alias := range aliases {
		name := alias.Name
		if request == name || (!alias.OnlyModule && strings.HasPrefix(request, name+"/")) {
			return true
		}
		if !alias.OnlyModule {
			pattern := core.TryParsePattern(name)
			if pattern.IsValid() && pattern.StarIndex >= 0 && pattern.Matches(request) {
				return true
			}
		}
	}
	return false
}

func isBareBoundaryDir(fsys vfs.FS, dir string, relFolders []string) bool {
	parent := tspath.GetDirectoryPath(dir)
	if parent == dir || parent == "" {
		return true
	}
	baseName := tspath.GetBaseFileName(dir)
	parentBaseName := tspath.GetBaseFileName(parent)
	if ecmascript.EqualsWhenLowercased(baseName, "node_modules") || ecmascript.EqualsWhenLowercased(parentBaseName, "node_modules") {
		return true
	}
	if rootedPkg, ok := tspath.TryRootedFilePathFromAbsolute(tspath.CombinePaths(dir, "package.json")); ok && fsys.FileExists(rootedPkg) {
		return true
	}
	for _, folder := range relFolders {
		if folder != "node_modules" && !ecmascript.EqualsWhenLowercased(folder, "node_modules") &&
			(ecmascript.EqualsWhenLowercased(baseName, folder) || ecmascript.EqualsWhenLowercased(parentBaseName, folder)) {
			return true
		}
		if rootedFolder, ok := tspath.TryRootedPathFromAbsolute(tspath.CombinePaths(dir, folder)); ok &&
			fsys.DirectoryExists(tspath.RootedDirectoryPathFromPath(rootedFolder)) {
			return true
		}
	}
	return false
}

func resolveBareBoundaryDir(fsys vfs.FS, cache *sync.Map, dir, foldersKey string, relFolders []string) string {
	key := bareBoundaryEntryKey{dir: dir, foldersKey: foldersKey}
	if cached, ok := cache.Load(key); ok {
		return cached.(string) //nolint:forcetypeassert // Private map stores only boundary directory strings.
	}
	if isBareBoundaryDir(fsys, dir, relFolders) {
		cloned := strings.Clone(dir)
		cache.Store(bareBoundaryEntryKey{dir: cloned, foldersKey: foldersKey}, cloned)
		return cloned
	}
	parent := tspath.GetDirectoryPath(dir)
	if parent == dir || parent == "" {
		cloned := strings.Clone(dir)
		cache.Store(bareBoundaryEntryKey{dir: cloned, foldersKey: foldersKey}, cloned)
		return cloned
	}
	result := resolveBareBoundaryDir(fsys, cache, parent, foldersKey, relFolders)
	cache.Store(bareBoundaryEntryKey{dir: strings.Clone(dir), foldersKey: foldersKey}, result)
	return result
}

func bareBoundaryDir(p *program.Program, base, foldersKey string, relFolders []string) string {
	fsys := p.FS()
	if fsys == nil {
		return base
	}
	cache := program.CachedByFS(p, bareBoundaryCacheKey{}, func() *sync.Map {
		return &sync.Map{}
	})
	return resolveBareBoundaryDir(fsys, cache, base, foldersKey, relFolders)
}

func rewriteBoundaryResolveError(errMsg, name, boundaryDir, base string) string {
	const prefix = "Can't resolve '"
	const middle = "' in '"
	if len(errMsg) == len(prefix)+len(name)+len(middle)+len(boundaryDir)+1 &&
		strings.HasPrefix(errMsg, prefix) &&
		errMsg[len(prefix):len(prefix)+len(name)] == name &&
		errMsg[len(prefix)+len(name):len(prefix)+len(name)+len(middle)] == middle &&
		errMsg[len(prefix)+len(name)+len(middle):len(errMsg)-1] == boundaryDir &&
		errMsg[len(errMsg)-1] == '\'' {
		return prefix + name + middle + base + "'"
	}
	return errMsg
}

func resolveWithOptions(p *program.Program, name, containingFile string, options Options, optionsKey optionsDigest, prepared *PreparedOptions) Result {
	var dirInvariant, hasRelativePaths, aliasesCanMatchAbs bool
	var compiledAliases *compiledAliasMatcher
	if prepared != nil {
		dirInvariant = prepared.dirInvariant
		hasRelativePaths = prepared.hasRelativePaths
		compiledAliases = prepared.aliases
		aliasesCanMatchAbs = compiledAliases != nil && compiledAliases.canMatchAbsolute
	} else {
		_, aliasesCanMatchAbs = aliasesCanMatch(options.Aliases)
		dirInvariant = isDirectoryInvariant(options, aliasesCanMatchAbs)
		hasRelativePaths = pathsHaveRelativeEntry(options.Paths)
	}
	cwd := p.CurrentDirectory()
	// Recursive aliasFields and MainFields+absolute-aliases can expose the
	// original importer file in cycle diagnostics. Without them, resolution is
	// directory-invariant across sibling files. Normalize cacheFile against cwd
	// so pure-FS entries can be shared across Programs with distinct working directories.
	var cacheFile string
	if dirInvariant {
		cacheFile = tspath.ResolvePath(cwd, tspath.GetDirectoryPath(containingFile))
	} else {
		cacheFile = tspath.ResolvePath(cwd, containingFile)
	}
	var cacheCwd string
	if hasRelativePaths {
		cacheCwd = strings.Clone(cwd)
	}
	// Detach cache key and resolution inputs from any caller AST's
	// SourceFile.Text() before publishing into the FS-scoped cache so
	// neither keys nor cached Result strings can pin a completed batch's buffer.
	name = strings.Clone(name)
	cacheFile = strings.Clone(cacheFile)

	lookupDir := cacheFile
	if dirInvariant &&
		len(options.Paths) == 0 &&
		!options.NoSelfReference &&
		!options.NoDirectory &&
		len(options.Fallbacks) == 0 &&
		!aliasesCanMatchAbs &&
		!tspath.IsEncodedDynamicFileName(cacheFile) &&
		utf8.ValidString(cacheFile) {
		request := name
		if idx := strings.IndexAny(request, "?#"); idx > 0 && !options.LiteralPaths {
			request = request[:idx]
		}
		if isPlainBareSpecifier(request) && !aliasesMayMatchRequest(request, options.Aliases, compiledAliases) {
			if foldersKey, relFolders, ok := bareBoundaryFolders(options.Modules); ok {
				lookupDir = bareBoundaryDir(p, cacheFile, foldersKey, relFolders)
			}
		}
	}

	result := program.CachedByFS(p, resolutionKey{name, lookupDir, cacheCwd, optionsKey}, func() Result {
		if prepared == nil {
			options = defaultOptions(options)
		}
		resolverFile := lookupDir
		if dirInvariant {
			resolverFile = tspath.ResolvePath(lookupDir, "__import__.js")
		}
		resolver := nodeResolver{program: p, fileName: resolverFile, options: options}
		if prepared != nil {
			resolver.aliases = prepared.aliases
			resolver.fallbacks = prepared.fallbacks
		}
		return resolver.resolve(name)
	})
	if lookupDir != cacheFile && result.Error != "" {
		result.Error = rewriteBoundaryResolveError(result.Error, name, lookupDir, cacheFile)
	}
	return result
}

func hasASCIIUpper(s string) bool {
	for i := range len(s) {
		if s[i] >= 'A' && s[i] <= 'Z' {
			return true
		}
	}
	return false
}

// containsNodeModulesSegment reports whether p contains a "/node_modules/"
// segment (ASCII case-insensitively) so relative imports inside node_modules
// fall through to tsgo's package.json lookup and validation.
func containsNodeModulesSegment(p string) bool {
	const needleLen = len("/node_modules/")
	if len(p) < needleLen {
		return false
	}
	for i := 0; i <= len(p)-needleLen; i++ {
		if p[i] != '/' || p[i+needleLen-1] != '/' || p[i+5] != '_' {
			continue
		}
		if p[i+1]|0x20 == 'n' && p[i+2]|0x20 == 'o' && p[i+3]|0x20 == 'd' && p[i+4]|0x20 == 'e' &&
			p[i+6]|0x20 == 'm' && p[i+7]|0x20 == 'o' && p[i+8]|0x20 == 'd' && p[i+9]|0x20 == 'u' &&
			p[i+10]|0x20 == 'l' && p[i+11]|0x20 == 'e' && p[i+12]|0x20 == 's' {
			return true
		}
	}
	return false
}

// tryResolvePlainRelativeFile resolves common relative file imports directly
// against vfs.FS when a concrete file matches (or definitively misses with no
// directory fallback) without consulting package.json, directory main/index
// lookup, aliases, or tsgo's DefaultResolver. Any unhandled edge case returns
// ok=false and falls through to resolveRequest.
func (resolver *nodeResolver) tryResolvePlainRelativeFile(name string) (Result, bool) {
	options := resolver.options
	if resolver.mainTarget || len(options.AliasFields) != 0 || len(options.Paths) != 0 {
		return Result{}, false
	}
	if aliasesCanRel, aliasesCanAbs := resolver.aliasesCanMatchRelativeAndAbsolute(); aliasesCanRel || aliasesCanAbs {
		return Result{}, false
	}
	if (!strings.HasPrefix(name, "./") && !strings.HasPrefix(name, "../")) ||
		strings.HasSuffix(name, "/") ||
		strings.ContainsAny(name, "?#\\") ||
		!utf8.ValidString(name) {
		return Result{}, false
	}
	lastSlash := strings.LastIndexByte(name, '/')
	lastPart := name[lastSlash+1:]
	if lastPart == "" || lastPart == "." || lastPart == ".." || lastPart[0] == '.' || lastPart == "package.json" {
		return Result{}, false
	}
	base := tspath.ResolvePath(resolver.program.CurrentDirectory(), tspath.GetDirectoryPath(resolver.fileName))
	candidate := tspath.ResolvePath(base, name)
	if tspath.HasTrailingDirectorySeparator(candidate) || !utf8.ValidString(candidate) ||
		containsNodeModulesSegment(candidate) || tspath.IsDeclarationFileName(candidate) {
		return Result{}, false
	}
	explicitExt := path.Ext(lastPart)
	if hasASCIIUpper(explicitExt) {
		return Result{}, false
	}
	fsys := resolver.filesystem()
	parentDir := tspath.GetDirectoryPath(candidate)
	rootedParent, ok := tspath.TryRootedPathFromAbsolute(parentDir)
	if !ok {
		return Result{}, false
	}
	if !fsys.DirectoryExists(tspath.RootedDirectoryPathFromPath(rootedParent)) {
		if !resolver.fallbacksCanMatchRelative() {
			return Result{Error: "Can't resolve '" + name + "' in '" + base + "'"}, true
		}
		return Result{}, false
	}
	fileExists := func(p string) bool {
		rooted, ok := tspath.TryRootedFilePathFromAbsolute(p)
		return ok && fsys.FileExists(rooted)
	}
	var matched string
	var extAliasMatchedKey bool
	var extAliasIncludesSelf bool
	if explicitExt != "" {
		if aliases, ok := options.ExtensionAliases[explicitExt]; ok {
			extAliasMatchedKey = true
			stem := candidate[:len(candidate)-len(explicitExt)]
			for _, ext := range aliases {
				if ext == explicitExt {
					extAliasIncludesSelf = true
				}
				if target := stem + ext; fileExists(target) {
					matched = target
					break
				}
			}
			if matched == "" && !options.AliasPackageTargets {
				return Result{}, false
			}
		} else if fileExists(candidate) {
			matched = candidate
		}
	} else if fileExists(candidate) {
		matched = candidate
	}
	if matched == "" && !options.FullySpecified {
		for _, ext := range options.Extensions {
			if target := candidate + ext; fileExists(target) {
				matched = target
				break
			}
		}
	}
	if matched == "" {
		if resolver.fallbacksCanMatchRelative() {
			return Result{}, false
		}
		// Ensure file probes exhaust every candidate tsgo's loadModuleFromFile
		// + nodeResolutionFS.FileExists could match for this extension.
		exhaustive := explicitExt == "" ||
			(options.AliasPackageTargets && (!extAliasMatchedKey || extAliasIncludesSelf)) ||
			(!options.AliasPackageTargets && !extAliasMatchedKey &&
				explicitExt != ".ts" && explicitExt != ".tsx" && explicitExt != ".jsx")
		if !exhaustive {
			return Result{}, false
		}
		if options.NoDirectory || options.FullySpecified {
			return Result{Error: "Can't resolve '" + name + "' in '" + base + "'"}, true
		}
		if rootedCandidate, ok := tspath.TryRootedPathFromAbsolute(candidate); ok &&
			!fsys.DirectoryExists(tspath.RootedDirectoryPathFromPath(rootedCandidate)) {
			return Result{Error: "Can't resolve '" + name + "' in '" + base + "'"}, true
		}
		return Result{}, false
	}
	if containsNodeModulesSegment(matched) {
		return Result{}, false
	}
	if !options.PreserveSymlinks {
		if rooted, ok := tspath.TryRootedPathFromAbsolute(matched); ok {
			matched = fsys.Realpath(rooted).AsString()
		}
	}
	return Result{Path: matched}, true
}

// resolveRequest keeps package traversal and file probes in tsgo.
func (resolver *nodeResolver) resolveRequest(name string) Result {
	p, containingFile, options := resolver.program, resolver.fileName, resolver.options
	originalName := name
	// enhanced-resolve separates resource queries/fragments from the path.
	if index := strings.IndexAny(name, "?#"); index > 0 && !resolver.mainTarget && !options.LiteralPaths {
		name = name[:index]
	}
	if options.NodeExports && !tspath.IsExternalModuleNameRelative(name) {
		// Node lets a pattern match an empty segment and reads it as a single
		// separator, as a plain path lookup does.
		for strings.Contains(name, "//") {
			name = strings.ReplaceAll(name, "//", "/")
		}
	}
	folders := options.Modules
	if len(folders) == 0 {
		// Package imports and self-references do not use module directories.
		// Run tsgo once with external directory probes disabled.
		folders = []string{"node_modules"}
	}
	if tspath.IsExternalModuleNameRelative(name) {
		// Module search directories govern bare packages, not local files.
		folders = []string{"node_modules"}
	}
	conditionsKey := encodeConditionsKey(options.Conditions)
	var packageCache *packageJSONCache
	if resolver.fs == nil {
		packageCache = packageJSONCacheFor(p)
	}
	var resolveError string
	var recursive bool
	var terminal bool
	var missingExport bool
bases:
	for _, base := range append(slices.Clone(options.Paths), tspath.GetDirectoryPath(containingFile)) {
		base = tspath.ResolvePath(p.CurrentDirectory(), base)
		resolveError = "Can't resolve '" + originalName + "' in '" + base + "'"
		recursive = false
		terminal = false
		missingExport = false
		if !resolver.mainTarget {
			if result, matched := resolver.aliasField(name, base, false); matched {
				if result.Error == "" && result.Path != "" {
					return result
				}
				resolveError = result.Error
				recursive = result.recursive
				terminal = result.terminal
				continue
			}
		}
		// A POSIX backslash is a filename character. Do not let tsgo's
		// separator normalization select a different file or package. Node
		// reads a backslash after the package name as `/` only once an exports
		// or imports target turns the request into a URL.
		literalBackslash := strings.Contains(name, `\`) && tspath.GetRootLength(base) == 1 && !tspath.IsRootedDiskPath(name)
		if literalBackslash && (!options.NodeExports || !nodeURLBackslash(name)) {
			continue
		}
		// Explicit fallbacks replace the default builtin exemption and must
		// run after ordinary package lookup, like any other fallback.
		if modules.IsNodeBuiltin(name) && len(options.Fallbacks) == 0 {
			resolveError = ""
			continue
		}
		for _, folder := range folders {
			view := &nodeResolutionFS{
				FS: resolver.filesystem(), folder: folder, base: base, options: options, resolver: resolver,
				conditionsKey: conditionsKey, packageCache: packageCache,
				explicitExtension: path.Ext(name), resolved: map[string]string{},
				request:        name,
				noModuleSearch: len(options.Modules) == 0 && !tspath.IsExternalModuleNameRelative(name),
				fullySpecified: options.FullySpecified,
			}
			// Bare package entry points retain main/index lookup. Nested paths and
			// relative requests must name a file when fullySpecified is enabled.
			if view.fullySpecified && !tspath.IsExternalModuleNameRelative(name) && !strings.HasPrefix(name, "#") {
				if packageName, rest := module.ParsePackageName(name); packageName != "" && rest == "" {
					// Self-references go directly through exports, without the
					// external package-entry lookup that relaxes fullySpecified.
					owner := packagejson.FindNearest(p, tspath.ResolvePath(base, "__import__.js"))
					view.fullySpecified = false
					if owner != nil && owner.Field("name") == packageName {
						switch owner.Field("exports") {
						case nil, false, "", float64(0):
						default:
							view.fullySpecified = true
						}
					}
				}
			}
			if options.NoDirectory {
				view.blockedDirectory = view.physical(tspath.ResolvePath(base, name))
			}
			resolver := view.newResolver(p.CurrentDirectory())
			containingFile := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(base, "__import__.js"))
			result, _, _ := resolver.ResolveModuleName(name, containingFile, core.ResolutionModeCommonJS, nil)
			if view.failure.Error != "" {
				resolveError, recursive, terminal = view.failure.Error, view.failure.recursive, view.failure.terminal
				break
			}
			if !view.unresolved && result != nil && result.IsResolved() {
				if literalBackslash && !view.nodeTarget {
					continue bases
				}
				if view.builtin {
					resolveError = ""
					continue bases
				}
				return Result{Path: view.resolveRealpath(result.ResolvedFileName.AsString()), ResourceSuffix: view.resourceSuffix}
			}
			if view.exportsFile != "" {
				terminal = true
				request := name
				if view.importsTarget != "" {
					request = view.importsTarget
				}
				packageName, _ := module.ParsePackageName(request)
				subpath := "." + strings.TrimPrefix(request, packageName)
				resolveError = `"` + subpath + `" is not exported under the conditions ` + conditionsKey + " from package " + tspath.GetDirectoryPath(view.exportsFile) + " (see exports field in " + view.exportsFile + ")"
				if view.unresolved {
					missingExport = true
					resolveError = "Package path " + subpath + " is exported from package " + tspath.GetDirectoryPath(view.exportsFile) + ", but no valid target file was found (see exports field in " + view.exportsFile + ")"
				}
				// A found package's exports failure cannot fall through to a
				// different copy in a later module directory.
				break
			} else if view.importsFile != "" && !view.importsMatched {
				terminal = true
				resolveError = "Package import " + name + " is not imported from package " + tspath.GetDirectoryPath(view.importsFile) + " (see imports field in " + view.importsFile + ")"
			}
			if view.importsFile != "" {
				if name == "#" {
					resolveError = "Request should have at least 2 characters"
				} else if strings.HasSuffix(name, "/") {
					resolveError = "Resolving to directories is not possible with the imports field (request was " + name + ")"
				}
			}
		}
	}
	return Result{Error: resolveError, recursive: recursive, terminal: terminal, missingExport: missingExport}
}

// The private view projects runtime candidates onto tsgo's file probes.
// A marked package target retains its exact extension (including .node or
// .d.ts); unmarked index/file probes use the caller's extension list. This
// reuses tsgo's package/exports traversal without exposing a second source host.
const nodeTargetSuffix = ".__rslint_node_target__.js"

// An extra component preserves every original export-path component for tsgo's
// validation. A TS probe checks the file directly, without requiring the
// original target to exist as a directory first.
const nodeExportSuffix = "/.__rslint_node_export__.ts"
const nodeDirectoryExportSuffix = "/.__rslint_node_directory_export__.ts"
const nodeBuiltinTarget = "__rslint_node_builtin__.ts"

type nodeResolutionFS struct {
	vfs.FS
	folder            string
	base              string
	options           Options
	resolver          *nodeResolver
	conditionsKey     string
	packageCache      *packageJSONCache
	resourceSuffix    string
	failure           Result
	explicitExtension string
	resolved          map[string]string
	activeDirectories map[string]bool
	unresolved        bool
	request           string
	noModuleSearch    bool
	blockedDirectory  string
	fullySpecified    bool
	exportsFile       string
	importsFile       string
	importsMatched    bool
	importsTarget     string
	builtin           bool
	// nodeTarget records that an exports or imports target was selected, and
	// exportsKeys and importsKeys the keys that match a request without a
	// pattern. NodeExports only.
	nodeTarget  bool
	exportsKeys map[string]bool
	importsKeys map[string]bool
}

type nodeResolutionHost struct {
	fs  vfs.FS
	cwd tspath.RootedDirectoryPath
}

func (h *nodeResolutionHost) FS() vfs.FS                                      { return h.fs }
func (h *nodeResolutionHost) GetCurrentDirectory() tspath.RootedDirectoryPath { return h.cwd }

func rootedDirOrRoot(cwd string) tspath.RootedDirectoryPath {
	if dir, ok := tspath.TryRootedPathFromAbsolute(cwd); ok {
		return tspath.RootedDirectoryPathFromPath(dir)
	}
	return tspath.RootedDirectoryPathFromNormalized("/")
}

func (f *nodeResolutionFS) baseFileExists(name string) bool {
	rooted, ok := tspath.TryRootedFilePathFromAbsolute(name)
	return ok && f.FS.FileExists(rooted)
}

func (f *nodeResolutionFS) baseDirectoryExists(name string) bool {
	rooted, ok := tspath.TryRootedPathFromAbsolute(name)
	return ok && f.FS.DirectoryExists(tspath.RootedDirectoryPathFromPath(rooted))
}

func (f *nodeResolutionFS) baseReadFile(name string) (string, bool) {
	rooted, ok := tspath.TryRootedFilePathFromAbsolute(name)
	if !ok {
		return "", false
	}
	return f.FS.ReadFile(rooted)
}

func (f *nodeResolutionFS) newResolver(cwd string) *module.DefaultResolver {
	return module.NewResolver(module.ResolverOptions{
		Host: &nodeResolutionHost{fs: f, cwd: rootedDirOrRoot(cwd)},
		CompilerOptions: &core.CompilerOptions{
			ModuleResolution: core.ModuleResolutionKindBundler,
			NoDtsResolution:  core.TSTrue, ResolveJsonModule: core.TSTrue,
			CustomConditions: f.options.Conditions,
			// Keep probes in the projected namespace. The caller maps the selected
			// file via Realpath; tsgo must not remap an already physical path.
			PreserveSymlinks: core.TSTrue,
		},
		ContentMappers: &module.ContentMapperResolution{
			Extensions: append(slices.Clone(f.options.Extensions), f.explicitExtension),
		},
	})
}

func (f *nodeResolutionFS) physical(name string) string {
	name = strings.ReplaceAll(name, nodeTargetSuffix+"/", "/")
	name = strings.ReplaceAll(name, nodeExportSuffix+"/", "/")
	if index := strings.LastIndex(name, "/node_modules"); index >= 0 && (len(name) == index+13 || name[index+13] == '/') {
		rest := strings.TrimPrefix(name[index+13:], "/")
		if tspath.IsRootedDiskPath(f.folder) {
			name = tspath.ResolvePath(f.folder, rest)
		} else {
			name = tspath.ResolvePath(name[:index+1], f.folder, rest)
		}
	}
	// Node encodes filesystem paths as UTF-8, replacing each unpaired UTF-16
	// surrogate. Keep the original JavaScript value for matching and messages.
	if !utf8.ValidString(name) {
		name = string(utf16.Decode(ecmascript.StringCodeUnits(name)))
	}
	return name
}

func (f *nodeResolutionFS) probe(name string, applyAlias bool) string {
	return f.probeCandidate(name, applyAlias, true)
}

func (f *nodeResolutionFS) probeCandidate(name string, applyAlias, allowExact bool) string {
	if result, matched := f.aliasFile(name); matched {
		return result
	}

	if aliases, ok := f.options.ExtensionAliases[path.Ext(name)]; ok && applyAlias && (!f.resolver.mainTarget || f.options.AliasPackageTargets) && (!f.options.AliasPackageTargets || !tspath.FileExtensionIsOneOf(name, tspath.SupportedDeclarationExtensions)) {
		for _, extension := range aliases {
			candidate := strings.TrimSuffix(name, path.Ext(name)) + extension
			if found := f.probeFile(candidate); found != "" {
				return found
			}
		}
		if !f.options.AliasPackageTargets {
			return ""
		}
	} else if allowExact && f.baseFileExists(name) {
		return name
	}
	if f.fullySpecified {
		return ""
	}
	for _, extension := range f.options.Extensions {
		if found := f.probeFile(name + extension); found != "" {
			return found
		}
	}
	return ""
}

func (f *nodeResolutionFS) aliasFile(name string) (string, bool) {
	result, matched := f.resolver.matchAliases(name, f.options.Aliases, f.resolver.aliases)
	if !matched {
		result, matched = f.resolver.aliasField(name, tspath.GetDirectoryPath(name), true)
	}
	if !matched {
		return "", false
	}
	return f.redirectedFile(name, result), true
}

func (f *nodeResolutionFS) redirectedFile(name string, result Result) string {
	if result.recursive || result.terminal {
		f.failure = result
	}
	if result.Error != "" {
		return ""
	}
	if result.Path == "" {
		f.builtin = true
		return name
	}
	f.resourceSuffix = result.ResourceSuffix
	return result.Path
}

func (f *nodeResolutionFS) probeFile(name string) string {
	if result, matched := f.aliasFile(name); matched {
		return result
	}
	if f.baseFileExists(name) {
		return name
	}
	return ""
}

func (f *nodeResolutionFS) FileExists(path tspath.RootedFilePath) bool {
	name := path.AsString()
	physical := f.physical(name)
	var resolved string
	switch {
	case strings.HasPrefix(f.request, "#") && tspath.GetBaseFileName(physical) == nodeBuiltinTarget:
		f.builtin = true
		return true
	case strings.HasSuffix(physical, "/package.json"):
		return f.hasCachedPackageJSON(physical) || f.baseFileExists(physical)
	case strings.HasSuffix(physical, nodeDirectoryExportSuffix):
		if f.options.AliasPackageTargets && !f.options.NodeExports {
			target := tspath.RemoveTrailingDirectorySeparator(strings.TrimSuffix(physical, nodeDirectoryExportSuffix))
			resolved = f.probe(target, true)
			if resolved == "" && !f.options.NoDirectory && !f.fullySpecified && f.baseDirectoryExists(target) && !f.activeDirectories[target] {
				logicalTarget := tspath.RemoveTrailingDirectorySeparator(strings.TrimSuffix(name, nodeDirectoryExportSuffix))
				if base := tspath.GetBaseFileName(logicalTarget); base != "" {
					if f.activeDirectories == nil {
						f.activeDirectories = map[string]bool{}
					}
					f.activeDirectories[target] = true
					directory := tspath.GetDirectoryPath(logicalTarget)
					result, _, _ := f.newResolver(directory).ResolveModuleName("./"+base, tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(directory, "__import__.js")), core.ResolutionModeCommonJS, nil)
					delete(f.activeDirectories, target)
					if result != nil && result.IsResolved() {
						resolved = f.resolvedPath(result.ResolvedFileName.AsString())
					}
				}
			}
		}
		if resolved == "" {
			// Upstream rejects directory targets with a trailing separator (or
			// when AliasPackageTargets resolves neither a file nor a directory index).
			f.unresolved = true
			return true
		}
	case strings.HasSuffix(physical, "/"+nodeMainTarget+nodeTargetSuffix):
		if f.fullySpecified {
			return false
		}
		result := f.resolver.mainEntry(tspath.GetDirectoryPath(physical))
		if result.recursive || result.terminal {
			f.failure = result
			return true
		}
		resolved = f.redirectedFile(physical, result)
	case strings.HasSuffix(physical, nodeTargetSuffix), strings.HasSuffix(physical, nodeExportSuffix):
		if f.fullySpecified && strings.HasSuffix(physical, nodeTargetSuffix) {
			return false
		}
		target := strings.TrimSuffix(strings.TrimSuffix(physical, nodeTargetSuffix), nodeExportSuffix)
		// Relative imports maps honor extension aliases; package main and
		// exports targets retain their explicitly selected extensions unless
		// AliasPackageTargets opts into TypeScript resolver semantics.
		applyAlias := f.options.AliasPackageTargets || (strings.HasPrefix(f.request, "#") && f.importsTarget == "")
		// Node accepts an exports or imports target only as an existing file.
		exactTarget := f.options.NodeExports && strings.HasSuffix(physical, nodeExportSuffix)
		if exactTarget {
			if path, suffix, ok := f.nodeTargetPath(target); ok {
				resolved = f.probeFile(path)
				if resolved != "" {
					f.resourceSuffix = suffix
				}
			}
			f.nodeTarget = f.nodeTarget || resolved != ""
		} else {
			resolved = f.probe(target, applyAlias)
		}
		if resolved == "" && !exactTarget && !f.options.NoDirectory && !f.fullySpecified && !strings.HasSuffix(target, "/") && f.baseDirectoryExists(target) && !f.activeDirectories[target] {
			// enhanced-resolve permits directory exports. Ask tsgo to resolve
			// their main/index using its regular relative-directory traversal.
			// Guard package main cycles before creating a nested resolver.
			if f.activeDirectories == nil {
				f.activeDirectories = map[string]bool{}
			}
			f.activeDirectories[target] = true
			logicalTarget := strings.TrimSuffix(strings.TrimSuffix(name, nodeTargetSuffix), nodeExportSuffix)
			directory := tspath.GetDirectoryPath(logicalTarget)
			result, _, _ := f.newResolver(directory).ResolveModuleName("./"+tspath.GetBaseFileName(logicalTarget), tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(directory, "__import__.js")), core.ResolutionModeCommonJS, nil)
			delete(f.activeDirectories, target)
			if result != nil && result.IsResolved() {
				resolved = f.resolveRealpath(result.ResolvedFileName.AsString())
			}
		}
		if resolved == "" && strings.HasSuffix(physical, nodeExportSuffix) {
			// Stop tsgo after its first valid exports target, even when that
			// target is missing. The caller discards this synthetic result.
			// This leaves target validation and condition selection in tsgo.
			f.unresolved = true
			return true
		}
	case (f.options.MainFiles != nil || f.fullySpecified) && f.isDirectoryIndex(name, physical):
		if f.fullySpecified {
			return false
		}
		for _, entry := range f.options.MainFiles {
			if strings.Contains(entry, `\`) && tspath.GetRootLength(physical) == 1 && !tspath.IsRootedDiskPath(entry) {
				continue
			}
			if resolved = f.probe(tspath.ResolvePath(tspath.GetDirectoryPath(physical), entry), false); resolved != "" {
				break
			}
		}
	case f.options.AliasPackageTargets:
		resolved = f.probeTSRequest(name, physical)
	case f.explicitExtension != "" && strings.HasSuffix(physical, f.explicitExtension) && !f.isSyntheticJSAppend(physical):
		resolved = f.probe(physical, true)
	case strings.HasSuffix(physical, ".js"):
		resolved = f.probe(strings.TrimSuffix(physical, ".js"), false)
	}
	if resolved != "" {
		f.resolved[name] = resolved
	}
	return resolved != ""
}

// encodedSeparator is Node's own check for an escaped path separator. It only
// folds ASCII letters, which RE2 and JavaScript fold alike.
var encodedSeparator = regexp.MustCompile(`(?i)%2F|%5C`)

// invalidSegment is Node's check for a `.`, `..` or `node_modules` segment,
// spelled with or without percent-escapes, between either separator. Node
// rejects an exports or imports target, or a request's pattern match, that
// contains one.
var invalidSegment = esregexp.MustCompile(`(^|\\|\/)((\.|%2e)(\.|%2e)?|(n|%6e|%4e)(o|%6f|%4f)(d|%64|%44)(e|%65|%45)(_|%5f)(m|%6d|%4d)(o|%6f|%4f)(d|%64|%44)(u|%75|%55)(l|%6c|%4c)(e|%65|%45)(s|%73|%53))(\\|\/|$)`, "i")

// nodeValidTarget reports whether Node accepts a relative target's segments.
// Other target shapes are validated by tsgo.
func nodeValidTarget(target string) bool {
	return !strings.HasPrefix(target, "./") || !invalidSegment.Test(target[2:])
}

// nodeURLBackslash reports a request whose backslashes Node may read as
// separators: one that goes through an imports map, or one whose package name
// has none, so that only the package's exports can see them.
func nodeURLBackslash(name string) bool {
	if strings.HasPrefix(name, "#") {
		return true
	}
	packageName, _ := module.ParsePackageName(strings.ReplaceAll(name, `\`, "/"))
	return !strings.Contains(name[:min(len(packageName), len(name))], `\`)
}

// nodeExactKeys collects the keys of an exports or imports map that Node
// matches without a pattern. A string or array exports only a package's root.
func nodeExactKeys(value hujson.Value) map[string]bool {
	keys := map[string]bool{".": true}
	if object, ok := value.Value.(*hujson.Object); ok {
		for _, member := range object.Members {
			if key := nodePackageMemberName(member); !strings.Contains(key, "*") {
				keys[key] = true
			}
		}
	}
	return keys
}

// invalidPatternMatch reports a request whose pattern match Node rejects.
// Node checks only the text a pattern matched; the key's own text comes from
// the package and names valid segments, so the whole subpath is checked.
func (f *nodeResolutionFS) invalidPatternMatch() bool {
	if strings.HasPrefix(f.request, "#") && !f.importsKeys[f.request] && invalidSegment.Test(f.request) {
		return true
	}
	request := f.request
	if f.importsTarget != "" {
		request = f.importsTarget
	}
	if strings.HasPrefix(request, "#") || tspath.IsExternalModuleNameRelative(request) {
		return false
	}
	packageName, _ := module.ParsePackageName(request)
	subpath := request[min(len(packageName), len(request)):]
	return subpath != "" && !f.exportsKeys["."+subpath] && invalidSegment.Test(subpath)
}

// nodeTargetPath converts an exports or imports target, after any pattern is
// substituted, to the file Node reads. The part inside the package is a URL:
// an escaped `/` or `\` anywhere in it is invalid, a query or fragment is
// retained separately, a backslash separates segments, and percent-escapes are
// decoded to UTF-8 before the path is normalized.
func (f *nodeResolutionFS) nodeTargetPath(target string) (string, string, bool) {
	root := ""
	for _, owner := range []string{f.exportsFile, f.importsFile} {
		if owner == "" {
			continue
		}
		directory := tspath.GetDirectoryPath(owner) + "/"
		if strings.HasPrefix(target, directory) && len(directory) > len(root) {
			root = directory
		}
	}
	if root == "" {
		return target, "", true
	}
	if f.invalidPatternMatch() || f.unexportedDirectory() {
		return "", "", false
	}
	inner := target[len(root):]
	if encodedSeparator.MatchString(inner) {
		return "", "", false
	}
	suffix := ""
	if index := strings.IndexAny(inner, "?#"); index >= 0 {
		suffix = inner[index:]
		inner = inner[:index]
	}
	decoded, err := url.PathUnescape(strings.ReplaceAll(inner, `\`, "/"))
	// A file path cannot end in a separator.
	if err != nil || !utf8.ValidString(decoded) || strings.HasSuffix(decoded, "/") {
		return "", "", false
	}
	return tspath.NormalizePath(root + decoded), suffix, true
}

// unexportedDirectory reports a request ending in `/`, such as `pkg/` or
// `pkg/sub/`, that no exact key exports. In Node a pattern never matches an
// empty string, and one that matches such a request names a directory rather
// than a file, so neither resolves.
func (f *nodeResolutionFS) unexportedDirectory() bool {
	// A `/` in a query or fragment is not part of the path.
	endsInSeparator := func(request string) bool {
		if index := strings.IndexAny(request, "?#"); index >= 0 {
			request = request[:index]
		}
		return strings.HasSuffix(request, "/")
	}
	if strings.HasPrefix(f.request, "#") && endsInSeparator(f.request[1:]) && !f.importsKeys[f.request] {
		return true
	}
	request := f.request
	if f.importsTarget != "" {
		request = f.importsTarget
	}
	if strings.HasPrefix(request, "#") || tspath.IsExternalModuleNameRelative(request) {
		return false
	}
	packageName, _ := module.ParsePackageName(request)
	subpath := request[min(len(packageName), len(request)):]
	return endsInSeparator(subpath) && !f.exportsKeys["."+subpath]
}

func (f *nodeResolutionFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	name := path.AsString()
	if f.noModuleSearch && tspath.GetBaseFileName(name) == "node_modules" {
		return false
	}
	physical := strings.TrimSuffix(strings.TrimSuffix(f.physical(name), nodeTargetSuffix), nodeExportSuffix)
	if f.fullySpecified {
		if tspath.IsExternalModuleNameRelative(f.request) {
			if physical == tspath.ResolvePath(f.base, f.request) {
				return false
			}
		} else if strings.HasSuffix(name, "/node_modules/"+strings.TrimRight(f.request, "/")) {
			return false
		}
	}
	return (f.blockedDirectory == "" || strings.TrimRight(physical, "/") != strings.TrimRight(f.blockedDirectory, "/")) && f.baseDirectoryExists(physical)
}

func (f *nodeResolutionFS) isSyntheticJSAppend(physical string) bool {
	if f.explicitExtension != ".js" || !tspath.IsExternalModuleNameRelative(f.request) {
		return false
	}
	if _, hasAlias := f.options.ExtensionAliases[".js"]; hasAlias {
		return false
	}
	return physical == tspath.ResolvePath(f.base, f.request)+".js"
}

func (f *nodeResolutionFS) resolvedPath(name string) string {
	if resolved := f.resolved[name]; resolved != "" {
		return resolved
	}
	return f.physical(name)
}

func (f *nodeResolutionFS) resolveRealpath(name string) string {
	resolved := f.resolvedPath(name)
	if f.options.PreserveSymlinks {
		return resolved
	}
	if rooted, ok := tspath.TryRootedPathFromAbsolute(resolved); ok {
		return f.FS.Realpath(rooted).AsString()
	}
	return resolved
}

func (f *nodeResolutionFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	result := f.resolveRealpath(path.AsString())
	if rooted, ok := tspath.TryRootedPathFromAbsolute(result); ok {
		return rooted
	}
	return path
}

// Remember the selected request for diagnostics; tsgo still resolves its target.
func (f *nodeResolutionFS) recordImports(entries *hujson.Object, fileName string) {
	f.importsFile = fileName
	f.importsKeys = nodeExactKeys(hujson.Value{Value: entries})
	var best string
	for _, entry := range entries.Members {
		key := nodePackageMemberName(entry)
		pattern := core.TryParsePattern(key)
		if !pattern.IsValid() || !pattern.Matches(f.request) {
			continue
		}
		if best != "" && key != f.request && (best == f.request || module.ComparePatternKeys(key, best) >= 0) {
			continue
		}
		best = key
		target := entry.Value
		if conditions, ok := target.Value.(*hujson.Object); ok {
			target, _ = nodeExportArrayCondition(conditions, f.options.Conditions)
		}
		f.importsMatched, f.importsTarget = false, ""
		if literal, ok := target.Value.(hujson.Literal); ok {
			if literal.Kind() == '"' && literal.String() != "" {
				f.importsMatched = true
				name := literal.String()
				if pattern.StarIndex >= 0 {
					name = strings.ReplaceAll(name, "*", pattern.MatchedText(f.request))
				}
				if !tspath.IsExternalModuleNameRelative(name) {
					f.importsTarget = name
					f.fullySpecified = false
				}
			}
		} else {
			f.importsMatched = target.Value != nil
		}
	}
}

// Let tsgo select imports-map keys and conditions, including redirects to Node
// builtins that have no file for a compiler resolver to find.
func markNodeImportTargets(value *hujson.Value, options Options) {
	switch v := value.Value.(type) {
	case hujson.Literal:
		if v.Kind() == '"' {
			target := v.String()
			if options.NodeExports && !nodeValidTarget(target) {
				value.Value = hujson.Literal("null")
				return
			}
			if index := strings.IndexAny(target, "?#"); index > 0 && isURLTarget(target, options) {
				target = target[:index]
				value.Value = hujson.String(target)
			}
			if modules.IsNodeBuiltin(target) {
				value.Value = hujson.String("./" + nodeBuiltinTarget)
			} else if strings.HasPrefix(target, "./") {
				markNodeTargets(value, nodeExportSuffix)
			}
		}
	case *hujson.Object:
		for i := range v.Members {
			markNodeImportTargets(&v.Members[i].Value, options)
		}
	case *hujson.Array:
		if !prepareNodeExports(value, options) {
			value.Value = &hujson.Array{}
			return
		}
		for i := range v.Elements {
			markNodeImportTargets(&v.Elements[i], options)
			if target, ok := v.Elements[i].Value.(hujson.Literal); ok && target.Kind() == '"' && !tspath.IsExternalModuleNameRelative(target.String()) {
				// Package targets stop on resolution failure just like the
				// marked file targets; tsgo must not try a later array entry.
				v.Elements = v.Elements[:i+1]
				if i == 0 {
					value.Value = target
				}
				break
			}
		}
	}
}

// tsgo owns exports paths, patterns and ordinary condition selection. Only
// normalize enhanced-resolve's array behavior: primitive entries invalidate an
// array; nested arrays and unmatched/null conditional entries are skipped.
// NodeExports skips primitive entries as well and flattens a nested array in
// place, as Node tries its entries in order before moving on.
func prepareNodeExports(value *hujson.Value, options Options) bool {
	conditions := options.Conditions
	switch object := value.Value.(type) {
	case *hujson.Object:
		for i := range object.Members {
			if !prepareNodeExports(&object.Members[i].Value, options) {
				object.Members[i].Value.Value = hujson.Literal("null")
			}
		}
	case *hujson.Array:
		targets := make([]hujson.Value, 0, len(object.Elements))
		for _, target := range object.Elements {
			switch candidate := target.Value.(type) {
			case hujson.Literal:
				if candidate.Kind() != '"' {
					if options.NodeExports {
						continue
					}
					return false
				}
				if options.NodeExports && !nodeValidTarget(candidate.String()) {
					continue
				}
			case *hujson.Array:
				if !options.NodeExports {
					continue
				}
			case *hujson.Object:
				selected, ok := nodeExportArrayCondition(candidate, conditions)
				if !ok {
					continue
				}
				target = selected
				if literal, ok := target.Value.(hujson.Literal); ok && (literal.Kind() != '"' || literal.String() == "") {
					continue
				}
				if literal, ok := target.Value.(hujson.Literal); ok && options.NodeExports && !nodeValidTarget(literal.String()) {
					continue
				}
			}
			if !prepareNodeExports(&target, options) {
				return false
			}
			if nested, ok := target.Value.(*hujson.Array); ok && options.NodeExports {
				targets = append(targets, nested.Elements...)
				continue
			}
			targets = append(targets, target)
		}
		object.Elements = targets
	case hujson.Literal:
		if object.Kind() == '"' {
			target := object.String()
			if options.NodeExports && !nodeValidTarget(target) {
				return false
			}
			if index := strings.IndexAny(target, "?#"); index > 0 && isURLTarget(target, options) {
				value.Value = hujson.String(target[:index])
			}
		}
	}
	return true
}

// isURLTarget reports a target whose `?` and `#` are removed before tsgo
// sees it. NodeExports keeps them: a bare imports target is a package request,
// taken literally, and a relative target is read as a URL only once a pattern
// has been substituted into it.
func isURLTarget(_ string, options Options) bool {
	return !options.NodeExports
}

// A conditional null inside an exports array is skipped by enhanced-resolve,
// while tsgo treats it as a blocked resolution. Select only these array entries
// here; ordinary conditional exports remain untouched for tsgo to select.
func nodeExportArrayCondition(object *hujson.Object, conditions []string) (hujson.Value, bool) {
	for _, member := range object.Members {
		key := nodePackageMemberName(member)
		if key == "default" || slices.Contains(conditions, key) {
			if nested, ok := member.Value.Value.(*hujson.Object); ok {
				if selected, found := nodeExportArrayCondition(nested, conditions); found {
					return selected, true
				}
			} else {
				return member.Value, true
			}
		}
	}
	return hujson.Value{}, false
}

func nodePackageMemberName(member hujson.ObjectMember) string {
	name, ok := member.Name.Value.(hujson.Literal)
	if !ok {
		return ""
	}
	return name.String()
}

func markNodeTargets(value *hujson.Value, suffix string) {
	switch v := value.Value.(type) {
	case hujson.Literal:
		if v.Kind() == '"' {
			// Preserve invalid targets for tsgo's validation; appending a
			// slash would turn "." into an apparently valid "./..." target.
			if suffix == nodeExportSuffix && !strings.HasPrefix(v.String(), "./") {
				return
			}
			if suffix == nodeExportSuffix && strings.HasSuffix(v.String(), "/") {
				suffix = nodeDirectoryExportSuffix
			}
			value.Value = hujson.String(v.String() + suffix)
		}
	case *hujson.Object:
		for i := range v.Members {
			markNodeTargets(&v.Members[i].Value, suffix)
		}
	case *hujson.Array:
		for i := range v.Elements {
			markNodeTargets(&v.Elements[i], suffix)
		}
	}
}

// tsgo activates the require condition for CommonJS internally. Remove inactive
// conditions before handing it exports/imports, so an explicit override can
// replace that default as well as add custom conditions. Keep subpath keys.
func filterNodeConditions(value *hujson.Value, conditions []string) {
	switch object := value.Value.(type) {
	case *hujson.Object:
		hasPathKeys := slices.ContainsFunc(object.Members, func(member hujson.ObjectMember) bool {
			key := nodePackageMemberName(member)
			return strings.HasPrefix(key, ".") || strings.HasPrefix(key, "#")
		})
		if !hasPathKeys {
			object.Members = slices.DeleteFunc(object.Members, func(member hujson.ObjectMember) bool {
				key := nodePackageMemberName(member)
				return !strings.HasPrefix(key, ".") && !strings.HasPrefix(key, "#") && key != "default" && !slices.Contains(conditions, key)
			})
		}
		for i := range object.Members {
			filterNodeConditions(&object.Members[i].Value, conditions)
		}
	case *hujson.Array:
		for i := range object.Elements {
			filterNodeConditions(&object.Elements[i], conditions)
		}
	}
}
