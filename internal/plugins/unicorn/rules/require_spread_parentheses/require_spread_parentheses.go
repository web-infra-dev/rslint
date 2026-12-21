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

type sourceFileParser func(ast.SourceFileParseOptions, string, core.ScriptKind) *ast.SourceFile

type spreadBoundary struct {
	kind     ast.Kind
	argPos   int
	argStart int
	argEnd   int
}

// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/require-spread-parentheses.js
var RequireSpreadParenthesesRule = rule.Rule{
	Name:   "unicorn/require-spread-parentheses",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		return runRule(ctx, parser.ParseSourceFile)
	},
}

func runRule(ctx rule.RuleContext, parseSourceFile sourceFileParser) rule.RuleListeners {
	if ctx.SourceFile == nil {
		return nil
	}
	// Realign top-level `await` parsing with the configured sourceType when
	// tsgo's ExternalModuleIndicator disagrees (e.g. `.js` in module mode
	// without `import`/`export`, or `.cjs`/forced-module files in commonjs
	// or script mode). Reparse via tsgo's own parser without heuristics.
	if forceModule, ok := reparseGoal(ctx); ok {
		walkReparsedSourceFile(ctx, forceModule, parseSourceFile)
		return nil
	}
	checkSpread := func(node *ast.Node) {
		argument := node.Expression()
		if !shouldRequireParentheses(argument, node.Kind) {
			return
		}
		reportSpreadArgument(ctx, ctx.SourceFile, node, argument, nil)
	}
	listeners := rule.RuleListeners{
		ast.KindSpreadElement:    checkSpread,
		ast.KindSpreadAssignment: checkSpread,
	}
	if ctx.SourceFile.LanguageVariant == core.LanguageVariantJSX {
		listeners[ast.KindJsxSpreadAttribute] = checkSpread
	}
	return listeners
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
	// Skip reparse when `await` only appeared in comments/strings/templates
	// or inside async functions: tsgo's top-level await reparser only triggers
	// on `Identifier("await")` tokens (module mode) and stamps
	// `NodeFlagsAwaitContext` onto reparsed top-level statements (forced mode).
	if wantModule {
		if !hasAwaitIdentifier(sf) {
			return false, false
		}
	} else if !hasTopLevelAwaitContextStatement(sf) {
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

func hasAwaitIdentifier(sf *ast.SourceFile) bool {
	found := false
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if utils.IsJSDocSyntaxNode(node) {
			return false
		}
		if node.Kind == ast.KindIdentifier && node.Text() == "await" {
			found = true
			return true
		}
		return node.ForEachChild(visit)
	}
	sf.Node.ForEachChild(visit)
	return found
}

func hasTopLevelAwaitContextStatement(sf *ast.SourceFile) bool {
	if sf.Statements == nil {
		return false
	}
	for _, stmt := range sf.Statements.Nodes {
		if stmt.Flags&ast.NodeFlagsAwaitContext != 0 {
			return true
		}
	}
	return false
}

func walkReparsedSourceFile(ctx rule.RuleContext, forceModule bool, parseSourceFile sourceFileParser) {
	reparsed := parseSourceFile(ast.SourceFileParseOptions{
		FileName:                       ctx.SourceFile.FileName(),
		PathKey:                        ctx.SourceFile.PathKey(),
		ExternalModuleIndicatorOptions: ast.ExternalModuleIndicatorOptions{Force: forceModule},
	}, ctx.SourceFile.Text(), ctx.SourceFile.ScriptKind)
	if len(reparsed.Diagnostics()) > 0 || len(reparsed.JSDiagnostics()) > 0 {
		return
	}
	ast.SetParentInChildren(reparsed.AsNode())

	// Collect host spread boundaries lazily once per file so ordinary spreads
	// whose boundaries agree across both ASTs skip redundant full-file parses.
	var hostSpreads map[spreadBoundary]struct{}
	hostSpreadsBuilt := false
	validateFix := func(boundary spreadBoundary, insertStart int) bool {
		if !hostSpreadsBuilt {
			hostSpreads = collectHostSpreads(ctx.SourceFile)
			hostSpreadsBuilt = true
		}
		if _, ok := hostSpreads[boundary]; ok {
			return true
		}
		return fixParsesCleanly(ctx.SourceFile, insertStart, boundary.argEnd, parseSourceFile)
	}

	visitSpreads(reparsed, func(node *ast.Node) {
		argument := node.Expression()
		if !shouldRequireParentheses(argument, node.Kind) {
			return
		}
		reportSpreadArgument(ctx, reparsed, node, argument, validateFix)
	})
}

func visitSpreads(sf *ast.SourceFile, fn func(*ast.Node)) {
	checkJSX := sf.LanguageVariant == core.LanguageVariantJSX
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
			fn(node)
		case ast.KindJsxSpreadAttribute:
			if checkJSX {
				fn(node)
			}
		}
		node.ForEachChild(visit)
		return false
	}
	sf.Node.ForEachChild(visit)
}

