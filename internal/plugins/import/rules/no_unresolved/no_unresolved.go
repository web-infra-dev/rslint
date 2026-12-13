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

// https://github.com/import-js/eslint-plugin-import/blob/v2.32.0/src/rules/no-unresolved.js
// Upstream reports literal messages, without message IDs, fixes or suggestions.
var NoUnresolvedRule = rule.Rule{
	Name:   "import/no-unresolved",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		var opts map[string]any
		if len(options) > 0 {
			opts, _ = options[0].(map[string]any)
		}
		kinds := modules.ESModuleReferences
		if opts["esmodule"] == false {
			kinds = 0
		}
		if opts["commonjs"] == true {
			kinds |= modules.CommonJSReferences
		}
		if opts["amd"] == true {
			kinds |= modules.AMDReferences
		}
		var ignored []*esregexp.RegExp
		if patterns, ok := opts["ignore"].([]any); ok {
			for _, pattern := range patterns {
				text, _ := pattern.(string)
				if expression, err := esregexp.Compile(text, ""); err == nil {
					ignored = append(ignored, expression)
				}
			}
		}
		var resolver *import_utils.ImportResolver
		reportedResolverError := false
		strict := opts["caseSensitiveStrict"] == true
		var checkCase bool
		for _, ref := range modules.Collect(ctx.SourceFile, kinds) {
			source := unresolvedSource(ref)
			if source == nil || slices.ContainsFunc(ignored, func(re *esregexp.RegExp) bool { return re.TestOrTimeout(source.Text()) }) {
				continue
			}
			if resolver == nil {
				resolver = import_utils.NewImportResolver(ctx)
				checkCase = (strict || opts["caseSensitive"] != false) && !program.FromContext(&ctx).FS().CaseSensitivity().IsCaseSensitive()
			}
			path, found, resolveError := resolver.Resolve(ref.WithSpecifier(source))
			if resolveError != "" && !reportedResolverError {
				ctx.ReportRange(core.NewTextRange(0, 0), rule.RuleMessage{Description: "Resolve error: " + resolveError})
				reportedResolverError = true
			}
			if !found {
				ctx.ReportNode(source, rule.RuleMessage{Description: "Unable to resolve path to module '" + source.Text() + "'."})
			} else if checkCase && !pathHasExactCase(ctx, path, strict) {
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

type exactEntriesKey struct {
	directory string
}

type directoryExactEntries struct {
	set   map[string]struct{}
	files []string
	dirs  []string
}

func (e directoryExactEntries) contains(name string) bool {
	if e.set != nil {
		_, ok := e.set[name]
		return ok
	}
	return slices.Contains(e.files, name) || slices.Contains(e.dirs, name)
}

func exactEntriesForDirectory(ctx rule.RuleContext, rootedDir tspath.RootedDirectoryPath) directoryExactEntries {
	return program.CachedByProgram(ctx, exactEntriesKey{rootedDir.AsString()}, func() directoryExactEntries {
		entries := program.FromContext(&ctx).FS().GetAccessibleEntries(rootedDir)
		total := len(entries.Files) + len(entries.Directories)
		if total > 32 {
			set := make(map[string]struct{}, total)
			for _, f := range entries.Files {
				set[f] = struct{}{}
			}
			for _, d := range entries.Directories {
				set[d] = struct{}{}
			}
			return directoryExactEntries{set: set}
		}
		return directoryExactEntries{files: entries.Files, dirs: entries.Directories}
	})
}

// Check the resolved spelling through the Program's filesystem, including
// overlays. Only strict mode checks the working directory and its ancestors.
func pathHasExactCase(ctx rule.RuleContext, path string, strict bool) bool {
	if path == "" {
		return true
	}
	var cwd string
	if !strict {
		cwd = ctx.ProcessCurrentDirectory()
		if cwd == "" {
			cwd = program.FromContext(&ctx).CurrentDirectory()
		}
	}
	return hasExactCaseAt(ctx, path, cwd, strict)
}

func hasExactCaseAt(ctx rule.RuleContext, curPath, cwd string, strict bool) bool {
	if curPath == "" {
		return true
	}
	if !strict && ecmascript.EqualsWhenLowercased(curPath, cwd) {
		return true
	}
	directory := tspath.GetDirectoryPath(curPath)
	if directory == curPath || directory == "" {
		return true
	}
	return program.CachedByProgram(ctx, exactCaseKey{curPath, cwd, strict}, func() bool {
		rootedDir, ok := tspath.TryRootedPathFromAbsolute(directory)
		if !ok {
			return false
		}
		name := tspath.GetBaseFileName(curPath)
		if !exactEntriesForDirectory(ctx, tspath.RootedDirectoryPathFromPath(rootedDir)).contains(name) {
			return false
		}
		return hasExactCaseAt(ctx, directory, cwd, strict)
	})
}
