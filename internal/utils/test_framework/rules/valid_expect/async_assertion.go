// Package valid_expect holds the framework-neutral async-assertion machinery
// shared by jest/valid-expect and rstest/valid-expect: walking out of a chained
// .then/.catch/.finally, spotting a Promise.all([...]) wrapper, deciding
// whether the result is awaited or returned, and generating safe async/await
// autofixes.
//
// Only the parts whose correctness does not depend on the framework live here.
// The rules keep their own bodies: how a broken chain's reason is derived, what
// counts as an excess expect argument and which matcher shapes exist all differ
// between jest and rstest, and merging those would mean framework branches
// inside a shared body.
package valid_expect

import (
	"fmt"
	"unicode"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	internalUtils "github.com/web-infra-dev/rslint/internal/utils"
	testFramework "github.com/web-infra-dev/rslint/internal/utils/test_framework"
)

type consumeFlags uint8

const (
	consumeViaReturn  consumeFlags = 1 << iota // bare `return x` (not `return await x`)
	consumeNonFinally                          // chained via `.then`/`.catch` or `Promise.allSettled([x])`
)

type consumeSite struct {
	stmtIdx int
	flags   consumeFlags
}

type blockAwaitSummary struct {
	stmtIndex     map[*ast.Node]int
	nextEarlyExit []int
	bySym         map[*ast.Symbol][]consumeSite
	byName        map[string][]consumeSite
}

type arrayPureSuffixInfo struct {
	elemIndex           map[*ast.Node]int
	minPureIdx          int
	allowStandaloneBare bool
}

type syncFnReturnSummary struct {
	unrelatedCount int
	unrelatedOnly  *ast.Node
	hasThrow       bool
}

type fnSymUsageFlags uint8

const (
	fnSymUsedAsConstructor fnSymUsageFlags = 1 << iota
	fnSymUsedAsSyncOnlyCallback
	fnSymUsedAsValueEscape
)

// AsyncAssertionResolver caches per-file lookup state for resolving whether an
// async assertion is awaited/returned and whether an autofix is safe.
type AsyncAssertionResolver struct {
	sourceFile                     *ast.SourceFile
	typeChecker                    *checker.Checker
	refs                           *rule.RefStore
	staticStrings                  *internalUtils.StaticStringEvaluator
	disallowBuiltinToResolveReject bool
	checkedFileExtend              bool
	fileHasExtend                  bool
	blockAwaitCache                map[*ast.Block]*blockAwaitSummary
	arrayPureSuffixCache           map[*ast.Node]*arrayPureSuffixInfo
	syncFnReturnCache              map[*ast.Node]syncFnReturnSummary
	syncAllowlistCache             map[*ast.Node]bool
	fnSymUsageCache                map[*ast.Symbol]fnSymUsageFlags
}

// NewAsyncAssertionResolver creates a per-file resolver backed by ctx.
func NewAsyncAssertionResolver(ctx rule.RuleContext) *AsyncAssertionResolver {
	return &AsyncAssertionResolver{
		sourceFile:  ctx.SourceFile,
		typeChecker: ctx.TypeChecker,
		refs:        ctx.Refs,
	}
}

// DisableBuiltinToResolveReject tells the resolver that bare `toResolve()` /
// `toReject()` matchers are not built-in in this framework (e.g. Rstest).
func (r *AsyncAssertionResolver) DisableBuiltinToResolveReject() {
	if r != nil {
		r.disallowBuiltinToResolveReject = true
	}
}

func (r *AsyncAssertionResolver) staticStringEvaluator() *internalUtils.StaticStringEvaluator {
	if r == nil || r.sourceFile == nil {
		return nil
	}
	if r.staticStrings == nil {
		var refResolver internalUtils.StaticReferenceResolver
		if r.refs != nil {
			refResolver = r.refs
		}
		r.staticStrings = internalUtils.NewStaticStringEvaluatorWithCallEscapes(
			r.typeChecker,
			r.sourceFile,
			refResolver,
		)
	}
	return r.staticStrings
}

func (r *AsyncAssertionResolver) resolveSymbol(ident *ast.Node) *ast.Symbol {
	if r == nil || ident == nil || ident.Kind != ast.KindIdentifier {
		return nil
	}
	if r.refs != nil {
		if sym := r.refs.Resolve(ident); sym != nil {
			return sym
		}
	}
	if r.typeChecker != nil {
		return r.typeChecker.GetSymbolAtLocation(ident)
	}
	return nil
}

func isSameFileRuntimeValueDecl(decl *ast.Node, sf *ast.SourceFile) bool {
	if decl == nil || decl.Kind == ast.KindSourceFile {
		return false
	}
	if sf != nil && ast.GetSourceFileOfNode(decl) != sf {
		return false
	}
	if decl.Flags&ast.NodeFlagsAmbient != 0 || ast.HasSyntacticModifier(decl, ast.ModifierFlagsAmbient) {
		return false
	}
	switch decl.Kind {
	case ast.KindInterfaceDeclaration, ast.KindTypeAliasDeclaration, ast.KindTypeParameter:
		return false
	case ast.KindImportSpecifier, ast.KindNamespaceImport, ast.KindImportClause, ast.KindImportDeclaration:
		return !ast.IsTypeOnlyImportDeclaration(decl)
	case ast.KindImportEqualsDeclaration:
		return !decl.AsImportEqualsDeclaration().IsTypeOnly
	case ast.KindModuleDeclaration:
		return ast.GetModuleInstanceState(decl) == ast.ModuleInstanceStateInstantiated
	case ast.KindVariableDeclaration:
		if decl.Parent != nil && decl.Parent.Parent != nil &&
			ast.HasSyntacticModifier(decl.Parent.Parent, ast.ModifierFlagsAmbient) {
			return false
		}
	}
	return true
}

func (r *AsyncAssertionResolver) hasSameFileRuntimeValueDecl(sym *ast.Symbol) bool {
	if sym == nil {
		return false
	}
	var sf *ast.SourceFile
	if r != nil {
		sf = r.sourceFile
	}
	for _, decl := range sym.Declarations {
		if isSameFileRuntimeValueDecl(decl, sf) {
			return true
		}
	}
	return false
}

func (r *AsyncAssertionResolver) singleSameFileValueDecl(sym *ast.Symbol) *ast.Node {
	if sym == nil {
		return nil
	}
	var sf *ast.SourceFile
	if r != nil {
		sf = r.sourceFile
	}
	var found *ast.Node
	for _, decl := range sym.Declarations {
		if !isSameFileRuntimeValueDecl(decl, sf) {
			continue
		}
		if found != nil {
			return nil
		}
		found = decl
	}
	return found
}

func (r *AsyncAssertionResolver) isLocallyShadowed(node *ast.Node, name string) bool {
	if node == nil || name == "" {
		return false
	}
	if r != nil && r.refs != nil && node.Kind == ast.KindIdentifier {
		if r.refs.IsGlobalReference(node) {
			return false
		}
		// RefStore.Resolve searches value/alias spaces only; when it returns
		// nil (e.g. script-level `interface Promise` or non-instantiated
		// `namespace Promise`), there is no runtime value binding in this file.
		sym := r.refs.Resolve(node)
		if sym == nil {
			return false
		}
		return r.hasSameFileRuntimeValueDecl(sym)
	}
	return internalUtils.IsShadowed(node, name)
}

func (r *AsyncAssertionResolver) accessStaticNameThroughAssertions(node *ast.Node) (string, bool) {
	if node == nil || !ast.IsAccessExpression(node) {
		return "", false
	}
	if name, ok := internalUtils.AccessExpressionStaticName(node); ok {
		return name, true
	}
	if node.Kind == ast.KindElementAccessExpression {
		arg := internalUtils.SkipAssertionsAndParens(node.AsElementAccessExpression().ArgumentExpression)
		if arg == nil {
			return "", false
		}
		if name, ok := internalUtils.GetStaticStringLiteralValue(arg); ok {
			return name, true
		}
		if ev := r.staticStringEvaluator(); ev != nil {
			return ev.EvalToString(arg)
		}
	}
	return "", false
}

func (r *AsyncAssertionResolver) isGlobalThisObject(node *ast.Node) bool {
	u := internalUtils.SkipAssertionsAndParens(node)
	return u != nil && u.Kind == ast.KindIdentifier &&
		u.AsIdentifier().Text == "globalThis" &&
		!r.isLocallyShadowed(u, "globalThis")
}

func (r *AsyncAssertionResolver) isGlobalPromiseObject(node *ast.Node) bool {
	return r.isGlobalPromiseObjectDepth(node, 0)
}

func (r *AsyncAssertionResolver) isGlobalPromiseObjectDepth(node *ast.Node, depth int) bool {
	if depth > 2 {
		return false
	}
	u := internalUtils.SkipAssertionsAndParens(node)
	if u == nil {
		return false
	}
	if u.Kind == ast.KindIdentifier {
		if u.AsIdentifier().Text == "Promise" && !r.isLocallyShadowed(u, "Promise") {
			return true
		}
		if sym := r.resolveSymbol(u); sym != nil {
			if decl := r.singleSameFileValueDecl(sym); decl != nil {
				switch decl.Kind {
				case ast.KindVariableDeclaration:
					if ast.IsVarConst(decl) && !ast.IsVarAwaitUsing(decl) {
						init := decl.AsVariableDeclaration().Initializer
						if init != nil && !nodeContains(init, u) {
							return r.isGlobalPromiseObjectDepth(init, depth+1)
						}
					}
				case ast.KindBindingElement:
					be := decl.AsBindingElement()
					if be != nil && be.DotDotDotToken == nil &&
						decl.Parent != nil && decl.Parent.Kind == ast.KindObjectBindingPattern {
						// Direct destructuring only (`const { Promise: P } = globalThis`),
						// never nested patterns like `const { fake: { Promise: P } } = globalThis`.
						vd := decl.Parent.Parent
						if vd != nil && vd.Kind == ast.KindVariableDeclaration &&
							ast.IsVarConst(vd) && !ast.IsVarAwaitUsing(vd) &&
							r.isGlobalThisObject(vd.AsVariableDeclaration().Initializer) {
							propName := ""
							if be.PropertyName != nil {
								propName, _ = internalUtils.GetStaticPropertyName(be.PropertyName)
							} else if be.Name() != nil && be.Name().Kind == ast.KindIdentifier {
								propName = be.Name().AsIdentifier().Text
							}
							return propName == "Promise"
						}
					}
				}
			}
		}
		return false
	}
	if ast.IsAccessExpression(u) {
		name, ok := r.accessStaticNameThroughAssertions(u)
		return ok && name == "Promise" && r.isGlobalThisObject(internalUtils.AccessExpressionObject(u))
	}
	return false
}

func nodeContains(ancestor, target *ast.Node) bool {
	return ancestor != nil && target != nil && target.Pos() >= ancestor.Pos() && target.End() <= ancestor.End()
}

func (r *AsyncAssertionResolver) promiseMethodName(call *ast.Node) (string, bool) {
	if call == nil || call.Kind != ast.KindCallExpression {
		return "", false
	}
	callee := internalUtils.SkipAssertionsAndParens(call.AsCallExpression().Expression)
	if callee == nil || !ast.IsAccessExpression(callee) {
		return "", false
	}
	if !r.isGlobalPromiseObject(internalUtils.AccessExpressionObject(callee)) {
		return "", false
	}
	return r.accessStaticNameThroughAssertions(callee)
}

func isStandardPromiseStaticMethod(method string) bool {
	switch method {
	case "resolve", "reject", "all", "allSettled", "race", "any", "try":
		return true
	}
	return false
}

func isNonPromiseWrapperMethod(method string) bool {
	switch method {
	case "try", "withResolvers",
		"bind", "call", "apply",
		"toString", "valueOf", "toLocaleString",
		"hasOwnProperty", "isPrototypeOf", "propertyIsEnumerable",
		"constructor", "prototype":
		return true
	}
	return false
}

func isNonCombinatorPromiseMethod(method string) bool {
	return method == "resolve" || method == "reject" || isNonPromiseWrapperMethod(method)
}

func (r *AsyncAssertionResolver) promiseChainMethodName(node *ast.Node) (string, bool) {
	if node == nil || node.Kind != ast.KindCallExpression {
		return "", false
	}
	callee := internalUtils.SkipAssertionsAndParens(node.AsCallExpression().Expression)
	if callee == nil || !ast.IsAccessExpression(callee) {
		return "", false
	}
	name, ok := r.accessStaticNameThroughAssertions(callee)
	if !ok || (name != "then" && name != "catch" && name != "finally") {
		return "", false
	}
	return name, true
}

func (r *AsyncAssertionResolver) getParentIfPromiseChained(node *ast.Node, onlyFinally bool) *ast.Node {
	for node != nil {
		outer := internalUtils.OutermostTransparentExpression(node)
		if outer == nil || outer.Parent == nil || !ast.IsAccessExpression(outer.Parent) || outer.Parent.Expression() != outer {
			return node
		}
		member := outer.Parent
		name, ok := r.accessStaticNameThroughAssertions(member)
		if !ok {
			return node
		}
		if onlyFinally {
			if name != "finally" {
				return node
			}
		} else if name != "then" && name != "catch" && name != "finally" {
			return node
		}
		memberOuter := internalUtils.OutermostTransparentExpression(member)
		if memberOuter == nil || memberOuter.Parent == nil ||
			memberOuter.Parent.Kind != ast.KindCallExpression ||
			memberOuter.Parent.AsCallExpression().Expression != memberOuter {
			return node
		}
		node = memberOuter.Parent
	}
	return node
}

func isAcceptableReturnNode(child *ast.Node, parent *ast.Node, allowReturn bool) bool {
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindAwaitExpression:
		return parent.AsAwaitExpression().Expression == child
	case ast.KindReturnStatement:
		return allowReturn && parent.AsReturnStatement().Expression == child
	case ast.KindArrowFunction:
		return parent.AsArrowFunction().Body == child
	case ast.KindConditionalExpression:
		cond := parent.AsConditionalExpression()
		if cond == nil || (cond.WhenTrue != child && cond.WhenFalse != child) {
			return false
		}
		outer := internalUtils.OutermostTransparentExpression(parent)
		return isAcceptableReturnNode(outer, outer.Parent, allowReturn)
	default:
		return false
	}
}

func isDirectFirstCallArg(call *ast.Node, arg *ast.Node) bool {
	if call == nil || call.Kind != ast.KindCallExpression {
		return false
	}
	args := call.AsCallExpression().Arguments
	return args != nil && len(args.Nodes) > 0 && args.Nodes[0] == arg
}

