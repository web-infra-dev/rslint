package reactutil

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	scopeAnalysis "github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

const (
	jsxStrictKnown uint8 = 1 << iota
	jsxStrictValue
	jsxOrNullKnown
	jsxOrNullValue
)

type jsxReturnsBucket struct {
	initialized bool
	pragma      string
	tc          *checker.Checker
	singleFn    *ast.Node
	singleFlags uint8
	flags       map[*ast.Node]uint8
}

func (b *jsxReturnsBucket) lookup(fn *ast.Node, acceptNull bool) (result, ok bool) {
	var bits uint8
	if b.flags != nil {
		bits = b.flags[fn]
	} else if b.singleFn == fn {
		bits = b.singleFlags
	}
	if acceptNull {
		if bits&jsxOrNullKnown != 0 {
			return bits&jsxOrNullValue != 0, true
		}
		return false, false
	}
	if bits&jsxStrictKnown != 0 {
		return bits&jsxStrictValue != 0, true
	}
	return false, false
}

func (b *jsxReturnsBucket) store(fn *ast.Node, acceptNull, value bool) {
	var add uint8
	if acceptNull {
		add = jsxOrNullKnown
		if value {
			add |= jsxOrNullValue
		} else {
			// Monotonicity: returning neither JSX nor null implies strict false too.
			add |= jsxStrictKnown
		}
	} else {
		add = jsxStrictKnown
		if value {
			// Monotonicity: returning strict JSX implies JSX-or-null true too.
			add |= jsxStrictValue | jsxOrNullKnown | jsxOrNullValue
		}
	}
	if b.flags != nil {
		b.flags[fn] |= add
		return
	}
	if b.singleFn == nil || b.singleFn == fn {
		b.singleFn = fn
		b.singleFlags |= add
		return
	}
	b.flags = make(map[*ast.Node]uint8, 4)
	b.flags[b.singleFn] = b.singleFlags
	b.flags[fn] = add
}

const (
	statelessKnown uint8 = 1 << iota
	statelessValue
)

type statelessComponentBucket struct {
	initialized bool
	pragma      string
	tc          *checker.Checker
	wrappersNil bool
	wrappers    []ComponentWrapperEntry
	singleFn    *ast.Node
	singleFlags uint8
	flags       map[*ast.Node]uint8
}

func (b *statelessComponentBucket) matches(pragma string, tc *checker.Checker, wrappers []ComponentWrapperEntry) bool {
	if !b.initialized || b.pragma != pragma || b.tc != tc || b.wrappersNil != (wrappers == nil) {
		return false
	}
	if b.wrappersNil {
		return true
	}
	if len(b.wrappers) != len(wrappers) {
		return false
	}
	if len(wrappers) == 0 || &b.wrappers[0] == &wrappers[0] {
		return true
	}
	return slices.Equal(b.wrappers, wrappers)
}

func (b *statelessComponentBucket) lookup(fn *ast.Node) (result, ok bool) {
	var bits uint8
	if b.flags != nil {
		bits = b.flags[fn]
	} else if b.singleFn == fn {
		bits = b.singleFlags
	}
	if bits&statelessKnown != 0 {
		return bits&statelessValue != 0, true
	}
	return false, false
}

func (b *statelessComponentBucket) store(fn *ast.Node, value bool) {
	bits := statelessKnown
	if value {
		bits |= statelessValue
	}
	if b.flags != nil {
		b.flags[fn] = bits
		return
	}
	if b.singleFn == nil || b.singleFn == fn {
		b.singleFn = fn
		b.singleFlags = bits
		return
	}
	b.flags = make(map[*ast.Node]uint8, 4)
	b.flags[b.singleFn] = b.singleFlags
	b.flags[fn] = bits
}

type reactComponentCache struct {
	firstJSX         jsxReturnsBucket
	extraJSX         []jsxReturnsBucket
	firstStateless   statelessComponentBucket
	extraStateless   []statelessComponentBucket
	onlyNullSingleFn *ast.Node
	onlyNullSingle   bool
	onlyNull         map[*ast.Node]bool
}

type reactComponentCacheKey struct{}

func componentCacheFor(scopes scopeAnalysis.Provider) *reactComponentCache {
	ctx := scopes.Context()
	if ctx.SourceFile == nil {
		return nil
	}
	return rule.CachedByFile(ctx, reactComponentCacheKey{}, func() *reactComponentCache {
		return &reactComponentCache{}
	})
}

