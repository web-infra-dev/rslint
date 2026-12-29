package unicornutil

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

// ValueTypeAnnotation reads authored annotations through tsgo's AST, retaining
// JSDoc unknown types and optional parameter metadata so static folding cannot
// bypass them.
func ValueTypeAnnotation(ctx rule.RuleContext, declaration *ast.Node) (*ast.Node, bool) {
	return valueTypeAnnotation(ctx, declaration, false)
}

func hasNativeQuestionToken(node *ast.Node) bool {
	if node == nil {
		return false
	}
	token := node.QuestionToken()
	return token != nil && !utils.IsJSDocSyntaxNode(token)
}

// hasExplicitTSAssertion reports whether node is wrapped in a TypeScript `as`
// or `<T>` assertion, ignoring JSDoc `@type` casts reparsed in `.js` files.
func hasExplicitTSAssertion(node *ast.Node) bool {
	if node == nil {
		return false
	}
	node = ast.SkipOuterExpressions(node, ast.OEKParentheses|ast.OEKNonNullAssertions|ast.OEKSatisfies|ast.OEKExpressionsWithTypeArguments)
	return node != nil && ast.IsAssertionExpression(node) && utils.ESTreeType(node) != nil
}

func valueTypeAnnotation(ctx rule.RuleContext, declaration *ast.Node, recoverJSDoc bool) (annotation *ast.Node, optional bool) {
	if declaration == nil {
		return nil, false
	}
	nativeOptional := hasNativeQuestionToken(declaration)
	if native := ast.GetTypeAnnotationNode(declaration); native != nil && !utils.IsJSDocSyntaxNode(native) {
		return native, nativeOptional
	}

	switch declaration.Kind {
	case ast.KindParameter:
		if !ast.IsIdentifier(declaration.Name()) {
			return nil, nativeOptional
		}
		inlineDoc, inlineSource := closestJSDocComment(ctx, declaration, false)
		inlineType := uniqueJSDocTypeTag(inlineDoc, inlineSource, declaration, recoverJSDoc)

		namedDoc, namedSource := closestJSDocComment(ctx, declaration.Parent, true)
		namedType, namedOptional := uniqueJSDocParamTag(namedDoc, declaration.Name().Text(), namedSource, declaration, recoverJSDoc)

		annotation = inlineType
		if annotation == nil {
			annotation = namedType
		}
		if annotation == nil {
			return nil, nativeOptional
		}
		inlineOptional := inlineType != nil && ast.IsJSDocOptionalType(inlineType)
		optional = nativeOptional || inlineOptional || namedOptional
		if ast.IsJSDocOptionalType(annotation) {
			annotation = annotation.Type()
		}
		return annotation, optional
	case ast.KindVariableDeclaration:
		// TypeScript assertions on a variable initializer take precedence over
		// binding JSDoc `@type` annotations (matching Unicorn's jsdoc-type.js).
		if hasExplicitTSAssertion(declaration.Initializer()) {
			return nil, false
		}
		doc, source := closestJSDocComment(ctx, declaration, true)
		annotation = uniqueJSDocTypeTag(doc, source, declaration, recoverJSDoc)
		if annotation == nil {
			return nil, false
		}
		optional = ast.IsJSDocOptionalType(annotation)
		if optional {
			annotation = annotation.Type()
		}
		return annotation, optional

	default:
		if ast.IsFunctionLike(declaration) {
			doc, source := closestJSDocComment(ctx, declaration, true)
			return uniqueJSDocReturnTag(doc, declaration.Kind == ast.KindGetAccessor, source, declaration, recoverJSDoc), false
		}
		return nil, nativeOptional
	}
}

