package no_duplicate_type_constituents

import (
	_ "embed"
	"fmt"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed no_duplicate_type_constituents.schema.json
var schemaJSON []byte

func buildDuplicateMessage(unionOrIntersection unionOrIntersection, previous string) rule.RuleMessage {
	var msg string
	if unionOrIntersection == unionOrIntersection_Intersection {
		msg = "Intersection"
	} else {
		msg = "Union"
	}
	return rule.RuleMessage{
		Id:          "duplicate",
		Description: fmt.Sprintf("%v type constituent is duplicated with %v.", msg, previous),
	}
}
func buildUnnecessaryMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unnecessary",
		Description: "Explicit undefined is unnecessary on an optional parameter.",
	}
}

type unionOrIntersection uint8

const (
	unionOrIntersection_Union unionOrIntersection = iota
	unionOrIntersection_Intersection
)

type NoDuplicateTypeConstituentsOptions struct {
	IgnoreIntersections bool
	IgnoreUnions        bool
}

var defaultNoDuplicateTypeConstituentsOptions = NoDuplicateTypeConstituentsOptions{
	IgnoreIntersections: false,
	IgnoreUnions:        false,
}

func getOptions(ctx rule.RuleContext, options []any) NoDuplicateTypeConstituentsOptions {
	if len(options) == 0 {
		return defaultNoDuplicateTypeConstituentsOptions
	}
	return rule.CachedByOptions(ctx, options, func() NoDuplicateTypeConstituentsOptions {
		return parseOptions(options)
	})
}

func parseOptions(options []any) NoDuplicateTypeConstituentsOptions {
	opts := NoDuplicateTypeConstituentsOptions{
		IgnoreIntersections: false,
		IgnoreUnions:        false,
	}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if value, ok := optsMap["ignoreIntersections"].(bool); ok {
		opts.IgnoreIntersections = value
	}
	if value, ok := optsMap["ignoreUnions"].(bool); ok {
		opts.IgnoreUnions = value
	}
	return opts
}

func skipTypeAndExprParens(node *ast.Node) *ast.Node {
	for node != nil {
		switch node.Kind {
		case ast.KindParenthesizedType:
			node = node.AsParenthesizedTypeNode().Type
		case ast.KindParenthesizedExpression:
			node = node.AsParenthesizedExpression().Expression
		default:
			return node
		}
	}
	return nil
}

func isSameNodeList(sourceFile *ast.SourceFile, a, b *ast.NodeList) bool {
	var aNodes, bNodes []*ast.Node
	if a != nil {
		aNodes = a.Nodes
	}
	if b != nil {
		bNodes = b.Nodes
	}
	if len(aNodes) != len(bNodes) {
		return false
	}
	for i := range aNodes {
		if !isSameTypeAstNode(sourceFile, aNodes[i], bNodes[i]) {
			return false
		}
	}
	return true
}

func isSameModifierList(sourceFile *ast.SourceFile, a, b *ast.ModifierList) bool {
	var aNodes, bNodes []*ast.Node
	if a != nil {
		aNodes = a.Nodes
	}
	if b != nil {
		bNodes = b.Nodes
	}
	if len(aNodes) != len(bNodes) {
		return false
	}
	for i := range aNodes {
		if !isSameTypeAstNode(sourceFile, aNodes[i], bNodes[i]) {
			return false
		}
	}
	return true
}

// needsAstStructuralDedup reports whether node (or a nested type argument /
// element) contains an anonymous or non-interned type construct for which tsgo
// allocates distinct *checker.Type instances per AST node (e.g. `{ a: 1 }`,
// `() => void`, `{ a: 1 }[]`, `Set<{ a: 1 }>`).
//
// Primitive keywords, literal types, and resolved named TypeReferences without
// anonymous type arguments are canonicalized by tsgo's checker in O(1), so
// skipping structural AST comparison for them avoids O(N²) work on large
// unions such as 2,000-element string literal unions.
func needsAstStructuralDedup(node *ast.Node) bool {
	node = ast.SkipTypeParentheses(node)
	if node == nil {
		return false
	}

	switch node.Kind {
	case ast.KindLiteralType,
		ast.KindAnyKeyword, ast.KindUnknownKeyword, ast.KindNumberKeyword,
		ast.KindBigIntKeyword, ast.KindObjectKeyword, ast.KindBooleanKeyword,
		ast.KindStringKeyword, ast.KindSymbolKeyword, ast.KindVoidKeyword,
		ast.KindUndefinedKeyword, ast.KindNullKeyword, ast.KindNeverKeyword,
		ast.KindIntrinsicKeyword, ast.KindThisType:
		return false

	case ast.KindTypeQuery:
		q := node.AsTypeQueryNode()
		return q != nil && q.TypeArguments != nil && len(q.TypeArguments.Nodes) > 0

	case ast.KindTypeLiteral,
		ast.KindFunctionType,
		ast.KindConstructorType,
		ast.KindMappedType,
		ast.KindConditionalType,
		ast.KindIndexedAccessType,
		ast.KindTypePredicate,
		ast.KindImportType,
		ast.KindTemplateLiteralType,
		ast.KindNamedTupleMember,
		ast.KindRestType,
		ast.KindOptionalType:
		return true

	case ast.KindTypeReference:
		ref := node.AsTypeReferenceNode()
		if ref == nil || ref.TypeArguments == nil {
			return false
		}
		for _, arg := range ref.TypeArguments.Nodes {
			if needsAstStructuralDedup(arg) {
				return true
			}
		}
		return false

	case ast.KindArrayType:
		arr := node.AsArrayTypeNode()
		return arr != nil && needsAstStructuralDedup(arr.ElementType)

	case ast.KindTupleType:
		tup := node.AsTupleTypeNode()
		if tup == nil || tup.Elements == nil {
			return false
		}
		for _, el := range tup.Elements.Nodes {
			if needsAstStructuralDedup(el) {
				return true
			}
		}
		return false

	case ast.KindTypeOperator:
		op := node.AsTypeOperatorNode()
		if op == nil {
			return false
		}
		if op.Operator == ast.KindUniqueKeyword {
			return true
		}
		return needsAstStructuralDedup(op.Type)

	case ast.KindUnionType:
		u := node.AsUnionTypeNode()
		if u == nil || u.Types == nil {
			return false
		}
		for _, member := range u.Types.Nodes {
			if needsAstStructuralDedup(member) {
				return true
			}
		}
		return false

	case ast.KindIntersectionType:
		inter := node.AsIntersectionTypeNode()
		if inter == nil || inter.Types == nil {
			return false
		}
		for _, member := range inter.Types.Nodes {
			if needsAstStructuralDedup(member) {
				return true
			}
		}
		return false
	}

	return true
}

