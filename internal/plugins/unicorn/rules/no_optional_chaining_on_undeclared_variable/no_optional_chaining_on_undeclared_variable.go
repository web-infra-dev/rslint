// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
package no_optional_chaining_on_undeclared_variable

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
)

const (
	messageID = "no-optional-chaining-on-undeclared-variable"

	expressionWrappers = ast.OEKParentheses | ast.OEKAssertions | ast.OEKExpressionsWithTypeArguments

	runtimeVariableNonAliasMeaning = ast.SymbolFlagsValue | ast.SymbolFlagsNamespace
)

// NoOptionalChainingOnUndeclaredVariableRule disallows optional chaining on
// undeclared runtime variables, where evaluating the base identifier throws a
// ReferenceError before optional chaining can short-circuit.
//
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/no-optional-chaining-on-undeclared-variable.md
var NoOptionalChainingOnUndeclaredVariableRule = rule.Rule{
	Name:   "unicorn/no-optional-chaining-on-undeclared-variable",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		// Every optional chain contains the contiguous `?.` token, so files
		// without it need no listeners and keep ctx on the stack.
		if ctx.SourceFile != nil && !strings.Contains(ctx.SourceFile.Text(), "?.") {
			return nil
		}
		reportCtx := ctx
		checkOptionalChain := func(node *ast.Node) {
			if node.Flags&ast.NodeFlagsOptionalChain == 0 || !ast.IsOptionalChainRoot(node) {
				return
			}
			identifier := optionalChainBaseIdentifier(node.Expression())
			if identifier == nil || !isUndeclaredRuntimeVariable(&reportCtx, identifier) {
				return
			}
			name := identifier.Text()
			reportCtx.ReportNode(identifier, rule.RuleMessage{
				Id:          messageID,
				Description: "Optional chaining on undeclared variable `" + name + "` throws a ReferenceError.",
				Data:        map[string]string{"name": name},
			})
		}

		return rule.RuleListeners{
			ast.KindPropertyAccessExpression: checkOptionalChain,
			ast.KindElementAccessExpression:  checkOptionalChain,
			ast.KindCallExpression:           checkOptionalChain,
		}
	},
}

// optionalChainBaseIdentifier walks left through member accesses and
// transparent expression wrappers to find the root identifier of an optional
// operation. Returning nil on an earlier optional chain link lets that link
// report the identifier once without extra deduplication state.
func optionalChainBaseIdentifier(node *ast.Node) *ast.Node {
	for node != nil {
		node = ast.SkipOuterExpressions(node, expressionWrappers)
		if node == nil || ast.IsOptionalChain(node) {
			return nil
		}
		if !ast.IsAccessExpression(node) {
			break
		}
		node = node.Expression()
	}
	if node != nil && ast.IsIdentifier(node) && !ast.NodeIsMissing(node) && node.Text() != "" {
		return node
	}
	return nil
}