// UnmodifiedFunctionValue finds a local callable whose authored return type can
// be used without a checker. A nil function with ok set can still have a JSDoc
// callable annotation on the binding. Pass a symbol with one declaration.
func UnmodifiedFunctionValue(ctx rule.RuleContext, symbol *ast.Symbol) (function *ast.Node, ok bool) {
	declaration := symbol.Declarations()[0]
	if declaration.Kind != ast.KindFunctionDeclaration && utils.ESTreeType(declaration) != nil {
		return nil, false
	}
	for _, reference := range ctx.Refs.References(symbol) {
		if reference != declaration.Name() && utils.IsWriteReference(reference) {
			return nil, false
		}
	}
	switch declaration.Kind {
	case ast.KindFunctionDeclaration:
		function = declaration
	case ast.KindVariableDeclaration:
		rawInit := declaration.AsVariableDeclaration().Initializer
		if rawInit != nil && isAsyncOrGenerator(ast.SkipOuterExpressions(rawInit, allTSExpressionWrappers)) {
			return nil, false
		}
		initializer := unwrapFactoryInitializer(rawInit)
		if initializer != nil && (initializer.Kind == ast.KindFunctionExpression || initializer.Kind == ast.KindArrowFunction) {
			function = initializer
		}
	case ast.KindParameter:
		rawInit := declaration.Initializer()
		if rawInit != nil {
			unwrapped := ast.SkipOuterExpressions(rawInit, allTSExpressionWrappers)
			if isAsyncOrGenerator(unwrapped) || hasExplicitTSAssertion(rawInit) ||
				(unwrapped != nil && ast.IsFunctionLike(unwrapped) && utils.ESTreeType(unwrapped) != nil) {
				return nil, false
			}
		}
	}
	if function != nil && (isAsyncOrGenerator(function) || len(utils.ESTreeTypeParameters(function)) != 0) {
		return nil, false
	}
	return function, true
}

func isAsyncOrGenerator(function *ast.Node) bool {
	if function == nil || !ast.IsFunctionLike(function) {
		return false
	}
	body := function.BodyData()
	return ast.HasSyntacticModifier(function, ast.ModifierFlagsAsync) || (body != nil && body.AsteriskToken != nil)
}

// classifyCallableReturnType handles JSDoc function types and call signatures.
func classifyCallableReturnType(annotation *ast.Node, classify func(*ast.Node) TypeClass) TypeClass {
	if annotation == nil {
		return TypeUnknown
	}
	annotation = ast.SkipTypeParentheses(annotation)
	switch annotation.Kind {
	case ast.KindJSDocNonNullableType:
		return classifyCallableReturnType(annotation.Type(), classify)
	case ast.KindFunctionType:
		if len(annotation.TypeParameters()) != 0 {
			return TypeUnknown
		}
		return classify(annotation.Type())
	case ast.KindTypeLiteral:
		var classes []TypeClass
		for _, member := range annotation.AsTypeLiteralNode().Members.Nodes {
			if member.Kind == ast.KindCallSignature {
				if len(member.TypeParameters()) != 0 {
					classes = append(classes, TypeUnknown)
					continue
				}
				classes = append(classes, classify(member.Type()))
			}
		}
		if len(classes) > 0 {
			return combineTypeClassUnion(classes)
		}
	case ast.KindUnionType:
		var classes []TypeClass
		for _, member := range annotation.AsUnionTypeNode().Types.Nodes {
			classes = append(classes, classifyCallableReturnType(member, classify))
		}
		if len(classes) > 0 {
			return combineTypeClassUnion(classes)
		}
	case ast.KindIntersectionType:
		var classes []TypeClass
		var visit func(*ast.Node)
		visit = func(member *ast.Node) {
			member = ast.SkipTypeParentheses(member)
			if member.Kind == ast.KindJSDocNonNullableType {
				visit(member.Type())
				return
			}
			if member.Kind == ast.KindIntersectionType {
				for _, part := range member.AsIntersectionTypeNode().Types.Nodes {
					visit(part)
				}
				return
			}
			if isJSDocNonCallableIntersectionObject(member) {
				return
			}
			classes = append(classes, classifyCallableReturnType(member, classify))
		}
		visit(annotation)
		if len(classes) > 0 {
			return combineTypeClassUnion(classes)
		}
	}
	return TypeUnknown
}

