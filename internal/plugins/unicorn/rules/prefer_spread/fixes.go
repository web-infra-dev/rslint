package prefer_spread

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

type concatArgument struct {
	raw            *ast.Node
	inner          *ast.Node
	isArrayLiteral bool
	isSpreadable   bool
	testArgument   bool
}

type concatFixContext struct {
	sf                    *ast.SourceFile
	comments              []*ast.CommentRange
	call                  unicornutil.DotMethodCall
	innerObj              *ast.Node
	isArrayReceiver       bool
	arrayHasTrailingComma bool
	callRange             core.TextRange
	objRange              core.TextRange
	needSemi              bool
}

func newConcatFixContext(sf *ast.SourceFile, comments []*ast.CommentRange, call unicornutil.DotMethodCall) concatFixContext {
	innerObj := utils.ESTreeRuntimeExpression(call.Object)
	isArrayReceiver := innerObj != nil && innerObj.Kind == ast.KindArrayLiteralExpression
	fc := concatFixContext{
		sf:              sf,
		comments:        comments,
		call:            call,
		innerObj:        innerObj,
		isArrayReceiver: isArrayReceiver,
	}
	if isArrayReceiver {
		_, fc.arrayHasTrailingComma = arrayLiteralTrailingComma(sf, comments, innerObj)
	} else {
		fc.callRange = trimmedRange(sf, call.Call)
		fc.objRange = trimmedRange(sf, call.Object)
		fc.needSemi = unicornutil.NeedsSemicolonBefore(sf, call.Call, "[")
	}
	return fc
}

func trimmedRange(sf *ast.SourceFile, node *ast.Node) core.TextRange {
	return core.NewTextRange(scanner.GetTokenPosOfNode(node, sf, false), node.End())
}

func wouldRemoveComments(comments []*ast.CommentRange, replaced core.TextRange, preserved ...core.TextRange) bool {
	if len(comments) == 0 {
		return false
	}
	for _, comment := range utils.CommentsInSpan(comments, replaced.Pos(), replaced.End()) {
		if comment.Pos() < replaced.Pos() || comment.End() > replaced.End() {
			continue
		}
		kept := false
		for _, keptRange := range preserved {
			if comment.Pos() >= keptRange.Pos() && comment.End() <= keptRange.End() {
				kept = true
				break
			}
		}
		if !kept {
			return true
		}
	}
	return false
}

func hasArrayHoles(arrayLit *ast.Node) bool {
	for _, elem := range arrayLit.AsArrayLiteralExpression().Elements.Nodes {
		if elem.Kind == ast.KindOmittedExpression {
			return true
		}
	}
	return false
}

func arrayLiteralTrailingComma(sf *ast.SourceFile, comments []*ast.CommentRange, arrayLit *ast.Node) (int, bool) {
	if ast.IsEmptyArrayLiteral(arrayLit) {
		return 0, false
	}
	arrayRange := trimmedRange(sf, arrayLit)
	if !utils.HasCommentInSpan(comments, arrayRange.Pos()+1, arrayRange.End()-1) {
		end := ecmascript.SkipTrailingWhitespace(sf.Text(), arrayRange.Pos()+1, arrayRange.End()-1)
		if end > arrayRange.Pos()+1 && sf.Text()[end-1] == ',' {
			return end - 1, true
		}
		return 0, false
	}
	prev, ok := utils.PreviousTokenBefore(sf, arrayLit, arrayRange.End()-1)
	if !ok || prev.Kind != ast.KindCommaToken {
		return 0, false
	}
	return prev.Start, true
}

func isArrayLiteralOuterCommentsPreservable(sf *ast.SourceFile, comments []*ast.CommentRange, rawArg, innerArg *ast.Node) bool {
	if rawArg == innerArg || hasArrayHoles(innerArg) || len(comments) == 0 {
		return false
	}
	rawRange := trimmedRange(sf, rawArg)
	innerRange := trimmedRange(sf, innerArg)
	return utils.HasCommentInSpan(comments, rawRange.Pos(), innerRange.Pos()) ||
		utils.HasCommentInSpan(comments, innerRange.End(), rawRange.End())
}

