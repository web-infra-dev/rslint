// Ported from eslint-plugin-unicorn v79.0.0; see LICENSE.
package prefer_export_from

import (
	"cmp"
	_ "embed"
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/jsxruntime"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

//go:embed prefer_export_from.schema.json
var schemaJSON []byte

var PreferExportFromRule = rule.Rule{
	Name:   "unicorn/prefer-export-from",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		checkUsedVariables := true
		if len(options) != 0 {
			settings, _ := options[0].(map[string]any)
			if value, ok := settings["checkUsedVariables"].(bool); ok {
				checkUsedVariables = value
			}
		}

		wantsEdits := ctx.WantsEdits()
		var imports []*ast.ImportClause
		var requests moduleRequests
		var localExports map[*ast.Node]localExport
		var jsxNodes []*ast.Node
		var hasJSXFragment bool
		var hasDirectEval bool
		addExport := func(local *ast.Node, exported localExport) {
			if local == nil || local.Kind != ast.KindIdentifier {
				return
			}
			if localExports == nil {
				localExports = make(map[*ast.Node]localExport)
			}
			localExports[local] = exported
		}

		listeners := rule.RuleListeners{
			ast.KindImportDeclaration: func(node *ast.Node) {
				decl := node.AsImportDeclaration()
				if decl.ImportClause != nil && decl.ModuleSpecifier != nil && ast.IsStringLiteral(decl.ModuleSpecifier) {
					imports = append(imports, decl.ImportClause.AsImportClause())
				}
			},
			ast.KindExportDeclaration: func(node *ast.Node) {
				decl := node.AsExportDeclaration()
				if decl.ExportClause == nil || decl.ExportClause.Kind != ast.KindNamedExports {
					return
				}
				if decl.ModuleSpecifier != nil {
					if wantsEdits && ast.IsStringLiteral(decl.ModuleSpecifier) {
						requests.directExports = append(requests.directExports, decl)
					}
					return
				}
				for _, specifier := range decl.ExportClause.Elements() {
					addExport(specifier.PropertyNameOrName(), localExport{specifier, specifier.Name(), ast.IsTypeOnlyImportOrExportDeclaration(specifier)})
				}
			},
			ast.KindExportAssignment: func(node *ast.Node) {
				decl := node.AsExportAssignment()
				if !decl.IsExportEquals {
					addExport(utils.ESTreeRuntimeExpression(decl.Expression), localExport{node: node})
				}
			},
			ast.KindVariableStatement: func(node *ast.Node) {
				list := node.AsVariableStatement().DeclarationList
				if !ast.HasSyntacticModifier(node, ast.ModifierFlagsExport) || !ast.IsVarConst(list) {
					return
				}
				declarations := list.AsVariableDeclarationList().Declarations.Nodes
				if len(declarations) == 1 {
					decl := declarations[0].AsVariableDeclaration()
					if decl.Type == nil && ast.IsIdentifier(decl.Name()) {
						addExport(utils.ESTreeRuntimeExpression(decl.Initializer), localExport{node: node, name: decl.Name()})
					}
				}
			},
			// The linter traverses the source file's children, ending at EOF.
			ast.KindEndOfFile: func(_ *ast.Node) {
				if len(imports) == 0 || len(localExports) == 0 {
					return
				}
				if names := reexportNames(imports, localExports); names != nil {
					matches := findReexports(ctx, localExports, jsxNodes, names, checkUsedVariables, wantsEdits)
					if len(matches) == 0 {
						return
					}
					var compilerJSX *jsxruntime.JSXRuntime
					var getJSDocRefs func() *scopeanalysis.JSDocBindingIndex
					if wantsEdits {
						file, opts := ctx.SourceFile, program.FromContext(&ctx).Options()
						requests.commonJS = opts != nil && ast.GetEmitModuleFormatOfFileWorker(file.FileName(), opts, program.FromContext(&ctx).SourceFileMetadata(file)) == core.ModuleKindCommonJS
						var jsdocRefsLoaded bool
						var jsdocRefs *scopeanalysis.JSDocBindingIndex
						getJSDocRefs = func() *scopeanalysis.JSDocBindingIndex {
							if !jsdocRefsLoaded {
								jsdocRefsLoaded = true
								if ast.IsInJSFile(ctx.SourceFile.AsNode()) && strings.Contains(ctx.SourceFile.Text(), "/**") {
									index := scopeanalysis.NewJSDocBindingIndex(ctx)
									for _, match := range matches {
										index.Add(match.imported.ID)
										if match.node.Kind == ast.KindVariableStatement {
											index.Add(match.name)
										}
									}
									jsdocRefs = &index
								}
							}
							return jsdocRefs
						}
						if len(jsxNodes) > 0 {
							runtime := jsxruntime.CompilerJSXRuntimeFor(ctx)
							compilerJSX = &runtime
						}
					}
					for _, match := range matches {
						reportReexport(ctx, match, &requests, hasDirectEval, compilerJSX, hasJSXFragment, getJSDocRefs)
					}
				}
			},
		}
		if wantsEdits {
			listeners[ast.KindImportEqualsDeclaration] = func(node *ast.Node) {
				if ast.IsExternalModuleImportEqualsDeclaration(node) && !node.IsTypeOnly() {
					requests.requires = append(requests.requires, node)
				}
			}
			listeners[ast.KindCallExpression] = func(node *ast.Node) {
				// TypeScript erases assertions around the callee before emit.
				callee := ast.SkipOuterExpressions(node.Expression(), ast.OEKAll)
				if !ast.IsIdentifier(callee) {
					return
				}
				switch callee.Text() {
				case "require":
					requests.requires = append(requests.requires, node)
				case "eval":
					hasDirectEval = hasDirectEval || node.AsCallExpression().QuestionDotToken == nil
				}
			}
		}
		if ctx.SourceFile.LanguageVariant == core.LanguageVariantJSX {
			collectJSX := func(node *ast.Node) { jsxNodes = append(jsxNodes, node) }
			listeners[ast.KindJsxOpeningElement] = collectJSX
			listeners[ast.KindJsxSelfClosingElement] = collectJSX
			listeners[ast.KindJsxOpeningFragment] = func(node *ast.Node) {
				hasJSXFragment = true
				jsxNodes = append(jsxNodes, node)
			}
		}
		return listeners
	},
}

