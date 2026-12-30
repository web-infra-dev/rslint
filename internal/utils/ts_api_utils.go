package utils

import (
	"math"
	"strconv"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/jsnum"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
)

func UnionTypeParts(t *checker.Type) []*checker.Type {
	if IsUnionType(t) {
		// Use the union accessor so Go can inline this helper and avoid
		// allocating the single-element slice for non-union types.
		return t.AsUnionType().Types()
	}
	return []*checker.Type{t}
}
func IntersectionTypeParts(t *checker.Type) []*checker.Type {
	if IsIntersectionType(t) {
		return t.Types()
	}
	return []*checker.Type{t}
}

func IsTypeFlagSet(t *checker.Type, flags checker.TypeFlags) bool {
	return t != nil && checker.Type_flags(t)&flags != 0
}

func IsIntrinsicType(t *checker.Type) bool {
	return IsTypeFlagSet(t, checker.TypeFlagsIntrinsic)
}

func IsIntrinsicErrorType(t *checker.Type) bool {
	return IsIntrinsicType(t) && t.AsIntrinsicType().IntrinsicName() == "error"
}

func IsIntrinsicVoidType(t *checker.Type) bool {
	return IsTypeFlagSet(t, checker.TypeFlagsVoid)
}

func IsUnionType(t *checker.Type) bool {
	return IsTypeFlagSet(t, checker.TypeFlagsUnion)
}
func IsIntersectionType(t *checker.Type) bool {
	return IsTypeFlagSet(t, checker.TypeFlagsIntersection)
}
func IsTypeAnyType(t *checker.Type) bool {
	return IsTypeFlagSet(t, checker.TypeFlagsAny)
}
func IsTypeUnknownType(t *checker.Type) bool {
	return IsTypeFlagSet(t, checker.TypeFlagsUnknown)
}
func IsObjectType(t *checker.Type) bool {
	return IsTypeFlagSet(t, checker.TypeFlagsObject)
}
func IsTypeReference(t *checker.Type) bool {
	return IsObjectType(t) && checker.Type_objectFlags(t)&checker.ObjectFlagsReference != 0
}
func IsTypeParameter(t *checker.Type) bool {
	return IsTypeFlagSet(t, checker.TypeFlagsTypeParameter)
}
func IsBooleanLiteralType(t *checker.Type) bool {
	return IsTypeFlagSet(t, checker.TypeFlagsBooleanLiteral)
}

// IsTrueLiteralType checks if the type is the boolean literal `true`.
// Handles both TypeFlagsBooleanLiteral (literal `true`) and TypeFlagsBoolean
// (widened boolean that is actually `true` from const narrowing).
func IsTrueLiteralType(t *checker.Type) bool {
	flags := checker.Type_flags(t)
	if flags&checker.TypeFlagsBooleanLiteral != 0 {
		val := t.AsLiteralType().Value()
		if b, ok := val.(bool); ok {
			return b
		}
		return false
	}
	// For TypeFlagsBoolean used by const narrowing (e.g., `const x = true`)
	if flags&checker.TypeFlagsBoolean != 0 && IsIntrinsicType(t) {
		return t.AsIntrinsicType().IntrinsicName() == "true"
	}
	return false
}

// IsFalseLiteralType checks if the type is the boolean literal `false`.
func IsFalseLiteralType(t *checker.Type) bool {
	flags := checker.Type_flags(t)
	if flags&checker.TypeFlagsBooleanLiteral != 0 {
		val := t.AsLiteralType().Value()
		if b, ok := val.(bool); ok {
			return !b
		}
		return false
	}
	if flags&checker.TypeFlagsBoolean != 0 && IsIntrinsicType(t) {
		return t.AsIntrinsicType().IntrinsicName() == "false"
	}
	return false
}

// IsTypeFlagSetWithUnion checks type flags, iterating through union constituents.
// This matches typescript-eslint's isTypeFlagSet which aggregates union constituent flags.
func IsTypeFlagSetWithUnion(t *checker.Type, flags checker.TypeFlags) bool {
	if !IsUnionType(t) {
		return IsTypeFlagSet(t, flags)
	}
	for _, part := range t.AsUnionType().Types() {
		if IsTypeFlagSet(part, flags) {
			return true
		}
	}
	return false
}