func getArrayLiteralElementsText(sf *ast.SourceFile, comments []*ast.CommentRange, arrayLit *ast.Node, keepTrailingComma bool) string {
	arrayRange := trimmedRange(sf, arrayLit)
	if !keepTrailingComma {
		if commaStart, ok := arrayLiteralTrailingComma(sf, comments, arrayLit); ok {
			return sf.Text()[arrayRange.Pos()+1 : commaStart]
		}
	}
	return sf.Text()[arrayRange.Pos()+1 : arrayRange.End()-1]
}

func shouldSuggestSpread(ctx rule.RuleContext, callNode, arrayNode *ast.Node) bool {
	if ast.IsSourceFileJS(ctx.SourceFile) {
		return false
	}
	if arrayNode == nil {
		return true
	}
	arrayExpr := utils.ESTreeRuntimeExpression(arrayNode)
	if arrayExpr == nil || !ast.IsIdentifier(arrayExpr) {
		return true
	}
	parent := utils.ESTreeParent(callNode)
	if parent == nil || parent.Kind != ast.KindVariableDeclaration {
		return true
	}
	vd := parent.AsVariableDeclaration()
	if vd == nil || utils.ESTreeRuntimeExpression(vd.Initializer) != callNode ||
		vd.Name() == nil || !ast.IsIdentifier(vd.Name()) || utils.ESTreeType(parent) != nil {
		return true
	}
	if ctx.TypeChecker == nil {
		return true
	}
	chk := ctx.TypeChecker
	callType := chk.GetTypeAtLocation(callNode)
	sourceType := chk.GetTypeAtLocation(arrayNode)
	if callType == nil || sourceType == nil {
		return true
	}
	sym := checker.Type_symbol(callType)
	if !checker.Checker_isArrayType(chk, callType) ||
		sym == nil || sym.Name() != "Array" ||
		!typeutil.IsSymbolFromDefaultLibrary(lintprogram.FromContext(&ctx), sym) ||
		!checker.Checker_isArrayOrTupleType(chk, sourceType) {
		return true
	}
	numberType := checker.Checker_numberType(chk)
	callIndexType := checker.Checker_getIndexTypeOfType(chk, callType, numberType)
	sourceIndexType := checker.Checker_getIndexTypeOfType(chk, sourceType, numberType)
	return callIndexType != sourceIndexType
}

func wrapSpreadEdit(ctx rule.RuleContext, callNode, arrayNode *ast.Node, fixes []rule.RuleFix) ([]rule.RuleFix, []rule.RuleSuggestion) {
	if len(fixes) == 0 {
		return nil, nil
	}
	if shouldSuggestSpread(ctx, callNode, arrayNode) {
		return nil, []rule.RuleSuggestion{{
			Message:  msgSuggestionSpread,
			FixesArr: fixes,
		}}
	}
	return fixes, nil
}

func buildArrayFromEdit(ctx rule.RuleContext, callNode, firstArg *ast.Node) ([]rule.RuleFix, []rule.RuleSuggestion) {
	sf := ctx.SourceFile
	innerArg := utils.ESTreeRuntimeExpression(firstArg)
	var preservedRange core.TextRange
	if innerArg != nil && innerArg.Kind == ast.KindArrayLiteralExpression {
		preservedRange = trimmedRange(sf, innerArg)
	} else {
		preservedRange = trimmedRange(sf, firstArg)
	}
	callRange := trimmedRange(sf, callNode)
	if wouldRemoveComments(ctx.Comments.All(), callRange, preservedRange) {
		return nil, nil
	}

	var replacement string
	if innerArg != nil && innerArg.Kind == ast.KindArrayLiteralExpression && !hasArrayHoles(innerArg) {
		replacement = sf.Text()[preservedRange.Pos():preservedRange.End()]
	} else {
		argRange := trimmedRange(sf, firstArg)
		replacement = "[..." + sf.Text()[argRange.Pos():argRange.End()] + "]"
	}
	if unicornutil.NeedsSemicolonBefore(sf, callNode, "[") {
		replacement = ";" + replacement
	}
	fixes := []rule.RuleFix{rule.RuleFixReplaceRange(callRange, replacement)}
	return wrapSpreadEdit(ctx, callNode, firstArg, fixes)
}

