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
)

type typeAstHasher struct {
	sourceFile *ast.SourceFile
	h          uint64
}

func (h *typeAstHasher) writeUint64(v uint64) {
	h.h ^= v
	h.h *= fnvPrime64
	h.h ^= v >> 32
	h.h *= fnvPrime64
}

func (h *typeAstHasher) writeBool(b bool) {
	if b {
		h.h ^= 1
	} else {
		h.h ^= 0
	}
	h.h *= fnvPrime64
}

func (h *typeAstHasher) writeString(s string) {
	h.writeUint64(uint64(len(s)))
	for i := range len(s) {
		h.h ^= uint64(s[i])
		h.h *= fnvPrime64
	}
}

func (h *typeAstHasher) writeNodeList(list *ast.NodeList) {
	if list == nil || len(list.Nodes) == 0 {
		h.writeUint64(0)
		return
	}
	h.writeUint64(uint64(len(list.Nodes)))
	for _, node := range list.Nodes {
		h.writeNode(node)
	}
}

func (h *typeAstHasher) writeModifierList(list *ast.ModifierList) {
	if list == nil || len(list.Nodes) == 0 {
		h.writeUint64(0)
		return
	}
	h.writeUint64(uint64(len(list.Nodes)))
	for _, node := range list.Nodes {
		h.writeNode(node)
	}
}

// hashTypeAstNode computes a canonical structural hash mirroring
// isSameTypeAstNode so any two nodes for which isSameTypeAstNode returns true
// are guaranteed to produce the same hash.
func hashTypeAstNode(sourceFile *ast.SourceFile, node *ast.Node) uint64 {
	hasher := typeAstHasher{sourceFile: sourceFile, h: fnvOffset64}
	hasher.writeNode(node)
	return hasher.h
}

