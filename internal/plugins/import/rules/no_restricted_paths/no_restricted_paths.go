package no_restricted_paths

import (
	_ "embed"
	"fmt"
	"runtime"
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	import_utils "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/isglob"
	"github.com/web-infra-dev/rslint/internal/utils/minimatch3"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

//go:embed no_restricted_paths.schema.json
var schemaJSON []byte

type zone struct {
	targets   []string
	fromPaths []string
	except    []string
	message   string
}

type ruleOptions struct {
	zones    []zone
	basePath string
}

type compiledTarget struct {
	isGlob     bool
	glob       import_utils.CompiledGlob
	components []string
	firstSeg   string
}

func (t *compiledTarget) matches(fileName string, windows bool) bool {
	if t.isGlob {
		return t.glob.Match(fileName)
	}
	return containsPathPrecomputed(fileName, t.components, t.firstSeg, windows)
}

type compiledZone struct {
	zone
	targets        []compiledTarget
	validatorsOnce sync.Once
	validators     []pathValidator
}

func (z *compiledZone) matchesFile(fileName string, windows bool) bool {
	for i := range z.targets {
		if z.targets[i].matches(fileName, windows) {
			return true
		}
	}
	return false
}

func (z *compiledZone) getValidators(basePath string, windows bool) []pathValidator {
	z.validatorsOnce.Do(func() {
		z.validators = makePathValidators(z.fromPaths, z.except, basePath, windows)
	})
	return z.validators
}

type compiledBaseZones struct {
	zones []compiledZone
}

type compiledOptions struct {
	opts      ruleOptions
	baseCache import_utils.StringKeyCache[*compiledBaseZones]
}

var emptyCompiledOptions = &compiledOptions{}

func getCompiledOptions(ctx rule.RuleContext, options []any) *compiledOptions {
	if len(options) == 0 {
		return emptyCompiledOptions
	}
	return rule.CachedByOptions(ctx, options, func() *compiledOptions {
		opts := parseOptions(options)
		if len(opts.zones) == 0 {
			return emptyCompiledOptions
		}
		return &compiledOptions{opts: opts}
	})
}

func (c *compiledOptions) zonesForBasePath(basePath string, windows bool) *compiledBaseZones {
	return c.baseCache.GetOrBuild(basePath, func() *compiledBaseZones {
		zones := make([]compiledZone, len(c.opts.zones))
		for i, z := range c.opts.zones {
			targets := make([]compiledTarget, len(z.targets))
			for j, target := range z.targets {
				targetPath := tspath.ResolvePath(basePath, target)
				if isglob.Is(targetPath) {
					targets[j] = compiledTarget{
						isGlob: true,
						glob:   import_utils.CompileGlob(targetPath, minimatch3.Options{}),
					}
				} else {
					targets[j] = compiledTarget{
						components: pathComponents(targetPath),
						firstSeg:   firstPathSegment(targetPath),
					}
				}
			}
			zones[i] = compiledZone{
				zone:    z,
				targets: targets,
			}
		}
		return &compiledBaseZones{zones: zones}
	})
}

// pathValidator decides, for one `from` entry of a zone, whether an import is
// restricted and whether the zone's `except` list applies to it.
type pathValidator struct {
	isPathRestricted   func(globCache *import_utils.GlobMatcherCache, absoluteImportPath string) bool
	hasValidExceptions bool
	isPathException    func(globCache *import_utils.GlobMatcherCache, absoluteImportPath string) bool
	invalidException   rule.RuleMessage
}

// NoRestrictedPathsRule enforces which files may be imported inside a zone.
//
// See: https://github.com/import-js/eslint-plugin-import/blob/main/src/rules/no-restricted-paths.js
var NoRestrictedPathsRule = rule.Rule{
	Name:                     "import/no-restricted-paths",
	RequiresModuleResolution: true,
	Schema:                   rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		compiled := getCompiledOptions(ctx, options)
		if len(compiled.opts.zones) == 0 {
			return nil
		}

		// `path.relative` and Minimatch both pick their win32 flavor from the
		// platform rather than the host file system, so a case-insensitive
		// volume on macOS still gets a case-sensitive compare.
		windows := runtime.GOOS == "windows"
		currentFilename := ctx.SourceFile.FileName().AsString()

		var basePath string
		var matchingZones []*compiledZone
		zonesResolved := false
		resolveZones := func(cwd string) {
			basePath = resolveBasePathFromCwd(cwd, compiled.opts.basePath)
			baseZones := compiled.zonesForBasePath(basePath, windows)
			for i := range baseZones.zones {
				if baseZones.zones[i].matchesFile(currentFilename, windows) {
					matchingZones = append(matchingZones, &baseZones.zones[i])
				}
			}
			zonesResolved = true
		}
		if cwd := ctx.ProcessCurrentDirectory(); cwd != "" {
			resolveZones(cwd)
			if len(matchingZones) == 0 {
				return nil
			}
		}

		var p *program.Program
		programChecked := false
		var applicable []int
		var globCache import_utils.GlobMatcherCache

		return import_utils.VisitModules(func(source modules.Source) {
			if !programChecked {
				programChecked = true
				p = program.FromContext(&ctx)
				if !p.IsValid() {
					return
				}
				if !zonesResolved {
					resolveZones(p.CurrentDirectory())
				}
			}
			if !p.IsValid() || len(matchingZones) == 0 {
				return
			}
			absoluteImportPath, _, ok := p.ResolveModule(ctx.SourceFile, source)
			if !ok {
				return
			}

			for _, z := range matchingZones {
				validators := z.getValidators(basePath, windows)

				applicable = applicable[:0]
				for j := range validators {
					if validators[j].isPathRestricted(&globCache, absoluteImportPath) {
						applicable = append(applicable, j)
					}
				}

				for _, j := range applicable {
					if !validators[j].hasValidExceptions {
						ctx.ReportNode(source.Specifier(), validators[j].invalidException)
					}
				}
				for _, j := range applicable {
					if validators[j].hasValidExceptions && !validators[j].isPathException(&globCache, absoluteImportPath) {
						ctx.ReportNode(source.Specifier(), unexpectedPathMessage(source.Specifier().Text(), z.message))
					}
				}
			}
		}, import_utils.VisitModulesOptions{
			Commonjs: true,
			ESModule: true,
			Context:  ctx,
		})
	},
}

