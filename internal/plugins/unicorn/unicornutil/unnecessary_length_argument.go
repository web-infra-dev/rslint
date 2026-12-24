// Ported from eslint-plugin-unicorn v75.0.0; see LICENSE.
package unicornutil

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

type unnecessaryLengthReferenceIndexKey struct{ hasTypeChecker bool }
type unnecessaryLengthGlobalObjectWritesKey struct{ hasTypeChecker bool }

var unnecessaryLengthGlobalObjectNameList = []string{
	"global",
	"globalThis",
	"self",
	"window",
}

var unnecessaryLengthGlobalObjectNames = map[string]bool{
	"global":     true,
	"globalThis": true,
	"self":       true,
	"window":     true,
}

// ReportUnnecessaryLengthArgument checks the second argument of an already
// matched two-argument slice/splice call. Callers own receiver restrictions.
func ReportUnnecessaryLengthArgument(ctx rule.RuleContext, call DotMethodCall, messageID, argumentName string) {
	raw := call.Call.Arguments()[1]
	argument := utils.ESTreeRuntimeExpression(raw)
	object := utils.ESTreeRuntimeExpression(call.Object)
	description, isLength := lengthOrInfinityDescription(ctx, call, argument, object)
	if description == "" {
		return
	}
	if isLength &&
		(!isRepeatableReference(ctx, object) || !isSideEffectFreeArgument(call.Call.Arguments()[0])) {
		return
	}
	message := rule.RuleMessage{Id: messageID, Description: "Passing `" + description + "` as the `" + argumentName + "` argument is unnecessary.", Data: map[string]string{"description": description, "argumentName": argumentName}}
	ctx.ReportNodeWithDeferredFixes(argument, message, func() []rule.RuleFix {
		// Preserve comments before the separator and any existing trailing comma.
		comma, ok := utils.TokenBeforePosition(ctx.SourceFile, utils.TrimNodeTextRange(ctx.SourceFile, raw).Pos())
		if !ok || comma.Kind != ast.KindCommaToken {
			return nil
		}
		return []rule.RuleFix{rule.RuleFixRemoveRange(core.NewTextRange(comma.Start, raw.End()))}
	})
}
func lengthOrInfinityDescription(ctx rule.RuleContext, call DotMethodCall, argument, object *ast.Node) (string, bool) {
	allowLaterWrite := isRepeatableReference(ctx, object) &&
		isSideEffectFreeArgument(call.Call.Arguments()[0]) &&
		!isDeferredExecution(call.Call)
	if ast.IsIdentifier(argument) && argument.Text() == "Infinity" &&
		isPristineGlobalReference(ctx, argument, "Infinity", allowLaterWrite) {
		return "Infinity", false
	}
	member := dotPropertyAccess(argument)
	if member == nil {
		return "", false
	}
	receiver := utils.ESTreeRuntimeExpression(member.Expression)
	if member.Name().Text() == "POSITIVE_INFINITY" && !ast.IsOptionalChain(argument) &&
		ast.IsIdentifier(receiver) && receiver.Text() == "Number" &&
		isPristineGlobalReference(ctx, receiver, "Number", allowLaterWrite) {
		return "Number.POSITIVE_INFINITY", false
	}
	if member.Name().Text() != "length" || !sameStaticReference(ctx, object, receiver) {
		return "", false
	}
	name := "…"
	if ast.IsIdentifier(object) {
		name = object.Text()
	}
	if ast.IsOptionalChain(argument) {
		return name + "?.length", true
	}
	return name + ".length", true
}

func dotPropertyAccess(node *ast.Node) *ast.PropertyAccessExpression {
	if node == nil || !ast.IsPropertyAccessExpression(node) {
		return nil
	}
	member := node.AsPropertyAccessExpression()
	if member == nil || member.Name() == nil || !ast.IsIdentifier(member.Name()) {
		return nil
	}
	return member
}

func isDeferredExecution(node *ast.Node) bool {
	for child, parent := node, node.Parent; parent != nil; child, parent = parent, parent.Parent {
		if ast.IsFunctionLike(parent) || ast.IsIterationStatement(parent, false) {
			return true
		}
		if parent.Kind == ast.KindPropertyDeclaration && !ast.HasStaticModifier(parent) &&
			child == parent.Initializer() {
			return true
		}
	}
	return false
}

func isInsideFunction(node *ast.Node) bool {
	for parent := node.Parent; parent != nil; parent = parent.Parent {
		if ast.IsFunctionLike(parent) {
			return true
		}
	}
	return false
}

func isPristineGlobalReference(ctx rule.RuleContext, node *ast.Node, name string, allowLaterWrite bool) bool {
	if node == nil || node.Flags&ast.NodeFlagsInWithStatement != 0 ||
		ctx.Refs == nil || !ctx.Globals.Access(name).IsDeclared() ||
		!ctx.Refs.IsGlobalReference(node) {
		return false
	}
	index := rule.CachedByFile(ctx, unnecessaryLengthReferenceIndexKey{hasTypeChecker: ctx.TypeChecker != nil}, func() *utils.ReferenceIndex {
		return utils.NewReferenceIndex(ctx.SourceFile, ctx.TypeChecker)
	})
	pristine := true
	index.ForEachReferenceByName(name, nil, func(reference *ast.Node) bool {
		if ctx.Refs.IsGlobalReference(reference) && utils.IsWriteReference(reference) &&
			(!allowLaterWrite || reference.Pos() < node.Pos() || isInsideFunction(reference)) {
			pristine = false
			return true
		}
		return false
	})
	return pristine && !hasGlobalObjectPropertyWrite(ctx, name, node.Pos(), allowLaterWrite)
}

