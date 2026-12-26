package es_syntax

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

func (c *syntaxChecker) visit(node *ast.Node) {
	source := c.ctx.SourceFile
	if c.has(featModules) {
		if modifiers := node.Modifiers(); modifiers != nil {
			for _, modifier := range modifiers.Nodes {
				if modifier.Kind == ast.KindExportKeyword {
					c.reportRange(featModules, node, core.NewTextRange(scanner.GetTokenPosOfNode(modifier, source, false), node.End()))
				}
			}
		}
	}
	switch node.Kind {
	case ast.KindArrowFunction, ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
		if node.Kind == ast.KindMethodDeclaration || node.Kind == ast.KindGetAccessor || node.Kind == ast.KindSetAccessor {
			if utils.IsPlainClassMember(node) && (ast.IsClassLike(node.Parent) || node.Parent.Kind == ast.KindObjectLiteralExpression) {
				c.property(node)
				if node.Kind == ast.KindMethodDeclaration && node.Parent.Kind == ast.KindObjectLiteralExpression {
					c.report(featPropertyShorthands, node)
				}
				if node.Kind == ast.KindGetAccessor || node.Kind == ast.KindSetAccessor {
					c.report(featAccessorProperties, node)
				}
				if node.Name().Kind == ast.KindPrivateIdentifier {
					c.report(featClassFields, node.Name())
				}
			}
		}
		if node.Body() == nil {
			return
		}
		loc := utils.ESTreeFunctionRange(source, node)
		flags := ast.GetFunctionFlags(node)
		if flags&ast.FunctionFlagsAsync != 0 {
			c.reportRange(featAsyncFunctions, node, loc)
		}
		if flags&ast.FunctionFlagsGenerator != 0 {
			c.reportRange(featGenerators, node, loc)
		}
		if flags&ast.FunctionFlagsAsyncGenerator == ast.FunctionFlagsAsyncGenerator {
			c.reportRange(featAsyncIteration, node, loc)
		}
		if node.Kind == ast.KindArrowFunction {
			c.reportRange(featArrowFunctions, node, loc)
		}
		params := utils.ESTreeParameters(node)
		if c.has(featDefaultParameters) || c.has(featRestParameters) {
			for _, param := range params {
				if ast.IsParameterPropertyDeclaration(param, node) {
					continue
				}
				if param.Initializer() != nil {
					c.report(featDefaultParameters, param)
				}
				if param.AsParameterDeclaration().DotDotDotToken != nil {
					c.report(featRestParameters, param)
				}
			}
		}
		if len(params) > 0 {
			c.trailingFunctionComma(node, params[len(params)-1])
		}
		if node.Kind == ast.KindFunctionDeclaration {
			if node.Parent.Kind == ast.KindBlock && !ast.IsFunctionLike(node.Parent.Parent) {
				c.reportRange(featBlockScopedFunctions, node, loc)
			}
			if node.Parent.Kind == ast.KindIfStatement {
				c.reportRange(featFunctionDeclsInIfWithoutBlock, node, loc)
			}
			if node.Parent.Kind == ast.KindLabeledStatement {
				c.report(featLabelledFunctionDeclarations, node.Parent)
			}
		}
	case ast.KindVariableDeclarationList:
		if node.Flags&ast.NodeFlagsBlockScoped != 0 && !ast.IsVarUsing(node) && !ast.IsVarAwaitUsing(node) {
			target := node
			if node.Parent.Kind == ast.KindVariableStatement {
				target = node.Parent
			}
			loc := core.NewTextRange(scanner.GetTokenPosOfNode(node, source, false), target.End())
			c.reportRange(featBlockScopedVariables, node, loc)
		}
	case ast.KindVariableDeclaration:
		if init := node.Initializer(); init != nil && node.Parent.Kind == ast.KindVariableDeclarationList && node.Parent.Parent.Kind == ast.KindForInStatement {
			c.report(featInitializersInForIn, init)
		}
	case ast.KindBindingElement:
		c.property(node)
		if node.AsBindingElement().DotDotDotToken != nil && node.Parent.Kind == ast.KindObjectBindingPattern {
			c.report(featRestSpreadProperties, node)
		}
	case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
		c.destructuring(node)
		c.trailingComma(node)
	case ast.KindObjectLiteralExpression, ast.KindArrayLiteralExpression:
		c.destructuring(node)
		c.trailingComma(node)
		// tsgo also uses literal nodes for assignment patterns, including loop
		// targets. Its assignment-target helper preserves nested/default edges.
		if node.Kind == ast.KindArrayLiteralExpression {
			if c.has(featSpreadElements) && !ast.IsAssignmentTarget(node) {
				for _, element := range node.AsArrayLiteralExpression().Elements.Nodes {
					if element.Kind == ast.KindSpreadElement {
						c.report(featSpreadElements, element)
					}
				}
			}
		} else if c.has(featPropertyShorthands) && !ast.IsAssignmentTarget(node) {
			for _, property := range node.Properties() {
				if property.Kind == ast.KindShorthandPropertyAssignment {
					c.report(featPropertyShorthands, property)
				}
			}
		}
	case ast.KindClassDeclaration, ast.KindClassExpression:
		if c.has(featClasses) {
			c.reportRange(featClasses, node, core.NewTextRange(utils.FindFunctionKeywordPos(source, node), node.End()))
		}
	case ast.KindClassStaticBlockDeclaration:
		c.report(featClassStaticBlock, node)
	case ast.KindPropertyDeclaration:
		if utils.IsPlainClassMember(node) && !ast.HasSyntacticModifier(node, ast.ModifierFlagsAmbient) && !ast.HasSyntacticModifier(node.Parent, ast.ModifierFlagsAmbient) {
			c.report(featClassFields, propertyKey(node))
		}
	case ast.KindPropertyAssignment, ast.KindShorthandPropertyAssignment:
		c.property(node)
	case ast.KindNumericLiteral, ast.KindBigIntLiteral:
		loc := utils.TrimNodeTextRange(source, node)
		text := source.Text()[loc.Pos():loc.End()]
		if node.Kind == ast.KindBigIntLiteral {
			c.report(featBigInt, node)
		} else if strings.HasPrefix(text, "0b") || strings.HasPrefix(text, "0B") {
			c.report(featBinaryNumericLiterals, node)
		} else if strings.HasPrefix(text, "0o") || strings.HasPrefix(text, "0O") {
			c.report(featOctalNumericLiterals, node)
		}
		if strings.Contains(text, "_") {
			c.report(featNumericSeparators, node)
		}
	case ast.KindStringLiteral, ast.KindIdentifier:
		c.escapes(node)
		if node.Kind == ast.KindIdentifier {
			c.legacyAccessorIdentifier(node)
		}
	case ast.KindPrivateIdentifier:
		if node.Parent.Kind == ast.KindBinaryExpression && node.Parent.AsBinaryExpression().OperatorToken.Kind == ast.KindInKeyword && node.Parent.AsBinaryExpression().Left == node {
			c.report(featClassFields, node)
			c.report(featPrivateIn, node)
			return
		}
		if !c.has(featClassFields) {
			return
		}
		switch node.Parent.Kind {
		case ast.KindPropertyDeclaration, ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
			if utils.IsPlainClassMember(node.Parent) {
				return
			}
		}
		c.report(featClassFields, node)
	case ast.KindRegularExpressionLiteral:
		text := node.Text()
		end := strings.LastIndex(text, "/")
		if end > 0 {
			c.regexp(node, text[1:end], text[end+1:])
		}
	case ast.KindForOfStatement:
		c.report(featForOfLoops, node)
		if node.AsForInOrOfStatement().AwaitModifier != nil {
			c.report(featAsyncIteration, node)
			c.topLevelAwait(node)
		}
	case ast.KindAwaitExpression:
		c.topLevelAwait(node)
	case ast.KindCatchClause:
		if node.AsCatchClause().VariableDeclaration == nil {
			c.report(featOptionalCatchBinding, node)
		} else {
			c.shadowCatchParameter(node)
		}
	case ast.KindBinaryExpression:
		expr := node.AsBinaryExpression()
		switch expr.OperatorToken.Kind {
		case ast.KindAsteriskAsteriskToken, ast.KindAsteriskAsteriskEqualsToken:
			c.report(featExponentialOperators, node)
		case ast.KindQuestionQuestionToken:
			c.report(featNullishCoalescingOperators, expr.OperatorToken)
		case ast.KindBarBarEqualsToken, ast.KindAmpersandAmpersandEqualsToken, ast.KindQuestionQuestionEqualsToken:
			c.report(featLogicalAssignmentOperators, expr.OperatorToken)
		}
	case ast.KindCallExpression, ast.KindNewExpression:
		args := node.Arguments()
		if c.has(featSpreadElements) {
			for _, argument := range args {
				if argument.Kind == ast.KindSpreadElement {
					c.report(featSpreadElements, argument)
				}
			}
		}
		if node.Expression().Kind == ast.KindImportKeyword {
			c.report(featDynamicImport, node)
		} else if len(args) > 0 {
			c.trailingFunctionComma(node, args[len(args)-1])
		}
		if node.Kind == ast.KindCallExpression && node.QuestionDotToken() != nil {
			c.report(featOptionalChaining, node.QuestionDotToken())
		}
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		if utils.IsInJsxTagName(node) {
			return
		}
		if c.has(featOptionalChaining) {
			if token := node.QuestionDotToken(); token != nil {
				c.report(featOptionalChaining, token)
			}
		}
		c.checkPrototype(node)
		if c.has(featKeywordProperties) && node.Kind == ast.KindPropertyAccessExpression && isKeyword(node.Name()) {
			c.report(featKeywordProperties, node)
		}
		if c.has(featLegacyObjectPrototypeAccessorMethods) {
			if name, ok := accessExpressionNameWithoutScope(c.ctx, node); ok && isLegacyAccessor(name) {
				c.report(featLegacyObjectPrototypeAccessorMethods, propertyKey(node))
			}
		}
	case ast.KindSpreadAssignment:
		c.report(featRestSpreadProperties, node)
	case ast.KindMetaProperty:
		if node.AsMetaProperty().KeywordToken == ast.KindNewKeyword {
			c.report(featNewTarget, node)
		} else {
			c.report(featImportMeta, node)
		}
	case ast.KindSuperKeyword:
		for parent := node.Parent; parent != nil; parent = parent.Parent {
			if ast.IsFunctionLikeDeclaration(parent) && parent.Kind != ast.KindArrowFunction {
				if parent.Kind == ast.KindMethodDeclaration && parent.Parent.Kind == ast.KindObjectLiteralExpression {
					c.report(featObjectSuperProperties, node)
				}
				break
			}
		}
	case ast.KindTaggedTemplateExpression:
		c.report(featTemplateLiterals, node)
	case ast.KindTemplateExpression, ast.KindNoSubstitutionTemplateLiteral:
		if node.Parent.Kind != ast.KindTaggedTemplateExpression {
			c.report(featTemplateLiterals, node)
		}
		if node.Kind == ast.KindNoSubstitutionTemplateLiteral {
			if c.has(featMalformedTemplateLiterals) && node.TemplateLiteralLikeData().TemplateFlags&ast.TokenFlagsContainsInvalidEscape != 0 {
				c.report(featMalformedTemplateLiterals, node)
			}
			c.escapes(node)
		} else if c.has(featMalformedTemplateLiterals) {
			template := node.AsTemplateExpression()
			malformed := template.Head.TemplateLiteralLikeData().TemplateFlags&ast.TokenFlagsContainsInvalidEscape != 0
			for _, span := range template.TemplateSpans.Nodes {
				malformed = malformed || span.AsTemplateSpan().Literal.TemplateLiteralLikeData().TemplateFlags&ast.TokenFlagsContainsInvalidEscape != 0
			}
			if malformed {
				c.report(featMalformedTemplateLiterals, node)
			}
		}
	case ast.KindTemplateHead, ast.KindTemplateMiddle, ast.KindTemplateTail:
		c.escapes(node)
	case ast.KindImportDeclaration, ast.KindExportDeclaration, ast.KindExportAssignment:
		if node.Kind == ast.KindExportAssignment && node.AsExportAssignment().IsExportEquals {
			return
		}
		c.report(featModules, node)
		if node.Kind == ast.KindExportDeclaration {
			clause := node.AsExportDeclaration().ExportClause
			if clause != nil && clause.Kind == ast.KindNamespaceExport {
				c.report(featExportNSFrom, node)
			}
		}
		if c.has(featArbitraryModuleNamespaceNames) {
			c.moduleNames(node)
		}
	}
}