// isSameTypeAstNode mirrors upstream's isSameAstNode for type constituents,
// unwrapping tsgo's ParenthesizedType/ParenthesizedExpression nodes and
// comparing fields that tsgo's ForEachChild either omits (e.g. TypeOperator,
// ImportType.IsTypeOf, unary operators) or flattens across optional slots
// (e.g. TypeParameter Constraint vs Default, MappedType Readonly vs Question).
func isSameTypeAstNode(sourceFile *ast.SourceFile, a, b *ast.Node) bool {
	a = skipTypeAndExprParens(a)
	b = skipTypeAndExprParens(b)
	if a == b {
		return true
	}
	if a == nil || b == nil || a.Kind != b.Kind {
		return false
	}

	switch a.Kind {
	case ast.KindAnyKeyword, ast.KindUnknownKeyword, ast.KindNumberKeyword,
		ast.KindBigIntKeyword, ast.KindObjectKeyword, ast.KindBooleanKeyword,
		ast.KindStringKeyword, ast.KindSymbolKeyword, ast.KindVoidKeyword,
		ast.KindUndefinedKeyword, ast.KindNullKeyword, ast.KindNeverKeyword,
		ast.KindIntrinsicKeyword, ast.KindThisType, ast.KindTrueKeyword,
		ast.KindFalseKeyword, ast.KindReadonlyKeyword, ast.KindPlusToken,
		ast.KindMinusToken, ast.KindQuestionToken, ast.KindDotDotDotToken,
		ast.KindAssertsKeyword:
		return true
	case ast.KindIdentifier:
		return a.AsIdentifier().Text == b.AsIdentifier().Text
	case ast.KindPrivateIdentifier:
		return a.AsPrivateIdentifier().Text == b.AsPrivateIdentifier().Text
	case ast.KindStringLiteral, ast.KindNumericLiteral, ast.KindBigIntLiteral,
		ast.KindRegularExpressionLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateHead, ast.KindTemplateMiddle, ast.KindTemplateTail:
		if a.Text() != b.Text() {
			return false
		}
		return utils.TrimmedNodeText(sourceFile, a) == utils.TrimmedNodeText(sourceFile, b)
	case ast.KindLiteralType:
		return isSameTypeAstNode(sourceFile, a.AsLiteralTypeNode().Literal, b.AsLiteralTypeNode().Literal)
	case ast.KindTypeLiteral:
		return isSameNodeList(sourceFile, a.AsTypeLiteralNode().Members, b.AsTypeLiteralNode().Members)
	case ast.KindArrayType:
		return isSameTypeAstNode(sourceFile, a.AsArrayTypeNode().ElementType, b.AsArrayTypeNode().ElementType)
	case ast.KindTupleType:
		return isSameNodeList(sourceFile, a.AsTupleTypeNode().Elements, b.AsTupleTypeNode().Elements)
	case ast.KindUnionType:
		return isSameNodeList(sourceFile, a.AsUnionTypeNode().Types, b.AsUnionTypeNode().Types)
	case ast.KindIntersectionType:
		return isSameNodeList(sourceFile, a.AsIntersectionTypeNode().Types, b.AsIntersectionTypeNode().Types)
	case ast.KindTypeReference:
		ar, br := a.AsTypeReferenceNode(), b.AsTypeReferenceNode()
		return isSameTypeAstNode(sourceFile, ar.TypeName, br.TypeName) &&
			isSameNodeList(sourceFile, ar.TypeArguments, br.TypeArguments)
	case ast.KindQualifiedName:
		aq, bq := a.AsQualifiedName(), b.AsQualifiedName()
		return isSameTypeAstNode(sourceFile, aq.Left, bq.Left) &&
			isSameTypeAstNode(sourceFile, aq.Right, bq.Right)
	case ast.KindFunctionType:
		af, bf := a.AsFunctionTypeNode(), b.AsFunctionTypeNode()
		return isSameNodeList(sourceFile, af.TypeParameters, bf.TypeParameters) &&
			isSameNodeList(sourceFile, af.Parameters, bf.Parameters) &&
			isSameTypeAstNode(sourceFile, af.Type, bf.Type)
	case ast.KindConstructorType:
		ac, bc := a.AsConstructorTypeNode(), b.AsConstructorTypeNode()
		return isSameModifierList(sourceFile, ac.Modifiers(), bc.Modifiers()) &&
			isSameNodeList(sourceFile, ac.TypeParameters, bc.TypeParameters) &&
			isSameNodeList(sourceFile, ac.Parameters, bc.Parameters) &&
			isSameTypeAstNode(sourceFile, ac.Type, bc.Type)
	case ast.KindIndexedAccessType:
		ai, bi := a.AsIndexedAccessTypeNode(), b.AsIndexedAccessTypeNode()
		return isSameTypeAstNode(sourceFile, ai.ObjectType, bi.ObjectType) &&
			isSameTypeAstNode(sourceFile, ai.IndexType, bi.IndexType)
	case ast.KindConditionalType:
		ac, bc := a.AsConditionalTypeNode(), b.AsConditionalTypeNode()
		return isSameTypeAstNode(sourceFile, ac.CheckType, bc.CheckType) &&
			isSameTypeAstNode(sourceFile, ac.ExtendsType, bc.ExtendsType) &&
			isSameTypeAstNode(sourceFile, ac.TrueType, bc.TrueType) &&
			isSameTypeAstNode(sourceFile, ac.FalseType, bc.FalseType)
	case ast.KindOptionalType:
		return isSameTypeAstNode(sourceFile, a.AsOptionalTypeNode().Type, b.AsOptionalTypeNode().Type)
	case ast.KindRestType:
		return isSameTypeAstNode(sourceFile, a.AsRestTypeNode().Type, b.AsRestTypeNode().Type)
	case ast.KindInferType:
		return isSameTypeAstNode(sourceFile, a.AsInferTypeNode().TypeParameter, b.AsInferTypeNode().TypeParameter)
	case ast.KindTypeQuery:
		aq, bq := a.AsTypeQueryNode(), b.AsTypeQueryNode()
		return isSameTypeAstNode(sourceFile, aq.ExprName, bq.ExprName) &&
			isSameNodeList(sourceFile, aq.TypeArguments, bq.TypeArguments)
	case ast.KindIndexSignature:
		ai, bi := a.AsIndexSignatureDeclaration(), b.AsIndexSignatureDeclaration()
		return isSameModifierList(sourceFile, ai.Modifiers(), bi.Modifiers()) &&
			isSameNodeList(sourceFile, ai.Parameters, bi.Parameters) &&
			isSameTypeAstNode(sourceFile, ai.Type, bi.Type)
	case ast.KindCallSignature:
		ac, bc := a.AsCallSignatureDeclaration(), b.AsCallSignatureDeclaration()
		return isSameNodeList(sourceFile, ac.TypeParameters, bc.TypeParameters) &&
			isSameNodeList(sourceFile, ac.Parameters, bc.Parameters) &&
			isSameTypeAstNode(sourceFile, ac.Type, bc.Type)
	case ast.KindConstructSignature:
		ac, bc := a.AsConstructSignatureDeclaration(), b.AsConstructSignatureDeclaration()
		return isSameNodeList(sourceFile, ac.TypeParameters, bc.TypeParameters) &&
			isSameNodeList(sourceFile, ac.Parameters, bc.Parameters) &&
			isSameTypeAstNode(sourceFile, ac.Type, bc.Type)
	case ast.KindTemplateLiteralType:
		at, bt := a.AsTemplateLiteralTypeNode(), b.AsTemplateLiteralTypeNode()
		return isSameTypeAstNode(sourceFile, at.Head, bt.Head) &&
			isSameNodeList(sourceFile, at.TemplateSpans, bt.TemplateSpans)
	case ast.KindTemplateLiteralTypeSpan:
		at, bt := a.AsTemplateLiteralTypeSpan(), b.AsTemplateLiteralTypeSpan()
		return isSameTypeAstNode(sourceFile, at.Type, bt.Type) &&
			isSameTypeAstNode(sourceFile, at.Literal, bt.Literal)
	case ast.KindTypeOperator:
		ao, bo := a.AsTypeOperatorNode(), b.AsTypeOperatorNode()
		return ao.Operator == bo.Operator && isSameTypeAstNode(sourceFile, ao.Type, bo.Type)
	case ast.KindTypeParameter:
		atp, btp := a.AsTypeParameterDeclaration(), b.AsTypeParameterDeclaration()
		return isSameModifierList(sourceFile, atp.Modifiers(), btp.Modifiers()) &&
			isSameTypeAstNode(sourceFile, atp.Name(), btp.Name()) &&
			isSameTypeAstNode(sourceFile, atp.Constraint, btp.Constraint) &&
			isSameTypeAstNode(sourceFile, atp.DefaultType, btp.DefaultType)
	case ast.KindMappedType:
		am, bm := a.AsMappedTypeNode(), b.AsMappedTypeNode()
		return isSameTypeAstNode(sourceFile, am.ReadonlyToken, bm.ReadonlyToken) &&
			isSameTypeAstNode(sourceFile, am.TypeParameter, bm.TypeParameter) &&
			isSameTypeAstNode(sourceFile, am.NameType, bm.NameType) &&
			isSameTypeAstNode(sourceFile, am.QuestionToken, bm.QuestionToken) &&
			isSameTypeAstNode(sourceFile, am.Type, bm.Type) &&
			isSameNodeList(sourceFile, am.Members, bm.Members)
	case ast.KindImportType:
		ai, bi := a.AsImportTypeNode(), b.AsImportTypeNode()
		return ai.IsTypeOf == bi.IsTypeOf &&
			isSameTypeAstNode(sourceFile, ai.Argument, bi.Argument) &&
			isSameTypeAstNode(sourceFile, ai.Attributes, bi.Attributes) &&
			isSameTypeAstNode(sourceFile, ai.Qualifier, bi.Qualifier) &&
			isSameNodeList(sourceFile, ai.TypeArguments, bi.TypeArguments)
	case ast.KindPropertySignature:
		ap, bp := a.AsPropertySignatureDeclaration(), b.AsPropertySignatureDeclaration()
		return isSameModifierList(sourceFile, ap.Modifiers(), bp.Modifiers()) &&
			isSameTypeAstNode(sourceFile, ap.Name(), bp.Name()) &&
			isSameTypeAstNode(sourceFile, ap.PostfixToken, bp.PostfixToken) &&
			isSameTypeAstNode(sourceFile, ap.Type, bp.Type) &&
			isSameTypeAstNode(sourceFile, ap.Initializer, bp.Initializer)
	case ast.KindMethodSignature:
		am, bm := a.AsMethodSignatureDeclaration(), b.AsMethodSignatureDeclaration()
		return isSameModifierList(sourceFile, am.Modifiers(), bm.Modifiers()) &&
			isSameTypeAstNode(sourceFile, am.Name(), bm.Name()) &&
			isSameTypeAstNode(sourceFile, am.PostfixToken, bm.PostfixToken) &&
			isSameNodeList(sourceFile, am.TypeParameters, bm.TypeParameters) &&
			isSameNodeList(sourceFile, am.Parameters, bm.Parameters) &&
			isSameTypeAstNode(sourceFile, am.Type, bm.Type)
	case ast.KindParameter:
		ap, bp := a.AsParameterDeclaration(), b.AsParameterDeclaration()
		return isSameModifierList(sourceFile, ap.Modifiers(), bp.Modifiers()) &&
			isSameTypeAstNode(sourceFile, ap.DotDotDotToken, bp.DotDotDotToken) &&
			isSameTypeAstNode(sourceFile, ap.Name(), bp.Name()) &&
			isSameTypeAstNode(sourceFile, ap.QuestionToken, bp.QuestionToken) &&
			isSameTypeAstNode(sourceFile, ap.Type, bp.Type) &&
			isSameTypeAstNode(sourceFile, ap.Initializer, bp.Initializer)
	case ast.KindNamedTupleMember:
		an, bn := a.AsNamedTupleMember(), b.AsNamedTupleMember()
		return isSameTypeAstNode(sourceFile, an.DotDotDotToken, bn.DotDotDotToken) &&
			isSameTypeAstNode(sourceFile, an.Name(), bn.Name()) &&
			isSameTypeAstNode(sourceFile, an.QuestionToken, bn.QuestionToken) &&
			isSameTypeAstNode(sourceFile, an.Type, bn.Type)
	case ast.KindTypePredicate:
		ap, bp := a.AsTypePredicateNode(), b.AsTypePredicateNode()
		return isSameTypeAstNode(sourceFile, ap.AssertsModifier, bp.AssertsModifier) &&
			isSameTypeAstNode(sourceFile, ap.ParameterName, bp.ParameterName) &&
			isSameTypeAstNode(sourceFile, ap.Type, bp.Type)
	case ast.KindPrefixUnaryExpression:
		ap, bp := a.AsPrefixUnaryExpression(), b.AsPrefixUnaryExpression()
		return ap.Operator == bp.Operator && isSameTypeAstNode(sourceFile, ap.Operand, bp.Operand)
	case ast.KindPostfixUnaryExpression:
		ap, bp := a.AsPostfixUnaryExpression(), b.AsPostfixUnaryExpression()
		return ap.Operator == bp.Operator && isSameTypeAstNode(sourceFile, ap.Operand, bp.Operand)
	case ast.KindMetaProperty:
		am, bm := a.AsMetaProperty(), b.AsMetaProperty()
		return am.KeywordToken == bm.KeywordToken && isSameTypeAstNode(sourceFile, am.Name(), bm.Name())
	}

	var aBuf, bBuf [8]*ast.Node
	aKids := aBuf[:0]
	bKids := bBuf[:0]
	a.ForEachChild(func(c *ast.Node) bool {
		aKids = append(aKids, c)
		return false
	})
	b.ForEachChild(func(c *ast.Node) bool {
		bKids = append(bKids, c)
		return false
	})
	if len(aKids) != len(bKids) {
		return false
	}
	for i := range aKids {
		if !isSameTypeAstNode(sourceFile, aKids[i], bKids[i]) {
			return false
		}
	}
	return true
}

