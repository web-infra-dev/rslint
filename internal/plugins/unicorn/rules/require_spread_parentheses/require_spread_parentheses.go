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

const (
	asyncStmtPrefix     = "async () => {\n"
	asyncStmtSuffix     = "\n}"
	asyncExprStmtPrefix = "async () => {\nreturn (\n"
	asyncExprStmtSuffix = "\n)\n}"
)

func runRule(ctx rule.RuleContext, parseSourceFile sourceFileParser) rule.RuleListeners {
	sf := ctx.SourceFile
	if sf == nil {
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
	// In module mode, tsgo's `parsePropertyName` restores
	// `statementHasAwaitIdentifier` after parsing a `ComputedPropertyName`, so
	// top-level statements whose only `await` sits in an object/class computed
	// key skip `reparseTopLevelAwait` even in `.mjs` or files with `export`.
	if !sf.IsDeclarationFile && sf.ScriptKind != core.ScriptKindJSON &&
		ctx.LanguageOptions.EffectiveSourceType() == "module" &&
		strings.IndexByte(sf.Text(), '[') >= 0 &&
		utils.SourceFileMayHaveIdentifierInContext(ctx, "await") &&
		fileHasPendingComputedKeyAwait(sf) {
		walkModuleStatements(ctx, sf, parseSourceFile, nil)
		return nil
	}
	checkSpread := func(node *ast.Node) {
		argument := node.Expression()
		if !shouldRequireParentheses(argument, node.Kind) {
			return
		}
		reportSpreadArgument(ctx, sf, node, argument, 0, nil)
	}
	listeners := rule.RuleListeners{
		ast.KindSpreadElement:    checkSpread,
		ast.KindSpreadAssignment: checkSpread,
	}
	if sf.LanguageVariant == core.LanguageVariantJSX {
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
	if !utils.SourceFileMayHaveIdentifierInContext(ctx, "await") {
		return false, false
	}
	// Skip reparse when `await` only appeared in comments/strings/templates,
	// property names (`opts.await`), or non-top-level scopes: tsgo's top-level
	// await reparser only triggers on `Identifier("await")` tokens in outer
	// await context (module mode) and stamps `NodeFlagsAwaitContext` onto
	// reparsed top-level statements (forced mode).
	if wantModule {
		if !hasTopLevelAwaitIdentifier(sf.AsNode()) {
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

// Walks every node within root that evaluates in the enclosing top-level module
// Await context (skipping function/method/arrow bodies, parameter names/defaults,
// class field initializers, static blocks, enums, namespaces, ambient/type-only
// constructs, and JSDoc). Decorators on classes, members, and parameters, as
// well as computed property/method/accessor names, stay in the enclosing Await
// context (matching tsgo's parser).
func visitTopLevelAwaitContext(root *ast.Node, fn func(*ast.Node) bool) bool {
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if utils.IsJSDocSyntaxNode(node) || ast.HasSyntacticModifier(node, ast.ModifierFlagsAmbient) {
			return false
		}
		if fn(node) {
			return true
		}
		switch {
		case node.Kind == ast.KindPropertyDeclaration:
			return visitDecoratorsAndComputedName(node, visit)
		case ast.IsFunctionLike(node):
			return visitFunctionOuterAwaitChildren(node, visit)
		case node.Kind == ast.KindClassStaticBlockDeclaration,
			node.Kind == ast.KindEnumDeclaration,
			node.Kind == ast.KindModuleDeclaration,
			node.Kind == ast.KindInterfaceDeclaration,
			node.Kind == ast.KindTypeAliasDeclaration,
			node.Kind == ast.KindPropertySignature,
			ast.IsTypeNode(node):
			return false
		}
		return node.ForEachChild(visit)
	}
	return visit(root)
}

func isNonAwaitIdentifierPosition(node *ast.Node) bool {
	parent := node.Parent
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindPropertyAccessExpression,
		ast.KindPropertyAssignment,
		ast.KindPropertyDeclaration,
		ast.KindMethodDeclaration,
		ast.KindGetAccessor,
		ast.KindSetAccessor,
		ast.KindPropertySignature,
		ast.KindMethodSignature,
		ast.KindEnumMember,
		ast.KindJsxAttribute:
		return parent.Name() == node
	case ast.KindBindingElement, ast.KindImportSpecifier:
		return parent.PropertyName() == node
	case ast.KindExportSpecifier:
		return parent.Name() == node
	case ast.KindQualifiedName:
		return parent.AsQualifiedName().Right == node
	}
	return false
}

func hasTopLevelAwaitIdentifier(root *ast.Node) bool {
	return visitTopLevelAwaitContext(root, func(node *ast.Node) bool {
		return node.Kind == ast.KindIdentifier &&
			node.Text() == "await" &&
			!isNonAwaitIdentifierPosition(node)
	})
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

func fileHasPendingComputedKeyAwait(sf *ast.SourceFile) bool {
	if sf.Statements == nil {
		return false
	}
	for _, stmt := range sf.Statements.Nodes {
		if hasPendingComputedKeyAwait(stmt) {
			return true
		}
	}
	return false
}

func hasPendingComputedKeyAwait(stmt *ast.Node) bool {
	if stmt.Flags&ast.NodeFlagsAwaitContext != 0 {
		return false
	}
	return visitTopLevelAwaitContext(stmt, func(node *ast.Node) bool {
		return node.Kind == ast.KindComputedPropertyName &&
			node.Flags&ast.NodeFlagsAwaitContext == 0 &&
			hasTopLevelAwaitIdentifier(node)
	})
}

func visitDecoratorsAndComputedName(node *ast.Node, visit func(*ast.Node) bool) bool {
	if mods := node.Modifiers(); mods != nil {
		for _, mod := range mods.Nodes {
			if mod.Kind == ast.KindDecorator && visit(mod) {
				return true
			}
		}
	}
	if name := node.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
		return visit(name)
	}
	return false
}

func visitFunctionOuterAwaitChildren(node *ast.Node, visit func(*ast.Node) bool) bool {
	if visitDecoratorsAndComputedName(node, visit) {
		return true
	}
	// Parameter decorators evaluate in the outer Await context while parameter
	// names, types, initializers, and the body use the function's own context
	// (matching tsgo's parseParameterEx).
	if data := node.FunctionLikeData(); data != nil && data.Parameters != nil {
		for _, param := range data.Parameters.Nodes {
			if mods := param.Modifiers(); mods != nil {
				for _, mod := range mods.Nodes {
					if mod.Kind == ast.KindDecorator && visit(mod) {
						return true
					}
				}
			}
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

	validateFix := newHostBoundaryValidator(ctx.SourceFile, parseSourceFile)
	if forceModule {
		walkModuleStatements(ctx, reparsed, parseSourceFile, validateFix)
		return
	}

	visitSpreadsInNode(reparsed.AsNode(), reparsed.LanguageVariant == core.LanguageVariantJSX, func(node *ast.Node) {
		argument := node.Expression()
		if !shouldRequireParentheses(argument, node.Kind) {
			return
		}
		reportSpreadArgument(ctx, reparsed, node, argument, 0, validateFix)
	})
}

func newHostBoundaryValidator(
	hostFile *ast.SourceFile,
	parseSourceFile sourceFileParser,
) func(boundary spreadBoundary, insertStart int) bool {
	// Collect host spread boundaries lazily once per file so ordinary spreads
	// whose boundaries agree across both ASTs skip redundant full-file parses.
	var hostSpreads map[spreadBoundary]struct{}
	hostSpreadsBuilt := false
	return func(boundary spreadBoundary, insertStart int) bool {
		if !hostSpreadsBuilt {
			hostSpreads = collectHostSpreadsInNode(hostFile, hostFile.AsNode())
			hostSpreadsBuilt = true
		}
		if _, ok := hostSpreads[boundary]; ok {
			return true
		}
		return fixParsesCleanly(hostFile, insertStart, boundary.argEnd, parseSourceFile)
	}
}

func walkModuleStatements(
	ctx rule.RuleContext,
	sf *ast.SourceFile,
	parseSourceFile sourceFileParser,
	fileValidator func(boundary spreadBoundary, insertStart int) bool,
) {
	if sf.Statements == nil {
		return
	}
	stmts := sf.Statements.Nodes
	checkJSX := sf.LanguageVariant == core.LanguageVariantJSX
	for i := 0; i < len(stmts); {
		stmt := stmts[i]
		if !hasPendingComputedKeyAwait(stmt) {
			visitSpreadsInNode(stmt, checkJSX, func(node *ast.Node) {
				argument := node.Expression()
				if !shouldRequireParentheses(argument, node.Kind) {
					return
				}
				reportSpreadArgument(ctx, sf, node, argument, 0, fileValidator)
			})
			i++
			continue
		}

		// Try to reparse this single statement in an explicit Await context
		// first; if a regex literal inside the computed key crossed `;` onto
		// following statements on the same line, extend to the same-line run.
		endIdx := i
		wrapped, offsetDelta, ok := parseWrappedModuleStatements(sf, stmts[i:i+1], parseSourceFile)
		if !ok {
			if sameLineEnd := sameLineStatementEndIndex(stmts, i, sf); sameLineEnd > i {
				endIdx = sameLineEnd
				wrapped, offsetDelta, ok = parseWrappedModuleStatements(sf, stmts[i:endIdx+1], parseSourceFile)
			}
		}
		if ok {
			validator := fileValidator
			if validator == nil {
				validator = newHostStatementsValidator(ctx.SourceFile, stmts[i:endIdx+1], parseSourceFile)
			}
			visitSpreadsInNode(wrapped.block, checkJSX, func(node *ast.Node) {
				argument := node.Expression()
				if !shouldRequireParentheses(argument, node.Kind) {
					return
				}
				reportSpreadArgument(ctx, wrapped.file, node, argument, offsetDelta, validator)
			})
		}
		i = endIdx + 1
	}
}

type wrappedStatementAST struct {
	file  *ast.SourceFile
	block *ast.Node
}

func parseWrappedModuleStatements(
	sf *ast.SourceFile,
	stmts []*ast.Node,
	parseSourceFile sourceFileParser,
) (wrappedStatementAST, int, bool) {
	first := stmts[0]
	last := stmts[len(stmts)-1]
	stmtStart := scanner.GetTokenPosOfNode(first, sf, false)
	stmtEnd := last.End()
	text := sf.Text()
	if stmtStart < 0 || stmtEnd <= stmtStart || stmtEnd > len(text) {
		return wrappedStatementAST{}, 0, false
	}

	wrapAsExpr := len(stmts) == 1 && hasDefaultExportModifier(first)
	sliceText := maskTopLevelExportModifiers(first, sf, text[stmtStart:stmtEnd], stmtStart, wrapAsExpr)
	prefix, suffix := asyncStmtPrefix, asyncStmtSuffix
	if wrapAsExpr {
		prefix, suffix = asyncExprStmtPrefix, asyncExprStmtSuffix
	}
	wrappedText := prefix + sliceText + suffix
	wrappedFile := parseSourceFile(ast.SourceFileParseOptions{
		FileName: sf.FileName(),
		PathKey:  sf.PathKey(),
	}, wrappedText, sf.ScriptKind)
	if len(wrappedFile.Diagnostics()) > 0 || len(wrappedFile.JSDiagnostics()) > 0 {
		return wrappedStatementAST{}, 0, false
	}
	if wrappedFile.Statements == nil || len(wrappedFile.Statements.Nodes) != 1 {
		return wrappedStatementAST{}, 0, false
	}
	exprStmt := wrappedFile.Statements.Nodes[0]
	if exprStmt.Kind != ast.KindExpressionStatement {
		return wrappedStatementAST{}, 0, false
	}
	arrow := exprStmt.Expression()
	if arrow == nil || arrow.Kind != ast.KindArrowFunction || arrow.Body() == nil {
		return wrappedStatementAST{}, 0, false
	}
	ast.SetParentInChildren(wrappedFile.AsNode())
	return wrappedStatementAST{file: wrappedFile, block: arrow.Body()}, stmtStart - len(prefix), true
}

func hasDefaultExportModifier(stmt *ast.Node) bool {
	mods := stmt.Modifiers()
	if mods == nil {
		return false
	}
	hasExport := false
	hasDefault := false
	for _, mod := range mods.Nodes {
		switch mod.Kind {
		case ast.KindExportKeyword:
			hasExport = true
		case ast.KindDefaultKeyword:
			hasDefault = true
		}
	}
	return hasExport && hasDefault
}

// Replaces top-level `export` (and `default` / `abstract` when wrapping a
// default-exported declaration as an expression) with equal-length spaces so
// the statement parses inside `async () => { ... }` while preserving exact byte
// offsets for every remaining token.
func maskTopLevelExportModifiers(
	stmt *ast.Node,
	sf *ast.SourceFile,
	sliceText string,
	stmtStart int,
	wrapAsExpr bool,
) string {
	mods := stmt.Modifiers()
	if mods == nil {
		return sliceText
	}
	var buf []byte
	for _, mod := range mods.Nodes {
		shouldMask := mod.Kind == ast.KindExportKeyword ||
			(wrapAsExpr && (mod.Kind == ast.KindDefaultKeyword || mod.Kind == ast.KindAbstractKeyword))
		if !shouldMask {
			continue
		}
		modStart := scanner.GetTokenPosOfNode(mod, sf, false) - stmtStart
		modEnd := mod.End() - stmtStart
		if modStart < 0 || modEnd <= modStart || modEnd > len(sliceText) {
			continue
		}
		if buf == nil {
			buf = []byte(sliceText)
		}
		for j := modStart; j < modEnd; j++ {
			buf[j] = ' '
		}
	}
	if buf == nil {
		return sliceText
	}
	return string(buf)
}

func sameLineStatementEndIndex(stmts []*ast.Node, startIdx int, sf *ast.SourceFile) int {
	text := sf.Text()
	idx := startIdx
	for idx+1 < len(stmts) {
		nextStart := scanner.GetTokenPosOfNode(stmts[idx+1], sf, false)
		if hasLineTerminator(text[stmts[idx].End():nextStart]) {
			break
		}
		idx++
	}
	return idx
}

func hasLineTerminator(s string) bool {
	for i := range len(s) {
		switch s[i] {
		case '\n', '\r':
			return true
		case 0xe2: // UTF-8 lead byte for U+2028 (E2 80 A8) and U+2029 (E2 80 A9)
			if i+2 < len(s) && s[i+1] == 0x80 && (s[i+2] == 0xa8 || s[i+2] == 0xa9) {
				return true
			}
		}
	}
	return false
}

func newHostStatementsValidator(
	hostFile *ast.SourceFile,
	hostStmts []*ast.Node,
	parseSourceFile sourceFileParser,
) func(boundary spreadBoundary, insertStart int) bool {
	var hostSpreads map[spreadBoundary]struct{}
	hostSpreadsBuilt := false
	return func(boundary spreadBoundary, insertStart int) bool {
		if !hostSpreadsBuilt {
			for _, stmt := range hostStmts {
				hostSpreads = appendHostSpreadsInNode(hostFile, stmt, hostSpreads)
			}
			hostSpreadsBuilt = true
		}
		if _, ok := hostSpreads[boundary]; ok {
			return true
		}
		return fixParsesCleanly(hostFile, insertStart, boundary.argEnd, parseSourceFile)
	}
}

func visitSpreadsInNode(root *ast.Node, checkJSX bool, fn func(*ast.Node)) {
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
	root.ForEachChild(visit)
}

func collectHostSpreadsInNode(sf *ast.SourceFile, root *ast.Node) map[spreadBoundary]struct{} {
	return appendHostSpreadsInNode(sf, root, nil)
}

func appendHostSpreadsInNode(
	sf *ast.SourceFile,
	root *ast.Node,
	spreads map[spreadBoundary]struct{},
) map[spreadBoundary]struct{} {
	visitSpreadsInNode(root, sf.LanguageVariant == core.LanguageVariantJSX, func(node *ast.Node) {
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
	offsetDelta int,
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
		argPos:   argument.Pos() + offsetDelta,
		argStart: scanner.GetTokenPosOfNode(argument, sourceFile, false) + offsetDelta,
		argEnd:   argument.End() + offsetDelta,
	}
	ctx.ReportRangeWithDeferredFixes(
		core.NewTextRange(boundary.argStart, boundary.argEnd),
		requireSpreadParenthesesMessage,
		func() []rule.RuleFix {
			insertStart, ok := leadingFixInsertPos(ctx.SourceFile, boundary.argPos, boundary.argStart)
			if !ok {
				return nil
			}
			// When the rule reparsed under a different module/await goal than
			// the host program and this spread's boundary differs from the host
			// AST, withhold edits that the host parser cannot parse cleanly on
			// the next pass.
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
