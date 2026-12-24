package prefer_rest_params

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

var argumentsNameSet = map[string]struct{}{
	"arguments": {},
}

// https://eslint.org/docs/latest/rules/prefer-rest-params
var PreferRestParamsRule = rule.Rule{
	Name:   "prefer-rest-params",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if ctx.SourceFile == nil {
			return nil
		}
		text := ctx.SourceFile.Text()
		if !strings.Contains(text, "arguments") && !strings.Contains(text, `\u`) {
			return nil
		}

		mgr := scopeanalysis.References(ctx, argumentsNameSet)
		if mgr == nil {
			return nil
		}
		for _, ref := range mgr.References {
			id := ref.Identifier
			if id == nil || id.Text() != "arguments" {
				continue
			}
			if !isImplicitArgumentsRef(mgr, ref) {
				continue
			}
			// Allow non-computed member access: arguments.length, (arguments).length
			if isNonComputedMemberAccess(id) {
				continue
			}
			ctx.ReportNode(id, rule.RuleMessage{
				Id:          "preferRestParams",
				Description: "Use the rest parameters instead of 'arguments'.",
			})
		}
		return nil
	},
}

// isImplicitArgumentsRef reports whether ref resolves to a non-arrow function's
// implicit `arguments` binding. Ordinary value references are resolved directly
// by scope.Manager (respecting parameter-default vs body scoping, named
// FunctionExpression vs ClassExpression, switch CaseBlock, catch, and type-only
// declarations). `typeof arguments` (KindTypeQuery) is classified as a type
// reference by scope.Build when JSDoc pruning is enabled, so we resolve it in
// value space explicitly to match @typescript-eslint/scope-manager.
func isImplicitArgumentsRef(mgr *scope.Manager, ref *scope.Reference) bool {
	owner := enclosingNonArrowFunctionScope(ref.From)
	if owner == nil {
		return false
	}
	// References inside a non-arrow function's own header (parameter defaults,
	// parameter/return type annotations) precede its body and cannot be
	// refactored to rest parameters (rest bindings are in TDZ in defaults);
	// ESLint does not report them as references to the function's own
	// `arguments`.
	if ref.Identifier.Pos() < owner.Block.Body().Pos() {
		return false
	}
	if ref.IsImplicitBinding() {
		return true
	}
	if ast.IsPartOfTypeQuery(ref.Identifier) {
		return mgr.ResolveValueFromScope(ref.From, ref.Identifier.Pos(), "arguments") == nil
	}
	return false
}

func enclosingNonArrowFunctionScope(s *scope.Scope) *scope.Scope {
	for current := s; current != nil; current = current.Parent {
		if current.Kind == scope.KindFunction &&
			current.Block != nil &&
			current.Block.Kind != ast.KindArrowFunction &&
			current.Block.Body() != nil {
			return current
		}
	}
	return nil
}

// isNonComputedMemberAccess checks if the node is the object of a property
// access (e.g., arguments.length, (arguments).length). ESLint allows this pattern.
func isNonComputedMemberAccess(node *ast.Node) bool {
	expr := utils.OutermostParenthesizedExpression(node)
	if expr == nil || expr.Parent == nil {
		return false
	}
	if expr.Parent.Kind == ast.KindPropertyAccessExpression {
		return expr.Parent.AsPropertyAccessExpression().Expression == expr
	}
	return false
}