const (
	fnvOffset64 uint64 = 14695981039346656037
	fnvPrime64  uint64 = 1099511628211
	hashNilNode uint64 = 0x9e3779b97f4a7c15
)

func mixUint64(h, v uint64) uint64 {
	h ^= v
	h *= fnvPrime64
	h ^= v >> 32
	h *= fnvPrime64
	return h
}

func mixBool(h uint64, b bool) uint64 {
	if b {
		h ^= 1
	} else {
		h ^= 0
	}
	return h * fnvPrime64
}

func mixString(h uint64, s string) uint64 {
	h = mixUint64(h, uint64(len(s)))
	for i := range len(s) {
		h ^= uint64(s[i])
		h *= fnvPrime64
	}
	return h
}

func mixNode(h uint64, sourceFile *ast.SourceFile, node *ast.Node, memo map[*ast.Node]uint64) uint64 {
	return mixUint64(h, hashTypeAstNode(sourceFile, node, memo))
}

func mixNodeList(h uint64, sourceFile *ast.SourceFile, list *ast.NodeList, memo map[*ast.Node]uint64) uint64 {
	if list == nil || len(list.Nodes) == 0 {
		return mixUint64(h, 0)
	}
	h = mixUint64(h, uint64(len(list.Nodes)))
	for _, node := range list.Nodes {
		h = mixUint64(h, hashTypeAstNode(sourceFile, node, memo))
	}
	return h
}

