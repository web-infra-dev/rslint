package no_unassigned_import

import (
	_ "embed"
	"path/filepath"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	import_utils "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/minimatch3"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

//go:embed no_unassigned_import.schema.json
var schemaJSON []byte

type compiledAllowOptions struct {
	patterns []string
	rawGlobs []import_utils.CompiledGlob
	cwdCache import_utils.StringKeyCache[[]import_utils.CompiledGlob]
}

func getAllowOptions(ctx rule.RuleContext, options []any) *compiledAllowOptions {
	if len(options) == 0 {
		return nil
	}
	return rule.CachedByOptions(ctx, options, func() *compiledAllowOptions {
		option, _ := options[0].(map[string]any)
		rawPatterns, _ := option["allow"].([]any)
		if len(rawPatterns) == 0 {
			return nil
		}
		patterns := make([]string, len(rawPatterns))
		rawGlobs := make([]import_utils.CompiledGlob, len(rawPatterns))
		for i, value := range rawPatterns {
			pattern, _ := value.(string)
			pattern = filepath.ToSlash(pattern)
			patterns[i] = pattern
			rawGlobs[i] = import_utils.CompileGlob(pattern, minimatch3.Options{})
		}
		return &compiledAllowOptions{
			patterns: patterns,
			rawGlobs: rawGlobs,
		}
	})
}

func (c *compiledAllowOptions) cwdGlobs(cwd string) []import_utils.CompiledGlob {
	return c.cwdCache.GetOrBuild(cwd, func() []import_utils.CompiledGlob {
		globs := make([]import_utils.CompiledGlob, len(c.patterns))
		for i, pattern := range c.patterns {
			cwdPattern := filepath.ToSlash(filepath.Join(cwd, pattern))
			// Node's path.join retains a trailing separator in glob patterns.
			if strings.HasSuffix(pattern, "/") && !strings.HasSuffix(cwdPattern, "/") {
				cwdPattern += "/"
			}
			globs[i] = import_utils.CompileGlob(cwdPattern, minimatch3.Options{})
		}
		return globs
	})
}

// https://github.com/import-js/eslint-plugin-import/blob/v2.32.0/src/rules/no-unassigned-import.js
var NoUnassignedImportRule = rule.Rule{
	Name:   "import/no-unassigned-import",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		allowOpts := getAllowOptions(ctx, options)
		var globCache import_utils.GlobMatcherCache
		var cwdGlobs []import_utils.CompiledGlob
		cwdLoaded := false
		isAllowed := func(source string) bool {
			if allowOpts == nil {
				return false
			}
			// Only relative and slash-prefixed specifiers are file paths.
			// Resolve them lexically; this rule does not resolve modules on disk.
			if strings.HasPrefix(source, ".") || strings.HasPrefix(source, "/") {
				directory := filepath.Dir(ctx.SourceFile.FileName().AsString())
				if strings.HasPrefix(source, "/") {
					directory = filepath.VolumeName(directory)
				}
				source = filepath.Join(directory, source)
			}
			source = filepath.ToSlash(source)
			for i := range allowOpts.rawGlobs {
				if globCache.Match(allowOpts.rawGlobs[i], source) {
					return true
				}
			}
			// Files without a bare import or require (or already matched by raw
			// patterns) never need cwd-joined glob matchers.
			if !cwdLoaded {
				cwd := ctx.ProcessCurrentDirectory()
				if cwd == "" {
					cwd = program.FromContext(&ctx).CurrentDirectory()
				}
				cwdGlobs = allowOpts.cwdGlobs(cwd)
				cwdLoaded = true
			}
			for i := range cwdGlobs {
				if globCache.Match(cwdGlobs[i], source) {
					return true
				}
			}
			return false
		}
		// Upstream reports a literal message, without fixes or suggestions.
		message := rule.RuleMessage{Description: "Imported module should be assigned"}
		listeners := import_utils.VisitModules(func(source modules.Source) {
			// A ChainExpression or a used require result is not a bare call
			// expression statement in ESTree.
			parent := utils.ESTreeParent(source.Declaration())
			if !ast.IsOptionalChain(source.Declaration()) && parent != nil && parent.Kind == ast.KindExpressionStatement && !isAllowed(source.Specifier().Text()) {
				ctx.ReportNode(source.Declaration(), message)
			}
		}, import_utils.VisitModulesOptions{Commonjs: true, SourceFile: ctx.SourceFile})
		listeners[ast.KindImportDeclaration] = func(node *ast.Node) {
			declaration := node.AsImportDeclaration()
			if declaration.ImportClause != nil {
				clause := declaration.ImportClause.AsImportClause()
				if clause.Name() != nil || clause.NamedBindings != nil &&
					(clause.NamedBindings.Kind != ast.KindNamedImports || len(clause.NamedBindings.AsNamedImports().Elements.Nodes) > 0) {
					return
				}
			}
			if declaration.ModuleSpecifier != nil && ast.IsStringLiteral(declaration.ModuleSpecifier) && !isAllowed(declaration.ModuleSpecifier.Text()) {
				ctx.ReportNode(node, message)
			}
		}
		return listeners
	},
}