type globalObjectPropertyWrites struct {
	byName        map[string]int
	hasUnresolved bool
	firstUnknown  int
}

func hasGlobalObjectPropertyWrite(ctx rule.RuleContext, name string, before int, allowLaterWrite bool) bool {
	firstWrites := rule.CachedByFile(ctx, unnecessaryLengthGlobalObjectWritesKey{hasTypeChecker: ctx.TypeChecker != nil}, func() globalObjectPropertyWrites {
		var writes globalObjectPropertyWrites
		if !utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, unnecessaryLengthGlobalObjectNameList...) {
			return writes
		}
		evaluator := rulectx.For(ctx)
		var visit func(*ast.Node)
		visit = func(node *ast.Node) {
			if ast.IsAccessExpression(node) && isGlobalObjectPropertyWrite(ctx, node) {
				pos := node.Pos()
				if isInsideFunction(node) {
					pos = -1
				}
				if property, ok := evaluator.EvalAccessExpressionName(node); ok {
					if writes.byName == nil {
						writes.byName = map[string]int{}
					}
					if previous, exists := writes.byName[property]; !exists || pos < previous {
						writes.byName[property] = pos
					}
				} else if !writes.hasUnresolved || pos < writes.firstUnknown {
					// A dynamic or non-resolvable global-object write (e.g.
					// `globalThis[key] = ...` or `globalThis[String("Number")] = ...`
					// with `String:off`) may overwrite any global property.
					writes.hasUnresolved = true
					writes.firstUnknown = pos
				}
			}
			node.ForEachChild(func(child *ast.Node) bool {
				visit(child)
				return false
			})
		}
		visit(ctx.SourceFile.AsNode())
		return writes
	})
	if firstWrites.hasUnresolved && (!allowLaterWrite || firstWrites.firstUnknown < before) {
		return true
	}
	position, ok := firstWrites.byName[name]
	if !ok {
		return false
	}
	return !allowLaterWrite || position < before
}

func isGlobalObjectPropertyWrite(ctx rule.RuleContext, node *ast.Node) bool {
	if !utils.IsWriteReference(node) {
		parent := node.Parent
		if parent == nil || parent.Kind != ast.KindDeleteExpression ||
			parent.AsDeleteExpression().Expression != node {
			return false
		}
	}
	root := utils.SkipAssertionsAndParens(utils.AccessExpressionObject(node))
	if !ast.IsIdentifier(root) || !unnecessaryLengthGlobalObjectNames[root.Text()] ||
		ctx.Refs == nil || !ctx.Globals.Access(root.Text()).IsDeclared() {
		return false
	}
	return ctx.Refs.IsGlobalReference(root)
}

func sameStaticReference(ctx rule.RuleContext, left, right *ast.Node) bool {
	left = utils.SkipAssertionsAndParens(left)
	right = utils.SkipAssertionsAndParens(right)
	if left == nil || right == nil {
		return left == right
	}
	if ast.IsAccessExpression(left) && ast.IsAccessExpression(right) {
		evaluator := rulectx.For(ctx)
		leftName, leftOK := evaluator.EvalAccessExpressionName(left)
		rightName, rightOK := evaluator.EvalAccessExpressionName(right)
		if !leftOK || !rightOK || leftName != rightName {
			return false
		}
		return sameStaticReference(
			ctx,
			utils.AccessExpressionObject(left),
			utils.AccessExpressionObject(right),
		)
	}
	return utils.IsSameReference(left, right, false)
}

func isRepeatableReference(ctx rule.RuleContext, node *ast.Node) bool {
	node = utils.SkipAssertionsAndParens(node)
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindIdentifier:
		return node.Flags&ast.NodeFlagsInWithStatement == 0
	case ast.KindThisKeyword:
		return true
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		// Without type information we cannot distinguish a data property from a
		// getter. Re-evaluating a member chain can therefore change which object
		// receives the splice, so only checker-backed member paths are repeatable.
		if ctx.TypeChecker == nil || AccessHasGetter(ctx.TypeChecker, node) {
			return false
		}
		return isRepeatableReference(ctx, utils.AccessExpressionObject(node))
	default:
		return false
	}
}

func isSideEffectFreeArgument(node *ast.Node) bool {
	node = utils.SkipAssertionsAndParens(node)
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindIdentifier:
		return node.Flags&ast.NodeFlagsInWithStatement == 0
	case ast.KindThisKeyword, ast.KindRegularExpressionLiteral:
		return true
	}
	return isSideEffectFreePrimitive(node)
}

// isSideEffectFreePrimitive reports whether node evaluates without side effects
// to a primitive value, so coercive unary operators (+, -, ~) cannot invoke
// valueOf/toString on an object operand.
func isSideEffectFreePrimitive(node *ast.Node) bool {
	node = utils.SkipAssertionsAndParens(node)
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindStringLiteral, ast.KindNumericLiteral, ast.KindBigIntLiteral,
		ast.KindNoSubstitutionTemplateLiteral,
		ast.KindNullKeyword, ast.KindTrueKeyword, ast.KindFalseKeyword:
		return true
	case ast.KindPrefixUnaryExpression:
		prefix := node.AsPrefixUnaryExpression()
		switch prefix.Operator {
		case ast.KindExclamationToken:
			return isSideEffectFreeArgument(prefix.Operand)
		case ast.KindPlusToken, ast.KindMinusToken, ast.KindTildeToken:
			return isSideEffectFreePrimitive(prefix.Operand)
		}
	case ast.KindTypeOfExpression, ast.KindVoidExpression:
		return isSideEffectFreeArgument(node.Expression())
	}
	return false
}