// findPromiseWrapperCall reports whether `node` is directly wrapped in a
// `Promise.<combinator>` call (e.g. `Promise.all([node])`, `Promise.race([node])`,
// `Promise.allSettled([node])`, `Promise.any([node])`, `Promise.resolve(node)`,
// or `Promise.reject(node)`). `Promise.resolve([node])`, `Promise.reject([node])`,
// `Promise.try(...)`, and non-combinator methods like `Promise.withResolvers(...)`
// do not await array elements or arguments and are rejected.
func (r *AsyncAssertionResolver) findPromiseWrapperCall(node *ast.Node) (wrapper *ast.Node, insideArray bool, isReject bool) {
	outer := internalUtils.OutermostTransparentExpression(node)
	if outer == nil || outer.Parent == nil {
		return nil, false, false
	}
	if outer.Parent.Kind == ast.KindArrayLiteralExpression {
		arrOuter := internalUtils.OutermostTransparentExpression(outer.Parent)
		if arrOuter != nil && arrOuter.Parent != nil &&
			isDirectFirstCallArg(arrOuter.Parent, arrOuter) {
			call := arrOuter.Parent
			if method, ok := r.promiseMethodName(call); ok && !isNonCombinatorPromiseMethod(method) {
				return call, true, false
			}
		}
		return nil, true, false
	}
	if isDirectFirstCallArg(outer.Parent, outer) {
		call := outer.Parent
		if method, ok := r.promiseMethodName(call); ok {
			switch method {
			case "all", "allSettled", "race", "any":
				return nil, false, false
			case "reject":
				return call, false, true
			default:
				if isNonPromiseWrapperMethod(method) {
					return nil, false, false
				}
				return call, false, false
			}
		}
	}
	return nil, false, false
}

func (r *AsyncAssertionResolver) getBlockAwaitSummary(block *ast.Block) *blockAwaitSummary {
	if r != nil && r.blockAwaitCache != nil {
		if cached, ok := r.blockAwaitCache[block]; ok {
			return cached
		}
	}
	stmts := block.Statements.Nodes
	n := len(stmts)
	summary := &blockAwaitSummary{
		stmtIndex:     make(map[*ast.Node]int, n),
		nextEarlyExit: make([]int, n+1),
		bySym:         map[*ast.Symbol][]consumeSite{},
		byName:        map[string][]consumeSite{},
	}
	summary.nextEarlyExit[n] = n
	for i := n - 1; i >= 0; i-- {
		summary.stmtIndex[stmts[i]] = i
		if statementMayExitEarly(stmts[i]) {
			summary.nextEarlyExit[i] = i
		} else {
			summary.nextEarlyExit[i] = summary.nextEarlyExit[i+1]
		}
	}

	recordIdent := func(expr *ast.Node, stmtIdx int, flags consumeFlags) {
		u := internalUtils.SkipAssertionsAndParens(expr)
		if u == nil || u.Kind != ast.KindIdentifier {
			return
		}
		site := consumeSite{stmtIdx: stmtIdx, flags: flags}
		if sym := r.resolveSymbol(u); sym != nil {
			summary.bySym[sym] = append(summary.bySym[sym], site)
		} else {
			name := u.AsIdentifier().Text
			summary.byName[name] = append(summary.byName[name], site)
		}
	}

	var recordConsumedExpr func(expr *ast.Node, stmtIdx int, baseFlags consumeFlags, depth int)
	recordConsumedExpr = func(expr *ast.Node, stmtIdx int, baseFlags consumeFlags, depth int) {
		if depth > 8 {
			return
		}
		u := internalUtils.SkipAssertionsAndParens(expr)
		if u == nil {
			return
		}
		flags := baseFlags
		for {
			m, ok := r.promiseChainMethodName(u)
			if !ok {
				break
			}
			if m != "finally" {
				flags |= consumeNonFinally
			}
			callee := internalUtils.SkipAssertionsAndParens(u.AsCallExpression().Expression)
			u = internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(callee))
			if u == nil {
				return
			}
		}
		if u.Kind == ast.KindIdentifier {
			recordIdent(u, stmtIdx, flags)
			return
		}
		if method, ok := r.promiseMethodName(u); ok {
			args := u.AsCallExpression().Arguments
			if args == nil || len(args.Nodes) == 0 {
				return
			}
			arg0 := internalUtils.SkipAssertionsAndParens(args.Nodes[0])
			switch method {
			case "resolve":
				recordConsumedExpr(arg0, stmtIdx, flags, depth+1)
			case "all", "allSettled", "race", "any":
				if method == "allSettled" || method == "any" {
					flags |= consumeNonFinally
				}
				if arg0 != nil && arg0.Kind == ast.KindArrayLiteralExpression && arg0.AsArrayLiteralExpression().Elements != nil {
					for _, el := range arg0.AsArrayLiteralExpression().Elements.Nodes {
						recordConsumedExpr(el, stmtIdx, flags, depth+1)
					}
				}
			}
		}
	}

	for i, stmt := range stmts {
		if stmt == nil {
			continue
		}
		switch stmt.Kind {
		case ast.KindExpressionStatement:
			expr := internalUtils.SkipAssertionsAndParens(stmt.AsExpressionStatement().Expression)
			if expr != nil && expr.Kind == ast.KindAwaitExpression {
				recordConsumedExpr(expr.AsAwaitExpression().Expression, i, 0, 0)
			} else if expr != nil && expr.Kind == ast.KindBinaryExpression {
				if bin := expr.AsBinaryExpression(); bin != nil && bin.OperatorToken != nil &&
					bin.OperatorToken.Kind == ast.KindEqualsToken {
					if rhs := internalUtils.SkipAssertionsAndParens(bin.Right); rhs != nil && rhs.Kind == ast.KindAwaitExpression {
						recordConsumedExpr(rhs.AsAwaitExpression().Expression, i, 0, 0)
					}
				}
			}
		case ast.KindVariableStatement:
			if dl := stmt.AsVariableStatement().DeclarationList; dl != nil && dl.AsVariableDeclarationList().Declarations != nil {
				for _, d := range dl.AsVariableDeclarationList().Declarations.Nodes {
					if d == nil || d.AsVariableDeclaration().Initializer == nil {
						continue
					}
					init := internalUtils.SkipAssertionsAndParens(d.AsVariableDeclaration().Initializer)
					if init != nil && init.Kind == ast.KindAwaitExpression {
						recordConsumedExpr(init.AsAwaitExpression().Expression, i, 0, 0)
					}
				}
			}
		case ast.KindReturnStatement:
			ret := stmt.AsReturnStatement()
			if ret != nil && ret.Expression != nil {
				expr := internalUtils.SkipAssertionsAndParens(ret.Expression)
				if expr != nil && expr.Kind == ast.KindAwaitExpression {
					recordConsumedExpr(expr.AsAwaitExpression().Expression, i, 0, 0)
				} else {
					recordConsumedExpr(expr, i, consumeViaReturn, 0)
				}
			}
		}
	}

	if r != nil {
		if r.blockAwaitCache == nil {
			r.blockAwaitCache = map[*ast.Block]*blockAwaitSummary{}
		}
		r.blockAwaitCache[block] = summary
	}
	return summary
}

// isBoundToDirectAwaitedConst reports whether `outermost` is the initializer of
// a `const p = ...` declaration that is directly awaited (or returned when
// !alwaysAwait, or passed into an awaited `Promise.all/race/allSettled/any([p])`)
// in a subsequent top-level statement of the same block with no intervening
// early exit.
func (r *AsyncAssertionResolver) isBoundToDirectAwaitedConst(outermost *ast.Node, alwaysAwait bool, isReject bool) bool {
	if outermost == nil || outermost.Parent == nil || outermost.Parent.Kind != ast.KindVariableDeclaration {
		return false
	}
	vd := outermost.Parent
	if vd.AsVariableDeclaration().Initializer != outermost ||
		!ast.IsVarConst(vd) || ast.IsVarAwaitUsing(vd) {
		return false
	}
	nameNode := vd.Name()
	if nameNode == nil || nameNode.Kind != ast.KindIdentifier {
		return false
	}
	if vd.Parent == nil || vd.Parent.Kind != ast.KindVariableDeclarationList ||
		vd.Parent.Parent == nil || vd.Parent.Parent.Kind != ast.KindVariableStatement ||
		vd.Parent.Parent.Parent == nil || vd.Parent.Parent.Parent.Kind != ast.KindBlock {
		return false
	}
	varStmt := vd.Parent.Parent
	block := varStmt.Parent.AsBlock()
	if block == nil || block.Statements == nil {
		return false
	}
	summary := r.getBlockAwaitSummary(block)
	declIdx, ok := summary.stmtIndex[varStmt]
	if !ok {
		return false
	}
	limit := summary.nextEarlyExit[declIdx+1]
	var sites []consumeSite
	if r != nil && (r.refs != nil || r.typeChecker != nil) {
		if declSym := internalUtils.GetVariableDeclarationSymbol(vd, r.typeChecker); declSym != nil {
			sites = summary.bySym[declSym]
		} else {
			sites = summary.byName[nameNode.AsIdentifier().Text]
		}
	} else {
		sites = summary.byName[nameNode.AsIdentifier().Text]
	}
	for _, site := range sites {
		if site.stmtIdx <= declIdx || site.stmtIdx > limit {
			continue
		}
		if alwaysAwait && site.flags&consumeViaReturn != 0 {
			continue
		}
		if isReject && site.flags&consumeNonFinally != 0 {
			continue
		}
		return true
	}
	return false
}

func statementMayExitEarly(stmt *ast.Node) bool {
	if stmt == nil {
		return false
	}
	found := false
	var visit func(node *ast.Node, inLoop, inSwitch bool)
	visit = func(node *ast.Node, inLoop, inSwitch bool) {
		if node == nil || found || ast.IsTypeNode(node) {
			return
		}
		if node != stmt && (testFramework.IsFunction(node) || node.Kind == ast.KindClassStaticBlockDeclaration) {
			return
		}
		switch node.Kind {
		case ast.KindReturnStatement, ast.KindThrowStatement:
			found = true
			return
		case ast.KindBreakStatement:
			if node.AsBreakStatement().Label != nil || (!inLoop && !inSwitch) {
				found = true
				return
			}
		case ast.KindContinueStatement:
			if node.AsContinueStatement().Label != nil || !inLoop {
				found = true
				return
			}
		case ast.KindForStatement, ast.KindForInStatement, ast.KindForOfStatement, ast.KindWhileStatement, ast.KindDoStatement:
			inLoop = true
		case ast.KindSwitchStatement:
			inSwitch = true
		}
		node.ForEachChild(func(child *ast.Node) bool {
			visit(child, inLoop, inSwitch)
			return found
		})
	}
	visit(stmt, false, false)
	return found
}

func (r *AsyncAssertionResolver) unwrapPromiseWrapperForConsumption(expr *ast.Node, isReject bool) (*ast.Node, bool, bool) {
	wrap, _, wrapReject := r.findPromiseWrapperCall(expr)
	if wrap == nil {
		return nil, isReject, false
	}
	if isReject {
		// `Promise.allSettled` and `Promise.any` swallow rejected inputs
		// without awaiting the inner assertion promise inside `Promise.reject(...)`.
		if m, ok := r.promiseMethodName(wrap); ok && (m == "allSettled" || m == "any") {
			return nil, isReject, false
		}
	}
	nextReject := isReject || wrapReject
	return r.getParentIfPromiseChained(wrap, nextReject), nextReject, true
}

func (r *AsyncAssertionResolver) isExpressionConsumed(node *ast.Node, alwaysAwait bool, isReject bool) bool {
	cur := node
	for depth := 0; depth < 8 && cur != nil; depth++ {
		outer := internalUtils.OutermostTransparentExpression(cur)
		if outer == nil || outer.Parent == nil {
			return false
		}
		if isAcceptableReturnNode(outer, outer.Parent, !alwaysAwait) ||
			r.isBoundToDirectAwaitedConst(outer, alwaysAwait, isReject) {
			return true
		}
		if next, nextReject, ok := r.unwrapPromiseWrapperForConsumption(outer, isReject); ok {
			isReject = nextReject
			cur = next
			continue
		}
		p := outer.Parent
		if p.Kind == ast.KindConditionalExpression {
			cond := p.AsConditionalExpression()
			if cond != nil && (cond.WhenTrue == outer || cond.WhenFalse == outer) {
				next := r.getParentIfPromiseChained(p, isReject)
				if wrapped, nextReject, ok := r.unwrapPromiseWrapperForConsumption(next, isReject); ok {
					isReject = nextReject
					next = wrapped
				}
				cur = next
				continue
			}
		}
		if p.Kind == ast.KindBinaryExpression && internalUtils.IsCommaOperator(p) &&
			p.AsBinaryExpression().Right == outer {
			next := r.getParentIfPromiseChained(p, isReject)
			if wrapped, nextReject, ok := r.unwrapPromiseWrapperForConsumption(next, isReject); ok {
				isReject = nextReject
				next = wrapped
			}
			cur = next
			continue
		}
		return false
	}
	return false
}

// ResolveAsyncAssertionReportNode decides where an async assertion is reported
// and whether it has to be reported at all. assertionNode must be the outermost
// expression of the assertion chain: for a Chai chain carrying several matchers,
// such as expect(p).resolves.to.be.a("string").that.contains("x"), an inner
// matcher's call would be inspected against the wrong parent.
//
// reportNode is the node the report and the await fix apply to. promiseWrapped
// tells the caller to use the Promise-specific message, and insideAssertionArray
// marks a Promise.all([...]) array whose assertions report only once.
func (r *AsyncAssertionResolver) ResolveAsyncAssertionReportNode(
	assertionNode *ast.Node,
	alwaysAwait bool,
) (reportNode *ast.Node, promiseWrapped bool, insideAssertionArray bool, shouldReport bool) {
	if assertionNode == nil {
		return nil, false, false, false
	}

	promiseChainedAssertionNode := r.getParentIfPromiseChained(assertionNode, false)
	reportNode = promiseChainedAssertionNode
	isReject := false
	if promiseCallNode, inArr, rej := r.findPromiseWrapperCall(promiseChainedAssertionNode); promiseCallNode != nil {
		reportNode = r.getParentIfPromiseChained(promiseCallNode, rej)
		promiseWrapped = true
		insideAssertionArray = inArr
		isReject = rej
	} else {
		insideAssertionArray = inArr
	}

	outermost := internalUtils.OutermostTransparentExpression(reportNode)
	if outermost == nil || outermost.Parent == nil || r.isExpressionConsumed(reportNode, alwaysAwait, isReject) {
		return reportNode, promiseWrapped, insideAssertionArray, false
	}

	return reportNode, promiseWrapped, insideAssertionArray, true
}

