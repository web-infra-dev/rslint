package unified_signatures

import (
	_ "embed"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed unified_signatures.schema.json
var schemaJSON []byte

type unifiedSignaturesOptions struct {
	ignoreDifferentlyNamedParameters  bool
	ignoreOverloadsWithDifferentJSDoc bool
}

type unifyKind uint8

const (
	unifySingleParameterDifference unifyKind = iota
	unifyExtraParameter
	unifyAllParametersAreSame
)

type unifyResult struct {
	kind                   unifyKind
	parameter0, parameter1 *ast.Node
	extraParameter         *ast.Node
	signature0, signature1 *ast.Node
	otherSignature         *ast.Node
}

type overloadAnalyzer struct {
	ctx            rule.RuleContext
	options        unifiedSignaturesOptions
	comments       []*ast.CommentRange
	commentsLoaded bool
	tokens         *scanner.Scanner
}

var UnifiedSignaturesRule = rule.CreateRule(rule.Rule{
	Name:   "unified-signatures",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		a := &overloadAnalyzer{ctx: ctx, options: parseOptions(options)}
		a.checkScope(&ctx.SourceFile.Node)
		checkScope := func(node *ast.Node) { a.checkScope(node) }
		return rule.RuleListeners{
			ast.KindClassDeclaration:     checkScope,
			ast.KindInterfaceDeclaration: checkScope,
			ast.KindModuleBlock:          checkScope,
			ast.KindTypeLiteral:          checkScope,
		}
	},
})

func parseOptions(options []any) unifiedSignaturesOptions {
	result := unifiedSignaturesOptions{}
	if len(options) == 0 {
		return result
	}
	option, _ := options[0].(map[string]any)
	result.ignoreDifferentlyNamedParameters, _ = option["ignoreDifferentlyNamedParameters"].(bool)
	result.ignoreOverloadsWithDifferentJSDoc, _ = option["ignoreOverloadsWithDifferentJSDoc"].(bool)
	return result
}

func (a *overloadAnalyzer) checkScope(scope *ast.Node) {
	children := scopeChildren(scope)
	if len(children) < 2 {
		return
	}

	var (
		firstCandidate  *ast.Node
		overloadIndexes map[string]int
		overloads       [][]*ast.Node
	)
	for _, candidate := range children {
		if !isOverloadSignature(candidate) {
			continue
		}
		if firstCandidate == nil {
			firstCandidate = candidate
			continue
		}
		if overloadIndexes == nil {
			overloadIndexes = make(map[string]int, 4)
			if firstKey, ok := a.overloadKey(firstCandidate); ok {
				overloadIndexes[firstKey] = 0
				overloads = append(overloads, []*ast.Node{firstCandidate})
			}
		}
		if key, ok := a.overloadKey(candidate); ok {
			if index, exists := overloadIndexes[key]; exists {
				overloads[index] = append(overloads[index], candidate)
			} else {
				overloadIndexes[key] = len(overloads)
				overloads = append(overloads, []*ast.Node{candidate})
			}
		}
	}
	if len(overloads) == 0 {
		return
	}

	maxGroupSize := 0
	for _, group := range overloads {
		maxGroupSize = max(maxGroupSize, len(group))
	}
	if maxGroupSize < 2 {
		return
	}

	if a.options.ignoreOverloadsWithDifferentJSDoc && !a.commentsLoaded && a.ctx.Comments != nil {
		a.comments = a.ctx.Comments.All()
		a.commentsLoaded = true
	}

	var outerTypeParamNames map[string]struct{}
	if scope.Kind == ast.KindClassDeclaration || scope.Kind == ast.KindInterfaceDeclaration {
		outerTypeParameters := scope.TypeParameters()
		if len(outerTypeParameters) > 0 {
			outerTypeParamNames = make(map[string]struct{}, len(outerTypeParameters))
			for _, parameter := range outerTypeParameters {
				outerTypeParamNames[parameter.Name().Text()] = struct{}{}
			}
		}
	}

	// Keep ESLint's (left, right) report order. Link only signatures with
	// compatible return types, JSDoc and outer type parameter use. Reuse
	// link storage, but size each lookup table for its own group.
	var next []int
	if maxGroupSize > 2 {
		next = make([]int, maxGroupSize)
	}
	for _, group := range overloads {
		if len(group) < 2 {
			continue
		}
		// A this: void signature cannot unify with any other signature.
		// Diagnostics still use the size of the original overload group.
		onlyTwo := len(group) == 2
		group = slices.DeleteFunc(group, func(sig *ast.Node) bool {
			return isThisVoidParameter(firstParameter(sig.Parameters()))
		})
		if len(group) < 2 {
			continue
		}
		parameters := make(map[typeParameterKey]int)
		if len(group) == 2 {
			if a.signatureKey(group[0], outerTypeParamNames, parameters) == a.signatureKey(group[1], outerTypeParamNames, parameters) {
				a.checkPair(group[0], group[1], onlyTwo)
			}
			continue
		}
		heads := make(map[signatureKey]int, len(group))
		for i := len(group) - 1; i >= 0; i-- {
			key := a.signatureKey(group[i], outerTypeParamNames, parameters)
			next[i] = heads[key]
			heads[key] = i
		}
		// A successor is always strictly positive, so zero ends a chain.
		for i, left := range group {
			for j := next[i]; j != 0; j = next[j] {
				a.checkPair(left, group[j], false)
			}
		}
	}
}