// IsNullableType checks if the type includes null, undefined, void, any or unknown.
// This matches typescript-eslint's isNullableType utility.
func IsNullableType(t *checker.Type) bool {
	const nullableFlags = checker.TypeFlagsAny | checker.TypeFlagsUnknown | checker.TypeFlagsNull | checker.TypeFlagsUndefined | checker.TypeFlagsVoid
	if !IsUnionType(t) {
		return IsTypeFlagSet(t, nullableFlags)
	}
	for _, part := range t.AsUnionType().Types() {
		if IsTypeFlagSet(part, nullableFlags) {
			return true
		}
	}
	return false
}

// IsPossiblyFalsy checks if any union constituent of the type could be falsy.
func IsPossiblyFalsy(t *checker.Type) bool {
	if !IsUnionType(t) {
		return t != nil && isConstituentPossiblyFalsy(t)
	}
	for _, part := range t.AsUnionType().Types() {
		if isConstituentPossiblyFalsy(part) {
			return true
		}
	}
	return false
}

// IsPossiblyTruthy checks if any union constituent of the type could be truthy.
func IsPossiblyTruthy(t *checker.Type) bool {
	if !IsUnionType(t) {
		return t != nil && isConstituentPossiblyTruthy(t)
	}
	for _, part := range t.AsUnionType().Types() {
		if isConstituentPossiblyTruthy(part) {
			return true
		}
	}
	return false
}

func GetCallSignatures(typeChecker *checker.Checker, t *checker.Type) []*checker.Signature {
	return checker.Checker_getSignaturesOfType(typeChecker, t, checker.SignatureKindCall)
}
func GetConstructSignatures(typeChecker *checker.Checker, t *checker.Type) []*checker.Signature {
	return checker.Checker_getSignaturesOfType(typeChecker, t, checker.SignatureKindConstruct)
}

// ex. getCallSignaturesOfType
func CollectAllCallSignatures(typeChecker *checker.Checker, t *checker.Type) []*checker.Signature {
	if IsUnionType(t) {
		signatures := []*checker.Signature{}
		for _, subtype := range t.Types() {
			signatures = append(signatures, GetCallSignatures(typeChecker, subtype)...)
		}
		return signatures
	}
	if IsIntersectionType(t) {
		var signatures []*checker.Signature
		for _, subtype := range t.Types() {
			sig := GetCallSignatures(typeChecker, subtype)
			if len(sig) != 0 {
				if signatures != nil {
					return []*checker.Signature{}
				}
				signatures = sig
			}
		}
		if signatures == nil {
			return []*checker.Signature{}
		}
		return signatures
	}
	return checker.Checker_getSignaturesOfType(typeChecker, t, checker.SignatureKindCall)
}

func IsSymbolFlagSet(symbol *ast.Symbol, flag ast.SymbolFlags) bool {
	return symbol != nil && symbol.Flags()&flag != 0
}

func IsCallback(
	typeChecker *checker.Checker,
	param *ast.Symbol,
	node *ast.Node,
) bool {
	t := checker.Checker_getApparentType(typeChecker, typeChecker.GetTypeOfSymbolAtLocation(param, node))

	if valueDecl := param.ValueDeclaration(); valueDecl != nil && ast.IsParameterDeclaration(valueDecl) && valueDecl.AsParameterDeclaration().DotDotDotToken != nil {
		t = checker.Checker_getIndexTypeOfType(typeChecker, t, checker.Checker_numberType(typeChecker))
		if t == nil {
			return false
		}
	}

	return HasCallableConstituent(typeChecker, t)
}

// HasCallableConstituent checks each member separately. An optional callback,
// for example, has no call signatures on the union itself.
func HasCallableConstituent(typeChecker *checker.Checker, t *checker.Type) bool {
	if IsUnionType(t) {
		for _, subType := range t.AsUnionType().Types() {
			if len(GetCallSignatures(typeChecker, subType)) != 0 {
				return true
			}
		}
		return false
	}
	return len(GetCallSignatures(typeChecker, t)) != 0
}

// TODO(note): why there is no IntersectionTypeParts
func IsThenableType(
	typeChecker *checker.Checker,
	node *ast.Node,
	t *checker.Type,
) bool {
	thenable, _ := CheckThenableType(typeChecker, node, t)
	return thenable
}

