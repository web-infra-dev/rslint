package no_useless_assignment

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/core"

	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/cfg"
	"github.com/web-infra-dev/rslint/internal/utils/identifiersafety"
	"github.com/web-infra-dev/rslint/internal/utils/jsxruntime"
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
			return nil
		}
		statements := ctx.SourceFile.Statements
		if statements == nil || len(statements.Nodes) == 0 {
			return nil
		}

		// Copy after early exits so ctx does not escape on the fast path.
		ruleCtx := ctx
		var collector assignments
		collect := func(node *ast.Node) {
			collectAssignmentNode(&ruleCtx, node, &collector)
		}

		return rule.RuleListeners{
			ast.KindVariableDeclaration:    collect,
			ast.KindBinaryExpression:       collect,
			ast.KindPrefixUnaryExpression:  collect,
			ast.KindPostfixUnaryExpression: collect,
			ast.KindEndOfFile: func(*ast.Node) {
				reportAssignments(&ruleCtx, &collector)
			},
		}
	},
}

// A symbol belongs to its declaration root, including when a static class
// initializer writes to a binding in an enclosing function.
type assignments struct {
	states   core.Arena[assignedSymbol]
	bySymbol map[*ast.Symbol]*assignedSymbol
	order    []*assignedSymbol
	byRoot   collections.OrderedMap[*ast.Node, []*assignedSymbol]
}

func (c *assignments) add(identifier, root, block *ast.Node, sym *ast.Symbol) {
	if s := c.bySymbol[sym]; s != nil {
		s.extraWrites = append(s.extraWrites, identifier)
		return
	}
	if c.bySymbol == nil {
		c.bySymbol = make(map[*ast.Symbol]*assignedSymbol)
	}
	if block == nil {
		block = enclosingStatementBlock(identifier)
	}
	s := c.states.New()
	s.sym, s.root, s.block, s.firstWrite = sym, root, block, identifier
	c.bySymbol[sym] = s
	c.order = append(c.order, s)
}

func enclosingStatementBlock(node *ast.Node) *ast.Node {
	for cur := node; cur != nil; cur = cur.Parent {
		if cur.CanHaveStatements() {
			return cur
		}
	}
	return nil
}

func reportAssignments(ctx *rule.RuleContext, collector *assignments) {
	reportAssignmentsWithFastPath(ctx, collector, true)
}

