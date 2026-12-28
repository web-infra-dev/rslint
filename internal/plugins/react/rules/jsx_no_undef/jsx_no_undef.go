// cspell:ignore appp

package jsx_no_undef

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

const (
	jsxValueMeaning         = ast.SymbolFlagsValue | ast.SymbolFlagsExportValue | ast.SymbolFlagsAlias
	jsxValueNonAliasMeaning = ast.SymbolFlagsValue | ast.SymbolFlagsExportValue
)

//go:embed jsx_no_undef.schema.json
var schemaJSON []byte

var JsxNoUndefRule = rule.Rule{
	Name:   "react/jsx-no-undef",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		allowGlobals := false
		if len(options) > 0 {
			optsMap, _ := options[0].(map[string]interface{})
			allowGlobals, _ = optsMap["allowGlobals"].(bool)
		}
		// Upstream only consults the outer global scope (config
		// `languageOptions.globals` / `/* global */` comments) for script
		// files, or for module files when `allowGlobals: true` is set — by
		// default a module's top-level scope sits between the file and the
		// true global scope, so declared globals are invisible to it.
		checkGlobals := allowGlobals || !ast.IsExternalModule(ctx.SourceFile)
		var scopes *scope.Manager

		check := func(element *ast.Node) {
			tagName := reactutil.GetJsxTagName(element)
			if tagName == nil {
				return
			}
			// Upstream short-circuits intrinsic tags ONLY in the
			// `case 'JSXIdentifier'` branch — an Identifier whose first
			// character is lowercase (`/^[a-z]/` per jsxUtil.isDOMComponent).
			// Member-expression tags with a lowercase base (`<appp.Foo>`)
			// must still be checked against the base identifier, so this
			// guard deliberately does not apply to them.
			if tagName.Kind == ast.KindIdentifier {
				text := tagName.AsIdentifier().Text
				if text != "" && text[0] >= 'a' && text[0] <= 'z' {
					return
				}
			}
			identNode := reactutil.GetJsxTagBaseIdentifier(tagName)
			if identNode == nil {
				// ThisKeyword base, JsxNamespacedName, or any tsgo shape we
				// don't classify — upstream treats all of these as "skip".
				return
			}
			name := identNode.AsIdentifier().Text
			// Defensive: upstream returns early on `node.name === 'this'`.
			// tsgo normally emits ThisKeyword for `this` (already handled
			// via GetJsxTagBaseIdentifier returning nil), but a parser
			// recovery edge could still produce Identifier("this").
			if name == "this" {
				return
			}
			if isDeclaredInFile(&ctx, identNode, name, &scopes) {
				return
			}
			if checkGlobals && ctx.Globals.Access(name).IsDeclared() {
				return
			}
			ctx.ReportNode(identNode, rule.RuleMessage{
				Id:          "undefined",
				Description: "'" + name + "' is not defined.",
			})
		}

		return rule.RuleListeners{
			// tsgo emits a JsxOpeningElement inside a JsxElement for the paired
			// `<Foo></Foo>` form, and a top-level JsxSelfClosingElement for
			// `<Foo />`. ESTree wraps both in a single JSXOpeningElement, so
			// we listen to both kinds. JsxFragment (`<></>`) has no tag name
			// and is never visited by these listeners — matching upstream.
			ast.KindJsxOpeningElement:     check,
			ast.KindJsxSelfClosingElement: check,
		}
	},
}

func isDeclaredInFile(ctx *rule.RuleContext, identNode *ast.Node, name string, scopes **scope.Manager) bool {
	if ctx.Refs != nil {
		return isRuntimeDeclaredInRefs(ctx, identNode, name)
	}
	if *scopes == nil {
		*scopes = scopeanalysis.Declarations(*ctx)
	}
	return isRuntimeDeclaredInScopes(*scopes, identNode, name)
}