// ReportAsyncDescriptor reports a floating async assertion and attaches a
// self-contained, atomic autofix when safe. For a synchronous enclosing
// function, every fixable diagnostic carries both `async` and `await` so
// cross-rule fix conflicts can never emit a bare `await` into a sync function.
func (r *AsyncAssertionResolver) ReportAsyncDescriptor(
	ctx rule.RuleContext,
	reportNode *ast.Node,
	msg rule.RuleMessage,
	alwaysAwait bool,
	fnFixable map[*ast.Node]bool,
) {
	ctx.ReportNodeWithDeferredFixes(reportNode, msg, func() []rule.RuleFix {
		fn, ok := r.FindFixableContainingFunctionCached(reportNode, fnFixable)
		if !ok || !r.CanSafelyAwaitFix(reportNode) {
			return nil
		}
		var fixes []rule.RuleFix
		if !IsAsyncFunctionLike(fn) {
			fixes = append(fixes, AsyncInsertFix(ctx.SourceFile, fn))
		}
		fixes = append(fixes, r.AwaitFix(ctx.SourceFile, reportNode, alwaysAwait))
		return fixes
	})
}

// PromiseArrayExceptionKey identifies a Promise.all([...]) call by source range,
// so the assertions inside its array report once between them.
func PromiseArrayExceptionKey(sourceFile *ast.SourceFile, node *ast.Node) string {
	if sourceFile == nil || node == nil {
		return ""
	}
	r := internalUtils.TrimNodeTextRange(sourceFile, node)
	return fmt.Sprintf("%d:%d", r.Pos(), r.End())
}

// IsAsyncFunctionLike reports whether fn already carries the `async` modifier
// (including `async function*` and `async *m()`, unlike `ast.IsAsyncFunction`).
func IsAsyncFunctionLike(fn *ast.Node) bool {
	return fn != nil && ast.HasSyntacticModifier(fn, ast.ModifierFlagsAsync)
}

func functionAsteriskToken(fn *ast.Node) *ast.Node {
	if fn == nil {
		return nil
	}
	switch fn.Kind {
	case ast.KindFunctionDeclaration:
		return fn.AsFunctionDeclaration().AsteriskToken
	case ast.KindFunctionExpression:
		return fn.AsFunctionExpression().AsteriskToken
	case ast.KindMethodDeclaration:
		return fn.AsMethodDeclaration().AsteriskToken
	default:
		return nil
	}
}

// FindFixableContainingFunctionCached returns the enclosing function that can
// safely receive `await` (and `async` if not already async) for node, memoizing
// per-function fixability in fnAllowed.
func (r *AsyncAssertionResolver) FindFixableContainingFunctionCached(node *ast.Node, fnAllowed map[*ast.Node]bool) (*ast.Node, bool) {
	if node == nil {
		return nil, false
	}
	prev := node
	for current := node.Parent; current != nil; prev, current = current, current.Parent {
		switch current.Kind {
		case ast.KindClassStaticBlockDeclaration:
			return nil, false
		case ast.KindPropertyDeclaration:
			if prop := current.AsPropertyDeclaration(); prop != nil && prop.Initializer == prev {
				return nil, false
			}
		case ast.KindParameter:
			return nil, false
		case ast.KindConstructor, ast.KindGetAccessor, ast.KindSetAccessor,
			ast.KindMethodSignature, ast.KindCallSignature, ast.KindConstructSignature,
			ast.KindFunctionType, ast.KindConstructorType:
			if prev.Kind == ast.KindDecorator || prev == current.Name() {
				continue
			}
			return nil, false
		case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction, ast.KindMethodDeclaration:
			if prev.Kind == ast.KindDecorator || prev == current.Name() {
				continue
			}
			if current.Body() != prev {
				return nil, false
			}
			if allowed, cached := fnAllowed[current]; cached {
				if !allowed {
					return nil, false
				}
				if !IsAsyncFunctionLike(current) {
					if r.hasUnrelatedSyncReturn(current, node) {
						return nil, false
					}
					if !r.isDirectAllowlistedSyncCallbackCached(current) && !r.isSingleReturnOfReportNode(current, node) {
						return nil, false
					}
				}
				return current, true
			}
			allowed := r.isFunctionSafelyAsyncFixable(current)
			if fnAllowed != nil {
				fnAllowed[current] = allowed
			}
			if !allowed {
				return nil, false
			}
			if !IsAsyncFunctionLike(current) {
				if r.hasUnrelatedSyncReturn(current, node) {
					return nil, false
				}
				if !r.isDirectAllowlistedSyncCallbackCached(current) && !r.isSingleReturnOfReportNode(current, node) {
					return nil, false
				}
			}
			return current, true
		}
	}
	return nil, false
}

func (r *AsyncAssertionResolver) isUnshadowedGlobalIdent(node *ast.Node, expected string) bool {
	u := internalUtils.SkipAssertionsAndParens(node)
	if u == nil || u.Kind != ast.KindIdentifier || u.AsIdentifier().Text != expected {
		return false
	}
	sym := r.resolveSymbol(u)
	if r.hasSameFileRuntimeValueDecl(sym) {
		return false
	}
	return sym != nil || (r != nil && r.refs != nil) || !internalUtils.IsShadowed(u, expected)
}

func (r *AsyncAssertionResolver) isGlobalObjectExpr(node *ast.Node) bool {
	u := internalUtils.SkipAssertionsAndParens(node)
	if u == nil || u.Kind != ast.KindIdentifier {
		return false
	}
	switch u.AsIdentifier().Text {
	case "globalThis", "window", "global", "self":
		return r.isUnshadowedGlobalIdent(u, u.AsIdentifier().Text)
	}
	return false
}

func (r *AsyncAssertionResolver) isReflectConstructTargetArg(call *ast.Node, arg *ast.Node) bool {
	if call == nil || call.Kind != ast.KindCallExpression {
		return false
	}
	args := call.AsCallExpression().Arguments
	if args == nil {
		return false
	}
	isTarget := (len(args.Nodes) >= 1 && args.Nodes[0] == arg) ||
		(len(args.Nodes) >= 3 && args.Nodes[2] == arg)
	if !isTarget {
		return false
	}
	callee := internalUtils.SkipAssertionsAndParens(call.AsCallExpression().Expression)
	if callee == nil || !ast.IsAccessExpression(callee) {
		return false
	}
	name, ok := r.accessStaticNameThroughAssertions(callee)
	if !ok || name != "construct" {
		return false
	}
	obj := internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(callee))
	if r.isUnshadowedGlobalIdent(obj, "Reflect") {
		return true
	}
	if obj != nil && ast.IsAccessExpression(obj) {
		if prop, ok := r.accessStaticNameThroughAssertions(obj); ok && prop == "Reflect" {
			return r.isGlobalObjectExpr(internalUtils.AccessExpressionObject(obj))
		}
	}
	return false
}

func (r *AsyncAssertionResolver) isConstructorInspectingCallArg(call *ast.Node, arg *ast.Node) bool {
	if r.isReflectConstructTargetArg(call, arg) {
		return true
	}
	if call == nil || call.Kind != ast.KindCallExpression {
		return false
	}
	args := call.AsCallExpression().Arguments
	if args == nil || len(args.Nodes) == 0 || args.Nodes[0] != arg {
		return false
	}
	callee := internalUtils.SkipAssertionsAndParens(call.AsCallExpression().Expression)
	if callee == nil || !ast.IsAccessExpression(callee) {
		return false
	}
	name, ok := r.accessStaticNameThroughAssertions(callee)
	if !ok {
		return false
	}
	switch name {
	case "toBeInstanceOf", "any", "toThrow", "toThrowError":
		return true
	}
	return false
}

var testFrameworkModuleNames = []string{"@jest/globals", "@rstest/core", "rstack/test", "vitest", "bun:test"}

func isTestName(name string) bool {
	switch name {
	case "test", "it", "fit", "xit":
		return true
	}
	return false
}

func isHookName(name string) bool {
	switch name {
	case "beforeEach", "afterEach", "beforeAll", "afterAll":
		return true
	}
	return false
}

func isFrameworkExportedTestName(name string) bool {
	return name == "test" || name == "it"
}

func isFrameworkExportedTestOrHookName(name string) bool {
	return isFrameworkExportedTestName(name) || isHookName(name)
}

func (r *AsyncAssertionResolver) isImportMetaRstestExpr(node *ast.Node) bool {
	u := internalUtils.SkipAssertionsAndParens(node)
	if u == nil || !ast.IsAccessExpression(u) {
		return false
	}
	prop, ok := r.accessStaticNameThroughAssertions(u)
	if !ok || prop != "rstest" {
		return false
	}
	obj := internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(u))
	return obj != nil && obj.Kind == ast.KindMetaProperty && obj.AsMetaProperty().KeywordToken == ast.KindImportKeyword
}

func (r *AsyncAssertionResolver) isTestFrameworkNamespaceExpr(node *ast.Node) bool {
	u := internalUtils.SkipAssertionsAndParens(node)
	if u == nil {
		return false
	}
	if r.isImportMetaRstestExpr(u) {
		return true
	}
	if testFramework.IsModuleRequireCallModules(u, testFrameworkModuleNames) {
		return true
	}
	if u.Kind != ast.KindIdentifier || r == nil {
		return false
	}
	sym := r.resolveSymbol(u)
	if sym == nil {
		return false
	}
	for _, decl := range sym.Declarations {
		if decl == nil {
			continue
		}
		switch decl.Kind {
		case ast.KindNamespaceImport, ast.KindImportClause:
			if ast.IsTypeOnlyImportDeclaration(decl) {
				continue
			}
			imp := testFramework.FindImportDeclaration(decl)
			if imp != nil && imp.ModuleSpecifier != nil {
				for _, m := range testFrameworkModuleNames {
					if imp.ModuleSpecifier.Text() == m {
						return true
					}
				}
			}
		case ast.KindImportEqualsDeclaration:
			if ie := decl.AsImportEqualsDeclaration(); ie != nil && !ie.IsTypeOnly &&
				testFramework.IsImportEqualsOfModules(decl, testFrameworkModuleNames) {
				return true
			}
		case ast.KindVariableDeclaration:
			if vd := decl.AsVariableDeclaration(); vd != nil && ast.IsVarConst(decl) &&
				testFramework.IsModuleRequireCallModules(vd.Initializer, testFrameworkModuleNames) {
				return true
			}
		}
	}
	return false
}

func (r *AsyncAssertionResolver) isFrameworkExportedIdent(ident *ast.Node, matches func(string) bool) bool {
	if ident == nil || ident.Kind != ast.KindIdentifier || r == nil {
		return false
	}
	sym := r.resolveSymbol(ident)
	if sym == nil {
		return false
	}
	for _, decl := range sym.Declarations {
		if decl == nil {
			continue
		}
		switch decl.Kind {
		case ast.KindImportSpecifier:
			if ast.IsTypeOnlyImportDeclaration(decl) {
				continue
			}
			imp := testFramework.FindImportDeclaration(decl)
			if imp == nil || imp.ModuleSpecifier == nil {
				continue
			}
			for _, m := range testFrameworkModuleNames {
				if imp.ModuleSpecifier.Text() == m && matches(testFramework.ImportedSpecifierName(decl)) {
					return true
				}
			}
		case ast.KindBindingElement:
			be := decl.AsBindingElement()
			if be == nil || be.DotDotDotToken != nil || be.Initializer != nil ||
				decl.Parent == nil || decl.Parent.Kind != ast.KindObjectBindingPattern ||
				decl.Parent.Parent == nil || decl.Parent.Parent.Kind != ast.KindVariableDeclaration ||
				!ast.IsVarConst(decl.Parent.Parent) {
				continue
			}
			propName := be.PropertyName
			if propName == nil {
				propName = be.Name()
			}
			if propName != nil {
				if name, ok := internalUtils.GetStaticPropertyName(propName); ok && matches(name) {
					if r.isTestFrameworkNamespaceExpr(decl.Parent.Parent.AsVariableDeclaration().Initializer) {
						return true
					}
				}
			}
		case ast.KindVariableDeclaration:
			if vd := decl.AsVariableDeclaration(); vd != nil && ast.IsVarConst(decl) && vd.Initializer != nil {
				init := internalUtils.SkipAssertionsAndParens(vd.Initializer)
				if init != nil && ast.IsAccessExpression(init) {
					if name, ok := r.accessStaticNameThroughAssertions(init); ok && matches(name) {
						if r.isTestFrameworkNamespaceExpr(internalUtils.AccessExpressionObject(init)) {
							return true
						}
					}
				}
			}
		}
	}
	return false
}

func (r *AsyncAssertionResolver) isExpectCalleeExpr(node *ast.Node, depth int) bool {
	if depth > 4 {
		return false
	}
	u := internalUtils.SkipAssertionsAndParens(node)
	if u == nil {
		return false
	}
	if u.Kind == ast.KindIdentifier {
		if r.isUnshadowedGlobalIdent(u, "expect") || r.isFrameworkExpectImport(u) {
			return true
		}
		if r != nil {
			if sym := r.resolveSymbol(u); sym != nil {
				if decl := r.singleSameFileValueDecl(sym); decl != nil && decl.Kind == ast.KindVariableDeclaration &&
					ast.IsVarConst(decl) && !ast.IsVarAwaitUsing(decl) {
					return r.isExpectCalleeExpr(decl.AsVariableDeclaration().Initializer, depth+1)
				}
			}
		}
		return false
	}
	if ast.IsAccessExpression(u) {
		if prop, ok := r.accessStaticNameThroughAssertions(u); ok && prop == "expect" {
			obj := internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(u))
			return r.isGlobalObjectExpr(obj) || r.isTestFrameworkNamespaceExpr(obj)
		}
	}
	return false
}