type localExport struct {
	node     *ast.Node
	name     *ast.Node // nil for `export default expression`
	typeOnly bool
}

func (exported localExport) statement() *ast.Node {
	if exported.node.Kind == ast.KindExportSpecifier {
		return exported.node.Parent.Parent
	}
	return exported.node
}

// A local binding can be required for JSX without counting as a value
// reference for the compiler's noUnusedLocals check.
type jsxUse uint8

const (
	noJSXUse jsxUse = iota
	namespaceJSXUse
	implicitJSXUse
	compilerValueUse
)

type reexport struct {
	localExport
	imported       *scope.Variable
	importCount    int
	removeImport   bool
	soleJSXUse     jsxUse
	mayElideImport bool
	suggest        bool
}

// Include every import name because checkUsedVariables considers the whole
// declaration. An exported const alias also needs its own usage checked.
func reexportNames(imports []*ast.ImportClause, localExports map[*ast.Node]localExport) map[string]struct{} {
	names := make(map[string]struct{})
	add := func(name *ast.Node) {
		if name != nil {
			names[name.Text()] = struct{}{}
		}
	}
	for _, clause := range imports {
		add(clause.Name())
		if bindings := clause.NamedBindings; bindings != nil {
			if bindings.Kind == ast.KindNamespaceImport {
				add(bindings.Name())
			} else {
				for _, specifier := range bindings.Elements() {
					add(specifier.Name())
				}
			}
		}
	}
	hasCandidate := false
	var aliases []*ast.Node
	for local, exported := range localExports {
		if _, imported := names[local.Text()]; imported {
			hasCandidate = true
			if exported.node.Kind == ast.KindVariableStatement {
				aliases = append(aliases, exported.name)
			}
		}
	}
	if !hasCandidate {
		return nil
	}
	for _, alias := range aliases {
		add(alias)
	}
	return names
}

