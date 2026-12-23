package no_useless_backreference

import (
	"strconv"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

const (
	maxPatternProbeDepth = 6
	maxPatternProbeSteps = 64
	maxConstFlowSteps    = 32
)

func consumeProbeBudget(budget *int) bool {
	if *budget <= 0 {
		return false
	}
	*budget--
	return true
}

func (cache *regExpConstructorCache) hasRegExpName(ctx rule.RuleContext) bool {
	if !cache.hasRegExpNameChecked {
		cache.hasRegExpNameChecked = true
		cache.hasRegExpNameValue = utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "RegExp")
	}
	return cache.hasRegExpNameValue
}

// canUseBinderRefs reports whether cache.resolveLocalInFile agrees with the
// active evaluator/checker on every non-exported in-file value binding in
// ctx.SourceFile.
//
// Script files can merge top-level `var` declarations across files, and
// top-level `namespace` / `enum` containers can merge members across files
// (where a binder-only walk could pick an outer binding instead of a merged
// member from another file). External ES modules without top-level namespaces
// or enums cannot merge non-exported value bindings across files.
//
// When ctx.TypeChecker is present, we resolve through binder.NameResolver with
// the program's CompilerOptions rather than ctx.Refs.ResolveInFile: RefStore
// applies ESLint-scope barriers (computed member names, class-expression
// decorators, block-nested namespaces, and pre-ES2020 parameter initializers)
// that diverge from TypeChecker's binder lookup.
func (cache *regExpConstructorCache) canUseBinderRefs(ctx rule.RuleContext) bool {
	if cache.useBinderRefsChecked {
		return cache.useBinderRefsValue
	}
	return cache.initBinderRefs(ctx)
}

func (cache *regExpConstructorCache) initBinderRefs(ctx rule.RuleContext) bool {
	cache.useBinderRefsChecked = true
	if ctx.SourceFile == nil ||
		!ast.IsExternalModule(ctx.SourceFile) ||
		sourceFileHasTopLevelMergedContainer(ctx.SourceFile) {
		return false
	}
	if ctx.TypeChecker != nil {
		prog := program.FromContext(&ctx)
		if prog == nil || prog.Options() == nil || !ctx.SourceFile.IsBound() {
			return false
		}
		cache.typeChecker = ctx.TypeChecker
		cache.nameResolver = binder.NameResolver{
			CompilerOptions: prog.Options(),
			Lookup:          cache.lookupValueOrAlias,
		}
		cache.useBinderRefsValue = true
	} else {
		cache.useBinderRefsValue = ctx.Refs != nil
	}
	return cache.useBinderRefsValue
}

func (cache *regExpConstructorCache) lookupValueOrAlias(
	symbols ast.SymbolTable,
	name string,
	meaning ast.SymbolFlags,
) *ast.Symbol {
	if meaning == 0 {
		return nil
	}
	sym := symbols.Get(name)
	if sym == nil {
		return nil
	}
	if sym.Flags()&meaning != 0 {
		return sym
	}
	if sym.Flags()&ast.SymbolFlagsAlias != 0 && cache.aliasMatchesValue(sym) {
		return sym
	}
	return nil
}

func (cache *regExpConstructorCache) aliasMatchesValue(sym *ast.Symbol) bool {
	if cached, ok := cache.aliasHasValue[sym]; ok {
		return cached
	}
	hasValue := cache.typeChecker.GetSymbolFlags(sym, false)&ast.SymbolFlagsValue != 0
	if cache.aliasHasValue == nil {
		cache.aliasHasValue = make(map[*ast.Symbol]bool)
	}
	cache.aliasHasValue[sym] = hasValue
	return hasValue
}

func (cache *regExpConstructorCache) resolveLocalInFile(ctx rule.RuleContext, ident *ast.Node) *ast.Symbol {
	if ident == nil || ident.Kind != ast.KindIdentifier || ast.NodeIsMissing(ident) {
		return nil
	}
	if ctx.TypeChecker != nil {
		return cache.nameResolver.Resolve(
			ident,
			ident.AsIdentifier().Text,
			ast.SymbolFlagsValue,
			nil,
			false, // isUse
			true,  // excludeGlobals
		)
	}
	return ctx.Refs.ResolveInFile(ident)
}

// isUnshadowedGlobalBuiltin mirrors StaticStringEvaluator.isBuiltinIdentifier
// for an identifier in a file where canResolveLocalInFile is already true.
func isUnshadowedGlobalBuiltin(
	ctx rule.RuleContext,
	ident *ast.Node,
	name string,
	cache *regExpConstructorCache,
) bool {
	if ident.Flags&ast.NodeFlagsInWithStatement != 0 || !ctx.Globals.Access(name).IsDeclared() {
		return false
	}
	if ctx.TypeChecker != nil {
		return !cache.isShadowed(ctx.SourceFile, ident, name)
	}
	return ctx.Refs != nil && ctx.Refs.IsGlobalNameReference(ident, name, ast.SymbolFlagsAll)
}

func canResolveLocalInFile(ctx rule.RuleContext, expr *ast.Node, cache *regExpConstructorCache) bool {
	return cache.canUseBinderRefs(ctx) && !hasEnclosingModuleOrEnum(expr)
}

func (cache *regExpConstructorCache) isLocallyExportedTopLevelName(ctx rule.RuleContext, nameNode *ast.Node) bool {
	if nameNode == nil || nameNode.Kind != ast.KindIdentifier || ctx.SourceFile == nil {
		return false
	}
	if !cache.exportedLocalsChecked {
		cache.exportedLocalsChecked = true
		cache.exportedLocals, cache.hasOpaqueExportAssign = collectExportedTopLevelLocalNames(ctx.SourceFile)
	}
	if cache.hasOpaqueExportAssign {
		return true
	}
	return cache.exportedLocals[nameNode.AsIdentifier().Text]
}

