package no_unsafe_argument

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func buildUnsafeArgumentMessage(sender string, receiver string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unsafeArgument",
		Description: "Unsafe argument of type " + sender + " assigned to a parameter of type " + receiver + ".",
	}
}
func buildUnsafeArraySpreadMessage(sender string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unsafeArraySpread",
		Description: "Unsafe spread of an " + sender + " array type.",
	}
}
func buildUnsafeSpreadMessage(sender string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unsafeSpread",
		Description: "Unsafe spread of an " + sender + " type.",
	}
}
func buildUnsafeTupleSpreadMessage(sender string, receiver string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unsafeTupleSpread",
		Description: "Unsafe spread of a tuple type. The argument is " + sender + " and is assigned to a parameter of type " + receiver + ".",
	}
}

type restTypeKind uint32

const (
	restTypeKindArray restTypeKind = iota
	restTypeKindTuple
	restTypeKindOther
)

type restType struct {
	Kind          restTypeKind
	Type          *checker.Type
	TypeArguments []*checker.Type
}

func newFunctionSignature(
	typeChecker *checker.Checker,
	node *ast.Node,
) (functionSignature, bool) {
	signature := checker.Checker_getResolvedSignature(typeChecker, node, nil, checker.CheckModeNormal)
	if signature == nil {
		return functionSignature{}, false
	}

	parameters := checker.Signature_parameters(signature)
	restIndex := -1
	for i, param := range parameters {
		decl := param.ValueDeclaration()
		if decl == nil && len(param.Declarations()) != 0 {
			decl = param.Declarations()[0]
		}
		if decl != nil && utils.IsRestParameterDeclaration(decl) {
			restIndex = i
			break
		}
	}

	return functionSignature{
		parameters: parameters,
		restIndex:  restIndex,
	}, true
}

type functionSignature struct {
	parameters   []*ast.Symbol
	restIndex    int
	restType     restType
	restResolved bool
}

func (s *functionSignature) resolveRestType(typeChecker *checker.Checker, node *ast.Node) {
	if s.restResolved {
		return
	}
	s.restResolved = true

	param := s.parameters[s.restIndex]
	t := typeChecker.GetTypeOfSymbolAtLocation(param, node)
	constrainedType := checker.Checker_getBaseConstraintOfType(typeChecker, t)
	if constrainedType == nil {
		constrainedType = t
	}

	if checker.IsTupleType(constrainedType) {
		s.restType = restType{
			Kind:          restTypeKindTuple,
			TypeArguments: checker.Checker_getTypeArguments(typeChecker, constrainedType),
		}
	} else if elementType := utils.GetNumberIndexType(typeChecker, constrainedType); elementType != nil {
		s.restType = restType{
			Type: elementType,
			Kind: restTypeKindArray,
		}
	} else {
		s.restType = restType{
			Type: constrainedType,
			Kind: restTypeKindOther,
		}
	}
}

func (s *functionSignature) getParameterType(
	typeChecker *checker.Checker,
	node *ast.Node,
	index int,
	hasConsumedArguments bool,
) *checker.Type {
	regularCount := len(s.parameters)
	if s.restIndex >= 0 {
		regularCount = s.restIndex
	}

	if index >= regularCount || hasConsumedArguments {
		if s.restIndex < 0 {
			return nil
		}
		s.resolveRestType(typeChecker, node)

		switch s.restType.Kind {
		case restTypeKindTuple:
			typeArguments := s.restType.TypeArguments
			if len(typeArguments) == 0 {
				return nil
			}
			if hasConsumedArguments {
				// all types consumed by a rest - just assume it's the last type
				// there is one edge case where this is wrong, but we ignore it because
				// it's rare and really complicated to handle
				// eg: function foo(...a: [number, ...string[], number])
				return typeArguments[len(typeArguments)-1]
			}

			typeIndex := index - s.restIndex
			if typeIndex >= len(typeArguments) {
				return typeArguments[len(typeArguments)-1]
			}

			return typeArguments[typeIndex]
		case restTypeKindArray, restTypeKindOther:
			return s.restType.Type
		}
		return nil
	}

	return typeChecker.GetTypeOfSymbolAtLocation(s.parameters[index], node)
}

var NoUnsafeArgumentRule = rule.CreateRule(rule.Rule{
	Name:             "no-unsafe-argument",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		return newNoUnsafeArgumentListeners(ctx, newFunctionSignature)
	},
})

