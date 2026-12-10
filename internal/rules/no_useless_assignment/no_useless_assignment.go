package no_useless_assignment

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"

	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/cfg"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

func buildMessage(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unnecessaryAssignment",
		Description: "The value assigned to '" + name + "' is not used in subsequent statements.",
	}
}

// https://eslint.org/docs/latest/rules/no-useless-assignment
var NoUselessAssignmentRule = rule.Rule{
	Name:   "no-useless-assignment",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if ctx.Refs == nil {
			return rule.RuleListeners{}
		}

		var byRoot map[*ast.Node][]rawAssignment
		var rootOrder []*ast.Node
		collect := func(node *ast.Node) {
			collectAssignmentNode(&ctx, node, func(raw rawAssignment) {
				if byRoot == nil {
					byRoot = make(map[*ast.Node][]rawAssignment)
				}
				if _, seen := byRoot[raw.root]; !seen {
					rootOrder = append(rootOrder, raw.root)
				}
				byRoot[raw.root] = append(byRoot[raw.root], raw)
			})
		}

		listeners := rule.RuleListeners{
			ast.KindVariableDeclaration:    collect,
			ast.KindBinaryExpression:       collect,
			ast.KindPrefixUnaryExpression:  collect,
			ast.KindPostfixUnaryExpression: collect,
		}
		statements := ctx.SourceFile.Statements
		if statements == nil || len(statements.Nodes) == 0 {
			return listeners
		}
		lastTopLevelNode := statements.Nodes[len(statements.Nodes)-1]
		listeners[rule.ListenerOnExit(lastTopLevelNode.Kind)] = func(node *ast.Node) {
			if node == lastTopLevelNode {
				reportAssignments(&ctx, byRoot, rootOrder)
			}
		}
		return listeners
	},
}

// rawAssignment is one syntactic write found in the file before it is known
// whether the variable it targets can be tracked.
type rawAssignment struct {
	identifier *ast.Node
	root       *ast.Node
	sym        *ast.Symbol
}

func reportAssignments(
	ctx *rule.RuleContext,
	byRoot map[*ast.Node][]rawAssignment,
	rootOrder []*ast.Node,
) {
	if len(rootOrder) == 0 {
		return
	}
	sourceFile := ctx.SourceFile
	isModule := ast.IsExternalModule(sourceFile)
	var exportedSymbols map[*ast.Symbol]bool
	if isModule {
		exportedSymbols = collectLocallyExportedSymbols(ctx)
	}
	jsxReads := collectClassicJSXFactoryReads(ctx, byRoot, isModule, exportedSymbols)

	var reports []*ast.Node
	for _, root := range rootOrder {
		reports = append(reports, analyzeRoot(ctx, root, byRoot[root], isModule, exportedSymbols, jsxReads)...)
	}

	// ESLint verifies one code path at a time and its reports are ordered by
	// position afterwards; match that so nested functions don't reorder output.
	slices.SortFunc(reports, func(a, b *ast.Node) int { return a.Pos() - b.Pos() })
	for _, identifier := range reports {
		ctx.ReportNode(identifier, buildMessage(identifier.Text()))
	}
}

// collectAssignmentNode reports every variable write represented by node. The
// shared linter traversal supplies each candidate node, including assignments
// inside computed property names of assignment patterns.
func collectAssignmentNode(ctx *rule.RuleContext, node *ast.Node, emit func(rawAssignment)) {
	add := func(target *ast.Node) {
		forEachTargetIdentifier(target, func(identifier *ast.Node) {
			sym := symbolOfTarget(ctx, identifier)
			if sym == nil {
				return
			}
			root := syncDeclarationRoot(sym, identifier)
			if root == nil {
				return
			}
			emit(rawAssignment{identifier: identifier, root: root, sym: sym})
		})
	}

	switch node.Kind {
	case ast.KindVariableDeclaration:
		if decl := node.AsVariableDeclaration(); decl.Initializer != nil {
			add(decl.Name())
		}
	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		if ast.IsAssignmentOperator(binary.OperatorToken.Kind) {
			add(binary.Left)
		}
	case ast.KindPrefixUnaryExpression:
		unary := node.AsPrefixUnaryExpression()
		if unary.Operator == ast.KindPlusPlusToken || unary.Operator == ast.KindMinusMinusToken {
			add(unary.Operand)
		}
	case ast.KindPostfixUnaryExpression:
		add(node.AsPostfixUnaryExpression().Operand)
	}
}