// collectExportedTopLevelLocalNames collects top-level local names exported
// indirectly via `export { C }`, `export { C as Alias }`, `export default C`,
// or `export = C`. Cross-file `declare module` augmentations can merge
// interfaces onto exported classes, functions, and enums through any of these
// export forms.
func collectExportedTopLevelLocalNames(sf *ast.SourceFile) (map[string]bool, bool) {
	if sf == nil || sf.Statements == nil {
		return nil, false
	}
	var names map[string]bool
	record := func(name string) {
		if names == nil {
			names = make(map[string]bool)
		}
		names[name] = true
	}
	for _, stmt := range sf.Statements.Nodes {
		switch stmt.Kind {
		case ast.KindExportDeclaration:
			ed := stmt.AsExportDeclaration()
			if ed == nil || ed.ModuleSpecifier != nil || ed.ExportClause == nil ||
				ed.ExportClause.Kind != ast.KindNamedExports {
				continue
			}
			ne := ed.ExportClause.AsNamedExports()
			if ne == nil || ne.Elements == nil {
				continue
			}
			for _, specNode := range ne.Elements.Nodes {
				spec := specNode.AsExportSpecifier()
				if spec == nil {
					continue
				}
				local := spec.PropertyName
				if local == nil {
					local = spec.Name()
				}
				if local != nil && local.Kind == ast.KindIdentifier {
					record(local.AsIdentifier().Text)
				}
			}
		case ast.KindExportAssignment:
			ea := stmt.AsExportAssignment()
			if ea == nil {
				continue
			}
			expr := utils.SkipAssertionsAndParens(ea.Expression)
			if expr != nil && expr.Kind == ast.KindIdentifier {
				record(expr.AsIdentifier().Text)
			} else if ea.IsExportEquals {
				return names, true
			}
		}
	}
	return names, false
}

func isExportedTopLevelDeclaration(ctx rule.RuleContext, decl *ast.Node, cache *regExpConstructorCache) bool {
	if ast.HasSyntacticModifier(decl, ast.ModifierFlagsExport|ast.ModifierFlagsDefault) {
		return true
	}
	if ctx.SourceFile != nil && decl.Parent == ctx.SourceFile.AsNode() {
		return cache.isLocallyExportedTopLevelName(ctx, decl.Name())
	}
	return false
}

func sourceFileHasTopLevelMergedContainer(sf *ast.SourceFile) bool {
	if sf == nil || sf.Statements == nil {
		return false
	}
	for _, stmt := range sf.Statements.Nodes {
		switch stmt.Kind {
		case ast.KindModuleDeclaration, ast.KindEnumDeclaration:
			return true
		}
	}
	return false
}

func hasEnclosingModuleOrEnum(node *ast.Node) bool {
	for parent := node.Parent; parent != nil; parent = parent.Parent {
		switch parent.Kind {
		case ast.KindModuleDeclaration, ast.KindEnumDeclaration:
			return true
		}
	}
	return false
}

// isDefinitelyNonRegExpLocalCallee reports whether an identifier callee is
// provably unable to evaluate to TypeScript's builtin `RegExpConstructor` type.
//
// Callers must separately ensure that effective-global alias provenance cannot
// resolve callee to a RegExp alias (for example, `!cache.hasRegExpName(ctx)`,
// or after `classifyRegExpAliasIdentifier` proved `!dependency.hasRoot`).
func isDefinitelyNonRegExpLocalCallee(
	ctx rule.RuleContext,
	callee *ast.Node,
	cache *regExpConstructorCache,
) bool {
	if callee == nil || callee.Kind != ast.KindIdentifier ||
		callee.Flags&ast.NodeFlagsInWithStatement != 0 ||
		!canResolveLocalInFile(ctx, callee, cache) ||
		ast.IsInJSFile(ctx.SourceFile.AsNode()) {
		return false
	}
	symbol := cache.resolveLocalInFile(ctx, callee)
	if symbol == nil {
		return false
	}
	return isDefinitelyNonRegExpLocalSymbol(ctx, callee, symbol, cache)
}

func isDefinitelyNonRegExpLocalSymbol(
	ctx rule.RuleContext,
	callee *ast.Node,
	symbol *ast.Symbol,
	cache *regExpConstructorCache,
) bool {
	decls := symbol.Declarations()
	if len(decls) == 0 {
		return false
	}
	flags := symbol.Flags()
	// TypeScript's checkIdentifier only flow-narrows variables and import
	// aliases; functions, classes, and enums always evaluate to their declared
	// type without consulting control-flow narrowing. However, cross-file
	// `declare module` augmentations can merge an interface extending
	// `RegExpConstructor` onto any exported top-level class, function, or enum,
	// which the single-file binder symbol does not see — so only non-exported
	// declarations stay on this fast path.
	if flags&(ast.SymbolFlagsVariable|ast.SymbolFlagsAlias) == 0 {
		first := decls[0]
		if first == nil || first.Flags&ast.NodeFlagsAmbient != 0 {
			return false
		}
		switch first.Kind {
		case ast.KindFunctionDeclaration:
			for _, d := range decls {
				if d == nil || d.Kind != ast.KindFunctionDeclaration ||
					d.Flags&ast.NodeFlagsAmbient != 0 ||
					isExportedTopLevelDeclaration(ctx, d, cache) {
					return false
				}
			}
			return true
		case ast.KindFunctionExpression:
			return len(decls) == 1
		case ast.KindClassDeclaration:
			return len(decls) == 1 &&
				first.AsClassDeclaration().HeritageClauses == nil &&
				!isExportedTopLevelDeclaration(ctx, first, cache)
		case ast.KindClassExpression:
			return len(decls) == 1 && first.AsClassExpression().HeritageClauses == nil
		case ast.KindEnumDeclaration:
			for _, d := range decls {
				if d == nil || d.Kind != ast.KindEnumDeclaration ||
					d.Flags&ast.NodeFlagsAmbient != 0 ||
					isExportedTopLevelDeclaration(ctx, d, cache) {
					return false
				}
			}
			return true
		}
		return false
	}

	// Unannotated non-ambient `const` bindings initialized directly to an arrow
	// function, function expression, heritage-free class expression, or
	// literal cannot have declared type `RegExpConstructor`. When control flow
	// has no narrowing predicates or assertion calls reaching callee, their
	// type at callee equals that declared type.
	if flags&ast.SymbolFlagsAlias != 0 || len(decls) != 1 {
		return false
	}
	decl := decls[0]
	if decl == nil || decl.Kind != ast.KindVariableDeclaration ||
		decl.Flags&ast.NodeFlagsAmbient != 0 ||
		decl.Parent == nil || decl.Parent.Kind != ast.KindVariableDeclarationList ||
		!ast.IsVarConst(decl.Parent) {
		return false
	}
	vd := decl.AsVariableDeclaration()
	if vd == nil || vd.Type != nil || vd.Initializer == nil ||
		vd.Name() == nil || vd.Name().Kind != ast.KindIdentifier {
		return false
	}
	// Skip only parentheses (never type assertions such as `as RegExpConstructor`).
	init := ast.SkipParentheses(vd.Initializer)
	if init == nil {
		return false
	}
	switch init.Kind {
	case ast.KindArrowFunction,
		ast.KindFunctionExpression,
		ast.KindArrayLiteralExpression,
		ast.KindStringLiteral,
		ast.KindNoSubstitutionTemplateLiteral,
		ast.KindNumericLiteral,
		ast.KindBigIntLiteral,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindNullKeyword:
		return hasNoConstNarrowingFlow(callee, decl)
	case ast.KindClassExpression:
		return init.AsClassExpression().HeritageClauses == nil && hasNoConstNarrowingFlow(callee, decl)
	}
	return false
}

