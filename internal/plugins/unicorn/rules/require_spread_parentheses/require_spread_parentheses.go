// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
package require_spread_parentheses

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

var requireSpreadParenthesesMessage = rule.RuleMessage{
	Id:          "require-spread-parentheses",
	Description: "Wrap the spread argument in parentheses.",
}

// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/require-spread-parentheses.js
var RequireSpreadParenthesesRule = rule.Rule{
	Name:   "unicorn/require-spread-parentheses",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		if ctx.SourceFile == nil {
			return nil
		}
		// Realign top-level `await` parsing with the configured sourceType when
		// tsgo's ExternalModuleIndicator disagrees (e.g. `.js` in module mode
		// without `import`/`export`, or `.cjs`/forced-module files in commonjs
		// or script mode). Reparse via tsgo's own parser without heuristics.
		if forceModule, ok := reparseGoal(ctx); ok {
			walkReparsedSourceFile(ctx, forceModule)
			return nil
		}
		checkSpread := func(node *ast.Node) {
			checkSpreadNode(ctx, ctx.SourceFile, node, false)
		}
		listeners := rule.RuleListeners{
			ast.KindSpreadElement:    checkSpread,
			ast.KindSpreadAssignment: checkSpread,
		}
		if ctx.SourceFile.LanguageVariant == core.LanguageVariantJSX {
			listeners[ast.KindJsxSpreadAttribute] = checkSpread
		}
		return listeners
	},
}

func checkSpreadNode(ctx rule.RuleContext, sourceFile *ast.SourceFile, node *ast.Node, verifyHostParse bool) {
	argument := node.Expression()
	if !shouldRequireParentheses(argument, node.Kind) {
		return
	}
	reportSpreadArgument(ctx, sourceFile, node, argument, verifyHostParse)
}

func reparseGoal(ctx rule.RuleContext) (forceModule bool, ok bool) {
	sf := ctx.SourceFile
	if sf.IsDeclarationFile || sf.ScriptKind == core.ScriptKindJSON {
		return false, false
	}
	wantModule := ctx.LanguageOptions.EffectiveSourceType() == "module"
	hasModuleIndicator := sf.ExternalModuleIndicator != nil
	if wantModule == hasModuleIndicator {
		return false, false
	}
	// Explicit module syntax (`import`/`export`/`import.meta`) still marks the
	// file as a module under empty ExternalModuleIndicatorOptions; only forced
	// (`.cjs`/`.cts`/`.mjs`/`.mts`, `moduleDetection: "force"`, `NodeNext` +
	// `"type": "module"`) or JSX-inferred indicators change under script mode.
	if !wantModule && !isForcedOrJSXModuleIndicator(sf) {
		return false, false
	}
	if !utils.SourceFileMayHaveIdentifier(sf, "await") {
		return false, false
	}
	return wantModule, true
}

func isForcedOrJSXModuleIndicator(sf *ast.SourceFile) bool {
	indicator := sf.ExternalModuleIndicator
	return indicator == sf.AsNode() ||
		ast.IsJsxOpeningLikeElement(indicator) ||
		ast.IsJsxFragment(indicator)
}

func walkReparsedSourceFile(ctx rule.RuleContext, forceModule bool) {
	reparsed := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName:                       ctx.SourceFile.FileName(),
		PathKey:                        ctx.SourceFile.PathKey(),
		ExternalModuleIndicatorOptions: ast.ExternalModuleIndicatorOptions{Force: forceModule},
	}, ctx.SourceFile.Text(), ctx.SourceFile.ScriptKind)
	if len(reparsed.Diagnostics()) > 0 || len(reparsed.JSDiagnostics()) > 0 {
		return
	}
	ast.SetParentInChildren(reparsed.AsNode())

	checkJSX := reparsed.LanguageVariant == core.LanguageVariantJSX
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if expression := utils.JSDocTypeCastExpression(node); expression != nil {
			visit(expression)
			return false
		}
		if utils.IsJSDocSyntaxNode(node) {
			return false
		}
		switch node.Kind {
		case ast.KindSpreadElement, ast.KindSpreadAssignment:
			checkSpreadNode(ctx, reparsed, node, true)
		case ast.KindJsxSpreadAttribute:
			if checkJSX {
				checkSpreadNode(ctx, reparsed, node, true)
			}
		}
		node.ForEachChild(visit)
		return false
	}
	reparsed.Node.ForEachChild(visit)
}