func collectHostSpreads(sf *ast.SourceFile) map[spreadBoundary]struct{} {
	var spreads map[spreadBoundary]struct{}
	visitSpreads(sf, func(node *ast.Node) {
		argument := node.Expression()
		if argument == nil {
			return
		}
		if node.Kind != ast.KindJsxSpreadAttribute && utils.IsInDestructuringAssignment(node) {
			return
		}
		if spreads == nil {
			spreads = make(map[spreadBoundary]struct{})
		}
		spreads[spreadBoundary{
			kind:     node.Kind,
			argPos:   argument.Pos(),
			argStart: scanner.GetTokenPosOfNode(argument, sf, false),
			argEnd:   argument.End(),
		}] = struct{}{}
	})
	return spreads
}

func reportSpreadArgument(
	ctx rule.RuleContext,
	sourceFile *ast.SourceFile,
	node *ast.Node,
	argument *ast.Node,
	validateFix func(boundary spreadBoundary, insertStart int) bool,
) {
	// In tsgo, destructuring assignment rest targets (`[...a as any] = arr`,
	// `({...a as any} = obj)`) parse as SpreadElement/SpreadAssignment instead
	// of ESTree's RestElement.
	if node.Kind != ast.KindJsxSpreadAttribute && utils.IsInDestructuringAssignment(node) {
		return
	}

	boundary := spreadBoundary{
		kind:     node.Kind,
		argPos:   argument.Pos(),
		argStart: scanner.GetTokenPosOfNode(argument, sourceFile, false),
		argEnd:   argument.End(),
	}
	ctx.ReportRangeWithDeferredFixes(
		core.NewTextRange(boundary.argStart, boundary.argEnd),
		requireSpreadParenthesesMessage,
		func() []rule.RuleFix {
			insertStart, ok := leadingFixInsertPos(sourceFile, boundary.argPos, boundary.argStart)
			if !ok {
				return nil
			}
			// When the rule reparsed under a different module goal than the host
			// program and this spread's boundary differs from the host AST,
			// withhold edits that the host parser cannot parse cleanly on the
			// next pass.
			if validateFix != nil && !validateFix(boundary, insertStart) {
				return nil
			}
			return []rule.RuleFix{
				rule.RuleFixReplaceRange(core.NewTextRange(insertStart, insertStart), "("),
				rule.RuleFixReplaceRange(core.NewTextRange(boundary.argEnd, boundary.argEnd), ")"),
			}
		},
	)
}

func fixParsesCleanly(hostFile *ast.SourceFile, insertStart, argEnd int, parseSourceFile sourceFileParser) bool {
	text := hostFile.Text()
	candidate := text[:insertStart] + "(" + text[insertStart:argEnd] + ")" + text[argEnd:]
	reparsed := parseSourceFile(hostFile.ParseOptions(), candidate, hostFile.ScriptKind)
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
