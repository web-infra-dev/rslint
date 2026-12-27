package typescriptutil

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// GlobalKindMask identifies built-in global interfaces whose augmentation
// could affect call signatures or property lookups on primitive / aggregate
// literal expressions.
type GlobalKindMask uint8

const (
	GlobalKindString GlobalKindMask = 1 << iota
	GlobalKindNumber
	GlobalKindBoolean
	GlobalKindBigInt
	GlobalKindRegExp
	GlobalKindArray
)

// SkipParensNoJSDoc unwraps ParenthesizedExpression nodes without stripping
// JSDoc type casts (`/** @type {T} */ (expr)`).
func SkipParensNoJSDoc(expr *ast.Node) *ast.Node {
	if expr == nil || expr.Kind != ast.KindParenthesizedExpression {
		return expr
	}
	return ast.SkipOuterExpressions(expr, ast.OEKParentheses|ast.OEKExcludeJSDocTypeAssertion)
}

// SyntacticGlobalKinds classifies expressions whose resulting type can only be
// a primitive, null/undefined, or (when includeAggregates is true) a non-spread
// object literal, array literal, RegExp literal, or logical/conditional/comma
// combination thereof. Returns the bitmask of global builtin interfaces whose
// augmentation could affect call signatures / member lookup, or ok=false if
// the expression cannot be classified purely syntactically.
func SyntacticGlobalKinds(expr *ast.Node, includeAggregates bool) (GlobalKindMask, bool) {
	return syntacticGlobalKinds(expr, 0, includeAggregates)
}

func syntacticGlobalKinds(expr *ast.Node, depth int, includeAggregates bool) (GlobalKindMask, bool) {
	if expr == nil || depth > 8 {
		return 0, false
	}
	expr = SkipParensNoJSDoc(expr)
	if expr == nil {
		return 0, false
	}
	switch expr.Kind {
	case ast.KindNullKeyword, ast.KindVoidExpression:
		return 0, true
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateExpression, ast.KindTypeOfExpression:
		return GlobalKindString, true
	case ast.KindNumericLiteral:
		return GlobalKindNumber, true
	case ast.KindBigIntLiteral:
		return GlobalKindBigInt, true
	case ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindDeleteExpression:
		return GlobalKindBoolean, true
	case ast.KindRegularExpressionLiteral:
		return GlobalKindRegExp, includeAggregates
	case ast.KindArrayLiteralExpression:
		return GlobalKindArray, includeAggregates
	case ast.KindObjectLiteralExpression:
		if !includeAggregates {
			return 0, false
		}
		// Non-spread object literals always produce an anonymous type with
		// empty call signatures (independent of global Object).
		for _, prop := range expr.Properties() {
			if prop.Kind == ast.KindSpreadAssignment {
				return 0, false
			}
		}
		return 0, true
	case ast.KindPrefixUnaryExpression:
		switch expr.AsPrefixUnaryExpression().Operator {
		case ast.KindExclamationToken:
			return GlobalKindBoolean, true
		case ast.KindPlusToken:
			return GlobalKindNumber, true
		case ast.KindMinusToken, ast.KindTildeToken, ast.KindPlusPlusToken, ast.KindMinusMinusToken:
			return GlobalKindNumber | GlobalKindBigInt, true
		}
		return 0, false
	case ast.KindPostfixUnaryExpression:
		return GlobalKindNumber | GlobalKindBigInt, true
	case ast.KindBinaryExpression:
		bin := expr.AsBinaryExpression()
		switch bin.OperatorToken.Kind {
		case ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken,
			ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken,
			ast.KindLessThanToken, ast.KindLessThanEqualsToken,
			ast.KindGreaterThanToken, ast.KindGreaterThanEqualsToken,
			ast.KindInstanceOfKeyword, ast.KindInKeyword:
			return GlobalKindBoolean, true
		case ast.KindMinusToken, ast.KindAsteriskToken, ast.KindAsteriskAsteriskToken,
			ast.KindSlashToken, ast.KindPercentToken,
			ast.KindLessThanLessThanToken, ast.KindGreaterThanGreaterThanToken,
			ast.KindGreaterThanGreaterThanGreaterThanToken,
			ast.KindAmpersandToken, ast.KindBarToken, ast.KindCaretToken,
			ast.KindMinusEqualsToken, ast.KindAsteriskEqualsToken, ast.KindAsteriskAsteriskEqualsToken,
			ast.KindSlashEqualsToken, ast.KindPercentEqualsToken,
			ast.KindLessThanLessThanEqualsToken, ast.KindGreaterThanGreaterThanEqualsToken,
			ast.KindGreaterThanGreaterThanGreaterThanEqualsToken,
			ast.KindAmpersandEqualsToken, ast.KindBarEqualsToken, ast.KindCaretEqualsToken:
			return GlobalKindNumber | GlobalKindBigInt, true
		case ast.KindPlusToken, ast.KindPlusEqualsToken:
			return GlobalKindNumber | GlobalKindBigInt | GlobalKindString, true
		case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken, ast.KindQuestionQuestionToken:
			if !includeAggregates {
				return 0, false
			}
			lk, lok := syntacticGlobalKinds(bin.Left, depth+1, true)
			if !lok {
				return 0, false
			}
			rk, rok := syntacticGlobalKinds(bin.Right, depth+1, true)
			return lk | rk, rok
		case ast.KindCommaToken:
			if !includeAggregates {
				return 0, false
			}
			return syntacticGlobalKinds(bin.Right, depth+1, true)
		}
		return 0, false
	case ast.KindConditionalExpression:
		if !includeAggregates {
			return 0, false
		}
		cond := expr.AsConditionalExpression()
		tk, tok := syntacticGlobalKinds(cond.WhenTrue, depth+1, true)
		if !tok {
			return 0, false
		}
		fk, fok := syntacticGlobalKinds(cond.WhenFalse, depth+1, true)
		return tk | fk, fok
	}
	return 0, false
}