// syncDeclarationRoot returns the declaration root of sym when node executes
// synchronously within it (including inside static class initializers of
// classes evaluated in that root). Keeping each variable anchored to its own
// declaration root ensures static-block locals do not inherit an enclosing
// loop or `try` block, while writes to outer variables inside static blocks
// still analyze in the outer variable's root.
func syncDeclarationRoot(sym *ast.Symbol, node *ast.Node) *ast.Node {
	for _, decl := range sym.Declarations() {
		name := decl.Name()
		if name == nil {
			continue
		}
		declRoot := cfg.RootOf(name)
		if declRoot != nil && cfg.RunsSynchronouslyIn(node, declRoot) {
			return declRoot
		}
	}
	return nil
}

// forEachTargetIdentifier yields every identifier an assignment target writes
// to, mirroring ESLint's `extractIdentifiersFromPattern`. A target wrapped in
// a TS assertion — `x as T`, `x!`, `x satisfies T`, `<T>x` — yields nothing:
// upstream does not treat those wrappers as patterns, so such a write is
// invisible to the rule.
func forEachTargetIdentifier(node *ast.Node, cb func(*ast.Node)) {
	node = ast.SkipParentheses(node)
	if node == nil {
		return
	}
	switch node.Kind {
	case ast.KindIdentifier:
		cb(node)

	case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
		utils.CollectBindingNames(node, func(identifier *ast.Node, _ string) {
			cb(identifier)
		})

	case ast.KindObjectLiteralExpression:
		for _, property := range node.AsObjectLiteralExpression().Properties.Nodes {
			switch property.Kind {
			case ast.KindPropertyAssignment:
				forEachTargetIdentifier(property.AsPropertyAssignment().Initializer, cb)
			case ast.KindShorthandPropertyAssignment:
				forEachTargetIdentifier(property.AsShorthandPropertyAssignment().Name(), cb)
			case ast.KindSpreadAssignment:
				forEachTargetIdentifier(property.AsSpreadAssignment().Expression, cb)
			}
		}

	case ast.KindArrayLiteralExpression:
		for _, element := range node.AsArrayLiteralExpression().Elements.Nodes {
			forEachTargetIdentifier(element, cb)
		}

	case ast.KindSpreadElement:
		forEachTargetIdentifier(node.AsSpreadElement().Expression, cb)

	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		if binary.OperatorToken.Kind == ast.KindEqualsToken {
			forEachTargetIdentifier(binary.Left, cb)
		}
	}
}

// symbolOfTarget resolves the variable an assignment target names. Declaration
// names carry their symbol directly; every other target is a reference the
// binder-backed index can resolve.
func symbolOfTarget(ctx *rule.RuleContext, identifier *ast.Node) *ast.Symbol {
	parent := identifier.Parent
	if parent != nil && parent.Name() == identifier {
		switch parent.Kind {
		case ast.KindVariableDeclaration, ast.KindBindingElement:
			return parent.Symbol()
		}
	}
	return ctx.Refs.Resolve(identifier)
}

