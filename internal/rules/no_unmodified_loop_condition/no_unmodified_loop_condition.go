package no_unmodified_loop_condition

import (
	"cmp"
	_ "embed"
	"slices"
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed no_unmodified_loop_condition.schema.json
var schemaJSON []byte

type ruleOptions struct {
	checkConditionalExpressions bool
}

func parseOptions(options []any) ruleOptions {
	if len(options) == 0 {
		return ruleOptions{}
	}
	value, _ := options[0].(map[string]any)
	check, _ := value["checkConditionalExpressions"].(bool)
	return ruleOptions{checkConditionalExpressions: check}
}

func buildLoopConditionNotModifiedMessage(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "loopConditionNotModified",
		Description: "'" + name + "' is not modified in this loop.",
	}
}

// hasDynamicExpression checks if an expression contains any dynamic sub-expression
// (call, member access, new, tagged template, yield) that could have side effects.
// Skips traversal into function/class expressions (matching ESLint's SKIP_PATTERN).
func hasDynamicExpression(node *ast.Node) bool {
	if node == nil {
		return false
	}
	if ast.IsFunctionLike(node) || node.Kind == ast.KindClassExpression {
		return false
	}

	switch node.Kind {
	case ast.KindCallExpression:
		// ESTree represents import() as ImportExpression, which is not one of
		// upstream's dynamic sentinels. tsgo represents it as CallExpression.
		if !ast.IsImportCall(node) {
			return true
		}
	case ast.KindPropertyAccessExpression,
		ast.KindElementAccessExpression,
		ast.KindNewExpression,
		ast.KindTaggedTemplateExpression,
		ast.KindYieldExpression:
		return true
	}

	found := false
	node.ForEachChild(func(child *ast.Node) bool {
		if hasDynamicExpression(child) {
			found = true
			return true
		}
		return false
	})
	return found
}

// identifierRef holds an identifier's symbol, AST node, and the binary or
// conditional expression group it belongs to. A nil group means ESLint checks
// this reference independently.
type identifierRef struct {
	symbol *ast.Symbol
	node   *ast.Node
	group  *ast.Node
}

// isConditionGroup reports whether node corresponds to one of the ESTree node
// kinds grouped by ESLint: BinaryExpression, plus ConditionalExpression unless
// checkConditionalExpressions is enabled. tsgo also represents logical,
// assignment, and sequence expressions as BinaryExpression, so those operator
// families must be excluded here.
func isConditionGroup(node *ast.Node, checkConditionalExpressions bool) bool {
	if node == nil {
		return false
	}
	if node.Kind == ast.KindConditionalExpression {
		return !checkConditionalExpressions
	}
	if node.Kind != ast.KindBinaryExpression {
		return false
	}
	bin := node.AsBinaryExpression()
	if bin == nil || bin.OperatorToken == nil {
		return false
	}
	operator := bin.OperatorToken.Kind
	return operator != ast.KindCommaToken &&
		!ast.IsLogicalOrCoalescingBinaryOperator(operator) &&
		!ast.IsAssignmentOperator(operator)
}

// isConditionBoundary matches the expression/statement/declaration sentinels
// that stop ESLint's ancestor walk. Tagged templates are intentionally not a
// boundary: upstream only treats them as dynamic when they occur inside a
// binary or conditional group.
func isConditionBoundary(node *ast.Node) bool {
	if node == nil {
		return false
	}
	if ast.IsFunctionLike(node) || node.Kind == ast.KindClassExpression ||
		node.Kind == ast.KindClassDeclaration || ast.IsStatement(node) {
		return true
	}
	switch node.Kind {
	case ast.KindCallExpression:
		return !ast.IsImportCall(node)
	case ast.KindPropertyAccessExpression,
		ast.KindElementAccessExpression,
		ast.KindNewExpression,
		ast.KindYieldExpression:
		return true
	default:
		return false
	}
}