func hasThenCallbackSignature(typeChecker *checker.Checker, node *ast.Node, thenType *checker.Type) bool {
	if !IsUnionType(thenType) {
		for _, signature := range checker.Checker_getSignaturesOfType(typeChecker, thenType, checker.SignatureKindCall) {
			if params := checker.Signature_parameters(signature); len(params) != 0 && IsCallback(typeChecker, params[0], node) {
				return true
			}
		}
		return false
	}
	for _, subTypePart := range thenType.AsUnionType().Types() {
		for _, signature := range checker.Checker_getSignaturesOfType(typeChecker, subTypePart, checker.SignatureKindCall) {
			if params := checker.Signature_parameters(signature); len(params) != 0 && IsCallback(typeChecker, params[0], node) {
				return true
			}
		}
	}
	return false
}

// In tsgo's getApparentType/getPropertyOfTypeEx, these intrinsic types are
// their own apparent types and never resolve a `"then"` property.
// TypeFlagsUnknown is intentionally excluded because under
// strictNullChecks: false its apparent type is emptyObjectType, which inherits
// properties from an augmented global Object interface.
const neverThenableTypeFlags = checker.TypeFlagsVoid |
	checker.TypeFlagsUndefined |
	checker.TypeFlagsNull |
	checker.TypeFlagsNever |
	checker.TypeFlagsAny

// CheckThenableType also reports whether the check used node for a type
// lookup. Without such a lookup the result depends only on t.
func CheckThenableType(
	typeChecker *checker.Checker,
	node *ast.Node,
	t *checker.Type,
) (thenable, usedLocation bool) {
	if t == nil {
		usedLocation = true
		t = typeChecker.GetTypeAtLocation(node)
	}
	if t == nil || checker.Type_flags(t)&neverThenableTypeFlags != 0 {
		return false, usedLocation
	}
	apparent := checker.Checker_getApparentType(typeChecker, t)
	if !IsUnionType(apparent) {
		then := checker.Checker_getPropertyOfType(typeChecker, apparent, "then")
		if then == nil {
			return false, usedLocation
		}
		return hasThenCallbackSignature(typeChecker, node, typeChecker.GetTypeOfSymbolAtLocation(then, node)), true
	}
	for _, typePart := range apparent.AsUnionType().Types() {
		if checker.Type_flags(typePart)&neverThenableTypeFlags != 0 {
			continue
		}
		then := checker.Checker_getPropertyOfType(typeChecker, typePart, "then")
		if then == nil {
			continue
		}
		usedLocation = true
		if hasThenCallbackSignature(typeChecker, node, typeChecker.GetTypeOfSymbolAtLocation(then, node)) {
			return true, true
		}
	}
	return false, usedLocation
}

func GetWellKnownSymbolPropertyOfType(t *checker.Type, name string, typeChecker *checker.Checker) *ast.Symbol {
	return checker.Checker_getPropertyOfType(typeChecker, t, checker.Checker_getPropertyNameForKnownSymbolName(typeChecker, name))
}

// getChildrenFromNonJSDocNode from github.com/microsoft/TypeScript/tsc/internal/ls/utilities.go
func GetChildren(node *ast.Node, sourceFile *ast.SourceFile) []*ast.Node {
	var tokens *scanner.Scanner
	return getChildrenWithScanner(node, sourceFile, &tokens)
}

// Reset each gap to the same defaults as GetScannerForSourceFile. The scanner
// belongs to one walk; only its storage is reused, never lexical state.
func resetTokenScanner(tokens **scanner.Scanner, sourceFile *ast.SourceFile, pos int) *scanner.Scanner {
	if *tokens == nil {
		*tokens = scanner.NewScanner()
	} else {
		(*tokens).Reset()
	}
	s := *tokens
	s.SetText(sourceFile.Text())
	s.SetLanguageVariant(sourceFile.LanguageVariant)
	s.ResetPos(pos)
	s.Scan()
	return s
}

