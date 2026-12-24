package no_duplicate_type_constituents

import (
	_ "embed"
	"fmt"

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

var NoDuplicateTypeConstituentsRule = rule.CreateRule(rule.Rule{
	Name:             "no-duplicate-type-constituents",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)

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
			structuralByKind *map[ast.Kind][]*ast.Node,
			cachedTypeMap map[*checker.Type]*ast.Node,
			forEachNodeType func(t *checker.Type, node *ast.Node),
		) bool
		checkDuplicateRecursively = func(
			withFix bool,
			unionOrIntersection unionOrIntersection,
			constituentNode *ast.Node,
			structuralByKind *map[ast.Kind][]*ast.Node,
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
			if duplicatedPreviousNode == nil {
				structural = needsAstStructuralDedup(withoutParens)
				if structural && *structuralByKind != nil {
					for _, prev := range (*structuralByKind)[withoutParens.Kind] {
						if isSameTypeAstNode(ctx.SourceFile, prev, constituentNode) {
							duplicatedPreviousNode = prev
							break
						}
					}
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
				if *structuralByKind == nil {
					*structuralByKind = make(map[ast.Kind][]*ast.Node, 2)
				}
				(*structuralByKind)[withoutParens.Kind] = append((*structuralByKind)[withoutParens.Kind], constituentNode)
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
					structuralByKind,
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
			var structuralByKind map[ast.Kind][]*ast.Node

			for _, t := range types {
				checkDuplicateRecursively(
					true,
					unionOrIntersection,
					t,
					&structuralByKind,
					cachedTypeMap,
					forEachNodeType,
				)
			}
		}

		ruleListeners := make(rule.RuleListeners, 2)

		if !opts.IgnoreIntersections {
			ruleListeners[ast.KindIntersectionType] = func(node *ast.Node) {
				if unwindedParentType(node, ast.KindIntersectionType) != nil {
					return
				}
				checkDuplicate(node, nil)
			}
		}

		if !opts.IgnoreUnions {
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
	},
})
