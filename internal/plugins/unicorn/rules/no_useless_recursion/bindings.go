package no_useless_recursion

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

// A declaration directly in a function body can share its name with a
// parameter. The body binding contains the function, even if tsgo returns
// only the parameter symbol.
func reusesEnclosingParameter(function *ast.Node, symbol *ast.Symbol) bool {
	if function.Kind != ast.KindFunctionDeclaration {
		return false
	}
	enclosing := ast.GetContainingFunction(function)
	return enclosing != nil && function.Parent == enclosing.Body() &&
		slices.ContainsFunc(symbol.Declarations(), func(decl *ast.Node) bool {
			return ast.IsPartOfParameterDeclaration(decl) && ast.GetContainingFunction(decl) == enclosing
		})
}

type functionBindings struct {
	reassigned  map[*ast.Node]struct{}
	blockCopies scopeanalysis.BlockFunctionCopies
}

func (bindings *functionBindings) mayBeReplaced(function *ast.Node) bool {
	if _, ok := bindings.reassigned[function]; ok {
		return true
	}
	return bindings.blockCopies.Has(function, function.Name().Text())
}

func analyzeFunctionBindings(ctx rule.RuleContext) *functionBindings {
	manager := scopeanalysis.References(ctx, nil)
	bindings := &functionBindings{blockCopies: scopeanalysis.BlockFunctions(ctx), reassigned: make(map[*ast.Node]struct{})}
	sourceType := ctx.LanguageOptions.EffectiveSourceType()
	for _, lexicalScope := range manager.Scopes {
		for _, binding := range lexicalScope.Vars {
			if binding.Kind != scope.DefFunctionName {
				continue
			}
			// An unbraced if branch has an implicit block. Its outer copy
			// cannot replace the declaration inside that block.
			replacedByCopy := !ast.IsIfStatement(binding.DefNode.Parent) && bindings.blockCopies.Has(lexicalScope.Block, binding.Name)
			if replacedByCopy || slices.ContainsFunc(lexicalScope.Declarations(binding.Name), func(declaration *scope.Variable) bool {
				return declaration.Kind == scope.DefVariable && utils.IsVariableWriteReference(declaration.ID)
			}) {
				bindings.reassigned[binding.DefNode] = struct{}{}
			}
		}
	}

	var propertyNames *staticeval.StaticStringEvaluator
	for _, reference := range manager.References {
		if !reference.IsValueReference() {
			continue
		}
		id := reference.Identifier
		if utils.IsWriteReference(id) {
			for _, binding := range reference.Declarations {
				if binding.Kind == scope.DefFunctionName && !isBeforeFunctionBody(id, binding.Scope) &&
					!bindings.blockCopies.Shadows(reference, binding.Scope) {
					bindings.reassigned[binding.DefNode] = struct{}{}
				}
			}
		}
		if sourceType != "script" || id.Text() != "globalThis" {
			continue
		}
		access := writtenProperty(id)
		if access == nil || !ctx.Refs.IsGlobalReference(id) || bindings.blockCopies.Shadows(reference, manager.Global) {
			continue
		}
		if propertyNames == nil {
			propertyNames = staticeval.NewStaticStringEvaluatorWithReferenceResolver(ctx.TypeChecker, ctx.SourceFile, ctx.Refs)
			propertyNames.GlobalAccess = ctx.Globals.Access
		}
		if name, ok := propertyNames.EvalAccessExpressionName(access); ok {
			bindings.markReassigned(manager.Global.Declarations(name))
		}
	}
	return bindings
}

func (bindings *functionBindings) markReassigned(declarations []*scope.Variable) {
	for _, binding := range declarations {
		if binding.Kind == scope.DefFunctionName {
			bindings.reassigned[binding.DefNode] = struct{}{}
		}
	}
}

func writtenProperty(id *ast.Node) *ast.Node {
	object := id
	for object.Parent != nil && utils.SkipAssertionsAndParens(object.Parent) == id {
		object = object.Parent
	}
	access := object.Parent
	if access != nil && utils.AccessExpressionObject(access) == object && utils.IsWriteReference(access) {
		return access
	}
	return nil
}

// Parameter defaults run before the body's declarations are visible.
func isBeforeFunctionBody(id *ast.Node, lexicalScope *scope.Scope) bool {
	if lexicalScope.Kind != scope.KindFunction {
		return false
	}
	body := lexicalScope.Block.Body()
	return body != nil && id.Pos() < body.Pos()
}