func getChildrenWithScanner(node *ast.Node, sourceFile *ast.SourceFile, tokens **scanner.Scanner) []*ast.Node {
	var childNodes []*ast.Node
	node.ForEachChild(func(child *ast.Node) bool {
		// Skip reparsed nodes (synthesized from JSDoc) as they have positions
		// in the JSDoc comment range rather than the actual code range, which
		// causes token cache parent mismatches during gap-filling.
		if child.Flags&ast.NodeFlagsReparsed != 0 {
			return false
		}
		childNodes = append(childNodes, child)
		return false
	})
	var children []*ast.Node
	pos := node.Pos()
	for _, child := range childNodes {
		if pos < child.Pos() {
			scanner := resetTokenScanner(tokens, sourceFile, pos)
			for pos < child.Pos() {
				token := scanner.Token()
				tokenFullStart := scanner.TokenFullStart()
				tokenEnd := scanner.TokenEnd()
				children = append(children, sourceFile.GetOrCreateToken(token, tokenFullStart, tokenEnd, node, ast.TokenFlagsNone))
				pos = tokenEnd
				scanner.Scan()
			}
		}
		children = append(children, child)
		pos = child.End()
	}
	if pos < node.End() {
		scanner := resetTokenScanner(tokens, sourceFile, pos)
		for pos < node.End() {
			token := scanner.Token()
			tokenFullStart := scanner.TokenFullStart()
			tokenEnd := scanner.TokenEnd()
			children = append(children, sourceFile.GetOrCreateToken(token, tokenFullStart, tokenEnd, node, ast.TokenFlagsNone))
			pos = tokenEnd
			scanner.Scan()
		}
	}
	return children
}

// IsStrictCompilerOptionEnabled resolves a strict-family option using the
// compiler's defaults and explicit overrides. TypeScript 7 enables strict
// when it is omitted.
func IsStrictCompilerOptionEnabled(
	options *core.CompilerOptions,
	option core.Tristate,
) bool {
	return options.GetStrictOptionValue(option)
}

// Port https://github.com/JoshuaKGoldberg/ts-api-utils/blob/491c0374725a5dd64632405efea101f20ed5451f/src/tokens.ts#L34
//
// Iterates over all tokens of `node`
//
// @category Nodes - Other Utilities
//
// @example
//
// declare const node: ts.Node;
//
//	forEachToken(node, (token) => {
//		console.log("Found token:", token.getText());
//	});
//
// @param node The node whose tokens should be visited
// @param callback Is called for every token contained in `node`
func ForEachToken(node *ast.Node, callback func(token *ast.Node), sourceFile *ast.SourceFile) {
	forEachToken(node, func(token *ast.Node) bool {
		callback(token)
		return false
	}, sourceFile)
}

// ForEachTokenRange iterates over every non-empty trimmed token range
// `(kind, start, end)` contained in `node` in source order, matching
// ForEachToken + TrimNodeTextRange without materializing or caching synthetic
// token AST nodes via sourceFile.GetOrCreateToken. Returning true from
// callback stops the traversal immediately.
func ForEachTokenRange(node *ast.Node, callback func(kind ast.Kind, start, end int) bool, sourceFile *ast.SourceFile) {
	if node == nil || sourceFile == nil {
		return
	}
	type item struct {
		node       *ast.Node
		kind       ast.Kind
		start, end int
	}
	var stackBuf [32]item
	stackBuf[0] = item{node: node}
	queue := stackBuf[:1]
	var tokens *scanner.Scanner
	var pos int
	scanGap := func(end int) {
		if pos >= end {
			return
		}
		resetTokenScanner(&tokens, sourceFile, pos)
		for pos < end {
			tokKind := tokens.Token()
			tokStart := tokens.TokenStart()
			tokEnd := tokens.TokenEnd()
			if tokStart < tokEnd {
				queue = append(queue, item{kind: tokKind, start: tokStart, end: tokEnd})
			}
			if tokEnd <= pos {
				break
			}
			pos = tokEnd
			tokens.Scan()
		}
	}
	appendChild := func(child *ast.Node) bool {
		if child.Flags&ast.NodeFlagsReparsed != 0 {
			return false
		}
		scanGap(child.Pos())
		queue = append(queue, item{node: child})
		pos = child.End()
		return false
	}
	for len(queue) > 0 {
		next := queue[len(queue)-1]
		queue[len(queue)-1] = item{}
		queue = queue[:len(queue)-1]
		if next.node == nil {
			if callback(next.kind, next.start, next.end) {
				return
			}
			continue
		}
		cur := next.node
		if ast.IsTokenKind(cur.Kind) {
			trimmed := TrimNodeTextRange(sourceFile, cur)
			if trimmed.Pos() < trimmed.End() && callback(cur.Kind, trimmed.Pos(), trimmed.End()) {
				return
			}
			continue
		}
		pos = cur.Pos()
		start := len(queue)
		cur.ForEachChild(appendChild)
		scanGap(cur.End())
		for left, right := start, len(queue)-1; left < right; left, right = left+1, right-1 {
			queue[left], queue[right] = queue[right], queue[left]
		}
	}
}