// hasNoConstNarrowingFlow reports whether the binder flow graph reaching callee
// contains no condition, assertion call, switch clause, or join label that
// could narrow a non-union `const` binding away from its declared type.
func hasNoConstNarrowingFlow(callee *ast.Node, decl *ast.Node) bool {
	flowData := callee.FlowNodeData()
	if flowData == nil || flowData.FlowNode == nil {
		return true
	}
	flow := flowData.FlowNode
	for range maxConstFlowSteps {
		if flow == nil {
			return true
		}
		flags := flow.Flags
		switch {
		case flags&ast.FlowFlagsUnreachable != 0:
			return true
		case flags&ast.FlowFlagsStart != 0:
			container := flow.Node
			if container == nil {
				return true
			}
			// If decl lives inside container, no narrowing outside container
			// can reference decl.
			if decl.Pos() >= container.Pos() && decl.End() <= container.End() {
				return true
			}
			// Match tsgo's checkIdentifier: closures inherit outer flow for
			// closed-over const bindings; ordinary function/method declarations
			// reset control flow at their start node.
			if ast.IsFunctionExpressionOrArrowFunction(container) ||
				isObjectLiteralOrClassExpressionMethodOrAccessor(container) {
				cFlow := container.FlowNodeData()
				if cFlow == nil {
					return true
				}
				flow = cFlow.FlowNode
				continue
			}
			return true
		case flags&(ast.FlowFlagsAssignment|ast.FlowFlagsArrayMutation) != 0:
			flow = flow.Antecedent
			continue
		default:
			return false
		}
	}
	return false
}

func isObjectLiteralOrClassExpressionMethodOrAccessor(node *ast.Node) bool {
	if node == nil || node.Parent == nil {
		return false
	}
	switch node.Kind {
	case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
		return node.Parent.Kind == ast.KindObjectLiteralExpression || node.Parent.Kind == ast.KindClassExpression
	}
	return false
}

// mayPatternEvalToBackreference is a sound, zero-allocation, O(1)-bounded
// negative pre-filter for StaticStringEvaluator.TryEvalAtRead / EvalAtRead
// followed by mayContainBackreference. Returning false proves that static
// evaluation either fails or produces a string without any backreference,
// avoiding unnecessary StaticStringEvaluator setup, symbol lookups, and
// deferred callee type checks. When the shared step budget is exhausted, it
// fails closed (returns true) so StaticStringEvaluator handles the expression
// with its memoized evaluator.
func mayPatternEvalToBackreference(
	ctx rule.RuleContext,
	node *ast.Node,
	cache *regExpConstructorCache,
	depth int,
	budget *int,
) bool {
	if !consumeProbeBudget(budget) || depth >= maxPatternProbeDepth {
		return true
	}
	expr := utils.SkipAssertionsAndParens(node)
	if expr == nil || !mayEvaluateToRegexPattern(expr) {
		return false
	}

	switch expr.Kind {
	case ast.KindStringLiteral:
		return mayContainBackreference(expr.AsStringLiteral().Text)
	case ast.KindNoSubstitutionTemplateLiteral:
		return mayContainBackreference(expr.AsNoSubstitutionTemplateLiteral().Text)
	case ast.KindThisKeyword,
		ast.KindSuperKeyword,
		ast.KindNewExpression,
		ast.KindAwaitExpression,
		ast.KindYieldExpression,
		ast.KindTypeOfExpression,
		ast.KindUndefinedKeyword:
		return false
	case ast.KindIdentifier:
		if !canResolveLocalInFile(ctx, expr, cache) {
			return true
		}
		name := expr.AsIdentifier().Text
		symbol := cache.resolveLocalInFile(ctx, expr)
		if symbol == nil {
			if (name == "undefined" || name == "Infinity" || name == "NaN") &&
				isUnshadowedGlobalBuiltin(ctx, expr, name, cache) {
				return false
			}
			return true
		}
		init, ok := singleLocalVariableInitializer(symbol, name)
		if !ok {
			return false
		}
		return mayPatternEvalToBackreference(ctx, init, cache, depth+1, budget)
	case ast.KindBinaryExpression:
		binary := expr.AsBinaryExpression()
		if binary == nil || binary.OperatorToken == nil {
			return false
		}
		switch binary.OperatorToken.Kind {
		case ast.KindCommaToken, ast.KindEqualsToken:
			return mayPatternEvalToBackreference(ctx, binary.Right, cache, depth+1, budget)
		case ast.KindPlusToken:
			if !mayNodeEvalToAnyStaticValue(ctx, binary.Left, cache, depth+1, budget) ||
				!mayNodeEvalToAnyStaticValue(ctx, binary.Right, cache, depth+1, budget) {
				return false
			}
			return !isNoBackslashConstant(ctx, expr, cache, depth, budget)
		case ast.KindBarBarToken, ast.KindAmpersandAmpersandToken, ast.KindQuestionQuestionToken:
			if !mayNodeEvalToAnyStaticValue(ctx, binary.Left, cache, depth+1, budget) {
				return false
			}
			return mayPatternEvalToBackreference(ctx, binary.Left, cache, depth+1, budget) ||
				mayPatternEvalToBackreference(ctx, binary.Right, cache, depth+1, budget)
		default:
			return false
		}
	case ast.KindConditionalExpression:
		conditional := expr.AsConditionalExpression()
		if conditional == nil || !mayNodeEvalToAnyStaticValue(ctx, conditional.Condition, cache, depth+1, budget) {
			return false
		}
		return mayPatternEvalToBackreference(ctx, conditional.WhenTrue, cache, depth+1, budget) ||
			mayPatternEvalToBackreference(ctx, conditional.WhenFalse, cache, depth+1, budget)
	case ast.KindTemplateExpression:
		if !mayTemplateSpansEval(ctx, expr, cache, depth+1, budget) {
			return false
		}
		return !isNoBackslashConstant(ctx, expr, cache, depth, budget)
	case ast.KindTaggedTemplateExpression:
		tagged := expr.AsTaggedTemplateExpression()
		if tagged == nil || tagged.Tag == nil {
			return false
		}
		tag := utils.SkipAssertionsAndParens(tagged.Tag)
		if tag == nil || !ast.IsAccessExpression(tag) {
			return false
		}
		if name, ok := utils.AccessExpressionStaticName(tag); ok && name != "raw" {
			return false
		}
		if !mayNodeEvalToAnyStaticValue(ctx, utils.AccessExpressionObject(tag), cache, depth+1, budget) {
			return false
		}
		if tagged.Template != nil && tagged.Template.Kind == ast.KindTemplateExpression {
			return mayTemplateSpansEval(ctx, tagged.Template, cache, depth+1, budget)
		}
		return true
	case ast.KindCallExpression:
		return mayCallEvalToBackreference(ctx, expr, cache, depth+1, budget)
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		return mayMemberAccessEvalToBackreference(ctx, expr, cache, depth+1, budget)
	default:
		return true
	}
}