func mixModifierList(h uint64, sourceFile *ast.SourceFile, list *ast.ModifierList, memo map[*ast.Node]uint64) uint64 {
	if list == nil || len(list.Nodes) == 0 {
		return mixUint64(h, 0)
	}
	h = mixUint64(h, uint64(len(list.Nodes)))
	for _, node := range list.Nodes {
		h = mixUint64(h, hashTypeAstNode(sourceFile, node, memo))
	}
	return h
}

// hashTypeAstNode computes a pure, compositional bottom-up structural hash
// mirroring isSameTypeAstNode so any two nodes for which isSameTypeAstNode
// returns true are guaranteed to produce the same hash. Because each node's
// digest depends solely on its own canonical AST shape (never on parent or
// sibling context), results can be safely memoized across all unions and
// intersections in a file so every AST node is hashed at most once.
func hashTypeAstNode(sourceFile *ast.SourceFile, node *ast.Node, memo map[*ast.Node]uint64) uint64 {
	node = skipTypeAndExprParens(node)
	if node == nil {
		return hashNilNode
	}
	if memo != nil {
		if cached, ok := memo[node]; ok {
			return cached
		}
	}

	h := mixUint64(fnvOffset64, 1+uint64(node.Kind))

	switch node.Kind {
	case ast.KindAnyKeyword, ast.KindUnknownKeyword, ast.KindNumberKeyword,
		ast.KindBigIntKeyword, ast.KindObjectKeyword, ast.KindBooleanKeyword,
		ast.KindStringKeyword, ast.KindSymbolKeyword, ast.KindVoidKeyword,
		ast.KindUndefinedKeyword, ast.KindNullKeyword, ast.KindNeverKeyword,
		ast.KindIntrinsicKeyword, ast.KindThisType, ast.KindTrueKeyword,
		ast.KindFalseKeyword, ast.KindReadonlyKeyword, ast.KindPlusToken,
		ast.KindMinusToken, ast.KindQuestionToken, ast.KindDotDotDotToken,
		ast.KindAssertsKeyword:
	case ast.KindIdentifier:
		h = mixString(h, node.AsIdentifier().Text)
	case ast.KindPrivateIdentifier:
		h = mixString(h, node.AsPrivateIdentifier().Text)
	case ast.KindStringLiteral, ast.KindNumericLiteral, ast.KindBigIntLiteral,
		ast.KindRegularExpressionLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateHead, ast.KindTemplateMiddle, ast.KindTemplateTail:
		h = mixString(h, node.Text())
		h = mixString(h, utils.TrimmedNodeText(sourceFile, node))
	case ast.KindLiteralType:
		h = mixNode(h, sourceFile, node.AsLiteralTypeNode().Literal, memo)
	case ast.KindTypeLiteral:
		h = mixNodeList(h, sourceFile, node.AsTypeLiteralNode().Members, memo)
	case ast.KindArrayType:
		h = mixNode(h, sourceFile, node.AsArrayTypeNode().ElementType, memo)
	case ast.KindTupleType:
		h = mixNodeList(h, sourceFile, node.AsTupleTypeNode().Elements, memo)
	case ast.KindUnionType:
		h = mixNodeList(h, sourceFile, node.AsUnionTypeNode().Types, memo)
	case ast.KindIntersectionType:
		h = mixNodeList(h, sourceFile, node.AsIntersectionTypeNode().Types, memo)
	case ast.KindTypeReference:
		r := node.AsTypeReferenceNode()
		h = mixNode(h, sourceFile, r.TypeName, memo)
		h = mixNodeList(h, sourceFile, r.TypeArguments, memo)
	case ast.KindQualifiedName:
		q := node.AsQualifiedName()
		h = mixNode(h, sourceFile, q.Left, memo)
		h = mixNode(h, sourceFile, q.Right, memo)
	case ast.KindFunctionType:
		f := node.AsFunctionTypeNode()
		h = mixNodeList(h, sourceFile, f.TypeParameters, memo)
		h = mixNodeList(h, sourceFile, f.Parameters, memo)
		h = mixNode(h, sourceFile, f.Type, memo)
	case ast.KindConstructorType:
		c := node.AsConstructorTypeNode()
		h = mixModifierList(h, sourceFile, c.Modifiers(), memo)
		h = mixNodeList(h, sourceFile, c.TypeParameters, memo)
		h = mixNodeList(h, sourceFile, c.Parameters, memo)
		h = mixNode(h, sourceFile, c.Type, memo)
	case ast.KindIndexedAccessType:
		i := node.AsIndexedAccessTypeNode()
		h = mixNode(h, sourceFile, i.ObjectType, memo)
		h = mixNode(h, sourceFile, i.IndexType, memo)
	case ast.KindConditionalType:
		c := node.AsConditionalTypeNode()
		h = mixNode(h, sourceFile, c.CheckType, memo)
		h = mixNode(h, sourceFile, c.ExtendsType, memo)
		h = mixNode(h, sourceFile, c.TrueType, memo)
		h = mixNode(h, sourceFile, c.FalseType, memo)
	case ast.KindOptionalType:
		h = mixNode(h, sourceFile, node.AsOptionalTypeNode().Type, memo)
	case ast.KindRestType:
		h = mixNode(h, sourceFile, node.AsRestTypeNode().Type, memo)
	case ast.KindInferType:
		h = mixNode(h, sourceFile, node.AsInferTypeNode().TypeParameter, memo)
	case ast.KindTypeQuery:
		q := node.AsTypeQueryNode()
		h = mixNode(h, sourceFile, q.ExprName, memo)
		h = mixNodeList(h, sourceFile, q.TypeArguments, memo)
	case ast.KindIndexSignature:
		i := node.AsIndexSignatureDeclaration()
		h = mixModifierList(h, sourceFile, i.Modifiers(), memo)
		h = mixNodeList(h, sourceFile, i.Parameters, memo)
		h = mixNode(h, sourceFile, i.Type, memo)
	case ast.KindCallSignature:
		c := node.AsCallSignatureDeclaration()
		h = mixNodeList(h, sourceFile, c.TypeParameters, memo)
		h = mixNodeList(h, sourceFile, c.Parameters, memo)
		h = mixNode(h, sourceFile, c.Type, memo)
	case ast.KindConstructSignature:
		c := node.AsConstructSignatureDeclaration()
		h = mixNodeList(h, sourceFile, c.TypeParameters, memo)
		h = mixNodeList(h, sourceFile, c.Parameters, memo)
		h = mixNode(h, sourceFile, c.Type, memo)
	case ast.KindTemplateLiteralType:
		t := node.AsTemplateLiteralTypeNode()
		h = mixNode(h, sourceFile, t.Head, memo)
		h = mixNodeList(h, sourceFile, t.TemplateSpans, memo)
	case ast.KindTemplateLiteralTypeSpan:
		t := node.AsTemplateLiteralTypeSpan()
		h = mixNode(h, sourceFile, t.Type, memo)
		h = mixNode(h, sourceFile, t.Literal, memo)
	case ast.KindTypeOperator:
		o := node.AsTypeOperatorNode()
		h = mixUint64(h, uint64(o.Operator))
		h = mixNode(h, sourceFile, o.Type, memo)
	case ast.KindTypeParameter:
		tp := node.AsTypeParameterDeclaration()
		h = mixModifierList(h, sourceFile, tp.Modifiers(), memo)
		h = mixNode(h, sourceFile, tp.Name(), memo)
		h = mixNode(h, sourceFile, tp.Constraint, memo)
		h = mixNode(h, sourceFile, tp.DefaultType, memo)
	case ast.KindMappedType:
		m := node.AsMappedTypeNode()
		h = mixNode(h, sourceFile, m.ReadonlyToken, memo)
		h = mixNode(h, sourceFile, m.TypeParameter, memo)
		h = mixNode(h, sourceFile, m.NameType, memo)
		h = mixNode(h, sourceFile, m.QuestionToken, memo)
		h = mixNode(h, sourceFile, m.Type, memo)
		h = mixNodeList(h, sourceFile, m.Members, memo)
	case ast.KindImportType:
		i := node.AsImportTypeNode()
		h = mixBool(h, i.IsTypeOf)
		h = mixNode(h, sourceFile, i.Argument, memo)
		h = mixNode(h, sourceFile, i.Attributes, memo)
		h = mixNode(h, sourceFile, i.Qualifier, memo)
		h = mixNodeList(h, sourceFile, i.TypeArguments, memo)
	case ast.KindPropertySignature:
		p := node.AsPropertySignatureDeclaration()
		h = mixModifierList(h, sourceFile, p.Modifiers(), memo)
		h = mixNode(h, sourceFile, p.Name(), memo)
		h = mixNode(h, sourceFile, p.PostfixToken, memo)
		h = mixNode(h, sourceFile, p.Type, memo)
		h = mixNode(h, sourceFile, p.Initializer, memo)
	case ast.KindMethodSignature:
		m := node.AsMethodSignatureDeclaration()
		h = mixModifierList(h, sourceFile, m.Modifiers(), memo)
		h = mixNode(h, sourceFile, m.Name(), memo)
		h = mixNode(h, sourceFile, m.PostfixToken, memo)
		h = mixNodeList(h, sourceFile, m.TypeParameters, memo)
		h = mixNodeList(h, sourceFile, m.Parameters, memo)
		h = mixNode(h, sourceFile, m.Type, memo)
	case ast.KindParameter:
		p := node.AsParameterDeclaration()
		h = mixModifierList(h, sourceFile, p.Modifiers(), memo)
		h = mixNode(h, sourceFile, p.DotDotDotToken, memo)
		h = mixNode(h, sourceFile, p.Name(), memo)
		h = mixNode(h, sourceFile, p.QuestionToken, memo)
		h = mixNode(h, sourceFile, p.Type, memo)
		h = mixNode(h, sourceFile, p.Initializer, memo)
	case ast.KindNamedTupleMember:
		n := node.AsNamedTupleMember()
		h = mixNode(h, sourceFile, n.DotDotDotToken, memo)
		h = mixNode(h, sourceFile, n.Name(), memo)
		h = mixNode(h, sourceFile, n.QuestionToken, memo)
		h = mixNode(h, sourceFile, n.Type, memo)
	case ast.KindTypePredicate:
		p := node.AsTypePredicateNode()
		h = mixNode(h, sourceFile, p.AssertsModifier, memo)
		h = mixNode(h, sourceFile, p.ParameterName, memo)
		h = mixNode(h, sourceFile, p.Type, memo)
	case ast.KindPrefixUnaryExpression:
		p := node.AsPrefixUnaryExpression()
		h = mixUint64(h, uint64(p.Operator))
		h = mixNode(h, sourceFile, p.Operand, memo)
	case ast.KindPostfixUnaryExpression:
		p := node.AsPostfixUnaryExpression()
		h = mixUint64(h, uint64(p.Operator))
		h = mixNode(h, sourceFile, p.Operand, memo)
	case ast.KindMetaProperty:
		m := node.AsMetaProperty()
		h = mixUint64(h, uint64(m.KeywordToken))
		h = mixNode(h, sourceFile, m.Name(), memo)
	default:
		var count uint64
		node.ForEachChild(func(c *ast.Node) bool {
			count++
			h = mixNode(h, sourceFile, c, memo)
			return false
		})
		h = mixUint64(h, count)
	}

	if memo != nil {
		memo[node] = h
	}
	return h
}