func (r *AsyncAssertionResolver) isExpectCallSubjectArg(call *ast.Node, arg *ast.Node) bool {
	if call == nil || call.Kind != ast.KindCallExpression {
		return false
	}
	args := call.AsCallExpression().Arguments
	if args == nil || len(args.Nodes) == 0 || args.Nodes[0] != arg {
		return false
	}
	callee := internalUtils.SkipAssertionsAndParens(call.AsCallExpression().Expression)
	if callee == nil {
		return false
	}
	if ast.IsAccessExpression(callee) {
		if prop, ok := r.accessStaticNameThroughAssertions(callee); ok && prop == "soft" {
			callee = internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(callee))
			if callee == nil {
				return false
			}
		}
	}
	// Keep `isExpectCallSubjectArg` conservative for sync-only callback safety:
	// accept `expect(fn)` (including destructured test-context `({ expect })`),
	// `*.expect(fn)` (including `ctx.expect(fn)` and `import.meta.rstest.expect`),
	// and verified/aliased `expect` bindings (`const check = expect`).
	if callee.Kind == ast.KindIdentifier && callee.AsIdentifier().Text == "expect" {
		return true
	}
	if ast.IsAccessExpression(callee) {
		if prop, ok := r.accessStaticNameThroughAssertions(callee); ok && prop == "expect" {
			return true
		}
	}
	return r.isExpectCalleeExpr(callee, 0)
}

func (r *AsyncAssertionResolver) isDescribeIdent(ident *ast.Node, depth int) bool {
	if ident == nil || ident.Kind != ast.KindIdentifier || depth > 4 {
		return false
	}
	if r == nil {
		return isDescribeName(ident.AsIdentifier().Text)
	}
	sym := r.resolveSymbol(ident)
	if sym == nil || !r.hasSameFileRuntimeValueDecl(sym) {
		return isDescribeName(ident.AsIdentifier().Text)
	}
	if r.isFrameworkExportedIdent(ident, isDescribeName) {
		return true
	}
	if decl := r.singleSameFileValueDecl(sym); decl != nil && decl.Kind == ast.KindVariableDeclaration &&
		ast.IsVarConst(decl) && !ast.IsVarAwaitUsing(decl) {
		init := internalUtils.SkipAssertionsAndParens(decl.AsVariableDeclaration().Initializer)
		if init != nil && init.Kind == ast.KindIdentifier {
			return r.isDescribeIdent(init, depth+1)
		}
	}
	return false
}

func (r *AsyncAssertionResolver) isJestDescribeCall(call *ast.Node) bool {
	if r == nil || r.disallowBuiltinToResolveReject || call == nil || call.Kind != ast.KindCallExpression {
		return false
	}
	cur := internalUtils.SkipAssertionsAndParens(call.AsCallExpression().Expression)
	for cur != nil {
		switch {
		case cur.Kind == ast.KindIdentifier:
			return r.isDescribeIdent(cur, 0)
		case ast.IsAccessExpression(cur):
			if prop, ok := r.accessStaticNameThroughAssertions(cur); ok && isDescribeName(prop) {
				return true
			}
			cur = internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(cur))
		case cur.Kind == ast.KindCallExpression:
			cur = internalUtils.SkipAssertionsAndParens(cur.AsCallExpression().Expression)
		case cur.Kind == ast.KindTaggedTemplateExpression:
			cur = internalUtils.SkipAssertionsAndParens(cur.AsTaggedTemplateExpression().Tag)
		default:
			return false
		}
	}
	return false
}

func (r *AsyncAssertionResolver) classifyDirectFnExprUse(outer *ast.Node, depth int) (fnSymUsageFlags, *ast.Symbol) {
	if outer == nil || outer.Parent == nil || depth > 4 {
		return 0, nil
	}
	p := outer.Parent
	switch p.Kind {
	case ast.KindNewExpression:
		ne := p.AsNewExpression()
		if ne.Expression == outer {
			return fnSymUsedAsConstructor | fnSymUsedAsValueEscape, nil
		}
		if ne.Arguments != nil && len(ne.Arguments.Nodes) > 0 && ne.Arguments.Nodes[0] == outer && r.isGlobalPromiseObject(ne.Expression) {
			return fnSymUsedAsSyncOnlyCallback | fnSymUsedAsValueEscape, nil
		}
		return fnSymUsedAsValueEscape, nil
	case ast.KindExpressionWithTypeArguments:
		if p.AsExpressionWithTypeArguments().Expression == outer {
			return fnSymUsedAsConstructor | fnSymUsedAsValueEscape, nil
		}
		return fnSymUsedAsValueEscape, nil
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		if p.Expression() == outer {
			if name, ok := r.accessStaticNameThroughAssertions(p); ok {
				switch name {
				case "prototype":
					return fnSymUsedAsConstructor | fnSymUsedAsValueEscape, nil
				case "bind":
					// A bound sync function remains constructible (`new (fn.bind(null))()`)
					// and preserves sync-only callback positions (`describe("s", fn.bind(x))`).
					pOuter := internalUtils.OutermostTransparentExpression(p)
					if pOuter != nil && pOuter.Parent != nil && pOuter.Parent.Kind == ast.KindCallExpression &&
						pOuter.Parent.AsCallExpression().Expression == pOuter {
						bindOuter := internalUtils.OutermostTransparentExpression(pOuter.Parent)
						flags, aliasSym := r.classifyDirectFnExprUse(bindOuter, depth+1)
						return flags | fnSymUsedAsValueEscape, aliasSym
					}
				}
			}
		}
		return fnSymUsedAsValueEscape, nil
	case ast.KindCallExpression:
		if p.AsCallExpression().Expression == outer {
			return 0, nil
		}
		flags := fnSymUsedAsValueEscape
		if r.isConstructorInspectingCallArg(p, outer) {
			flags |= fnSymUsedAsConstructor
		}
		if r.isExpectCallSubjectArg(p, outer) || r.isJestDescribeCall(p) {
			flags |= fnSymUsedAsSyncOnlyCallback
		}
		return flags, nil
	case ast.KindVariableDeclaration:
		vd := p.AsVariableDeclaration()
		if vd != nil && vd.Initializer == outer && vd.Name() != nil {
			if vd.Name().Kind == ast.KindIdentifier {
				if sym := internalUtils.GetVariableDeclarationSymbol(p, r.typeChecker); sym != nil {
					return 0, sym
				}
				return fnSymUsedAsValueEscape, nil
			}
			if vd.Name().Kind == ast.KindObjectBindingPattern {
				if obp := vd.Name().AsBindingPattern(); obp != nil && obp.Elements != nil {
					for _, el := range obp.Elements.Nodes {
						if el == nil || el.Kind != ast.KindBindingElement {
							continue
						}
						be := el.AsBindingElement()
						propName := be.PropertyName
						if propName == nil {
							propName = be.Name()
						}
						if propName != nil {
							if name, ok := internalUtils.GetStaticPropertyName(propName); ok && name == "prototype" {
								return fnSymUsedAsConstructor | fnSymUsedAsValueEscape, nil
							}
						}
					}
				}
			}
		}
		return fnSymUsedAsValueEscape, nil
	case ast.KindBinaryExpression:
		bin := p.AsBinaryExpression()
		if bin != nil && bin.OperatorToken != nil {
			if bin.OperatorToken.Kind == ast.KindInstanceOfKeyword && bin.Right == outer {
				return fnSymUsedAsConstructor | fnSymUsedAsValueEscape, nil
			}
			if bin.OperatorToken.Kind == ast.KindEqualsToken && bin.Right == outer {
				if lhs := internalUtils.SkipAssertionsAndParens(bin.Left); lhs != nil && lhs.Kind == ast.KindIdentifier {
					if sym := r.resolveSymbol(lhs); sym != nil {
						return 0, sym
					}
				}
			}
		}
		return fnSymUsedAsValueEscape, nil
	default:
		if !ast.IsTypeNode(p) && p.Kind != ast.KindTypeQuery {
			return fnSymUsedAsValueEscape, nil
		}
	}
	return 0, nil
}

func (r *AsyncAssertionResolver) functionSymbol(fn *ast.Node) *ast.Symbol {
	if r == nil || fn == nil {
		return nil
	}
	if fn.Kind == ast.KindFunctionDeclaration {
		if sym := fn.Symbol(); sym != nil {
			return sym
		}
		if name := fn.Name(); name != nil && name.Kind == ast.KindIdentifier {
			return r.resolveSymbol(name)
		}
		return nil
	}
	fnOuter := internalUtils.OutermostTransparentExpression(fn)
	if fnOuter == nil || fnOuter.Parent == nil {
		return nil
	}
	switch fnOuter.Parent.Kind {
	case ast.KindVariableDeclaration:
		if fnOuter.Parent.AsVariableDeclaration().Initializer == fnOuter {
			return internalUtils.GetVariableDeclarationSymbol(fnOuter.Parent, r.typeChecker)
		}
	case ast.KindBinaryExpression:
		bin := fnOuter.Parent.AsBinaryExpression()
		if bin != nil && bin.Right == fnOuter && bin.OperatorToken != nil && bin.OperatorToken.Kind == ast.KindEqualsToken {
			if lhs := internalUtils.SkipAssertionsAndParens(bin.Left); lhs != nil && lhs.Kind == ast.KindIdentifier {
				return r.resolveSymbol(lhs)
			}
		}
	}
	return nil
}

// getFnSymUsage computes and caches transitive constructor/instanceof/prototype/
// Reflect.construct and call-argument usage for `startSym` across local
// variable/assignment aliases in O(V + E) time via Tarjan SCC, scanning each
// symbol's reference list at most once per file.
func (r *AsyncAssertionResolver) getFnSymUsage(startSym *ast.Symbol) fnSymUsageFlags {
	if r == nil || r.refs == nil || startSym == nil {
		return 0
	}
	if cached, ok := r.fnSymUsageCache[startSym]; ok {
		return cached
	}
	if r.fnSymUsageCache == nil {
		r.fnSymUsageCache = map[*ast.Symbol]fnSymUsageFlags{}
	}

	index := 0
	indices := map[*ast.Symbol]int{}
	lowLink := map[*ast.Symbol]int{}
	onStack := map[*ast.Symbol]bool{}
	var stack []*ast.Symbol
	directUsage := map[*ast.Symbol]fnSymUsageFlags{}
	directAliases := map[*ast.Symbol][]*ast.Symbol{}

	var dfs func(*ast.Symbol)
	dfs = func(u *ast.Symbol) {
		index++
		indices[u] = index
		lowLink[u] = index
		stack = append(stack, u)
		onStack[u] = true

		var flags fnSymUsageFlags
		var aliases []*ast.Symbol
		var seenAlias map[*ast.Symbol]bool
		for _, decl := range u.Declarations {
			if decl == nil {
				continue
			}
			switch decl.Kind {
			case ast.KindFunctionDeclaration:
				if ast.HasSyntacticModifier(decl, ast.ModifierFlagsExport) {
					flags |= fnSymUsedAsValueEscape
				}
			case ast.KindVariableDeclaration:
				if decl.Parent != nil && decl.Parent.Parent != nil &&
					decl.Parent.Parent.Kind == ast.KindVariableStatement &&
					ast.HasSyntacticModifier(decl.Parent.Parent, ast.ModifierFlagsExport) {
					flags |= fnSymUsedAsValueEscape
				}
			case ast.KindBindingElement:
				if vd := internalUtils.EnclosingVariableDeclarationOfBindingElement(decl); vd != nil &&
					vd.Parent != nil && vd.Parent.Parent != nil &&
					vd.Parent.Parent.Kind == ast.KindVariableStatement &&
					ast.HasSyntacticModifier(vd.Parent.Parent, ast.ModifierFlagsExport) {
					flags |= fnSymUsedAsValueEscape
				}
			}
		}
		for _, ref := range r.refs.References(u) {
			if ref == nil {
				continue
			}
			outer := internalUtils.OutermostTransparentExpression(ref)
			if outer == nil || outer.Parent == nil {
				continue
			}
			refFlags, nextSym := r.classifyDirectFnExprUse(outer, 0)
			flags |= refFlags
			if nextSym != nil && nextSym != u {
				if seenAlias == nil {
					seenAlias = map[*ast.Symbol]bool{}
				}
				if !seenAlias[nextSym] {
					seenAlias[nextSym] = true
					aliases = append(aliases, nextSym)
				}
			}
		}
		directUsage[u] = flags
		directAliases[u] = aliases

		for _, v := range aliases {
			if _, cached := r.fnSymUsageCache[v]; cached {
				continue
			}
			if _, visited := indices[v]; !visited {
				dfs(v)
				if lowLink[v] < lowLink[u] {
					lowLink[u] = lowLink[v]
				}
			} else if onStack[v] && indices[v] < lowLink[u] {
				lowLink[u] = indices[v]
			}
		}

		if lowLink[u] == indices[u] {
			var component []*ast.Symbol
			var combined fnSymUsageFlags
			for len(stack) > 0 {
				top := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[top] = false
				component = append(component, top)
				combined |= directUsage[top]
				if top == u {
					break
				}
			}
			for _, m := range component {
				for _, v := range directAliases[m] {
					if f, ok := r.fnSymUsageCache[v]; ok {
						combined |= f
					}
				}
			}
			for _, m := range component {
				r.fnSymUsageCache[m] = combined
			}
		}
	}

	dfs(startSym)
	return r.fnSymUsageCache[startSym]
}

// countNonThisParams counts all declared parameters excluding TypeScript's
// erased `this` parameter. Counting default and rest parameters too prevents
// unsafe autofixes when TS ES5 output emits `function (done)` for defaulted
// callbacks like `(done = () => {}) => ...`.
func countNonThisParams(fn *ast.Node) int {
	count := 0
	for _, param := range fn.Parameters() {
		if param == nil {
			continue
		}
		if name := param.Name(); name != nil && name.Kind == ast.KindIdentifier && name.AsIdentifier().Text == "this" {
			continue
		}
		count++
	}
	return count
}

func hasParamNamedDone(fn *ast.Node) bool {
	for _, param := range fn.Parameters() {
		if param == nil || param.Name() == nil || param.Name().Kind != ast.KindIdentifier {
			continue
		}
		if param.Name().AsIdentifier().Text == "done" {
			return true
		}
	}
	return false
}

func (r *AsyncAssertionResolver) hasUnreferencedSelfName(fn *ast.Node) bool {
	if fn == nil || fn.Kind != ast.KindFunctionExpression || fn.Name() == nil {
		return true
	}
	if r == nil || r.refs == nil {
		return false
	}
	sym := fn.Symbol()
	return sym != nil && len(r.refs.References(sym)) == 0
}

func (r *AsyncAssertionResolver) isGlobalTestName(name string) bool {
	if r != nil && r.disallowBuiltinToResolveReject {
		return isFrameworkExportedTestName(name)
	}
	return isTestName(name)
}

