package no_arrow_function_lifecycle

import (
	"sort"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

var instanceLifecycleMethods = map[string]bool{
	"getDefaultProps":                  true,
	"getInitialState":                  true,
	"getChildContext":                  true,
	"componentWillMount":               true,
	"UNSAFE_componentWillMount":        true,
	"componentDidMount":                true,
	"componentWillReceiveProps":        true,
	"UNSAFE_componentWillReceiveProps": true,
	"shouldComponentUpdate":            true,
	"componentWillUpdate":              true,
	"UNSAFE_componentWillUpdate":       true,
	"getSnapshotBeforeUpdate":          true,
	"componentDidUpdate":               true,
	"componentDidCatch":                true,
	"componentWillUnmount":             true,
	"render":                           true,
}

var staticLifecycleMethods = map[string]bool{
	"getDerivedStateFromProps": true,
}

const lifecycleMessage = "{{propertyName}} is a React lifecycle method, and should not be an arrow function or in a class field. Use an instance method instead."

func memberName(member *ast.Node) string {
	if member == nil {
		return ""
	}
	name := member.Name()
	if name != nil && name.Kind == ast.KindComputedPropertyName {
		// ESTree keeps an Identifier key for `[render]`, so upstream's
		// `getPropertyName` still returns "render". String and non-identifier
		// computed keys remain unnamed.
		name = ast.SkipParentheses(name.AsComputedPropertyName().Expression)
	}
	return reactutil.IdentifierOrPrivateName(name)
}

func memberValue(member *ast.Node) *ast.Node {
	if member == nil {
		return nil
	}
	switch member.Kind {
	case ast.KindPropertyAssignment:
		return member.AsPropertyAssignment().Initializer
	case ast.KindPropertyDeclaration:
		return member.AsPropertyDeclaration().Initializer
	}
	return nil
}

func componentProperties(component *ast.Node) []*ast.Node {
	if component == nil {
		return nil
	}
	switch component.Kind {
	case ast.KindClassDeclaration, ast.KindClassExpression:
		return component.Members()
	case ast.KindObjectLiteralExpression:
		return component.AsObjectLiteralExpression().Properties.Nodes
	}
	return nil
}

// isCreateReactClassObjectComponent mirrors eslint-plugin-react's
// isES5Component check. The upstream check only inspects the object's direct
// call parent and callee; it does not require the object to be the first
// argument. The shared reactutil helper is intentionally stricter because
// other rules use the first argument as their component-shape boundary.
func isCreateReactClassObjectComponent(obj *ast.Node, pragma, createClass string) bool {
	if obj == nil || obj.Kind != ast.KindObjectLiteralExpression {
		return false
	}
	arg := obj
	for arg.Parent != nil && arg.Parent.Kind == ast.KindParenthesizedExpression {
		arg = arg.Parent
	}
	if arg.Parent == nil {
		return false
	}
	var arguments []*ast.Node
	switch arg.Parent.Kind {
	case ast.KindCallExpression:
		call := arg.Parent.AsCallExpression()
		if !reactutil.IsCreateClassCall(call, pragma, createClass) || call.Arguments == nil {
			return false
		}
		arguments = call.Arguments.Nodes
	case ast.KindNewExpression:
		newExpression := arg.Parent.AsNewExpression()
		if newExpression == nil || !isCreateClassCallee(newExpression.Expression, pragma, createClass) || newExpression.Arguments == nil {
			return false
		}
		arguments = newExpression.Arguments.Nodes
	default:
		return false
	}
	for _, candidate := range arguments {
		if candidate == arg {
			return true
		}
	}
	return false
}

func isCreateClassCallee(callee *ast.Node, pragma, createClass string) bool {
	if callee == nil {
		return false
	}
	if pragma == "" {
		pragma = reactutil.DefaultReactPragma
	}
	if createClass == "" {
		createClass = reactutil.DefaultReactCreateClass
	}
	callee = ast.SkipParentheses(callee)
	switch callee.Kind {
	case ast.KindIdentifier:
		return callee.AsIdentifier().Text == createClass
	case ast.KindPropertyAccessExpression:
		propertyAccess := callee.AsPropertyAccessExpression()
		object := ast.SkipParentheses(propertyAccess.Expression)
		name := propertyAccess.Name()
		return object != nil && object.Kind == ast.KindIdentifier && object.AsIdentifier().Text == pragma &&
			name != nil && name.Kind == ast.KindIdentifier && name.AsIdentifier().Text == createClass
	default:
		return false
	}
}

func isLifecycleMethod(member *ast.Node, name string) bool {
	methods := instanceLifecycleMethods
	if utils.IncludesModifier(member, ast.KindStaticKeyword) {
		methods = staticLifecycleMethods
	}
	return methods[name]
}

// hasExplicitReactComponentJSDoc reports whether a class has an unbraced JSDoc
// `@extends React.Component` / `@augments React.Component` tag. This matches
// eslint-plugin-react's doctrine-based check, whose tag.name is nil for the
// braced `@extends {React.Component}` form.
func hasExplicitReactComponentJSDoc(ctx rule.RuleContext, classNode *ast.Node) bool {
	if classNode == nil {
		return false
	}
	docs := classNode.JSDoc(nil)
	if len(docs) == 0 {
		return false
	}
	jd := docs[len(docs)-1].AsJSDoc()
	if jd == nil || jd.Tags == nil {
		return false
	}
	matched := false
	for _, tag := range jd.Tags.Nodes {
		if !ast.IsJSDocAugmentsTag(tag) || !isUnbracedJSDocAugmentsTag(ctx.SourceFile, tag) {
			continue
		}
		className := tag.AsJSDocAugmentsTag().ClassName
		if className == nil {
			continue
		}
		if isExplicitReactComponentType(className) {
			matched = true
			break
		}
	}
	if !matched {
		return false
	}
	return nearestAttachedJSDocComment(ctx.SourceFile, ctx.Comments.All(), classNode) != nil
}

func nearestAttachedJSDocComment(sf *ast.SourceFile, comments []*ast.CommentRange, node *ast.Node) *ast.CommentRange {
	if sf == nil || node == nil {
		return nil
	}
	text := sf.Text()
	nodeStart := node.Pos()
	sourceScanner := scanner.GetScannerForSourceFile(sf, node.Pos())
	for sourceScanner.Token() != ast.KindEndOfFile && sourceScanner.TokenStart() < node.End() {
		if sourceScanner.Token() != ast.KindOpenParenToken {
			nodeStart = sourceScanner.TokenStart()
			break
		}
		sourceScanner.Scan()
	}
	index := sort.Search(len(comments), func(i int) bool { return comments[i].Pos() >= nodeStart })
	if index == 0 {
		return nil
	}
	comment := comments[index-1]
	if comment.End() > nodeStart || !ecmascript.IsBlank(text[comment.End():nodeStart]) ||
		comment.Kind != ast.KindMultiLineCommentTrivia || !strings.HasPrefix(text[comment.Pos():comment.End()], "/**") {
		return nil
	}
	lineMap := sf.ECMALineMap()
	if scanner.ComputeLineOfPosition(lineMap, nodeStart)-scanner.ComputeLineOfPosition(lineMap, comment.End()) > 1 {
		return nil
	}
	return comment
}

func isUnbracedJSDocAugmentsTag(sf *ast.SourceFile, tag *ast.Node) bool {
	if sf == nil || tag == nil || !ast.IsJSDocAugmentsTag(tag) {
		return false
	}
	tagName := tag.TagName()
	className := tag.ClassName()
	if tagName == nil || className == nil {
		return false
	}
	between := sourceSlice(sf, tagName.End(), className.Pos())
	return !strings.Contains(between, "{")
}

func isExplicitReactComponentType(node *ast.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindExpressionWithTypeArguments:
		expressionWithTypeArguments := node.AsExpressionWithTypeArguments()
		if expressionWithTypeArguments.TypeArguments != nil && len(expressionWithTypeArguments.TypeArguments.Nodes) != 0 {
			return false
		}
		return isExplicitReactComponentType(expressionWithTypeArguments.Expression)
	case ast.KindTypeReference:
		typeRef := node.AsTypeReferenceNode()
		if typeRef.TypeArguments != nil && len(typeRef.TypeArguments.Nodes) != 0 {
			return false
		}
		return isExplicitReactComponentType(typeRef.TypeName)
	case ast.KindQualifiedName:
		qualified := node.AsQualifiedName()
		left := qualified.Left
		right := qualified.Right
		return left != nil && left.Kind == ast.KindIdentifier && left.AsIdentifier().Text == "React" &&
			right != nil && right.Kind == ast.KindIdentifier &&
			(right.AsIdentifier().Text == "Component" || right.AsIdentifier().Text == "PureComponent")
	case ast.KindPropertyAccessExpression:
		property := node.AsPropertyAccessExpression()
		object := ast.SkipParentheses(property.Expression)
		name := property.Name()
		return object != nil && object.Kind == ast.KindIdentifier && object.AsIdentifier().Text == "React" &&
			name != nil && name.Kind == ast.KindIdentifier &&
			(name.AsIdentifier().Text == "Component" || name.AsIdentifier().Text == "PureComponent")
	default:
		return false
	}
}