type structuralKindSlot struct {
	first    *ast.Node
	second   *ast.Node
	promoted bool
}

func (s structuralKindSlot) isEmpty() bool {
	return s.first == nil && !s.promoted
}

// structuralDedupState tracks anonymous/structural type constituents within a
// single union or intersection. For 1-2 candidates of a given ast.Kind, it
// compares directly with isSameTypeAstNode without hashing or allocating hash
// maps (short-circuiting immediately on differing leading members in 2-branch
// unions such as `{ error: string } | { data: ... }`). Once a third candidate
// of the same ast.Kind arrives, it promotes that kind to hash buckets backed
// by a per-file memo table so every AST node in the file is hashed at most
// once.
type structuralDedupState struct {
	fileHashMemo *map[*ast.Node]uint64
	inlineKind   ast.Kind
	inlineSlot   structuralKindSlot
	byKind       map[ast.Kind]structuralKindSlot
	byHash       map[uint64][]*ast.Node
}

func (s *structuralDedupState) ensureFileHashMemo() map[*ast.Node]uint64 {
	if s.fileHashMemo == nil {
		return nil
	}
	if *s.fileHashMemo == nil {
		*s.fileHashMemo = make(map[*ast.Node]uint64, 16)
	}
	return *s.fileHashMemo
}

