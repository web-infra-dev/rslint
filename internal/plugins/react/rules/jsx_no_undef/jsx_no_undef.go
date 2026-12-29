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
	jsxBindingMeaning         = ast.SymbolFlagsValue | ast.SymbolFlagsExportValue | ast.SymbolFlagsNamespace | ast.SymbolFlagsAlias
	jsxBindingNonAliasMeaning = ast.SymbolFlagsValue | ast.SymbolFlagsExportValue | ast.SymbolFlagsNamespace
)

//go:embed jsx_no_undef.schema.json
var schemaJSON []byte

var JsxNoUndefRule = rule.Rule{
	Name:   "react/jsx-no-undef",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !reactutil.SourceFileMayHaveJSX(ctx.SourceFile) {
			return nil
		}
		ruleCtx := ctx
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
		checkGlobals := allowGlobals || !ast.IsExternalModule(ruleCtx.SourceFile)
		var scopes *scope.Manager
		var shadowCache utils.ScopeManagerShadowCache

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
			if isDeclaredInFile(&ruleCtx, identNode, name, &scopes, &shadowCache) {
				return
			}
			if checkGlobals && ruleCtx.Globals.Access(name).IsDeclared() {
				return
			}
			ruleCtx.ReportNode(identNode, rule.RuleMessage{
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

func isDeclaredInFile(
	ctx *rule.RuleContext,
	identNode *ast.Node,
	name string,
	scopes **scope.Manager,
	shadowCache *utils.ScopeManagerShadowCache,
) bool {
	if ctx.Refs != nil {
		if isDeclaredInRefs(ctx, identNode, name) {
			return true
		}
	} else {
		if *scopes == nil {
			*scopes = scopeanalysis.Declarations(*ctx)
		}
		if isDeclaredInScopes(*scopes, identNode, name) {
			return true
		}
	}
	// Match ESLint scope-manager visibility for JSX directly inside a
	// parameter decorator or a class expression's own decorator, while
	// preserving the distinction when a nested function/class introduces a new
	// scope inside the decorator.
	return shadowCache.HasEnclosingParameter(identNode, name) ||
		utils.HasEnclosingClassExpressionName(identNode, name)
}

func isDeclaredInRefs(ctx *rule.RuleContext, identNode *ast.Node, name string) bool {
	loc := identNode
	for loc != nil {
		sym := ctx.Refs.ResolveNameInFileWithMeaning(loc, name, jsxBindingMeaning)
		if sym == nil {
			return false
		}
		if hasAuthoredBindingDeclaration(sym, identNode, ctx.SourceFile) {
			return true
		}
		if sym.Flags()&ast.SymbolFlagsAlias != 0 {
			// When an alias (such as a sibling-namespace export alias or
			// non-authored alias) was rejected above, check whether a
			// non-alias binding exists at the same location before stepping
			// outward.
			if outer := ctx.Refs.ResolveNameInFileWithMeaning(loc, name, jsxBindingNonAliasMeaning); outer != nil &&
				outer != sym &&
				hasAuthoredBindingDeclaration(outer, identNode, ctx.SourceFile) {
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
		// Module (`namespace`, `declare global`, `declare module "..."`) and
		// enum declarations share merged binder exports across sibling blocks.
		// When a merged symbol only had declarations in sibling blocks, resume
		// lookup outward past the enclosing module or enum declaration so an
		// intermediate or outer binding is not hidden.
		container := enclosingModuleOrEnumDeclaration(loc)
		if container == nil {
			return false
		}
		loc = container.Parent
	}
	return false
}

// hasAuthoredBindingDeclaration reports whether sym has at least one authored
// lexical declaration in sf visible at identNode. Using an explicit allowlist
// preserves upstream name-based matching for type-only imports and type-only
// namespaces while excluding type aliases, interfaces, type parameters, export
// specifiers, JSDoc-synthesized nodes, sibling merged module/enum blocks, and
// CommonJS binder-synthesized SourceFile / property assignment entries.
func hasAuthoredBindingDeclaration(sym *ast.Symbol, identNode *ast.Node, sf *ast.SourceFile) bool {
	if sym == nil || sf == nil {
		return false
	}
	sourceFileNode := sf.AsNode()
	for _, decl := range sym.Declarations() {
		if !isBindingDeclarationKind(decl) {
			continue
		}
		if isAuthoredDeclInScope(decl, identNode, sourceFileNode) {
			return true
		}
	}
	return false
}

func isBindingDeclarationKind(decl *ast.Node) bool {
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
		ast.KindEnumMember,
		ast.KindImportClause,
		ast.KindImportSpecifier,
		ast.KindNamespaceImport,
		ast.KindImportEqualsDeclaration:
		return true
	case ast.KindModuleDeclaration:
		if ast.IsGlobalScopeAugmentation(decl) || utils.IsQualifiedNamespaceSegment(decl) {
			return false
		}
		name := decl.Name()
		return name != nil && name.Kind == ast.KindIdentifier
	default:
		return false
	}
}

func enclosingModuleOrEnumDeclaration(node *ast.Node) *ast.Node {
	for current := node; current != nil; current = current.Parent {
		if current.Kind == ast.KindModuleDeclaration || current.Kind == ast.KindEnumDeclaration {
			return current
		}
	}
	return nil
}

func isAuthoredDeclInScope(decl, identNode, sourceFileNode *ast.Node) bool {
	if decl.Flags&ast.NodeFlagsReparsed != 0 {
		return false
	}
	if decl.Kind == ast.KindModuleDeclaration {
		if block := utils.LexicalBlockOfNamespace(decl); block != nil && !ast.IsNodeDescendantOf(identNode, block) {
			return false
		}
	}
	for current := decl.Parent; current != nil; current = current.Parent {
		if current.Flags&ast.NodeFlagsReparsed != 0 {
			return false
		}
		// Declarations inside a module/namespace/augmentation or enum block
		// are only visible inside that same declaring block, not in sibling
		// merged blocks.
		if (current.Kind == ast.KindModuleDeclaration || current.Kind == ast.KindEnumDeclaration) &&
			!ast.IsNodeDescendantOf(identNode, current) {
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

func isDeclaredInScopes(scopes *scope.Manager, identNode *ast.Node, name string) bool {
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
			if decl.Kind.DeclaresValue() {
				return true
			}
		}
	}
	return false
}