func (r *AsyncAssertionResolver) isGlobalTestOrHookName(name string) bool {
	return r.isGlobalTestName(name) || isHookName(name)
}

func (r *AsyncAssertionResolver) isVerifiedTestOrHookCallee(expr *ast.Node) bool {
	cur := internalUtils.SkipAssertionsAndParens(expr)
	if cur == nil {
		return false
	}
	sawModifier := false
	for cur != nil {
		switch {
		case cur.Kind == ast.KindIdentifier:
			name := cur.AsIdentifier().Text
			if sawModifier {
				if r.isGlobalTestName(name) && r.isUnshadowedGlobalIdent(cur, name) {
					return true
				}
				return r.isFrameworkExportedIdent(cur, isFrameworkExportedTestName)
			}
			if r.isGlobalTestOrHookName(name) && r.isUnshadowedGlobalIdent(cur, name) {
				return true
			}
			return r.isFrameworkExportedIdent(cur, isFrameworkExportedTestOrHookName)
		case ast.IsAccessExpression(cur):
			prop, ok := r.accessStaticNameThroughAssertions(cur)
			if !ok {
				return false
			}
			obj := internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(cur))
			if (!sawModifier && r.isGlobalTestOrHookName(prop)) || (sawModifier && r.isGlobalTestName(prop)) {
				if r.isGlobalObjectExpr(obj) {
					return true
				}
			}
			if (!sawModifier && isFrameworkExportedTestOrHookName(prop)) || (sawModifier && isFrameworkExportedTestName(prop)) {
				if r.isTestFrameworkNamespaceExpr(obj) {
					return true
				}
			}
			switch prop {
			case "only", "skip", "todo", "concurrent", "sequential", "failing", "fails":
				sawModifier = true
				cur = obj
			default:
				return false
			}
		case cur.Kind == ast.KindCallExpression:
			inner := internalUtils.SkipAssertionsAndParens(cur.AsCallExpression().Expression)
			if inner == nil || !ast.IsAccessExpression(inner) {
				return false
			}
			prop, ok := r.accessStaticNameThroughAssertions(inner)
			if !ok {
				return false
			}
			switch prop {
			case "each", "for", "skipIf", "runIf":
				sawModifier = true
				cur = internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(inner))
			default:
				return false
			}
		case cur.Kind == ast.KindTaggedTemplateExpression:
			tag := internalUtils.SkipAssertionsAndParens(cur.AsTaggedTemplateExpression().Tag)
			if tag == nil || !ast.IsAccessExpression(tag) {
				return false
			}
			prop, ok := r.accessStaticNameThroughAssertions(tag)
			if !ok || (prop != "each" && prop != "for") {
				return false
			}
			sawModifier = true
			cur = internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(tag))
		default:
			return false
		}
	}
	return false
}

func (r *AsyncAssertionResolver) isInlineTestOrHookCallback(fn *ast.Node) bool {
	if fn == nil || (fn.Kind != ast.KindArrowFunction && fn.Kind != ast.KindFunctionExpression) {
		return false
	}
	if !r.hasUnreferencedSelfName(fn) {
		return false
	}
	fnOuter := internalUtils.OutermostTransparentExpression(fn)
	if fnOuter == nil || fnOuter.Parent == nil || fnOuter.Parent.Kind != ast.KindCallExpression {
		return false
	}
	call := fnOuter.Parent.AsCallExpression()
	if call == nil || call.Expression == fnOuter || ast.IsTypeNode(fnOuter) {
		return false
	}
	return r.isVerifiedTestOrHookCallee(call.Expression)
}

func (r *AsyncAssertionResolver) isInlinePromiseChainCallback(fn *ast.Node) bool {
	if fn == nil || (fn.Kind != ast.KindArrowFunction && fn.Kind != ast.KindFunctionExpression) {
		return false
	}
	if !r.hasUnreferencedSelfName(fn) {
		return false
	}
	fnOuter := internalUtils.OutermostTransparentExpression(fn)
	if fnOuter == nil || fnOuter.Parent == nil || fnOuter.Parent.Kind != ast.KindCallExpression {
		return false
	}
	call := fnOuter.Parent.AsCallExpression()
	if call == nil || call.Expression == fnOuter || ast.IsTypeNode(fnOuter) {
		return false
	}
	if _, ok := r.promiseChainMethodName(fnOuter.Parent); !ok {
		return false
	}
	callee := internalUtils.SkipAssertionsAndParens(call.Expression)
	if callee == nil || !ast.IsAccessExpression(callee) {
		return false
	}
	return r.isLikelyAsyncReturnExpr(internalUtils.AccessExpressionObject(callee))
}

func (r *AsyncAssertionResolver) isExpectExtendMethod(fn *ast.Node) bool {
	if fn == nil || fn.Kind != ast.KindMethodDeclaration || fn.Parent == nil || fn.Parent.Kind != ast.KindObjectLiteralExpression {
		return false
	}
	objOuter := internalUtils.OutermostTransparentExpression(fn.Parent)
	if objOuter == nil || objOuter.Parent == nil || objOuter.Parent.Kind != ast.KindCallExpression {
		return false
	}
	call := objOuter.Parent.AsCallExpression()
	if call == nil || call.Arguments == nil || len(call.Arguments.Nodes) == 0 || call.Arguments.Nodes[0] != objOuter {
		return false
	}
	callee := internalUtils.SkipAssertionsAndParens(call.Expression)
	if callee == nil || !ast.IsAccessExpression(callee) {
		return false
	}
	name, ok := r.accessStaticNameThroughAssertions(callee)
	if !ok || name != "extend" {
		return false
	}
	return r.isExpectCalleeExpr(internalUtils.AccessExpressionObject(callee), 0)
}

func (r *AsyncAssertionResolver) isDirectAllowlistedSyncCallbackCached(fn *ast.Node) bool {
	if r != nil && r.syncAllowlistCache != nil {
		if cached, ok := r.syncAllowlistCache[fn]; ok {
			return cached
		}
	}
	allowed := r.isInlineTestOrHookCallback(fn) || r.isInlinePromiseChainCallback(fn) ||
		(r.isExpectExtendMethod(fn) && !r.getSyncFnReturnSummary(fn).hasThrow)
	if r != nil {
		if r.syncAllowlistCache == nil {
			r.syncAllowlistCache = map[*ast.Node]bool{}
		}
		r.syncAllowlistCache[fn] = allowed
	}
	return allowed
}

func isDescribeName(name string) bool {
	switch name {
	case "describe", "fdescribe", "xdescribe":
		return true
	}
	return false
}

// isSyncOnlyCallbackPosition reports whether `fn` (inline, named, aliased, or
// bound) is passed in a position that requires a synchronous function:
//   - `new Promise(executor)` (async executors swallow throws into unhandled rejections)
//   - `expect(fn)` / `expect.soft(fn)` (e.g. `.toThrow(...)`, where async turns throws into rejections)
//   - Jest `describe(...)` / `describe.only(...)` / `describe.each(...)` (Jest requires
//     synchronous suite callbacks)
func (r *AsyncAssertionResolver) isSyncOnlyCallbackPosition(fn *ast.Node) bool {
	if fn == nil || fn.Kind == ast.KindMethodDeclaration {
		return false
	}
	if fn.Kind != ast.KindFunctionDeclaration {
		fnOuter := internalUtils.OutermostTransparentExpression(fn)
		flags, aliasSym := r.classifyDirectFnExprUse(fnOuter, 0)
		if flags&fnSymUsedAsSyncOnlyCallback != 0 {
			return true
		}
		if aliasSym != nil && r.getFnSymUsage(aliasSym)&fnSymUsedAsSyncOnlyCallback != 0 {
			return true
		}
		if fn.Kind == ast.KindFunctionExpression && fn.Name() != nil {
			if selfSym := fn.Symbol(); selfSym != nil && r.getFnSymUsage(selfSym)&fnSymUsedAsSyncOnlyCallback != 0 {
				return true
			}
		}
	}
	if sym := r.functionSymbol(fn); sym != nil && r.getFnSymUsage(sym)&fnSymUsedAsSyncOnlyCallback != 0 {
		return true
	}
	return false
}

func (r *AsyncAssertionResolver) isDoneCallbackFunction(fn *ast.Node) bool {
	if fn == nil || (fn.Kind != ast.KindArrowFunction && fn.Kind != ast.KindFunctionExpression && fn.Kind != ast.KindFunctionDeclaration && fn.Kind != ast.KindMethodDeclaration) {
		return false
	}
	if len(fn.Parameters()) == 0 {
		return false
	}
	if r.isExpectExtendMethod(fn) || r.isInlinePromiseChainCallback(fn) {
		return false
	}
	// In Jest, `test`/`it`/hooks/`test.each` inspect function arity (and TS ES5
	// output emits `function (done)` even for defaulted parameters) to inject a
	// `done` callback that rejects returned Promises. Require zero non-`this`
	// parameters for sync->`async` conversion in Jest.
	if r != nil && !r.disallowBuiltinToResolveReject {
		return countNonThisParams(fn) > 0
	}
	return hasParamNamedDone(fn)
}

func (r *AsyncAssertionResolver) hasConstructibleValueEscape(fn *ast.Node) bool {
	if fn == nil || (fn.Kind != ast.KindFunctionDeclaration && fn.Kind != ast.KindFunctionExpression) {
		return false
	}
	if fn.Kind == ast.KindFunctionDeclaration && ast.HasSyntacticModifier(fn, ast.ModifierFlagsExport) {
		return true
	}
	if fn.Kind == ast.KindFunctionExpression {
		fnOuter := internalUtils.OutermostTransparentExpression(fn)
		flags, aliasSym := r.classifyDirectFnExprUse(fnOuter, 0)
		if flags&fnSymUsedAsValueEscape != 0 {
			return true
		}
		if aliasSym != nil && r.getFnSymUsage(aliasSym)&fnSymUsedAsValueEscape != 0 {
			return true
		}
		if fn.Name() != nil {
			if selfSym := fn.Symbol(); selfSym != nil && r.getFnSymUsage(selfSym)&fnSymUsedAsValueEscape != 0 {
				return true
			}
		}
	}
	if sym := r.functionSymbol(fn); sym != nil && r.getFnSymUsage(sym)&fnSymUsedAsValueEscape != 0 {
		return true
	}
	return false
}

func (r *AsyncAssertionResolver) isConstructedOrExtendedFunction(fn *ast.Node) bool {
	if fn == nil || (fn.Kind != ast.KindFunctionDeclaration && fn.Kind != ast.KindFunctionExpression) {
		return false
	}
	if fn.Kind == ast.KindFunctionExpression {
		fnOuter := internalUtils.OutermostTransparentExpression(fn)
		flags, aliasSym := r.classifyDirectFnExprUse(fnOuter, 0)
		if flags&fnSymUsedAsConstructor != 0 {
			return true
		}
		if aliasSym != nil && r.getFnSymUsage(aliasSym)&fnSymUsedAsConstructor != 0 {
			return true
		}
		if fn.Name() != nil {
			if selfSym := fn.Symbol(); selfSym != nil && r.getFnSymUsage(selfSym)&fnSymUsedAsConstructor != 0 {
				return true
			}
		}
	}
	if sym := r.functionSymbol(fn); sym != nil && r.getFnSymUsage(sym)&fnSymUsedAsConstructor != 0 {
		return true
	}
	return false
}

func isNonVoidNonPromiseType(tc *checker.Checker, node *ast.Node, t *checker.Type) bool {
	if tc == nil || t == nil {
		return false
	}
	const safeFlags = checker.TypeFlagsVoid | checker.TypeFlagsUndefined |
		checker.TypeFlagsAny | checker.TypeFlagsUnknown
	for _, part := range internalUtils.UnionTypeParts(t) {
		if part != nil && part.Flags()&safeFlags == 0 && !internalUtils.IsThenableType(tc, node, part) {
			return true
		}
	}
	return false
}

func isLiteralNonPromiseExpr(node *ast.Node) bool {
	u := internalUtils.SkipAssertionsAndParens(node)
	if u == nil {
		return false
	}
	switch u.Kind {
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral, ast.KindTemplateExpression,
		ast.KindNumericLiteral, ast.KindBigIntLiteral,
		ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword, ast.KindVoidExpression,
		ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression, ast.KindRegularExpressionLiteral,
		ast.KindPrefixUnaryExpression, ast.KindArrowFunction, ast.KindFunctionExpression:
		return true
	}
	return false
}

// isStrictNativePromiseType reports whether every union constituent of `t` is
// the ambient global native `Promise` type (excluding synchronous custom
// thenables, `Promise<T> | undefined`, module-local `interface Promise`,
// cross-file `class Promise`, and Promise subclasses).
func (r *AsyncAssertionResolver) isStrictNativePromiseType(node *ast.Node, t *checker.Type) bool {
	if r == nil || r.typeChecker == nil || t == nil {
		return false
	}
	parts := internalUtils.UnionTypeParts(t)
	if len(parts) == 0 {
		return false
	}
	for _, part := range parts {
		if part == nil {
			return false
		}
		sym := part.Symbol()
		if sym == nil || sym.Name != "Promise" || len(sym.Declarations) == 0 {
			return false
		}
		for _, decl := range sym.Declarations {
			if decl == nil || decl.Kind == ast.KindClassDeclaration {
				return false
			}
			sf := ast.GetSourceFileOfNode(decl)
			if sf == nil || !sf.IsDeclarationFile || ast.IsExternalModule(sf) {
				return false
			}
		}
		if !internalUtils.IsThenableType(r.typeChecker, node, part) {
			return false
		}
	}
	return true
}

func (r *AsyncAssertionResolver) isLikelyAsyncReturnExpr(expr *ast.Node) bool {
	return r.isLikelyAsyncReturnExprDepth(expr, 0)
}

