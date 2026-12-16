package no_useless_assignment

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"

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

		var collector rawCollector
		collect := func(node *ast.Node) {
			collectAssignmentNode(&ctx, node, &collector)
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
				reportAssignments(&ctx, &collector)
			}
		}
		return listeners
	},
}

// rawAssignment is one syntactic write found in the file before it is known
// whether the variable it targets can be tracked. Writes sharing a root are
// chained via next inside a single flat arena slice to avoid per-root slice
// allocations.
type rawAssignment struct {
	identifier *ast.Node
	sym        *ast.Symbol
	next       int
}

type rootBucket struct {
	root  *ast.Node
	head  int
	tail  int
	count int
}

type rawCollector struct {
	raws       []rawAssignment
	buckets    []rootBucket
	byRoot     map[*ast.Node]int
	lastRoot   *ast.Node
	lastBucket int
}

func (c *rawCollector) add(identifier, root *ast.Node, sym *ast.Symbol) {
	bucketIdx := -1
	if root == c.lastRoot {
		bucketIdx = c.lastBucket
	} else if c.byRoot != nil {
		if idx, ok := c.byRoot[root]; ok {
			bucketIdx = idx
		}
	} else {
		for i := range c.buckets {
			if c.buckets[i].root == root {
				bucketIdx = i
				break
			}
		}
	}
	rawIdx := len(c.raws)
	c.raws = append(c.raws, rawAssignment{identifier: identifier, sym: sym, next: -1})
	if bucketIdx < 0 {
		bucketIdx = len(c.buckets)
		c.buckets = append(c.buckets, rootBucket{
			root:  root,
			head:  rawIdx,
			tail:  rawIdx,
			count: 1,
		})
		if c.byRoot != nil {
			c.byRoot[root] = bucketIdx
		} else if len(c.buckets) > smallLookupLimit {
			c.byRoot = make(map[*ast.Node]int, len(c.buckets)*2)
			for i := range c.buckets {
				c.byRoot[c.buckets[i].root] = i
			}
		}
	} else {
		b := &c.buckets[bucketIdx]
		c.raws[b.tail].next = rawIdx
		b.tail = rawIdx
		b.count++
	}
	c.lastRoot = root
	c.lastBucket = bucketIdx
}

func (c *rawCollector) hasRoot(root *ast.Node) bool {
	if root == c.lastRoot {
		return true
	}
	if c.byRoot != nil {
		_, ok := c.byRoot[root]
		return ok
	}
	for i := range c.buckets {
		if c.buckets[i].root == root {
			return true
		}
	}
	return false
}