func findReexports(ctx rule.RuleContext, localExports map[*ast.Node]localExport, jsxNodes []*ast.Node, names map[string]struct{}, checkUsedVariables, wantsEdits bool) []reexport {
	manager := scopeanalysis.References(ctx, names)
	references := make(map[*scope.Variable][]*ast.Node)
	for _, reference := range manager.References {
		binding := reference.Resolved()
		if binding == nil {
			continue
		}
		if _, relevant := names[binding.Name]; relevant {
			references[binding] = append(references[binding], reference.Identifier)
		}
	}
	var jsxUses map[*scope.Variable]jsxUse
	if len(jsxNodes) != 0 {
		jsxUses = make(map[*scope.Variable]jsxUse)
		addJSXFactoryUses(ctx, manager, jsxNodes, jsxUses)
	}

	var matches []reexport
	for _, lexicalScope := range manager.Scopes {
		// Scope records the bindings from one import together, in declaration order.
		for bindings := lexicalScope.Vars; len(bindings) != 0; {
			first := bindings[0]
			if first.Kind != scope.DefImport || !ast.IsImportDeclaration(first.DefNode) {
				bindings = bindings[1:]
				continue
			}
			end := 1
			for end < len(bindings) && bindings[end].DefNode == first.DefNode {
				end++
			}
			source := first.DefNode.AsImportDeclaration().ModuleSpecifier
			if source != nil && ast.IsStringLiteral(source) {
				matches = appendReexports(&ctx, matches, bindings[:end], localExports, manager, references, jsxUses, checkUsedVariables, wantsEdits)
			}
			bindings = bindings[end:]
		}
	}
	slices.SortFunc(matches, func(left, right reexport) int { return cmp.Compare(left.node.Pos(), right.node.Pos()) })
	return matches
}

// A value-space reference can still disappear at emit. TypeScript inlines
// const enum members in both direct and namespace accesses (E.A, UI.E['A']).
func keepsRuntimeAlias(ctx *rule.RuleContext, use *ast.Node) bool {
	if ast.IsValidTypeOnlyAliasUseSite(use) {
		return false
	}
	if ast.IsInJSFile(use) || program.FromContext(ctx).Options().GetIsolatedModules() {
		return true
	}
	for ast.IsAccessExpression(use.Parent) && use.Parent.Expression() == use {
		access := use.Parent
		if ctx.TypeChecker == nil || ctx.TypeChecker.GetConstantValue(access) != nil {
			return false
		}
		// markPropertyAliasReferenced also skips E in enum Copy { A = E.A }
		// for ordinary enums. E['A'] and UI.E.A still retain their aliases.
		if ast.IsIdentifier(use) && ast.IsPropertyAccessExpression(access) && ast.IsEnumMember(access.Parent) {
			if prop := ctx.TypeChecker.GetSymbolAtLocation(access); prop != nil && prop.Flags()&ast.SymbolFlagsEnumMember != 0 {
				return false
			}
		}
		use = access
	}
	return true
}

func appendReexports(ctx *rule.RuleContext, matches []reexport, bindings []*scope.Variable, localExports map[*ast.Node]localExport, manager *scope.Manager, references map[*scope.Variable][]*ast.Node, jsxUses map[*scope.Variable]jsxUse, checkUsedVariables, wantsEdits bool) []reexport {
	start := len(matches)
	var referenceCount int
	var hasUnusedBinding, keepsImport bool
	for _, imported := range bindings {
		if len(imported.Scope.Declarations(imported.Name)) != 1 {
			return matches[:start]
		}
		uses := references[imported]
		referenceCount += len(uses)
		usedInJSX := jsxUses[imported] != noJSXUse
		if usedInJSX {
			referenceCount++
		}
		hasUnusedBinding = hasUnusedBinding || (len(uses) == 0 && !usedInJSX)
		soleJSXUse := jsxUses[imported]
		keepsImport = keepsImport || soleJSXUse == compilerValueUse
		for _, use := range uses {
			exported, ok := localExports[use]
			if !ok || imported.ID.Parent.Kind == ast.KindNamespaceImport && isDefaultName(exported.name) {
				continue
			}
			if exported.node.Kind == ast.KindVariableStatement {
				alias := manager.Acquire(exported.node).Declarations(exported.name.Text())
				if len(alias) != 1 || alias[0].ID != exported.name || len(references[alias[0]]) != 0 || jsxUses[alias[0]] != noJSXUse {
					continue
				}
			}
			matches = append(matches, reexport{
				localExport:  exported,
				imported:     imported,
				importCount:  len(bindings),
				removeImport: !usedInJSX && len(uses) == 1 && (!exported.typeOnly || imported.IsTypeOnlyImport),
				soleJSXUse:   soleJSXUse,
			})
		}
	}
	if len(matches) == start {
		return matches
	}
	if !checkUsedVariables {
		if len(matches)-start != referenceCount {
			return matches[:start]
		}
		for i := start; i < len(matches); i++ {
			matches[i].suggest = hasUnusedBinding
		}
	}
	// Defer keepsRuntimeAlias (which reads Program.Options().GetIsolatedModules())
	// until after discarding non-re-exported groups. When !checkUsedVariables
	// succeeds, every use across bindings is exported so no non-exported use exists.
	if wantsEdits && checkUsedVariables {
		for _, imported := range bindings {
			if imported.IsTypeOnlyImport {
				continue
			}
			usedInJSX := jsxUses[imported] != noJSXUse
			if !usedInJSX && keepsImport {
				continue
			}
			if slices.ContainsFunc(references[imported], func(use *ast.Node) bool {
				_, exported := localExports[use]
				return !exported && keepsRuntimeAlias(ctx, use)
			}) {
				keepsImport = true
				if usedInJSX {
					for i := start; i < len(matches); i++ {
						if matches[i].imported == imported {
							matches[i].soleJSXUse = noJSXUse
						}
					}
				}
			}
		}
	}
	// Module evaluation order belongs to the whole import, including
	// siblings whose only remaining reference can be erased.
	if !keepsImport {
		for i := start; i < len(matches); i++ {
			matches[i].mayElideImport = !matches[i].removeImport || len(bindings) > 1
		}
	}
	return matches
}