// resolveBasePathFromCwd mirrors upstream's `options.basePath || process.cwd()`
// fed into `path.resolve`: a configured relative `basePath` is made absolute
// against the working directory, so zone paths resolved from it can be
// compared against absolute file names.
func resolveBasePathFromCwd(cwd, configured string) string {
	if configured == "" {
		return tspath.NormalizePath(cwd)
	}
	if rootedCwd, ok := tspath.TryRootedPathFromAbsolute(cwd); ok {
		return tspath.GetNormalizedAbsolutePath(configured, tspath.RootedDirectoryPathFromPath(rootedCwd))
	}
	return tspath.ResolvePath(cwd, configured)
}

func parseOptions(options []any) ruleOptions {
	opts := ruleOptions{}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)

	opts.basePath, _ = optsMap["basePath"].(string)

	rawZones, _ := optsMap["zones"].([]interface{})
	opts.zones = make([]zone, 0, len(rawZones))
	for _, rawZone := range rawZones {
		zoneMap, ok := rawZone.(map[string]interface{})
		if !ok {
			continue
		}
		z := zone{
			targets:   toStringSlice(zoneMap["target"]),
			fromPaths: toStringSlice(zoneMap["from"]),
			except:    toStringSlice(zoneMap["except"]),
		}
		z.message, _ = zoneMap["message"].(string)
		opts.zones = append(opts.zones, z)
	}

	return opts
}

