// cspell:ignore globrex licen npmignore
// Package nodeutil contains the package metadata and publication policies shared
// by rules ported from eslint-plugin-n. Import resolution is delegated to Program.
package nodeutil

import (
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
	"github.com/web-infra-dev/rslint/internal/utils/gitignore"
	"github.com/web-infra-dev/rslint/internal/utils/minimatch3"
	"github.com/web-infra-dev/rslint/internal/utils/packagejson"
)

// IsAbsolutePath follows Node's path.isAbsolute on the host. Unlike Go's
// filepath.IsAbs, Node accepts rooted Windows paths without a drive letter.
func IsAbsolutePath(name string) bool {
	return len(name) > 0 && os.IsPathSeparator(name[0]) || tspath.IsRootedDiskPath(name) && filepath.IsAbs(name)
}

// IsBinFile applies eslint-plugin-n's syntactic bin aliases (.js and /index).
// This deliberately does not perform TypeScript module or exports resolution.
func IsBinFile(p *program.Program, pkg *packagejson.Package, fileName string) bool {
	return isBinFile(fileName, pkg.Field("bin"), pkg.Directory(), p.FS().CaseSensitivity())
}

func isBinFile(fileName string, bin any, directory string, cs tspath.CaseSensitivity) bool {
	// Compare canonical filenames without folding again: tsgo deliberately
	// keeps some Unicode names, such as İ and i, distinct on insensitive hosts.
	fileName = cs.Canonicalize(fileName)
	withoutJS := strings.TrimSuffix(fileName, ".js")
	withoutIndex := strings.TrimSuffix(withoutJS, "/index")
	match := func(value any) bool {
		name, ok := value.(string)
		if !ok {
			return false
		}
		resolved := cs.Canonicalize(tspath.ResolvePath(directory, name))
		return tspath.ComparePaths(resolved, fileName, tspath.CaseSensitive) == 0 ||
			tspath.ComparePaths(resolved, withoutJS, tspath.CaseSensitive) == 0 ||
			tspath.ComparePaths(resolved, withoutIndex, tspath.CaseSensitive) == 0
	}
	switch value := bin.(type) {
	case string:
		return value != "" && match(value)
	case map[string]any:
		for _, name := range value {
			if match(name) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(value, match)
	}
	return false
}

// ConvertPath applies the configured source-to-published path mapping.
// The boolean is false if the conversion cannot be evaluated safely.
func ConvertPath(fileName string, options, settings map[string]any) (string, bool) {
	return compilePathConverter(options, settings).convert(fileName)
}

// ConvertPathForContext applies the configured source-to-published path
// mapping, caching compiled globs and regular expressions via rule options
// when configured on the rule, or via rule.CachedByEnvironment when
// inherited from settings.n / settings.node (without observing Program).
func ConvertPathForContext(ctx rule.RuleContext, fileName string, rawOptions []any) (string, bool) {
	var opts map[string]any
	if len(rawOptions) > 0 {
		opts, _ = rawOptions[0].(map[string]any)
	}
	return resolvePathConverter(ctx, rawOptions, opts).convert(fileName)
}

type pathConversion struct {
	include, exclude []*GlobMatcher
	expression       *esregexp.RegExp
	replacement      string
}

type pathConverter []pathConversion

type settingsPathConverterKey struct{}

func lookupConvertPathSetting(settings map[string]any) any {
	if settings == nil {
		return nil
	}
	if shared, ok := settings["n"].(map[string]any); ok {
		if value := shared["convertPath"]; value != nil {
			return value
		}
	}
	if shared, ok := settings["node"].(map[string]any); ok {
		if value := shared["convertPath"]; value != nil {
			return value
		}
	}
	return nil
}

func resolvePathConverter(ctx rule.RuleContext, rawOptions []any, opts map[string]any) pathConverter {
	if opts != nil && opts["convertPath"] != nil {
		return rule.CachedByOptions(ctx, rawOptions, func() pathConverter {
			return compilePathConversion(opts["convertPath"])
		})
	}
	if len(ctx.Settings) == 0 {
		return nil
	}
	if env := ctx.Environment(); env != nil && env.Settings != nil {
		return rule.CachedByEnvironment(ctx, settingsPathConverterKey{}, func() pathConverter {
			return compilePathConversion(lookupConvertPathSetting(env.Settings))
		})
	}
	conversion := lookupConvertPathSetting(ctx.Settings)
	if conversion == nil {
		return nil
	}
	return compilePathConversion(conversion)
}

// Compile once when a publication check converts several targets. Matching and
// replacement still use the existing JavaScript-compatible helpers.
func compilePathConverter(options, settings map[string]any) pathConverter {
	var conversion any
	if options != nil {
		conversion = options["convertPath"]
	}
	if conversion == nil {
		conversion = lookupConvertPathSetting(settings)
	}
	return compilePathConversion(conversion)
}

func compilePathConversion(conversion any) pathConverter {
	if conversion == nil {
		return nil
	}
	var entries []any
	switch value := conversion.(type) {
	case []any:
		entries = value
	case map[string]any:
		// Go config objects have no property order. The array form retains
		// explicit priority; overlapping object patterns use lexical order.
		for _, pattern := range slices.Sorted(maps.Keys(value)) {
			entries = append(entries, map[string]any{"include": []any{pattern}, "replace": value[pattern]})
		}
	}
	var converter pathConverter
	for _, entry := range entries {
		value, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		replacement := utils.ToStringSlice(value["replace"])
		if len(replacement) != 2 {
			return append(converter, pathConversion{})
		}
		expression, err := esregexp.Compile(replacement[0], "")
		if err != nil {
			return append(converter, pathConversion{})
		}
		conversion := pathConversion{expression: expression, replacement: replacement[1]}
		for _, pattern := range utils.ToStringSlice(value["include"]) {
			conversion.include = append(conversion.include, CompileGlob(pattern))
		}
		for _, pattern := range utils.ToStringSlice(value["exclude"]) {
			conversion.exclude = append(conversion.exclude, CompileGlob(pattern))
		}
		converter = append(converter, conversion)
	}
	return converter
}

func (converter pathConverter) convert(fileName string) (string, bool) {
	for _, conversion := range converter {
		// Preserve first-match behavior: an invalid later entry must not
		// disable an earlier successful conversion.
		if conversion.expression == nil {
			return fileName, false
		}
		matches := func(pattern *GlobMatcher) bool { return pattern.Match(fileName) }
		if slices.ContainsFunc(conversion.include, matches) && !slices.ContainsFunc(conversion.exclude, matches) {
			converted, err := conversion.expression.ReplaceFirst(fileName, conversion.replacement)
			return converted, err == nil
		}
	}
	return fileName, true
}

var extendedGlob = esregexp.MustCompile(`[{}]|[@+?!*]\(`, "")

var neverIgnored = esregexp.MustCompile(`^(?:readme\.[^.]*|(?:licen[cs]e|changes|changelog|history)(?:\.[^.]*)?)$`, "iu")

type publicationKey string

type publicationIgnoreNode struct {
	sources []gitignore.TextSource
	matcher *gitignore.Matcher
}

type publication struct {
	packageDir                         string
	hasFiles                           bool
	rootIgnore                         *publicationIgnoreNode
	includes, excludes                 *gitignore.Matcher
	extendedIncludes, extendedExcludes []minimatch3.CompiledGlob
}

// IsUnpublished applies eslint-plugin-n publication policy, including files,
// npmignore/gitignore precedence, exclusions, and always-published metadata.
// pkg is the source's publishing package; absolute is the converted target.
// Nested package metadata cannot change what the publishing package includes.
func IsUnpublished(p *program.Program, pkg *packagejson.Package, absolute string) bool {
	return isUnpublished(p, pkg, absolute, nil)
}

func isUnpublished(p *program.Program, pkg *packagejson.Package, absolute string, globCache *minimatch3.GlobMatcherCache) bool {
	cs := p.FS().CaseSensitivity()
	if !tspath.ContainsPath(pkg.Directory(), absolute, cs) {
		return true
	}
	relative := tspath.GetRelativePathFromDirectory(pkg.Directory(), absolute, cs)
	published := program.CachedByFS(p, publicationKey(pkg.Directory()), func() *publication {
		return compilePublication(p, pkg)
	})
	if main, ok := pkg.Field("main").(string); ok {
		mainPath := cs.Canonicalize(tspath.ResolvePath(pkg.Directory(), main))
		filePath := cs.Canonicalize(absolute)
		if tspath.ComparePaths(mainPath, filePath, tspath.CaseSensitive) == 0 {
			return false
		}
	}
	if relative == "package.json" || neverIgnored.Test(relative) {
		return false
	}
	if publicationIgnored(p, pkg.Directory(), relative, published) {
		return true
	}
	if !published.hasFiles {
		return false
	}
	if globCache == nil {
		var local minimatch3.GlobMatcherCache
		globCache = &local
	}
	matches := func(pattern minimatch3.CompiledGlob) bool { return globCache.Match(pattern, relative) }
	included := published.includes.Match(relative) || slices.ContainsFunc(published.extendedIncludes, matches)
	excluded := published.excludes.Match(relative) || slices.ContainsFunc(published.extendedExcludes, matches)
	return !included || excluded
}

type publicationIgnoreKey struct{ packageDirectory, directory string }

func readVFSFile(p *program.Program, path string) (string, bool) {
	if rooted, ok := tspath.TryRootedFilePathFromAbsolute(path); ok {
		return p.FS().ReadFile(rooted)
	}
	return "", false
}

// publicationIgnoreNodeFor recursively caches ignore matchers per directory
// prefix. Callers must pass already-detached packageDirectory and directory
// strings so recursive ancestor keys slice directory's single backing buffer
// instead of retaining O(depth^2) copies across deep paths.
func publicationIgnoreNodeFor(p *program.Program, packageDirectory, directory string, published *publication) *publicationIgnoreNode {
	if directory == "" {
		return published.rootIgnore
	}
	return program.CachedByFS(p, publicationIgnoreKey{packageDirectory, directory}, func() *publicationIgnoreNode {
		parentDir := tspath.GetDirectoryPath(directory)
		if parentDir == directory {
			return published.rootIgnore
		}
		parent := publicationIgnoreNodeFor(p, packageDirectory, parentDir, published)
		text, ok := readVFSFile(p, tspath.ResolvePath(packageDirectory, directory, ".npmignore"))
		if !ok {
			text, _ = readVFSFile(p, tspath.ResolvePath(packageDirectory, directory, ".gitignore"))
		}
		if text == "" {
			// When this directory defines no ignore rules (including an empty
			// .npmignore shadowing .gitignore), reuse the parent's Matcher directly.
			return parent
		}
		sources := make([]gitignore.TextSource, len(parent.sources)+1)
		copy(sources, parent.sources)
		sources[len(parent.sources)] = gitignore.TextSource{BaseDir: directory, Text: text}
		return &publicationIgnoreNode{
			sources: sources,
			matcher: gitignore.NewMatcherFromTextSources(sources, false),
		}
	})
}

func publicationIgnored(p *program.Program, packageDirectory, relative string, published *publication) bool {
	directory := tspath.GetDirectoryPath(relative)
	if directory == "" {
		return published.rootIgnore.matcher.Match(relative)
	}
	pkgDir := published.packageDir
	if pkgDir == "" {
		pkgDir = strings.Clone(packageDirectory)
	}
	// Detach directory once at entry so all recursive ancestor cache keys share
	// one detached string buffer without pinning any caller AST buffer.
	node := publicationIgnoreNodeFor(p, pkgDir, strings.Clone(directory), published)
	return node.matcher.Match(relative)
}

func compilePublication(p *program.Program, pkg *packagejson.Package) *publication {
	files, hasFiles := pkg.Field("files").([]any)
	ignoreText, hasIgnore := readVFSFile(p, tspath.ResolvePath(pkg.Directory(), ".npmignore"))
	if !hasIgnore && !hasFiles {
		ignoreText, hasIgnore = readVFSFile(p, tspath.ResolvePath(pkg.Directory(), ".gitignore"))
	}
	rootIgnore := &publicationIgnoreNode{}
	if hasIgnore && ignoreText != "" {
		rootIgnore.sources = []gitignore.TextSource{{Text: ignoreText}}
		rootIgnore.matcher = gitignore.NewMatcherFromText(ignoreText, false)
	}
	published := &publication{
		packageDir: strings.Clone(pkg.Directory()),
		hasFiles:   hasFiles,
		rootIgnore: rootIgnore,
	}
	var includes, excludes []string
	var extendedIncludes, extendedExcludes []string
	for _, file := range files {
		pattern, ok := file.(string)
		if !ok || pattern == "" {
			continue
		}
		negated := strings.HasPrefix(pattern, "!")
		body := pattern
		// Remove only one marker: !/foo.js must retain /foo.js.
		if negated || strings.HasPrefix(body, "/") {
			body = body[1:]
		}
		body = strings.TrimRight(path.Clean(body), "/")
		if extendedGlob.Test(body) {
			patterns := []string{body, body + "/**"}
			if negated {
				if !strings.Contains(body, "/") {
					patterns = append(patterns, "**/"+body)
				}
				extendedExcludes = append(extendedExcludes, patterns...)
			} else {
				extendedIncludes = append(extendedIncludes, patterns...)
			}
		} else if negated {
			excludes = append(excludes, body, body+"/**")
		} else {
			includes = append(includes, "/"+body, "/"+body+"/**")
		}
	}
	// The files field is a pattern list. Its entries stay atomic, just as
	// additionalExecutables entries do; only ignore file text is line-delimited.
	published.includes = gitignore.NewMatcher(includes, false)
	published.excludes = gitignore.NewMatcher(excludes, false)
	compile := func(patterns []string) []minimatch3.CompiledGlob {
		var result []minimatch3.CompiledGlob
		for _, pattern := range patterns {
			result = append(result, minimatch3.CompileGlob(pattern, minimatch3.Options{Dot: true, NoCase: true, NoNegate: true, NoComment: true, PreserveWhitespace: true}))
		}
		return result
	}
	published.extendedIncludes = compile(extendedIncludes)
	published.extendedExcludes = compile(extendedExcludes)
	return published
}

type ignorePatternsKey string

// MatchIgnorePatterns shares compiled explicit pattern lists within a Program.
// Length-prefixed entries preserve list boundaries, embedded newlines, and order.
func MatchIgnorePatterns(p *program.Program, patterns []string, relative string) bool {
	if len(patterns) == 0 {
		return false
	}
	var key strings.Builder
	size := 0
	for _, pattern := range patterns {
		size += len(pattern) + 8
	}
	key.Grow(size)
	for _, pattern := range patterns {
		key.WriteString(strconv.Itoa(len(pattern)))
		key.WriteByte(':')
		key.WriteString(pattern)
	}
	matcher := program.CachedByFS(p, ignorePatternsKey(key.String()), func() *gitignore.Matcher {
		return gitignore.NewMatcher(patterns, false)
	})
	return matcher.Match(relative)
}
