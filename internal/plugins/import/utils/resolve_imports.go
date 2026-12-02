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
	importTargetNull                              // explicit null; stops objects, becomes none in arrays
	importTargetNotFound                          // bare package missing; stops objects, becomes none in arrays
	importTargetInvalid                           // invalid target or empty []; stops objects, kept as last error in arrays
	importTargetResolved                          // valid ./ target (found or missing) or found bare package; stops everywhere
)

type hashImportState struct {
	p              *program.Program
	sourceFile     *ast.SourceFile
	options        *core.CompilerOptions
	fileName       string
	pkgDir         string
	hostPkgName    string
	subpath        string
	isPattern      bool
	conditions     []string
	versionedTypes bool
	mode           core.ResolutionMode
	hasSpecifier   bool
}

type hideHostPackageFS struct {
	vfs.FS
	hostPackageJSON string
}

func (f hideHostPackageFS) ReadFile(path string) (string, bool) {
	if tspath.ComparePaths(path, f.hostPackageJSON, tspath.ComparePathsOptions{UseCaseSensitiveFileNames: f.UseCaseSensitiveFileNames()}) == 0 {
		return "{}", f.FileExists(path)
	}
	return f.FS.ReadFile(path)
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

func hashImportConditions(options *core.CompilerOptions, mode core.ResolutionMode, hasSpecifier bool) ([]string, bool) {
	if options == nil {
		return typescriptFallbackConditions, false
	}
	var base []string
	if hasSpecifier {
		base = module.GetConditions(options, mode)
	}
	conditions := make([]string, 0, len(base)+8)
	add := func(cond string) {
		if !slices.Contains(conditions, cond) {
			conditions = append(conditions, cond)
		}
	}
	for _, cond := range base {
		add(cond)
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
	return conditions, slices.Contains(conditions, "types")
}

// resolvePackageImport evaluates package.json `imports` directly so fallback
// arrays preserve earlier non-TypeScript assets (such as `.css`) ahead of later
// JS targets, conditional arrays fall back on missing packages while rejecting
// empty arrays, and bare package targets resolve from `node_modules` without
// self-referencing the host package.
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
	conditions, versionedTypes := hashImportConditions(options, mode, hasSpecifier)
	state := hashImportState{
		p:              p,
		sourceFile:     sourceFile,
		options:        options,
		fileName:       fileName,
		pkgDir:         pkgDir,
		hostPkgName:    parsed.pkgName,
		subpath:        subpath,
		isPattern:      isPattern,
		conditions:     conditions,
		versionedTypes: versionedTypes,
		mode:           mode,
		hasSpecifier:   hasSpecifier,
	}
	resolved, outcome := state.eval(entryVal)
	return resolved, outcome == importTargetResolved && resolved != ""
}

func (r *hashImportState) eval(value hujson.Value) (string, importTargetState) {
	switch v := value.Value.(type) {
	case hujson.Literal:
		if string(v) == "null" {
			return "", importTargetNull
		}
		if v.Kind() != '"' {
			return "", importTargetInvalid
		}
		return r.evalString(v.String())
	case *hujson.Object:
		for _, member := range v.Members {
			cond := importMemberName(member)
			if cond != "default" && !slices.Contains(r.conditions, cond) && (!r.versionedTypes || !module.IsApplicableVersionedTypesKey(cond)) {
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

func (r *hashImportState) evalString(target string) (string, importTargetState) {
	if target == "" {
		return "", importTargetInvalid
	}
	if !r.isPattern && r.subpath != "" && !strings.HasSuffix(target, "/") {
		return "", importTargetInvalid
	}
	if strings.HasPrefix(target, "./") {
		parts := tspath.GetPathComponents(target, "")
		if len(parts) > 2 && (slices.Contains(parts[2:], "..") || slices.Contains(parts[2:], ".") || slices.Contains(parts[2:], "node_modules")) {
			return "", importTargetInvalid
		}
		subpathParts := tspath.GetPathComponents(r.subpath, "")
		if slices.Contains(subpathParts, "..") || slices.Contains(subpathParts, ".") || slices.Contains(subpathParts, "node_modules") {
			return "", importTargetInvalid
		}
		relTarget := target + r.subpath
		if r.isPattern {
			relTarget = strings.ReplaceAll(target, "*", r.subpath)
		}
		if strings.HasSuffix(relTarget, "/") {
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
	if resolved, ok := r.resolveBareTarget(pkgReq); ok {
		return resolved, importTargetResolved
	}
	return "", importTargetNotFound
}

func (r *hashImportState) resolveRelativeTarget(relTarget string) string {
	pkgAnchor := tspath.CombinePaths(r.pkgDir, "__rslint__.ts")
	tryTS := func() string {
		if !r.hasSpecifier || r.options == nil || tspath.FileExtensionIsOneOf(relTarget, tspath.SupportedDeclarationExtensions) {
			return ""
		}
		absTarget := tspath.ResolvePath(r.pkgDir, relTarget)
		resolved, _ := noPathsResolver(r.p, r.options).ResolveModuleName(absTarget, r.fileName, r.mode, nil)
		if resolved == nil || !resolved.IsResolved() || isDisallowedArbitraryExtension(r.options, r.sourceFile, resolved.Extension) {
			return ""
		}
		if !r.options.PreserveSymlinks.IsTrue() {
			return resolveSymlinkPreservingCase(r.p, resolved.ResolvedFileName)
		}
		return resolved.ResolvedFileName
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

func (r *hashImportState) resolveBareTarget(pkgReq string) (string, bool) {
	if pkgReq == "" || strings.HasPrefix(pkgReq, "#") || tspath.IsExternalModuleNameRelative(pkgReq) || modules.IsNodeBuiltin(pkgReq) {
		return "", false
	}
	packageName, _ := module.ParsePackageName(pkgReq)
	if packageName == "" {
		return "", false
	}
	pkgAnchor := tspath.CombinePaths(r.pkgDir, "__rslint__.ts")
	if r.hasSpecifier && r.options != nil && !tspath.FileExtensionIsOneOf(pkgReq, tspath.SupportedDeclarationExtensions) {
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
			return resolved.ResolvedFileName, true
		}
	}
	return resolvePreparedFallback(r.p, typescriptNoSelfRefFallbackOptions, pkgAnchor, pkgReq)
}