func mayTemplateSpansEval(
	ctx rule.RuleContext,
	tmplNode *ast.Node,
	cache *regExpConstructorCache,
	depth int,
	budget *int,
) bool {
	if !consumeProbeBudget(budget) || depth >= maxPatternProbeDepth {
		return true
	}
	tmpl := tmplNode.AsTemplateExpression()
	if tmpl == nil || tmpl.TemplateSpans == nil {
		return true
	}
	for _, spanNode := range tmpl.TemplateSpans.Nodes {
		span := spanNode.AsTemplateSpan()
		if span == nil {
			if !consumeProbeBudget(budget) {
				return true
			}
			continue
		}
		if *budget <= 0 {
			return true
		}
		if !mayNodeEvalToAnyStaticValue(ctx, span.Expression, cache, depth, budget) {
			return false
		}
	}
	return true
}

func skipCallCalleeOuter(node *ast.Node) *ast.Node {
	if node == nil {
		return nil
	}
	// Match StaticStringEvaluator.objectPassThroughArgument, which unwraps
	// instantiation expressions such as `(Object.freeze<string>)(...)`.
	return ast.SkipOuterExpressions(
		node,
		ast.OEKParentheses|ast.OEKAssertions|ast.OEKExpressionsWithTypeArguments,
	)
}

func mayCallEvalToBackreference(
	ctx rule.RuleContext,
	callNode *ast.Node,
	cache *regExpConstructorCache,
	depth int,
	budget *int,
) bool {
	if !consumeProbeBudget(budget) || depth >= maxPatternProbeDepth {
		return true
	}
	call := callNode.AsCallExpression()
	if call == nil {
		return false
	}
	callCallee := skipCallCalleeOuter(call.Expression)
	if callCallee == nil {
		return false
	}
	if callCallee.Kind == ast.KindIdentifier {
		if !canResolveLocalInFile(ctx, callCallee, cache) {
			return true
		}
		name := callCallee.AsIdentifier().Text
		switch name {
		case "String":
			if cache.resolveLocalInFile(ctx, callCallee) != nil || !isUnshadowedGlobalBuiltin(ctx, callCallee, name, cache) {
				return true
			}
			args := callNode.Arguments()
			if len(args) == 0 {
				return false
			}
			for _, arg := range args {
				if *budget <= 0 {
					return true
				}
				target := arg
				if ast.IsSpreadElement(arg) {
					target = arg.Expression()
				}
				if !mayNodeEvalToAnyStaticValue(ctx, target, cache, depth, budget) {
					return false
				}
			}
			if !ast.IsSpreadElement(args[0]) && isNoBackslashConstant(ctx, args[0], cache, depth, budget) {
				return false
			}
			return true
		case "Boolean", "Number", "parseInt", "parseFloat", "isNaN", "isFinite":
			// Only non-string when not shadowed locally and the global builtin
			// is declared and unshadowed (otherwise StaticStringEvaluator falls
			// through to a cross-file global declaration such as `const Number = String`).
			return cache.resolveLocalInFile(ctx, callCallee) != nil || !isUnshadowedGlobalBuiltin(ctx, callCallee, name, cache)
		default:
			symbol := cache.resolveLocalInFile(ctx, callCallee)
			if symbol == nil {
				return true
			}
			init, ok := singleLocalVariableInitializer(symbol, name)
			if !ok {
				return false
			}
			unwrapped := utils.SkipAssertionsAndParens(init)
			return unwrapped != nil && (unwrapped.Kind == ast.KindIdentifier || ast.IsAccessExpression(unwrapped))
		}
	}
	if !ast.IsAccessExpression(callCallee) {
		return false
	}
	receiver := utils.AccessExpressionObject(callCallee)
	method, hasStaticName := utils.AccessExpressionStaticName(callCallee)
	if !hasStaticName {
		return mayNodeEvalToAnyStaticValue(ctx, receiver, cache, depth, budget)
	}
	if !isStaticStringMethodName(method) {
		return false
	}
	if !mayNodeEvalToAnyStaticValue(ctx, receiver, cache, depth, budget) {
		return false
	}
	switch method {
	case "freeze", "preventExtensions", "seal":
		args := callNode.Arguments()
		if len(args) == 0 || ast.IsSpreadElement(args[0]) {
			return false
		}
		return mayPatternEvalToBackreference(ctx, args[0], cache, depth, budget)
	case "slice", "trim", "trimStart", "trimLeft", "trimEnd", "trimRight",
		"toUpperCase", "toLowerCase", "substring", "substr", "charAt":
		if !mayReceiverEvalToString(ctx, receiver, cache, depth, budget) {
			return false
		}
		if text, ok := resolvePlainLocalStringLiteral(ctx, receiver, cache); ok && !strings.ContainsRune(text, '\\') {
			return false
		}
	case "at":
		if text, ok := resolvePlainLocalStringLiteral(ctx, receiver, cache); ok && !strings.ContainsRune(text, '\\') {
			return false
		}
	case "join":
		if arrLit := resolveLocalArrayLiteral(ctx, receiver, cache); arrLit != nil {
			return mayLocalArrayJoinBeBackref(ctx, callNode, arrLit, true, cache, depth, budget)
		}
	case "toString":
		if text, ok := resolvePlainLocalStringLiteral(ctx, receiver, cache); ok && !strings.ContainsRune(text, '\\') {
			return false
		}
		if arrLit := resolveLocalArrayLiteral(ctx, receiver, cache); arrLit != nil {
			return mayLocalArrayJoinBeBackref(ctx, callNode, arrLit, false, cache, depth, budget)
		}
	}
	return true
}

