package no_loop_func

import (
	"fmt"
	"sort"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func BuildUnsafeRefsMessage(varNames string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unsafeRefs",
		Description: fmt.Sprintf("Function declared in a loop contains unsafe references to variable(s) %s.", varNames),
	}
}

type loopSymbolKey struct {
	loop *ast.Node
	sym  *ast.Symbol
}

type RunState struct {
	Ctx          rule.RuleContext
	SkippedIIFEs map[*ast.Node]bool
	refsBySymbol map[*ast.Symbol][]*ast.Node
	safeCache    map[loopSymbolKey]bool
}

// NewRunState constructs a RunState ready for one source-file pass.
func NewRunState(ctx rule.RuleContext) *RunState {
	return &RunState{
		Ctx:          ctx,
		SkippedIIFEs: map[*ast.Node]bool{},
	}
}

// getContainingLoopNode walks up from `node` and returns the nearest enclosing
// loop statement. Returns nil if no loop is encountered before a non-skipped
// function-like ancestor is reached.
func (s *RunState) GetContainingLoopNode(node *ast.Node) *ast.Node {
	for current := node; current.Parent != nil; current = current.Parent {
		parent := current.Parent
		switch parent.Kind {
		case ast.KindWhileStatement, ast.KindDoStatement:
			return parent
		case ast.KindForStatement:
			forStmt := parent.AsForStatement()
			if forStmt != nil && forStmt.Initializer != current {
				return parent
			}
		case ast.KindForInStatement, ast.KindForOfStatement:
			stmt := parent.AsForInOrOfStatement()
			if stmt != nil && stmt.Expression != current {
				return parent
			}
		case ast.KindArrowFunction, ast.KindFunctionExpression, ast.KindFunctionDeclaration,
			ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor,
			ast.KindConstructor:
			// NOTE: ClassStaticBlockDeclaration is intentionally NOT a boundary —
			// ESLint walks through static blocks to the outer loop, because a
			// static block runs once per class instantiation and each iteration
			// creates a new class, so functions defined inside a static block
			// inside a loop still exhibit the "closure per iteration" problem.
			if s.SkippedIIFEs[parent] {
				continue
			}
			return nil
		}
	}
	return nil
}

// getTopLoopNode walks up through containing loops until it finds the outermost
// loop whose start is not before `excludedNode`'s end. If `excludedNode` is nil,
// walks to the outermost loop.
func (s *RunState) GetTopLoopNode(node *ast.Node, excludedNode *ast.Node) *ast.Node {
	border := 0
	if excludedNode != nil {
		border = utils.TrimNodeTextRange(s.Ctx.SourceFile, excludedNode).End()
	}
	outermost := node
	containing := node
	for containing != nil {
		pos := utils.TrimNodeTextRange(s.Ctx.SourceFile, containing).Pos()
		if pos < border {
			break
		}
		outermost = containing
		containing = s.GetContainingLoopNode(containing)
	}
	return outermost
}

// isIIFE reports whether `node` is a function directly invoked as the callee
// of a call expression (e.g. `(function () {})()`). The function may be
// wrapped in one or more parenthesized expressions.
func IsIIFE(node *ast.Node) bool {
	if node.Kind != ast.KindFunctionExpression && node.Kind != ast.KindArrowFunction {
		return false
	}
	outer := ast.WalkUpParenthesizedExpressions(node.Parent)
	if outer == nil || outer.Kind != ast.KindCallExpression {
		return false
	}
	// WalkUpParenthesizedExpressions ascends to the first non-paren ancestor,
	// so `outer` is the CallExpression. The function is the callee iff the
	// CallExpression's Expression resolves back to `node` (possibly through
	// ParenthesizedExpression wrappers).
	call := outer.AsCallExpression()
	if call == nil {
		return false
	}
	return ast.SkipParentheses(call.Expression) == node
}

// isAsyncOrGenerator reports whether a function-like node is declared `async`
// or a generator (`function*` / `*m()`).
func IsAsyncOrGenerator(node *ast.Node) bool {
	if ast.HasSyntacticModifier(node, ast.ModifierFlagsAsync) {
		return true
	}
	switch node.Kind {
	case ast.KindFunctionExpression:
		if fn := node.AsFunctionExpression(); fn != nil && fn.AsteriskToken != nil {
			return true
		}
	case ast.KindFunctionDeclaration:
		if fn := node.AsFunctionDeclaration(); fn != nil && fn.AsteriskToken != nil {
			return true
		}
	case ast.KindMethodDeclaration:
		if m := node.AsMethodDeclaration(); m != nil && m.AsteriskToken != nil {
			return true
		}
	}
	return false
}

