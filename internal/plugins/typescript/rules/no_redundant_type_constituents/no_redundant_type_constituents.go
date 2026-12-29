package no_redundant_type_constituents

import (
	"fmt"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func buildErrorTypeOverridesMessage(typeName, container string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "errorTypeOverrides",
		Description: fmt.Sprintf("'%v' is an 'error' type that acts as 'any' and overrides all other types in this %v type.", typeName, container),
	}
}
func buildLiteralOverriddenMessage(literal, primitive string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "literalOverridden",
		Description: fmt.Sprintf("%v is overridden by %v in this union type.", literal, primitive),
	}
}
func buildOverriddenMessage(typeName, container string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "overridden",
		Description: fmt.Sprintf("'%v' is overridden by other types in this %v type.", typeName, container),
	}
}
func buildOverridesMessage(typeName, container string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "overrides",
		Description: fmt.Sprintf("'%v' overrides all other types in this %v type.", typeName, container),
	}
}
func buildPrimitiveOverriddenMessage(literal, primitive string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "primitiveOverridden",
		Description: fmt.Sprintf("%v is overridden by the %v in this intersection type.", primitive, literal),
	}
}

func isNodeInsideReturnType(node *ast.Node) bool {
	return ast.IsFunctionLike(node.Parent)
}

// Mirrors typescript-eslint `describeLiteralType`: error type with alias drives `errorTypeOverrides`; otherwise treat as plain `any`.
func errorTypeAliasName(typePart typeFlagsWithNodeOrType) (string, bool) {
	if typePart.t == nil || !utils.IsIntrinsicErrorType(typePart.t) {
		return "", false
	}
	alias := checker.Type_alias(typePart.t)
	if alias == nil {
		return "", false
	}
	sym := alias.Symbol()
	if sym == nil {
		return "", false
	}
	return sym.Name(), true
}

type typeFlagsWithNodeOrType struct {
	flags checker.TypeFlags
	// For watched flags (flags != TypeFlagsNone), either node or t is non-nil;
	// the nonWatchedTypePart sentinel leaves both nil.
	node *ast.Node
	t    *checker.Type
}

type seenUnionPart struct {
	flags    []typeFlagsWithNodeOrType
	typeNode *ast.Node
}

func (t *typeFlagsWithNodeOrType) ToString(typeChecker *checker.Checker) string {
	if t.node != nil {
		switch t.node.Kind {
		case ast.KindAnyKeyword:
			return "any"
		case ast.KindBooleanKeyword:
			return "boolean"
		case ast.KindNeverKeyword:
			return "never"
		case ast.KindNumberKeyword:
			return "number"
		case ast.KindStringKeyword:
			return "string"
		case ast.KindUnknownKeyword:
			return "unknown"
		case ast.KindLiteralType:
			literal := t.node.AsLiteralTypeNode().Literal
			switch literal.Kind {
			case ast.KindTemplateLiteralType, ast.KindNoSubstitutionTemplateLiteral:
				return "template literal type"
			case ast.KindStringLiteral:
				return fmt.Sprintf("%q", literal.Text())
			case ast.KindNumericLiteral, ast.KindBigIntLiteral:
				return literal.Text()
			case ast.KindTrueKeyword:
				return "true"
			case ast.KindFalseKeyword:
				return "false"
			}
		}
		return "literal type"
	}

	return typeChecker.TypeToString(t.t)
}

// nonWatchedTypePartSentinel represents a single non-union constituent whose
// flags are none of the bottom/top/primitive/literal flags tracked by this
// rule. Returning it as a single part (with nil multi) preserves union-length
// detection in intersection checks such as `('a' | null) & string`.
var nonWatchedTypePartSentinel = typeFlagsWithNodeOrType{flags: checker.TypeFlagsNone}

func isRestFreeTupleType(node *ast.Node) bool {
	if node == nil || node.Kind != ast.KindTupleType {
		return false
	}
	elements := node.AsTupleTypeNode().Elements
	if elements == nil {
		return true
	}
	for _, elem := range elements.Nodes {
		switch elem.Kind {
		case ast.KindRestType:
			return false
		case ast.KindNamedTupleMember:
			if elem.AsNamedTupleMember().DotDotDotToken != nil {
				return false
			}
		}
	}
	return true
}