// forEachToken is the short-circuiting core used when a caller only needs the
// first matching token. Returning true from callback stops the traversal.
func forEachToken(node *ast.Node, callback func(token *ast.Node) bool, sourceFile *ast.SourceFile) bool {
	queue := make([]*ast.Node, 0)
	var tokens *scanner.Scanner

	for {
		if ast.IsTokenKind(node.Kind) {
			if callback(node) {
				return true
			}
		} else {
			children := getChildrenWithScanner(node, sourceFile, &tokens)
			for i := len(children) - 1; i >= 0; i-- {
				queue = append(queue, children[i])
			}
		}

		if len(queue) == 0 {
			return false
		}

		node = queue[len(queue)-1]
		queue = queue[:len(queue)-1]
	}
}

// Port https://github.com/JoshuaKGoldberg/ts-api-utils/blob/491c0374725a5dd64632405efea101f20ed5451f/src/comments.ts#L37C17-L37C31
//
// Iterates over all comments owned by `node` or its children.
//
// @category Nodes - Other Utilities
//
// @example
//
// declare const node: ts.Node;
//
//	forEachComment(node, (fullText, comment) => {
//	   console.log(`Found comment at position ${comment.pos}: '${fullText}'.`);
//	});
func ForEachComment(node *ast.Node, callback func(comment *ast.CommentRange), sourceFile *ast.SourceFile) {
	fullText := sourceFile.Text()
	if node == sourceFile.AsNode() {
		if strings.IndexByte(fullText, '/') < 0 {
			return
		}
	} else if node.Pos() < node.End() &&
		findNextCommentStartInRange(fullText, node.Pos(), node.End()) < 0 &&
		!mayStartCommentTrivia(fullText, node.End(), true) {
		// O(subtree) fast exit: any comment owned by a non-empty subtree starts
		// with "//" or "/*" inside [node.Pos(), node.End()) or in trailing trivia at node.End().
		return
	}
	forEachComment(node, func(comment *ast.CommentRange) bool {
		callback(comment)
		return false
	}, sourceFile, true)
}

// forEachComment is the short-circuiting core used when a caller only needs
// the first matching comment. Returning true from callback stops the traversal.
// Callers pre-check whether node (and its trailing trivia, if applicable) may
// contain a comment start before invoking this helper.
func forEachComment(node *ast.Node, callback func(comment *ast.CommentRange) bool, sourceFile *ast.SourceFile, includeTrailing bool) bool {
	fullText := sourceFile.Text()
	notJsx := sourceFile.LanguageVariant != core.LanguageVariantJSX
	stopped := false
	yieldComment := func(comment ast.CommentRange) bool {
		if callback(&comment) {
			stopped = true
			return false
		}
		return true
	}
	sawToken := false

	forEachCommentTokenRange(
		node,
		func(kind ast.Kind, pos, end int, parent *ast.Node) bool {
			if pos == end {
				return false
			}
			sawToken = true

			if kind != ast.KindJsxText {
				commentPos := pos
				if commentPos == 0 {
					commentPos = len(scanner.GetShebang(fullText))
				}

				if mayStartCommentTrivia(fullText, commentPos, false) {
					scanner.GetLeadingCommentRanges(commentNodeFactory, fullText, commentPos)(yieldComment)
					if stopped {
						return true
					}
				}
			}

			if (includeTrailing || end < node.End()) && (notJsx || canHaveTrailingTriviaRange(kind, end, parent)) {
				if mayStartCommentTrivia(fullText, end, true) {
					scanner.GetTrailingCommentRanges(commentNodeFactory, fullText, end)(yieldComment)
					if stopped {
						return true
					}
				}
			}
			return false
		},
		sourceFile,
		&sawToken,
		includeTrailing,
	)
	if stopped {
		return true
	}

	// A source file containing only comments has no non-empty token to own its
	// leading trivia. Ask the TypeScript scanner for that leading trivia once;
	// restricting this fallback to the SourceFile keeps subtree calls scoped to
	// their node. Files with syntax stay on the normal token-owned path above.
	if !sawToken && node == &sourceFile.Node {
		pos := len(scanner.GetShebang(fullText))
		scanner.GetLeadingCommentRanges(commentNodeFactory, fullText, pos)(yieldComment)
	}
	return stopped
}