func mayMemberAccessEvalToBackreference(
	ctx rule.RuleContext,
	expr *ast.Node,
	cache *regExpConstructorCache,
	depth int,
	budget *int,
) bool {
	if !consumeProbeBudget(budget) || depth >= maxPatternProbeDepth {
		return true
	}
	objectNode := utils.SkipAssertionsAndParens(utils.AccessExpressionObject(expr))
	if objectNode == nil {
		return false
	}
	if expr.Kind == ast.KindElementAccessExpression {
		if !mayNodeEvalToAnyStaticValue(ctx, expr.AsElementAccessExpression().ArgumentExpression, cache, depth, budget) {
			return false
		}
	}
	if !mayNodeEvalToAnyStaticValue(ctx, objectNode, cache, depth, budget) {
		return false
	}
	key, hasStaticKey := utils.AccessExpressionStaticName(expr)
	if !hasStaticKey {
		return true
	}
	lit := resolveLocalAggregateLiteral(ctx, objectNode, cache)
	if lit == nil {
		return true
	}
	switch lit.Kind {
	case ast.KindObjectLiteralExpression:
		return mayPlainObjectLiteralMemberBeBackref(ctx, lit, key, cache, depth, budget)
	case ast.KindArrayLiteralExpression:
		return mayPlainArrayLiteralMemberBeBackref(ctx, lit, key, cache, depth, budget)
	}
	return true
}

