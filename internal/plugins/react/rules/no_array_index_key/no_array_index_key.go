package no_array_index_key

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

const noArrayIndexMessage = "Do not use Array index in keys"

// indexParamPositions maps tracked iterator method names to the 0-based
// position of the index parameter inside the callback. Mirrors upstream
// `iteratorFunctionsToIndexParamPosition`.
var indexParamPositions = map[string]int{
	"every":       1,
	"filter":      1,
	"find":        1,
	"findIndex":   1,
	"flatMap":     1,
	"forEach":     1,
	"map":         1,
	"reduce":      2,
	"reduceRight": 2,
	"some":        1,
}

// isLogicalBinary reports whether a tsgo KindBinaryExpression is what ESTree
// models as a LogicalExpression — operator `&&`, `||`, or `??` — rather than a
// BinaryExpression. upstream eslint-plugin-react's `checkPropValue` and
// `getIdentifiersFromBinaryExpression` only ever handle an ESTree
// `BinaryExpression` (arithmetic / comparison operators); a LogicalExpression
// matches none of their branches and is left untouched. tsgo collapses both
// ESTree shapes into KindBinaryExpression, so logical-operator nodes must be
// treated as opaque here — otherwise `key={foo || index}`, `key={foo ?? index}`
// and friends report an index reference that upstream never flags.
func isLogicalBinary(node *ast.Node) bool {
	if node == nil || node.Kind != ast.KindBinaryExpression {
		return false
	}
	switch node.AsBinaryExpression().OperatorToken.Kind {
	case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken, ast.KindQuestionQuestionToken:
		return true
	}
	return false
}

// isImportSpecifierFromReact reports whether `ident` resolves to a binding
// introduced by `import { <anything> } from 'react'`. Mirrors upstream
// `eslint-plugin-react`'s `isCreateCloneElement` Identifier branch
// byte-for-byte:
//
//   - The binding's declaration must be an `ImportSpecifier` (the
//     `import { x } from 'pkg'` shape). Destructuring like
//     `const { cloneElement } = React`, aliasing like
//     `const cloneElement = React.cloneElement`, and
//     `const { cloneElement } = require('react')` are NOT recognized
//     — they're VariableDeclaration / BindingElement, not ImportSpecifier.
//
//   - The module specifier must be the LITERAL string `'react'`. The
//     `settings.react.pragma` configuration does NOT influence this
//     check upstream — `pragma` only governs the dotted-form receiver.
//
//   - The identifier's TEXT is intentionally NOT validated. Upstream
//     accepts any react-imported name (e.g. `import { foo } from 'react'`
//     also passes); this is an upstream quirk we mirror for 1:1 parity.
//
// When neither Refs nor TypeChecker is attached (for example in direct unit
// tests), falls back to scanning top-level ImportDeclarations in SourceFile.
func isImportSpecifierFromReact(ctx rule.RuleContext, ident *ast.Node) bool {
	if ident == nil || ident.Kind != ast.KindIdentifier {
		return false
	}

	var symbol *ast.Symbol
	if ctx.Refs != nil {
		symbol = ctx.Refs.ResolveInFile(ident)
	} else if ctx.TypeChecker != nil {
		symbol = ctx.TypeChecker.GetSymbolAtLocation(ident)
	} else {
		sf := ctx.SourceFile
		if sf == nil {
			sf = ast.GetSourceFileOfNode(ident)
		}
		if sf == nil || sf.Statements == nil {
			return false
		}
		name := ident.AsIdentifier().Text
		for _, stmt := range sf.Statements.Nodes {
			if stmt.Kind != ast.KindImportDeclaration {
				continue
			}
			id := stmt.AsImportDeclaration()
			if id.ModuleSpecifier == nil ||
				id.ModuleSpecifier.Kind != ast.KindStringLiteral ||
				id.ModuleSpecifier.Text() != "react" ||
				id.ImportClause == nil {
				continue
			}
			ic := id.ImportClause.AsImportClause()
			if ic.NamedBindings == nil || ic.NamedBindings.Kind != ast.KindNamedImports {
				continue
			}
			ni := ic.NamedBindings.AsNamedImports()
			if ni.Elements == nil {
				continue
			}
			for _, spec := range ni.Elements.Nodes {
				local := spec.Name()
				if local != nil && local.Kind == ast.KindIdentifier && local.AsIdentifier().Text == name {
					return true
				}
			}
		}
		return false
	}

	if symbol == nil {
		return false
	}
	var decl *ast.Node
	if symbol.ValueDeclaration() != nil {
		decl = symbol.ValueDeclaration()
	} else if len(symbol.Declarations()) > 0 {
		decl = symbol.Declarations()[0]
	}
	if decl == nil || decl.Kind != ast.KindImportSpecifier {
		return false
	}
	for p := decl.Parent; p != nil; p = p.Parent {
		if p.Kind != ast.KindImportDeclaration {
			continue
		}
		ms := p.AsImportDeclaration().ModuleSpecifier
		return ms != nil && ms.Kind == ast.KindStringLiteral && ms.Text() == "react"
	}
	return false
}