func (r *AsyncAssertionResolver) isLikelyAsyncReturnExprDepth(expr *ast.Node, depth int) bool {
	if depth > 8 {
		return false
	}
	u := internalUtils.SkipAssertionsAndParens(expr)
	if u == nil {
		return true
	}
	if u.Kind == ast.KindAwaitExpression {
		return true
	}
	if u.Kind == ast.KindConditionalExpression {
		cond := u.AsConditionalExpression()
		return cond != nil &&
			r.isLikelyAsyncReturnExprDepth(cond.WhenTrue, depth+1) &&
			r.isLikelyAsyncReturnExprDepth(cond.WhenFalse, depth+1)
	}
	if u.Kind == ast.KindNewExpression {
		return r.isGlobalPromiseObject(u.AsNewExpression().Expression)
	}
	if m, ok := r.promiseMethodName(u); ok && isStandardPromiseStaticMethod(m) {
		return true
	}
	if r != nil && r.typeChecker != nil {
		if t := r.typeChecker.GetTypeAtLocation(u); t != nil {
			if r.isStrictNativePromiseType(u, t) {
				return true
			}
			if isNonVoidNonPromiseType(r.typeChecker, u, t) {
				return false
			}
		}
	}
	if _, ok := r.promiseChainMethodName(u); ok {
		callee := internalUtils.SkipAssertionsAndParens(u.AsCallExpression().Expression)
		if callee != nil && ast.IsAccessExpression(callee) {
			return r.isLikelyAsyncReturnExprDepth(internalUtils.AccessExpressionObject(callee), depth+1)
		}
		return false
	}
	if u.Kind == ast.KindCallExpression {
		// Built-in `expect` assertion promises inherit `Object.prototype.valueOf`,
		// which returns the same promise (`expect.poll(read).toBe(42).valueOf()`),
		// whereas `expect.poll(read).toBe.valueOf()` returns the matcher function
		// and custom Promise subclasses may override `valueOf()`. Only unwrap
		// trailing `.valueOf()` here to test whether the receiver is an async
		// `expect` assertion call.
		for u.Kind == ast.KindCallExpression {
			callee := internalUtils.SkipAssertionsAndParens(u.AsCallExpression().Expression)
			if callee != nil && ast.IsAccessExpression(callee) {
				if outerName, ok := r.accessStaticNameThroughAssertions(callee); ok && outerName == "valueOf" {
					u = internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(callee))
					if u == nil {
						return false
					}
					continue
				}
			}
			break
		}
		if u.Kind != ast.KindCallExpression {
			return false
		}
		if m, ok := r.promiseMethodName(u); ok && isStandardPromiseStaticMethod(m) {
			if m != "resolve" {
				// `Promise.all`/`race`/`allSettled`/`any`/`reject`/`try` always
				// allocate a fresh native Promise whose `.valueOf()` returns itself.
				return true
			}
			// Per ECMAScript `PromiseResolve`, `Promise.resolve(x)` returns `x`
			// unchanged if `x` is already a Promise (whose `.valueOf()` may be
			// spied or overridden), whereas a non-Promise literal allocates a
			// fresh native Promise.
			args := u.AsCallExpression().Arguments
			if args == nil || len(args.Nodes) == 0 || isLiteralNonPromiseExpr(args.Nodes[0]) ||
				r.isUnshadowedGlobalIdent(args.Nodes[0], "undefined") {
				return true
			}
		}
		cur := internalUtils.SkipAssertionsAndParens(u.AsCallExpression().Expression)
		if cur == nil || !ast.IsAccessExpression(cur) {
			return false
		}
		outerName, ok := r.accessStaticNameThroughAssertions(cur)
		if !ok {
			return false
		}
		switch outerName {
		case "bind", "call", "apply", "constructor", "toString", "toLocaleString",
			"hasOwnProperty", "isPrototypeOf", "propertyIsEnumerable",
			"__lookupGetter__", "__lookupSetter__", "__defineGetter__", "__defineSetter__":
			return false
		}
		outerCallee := cur
		allowBuiltinToResolve := r == nil || (!r.disallowBuiltinToResolveReject && !r.fileMayExtendExpect())
		hasExpectRoot := false
		hasExpectAsyncProp := false
		callDepth := 0
		for cur != nil {
			if ast.IsAccessExpression(cur) {
				if name, ok := r.accessStaticNameThroughAssertions(cur); ok {
					switch name {
					case "resolves", "rejects":
						if cur != outerCallee && callDepth == 0 {
							hasExpectAsyncProp = true
						}
					case "poll", "element":
						// `expect.poll(() => x)` returns a synchronous assertion builder;
						// only a direct matcher invoked on it (`expect.poll(() => x).toBe(1)`)
						// returns a Promise.
						if callDepth == 1 {
							hasExpectAsyncProp = true
						}
					case "toResolve", "toReject":
						if allowBuiltinToResolve && callDepth == 0 {
							hasExpectAsyncProp = true
						}
					case "expect":
						if callDepth >= 1 {
							obj := internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(cur))
							if r.isGlobalObjectExpr(obj) || r.isTestFrameworkNamespaceExpr(obj) {
								hasExpectRoot = true
							}
						}
					}
				}
				cur = internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(cur))
				continue
			}
			if cur.Kind == ast.KindCallExpression {
				callDepth++
				cur = internalUtils.SkipAssertionsAndParens(cur.AsCallExpression().Expression)
				continue
			}
			if cur.Kind == ast.KindIdentifier && callDepth >= 1 &&
				(r.isUnshadowedGlobalIdent(cur, "expect") || r.isFrameworkExpectImport(cur)) {
				hasExpectRoot = true
			}
			break
		}
		if hasExpectRoot && hasExpectAsyncProp {
			return true
		}
	}
	return false
}

func (r *AsyncAssertionResolver) hasNonPromiseSyncReturnType(fn *ast.Node) bool {
	if fn == nil {
		return false
	}
	// Check explicit typed variable annotation: `const cb: () => number = () => { ... }`.
	fnOuter := internalUtils.OutermostTransparentExpression(fn)
	if fnOuter != nil && fnOuter.Parent != nil && fnOuter.Parent.Kind == ast.KindVariableDeclaration &&
		fnOuter.Parent.AsVariableDeclaration().Initializer == fnOuter {
		if vdType := fnOuter.Parent.AsVariableDeclaration().Type; vdType != nil && vdType.Kind == ast.KindFunctionType {
			if hasNonPromiseReturnTypeAnnotation(vdType) {
				return true
			}
		}
	}
	// Check inferred or contextual return type when TypeChecker is available.
	if r != nil && r.typeChecker != nil {
		if fnType := r.typeChecker.GetTypeAtLocation(fn); fnType != nil {
			for _, sig := range internalUtils.GetCallSignatures(r.typeChecker, fnType) {
				retType := checker.Checker_getReturnTypeOfSignature(r.typeChecker, sig)
				if isNonVoidNonPromiseType(r.typeChecker, fn, retType) {
					return true
				}
			}
		}
	}
	return false
}

func (r *AsyncAssertionResolver) getSyncFnReturnSummary(fn *ast.Node) syncFnReturnSummary {
	if fn == nil {
		return syncFnReturnSummary{}
	}
	if r != nil && r.syncFnReturnCache != nil {
		if cached, ok := r.syncFnReturnCache[fn]; ok {
			return cached
		}
	}
	var summary syncFnReturnSummary
	body := fn.Body()
	if body != nil && body.Kind == ast.KindBlock {
		var visit func(*ast.Node)
		visit = func(node *ast.Node) {
			if node == nil || ast.IsTypeNode(node) {
				return
			}
			if node != body && (testFramework.IsFunction(node) || node.Kind == ast.KindClassStaticBlockDeclaration) {
				return
			}
			switch node.Kind {
			case ast.KindThrowStatement:
				summary.hasThrow = true
			case ast.KindReturnStatement:
				ret := node.AsReturnStatement()
				if ret == nil || ret.Expression == nil {
					return
				}
				if !r.isLikelyAsyncReturnExpr(ret.Expression) {
					summary.unrelatedCount++
					if summary.unrelatedCount == 1 {
						summary.unrelatedOnly = ret.Expression
					}
				}
				return
			}
			node.ForEachChild(func(child *ast.Node) bool {
				visit(child)
				return false
			})
		}
		visit(body)
	}
	if r != nil {
		if r.syncFnReturnCache == nil {
			r.syncFnReturnCache = map[*ast.Node]syncFnReturnSummary{}
		}
		r.syncFnReturnCache[fn] = summary
	}
	return summary
}

// hasUnrelatedSyncReturn reports whether a synchronous function returns a
// non-async value other than `reportNode` itself (e.g. `return 1` or
// `return Promise.withResolvers()`), which adding `async` would wrap in a Promise.
func (r *AsyncAssertionResolver) hasUnrelatedSyncReturn(fn *ast.Node, reportNode *ast.Node) bool {
	summary := r.getSyncFnReturnSummary(fn)
	return summary.unrelatedCount > 1 ||
		(summary.unrelatedCount == 1 && internalUtils.SkipAssertionsAndParens(summary.unrelatedOnly) != internalUtils.SkipAssertionsAndParens(reportNode))
}

// isSingleReturnOfReportNode reports whether `fn` is a non-escaping wrapper
// whose entire body is returning `reportNode` itself (e.g. `alwaysAwait: true`
// rewriting `function inner() { return expect(p).resolves.toBe(1); }`).
// Multi-statement standalone sync helpers are intentionally excluded because
// inserting `await` before a separate `return` expression suspends subsequent
// synchronous side effects (`new Promise` executors, helper calls) and turns
// synchronous throws or cached-Promise identity into async wrapper behavior.
func (r *AsyncAssertionResolver) isSingleReturnOfReportNode(fn *ast.Node, reportNode *ast.Node) bool {
	if fn == nil || fn.Kind == ast.KindMethodDeclaration || reportNode == nil {
		return false
	}
	if r.hasConstructibleValueEscape(fn) {
		return false
	}
	body := fn.Body()
	if body == nil {
		return false
	}
	want := internalUtils.SkipAssertionsAndParens(reportNode)
	if body.Kind != ast.KindBlock {
		return internalUtils.SkipAssertionsAndParens(body) == want
	}
	stmts := body.AsBlock().Statements
	if stmts == nil || len(stmts.Nodes) != 1 {
		return false
	}
	ret := stmts.Nodes[0]
	if ret == nil || ret.Kind != ast.KindReturnStatement || ret.AsReturnStatement().Expression == nil {
		return false
	}
	return internalUtils.SkipAssertionsAndParens(ret.AsReturnStatement().Expression) == want
}

func (r *AsyncAssertionResolver) isFunctionSafelyAsyncFixable(fn *ast.Node) bool {
	if ast.HasSyntacticModifier(fn, ast.ModifierFlagsAsync) {
		return true
	}
	if functionAsteriskToken(fn) != nil {
		return false
	}
	if hasExplicitNonPromiseReturnType(fn) {
		return false
	}
	if fn.Kind == ast.KindFunctionDeclaration && !isValidAsyncFunctionDeclarationParent(fn.Parent) {
		return false
	}
	if fn.Kind == ast.KindMethodDeclaration && !r.isExpectExtendMethod(fn) {
		return false
	}
	if r.isConstructedOrExtendedFunction(fn) {
		return false
	}
	if r.isSyncOnlyCallbackPosition(fn) {
		return false
	}
	if r.isDoneCallbackFunction(fn) {
		return false
	}
	if r.hasNonPromiseSyncReturnType(fn) {
		return false
	}
	if containsIdentifierNamedAwait(fn) {
		return false
	}
	return true
}

func isValidAsyncFunctionDeclarationParent(parent *ast.Node) bool {
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindSourceFile, ast.KindBlock, ast.KindModuleBlock, ast.KindCaseClause, ast.KindDefaultClause:
		return true
	default:
		return false
	}
}

func containsIdentifierNamedAwait(fn *ast.Node) bool {
	if fn.Kind == ast.KindFunctionExpression || fn.Kind == ast.KindFunctionDeclaration {
		if n := fn.Name(); n != nil && n.Kind == ast.KindIdentifier && n.AsIdentifier().Text == "await" {
			return true
		}
	}
	found := false
	var visit func(*ast.Node)
	visit = func(node *ast.Node) {
		if node == nil || found {
			return
		}
		if node != fn {
			switch node.Kind {
			case ast.KindFunctionDeclaration:
				if n := node.Name(); n != nil && n.Kind == ast.KindIdentifier && n.AsIdentifier().Text == "await" {
					found = true
				}
				return
			case ast.KindFunctionExpression:
				return
			case ast.KindArrowFunction:
				// ArrowParameters inherit [+Await] from the enclosing function,
				// so `(x = await) => x` becomes a syntax error if the outer
				// function becomes `async`.
				for _, param := range node.Parameters() {
					visit(param)
				}
				return
			case ast.KindMethodDeclaration, ast.KindConstructor, ast.KindGetAccessor, ast.KindSetAccessor:
				if mods := node.Modifiers(); mods != nil {
					for _, mod := range mods.Nodes {
						if mod != nil && mod.Kind == ast.KindDecorator {
							visit(mod)
						}
					}
				}
				if name := node.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
					visit(name)
				}
				return
			case ast.KindTypeReference, ast.KindInterfaceDeclaration, ast.KindTypeAliasDeclaration:
				return
			}
		}
		if node.Kind == ast.KindIdentifier && node.AsIdentifier().Text == "await" {
			parent := node.Parent
			if parent != nil {
				switch parent.Kind {
				case ast.KindPropertyAccessExpression:
					if parent.AsPropertyAccessExpression().Name() == node {
						return
					}
				case ast.KindPropertyAssignment, ast.KindMethodDeclaration, ast.KindPropertyDeclaration,
					ast.KindGetAccessor, ast.KindSetAccessor:
					if parent.Name() == node {
						return
					}
				case ast.KindBindingElement:
					if parent.AsBindingElement().PropertyName == node {
						return
					}
				}
			}
			found = true
			return
		}
		node.ForEachChild(func(child *ast.Node) bool {
			visit(child)
			return found
		})
	}
	for _, param := range fn.Parameters() {
		visit(param)
	}
	visit(fn.Body())
	return found
}

func hasNonPromiseReturnTypeAnnotation(fn *ast.Node) bool {
	if fn == nil {
		return false
	}
	retType := fn.Type()
	if retType == nil {
		return false
	}
	if retType.Kind == ast.KindTypeReference {
		ref := retType.AsTypeReferenceNode()
		if ref != nil && ref.TypeName != nil {
			if ref.TypeName.Kind == ast.KindIdentifier && ref.TypeName.AsIdentifier().Text == "Promise" {
				return false
			}
			if ref.TypeName.Kind == ast.KindQualifiedName {
				qn := ref.TypeName.AsQualifiedName()
				if qn != nil && qn.Left != nil && qn.Left.Kind == ast.KindIdentifier &&
					qn.Left.AsIdentifier().Text == "globalThis" &&
					qn.Right != nil && qn.Right.Text() == "Promise" {
					return false
				}
			}
		}
	}
	return true
}

