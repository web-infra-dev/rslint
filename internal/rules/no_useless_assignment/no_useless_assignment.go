package no_useless_assignment

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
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

		var collector assignments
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

// A symbol belongs to its declaration root, including when a static class
// initializer writes to a binding in an enclosing function.
type assignments struct {
	states   core.Arena[assignedSymbol]
	bySymbol map[*ast.Symbol]*assignedSymbol
	topLevel bool
	byRoot   collections.OrderedMap[*ast.Node, []*assignedSymbol]
	blocks   collections.OrderedSet[*ast.Node]
}

func (c *assignments) add(identifier, root *ast.Node, sym *ast.Symbol) {
	if s := c.bySymbol[sym]; s != nil {
		s.extraWrites = append(s.extraWrites, identifier)
		return
	}
	if c.bySymbol == nil {
		c.bySymbol = make(map[*ast.Symbol]*assignedSymbol)
	}
	s := c.states.New()
	s.sym, s.root, s.firstWrite = sym, root, identifier
	c.bySymbol[sym] = s
	c.topLevel = c.topLevel || ast.IsSourceFile(root)
	if block := ast.FindAncestor(identifier, (*ast.Node).CanHaveStatements); block != nil {
		c.blocks.Add(block)
	}
}

func reportAssignments(ctx *rule.RuleContext, collector *assignments) {
	if len(collector.bySymbol) == 0 {
		return
	}
	sourceFile := ctx.SourceFile
	isModule := ast.IsExternalModule(sourceFile)
	var exportedSymbols map[*ast.Symbol]bool
	if isModule && collector.topLevel {
		exportedSymbols = collectLocallyExportedSymbols(ctx)
	}
	walker := fastLivenessWalker{bySymbol: collector.bySymbol}
	for block := range collector.blocks.Values() {
		walker.run(block)
	}
	for sym, s := range collector.bySymbol {
		if s.allWritesInTryBlock() || isExportedBinding(ctx, sym, s.root, isModule, exportedSymbols) {
			delete(collector.bySymbol, sym)
		}
	}
	if len(collector.bySymbol) == 0 {
		return
	}

	jsx := scopeanalysis.ClassicJSXRuntimeWithReactSettings(*ctx)
	collector.collectClassicJSXFactoryReads(ctx, jsx)
	collector.collectRemainingReads(ctx)

	var reports []*ast.Node
	for root, symbols := range collector.byRoot.Entries() {
		// A later closure capture can disqualify a previously recorded read.
		remaining := slices.DeleteFunc(symbols, func(s *assignedSymbol) bool { return s.captured })
		if len(remaining) != 0 {
			reports = append(reports, analyzeRoot(ctx, root, remaining, jsx)...)
		}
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
func collectAssignmentNode(ctx *rule.RuleContext, node *ast.Node, collector *assignments) {
	switch node.Kind {
	case ast.KindVariableDeclaration:
		decl := node.AsVariableDeclaration()
		if decl.Initializer == nil {
			return
		}
		root := cfg.RootOf(node)
		if root == nil {
			return
		}
		// Every name in a destructuring declaration has the same root.
		forEachTargetIdentifier(decl.Name(), func(id *ast.Node) {
			if sym := symbolOfTarget(ctx, id); sym != nil && len(sym.Declarations()) != 0 {
				collector.add(id, root, sym)
			}
		})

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

func collectExpressionAssignment(ctx *rule.RuleContext, target *ast.Node, collector *assignments) {
	forEachTargetIdentifier(target, func(identifier *ast.Node) {
		sym := symbolOfTarget(ctx, identifier)
		if sym == nil {
			return
		}
		for _, decl := range sym.Declarations() {
			if name := decl.Name(); name != nil {
				root := cfg.RootOf(name)
				if cfg.RunsSynchronouslyIn(identifier, root) {
					collector.add(identifier, root, sym)
					return
				}
			}
		}
	})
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
	symbols []*assignedSymbol,
	jsx scopeanalysis.JSXRuntime,
) []*ast.Node {
	readNodes := make(map[*ast.Node]int, len(symbols))
	writes := make([]cfg.VariableWrite, 0, len(symbols))
	for variable, s := range symbols {
		for _, read := range s.reads {
			readNodes[read] = variable
		}
		writes = append(writes, cfg.VariableWrite{Node: s.firstWrite, Variable: variable})
		for _, w := range s.extraWrites {
			writes = append(writes, cfg.VariableWrite{Node: w, Variable: variable})
		}
	}

	checker := scopeanalysis.NewIdentifierSafety(ctx, root)
	reports := cfg.DeadWrites(root, readNodes, writes, len(symbols), &cfg.DeadWriteOptions{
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
	return isModule && ast.IsSourceFile(root) && isExported(sym, exportedSymbols, root)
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

// collectClassicJSXFactoryReads resolves implicit classic JSX factory and
// fragment-factory reads for trackable assigned symbols whose name matches the
// active classic runtime. Each read is attached to a distinct AST node visited
// by the CFG before JSX attributes and children (`JsxOpeningElement`,
// `JsxSelfClosingElement`, `JsxFragment`, and `JsxOpeningFragment` for an
// explicit fragment factory), so CFG liveness reflects classic JSX evaluation
// order and closure capture.
func (c *assignments) collectClassicJSXFactoryReads(ctx *rule.RuleContext, jsx scopeanalysis.JSXRuntime) {
	sourceFile := ctx.SourceFile
	factory, fragment := jsx.Factory, jsx.Fragment
	if fragment == factory {
		fragment = ""
	}
	if sourceFile.SubtreeFacts()&ast.SubtreeContainsJsx == 0 || (factory == "" && fragment == "") {
		return
	}

	var byDeclaration map[*ast.Node]*assignedSymbol
	for sym, s := range c.bySymbol {
		if sym.Name() != factory && sym.Name() != fragment {
			continue
		}
		if byDeclaration == nil {
			byDeclaration = make(map[*ast.Node]*assignedSymbol)
		}
		for _, decl := range sym.Declarations() {
			byDeclaration[decl] = s
			if declName := decl.Name(); declName != nil {
				byDeclaration[declName] = s
			}
		}
	}
	if len(byDeclaration) == 0 {
		return
	}

	manager := scopeanalysis.Declarations(*ctx)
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
			s := byDeclaration[decl.ID]
			if s == nil {
				s = byDeclaration[decl.DefNode]
			}
			if s != nil {
				c.addRead(s, readNode)
				return
			}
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