// exprMayUseArrayIndex reports whether node has a top-level expression shape
// that checkPropValue inspects. Rejecting nil expressions, static literals,
// property accesses (such as key={item.id}), optional calls, and logical
// binaries up front avoids walking ancestor call expressions for non-matching keys.
func exprMayUseArrayIndex(node *ast.Node) bool {
	if node == nil {
		return false
	}
	node = ast.SkipParentheses(node)
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindIdentifier, ast.KindTemplateExpression:
		return true
	case ast.KindBinaryExpression:
		return !isLogicalBinary(node)
	case ast.KindCallExpression:
		return !ast.IsOptionalChain(node)
	default:
		return false
	}
}

// indexParamLink is an immutable singly linked list node storing active tracked
// iterator index parameter names from innermost to outermost CallExpression
// ancestor so shared ancestor prefixes can be memoized without copying slices.
type indexParamLink struct {
	name string
	next *indexParamLink
}

// enclosingIndexLookup resolves active tracked iterator index parameter names
// lazily along strict CallExpression ancestors while memoizing shared ancestor
// prefixes so deeply chained non-iterator calls stay O(N) across the file.
type enclosingIndexLookup struct {
	getIndexParam func(*ast.CallExpression) string
	cache         map[*ast.Node]*indexParamLink
	walkCount     int
}

func (l *enclosingIndexLookup) lookup(anchor *ast.Node) *indexParamLink {
	res, _ := l.lookupCounted(anchor)
	return res
}

func (l *enclosingIndexLookup) lookupCounted(anchor *ast.Node) (*indexParamLink, int) {
	var walkBuf [32]*ast.Node
	walkTrail := walkBuf[:0]
	var base *indexParamLink
	hops := 0
	for p := anchor.Parent; p != nil; p = p.Parent {
		hops++
		if l.cache != nil {
			if cached, ok := l.cache[p]; ok {
				base = cached
				break
			}
		}
		walkTrail = append(walkTrail, p)
	}
	cacheNodes := l.cache != nil || l.walkCount > 0 || len(walkTrail) > 16
	l.walkCount++
	if cacheNodes && l.cache == nil && len(walkTrail) > 0 {
		l.cache = make(map[*ast.Node]*indexParamLink, len(walkTrail))
	}
	cur := base
	for i := len(walkTrail) - 1; i >= 0; i-- {
		p := walkTrail[i]
		if p.Kind == ast.KindCallExpression {
			if name := l.getIndexParam(p.AsCallExpression()); name != "" {
				cur = &indexParamLink{name: name, next: cur}
			}
		}
		if cacheNodes {
			l.cache[p] = cur
		}
	}
	return cur, hops
}