func newNoUnsafeArgumentListeners(
	ctx rule.RuleContext,
	resolveSignature func(*checker.Checker, *ast.Node) (functionSignature, bool),
) rule.RuleListeners {
	describeType := func(t *checker.Type) string {
		if utils.IsIntrinsicErrorType(t) {
			return "error typed"
		}

		return "`" + ctx.TypeChecker.TypeToString(t) + "`"
	}

	describeTypeForSpread := func(t *checker.Type) string {
		if checker.Checker_isArrayType(ctx.TypeChecker, t) {
			if typeArgs := checker.Checker_getTypeArguments(ctx.TypeChecker, t); len(typeArgs) > 0 && utils.IsIntrinsicErrorType(typeArgs[0]) {
				return "error"
			}
		}

		return describeType(t)
	}

	describeTypeForTuple := func(t *checker.Type) string {
		if utils.IsIntrinsicErrorType(t) {
			return "error typed"
		}

		return "of type `" + ctx.TypeChecker.TypeToString(t) + "`"
	}

	checkUnsafeArguments := func(
		args []*ast.Node,
		callee *ast.Expression,
		node *ast.Node,
	) {
		if len(args) == 0 {
			return
		}

		calleeChecked := false
		calleeIsAny := false
		isCalleeAny := func() bool {
			if !calleeChecked {
				// ignore any-typed calls as these are caught by no-unsafe-call
				calleeIsAny = utils.IsTypeAnyType(ctx.TypeChecker.GetTypeAtLocation(callee))
				calleeChecked = true
			}
			return calleeIsAny
		}

		var signature functionSignature
		signatureLoaded := false
		signatureOk := false

		ensureSignature := func() bool {
			if !signatureLoaded {
				signature, signatureOk = resolveSignature(ctx.TypeChecker, node)
				signatureLoaded = true
			}
			return signatureOk
		}

		argIndex := 0
		hasConsumedArguments := false
		if ast.IsTaggedTemplateExpression(node) {
			// Consumes the first parameter (TemplateStringsArray) of the function called with TaggedTemplateExpression.
			argIndex = 1
		}

		getParameterType := func(index int, consumed bool) (*checker.Type, bool) {
			if !ensureSignature() {
				return nil, false
			}
			return signature.getParameterType(ctx.TypeChecker, node, index, consumed), true
		}

		for _, argument := range args {
			switch argument.Kind {
			// spreads consume
			case ast.KindSpreadElement:
				spreadArgType := ctx.TypeChecker.GetTypeAtLocation(argument.Expression())

				// Match upstream: check any, any[] and concrete tuples only. Other
				// iterable spreads are ignored without advancing the parameter cursor.
				if utils.IsTypeAnyType(spreadArgType) {
					if isCalleeAny() || !ensureSignature() {
						return
					}
					// foo(...any)
					ctx.ReportNode(argument, buildUnsafeSpreadMessage(describeType(spreadArgType)))
				} else if utils.IsTypeAnyArrayType(spreadArgType, ctx.TypeChecker) {
					if isCalleeAny() || !ensureSignature() {
						return
					}
					// foo(...any[])

					// TODO - we could break down the spread and compare the array type against each argument
					ctx.ReportNode(argument, buildUnsafeArraySpreadMessage(describeTypeForSpread(spreadArgType)))
				} else if checker.IsTupleType(spreadArgType) {
					// foo(...[tuple1, tuple2])
					spreadTypeArguments := checker.Checker_getTypeArguments(ctx.TypeChecker, spreadArgType)
					for _, tupleType := range spreadTypeArguments {
						index := argIndex
						argIndex += 1
						if !utils.TypeReferenceMayContainAny(ctx.TypeChecker, tupleType) {
							continue
						}
						if isCalleeAny() {
							return
						}
						parameterType, ok := getParameterType(index, hasConsumedArguments)
						if !ok {
							return
						}
						if parameterType == nil || utils.IsTypeFlagSet(parameterType, checker.TypeFlagsAny|checker.TypeFlagsUnknown) {
							continue
						}
						if !utils.IsTypeAnyType(tupleType) && (!utils.IsTypeReference(parameterType) || tupleType.Target() != parameterType.Target()) {
							continue
						}
						_, _, unsafe := utils.IsUnsafeAssignment(
							tupleType,
							parameterType,
							ctx.TypeChecker,
							// we can't pass the individual tuple members in here as this will most likely be a spread variable
							// not a spread array
							nil,
						)
						if unsafe {
							ctx.ReportNode(argument, buildUnsafeTupleSpreadMessage(describeTypeForTuple(tupleType), describeType(parameterType)))
						}
					}
					if checker.TupleType_combinedFlags(spreadArgType.Target().AsTupleType())&checker.ElementFlagsVariable != 0 {
						// the last element was a rest - so all remaining defined arguments can be considered "consumed"
						// all remaining arguments should be compared against the rest type (if one exists)
						hasConsumedArguments = true
					}
				}

			default:
				index := argIndex
				argIndex += 1

				if utils.IsPureScalarExpression(argument) ||
					utils.IsContextFreeSideEffectFreeFunction(argument) ||
					utils.IsSideEffectFreeObjectLiteral(argument, false) {
					continue
				}
				reportNode := ast.SkipParentheses(argument)
				argumentType := ctx.TypeChecker.GetTypeAtLocation(reportNode)
				if !utils.TypeReferenceMayContainAny(ctx.TypeChecker, argumentType) {
					continue
				}
				if isCalleeAny() {
					return
				}
				parameterType, ok := getParameterType(index, hasConsumedArguments)
				if !ok {
					return
				}
				if parameterType == nil || utils.IsTypeFlagSet(parameterType, checker.TypeFlagsAny|checker.TypeFlagsUnknown) {
					continue
				}
				if !utils.IsTypeAnyType(argumentType) && (!utils.IsTypeReference(parameterType) || argumentType.Target() != parameterType.Target()) {
					continue
				}

				_, _, unsafe := utils.IsUnsafeAssignment(
					argumentType,
					parameterType,
					ctx.TypeChecker,
					reportNode,
				)
				if unsafe {
					ctx.ReportNode(reportNode, buildUnsafeArgumentMessage(describeType(argumentType), describeType(parameterType)))
				}
			}
		}
	}

	return rule.RuleListeners{
		ast.KindCallExpression: func(node *ast.Node) {
			if ast.IsImportCall(node) {
				return
			}
			checkUnsafeArguments(node.Arguments(), node.Expression(), node)
		},
		ast.KindNewExpression: func(node *ast.Node) {
			checkUnsafeArguments(node.Arguments(), node.Expression(), node)
		},
		ast.KindTaggedTemplateExpression: func(node *ast.Node) {
			expr := node.AsTaggedTemplateExpression()
			template := expr.Template
			if ast.IsTemplateExpression(template) {
				checkUnsafeArguments(utils.Map(template.AsTemplateExpression().TemplateSpans.Nodes, func(span *ast.Node) *ast.Node {
					return span.Expression()
				}), expr.Tag, node)
			}
		},
	}
}