func buildMethodCallSpreadEdit(ctx rule.RuleContext, call unicornutil.DotMethodCall) ([]rule.RuleFix, []rule.RuleSuggestion) {
	sf := ctx.SourceFile
	callRange := trimmedRange(sf, call.Call)
	objectRange := trimmedRange(sf, call.Object)
	if wouldRemoveComments(ctx.Comments.All(), callRange, objectRange) {
		return nil, nil
	}

	prefix := "[..."
	if unicornutil.NeedsSemicolonBefore(sf, call.Call, "[") {
		prefix = ";[..."
	}
	fixes := []rule.RuleFix{
		rule.RuleFixReplaceRange(core.NewTextRange(callRange.Pos(), callRange.Pos()), prefix),
		rule.RuleFixRemoveRange(core.NewTextRange(call.Object.End(), call.Callee.End())),
		rule.RuleFixReplaceRange(core.NewTextRange(call.RawCallee.End(), call.Call.End()), "]"),
	}
	return wrapSpreadEdit(ctx, call.Call, call.Object, fixes)
}

func getConcatArgumentSpreadable(ctx rule.RuleContext, rawArg *ast.Node) (concatArgument, bool) {
	if rawArg.Kind == ast.KindSpreadElement || isArrayConstructorWithOneArgument(ctx, rawArg) {
		return concatArgument{}, false
	}
	inner := utils.ESTreeRuntimeExpression(rawArg)
	if inner != nil && inner.Kind == ast.KindArrayLiteralExpression {
		return concatArgument{raw: rawArg, inner: inner, isArrayLiteral: true}, true
	}
	isArray, known := rulectx.For(ctx).EvalArrayValueIfNoSideEffects(rawArg)
	if !known {
		return concatArgument{}, false
	}
	return concatArgument{raw: rawArg, inner: inner, isSpreadable: isArray}, true
}

func getConcatFixableArguments(ctx rule.RuleContext, args []*ast.Node) []concatArgument {
	var result []concatArgument
	for _, arg := range args {
		parsed, ok := getConcatArgumentSpreadable(ctx, arg)
		if !ok {
			break
		}
		result = append(result, parsed)
	}
	return result
}

func getConcatPreservedRanges(sf *ast.SourceFile, comments []*ast.CommentRange, call unicornutil.DotMethodCall, fixedCount int) []core.TextRange {
	args := call.Call.Arguments()
	fixedArgs := args[:fixedCount]

	var lastNonEmpty *ast.Node
	for i := len(fixedArgs) - 1; i >= 0; i-- {
		inner := utils.ESTreeRuntimeExpression(fixedArgs[i])
		if inner == nil || inner.Kind != ast.KindArrayLiteralExpression || !ast.IsEmptyArrayLiteral(inner) {
			lastNonEmpty = fixedArgs[i]
			break
		}
	}

	preserved := make([]core.TextRange, 0, fixedCount+2)
	preserved = append(preserved, trimmedRange(sf, call.Object))
	for _, rawArg := range fixedArgs {
		inner := utils.ESTreeRuntimeExpression(rawArg)
		if inner != nil && inner.Kind == ast.KindArrayLiteralExpression {
			if ast.IsEmptyArrayLiteral(inner) {
				continue
			}
			if isArrayLiteralOuterCommentsPreservable(sf, comments, rawArg, inner) {
				preserved = append(preserved, trimmedRange(sf, rawArg))
				continue
			}
			arrayRange := trimmedRange(sf, inner)
			if commaStart, hasTrailing := arrayLiteralTrailingComma(sf, comments, inner); hasTrailing && rawArg != lastNonEmpty {
				preserved = append(preserved, core.NewTextRange(arrayRange.Pos()+1, commaStart))
				continue
			}
			if hasArrayHoles(inner) {
				preserved = append(preserved, arrayRange)
				continue
			}
		}
		preserved = append(preserved, trimmedRange(sf, rawArg))
	}

	if fixedCount < len(args) {
		lastFixed := fixedArgs[len(fixedArgs)-1]
		if comma, ok := utils.TokenAtOrAfter(sf, lastFixed.End()); ok && comma.Kind == ast.KindCommaToken {
			preserved = append(preserved, core.NewTextRange(comma.End, call.Call.End()))
		}
	}
	return preserved
}