var NoArrayIndexKeyRule = rule.Rule{
	Name:   "react/no-array-index-key",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "key") {
			return nil
		}
		hasJSX := ctx.SourceFile == nil ||
			(ctx.SourceFile.LanguageVariant == core.LanguageVariantJSX && strings.IndexByte(ctx.SourceFile.Text(), '<') >= 0)
		hasCall := ctx.SourceFile == nil ||
			utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, "createElement", "cloneElement", "react")
		if !hasJSX && !hasCall {
			return nil
		}
		ruleCtx := ctx

		var pragma string
		pragmaReady := false
		getPragma := func() string {
			if !pragmaReady {
				pragma = reactutil.GetReactPragmaFromContext(ruleCtx)
				pragmaReady = true
			}
			return pragma
		}

		isArrayIndex := func(node *ast.Node, indexParamNames *indexParamLink) bool {
			if node == nil || indexParamNames == nil {
				return false
			}
			node = ast.SkipParentheses(node)
			if node == nil || node.Kind != ast.KindIdentifier {
				return false
			}
			name := node.AsIdentifier().Text
			for cur := indexParamNames; cur != nil; cur = cur.next {
				if cur.name == name {
					return true
				}
			}
			return false
		}

		// isUsingReactChildren mirrors upstream's `isUsingReactChildren`.
		// True when the callee is `Children.<m>` or `<pragma>.<X>.<m>`
		// for `<m>` ∈ {map, forEach}. Note: upstream's check on the outer
		// `<pragma>.X` form does NOT validate that the inner property is
		// literally `Children` — preserved here for parity even though it
		// is lenient (e.g. `React.Foo.map(...)` would also be treated as
		// Children-shape, but the missing args[1] callback then fails the
		// next gate, so it's benign in practice).
		isUsingReactChildren := func(call *ast.CallExpression) bool {
			if call == nil || call.Expression == nil {
				return false
			}
			callee := ast.SkipParentheses(call.Expression)
			if callee == nil || callee.Kind != ast.KindPropertyAccessExpression {
				return false
			}
			pa := callee.AsPropertyAccessExpression()
			name := pa.Name()
			if name == nil || name.Kind != ast.KindIdentifier {
				return false
			}
			method := name.AsIdentifier().Text
			if method != "map" && method != "forEach" {
				return false
			}
			obj := ast.SkipParentheses(pa.Expression)
			if obj == nil {
				return false
			}
			if obj.Kind == ast.KindIdentifier && obj.AsIdentifier().Text == "Children" {
				return true
			}
			if obj.Kind == ast.KindPropertyAccessExpression {
				inner := obj.AsPropertyAccessExpression()
				innerObj := ast.SkipParentheses(inner.Expression)
				return innerObj != nil && innerObj.Kind == ast.KindIdentifier && innerObj.AsIdentifier().Text == getPragma()
			}
			return false
		}

		// getMapIndexParamName mirrors upstream's `getMapIndexParamName`.
		// Returns the parameter identifier name for the iterator's index
		// position, or "" if the call isn't a tracked iterator with a
		// function-like callback whose param at the expected position is
		// a plain (or default-valued) identifier. Destructured / rest
		// params yield "" — same observable behavior as upstream pushing
		// `undefined` (which never matches a real identifier reference).
		getMapIndexParamName := func(call *ast.CallExpression) string {
			if call == nil || call.Expression == nil {
				return ""
			}
			callee := ast.SkipParentheses(call.Expression)
			if callee == nil || callee.Kind != ast.KindPropertyAccessExpression {
				return ""
			}
			pa := callee.AsPropertyAccessExpression()
			name := pa.Name()
			if name == nil || name.Kind != ast.KindIdentifier {
				return ""
			}
			pos, ok := indexParamPositions[name.AsIdentifier().Text]
			if !ok {
				return ""
			}
			if call.Arguments == nil {
				return ""
			}
			args := call.Arguments.Nodes
			argIdx := 0
			if isUsingReactChildren(call) {
				argIdx = 1
			}
			if argIdx >= len(args) {
				return ""
			}
			callback := ast.SkipParentheses(args[argIdx])
			if callback == nil || !ast.IsFunctionExpressionOrArrowFunction(callback) {
				return ""
			}
			params := callback.Parameters()
			if pos >= len(params) {
				return ""
			}
			param := params[pos]
			if param == nil || param.Kind != ast.KindParameter {
				return ""
			}
			pd := param.AsParameterDeclaration()
			// Rest parameter (`...rest`) — upstream RestElement has no
			// `.name`; treat as un-named.
			if pd.DotDotDotToken != nil {
				return ""
			}
			// Default-valued parameter (`i = 0`) — upstream's parser
			// wraps the binding in an AssignmentPattern whose `.name`
			// is undefined, so the index is NOT pushed and references
			// to `i` inside the body are NOT reported. Mirror that:
			// when an Initializer is present, refuse to push, even
			// though tsgo's ParameterDeclaration exposes the inner
			// Identifier directly. Keeps input/output parity with
			// `eslint-plugin-react`.
			if pd.Initializer != nil {
				return ""
			}
			paramName := pd.Name()
			// Destructured patterns (`[i]` / `{i}`) and other binding
			// shapes — upstream `params[pos].name` returns undefined.
			if paramName == nil || paramName.Kind != ast.KindIdentifier {
				return ""
			}
			return paramName.AsIdentifier().Text
		}

		// enclosingIndexParams computes the active tracked iterator index
		// parameter names lazily by walking strict CallExpression ancestors of
		// anchor and memoizing shared ancestor prefixes so deeply chained
		// non-iterator calls (such as repeated .concat(<Row key={id} />)) stay
		// O(N) across the file. Because isCreateCloneElement and
		// getMapIndexParamName are mutually exclusive and upstream pushes on
		// CallExpression enter and pops on CallExpression exit without
		// shadowing across nested functions, the active name set at any node
		// equals the names produced by its strict CallExpression ancestors.
		indexLookup := enclosingIndexLookup{getIndexParam: getMapIndexParamName}
		enclosingIndexParams := indexLookup.lookup

		report := func(node *ast.Node) {
			ruleCtx.ReportNode(node, rule.RuleMessage{
				Id:          "noArrayIndex",
				Description: noArrayIndexMessage,
			})
		}

		// collectIdentifiersFromBinary recursively flattens a chain of
		// BinaryExpressions into the bare identifiers they reference.
		// Mirrors upstream's `getIdentifiersFromBinaryExpression`: only
		// Identifier and BinaryExpression are walked — every other shape
		// (ConditionalExpression, CallExpression, MemberExpression, …)
		// is opaque, matching upstream's selective recursion.
		var collectIdentifiersFromBinary func(node *ast.Node) []*ast.Node
		collectIdentifiersFromBinary = func(node *ast.Node) []*ast.Node {
			if node == nil {
				return nil
			}
			node = ast.SkipParentheses(node)
			if node == nil {
				return nil
			}
			if node.Kind == ast.KindIdentifier {
				return []*ast.Node{node}
			}
			// upstream's getIdentifiersFromBinaryExpression recurses ONLY through
			// an ESTree BinaryExpression; a LogicalExpression (`&&` / `||` / `??`)
			// returns null. Mirror that — logical-operator nodes are opaque, so a
			// tracked index buried inside `foo || index` is never collected.
			if node.Kind == ast.KindBinaryExpression && !isLogicalBinary(node) {
				be := node.AsBinaryExpression()
				return append(collectIdentifiersFromBinary(be.Left), collectIdentifiersFromBinary(be.Right)...)
			}
			return nil
		}

		// checkPropValue inspects the value expression of a `key` JSX
		// attribute or a `key` property in createElement / cloneElement
		// props and reports any reference to a tracked array index.
		// Mirrors upstream's `checkPropValue` byte-for-byte:
		//   - Direct Identifier        → report on the value
		//   - TemplateExpression       → report on the value, once per
		//                                index-typed substitution (so
		//                                `\`${i}-${i}\`` reports twice)
		//   - BinaryExpression chain   → report on the value, once per
		//                                index-typed leaf identifier
		//   - `index.toString()`       → report on the call expression
		//   - `String(index)`          → report on the index argument
		// All other shapes (ConditionalExpression, ObjectLiteral, function
		// calls that aren't `String` / `.toString()`, etc.) are opaque.
		checkPropValue := func(node *ast.Node, indexParamNames *indexParamLink) {
			if node == nil {
				return
			}
			node = ast.SkipParentheses(node)
			if node == nil {
				return
			}

			if isArrayIndex(node, indexParamNames) {
				report(node)
				return
			}

			if node.Kind == ast.KindTemplateExpression {
				te := node.AsTemplateExpression()
				if te.TemplateSpans != nil {
					for _, span := range te.TemplateSpans.Nodes {
						if span.Kind != ast.KindTemplateSpan {
							continue
						}
						if isArrayIndex(span.AsTemplateSpan().Expression, indexParamNames) {
							report(node)
						}
					}
				}
				return
			}

			// Only an ESTree BinaryExpression reaches upstream's binary branch; a
			// LogicalExpression (`&&` / `||` / `??`) matches no branch of
			// checkPropValue and is never reported. tsgo represents both as
			// KindBinaryExpression, so exclude logical operators to keep
			// `key={foo || index}` valid, exactly as upstream leaves it.
			if node.Kind == ast.KindBinaryExpression && !isLogicalBinary(node) {
				for _, id := range collectIdentifiersFromBinary(node) {
					if isArrayIndex(id, indexParamNames) {
						report(node)
					}
				}
				return
			}

			if node.Kind == ast.KindCallExpression {
				// Upstream's `astUtil.isCallExpression` accepts only
				// `CallExpression`, NOT `OptionalCallExpression`. tsgo
				// collapses both into `KindCallExpression`, so we must
				// gate on `IsOptionalChain` to keep parity:
				// `key={i?.toString()}` / `key={String?.(i)}` are NOT
				// reported upstream and must NOT report here.
				if ast.IsOptionalChain(node) {
					return
				}
				call := node.AsCallExpression()
				ce := ast.SkipParentheses(call.Expression)

				if ce != nil && ce.Kind == ast.KindPropertyAccessExpression {
					// Upstream `node.callee.type === 'MemberExpression'`
					// rejects `OptionalMemberExpression`, so an optional
					// `i?.toString` chain on the callee is opaque too.
					if ast.IsOptionalChain(ce) {
						return
					}
					pa := ce.AsPropertyAccessExpression()
					prop := pa.Name()
					if isArrayIndex(pa.Expression, indexParamNames) && prop != nil && prop.Kind == ast.KindIdentifier && prop.AsIdentifier().Text == "toString" {
						report(node)
						return
					}
				}

				if ce != nil && ce.Kind == ast.KindIdentifier && ce.AsIdentifier().Text == "String" {
					if call.Arguments != nil && len(call.Arguments.Nodes) > 0 {
						firstArg := call.Arguments.Nodes[0]
						if isArrayIndex(firstArg, indexParamNames) {
							// Report on the unwrapped Identifier — ESTree
							// flattens parens, so upstream's `node.arguments[0]`
							// is the bare Identifier; tsgo preserves the
							// wrapping ParenthesizedExpression, so reporting
							// `firstArg` directly would widen the position
							// range relative to upstream. Skip parens to
							// match upstream's report range exactly.
							report(ast.SkipParentheses(firstArg))
						}
					}
				}
			}
		}

		// checkObjectKeyProp walks the props object passed to
		// createElement / cloneElement and runs `checkPropValue` on the
		// initializer of any property named `key`. Computed /
		// string-literal / numeric keys and spread elements are skipped
		// — matches upstream's `prop.key.name === 'key'` guard which
		// only fires for Identifier keys. SHORTHAND properties are
		// included: upstream sees `prop.key` as Identifier `key` and
		// `prop.value` as the same Identifier, so `{ key }` does match
		// when the iterator's index parameter happens to be named `key`
		// (e.g. `foo.map((bar, key) => React.cloneElement(c, { key }))`).
		// keyMatchesUpstreamIdentifier mirrors upstream's
		// `prop.key.name === 'key'` test in ESTree:
		//   - `key: ...`              (Identifier key)               → name is 'key'
		//   - `{ key }`               (Shorthand)                    → name is 'key'
		//   - `[key]: ...`            (Computed, inner is Identifier `key`) → name is 'key'
		//
		// Other key shapes (StringLiteral / NumericLiteral / `[expr]`
		// where expr is not an Identifier named `key`, PrivateIdentifier)
		// have either `prop.key.name === undefined` or a different
		// `.name`, and upstream rejects them.
		keyMatchesUpstreamIdentifier := func(keyName *ast.Node) bool {
			if keyName == nil {
				return false
			}
			// ComputedPropertyName: ESTree puts the inner expression
			// directly as `prop.key` (with `computed: true`), so an
			// Identifier `key` inside `[key]` reads `prop.key.name === 'key'`.
			if keyName.Kind == ast.KindComputedPropertyName {
				inner := keyName.AsComputedPropertyName().Expression
				return inner != nil && inner.Kind == ast.KindIdentifier && inner.AsIdentifier().Text == "key"
			}
			return keyName.Kind == ast.KindIdentifier && keyName.AsIdentifier().Text == "key"
		}

		checkObjectKeyProp := func(obj *ast.ObjectLiteralExpression, indexParamNames *indexParamLink) {
			for _, prop := range obj.Properties.Nodes {
				switch prop.Kind {
				case ast.KindPropertyAssignment:
					pa := prop.AsPropertyAssignment()
					if !keyMatchesUpstreamIdentifier(pa.Name()) {
						continue
					}
					if pa.Initializer != nil {
						checkPropValue(pa.Initializer, indexParamNames)
					}
				case ast.KindShorthandPropertyAssignment:
					// `{ key }` — both the property's name AND the
					// referenced binding are the Identifier `key`.
					// Upstream's `checkPropValue(prop.value)` runs on
					// that Identifier, which matches the index stack
					// only when the callback's index parameter is
					// itself named `key`.
					spa := prop.AsShorthandPropertyAssignment()
					nameNode := spa.Name()
					if !keyMatchesUpstreamIdentifier(nameNode) {
						continue
					}
					checkPropValue(nameNode, indexParamNames)
				}
			}
		}

		// isCreateCloneElement mirrors upstream's `isCreateCloneElement`
		// byte-for-byte:
		//
		//   - Member-access (or optional-member-access) callee:
		//     `<pragma>.createElement` / `<pragma>.cloneElement`. Parens
		//     on the pragma sub-expression are skipped (ESTree
		//     flattens), TS expression wrappers are NOT (ESLint's JS
		//     parser cannot produce them).
		//
		//   - Bare Identifier callee: ANY identifier whose binding
		//     resolves to an `import { <name> } from 'react'`
		//     ImportSpecifier (the literal string 'react' is hardcoded
		//     upstream — `pragma` setting does NOT change it). Crucially,
		//     upstream does NOT verify that the imported name is
		//     `createElement` / `cloneElement`: any react-imported name
		//     is accepted. This is technically an upstream bug, but we
		//     mirror it exactly for 1:1 parity.
		//
		// Constructions like `const { cloneElement } = React`,
		// `const cloneElement = React.cloneElement`, and
		// `const { cloneElement } = require('react')` are NOT
		// recognized — upstream's `findVariableByName` returns the
		// VariableDeclaration, whose `.type` is not `'ImportSpecifier'`.
		isCreateCloneElement := func(callee *ast.Node) bool {
			if callee == nil {
				return false
			}
			callee = ast.SkipParentheses(callee)
			if callee == nil {
				return false
			}

			if callee.Kind == ast.KindPropertyAccessExpression {
				pa := callee.AsPropertyAccessExpression()
				name := pa.Name()
				if name == nil || name.Kind != ast.KindIdentifier {
					return false
				}
				txt := name.AsIdentifier().Text
				if txt != "createElement" && txt != "cloneElement" {
					return false
				}
				obj := ast.SkipParentheses(pa.Expression)
				return obj != nil && obj.Kind == ast.KindIdentifier && obj.AsIdentifier().Text == getPragma()
			}

			if callee.Kind == ast.KindIdentifier {
				return isImportSpecifierFromReact(ruleCtx, callee)
			}

			return false
		}

		listeners := make(rule.RuleListeners, 2)
		if hasCall {
			listeners[ast.KindCallExpression] = func(node *ast.Node) {
				call := node.AsCallExpression()
				if call.Arguments == nil || len(call.Arguments.Nodes) <= 1 {
					return
				}
				props := ast.SkipParentheses(call.Arguments.Nodes[1])
				if props == nil || props.Kind != ast.KindObjectLiteralExpression {
					return
				}
				obj := props.AsObjectLiteralExpression()
				if obj.Properties == nil || len(obj.Properties.Nodes) == 0 {
					return
				}
				hasCandidateKey := false
				for _, prop := range obj.Properties.Nodes {
					switch prop.Kind {
					case ast.KindPropertyAssignment:
						pa := prop.AsPropertyAssignment()
						if keyMatchesUpstreamIdentifier(pa.Name()) && exprMayUseArrayIndex(pa.Initializer) {
							hasCandidateKey = true
						}
					case ast.KindShorthandPropertyAssignment:
						if keyMatchesUpstreamIdentifier(prop.AsShorthandPropertyAssignment().Name()) {
							hasCandidateKey = true
						}
					}
					if hasCandidateKey {
						break
					}
				}
				if !hasCandidateKey || !isCreateCloneElement(call.Expression) {
					return
				}
				indexParamNames := enclosingIndexParams(node)
				if indexParamNames == nil {
					return
				}
				checkObjectKeyProp(obj, indexParamNames)
			}
		}
		if hasJSX {
			listeners[ast.KindJsxAttribute] = func(node *ast.Node) {
				attr := node.AsJsxAttribute()
				name := attr.Name()
				if name == nil || name.Kind != ast.KindIdentifier || name.AsIdentifier().Text != "key" {
					return
				}
				init := attr.Initializer
				if init == nil || init.Kind != ast.KindJsxExpression {
					return
				}
				expr := init.AsJsxExpression().Expression
				if !exprMayUseArrayIndex(expr) {
					return
				}
				indexParamNames := enclosingIndexParams(node)
				if indexParamNames == nil {
					return
				}
				checkPropValue(expr, indexParamNames)
			}
		}
		return listeners
	},
}