// collectIdentifierSymbols mirrors ESLint's per-reference ancestor walk.
// Symbols are resolved via RefStore.Resolve, which falls back to the
// TypeChecker internally for identifiers its per-file binder walk can't place.
func collectIdentifierSymbols(condition *ast.Node, refs *rule.RefStore, checkConditionalExpressions bool) []identifierRef {
	if condition == nil {
		return nil
	}

	var result []identifierRef
	var walk func(n *ast.Node, group *ast.Node)
	walk = func(n *ast.Node, group *ast.Node) {
		if n == nil {
			return
		}
		if isConditionBoundary(n) {
			return
		}
		// Walking from the condition root means the first eligible ancestor is
		// the outermost group that findConditionGroup used to discover by
		// walking back up from every identifier. Outermost groups have disjoint
		// subtrees, so their dynamic status can be checked once at entry without
		// per-loop maps.
		if group == nil && isConditionGroup(n, checkConditionalExpressions) {
			group = n
			if hasDynamicExpression(group) {
				return
			}
		}
		if n.Kind == ast.KindIdentifier {
			sym := refs.Resolve(n)
			if sym == nil {
				return
			}
			result = append(result, identifierRef{symbol: sym, node: n, group: group})
			return
		}
		n.ForEachChild(func(child *ast.Node) bool {
			walk(child, group)
			return false
		})
	}
	walk(condition, nil)
	return result
}

func nodeIsInRange(node *ast.Node, rangeNode *ast.Node) bool {
	if node == nil || rangeNode == nil {
		return false
	}
	return node.Pos() >= rangeNode.Pos() && node.End() <= rangeNode.End()
}

func nodeIsInLoopRange(node *ast.Node, condition *ast.Node, body *ast.Node, incrementor *ast.Node) bool {
	return nodeIsInRange(node, condition) ||
		nodeIsInRange(node, body) ||
		nodeIsInRange(node, incrementor)
}

// isVarDeclarationWrittenInLoop covers initialization writes that RefStore
// intentionally omits because declaration names are not references. ESLint
// counts these only for variables whose first definition is a var declaration.
func isVarDeclarationWrittenInLoop(sym *ast.Symbol, condition *ast.Node, body *ast.Node, incrementor *ast.Node) bool {
	if sym == nil || len(sym.Declarations()) == 0 {
		return false
	}

	first := ast.GetRootDeclaration(sym.Declarations()[0])
	if first == nil || first.Kind != ast.KindVariableDeclaration || first.Parent == nil ||
		!utils.IsVarKeyword(first.Parent) {
		return false
	}

	for _, declaration := range sym.Declarations() {
		root := ast.GetRootDeclaration(declaration)
		if root == nil || root.Kind != ast.KindVariableDeclaration || root.Parent == nil ||
			!utils.IsVarKeyword(root.Parent) ||
			!nodeIsInLoopRange(root, condition, body, incrementor) {
			continue
		}
		if utils.VariableDeclarationIntroducesWrite(root) {
			return true
		}
	}
	return false
}

func loopBounds(condition, body, incrementor *ast.Node) (minPos, maxEnd int) {
	minPos = condition.Pos()
	maxEnd = condition.End()
	if body.Pos() < minPos {
		minPos = body.Pos()
	}
	if body.End() > maxEnd {
		maxEnd = body.End()
	}
	if incrementor != nil {
		if incrementor.Pos() < minPos {
			minPos = incrementor.Pos()
		}
		if incrementor.End() > maxEnd {
			maxEnd = incrementor.End()
		}
	}
	return minPos, maxEnd
}

// sortedReferences returns sym's references ordered by non-decreasing Pos().
// RefStore references are usually already in source order, in which case the
// shared slice is reused directly without allocation. When JSDoc type casts
// visit nodes out of source position order (for example visiting the cast
// expression before the JSDoc type), a private copy is cloned and sorted once
// per symbol without mutating the shared RefStore slice.
func (s *loopConditionState) sortedReferences(refs *rule.RefStore, sym *ast.Symbol) []*ast.Node {
	if s.sortedRefsBySymbol != nil {
		if cached, ok := s.sortedRefsBySymbol[sym]; ok {
			return cached
		}
	}
	symbolRefs := refs.References(sym)
	ordered := symbolRefs
	if len(symbolRefs) > 1 {
		isSorted := true
		prevPos := symbolRefs[0].Pos()
		for i := 1; i < len(symbolRefs); i++ {
			pos := symbolRefs[i].Pos()
			if pos < prevPos {
				isSorted = false
				break
			}
			prevPos = pos
		}
		if !isSorted {
			ordered = slices.Clone(symbolRefs)
			slices.SortStableFunc(ordered, func(a, b *ast.Node) int {
				return cmp.Compare(a.Pos(), b.Pos())
			})
		}
	}
	if s.sortedRefsBySymbol == nil {
		s.sortedRefsBySymbol = make(map[*ast.Symbol][]*ast.Node)
	}
	s.sortedRefsBySymbol[sym] = ordered
	return ordered
}