// HasJSDocTypeReference reports an authored JSDoc type through an alias or a
// larger expression. Traverse runtime children using tsgo and the reference
// store, excluding property names, type syntax, and unevaluated function bodies.
func HasJSDocTypeReference(ctx rule.RuleContext, node *ast.Node, visited map[*ast.Symbol]bool) bool {
	node = utils.SkipAssertionsAndParens(node)
	if node == nil || ast.IsTypeNode(node) || ast.IsFunctionLike(node) || ast.IsClassLike(node) {
		return false
	}
	if ast.IsIdentifier(node) {
		if ctx.Refs == nil || utils.IsNonReferenceIdentifier(node) {
			return false
		}
		symbol := ctx.Refs.ResolveInFile(node)
		if symbol == nil || len(symbol.Declarations()) != 1 {
			return false
		}
		declaration := symbol.Declarations()[0]
		if annotation, _ := ValueTypeAnnotation(ctx, declaration); annotation != nil && utils.IsJSDocSyntaxNode(annotation) {
			return true
		}
		if visited[symbol] {
			return false
		}
		visited[symbol] = true
		return declaration.Kind == ast.KindVariableDeclaration && HasJSDocTypeReference(ctx, declaration.AsVariableDeclaration().Initializer, visited)
	}
	return node.ForEachChild(func(child *ast.Node) bool { return HasJSDocTypeReference(ctx, child, visited) })
}

// CallableReturnTypeAnnotation reads the return type authored on a function
// or on a binding annotated as a function.
func CallableReturnTypeAnnotation(ctx rule.RuleContext, declaration *ast.Node) *ast.Node {
	if declaration == nil {
		return nil
	}
	if ast.IsParameterDeclaration(declaration) {
		annotation, optional := valueTypeAnnotation(ctx, declaration, true)
		if optional {
			return nil
		}
		return callableBindingReturnType(annotation)
	}
	if ast.IsVariableDeclaration(declaration) {
		if annotation := utils.ESTreeType(declaration); annotation != nil {
			if hasNativeQuestionToken(declaration) {
				return nil
			}
			return callableBindingReturnType(annotation)
		}
		init := unwrapFactoryInitializer(declaration.Initializer())
		if init != nil && ast.IsFunctionLike(init) {
			if len(utils.ESTreeTypeParameters(init)) != 0 {
				return nil
			}
			if ret := utils.ESTreeType(init); ret != nil {
				return ret
			}
		}
		annotation, optional := valueTypeAnnotation(ctx, declaration, true)
		if annotation != nil {
			if optional {
				return nil
			}
			return callableBindingReturnType(annotation)
		}
		if init != nil && ast.IsFunctionLike(init) {
			return CallableReturnTypeAnnotation(ctx, init)
		}
		return nil
	}
	if ast.IsFunctionLike(declaration) {
		if annotation := utils.ESTreeType(declaration); annotation != nil {
			return annotation
		}
		// A native TypeScript annotation on an owning variable or property takes
		// precedence over JSDoc @returns on the enclosing statement.
		for owner := declaration; owner != nil; owner = nextJSDocOwner(owner) {
			if (ast.IsVariableDeclaration(owner) || ast.IsPropertyDeclaration(owner)) &&
				utils.ESTreeType(owner) != nil {
				return nil
			}
		}
		doc, source := closestJSDocComment(ctx, declaration, true)
		return uniqueJSDocReturnTag(doc, declaration.Kind == ast.KindGetAccessor, source, declaration, true)
	}
	return nil
}

func callableBindingReturnType(node *ast.Node) *ast.Node {
	if node == nil {
		return nil
	}
	node = ast.SkipTypeParentheses(node)
	if ast.IsFunctionTypeNode(node) {
		if len(node.TypeParameters()) != 0 {
			return nil
		}
		return node.Type()
	}
	if !utils.IsJSDocSyntaxNode(node) {
		return nil
	}
	var returns []*ast.Node
	if !collectJSDocCallableReturns(node, &returns, false) || len(returns) == 0 {
		return nil
	}
	if len(returns) == 1 {
		return returns[0]
	}
	// Any overload may supply the result, so classify these as a union.
	factory := ast.NewNodeFactory(ast.NodeFactoryHooks{})
	union := factory.NewUnionTypeNode(factory.NewNodeList(returns))
	union.Flags |= ast.NodeFlagsJSDoc
	return union
}