// Port https://github.com/JoshuaKGoldberg/ts-api-utils/blob/491c0374725a5dd64632405efea101f20ed5451f/src/comments.ts#L84
//
// Exclude trailing positions that would lead to scanning for trivia inside `JsxText`.
// @internal
func canHaveTrailingTriviaRange(kind ast.Kind, end int, parent *ast.Node) bool {
	switch kind {
	case ast.KindCloseBraceToken:
		// after a JsxExpression inside a JsxElement's body can only be other JsxChild, but no trivia
		return parent.Kind != ast.KindJsxExpression || !isJsxElementOrFragment(parent.Parent)
	case ast.KindGreaterThanToken:
		switch parent.Kind {
		case ast.KindJsxClosingElement:
		case ast.KindJsxClosingFragment:
			// there's only trailing trivia if it's the end of the top element
			return !isJsxElementOrFragment(parent.Parent.Parent)
		case ast.KindJsxOpeningElement:
			// if end is not equal, this is part of the type arguments list. in all other cases it would be inside the element body
			return end != parent.End()
		case ast.KindJsxOpeningFragment:
			return false // would be inside the fragment
		case ast.KindJsxSelfClosingElement:
			// if end is not equal, this is part of the type arguments list
			// there's only trailing trivia if it's the end of the top element
			return end != parent.End() || !isJsxElementOrFragment(parent.Parent)
		}
	}

	return true
}

// Port https://github.com/JoshuaKGoldberg/ts-api-utils/blob/491c0374725a5dd64632405efea101f20ed5451f/src/comments.ts#L118
//
// Test if a node is a `JsxElement` or `JsxFragment`.
// @internal
func isJsxElementOrFragment(node *ast.Node) bool {
	return node.Kind == ast.KindJsxElement || node.Kind == ast.KindJsxFragment
}

// IsNumberLiteralZeroOrNaN checks if a number literal type value is 0 or NaN.
func IsNumberLiteralZeroOrNaN(val interface{}) bool {
	if n, ok := val.(jsnum.Number); ok {
		return n == 0 || n.IsNaN()
	}
	s := checker.ValueToString(val)
	if s == "0" || s == "-0" || s == "NaN" {
		return true
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return false
	}
	return f == 0 || math.IsNaN(f)
}

func isBigIntLiteralZero(val interface{}) bool {
	if bi, ok := val.(jsnum.PseudoBigInt); ok {
		return len(bi.Base10Value) == 0 || (!bi.Negative && bi.Base10Value == "0")
	}
	return checker.ValueToString(val) == "0n"
}

func isConstituentPossiblyFalsy(t *checker.Type) bool {
	flags := checker.Type_flags(t)
	if flags&(checker.TypeFlagsAny|checker.TypeFlagsUnknown) != 0 {
		return true
	}
	if flags&checker.TypeFlagsTypeVariable != 0 {
		return true
	}
	if flags&checker.TypeFlagsNever != 0 {
		return false
	}
	if flags&(checker.TypeFlagsNull|checker.TypeFlagsUndefined|checker.TypeFlagsVoid) != 0 {
		return true
	}
	if flags&checker.TypeFlagsBooleanLike != 0 {
		if IsTrueLiteralType(t) {
			return false // `true` literal is never falsy
		}
		if IsFalseLiteralType(t) {
			return true // `false` literal is always falsy
		}
		return true // general `boolean` is possibly falsy
	}
	if flags&checker.TypeFlagsStringLiteral != 0 {
		if s, ok := t.AsLiteralType().Value().(string); ok {
			return s == ""
		}
		return false
	}
	if flags&checker.TypeFlagsString != 0 {
		return true
	}
	if flags&checker.TypeFlagsNumberLiteral != 0 {
		return IsNumberLiteralZeroOrNaN(t.AsLiteralType().Value())
	}
	if flags&checker.TypeFlagsNumber != 0 {
		return true
	}
	if flags&checker.TypeFlagsBigIntLiteral != 0 {
		return isBigIntLiteralZero(t.AsLiteralType().Value())
	}
	if flags&checker.TypeFlagsBigInt != 0 {
		return true
	}
	if flags&checker.TypeFlagsEnumLiteral != 0 {
		return true
	}
	if flags&checker.TypeFlagsUnion != 0 {
		return IsPossiblyFalsy(t)
	}
	if flags&checker.TypeFlagsIntersection != 0 {
		return Some(t.Types(), isConstituentPossiblyFalsy)
	}
	return false
}

