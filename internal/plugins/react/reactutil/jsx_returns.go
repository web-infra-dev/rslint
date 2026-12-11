package reactutil

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	scopeAnalysis "github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

// FunctionReturnsJSXOrNull reports whether the function's body contains a
// `return <jsx/>` / `return null` / `return <pragma>.createElement(...)` at
// depth ≤ 1 (nested functions excluded), OR — for an arrow with expression
// body — whether that expression qualifies under the same rules.
// ConditionalExpression is traversed so `return cond ? <jsx/> : null`
// qualifies.
//
// Identifier returns (`return view` where `view` is bound to a JSX value)
// are resolved structurally via a local block scan. Use
// `FunctionReturnsJSXOrNullWithChecker` for full TypeChecker-based scope
// resolution.
//
// Mirrors upstream jsxUtil.isReturningJSX invoked with default arguments
// (which accept JSX, `null`, and `<pragma>.createElement(...)` returns).
// Pass an empty pragma to default to "React".
func FunctionReturnsJSXOrNull(fn *ast.Node, pragma string, scopes scopeAnalysis.Provider) bool {
	return functionReturnsJSXInternal(fn, true, pragma, nil, scopes)
}

// FunctionReturnsJSXOrNullWithChecker is the TypeChecker-aware variant of
// FunctionReturnsJSXOrNull. When `tc` is non-nil, Identifier returns are
// resolved through `GetSymbolAtLocation` → `Declarations[0]` →
// `VariableDeclaration.Initializer`, matching upstream's `findVariableByName`
// scope walk semantically (any binding the TS resolver can reach is
// considered, not just bindings in the immediately-enclosing block). When
// `tc` is nil, falls back to the local-block scan.
func FunctionReturnsJSXOrNullWithChecker(
	fn *ast.Node,
	pragma string,
	tc *checker.Checker,
	scopes scopeAnalysis.Provider,
) bool {
	return functionReturnsJSXInternal(fn, true, pragma, tc, scopes)
}

// FunctionReturnsJSX is the strict sibling of FunctionReturnsJSXOrNull:
// a `null` return does NOT qualify on its own. `<pragma>.createElement(...)`
// calls still qualify. Mirrors upstream jsxUtil.isReturningJSX invoked with
// `strict=true, ignoreNull=true`. `<pragma>.createElement(...)` calls still
// qualify. Pass an empty pragma to default to "React".
func FunctionReturnsJSX(fn *ast.Node, pragma string, scopes scopeAnalysis.Provider) bool {
	return functionReturnsJSXInternal(fn, false, pragma, nil, scopes)
}

// FunctionReturnsJSXWithChecker is the TypeChecker-aware strict variant.
// See FunctionReturnsJSXOrNullWithChecker for the resolution semantics.
func FunctionReturnsJSXWithChecker(
	fn *ast.Node,
	pragma string,
	tc *checker.Checker,
	scopes scopeAnalysis.Provider,
) bool {
	return functionReturnsJSXInternal(fn, false, pragma, tc, scopes)
}

type jsxReturnCacheKey struct{}

const jsxReturnInlineCap = 4

type jsxReturnQuery struct {
	fn         *ast.Node
	pragma     string
	tc         *checker.Checker
	acceptNull bool
}

type jsxReturnInlineEntry struct {
	query  jsxReturnQuery
	result bool
}

// jsxReturnCache stores the first jsxReturnInlineCap distinct queries inline so
// typical single- or few-component files allocate zero Go maps when only one
// React rule runs, promoting lazily to entries only on the 5th distinct query.
type jsxReturnCache struct {
	inline  [jsxReturnInlineCap]jsxReturnInlineEntry
	count   uint8
	entries map[jsxReturnQuery]bool
}

func newJSXReturnCache() *jsxReturnCache {
	return &jsxReturnCache{}
}

func (c *jsxReturnCache) get(query jsxReturnQuery) (bool, bool) {
	if c.entries != nil {
		result, ok := c.entries[query]
		return result, ok
	}
	for i := range int(c.count) {
		if c.inline[i].query == query {
			return c.inline[i].result, true
		}
	}
	return false, false
}

func (c *jsxReturnCache) set(query jsxReturnQuery, result bool) {
	if c.entries != nil {
		c.entries[query] = result
		return
	}
	if int(c.count) < jsxReturnInlineCap {
		c.inline[c.count] = jsxReturnInlineEntry{query: query, result: result}
		c.count++
		return
	}
	c.entries = make(map[jsxReturnQuery]bool, jsxReturnInlineCap*2)
	for i := range int(c.count) {
		c.entries[c.inline[i].query] = c.inline[i].result
		c.inline[i] = jsxReturnInlineEntry{}
	}
	c.count = 0
	c.entries[query] = result
}