func (s *structuralDedupState) findDuplicate(sourceFile *ast.SourceFile, node *ast.Node, kind ast.Kind) (dup *ast.Node, hash uint64, hashed bool) {
	var slot structuralKindSlot
	usingInline := s.byKind == nil
	if usingInline {
		if s.inlineSlot.isEmpty() || s.inlineKind != kind {
			return nil, 0, false
		}
		slot = s.inlineSlot
	} else {
		var seen bool
		slot, seen = s.byKind[kind]
		if !seen {
			return nil, 0, false
		}
	}

	if !slot.promoted && slot.second == nil {
		if isSameTypeAstNode(sourceFile, slot.first, node) {
			return slot.first, 0, false
		}
		return nil, 0, false
	}

	memo := s.ensureFileHashMemo()
	if !slot.promoted {
		if s.byHash == nil {
			s.byHash = make(map[uint64][]*ast.Node, 4)
		}
		h1 := hashTypeAstNode(sourceFile, slot.first, memo)
		s.byHash[h1] = append(s.byHash[h1], slot.first)
		h2 := hashTypeAstNode(sourceFile, slot.second, memo)
		s.byHash[h2] = append(s.byHash[h2], slot.second)
		promoted := structuralKindSlot{promoted: true}
		if usingInline {
			s.inlineSlot = promoted
		} else {
			s.byKind[kind] = promoted
		}
	}

	hash = hashTypeAstNode(sourceFile, node, memo)
	for _, existing := range s.byHash[hash] {
		if isSameTypeAstNode(sourceFile, existing, node) {
			return existing, hash, true
		}
	}
	return nil, hash, true
}