func parameterText(sf *ast.SourceFile, fn *ast.Node) string {
	// NOTE: Unlike ESLint v7.37.5, preserve the complete parameter source.
	// The upstream fixer emits empty names for default, rest, and destructured
	// parameters, which produces invalid JavaScript.
	params := reactutil.FunctionParameters(fn)
	if len(params) == 0 {
		return ""
	}
	first := utils.TrimNodeTextRange(sf, params[0])
	last := utils.TrimNodeTextRange(sf, params[len(params)-1])
	return sourceSlice(sf, first.Pos(), last.End())
}

func typeParameterText(sf *ast.SourceFile, fn *ast.Node) string {
	if len(utils.ESTreeTypeParameters(fn)) == 0 {
		return ""
	}
	list := fn.TypeParameterList()
	if list == nil {
		return ""
	}
	// TypeParameterList's range covers the entries, not the surrounding angle
	// brackets, so restore the syntax consumed by the class-field replacement.
	return "<" + sourceSlice(sf, list.Pos(), list.End()) + ">"
}

func sourceSlice(sf *ast.SourceFile, start, end int) string {
	text := sf.Text()
	if start < 0 || end < start || end > len(text) {
		return ""
	}
	return text[start:end]
}

func lineTerminatorAfter(sourceText string, pos int) string {
	if seq := ecmascript.LineTerminatorSequenceAt(sourceText, pos); seq != "" {
		return seq
	}
	return "\n"
}