// JSXReturnMatcher binds JSX-return queries to ctx's per-file cache (matching
// NewCreateElementCallMatcher) while using scopes strictly for variable/name
// resolution. Contexts without a FileCache evaluate directly without
// allocating a cache map.
type JSXReturnMatcher struct {
	ctx    rule.RuleContext
	pragma string
	tc     *checker.Checker
	scopes scopeAnalysis.Provider
	ready  bool
}

// NewJSXReturnMatcher creates a per-file JSX-return matcher for ctx. Pass an
// empty pragma to default to "React".
func NewJSXReturnMatcher(
	ctx rule.RuleContext,
	pragma string,
	scopes scopeAnalysis.Provider,
) JSXReturnMatcher {
	if pragma == "" {
		pragma = DefaultReactPragma
	}
	return JSXReturnMatcher{
		ctx:    ctx,
		pragma: pragma,
		tc:     ctx.TypeChecker,
		scopes: scopes,
		ready:  true,
	}
}

// WithChecker overrides the TypeChecker used by m (e.g. nil for syntax-only
// tests or an explicit checker handle).
func (m JSXReturnMatcher) WithChecker(tc *checker.Checker) JSXReturnMatcher {
	m.tc = tc
	return m
}

// ReturnsJSX reports whether fn strictly returns JSX (null alone excluded).
func (m JSXReturnMatcher) ReturnsJSX(fn *ast.Node) bool {
	return m.query(fn, false)
}

// ReturnsJSXOrNull reports whether fn returns JSX or null.
func (m JSXReturnMatcher) ReturnsJSXOrNull(fn *ast.Node) bool {
	return m.query(fn, true)
}

func (m JSXReturnMatcher) query(fn *ast.Node, acceptNull bool) bool {
	if fn == nil {
		return false
	}
	pragma := m.pragma
	if pragma == "" {
		pragma = DefaultReactPragma
	}
	if !m.ready || !m.ctx.HasFileCache() {
		return computeFunctionReturnsJSX(fn, acceptNull, pragma, m.tc, m.scopes)
	}
	cache := rule.CachedByFile(m.ctx, jsxReturnCacheKey{}, newJSXReturnCache)
	query := jsxReturnQuery{
		fn:         fn,
		pragma:     pragma,
		tc:         m.tc,
		acceptNull: acceptNull,
	}
	if result, ok := cache.get(query); ok {
		return result
	}
	result := computeFunctionReturnsJSX(fn, acceptNull, pragma, m.tc, m.scopes)
	cache.set(query, result)
	return result
}

func functionReturnsJSXInternal(
	fn *ast.Node,
	acceptNull bool,
	pragma string,
	tc *checker.Checker,
	scopes scopeAnalysis.Provider,
) bool {
	if fn == nil {
		return false
	}
	if pragma == "" {
		pragma = DefaultReactPragma
	}
	return computeFunctionReturnsJSX(fn, acceptNull, pragma, tc, scopes)
}

func computeFunctionReturnsJSX(
	fn *ast.Node,
	acceptNull bool,
	pragma string,
	tc *checker.Checker,
	scopes scopeAnalysis.Provider,
) bool {
	var body *ast.Node
	switch fn.Kind {
	case ast.KindFunctionDeclaration:
		body = fn.AsFunctionDeclaration().Body
	case ast.KindFunctionExpression:
		body = fn.AsFunctionExpression().Body
	case ast.KindArrowFunction:
		body = fn.AsArrowFunction().Body
		if body != nil && body.Kind != ast.KindBlock {
			return isJSXExpression(body, acceptNull, pragma, tc, scopes)
		}
	case ast.KindMethodDeclaration:
		body = fn.AsMethodDeclaration().Body
	case ast.KindGetAccessor:
		body = fn.AsGetAccessorDeclaration().Body
	case ast.KindSetAccessor:
		body = fn.AsSetAccessorDeclaration().Body
	}
	if body == nil {
		return false
	}
	found := false
	var visit ast.Visitor
	visit = func(n *ast.Node) bool {
		if found || n == nil {
			return found
		}
		switch n.Kind {
		case ast.KindReturnStatement:
			rs := n.AsReturnStatement()
			if rs.Expression != nil && isJSXExpression(rs.Expression, acceptNull, pragma, tc, scopes) {
				found = true
				return true
			}
		case ast.KindFunctionExpression,
			ast.KindFunctionDeclaration,
			ast.KindArrowFunction,
			ast.KindMethodDeclaration,
			ast.KindGetAccessor,
			ast.KindSetAccessor,
			ast.KindConstructor:
			return false
		}
		n.ForEachChild(visit)
		return found
	}
	visit(body)
	return found
}

