package unicornutil

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

// PlainParameterIdentifier returns the identifier declared by a parameter
// whose ESTree shape is a plain Identifier. Type annotations are allowed;
// rest and default parameters are not.
func PlainParameterIdentifier(parameter *ast.Node) *ast.Node {
	if !ast.IsParameterDeclaration(parameter) {
		return nil
	}
	declaration := parameter.AsParameterDeclaration()
	if declaration == nil || declaration.DotDotDotToken != nil ||
		declaration.Initializer != nil {
		return nil
	}
	name := declaration.Name()
	if name == nil || !ast.IsIdentifier(name) {
		return nil
	}
	return name
}

// IsSameIdentifier reports whether two expressions are identifiers with the
// same name. Parentheses are transparent because ESTree does not preserve
// them; TypeScript assertion wrappers deliberately remain significant.
func IsSameIdentifier(left *ast.Node, right *ast.Node) bool {
	left = ast.SkipParentheses(left)
	right = ast.SkipParentheses(right)
	return left != nil && right != nil &&
		ast.IsIdentifier(left) && ast.IsIdentifier(right) &&
		left.AsIdentifier().Text == right.AsIdentifier().Text
}

// IsSameReference uses Unicorn's scope-free constant-key comparison for member
// paths. The core helper intentionally only recognizes literal property keys;
// Unicorn additionally equates e.g. object["a" + "b"] with object.ab.
// All non-member comparisons retain the shared helper's literal semantics.
func IsSameReference(left, right *ast.Node) bool {
	return isSameReference(nil, left, right, false, nil, nil)
}

// IsSameReferenceWithContext matches IsSameReference while reusing the file's
// shared rulectx.WithoutScope evaluator for compound computed keys.
func IsSameReferenceWithContext(ctx rule.RuleContext, left, right *ast.Node) bool {
	return isSameReference(&ctx, left, right, false, nil, nil)
}

// IsSameBoundReference extends IsSameReference by also checking that matching
// identifier references resolve to the same binding in ctx.Refs.
func IsSameBoundReference(ctx rule.RuleContext, left, right *ast.Node) bool {
	return isSameReference(&ctx, left, right, false, nil, func(l, r *ast.Node) bool {
		if ctx.Refs == nil {
			return l.Text() == r.Text()
		}
		leftSym := ctx.Refs.ResolveInFile(l)
		rightSym := ctx.Refs.ResolveInFile(r)
		if leftSym != nil || rightSym != nil {
			return leftSym == rightSym
		}
		return l.Text() == r.Text()
	})
}

// IsSameComparisonOperand additionally normalizes computed TypeScript keys and
// static string literals, matching Unicorn's comparison.isSame operation.
func IsSameComparisonOperand(left, right *ast.Node) bool {
	return isSameReference(nil, left, right, true, nil, nil)
}

// IsSameComparisonOperandWithContext matches IsSameComparisonOperand while
// reusing the file's shared rulectx.WithoutScope evaluator for compound keys.
func IsSameComparisonOperandWithContext(ctx rule.RuleContext, left, right *ast.Node) bool {
	return isSameReference(&ctx, left, right, true, nil, nil)
}

// IsSameComparisonOperandWithKeyEvaluator lets a rule supply its own static
// evaluation for computed keys while retaining Unicorn's reference comparison.
func IsSameComparisonOperandWithKeyEvaluator(left, right *ast.Node, evaluateKey func(*ast.Node) (string, bool)) bool {
	return isSameReference(nil, left, right, true, evaluateKey, nil)
}

func isSameReference(
	ctx *rule.RuleContext,
	left, right *ast.Node,
	comparison bool,
	evaluateKey func(*ast.Node) (string, bool),
	sameIdentifier func(*ast.Node, *ast.Node) bool,
) bool {
	left, right = utils.SkipAssertionsAndParens(left), utils.SkipAssertionsAndParens(right)
	if left == nil || right == nil {
		return false
	}
	if comparison {
		left = ast.SkipOuterExpressions(left, ast.OEKParentheses|ast.OEKAssertions|ast.OEKExpressionsWithTypeArguments)
		right = ast.SkipOuterExpressions(right, ast.OEKParentheses|ast.OEKAssertions|ast.OEKExpressionsWithTypeArguments)
		if value, ok := utils.GetStaticStringLiteralValue(left); ok {
			other, known := utils.GetStaticStringLiteralValue(right)
			return known && value == other
		}
	}
	if !ast.IsAccessExpression(left) || !ast.IsAccessExpression(right) {
		if sameIdentifier != nil && ast.IsIdentifier(left) && ast.IsIdentifier(right) {
			return sameIdentifier(left, right)
		}
		return utils.IsSameReference(left, right, true)
	}
	if !isSameReference(ctx, left.Expression(), right.Expression(), comparison, evaluateKey, sameIdentifier) {
		return false
	}
	if name, known := referencePropertyName(ctx, left, comparison, evaluateKey); known {
		other, known := referencePropertyName(ctx, right, comparison, evaluateKey)
		return known && name == other
	}
	if left.Kind != right.Kind {
		return false
	}
	_, leftKey := utils.MemberExpressionParts(left)
	_, rightKey := utils.MemberExpressionParts(right)
	return isSameReference(ctx, leftKey, rightKey, comparison, evaluateKey, sameIdentifier)
}

func referencePropertyName(ctx *rule.RuleContext, node *ast.Node, comparison bool, evaluateKey func(*ast.Node) (string, bool)) (string, bool) {
	if node.Kind == ast.KindPropertyAccessExpression {
		return utils.AccessExpressionStaticName(node)
	}
	key := utils.ESTreeRuntimeExpression(node.AsElementAccessExpression().ArgumentExpression)
	if key == nil {
		return "", false
	}
	if comparison {
		key = ast.SkipOuterExpressions(key, ast.OEKParentheses|ast.OEKAssertions|ast.OEKExpressionsWithTypeArguments)
		if key == nil {
			return "", false
		}
	} else if _, wrapped := utils.TransparentExpression(key); wrapped {
		return "", false
	}
	if evaluateKey != nil {
		return evaluateKey(key)
	}
	switch key.Kind {
	case ast.KindIdentifier:
		return "", false
	case ast.KindNumericLiteral:
		return utils.NormalizeNumericLiteral(key.AsNumericLiteral().Text), true
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindNullKeyword, ast.KindTrueKeyword, ast.KindFalseKeyword:
		return utils.GetStaticExpressionValue(key)
	}
	if ctx != nil {
		return rulectx.WithoutScope(*ctx).EvalToString(key)
	}
	return staticeval.NewStaticStringEvaluatorWithoutScope().EvalToString(key)
}

// IsGlobalReference reports whether an identifier refers to an environment
// global rather than an authored declaration in the current file.
func IsGlobalReference(ctx rule.RuleContext, identifier *ast.Node) bool {
	if identifier == nil || !ast.IsIdentifier(identifier) {
		return false
	}
	if ctx.Refs != nil {
		return ctx.Refs.IsGlobalReference(identifier)
	}
	return !utils.IsShadowed(identifier, identifier.AsIdentifier().Text)
}