// formatComments serializes a sequence of comments while terminating every
// single-line `//` comment with its original ECMAScript line terminator
// (`\r\n`, `\n`, `\r`, `\u2028`, or `\u2029`; defaulting to `\n` at EOF).
// hasLineTerminator reports whether any single-line comment or multi-line
// block comment containing a line terminator is present (both introduce a
// LineTerminator for ASI purposes), and endsWithLineTerminator reports whether
// the serialized string already ends with a line terminator.
func formatComments(sourceText string, comments []*ast.CommentRange) (text string, hasLineTerminator bool, endsWithLineTerminator bool) {
	if len(comments) == 0 {
		return "", false, false
	}
	var b strings.Builder
	for _, comment := range comments {
		b.WriteString(sourceText[comment.Pos():comment.End()])
		if comment.Kind == ast.KindSingleLineCommentTrivia {
			b.WriteString(lineTerminatorAfter(sourceText, comment.End()))
			hasLineTerminator = true
			endsWithLineTerminator = true
			continue
		}
		if ecmascript.ContainsLineTerminator(sourceText, comment.Pos(), comment.End()) {
			hasLineTerminator = true
		}
		endsWithLineTerminator = false
	}
	return b.String(), hasLineTerminator, endsWithLineTerminator
}

// buildFixes mirrors eslint-plugin-react's two-part fix. Source text and
// comment/range work stay in this deferred builder so diagnostics-only runs
// do not pay for autofix construction.
func buildFixes(ctx rule.RuleContext, member, fn, rawValue *ast.Node) []rule.RuleFix {
	body := ast.SkipParentheses(reactutil.FunctionBody(fn))
	if body == nil {
		return nil
	}

	name := member.Name()
	if name == nil {
		return nil
	}
	if member.Kind == ast.KindPropertyDeclaration && ast.HasSyntacticModifier(member, ast.ModifierFlagsReadonly|ast.ModifierFlagsAccessor) {
		return nil
	}
	arrow := fn.AsArrowFunction()
	if arrow == nil || arrow.EqualsGreaterThanToken == nil {
		return nil
	}

	sf := ctx.SourceFile
	sourceText := sf.Text()
	bodyRange := utils.TrimNodeTextRange(sf, body)
	bodyStart, bodyEnd := bodyRange.Pos(), bodyRange.End()
	rawValueEnd := bodyEnd
	if rawValue != nil {
		rawValueEnd = utils.TrimNodeTextRange(sf, rawValue).End()
	}
	hasSemi := member.Kind == ast.KindPropertyDeclaration &&
		member.End() > rawValueEnd &&
		sourceText[member.End()-1] == ';'

	var commentsBefore []*ast.CommentRange
	var commentsAfter []*ast.CommentRange
	if body.Kind != ast.KindBlock {
		commentsBefore = ctx.Comments.InRange(arrow.EqualsGreaterThanToken.End(), bodyStart)

		var afterLimit int
		if hasSemi {
			afterLimit = member.End() - 1
		} else if nextToken, ok := utils.TokenAtOrAfter(sf, rawValueEnd); ok {
			afterLimit = nextToken.Start
		} else {
			afterLimit = len(sourceText)
		}
		for _, comment := range ctx.Comments.InRange(bodyRange.End(), afterLimit) {
			if hasSemi || comment.Pos() < rawValueEnd {
				commentsAfter = append(commentsAfter, comment)
				continue
			}
			// After an initializer without a trailing semicolon, only pull
			// inline single-line block comments on the same line (preserving
			// upstream's `render = () => /*first*/<div />/*second*/` output).
			// Leave `//` comments (such as `// @ts-expect-error`) and
			// multi-line comments outside `}` so they stay attached to the
			// following line.
			if comment.Kind == ast.KindMultiLineCommentTrivia &&
				utils.IsSameLine(sf, rawValueEnd, comment.Pos()) &&
				!ecmascript.ContainsLineTerminator(sourceText, comment.Pos(), comment.End()) {
				commentsAfter = append(commentsAfter, comment)
				continue
			}
			break
		}
	}

	headEnd := bodyStart
	if len(commentsBefore) != 0 {
		headEnd = commentsBefore[0].Pos()
		bodyStart = commentsBefore[0].Pos()
	}
	if hasSemi {
		bodyEnd = member.End()
	} else {
		// ESTree removes parentheses around the arrow function and parenthesized
		// object-literal bodies. tsgo keeps them as ParenthesizedExpression
		// nodes, so consume through rawValueEnd (and any same-line trailing
		// comments) when converting an expression body.
		if rawValueEnd > bodyEnd {
			bodyEnd = rawValueEnd
		}
		if len(commentsAfter) != 0 && commentsAfter[len(commentsAfter)-1].End() > bodyEnd {
			bodyEnd = commentsAfter[len(commentsAfter)-1].End()
		}
	}

	params := parameterText(sf, fn)
	typeParams := typeParameterText(sf, fn)
	methodText := "(" + params + ") "
	if member.Kind == ast.KindPropertyAssignment {
		methodText = ": "
		if ast.HasSyntacticModifier(fn, ast.ModifierFlagsAsync) {
			methodText += "async "
		}
		methodText += "function" + typeParams + "(" + params + ") "
	} else {
		methodText = typeParams + methodText
	}
	// NOTE: Unlike ESLint v7.37.5, replace after the complete computed key.
	// The upstream range can remove the closing bracket and produce invalid
	// JavaScript for keys such as `[render]`.
	fixes := make([]rule.RuleFix, 0, 2)
	if member.Kind != ast.KindPropertyAssignment && ast.HasSyntacticModifier(fn, ast.ModifierFlagsAsync) {
		fixes = append(fixes, rule.RuleFixInsertBefore(sf, name, "async "))
	}
	fixes = append(fixes, rule.RuleFixReplaceRange(core.NewTextRange(name.End(), headEnd), methodText))
	if body.Kind == ast.KindBlock {
		// Parenthesized block-body arrows (`render = (() => { ... });`) have
		// closing `)` tokens between `bodyRange.End()` and `rawValueEnd` whose
		// matching `(` was consumed by the head fix above.
		if rawValueEnd > bodyRange.End() {
			if ctx.Comments.HasInRange(bodyRange.End(), rawValueEnd) {
				return nil
			}
			removeEnd := rawValueEnd
			if hasSemi && !ctx.Comments.HasInRange(rawValueEnd, member.End()) {
				removeEnd = member.End()
			}
			fixes = append(fixes, rule.RuleFixRemoveRange(core.NewTextRange(bodyRange.End(), removeEnd)))
		}
		return fixes
	}

	beforeText, beforeHasLineTerm, beforeEndsWithLineTerm := formatComments(sourceText, commentsBefore)
	afterText, afterHasLineTerm, afterEndsWithLineTerm := formatComments(sourceText, commentsAfter)
	bodyText := sourceText[bodyRange.Pos():bodyRange.End()]

	var replacement strings.Builder
	replacement.WriteString("{ ")
	if beforeHasLineTerm {
		// Place comments containing a line terminator before `return` so ASI
		// cannot turn `return` into `return;` and single-line `//` comments
		// cannot comment out the returned expression.
		replacement.WriteString(beforeText)
		if !beforeEndsWithLineTerm {
			replacement.WriteByte(' ')
		}
		replacement.WriteString("return ")
	} else {
		replacement.WriteString("return ")
		replacement.WriteString(beforeText)
	}
	replacement.WriteString(bodyText)
	if afterHasLineTerm {
		// Emit `;` before trailing comments that contain a line terminator so
		// single-line `//` comments cannot comment out `; }` and multi-line
		// block comments do not leave an extra empty statement after ASI.
		replacement.WriteString("; ")
		replacement.WriteString(afterText)
		if !afterEndsWithLineTerm {
			replacement.WriteByte(' ')
		}
		replacement.WriteByte('}')
	} else {
		replacement.WriteString(afterText)
		replacement.WriteString("; }")
	}

	fixes = append(fixes, rule.RuleFixReplaceRange(core.NewTextRange(bodyStart, bodyEnd), replacement.String()))
	return fixes
}