func analyzeRoot(
	ctx *rule.RuleContext,
	root *ast.Node,
	raws []rawAssignment,
	isModule bool,
	exportedSymbols map[*ast.Symbol]bool,
	jsxReads map[*ast.Symbol][]*ast.Node,
) []*ast.Node {
	readNodes := make(map[*ast.Node]int)
	// Nonnegative indices identify tracked variables in the liveness bit sets;
	// -1 records a symbol that cannot be tracked in this root.
	trackedState := make(map[*ast.Symbol]int)
	variableCount := 0
	var writes []cfg.VariableWrite
	var readsScratch []*ast.Node

	for _, raw := range raws {
		variable, known := trackedState[raw.sym]
		if !known {
			variable = -1
			tracked := isTrackable(ctx, raw.sym, root, isModule, exportedSymbols)
			if tracked {
				// The variable is only usable when every read of it happens in
				// this same code path: a read from a nested function may run at
				// any time, so no assignment to the variable can be proven
				// unused.
				readsScratch = appendReadReferences(readsScratch[:0], ctx, raw.sym)
				if extra := jsxReads[raw.sym]; len(extra) > 0 {
					readsScratch = append(readsScratch, extra...)
				}
				reads := readsScratch
				if len(reads) == 0 {
					// An entirely unread variable is `no-unused-vars`' business.
					tracked = false
				} else {
					for _, read := range reads {
						if !cfg.RunsSynchronouslyIn(read, root) {
							tracked = false
							break
						}
					}
				}
				if tracked {
					variable = variableCount
					variableCount++
					for _, read := range reads {
						readNodes[read] = variable
					}
				}
			}
			trackedState[raw.sym] = variable
		}
		if variable < 0 {
			continue
		}
		if writes == nil {
			writes = make([]cfg.VariableWrite, 0, len(raws))
		}
		writes = append(writes, cfg.VariableWrite{Node: raw.identifier, Variable: variable})
	}

	checker := identifierSafetyChecker{ctx: ctx, root: root, isModule: isModule}
	reports := cfg.DeadWrites(root, readNodes, writes, variableCount, &cfg.IdentifierSafety{
		Read:  checker.isSafeRead,
		Write: checker.isSafeWrite,
	})
	// Try-block writes still overwrite variables, but this rule never reports
	// them because their values can escape through an exception.
	reports = slices.DeleteFunc(reports, func(identifier *ast.Node) bool { return inTryBlockOfRoot(identifier, root) })
	return reports
}

// isTrackable reports whether assignments to sym can be proven unused: the
// variable must be declared in this very code path and must not be reachable
// from outside the file through an export — either ES module syntax or an
// `/* exported */` comment naming a global.
func isTrackable(
	ctx *rule.RuleContext,
	sym *ast.Symbol,
	root *ast.Node,
	isModule bool,
	exportedSymbols map[*ast.Symbol]bool,
) bool {
	if len(sym.Declarations()) == 0 {
		return false
	}
	if ctx.Exported.Has(sym.Name()) {
		for _, decl := range sym.Declarations() {
			if ctx.IsExportedGlobalBinding(decl.Symbol(), sym.Name()) {
				return false
			}
		}
	}
	declaredHere := false
	for _, decl := range sym.Declarations() {
		name := decl.Name()
		if name == nil {
			continue
		}
		if cfg.RootOf(name) == root {
			declaredHere = true
			break
		}
	}
	if !declaredHere {
		return false
	}
	if isModule && root.Kind == ast.KindSourceFile && isExported(sym, exportedSymbols, root) {
		return false
	}
	return true
}

// isExported reports whether a module-level binding leaves the file, in which
// case a later assignment to it can still be observed elsewhere. Both an
// `export` modifier and an `export { ... }` re-export apply to one concrete
// binding; a block-scoped variable that merely shares its name stays local.
func isExported(sym *ast.Symbol, exportedSymbols map[*ast.Symbol]bool, root *ast.Node) bool {
	if exportedSymbols[sym] {
		return true
	}
	for _, decl := range sym.Declarations() {
		// `export let x = 1` and `export let { x } = obj` carry the modifier
		// on the variable statement; climb to it from the declarator or the
		// binding element.
		target := decl
	climb:
		for target != nil {
			switch target.Kind {
			case ast.KindBindingElement, ast.KindObjectBindingPattern, ast.KindArrayBindingPattern,
				ast.KindVariableDeclaration, ast.KindVariableDeclarationList:
				target = target.Parent
			default:
				break climb
			}
		}
		if target == nil || target.Parent != root {
			continue
		}
		if ast.HasSyntacticModifier(target, ast.ModifierFlagsExport) {
			return true
		}
	}
	return false
}