func (c *reactComponentCache) jsxBucket(pragma string, tc *checker.Checker) *jsxReturnsBucket {
	if !c.firstJSX.initialized {
		c.firstJSX = jsxReturnsBucket{initialized: true, pragma: pragma, tc: tc}
		return &c.firstJSX
	}
	if c.firstJSX.pragma == pragma && c.firstJSX.tc == tc {
		return &c.firstJSX
	}
	for i := range c.extraJSX {
		if c.extraJSX[i].pragma == pragma && c.extraJSX[i].tc == tc {
			return &c.extraJSX[i]
		}
	}
	c.extraJSX = append(c.extraJSX, jsxReturnsBucket{initialized: true, pragma: pragma, tc: tc})
	return &c.extraJSX[len(c.extraJSX)-1]
}

func cloneWrappersForCache(ctx rule.RuleContext, wrappers []ComponentWrapperEntry) []ComponentWrapperEntry {
	if len(wrappers) == 0 {
		return nil
	}
	if len(wrappers) == len(defaultReactComponentWrappers) && &wrappers[0] == &defaultReactComponentWrappers[0] {
		return wrappers
	}
	// ReactSettings.defaultPragmaWrappers is an immutable, 3-index-clipped slice
	// owned by the file's RuleEnvironment; retain it directly so bucket creation
	// avoids cloning and subsequent matches hit the O(1) pointer fast path.
	if env := ctx.Environment(); env != nil && env.Settings != nil {
		rs := rule.CachedByEnvironment(ctx, reactSettingsEnvKey{}, func() *ReactSettings {
			return parseReactSettings(env.Settings)
		})
		if len(rs.defaultPragmaWrappers) == len(wrappers) && &rs.defaultPragmaWrappers[0] == &wrappers[0] {
			return wrappers
		}
	}
	return slices.Clone(wrappers)
}

func (c *reactComponentCache) statelessBucket(ctx rule.RuleContext, pragma string, tc *checker.Checker, wrappers []ComponentWrapperEntry) *statelessComponentBucket {
	if !c.firstStateless.initialized {
		c.firstStateless = statelessComponentBucket{
			initialized: true,
			pragma:      pragma,
			tc:          tc,
			wrappersNil: wrappers == nil,
			wrappers:    cloneWrappersForCache(ctx, wrappers),
		}
		return &c.firstStateless
	}
	if c.firstStateless.matches(pragma, tc, wrappers) {
		return &c.firstStateless
	}
	for i := range c.extraStateless {
		if c.extraStateless[i].matches(pragma, tc, wrappers) {
			return &c.extraStateless[i]
		}
	}
	c.extraStateless = append(c.extraStateless, statelessComponentBucket{
		initialized: true,
		pragma:      pragma,
		tc:          tc,
		wrappersNil: wrappers == nil,
		wrappers:    cloneWrappersForCache(ctx, wrappers),
	})
	return &c.extraStateless[len(c.extraStateless)-1]
}

func (c *reactComponentCache) lookupOnlyNull(fn *ast.Node) (result, ok bool) {
	if c.onlyNull != nil {
		result, ok = c.onlyNull[fn]
		return result, ok
	}
	if c.onlyNullSingleFn == fn {
		return c.onlyNullSingle, true
	}
	return false, false
}

func (c *reactComponentCache) storeOnlyNull(fn *ast.Node, value bool) {
	if c.onlyNull != nil {
		c.onlyNull[fn] = value
		return
	}
	if c.onlyNullSingleFn == nil || c.onlyNullSingleFn == fn {
		c.onlyNullSingleFn = fn
		c.onlyNullSingle = value
		return
	}
	c.onlyNull = make(map[*ast.Node]bool, 4)
	c.onlyNull[c.onlyNullSingleFn] = c.onlyNullSingle
	c.onlyNull[fn] = value
}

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

func functionReturnsJSXInternal(
	fn *ast.Node,
	acceptNull bool,
	pragma string,
	tc *checker.Checker,
	scopes scopeAnalysis.Provider,
) bool {
	return functionReturnsJSXWithCache(fn, acceptNull, pragma, tc, scopes, componentCacheFor(scopes))
}