// isReferencedInLoop reports whether sym has a reference in any part of the
// loop, binary-searching the Pos()-ordered reference list to [minPos, maxEnd].
func (s *loopConditionState) isReferencedInLoop(refs *rule.RefStore, sym *ast.Symbol, condition *ast.Node, body *ast.Node, incrementor *ast.Node) bool {
	symbolRefs := s.sortedReferences(refs, sym)
	if len(symbolRefs) == 0 {
		return false
	}
	minPos, maxEnd := loopBounds(condition, body, incrementor)
	start := sort.Search(len(symbolRefs), func(i int) bool {
		return symbolRefs[i].Pos() >= minPos
	})
	for i := start; i < len(symbolRefs); i++ {
		ref := symbolRefs[i]
		if ref.Pos() > maxEnd {
			break
		}
		if nodeIsInLoopRange(ref, condition, body, incrementor) {
			return true
		}
	}
	return false
}

// enclosingFunctionDeclaration returns the nearest FunctionDeclaration that
// contains a write reference. Function expressions do not stop the walk,
// matching ESLint's getEncloseFunctionDeclaration helper.
func enclosingFunctionDeclaration(ref *ast.Node) *ast.Node {
	for node := ref; node != nil; node = node.Parent {
		if ast.IsFunctionDeclaration(node) {
			if node.Name() == nil {
				return nil
			}
			return node
		}
	}
	return nil
}

// loopConditionState caches Pos()-ordered reference slices and per-symbol
// modifying FunctionDeclaration symbols across loops in one file.
type loopConditionState struct {
	sortedRefsBySymbol     map[*ast.Symbol][]*ast.Node
	modifyingFuncsBySymbol map[*ast.Symbol][]*ast.Symbol
}

func (s *loopConditionState) modifyingFunctions(sym *ast.Symbol, symbolRefs []*ast.Node) []*ast.Symbol {
	if s.modifyingFuncsBySymbol != nil {
		if cached, ok := s.modifyingFuncsBySymbol[sym]; ok {
			return cached
		}
	}
	var result []*ast.Symbol
	var firstFuncSym *ast.Symbol
	var seen map[*ast.Symbol]bool
	for _, ref := range symbolRefs {
		if !utils.IsWriteReference(ref) {
			continue
		}
		funcNode := enclosingFunctionDeclaration(ref)
		if funcNode == nil {
			continue
		}
		funcSym := funcNode.Symbol()
		if funcSym == nil || funcSym == firstFuncSym {
			continue
		}
		if firstFuncSym == nil {
			firstFuncSym = funcSym
		} else {
			if seen == nil {
				seen = map[*ast.Symbol]bool{firstFuncSym: true}
			}
			if seen[funcSym] {
				continue
			}
			seen[funcSym] = true
		}
		result = append(result, funcSym)
	}
	if s.modifyingFuncsBySymbol == nil {
		s.modifyingFuncsBySymbol = make(map[*ast.Symbol][]*ast.Symbol)
	}
	s.modifyingFuncsBySymbol[sym] = result
	return result
}