func isRuntimeDeclaredInRefs(ctx *rule.RuleContext, identNode *ast.Node, name string) bool {
	loc := identNode
	for loc != nil {
		sym := ctx.Refs.ResolveNameInFileWithMeaning(loc, name, jsxValueMeaning)
		if sym == nil {
			return false
		}
		if hasAuthoredRuntimeDeclaration(sym, identNode, ctx.SourceFile) {
			return true
		}
		if sym.Flags()&ast.SymbolFlagsAlias != 0 {
			// A type-only import or export-merged alias does not declare a
			// runtime binding; check whether a non-alias runtime binding exists
			// in this or an outer scope.
			if outer := ctx.Refs.ResolveNameInFileWithMeaning(loc, name, jsxValueNonAliasMeaning); outer != nil &&
				outer != sym &&
				hasAuthoredRuntimeDeclaration(outer, identNode, ctx.SourceFile) {
				return true
			}
		}
		// Match origin/main (`utils.IsShadowed`): implicit `arguments` on an
		// enclosing non-arrow function is not an authored declaration, so step
		// past that function to preserve parity for `<arguments.Foo />`.
		if sym.Flags()&ast.SymbolFlagsTransient != 0 && sym.Name() == "arguments" {
			fn := enclosingNonArrowFunction(loc)
			if fn == nil {
				return false
			}
			loc = fn.Parent
			continue
		}
		break
	}
	// Module declarations (`namespace`, `declare global`, `declare module "..."`)
	// share merged binder exports across sibling blocks. When a sibling block's
	// declaration was rejected above, resume lookup outward one module
	// declaration at a time so an intermediate or outer runtime binding is not
	// hidden.
	for container := enclosingModuleDeclaration(identNode); container != nil; container = enclosingModuleDeclaration(container.Parent) {
		if container.Parent == nil {
			break
		}
		outer := ctx.Refs.ResolveNameInFileWithMeaning(container.Parent, name, jsxValueMeaning)
		if outer == nil {
			break
		}
		if hasAuthoredRuntimeDeclaration(outer, identNode, ctx.SourceFile) {
			return true
		}
		if outer.Flags()&ast.SymbolFlagsAlias != 0 {
			if nonAlias := ctx.Refs.ResolveNameInFileWithMeaning(container.Parent, name, jsxValueNonAliasMeaning); nonAlias != nil &&
				nonAlias != outer &&
				hasAuthoredRuntimeDeclaration(nonAlias, identNode, ctx.SourceFile) {
				return true
			}
		}
	}
	return false
}

// hasAuthoredRuntimeDeclaration reports whether sym has at least one authored
// lexical runtime declaration in sf visible at identNode. Using a strict
// allowlist excludes type-only declarations/imports, non-instantiated
// namespaces, export specifiers, JSDoc-synthesized nodes, out-of-scope ambient
// augmentations, and CommonJS binder-synthesized SourceFile / property
// assignment entries.
func hasAuthoredRuntimeDeclaration(sym *ast.Symbol, identNode *ast.Node, sf *ast.SourceFile) bool {
	if sym == nil || sf == nil {
		return false
	}
	sourceFileNode := sf.AsNode()
	for _, decl := range sym.Declarations() {
		if !isRuntimeDeclarationKind(decl) {
			continue
		}
		if isAuthoredRuntimeDeclInScope(decl, identNode, sourceFileNode) {
			return true
		}
	}
	return false
}

func isRuntimeDeclarationKind(decl *ast.Node) bool {
	if decl == nil || utils.IsJSDocSyntaxNode(decl) {
		return false
	}
	switch decl.Kind {
	case ast.KindVariableDeclaration,
		ast.KindBindingElement,
		ast.KindParameter,
		ast.KindFunctionDeclaration,
		ast.KindFunctionExpression,
		ast.KindClassDeclaration,
		ast.KindClassExpression,
		ast.KindEnumDeclaration,
		ast.KindEnumMember:
		return true
	case ast.KindModuleDeclaration:
		if isAmbientAugmentation(decl) || utils.IsQualifiedNamespaceSegment(decl) {
			return false
		}
		return isInstantiatedModuleDecl(decl)
	case ast.KindImportClause,
		ast.KindImportSpecifier,
		ast.KindNamespaceImport,
		ast.KindImportEqualsDeclaration:
		return !ast.IsTypeOnlyImportDeclaration(decl)
	default:
		return false
	}
}