// collectLocallyExportedSymbols resolves the local targets of `export { ... }`
// declarations. Symbol identity preserves hoisted `var` bindings declared in
// nested statements without confusing block-scoped shadows of the same name.
func collectLocallyExportedSymbols(ctx *rule.RuleContext) map[*ast.Symbol]bool {
	var symbols map[*ast.Symbol]bool
	for _, statement := range ctx.SourceFile.Statements.Nodes {
		if statement.Kind != ast.KindExportDeclaration {
			continue
		}
		export := statement.AsExportDeclaration()
		if export.ModuleSpecifier != nil || export.ExportClause == nil ||
			export.ExportClause.Kind != ast.KindNamedExports {
			continue
		}
		for _, element := range export.ExportClause.AsNamedExports().Elements.Nodes {
			specifier := element.AsExportSpecifier()
			local := specifier.PropertyName
			if local == nil {
				local = specifier.Name()
			}
			if local == nil || local.Kind != ast.KindIdentifier {
				continue
			}
			sym := ctx.Refs.Resolve(local)
			if sym == nil {
				continue
			}
			if symbols == nil {
				symbols = make(map[*ast.Symbol]bool)
			}
			symbols[sym] = true
		}
	}
	return symbols
}

// appendReadReferences appends the identifiers that read sym to reads. A
// compound assignment or an update expression reads its target before writing
// it, so those count as reads too. The caller reuses reads across symbols in
// one root to avoid allocating a short-lived slice for every binding.
func appendReadReferences(reads []*ast.Node, ctx *rule.RuleContext, sym *ast.Symbol) []*ast.Node {
	for _, ref := range ctx.Refs.References(sym) {
		if !utils.IsWriteReference(ref) || isReadWriteReference(ref) {
			reads = append(reads, ref)
		}
	}
	return reads
}

// collectClassicJSXFactoryReads resolves implicit classic JSX factory and
// fragment-factory reads for trackable assigned symbols whose name matches the
// active classic runtime. Each read is attached to a distinct AST node visited
// by the CFG before JSX attributes and children (`JsxOpeningElement`,
// `JsxSelfClosingElement`, `JsxFragment`, and `JsxOpeningFragment` for an
// explicit fragment factory), so CFG liveness reflects classic JSX evaluation
// order and closure capture.
func collectClassicJSXFactoryReads(
	ctx *rule.RuleContext,
	byRoot map[*ast.Node][]rawAssignment,
	isModule bool,
	exportedSymbols map[*ast.Symbol]bool,
) map[*ast.Symbol][]*ast.Node {
	sourceFile := ctx.SourceFile
	if sourceFile == nil || sourceFile.LanguageVariant != core.LanguageVariantJSX {
		return nil
	}
	jsx := scopeanalysis.ClassicJSXRuntimeWithReactSettings(*ctx)
	factory, fragment := jsx.Factory, jsx.Fragment
	if fragment == factory {
		fragment = ""
	}
	if factory == "" && fragment == "" {
		return nil
	}

	var declToSym map[*ast.Node]*ast.Symbol
	var seenSymbols map[*ast.Symbol]struct{}
	for root, raws := range byRoot {
		for _, raw := range raws {
			name := raw.sym.Name()
			if name != factory && name != fragment {
				continue
			}
			if _, seen := seenSymbols[raw.sym]; seen {
				continue
			}
			if !isTrackable(ctx, raw.sym, root, isModule, exportedSymbols) {
				continue
			}
			if seenSymbols == nil {
				seenSymbols = make(map[*ast.Symbol]struct{})
				declToSym = make(map[*ast.Node]*ast.Symbol)
			}
			seenSymbols[raw.sym] = struct{}{}
			for _, decl := range raw.sym.Declarations() {
				declToSym[decl] = raw.sym
				if declName := decl.Name(); declName != nil {
					declToSym[declName] = raw.sym
				}
			}
		}
	}
	if len(declToSym) == 0 || sourceFile.SubtreeFacts()&ast.SubtreeContainsJsx == 0 {
		return nil
	}

	manager := scopeanalysis.Declarations(*ctx)
	var readsBySym map[*ast.Symbol][]*ast.Node
	record := func(readNode *ast.Node, resolveNode *ast.Node, name string) {
		var emitted, ambient []*scope.Variable
		resolved := scopeanalysis.WalkJSXFactoryBindings(manager, resolveNode, name, jsx.PreserveConstEnums, func(decls []*scope.Variable, isEmitted bool) {
			if isEmitted {
				emitted = decls
			} else if ambient == nil {
				ambient = decls
			}
		})
		// Prefer the runtime-emitted binding; fall back to the nearest ambient
		// (`declare`) binding only when lookup did not terminate at an emitted
		// binding or an implicit non-arrow `arguments` binding.
		targetDecls := emitted
		if !resolved {
			targetDecls = ambient
		}
		for _, decl := range targetDecls {
			sym := declToSym[decl.ID]
			if sym == nil {
				sym = declToSym[decl.DefNode]
			}
			if sym == nil {
				continue
			}
			if readsBySym == nil {
				readsBySym = make(map[*ast.Symbol][]*ast.Node)
			}
			readsBySym[sym] = append(readsBySym[sym], readNode)
			return
		}
	}

	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if utils.IsJSDocCommentSyntax(node) {
			return false
		}
		switch node.Kind {
		case ast.KindJsxOpeningElement, ast.KindJsxSelfClosingElement:
			if factory != "" {
				record(node, node, factory)
			}
		case ast.KindJsxFragment:
			if factory != "" {
				record(node, node, factory)
			}
			if fragment != "" {
				if opening := node.AsJsxFragment().OpeningFragment; opening != nil {
					record(opening, node, fragment)
				}
			}
		}
		if node.SubtreeFacts()&ast.SubtreeContainsJsx != 0 {
			node.ForEachChild(visit)
		}
		return false
	}
	sourceFile.AsNode().ForEachChild(visit)
	return readsBySym
}

