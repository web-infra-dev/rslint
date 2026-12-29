package no_loop_func

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	core "github.com/web-infra-dev/rslint/internal/rules/no_loop_func"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// checkForLoops mirrors upstream's `checkForLoops`. Unlike the rslint core
// variant, unsafe variable names are NOT deduplicated — repeated occurrences
// of the same name appear repeatedly in the message, matching ts-eslint.
func checkForLoops(s *core.RunState, node *ast.Node) {
	loopNode := s.GetContainingLoopNode(node)
	if loopNode == nil {
		return
	}

	refs := s.CollectThroughReferences(node)

	if !core.IsAsyncOrGenerator(node) && core.IsIIFE(node) {
		isFunctionExpression := node.Kind == ast.KindFunctionExpression
		name := node.Name()
		isFunctionReferenced := false
		if isFunctionExpression && name != nil {
			refName := name.Text()
			for _, r := range refs {
				if r.Name() == refName {
					isFunctionReferenced = true
					break
				}
			}
		}
		if !isFunctionReferenced {
			s.SkippedIIFEs[node] = true
			return
		}
	}

	var names []string
	for _, r := range refs {
		sym := r.Symbol()
		if sym == nil {
			continue
		}
		// Only `const` is treated as a constant binding; `using` / `await using`
		// are not, matching the ts-eslint plugin.
		if s.IsSafe(loopNode, sym, false) {
			continue
		}
		names = append(names, r.Name())
	}

	if len(names) == 0 {
		return
	}

	varNames := "'" + strings.Join(names, "', '") + "'"
	s.Ctx.ReportNode(node, core.BuildUnsafeRefsMessage(varNames))
}

// NoLoopFuncRule is @typescript-eslint/no-loop-func. It diverges from the
// rslint core no-loop-func in two intentional ways to stay 1:1 with the
// upstream ts-eslint plugin (which forks an older ESLint core):
//   - `using` / `await using` are not treated as constant bindings.
//   - Repeated unsafe variable names are not deduplicated.
var NoLoopFuncRule = rule.CreateRule(rule.Rule{
	Name:             "no-loop-func",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if ctx.TypeChecker == nil {
			return rule.RuleListeners{}
		}
		if !utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, "for", "while", "do") {
			return nil
		}
		ruleCtx := ctx
		s := core.NewRunState(ruleCtx)
		check := func(node *ast.Node) {
			checkForLoops(s, node)
		}
		return rule.RuleListeners{
			ast.KindArrowFunction:       check,
			ast.KindFunctionExpression:  check,
			ast.KindFunctionDeclaration: check,
			// tsgo splits class/object methods, getters, setters and
			// constructors out of FunctionExpression. ESLint's ESTree
			// flattens them under FunctionExpression, so we register
			// the extra kinds explicitly to match upstream's coverage.
			ast.KindMethodDeclaration: check,
			ast.KindGetAccessor:       check,
			ast.KindSetAccessor:       check,
			ast.KindConstructor:       check,
		}
	},
})