// getFunctionBodyRoots returns the subtrees of a function-like node to scan
// for identifier references — parameters and body. Excludes the function's
// own name node so self-references inside the body are picked up normally.
func getFunctionBodyRoots(node *ast.Node) []*ast.Node {
	var roots []*ast.Node
	for _, param := range node.Parameters() {
		if param != nil {
			roots = append(roots, param)
		}
	}
	if body := node.Body(); body != nil {
		roots = append(roots, body)
	}
	return roots
}

// ReferenceEntry captures a single identifier occurrence and its resolved
// variable symbol, preserved in source order for first-seen deduplication.
type ReferenceEntry struct {
	name   string
	node   *ast.Node
	symbol *ast.Symbol
}

// Name returns the textual name of the identifier reference.
func (r ReferenceEntry) Name() string { return r.name }

// Node returns the identifier AST node.
func (r ReferenceEntry) Node() *ast.Node { return r.node }

// Symbol returns the resolved symbol for the reference, or nil if unresolved.
func (r ReferenceEntry) Symbol() *ast.Symbol { return r.symbol }

// collectThroughReferences walks the function-like node's parameters and body
// and returns all identifier references whose resolved symbol has at least one
// declaration outside the function subtree. The function's own name node is
// excluded from the walk (it's the declaration, not a reference).
func (s *RunState) CollectThroughReferences(funcNode *ast.Node) []ReferenceEntry {
	var refs []ReferenceEntry
	nameNode := funcNode.Name()

	var walk func(n *ast.Node)
	walk = func(n *ast.Node) {
		if n == nil {
			return
		}
		// Skip the function's own name node.
		if n == nameNode {
			return
		}
		// Skip type annotation subtrees entirely.
		if ast.IsPartOfTypeNode(n) {
			return
		}
		// Skip type-only children (type parameters, interface bodies, etc.).
		switch n.Kind {
		case ast.KindTypeAliasDeclaration, ast.KindInterfaceDeclaration,
			ast.KindTypeParameter, ast.KindTypeReference:
			return
		}

		if n.Kind == ast.KindIdentifier && !utils.IsNonReferenceIdentifier(n) {
			// ctx.Refs resolves same-file locals from the binder scope walk —
			// the overwhelming majority of through-references a loop-closure
			// can capture (loop counters, outer function locals, imported
			// bindings) — and falls back to the checker internally for
			// symbols only it can see (ambient/lib globals like `console`,
			// cross-file and checker-merged declarations). nil — a position
			// ctx.Refs doesn't treat as a variable reference (a lowercase
			// JSX intrinsic tag name), an unresolvable name, or no checker
			// available — excludes the identifier from the through-reference
			// set, the same outcome as one that resolved but was declared
			// outside `funcNode` and never written to.
			sym := s.Ctx.Refs.Resolve(n)
			if sym != nil && (sym.Flags()&ast.SymbolFlagsValue) != 0 {
				if !isSymbolDeclaredInside(sym, funcNode) {
					refs = append(refs, ReferenceEntry{
						name:   n.Text(),
						node:   n,
						symbol: sym,
					})
				}
			}
		}

		n.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return false
		})
	}

	for _, root := range getFunctionBodyRoots(funcNode) {
		walk(root)
	}
	return refs
}

// isSymbolDeclaredInside reports whether any declaration of `sym` resolves to
// a parameter or body binding of `funcNode`. The function's own name node is
// intentionally NOT treated as "inside": ESLint models a named function
// expression's name in an outer name scope, so self-references like
// `function f() { f }` leak through the function's scope. The TypeChecker
// records the "name binding" either as the name identifier or the function
// node itself, depending on the declaration kind, so both are excluded.
func isSymbolDeclaredInside(sym *ast.Symbol, funcNode *ast.Node) bool {
	if sym == nil {
		return false
	}
	nameNode := funcNode.Name()
	funcPos := funcNode.Pos()
	funcEnd := funcNode.End()
	for _, decl := range sym.Declarations() {
		if decl == funcNode || (nameNode != nil && decl == nameNode) {
			continue
		}
		if utils.IsJSDocCommentSyntax(decl) {
			continue
		}
		if decl.Pos() < funcPos || decl.End() > funcEnd {
			continue
		}
		for n := decl.Parent; n != nil; n = n.Parent {
			if n == funcNode {
				return true
			}
		}
	}
	return false
}