// toStringSlice normalizes upstream's `[].concat(value)` handling of options
// that accept either a single string or an array of strings.
func toStringSlice(raw any) []string {
	switch typed := raw.(type) {
	case string:
		return []string{typed}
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

func makePathValidators(fromPaths []string, except []string, basePath string, windows bool) []pathValidator {
	anyGlob := false
	anyNonGlob := false
	for _, from := range fromPaths {
		if isglob.Is(from) {
			anyGlob = true
		} else {
			anyNonGlob = true
		}
	}

	if anyGlob && anyNonGlob {
		return []pathValidator{{
			isPathRestricted:   func(*import_utils.GlobMatcherCache, string) bool { return true },
			hasValidExceptions: false,
			invalidException: rule.RuleMessage{
				Id:          "mixedGlobAndNonGlob",
				Description: "Restricted path `from` must contain either only glob patterns or none",
			},
		}}
	}

	validators := make([]pathValidator, 0, len(fromPaths))
	for _, from := range fromPaths {
		absoluteFrom := tspath.ResolvePath(basePath, from)
		if anyGlob {
			validators = append(validators, computeGlobPatternPathValidator(absoluteFrom, except, windows))
		} else {
			validators = append(validators, computeAbsolutePathValidator(absoluteFrom, except, windows))
		}
	}
	return validators
}

// computeGlobPatternPathValidator matches both `from` and `except` as glob
// patterns. Note that upstream matches `except` patterns verbatim rather than
// resolving them against `basePath` first, so only absolute exception patterns
// can ever match a resolved import path.
func computeGlobPatternPathValidator(absoluteFrom string, except []string, windows bool) pathValidator {
	fromMatcher := import_utils.CompileGlob(absoluteFrom, minimatch3.Options{})
	validator := pathValidator{
		isPathRestricted: func(globCache *import_utils.GlobMatcherCache, absoluteImportPath string) bool {
			return globCache.Match(fromMatcher, absoluteImportPath)
		},
		hasValidExceptions: true,
		invalidException: rule.RuleMessage{
			Id:          "invalidExceptionGlob",
			Description: "Restricted path exceptions must be glob patterns when `from` contains glob patterns",
		},
	}

	for _, exception := range except {
		if !isglob.Is(exception) {
			validator.hasValidExceptions = false
			return validator
		}
	}

	// The exception patterns stay unresolved, so a Windows-native one such as
	// `C:\repo\server\allowed\**\*` still carries its backslashes. Upstream's
	// Minimatch constructor rewrites the platform separator to `/` before it
	// compiles a pattern; without the same rewrite the backslashes would be
	// read as escapes and could never match an import path normalized to `/`.
	matchers := make([]import_utils.CompiledGlob, 0, len(except))
	for _, exception := range except {
		if windows {
			exception = strings.ReplaceAll(exception, `\`, "/")
		}
		matchers = append(matchers, import_utils.CompileGlob(exception, minimatch3.Options{}))
	}
	validator.isPathException = func(globCache *import_utils.GlobMatcherCache, absoluteImportPath string) bool {
		for i := range matchers {
			if globCache.Match(matchers[i], absoluteImportPath) {
				return true
			}
		}
		return false
	}
	return validator
}

type precomputedPath struct {
	components []string
	firstSeg   string
}

func computeAbsolutePathValidator(absoluteFrom string, except []string, windows bool) pathValidator {
	fromComponents := pathComponents(absoluteFrom)
	fromFirstSeg := firstPathSegment(absoluteFrom)
	validator := pathValidator{
		isPathRestricted: func(_ *import_utils.GlobMatcherCache, absoluteImportPath string) bool {
			return containsPathPrecomputed(absoluteImportPath, fromComponents, fromFirstSeg, windows)
		},
		hasValidExceptions: true,
		invalidException: rule.RuleMessage{
			Id:          "invalidExceptionPath",
			Description: "Restricted path exceptions must be descendants of the configured `from` path for that zone.",
		},
	}

	absoluteExceptions := make([]precomputedPath, 0, len(except))
	for _, exception := range except {
		absoluteException := tspath.ResolvePath(absoluteFrom, exception)
		// Upstream classifies the `from`-relative exception path with
		// importType and rejects it when it comes out as "parent", whose regex
		// `^\.\.$|^\.\.[\\/]` matches only a leading `..` component. A name such
		// as `..secret` therefore stays a valid exception, even though
		// containsPath reads the same leftover as escaping `from`.
		if !isPathWithin(absoluteException, absoluteFrom, windows) {
			validator.hasValidExceptions = false
			return validator
		}
		absoluteExceptions = append(absoluteExceptions, precomputedPath{
			components: pathComponents(absoluteException),
			firstSeg:   firstPathSegment(absoluteException),
		})
	}

	validator.isPathException = func(_ *import_utils.GlobMatcherCache, absoluteImportPath string) bool {
		for i := range absoluteExceptions {
			if containsPathPrecomputed(absoluteImportPath, absoluteExceptions[i].components, absoluteExceptions[i].firstSeg, windows) {
				return true
			}
		}
		return false
	}
	return validator
}

// containsPath reports whether filePath is target itself or one of its
// descendants, mirroring upstream's `relative === ” || !relative.startsWith('..')`
// check on `path.relative(target, filePath)`.
func containsPath(filePath string, target string, windows bool) bool {
	return containsPathPrecomputed(filePath, pathComponents(target), firstPathSegment(target), windows)
}

func containsPathPrecomputed(filePath string, targetComponents []string, targetFirstSeg string, windows bool) bool {
	if windows && !ecmascript.EqualsWhenLowercased(firstPathSegment(filePath), targetFirstSeg) {
		return true
	}
	fileComponents := pathComponents(filePath)
	if len(targetComponents) > len(fileComponents) {
		return false
	}
	for i, component := range targetComponents {
		if !equalPathComponent(component, fileComponents[i], windows) {
			return false
		}
	}
	// `path.relative` joins the components left over, and upstream's prefix test
	// reads a leading `..` in that relative path as "outside target". A first
	// leftover component such as `..secret.js` therefore keeps the file out of
	// target even though it names a real child of it.
	return len(fileComponents) == len(targetComponents) ||
		!strings.HasPrefix(fileComponents[len(targetComponents)], "..")
}

// isPathWithin reports whether filePath resolves inside target, i.e. whether
// `path.relative(target, filePath)` walks no `..` component upwards. Components
// are compared the way the platform's `path.relative` does, so a leftover such
// as `..secret.js` still counts as inside target.
func isPathWithin(filePath string, target string, windows bool) bool {
	if rootsDiverge(filePath, target, windows) {
		return true
	}
	fileComponents := pathComponents(filePath)
	targetComponents := pathComponents(target)
	if len(targetComponents) > len(fileComponents) {
		return false
	}
	for i, component := range targetComponents {
		if !equalPathComponent(component, fileComponents[i], windows) {
			return false
		}
	}
	return true
}

// rootsDiverge reports whether `path.win32.relative` gives up on the pair and
// hands back its absolute second argument, which it does once the two paths
// differ before their first separator: different drive letters, or different
// UNC servers. That answer is neither empty nor `..`-prefixed, so upstream ends
// up reading filePath as inside target. Two shares on one UNC server still
// share that first segment and keep the ordinary component comparison.
func rootsDiverge(filePath string, target string, windows bool) bool {
	return windows && !ecmascript.EqualsWhenLowercased(firstPathSegment(filePath), firstPathSegment(target))
}

// firstPathSegment returns the leading segment `path.win32.relative` compares
// before it reaches a separator, skipping the separators a UNC path starts
// with: the drive of `C:/repo/a`, or the server of `//server/share/a`.
func firstPathSegment(p string) string {
	p = strings.TrimLeft(p, "/")
	if index := strings.IndexByte(p, '/'); index >= 0 {
		return p[:index]
	}
	return p
}

func equalPathComponent(a string, b string, windows bool) bool {
	if windows {
		return ecmascript.EqualsWhenLowercased(a, b)
	}
	return a == b
}

// pathComponents splits a path into its root plus segments, dropping the empty
// trailing segment a path written with a trailing separator would produce.
func pathComponents(p string) []string {
	components := tspath.GetPathComponents(p)
	for len(components) > 1 && components[len(components)-1] == "" {
		components = components[:len(components)-1]
	}
	return components
}

func unexpectedPathMessage(importPath string, customMessage string) rule.RuleMessage {
	description := fmt.Sprintf("Unexpected path \"%s\" imported in restricted zone.", importPath)
	if customMessage != "" {
		description += " " + customMessage
	}
	return rule.RuleMessage{
		Id:          "unexpectedPath",
		Description: description,
	}
}