func (s *structuralDedupState) record(node *ast.Node, kind ast.Kind, hash uint64, hashed bool) {
	if hashed {
		s.byHash[hash] = append(s.byHash[hash], node)
		return
	}
	if s.byKind == nil {
		if s.inlineSlot.isEmpty() {
			s.inlineKind = kind
			s.inlineSlot = structuralKindSlot{first: node}
			return
		}
		if s.inlineKind == kind {
			s.inlineSlot.second = node
			return
		}
		s.byKind = make(map[ast.Kind]structuralKindSlot, 2)
		s.byKind[s.inlineKind] = s.inlineSlot
		s.byKind[kind] = structuralKindSlot{first: node}
		s.inlineSlot = structuralKindSlot{}
		return
	}
	slot := s.byKind[kind]
	if slot.first == nil {
		slot.first = node
	} else {
		slot.second = node
	}
	s.byKind[kind] = slot
}

var NoDuplicateTypeConstituentsRule = rule.CreateRule(rule.Rule{
	Name:             "no-duplicate-type-constituents",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := getOptions(ctx, options)
		needIntersections := !opts.IgnoreIntersections
		needUnions := !opts.IgnoreUnions
		if ctx.SourceFile != nil {
			text := ctx.SourceFile.Text()
			if needIntersections && strings.IndexByte(text, '&') < 0 {
				needIntersections = false
			}
			if needUnions && strings.IndexByte(text, '|') < 0 {
				needUnions = false
			}
		}
		if !needIntersections && !needUnions {
			return nil
		}
		return buildListeners(ctx, needIntersections, needUnions)
	},
})

func buildListeners(ctx rule.RuleContext, needIntersections bool, needUnions bool) rule.RuleListeners {
	var fileHashMemo map[*ast.Node]uint64
	return buildListenersWithHashMemo(ctx, needIntersections, needUnions, &fileHashMemo)
}

