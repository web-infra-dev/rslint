package no_relative_parent_imports

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	import_utils "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

//go:embed no_relative_parent_imports.schema.json
var schemaJSON []byte

type parsedOptions struct {
	kinds   modules.ReferenceKinds
	ignored []*esregexp.RegExp
}

var defaultParsedOptions = parsedOptions{
	kinds: modules.ESModuleReferences,
}

func parseOptions(options []any) parsedOptions {
	if len(options) == 0 {
		return defaultParsedOptions
	}
	opts, _ := options[0].(map[string]any)
	if len(opts) == 0 {
		return defaultParsedOptions
	}
	parsed := parsedOptions{kinds: modules.ESModuleReferences}
	if opts["esmodule"] == false {
		parsed.kinds = 0
	}
	if opts["commonjs"] == true {
		parsed.kinds |= modules.CommonJSReferences
	}
	if opts["amd"] == true {
		parsed.kinds |= modules.AMDReferences
	}
	for _, pattern := range utils.ToStringSlice(opts["ignore"]) {
		if expression, err := esregexp.Compile(pattern, ""); err == nil {
			parsed.ignored = append(parsed.ignored, expression)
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

// https://github.com/import-js/eslint-plugin-import/blob/v2.32.0/src/rules/no-relative-parent-imports.js
// Upstream reports a literal message without a message ID, fixes or suggestions.
var NoRelativeParentImportsRule = rule.Rule{
	Name:                     "import/no-relative-parent-imports",
	RequiresModuleResolution: true,
	Schema:                   rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		// Native SourceFiles always have an absolute filename, unlike ESLint's
		// special <text> input.
		fileName := ctx.SourceFile.FileName()
		opts := getOptions(ctx, options)
		var settings *import_utils.ModuleSettings
		var resolver *import_utils.ImportResolver
		reportedResolverError := false
		for _, ref := range modules.Collect(ctx.SourceFile, opts.kinds) {
			source := import_utils.LiteralModuleSource(ref)
			if source == nil || slices.ContainsFunc(opts.ignored, func(re *esregexp.RegExp) bool { return re.TestOrTimeout(source.Text()) }) {
				continue
			}
			if resolver == nil {
				settings = import_utils.SettingsFor(ctx)
				resolver = import_utils.NewImportResolver(ctx)
			}
			resolvedPath, found, resolveError := resolver.Resolve(ref.WithSpecifier(source))
			if resolveError != "" && !reportedResolverError {
				ctx.ReportRange(core.NewTextRange(0, 0), rule.RuleMessage{Description: "Resolve error: " + resolveError})
				reportedResolverError = true
			}
			if !found || resolvedPath == "" || settings.IsExternalResolvedImport(ctx, source.Text(), resolvedPath) {
				continue
			}
			fromDir := tspath.GetDirectoryPath(fileName.AsString())
			relativePath, ok := import_utils.RelativePathFromDirectory(ctx, fromDir, resolvedPath)
			if !ok || !strings.HasPrefix(relativePath, "../") ||
				settings.IsInternalSpecifier(import_utils.PlatformRelativePath(fromDir, relativePath)) {
				continue
			}
			ctx.ReportNode(source, rule.RuleMessage{Description: fmt.Sprintf(
				"Relative imports from parent directories are not allowed. Please either pass what you're importing through at runtime (dependency injection), move `%s` to same directory as `%s` or consider making `%s` a package.",
				tspath.GetBaseFileName(fileName.AsString()), source.Text(), source.Text(),
			)})
		}
		return nil
	},
}