// A type parameter is identified by its name and constraint. As in
// typescript-eslint, defaults do not affect overload compatibility.
type typeParameterKey struct {
	prefix           int
	name, constraint string
	hasConstraint    bool
}

type signatureKey struct {
	typeParameters     int
	returnType         string
	comment            string
	hasReturnType      bool
	usesOuterTypeParam bool
}

func (a *overloadAnalyzer) signatureKey(sig *ast.Node, outerTypeParamNames map[string]struct{}, parameters map[typeParameterKey]int) signatureKey {
	key := signatureKey{usesOuterTypeParam: signatureUsesOuterTypeParameterNames(sig, outerTypeParamNames)}
	// Give equal parameter lists the same group-local ID without
	// constructing a string key or comparing every pair of declarations.
	for _, param := range sig.TypeParameters() {
		item := typeParameterKey{prefix: key.typeParameters, name: param.Name().Text()}
		if constraint := skipParenthesizedType(param.AsTypeParameterDeclaration().Constraint); constraint != nil {
			item.hasConstraint = true
			item.constraint = typeText(a.ctx.SourceFile, constraint)
		}
		id, ok := parameters[item]
		if !ok {
			id = len(parameters) + 1
			parameters[item] = id
		}
		key.typeParameters = id
	}
	if typ := skipParenthesizedType(sig.Type()); typ != nil {
		key.hasReturnType = true
		key.returnType = typeText(a.ctx.SourceFile, typ)
	}
	if a.options.ignoreOverloadsWithDifferentJSDoc {
		key.comment = a.blockCommentValue(sig)
	}
	return key
}

func scopeChildren(scope *ast.Node) []*ast.Node {
	switch scope.Kind {
	case ast.KindSourceFile, ast.KindModuleBlock:
		return scope.Statements()
	case ast.KindClassDeclaration, ast.KindInterfaceDeclaration, ast.KindTypeLiteral:
		return scope.Members()
	default:
		return nil
	}
}

func isOverloadSignature(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindFunctionDeclaration, ast.KindMethodDeclaration, ast.KindConstructor:
		return node.Body() == nil
	case ast.KindCallSignature, ast.KindConstructSignature, ast.KindMethodSignature:
		return true
	default:
		return false
	}
}

func (a *overloadAnalyzer) overloadKey(node *ast.Node) (string, bool) {
	switch node.Kind {
	case ast.KindFunctionDeclaration:
		if name := node.Name(); name != nil {
			return name.Text(), true
		}
		if ast.HasSyntacticModifier(node, ast.ModifierFlagsDefault) {
			// Upstream falls back to the raw ESTree exporting-node type.
			return "ExportDefaultDeclaration", true
		}
		return "", false
	case ast.KindConstructor:
		// tsgo also uses KindConstructor for quoted methods such as
		// `"constructor"()`. ESTree keeps those as ordinary methods.
		return a.constructorOverloadKey(node)
	case ast.KindConstructSignature:
		return "11constructor", true
	case ast.KindCallSignature:
		return "11()", true
	case ast.KindMethodDeclaration, ast.KindMethodSignature:
		return a.methodOverloadKey(node)
	default:
		return "", false
	}
}