func isReadWriteReference(node *ast.Node) bool {
	current := node
	parent := node.Parent
	for parent != nil {
		switch parent.Kind {
		case ast.KindParenthesizedExpression, ast.KindNonNullExpression,
			ast.KindAsExpression, ast.KindTypeAssertionExpression, ast.KindSatisfiesExpression:
			current = parent
			parent = parent.Parent
			continue
		}
		break
	}
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindBinaryExpression:
		binary := parent.AsBinaryExpression()
		return binary.Left == current &&
			binary.OperatorToken.Kind != ast.KindEqualsToken &&
			ast.IsAssignmentOperator(binary.OperatorToken.Kind)
	case ast.KindPrefixUnaryExpression:
		unary := parent.AsPrefixUnaryExpression()
		return unary.Operand == current &&
			(unary.Operator == ast.KindPlusPlusToken || unary.Operator == ast.KindMinusMinusToken)
	case ast.KindPostfixUnaryExpression:
		return parent.AsPostfixUnaryExpression().Operand == current
	}
	return false
}

// inTryBlockOfRoot reports whether node sits in the `try` block of a statement
// belonging to the same code path.
func inTryBlockOfRoot(node *ast.Node, root *ast.Node) bool {
	previous := node
	for current := node.Parent; current != nil && current != root; current = current.Parent {
		if current.Kind == ast.KindTryStatement && current.AsTryStatement().TryBlock == previous {
			return true
		}
		previous = current
	}
	return false
}

type safeAccessRange struct {
	minPos int
	maxEnd int
}

type safeAccessInfo struct {
	readAlways  bool
	writeAlways bool
	readRanges  []safeAccessRange
	writeRanges []safeAccessRange
}

// identifierSafetyChecker evaluates whether an identifier read or write inside
// `root` is provably incapable of throwing (no enclosing `with` lookup, no
// unresolved global, no temporal dead zone, and for writes no immutable binding)
// in O(1) per reference by caching each symbol's initialized source ranges once
// per root. Inside-root `with` blocks are filtered by `cfg.Builder.withDepth`.
type identifierSafetyChecker struct {
	ctx           *rule.RuleContext
	root          *ast.Node
	isModule      bool
	checkedWith   bool
	rootInWith    bool
	bySymbolCache map[*ast.Symbol]safeAccessInfo
}

func (c *identifierSafetyChecker) hasOuterWith() bool {
	if !c.checkedWith {
		c.checkedWith = true
		c.rootInWith = ast.FindAncestorKind(c.root, ast.KindWithStatement) != nil
	}
	return c.rootInWith
}

func (c *identifierSafetyChecker) symbolInfo(sym *ast.Symbol) safeAccessInfo {
	info, ok := c.bySymbolCache[sym]
	if !ok {
		if c.bySymbolCache == nil {
			c.bySymbolCache = make(map[*ast.Symbol]safeAccessInfo)
		}
		info = c.computeSymbolInfo(sym)
		c.bySymbolCache[sym] = info
	}
	return info
}

