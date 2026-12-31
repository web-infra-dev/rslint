package return_await

import (
	_ "embed"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed return_await.schema.json
var schemaJSON []byte

func buildDisallowedPromiseAwaitMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "disallowedPromiseAwait",
		Description: "Returning an awaited promise is not allowed in this context.",
	}
}
func buildDisallowedPromiseAwaitSuggestionMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "disallowedPromiseAwaitSuggestion",
		Description: "Remove `await` before the expression. Use caution as this may impact control flow.",
	}
}
func buildNonPromiseAwaitMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "nonPromiseAwait",
		Description: "Returning an awaited value that is not a promise is not allowed.",
	}
}
func buildRequiredPromiseAwaitMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "requiredPromiseAwait",
		Description: "Returning an awaited promise is required in this context.",
	}
}
func buildRequiredPromiseAwaitSuggestionMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "requiredPromiseAwaitSuggestion",
		Description: "Add `await` before the expression. Use caution as this may impact control flow.",
	}
}

type ReturnAwaitOption uint8

const (
	ReturnAwaitOptionAlways ReturnAwaitOption = iota
	ReturnAwaitOptionErrorHandlingCorrectnessOnly
	ReturnAwaitOptionInTryCatch
	ReturnAwaitOptionNever
)

func parseReturnAwaitOption(options []any) ReturnAwaitOption {
	if len(options) == 0 {
		return ReturnAwaitOptionInTryCatch
	}
	if opt, ok := options[0].(string); ok {
		switch opt {
		case "always":
			return ReturnAwaitOptionAlways
		case "error-handling-correctness-only":
			return ReturnAwaitOptionErrorHandlingCorrectnessOnly
		case "in-try-catch":
			return ReturnAwaitOptionInTryCatch
		case "never":
			return ReturnAwaitOptionNever
		}
	}

	return ReturnAwaitOptionInTryCatch
}

func isFunctionScopeNode(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindArrowFunction,
		ast.KindFunctionDeclaration,
		ast.KindFunctionExpression,
		ast.KindMethodDeclaration,
		ast.KindConstructor,
		ast.KindGetAccessor,
		ast.KindSetAccessor:
		return true
	default:
		return false
	}
}

func findEnclosingFunction(node *ast.Node) *ast.Node {
	for p := node.Parent; p != nil; p = p.Parent {
		if isFunctionScopeNode(p) {
			return p
		}
	}
	return nil
}

type primitiveKind uint8

const (
	primNumber primitiveKind = iota
	primString
	primBigInt
	primBoolean
)

func primitiveCanBeThenable(tc *checker.Checker, kind primitiveKind, checked, thenable *uint8) bool {
	bit := uint8(1) << kind
	if *checked&bit != 0 {
		return *thenable&bit != 0
	}
	*checked |= bit
	if tc == nil {
		*thenable |= bit
		return true
	}
	var primType *checker.Type
	switch kind {
	case primNumber:
		primType = tc.GetNumberType()
	case primString:
		primType = tc.GetStringType()
	case primBigInt:
		primType = tc.GetBigIntType()
	case primBoolean:
		primType = tc.GetBooleanType()
	}
	if apparent := checker.Checker_getApparentType(tc, primType); apparent != nil &&
		checker.Checker_getPropertyOfType(tc, apparent, "then") != nil {
		*thenable |= bit
		return true
	}
	return false
}

func isNonThenableLiteral(tc *checker.Checker, node *ast.Node, checked, thenable *uint8) bool {
	switch node.Kind {
	case ast.KindNullKeyword:
		return true
	case ast.KindNumericLiteral:
		return !primitiveCanBeThenable(tc, primNumber, checked, thenable)
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral:
		return !primitiveCanBeThenable(tc, primString, checked, thenable)
	case ast.KindBigIntLiteral:
		return !primitiveCanBeThenable(tc, primBigInt, checked, thenable)
	case ast.KindTrueKeyword, ast.KindFalseKeyword:
		return !primitiveCanBeThenable(tc, primBoolean, checked, thenable)
	default:
		return false
	}
}

type containingTryStatementBlock uint8

const (
	containingTryStatementBlockCatch containingTryStatementBlock = iota
	containingTryStatementBlockFinally
	containingTryStatementBlockTry
)

type whetherToAwait uint8