// isModifiedInLoop checks for direct writes inside the loop range first via
// binary search over the Pos()-ordered reference list (zero allocations when
// references are already sorted and a direct write exists), and only falls
// back to inspecting enclosing FunctionDeclarations when no direct write is
// found.
func (s *loopConditionState) isModifiedInLoop(refs *rule.RefStore, sym *ast.Symbol, condition *ast.Node, body *ast.Node, incrementor *ast.Node) bool {
	symbolRefs := s.sortedReferences(refs, sym)
	minPos, maxEnd := loopBounds(condition, body, incrementor)
	start := sort.Search(len(symbolRefs), func(i int) bool {
		return symbolRefs[i].Pos() >= minPos
	})
	for i := start; i < len(symbolRefs); i++ {
		ref := symbolRefs[i]
		if ref.Pos() > maxEnd {
			break
		}
		if utils.IsWriteReference(ref) && nodeIsInLoopRange(ref, condition, body, incrementor) {
			return true
		}
	}
	if isVarDeclarationWrittenInLoop(sym, condition, body, incrementor) {
		return true
	}

	// No direct write exists inside this loop, so every write to sym in the
	// file is external to this loop. Check the deduplicated modifying
	// FunctionDeclaration symbols for references inside this loop.
	for _, funcSym := range s.modifyingFunctions(sym, symbolRefs) {
		if s.isReferencedInLoop(refs, funcSym, condition, body, incrementor) {
			return true
		}
	}
	return false
}

// checkLoopCondition checks identifiers in a loop condition and reports those
// that are not modified in the condition, body, or incrementor.
func (s *loopConditionState) checkLoopCondition(ctx rule.RuleContext, condition *ast.Node, body *ast.Node, incrementor *ast.Node, options ruleOptions) {
	if condition == nil || body == nil {
		return
	}

	refs := ctx.Refs
	idRefs := collectIdentifierSymbols(condition, refs, options.checkConditionalExpressions)
	if len(idRefs) == 0 {
		return
	}
	if len(idRefs) == 1 {
		ref := idRefs[0]
		if !s.isModifiedInLoop(refs, ref.symbol, condition, body, incrementor) {
			ctx.ReportNode(ref.node, buildLoopConditionNotModifiedMessage(ref.node.Text()))
		}
		return
	}

	modifiedBySymbol := map[*ast.Symbol]bool{}

	for groupStart := 0; groupStart < len(idRefs); {
		groupEnd := groupStart + 1
		groupNode := idRefs[groupStart].group
		if groupNode != nil {
			// References assigned to an outermost group form one contiguous DFS
			// run. Nil-group references remain intentionally independent.
			for groupEnd < len(idRefs) && idRefs[groupEnd].group == groupNode {
				groupEnd++
			}
		}
		group := idRefs[groupStart:groupEnd]

		// Check if any identifier in this group is modified
		anyModified := false
		for _, ref := range group {
			modified, checked := modifiedBySymbol[ref.symbol]
			if !checked {
				modified = s.isModifiedInLoop(refs, ref.symbol, condition, body, incrementor)
				modifiedBySymbol[ref.symbol] = modified
			}
			if modified {
				anyModified = true
				break
			}
		}

		if !anyModified {
			for _, ref := range group {
				ctx.ReportNode(ref.node, buildLoopConditionNotModifiedMessage(ref.node.Text()))
			}
		}
		groupStart = groupEnd
	}
}

// NoUnmodifiedLoopConditionRule disallows variables in loop conditions that are not modified in the loop
var NoUnmodifiedLoopConditionRule = rule.Rule{
	Name:   "no-unmodified-loop-condition",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, "for", "while") {
			return nil
		}
		ruleCtx := ctx
		opts := parseOptions(options)
		state := &loopConditionState{}
		return rule.RuleListeners{
			ast.KindWhileStatement: func(node *ast.Node) {
				whileStmt := node.AsWhileStatement()
				if whileStmt == nil {
					return
				}
				state.checkLoopCondition(ruleCtx, whileStmt.Expression, whileStmt.Statement, nil, opts)
			},
			ast.KindDoStatement: func(node *ast.Node) {
				doStmt := node.AsDoStatement()
				if doStmt == nil {
					return
				}
				state.checkLoopCondition(ruleCtx, doStmt.Expression, doStmt.Statement, nil, opts)
			},
			ast.KindForStatement: func(node *ast.Node) {
				forStmt := node.AsForStatement()
				if forStmt == nil {
					return
				}
				state.checkLoopCondition(ruleCtx, forStmt.Condition, forStmt.Statement, forStmt.Incrementor, opts)
			},
		}
	},
}