var NoRedundantTypeConstituentsRule = rule.CreateRule(rule.Rule{
	Name:             "no-redundant-type-constituents",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		var getTypeNodeTypePartFlags func(node *ast.Node) (typeFlagsWithNodeOrType, []typeFlagsWithNodeOrType)
		getTypeNodeTypePartFlags = func(node *ast.Node) (typeFlagsWithNodeOrType, []typeFlagsWithNodeOrType) {
			node = ast.SkipParentheses(node)

			flags := checker.TypeFlagsNone
			switch node.Kind {
			case ast.KindAnyKeyword:
				flags = checker.TypeFlagsAny
			case ast.KindBigIntKeyword:
				flags = checker.TypeFlagsBigInt
			case ast.KindBooleanKeyword:
				flags = checker.TypeFlagsBoolean
			case ast.KindNeverKeyword:
				flags = checker.TypeFlagsNever
			case ast.KindNumberKeyword:
				flags = checker.TypeFlagsNumber
			case ast.KindStringKeyword:
				flags = checker.TypeFlagsString
			case ast.KindUnknownKeyword:
				flags = checker.TypeFlagsUnknown
			case ast.KindUndefinedKeyword,
				ast.KindVoidKeyword,
				ast.KindSymbolKeyword,
				ast.KindObjectKeyword,
				ast.KindTypeLiteral,
				ast.KindFunctionType,
				ast.KindConstructorType,
				ast.KindArrayType:
				return nonWatchedTypePartSentinel, nil
			case ast.KindTupleType:
				if isRestFreeTupleType(node) {
					return nonWatchedTypePartSentinel, nil
				}
			case ast.KindTypeOperator:
				op := node.AsTypeOperatorNode()
				switch op.Operator {
				case ast.KindUniqueKeyword:
					if op.Type != nil && op.Type.Kind == ast.KindSymbolKeyword {
						return nonWatchedTypePartSentinel, nil
					}
				case ast.KindReadonlyKeyword:
					if op.Type != nil && (op.Type.Kind == ast.KindArrayType || isRestFreeTupleType(op.Type)) {
						return nonWatchedTypePartSentinel, nil
					}
				}
			}

			if flags != checker.TypeFlagsNone {
				return typeFlagsWithNodeOrType{
					flags: flags,
					node:  node,
				}, nil
			}

			if ast.IsLiteralTypeNode(node) {
				switch node.AsLiteralTypeNode().Literal.Kind {
				case ast.KindBigIntLiteral:
					flags = checker.TypeFlagsBigIntLiteral
				case ast.KindTrueKeyword, ast.KindFalseKeyword:
					flags = checker.TypeFlagsBooleanLiteral
				case ast.KindNumericLiteral:
					flags = checker.TypeFlagsNumberLiteral
				case ast.KindStringLiteral:
					flags = checker.TypeFlagsStringLiteral
				case ast.KindNullKeyword:
					return nonWatchedTypePartSentinel, nil
				}

				if flags != checker.TypeFlagsNone {
					return typeFlagsWithNodeOrType{
						flags: flags,
						node:  node,
					}, nil
				}
			}

			if node.Kind == ast.KindUnionType {
				subNodes := node.AsUnionTypeNode().Types.Nodes
				result := make([]typeFlagsWithNodeOrType, 0, len(subNodes))
				for _, subArray := range subNodes {
					single, multi := getTypeNodeTypePartFlags(subArray)
					if multi == nil {
						result = append(result, single)
					} else {
						result = append(result, multi...)
					}
				}
				return typeFlagsWithNodeOrType{}, result
			}

			t := ctx.TypeChecker.GetTypeAtLocation(node)

			if t == checker.Checker_booleanType(ctx.TypeChecker) || !utils.IsUnionType(t) {
				return typeFlagsWithNodeOrType{
					flags: checker.Type_flags(t),
					t:     t,
				}, nil
			}

			typeParts := t.AsUnionType().Types()
			if len(typeParts) == 1 {
				part := typeParts[0]
				return typeFlagsWithNodeOrType{
					flags: checker.Type_flags(part),
					t:     part,
				}, nil
			}

			res := make([]typeFlagsWithNodeOrType, len(typeParts))
			for i, part := range typeParts {
				res[i] = typeFlagsWithNodeOrType{
					flags: checker.Type_flags(part),
					t:     part,
				}
			}
			return typeFlagsWithNodeOrType{}, res
		}

		checkIntersectionBottomAndTopTypes := func(typePart typeFlagsWithNodeOrType, typeNode *ast.Node) bool {
			var message rule.RuleMessage

			switch typePart.flags {
			case checker.TypeFlagsAny:
				if aliasName, ok := errorTypeAliasName(typePart); ok {
					message = buildErrorTypeOverridesMessage(aliasName, "intersection")
				} else {
					message = buildOverridesMessage("any", "intersection")
				}
			case checker.TypeFlagsNever:
				message = buildOverridesMessage(typePart.ToString(ctx.TypeChecker), "intersection")
			case checker.TypeFlagsUnknown:
				message = buildOverriddenMessage(typePart.ToString(ctx.TypeChecker), "intersection")
			default:
				return false
			}

			ctx.ReportNode(typeNode, message)
			return true
		}

		return rule.RuleListeners{
			ast.KindIntersectionType: func(node *ast.Node) {
				var seenBigIntLiteralTypes []typeFlagsWithNodeOrType
				var seenBooleanLiteralTypes []typeFlagsWithNodeOrType
				var seenNumberLiteralTypes []typeFlagsWithNodeOrType
				var seenStringLiteralTypes []typeFlagsWithNodeOrType

				var seenBigIntPrimitiveTypes []*ast.Node
				var seenBooleanPrimitiveTypes []*ast.Node
				var seenNumberPrimitiveTypes []*ast.Node
				var seenStringPrimitiveTypes []*ast.Node

				var seenUnionTypes []seenUnionPart

				var singleBuf [1]typeFlagsWithNodeOrType
				for _, typeNode := range node.AsIntersectionTypeNode().Types.Nodes {
					typeNode = ast.SkipTypeParentheses(typeNode)
					single, multi := getTypeNodeTypePartFlags(typeNode)

					// if any typeNode is TSTypeReference and typePartFlags have more than 1 element, than the referenced type is definitely a union.
					if len(multi) >= 2 {
						seenUnionTypes = append(seenUnionTypes, seenUnionPart{
							multi,
							typeNode,
						})
					}

					typePartFlags := multi
					if multi == nil {
						singleBuf[0] = single
						typePartFlags = singleBuf[:]
					}

					for _, typePart := range typePartFlags {
						if checkIntersectionBottomAndTopTypes(typePart, typeNode) {
							continue
						}

						// unions assignability check doesn't require seen*LiteralTypes, so avoid computing them
						if len(seenUnionTypes) == 0 {
							switch typePart.flags {
							case checker.TypeFlagsBigIntLiteral:
								seenBigIntLiteralTypes = append(seenBigIntLiteralTypes, typePart)
							case checker.TypeFlagsBooleanLiteral:
								seenBooleanLiteralTypes = append(seenBooleanLiteralTypes, typePart)
							case checker.TypeFlagsNumberLiteral:
								seenNumberLiteralTypes = append(seenNumberLiteralTypes, typePart)
							case checker.TypeFlagsStringLiteral, checker.TypeFlagsTemplateLiteral:
								seenStringLiteralTypes = append(seenStringLiteralTypes, typePart)
							}
						}

						switch typePart.flags {
						case checker.TypeFlagsBigInt:
							seenBigIntPrimitiveTypes = append(seenBigIntPrimitiveTypes, typeNode)
						case checker.TypeFlagsBoolean:
							seenBooleanPrimitiveTypes = append(seenBooleanPrimitiveTypes, typeNode)
						case checker.TypeFlagsNumber:
							seenNumberPrimitiveTypes = append(seenNumberPrimitiveTypes, typeNode)
						case checker.TypeFlagsString:
							seenStringPrimitiveTypes = append(seenStringPrimitiveTypes, typeNode)
						}
					}
				}

				/**
				 * @example
				 * ```ts
				 * type F = "a"|2|"b";
				 * type I = F & string;
				 * ```
				 * This function checks if all the union members of `F` are assignable to the other member of `I`. If every member is assignable, then its reported else not.
				 */
				if len(seenUnionTypes) > 0 && (len(seenBigIntPrimitiveTypes) > 0 || len(seenBooleanPrimitiveTypes) > 0 || len(seenNumberPrimitiveTypes) > 0 || len(seenStringPrimitiveTypes) > 0) {
					var typeValuesLiteral string

					for _, unionType := range seenUnionTypes {
						var primitiveName string
						for _, typeValue := range unionType.flags {
							switch {
							case typeValue.flags == checker.TypeFlagsBigIntLiteral && len(seenBigIntPrimitiveTypes) > 0:
								primitiveName = "bigint"
							case typeValue.flags == checker.TypeFlagsBooleanLiteral && len(seenBooleanPrimitiveTypes) > 0:
								primitiveName = "boolean"
							case typeValue.flags == checker.TypeFlagsNumberLiteral && len(seenNumberPrimitiveTypes) > 0:
								primitiveName = "number"
							case (typeValue.flags == checker.TypeFlagsStringLiteral || typeValue.flags == checker.TypeFlagsTemplateLiteral) && len(seenStringPrimitiveTypes) > 0:
								primitiveName = "string"
							default:
								primitiveName = ""
							}
							if len(primitiveName) == 0 {
								break
							}
						}

						if len(primitiveName) == 0 {
							continue
						}

						if len(typeValuesLiteral) == 0 {
							typeValuesLiteral = strings.Join(utils.Map(unionType.flags, func(t typeFlagsWithNodeOrType) string {
								return t.ToString(ctx.TypeChecker)
							}), " | ")
						}
						ctx.ReportNode(unionType.typeNode, buildPrimitiveOverriddenMessage(primitiveName, typeValuesLiteral))
					}
				}
				if len(seenUnionTypes) > 0 {
					return
				}

				checkLiteralTypeOverridesPrimitive := func(literalTypes []typeFlagsWithNodeOrType, primitiveTypes []*ast.Node, primitiveName string) {
					if len(literalTypes) == 0 || len(primitiveTypes) == 0 {
						return
					}
					typeValuesLiteral := strings.Join(utils.Map(literalTypes, func(t typeFlagsWithNodeOrType) string {
						return t.ToString(ctx.TypeChecker)
					}), " | ")
					for _, typeNode := range primitiveTypes {
						ctx.ReportNode(typeNode, buildPrimitiveOverriddenMessage(typeValuesLiteral, primitiveName))
					}
				}

				// For each primitive type of all the seen primitive types,
				// if there was a literal type seen that overrides it,
				// report each of the primitive type's type nodes
				checkLiteralTypeOverridesPrimitive(seenBigIntLiteralTypes, seenBigIntPrimitiveTypes, "bigint")
				checkLiteralTypeOverridesPrimitive(seenBooleanLiteralTypes, seenBooleanPrimitiveTypes, "boolean")
				checkLiteralTypeOverridesPrimitive(seenNumberLiteralTypes, seenNumberPrimitiveTypes, "number")
				checkLiteralTypeOverridesPrimitive(seenStringLiteralTypes, seenStringPrimitiveTypes, "string")
			},
			ast.KindUnionType: func(node *ast.Node) {
				seenPrimitiveTypeFlags := checker.TypeFlagsNone
				seenLiteralTypeFlags := checker.TypeFlagsNone

				checkUnionBottomAndTopTypes := func(typePart typeFlagsWithNodeOrType, typeNode *ast.Node) bool {
					var message rule.RuleMessage

					switch typePart.flags {
					case checker.TypeFlagsAny:
						if aliasName, ok := errorTypeAliasName(typePart); ok {
							message = buildErrorTypeOverridesMessage(aliasName, "union")
						} else {
							message = buildOverridesMessage("any", "union")
						}
					case checker.TypeFlagsUnknown:
						message = buildOverridesMessage(typePart.ToString(ctx.TypeChecker), "union")
					case checker.TypeFlagsNever:
						if isNodeInsideReturnType(node) {
							return false
						}
						message = buildOverriddenMessage("never", "union")
					default:
						return false
					}

					ctx.ReportNode(typeNode, message)
					return true
				}

				const watchedLiteralFlags = checker.TypeFlagsBigIntLiteral |
					checker.TypeFlagsBooleanLiteral |
					checker.TypeFlagsNumberLiteral |
					checker.TypeFlagsStringLiteral |
					checker.TypeFlagsTemplateLiteral
				const watchedPrimitiveFlags = checker.TypeFlagsBigInt |
					checker.TypeFlagsBoolean |
					checker.TypeFlagsNumber |
					checker.TypeFlagsString

				nodes := node.AsUnionTypeNode().Types.Nodes
				var singleBuf [1]typeFlagsWithNodeOrType
				for _, typeNode := range nodes {
					typeNode = ast.SkipTypeParentheses(typeNode)
					single, multi := getTypeNodeTypePartFlags(typeNode)
					typePartFlags := multi
					if multi == nil {
						singleBuf[0] = single
						typePartFlags = singleBuf[:]
					}

					for _, typePart := range typePartFlags {
						if checkUnionBottomAndTopTypes(typePart, typeNode) {
							continue
						}
						seenLiteralTypeFlags |= typePart.flags & watchedLiteralFlags
						seenPrimitiveTypeFlags |= typePart.flags & watchedPrimitiveFlags
					}
				}

				overriddenPrimitives := checker.TypeFlagsNone
				if seenPrimitiveTypeFlags&checker.TypeFlagsBigInt != 0 && seenLiteralTypeFlags&checker.TypeFlagsBigIntLiteral != 0 {
					overriddenPrimitives |= checker.TypeFlagsBigInt
				}
				if seenPrimitiveTypeFlags&checker.TypeFlagsBoolean != 0 && seenLiteralTypeFlags&checker.TypeFlagsBooleanLiteral != 0 {
					overriddenPrimitives |= checker.TypeFlagsBoolean
				}
				if seenPrimitiveTypeFlags&checker.TypeFlagsNumber != 0 && seenLiteralTypeFlags&checker.TypeFlagsNumberLiteral != 0 {
					overriddenPrimitives |= checker.TypeFlagsNumber
				}
				if seenPrimitiveTypeFlags&checker.TypeFlagsString != 0 && seenLiteralTypeFlags&(checker.TypeFlagsStringLiteral|checker.TypeFlagsTemplateLiteral) != 0 {
					overriddenPrimitives |= checker.TypeFlagsString
				}
				if overriddenPrimitives == checker.TypeFlagsNone {
					return
				}

				type overriddenTypeNode struct {
					node  *ast.Node
					flags []typeFlagsWithNodeOrType
				}

				var overriddenBigIntTypeNodes []overriddenTypeNode
				var overriddenBooleanTypeNodes []overriddenTypeNode
				var overriddenNumberTypeNodes []overriddenTypeNode
				var overriddenStringTypeNodes []overriddenTypeNode

				appendOverridden := func(entries *[]overriddenTypeNode, typeNode *ast.Node, typePart typeFlagsWithNodeOrType) {
					if n := len(*entries); n > 0 && (*entries)[n-1].node == typeNode {
						(*entries)[n-1].flags = append((*entries)[n-1].flags, typePart)
						return
					}
					*entries = append(*entries, overriddenTypeNode{
						node:  typeNode,
						flags: []typeFlagsWithNodeOrType{typePart},
					})
				}

				// For each primitive type of all the seen literal types,
				// if there was a primitive type seen that overrides it,
				// upsert the literal text and primitive type under the backing type node
				// in source order so reporting is deterministic.
				for _, typeNode := range nodes {
					typeNode = ast.SkipTypeParentheses(typeNode)
					single, multi := getTypeNodeTypePartFlags(typeNode)
					typePartFlags := multi
					if multi == nil {
						singleBuf[0] = single
						typePartFlags = singleBuf[:]
					}

					for _, typePart := range typePartFlags {
						switch typePart.flags {
						case checker.TypeFlagsBigIntLiteral:
							if overriddenPrimitives&checker.TypeFlagsBigInt != 0 {
								appendOverridden(&overriddenBigIntTypeNodes, typeNode, typePart)
							}
						case checker.TypeFlagsBooleanLiteral:
							if overriddenPrimitives&checker.TypeFlagsBoolean != 0 {
								appendOverridden(&overriddenBooleanTypeNodes, typeNode, typePart)
							}
						case checker.TypeFlagsNumberLiteral:
							if overriddenPrimitives&checker.TypeFlagsNumber != 0 {
								appendOverridden(&overriddenNumberTypeNodes, typeNode, typePart)
							}
						case checker.TypeFlagsStringLiteral, checker.TypeFlagsTemplateLiteral:
							if overriddenPrimitives&checker.TypeFlagsString != 0 {
								appendOverridden(&overriddenStringTypeNodes, typeNode, typePart)
							}
						}
					}
				}

				// For each type node that had at least one overridden literal,
				// group those literals by their primitive type,
				// then report each primitive type with all its literals

				checkOverriddenTypes := func(primitiveFlag checker.TypeFlags, overriddenNodes []overriddenTypeNode, primitiveName string) {
					if overriddenPrimitives&primitiveFlag == 0 {
						return
					}

					for _, entry := range overriddenNodes {
						ctx.ReportNode(entry.node, buildLiteralOverriddenMessage(strings.Join(utils.Map(entry.flags, func(t typeFlagsWithNodeOrType) string {
							return t.ToString(ctx.TypeChecker)
						}), " | "), primitiveName))
					}
				}

				checkOverriddenTypes(checker.TypeFlagsBigInt, overriddenBigIntTypeNodes, "bigint")
				checkOverriddenTypes(checker.TypeFlagsBoolean, overriddenBooleanTypeNodes, "boolean")
				checkOverriddenTypes(checker.TypeFlagsNumber, overriddenNumberTypeNodes, "number")
				checkOverriddenTypes(checker.TypeFlagsString, overriddenStringTypeNodes, "string")
			},
		}
	},
})
