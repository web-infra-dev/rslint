package prefer_regexp_test

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

// Mixed unions matter here: a string-or-RegExp pattern is excluded upstream,
// whereas a RegExp-or-number pattern can still receive a suggestion.
type expressionType uint8

const (
	typeUnknown expressionType = iota
	typeString
	typeRegExp
	typeOther
	typeStringOrOther
	typeRegExpOrOther
)

type expressionTypes struct {
	ctx       rule.RuleContext
	evaluator *staticeval.StaticStringEvaluator
	visiting  map[*ast.Symbol]bool
}

func (types *expressionTypes) expression(node *ast.Node) (expressionType, bool) {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil {
		return typeUnknown, false
	}
	if node.Kind == ast.KindRegularExpressionLiteral || (node.Kind == ast.KindNewExpression && ast.IsIdentifier(utils.ESTreeCallCallee(node.Expression())) && utils.ESTreeCallCallee(node.Expression()).Text() == "RegExp") {
		return typeRegExp, false
	}
	if unicornutil.IsString(types.ctx, node, types.evaluator) {
		return typeString, false
	}
	switch node.Kind {
	case ast.KindIdentifier:
		if types.ctx.Refs != nil {
			symbol := types.ctx.Refs.ResolveInFile(node)
			if symbol != nil && len(symbol.Declarations()) == 1 && !types.visiting[symbol] {
				declaration := symbol.Declarations()[0]
				if declaration.Kind == ast.KindParameter || declaration.Kind == ast.KindVariableDeclaration || declaration.Kind == ast.KindBindingElement {
					if result := annotationType(declaration.Type()); result != typeUnknown {
						return result, false
					}
				}
				if declaration.Kind == ast.KindVariableDeclaration && declaration.Parent != nil && ast.IsVariableDeclarationList(declaration.Parent) && ast.IsVarConst(declaration.Parent) && declaration.AsVariableDeclaration().Initializer != nil {
					types.visiting[symbol] = true
					defer delete(types.visiting, symbol)
					result, cyclic := types.expression(declaration.AsVariableDeclaration().Initializer)
					if !cyclic && result != typeString && result != typeRegExp {
						_, cyclic = types.checkerType(node)
					}
					return result, cyclic
				}
			}
		}
	case ast.KindAsExpression, ast.KindTypeAssertionExpression, ast.KindSatisfiesExpression:
		if result := annotationType(node.Type()); result != typeUnknown {
			return result, false
		}
		result, cyclic := types.expression(node.Expression())
		if !cyclic && result != typeString && result != typeRegExp {
			_, cyclic = types.checkerType(node)
		}
		return result, cyclic
	case ast.KindNonNullExpression:
		return types.expression(node.Expression())
	case ast.KindBinaryExpression:
		if node.AsBinaryExpression().OperatorToken.Kind == ast.KindCommaToken {
			return types.expression(node.AsBinaryExpression().Right)
		}
	case ast.KindConditionalExpression:
		conditional := node.AsConditionalExpression()
		whenTrue, trueCyclic := types.expression(conditional.WhenTrue)
		whenFalse, falseCyclic := types.expression(conditional.WhenFalse)
		return combineTypes([]expressionType{whenTrue, whenFalse}, false), trueCyclic || falseCyclic
	}
	if value, known := types.evaluator.EvalValueIfNoSideEffects(node); known {
		if _, text := value.(string); text {
			return typeString, false
		}
		if staticeval.IsPrimitiveStaticValue(value) {
			text, convertible := types.evaluator.EvalToString(node)
			if !convertible || text != "undefined" || node.Kind == ast.KindVoidExpression || (ast.IsIdentifier(node) && node.Text() == "undefined") {
				return typeOther, false
			}
		}
		if _, _, regex := types.evaluator.EvalRegExp(node); regex {
			return typeRegExp, false
		}
	} else if types.evaluator.HasNonUndefinedValueIgnoringPropertyMutations(node) {
		// A folded value behind a mutable member is evidence of an incompatible
		// receiver, never evidence that moving it is safe.
		return typeOther, false
	}
	switch node.Kind {
	case ast.KindNullKeyword, ast.KindArrayLiteralExpression, ast.KindArrowFunction, ast.KindClassExpression, ast.KindFunctionExpression, ast.KindObjectLiteralExpression:
		return typeOther, false
	}
	return types.checkerType(node)
}

func (types *expressionTypes) checkerType(node *ast.Node) (expressionType, bool) {
	// JavaScript parser services do not supply project types upstream. Authored
	// TS annotations were handled above; only TS files use the optional checker.
	if types.ctx.TypeChecker != nil && !ast.IsSourceFileJS(types.ctx.SourceFile) {
		t := types.ctx.TypeChecker.GetTypeAtLocation(node)
		if t != nil && utils.IsTypeFlagSet(t, checker.TypeFlagsStringMapping) {
			return typeString, false
		}
		return classifyCheckerType(types.ctx, t, nil)
	}
	return typeUnknown, false
}