const (
	whetherToAwaitDontCare whetherToAwait = iota
	whetherToAwaitAwait
	whetherToAwaitNoAwait
)

func getWhetherToAwait(affectsErrorHandling bool, option ReturnAwaitOption) whetherToAwait {
	switch option {
	case ReturnAwaitOptionAlways:
		return whetherToAwaitAwait
	case ReturnAwaitOptionErrorHandlingCorrectnessOnly:
		if affectsErrorHandling {
			return whetherToAwaitAwait
		}
		return whetherToAwaitDontCare
	case ReturnAwaitOptionInTryCatch:
		if affectsErrorHandling {
			return whetherToAwaitAwait
		}
		return whetherToAwaitNoAwait
	case ReturnAwaitOptionNever:
		return whetherToAwaitNoAwait
	default:
		panic("unexpected ReturnAwaitOption")
	}
}

func needsParensWhenRemovingAwait(sourceFile *ast.SourceFile, awaitNode *ast.Node, removeEnd int) bool {
	parent := awaitNode.Parent
	if parent == nil {
		return false
	}
	operand := awaitNode.Expression()
	if operand == nil {
		return false
	}
	operandRange := utils.TrimNodeTextRange(sourceFile, operand)
	switch parent.Kind {
	case ast.KindArrowFunction:
		// Removing `await` from `async () => await { ... }` would expose `{`
		// directly after `=>`, turning an object literal into a block body
		// or syntax error.
		if parent.Body() != awaitNode {
			return false
		}
		firstTok, ok := utils.TokenAtOrAfter(sourceFile, operandRange.Pos())
		return ok && firstTok.Kind == ast.KindOpenBraceToken
	case ast.KindReturnStatement:
		// Removing `await` up to `removeEnd` leaves `sourceText[removeEnd:operandRange.Pos()]`
		// directly after `return`; if that span crosses a line terminator (e.g. a `//`
		// comment or multiline `/* */` comment before a newline), ASI would terminate
		// the `return` statement early.
		return !utils.IsSameLine(sourceFile, removeEnd, operandRange.Pos())
	default:
		return false
	}
}

func buildRemoveAwaitFix(sourceFile *ast.SourceFile, node *ast.Node) []rule.RuleFix {
	token := scanner.GetRangeOfTokenAtPosition(sourceFile, node.Pos())
	end := scanner.SkipTriviaEx(sourceFile.Text(), token.End(), &scanner.SkipTriviaOptions{StopAtComments: true})
	if needsParensWhenRemovingAwait(sourceFile, node, end) {
		return []rule.RuleFix{
			rule.RuleFixReplaceRange(token.WithEnd(end), "("),
			rule.RuleFixInsertAfter(node, ")"),
		}
	}
	return []rule.RuleFix{
		rule.RuleFixRemoveRange(token.WithEnd(end)),
	}
}

func buildInsertAwaitFix(sourceFile *ast.SourceFile, node *ast.Node) []rule.RuleFix {
	if utils.IsHigherPrecedenceThanAwait(node) {
		return []rule.RuleFix{
			rule.RuleFixInsertBefore(sourceFile, node, "await "),
		}
	}
	return []rule.RuleFix{
		rule.RuleFixInsertBefore(sourceFile, node, "await ("),
		rule.RuleFixInsertAfter(node, ")"),
	}
}

func reportNodeWithDeferredFixesOrSuggestions(
	ctx *rule.RuleContext,
	node *ast.Node,
	fix bool,
	msg rule.RuleMessage,
	suggestionMsg rule.RuleMessage,
	buildFixes func() []rule.RuleFix,
) {
	if fix {
		ctx.ReportNodeWithDeferredFixes(node, msg, buildFixes)
		return
	}

	ctx.ReportNodeWithDeferredSuggestions(node, msg, func() []rule.RuleSuggestion {
		return []rule.RuleSuggestion{{
			Message:  suggestionMsg,
			FixesArr: buildFixes(),
		}}
	})
}