func functionReturnsJSXWithCache(
	fn *ast.Node,
	acceptNull bool,
	pragma string,
	tc *checker.Checker,
	scopes scopeAnalysis.Provider,
	cache *reactComponentCache,
) bool {
	if fn == nil {
		return false
	}
	switch fn.Kind {
	case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction,
		ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
	default:
		return false
	}
	body := fn.Body()
	if body == nil {
		return false
	}
	if pragma == "" {
		pragma = DefaultReactPragma
	}
	var bucket *jsxReturnsBucket
	if cache != nil {
		bucket = cache.jsxBucket(pragma, tc)
		if result, ok := bucket.lookup(fn, acceptNull); ok {
			return result
		}
	}
	result := computeFunctionReturnsJSX(body, acceptNull, pragma, tc, scopes)
	if bucket != nil {
		bucket.store(fn, acceptNull, result)
	}
	return result
}

func computeFunctionReturnsJSX(
	body *ast.Node,
	acceptNull bool,
	pragma string,
	tc *checker.Checker,
	scopes scopeAnalysis.Provider,
) bool {
	if !ast.IsBlock(body) {
		return isJSXExpression(body, acceptNull, pragma, tc, scopes)
	}
	// A literal return can skip all preceding setup. Delay name lookup
	// until the source-order walk in case an earlier return already matches.
	block := body.AsBlock()
	if block == nil || block.Statements == nil {
		return false
	}
	statements := block.Statements.Nodes
	if len(statements) == 0 {
		return false
	}
	if last := statements[len(statements)-1]; ast.IsReturnStatement(last) {
		if expr := last.Expression(); expr != nil {
			value := ast.SkipParentheses(expr)
			if IsJsxLike(value) || acceptNull && value.Kind == ast.KindNullKeyword {
				return true
			}
		}
	}

	// Only walk statement-bearing subtrees: pure expressions cannot contain a
	// ReturnStatement belonging to the current function (returns inside nested
	// functions belong to those nested functions and are excluded).
	var visit func(*ast.Node) bool
	visit = func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		switch n.Kind {
		case ast.KindReturnStatement:
			expr := n.Expression()
			return expr != nil && isJSXExpression(expr, acceptNull, pragma, tc, scopes)
		case ast.KindBlock:
			b := n.AsBlock()
			if b != nil && b.Statements != nil {
				for _, stmt := range b.Statements.Nodes {
					if visit(stmt) {
						return true
					}
				}
			}
			return false
		case ast.KindIfStatement:
			stmt := n.AsIfStatement()
			return visit(stmt.ThenStatement) || visit(stmt.ElseStatement)
		case ast.KindDoStatement:
			return visit(n.AsDoStatement().Statement)
		case ast.KindWhileStatement:
			return visit(n.AsWhileStatement().Statement)
		case ast.KindForStatement:
			return visit(n.AsForStatement().Statement)
		case ast.KindForInStatement, ast.KindForOfStatement:
			return visit(n.AsForInOrOfStatement().Statement)
		case ast.KindSwitchStatement:
			return visit(n.AsSwitchStatement().CaseBlock)
		case ast.KindCaseBlock:
			cb := n.AsCaseBlock()
			if cb != nil && cb.Clauses != nil {
				for _, clause := range cb.Clauses.Nodes {
					if visit(clause) {
						return true
					}
				}
			}
			return false
		case ast.KindCaseClause:
			cc := n.AsCaseClause()
			if cc != nil && cc.Statements != nil {
				for _, stmt := range cc.Statements.Nodes {
					if visit(stmt) {
						return true
					}
				}
			}
			return false
		case ast.KindDefaultClause:
			dc := n.AsDefaultClause()
			if dc != nil && dc.Statements != nil {
				for _, stmt := range dc.Statements.Nodes {
					if visit(stmt) {
						return true
					}
				}
			}
			return false
		case ast.KindWithStatement:
			return visit(n.AsWithStatement().Statement)
		case ast.KindLabeledStatement:
			return visit(n.AsLabeledStatement().Statement)
		case ast.KindTryStatement:
			stmt := n.AsTryStatement()
			return visit(stmt.TryBlock) || visit(stmt.CatchClause) || visit(stmt.FinallyBlock)
		case ast.KindCatchClause:
			return visit(n.AsCatchClause().Block)
		}
		return false
	}
	return visit(body)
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
		init := ResolveIdentifierInitializer(expr, tc, scopes)
		if init == nil {
			return false
		}
		return IsJsxLike(ast.SkipParentheses(init))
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