func buildConcatFixes(fc *concatFixContext, fixable []concatArgument) []rule.RuleFix {
	sf := fc.sf
	comments := fc.comments
	call := fc.call
	concatArgs := call.Call.Arguments()

	nonEmpty := make([]concatArgument, 0, len(fixable))
	for _, arg := range fixable {
		if !arg.isArrayLiteral || !ast.IsEmptyArrayLiteral(arg.inner) {
			nonEmpty = append(nonEmpty, arg)
		}
	}

	var fixedText string
	if len(nonEmpty) > 0 {
		last := nonEmpty[len(nonEmpty)-1]
		var sb strings.Builder
		for i, arg := range nonEmpty {
			if i > 0 {
				sb.WriteString(", ")
			}
			if arg.isArrayLiteral {
				if isArrayLiteralOuterCommentsPreservable(sf, comments, arg.raw, arg.inner) {
					r := trimmedRange(sf, arg.raw)
					sb.WriteString("...")
					sb.WriteString(sf.Text()[r.Pos():r.End()])
				} else {
					sb.WriteString(getArrayLiteralElementsText(sf, comments, arg.inner, arg.raw == last.raw))
				}
				continue
			}
			r := trimmedRange(sf, arg.raw)
			argText := sf.Text()[r.Pos():r.End()]
			if arg.testArgument {
				sb.WriteString("...(Array.isArray(")
				sb.WriteString(argText)
				sb.WriteString(") ? ")
				sb.WriteString(argText)
				sb.WriteString(" : [")
				sb.WriteString(argText)
				sb.WriteString("])")
			} else if arg.isSpreadable {
				sb.WriteString("...")
				sb.WriteString(argText)
			} else {
				sb.WriteString(argText)
			}
		}
		joined := sb.String()
		if joined != "" {
			if fc.isArrayReceiver {
				if !ast.IsEmptyArrayLiteral(fc.innerObj) {
					if !fc.arrayHasTrailingComma {
						joined = ", " + joined
					} else {
						joined = " " + joined
					}
					if fc.arrayHasTrailingComma {
						lastHasTrailing := false
						if last.isArrayLiteral {
							_, lastHasTrailing = arrayLiteralTrailingComma(sf, comments, last.inner)
						}
						if !lastHasTrailing {
							joined += ","
						}
					}
				}
			} else {
				joined = ", " + joined
			}
			fixedText = joined
		}
	}

	fullFix := len(concatArgs) == len(fixable)
	var removeArgsFix rule.RuleFix
	if !fullFix {
		firstRange := trimmedRange(sf, concatArgs[0])
		lastArg := concatArgs[len(fixable)-1]
		comma, ok := utils.TokenAtOrAfter(sf, lastArg.End())
		if !ok || comma.Kind != ast.KindCommaToken {
			return nil
		}
		end := ecmascript.SkipLeadingWhitespace(sf.Text(), comma.End, len(sf.Text()))
		removeArgsFix = rule.RuleFixRemoveRange(core.NewTextRange(firstRange.Pos(), end))
	}

	if fc.isArrayReceiver {
		closingPos := trimmedRange(sf, fc.innerObj).End() - 1
		fixes := make([]rule.RuleFix, 0, 3)
		if fixedText != "" {
			fixes = append(fixes, rule.RuleFixReplaceRange(core.NewTextRange(closingPos, closingPos), fixedText))
		}
		if fullFix {
			fixes = append(fixes, unicornutil.RemoveMethodCallFixes(call)...)
		} else {
			fixes = append(fixes, removeArgsFix)
		}
		return fixes
	}

	fixes := make([]rule.RuleFix, 0, 4)
	if fc.needSemi && fc.callRange.Pos() < fc.objRange.Pos() {
		fixes = append(fixes,
			rule.RuleFixReplaceRange(core.NewTextRange(fc.callRange.Pos(), fc.callRange.Pos()), ";"),
			rule.RuleFixReplaceRange(core.NewTextRange(fc.objRange.Pos(), fc.objRange.Pos()), "[..."),
		)
	} else {
		prefix := "[..."
		if fc.needSemi {
			prefix = ";[..."
		}
		fixes = append(fixes, rule.RuleFixReplaceRange(core.NewTextRange(fc.objRange.Pos(), fc.objRange.Pos()), prefix))
	}

	if fullFix {
		fixes = append(fixes,
			rule.RuleFixReplaceRange(core.NewTextRange(call.Object.End(), call.Callee.End()), fixedText+"]"),
			rule.RuleFixRemoveRange(core.NewTextRange(call.RawCallee.End(), call.Call.End())),
		)
	} else {
		fixes = append(fixes,
			rule.RuleFixReplaceRange(core.NewTextRange(fc.objRange.End(), fc.objRange.End()), fixedText+"]"),
			removeArgsFix,
		)
	}
	return fixes
}