func (h *typeAstHasher) writeNode(node *ast.Node) {
	node = skipTypeAndExprParens(node)
	if node == nil {
		h.writeUint64(0)
		return
	}
	h.writeUint64(1 + uint64(node.Kind))

	switch node.Kind {
	case ast.KindAnyKeyword, ast.KindUnknownKeyword, ast.KindNumberKeyword,
		ast.KindBigIntKeyword, ast.KindObjectKeyword, ast.KindBooleanKeyword,
		ast.KindStringKeyword, ast.KindSymbolKeyword, ast.KindVoidKeyword,
		ast.KindUndefinedKeyword, ast.KindNullKeyword, ast.KindNeverKeyword,
		ast.KindIntrinsicKeyword, ast.KindThisType, ast.KindTrueKeyword,
		ast.KindFalseKeyword, ast.KindReadonlyKeyword, ast.KindPlusToken,
		ast.KindMinusToken, ast.KindQuestionToken, ast.KindDotDotDotToken,
		ast.KindAssertsKeyword:
		return
	case ast.KindIdentifier:
		h.writeString(node.AsIdentifier().Text)
		return
	case ast.KindPrivateIdentifier:
		h.writeString(node.AsPrivateIdentifier().Text)
		return
	case ast.KindStringLiteral, ast.KindNumericLiteral, ast.KindBigIntLiteral,
		ast.KindRegularExpressionLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateHead, ast.KindTemplateMiddle, ast.KindTemplateTail:
		h.writeString(node.Text())
		h.writeString(utils.TrimmedNodeText(h.sourceFile, node))
		return
	case ast.KindLiteralType:
		h.writeNode(node.AsLiteralTypeNode().Literal)
		return
	case ast.KindTypeLiteral:
		h.writeNodeList(node.AsTypeLiteralNode().Members)
		return
	case ast.KindArrayType:
		h.writeNode(node.AsArrayTypeNode().ElementType)
		return
	case ast.KindTupleType:
		h.writeNodeList(node.AsTupleTypeNode().Elements)
		return
	case ast.KindUnionType:
		h.writeNodeList(node.AsUnionTypeNode().Types)
		return
	case ast.KindIntersectionType:
		h.writeNodeList(node.AsIntersectionTypeNode().Types)
		return
	case ast.KindTypeReference:
		r := node.AsTypeReferenceNode()
		h.writeNode(r.TypeName)
		h.writeNodeList(r.TypeArguments)
		return
	case ast.KindQualifiedName:
		q := node.AsQualifiedName()
		h.writeNode(q.Left)
		h.writeNode(q.Right)
		return
	case ast.KindFunctionType:
		f := node.AsFunctionTypeNode()
		h.writeNodeList(f.TypeParameters)
		h.writeNodeList(f.Parameters)
		h.writeNode(f.Type)
		return
	case ast.KindConstructorType:
		c := node.AsConstructorTypeNode()
		h.writeModifierList(c.Modifiers())
		h.writeNodeList(c.TypeParameters)
		h.writeNodeList(c.Parameters)
		h.writeNode(c.Type)
		return
	case ast.KindIndexedAccessType:
		i := node.AsIndexedAccessTypeNode()
		h.writeNode(i.ObjectType)
		h.writeNode(i.IndexType)
		return
	case ast.KindConditionalType:
		c := node.AsConditionalTypeNode()
		h.writeNode(c.CheckType)
		h.writeNode(c.ExtendsType)
		h.writeNode(c.TrueType)
		h.writeNode(c.FalseType)
		return
	case ast.KindOptionalType:
		h.writeNode(node.AsOptionalTypeNode().Type)
		return
	case ast.KindRestType:
		h.writeNode(node.AsRestTypeNode().Type)
		return
	case ast.KindInferType:
		h.writeNode(node.AsInferTypeNode().TypeParameter)
		return
	case ast.KindTypeQuery:
		q := node.AsTypeQueryNode()
		h.writeNode(q.ExprName)
		h.writeNodeList(q.TypeArguments)
		return
	case ast.KindIndexSignature:
		i := node.AsIndexSignatureDeclaration()
		h.writeModifierList(i.Modifiers())
		h.writeNodeList(i.Parameters)
		h.writeNode(i.Type)
		return
	case ast.KindCallSignature:
		c := node.AsCallSignatureDeclaration()
		h.writeNodeList(c.TypeParameters)
		h.writeNodeList(c.Parameters)
		h.writeNode(c.Type)
		return
	case ast.KindConstructSignature:
		c := node.AsConstructSignatureDeclaration()
		h.writeNodeList(c.TypeParameters)
		h.writeNodeList(c.Parameters)
		h.writeNode(c.Type)
		return
	case ast.KindTemplateLiteralType:
		t := node.AsTemplateLiteralTypeNode()
		h.writeNode(t.Head)
		h.writeNodeList(t.TemplateSpans)
		return
	case ast.KindTemplateLiteralTypeSpan:
		t := node.AsTemplateLiteralTypeSpan()
		h.writeNode(t.Type)
		h.writeNode(t.Literal)
		return
	case ast.KindTypeOperator:
		o := node.AsTypeOperatorNode()
		h.writeUint64(uint64(o.Operator))
		h.writeNode(o.Type)
		return
	case ast.KindTypeParameter:
		tp := node.AsTypeParameterDeclaration()
		h.writeModifierList(tp.Modifiers())
		h.writeNode(tp.Name())
		h.writeNode(tp.Constraint)
		h.writeNode(tp.DefaultType)
		return
	case ast.KindMappedType:
		m := node.AsMappedTypeNode()
		h.writeNode(m.ReadonlyToken)
		h.writeNode(m.TypeParameter)
		h.writeNode(m.NameType)
		h.writeNode(m.QuestionToken)
		h.writeNode(m.Type)
		h.writeNodeList(m.Members)
		return
	case ast.KindImportType:
		i := node.AsImportTypeNode()
		h.writeBool(i.IsTypeOf)
		h.writeNode(i.Argument)
		h.writeNode(i.Attributes)
		h.writeNode(i.Qualifier)
		h.writeNodeList(i.TypeArguments)
		return
	case ast.KindPropertySignature:
		p := node.AsPropertySignatureDeclaration()
		h.writeModifierList(p.Modifiers())
		h.writeNode(p.Name())
		h.writeNode(p.PostfixToken)
		h.writeNode(p.Type)
		h.writeNode(p.Initializer)
		return
	case ast.KindMethodSignature:
		m := node.AsMethodSignatureDeclaration()
		h.writeModifierList(m.Modifiers())
		h.writeNode(m.Name())
		h.writeNode(m.PostfixToken)
		h.writeNodeList(m.TypeParameters)
		h.writeNodeList(m.Parameters)
		h.writeNode(m.Type)
		return
	case ast.KindParameter:
		p := node.AsParameterDeclaration()
		h.writeModifierList(p.Modifiers())
		h.writeNode(p.DotDotDotToken)
		h.writeNode(p.Name())
		h.writeNode(p.QuestionToken)
		h.writeNode(p.Type)
		h.writeNode(p.Initializer)
		return
	case ast.KindNamedTupleMember:
		n := node.AsNamedTupleMember()
		h.writeNode(n.DotDotDotToken)
		h.writeNode(n.Name())
		h.writeNode(n.QuestionToken)
		h.writeNode(n.Type)
		return
	case ast.KindTypePredicate:
		p := node.AsTypePredicateNode()
		h.writeNode(p.AssertsModifier)
		h.writeNode(p.ParameterName)
		h.writeNode(p.Type)
		return
	case ast.KindPrefixUnaryExpression:
		p := node.AsPrefixUnaryExpression()
		h.writeUint64(uint64(p.Operator))
		h.writeNode(p.Operand)
		return
	case ast.KindPostfixUnaryExpression:
		p := node.AsPostfixUnaryExpression()
		h.writeUint64(uint64(p.Operator))
		h.writeNode(p.Operand)
		return
	case ast.KindMetaProperty:
		m := node.AsMetaProperty()
		h.writeUint64(uint64(m.KeywordToken))
		h.writeNode(m.Name())
		return
	}

	var count uint64
	node.ForEachChild(func(c *ast.Node) bool {
		count++
		h.writeNode(c)
		return false
	})
	h.writeUint64(count)
}

