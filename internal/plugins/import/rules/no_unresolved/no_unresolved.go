package no_unresolved

import (
	_ "embed"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	import_utils "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

//go:embed no_unresolved.schema.json
var schemaJSON []byte

type parsedOptions struct {
	kinds         modules.ReferenceKinds
	ignored       []*esregexp.RegExp
	strict        bool
	caseSensitive bool
}

var defaultParsedOptions = parsedOptions{
	kinds:         modules.ESModuleReferences,
	caseSensitive: true,
}

func parseOptions(options []any) parsedOptions {
	if len(options) == 0 {
		return defaultParsedOptions
	}
	opts, _ := options[0].(map[string]any)
	if len(opts) == 0 {
		return defaultParsedOptions
	}
	parsed := parsedOptions{
		kinds:         modules.ESModuleReferences,
		strict:        opts["caseSensitiveStrict"] == true,
		caseSensitive: opts["caseSensitive"] != false,
	}
	if opts["esmodule"] == false {
		parsed.kinds = 0
	}
	if opts["commonjs"] == true {
		parsed.kinds |= modules.CommonJSReferences
	}
	if opts["amd"] == true {
		parsed.kinds |= modules.AMDReferences
	}
	if patterns, ok := opts["ignore"].([]any); ok && len(patterns) > 0 {
		parsed.ignored = make([]*esregexp.RegExp, 0, len(patterns))
		for _, pattern := range patterns {
			text, _ := pattern.(string)
			if expression, err := esregexp.Compile(text, ""); err == nil {
				parsed.ignored = append(parsed.ignored, expression)
			}
		}
	}
	return parsed
}

func getOptions(ctx rule.RuleContext, options []any) parsedOptions {
	if len(options) == 0 {
		return defaultParsedOptions
	}
	return rule.CachedByOptions(ctx, options, func() parsedOptions {
		return parseOptions(options)
	})
}

// https://github.com/import-js/eslint-plugin-import/blob/v2.32.0/src/rules/no-unresolved.js
// Upstream reports literal messages, without message IDs, fixes or suggestions.
var NoUnresolvedRule = rule.Rule{
	Name:   "import/no-unresolved",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := getOptions(ctx, options)
		var resolver *import_utils.ImportResolver
		reportedResolverError := false
		var checkCase bool
		for _, ref := range modules.Collect(ctx.SourceFile, opts.kinds) {
			source := unresolvedSource(ref)
			if source == nil || slices.ContainsFunc(opts.ignored, func(re *esregexp.RegExp) bool { return re.TestOrTimeout(source.Text()) }) {
				continue
			}
			if resolver == nil {
				resolver = import_utils.NewImportResolver(ctx)
				checkCase = (opts.strict || opts.caseSensitive) && !program.FromContext(&ctx).FS().CaseSensitivity().IsCaseSensitive()
			}
			path, found, resolveError := resolver.Resolve(ref.WithSpecifier(source))
			if resolveError != "" && !reportedResolverError {
				ctx.ReportRange(core.NewTextRange(0, 0), rule.RuleMessage{Description: "Resolve error: " + resolveError})
				reportedResolverError = true
			}
			if !found {
				ctx.ReportNode(source, rule.RuleMessage{Description: "Unable to resolve path to module '" + source.Text() + "'."})
			} else if checkCase && !pathHasExactCase(ctx, path, opts.strict) {
				ctx.ReportNode(source, rule.RuleMessage{Description: "Casing of " + source.Text() + " does not match the underlying filesystem."})
			}
		}
		return nil
	},
}

// The shared collector keeps all expressions and emitted type-only edges.
// This rule checks only literal strings and skips explicit import/export type
// declarations, matching moduleVisitor rather than emitted dependencies.
func unresolvedSource(ref modules.Source) *ast.Node {
	node := ref.Declaration()
	switch ref.Kind() {
	case modules.ModuleReferenceImport:
		if clause := node.AsImportDeclaration().ImportClause; clause != nil && clause.IsTypeOnly() {
			return nil
		}
	case modules.ModuleReferenceExport:
		if node.AsExportDeclaration().IsTypeOnly {
			return nil
		}
	}
	return import_utils.LiteralModuleSource(ref)
}

type exactCaseKey struct {
	path, cwd string
	strict    bool
}

// Check the resolved spelling through the Program's filesystem, including
// overlays. Only strict mode checks the working directory and its ancestors.
func pathHasExactCase(ctx rule.RuleContext, path string, strict bool) bool {
	if path == "" {
		return true
	}
	cwd := ctx.ProcessCurrentDirectory()
	if cwd == "" {
		cwd = program.FromContext(&ctx).CurrentDirectory()
	}
	return program.CachedByProgram(ctx, exactCaseKey{path, cwd, strict}, func() bool {
		for path != "" {
			if !strict && ecmascript.EqualsWhenLowercased(path, cwd) {
				return true
			}
			directory := tspath.GetDirectoryPath(path)
			if directory == path || directory == "" {
				return true
			}
			rootedDir, ok := tspath.TryRootedPathFromAbsolute(directory)
			if !ok {
				return false
			}
			entries := program.FromContext(&ctx).FS().GetAccessibleEntries(tspath.RootedDirectoryPathFromPath(rootedDir))
			name := tspath.GetBaseFileName(path)
			if !slices.Contains(entries.Files, name) && !slices.Contains(entries.Directories, name) {
				return false
			}
			path = directory
		}
		return true
	})
}