func buildConcatEdit(ctx rule.RuleContext, call unicornutil.DotMethodCall) ([]rule.RuleFix, []rule.RuleSuggestion) {
	sf := ctx.SourceFile
	comments := ctx.Comments.All()
	args := call.Call.Arguments()
	eval := rulectx.For(ctx)

	fixableArgs := getConcatFixableArguments(ctx, args)
	isReceiverSafeToSpread := !eval.HasPotentiallyMutableMemberAccess(call.Object) &&
		!isArrayConstructorWithOneArgument(ctx, call.Object)

	if len(fixableArgs) > 0 || len(args) == 0 {
		if !isReceiverSafeToSpread {
			return nil, nil
		}
		callRange := trimmedRange(sf, call.Call)
		if len(comments) > 0 && wouldRemoveComments(comments, callRange, getConcatPreservedRanges(sf, comments, call, len(fixableArgs))...) {
			return nil, nil
		}
		fc := newConcatFixContext(sf, comments, call)
		fixes := buildConcatFixes(&fc, fixableArgs)
		if len(fixes) == 0 {
			return nil, nil
		}
		// Spreading reads the receiver before later arguments are evaluated, so
		// an argument that can run code could mutate the receiver beforehand.
		for _, arg := range args {
			if hasPossibleSideEffect(ctx, arg) {
				return nil, []rule.RuleSuggestion{{
					Message:  msgSuggestionSpread,
					FixesArr: fixes,
				}}
			}
		}
		var arrayNode *ast.Node
		if len(args) == 0 {
			arrayNode = call.Object
		}
		return wrapSpreadEdit(ctx, call.Call, arrayNode, fixes)
	}

	firstArg := args[0]
	restArgs := args[1:]
	if firstArg.Kind == ast.KindSpreadElement || !isReceiverSafeToSpread || isArrayConstructorWithOneArgument(ctx, firstArg) {
		return nil, nil
	}

	fixableRest := getConcatFixableArguments(ctx, restArgs)
	hasUnsafeRestArrayCtor := false
	hasRestSpread := false
	for _, arg := range restArgs {
		if arg.Kind == ast.KindSpreadElement {
			hasRestSpread = true
		}
		if isArrayConstructorWithOneArgument(ctx, arg) {
			hasUnsafeRestArrayCtor = true
		}
	}

	fc := newConcatFixContext(sf, comments, call)
	suggestions := make([]rule.RuleSuggestion, 0, 4)
	combined := make([]concatArgument, 1+len(fixableRest))
	copy(combined[1:], fixableRest)
	addSuggestion := func(msg rule.RuleMessage, first concatArgument) {
		combined[0] = first
		if fixes := buildConcatFixes(&fc, combined); len(fixes) > 0 {
			suggestions = append(suggestions, rule.RuleSuggestion{
				Message:  msg,
				FixesArr: fixes,
			})
		}
	}

	addSuggestion(msgSuggestionSpreadable, concatArgument{raw: firstArg, isSpreadable: true})
	addSuggestion(msgSuggestionNotSpreadable, concatArgument{raw: firstArg, isSpreadable: false})
	if !eval.HasSideEffect(firstArg, false) {
		addSuggestion(msgSuggestionTestArgument, concatArgument{raw: firstArg, testArgument: true})
	}

	if !hasUnsafeRestArrayCtor && len(fixableRest) < len(restArgs) && !hasRestSpread {
		allArgs := make([]concatArgument, 0, len(args))
		for _, arg := range args {
			if parsed, ok := getConcatArgumentSpreadable(ctx, arg); ok {
				allArgs = append(allArgs, parsed)
			} else {
				allArgs = append(allArgs, concatArgument{raw: arg, isSpreadable: true})
			}
		}
		if fixes := buildConcatFixes(&fc, allArgs); len(fixes) > 0 {
			suggestions = append(suggestions, rule.RuleSuggestion{
				Message:  msgSuggestionSpreadAll,
				FixesArr: fixes,
			})
		}
	}

	return nil, suggestions
}