func isUndeclaredRuntimeVariable(ctx *rule.RuleContext, identifier *ast.Node) bool {
	name := identifier.Text()
	if ctx.Globals.Access(name).IsDeclared() {
		return false
	}
	if ctx.Refs == nil {
		if name == "arguments" && hasEnclosingNonArrowFunction(identifier) {
			return false
		}
		return !utils.IsShadowed(identifier, name)
	}
	if ctx.Refs.HasImplicitWrapperBinding(name) {
		return false
	}
	meaning := scope.ReferenceValue.DeclarationMeaning()
	if sym := ctx.Refs.ResolveInFileWithMeaning(identifier, meaning); sym != nil {
		if isRuntimeDeclaredSymbol(sym, identifier, ctx.SourceFile) {
			return false
		}
		if sym.Flags()&ast.SymbolFlagsAlias != 0 {
			// A type-only import or export-merged alias does not declare a runtime
			// binding; check whether a non-alias runtime binding exists in this or
			// an outer scope.
			if outer := ctx.Refs.ResolveInFileWithMeaning(identifier, runtimeVariableNonAliasMeaning); outer != nil &&
				outer != sym &&
				isRuntimeDeclaredSymbol(outer, identifier, ctx.SourceFile) {
				return false
			}
		}
		// Module declarations (`namespace`, `declare global`, `declare module "..."`)
		// share merged binder exports across sibling blocks. When a sibling block's
		// declaration was rejected above, resume lookup outward one module
		// declaration at a time using the same declaration-space meaning and
		// visibility checks so an intermediate or outer binding is not hidden.
		for container := enclosingModuleDeclaration(identifier); container != nil; container = enclosingModuleDeclaration(container.Parent) {
			if container.Parent == nil {
				break
			}
			outer := ctx.Refs.ResolveNameInFileWithMeaning(container.Parent, name, meaning)
			if outer == nil {
				break
			}
			if isRuntimeDeclaredSymbol(outer, identifier, ctx.SourceFile) {
				return false
			}
			if outer.Flags()&ast.SymbolFlagsAlias != 0 {
				if nonAlias := ctx.Refs.ResolveNameInFileWithMeaning(container.Parent, name, runtimeVariableNonAliasMeaning); nonAlias != nil &&
					nonAlias != outer &&
					isRuntimeDeclaredSymbol(nonAlias, identifier, ctx.SourceFile) {
					return false
				}
			}
		}
	}
	return true
}

func isRuntimeDeclaredSymbol(sym *ast.Symbol, identifier *ast.Node, sf *ast.SourceFile) bool {
	if hasAuthoredRuntimeDeclaration(sym, identifier, sf) {
		return true
	}
	// RefStore (with NameResolver and its computed-property/decorator barriers)
	// resolves the transient `arguments` symbol only when an enclosing non-arrow
	// function binds `arguments` at identifier's scope.
	return sym.Flags()&ast.SymbolFlagsTransient != 0 && sym.Name() == "arguments"
}

// hasAuthoredRuntimeDeclaration reports whether sym has at least one authored
// lexical runtime declaration in sf visible at identifier. Using a strict
// allowlist excludes type-only declarations/imports, export specifiers,
// JSDoc-synthesized nodes, out-of-scope ambient augmentations, and CommonJS
// binder-synthesized SourceFile / property assignment entries.
func hasAuthoredRuntimeDeclaration(sym *ast.Symbol, identifier *ast.Node, sf *ast.SourceFile) bool {
	if sym == nil || sf == nil {
		return false
	}
	sourceFileNode := sf.AsNode()
	for _, decl := range sym.Declarations() {
		if !isRuntimeDeclarationKind(decl) {
			continue
		}
		if isAuthoredRuntimeDeclInScope(decl, identifier, sourceFileNode) {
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
		ast.KindEnumMember,
		ast.KindModuleDeclaration:
		return true
	case ast.KindImportClause,
		ast.KindImportSpecifier,
		ast.KindNamespaceImport,
		ast.KindImportEqualsDeclaration:
		return !ast.IsTypeOnlyImportDeclaration(decl)
	default:
		return false
	}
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

func isAuthoredRuntimeDeclInScope(decl, identifier, sourceFileNode *ast.Node) bool {
	for current := decl; current != nil; current = current.Parent {
		if current.Flags&ast.NodeFlagsReparsed != 0 {
			return false
		}
		if isAmbientAugmentation(current) && !ast.IsNodeDescendantOf(identifier, current) {
			return false
		}
		if current == sourceFileNode {
			return true
		}
	}
	return false
}

// hasEnclosingNonArrowFunction is used only as a fallback when ctx.Refs is nil
// (manually constructed contexts). Unlike ast.GetThisContainer, it continues
// past enums, namespaces, and type signatures while skipping computed member
// keys and decorators.
func hasEnclosingNonArrowFunction(node *ast.Node) bool {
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
			if prevChild != nil && current.Body() != nil {
				return true
			}
		}
		prevChild = current
	}
	return false
}