func isInstantiatedModuleDecl(decl *ast.Node) bool {
	if sym := decl.Symbol(); sym != nil {
		switch sym.Flags() & ast.SymbolFlagsModule {
		case ast.SymbolFlagsNamespaceModule:
			return false
		case ast.SymbolFlagsValueModule:
			return true
		}
	}
	return ast.IsInstantiatedModule(decl, true)
}

func isAmbientAugmentation(node *ast.Node) bool {
	return node != nil && node.Kind == ast.KindModuleDeclaration &&
		(ast.IsGlobalScopeAugmentation(node) || ast.IsExternalModuleAugmentation(node))
}

func enclosingModuleDeclaration(node *ast.Node) *ast.Node {
	for current := node; current != nil; current = current.Parent {
		if current.Kind == ast.KindModuleDeclaration {
			return current
		}
	}
	return nil
}

func isAuthoredRuntimeDeclInScope(decl, identNode, sourceFileNode *ast.Node) bool {
	for current := decl; current != nil; current = current.Parent {
		if current.Flags&ast.NodeFlagsReparsed != 0 {
			return false
		}
		if isAmbientAugmentation(current) && !ast.IsNodeDescendantOf(identNode, current) {
			return false
		}
		if current == sourceFileNode {
			return true
		}
	}
	return false
}

func enclosingNonArrowFunction(node *ast.Node) *ast.Node {
	var prevChild *ast.Node
	for current := node; current != nil; current = current.Parent {
		switch current.Kind {
		case ast.KindComputedPropertyName:
			if current.Parent != nil {
				current = current.Parent
			}
		case ast.KindDecorator:
			if current.Parent != nil && current.Parent.Kind == ast.KindParameter && current.Parent.Parent != nil {
				current = current.Parent.Parent
			} else if current.Parent != nil && ast.IsClassElement(current.Parent) {
				current = current.Parent
			}
		case ast.KindFunctionDeclaration,
			ast.KindFunctionExpression,
			ast.KindMethodDeclaration,
			ast.KindConstructor,
			ast.KindGetAccessor,
			ast.KindSetAccessor:
			if prevChild != nil && prevChild != current.Name() && current.Body() != nil {
				return current
			}
		}
		prevChild = current
	}
	return nil
}

func isRuntimeDeclaredInScopes(scopes *scope.Manager, identNode *ast.Node, name string) bool {
	if scopes == nil || identNode == nil {
		return false
	}
	pos := identNode.Pos()
	for current := scopes.EvaluationScope(identNode); current != nil; current = current.Parent {
		decls := current.Declarations(name)
		if len(decls) == 0 {
			continue
		}
		bodyPos := -1
		if current.Kind == scope.KindFunction && current.Block != nil {
			if body := current.Block.Body(); body != nil && pos < body.Pos() {
				bodyPos = body.Pos()
			}
		}
		for _, decl := range decls {
			if decl == nil {
				continue
			}
			if bodyPos >= 0 && (decl.ID == nil || decl.ID.Pos() >= bodyPos) {
				continue
			}
			if isRuntimeScopeVar(decl) {
				return true
			}
		}
	}
	return false
}

func isRuntimeScopeVar(decl *scope.Variable) bool {
	if !decl.Kind.DeclaresValue() {
		return false
	}
	switch decl.Kind {
	case scope.DefImport:
		if decl.IsTypeOnlyImport {
			return false
		}
		return decl.DefNode == nil || !ast.IsTypeOnlyImportDeclaration(decl.DefNode)
	case scope.DefNamespaceName:
		return decl.DefNode != nil && decl.DefNode.Kind == ast.KindModuleDeclaration && isInstantiatedModuleDecl(decl.DefNode)
	default:
		return true
	}
}