// mayNodeEvalToAnyStaticValue is a sound, O(1)-bounded negative pre-filter for
// StaticStringEvaluator.evalValue (producing any JS static value, not only
// strings). Returning false proves StaticStringEvaluator.evalValue fails.
func mayNodeEvalToAnyStaticValue(
	ctx rule.RuleContext,
	node *ast.Node,
	cache *regExpConstructorCache,
	depth int,
	budget *int,
) bool {
	if !consumeProbeBudget(budget) || depth >= maxPatternProbeDepth {
		return true
	}
	expr := utils.SkipAssertionsAndParens(node)
	if expr == nil {
		return false
	}
	// An optional chain whose base evaluates to null/undefined short-circuits
	// to static `undefined`, even if its property or method is otherwise unknown.
	if ast.IsOptionalChain(expr) {
		return true
	}

	switch expr.Kind {
	case ast.KindThisKeyword,
		ast.KindSuperKeyword,
		ast.KindNewExpression,
		ast.KindAwaitExpression,
		ast.KindYieldExpression,
		ast.KindArrowFunction,
		ast.KindFunctionExpression,
		ast.KindClassExpression,
		ast.KindJsxElement,
		ast.KindJsxSelfClosingElement,
		ast.KindJsxFragment,
		ast.KindSpreadElement:
		return false
	case ast.KindIdentifier:
		if !canResolveLocalInFile(ctx, expr, cache) {
			return true
		}
		name := expr.AsIdentifier().Text
		// StaticStringEvaluator checks global builtins via utils.IsShadowed,
		// which does not mirror binder.NameResolver's computed-property or
		// pre-ES2020 parameter-initializer scope quirks. Treat every builtin
		// identifier name conservatively here.
		switch name {
		case "undefined", "Infinity", "NaN",
			"String", "Object", "Array", "Symbol", "Number", "Math", "Date", "JSON",
			"Boolean", "parseInt", "parseFloat", "isNaN", "isFinite":
			return true
		}
		symbol := cache.resolveLocalInFile(ctx, expr)
		if symbol == nil {
			return true
		}
		init, ok := singleLocalVariableInitializer(symbol, name)
		if !ok {
			return false
		}
		return mayNodeEvalToAnyStaticValue(ctx, init, cache, depth+1, budget)
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		objectNode := utils.SkipAssertionsAndParens(utils.AccessExpressionObject(expr))
		if objectNode == nil || !mayNodeEvalToAnyStaticValue(ctx, objectNode, cache, depth+1, budget) {
			return false
		}
		if expr.Kind == ast.KindElementAccessExpression {
			return mayNodeEvalToAnyStaticValue(ctx, expr.AsElementAccessExpression().ArgumentExpression, cache, depth+1, budget)
		}
		return true
	case ast.KindCallExpression:
		call := expr.AsCallExpression()
		if call == nil {
			return false
		}
		callCallee := skipCallCalleeOuter(call.Expression)
		if callCallee == nil {
			return false
		}
		if callCallee.Kind == ast.KindIdentifier {
			if !canResolveLocalInFile(ctx, callCallee, cache) {
				return true
			}
			name := callCallee.AsIdentifier().Text
			switch name {
			case "String", "Boolean", "Number", "parseInt", "parseFloat", "isNaN", "isFinite":
				return true
			default:
				symbol := cache.resolveLocalInFile(ctx, callCallee)
				if symbol == nil {
					return true
				}
				init, ok := singleLocalVariableInitializer(symbol, name)
				if !ok {
					return false
				}
				unwrapped := utils.SkipAssertionsAndParens(init)
				return unwrapped != nil && (unwrapped.Kind == ast.KindIdentifier || ast.IsAccessExpression(unwrapped))
			}
		}
		if !ast.IsAccessExpression(callCallee) {
			return false
		}
		if method, ok := utils.AccessExpressionStaticName(callCallee); ok && !isStaticAnyValueMethodName(method) {
			return false
		}
		return mayNodeEvalToAnyStaticValue(ctx, utils.AccessExpressionObject(callCallee), cache, depth+1, budget)
	case ast.KindTaggedTemplateExpression:
		tagged := expr.AsTaggedTemplateExpression()
		if tagged == nil || tagged.Tag == nil {
			return false
		}
		tag := utils.SkipAssertionsAndParens(tagged.Tag)
		if tag == nil || !ast.IsAccessExpression(tag) {
			return false
		}
		if name, ok := utils.AccessExpressionStaticName(tag); ok && name != "raw" {
			return false
		}
		if !mayNodeEvalToAnyStaticValue(ctx, utils.AccessExpressionObject(tag), cache, depth+1, budget) {
			return false
		}
		if tagged.Template != nil && tagged.Template.Kind == ast.KindTemplateExpression {
			return mayTemplateSpansEval(ctx, tagged.Template, cache, depth+1, budget)
		}
		return true
	case ast.KindTemplateExpression:
		return mayTemplateSpansEval(ctx, expr, cache, depth+1, budget)
	case ast.KindBinaryExpression:
		binary := expr.AsBinaryExpression()
		if binary == nil || binary.OperatorToken == nil {
			return false
		}
		switch binary.OperatorToken.Kind {
		case ast.KindCommaToken, ast.KindEqualsToken:
			return mayNodeEvalToAnyStaticValue(ctx, binary.Right, cache, depth+1, budget)
		case ast.KindBarBarToken, ast.KindAmpersandAmpersandToken, ast.KindQuestionQuestionToken:
			return mayNodeEvalToAnyStaticValue(ctx, binary.Left, cache, depth+1, budget)
		case ast.KindPlusToken,
			ast.KindMinusToken,
			ast.KindAsteriskToken,
			ast.KindSlashToken,
			ast.KindPercentToken,
			ast.KindAsteriskAsteriskToken,
			ast.KindBarToken,
			ast.KindAmpersandToken,
			ast.KindCaretToken,
			ast.KindLessThanLessThanToken,
			ast.KindGreaterThanGreaterThanToken,
			ast.KindGreaterThanGreaterThanGreaterThanToken,
			ast.KindEqualsEqualsToken,
			ast.KindExclamationEqualsToken,
			ast.KindEqualsEqualsEqualsToken,
			ast.KindExclamationEqualsEqualsToken,
			ast.KindLessThanToken,
			ast.KindLessThanEqualsToken,
			ast.KindGreaterThanToken,
			ast.KindGreaterThanEqualsToken:
			return mayNodeEvalToAnyStaticValue(ctx, binary.Left, cache, depth+1, budget) &&
				mayNodeEvalToAnyStaticValue(ctx, binary.Right, cache, depth+1, budget)
		default:
			return false
		}
	case ast.KindConditionalExpression:
		conditional := expr.AsConditionalExpression()
		if conditional == nil {
			return false
		}
		return mayNodeEvalToAnyStaticValue(ctx, conditional.Condition, cache, depth+1, budget)
	case ast.KindPrefixUnaryExpression:
		prefix := expr.AsPrefixUnaryExpression()
		if prefix == nil {
			return true
		}
		switch prefix.Operator {
		case ast.KindExclamationToken, ast.KindPlusToken, ast.KindMinusToken, ast.KindTildeToken:
			return mayNodeEvalToAnyStaticValue(ctx, prefix.Operand, cache, depth+1, budget)
		}
		return true
	case ast.KindTypeOfExpression:
		return mayNodeEvalToAnyStaticValue(ctx, expr.Expression(), cache, depth+1, budget)
	default:
		return true
	}
}

func singleLocalVariableInitializer(symbol *ast.Symbol, name string) (*ast.Node, bool) {
	if symbol == nil || len(symbol.Declarations()) != 1 {
		return nil, false
	}
	decl := symbol.Declarations()[0]
	if decl == nil || decl.Kind != ast.KindVariableDeclaration || decl.Flags&ast.NodeFlagsAmbient != 0 {
		return nil, false
	}
	vd := decl.AsVariableDeclaration()
	if vd == nil || vd.Initializer == nil ||
		vd.Name() == nil || vd.Name().Kind != ast.KindIdentifier ||
		vd.Name().AsIdentifier().Text != name {
		return nil, false
	}
	declList := decl.Parent
	if declList == nil || declList.Kind != ast.KindVariableDeclarationList ||
		ast.IsVarUsing(declList) || ast.IsVarAwaitUsing(declList) {
		return nil, false
	}
	return vd.Initializer, true
}

func mayReceiverEvalToString(
	ctx rule.RuleContext,
	receiver *ast.Node,
	cache *regExpConstructorCache,
	depth int,
	budget *int,
) bool {
	if !consumeProbeBudget(budget) || depth >= maxPatternProbeDepth {
		return true
	}
	expr := utils.SkipAssertionsAndParens(receiver)
	if expr == nil || !mayEvaluateToRegexPattern(expr) {
		return false
	}
	if expr.Kind == ast.KindIdentifier && canResolveLocalInFile(ctx, expr, cache) {
		name := expr.AsIdentifier().Text
		symbol := cache.resolveLocalInFile(ctx, expr)
		if symbol == nil {
			if (name == "undefined" || name == "Infinity" || name == "NaN") &&
				isUnshadowedGlobalBuiltin(ctx, expr, name, cache) {
				return false
			}
			return true
		}
		init, ok := singleLocalVariableInitializer(symbol, name)
		if !ok {
			return false
		}
		return mayReceiverEvalToString(ctx, init, cache, depth+1, budget)
	}
	return true
}