func (a *overloadAnalyzer) constructorOverloadKey(node *ast.Node) (string, bool) {
	parameters := node.ParameterList()
	if parameters == nil {
		return "", false
	}
	openParen := parameters.Pos() - 1
	if openParen < 0 {
		return "", false
	}
	if a.tokens == nil {
		a.tokens = scanner.NewScanner()
		a.tokens.SetText(a.ctx.SourceFile.Text())
		a.tokens.SetLanguageVariant(a.ctx.SourceFile.LanguageVariant)
	}
	a.tokens.ResetTokenState(utils.TrimNodeTextRange(a.ctx.SourceFile, node).Pos())
	var nameKind ast.Kind
	var nameText string
	for a.tokens.Scan(); a.tokens.Token() != ast.KindEndOfFile && a.tokens.TokenEnd() <= openParen; a.tokens.Scan() {
		switch a.tokens.Token() {
		case ast.KindConstructorKeyword, ast.KindIdentifier, ast.KindStringLiteral:
			// The type-parameter list belongs to the constructor name, so stop
			// recording tokens once the name has been found. Otherwise a generic
			// constructor leaves nameKind as GreaterThanToken.
			nameKind = a.tokens.Token()
			nameText = a.tokens.TokenText()
		}
		if nameKind != 0 {
			break
		}
	}

	if nameKind == ast.KindConstructorKeyword && !ast.HasSyntacticModifier(node, ast.ModifierFlagsStatic) {
		return "11constructor", true
	}
	prefix := "11"
	if ast.HasSyntacticModifier(node, ast.ModifierFlagsStatic) {
		prefix = "10"
	}
	switch nameKind {
	case ast.KindConstructorKeyword, ast.KindIdentifier:
		return prefix + "identifier_constructor", true
	case ast.KindStringLiteral:
		return prefix + nameText, true
	default:
		return "", false
	}
}

func (a *overloadAnalyzer) methodOverloadKey(node *ast.Node) (string, bool) {
	name := node.Name()
	if name == nil {
		return "", false
	}
	prefix := "11"
	computed := name.Kind == ast.KindComputedPropertyName
	if computed {
		prefix = "01"
		name = ast.SkipParentheses(name.AsComputedPropertyName().Expression)
	}
	if ast.HasSyntacticModifier(node, ast.ModifierFlagsStatic) {
		prefix = prefix[:1] + "0"
	}
	switch name.Kind {
	case ast.KindPrivateIdentifier:
		return prefix + "private_identifier_" + name.Text(), true
	case ast.KindIdentifier:
		return prefix + "identifier_" + name.Text(), true
	default:
		if computed && !utils.IsESTreeLiteralKind(name.Kind) {
			// Upstream reads Literal.raw for every other computed key. Non-literal
			// expressions have no raw value and therefore share one overload group.
			return prefix + "undefined", true
		}
		return prefix + utils.TrimmedNodeText(a.ctx.SourceFile, name), true
	}
}

func (a *overloadAnalyzer) checkPair(left, right *ast.Node, onlyTwo bool) {
	leftParams, rightParams := left.Parameters(), right.Parameters()
	if a.options.ignoreDifferentlyNamedParameters {
		for i := range min(len(leftParams), len(rightParams)) {
			if parametersHaveSameESTreeShape(leftParams[i], rightParams[i]) && staticParameterName(leftParams[i]) != staticParameterName(rightParams[i]) {
				return
			}
		}
	}
	var result unifyResult
	var ok bool
	if len(leftParams) == len(rightParams) {
		result, ok = a.signaturesHaveSameAmountOfParameters(left, right)
	} else {
		result, ok = signaturesDifferByOptionalOrRestParameter(a.ctx.SourceFile, left, right)
	}
	if ok {
		a.report(result, onlyTwo)
	}
}

func (a *overloadAnalyzer) signaturesHaveSameAmountOfParameters(left, right *ast.Node) (unifyResult, bool) {
	leftParams, rightParams := left.Parameters(), right.Parameters()
	index := firstParameterDifference(a.ctx.SourceFile, leftParams, rightParams)
	if index < 0 {
		return unifyResult{kind: unifyAllParametersAreSame, signature0: left, signature1: right}, true
	}
	for i := index + 1; i < len(leftParams); i++ {
		if !parametersAreEqual(a.ctx.SourceFile, leftParams[i], rightParams[i]) {
			return unifyResult{}, false
		}
	}
	if !parametersHaveEqualSigils(leftParams[index], rightParams[index]) || isRestParameter(leftParams[index]) {
		return unifyResult{}, false
	}
	return unifyResult{
		kind:       unifySingleParameterDifference,
		parameter0: leftParams[index],
		parameter1: rightParams[index],
		signature0: left,
		signature1: right,
	}, true
}