func (c *identifierSafetyChecker) isSafeRead(node *ast.Node) bool {
	sym := c.ctx.Refs.ResolveInFile(node)
	if sym == nil {
		switch node.Text() {
		case "undefined", "Infinity", "NaN":
			return !c.hasOuterWith() &&
				c.ctx.Globals.Access(node.Text()) == utils.GlobalAccessReadonly &&
				c.ctx.Refs.IsGlobalReference(node)
		}
		return false
	}
	info := c.symbolInfo(sym)
	if info.readAlways {
		return true
	}
	pos, end := node.Pos(), node.End()
	for _, r := range info.readRanges {
		if r.minPos <= pos && end <= r.maxEnd {
			return true
		}
	}
	return false
}

func (c *identifierSafetyChecker) isSafeWrite(node *ast.Node) bool {
	if node == nil || node.Kind != ast.KindIdentifier {
		return false
	}
	// Initializing a block-scoped variable, parameter, or catch binding cannot
	// fail with TypeError on `const`/`using` or a read-only global property.
	// Non-block-scoped `var` declarations still resolve through their symbol so
	// top-level script `var` bindings (which write to `globalThis`) remain unsafe.
	var sym *ast.Symbol
	if parent := node.Parent; parent != nil && parent.Name() == node {
		switch parent.Kind {
		case ast.KindVariableDeclaration:
			if parent.Parent != nil &&
				(parent.Parent.Kind == ast.KindCatchClause || parent.Parent.Flags&ast.NodeFlagsBlockScoped != 0) {
				return true
			}
			sym = parent.Symbol()
		case ast.KindBindingElement:
			if isBlockScopedBindingElement(parent) {
				return true
			}
			sym = parent.Symbol()
		}
	}
	if sym == nil {
		sym = c.ctx.Refs.ResolveInFile(node)
	}
	if sym == nil {
		return false
	}
	info := c.symbolInfo(sym)
	if info.writeAlways {
		return true
	}
	pos, end := node.Pos(), node.End()
	for _, r := range info.writeRanges {
		if r.minPos <= pos && end <= r.maxEnd {
			return true
		}
	}
	return false
}

func isBlockScopedBindingElement(node *ast.Node) bool {
	for current := node; current != nil; current = current.Parent {
		switch current.Kind {
		case ast.KindBindingElement, ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
			continue
		case ast.KindParameter, ast.KindCatchClause:
			return true
		case ast.KindVariableDeclaration:
			return current.Parent != nil &&
				(current.Parent.Kind == ast.KindCatchClause || current.Parent.Flags&ast.NodeFlagsBlockScoped != 0)
		default:
			return false
		}
	}
	return false
}