func resolvePlainLocalStringLiteral(
	ctx rule.RuleContext,
	node *ast.Node,
	cache *regExpConstructorCache,
) (string, bool) {
	expr := utils.SkipAssertionsAndParens(node)
	if expr == nil {
		return "", false
	}
	if text, ok := literalStringValue(expr); ok {
		return text, true
	}
	if expr.Kind == ast.KindIdentifier && canResolveLocalInFile(ctx, expr, cache) {
		symbol := cache.resolveLocalInFile(ctx, expr)
		init, ok := singleLocalVariableInitializer(symbol, expr.AsIdentifier().Text)
		if ok {
			if unwrapped := utils.SkipAssertionsAndParens(init); unwrapped != nil {
				return literalStringValue(unwrapped)
			}
		}
	}
	return "", false
}

func resolveLocalArrayLiteral(
	ctx rule.RuleContext,
	node *ast.Node,
	cache *regExpConstructorCache,
) *ast.Node {
	lit := resolveLocalAggregateLiteral(ctx, node, cache)
	if lit != nil && lit.Kind == ast.KindArrayLiteralExpression {
		return lit
	}
	return nil
}

func resolveLocalAggregateLiteral(
	ctx rule.RuleContext,
	node *ast.Node,
	cache *regExpConstructorCache,
) *ast.Node {
	expr := utils.SkipAssertionsAndParens(node)
	if expr == nil {
		return nil
	}
	if expr.Kind == ast.KindObjectLiteralExpression || expr.Kind == ast.KindArrayLiteralExpression {
		return expr
	}
	if expr.Kind == ast.KindIdentifier && canResolveLocalInFile(ctx, expr, cache) {
		symbol := cache.resolveLocalInFile(ctx, expr)
		init, ok := singleLocalVariableInitializer(symbol, expr.AsIdentifier().Text)
		if ok {
			unwrapped := utils.SkipAssertionsAndParens(init)
			if unwrapped != nil &&
				(unwrapped.Kind == ast.KindObjectLiteralExpression || unwrapped.Kind == ast.KindArrayLiteralExpression) {
				return unwrapped
			}
		}
	}
	return nil
}

func mayPlainObjectLiteralMemberBeBackref(
	ctx rule.RuleContext,
	lit *ast.Node,
	key string,
	cache *regExpConstructorCache,
	depth int,
	budget *int,
) bool {
	if !consumeProbeBudget(budget) || depth >= maxPatternProbeDepth || !isASCIIString(key) {
		return true
	}
	if ctx.SourceFile != nil && len(ctx.SourceFile.Diagnostics()) > 0 {
		// Scanner/parser error recovery (e.g., legacy octal literals under
		// SkipSyntaxCheck) can diverge from binder member keys; bail out.
		return true
	}
	obj := lit.AsObjectLiteralExpression()
	if obj == nil || obj.Properties == nil || len(obj.Properties.Nodes) == 0 {
		return false
	}
	// Reuse tsgo's O(1) binder member index (mirroring
	// StaticStringEvaluator.probeLiteralMember) rather than scanning every
	// property linearly on each read. Spread assignments, dynamic computed
	// keys, duplicate keys, and parse-error missing names all break the 1:1
	// mapping between properties and members.
	objSym := lit.Symbol()
	if objSym == nil {
		return true
	}
	members := objSym.Members()
	if members == nil || members.Len() != len(obj.Properties.Nodes) {
		return true
	}
	if members.Get("__proto__") != nil ||
		members.Get("+"+key) != nil ||
		(key == "0" && members.Get("-0") != nil) {
		return true
	}
	member := members.Get(key)
	if member == nil {
		// Mirror StaticStringEvaluator.probeLiteralMember: fall back on absent
		// keys rather than assuming no subtle key-encoding alias exists.
		return true
	}
	prop := member.ValueDeclaration()
	if prop == nil {
		return true
	}
	nameNode := prop.Name()
	if nameNode == nil {
		return true
	}
	var valueNode *ast.Node
	switch prop.Kind {
	case ast.KindPropertyAssignment:
		if ast.IsProtoSetter(nameNode) {
			return true
		}
		valueNode = prop.AsPropertyAssignment().Initializer
	case ast.KindShorthandPropertyAssignment:
		valueNode = nameNode
	default:
		// Method or accessor: bail out conservatively.
		return true
	}
	var propKey string
	switch nameNode.Kind {
	case ast.KindIdentifier:
		propKey = nameNode.AsIdentifier().Text
	case ast.KindStringLiteral:
		propKey = nameNode.AsStringLiteral().Text
	case ast.KindNoSubstitutionTemplateLiteral:
		propKey = nameNode.AsNoSubstitutionTemplateLiteral().Text
	case ast.KindNumericLiteral:
		propKey = nameNode.AsNumericLiteral().Text
	default:
		// Computed or other property name: fall back to StaticStringEvaluator.
		return true
	}
	if propKey != key {
		return true
	}
	return mayPatternEvalToBackreference(ctx, valueNode, cache, depth, budget)
}

func mayPlainArrayLiteralMemberBeBackref(
	ctx rule.RuleContext,
	lit *ast.Node,
	key string,
	cache *regExpConstructorCache,
	depth int,
	budget *int,
) bool {
	if !consumeProbeBudget(budget) || depth >= maxPatternProbeDepth || lit.SubtreeFacts()&ast.SubtreeContainsRestOrSpread != 0 {
		return true
	}
	if key == "length" {
		return false
	}
	index, ok := parseCanonicalArrayIndex(key)
	if !ok {
		return false
	}
	arr := lit.AsArrayLiteralExpression()
	if arr == nil || arr.Elements == nil || index >= len(arr.Elements.Nodes) {
		return false
	}
	elem := arr.Elements.Nodes[index]
	if elem == nil || elem.Kind == ast.KindOmittedExpression {
		return false
	}
	return mayPatternEvalToBackreference(ctx, elem, cache, depth, budget)
}