func signaturesDifferByOptionalOrRestParameter(sourceFile *ast.SourceFile, left, right *ast.Node) (unifyResult, bool) {
	leftParams, rightParams := left.Parameters(), right.Parameters()
	shorter, longer, shorterSignature := leftParams, rightParams, left
	if len(leftParams) > len(rightParams) {
		shorter, longer, shorterSignature = rightParams, leftParams, right
	}
	if isThisParameter(firstParameter(leftParams)) != isThisParameter(firstParameter(rightParams)) {
		return unifyResult{}, false
	}
	for i := len(shorter) + 1; i < len(longer); i++ {
		if !parameterMayBeMissing(longer[i]) {
			return unifyResult{}, false
		}
	}
	for i := range shorter {
		if !typesAreEqual(sourceFile, parameterTypeAnnotation(shorter[i]), parameterTypeAnnotation(longer[i])) {
			return unifyResult{}, false
		}
	}
	if len(shorter) > 0 && isRestParameter(shorter[len(shorter)-1]) {
		return unifyResult{}, false
	}
	return unifyResult{kind: unifyExtraParameter, extraParameter: longer[len(longer)-1], otherSignature: shorterSignature}, true
}

func (a *overloadAnalyzer) report(result unifyResult, onlyTwo bool) {
	otherLine := 0
	switch result.kind {
	case unifySingleParameterDifference:
		types := a.unifiedTypeText(parameterTypeAnnotation(result.parameter0), parameterTypeAnnotation(result.parameter1))
		if types == "" {
			return
		}
		if !onlyTwo {
			otherLine = lineOfRange(a.ctx.SourceFile, utils.TrimNodeTextRange(a.ctx.SourceFile, result.parameter0))
		}
		a.ctx.ReportNode(result.parameter1, rule.RuleMessage{
			Id:          "singleParameterDifference",
			Description: fmt.Sprintf("%s taking `%s`.", failureStringStart(otherLine), types),
		})
	case unifyExtraParameter:
		if !onlyTwo {
			otherLine = lineOfRange(a.ctx.SourceFile, signatureReportRange(a.ctx.SourceFile, result.otherSignature))
		}
		messageID, suffix := "omittingSingleParameter", " with an optional parameter."
		if isRestParameter(result.extraParameter) {
			messageID, suffix = "omittingRestParameter", " with a rest parameter."
		}
		a.ctx.ReportNode(result.extraParameter, rule.RuleMessage{Id: messageID, Description: failureStringStart(otherLine) + suffix})
	case unifyAllParametersAreSame:
		if !onlyTwo {
			otherLine = lineOfRange(a.ctx.SourceFile, signatureReportRange(a.ctx.SourceFile, result.signature0))
		}
		a.ctx.ReportRange(signatureReportRange(a.ctx.SourceFile, result.signature1), rule.RuleMessage{Id: "allParametersAreSame", Description: failureStringStart(otherLine) + " with identical parameters."})
	}
}

func signatureReportRange(sourceFile *ast.SourceFile, signature *ast.Node) core.TextRange {
	trimmed := utils.TrimNodeTextRange(sourceFile, signature)
	start := trimmed.Pos()
	// ESTree reports the inner declaration, not its ExportNamedDeclaration
	// wrapper. tsgo includes `export` in the declaration range.
	for _, modifier := range signature.ModifierNodes() {
		if modifier.Kind != ast.KindExportKeyword {
			continue
		}
		start = scanner.SkipTrivia(sourceFile.Text(), modifier.End())
		if ast.HasSyntacticModifier(signature, ast.ModifierFlagsDefault) {
			start = scanner.SkipTrivia(sourceFile.Text(), start+len("default"))
		}
	}
	if signature.Kind == ast.KindMethodDeclaration || signature.Kind == ast.KindConstructor {
		if typeParameters := signature.TypeParameterList(); typeParameters != nil && len(typeParameters.Nodes) > 0 {
			// For generic class members, typescript-eslint reports the function
			// value, which starts at the type-parameter list's opening token.
			start = typeParameters.Pos() - 1
		} else if parameters := signature.ParameterList(); parameters != nil {
			start = parameters.Pos() - 1
		}
	}
	return core.NewTextRange(start, trimmed.End())
}

func failureStringStart(otherLine int) string {
	if otherLine == 0 {
		return "These overloads can be combined into one signature"
	}
	return fmt.Sprintf("This overload and the one on line %d can be combined into one signature", otherLine)
}