func reportComponent(ctx rule.RuleContext, component *ast.Node) {
	for _, member := range componentProperties(component) {
		name := memberName(member)
		value := memberValue(member)
		if name == "" || value == nil {
			continue
		}
		value = ast.SkipParentheses(value)
		if value == nil || value.Kind != ast.KindArrowFunction || !isLifecycleMethod(member, name) {
			continue
		}
		ctx.ReportNodeWithDeferredFixes(member, rule.RuleMessage{
			Id:          "lifecycle",
			Description: strings.Replace(lifecycleMessage, "{{propertyName}}", name, 1),
			Data:        map[string]string{"propertyName": name},
		}, func() []rule.RuleFix {
			return buildFixes(ctx, member, value, memberValue(member))
		})
	}
}

// NoArrowFunctionLifecycleRule reports arrow-valued lifecycle members in
// React class components and createReactClass object components.
var NoArrowFunctionLifecycleRule = rule.Rule{
	Name:   "react/no-arrow-function-lifecycle",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		createClass := reactutil.GetReactCreateClass(ctx.Settings)
		hasClass := utils.SourceFileMayHaveIdentifierInContext(ctx, "class")
		hasCreateClass := utils.SourceFileMayHaveIdentifierInContext(ctx, createClass)
		if !hasClass && !hasCreateClass {
			return nil
		}
		ruleCtx := ctx
		pragma := reactutil.GetReactPragmaFromContext(ruleCtx)

		listeners := make(rule.RuleListeners, 3)
		if hasClass {
			onClass := func(node *ast.Node) {
				if reactutil.ExtendsReactComponent(node, pragma) || hasExplicitReactComponentJSDoc(ruleCtx, node) {
					reportComponent(ruleCtx, node)
				}
			}
			listeners[ast.KindClassDeclaration] = onClass
			listeners[ast.KindClassExpression] = onClass
		}
		if hasCreateClass {
			listeners[ast.KindObjectLiteralExpression] = func(node *ast.Node) {
				if isCreateReactClassObjectComponent(node, pragma, createClass) {
					reportComponent(ruleCtx, node)
				}
			}
		}
		return listeners
	},
}