func buildListenersWithHashMemo(ctx rule.RuleContext, needIntersections bool, needUnions bool, fileHashMemo *map[*ast.Node]uint64) rule.RuleListeners {

	unwindedParentType := func(node *ast.Node, kind ast.Kind) *ast.Node {
		for {
			node = node.Parent
			if node == nil {
				return nil
			}

			if node.Kind == kind {
				return node
			}

			if node.Kind != ast.KindParenthesizedType {
				return nil
			}
		}
	}

	getConstituentTypes := func(node *ast.Node) []*ast.Node {
		switch node.Kind {
		case ast.KindUnionType:
			if u := node.AsUnionTypeNode(); u != nil && u.Types != nil {
				return u.Types.Nodes
			}
		case ast.KindIntersectionType:
			if i := node.AsIntersectionTypeNode(); i != nil && i.Types != nil {
				return i.Types.Nodes
			}
		}
		return nil
	}

	report := func(
		withFix bool,
		unionOrIntersection unionOrIntersection,
		message rule.RuleMessage,
		constituentNode *ast.Node,
	) {
		if !withFix {
			ctx.ReportNode(constituentNode, message)
			return
		}
		kind := ast.KindUnionType
		if unionOrIntersection == unionOrIntersection_Intersection {
			kind = ast.KindIntersectionType
		}

		parent := unwindedParentType(constituentNode, kind)
		if parent == nil {
			ctx.ReportNode(constituentNode, message)
			return
		}

		types := getConstituentTypes(parent)
		directChild := constituentNode
		for directChild.Parent != nil && directChild.Parent != parent {
			directChild = directChild.Parent
		}
		idx := -1
		for i, t := range types {
			if t == directChild {
				idx = i
				break
			}
		}
		if idx < 0 {
			ctx.ReportNode(constituentNode, message)
			return
		}

		// Start scanning from the end of the preceding constituent (when present)
		// rather than parent.Pos() so we only inspect trivia, parentheses, and
		// the adjacent '|'/'&' separator and never scan through arbitrary prior
		// constituent bodies (such as template literal types).
		scanBeforeStart := parent.Pos()
		if idx > 0 {
			scanBeforeStart = types[idx-1].End()
		}
		constituentRange := utils.TrimNodeTextRange(ctx.SourceFile, constituentNode)
		constituentStart := constituentRange.Pos()

		s := scanner.GetScannerForSourceFile(ctx.SourceFile, scanBeforeStart)
		foundBefore := false
		var prevOpRange core.TextRange
		var bracketBeforeTokens []core.TextRange

		for s.Token() != ast.KindEndOfFile && s.TokenStart() < constituentStart {
			if s.Token() == ast.KindAmpersandToken || s.Token() == ast.KindBarToken {
				foundBefore = true
				prevOpRange = s.TokenRange()
				bracketBeforeTokens = bracketBeforeTokens[:0]
			} else if s.Token() == ast.KindOpenParenToken {
				bracketBeforeTokens = append(bracketBeforeTokens, s.TokenRange())
			}
			s.Scan()
		}

		fixes := []rule.RuleFix{
			rule.RuleFixRemoveRange(constituentRange),
		}
		if foundBefore {
			fixes = append(fixes, rule.RuleFixRemoveRange(prevOpRange))
			for _, before := range bracketBeforeTokens {
				fixes = append(fixes, rule.RuleFixRemoveRange(before))
			}
			s.ResetPos(constituentNode.End())
			for range bracketBeforeTokens {
				s.Scan()
				if s.Token() != ast.KindCloseParenToken {
					ctx.ReportNode(constituentNode, message)
					return
				}
				fixes = append(fixes, rule.RuleFixRemoveRange(s.TokenRange()))
			}
		} else {
			scanAfterEnd := parent.End()
			if idx+1 < len(types) {
				scanAfterEnd = utils.TrimNodeTextRange(ctx.SourceFile, types[idx+1]).Pos()
			}
			s.ResetPos(constituentNode.End())

			foundAfter := false
			closingParensCount := 0
			for {
				s.Scan()
				if s.Token() == ast.KindEndOfFile || s.TokenStart() >= scanAfterEnd {
					break
				}
				if s.Token() == ast.KindAmpersandToken || s.Token() == ast.KindBarToken {
					fixes = append(fixes, rule.RuleFixRemoveRange(s.TokenRange()))
					foundAfter = true
					break
				}
				if s.Token() != ast.KindCloseParenToken {
					break
				}
				closingParensCount++
				fixes = append(fixes, rule.RuleFixRemoveRange(s.TokenRange()))
			}
			if !foundAfter {
				ctx.ReportNode(constituentNode, message)
				return
			}

			if closingParensCount > 0 {
				var openingParens []core.TextRange
				s.ResetPos(scanBeforeStart)
				for {
					s.Scan()
					if s.Token() == ast.KindEndOfFile || s.TokenStart() >= constituentStart {
						break
					}
					if s.Token() == ast.KindOpenParenToken {
						openingParens = append(openingParens, s.TokenRange())
					} else {
						openingParens = openingParens[:0]
					}
				}
				if len(openingParens) < closingParensCount {
					ctx.ReportNode(constituentNode, message)
					return
				}
				for _, openingParenRange := range openingParens[len(openingParens)-closingParensCount:] {
					fixes = append(fixes, rule.RuleFixRemoveRange(openingParenRange))
				}
			}
		}
		ctx.ReportNodeWithFixes(constituentNode, message, fixes...)
	}

	var checkDuplicateRecursively func(
		withFix bool,
		unionOrIntersection unionOrIntersection,
		constituentNode *ast.Node,
		structuralDedup *structuralDedupState,
		cachedTypeMap map[*checker.Type]*ast.Node,
		forEachNodeType func(t *checker.Type, node *ast.Node),
	) bool
	checkDuplicateRecursively = func(
		withFix bool,
		unionOrIntersection unionOrIntersection,
		constituentNode *ast.Node,
		structuralDedup *structuralDedupState,
		cachedTypeMap map[*checker.Type]*ast.Node,
		forEachNodeType func(t *checker.Type, node *ast.Node),
	) bool {
		t := ctx.TypeChecker.GetTypeAtLocation(constituentNode)
		if utils.IsIntrinsicErrorType(t) {
			return false
		}

		duplicatedPreviousNode := cachedTypeMap[t]
		withoutParens := ast.SkipTypeParentheses(constituentNode)
		structural := false
		var structuralKind ast.Kind
		var structuralHash uint64
		var structuralHashed bool
		if duplicatedPreviousNode == nil {
			structural = needsAstStructuralDedup(withoutParens)
			if structural {
				structuralKind = skipTypeAndExprParens(withoutParens).Kind
				duplicatedPreviousNode, structuralHash, structuralHashed = structuralDedup.findDuplicate(
					ctx.SourceFile,
					constituentNode,
					structuralKind,
				)
			}
		}

		if duplicatedPreviousNode != nil {
			prevText := utils.TrimmedNodeText(ctx.SourceFile, ast.SkipTypeParentheses(duplicatedPreviousNode))
			report(withFix, unionOrIntersection, buildDuplicateMessage(unionOrIntersection, prevText), constituentNode)
			return true
		}

		if forEachNodeType != nil {
			forEachNodeType(t, constituentNode)
		}
		cachedTypeMap[t] = constituentNode
		if structural {
			structuralDedup.record(constituentNode, structuralKind, structuralHash, structuralHashed)
		}

		var types []*ast.Node
		if unionOrIntersection == unionOrIntersection_Union && withoutParens.Kind == ast.KindUnionType {
			types = withoutParens.AsUnionTypeNode().Types.Nodes
		} else if unionOrIntersection == unionOrIntersection_Intersection && withoutParens.Kind == ast.KindIntersectionType {
			types = withoutParens.AsIntersectionTypeNode().Types.Nodes
		} else {
			return false
		}

		allPrevRemoved := true
		for i, constituent := range types {
			if !checkDuplicateRecursively(
				i < len(types)-1 || !allPrevRemoved,
				unionOrIntersection,
				constituent,
				structuralDedup,
				cachedTypeMap,
				forEachNodeType,
			) {
				allPrevRemoved = false
			}
		}
		return false
	}

	checkDuplicate := func(
		node *ast.Node,
		forEachNodeType func(
			constituentNodeType *checker.Type,
			constituentNode *ast.Node,
		),
	) {
		var unionOrIntersection unionOrIntersection
		var types []*ast.Node
		switch node.Kind {
		case ast.KindIntersectionType:
			unionOrIntersection = unionOrIntersection_Intersection
			types = node.AsIntersectionTypeNode().Types.Nodes
		case ast.KindUnionType:
			unionOrIntersection = unionOrIntersection_Union
			types = node.AsUnionTypeNode().Types.Nodes
		default:
			panic(fmt.Sprintf("expected union or intersection, got %v", node.Kind))
		}

		cachedTypeMap := make(map[*checker.Type]*ast.Node, len(types))
		structuralDedup := structuralDedupState{fileHashMemo: fileHashMemo}

		for _, t := range types {
			checkDuplicateRecursively(
				true,
				unionOrIntersection,
				t,
				&structuralDedup,
				cachedTypeMap,
				forEachNodeType,
			)
		}
	}

	ruleListeners := make(rule.RuleListeners, 2)

	if needIntersections {
		ruleListeners[ast.KindIntersectionType] = func(node *ast.Node) {
			if unwindedParentType(node, ast.KindIntersectionType) != nil {
				return
			}
			checkDuplicate(node, nil)
		}
	}

	if needUnions {
		ruleListeners[ast.KindUnionType] = func(node *ast.Node) {
			if unwindedParentType(node, ast.KindUnionType) != nil {
				return
			}

			checkDuplicate(node, func(constituentNodeType *checker.Type, constituentNode *ast.Node) {
				if !ast.IsParameterDeclaration(node.Parent) {
					return
				}
				param := node.Parent.AsParameterDeclaration()
				if param.QuestionToken == nil {
					return
				}
				if utils.IsTypeFlagSet(constituentNodeType, checker.TypeFlagsUndefined) {
					report(true, unionOrIntersection_Union, buildUnnecessaryMessage(), constituentNode)
				}
			})
		}
	}

	return ruleListeners
}
