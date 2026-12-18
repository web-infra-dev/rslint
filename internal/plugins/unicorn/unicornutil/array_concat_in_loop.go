package unicornutil

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	scopeAnalysis "github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

// MatchArrayConcatInLoop matches `result = result.concat(...)` inside a loop
// where `result` is a single `let`/`var` local binding initialized to `[]`
// outside the loop body. Both `unicorn/no-array-concat-in-loop` and
// `unicorn/prefer-spread` share this predicate.
func MatchArrayConcatInLoop(ctx rule.RuleContext, assignment *ast.Node) (DotMethodCall, bool) {
	if assignment == nil || assignment.Kind != ast.KindBinaryExpression {
		return DotMethodCall{}, false
	}
	binary := assignment.AsBinaryExpression()
	if binary == nil || binary.OperatorToken == nil ||
		binary.OperatorToken.Kind != ast.KindEqualsToken {
		return DotMethodCall{}, false
	}

	// ESTree splits `a = b` into `AssignmentExpression` and, inside a
	// destructuring pattern, `AssignmentPattern`; upstream only visits the
	// former. TypeScript parses both as an equals `BinaryExpression`, so skip
	// any equals expression that is itself an assignment target.
	if assignment.Parent == nil || ast.IsAssignmentTarget(assignment) {
		return DotMethodCall{}, false
	}

	left := ast.SkipParentheses(binary.Left)
	if left == nil || !ast.IsIdentifier(left) {
		return DotMethodCall{}, false
	}

	right := utils.SkipAssertionsAndParens(binary.Right)
	minimumArguments := 1
	call, ok := MatchDotMethodCall(right, DotMethodCallOptions{
		Method:           "concat",
		MinimumArguments: &minimumArguments,
	})
	if !ok {
		return DotMethodCall{}, false
	}

	receiver := utils.SkipAssertionsAndParens(call.Object)
	if receiver == nil || !ast.IsIdentifier(receiver) || ctx.Refs == nil {
		return DotMethodCall{}, false
	}
	// Two differently spelled identifiers cannot denote one lexical variable.
	// Reject them before constructing the scope model for this file.
	if left.Text() != receiver.Text() {
		return DotMethodCall{}, false
	}

	loop := nearestLoop(assignment)
	if loop == nil || ctx.SourceFile == nil {
		return DotMethodCall{}, false
	}

	manager := scopeAnalysis.Declarations(ctx)
	variable := findScopeVariable(manager, left)
	if !variable.sameBinding(findScopeVariable(manager, receiver)) ||
		isGlobalScopeVariable(ctx, variable) {
		return DotMethodCall{}, false
	}

	declaration := mutableEmptyArrayDeclaration(variable)
	if declaration == nil || nodeInside(declaration, loopBody(loop)) {
		return DotMethodCall{}, false
	}

	return call, true
}

// IsArrayConcatInLoopCall reports whether callExpression is the `.concat(...)`
// call of a `result = result.concat(...)` loop accumulation pattern.
func IsArrayConcatInLoopCall(ctx rule.RuleContext, callExpression *ast.Node) bool {
	if callExpression == nil {
		return false
	}
	child := utils.OutermostTransparentExpression(callExpression)
	parent := child.Parent
	if parent == nil || parent.Kind != ast.KindBinaryExpression {
		return false
	}
	binary := parent.AsBinaryExpression()
	if binary == nil || binary.OperatorToken == nil ||
		binary.OperatorToken.Kind != ast.KindEqualsToken || binary.Right != child {
		return false
	}
	matched, ok := MatchArrayConcatInLoop(ctx, parent)
	return ok && matched.Call == callExpression
}

// IsRuntimeFunctionBoundary reports whether function is a runtime function
// body boundary around node (excluding computed keys and decorators on class
// or object methods, which evaluate in the enclosing scope).
func IsRuntimeFunctionBoundary(node *ast.Node, function *ast.Node) bool {
	if function == nil || function.Body() == nil {
		return false
	}

	switch function.Kind {
	case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction:
		return true
	case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
		if nodeInside(node, function.Name()) {
			return false
		}
		for current := node.Parent; current != nil && current != function; current = current.Parent {
			if current.Kind == ast.KindDecorator && current.Parent == function {
				return false
			}
		}
		return true
	default:
		return false
	}
}