func (c *syntaxChecker) property(node *ast.Node) {
	if !c.has(featComputedProperties) && !c.has(featKeywordProperties) {
		return
	}
	name := node.Name()
	if node.Kind == ast.KindBindingElement {
		name = node.AsBindingElement().PropertyName
	}
	if name == nil {
		return
	}
	if name.Kind == ast.KindComputedPropertyName {
		c.report(featComputedProperties, node)
	} else if c.has(featKeywordProperties) && node.Parent.Kind != ast.KindClassDeclaration && node.Parent.Kind != ast.KindClassExpression && isKeyword(name) {
		c.report(featKeywordProperties, node)
	}
}

func propertyKey(node *ast.Node) *ast.Node {
	if node.Kind == ast.KindElementAccessExpression {
		return ast.SkipParentheses(node.AsElementAccessExpression().ArgumentExpression)
	}
	name := node.Name()
	if name != nil && name.Kind == ast.KindComputedPropertyName {
		return ast.SkipParentheses(name.AsComputedPropertyName().Expression)
	}
	return name
}

func (c *syntaxChecker) destructuring(node *ast.Node) {
	if !c.has(featDestructuring) {
		return
	}
	target := utils.OutermostParenthesizedExpression(node)
	parent := target.Parent
	if parent == nil {
		return
	}
	if parent.Kind == ast.KindVariableDeclaration && parent.Parent.Kind == ast.KindCatchClause {
		return
	}
	switch parent.Kind {
	case ast.KindVariableDeclaration, ast.KindParameter:
		if parent.Kind == ast.KindParameter && (parent.Parent.Body() == nil || ast.IsParameterPropertyDeclaration(parent, parent.Parent)) {
			return
		}
		if parent.Name() == target {
			c.report(featDestructuring, node)
		}
	case ast.KindForOfStatement, ast.KindForInStatement:
		if parent.Initializer() == target {
			c.report(featDestructuring, node)
		}
	case ast.KindBinaryExpression:
		if parent.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken && parent.AsBinaryExpression().Left == target {
			c.report(featDestructuring, node)
		}
	}
}