func isConstituentPossiblyTruthy(t *checker.Type) bool {
	flags := checker.Type_flags(t)
	if flags&(checker.TypeFlagsAny|checker.TypeFlagsUnknown) != 0 {
		return true
	}
	if flags&checker.TypeFlagsTypeVariable != 0 {
		return true
	}
	if flags&checker.TypeFlagsNever != 0 {
		return false
	}
	if flags&(checker.TypeFlagsNull|checker.TypeFlagsUndefined|checker.TypeFlagsVoid) != 0 {
		return false
	}
	if flags&checker.TypeFlagsBooleanLike != 0 {
		if IsFalseLiteralType(t) {
			return false // `false` literal is never truthy
		}
		if IsTrueLiteralType(t) {
			return true // `true` literal is always truthy
		}
		return true // general `boolean` is possibly truthy
	}
	if flags&checker.TypeFlagsStringLiteral != 0 {
		if s, ok := t.AsLiteralType().Value().(string); ok {
			return s != ""
		}
		return true
	}
	if flags&checker.TypeFlagsString != 0 {
		return true
	}
	if flags&checker.TypeFlagsNumberLiteral != 0 {
		return !IsNumberLiteralZeroOrNaN(t.AsLiteralType().Value())
	}
	if flags&checker.TypeFlagsNumber != 0 {
		return true
	}
	if flags&checker.TypeFlagsBigIntLiteral != 0 {
		return !isBigIntLiteralZero(t.AsLiteralType().Value())
	}
	if flags&checker.TypeFlagsBigInt != 0 {
		return true
	}
	if flags&checker.TypeFlagsEnumLiteral != 0 {
		return true
	}
	if flags&checker.TypeFlagsUnion != 0 {
		return IsPossiblyTruthy(t)
	}
	if flags&checker.TypeFlagsIntersection != 0 {
		return Every(t.Types(), isConstituentPossiblyTruthy)
	}
	return true
}

// This is a conservative rejection filter, not a comment lexer. Unknown
// non-ASCII trivia goes to the TypeScript scanner unchanged.
func mayStartCommentTrivia(text string, pos int, trailing bool) bool {
	// Bound the lookahead so long trivia is scanned only by TypeScript.
	// Exhausting this budget delegates to the scanner; it never rejects trivia.
	const maxTriviaLookahead = 8
	for inspected := 0; inspected < maxTriviaLookahead && pos >= 0 && pos < len(text); inspected++ {
		switch text[pos] {
		case ' ', '\t', '\v', '\f':
			pos++
		case '\r', '\n':
			if trailing {
				return false
			}
			pos++
		case '/':
			return pos+1 < len(text) && (text[pos+1] == '/' || text[pos+1] == '*')
		default:
			return text[pos] >= 0x80
		}
	}
	return pos >= 0 && pos < len(text)
}

// findNextCommentStartInRange returns the byte offset of the first `//` or `/*`
// whose opening `/` lies in [from, limit) in text, or -1 if none exists.
func findNextCommentStartInRange(text string, from, limit int) int {
	if from < 0 {
		from = 0
	}
	if limit > len(text) {
		limit = len(text)
	}
	for from < limit {
		offset := strings.IndexByte(text[from:limit], '/')
		if offset < 0 {
			return -1
		}
		slash := from + offset
		if slash+1 < len(text) && (text[slash+1] == '/' || text[slash+1] == '*') {
			return slash
		}
		from = slash + 1
	}
	return -1
}

// findNextCommentStart returns the byte offset of the first `//` or `/*` at or
// after from in text, or -1 if none exists.
func findNextCommentStart(text string, from int) int {
	return findNextCommentStartInRange(text, from, len(text))
}

