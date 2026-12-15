package staticeval

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils"
)

type staticEvaluationState struct {
	values                map[*ast.Node]staticEvalResult
	optionalShortCircuits map[*ast.Node]bool
}

func (staticEvaluator *StaticStringEvaluator) evalValue(node *ast.Node) staticEvalResult {
	node = utils.SkipAssertionsAndParens(node)
	if node == nil {
		return staticEvalResult{}
	}
	if staticEvaluator.evaluation == nil {
		state := &staticEvaluator.scratchEvaluation
		if state.values == nil {
			state.values = make(map[*ast.Node]staticEvalResult)
		}
		staticEvaluator.evaluation = state
		defer func() {
			if len(state.values) > 64 {
				state.values = nil
			} else {
				clear(state.values)
			}
			if state.optionalShortCircuits != nil {
				if len(state.optionalShortCircuits) > 64 {
					state.optionalShortCircuits = nil
				} else {
					clear(state.optionalShortCircuits)
				}
			}
			staticEvaluator.evaluation = nil
		}()
	}
	if result, found := staticEvaluator.evaluation.values[node]; found {
		return result
	}
	result := staticEvaluator.evalUncachedValue(node)
	staticEvaluator.evaluation.values[node] = result
	return result
}