func (a *overloadAnalyzer) unifiedTypeText(left, right *ast.Node) string {
	// A sole annotated type still passes through the same formatting as a
	// union member: transparent parentheses are removed, while function-like
	// types are wrapped to preserve their union spelling.
	if left == nil {
		return unionMemberText(a.ctx.SourceFile, right)
	}
	if right == nil {
		return unionMemberText(a.ctx.SourceFile, left)
	}
	members := append(unionMembers(left), unionMembers(right)...)
	unique := make([]*ast.Node, 0, len(members))
	for _, member := range members {
		duplicate := false
		for _, other := range unique {
			if typesAreEqual(a.ctx.SourceFile, member, other) {
				duplicate = true
				break
			}
		}
		if !duplicate {
			unique = append(unique, member)
		}
	}
	var text strings.Builder
	for i, member := range unique {
		// JSDoc may contain a missing type even in a valid JS file.
		// A partial union would describe a different signature.
		part := unionMemberText(a.ctx.SourceFile, member)
		if part == "" {
			return ""
		}
		if i > 0 {
			text.WriteString(" | ")
		}
		text.WriteString(part)
	}
	return text.String()
}

func unionMemberText(sourceFile *ast.SourceFile, member *ast.Node) string {
	member = skipParenthesizedType(member)
	text := typeText(sourceFile, member)
	if member.Kind == ast.KindConditionalType || member.Kind == ast.KindConstructorType || member.Kind == ast.KindFunctionType {
		return "(" + text + ")"
	}
	return text
}

func unionMembers(node *ast.Node) []*ast.Node {
	node = skipParenthesizedType(node)
	if node == nil {
		return nil
	}
	if node.Kind != ast.KindUnionType {
		return []*ast.Node{node}
	}
	result := []*ast.Node{}
	for _, member := range node.AsUnionTypeNode().Types.Nodes {
		result = append(result, unionMembers(member)...)
	}
	return result
}

func (a *overloadAnalyzer) blockCommentValue(node *ast.Node) string {
	if len(a.comments) == 0 {
		return ""
	}
	start, end := node.Pos(), scanner.SkipTrivia(a.ctx.SourceFile.Text(), node.Pos())
	// Comments are ordered by non-decreasing Pos(); binary search for the first
	// comment starting past end, then walk backwards across trivia [start, end].
	upper := sort.Search(len(a.comments), func(i int) bool {
		return a.comments[i].Pos() > end
	})
	var found *ast.CommentRange
	for i := upper - 1; i >= 0; i-- {
		comment := a.comments[i]
		if comment.Pos() < start {
			break
		}
		if comment.End() <= end && comment.Kind == ast.KindMultiLineCommentTrivia {
			found = comment
			break
		}
	}
	if found == nil {
		return ""
	}
	// Prefix distinguishes an absent comment from an explicitly empty block comment.
	return "\x00" + utils.CommentValue(a.ctx.SourceFile.Text(), found)
}

func firstParameter(parameters []*ast.Node) *ast.Node {
	if len(parameters) == 0 {
		return nil
	}
	return parameters[0]
}

func isThisParameter(parameter *ast.Node) bool {
	return parameter != nil && parameter.Name() != nil && parameter.Name().Kind == ast.KindIdentifier && parameter.Name().Text() == "this"
}

func isThisVoidParameter(parameter *ast.Node) bool {
	if !isThisParameter(parameter) {
		return false
	}
	typeNode := skipParenthesizedType(parameterTypeAnnotation(parameter))
	return typeNode != nil && typeNode.Kind == ast.KindVoidKeyword
}

func isRestParameter(parameter *ast.Node) bool {
	return parameter != nil && parameter.AsParameterDeclaration().DotDotDotToken != nil
}

func isOptionalParameter(parameter *ast.Node) bool {
	return parameter != nil && parameter.AsParameterDeclaration().QuestionToken != nil
}

func parameterMayBeMissing(parameter *ast.Node) bool {
	return isRestParameter(parameter) || isOptionalParameter(parameter)
}

func parametersHaveEqualSigils(left, right *ast.Node) bool {
	return isRestParameter(left) == isRestParameter(right) && isOptionalParameter(left) == isOptionalParameter(right)
}

