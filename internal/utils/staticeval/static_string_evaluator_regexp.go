package staticeval

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/regexputil"
)

// EvalRegExp returns the pattern and flags of a statically known regular
// expression. Constructor arguments must be safe primitive values; folding
// must never assume that an object's coercion has no side effects.
func (staticEvaluator *StaticStringEvaluator) EvalRegExp(node *ast.Node) (pattern, flags string, known bool) {
	return staticEvaluator.evalRegExp(node, make(map[*ast.Node]bool), false)
}

// EvalControlFlowRegExp is EvalRegExp under control-flow safety semantics:
// constructor arguments and followed bindings reject `let`/`var` bindings and
// forward declarations in addition to side effects and mutable member reads.
func (staticEvaluator *StaticStringEvaluator) EvalControlFlowRegExp(node *ast.Node) (pattern, flags string, known bool) {
	return staticEvaluator.evalRegExp(node, make(map[*ast.Node]bool), true)
}

func (staticEvaluator *StaticStringEvaluator) evalRegExp(node *ast.Node, visiting map[*ast.Node]bool, controlFlow bool) (string, string, bool) {
	if staticEvaluator == nil || node == nil || visiting[node] {
		return "", "", false
	}
	visiting[node] = true
	defer delete(visiting, node)
	node = utils.SkipAssertionsAndParens(node)
	evalArg := staticEvaluator.EvalValueIfNoSideEffects
	if controlFlow {
		evalArg = staticEvaluator.EvalControlFlowValue
	}
	if value, ok := evalArg(node); ok {
		if literal, ok := value.(*staticRegExpNode); ok {
			pattern, flags := utils.ExtractRegexPatternAndFlags((*ast.Node)(literal).Text())
			if !regexputil.IsValidRegexFlags(flags) {
				return "", "", false
			}
			return pattern, flags, true
		}
	}
	if ast.IsIdentifier(node) {
		initializer, symbol, ok := staticEvaluator.resolveIdentifierInitializer(node)
		if ok && !staticEvaluator.hasPropertyMutation(symbol) {
			if controlFlow {
				decl := symbol.Declarations()[0]
				if utils.GetVarDeclListKind(decl.Parent) != "const" ||
					isMutableNamespaceDeclaration(decl) ||
					ast.GetSourceFileOfNode(decl) != ast.GetSourceFileOfNode(node) ||
					decl.End() > node.Pos() {
					return "", "", false
				}
			}
			return staticEvaluator.evalRegExp(initializer, visiting, controlFlow)
		}
		return "", "", false
	}
	if node.Kind != ast.KindNewExpression || !staticEvaluator.isBuiltinIdentifier(utils.ESTreeCallCallee(node.Expression()), "RegExp") {
		return "", "", false
	}
	if controlFlow && staticEvaluator.typeChecker == nil && staticEvaluator.sourceFile != nil &&
		ast.IsGlobalSourceFile(staticEvaluator.sourceFile.AsNode()) &&
		ast.FindAncestorKind(node, ast.KindModuleDeclaration) != nil {
		// Without a type checker, a cross-file merged global namespace may
		// shadow `RegExp` or `undefined` inside this namespace block.
		return "", "", false
	}
	args := node.Arguments()
	values := make([]any, len(args))
	for index, arg := range args {
		if arg.Kind == ast.KindSpreadElement || staticEvaluator.HasSideEffect(arg, false) {
			return "", "", false
		}
		value, ok := evalArg(arg)
		_, regex := value.(*staticRegExpNode)
		if !ok || (staticValueIsAggregate(value) && !regex) {
			return "", "", false
		}
		values[index] = value
	}
	pattern, flags := "", ""
	if len(values) > 0 && !staticValueUndefined(values[0]) {
		var ok bool
		if literal, regex := values[0].(*staticRegExpNode); regex {
			pattern, flags = utils.ExtractRegexPatternAndFlags((*ast.Node)(literal).Text())
		} else if pattern, ok = staticValueToString(values[0]); !ok {
			return "", "", false
		}
	}
	if len(values) > 1 && !staticValueUndefined(values[1]) {
		var ok bool
		if flags, ok = staticValueToString(values[1]); !ok {
			return "", "", false
		}
	}
	if !regexputil.IsValidRegexFlags(flags) {
		return "", "", false
	}
	if !regexputil.IsValidRegexPattern(pattern, regexputil.ParseRegexFlags(flags)) {
		return "", "", false
	}
	return pattern, flags, true
}