var ReturnAwaitRule = rule.CreateRule(rule.Rule{
	Name:             "return-await",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifierInContext(ctx, "async") {
			return nil
		}
		hasReturn := utils.SourceFileMayHaveIdentifierInContext(ctx, "return")
		hasArrow := ctx.SourceFile == nil ||
			len(ctx.SourceFile.Diagnostics()) != 0 ||
			strings.Contains(ctx.SourceFile.Text(), "=>")
		if !hasReturn && !hasArrow {
			return nil
		}
		ruleCtx := ctx
		option := parseReturnAwaitOption(options)
		sourceFile := ruleCtx.SourceFile

		var funcsWithUsing map[*ast.Node]struct{}
		var primChecked, primThenable uint8

		affectsExplicitResourceManagement := func(node *ast.Node, owningFunc *ast.Node) bool {
			if funcsWithUsing == nil || owningFunc == nil {
				return false
			}
			if _, ok := funcsWithUsing[owningFunc]; !ok || !ast.IsBlock(owningFunc.Body()) {
				return false
			}

			for declarationScope := ast.GetEnclosingBlockScopeContainer(node); declarationScope != nil; declarationScope = ast.GetEnclosingBlockScopeContainer(declarationScope) {
				locals := declarationScope.Locals()
				for _, local := range locals.All() {
					decl := local.ValueDeclaration()
					// if it's a using/await using declaration, and it comes _before_ the
					// node we're checking, it affects control flow for that node.

					if decl != nil && ast.IsVariableDeclaration(decl) && decl.Parent.Flags&ast.NodeFlagsUsing != 0 && decl.Pos() < node.Pos() {
						return true
					}
				}

				if owningFunc == declarationScope {
					break
				}
			}

			return false
		}

		/**
		 * A try _statement_ is the whole thing that encompasses try block,
		 * catch clause, and finally block. This function finds the nearest
		 * enclosing try statement (if present) for a given node, and reports which
		 * part of the try statement the node is in.
		 */
		findContainingTryStatement := func(node *ast.Node) (containingTryStatementBlock, *ast.TryStatement, bool) {
			child := node
			ancestor := node.Parent

			for ancestor != nil && !ast.IsFunctionLike(ancestor) {
				if !ast.IsTryStatement(ancestor) {
					child = ancestor
					ancestor = ancestor.Parent
					continue
				}

				statement := ancestor.AsTryStatement()

				var block containingTryStatementBlock
				switch child {
				case statement.TryBlock:
					block = containingTryStatementBlockTry
				case statement.CatchClause:
					block = containingTryStatementBlockCatch
				case statement.FinallyBlock:
					block = containingTryStatementBlockFinally
				}

				return block, statement, true
			}

			return 0, nil, false
		}

		/**
		 * Tests whether a node is inside of an explicit error handling context
		 * (try/catch/finally) in a way that throwing an exception will have an
		 * impact on the program's control flow.
		 */
		affectsExplicitErrorHandling := func(node *ast.Node) bool {
			for {
				// If an error-handling block is followed by another error-handling block,
				// control flow is affected by whether promises in it are awaited or not.
				// Otherwise, we need to check recursively for nested try statements until
				// we get to the top level of a function or the program. If by then,
				// there's no offending error-handling blocks, it doesn't affect control
				// flow.
				containingTryBlock, tryStatement, found := findContainingTryStatement(node)
				if !found {
					return false
				}

				switch containingTryBlock {
				case containingTryStatementBlockCatch:
					// Exceptions thrown in catch blocks followed by a finally block affect
					// control flow.
					if tryStatement.FinallyBlock != nil {
						return true
					}
					// Otherwise recurse.
					node = tryStatement.AsNode()
				case containingTryStatementBlockFinally:
					node = tryStatement.AsNode()
				case containingTryStatementBlockTry:
					// Try blocks are always followed by either a catch or finally,
					// so exceptions thrown here always affect control flow.
					return true
				}
			}
		}

		test := func(node *ast.Node, owningFunc *ast.Node) {
			isAwait := ast.IsAwaitExpression(node)

			var affectsErrorHandling bool
			affectsErrorHandlingKnown := false
			if !isAwait {
				// A non-awaited expression can only be reported when this
				// context requires awaiting and the expression is a thenable.
				// Skip type checking for `never` mode, non-thenable primitive
				// literals, and contexts that do not require awaiting.
				if option == ReturnAwaitOptionNever || isNonThenableLiteral(ruleCtx.TypeChecker, node, &primChecked, &primThenable) {
					return
				}
				switch option {
				case ReturnAwaitOptionErrorHandlingCorrectnessOnly, ReturnAwaitOptionInTryCatch:
					affectsErrorHandling = affectsExplicitErrorHandling(node) || affectsExplicitResourceManagement(node, owningFunc)
					affectsErrorHandlingKnown = true
					if !affectsErrorHandling {
						return
					}
				}
			}

			child := node
			if isAwait {
				child = node.Expression()
			}
			t := ruleCtx.TypeChecker.GetTypeAtLocation(child)
			certainty := utils.NeedsToBeAwaited(ruleCtx.TypeChecker, node, t)

			if certainty != utils.TypeAwaitableAlways {
				if isAwait {
					if certainty == utils.TypeAwaitableMay {
						return
					}

					ruleCtx.ReportNodeWithDeferredFixes(node, buildNonPromiseAwaitMessage(), func() []rule.RuleFix {
						return buildRemoveAwaitFix(sourceFile, node)
					})
				}
				return
			}

			// At this point it's definitely a thenable.
			if !affectsErrorHandlingKnown {
				affectsErrorHandling = affectsExplicitErrorHandling(node) || affectsExplicitResourceManagement(node, owningFunc)
			}
			useAutoFix := !affectsErrorHandling

			shouldAwaitInCurrentContext := getWhetherToAwait(affectsErrorHandling, option)

			switch shouldAwaitInCurrentContext {
			case whetherToAwaitAwait:
				if isAwait {
					break
				}
				reportNodeWithDeferredFixesOrSuggestions(
					&ruleCtx,
					node,
					useAutoFix,
					buildRequiredPromiseAwaitMessage(),
					buildRequiredPromiseAwaitSuggestionMessage(),
					func() []rule.RuleFix {
						return buildInsertAwaitFix(sourceFile, node)
					},
				)
			case whetherToAwaitDontCare:
				break
			case whetherToAwaitNoAwait:
				if !isAwait {
					break
				}
				reportNodeWithDeferredFixesOrSuggestions(
					&ruleCtx,
					node,
					useAutoFix,
					buildDisallowedPromiseAwaitMessage(),
					buildDisallowedPromiseAwaitSuggestionMessage(),
					func() []rule.RuleFix {
						return buildRemoveAwaitFix(sourceFile, node)
					},
				)
			}
		}

		var testEachPossiblyReturnedNode func(node *ast.Node, owningFunc *ast.Node)
		testEachPossiblyReturnedNode = func(node *ast.Node, owningFunc *ast.Node) {
			node = ast.SkipParentheses(node)
			if node.Kind == ast.KindConditionalExpression {
				expr := node.AsConditionalExpression()
				testEachPossiblyReturnedNode(expr.WhenFalse, owningFunc)
				testEachPossiblyReturnedNode(expr.WhenTrue, owningFunc)
			} else {
				test(node, owningFunc)
			}
		}

		listeners := make(rule.RuleListeners, 3)
		if hasArrow {
			listeners[ast.KindArrowFunction] = func(node *ast.Node) {
				if !ast.HasSyntacticModifier(node, ast.ModifierFlagsAsync) {
					return
				}
				body := node.Body()
				// Expression-bodied arrows have no ReturnStatement listener to
				// apply the async-function guard for us.
				if body != nil && !ast.IsBlock(body) {
					testEachPossiblyReturnedNode(body, node)
				}
			}
		}
		if hasReturn {
			if utils.SourceFileMayHaveIdentifierInContext(ruleCtx, "using") {
				listeners[ast.KindVariableDeclarationList] = func(node *ast.Node) {
					if node.Flags&ast.NodeFlagsUsing == 0 {
						return
					}
					if owningFunc := findEnclosingFunction(node); owningFunc != nil && ast.HasSyntacticModifier(owningFunc, ast.ModifierFlagsAsync) {
						if funcsWithUsing == nil {
							funcsWithUsing = make(map[*ast.Node]struct{})
						}
						funcsWithUsing[owningFunc] = struct{}{}
					}
				}
			}
			listeners[ast.KindReturnStatement] = func(node *ast.Node) {
				expr := node.AsReturnStatement().Expression
				if expr == nil {
					return
				}
				owningFunc := findEnclosingFunction(node)
				if owningFunc == nil || !ast.HasSyntacticModifier(owningFunc, ast.ModifierFlagsAsync) {
					return
				}
				testEachPossiblyReturnedNode(expr, owningFunc)
			}
		}

		return listeners
	},
})
