// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
package prefer_event_target

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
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

type targetChecker struct {
	ctx    rule.RuleContext
	scopes *scope.Manager
}

func newListeners(ctx rule.RuleContext) rule.RuleListeners {
	checker := &targetChecker{ctx: ctx}
	checkClass := func(node *ast.Node) {
		base := ast.GetClassExtendsHeritageElement(node)
		if base == nil {
			return
		}
		checker.checkTarget(utils.ESTreeRuntimeExpression(base.Expression()))
	}

	return rule.RuleListeners{
		ast.KindClassDeclaration: checkClass,
		ast.KindClassExpression:  checkClass,
		ast.KindNewExpression: func(node *ast.Node) {
			checker.checkTarget(utils.ESTreeRuntimeExpression(node.AsNewExpression().Expression))
		},
	}
}

func (c *targetChecker) checkTarget(target *ast.Node) {
	if target == nil || target.Kind != ast.KindIdentifier || target.AsIdentifier().Text != eventEmitterName {
		return
	}
	if c.isFromIgnoredPackage(target) {
		return
	}
	c.ctx.ReportNode(target, preferEventTargetMessage)
}

func (c *targetChecker) isFromIgnoredPackage(identifier *ast.Node) bool {
	if c.scopes == nil {
		c.scopes = scopeanalysis.Declarations(c.ctx)
		if c.scopes == nil {
			return false
		}
	}
	decl := resolveValueOrAliasDeclaration(c.scopes, identifier)
	if decl == nil {
		return false
	}
	return isDeclarationFromIgnoredPackage(decl)
}

func resolveValueOrAliasDeclaration(manager *scope.Manager, identifier *ast.Node) *ast.Node {
	pos := identifier.Pos()
	for current := manager.EvaluationScope(identifier); current != nil; current = current.Parent {
		declarations := current.Declarations(eventEmitterName)
		if len(declarations) == 0 {
			continue
		}
		if decl := firstVisibleValueOrAliasDeclaration(current, pos, declarations); decl != nil {
			return decl
		}
	}
	return nil
}

func firstVisibleValueOrAliasDeclaration(current *scope.Scope, pos int, declarations []*scope.Variable) *ast.Node {
	bodyPos := -1
	if current.Kind == scope.KindFunction && current.Block != nil {
		if body := current.Block.Body(); body != nil && pos < body.Pos() {
			bodyPos = body.Pos()
		}
	}
	for _, variable := range declarations {
		if variable == nil || variable.DefNode == nil {
			continue
		}
		if bodyPos >= 0 && (variable.ID == nil || variable.ID.Pos() >= bodyPos) {
			continue
		}
		if !variable.Kind.DeclaresValue() {
			continue
		}
		if variable.Kind == scope.DefNamespaceName && !isInstantiatedNamespace(variable.DefNode) {
			continue
		}
		return variable.DefNode
	}
	return nil
}

func isInstantiatedNamespace(decl *ast.Node) bool {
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

func isIgnoredPackage(name string) bool {
	return name == "@angular/core" || name == "eventemitter3"
}

func isDeclarationFromIgnoredPackage(decl *ast.Node) bool {
	switch decl.Kind {
	case ast.KindImportDeclaration:
		spec := decl.AsImportDeclaration().ModuleSpecifier
		return spec != nil && spec.Kind == ast.KindStringLiteral && isIgnoredPackage(spec.AsStringLiteral().Text)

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
	key := binding.PropertyName
	if key == nil {
		key = binding.Name()
	}
	if key == nil || key.Kind != ast.KindIdentifier || key.AsIdentifier().Text != eventEmitterName {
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