func collectJSDocCallableReturns(node *ast.Node, returns *[]*ast.Node, inIntersection bool) bool {
	if node == nil {
		return false
	}
	node = ast.SkipTypeParentheses(node)
	switch node.Kind {
	case ast.KindJSDocNonNullableType:
		return collectJSDocCallableReturns(node.Type(), returns, inIntersection)
	case ast.KindFunctionType:
		if len(node.TypeParameters()) != 0 {
			return false
		}
		if result := node.Type(); result != nil {
			*returns = append(*returns, result)
			return true
		}
	case ast.KindUnionType, ast.KindIntersectionType:
		intersection := node.Kind == ast.KindIntersectionType
		start := len(*returns)
		invalid := node.ForEachChild(func(child *ast.Node) bool {
			return !collectJSDocCallableReturns(child, returns, intersection)
		})
		return !invalid && (len(*returns) > start || (intersection && inIntersection))
	case ast.KindTypeLiteral:
		members := node.AsTypeLiteralNode().Members.Nodes
		start := len(*returns)
		for _, member := range members {
			if member.Kind == ast.KindCallSignature {
				if len(member.TypeParameters()) != 0 || member.Type() == nil {
					return false
				}
				*returns = append(*returns, member.Type())
			}
		}
		return len(*returns) > start || (inIntersection && len(members) > 0)
	case ast.KindTypeReference:
		return inIntersection && isJSDocGenericObject(node)
	}
	return false
}

func isJSDocGenericObject(node *ast.Node) bool {
	if node == nil || !ast.IsTypeReferenceNode(node) || !utils.IsJSDocSyntaxNode(node) || len(node.TypeArguments()) == 0 {
		return false
	}
	name := node.AsTypeReferenceNode().TypeName
	return ast.IsIdentifier(name) && name.Text() == "Object"
}

func isJSDocNonCallableIntersectionObject(member *ast.Node) bool {
	if isJSDocGenericObject(member) {
		return true
	}
	if member.Kind == ast.KindTypeLiteral {
		members := member.AsTypeLiteralNode().Members.Nodes
		return len(members) > 0 && !slices.ContainsFunc(members, func(part *ast.Node) bool { return part.Kind == ast.KindCallSignature })
	}
	return false
}

func nextJSDocOwner(node *ast.Node) *ast.Node {
	origin := node
	for node != nil && node.Parent != nil {
		parent := node.Parent
		// Grouping parentheses and synthetic JSDoc cast wrappers are not AST
		// comment owners in ESTree; walk through them to the enclosing owner.
		if (parent.Kind == ast.KindParenthesizedExpression || utils.IsJSDocTypeCastWrapper(parent)) &&
			parent.Expression() == node {
			node = parent
			continue
		}
		switch parent.Kind {
		case ast.KindAsExpression, ast.KindTypeAssertionExpression,
			ast.KindNonNullExpression, ast.KindSatisfiesExpression, ast.KindExpressionWithTypeArguments:
			if parent.Expression() == node {
				return parent
			}
			return nil
		case ast.KindVariableDeclaration:
			if parent.AsVariableDeclaration().Initializer == node {
				return parent
			}
			return nil
		case ast.KindVariableDeclarationList:
			// Statement-level JSDoc only describes a single declarator.
			if len(parent.AsVariableDeclarationList().Declarations.Nodes) == 1 {
				return parent
			}
			return nil
		case ast.KindVariableStatement:
			return parent
		case ast.KindBinaryExpression:
			bin := parent.AsBinaryExpression()
			if bin.OperatorToken != nil && bin.OperatorToken.Kind == ast.KindEqualsToken && bin.Right == node {
				if exprStmt := utils.ESTreeParent(parent); exprStmt != nil && exprStmt.Kind == ast.KindExpressionStatement {
					return parent
				}
			}
			return nil
		case ast.KindExpressionStatement:
			if origin.Kind == ast.KindBinaryExpression && origin.AsBinaryExpression().OperatorToken != nil &&
				origin.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken {
				return parent
			}
			return nil
		case ast.KindPropertyAssignment, ast.KindPropertyDeclaration:
			if parent.Initializer() == node {
				return parent
			}
			return nil
		case ast.KindExportAssignment:
			if !parent.AsExportAssignment().IsExportEquals && parent.Expression() == node {
				return parent
			}
			return nil
		default:
			return nil
		}
	}
	return nil
}

