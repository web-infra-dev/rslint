package no_useless_path_segments

import (
	_ "embed"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	import_utils "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

//go:embed no_useless_path_segments.schema.json
var schemaJSON []byte

type parsedOptions struct {
	commonjs       bool
	noUselessIndex bool
}

func getOptions(ctx rule.RuleContext, options []any) parsedOptions {
	if len(options) == 0 {
		return parsedOptions{}
	}
	return rule.CachedByOptions(ctx, options, func() parsedOptions {
		option, _ := options[0].(map[string]any)
		commonjs, _ := option["commonjs"].(bool)
		noUselessIndex, _ := option["noUselessIndex"].(bool)
		return parsedOptions{commonjs: commonjs, noUselessIndex: noUselessIndex}
	})
}

var (
	defaultFileExtensions = []string{".js", ".mjs", ".cjs"}
	defaultIndexPattern   = esregexp.MustCompile(indexPatternSource(defaultFileExtensions), "")
)

type indexPatternEnvKey struct{}

type compiledIndexMatcher struct {
	extensions []string
	pattern    *esregexp.RegExp
}

func compileIndexMatcher(settings map[string]any) compiledIndexMatcher {
	if settings["import/extensions"] == nil && settings["import/parsers"] == nil {
		return compiledIndexMatcher{extensions: defaultFileExtensions, pattern: defaultIndexPattern}
	}
	extensions := import_utils.FileExtensions(settings)
	extensions = extensions[:len(extensions):len(extensions)]
	// Match the upstream pattern, including settings-authored regex syntax.
	re, _ := esregexp.Compile(indexPatternSource(extensions), "")
	return compiledIndexMatcher{extensions: extensions, pattern: re}
}

func indexMatcherForSettings(ctx rule.RuleContext) ([]string, *esregexp.RegExp) {
	if ctx.Settings["import/extensions"] == nil && ctx.Settings["import/parsers"] == nil {
		return defaultFileExtensions, defaultIndexPattern
	}
	if env := ctx.Environment(); env != nil && env.Settings != nil {
		entry := rule.CachedByEnvironment(ctx, indexPatternEnvKey{}, func() compiledIndexMatcher {
			return compileIndexMatcher(env.Settings)
		})
		return entry.extensions, entry.pattern
	}
	entry := compileIndexMatcher(ctx.Settings)
	return entry.extensions, entry.pattern
}

// https://github.com/import-js/eslint-plugin-import/blob/v2.32.0/src/rules/no-useless-path-segments.js
var NoUselessPathSegmentsRule = rule.Rule{
	Name:                     "import/no-useless-path-segments",
	RequiresModuleResolution: true,
	Schema:                   rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := getOptions(ctx, options)
		var resolver *import_utils.ImportResolver
		reportedResolverError := false
		resolve := func(name string, source modules.Source) (string, bool) {
			if resolver == nil {
				resolver = import_utils.NewImportResolver(ctx)
			}
			resolved, found, err := resolver.ResolveName(name, source)
			if err != "" && !reportedResolverError {
				ctx.ReportRange(core.NewTextRange(0, 0), rule.RuleMessage{Description: "Resolve error: " + err})
				reportedResolverError = true
			}
			return resolved, found
		}
		var extensions []string
		var indexPattern *esregexp.RegExp
		indexPatternInitialized := false
		return import_utils.VisitModules(func(source modules.Source) {
			importPath := source.Specifier().Text()
			if !strings.HasPrefix(importPath, ".") {
				return
			}
			report := func(proposed string) {
				ctx.ReportNodeWithDeferredFixes(source.Specifier(), rule.RuleMessage{
					Description: `Useless path segments for "` + importPath + `", should be "` + proposed + `"`,
				}, func() []rule.RuleFix {
					return []rule.RuleFix{rule.RuleFixReplace(ctx.SourceFile, source.Specifier(), quotePath(proposed))}
				})
			}
			resolved, found := resolve(importPath, source)
			normalized := toRelativePath(path.Clean(importPath))
			if normalized != importPath {
				resolvedNormalized, foundNormalized := resolve(normalized, source)
				// Two unresolved paths compare equal upstream as well.
				if found == foundNormalized && resolved == resolvedNormalized {
					report(normalized)
					return
				}
			}
			if opts.noUselessIndex && !indexPatternInitialized {
				extensions, indexPattern = indexMatcherForSettings(ctx)
				indexPatternInitialized = true
			}
			unnecessaryIndex := false
			if indexPattern != nil {
				// A timeout cannot justify a diagnostic or an autofix; TestRunes returns false on timeout.
				unnecessaryIndex = indexPattern.TestRunes(ecmascript.StringCodeUnitRunes(importPath))
			}
			if unnecessaryIndex {
				// Split preserves the written ./ and parent segments, as Node's
				// dirname does; filepath.Dir would clean them first.
				parent, _ := filepath.Split(strings.TrimRightFunc(importPath, func(r rune) bool {
					return r == '/' || r == filepath.Separator
				}))
				if parent == "" {
					parent = "."
				} else {
					parent = parent[:len(parent)-1]
				}
				if parent != "." && parent != ".." {
					for _, extension := range extensions {
						if candidate, ok := resolve(parent+extension, source); ok && candidate != "" {
							report(parent + "/")
							return
						}
					}
				}
				report(parent)
				return
			}
			if strings.HasPrefix(importPath, "./") || !found || resolved == "" {
				return
			}
			expected, err := filepath.Rel(filepath.Dir(ctx.SourceFile.FileName().AsString()), resolved)
			if err != nil {
				return
			}
			segments := strings.Split(strings.TrimPrefix(importPath, "./"), "/")
			parents := countParents(segments)
			expectedParents := countParents(strings.Split(filepath.ToSlash(expected), "/"))
			diff := parents - expectedParents
			if diff > 0 {
				// JavaScript slice permits an offset beyond the end.
				suffix := segments[min(parents+diff, len(segments)):]
				proposed := toRelativePath(strings.Join(append(segments[:expectedParents:expectedParents], suffix...), "/"))
				// Unlike upstream, require the shorter path to reach the same
				// file: with tsconfig rootDirs, the written depth can differ from
				// the resolved file's physical depth.
				if candidate, ok := resolve(proposed, source); ok && candidate == resolved {
					report(proposed)
				}
			}
		}, import_utils.VisitModulesOptions{ESModule: true, Commonjs: opts.commonjs, Context: ctx})
	},
}