func hasExplicitNonPromiseReturnType(fn *ast.Node) bool {
	if hasNonPromiseReturnTypeAnnotation(fn) {
		return true
	}
	// Check overload signatures on the same symbol so adding `async` never
	// breaks `function f(x: number): void; function f(x: number) { ... }`.
	if sym := fn.Symbol(); sym != nil && len(sym.Declarations) > 1 {
		for _, decl := range sym.Declarations {
			if decl != nil && decl != fn && hasNonPromiseReturnTypeAnnotation(decl) {
				return true
			}
		}
	}
	return false
}

func needsLeadingSpace(text string, pos int) bool {
	if pos <= 0 || pos > len(text) {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(text[:pos])
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '$'
}

// AsyncInsertFix marks the function containing an async assertion as async.
func AsyncInsertFix(sourceFile *ast.SourceFile, fn *ast.Node) rule.RuleFix {
	text := sourceFile.Text()
	var pos int
	switch fn.Kind {
	case ast.KindFunctionDeclaration:
		pos = internalUtils.FindFunctionKeywordPos(sourceFile, fn)
	case ast.KindMethodDeclaration:
		if asterisk := functionAsteriskToken(fn); asterisk != nil {
			pos = scanner.SkipTrivia(text, asterisk.Pos())
		} else if fn.Name() != nil {
			pos = scanner.SkipTrivia(text, fn.Name().Pos())
		} else {
			pos = internalUtils.GetFunctionHeadLoc(sourceFile, fn).Pos()
		}
	default:
		pos = internalUtils.TrimNodeTextRange(sourceFile, fn).Pos()
	}
	insertion := "async "
	if needsLeadingSpace(text, pos) {
		insertion = " async "
	}
	return rule.RuleFixReplaceRange(core.NewTextRange(pos, pos), insertion)
}

func (r *AsyncAssertionResolver) fileMayExtendExpect() bool {
	if r == nil || r.sourceFile == nil {
		return false
	}
	if r.checkedFileExtend {
		return r.fileHasExtend
	}
	r.checkedFileExtend = true
	found := false
	isExtendOrEquality := func(s string) bool {
		return s == "extend" || s == "addEqualityTesters"
	}
	ev := r.staticStringEvaluator()
	var visit func(*ast.Node)
	visit = func(node *ast.Node) {
		if node == nil || found || ast.IsTypeNode(node) {
			return
		}
		switch node.Kind {
		case ast.KindIdentifier:
			if isExtendOrEquality(node.AsIdentifier().Text) {
				found = true
				return
			}
		case ast.KindStringLiteral:
			if isExtendOrEquality(node.AsStringLiteral().Text) {
				found = true
				return
			}
		case ast.KindNoSubstitutionTemplateLiteral:
			if isExtendOrEquality(node.Text()) {
				found = true
				return
			}
		case ast.KindElementAccessExpression:
			if arg := node.AsElementAccessExpression().ArgumentExpression; arg != nil && ev != nil {
				if folded, ok := ev.EvalToString(arg); ok && isExtendOrEquality(folded) {
					found = true
					return
				}
			}
		case ast.KindComputedPropertyName:
			if expr := node.AsComputedPropertyName().Expression; expr != nil && ev != nil {
				if folded, ok := ev.EvalToString(expr); ok && isExtendOrEquality(folded) {
					found = true
					return
				}
			}
		}
		node.ForEachChild(func(child *ast.Node) bool {
			visit(child)
			return found
		})
	}
	visit(r.sourceFile.AsNode())
	r.fileHasExtend = found
	return found
}

func (r *AsyncAssertionResolver) isPurePrimitiveLiteral(node *ast.Node) bool {
	node = internalUtils.SkipAssertionsAndParens(node)
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindNumericLiteral, ast.KindBigIntLiteral,
		ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword, ast.KindUndefinedKeyword:
		return true
	case ast.KindIdentifier:
		return node.AsIdentifier().Text == "undefined" && !r.isLocallyShadowed(node, "undefined")
	}
	return false
}

func (r *AsyncAssertionResolver) isPurePromiseLiteralArg(arg *ast.Node, depth int) bool {
	if depth > 3 {
		return false
	}
	u := internalUtils.SkipAssertionsAndParens(arg)
	if u == nil || u.Kind != ast.KindCallExpression {
		return false
	}
	if m, ok := r.promiseMethodName(u); !ok || (m != "resolve" && m != "reject") {
		return false
	}
	if args := u.AsCallExpression().Arguments; args != nil {
		for _, a := range args.Nodes {
			if !r.isPurePrimitiveLiteral(a) && !r.isPurePromiseLiteralArg(a, depth+1) {
				return false
			}
		}
	}
	return true
}

func isPureBuiltinAsyncMatcherName(name string) bool {
	switch name {
	case "toBe", "toEqual", "toStrictEqual",
		"toBeDefined", "toBeUndefined", "toBeNull",
		"toBeTruthy", "toBeFalsy", "toBeNaN",
		"toBeCloseTo", "toBeGreaterThan", "toBeGreaterThanOrEqual",
		"toBeLessThan", "toBeLessThanOrEqual",
		"toContain", "toContainEqual", "toHaveLength", "toMatch",
		"toMatchObject", "toHaveProperty", "toBeInstanceOf",
		"toHaveBeenCalled", "toHaveBeenCalledTimes", "toHaveBeenCalledWith",
		"toHaveBeenLastCalledWith", "toHaveBeenNthCalledWith",
		"toHaveReturned", "toHaveReturnedTimes", "toHaveReturnedWith",
		"toHaveLastReturnedWith", "toHaveNthReturnedWith":
		return true
	}
	return false
}

func (r *AsyncAssertionResolver) isFrameworkExpectImport(ident *ast.Node) bool {
	return r.isFrameworkExportedIdent(ident, func(name string) bool { return name == "expect" })
}

// isPureFollowingArrayExpect reports whether an array element evaluated after
// an async assertion is a trivially pure built-in literal `expect(Promise.resolve/reject(<primitive>))`
// assertion (or, for Jest's standalone unread single-statement `const assertions = [...]`
// upstream fixtures, zero-arg `toResolve()`/`toReject()`). This keeps autofix
// safe without trying to prove arbitrary sibling expressions side-effect-free.
func (r *AsyncAssertionResolver) isPureFollowingArrayExpect(elem *ast.Node, allowStandaloneBare bool) bool {
	if r.fileMayExtendExpect() {
		return false
	}
	u := internalUtils.SkipAssertionsAndParens(elem)
	if u == nil || u.Kind != ast.KindCallExpression {
		return false
	}
	args := u.AsCallExpression().Arguments
	if args != nil {
		for _, a := range args.Nodes {
			if !r.isPurePrimitiveLiteral(a) {
				return false
			}
		}
	}
	outerCallee := internalUtils.SkipAssertionsAndParens(u.AsCallExpression().Expression)
	if outerCallee == nil || !ast.IsAccessExpression(outerCallee) {
		return false
	}
	matcherName, hasMatcher := r.accessStaticNameThroughAssertions(outerCallee)
	if !hasMatcher {
		return false
	}
	isBareAsync := (matcherName == "toResolve" || matcherName == "toReject") && (args == nil || len(args.Nodes) == 0)
	hasAsyncModifier := false
	cur := outerCallee
	for cur != nil {
		if ast.IsAccessExpression(cur) {
			if cur.Kind == ast.KindElementAccessExpression && !r.isPurePrimitiveLiteral(cur.AsElementAccessExpression().ArgumentExpression) {
				return false
			}
			if cur != outerCallee {
				modName, ok := r.accessStaticNameThroughAssertions(cur)
				if !ok {
					return false
				}
				switch modName {
				case "resolves", "rejects":
					hasAsyncModifier = true
				case "not":
				default:
					return false
				}
			}
			cur = internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(cur))
			continue
		}
		if cur.Kind == ast.KindCallExpression {
			headCallee := internalUtils.SkipAssertionsAndParens(cur.AsCallExpression().Expression)
			if headCallee == nil || headCallee.Kind != ast.KindIdentifier || headCallee.AsIdentifier().Text != "expect" {
				return false
			}
			if r.isLocallyShadowed(headCallee, "expect") && !r.isFrameworkExpectImport(headCallee) {
				return false
			}
			headArgs := cur.AsCallExpression().Arguments
			if headArgs == nil || len(headArgs.Nodes) != 1 || !r.isPurePromiseLiteralArg(headArgs.Nodes[0], 0) {
				return false
			}
			if hasAsyncModifier && isPureBuiltinAsyncMatcherName(matcherName) {
				return true
			}
			return allowStandaloneBare && isBareAsync
		}
		return false
	}
	return false
}

func (r *AsyncAssertionResolver) isStandaloneUnreadSingleStmtArray(arr *ast.Node) bool {
	if r == nil || r.disallowBuiltinToResolveReject || arr == nil || arr.Kind != ast.KindArrayLiteralExpression {
		return false
	}
	outerArr := internalUtils.OutermostTransparentExpression(arr)
	vd := outerArr.Parent
	if vd == nil || vd.Kind != ast.KindVariableDeclaration || vd.AsVariableDeclaration().Initializer != outerArr {
		return false
	}
	name := vd.Name()
	if name == nil || name.Kind != ast.KindIdentifier || r.isBindingReadOrExported(vd, name) {
		return false
	}
	declList := vd.Parent
	if declList == nil || declList.Kind != ast.KindVariableDeclarationList ||
		ast.IsVarUsing(declList) || ast.IsVarAwaitUsing(declList) ||
		declList.AsVariableDeclarationList().Declarations == nil ||
		len(declList.AsVariableDeclarationList().Declarations.Nodes) != 1 ||
		declList.Parent == nil || declList.Parent.Kind != ast.KindVariableStatement {
		return false
	}
	varStmt := declList.Parent
	block := varStmt.Parent
	return block != nil && block.Kind == ast.KindBlock &&
		block.Parent != nil && testFramework.IsFunction(block.Parent) &&
		block.AsBlock().Statements != nil && len(block.AsBlock().Statements.Nodes) == 1 &&
		block.AsBlock().Statements.Nodes[0] == varStmt
}

func (r *AsyncAssertionResolver) getArrayPureSuffixInfo(arr *ast.Node) *arrayPureSuffixInfo {
	if r != nil && r.arrayPureSuffixCache != nil {
		if cached, ok := r.arrayPureSuffixCache[arr]; ok {
			return cached
		}
	}
	elems := arr.AsArrayLiteralExpression().Elements.Nodes
	allowStandaloneBare := r.isStandaloneUnreadSingleStmtArray(arr)
	elemIndex := make(map[*ast.Node]int, len(elems))
	for i, el := range elems {
		elemIndex[el] = i
	}
	minPureIdx := len(elems)
	for j := len(elems) - 1; j >= 0; j-- {
		if !r.isPureFollowingArrayExpect(elems[j], allowStandaloneBare) {
			break
		}
		minPureIdx = j
	}
	info := &arrayPureSuffixInfo{
		elemIndex:           elemIndex,
		minPureIdx:          minPureIdx,
		allowStandaloneBare: allowStandaloneBare,
	}
	if r != nil {
		if r.arrayPureSuffixCache == nil {
			r.arrayPureSuffixCache = map[*ast.Node]*arrayPureSuffixInfo{}
		}
		r.arrayPureSuffixCache[arr] = info
	}
	return info
}

func isVarShadowedByEnclosingCatch(vd *ast.Node, name string) bool {
	if vd == nil || vd.Parent == nil || vd.Parent.Flags&ast.NodeFlagsBlockScoped != 0 {
		return false
	}
	for cur := vd.Parent; cur != nil; cur = cur.Parent {
		if testFramework.IsFunction(cur) || cur.Kind == ast.KindClassStaticBlockDeclaration {
			return false
		}
		if cur.Kind == ast.KindCatchClause {
			cc := cur.AsCatchClause()
			if cc != nil && cc.VariableDeclaration != nil {
				matched := false
				internalUtils.CollectBindingNames(cc.VariableDeclaration.Name(), func(_ *ast.Node, n string) {
					if n == name {
						matched = true
					}
				})
				if matched {
					return true
				}
			}
		}
	}
	return false
}

func (r *AsyncAssertionResolver) isBindingReadOrExported(vd *ast.Node, ident *ast.Node) bool {
	if vd == nil || ident == nil || ident.Kind != ast.KindIdentifier {
		return true
	}
	if vd.Parent != nil && vd.Parent.Parent != nil && vd.Parent.Parent.Kind == ast.KindVariableStatement &&
		ast.HasSyntacticModifier(vd.Parent.Parent, ast.ModifierFlagsExport) {
		return true
	}
	name := ident.AsIdentifier().Text
	// Annex B `catch (e) { var e = ...; e.then(...) }`: references inside the
	// catch block resolve to the catch binding rather than the hoisted `var`.
	if isVarShadowedByEnclosingCatch(vd, name) {
		return true
	}
	if r != nil && r.refs != nil {
		if sym := internalUtils.GetVariableDeclarationSymbol(vd, r.typeChecker); sym != nil {
			for _, ref := range r.refs.References(sym) {
				if ref != nil && ref != ident {
					return true
				}
			}
			return false
		}
	}
	// Fallback when RefStore is unavailable: scan the enclosing scope for any
	// other identifier with the same name (including `typeof name` type queries).
	scope := ast.GetContainingFunction(vd)
	if scope == nil {
		if r != nil && r.sourceFile != nil {
			scope = r.sourceFile.AsNode()
		} else {
			return true
		}
	}
	read := false
	var visit func(*ast.Node)
	visit = func(n *ast.Node) {
		if n == nil || read {
			return
		}
		if ast.IsTypeNode(n) && n.Kind != ast.KindTypeQuery {
			return
		}
		if n.Kind == ast.KindIdentifier && n != ident && n.AsIdentifier().Text == name {
			if n.Parent != nil && n.Parent.Kind == ast.KindPropertyAccessExpression && n.Parent.AsPropertyAccessExpression().Name() == n {
				return
			}
			read = true
			return
		}
		n.ForEachChild(func(child *ast.Node) bool {
			visit(child)
			return read
		})
	}
	visit(scope)
	return read
}

func isInsideTryWithCatchOrAbruptFinally(node *ast.Node) bool {
	for current := node; current != nil; current = current.Parent {
		if testFramework.IsFunction(current) || current.Kind == ast.KindClassStaticBlockDeclaration {
			return false
		}
		if current.Parent != nil && current.Parent.Kind == ast.KindTryStatement {
			tryStmt := current.Parent.AsTryStatement()
			if tryStmt == nil {
				continue
			}
			if tryStmt.TryBlock == current {
				if tryStmt.CatchClause != nil {
					return true
				}
				if tryStmt.FinallyBlock != nil && statementMayExitEarly(tryStmt.FinallyBlock) {
					return true
				}
			} else if tryStmt.CatchClause == current {
				if tryStmt.FinallyBlock != nil && statementMayExitEarly(tryStmt.FinallyBlock) {
					return true
				}
			}
		}
	}
	return false
}