func reportAssignments(
	ctx *rule.RuleContext,
	collector *rawCollector,
) {
	if len(collector.buckets) == 0 {
		return
	}
	sourceFile := ctx.SourceFile
	sourceFileNode := sourceFile.AsNode()
	isModule := ast.IsExternalModule(sourceFile)
	var exportedSymbols map[*ast.Symbol]bool
	if isModule && collector.hasRoot(sourceFileNode) {
		exportedSymbols = collectLocallyExportedSymbols(ctx)
	}
	jsx := scopeanalysis.ClassicJSXRuntimeWithReactSettings(*ctx)
	jsxReads := collectClassicJSXFactoryReads(ctx, collector, isModule, exportedSymbols, jsx)

	// Phase 1: group writes per root, drop exported and try-only bindings, and
	// prove single-write variables live via a single-pass forward AST walk.
	var roots []rootWork
	var walker fastLivenessWalker
	var symIndex map[*ast.Symbol]int
	var symbolsScratch []rootSymbolState
	hasUnresolved := false

	for bi := range collector.buckets {
		bucket := &collector.buckets[bi]
		root := bucket.root
		if bucket.count == 0 {
			continue
		}
		symbols := symbolsScratch[:0]
		useMap := bucket.count > smallLookupLimit
		if useMap {
			if symIndex == nil {
				symIndex = make(map[*ast.Symbol]int, bucket.count)
			} else {
				clear(symIndex)
			}
		}
		for rawIdx := bucket.head; rawIdx >= 0; rawIdx = collector.raws[rawIdx].next {
			raw := collector.raws[rawIdx]
			idx := -1
			if useMap {
				if found, ok := symIndex[raw.sym]; ok {
					idx = found
				}
			} else {
				for i := range symbols {
					if symbols[i].sym == raw.sym {
						idx = i
						break
					}
				}
			}
			if idx < 0 {
				if isExportedBinding(ctx, raw.sym, root, isModule, exportedSymbols) {
					continue
				}
				idx = len(symbols)
				symbols = append(symbols, rootSymbolState{
					sym:        raw.sym,
					root:       root,
					firstWrite: raw.identifier,
				})
				if useMap {
					symIndex[raw.sym] = idx
				}
			} else {
				symbols[idx].extraWrites = append(symbols[idx].extraWrites, raw.identifier)
			}
		}
		if len(symbols) == 0 {
			symbolsScratch = symbols[:0]
			continue
		}

		walker.run(ctx, root, symbols, jsx.Automatic)

		unresolvedCount := 0
		for i := range symbols {
			s := &symbols[i]
			if s.resolved {
				continue
			}
			// Try-block writes are never reported; if every write to s in this
			// root sits in a try block, s cannot produce any diagnostic.
			if s.allWritesInTryBlock(root) {
				s.resolved = true
				continue
			}
			unresolvedCount++
		}
		if unresolvedCount > 0 {
			hasUnresolved = true
			// Retain only unresolved symbols so symbolsScratch can be reused for
			// subsequent roots without keeping resolved entries alive.
			retained := make([]rootSymbolState, 0, unresolvedCount)
			for i := range symbols {
				if !symbols[i].resolved {
					retained = append(retained, symbols[i])
				}
			}
			roots = append(roots, rootWork{root: root, symbols: retained})
		}
		clear(symbols)
		symbolsScratch = symbols[:0]
	}

	if !hasUnresolved {
		return
	}

	// Phase 2: collect read references only for symbols not already proved live
	// or skipped in Phase 1, scanning minimal disjoint root subtrees instead of
	// building RefStore's whole-file candidate index.
	collectRemainingReads(ctx, roots, ast.IsGlobalSourceFile(sourceFileNode))

	// Phase 3: run CFG dead-write analysis only for roots that still have at
	// least one tracked variable.
	var reports []*ast.Node
	for ri := range roots {
		reports = append(reports, analyzeRootRemaining(ctx, &roots[ri], jsxReads, jsx)...)
	}

	if len(reports) == 0 {
		return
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
func collectAssignmentNode(ctx *rule.RuleContext, node *ast.Node, collector *rawCollector) {
	switch node.Kind {
	case ast.KindVariableDeclaration:
		decl := node.AsVariableDeclaration()
		if decl.Initializer == nil {
			return
		}
		name := decl.Name()
		if name == nil {
			return
		}
		if name.Kind == ast.KindIdentifier {
			sym := node.Symbol()
			if sym == nil || len(sym.Declarations()) == 0 {
				return
			}
			root := cfg.RootOf(name)
			if root == nil {
				return
			}
			collector.add(name, root, sym)
			return
		}
		if name.Kind == ast.KindObjectBindingPattern || name.Kind == ast.KindArrayBindingPattern {
			// Every binding identifier inside a destructuring declaration shares
			// the declaration's own control-flow root.
			declRoot := cfg.RootOf(node)
			if declRoot == nil {
				return
			}
			forEachTargetIdentifier(name, func(identifier *ast.Node) {
				sym := symbolOfTarget(ctx, identifier)
				if sym == nil || len(sym.Declarations()) == 0 {
					return
				}
				collector.add(identifier, declRoot, sym)
			})
			return
		}
		collectExpressionAssignment(ctx, name, collector)

	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		if ast.IsAssignmentOperator(binary.OperatorToken.Kind) {
			collectExpressionAssignment(ctx, binary.Left, collector)
		}
	case ast.KindPrefixUnaryExpression:
		unary := node.AsPrefixUnaryExpression()
		if unary.Operator == ast.KindPlusPlusToken || unary.Operator == ast.KindMinusMinusToken {
			collectExpressionAssignment(ctx, unary.Operand, collector)
		}
	case ast.KindPostfixUnaryExpression:
		collectExpressionAssignment(ctx, node.AsPostfixUnaryExpression().Operand, collector)
	}
}

func collectExpressionAssignment(ctx *rule.RuleContext, target *ast.Node, collector *rawCollector) {
	var nodeRoot *ast.Node
	forEachTargetIdentifier(target, func(identifier *ast.Node) {
		sym := symbolOfTarget(ctx, identifier)
		if sym == nil {
			return
		}
		if nodeRoot == nil {
			nodeRoot = cfg.RootOf(identifier)
			if nodeRoot == nil {
				return
			}
		}
		root := syncDeclarationRootFrom(sym, nodeRoot)
		if root == nil {
			return
		}
		collector.add(identifier, root, sym)
	})
}

// syncDeclarationRootFrom returns the declaration root of sym when nodeRoot
// executes synchronously within it (including inside static class initializers
// of classes evaluated in that root). Keeping each variable anchored to its own
// declaration root ensures static-block locals do not inherit an enclosing
// loop or `try` block, while writes to outer variables inside static blocks
// still analyze in the outer variable's root.
func syncDeclarationRootFrom(sym *ast.Symbol, nodeRoot *ast.Node) *ast.Node {
	for _, decl := range sym.Declarations() {
		name := decl.Name()
		if name == nil {
			continue
		}
		declRoot := cfg.RootOf(name)
		if declRoot == nil {
			continue
		}
		if declRoot == nodeRoot || runsSynchronouslyFromRoot(nodeRoot, declRoot) {
			return declRoot
		}
	}
	return nil
}

func runsSynchronouslyFromRoot(nodeRoot, targetRoot *ast.Node) bool {
	for current := nodeRoot; current != nil; current = cfg.RootOf(current) {
		if current == targetRoot {
			return true
		}
		if !isStaticClassInitializer(current) {
			return false
		}
	}
	return false
}

func isStaticClassInitializer(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindClassStaticBlockDeclaration:
		return true
	case ast.KindPropertyDeclaration:
		return ast.HasStaticModifier(node) && node.AsPropertyDeclaration().Initializer != nil
	}
	return false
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

func analyzeRootRemaining(
	ctx *rule.RuleContext,
	rw *rootWork,
	jsxReads map[*ast.Symbol][]*ast.Node,
	jsx scopeanalysis.JSXRuntime,
) []*ast.Node {
	root := rw.root
	var readNodes map[*ast.Node]int
	var writes []cfg.VariableWrite
	variableCount := 0

	for i := range rw.symbols {
		s := &rw.symbols[i]
		if s.resolved || s.captured {
			continue
		}
		extra := jsxReads[s.sym]
		if len(s.reads) == 0 && len(extra) == 0 {
			// An entirely unread variable is `no-unused-vars`' business.
			continue
		}
		capturedJSX := false
		for _, read := range extra {
			if !cfg.RunsSynchronouslyIn(read, root) {
				capturedJSX = true
				break
			}
		}
		if capturedJSX {
			continue
		}
		variable := variableCount
		variableCount++
		if readNodes == nil {
			readNodes = make(map[*ast.Node]int, len(s.reads)+len(extra))
		}
		for _, read := range s.reads {
			readNodes[read] = variable
		}
		for _, read := range extra {
			readNodes[read] = variable
		}
		writes = append(writes, cfg.VariableWrite{Node: s.firstWrite, Variable: variable})
		for _, w := range s.extraWrites {
			writes = append(writes, cfg.VariableWrite{Node: w, Variable: variable})
		}
	}

	if variableCount == 0 {
		return nil
	}

	checker := scopeanalysis.NewIdentifierSafety(ctx, root)
	reports := cfg.DeadWrites(root, readNodes, writes, variableCount, &cfg.DeadWriteOptions{
		Emit:  checker.EmitOptions(jsx),
		Read:  checker.SafeRead,
		Write: checker.SafeWrite,
	})
	// Try-block writes still overwrite variables, but this rule never reports
	// them because their values can escape through an exception.
	reports = slices.DeleteFunc(reports, func(identifier *ast.Node) bool { return inTryBlockOfRoot(identifier, root) })
	return reports
}

// isExportedBinding reports whether sym is reachable from outside the file
// through an export — either ES module syntax or an `/* exported */` comment
// naming a global. Callers already verified sym is declared in root during
// collection.
func isExportedBinding(
	ctx *rule.RuleContext,
	sym *ast.Symbol,
	root *ast.Node,
	isModule bool,
	exportedSymbols map[*ast.Symbol]bool,
) bool {
	if ctx.Exported.Has(sym.Name()) {
		for _, decl := range sym.Declarations() {
			if ctx.IsExportedGlobalBinding(decl.Symbol(), sym.Name()) {
				return true
			}
		}
	}
	if isModule && root.Kind == ast.KindSourceFile && isExported(sym, exportedSymbols, root) {
		return true
	}
	return false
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
	collector *rawCollector,
	isModule bool,
	exportedSymbols map[*ast.Symbol]bool,
	jsx scopeanalysis.JSXRuntime,
) map[*ast.Symbol][]*ast.Node {
	sourceFile := ctx.SourceFile
	factory, fragment := jsx.Factory, jsx.Fragment
	if fragment == factory {
		fragment = ""
	}
	if factory == "" && fragment == "" {
		return nil
	}

	var declToSym map[*ast.Node]*ast.Symbol
	var seenSymbols map[*ast.Symbol]struct{}
	for bi := range collector.buckets {
		bucket := &collector.buckets[bi]
		root := bucket.root
		for rawIdx := bucket.head; rawIdx >= 0; rawIdx = collector.raws[rawIdx].next {
			raw := collector.raws[rawIdx]
			name := raw.sym.Name()
			if name != factory && name != fragment {
				continue
			}
			if _, seen := seenSymbols[raw.sym]; seen {
				continue
			}
			if isExportedBinding(ctx, raw.sym, root, isModule, exportedSymbols) {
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