func (c *syntaxChecker) trailingFunctionComma(node, last *ast.Node) {
	if !c.has(featTrailingFunctionCommas) {
		return
	}
	if token, ok := utils.TokenAtOrAfter(c.ctx.SourceFile, last.End()); ok && token.Kind == ast.KindCommaToken {
		c.reportRange(featTrailingFunctionCommas, node, token.Range())
	}
}

func (c *syntaxChecker) trailingComma(node *ast.Node) {
	if !c.has(featTrailingCommas) {
		return
	}
	if token, ok := utils.TokenBeforePosition(c.ctx.SourceFile, node.End()-1); ok && token.Kind == ast.KindCommaToken {
		c.report(featTrailingCommas, node)
	}
}

func (c *syntaxChecker) topLevelAwait(node *ast.Node) {
	if !c.has(featTopLevelAwait) {
		return
	}
	for child, parent := node, node.Parent; parent != nil; child, parent = parent, parent.Parent {
		if ast.IsFunctionLikeDeclaration(parent) && child != parent.Name() && child.Kind != ast.KindDecorator {
			return
		}
	}
	c.report(featTopLevelAwait, node)
}

func (c *syntaxChecker) escapes(node *ast.Node) {
	checkUnicode := c.has(featUnicodeCodepointEscapes)
	checkJSON := node.Kind == ast.KindStringLiteral && c.has(featJSONSuperset)
	if !checkUnicode && !checkJSON {
		return
	}
	loc := utils.TrimNodeTextRange(c.ctx.SourceFile, node)
	text := c.ctx.SourceFile.Text()[loc.Pos():loc.End()]
	hasUnicode := checkUnicode && strings.Contains(text, `\u{`)
	hasJSON := checkJSON && (strings.Contains(text, "\u2028") || strings.Contains(text, "\u2029"))
	if !hasUnicode && !hasJSON {
		return
	}
	for i := 0; i < len(text); i++ {
		if text[i] == '\\' {
			if hasUnicode && strings.HasPrefix(text[i:], `\u{`) {
				j := i + 3
				for j < len(text) && strings.ContainsRune("0123456789abcdefABCDEF", rune(text[j])) {
					j++
				}
				if j > i+3 && j < len(text) && text[j] == '}' {
					c.reportRange(featUnicodeCodepointEscapes, node, core.NewTextRange(loc.Pos()+i, loc.Pos()+j+1))
					i = j
					continue
				}
			}
			i++
		} else if hasJSON && (strings.HasPrefix(text[i:], "\u2028") || strings.HasPrefix(text[i:], "\u2029")) {
			// Upstream provides a point location. rslint represents it as an empty range.
			c.reportRange(featJSONSuperset, node, core.NewTextRange(loc.Pos()+i, loc.Pos()+i))
			i += 2
		}
	}
}