func annotationType(node *ast.Node) expressionType {
	if node == nil || utils.IsJSDocSyntaxNode(node) {
		return typeUnknown
	}
	switch node.Kind {
	case ast.KindParenthesizedType:
		return annotationType(node.Type())
	case ast.KindStringKeyword:
		return typeString
	case ast.KindLiteralType:
		if ast.IsStringLiteralLike(node.AsLiteralTypeNode().Literal) {
			return typeString
		}
		return typeOther
	case ast.KindTypeReference:
		name := node.AsTypeReferenceNode().TypeName
		if !ast.IsIdentifier(name) {
			return typeUnknown
		}
		switch name.Text() {
		case "String":
			return typeString
		case "RegExp":
			return typeRegExp
		case "Array", "ReadonlyArray":
			return typeOther
		}
	case ast.KindUnionType, ast.KindIntersectionType:
		var parts []*ast.Node
		if node.Kind == ast.KindIntersectionType {
			parts = node.AsIntersectionTypeNode().Types.Nodes
		} else {
			parts = node.AsUnionTypeNode().Types.Nodes
		}
		classes := make([]expressionType, 0, len(parts))
		for _, part := range parts {
			classes = append(classes, annotationType(part))
		}
		return combineTypes(classes, node.Kind == ast.KindIntersectionType)
	case ast.KindBigIntKeyword, ast.KindBooleanKeyword, ast.KindNeverKeyword, ast.KindNullKeyword, ast.KindNumberKeyword, ast.KindObjectKeyword, ast.KindSymbolKeyword, ast.KindUndefinedKeyword, ast.KindVoidKeyword, ast.KindArrayType, ast.KindTypeLiteral, ast.KindTupleType, ast.KindFunctionType, ast.KindConstructorType:
		return typeOther
	}
	return typeUnknown
}

func combineTypes(types []expressionType, intersection bool) expressionType {
	hasString, hasRegExp, hasOther := false, false, false
	for _, kind := range types {
		if kind == typeUnknown {
			return typeUnknown
		}
		hasString = hasString || kind == typeString || kind == typeStringOrOther
		hasRegExp = hasRegExp || kind == typeRegExp || kind == typeRegExpOrOther
		hasOther = hasOther || kind == typeOther || kind == typeStringOrOther || kind == typeRegExpOrOther
	}
	if intersection {
		if hasRegExp {
			return typeRegExp
		}
		if hasString {
			return typeString
		}
		return typeOther
	}
	if hasString {
		if hasRegExp || hasOther {
			return typeStringOrOther
		}
		return typeString
	}
	if hasRegExp {
		if hasOther {
			return typeRegExpOrOther
		}
		return typeRegExp
	}
	return typeOther
}

func classifyCheckerType(ctx rule.RuleContext, t *checker.Type, visited map[*checker.Type]struct{}) (expressionType, bool) {
	if t == nil || utils.IsTypeAnyType(t) || utils.IsTypeUnknownType(t) || utils.IsIntrinsicErrorType(t) {
		return typeUnknown, false
	}
	if visited != nil {
		if _, seen := visited[t]; seen {
			return typeUnknown, true
		}
	}
	if utils.IsTypeParameter(t) {
		constraint := checker.Checker_getBaseConstraintOfType(ctx.TypeChecker, t)
		if constraint == nil || constraint == t {
			return typeUnknown, false
		}
		if visited == nil {
			visited = make(map[*checker.Type]struct{}, 4)
		}
		visited[t] = struct{}{}
		defer delete(visited, t)
		return classifyCheckerType(ctx, constraint, visited)
	}
	if utils.IsUnionType(t) || utils.IsIntersectionType(t) {
		parts := utils.UnionTypeParts(t)
		intersection := utils.IsIntersectionType(t)
		if intersection {
			parts = utils.IntersectionTypeParts(t)
		}
		classes := make([]expressionType, 0, len(parts))
		sawCycle := false
		for _, part := range parts {
			class, cyclic := classifyCheckerType(ctx, part, visited)
			classes = append(classes, class)
			sawCycle = sawCycle || cyclic
		}
		return combineTypes(classes, intersection), sawCycle
	}
	if utils.IsTypeFlagSet(t, checker.TypeFlagsString|checker.TypeFlagsStringLiteral) {
		return typeString, false
	}
	if name, ok := unicornutil.TypeSymbolName(t); ok && name == "RegExp" {
		return typeRegExp, false
	}
	if symbol := checker.Type_symbol(t); symbol != nil && symbol.Flags()&(ast.SymbolFlagsClass|ast.SymbolFlagsInterface) != 0 && checker.Type_objectFlags(t)&(checker.ObjectFlagsClassOrInterface|checker.ObjectFlagsReference) != 0 {
		declared := checker.Checker_getDeclaredTypeOfSymbol(ctx.TypeChecker, symbol)
		if declared != nil {
			if visited != nil {
				if _, seen := visited[declared]; seen {
					return typeUnknown, true
				}
			}
			bases := ctx.TypeChecker.GetBaseTypes(declared)
			if len(bases) > 0 {
				if visited == nil {
					visited = make(map[*checker.Type]struct{}, 4)
				}
				visited[declared] = struct{}{}
				defer delete(visited, declared)
				sawCycle := false
				for _, base := range bases {
					baseType, cyclic := classifyCheckerType(ctx, base, visited)
					if baseType == typeRegExp {
						return typeRegExp, false
					}
					sawCycle = sawCycle || cyclic
				}
				if sawCycle {
					return typeUnknown, true
				}
			}
		}
	}
	return typeOther, false
}
