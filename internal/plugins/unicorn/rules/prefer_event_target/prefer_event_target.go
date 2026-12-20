// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
package prefer_event_target

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

const eventEmitterName = "EventEmitter"

var preferEventTargetMessage = rule.RuleMessage{
	Id:          "prefer-event-target",
	Description: "Prefer `EventTarget` over `EventEmitter`.",
}

// PreferEventTargetRule prefers the standard `EventTarget` API over Node.js
// `EventEmitter` when subclassing or instantiating `EventEmitter`.
//
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/prefer-event-target.md
var PreferEventTargetRule = rule.Rule{
	Name:   "unicorn/prefer-event-target",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, eventEmitterName) {
			return nil
		}
		return newListeners(ctx)
	},
}

func newListeners(ctx rule.RuleContext) rule.RuleListeners {
	checkClass := func(node *ast.Node) {
		base := ast.GetClassExtendsHeritageElement(node)
		if base == nil {
			return
		}
		checkTarget(&ctx, utils.ESTreeRuntimeExpression(base.Expression()))
	}

	return rule.RuleListeners{
		ast.KindClassDeclaration: checkClass,
		ast.KindClassExpression:  checkClass,
		ast.KindNewExpression: func(node *ast.Node) {
			checkTarget(&ctx, utils.ESTreeRuntimeExpression(node.AsNewExpression().Expression))
		},
	}
}

func checkTarget(ctx *rule.RuleContext, target *ast.Node) {
	if target == nil || target.Kind != ast.KindIdentifier || target.AsIdentifier().Text != eventEmitterName {
		return
	}
	if isFromIgnoredPackage(ctx, target) {
		return
	}
	ctx.ReportNode(target, preferEventTargetMessage)
}

func isIgnoredPackage(name string) bool {
	return name == "@angular/core" || name == "eventemitter3"
}

func isFromIgnoredPackage(ctx *rule.RuleContext, identifier *ast.Node) bool {
	symbol := ctx.Refs.ResolveInFile(identifier)
	if symbol == nil {
		return false
	}
	decl := firstAuthoredValueOrAliasDeclaration(symbol)
	if decl == nil {
		return false
	}
	return isDeclarationFromIgnoredPackage(decl)
}

func firstAuthoredValueOrAliasDeclaration(symbol *ast.Symbol) *ast.Node {
	for _, decl := range symbol.Declarations() {
		if decl == nil || utils.IsJSDocSyntaxNode(decl) {
			continue
		}
		switch decl.Kind {
		case ast.KindInterfaceDeclaration, ast.KindTypeAliasDeclaration,
			ast.KindJSTypeAliasDeclaration, ast.KindTypeParameter:
			continue
		case ast.KindModuleDeclaration:
			if !ast.IsInstantiatedModule(decl, true) {
				continue
			}
		}
		return decl
	}
	return nil
}

func isDeclarationFromIgnoredPackage(decl *ast.Node) bool {
	switch decl.Kind {
	case ast.KindImportClause, ast.KindImportSpecifier, ast.KindNamespaceImport:
		importDecl := ast.FindAncestorKind(decl, ast.KindImportDeclaration)
		if importDecl == nil {
			return false
		}
		pkg, ok := utils.GetStaticStringLiteralValue(importDecl.AsImportDeclaration().ModuleSpecifier)
		return ok && isIgnoredPackage(pkg)

	case ast.KindBindingElement:
		return isDestructuredIgnoredImport(decl)

	case ast.KindVariableDeclaration:
		return isMemberIgnoredImport(decl)

	default:
		return false
	}
}

func isConstVariableDeclaration(node *ast.Node) bool {
	return node != nil &&
		node.Kind == ast.KindVariableDeclaration &&
		node.Parent != nil &&
		node.Parent.Kind == ast.KindVariableDeclarationList &&
		ast.IsVarConst(node)
}

// isDestructuredIgnoredImport matches `const { EventEmitter } = <ignored>` and
// `const { EventEmitter: EventEmitter } = <ignored>`.
func isDestructuredIgnoredImport(decl *ast.Node) bool {
	binding := decl.AsBindingElement()
	if binding == nil || binding.DotDotDotToken != nil || binding.Initializer != nil {
		return false
	}
	if binding.PropertyName != nil {
		if binding.PropertyName.Kind != ast.KindIdentifier || binding.PropertyName.AsIdentifier().Text != eventEmitterName {
			return false
		}
	} else if name := binding.Name(); name == nil || name.Kind != ast.KindIdentifier || name.AsIdentifier().Text != eventEmitterName {
		return false
	}

	objectPattern := decl.Parent
	if objectPattern == nil || objectPattern.Kind != ast.KindObjectBindingPattern {
		return false
	}
	varDecl := objectPattern.Parent
	if !isConstVariableDeclaration(varDecl) || varDecl.AsVariableDeclaration().Name() != objectPattern {
		return false
	}
	return isAwaitImportOrRequireFromIgnoredPackages(varDecl.AsVariableDeclaration().Initializer)
}

// isMemberIgnoredImport matches `const EventEmitter = <ignored>.EventEmitter`.
func isMemberIgnoredImport(decl *ast.Node) bool {
	if !isConstVariableDeclaration(decl) {
		return false
	}
	varDecl := decl.AsVariableDeclaration()
	if varDecl.Name() == nil || varDecl.Name().Kind != ast.KindIdentifier {
		return false
	}
	init := utils.ESTreeRuntimeExpression(varDecl.Initializer)
	if init == nil || init.Kind != ast.KindPropertyAccessExpression || ast.IsOptionalChain(init) {
		return false
	}
	access := init.AsPropertyAccessExpression()
	propName := access.Name()
	if propName == nil || propName.Kind != ast.KindIdentifier || propName.AsIdentifier().Text != eventEmitterName {
		return false
	}
	return isAwaitImportOrRequireFromIgnoredPackages(access.Expression)
}

func isAwaitImportOrRequireFromIgnoredPackages(node *ast.Node) bool {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil {
		return false
	}

	var source *ast.Node
	switch node.Kind {
	case ast.KindCallExpression:
		if ast.IsOptionalChain(node) {
			return false
		}
		call := node.AsCallExpression()
		if call.Arguments == nil || len(call.Arguments.Nodes) != 1 {
			return false
		}
		callee := utils.ESTreeCallCallee(call.Expression)
		if callee == nil || callee.Kind != ast.KindIdentifier || callee.AsIdentifier().Text != "require" {
			return false
		}
		source = call.Arguments.Nodes[0]

	case ast.KindAwaitExpression:
		arg := utils.ESTreeRuntimeExpression(node.AsAwaitExpression().Expression)
		if arg == nil || arg.Kind != ast.KindCallExpression || ast.IsOptionalChain(arg) {
			return false
		}
		call := arg.AsCallExpression()
		if call.Expression == nil || call.Expression.Kind != ast.KindImportKeyword ||
			call.Arguments == nil || len(call.Arguments.Nodes) == 0 {
			return false
		}
		source = call.Arguments.Nodes[0]

	default:
		return false
	}

	pkg, ok := utils.GetStaticStringLiteralValue(utils.ESTreeRuntimeExpression(source))
	return ok && isIgnoredPackage(pkg)
}