func (c *syntaxChecker) moduleNames(node *ast.Node) {
	// Only the ESTree import/export name roles accept arbitrary string names.
	var visit func(*ast.Node) bool
	visit = func(n *ast.Node) bool {
		if n.Kind == ast.KindStringLiteral && (n.Parent.Kind == ast.KindImportSpecifier && n.Parent.AsImportSpecifier().PropertyName == n || n.Parent.Kind == ast.KindExportSpecifier || n.Parent.Kind == ast.KindNamespaceExport) {
			c.report(featArbitraryModuleNamespaceNames, n)
		}
		return n.ForEachChild(visit)
	}
	node.ForEachChild(visit)
}

func isKeyword(node *ast.Node) bool {
	// Match es-x's ES3 reserved words, including byte/goto/native. The scanner's
	// current keyword set also contains TypeScript words that ES3 allowed here.
	return node != nil && node.Kind == ast.KindIdentifier && strings.Contains(" abstract boolean break byte case catch char class const continue debugger default delete do double else enum export extends false final finally float for function goto if implements import in instanceof int interface long native new null package private protected public return short static super switch synchronized this throw throws transient true try typeof var void volatile while with ", " "+node.Text()+" ")
}

func accessExpressionNameWithoutScope(ctx rule.RuleContext, node *ast.Node) (string, bool) {
	if node.Kind == ast.KindPropertyAccessExpression {
		return utils.AccessExpressionStaticName(node)
	}
	return rulectx.WithoutScope(ctx).EvalAccessExpressionName(node)
}