type scopeVariable struct {
	scope       *scope.Scope
	name        string
	definitions []*scope.Variable
	found       bool
}

func (variable scopeVariable) sameBinding(other scopeVariable) bool {
	return variable.found && other.found && variable.scope == other.scope && variable.name == other.name
}

func findScopeVariable(manager *scope.Manager, identifier *ast.Node) scopeVariable {
	if manager == nil || identifier == nil || identifier.Kind != ast.KindIdentifier {
		return scopeVariable{}
	}
	name := identifier.Text()
	for current := manager.Acquire(identifier); current != nil; current = current.Parent {
		definitions := current.Declarations(name)
		if hasAuthoredDefinition(definitions) {
			return scopeVariable{scope: current, name: name, definitions: definitions, found: true}
		}
		// eslint-scope creates an `arguments` variable with no definitions in
		// every non-arrow runtime function. An authored declaration of the
		// same name joins that variable and was handled above.
		if name == "arguments" && current.Kind == scope.KindFunction &&
			hasImplicitArguments(current.Block) {
			return scopeVariable{scope: current, name: name, found: true}
		}
	}
	return scopeVariable{}
}

func hasImplicitArguments(block *ast.Node) bool {
	if block == nil {
		return false
	}
	switch block.Kind {
	case ast.KindFunctionDeclaration, ast.KindFunctionExpression,
		ast.KindMethodDeclaration, ast.KindGetAccessor,
		ast.KindSetAccessor, ast.KindConstructor:
		return true
	default:
		return false
	}
}

func hasAuthoredDefinition(definitions []*scope.Variable) bool {
	for _, definition := range definitions {
		if definition != nil && definition.DefNode != nil &&
			!utils.IsJSDocSyntaxNode(definition.DefNode) {
			return true
		}
	}
	return false
}

func isGlobalScopeVariable(ctx rule.RuleContext, variable scopeVariable) bool {
	return variable.found && variable.scope != nil &&
		variable.scope.Kind == scope.KindGlobal && !ctx.Refs.HasNonGlobalProgramScope()
}

func mutableEmptyArrayDeclaration(variable scopeVariable) *ast.Node {
	var definition *scope.Variable
	for _, candidate := range variable.definitions {
		if candidate == nil || utils.IsJSDocSyntaxNode(candidate.DefNode) {
			continue
		}
		if definition != nil {
			return nil
		}
		definition = candidate
	}
	if definition == nil || definition.Kind != scope.DefVariable {
		return nil
	}

	declarationNode := definition.DefNode
	if declarationNode == nil || declarationNode.Kind != ast.KindVariableDeclaration {
		return nil
	}
	declaration := declarationNode.AsVariableDeclaration()
	if declaration == nil || declaration.Name() == nil ||
		!ast.IsIdentifier(declaration.Name()) || declaration.Initializer == nil {
		return nil
	}

	declarationList := declarationNode.Parent
	if declarationList == nil || declarationList.Kind != ast.KindVariableDeclarationList {
		return nil
	}
	kind := utils.GetVarDeclListKind(declarationList)
	if kind != "let" && kind != "var" {
		return nil
	}

	initializer := utils.SkipAssertionsAndParens(declaration.Initializer)
	if initializer == nil || !ast.IsEmptyArrayLiteral(initializer) {
		return nil
	}
	return declarationNode
}

func nearestLoop(node *ast.Node) *ast.Node {
	for ancestor := node.Parent; ancestor != nil; ancestor = ancestor.Parent {
		if IsRuntimeFunctionBoundary(node, ancestor) {
			return nil
		}
		if ast.IsIterationStatement(ancestor, false) {
			return ancestor
		}
	}
	return nil
}

func loopBody(loop *ast.Node) *ast.Node {
	if loop == nil {
		return nil
	}
	switch loop.Kind {
	case ast.KindForStatement:
		return loop.AsForStatement().Statement
	case ast.KindForInStatement, ast.KindForOfStatement:
		return loop.AsForInOrOfStatement().Statement
	case ast.KindWhileStatement:
		return loop.AsWhileStatement().Statement
	case ast.KindDoStatement:
		return loop.AsDoStatement().Statement
	default:
		return nil
	}
}

func nodeInside(node *ast.Node, ancestor *ast.Node) bool {
	return node != nil && ancestor != nil &&
		node.Pos() >= ancestor.Pos() && node.End() <= ancestor.End()
}