func closestJSDocComment(ctx rule.RuleContext, host *ast.Node, walkOwners bool) (*ast.Node, string) {
	if ctx.SourceFile == nil {
		return nil, ""
	}
	source := ctx.SourceFile.Text()
	for owner := host; owner != nil; {
		doc, docSource, stopped := directClosestJSDocComment(ctx, owner, source)
		if stopped {
			if doc == nil || isIgnoredJSDocBlock(doc) {
				return nil, ""
			}
			return doc, docSource
		}
		if !walkOwners {
			return nil, ""
		}
		owner = nextJSDocOwner(owner)
	}
	return nil, ""
}

func directClosestJSDocComment(ctx rule.RuleContext, owner *ast.Node, source string) (doc *ast.Node, docSource string, stopped bool) {
	docs := owner.JSDoc(ctx.SourceFile)
	if ctx.Comments == nil {
		if len(docs) == 0 {
			return nil, "", false
		}
		return docs[len(docs)-1], source, true
	}
	// In tsgo, `export` and `export default` are modifiers on the declaration
	// itself rather than a separate wrapper node. Check for a JSDoc comment
	// between `export`/`default` and the declaration first so it takes priority
	// over comments before `export` (matching ESTree's `[node, exportParent]`).
	if innerStart, ok := exportModifierEnd(owner); ok {
		innerEnd := scanner.SkipTrivia(source, innerStart)
		if doc, docSource, stopped := findClosestJSDocInSpan(ctx, owner, docs, source, innerStart, innerEnd); stopped {
			return doc, docSource, true
		}
	}
	start := owner.Pos()
	end := scanner.SkipTrivia(source, start)
	return findClosestJSDocInSpan(ctx, owner, docs, source, start, end)
}

func exportModifierEnd(node *ast.Node) (int, bool) {
	if node == nil {
		return 0, false
	}
	end := -1
	for _, mod := range node.ModifierNodes() {
		if mod.Kind == ast.KindExportKeyword || mod.Kind == ast.KindDefaultKeyword {
			end = mod.End()
		}
	}
	return end, end >= 0
}

func findClosestJSDocInSpan(ctx rule.RuleContext, owner *ast.Node, docs []*ast.Node, source string, start, end int) (doc *ast.Node, docSource string, stopped bool) {
	if end <= start {
		return nil, "", false
	}
	comments := utils.CommentsInSpan(ctx.Comments.All(), start, end)
	for i := len(comments) - 1; i >= 0; i-- {
		comment := comments[i]
		if comment.Pos() < start || comment.End() > end {
			continue
		}
		if utils.IsDirectiveComment(comment.Kind, ecmascript.StringTrim(utils.CommentValue(source, comment))) {
			continue
		}
		if comment.Kind != ast.KindMultiLineCommentTrivia || comment.End()-comment.Pos() < 5 || !strings.HasPrefix(source[comment.Pos():comment.End()], "/**") {
			return nil, "", true
		}
		for j := len(docs) - 1; j >= 0; j-- {
			if docs[j].Pos() == comment.Pos() {
				return docs[j], source, true
			}
		}
		// tsgo may attach a same-line or post-export JSDoc outside owner.JSDoc.
		// Parse this comment in the owner's lexical scope.
		text := source[comment.Pos():comment.End()]
		if parsed := parseCallableJSDoc(text, owner); len(parsed) != 0 {
			return parsed[len(parsed)-1], text, true
		}
		return nil, "", true
	}
	return nil, "", false
}