func hasPossibleSideEffect(ctx rule.RuleContext, node *ast.Node) bool {
	if rulectx.For(ctx).HasSideEffect(node, false) {
		return true
	}
	found := false
	utils.VisitDescendants(node, func(child *ast.Node) bool {
		if found || ast.IsTypeNode(child) {
			return false
		}
		switch child.Kind {
		case ast.KindFunctionExpression, ast.KindArrowFunction:
			return false
		case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
			// Method bodies do not run during class evaluation, but decorators
			// and computed property keys do.
			for _, decorator := range child.Decorators() {
				if hasPossibleSideEffect(ctx, decorator) {
					found = true
					return false
				}
			}
			if name := child.Name(); name != nil && hasPossibleSideEffect(ctx, name) {
				found = true
			}
			return false
		case ast.KindTaggedTemplateExpression, ast.KindSpreadElement, ast.KindSpreadAssignment:
			found = true
			return false
		}
		return true
	})
	return found
}

func buildForOfEdit(
	ctx rule.RuleContext,
	declaration *ast.Node,
	declKind string,
	declarator *ast.Node,
	loopNode *ast.Node,
	iterableNode *ast.Node,
) ([]rule.RuleFix, []rule.RuleSuggestion) {
	sf := ctx.SourceFile
	declRange := trimmedRange(sf, declaration)
	replaceRange := core.NewTextRange(declRange.Pos(), loopNode.End())
	iterableRange := trimmedRange(sf, iterableNode)

	if wouldRemoveComments(ctx.Comments.All(), replaceRange, iterableRange) {
		return nil, nil
	}

	// No comments exist in replaceRange outside iterableRange, so skipping
	// whitespace backward from the initializer lands directly on `=`.
	initPos := scanner.GetTokenPosOfNode(declarator.AsVariableDeclaration().Initializer, sf, false)
	nameStart := scanner.GetTokenPosOfNode(declarator.Name(), sf, false)
	eqEnd := ecmascript.SkipTrailingWhitespace(sf.Text(), nameStart, initPos)
	if eqEnd <= nameStart || sf.Text()[eqEnd-1] != '=' {
		return nil, nil
	}
	targetEnd := ecmascript.SkipTrailingWhitespace(sf.Text(), nameStart, eqEnd-1)
	targetText := sf.Text()[nameStart:targetEnd]
	replacement := declKind + " " + targetText + " = [..." + sf.Text()[iterableRange.Pos():iterableRange.End()] + "];"
	fixes := []rule.RuleFix{rule.RuleFixReplaceRange(replaceRange, replacement)}

	if isReferencedByNestedFunction(ctx, declarator, loopNode) {
		return nil, []rule.RuleSuggestion{{
			Message:  msgSuggestionSpread,
			FixesArr: fixes,
		}}
	}
	return fixes, nil
}

func isReferencedByNestedFunction(ctx rule.RuleContext, declarator, loopNode *ast.Node) bool {
	if ctx.Refs == nil {
		return false
	}
	sym := declarator.Symbol()
	if sym == nil {
		return false
	}
	declScope := enclosingVariableScope(declarator)
	loopEnd := loopNode.End()
	sf := ctx.SourceFile
	for _, ref := range ctx.Refs.References(sym) {
		outerFn := outermostNestedFunction(ref, declScope)
		if outerFn == nil {
			continue
		}
		if scanner.GetTokenPosOfNode(ref, sf, false) < loopEnd || outerFn.Kind == ast.KindFunctionDeclaration {
			return true
		}
	}
	return false
}

func isVariableScopeBoundary(node, cur *ast.Node) bool {
	if cur.Kind == ast.KindClassStaticBlockDeclaration {
		return true
	}
	if cur.Kind == ast.KindPropertyDeclaration {
		init := cur.Initializer()
		return init != nil && isDescendantOf(node, init)
	}
	return unicornutil.IsRuntimeFunctionBoundary(node, cur)
}

func enclosingVariableScope(node *ast.Node) *ast.Node {
	for cur := node.Parent; cur != nil; cur = cur.Parent {
		if cur.Kind == ast.KindSourceFile || isVariableScopeBoundary(node, cur) {
			return cur
		}
	}
	return nil
}

// outermostNestedFunction returns the outermost deferred variable scope
// strictly inside targetScope that encloses ref, or nil if ref lives directly
// in targetScope.
func outermostNestedFunction(ref, targetScope *ast.Node) *ast.Node {
	var outer *ast.Node
	for cur := ref.Parent; cur != nil && cur != targetScope; cur = cur.Parent {
		if isVariableScopeBoundary(ref, cur) {
			outer = cur
		}
	}
	return outer
}