// GetVarDeclListKind is a thin wrapper around utils.GetVarDeclListKind kept
// for backwards compatibility with the typescript-eslint counterpart in
// internal/plugins/typescript/rules/no_loop_func, which imports this symbol.
// New callers should use utils.GetVarDeclListKind directly.
func GetVarDeclListKind(declList *ast.Node) string {
	return utils.GetVarDeclListKind(declList)
}

// isWriteRef reports whether an identifier participates in a write to its
// variable. Extends utils.IsWriteReference with the cases ESLint's scope
// manager marks as writes but we don't otherwise detect: the binding names of
// `var/let/const` declarations with initializers, the bindings introduced
// by `for (var/let/const ... in/of ...)` iteration, and catch-clause
// parameters (bound anew per thrown exception).
func IsWriteRef(node *ast.Node) bool {
	return utils.IsVariableWriteReference(node)
}

// IsSafe reports whether a through-reference to `sym` is safe with respect to
// `loopNode`, memoizing the result per (loopNode, sym) on RunState. When
// `allowUsingAsConst` is true (ESLint core), `using` and `await using` bindings
// are treated as constant; when false (@typescript-eslint/no-loop-func), only
// `const` is treated as constant.
func (s *RunState) IsSafe(loopNode *ast.Node, sym *ast.Symbol, allowUsingAsConst bool) bool {
	if sym == nil || len(sym.Declarations()) == 0 {
		return true
	}
	key := loopSymbolKey{loop: loopNode, sym: sym}
	if s.safeCache != nil {
		if safe, ok := s.safeCache[key]; ok {
			return safe
		}
	}
	safe := s.computeSafe(loopNode, sym, allowUsingAsConst)
	if s.safeCache == nil {
		s.safeCache = make(map[loopSymbolKey]bool)
	}
	s.safeCache[key] = safe
	return safe
}

func (s *RunState) computeSafe(loopNode *ast.Node, sym *ast.Symbol, allowUsingAsConst bool) bool {
	decl := sym.Declarations()[0]

	// Look up the enclosing VariableDeclarationList (for var/let/const/using).
	declList := GetDeclListForSymbolDecl(decl)
	kind := GetVarDeclListKind(declList)

	// Constant bindings never get rewritten, so they're safe.
	if kind == "const" || (allowUsingAsConst && (kind == "using" || kind == "await using")) {
		return true
	}

	sf := s.Ctx.SourceFile
	loopRange := utils.TrimNodeTextRange(sf, loopNode)

	// `let` declared inside the loop gets a fresh binding per iteration.
	if kind == "let" && declList != nil {
		declRange := utils.TrimNodeTextRange(sf, declList)
		if declRange.Pos() > loopRange.Pos() && declRange.End() < loopRange.End() {
			return true
		}
	}

	var excluded *ast.Node
	if kind == "let" {
		excluded = declList
	}
	top := s.GetTopLoopNode(loopNode, excluded)
	border := utils.TrimNodeTextRange(sf, top).Pos()

	// The variable's "variable scope" — the nearest function-like scope of its
	// declaration. Used to tell whether a write happens in the same function
	// or inside a nested function.
	varScope := utils.FindEnclosingScope(decl)

	safe := true
	s.ForEachReference(sym, func(refNode *ast.Node) bool {
		if !IsWriteRef(refNode) {
			return false
		}
		refScope := utils.FindEnclosingScope(refNode)
		if refScope == varScope {
			refPos := utils.TrimNodeTextRange(sf, refNode).Pos()
			if refPos < border {
				return false
			}
		}
		safe = false
		return true
	})
	return safe
}

// getDeclListForSymbolDecl returns the VariableDeclarationList associated with
// a declaration node, or nil if the declaration is not a variable-like binding.
func GetDeclListForSymbolDecl(decl *ast.Node) *ast.Node {
	return utils.GetDeclListForSymbolDecl(decl)
}

// forEachReference invokes `cb` for every identifier node resolving to `sym`,
// in source order. Returns early when `cb` returns true.
func (s *RunState) ForEachReference(sym *ast.Symbol, cb func(*ast.Node) bool) {
	for _, refNode := range s.references(sym) {
		if cb(refNode) {
			return
		}
	}
}