func isIgnoredJSDocBlock(doc *ast.Node) bool {
	if doc == nil {
		return true
	}
	tags := doc.AsJSDoc().Tags
	if tags == nil {
		return false
	}
	for _, tag := range tags.Nodes {
		switch tag.Kind {
		case ast.KindJSDocTypedefTag, ast.KindJSDocCallbackTag, ast.KindJSDocOverloadTag:
			return true
		}
	}
	return false
}

func uniqueJSDocTypeTag(doc *ast.Node, source string, scope *ast.Node, recoverJSDoc bool) *ast.Node {
	if doc == nil || doc.AsJSDoc().Tags == nil {
		return nil
	}
	var match *ast.Node
	for _, tag := range doc.AsJSDoc().Tags.Nodes {
		if tag.Kind != ast.KindJSDocTypeTag {
			continue
		}
		if match != nil {
			return nil
		}
		match = tag
	}
	if match == nil || match.AsJSDocTypeTag().TypeExpression == nil {
		return nil
	}
	if recoverJSDoc && source != "" {
		match, _ = adaptClosureCallableTag(match, source, scope)
	}
	if expr := match.AsJSDocTypeTag().TypeExpression; expr != nil {
		return expr.Type()
	}
	return nil
}

func uniqueJSDocParamTag(doc *ast.Node, paramName, source string, scope *ast.Node, recoverJSDoc bool) (annotation *ast.Node, optional bool) {
	if doc == nil || doc.AsJSDoc().Tags == nil {
		return nil, false
	}
	var found bool
	for _, tag := range doc.AsJSDoc().Tags.Nodes {
		if tag.Kind != ast.KindJSDocParameterTag {
			continue
		}
		param := tag.AsJSDocParameterOrPropertyTag()
		if param.Name() == nil || !ast.IsIdentifier(param.Name()) {
			continue
		}
		nameText := param.Name().Text()
		if nameText != "" && nameText != paramName {
			continue
		}
		tagSource := source
		if param.TypeExpression != nil && source != "" && recoverJSDoc {
			tag, tagSource = adaptClosureCallableTag(tag, source, scope)
			param = tag.AsJSDocParameterOrPropertyTag()
		}
		if param.Name() == nil || !ast.IsIdentifier(param.Name()) || param.Name().Text() != paramName {
			continue
		}
		if !hasValidJSDocParamNameBoundary(tag, param, tagSource) {
			continue
		}
		if found {
			return nil, false
		}
		found = true
		if param.TypeExpression != nil {
			annotation = param.TypeExpression.Type()
		}
		optional = param.IsBracketed || (annotation != nil && ast.IsJSDocOptionalType(annotation))
	}
	return annotation, optional
}

func hasValidJSDocParamNameBoundary(tag *ast.Node, param *ast.JSDocParameterOrPropertyTag, source string) bool {
	if source == "" || tag == nil || param == nil || param.Name() == nil {
		return true
	}
	nameEnd := param.Name().End()
	limit := min(tag.End(), len(source))
	if nameEnd < 0 || nameEnd > limit {
		return true
	}
	rest := source[nameEnd:limit]
	if param.IsBracketed {
		for len(rest) > 0 {
			r, size := utf8.DecodeRuneInString(rest)
			if !ecmascript.IsWhiteSpaceOrLineTerminator(r) {
				break
			}
			rest = rest[size:]
		}
		if len(rest) == 0 {
			return false
		}
		switch rest[0] {
		case '=':
			return true
		case ']':
			if len(rest) == 1 {
				return true
			}
			next, _ := utf8.DecodeRuneInString(rest[1:])
			return ecmascript.IsWhiteSpaceOrLineTerminator(next)
		default:
			return false
		}
	}
	if len(rest) == 0 {
		return true
	}
	next, _ := utf8.DecodeRuneInString(rest)
	return ecmascript.IsWhiteSpaceOrLineTerminator(next)
}