func (c *identifierSafetyChecker) computeSymbolInfo(sym *ast.Symbol) safeAccessInfo {
	var info safeAccessInfo
	hasImmutableDecl := false
	for _, decl := range sym.Declarations() {
		for decl != nil {
			switch decl.Kind {
			case ast.KindBindingElement, ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
				decl = decl.Parent
				continue
			}
			break
		}
		if decl == nil || decl.Flags&ast.NodeFlagsAmbient != 0 {
			continue
		}
		switch decl.Kind {
		case ast.KindParameter:
			fn := decl.Parent
			if fn == nil {
				continue
			}
			if fn != c.root && c.hasOuterWith() {
				continue
			}
			if body := fn.Body(); body != nil {
				r := safeAccessRange{minPos: body.Pos(), maxEnd: body.End()}
				info.readRanges = append(info.readRanges, r)
				info.writeRanges = append(info.writeRanges, r)
			}
			if fn == c.root {
				r := safeAccessRange{minPos: decl.End(), maxEnd: fn.End()}
				info.readRanges = append(info.readRanges, r)
				info.writeRanges = append(info.writeRanges, r)
			}

		case ast.KindFunctionDeclaration:
			fnRoot := cfg.RootOf(decl)
			if decl.Body() != nil && fnRoot != nil && (fnRoot.Kind != ast.KindSourceFile || c.isModule) &&
				(cfg.RunsSynchronouslyIn(decl, c.root) || !c.hasOuterWith()) {
				info.readAlways = true
				info.writeAlways = true
			}

		case ast.KindFunctionExpression:
			hasImmutableDecl = true
			if body := decl.Body(); body != nil && (decl == c.root || !c.hasOuterWith()) {
				info.readRanges = append(info.readRanges, safeAccessRange{minPos: body.Pos(), maxEnd: body.End()})
			}

		case ast.KindClassExpression, ast.KindImportSpecifier, ast.KindImportClause, ast.KindNamespaceImport:
			hasImmutableDecl = true

		case ast.KindClassDeclaration:
			if ast.HasSyntacticModifier(decl, ast.ModifierFlagsAmbient) {
				continue
			}
			if r, ok := precedingListRange(decl, c.root); ok {
				info.readRanges = append(info.readRanges, r)
				info.writeRanges = append(info.writeRanges, r)
			}

		case ast.KindVariableDeclaration:
			parent := decl.Parent
			if parent == nil {
				continue
			}
			if parent.Kind == ast.KindCatchClause {
				if block := parent.AsCatchClause().Block; block != nil && (cfg.RunsSynchronouslyIn(parent, c.root) || !c.hasOuterWith()) {
					r := safeAccessRange{minPos: block.Pos(), maxEnd: block.End()}
					info.readRanges = append(info.readRanges, r)
					info.writeRanges = append(info.writeRanges, r)
				}
				continue
			}
			if parent.Kind != ast.KindVariableDeclarationList {
				continue
			}
			stmt := parent.Parent
			if stmt != nil && (stmt.Flags&ast.NodeFlagsAmbient != 0 || ast.HasSyntacticModifier(stmt, ast.ModifierFlagsAmbient)) {
				continue
			}
			if parent.Flags&ast.NodeFlagsBlockScoped == 0 {
				// Non-ambient `var` is hoisted and initialized to `undefined` on
				// entering its var-scope (function, static block, or ES module).
				// Exclude script-level `var`, which binds on the global object.
				varRoot := cfg.RootOf(decl)
				if varRoot != nil && (varRoot.Kind != ast.KindSourceFile || c.isModule) &&
					(cfg.RunsSynchronouslyIn(decl, c.root) || !c.hasOuterWith()) {
					info.readAlways = true
					info.writeAlways = true
				}
				continue
			}
			mutable := parent.Flags&ast.NodeFlagsConst == 0 && !ast.IsVarUsing(parent) && !ast.IsVarAwaitUsing(parent)
			if !mutable {
				hasImmutableDecl = true
			}
			if stmt == nil || !cfg.RunsSynchronouslyIn(stmt, c.root) {
				continue
			}
			addRange := func(r safeAccessRange) {
				info.readRanges = append(info.readRanges, r)
				if mutable {
					info.writeRanges = append(info.writeRanges, r)
				}
			}
			switch stmt.Kind {
			case ast.KindVariableStatement:
				if r, ok := precedingListRange(stmt, c.root); ok {
					addRange(r)
				}
				addRange(safeAccessRange{minPos: decl.End(), maxEnd: parent.End()})
			case ast.KindForStatement:
				if stmt.AsForStatement().Initializer == parent {
					addRange(safeAccessRange{minPos: parent.End(), maxEnd: stmt.End()})
				}
			case ast.KindForInStatement, ast.KindForOfStatement:
				if body := stmt.AsForInOrOfStatement().Statement; body != nil {
					addRange(safeAccessRange{minPos: body.Pos(), maxEnd: body.End()})
				}
			}
		}
	}
	if hasImmutableDecl {
		info.writeAlways = false
		info.writeRanges = nil
	}
	return info
}

func precedingListRange(stmt *ast.Node, root *ast.Node) (safeAccessRange, bool) {
	parent := stmt.Parent
	if parent == nil {
		return safeAccessRange{}, false
	}
	switch parent.Kind {
	case ast.KindBlock, ast.KindSourceFile, ast.KindCaseClause, ast.KindDefaultClause:
	default:
		return safeAccessRange{}, false
	}
	if !cfg.RunsSynchronouslyIn(stmt, root) {
		return safeAccessRange{}, false
	}
	return safeAccessRange{minPos: stmt.End(), maxEnd: parent.End()}, true
}