// A comment visitor needs token ranges and their AST owners, not token nodes.
// Gap scans reset lexical state. The explicit stack preserves deep-tree safety.
// A monotonic cursor bounded to [root.Pos(), searchLimit) tracks the next `//`
// or `/*` byte offset so subtrees and gaps with neither internal comment starts
// nor trailing comment trivia are pruned in O(1) without scanning past
// root.End() on subtree calls, while preserving sawToken for non-empty code
// ranges. Returning true from callback stops the traversal immediately.
func forEachCommentTokenRange(root *ast.Node, callback func(ast.Kind, int, int, *ast.Node) bool, sourceFile *ast.SourceFile, sawToken *bool, includeTrailing bool) {
	fullText := sourceFile.Text()
	searchLimit := len(fullText)
	if root != sourceFile.AsNode() && root.End() < searchLimit {
		searchLimit = root.End()
	}
	hasTrailing := includeTrailing && root != sourceFile.AsNode() && mayStartCommentTrivia(fullText, searchLimit, true)
	nextComment := func(from int) int {
		if pos := findNextCommentStartInRange(fullText, from, searchLimit); pos >= 0 {
			return pos
		}
		if hasTrailing {
			return searchLimit
		}
		return -1
	}
	nextCommentStart := nextComment(root.Pos())
	if nextCommentStart < 0 {
		return
	}

	type item struct {
		node, parent *ast.Node
		kind         ast.Kind
		pos, end     int
	}
	var stackBuf [32]item
	stackBuf[0] = item{node: root}
	queue := stackBuf[:1]
	var tokens *scanner.Scanner
	var parent *ast.Node
	var pos int

	hasTrailingAt := func(end int) bool {
		return (end < searchLimit || hasTrailing) && mayStartCommentTrivia(fullText, end, true)
	}
	advanceCommentCursor := func(from int) {
		if nextCommentStart >= 0 && from > nextCommentStart {
			nextCommentStart = nextComment(from)
		}
	}
	scanGap := func(end int) {
		if pos >= end {
			return
		}
		if end <= nextCommentStart && !hasTrailingAt(end) {
			*sawToken = true
			pos = end
			return
		}
		resetTokenScanner(&tokens, sourceFile, pos)
		for pos < end {
			queue = append(queue, item{parent: parent, kind: tokens.Token(), pos: tokens.TokenFullStart(), end: tokens.TokenEnd()})
			pos = tokens.TokenEnd()
			tokens.Scan()
		}
	}
	appendChild := func(child *ast.Node) bool {
		if child.Flags&ast.NodeFlagsReparsed != 0 {
			return false
		}
		scanGap(child.Pos())
		if child.End() > nextCommentStart || hasTrailingAt(child.End()) {
			queue = append(queue, item{node: child})
		} else if child.Pos() < child.End() {
			*sawToken = true
		}
		pos = child.End()
		return false
	}
	for len(queue) > 0 {
		next := queue[len(queue)-1]
		queue[len(queue)-1] = item{}
		queue = queue[:len(queue)-1]
		if next.node == nil {
			advanceCommentCursor(next.pos)
			if nextCommentStart < 0 {
				if next.pos < next.end {
					*sawToken = true
				}
				return
			}
			if next.end <= nextCommentStart && !hasTrailingAt(next.end) {
				if next.pos < next.end {
					*sawToken = true
				}
				continue
			}
			if callback(next.kind, next.pos, next.end, next.parent) {
				return
			}
			continue
		}
		node := next.node
		advanceCommentCursor(node.Pos())
		if nextCommentStart < 0 {
			if node != root && node.Pos() < node.End() {
				*sawToken = true
			}
			return
		}
		if node != root && node.End() <= nextCommentStart && !hasTrailingAt(node.End()) {
			if node.Pos() < node.End() {
				*sawToken = true
			}
			continue
		}
		if ast.IsTokenKind(node.Kind) {
			if callback(node.Kind, node.Pos(), node.End(), node.Parent) {
				return
			}
			continue
		}
		parent, pos = node, node.Pos()
		start := len(queue)
		node.ForEachChild(appendChild)
		scanGap(node.End())
		for left, right := start, len(queue)-1; left < right; left, right = left+1, right-1 {
			queue[left], queue[right] = queue[right], queue[left]
		}
	}
}