// isJSXExpression reports whether `expr` may evaluate to JSX (or to `null`
// when `acceptNull` is true) on at least one control-flow path. Walks through
// ParenthesizedExpression, ConditionalExpression and LogicalExpression
// (NON-strict semantics:
// either side qualifying is enough), comma-sequence right-most operands, and
// optional chains. A `<pragma>.createElement(...)` CallExpression also
// qualifies — upstream's jsxUtil.isReturningJSX treats `createElement` calls
// as JSX returns. An Identifier resolves through its declaring
// VariableDeclaration initializer when present, mirroring upstream's
// `findVariableByName` lookup but limited to const/let initializers within
// the same scope (no re-binding analysis).
//
// Strict semantics note: upstream's jsxUtil.isReturningJSX accepts a
// `strict` parameter that, when true, requires BOTH branches of a
// Conditional / LogicalExpression to qualify. Every call site in upstream
// `Components.js` (rev 7.x) passes `strict=undefined` (falsy = non-strict),
// so the strict mode is effectively unreachable through this rule and the
// no-unstable-nested-components rule itself. We therefore match upstream's
// observable behavior (non-strict for all current consumers) and omit the
// strict parameter; if a future rule needs strict mode it should be added
// then with the corresponding test coverage.
//
// Pass `acceptNull=true` for `isReturningJSXOrNull`-style gates and `false`
// for the strict `isReturningJSX` (ignoreNull=true) gates. Pass `tc` (the
// active TypeChecker) when scope-resolved Identifier lookup is desired;
// pass nil to fall back to a local-block initializer scan.
//
// Identifier-via-initializer resolution is one-step only — matching
// upstream's `isJSXValue → findVariableByName → isJSX(variable)` chain
// where `isJSX` accepts ONLY a JSXElement / JSXFragment node and does not
// recurse. No depth bookkeeping needed because the function does not
// recurse on Identifier; the only recursion sites (Conditional / comma /
// `&&` / `||` / `??`) walk strictly smaller AST subtrees.
//
// TS expression wrappers (`as` / `satisfies` / `<T>x` / `x!`) are deliberately
// NOT peeled back here. ESTree has no node for parentheses, so upstream's
// `isJSXValue` sees straight through them, but TSESTree DOES keep
// TSAsExpression / TSSatisfiesExpression / TSTypeAssertion /
// TSNonNullExpression as real nodes, and `isJSXValue` falls through to its
// `default: return false` for every one of them. So
// `function Hello() { return <div /> as ReactNode; }` is not a component
// upstream, and peeling the wrapper here would report components ESLint never
// reports.
func isJSXExpression(
	expr *ast.Node,
	acceptNull bool,
	pragma string,
	tc *checker.Checker,
	scopes scopeAnalysis.Provider,
) bool {
	expr = ast.SkipParentheses(expr)
	if expr == nil {
		return false
	}
	switch expr.Kind {
	case ast.KindJsxElement, ast.KindJsxSelfClosingElement, ast.KindJsxFragment:
		return true
	case ast.KindNullKeyword:
		return acceptNull
	case ast.KindCallExpression:
		return IsCreateElementCallWithChecker(expr.AsCallExpression().Expression, pragma, tc, scopes)
	case ast.KindIdentifier:
		// Upstream's `isJSXValue` for the Identifier case calls
		// `findVariableByName` and then `isJSX(variable)` — and `isJSX`
		// ONLY accepts JSXElement / JSXFragment. It does NOT recurse
		// into ConditionalExpression / LogicalExpression / CallExpression
		// (`createElement`) / nested Identifiers. We mirror that here:
		// resolve the initializer one step, accept iff the resolved node
		// is itself a JSX element/fragment. Anything else returns false.
		init := ResolveIdentifierInitializer(expr, tc)
		if init == nil {
			return false
		}
		init = ast.SkipParentheses(init)
		switch init.Kind {
		case ast.KindJsxElement, ast.KindJsxSelfClosingElement, ast.KindJsxFragment:
			return true
		}
		return false
	case ast.KindConditionalExpression:
		ce := expr.AsConditionalExpression()
		return isJSXExpression(ce.WhenTrue, acceptNull, pragma, tc, scopes) || isJSXExpression(ce.WhenFalse, acceptNull, pragma, tc, scopes)
	case ast.KindBinaryExpression:
		bin := expr.AsBinaryExpression()
		if bin.OperatorToken == nil {
			return false
		}
		switch bin.OperatorToken.Kind {
		case ast.KindCommaToken:
			return isJSXExpression(bin.Right, acceptNull, pragma, tc, scopes)
		case ast.KindAmpersandAmpersandToken,
			ast.KindBarBarToken,
			ast.KindQuestionQuestionToken:
			return isJSXExpression(bin.Left, acceptNull, pragma, tc, scopes) || isJSXExpression(bin.Right, acceptNull, pragma, tc, scopes)
		}
	}
	return false
}