func (r *AsyncAssertionResolver) isGlobalPromiseMemberChainCall(call *ast.Node) bool {
	if call == nil || call.Kind != ast.KindCallExpression {
		return false
	}
	cur := internalUtils.SkipAssertionsAndParens(call.AsCallExpression().Expression)
	depth := 0
	for cur != nil && ast.IsAccessExpression(cur) && depth < 4 {
		seg, ok := r.accessStaticNameThroughAssertions(cur)
		if !ok || isNonCombinatorPromiseMethod(seg) {
			return false
		}
		cur = internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(cur))
		depth++
		if r.isGlobalPromiseObject(cur) {
			return true
		}
	}
	return false
}

func (r *AsyncAssertionResolver) isLocallyDeclaredCallee(call *ast.Node) bool {
	if call == nil || call.Kind != ast.KindCallExpression {
		return true
	}
	callee := internalUtils.SkipAssertionsAndParens(call.AsCallExpression().Expression)
	if callee == nil || callee.Kind != ast.KindIdentifier {
		return true
	}
	// Any resolved symbol (including ambient `declare function wrap(...)` or
	// local/imported helpers) may enforce Promise parameter types or invoke
	// `.then()` on its argument; only allow completely undeclared identifiers
	// (such as `foo(...)` in upstream Jest fixtures).
	if r.resolveSymbol(callee) != nil {
		return true
	}
	return internalUtils.IsShadowed(callee, callee.AsIdentifier().Text)
}

func isSingleElementArrayLiteral(node *ast.Node) bool {
	u := internalUtils.SkipAssertionsAndParens(node)
	return u != nil && u.Kind == ast.KindArrayLiteralExpression &&
		u.AsArrayLiteralExpression().Elements != nil &&
		len(u.AsArrayLiteralExpression().Elements.Nodes) == 1
}

func isArrayLiteralExpr(node *ast.Node) bool {
	u := internalUtils.SkipAssertionsAndParens(node)
	return u != nil && u.Kind == ast.KindArrayLiteralExpression
}

func (r *AsyncAssertionResolver) isInsideGlobalPromiseCombinatorArray(call *ast.Node) bool {
	callOuter := internalUtils.OutermostTransparentExpression(call)
	if callOuter == nil || callOuter.Parent == nil || callOuter.Parent.Kind != ast.KindArrayLiteralExpression {
		return false
	}
	arr := callOuter.Parent
	if arr.AsArrayLiteralExpression().Elements == nil || len(arr.AsArrayLiteralExpression().Elements.Nodes) != 1 {
		return false
	}
	arrOuter := internalUtils.OutermostTransparentExpression(arr)
	if arrOuter == nil || arrOuter.Parent == nil || !isDirectFirstCallArg(arrOuter.Parent, arrOuter) {
		return false
	}
	args := arrOuter.Parent.AsCallExpression().Arguments
	if args == nil || len(args.Nodes) != 1 {
		return false
	}
	m, ok := r.promiseMethodName(arrOuter.Parent)
	return ok && (m == "all" || m == "allSettled" || m == "race" || m == "any")
}

// CanSafelyAwaitFix reports whether inserting `await` at node preserves the
// test's control flow, syntax validity, and sibling evaluation order.
//
// Rather than attempting to prove arbitrary sibling expressions side-effect-free,
// autofix is restricted to structurally safe positions (direct statements,
// direct returns, conditional branches, unread sole/last non-using variable
// declarations, and final array elements — plus pure literal built-in async
// expect arrays and global Promise combinators for upstream compatibility). All
// other positions still report the diagnostic without emitting an autofix.
func (r *AsyncAssertionResolver) CanSafelyAwaitFix(node *ast.Node) bool {
	if node == nil {
		return false
	}
	outer := internalUtils.OutermostTransparentExpression(node)
	if outer == nil || outer.Parent == nil {
		return false
	}
	if isInsideTryWithCatchOrAbruptFinally(outer) {
		return false
	}
	// An unhandled `Promise.reject(...)` is only safe to await directly as a
	// standalone statement or return value.
	if u := internalUtils.SkipAssertionsAndParens(outer); u != nil {
		if m, ok := r.promiseMethodName(u); ok && m == "reject" {
			return (outer.Parent.Kind == ast.KindExpressionStatement && outer.Parent.AsExpressionStatement().Expression == outer) ||
				(outer.Parent.Kind == ast.KindReturnStatement && outer.Parent.AsReturnStatement().Expression == outer)
		}
	}
	return r.isSafeAwaitPosition(outer, outer, false)
}

func (r *AsyncAssertionResolver) isSafeAwaitPosition(reportOuter *ast.Node, cur *ast.Node, wrappedValue bool) bool {
	if cur == nil || cur.Parent == nil {
		return false
	}
	parent := cur.Parent
	switch parent.Kind {
	case ast.KindExpressionStatement:
		return parent.AsExpressionStatement().Expression == cur
	case ast.KindReturnStatement:
		return !wrappedValue && parent.AsReturnStatement().Expression == cur
	case ast.KindAwaitExpression:
		return parent.AsAwaitExpression().Expression == cur &&
			r.isSafeAwaitPosition(reportOuter, internalUtils.OutermostTransparentExpression(parent), wrappedValue)
	case ast.KindConditionalExpression:
		cond := parent.AsConditionalExpression()
		if cond == nil || (cond.WhenTrue != cur && cond.WhenFalse != cur) {
			return false
		}
		return r.isSafeAwaitPosition(reportOuter, internalUtils.OutermostTransparentExpression(parent), wrappedValue)
	case ast.KindVariableDeclaration:
		vd := parent.AsVariableDeclaration()
		if vd == nil || vd.Initializer != cur || vd.Type != nil {
			return false
		}
		name := vd.Name()
		if name == nil || name.Kind != ast.KindIdentifier || r.isBindingReadOrExported(parent, name) {
			return false
		}
		declList := parent.Parent
		if declList == nil || declList.Kind != ast.KindVariableDeclarationList ||
			ast.IsVarUsing(declList) || ast.IsVarAwaitUsing(declList) ||
			declList.AsVariableDeclarationList().Declarations == nil {
			return false
		}
		decls := declList.AsVariableDeclarationList().Declarations.Nodes
		if len(decls) == 0 || decls[len(decls)-1] != parent {
			return false
		}
		return declList.Parent != nil && declList.Parent.Kind == ast.KindVariableStatement
	case ast.KindCallExpression:
		args := parent.AsCallExpression().Arguments
		if args == nil || len(args.Nodes) != 1 || args.Nodes[0] != cur {
			return false
		}
		// Inserting `await` inside a call argument delays invoking the callee
		// and changes the argument value from a Promise to undefined. Restrict
		// to single-argument global `Promise.resolve([...])`, single-element
		// pure literal `Promise.<combinator>([foo(...)])`, and upstream Jest's
		// `Promise.all.x([...])` literal-expect arrays.
		if m, isPromise := r.promiseMethodName(parent); isPromise {
			switch m {
			case "resolve":
				if !isArrayLiteralExpr(cur) {
					return false
				}
				return r.isSafeAwaitPosition(reportOuter, internalUtils.OutermostTransparentExpression(parent), true)
			case "all", "allSettled", "race", "any":
				if !isSingleElementArrayLiteral(cur) || !r.isPureFollowingArrayExpect(reportOuter, false) {
					return false
				}
				return r.isSafeAwaitPosition(reportOuter, internalUtils.OutermostTransparentExpression(parent), true)
			default:
				if isNonCombinatorPromiseMethod(m) || !isArrayLiteralExpr(cur) || !r.isPureFollowingArrayExpect(reportOuter, false) {
					return false
				}
				return r.isSafeAwaitPosition(reportOuter, internalUtils.OutermostTransparentExpression(parent), true)
			}
		}
		if !r.isPureFollowingArrayExpect(reportOuter, false) {
			return false
		}
		if r.isGlobalPromiseMemberChainCall(parent) && isArrayLiteralExpr(cur) {
			return r.isSafeAwaitPosition(reportOuter, internalUtils.OutermostTransparentExpression(parent), true)
		}
		if cur == reportOuter && !r.isLocallyDeclaredCallee(parent) && r.isInsideGlobalPromiseCombinatorArray(parent) {
			return r.isSafeAwaitPosition(reportOuter, internalUtils.OutermostTransparentExpression(parent), true)
		}
		return false
	case ast.KindArrayLiteralExpression:
		arr := parent.AsArrayLiteralExpression()
		if arr == nil || arr.Elements == nil {
			return false
		}
		info := r.getArrayPureSuffixInfo(parent)
		idx, ok := info.elemIndex[cur]
		if !ok {
			return false
		}
		if idx < len(arr.Elements.Nodes)-1 {
			if cur == reportOuter {
				if idx < info.minPureIdx {
					return false
				}
			} else if idx+1 < info.minPureIdx || !r.isPureFollowingArrayExpect(reportOuter, info.allowStandaloneBare) {
				return false
			}
		}
		return r.isSafeAwaitPosition(reportOuter, internalUtils.OutermostTransparentExpression(parent), true)
	default:
		return false
	}
}

func isTerminalFunctionReturn(ret *ast.Node) bool {
	if ret == nil || ret.Kind != ast.KindReturnStatement || ret.Parent == nil || ret.Parent.Kind != ast.KindBlock {
		return false
	}
	block := ret.Parent
	if block.Parent == nil || !testFramework.IsFunction(block.Parent) {
		return false
	}
	stmts := block.AsBlock().Statements
	return stmts != nil && len(stmts.Nodes) > 0 && stmts.Nodes[len(stmts.Nodes)-1] == ret
}

func (r *AsyncAssertionResolver) isSafeTerminalReturnStrip(ret *ast.Node, expr *ast.Node) bool {
	if !isTerminalFunctionReturn(ret) {
		return false
	}
	fn := ret.Parent.Parent
	if fn == nil || fn.Type() != nil {
		return false
	}
	if fn.Kind != ast.KindArrowFunction && fn.Kind != ast.KindFunctionExpression {
		return false
	}
	fnOuter := internalUtils.OutermostTransparentExpression(fn)
	if fnOuter == nil || fnOuter.Parent == nil ||
		fnOuter.Parent.Kind != ast.KindCallExpression ||
		fnOuter.Parent.AsCallExpression().Expression == fnOuter {
		return false
	}
	// Preserve explicit type assertions on returned expressions (`return expect(...) as Promise<T>`)
	// so stripping `return` cannot alter the callback's inferred return type.
	for cur := expr; cur != nil; {
		if cur.Kind == ast.KindParenthesizedExpression {
			cur = cur.AsParenthesizedExpression().Expression
			continue
		}
		if cur.Kind == ast.KindAsExpression || cur.Kind == ast.KindTypeAssertionExpression {
			return false
		}
		if inner, ok := internalUtils.TransparentExpression(cur); ok {
			cur = inner
			continue
		}
		break
	}
	unwrapped := internalUtils.SkipAssertionsAndParens(expr)
	if _, isPromiseWrapper := r.promiseMethodName(unwrapped); isPromiseWrapper {
		return false
	}
	if _, isChain := r.promiseChainMethodName(unwrapped); isChain {
		return false
	}
	return true
}

func insertAwaitBefore(sourceFile *ast.SourceFile, node *ast.Node) rule.RuleFix {
	text := sourceFile.Text()
	pos := internalUtils.TrimNodeTextRange(sourceFile, node).Pos()
	insertion := "await "
	if needsLeadingSpace(text, pos) {
		insertion = " await "
	}
	return rule.RuleFixReplaceRange(core.NewTextRange(pos, pos), insertion)
}

func wrapAwaitWithParens(sourceFile *ast.SourceFile, node *ast.Node) rule.RuleFix {
	text := sourceFile.Text()
	r := internalUtils.TrimNodeTextRange(sourceFile, node)
	prefix := "await ("
	if needsLeadingSpace(text, r.Pos()) {
		prefix = " await ("
	}
	return rule.RuleFixReplaceRange(r, prefix+text[r.Pos():r.End()]+")")
}

// AwaitFix awaits an async assertion, replacing a terminal `return` in a void
// callback with `await` when returning it is not accepted. Early returns and
// value-returning helpers keep `return await` to preserve control flow and
// return values.
func (r *AsyncAssertionResolver) AwaitFix(sourceFile *ast.SourceFile, node *ast.Node, alwaysAwait bool) rule.RuleFix {
	outer := internalUtils.OutermostTransparentExpression(node)
	if alwaysAwait && outer.Parent != nil && outer.Parent.Kind == ast.KindReturnStatement {
		ret := outer.Parent
		retRange := internalUtils.TrimNodeTextRange(sourceFile, ret)
		outerRange := internalUtils.TrimNodeTextRange(sourceFile, outer)
		if r.isSafeTerminalReturnStrip(ret, outer) {
			text := sourceFile.Text()
			retKeywordEnd := retRange.Pos() + len("return")
			between := ""
			if retKeywordEnd <= outerRange.Pos() && outerRange.Pos() <= len(text) {
				between = text[retKeywordEnd:outerRange.Pos()]
			}
			if between == "" {
				between = " "
			}
			if outer.Kind == ast.KindAsExpression || outer.Kind == ast.KindSatisfiesExpression {
				return rule.RuleFixReplaceRange(
					core.NewTextRange(retRange.Pos(), outerRange.End()),
					"await"+between+"("+text[outerRange.Pos():outerRange.End()]+")",
				)
			}
			return rule.RuleFixReplaceRange(core.NewTextRange(retRange.Pos(), outerRange.Pos()), "await"+between)
		}
		if outer.Kind == ast.KindAsExpression || outer.Kind == ast.KindSatisfiesExpression {
			return wrapAwaitWithParens(sourceFile, outer)
		}
		return insertAwaitBefore(sourceFile, outer)
	}
	if outer != internalUtils.OutermostParenthesizedExpression(node) {
		if outer.Kind == ast.KindAsExpression || outer.Kind == ast.KindSatisfiesExpression {
			return wrapAwaitWithParens(sourceFile, outer)
		}
		return insertAwaitBefore(sourceFile, outer)
	}
	return insertAwaitBefore(sourceFile, node)
}