// JSX can use a local factory without spelling its name at the use site.
// Resolve each site so an earlier shadowed factory cannot hide a later use.
func addJSXFactoryUses(ctx rule.RuleContext, manager *scope.Manager, nodes []*ast.Node, jsxUses map[*scope.Variable]jsxUse) {
	jsx := jsxruntime.JSXRuntimeFor(ctx)
	if !jsx.Automatic {
		factory, fragment := jsx.Factory, jsx.Fragment
		if fragment == factory {
			fragment = ""
		}
		mark := func(node *ast.Node, name string) {
			decls, _ := jsxruntime.ResolveJSXFactoryBinding(manager, node, name, jsx.PreserveConstEnums)
			for _, binding := range decls {
				if binding.IsValueBinding {
					if jsxUses[binding] == compilerValueUse {
						return
					}
					jsxUses[binding] = implicitJSXUse
					// The checker credits the additional factory of a fragment
					// and type-only re-exports without retaining their imports.
					if jsxruntime.CompilerReadsJSXImport(ctx, node, binding) &&
						ctx.TypeChecker.GetJsxNamespace(node) == binding.Name {
						alias := ctx.TypeChecker.GetSymbolAtLocation(binding.ID)
						if alias != nil && ctx.TypeChecker.GetTypeOnlyAliasDeclaration(alias) == nil {
							jsxUses[binding] = compilerValueUse
						}
					}
					return
				}
			}
		}
		for _, node := range nodes {
			if factory != "" {
				mark(node, factory)
			}
			if fragment != "" && node.Kind == ast.KindJsxOpeningFragment {
				mark(node, fragment)
			}
		}
	}

	// Under `jsx: "preserve"` / `"react-native"` with `settings.react`, removing
	// a local import that supplies TypeScript's `JSX` type namespace (for
	// example `React.JSX`) breaks type-checking with `TS7026`.
	typeNS := jsxruntime.JSXTypeNamespaceFor(ctx)
	if typeNS == "" {
		return
	}
	var idToVar map[*ast.Node]*scope.Variable
	for _, lexicalScope := range manager.Scopes {
		for _, binding := range lexicalScope.Declarations(typeNS) {
			if binding.Kind != scope.DefImport || binding.ID == nil || jsxUses[binding] != noJSXUse {
				continue
			}
			if idToVar == nil {
				idToVar = make(map[*ast.Node]*scope.Variable)
			}
			idToVar[binding.ID] = binding
		}
	}
	if len(idToVar) == 0 {
		return
	}
	for _, node := range nodes {
		sym := jsxruntime.ResolveJSXTypeNamespaceBinding(ctx.TypeChecker, node, typeNS)
		if sym == nil {
			continue
		}
		for _, decl := range sym.Declarations() {
			if name := decl.Name(); name != nil {
				if binding := idToVar[name]; binding != nil {
					jsxUses[binding] = namespaceJSXUse
					delete(idToVar, name)
					if len(idToVar) == 0 {
						return
					}
					break
				}
			}
		}
	}
}

func isDefaultName(node *ast.Node) bool {
	return node == nil || node.Kind == ast.KindIdentifier && node.Text() == "default"
}