func reportSpreadArgument(ctx rule.RuleContext, sourceFile *ast.SourceFile, node *ast.Node, argument *ast.Node, verifyHostParse bool) {
	// In tsgo, destructuring assignment rest targets (`[...a as any] = arr`,
	// `({...a as any} = obj)`) parse as SpreadElement/SpreadAssignment instead
	// of ESTree's RestElement.
	if node.Kind != ast.KindJsxSpreadAttribute && utils.IsInDestructuringAssignment(node) {
		return
	}

	argStart := scanner.GetTokenPosOfNode(argument, sourceFile, false)
	argPos := argument.Pos()
	argEnd := argument.End()
	ctx.ReportRangeWithDeferredFixes(
		core.NewTextRange(argStart, argEnd),
		requireSpreadParenthesesMessage,
		func() []rule.RuleFix {
			insertStart, ok := leadingFixInsertPos(sourceFile, argPos, argStart)
			if !ok {
				return nil
			}
			// When the rule reparsed under a different module goal than the host
			// program (e.g. CommonJS `.cjs` where tsgo forces module parsing),
			// withhold edits that the host parser cannot parse cleanly on the
			// next pass.
			if verifyHostParse && !fixParsesCleanly(ctx.SourceFile, insertStart, argEnd) {
				return nil
			}
			return []rule.RuleFix{
				rule.RuleFixReplaceRange(core.NewTextRange(insertStart, insertStart), "("),
				rule.RuleFixReplaceRange(core.NewTextRange(argEnd, argEnd), ")"),
			}
		},
	)
}

func fixParsesCleanly(hostFile *ast.SourceFile, insertStart, argEnd int) bool {
	text := hostFile.Text()
	candidate := text[:insertStart] + "(" + text[insertStart:argEnd] + ")" + text[argEnd:]
	reparsed := parser.ParseSourceFile(hostFile.ParseOptions(), candidate, hostFile.ScriptKind)
	return len(reparsed.Diagnostics()) == 0 && len(reparsed.JSDiagnostics()) == 0
}

func shouldRequireParentheses(argument *ast.Node, spreadKind ast.Kind) bool {
	if argument == nil {
		return false
	}
	switch argument.Kind {
	case ast.KindBinaryExpression,
		ast.KindConditionalExpression,
		ast.KindAsExpression,
		ast.KindSatisfiesExpression,
		ast.KindTypeAssertionExpression:
		return true
	case ast.KindAwaitExpression, ast.KindYieldExpression:
		return spreadKind != ast.KindJsxSpreadAttribute
	default:
		return false
	}
}

func leadingFixInsertPos(sourceFile *ast.SourceFile, triviaStart, argStart int) (int, bool) {
	if triviaStart >= argStart {
		return argStart, true
	}
	sourceText := sourceFile.Text()
	if strings.IndexByte(sourceText[triviaStart:argStart], '/') < 0 {
		return argStart, true
	}

	insertStart := argStart
	hasLeadingComment := false
	for comment := range utils.GetCommentsInRange(sourceFile, core.NewTextRange(triviaStart, argStart)) {
		// Adding the opening parenthesis can change the line where TypeScript reports an error.
		value := utils.CommentValue(sourceText, &comment)
		if strings.Contains(value, "@ts-expect-error") || strings.Contains(value, "@ts-ignore") {
			return 0, false
		}
		if !hasLeadingComment {
			insertStart = comment.Pos()
			hasLeadingComment = true
		}
	}
	return insertStart, true
}