func mayLocalArrayJoinBeBackref(
	ctx rule.RuleContext,
	callNode *ast.Node,
	arrLit *ast.Node,
	acceptsSeparator bool,
	cache *regExpConstructorCache,
	depth int,
	budget *int,
) bool {
	if !consumeProbeBudget(budget) || depth >= maxPatternProbeDepth || arrLit.SubtreeFacts()&ast.SubtreeContainsRestOrSpread != 0 {
		return true
	}
	arr := arrLit.AsArrayLiteralExpression()
	if arr == nil || arr.Elements == nil {
		return false
	}
	hasBackslash := false
	for _, elem := range arr.Elements.Nodes {
		if !consumeProbeBudget(budget) {
			return true
		}
		if elem == nil || elem.Kind == ast.KindOmittedExpression {
			continue
		}
		unwrapped := utils.SkipAssertionsAndParens(elem)
		if unwrapped == nil || !mayNodeEvalToAnyStaticValue(ctx, unwrapped, cache, depth, budget) {
			return false
		}
		if text, ok := literalStringValue(unwrapped); ok {
			if strings.ContainsRune(text, '\\') {
				hasBackslash = true
			}
		} else if !isPlainNoBackslashScalar(unwrapped) {
			hasBackslash = true
		}
	}
	for i, arg := range callNode.Arguments() {
		if !consumeProbeBudget(budget) {
			return true
		}
		if ast.IsSpreadElement(arg) {
			return true
		}
		unwrapped := utils.SkipAssertionsAndParens(arg)
		if unwrapped == nil || !mayNodeEvalToAnyStaticValue(ctx, unwrapped, cache, depth, budget) {
			return false
		}
		if acceptsSeparator && i == 0 {
			if text, ok := literalStringValue(unwrapped); ok {
				if strings.ContainsRune(text, '\\') {
					hasBackslash = true
				}
			} else if !isPlainNoBackslashScalar(unwrapped) {
				hasBackslash = true
			}
		}
	}
	return hasBackslash
}

func isPlainNoBackslashScalar(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindNumericLiteral,
		ast.KindBigIntLiteral,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindNullKeyword:
		return true
	}
	return false
}

// isNoBackslashConstant reports whether node, if StaticStringEvaluator can
// fold it at all, is guaranteed to coerce to a string containing no backslash.
// Returning false is always safe (it simply lets the normal evaluator run).
func isNoBackslashConstant(
	ctx rule.RuleContext,
	node *ast.Node,
	cache *regExpConstructorCache,
	depth int,
	budget *int,
) bool {
	if !consumeProbeBudget(budget) || depth >= maxPatternProbeDepth {
		return false
	}
	expr := utils.SkipAssertionsAndParens(node)
	if expr == nil {
		return false
	}
	if text, ok := literalStringValue(expr); ok {
		return !strings.ContainsRune(text, '\\')
	}
	if isPlainNoBackslashScalar(expr) {
		return true
	}
	switch expr.Kind {
	case ast.KindIdentifier:
		if !canResolveLocalInFile(ctx, expr, cache) {
			return false
		}
		name := expr.AsIdentifier().Text
		symbol := cache.resolveLocalInFile(ctx, expr)
		if symbol == nil {
			return (name == "undefined" || name == "Infinity" || name == "NaN") &&
				isUnshadowedGlobalBuiltin(ctx, expr, name, cache)
		}
		init, ok := singleLocalVariableInitializer(symbol, name)
		if !ok {
			return false
		}
		return isNoBackslashConstant(ctx, init, cache, depth+1, budget)
	case ast.KindBinaryExpression:
		binary := expr.AsBinaryExpression()
		if binary != nil && binary.OperatorToken != nil && binary.OperatorToken.Kind == ast.KindPlusToken {
			return isNoBackslashConstant(ctx, binary.Left, cache, depth+1, budget) &&
				isNoBackslashConstant(ctx, binary.Right, cache, depth+1, budget)
		}
	case ast.KindTemplateExpression:
		tmpl := expr.AsTemplateExpression()
		if tmpl == nil {
			return false
		}
		if tmpl.Head != nil && strings.ContainsRune(tmpl.Head.Text(), '\\') {
			return false
		}
		if tmpl.TemplateSpans != nil {
			for _, spanNode := range tmpl.TemplateSpans.Nodes {
				if *budget <= 0 {
					return false
				}
				span := spanNode.AsTemplateSpan()
				if span == nil {
					return false
				}
				if span.Literal != nil && strings.ContainsRune(span.Literal.Text(), '\\') {
					return false
				}
				if !isNoBackslashConstant(ctx, span.Expression, cache, depth+1, budget) {
					return false
				}
			}
		}
		return true
	}
	return false
}

// isStaticStringMethodName lists every static access method name that
// StaticStringEvaluator.evalCallExpression can evaluate to a string value.
//
// Keep this allowlist (and isStaticAnyValueMethodName below) in sync with
// internal/utils/staticeval/static_string_evaluator.go (evalCallExpression,
// evalBuiltinStaticCall, evalArrayJoin, objectPassThroughMethods),
// static_string_evaluator_symbol.go (evalSymbolCall), and
// static_string_evaluator_numeric.go (evalNumericBuiltinCall).
func isStaticStringMethodName(name string) bool {
	switch name {
	case "keyFor",
		"fromCharCode",
		"at", "slice", "toString",
		"toUpperCase", "toLowerCase",
		"trim", "trimStart", "trimLeft", "trimEnd", "trimRight",
		"substring", "substr", "charAt", "concat",
		"join",
		"freeze", "preventExtensions", "seal":
		return true
	}
	return false
}

// isStaticAnyValueMethodName lists every static access method name that
// StaticStringEvaluator.evalCallExpression can evaluate to any static value.
func isStaticAnyValueMethodName(name string) bool {
	if isStaticStringMethodName(name) {
		return true
	}
	switch name {
	case "for",
		"parseInt", "parseFloat", "isNaN", "isFinite",
		"parse",
		"of",
		"indexOf", "charCodeAt", "codePointAt":
		return true
	}
	_, isMath := ecmascript.LookupMathBuiltin(name)
	return isMath
}

func parseCanonicalArrayIndex(key string) (int, bool) {
	if key == "0" {
		return 0, true
	}
	if key == "" || key[0] < '1' || key[0] > '9' {
		return 0, false
	}
	for i := 1; i < len(key); i++ {
		if key[i] < '0' || key[i] > '9' {
			return 0, false
		}
	}
	index, err := strconv.Atoi(key)
	if err != nil {
		return 0, false
	}
	return index, true
}

func isASCIIString(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}