// The upstream regexp has no Unicode flag. Encode literal surrogates in its
// source too, so character classes and quantifiers see the same UTF-16 units
// as the subject. Keep escaped characters together when replacing a unit.
func indexPatternSource(extensions []string) string {
	units := ecmascript.StringCodeUnitRunes(`.*/index(\` + strings.Join(extensions, `|\`) + `)?$`)
	var source strings.Builder
	for i := 0; i < len(units); i++ {
		unit := units[i]
		if unit == '\\' && i+1 < len(units) {
			i++
			unit = units[i]
			if unit < 0xD800 || unit > 0xDFFF {
				source.WriteByte('\\')
			}
		}
		if unit >= 0xD800 && unit <= 0xDFFF {
			fmt.Fprintf(&source, `\u%04x`, unit)
		} else {
			source.WriteRune(unit)
		}
	}
	return source.String()
}

func toRelativePath(value string) string {
	// Unlike tspath's relative-path helpers, upstream treats backslashes as
	// literal characters here, even on Windows (path.posix.normalize).
	value = strings.TrimSuffix(value, "/")
	if value == "." || value == ".." || strings.HasPrefix(value, "./") || strings.HasPrefix(value, "../") {
		return value
	}
	return "./" + value
}

func countParents(segments []string) int {
	count := 0
	for _, segment := range segments {
		if segment == ".." {
			count++
		}
	}
	return count
}

// Use tsgo's JSON quoting, preserving lone UTF-16 surrogates that its JSON
// encoder would replace with U+FFFD. AST string values encode these as WTF-8.
func quotePath(value string) string {
	if utf8.ValidString(value) {
		return utils.Must(core.StringifyJson(value, "", ""))
	}
	var out strings.Builder
	out.WriteByte('"')
	start := 0
	for offset := 0; offset < len(value); {
		r, size := ecmascript.DecodeStringRune(value[offset:])
		if r >= 0xD800 && r <= 0xDFFF {
			quoted := utils.Must(core.StringifyJson(value[start:offset], "", ""))
			out.WriteString(quoted[1 : len(quoted)-1])
			fmt.Fprintf(&out, `\u%04x`, r)
			start = offset + size
		}
		offset += size
	}
	quoted := utils.Must(core.StringifyJson(value[start:], "", ""))
	out.WriteString(quoted[1:])
	return out.String()
}