// GlobalApparentType returns the apparent builtin interface type for a single
// GlobalKindMask bit (other than GlobalKindArray, which requires inspecting
// Array and ReadonlyArray symbols).
func GlobalApparentType(tc *checker.Checker, kind GlobalKindMask) *checker.Type {
	switch kind {
	case GlobalKindString:
		return tc.GetApparentType(tc.GetStringType())
	case GlobalKindNumber:
		return tc.GetApparentType(tc.GetNumberType())
	case GlobalKindBoolean:
		return tc.GetApparentType(tc.GetBooleanType())
	case GlobalKindBigInt:
		return tc.GetApparentType(tc.GetBigIntType())
	case GlobalKindRegExp:
		return checker.Checker_globalRegExpType(tc)
	}
	return nil
}

// NonCallableChecker lazily probes whether global builtin interfaces have been
// augmented with call signatures in the active program, allowing callers to
// soundly skip type queries for syntactically non-callable expressions. The
// zero value is ready to use within a single file / program check.
type NonCallableChecker struct {
	callableProbed GlobalKindMask
	callableResult GlobalKindMask
}

// IsGlobalCallable reports whether the global interface for a single
// GlobalKindMask bit has any call signatures in tc's program.
func (c *NonCallableChecker) IsGlobalCallable(tc *checker.Checker, kind GlobalKindMask) bool {
	if c.callableProbed&kind != 0 {
		return c.callableResult&kind != 0
	}
	c.callableProbed |= kind
	var callable bool
	if kind == GlobalKindArray {
		for _, name := range [2]string{"Array", "ReadonlyArray"} {
			sym := tc.GetGlobalSymbol(name, ast.SymbolFlagsType, nil)
			if sym != nil && sym.Flags()&(ast.SymbolFlagsClass|ast.SymbolFlagsInterface) != 0 {
				t := tc.GetDeclaredTypeOfSymbol(sym)
				if t != nil && len(utils.GetCallSignatures(tc, t)) != 0 {
					callable = true
					break
				}
			}
		}
	} else if t := GlobalApparentType(tc, kind); t != nil {
		callable = len(utils.GetCallSignatures(tc, t)) != 0
	}
	if callable {
		c.callableResult |= kind
	}
	return callable
}

// IsGuaranteedNonCallable reports whether expr's apparent type is provably free
// of call signatures, accounting for possible global interface augmentation
// (e.g. `declare global { interface Number { (): number } }`).
func (c *NonCallableChecker) IsGuaranteedNonCallable(tc *checker.Checker, expr *ast.Node) bool {
	kinds, ok := SyntacticGlobalKinds(expr, true)
	if !ok {
		return false
	}
	if kinds == 0 {
		return true
	}
	if c.callableProbed&kinds == kinds {
		return c.callableResult&kinds == 0
	}
	for bit := GlobalKindMask(1); kinds != 0; bit <<= 1 {
		if kinds&bit != 0 {
			kinds &^= bit
			if c.IsGlobalCallable(tc, bit) {
				return false
			}
		}
	}
	return true
}

// UnannotatedFunctionHasNoContextualReturn reports whether fn is a TypeScript
// function-like declaration that never receives a contextual return type when
// it lacks an explicit return type annotation (function declarations, setters,
// and non-object-literal method declarations).
func UnannotatedFunctionHasNoContextualReturn(fn *ast.Node) bool {
	if fn == nil || fn.Type() != nil || ast.IsInJSFile(fn) {
		return false
	}
	switch fn.Kind {
	case ast.KindFunctionDeclaration, ast.KindSetAccessor:
		return true
	case ast.KindMethodDeclaration:
		return fn.Parent != nil && !ast.IsObjectLiteralExpression(fn.Parent)
	}
	return false
}