// structuralDedupState tracks anonymous/structural type constituents within a
// single union or intersection. The first structural candidate per ast.Kind is
// stored without hashing so nested single-candidate unions (such as
// `null | { child: null | { ... } }`) avoid re-hashing descendants
// quadratically; hashTypeAstNode and the hash bucket map are only used once a
// second structural candidate of the same ast.Kind appears.
type structuralDedupState struct {
	firstKind   ast.Kind
	firstNode   *ast.Node
	firstByKind map[ast.Kind]*ast.Node
	byHash      map[uint64][]*ast.Node
}

func (s *structuralDedupState) findDuplicate(sourceFile *ast.SourceFile, node *ast.Node, kind ast.Kind) (dup *ast.Node, hash uint64, hashed bool) {
	if s.firstByKind == nil {
		if s.firstNode == nil || s.firstKind != kind {
			return nil, 0, false
		}
		first := s.firstNode
		firstHash := hashTypeAstNode(sourceFile, first)
		hash = hashTypeAstNode(sourceFile, node)
		s.firstByKind = make(map[ast.Kind]*ast.Node, 2)
		s.firstByKind[kind] = nil
		s.byHash = make(map[uint64][]*ast.Node, 2)
		s.byHash[firstHash] = append(s.byHash[firstHash], first)
		s.firstNode = nil
		if hash == firstHash && isSameTypeAstNode(sourceFile, first, node) {
			return first, hash, true
		}
		return nil, hash, true
	}

	prev, seen := s.firstByKind[kind]
	if !seen {
		return nil, 0, false
	}
	if prev != nil {
		prevHash := hashTypeAstNode(sourceFile, prev)
		s.firstByKind[kind] = nil
		if s.byHash == nil {
			s.byHash = make(map[uint64][]*ast.Node, 2)
		}
		s.byHash[prevHash] = append(s.byHash[prevHash], prev)
	}
	hash = hashTypeAstNode(sourceFile, node)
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
	if s.firstByKind == nil {
		if s.firstNode == nil {
			s.firstKind = kind
			s.firstNode = node
			return
		}
		s.firstByKind = make(map[ast.Kind]*ast.Node, 2)
		s.firstByKind[s.firstKind] = s.firstNode
		s.firstByKind[kind] = node
		s.firstNode = nil
		return
	}
	s.firstByKind[kind] = node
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
		var structuralDedup structuralDedupState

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