func reportAssignmentsWithFastPath(ctx *rule.RuleContext, collector *assignments, useFastPath bool) {
	if len(collector.bySymbol) == 0 {
		return
	}
	// Filter disqualified bindings before running fastLivenessWalker so
	// exported module bindings and try-only writes never trigger dead walks
	// (especially full SourceFile walks).
	isModule := ast.IsExternalModule(ctx.SourceFile)
	var exportedSymbols map[*ast.Symbol]bool
	exportedCollected := false
	for _, s := range collector.order {
		sym := s.sym
		if s.allWritesInTryBlock() || isExportedGlobalBinding(ctx, sym) {
			delete(collector.bySymbol, sym)
			continue
		}
		if isModule && ast.IsSourceFile(s.root) {
			if hasExportModifier(sym, s.root) {
				delete(collector.bySymbol, sym)
				continue
			}
			if !exportedCollected {
				exportedSymbols = collectLocallyExportedSymbols(ctx)
				exportedCollected = true
			}
			if exportedSymbols[sym] {
				delete(collector.bySymbol, sym)
			}
		}
	}
	if len(collector.bySymbol) == 0 {
		return
	}
	if useFastPath {
		runFastLiveness(ctx, collector)
		if len(collector.bySymbol) == 0 {
			return
		}
	}

	var jsx jsxruntime.JSXRuntime
	if utils.SourceFileMayHaveJSXInContext(*ctx) && ctx.SourceFile.SubtreeFacts()&ast.SubtreeContainsJsx != 0 {
		jsx = jsxruntime.ClassicJSXRuntimeWithReactSettings(*ctx)
		collector.collectClassicJSXFactoryReads(ctx, jsx)
	}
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
		var root, block *ast.Node
		if list := node.Parent; list != nil && list.Kind == ast.KindVariableDeclarationList {
			if stmt := list.Parent; stmt != nil && stmt.Kind == ast.KindVariableStatement {
				if parent := stmt.Parent; parent != nil {
					switch parent.Kind {
					case ast.KindSourceFile:
						if ast.IsExternalModule(ctx.SourceFile) && ast.HasSyntacticModifier(stmt, ast.ModifierFlagsExport) {
							return
						}
						root, block = parent, parent
					case ast.KindBlock:
						block = parent
						if grand := parent.Parent; grand != nil && cfg.IsRoot(grand) {
							root = grand
						} else {
							root = cfg.RootOf(parent)
						}
					}
				}
			}
		}
		if root == nil {
			root = cfg.RootOf(node)
			if root == nil {
				return
			}
			block = enclosingStatementBlock(node)
		}
		name := decl.Name()
		if name != nil && name.Kind == ast.KindIdentifier {
			if sym := node.Symbol(); sym != nil && len(sym.Declarations()) != 0 {
				collector.add(name, root, block, sym)
			}
			return
		}
		// Every name in a destructuring declaration shares the same root and block.
		walkTargetIdentifiers(name, nil, func(id *ast.Node) {
			if sym := symbolOfTarget(ctx, id); sym != nil && len(sym.Declarations()) != 0 {
				collector.add(id, root, block, sym)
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
	if target == nil {
		return
	}
	if target.Kind == ast.KindParenthesizedExpression {
		target = ast.SkipParentheses(target)
		if target == nil {
			return
		}
	}
	switch target.Kind {
	case ast.KindIdentifier:
		recordExpressionWrite(ctx, target, collector)
	case ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression,
		ast.KindArrayBindingPattern, ast.KindObjectBindingPattern:
		walkTargetIdentifiers(target, nil, func(identifier *ast.Node) {
			recordExpressionWrite(ctx, identifier, collector)
		})
	}
}

func recordExpressionWrite(ctx *rule.RuleContext, identifier *ast.Node, collector *assignments) {
	sym := symbolOfTarget(ctx, identifier)
	if sym == nil {
		return
	}
	for _, decl := range sym.Declarations() {
		if name := decl.Name(); name != nil {
			root := cfg.RootOf(name)
			if cfg.RunsSynchronouslyIn(identifier, root) {
				collector.add(identifier, root, nil, sym)
				return
			}
		}
	}
}

// walkTargetIdentifiers uses the compiler's targets for both declarations and
// assignments. Only parentheses are transparent here. As in ESLint, a target
// wrapped in a TypeScript assertion is not a pattern.
// If accept is supplied, stop before entering an unsupported element.
func walkTargetIdentifiers(node *ast.Node, accept func(*ast.Node) bool, visit func(*ast.Node)) bool {
	if node == nil {
		return true // An omitted array binding has no target.
	}
	node = ast.SkipParentheses(node)
	if ast.IsIdentifier(node) {
		if visit != nil {
			visit(node)
		}
		return true
	}
	for _, element := range ast.GetElementsOfBindingOrAssignmentPattern(node) {
		if accept != nil && !accept(element) {
			return false
		}
		target := ast.GetTargetOfBindingOrAssignmentElement(element)
		if !walkTargetIdentifiers(target, accept, visit) {
			return false
		}
	}
	return true
}

// symbolOfTarget resolves the variable an assignment target names. Declaration
// names carry their symbol directly; every other target is a reference the
// binder-backed index can resolve within this file (cross-file and lib.d.ts
// globals can never satisfy cfg.RunsSynchronouslyIn).
func symbolOfTarget(ctx *rule.RuleContext, identifier *ast.Node) *ast.Symbol {
	parent := identifier.Parent
	if parent != nil && parent.Name() == identifier {
		switch parent.Kind {
		case ast.KindVariableDeclaration, ast.KindBindingElement:
			return parent.Symbol()
		}
	}
	return ctx.Refs.ResolveInFile(identifier)
}

func analyzeRoot(
	ctx *rule.RuleContext,
	root *ast.Node,
	symbols []*assignedSymbol,
	jsx jsxruntime.JSXRuntime,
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

	checker := identifiersafety.NewIdentifierSafety(ctx, root)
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

// isExportedGlobalBinding reports whether sym is marked exported through an
// `/* exported */` comment naming a global.
func isExportedGlobalBinding(ctx *rule.RuleContext, sym *ast.Symbol) bool {
	if !ctx.Exported.Has(sym.Name()) {
		return false
	}
	for _, decl := range sym.Declarations() {
		if ctx.IsExportedGlobalBinding(decl.Symbol(), sym.Name()) {
			return true
		}
	}
	return false
}

// hasExportModifier reports whether a module-level binding carries a direct
// `export` modifier (as in `export let x = 1` or `export let { x } = obj`).
func hasExportModifier(sym *ast.Symbol, root *ast.Node) bool {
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
			sym := ctx.Refs.ResolveInFile(local)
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
func (c *assignments) collectClassicJSXFactoryReads(ctx *rule.RuleContext, jsx jsxruntime.JSXRuntime) {
	sourceFile := ctx.SourceFile
	factory, fragment := jsx.Factory, jsx.Fragment
	if fragment == factory {
		fragment = ""
	}
	if (factory == "" && fragment == "") || !utils.SourceFileMayHaveJSXInContext(*ctx) {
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
	if len(byDeclaration) == 0 || sourceFile.SubtreeFacts()&ast.SubtreeContainsJsx == 0 {
		return
	}

	manager := scopeanalysis.Declarations(*ctx)
	record := func(readNode *ast.Node, resolveNode *ast.Node, name string) {
		var emitted, ambient []*scope.Variable
		resolved := jsxruntime.WalkJSXFactoryBindings(manager, resolveNode, name, jsx.PreserveConstEnums, func(decls []*scope.Variable, isEmitted bool) {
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