// references returns every identifier resolving to `sym`, in source order,
// from ctx.Refs.References — a per-file index built once and shared by every
// query. The index answers for checker-fallback symbols too, and files
// references to a merged symbol under one identity regardless of which raw
// declaration symbol the caller resolved, so no separate checker scan is
// needed. isSafeCore queries this once per (loop-function, through-reference)
// pair.
//
// ctx.Refs excludes declaration-name identifiers (they declare the symbol
// rather than reference it), but ESLint's scope manager — and IsWriteRef,
// which mirrors it — treats several of them as write references: var/let/
// const bindings with initializers, for-in/of loop bindings, and catch
// parameters. This file's declaration names are merged back into the result
// in source order so isSafeCore keeps seeing them.
func (s *RunState) references(sym *ast.Symbol) []*ast.Node {
	if sym == nil {
		return nil
	}
	if s.refsBySymbol != nil {
		if cached, ok := s.refsBySymbol[sym]; ok {
			return cached
		}
	}
	refs := s.Ctx.Refs.References(sym)
	var declNames []*ast.Node
	for _, decl := range sym.Declarations() {
		if ast.GetSourceFileOfNode(decl) != s.Ctx.SourceFile {
			continue
		}
		if name := decl.Name(); name != nil && name.Kind == ast.KindIdentifier {
			declNames = append(declNames, name)
		}
	}
	result := refs
	if len(declNames) > 0 {
		if len(declNames) > 1 {
			sort.Slice(declNames, func(i, j int) bool { return declNames[i].Pos() < declNames[j].Pos() })
		}
		merged := make([]*ast.Node, 0, len(refs)+len(declNames))
		next := 0
		for _, name := range declNames {
			for next < len(refs) && refs[next].Pos() < name.Pos() {
				merged = append(merged, refs[next])
				next++
			}
			merged = append(merged, name)
		}
		result = append(merged, refs[next:]...)
	}
	if s.refsBySymbol == nil {
		s.refsBySymbol = make(map[*ast.Symbol][]*ast.Node)
	}
	s.refsBySymbol[sym] = result
	return result
}

// checkForLoops processes a function-like node: if it is inside a loop and
// has unsafe through-references, it is reported.
func (s *RunState) checkForLoopsCore(node *ast.Node) {
	loopNode := s.GetContainingLoopNode(node)
	if loopNode == nil {
		return
	}

	refs := s.CollectThroughReferences(node)

	// IIFE handling — matches ESLint: non-async, non-generator IIFEs that are
	// not self-referenced (either anonymous or whose name isn't used inside the
	// function body) are skipped. Skipping marks them so nested functions can
	// walk through them to find the enclosing loop.
	if !IsAsyncOrGenerator(node) && IsIIFE(node) {
		isFunctionExpression := node.Kind == ast.KindFunctionExpression
		name := node.Name()
		isFunctionReferenced := false
		if isFunctionExpression && name != nil {
			refName := name.Text()
			for _, r := range refs {
				if r.name == refName {
					isFunctionReferenced = true
					break
				}
			}
		}
		if !isFunctionReferenced {
			if s.SkippedIIFEs == nil {
				s.SkippedIIFEs = make(map[*ast.Node]bool)
			}
			s.SkippedIIFEs[node] = true
			return
		}
	}

	var seen map[string]bool
	var names []string
	for _, r := range refs {
		if r.symbol == nil {
			continue
		}
		if seen[r.name] {
			continue
		}
		if s.IsSafe(loopNode, r.symbol, true) {
			continue
		}
		if seen == nil {
			seen = make(map[string]bool)
		}
		seen[r.name] = true
		names = append(names, r.name)
	}

	if len(names) == 0 {
		return
	}

	varNames := "'" + strings.Join(names, "', '") + "'"
	s.Ctx.ReportNode(node, BuildUnsafeRefsMessage(varNames))
}

// NoLoopFuncRule disallows function declarations that contain unsafe
// references to variable(s) inside loop statements.
var NoLoopFuncRule = rule.Rule{
	Name:   "no-loop-func",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, "for", "while", "do") {
			return nil
		}
		ruleCtx := ctx
		s := &RunState{
			Ctx: ruleCtx,
		}
		check := func(node *ast.Node) {
			s.checkForLoopsCore(node)
		}
		return rule.RuleListeners{
			ast.KindArrowFunction:       check,
			ast.KindFunctionExpression:  check,
			ast.KindFunctionDeclaration: check,
			// NOTE: ESLint's ESTree represents class/object methods, getters,
			// setters, and constructors as a FunctionExpression value under the
			// property/method node — so its FunctionExpression listener catches
			// them. In tsgo these are distinct kinds; listen explicitly so we
			// match ESLint's behavior.
			ast.KindMethodDeclaration: check,
			ast.KindGetAccessor:       check,
			ast.KindSetAccessor:       check,
			ast.KindConstructor:       check,
		}
	},
}