func parametersHaveSameESTreeShape(left, right *ast.Node) bool {
	leftHasInitializer, rightHasInitializer := parameterHasInitializer(left), parameterHasInitializer(right)
	if leftHasInitializer || rightHasInitializer {
		return leftHasInitializer == rightHasInitializer
	}
	if isRestParameter(left) != isRestParameter(right) {
		return false
	}
	// ESTree represents both as RestElement regardless of the binding pattern
	// carried by its argument. The argument name comparison below decides
	// whether differently named rest parameters suppress the diagnostic.
	if isRestParameter(left) {
		return true
	}
	leftName, rightName := left.Name(), right.Name()
	return leftName != nil && rightName != nil && leftName.Kind == rightName.Kind
}

func parametersAreEqual(sourceFile *ast.SourceFile, left, right *ast.Node) bool {
	return parametersHaveEqualSigils(left, right) && typesAreEqual(sourceFile, parameterTypeAnnotation(left), parameterTypeAnnotation(right))
}

func parameterHasInitializer(parameter *ast.Node) bool {
	return parameter != nil && parameter.AsParameterDeclaration().Initializer != nil
}

func parameterTypeAnnotation(parameter *ast.Node) *ast.Node {
	if parameter == nil || parameterHasInitializer(parameter) {
		return nil
	}
	return parameter.Type()
}

func firstParameterDifference(sourceFile *ast.SourceFile, left, right []*ast.Node) int {
	for i := 0; i < len(left) && i < len(right); i++ {
		if !parametersAreEqual(sourceFile, left[i], right[i]) {
			return i
		}
	}
	return -1
}

func staticParameterName(parameter *ast.Node) string {
	if parameter == nil || parameterHasInitializer(parameter) || parameter.Name() == nil || parameter.Name().Kind != ast.KindIdentifier {
		return ""
	}
	return parameter.Name().Text()
}

func typesAreEqual(sourceFile *ast.SourceFile, left, right *ast.Node) bool {
	left, right = skipParenthesizedType(left), skipParenthesizedType(right)
	if left == right {
		return true
	}
	if left == nil || right == nil {
		return false
	}
	return typeText(sourceFile, left) == typeText(sourceFile, right)
}

func typeText(sourceFile *ast.SourceFile, node *ast.Node) string {
	// Preserve scanner-based recovery and JSDoc trivia rules.
	if ast.NodeIsMissing(node) {
		return ""
	}
	if ast.NodeIsSynthesized(node) ||
		node.Flags&ast.NodeFlagsJSDoc != 0 ||
		(node.Kind >= ast.KindFirstJSDocNode && node.Kind <= ast.KindLastJSDocNode) {
		return utils.TrimmedNodeText(sourceFile, node)
	}
	start := scanner.GetTokenPosOfNode(node, sourceFile, false)
	return sourceFile.Text()[start:node.End()]
}

func skipParenthesizedType(node *ast.Node) *ast.Node {
	for node != nil && node.Kind == ast.KindParenthesizedType {
		node = node.AsParenthesizedTypeNode().Type
	}
	return node
}

func signatureUsesOuterTypeParameterNames(signature *ast.Node, names map[string]struct{}) bool {
	if len(names) == 0 {
		return false
	}
	for _, parameter := range signature.Parameters() {
		if typeContainsTypeParameter(parameterTypeAnnotation(parameter), names) {
			return true
		}
	}
	return false
}

func typeContainsTypeParameter(typeNode *ast.Node, names map[string]struct{}) bool {
	if typeNode == nil {
		return false
	}
	switch typeNode.Kind {
	case ast.KindTypeReference:
		typeName := typeNode.AsTypeReferenceNode().TypeName
		if typeName.Kind == ast.KindIdentifier {
			_, ok := names[typeName.Text()]
			return ok
		}
	case ast.KindArrayType:
		return typeContainsTypeParameter(typeNode.AsArrayTypeNode().ElementType, names)
	case ast.KindTypeOperator:
		return typeContainsTypeParameter(typeNode.AsTypeOperatorNode().Type, names)
	case ast.KindParenthesizedType:
		return typeContainsTypeParameter(typeNode.AsParenthesizedTypeNode().Type, names)
	case ast.KindMappedType:
		mappedType := typeNode.AsMappedTypeNode()
		return mappedType != nil && typeContainsTypeParameter(mappedType.Type, names)
	}
	return false
}

func lineOfRange(sourceFile *ast.SourceFile, textRange core.TextRange) int {
	return scanner.ComputeLineOfPosition(sourceFile.ECMALineMap(), textRange.Pos()) + 1
}