func uniqueJSDocReturnTag(doc *ast.Node, allowTypeTag bool, source string, scope *ast.Node, recoverJSDoc bool) *ast.Node {
	if doc == nil || doc.AsJSDoc().Tags == nil {
		return nil
	}
	var match *ast.Node
	for _, tag := range doc.AsJSDoc().Tags.Nodes {
		if tag.Kind != ast.KindJSDocReturnTag && (!allowTypeTag || tag.Kind != ast.KindJSDocTypeTag) {
			continue
		}
		if match != nil {
			return nil
		}
		match = tag
	}
	if match == nil || match.TypeExpression() == nil {
		return nil
	}
	if recoverJSDoc && source != "" {
		match, _ = adaptClosureCallableTag(match, source, scope)
	}
	if expr := match.TypeExpression(); expr != nil {
		return expr.Type()
	}
	return nil
}

func parseCallableJSDoc(comment string, scope *ast.Node) []*ast.Node {
	file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/annotation.js", PathKey: "/annotation.js"},
		comment+"\nconst documented = 0;", core.ScriptKindJS)
	if file == nil || file.Statements == nil || len(file.Statements.Nodes) == 0 {
		return nil
	}
	docs := file.Statements.Nodes[0].JSDoc(file)
	for _, doc := range docs {
		// Resolve names in the original lexical scope.
		doc.Parent = scope
	}
	return docs
}

func adaptJSDocCastType(ctx rule.RuleContext, cast *ast.Node) *ast.Node {
	typeNode := cast.Type()
	if !utils.IsJSDocSyntaxNode(typeNode) || !containsClosureCallableType(typeNode) || cast.Parent == nil {
		return typeNode
	}
	doc, source := closestJSDocComment(ctx, cast.Parent, false)
	if adapted := uniqueJSDocTypeTag(doc, source, cast, true); adapted != nil {
		return adapted
	}
	return typeNode
}

func adaptClosureCallableTag(tag *ast.Node, source string, scope *ast.Node) (*ast.Node, string) {
	if tag == nil {
		return nil, source
	}
	switch tag.Kind {
	case ast.KindJSDocParameterTag, ast.KindJSDocTypeTag, ast.KindJSDocReturnTag:
	default:
		return tag, source
	}
	expression := tag.TypeExpression()
	if expression == nil {
		return tag, source
	}
	raw := source[expression.Pos():tag.End()]
	brace := strings.IndexByte(raw, '{')
	if brace < 0 {
		return tag, source
	}
	braced := raw[brace:]
	if !strings.Contains(braced, "function") {
		return tag, source
	}
	end := closureTypeEnd(braced)
	if end == 0 {
		return tag, source
	}
	// Call signatures preserve the grouping of Closure callables under ? and !.
	normalized, changed := normalizeClosureFunctionTypes(braced[1 : end-1])
	if !changed || strings.Contains(normalized, "*/") {
		return tag, source
	}
	prefix := source[tag.Pos() : expression.Pos()+brace]
	suffix := braced[end-1:]
	if strings.Contains(prefix, "*/") || strings.Contains(suffix, "*/") {
		return tag, source
	}
	comment := "/** " + prefix + "{" + normalized + suffix + " */"
	for _, doc := range parseCallableJSDoc(comment, scope) {
		if tags := doc.AsJSDoc().Tags; tags != nil && len(tags.Nodes) != 0 {
			if parsed := tags.Nodes[0]; parsed.Kind == tag.Kind && parsed.TypeExpression() != nil {
				return parsed, comment
			}
		}
	}
	return tag, source
}

func containsClosureCallableType(node *ast.Node) bool {
	if node == nil {
		return false
	}
	if ast.IsTypeReferenceNode(node) {
		name := node.AsTypeReferenceNode().TypeName
		if ast.IsIdentifier(name) && name.Text() == "function" {
			return true
		}
	}
	return node.ForEachChild(containsClosureCallableType)
}