func nameText(sourceFile *ast.SourceFile, name *ast.Node) string {
	if name == nil {
		return "default"
	}
	return utils.TrimmedNodeText(sourceFile, name)
}

func reportReexport(
	ctx rule.RuleContext,
	match reexport,
	requests *moduleRequests,
	hasDirectEval bool,
	compilerJSX *jsxruntime.JSXRuntime,
	hasJSXFragment bool,
	getJSDocRefs func() *scopeanalysis.JSDocBindingIndex,
) {
	if match.node.Kind == ast.KindVariableStatement && hasAttachedJSDoc(ctx, match.node) {
		return
	}
	name := nameText(ctx.SourceFile, match.name)
	message := rule.RuleMessage{
		Id:          "error",
		Description: "Use `export…from` to re-export `" + name + "`.",
		Data:        map[string]string{"exported": name},
	}
	if !ctx.WantsEdits() {
		ctx.ReportNode(match.node, message)
		return
	}
	// Direct eval may read a local binding without an identifier reference in
	// the source. It can also observe the CommonJS exports object directly.
	if hasDirectEval && (requests.commonJS || match.removeImport || match.node.Kind == ast.KindVariableStatement) {
		ctx.ReportNode(match.node, message)
		return
	}
	// A type namespace and a lint-only factory may keep a local binding in
	// scope without counting as a read for TypeScript's noUnusedLocals.
	if match.soleJSXUse == implicitJSXUse || match.soleJSXUse == namespaceJSXUse {
		opts := program.FromContext(&ctx).Options()
		// With elision, removing the last explicit use can also remove
		// the value read by a subsequent JSX transform or direct eval.
		needsValue := (hasDirectEval || match.soleJSXUse == implicitJSXUse) && !ast.IsInJSFile(ctx.SourceFile.AsNode())
		if !compilerJSX.Configured || opts.NoUnusedLocals.IsTrue() || (needsValue && !opts.VerbatimModuleSyntax.IsTrue()) {
			ctx.ReportNode(match.node, message)
			return
		}
	}
	// Without a project we cannot rule out an unseen factory. Type-only
	// aliases can also supply compiler bindings absent from runtime scope.
	if compilerJSX != nil && (!compilerJSX.Configured || match.imported.IsTypeOnlyImport) {
		removesCompilerJSX := (match.removeImport && compilerJSX.MayRequireBinding(match.imported.Name, hasJSXFragment)) ||
			(match.node.Kind == ast.KindVariableStatement && compilerJSX.MayRequireBinding(match.name.Text(), hasJSXFragment))
		if removesCompilerJSX {
			ctx.ReportNode(match.node, message)
			return
		}
	}
	if match.suggest {
		ctx.ReportNodeWithDeferredSuggestions(match.node, message, func() []rule.RuleSuggestion {
			fixes := reexportFixes(ctx, match, requests, name, getJSDocRefs)
			if len(fixes) == 0 {
				return nil
			}
			return []rule.RuleSuggestion{{
				Message:  rule.RuleMessage{Id: "suggestion", Description: "Switch to `export…from`."},
				FixesArr: fixes,
			}}
		})
		return
	}
	ctx.ReportNodeWithDeferredFixes(match.node, message, func() []rule.RuleFix {
		return reexportFixes(ctx, match, requests, name, getJSDocRefs)
	})
}

func hasAttachedJSDoc(ctx rule.RuleContext, node *ast.Node) bool {
	sourceFile := ctx.SourceFile
	start := utils.TrimNodeTextRange(sourceFile, node).Pos()
	comments := ctx.Comments.InRange(node.Pos(), start)
	if len(comments) == 0 {
		return false
	}
	comment := comments[len(comments)-1]
	if comment.Kind != ast.KindMultiLineCommentTrivia {
		return false
	}
	body := utils.CommentValue(sourceFile.Text(), comment)
	if !strings.HasPrefix(body, "*") || strings.HasPrefix(body, "**") {
		return false
	}
	if previous, ok := utils.TokenBeforePosition(sourceFile, comment.Pos()); ok && utils.IsSameLine(sourceFile, previous.End, comment.Pos()) {
		return false
	}
	lines := sourceFile.ECMALineMap()
	return scanner.ComputeLineOfPosition(lines, start)-scanner.ComputeLineOfPosition(lines, comment.End()) <= 1
}
