package destructuring_assignment

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	scopeAnalysis "github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

//go:embed destructuring_assignment.schema.json
var schemaJSON []byte

// sfcParam mirrors upstream's `evalParams` output: one entry per SFC parameter
// position. Either `destructuring` is true (param is an `ObjectPattern`,
// e.g. `({a, b})`) or `name` is non-empty (param is an `Identifier`,
// e.g. `props`). For other shapes (rest, default, identifier-with-default
// pattern) we leave both zero — upstream's `param.type === 'Identifier'`
// equality also misses those.
//
// `symbol` carries the binder Symbol for the parameter binding when available,
// otherwise the TypeChecker-resolved Symbol. `binderSymbol` records which
// resolver owns that identity. handleSFCUsage uses both to verify that an
// Identifier with a matching name actually refers to THIS SFC's parameter —
// without it, an inner `let props = …` shadow would be misreported as a missed
// destructure (upstream has this same false positive).
type sfcParam struct {
	destructuring bool
	name          string
	symbol        *ast.Symbol
	binderSymbol  bool
}

// sfcParamsStack mirrors upstream's `createSFCParams()` queue while storing
// entries in append order so entering an SFC does not copy the existing
// stack. `propsName` / `contextName` walk inner-to-outer for the first
// non-destructuring identifier-named param at position 0 / 1 respectively.
type sfcParamsStack struct {
	queue [][]sfcParam
}

func (s *sfcParamsStack) push(params []sfcParam) {
	s.queue = append(s.queue, params)
}

func (s *sfcParamsStack) pop() {
	if len(s.queue) > 0 {
		s.queue = s.queue[:len(s.queue)-1]
	}
}

func (s *sfcParamsStack) propsName() string {
	for i := len(s.queue) - 1; i >= 0; i-- {
		p := s.queue[i]
		if len(p) > 0 && !p[0].destructuring && p[0].name != "" {
			return p[0].name
		}
	}
	return ""
}

// propsSymbol returns the resolved Symbol of the active props parameter and
// whether it is a binder identity, matching the same entry `propsName` selects.
// It returns nil when no resolver was available or the parameter shape carries
// no Symbol.
func (s *sfcParamsStack) propsSymbol() (*ast.Symbol, bool) {
	for i := len(s.queue) - 1; i >= 0; i-- {
		p := s.queue[i]
		if len(p) > 0 && !p[0].destructuring && p[0].name != "" {
			return p[0].symbol, p[0].binderSymbol
		}
	}
	return nil, false
}

func (s *sfcParamsStack) contextName() string {
	for i := len(s.queue) - 1; i >= 0; i-- {
		p := s.queue[i]
		if len(p) > 1 && !p[1].destructuring && p[1].name != "" {
			return p[1].name
		}
	}
	return ""
}

func (s *sfcParamsStack) contextSymbol() (*ast.Symbol, bool) {
	for i := len(s.queue) - 1; i >= 0; i-- {
		p := s.queue[i]
		if len(p) > 1 && !p[1].destructuring && p[1].name != "" {
			return p[1].symbol, p[1].binderSymbol
		}
	}
	return nil, false
}

// evalParams maps a function's parameter list to upstream's
// `evalParams(node.params)` output. Only top-level shapes the rule cares about
// are recorded — `KindObjectBindingPattern` for `{a, b}` and `KindIdentifier`
// for a named parameter. Other shapes (rest element, array binding, parameters
// with type-only annotations) leave the entry zero, matching upstream's
// `param.type === 'Identifier'` / `param.type === 'ObjectPattern'` strict
// equality on the raw param node.
//
// Default-valued parameters are skipped to mirror upstream. ESTree wraps
// `(props = {})` and `({id} = {})` in an `AssignmentPattern`, whose
// `param.type` matches neither `'Identifier'` nor `'ObjectPattern'`, so
// upstream silently leaves both `destructuring` and `name` falsy. tsgo
// represents the same shapes as a `ParameterDeclaration` with a non-nil
// `Initializer`, so we explicitly skip that case to stay aligned.
//
// Rest parameters are intentionally skipped — `function Foo(...rest)` binds
// an array, and ESTree's `RestElement.type` likewise fails the strict
// equality checks above.
//
// When a reference store or TypeChecker is available, each Identifier-named
// parameter additionally carries its resolved Symbol so handleSFCUsage can
// verify that a name-matching reference actually resolves to *this* parameter
// and not an inner shadow. Prefer the parameter's binder Symbol because
// RefStore can resolve local references without a checker query.
func evalParams(params []*ast.Node, refs *rule.RefStore, tc *checker.Checker) []sfcParam {
	out := make([]sfcParam, len(params))
	for i, p := range params {
		if p == nil || p.Kind != ast.KindParameter {
			continue
		}
		pd := p.AsParameterDeclaration()
		if pd.DotDotDotToken != nil || pd.Initializer != nil {
			continue
		}
		name := pd.Name()
		if name == nil {
			continue
		}
		switch name.Kind {
		case ast.KindObjectBindingPattern:
			out[i].destructuring = true
		case ast.KindIdentifier:
			out[i].name = name.AsIdentifier().Text
			if refs != nil {
				out[i].symbol = p.Symbol()
				out[i].binderSymbol = out[i].symbol != nil
			}
			if out[i].symbol == nil && tc != nil {
				out[i].symbol = tc.GetSymbolAtLocation(name)
			}
		}
	}
	return out
}

// getEnclosingSFCComponent mirrors upstream's
// `components.get(getScope(context, node).block)` semantics — the
// **enclosing-only** check used in `VariableDeclarator` listeners.
//
// Unlike `reactutil.GetParentStatelessComponent` (which walks the entire
// ancestor chain looking for any SFC), this helper inspects only the
// nearest enclosing FunctionLike scope. If that scope is not classified
// as an SFC, returns nil — even if a further-out ancestor happens to be
// one. This matters for `const {x} = props` inside an inner non-SFC
// helper of an outer SFC: upstream's `scope.block` is the inner helper,
// `components.get(inner)` is undefined, and the rule stays silent.
func getEnclosingSFCComponent(
	node *ast.Node,
	pragma string,
	wrappers []reactutil.ComponentWrapperEntry,
	scopes scopeAnalysis.Provider,
) *ast.Node {
	for p := node.Parent; p != nil; p = p.Parent {
		if !ast.IsFunctionLike(p) {
			continue
		}
		if reactutil.IsStatelessReactComponentWithWrappers(p, pragma, nil, wrappers, scopes) {
			return p
		}
		return nil
	}
	return nil
}

// isAssignmentLHS mirrors upstream's `isAssignmentLHS(node)`: true when `node`
// is the left-hand side of a BinaryExpression with an assignment operator
// (`=`, `+=`, etc.). Used to suppress `useDestructAssignment` reports on
// `props.x = …` — the access there is a write target, not a read.
func isAssignmentLHS(node *ast.Node) bool {
	parent := node.Parent
	for parent != nil && parent.Kind == ast.KindParenthesizedExpression {
		parent = parent.Parent
	}
	if parent == nil || parent.Kind != ast.KindBinaryExpression {
		return false
	}
	bin := parent.AsBinaryExpression()
	if bin.OperatorToken == nil || !ast.IsAssignmentOperator(bin.OperatorToken.Kind) {
		return false
	}
	left := bin.Left
	for left != nil && left.Kind == ast.KindParenthesizedExpression {
		left = left.AsParenthesizedExpression().Expression
	}
	target := node
	for target != nil && target.Kind == ast.KindParenthesizedExpression {
		target = target.AsParenthesizedExpression().Expression
	}
	return left == target
}

// isOptionalMember mirrors ESTree's `node.optional` flag for member
// expressions. tsgo encodes `foo?.bar` via the `QuestionDotToken` field on
// PropertyAccessExpression / ElementAccessExpression — there is no
// `ChainExpression` wrapper.
func isOptionalMember(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindPropertyAccessExpression:
		return node.AsPropertyAccessExpression().QuestionDotToken != nil
	case ast.KindElementAccessExpression:
		return node.AsElementAccessExpression().QuestionDotToken != nil
	}
	return false
}

// isInClassProperty walks up looking for a class field (PropertyDeclaration
// in tsgo, which collapses ESTree's `ClassProperty` and `PropertyDefinition`
// into one kind). Mirrors upstream's `isInClassProperty(node)`.
func isInClassProperty(node *ast.Node) bool {
	for p := node.Parent; p != nil; p = p.Parent {
		if p.Kind == ast.KindPropertyDeclaration {
			return true
		}
	}
	return false
}

// isParentClassProperty mirrors upstream's
// `node.parent.type === 'ClassProperty' || 'PropertyDefinition'` test on the
// VariableDeclarator. For `node` = VariableDeclarator, `node.parent` is a
// VariableDeclaration, never a class field — so this guard is dead code in
// upstream and always evaluates to false. We preserve that exact behavior
// here so `ignoreClassFields` does NOT suppress `const {x} = this.props`
// reports under `'never'`. (Class-field-internal IIFE cases reach this via
// `isInClassProperty` from `handleClassUsage`, which IS a real ancestor
// walk; that path is unchanged.)
func isParentClassProperty(_ *ast.Node) bool {
	return false
}

// findEnclosingTypeQuery mirrors upstream's `findParent(n, n.type === 'TSTypeQuery')`.
// Returns true when any ancestor is a `typeof T` type query.
func findEnclosingTypeQuery(node *ast.Node) bool {
	for p := node.Parent; p != nil; p = p.Parent {
		if p.Kind == ast.KindTypeQuery {
			return true
		}
	}
	return false
}

func isTypeOnlyDecl(decl *ast.Node) bool {
	if decl == nil {
		return true
	}
	switch decl.Kind {
	case ast.KindTypeParameter,
		ast.KindInterfaceDeclaration,
		ast.KindTypeAliasDeclaration,
		ast.KindJSTypeAliasDeclaration:
		return true
	}
	return false
}

// isSoleValueDeclaration reports whether `target` is the only value-space
// declaration on `sym` (ignoring merged type-only declarations such as a
// same-named `<props>` type parameter or local `type props = ...` alias).
func isSoleValueDeclaration(sym *ast.Symbol, target *ast.Node) bool {
	if sym == nil {
		return false
	}
	foundTarget := false
	for _, decl := range sym.Declarations() {
		if isTypeOnlyDecl(decl) {
			continue
		}
		if decl != target {
			return false
		}
		foundTarget = true
	}
	return foundTarget
}

// isOnlyPropsRef reports whether `init` (the unwrapped `props` identifier in
// `const { ... } = props`) is the sole value-meaning reference to the SFC's
// `props` parameter across the entire function scope — including sibling
// parameter defaults, destructuring defaults, type queries (`typeof props.x`),
// return types, and the function body — and that `props` is not redeclared as
// a value in the body (e.g. `var props = other` or a variable-scope
// `function props() {}`). Pure type-space merges and references (such as
// `function Card<props>(props: props)`) do not count against the parameter.
//
// Prefer RefStore.References(paramSymbol), which resolves every reference in
// the file against the binder symbol without walking the AST and accurately
// excludes inner `let props = …` shadows (and rejects when `init` itself
// resolves to an inner shadow instead of `param`). Fall back to walking the
// function's type parameters, parameters, return type, and body when RefStore
// or the binder symbol is unavailable.
func isOnlyPropsRef(
	ctx rule.RuleContext,
	fn *ast.Node,
	param *ast.Node,
	paramName *ast.Node,
	init *ast.Node,
) bool {
	refs := ctx.Refs
	tc := ctx.TypeChecker

	if refs != nil && param != nil {
		if paramSymbol := param.Symbol(); paramSymbol != nil {
			if !isSoleValueDeclaration(paramSymbol, param) {
				return false
			}
			if body := reactutil.FunctionBody(fn); body != nil &&
				hasBodyFunctionDeclNamed(ctx, body, map[string]struct{}{"props": {}}) {
				return false
			}
			var valueRef *ast.Node
			for _, ref := range refs.References(paramSymbol) {
				if scope.TypeScriptReferenceMeaning(ref)&ast.SemanticMeaningValue == 0 {
					continue
				}
				if valueRef != nil {
					return false
				}
				valueRef = ref
			}
			return valueRef == init
		}
	}

	var shouldCount func(n *ast.Node) bool
	if tc != nil && paramName != nil && paramName.Kind == ast.KindIdentifier {
		if paramSymbol := tc.GetSymbolAtLocation(paramName); paramSymbol != nil {
			if !isSoleValueDeclaration(paramSymbol, param) {
				return false
			}
			if body := reactutil.FunctionBody(fn); body != nil &&
				hasBodyFunctionDeclNamed(ctx, body, map[string]struct{}{"props": {}}) {
				return false
			}
			if tc.GetSymbolAtLocation(init) != paramSymbol {
				return false
			}
			shouldCount = func(n *ast.Node) bool {
				if scope.TypeScriptReferenceMeaning(n)&ast.SemanticMeaningValue == 0 {
					return false
				}
				sym := tc.GetSymbolAtLocation(n)
				return sym != nil && sym == paramSymbol
			}
		}
	}
	if shouldCount == nil {
		shouldCount = func(n *ast.Node) bool {
			return scope.IsReferenceIdentifier(n) &&
				scope.TypeScriptReferenceMeaning(n)&ast.SemanticMeaningValue != 0
		}
	}

	foundOther := false
	var walk func(n *ast.Node) bool
	walk = func(n *ast.Node) bool {
		if foundOther || n == nil || n == init || n == paramName {
			return false
		}
		if n.Kind == ast.KindIdentifier && n.AsIdentifier().Text == "props" && shouldCount(n) {
			foundOther = true
			return true
		}
		n.ForEachChild(walk)
		return foundOther
	}

	if typeParams := fn.TypeParameterList(); typeParams != nil {
		for _, tp := range typeParams.Nodes {
			walk(tp)
			if foundOther {
				return false
			}
		}
	}
	for _, p := range reactutil.FunctionParameters(fn) {
		walk(p)
		if foundOther {
			return false
		}
	}
	if retType := fn.Type(); retType != nil {
		walk(retType)
		if foundOther {
			return false
		}
	}
	if body := reactutil.FunctionBody(fn); body != nil {
		body.ForEachChild(walk)
	}
	return !foundOther
}

func hasCommentAroundRange(ctx rule.RuleContext, outer, inner core.TextRange) bool {
	if ctx.Comments != nil {
		return ctx.Comments.HasInRange(outer.Pos(), inner.Pos()) ||
			ctx.Comments.HasInRange(inner.End(), outer.End())
	}
	if outer.Pos() >= inner.Pos() && inner.End() >= outer.End() {
		return false
	}
	comments := utils.CollectSourceFileComments(ctx.SourceFile)
	return utils.HasCommentInSpan(comments, outer.Pos(), inner.Pos()) ||
		utils.HasCommentInSpan(comments, inner.End(), outer.End())
}

// canSafelyHoistBindingPattern reports whether moving `pattern` from the
// function body into the first parameter position preserves both syntax and
// runtime/scope semantics:
//   - No duplicate parameter names exist across `pattern` and all sibling
//     parameters (a binding pattern makes the parameter list non-simple,
//     forbidding duplicate parameter names even in sloppy mode).
//   - For `var` destructuring, no bound name is redeclared elsewhere in the
//     function (e.g. `var a` or `function a() {}`), and no default expression
//     self- or forward-references a binding in `pattern` (which would change
//     from `undefined` to a TDZ ReferenceError in parameter scope).
//   - No value reference in the signature (first param initializer/type,
//     sibling params, return type, type parameters) shares a name bound by
//     `pattern` (hoisting would capture an outer reference or introduce TDZ /
//     TS7022).
//   - No default initializer, computed property key, or method/accessor
//     decorator inside `pattern` uses `await` / `yield` directly.
//   - No reference identifier inside `pattern` resolves to a declaration inside
//     `body` outside `pattern` itself (parameter scope cannot see body locals).
//     Fails closed when `refs` is nil and `pattern` contains any reference.
func canSafelyHoistBindingPattern(
	ctx rule.RuleContext,
	sfcComp *ast.Node,
	pd *ast.ParameterDeclaration,
	otherParams []*ast.Node,
	pattern *ast.Node,
	body *ast.Node,
	isVar bool,
) bool {
	refs := ctx.Refs
	seen := make(map[string]struct{})
	patternNames := make(map[string]struct{})
	hasConflict := false
	utils.CollectBindingNames(pattern, func(bindingNode *ast.Node, name string) {
		if _, exists := seen[name]; exists {
			hasConflict = true
		}
		seen[name] = struct{}{}
		patternNames[name] = struct{}{}
		if isVar && bindingNode != nil && bindingNode.Parent != nil {
			if sym := bindingNode.Parent.Symbol(); sym != nil && !isSoleValueDeclaration(sym, bindingNode.Parent) {
				hasConflict = true
			}
		}
	})
	for _, p := range otherParams {
		if p != nil && p.Kind == ast.KindParameter {
			utils.CollectBindingNames(p.AsParameterDeclaration().Name(), func(_ *ast.Node, name string) {
				if _, exists := seen[name]; exists {
					hasConflict = true
				}
				seen[name] = struct{}{}
			})
		}
	}
	if hasConflict {
		return false
	}
	// TypeScript's binder creates a separate symbol when a `function`
	// declaration conflicts with a `var` binding, so `sym.Declarations()`
	// alone misses `var { a } = props; function a() {}`.
	if isVar && len(patternNames) > 0 && hasBodyFunctionDeclNamed(ctx, body, patternNames) {
		return false
	}

	if len(patternNames) > 0 && signatureReferencesAnyName(sfcComp, pd, otherParams, patternNames, refs) {
		return false
	}

	unsafe := false
	var walk func(n *ast.Node) bool
	walk = func(n *ast.Node) bool {
		if unsafe || n == nil {
			return false
		}
		// Nested functions create their own await/yield boundary, except
		// computed property keys and method/accessor decorators which evaluate
		// in the enclosing parameter scope.
		if ast.IsFunctionLike(n) {
			computedKey := n.Name()
			n.ForEachChild(func(child *ast.Node) bool {
				if unsafe {
					return true
				}
				if child.Kind == ast.KindDecorator ||
					(child == computedKey && child.Kind == ast.KindComputedPropertyName) {
					walk(child)
					return unsafe
				}
				checkBodyRefsInNode(child, body, pattern, refs, isVar, &unsafe)
				return unsafe
			})
			return unsafe
		}
		if n.Kind == ast.KindAwaitExpression || n.Kind == ast.KindYieldExpression {
			unsafe = true
			return true
		}
		if scope.IsReferenceIdentifier(n) {
			if refs == nil || resolvesToUnsafeBodyLocal(n, body, pattern, refs, isVar) {
				unsafe = true
				return true
			}
		}
		n.ForEachChild(walk)
		return unsafe
	}
	pattern.ForEachChild(walk)
	return !unsafe
}

// isLocallyBoundInside reports whether `id` resolves strictly to value
// declarations nested inside `subRoot` (e.g. a callback parameter or local
// inside `format = (title: string) => title.trim()`). Such references are
// already shadowed inside `subRoot` and cannot be captured by hoisting a
// binding into the enclosing component's parameter list. Fails closed when
// `refs` is nil or `id` does not resolve strictly inside `subRoot`.
func isLocallyBoundInside(id, subRoot *ast.Node, refs *rule.RefStore) bool {
	if refs == nil || subRoot == nil {
		return false
	}
	sym := refs.ResolveInFile(id)
	if sym == nil {
		return false
	}
	foundValueDecl := false
	for _, decl := range sym.Declarations() {
		if isTypeOnlyDecl(decl) {
			continue
		}
		if decl == subRoot || decl.Pos() < subRoot.Pos() || decl.End() > subRoot.End() {
			return false
		}
		foundValueDecl = true
	}
	return foundValueDecl
}

func signatureReferencesAnyName(
	sfcComp *ast.Node,
	pd *ast.ParameterDeclaration,
	otherParams []*ast.Node,
	names map[string]struct{},
	refs *rule.RefStore,
) bool {
	captured := false
	walkSubRoot := func(subRoot *ast.Node) {
		if captured || subRoot == nil {
			return
		}
		var walk func(n *ast.Node) bool
		walk = func(n *ast.Node) bool {
			if captured || n == nil {
				return false
			}
			if scope.IsReferenceIdentifier(n) &&
				scope.TypeScriptReferenceMeaning(n)&ast.SemanticMeaningValue != 0 {
				if _, ok := names[n.AsIdentifier().Text]; ok && !isLocallyBoundInside(n, subRoot, refs) {
					captured = true
					return true
				}
			}
			n.ForEachChild(walk)
			return captured
		}
		walk(subRoot)
	}

	walkSubRoot(pd.Initializer)
	walkSubRoot(pd.Type)
	for _, p := range otherParams {
		walkSubRoot(p)
	}
	walkSubRoot(sfcComp.Type())
	if typeParams := sfcComp.TypeParameterList(); typeParams != nil {
		for _, tp := range typeParams.Nodes {
			walkSubRoot(tp)
		}
	}
	return captured
}

func checkBodyRefsInNode(node, body, pattern *ast.Node, refs *rule.RefStore, isVar bool, unsafe *bool) {
	var walk func(n *ast.Node) bool
	walk = func(n *ast.Node) bool {
		if *unsafe || n == nil {
			return false
		}
		if scope.IsReferenceIdentifier(n) {
			if refs == nil || resolvesToUnsafeBodyLocal(n, body, pattern, refs, isVar) {
				*unsafe = true
				return true
			}
		}
		n.ForEachChild(walk)
		return *unsafe
	}
	walk(node)
}

// hasBodyFunctionDeclNamed reports whether `body` declares a function named in
// `names` that can bind in the enclosing function's variable scope. In strict
// mode (ESM modules, class bodies, `"use strict"`), only direct top-level
// `FunctionDeclaration` statements in `body.Statements()` bind in variable
// scope; nested blocks are only descended in sloppy mode for Annex B block
// functions.
func hasBodyFunctionDeclNamed(ctx rule.RuleContext, body *ast.Node, names map[string]struct{}) bool {
	if body == nil {
		return false
	}
	if ctx.SourceFile != nil &&
		utils.IsInStrictModeWithSourceType(body, ctx.SourceFile, ctx.LanguageOptions.EffectiveSourceType()) {
		for _, stmt := range body.Statements() {
			if stmt != nil && stmt.Kind == ast.KindFunctionDeclaration {
				if name := stmt.Name(); name != nil && name.Kind == ast.KindIdentifier {
					if _, ok := names[name.AsIdentifier().Text]; ok {
						return true
					}
				}
			}
		}
		return false
	}

	found := false
	var walk func(n *ast.Node) bool
	walk = func(n *ast.Node) bool {
		if found || n == nil {
			return false
		}
		if n.Kind == ast.KindFunctionDeclaration {
			if name := n.Name(); name != nil && name.Kind == ast.KindIdentifier {
				if _, ok := names[name.AsIdentifier().Text]; ok {
					found = true
					return true
				}
			}
			return false
		}
		if ast.IsFunctionLike(n) || ast.IsClassLike(n) {
			return false
		}
		n.ForEachChild(walk)
		return found
	}
	body.ForEachChild(walk)
	return found
}

func resolvesToUnsafeBodyLocal(id, body, pattern *ast.Node, refs *rule.RefStore, isVar bool) bool {
	sym := refs.ResolveInFile(id)
	if sym == nil {
		return false
	}
	for _, decl := range sym.Declarations() {
		if decl == nil {
			continue
		}
		if decl.Pos() >= body.Pos() && decl.End() <= body.End() {
			if decl.Pos() < pattern.Pos() || decl.End() > pattern.End() {
				return true
			}
			// For `var` destructuring, self-references (`var { a = a }`) and
			// forward-references (`var { a = b, b = 1 }`) evaluate to
			// `undefined` in the body but throw TDZ ReferenceError once hoisted
			// into a parameter list. Backward-references (`var { a, b = a }`)
			// have `decl.End() < id.Pos()` and remain valid.
			if isVar && decl.End() >= id.Pos() {
				return true
			}
		}
	}
	return false
}

func buildDestructureInSignatureFixes(
	ctx rule.RuleContext,
	sfcComp *ast.Node,
	params []*ast.Node,
	pd *ast.ParameterDeclaration,
	paramName *ast.Node,
	varDecl *ast.Node,
	vd *ast.VariableDeclaration,
	pattern *ast.Node,
) []rule.RuleFix {
	// Optional parameters (`props?: T` / `props?`) cannot use a binding
	// pattern without removing `?`, which changes the function's TypeScript
	// call arity (TS2554 / TS2322).
	if pd.QuestionToken != nil {
		return nil
	}
	if pd.Modifiers() != nil && len(pd.Modifiers().Nodes) > 0 {
		return nil
	}
	if vd.Type != nil {
		return nil
	}
	if varDecl.Parent == nil || varDecl.Parent.Kind != ast.KindVariableDeclarationList {
		return nil
	}
	list := varDecl.Parent
	if ast.IsVarUsing(list) || ast.IsVarAwaitUsing(list) {
		return nil
	}
	if list.Parent == nil || list.Parent.Kind != ast.KindVariableStatement {
		return nil
	}
	stmt := list.Parent
	if stmt.Modifiers() != nil && len(stmt.Modifiers().Nodes) > 0 {
		return nil
	}
	body := reactutil.FunctionBody(sfcComp)
	if body == nil || body.Kind != ast.KindBlock || stmt.Parent != body {
		return nil
	}
	// Only hoist when the destructuring statement is the very first statement
	// in the function body and the very first declarator in its declaration
	// list. This guarantees evaluation order is preserved (no hoisting past
	// early returns, guards, side effects, `var` pre-reads, or `"use strict"`
	// prologues) and eliminates all ASI-merge hazards with preceding statements.
	bodyStmts := body.Statements()
	if len(bodyStmts) == 0 || bodyStmts[0] != stmt {
		return nil
	}
	decls := list.AsVariableDeclarationList().Declarations.Nodes
	if len(decls) == 0 || decls[0] != varDecl {
		return nil
	}

	sf := ctx.SourceFile
	// Removing the sole first statement promotes `bodyStmts[1:]` to the start
	// of the function body; reject if that promotes a `"use strict"` directive
	// into a function with a non-simple parameter list (TS1347 / ES2015).
	if len(decls) == 1 && binder.FindUseStrictPrologue(sf, bodyStmts[1:]) != nil {
		return nil
	}
	isVar := list.Flags&ast.NodeFlagsBlockScoped == 0
	if !canSafelyHoistBindingPattern(ctx, sfcComp, pd, params[1:], pattern, body, isVar) {
		return nil
	}

	replaceRange := utils.TrimNodeTextRange(sf, paramName)
	patternText := utils.TrimmedNodeText(sf, pattern)
	if utils.IsParenlessArrowFunction(sfcComp) {
		patternText = "(" + patternText + ")"
	}

	patternRange := utils.TrimNodeTextRange(sf, pattern)

	var removeFix rule.RuleFix
	if len(decls) == 1 {
		removeRange := utils.TrimNodeTextRange(sf, stmt)
		if hasCommentAroundRange(ctx, removeRange, patternRange) {
			return nil
		}
		removeFix = rule.RuleFixRemoveRange(removeRange)
	} else {
		nodeStart := utils.TrimNodeTextRange(sf, varDecl).Pos()
		nextStart := utils.TrimNodeTextRange(sf, decls[1]).Pos()
		removeRange := core.NewTextRange(nodeStart, nextStart)
		if hasCommentAroundRange(ctx, removeRange, patternRange) {
			return nil
		}
		replacement := ""
		if prevTok, hasPrev := utils.PreviousTokenBefore(sf, list, nodeStart); hasPrev && prevTok.End == nodeStart {
			if nextTok, hasNext := utils.TokenAtOrAfter(sf, nextStart); hasNext &&
				!utils.CanTokenTextsBeAdjacent(prevTok.Text, nextTok.Text) {
				replacement = " "
			}
		}
		removeFix = rule.RuleFixReplaceRange(removeRange, replacement)
	}

	return []rule.RuleFix{
		rule.RuleFixReplaceRange(replaceRange, patternText),
		removeFix,
	}
}

type ruleOptions struct {
	configuration          string
	ignoreClassFields      bool
	destructureInSignature string
}

// buildSFCMatcher returns a `(receiver, paramSymbol) → bool` closure used by
// handleSFCUsage. The closure is constructed ONCE per rule invocation based
// on whether binder-backed references or a TypeChecker are available:
//
//   - `refs != nil && binderSymbol` → compares the binder Symbol carried by
//     the parameter against RefStore.Resolve(receiver), avoiding repeated
//     checker queries. A missing binder Symbol safely falls back to checker.
//
//   - `refs == nil && tc != nil` → compares checker Symbols. A
//     name-matching but scope-shadowed reference is correctly rejected.
//     `paramSymbol == nil` (Symbol resolution failed at push time) falls
//     back to "accept" so a transient resolver miss never suppresses a
//     legitimate report.
//
//   - neither available → returns a closure that always answers true. The
//     caller's name comparison alone gates the report, matching upstream's
//     name-only behavior.
func buildSFCMatcher(
	refs *rule.RefStore,
	tc *checker.Checker,
) func(obj *ast.Node, paramSymbol *ast.Symbol, binderSymbol bool) bool {
	if refs != nil {
		return func(obj *ast.Node, paramSymbol *ast.Symbol, binderSymbol bool) bool {
			if paramSymbol == nil {
				return true
			}
			if binderSymbol {
				return refs.Resolve(obj) == paramSymbol
			}
			if tc == nil {
				return true
			}
			sym := tc.GetSymbolAtLocation(obj)
			return sym != nil && sym == paramSymbol
		}
	}
	if tc == nil {
		return func(_ *ast.Node, _ *ast.Symbol, _ bool) bool { return true }
	}
	return func(obj *ast.Node, paramSymbol *ast.Symbol, _ bool) bool {
		if paramSymbol == nil {
			return true
		}
		sym := tc.GetSymbolAtLocation(obj)
		return sym != nil && sym == paramSymbol
	}
}

func isPlainIdentParam(p *ast.Node) bool {
	if p == nil || p.Kind != ast.KindParameter {
		return false
	}
	pd := p.AsParameterDeclaration()
	if pd.DotDotDotToken != nil || pd.Initializer != nil {
		return false
	}
	name := pd.Name()
	return name != nil && name.Kind == ast.KindIdentifier && name.AsIdentifier().Text != ""
}

func isDestructuredParam(p *ast.Node) bool {
	if p == nil || p.Kind != ast.KindParameter {
		return false
	}
	pd := p.AsParameterDeclaration()
	if pd.DotDotDotToken != nil || pd.Initializer != nil {
		return false
	}
	name := pd.Name()
	return name != nil && name.Kind == ast.KindObjectBindingPattern
}

var defaultRuleOptions = ruleOptions{
	configuration:          "always",
	ignoreClassFields:      false,
	destructureInSignature: "ignore",
}

// parseOptions handles both the array-wrapped shape the rule_tester emits
// (`["always", {...}]`) and the bare-string / bare-object shapes the CLI
// can deliver after `internal/config/config.go` unwraps a single-option
// array. Defaults: `configuration="always"`, `ignoreClassFields=false`,
// `destructureInSignature="ignore"` — matching upstream.
func parseOptions(ctx rule.RuleContext, options []any) ruleOptions {
	if len(options) == 0 {
		return defaultRuleOptions
	}
	return rule.CachedByOptions(ctx, options, func() ruleOptions {
		opts := defaultRuleOptions
		if s, ok := options[0].(string); ok {
			opts.configuration = s
		}
		if len(options) > 1 {
			if m, ok := options[1].(map[string]interface{}); ok {
				opts.ignoreClassFields, _ = m["ignoreClassFields"].(bool)
				if v, ok := m["destructureInSignature"].(string); ok {
					opts.destructureInSignature = v
				}
			}
		}
		return opts
	})
}

var DestructuringAssignmentRule = rule.Rule{
	Name:   "react/destructuring-assignment",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(ctx, options)
		if opts.configuration != "always" && opts.configuration != "never" {
			return nil
		}
		return runDestructuringAssignment(ctx, opts)
	},
}

func runDestructuringAssignment(ctx rule.RuleContext, opts ruleOptions) rule.RuleListeners {
	settings := reactutil.GetReactSettings(ctx)
	pragma := settings.EffectivePragma(ctx)
	createClass := settings.CreateClass
	wrappers := settings.ComponentWrappers(pragma)
	scopes := scopeAnalysis.For(ctx)

	reportUseDestruct := func(node *ast.Node, t string) {
		ctx.ReportNode(node, rule.RuleMessage{
			Id:          "useDestructAssignment",
			Description: "Must use destructuring " + t + " assignment",
			Data:        map[string]string{"type": t},
		})
	}

	reportNoDestruct := func(node *ast.Node, t string) {
		ctx.ReportNode(node, rule.RuleMessage{
			Id:          "noDestructAssignment",
			Description: "Must never use destructuring " + t + " assignment",
			Data:        map[string]string{"type": t},
		})
	}

	if opts.configuration == "never" {
		// In `never` mode, only an SFC with a destructured param at index 0
		// or 1 can report from the function listener, and member accesses /
		// QualifiedName / function exit listeners are completely inactive.
		handleStatelessNever := func(node *ast.Node) {
			if node.Kind == ast.KindMethodDeclaration && (node.Parent == nil || node.Parent.Kind != ast.KindObjectLiteralExpression) {
				return
			}
			rawParams := reactutil.FunctionParameters(node)
			hasDestruct0 := len(rawParams) > 0 && isDestructuredParam(rawParams[0])
			hasDestruct1 := !hasDestruct0 && len(rawParams) > 1 && isDestructuredParam(rawParams[1])
			if !hasDestruct0 && !hasDestruct1 {
				return
			}
			if !reactutil.IsStatelessReactComponentWithWrappers(node, pragma, nil, wrappers, scopes) {
				return
			}
			if hasDestruct0 {
				ctx.ReportNode(node, rule.RuleMessage{
					Id:          "noDestructPropsInSFCArg",
					Description: "Must never use destructuring props assignment in SFC argument",
				})
			} else {
				ctx.ReportNode(node, rule.RuleMessage{
					Id:          "noDestructContextInSFCArg",
					Description: "Must never use destructuring context assignment in SFC argument",
				})
			}
		}

		return rule.RuleListeners{
			ast.KindFunctionDeclaration: handleStatelessNever,
			ast.KindFunctionExpression:  handleStatelessNever,
			ast.KindArrowFunction:       handleStatelessNever,
			ast.KindMethodDeclaration:   handleStatelessNever,
			ast.KindVariableDeclaration: func(node *ast.Node) {
				vd := node.AsVariableDeclaration()
				if vd.Initializer == nil {
					return
				}
				name := vd.Name()
				if name == nil || name.Kind != ast.KindObjectBindingPattern {
					return
				}
				init := ast.SkipParentheses(vd.Initializer)
				switch init.Kind {
				case ast.KindIdentifier:
					nm := init.AsIdentifier().Text
					if nm == "props" || nm == "context" {
						// Mirror upstream's `components.get(getScope(context,
						// node).block)`: enclosing-only semantics. An inner
						// non-SFC helper of an outer SFC must stay silent.
						if getEnclosingSFCComponent(node, pragma, wrappers, scopes) != nil {
							reportNoDestruct(node, nm)
						}
					}
				case ast.KindPropertyAccessExpression:
					pa := init.AsPropertyAccessExpression()
					if ast.SkipParentheses(pa.Expression).Kind == ast.KindThisKeyword {
						propName := reactutil.EsTreeName(pa.Name())
						if (propName == "props" || propName == "context" || propName == "state") &&
							(!opts.ignoreClassFields || !isParentClassProperty(node)) {
							// Mirror upstream's scope-based class-or-SFC fallback.
							// The stateless tail intentionally reports the legal but
							// nonsensical `const {x} = this.props` inside an SFC.
							if reactutil.GetParentReactComponentScopeBasedOrStateless(node, pragma, createClass, wrappers, scopes) != nil {
								reportNoDestruct(node, propName)
							}
						}
					}
				}
			},
		}
	}

	// `always` mode.
	stack := &sfcParamsStack{}
	var stackNodes []*ast.Node

	// Pop exited SFC ancestors lazily using AST span containment rather than
	// registering per-function exit listeners, keeping the linter on its
	// enter-only traversal fast path.
	pruneStack := func(node *ast.Node) {
		for n := len(stackNodes); n > 0; n = len(stackNodes) {
			top := stackNodes[n-1]
			if node.Pos() >= top.Pos() && node.Pos() < top.End() && node.End() <= top.End() {
				break
			}
			stackNodes = stackNodes[:n-1]
			stack.pop()
		}
	}

	// handleStatelessComponent enters an SFC: in `always` mode, an entry on
	// `stack` is only ever read when param 0 or param 1 is a plain
	// identifier (non-rest, non-default). Gate component classification on
	// that cheap param shape first to skip 0-arg callbacks and already-
	// destructured components.
	handleStatelessComponent := func(node *ast.Node) {
		if node.Kind == ast.KindMethodDeclaration && (node.Parent == nil || node.Parent.Kind != ast.KindObjectLiteralExpression) {
			return
		}
		rawParams := reactutil.FunctionParameters(node)
		hasIdentParam := (len(rawParams) > 0 && isPlainIdentParam(rawParams[0])) ||
			(len(rawParams) > 1 && isPlainIdentParam(rawParams[1]))
		if !hasIdentParam {
			return
		}
		if !reactutil.IsStatelessReactComponentWithWrappers(node, pragma, nil, wrappers, scopes) {
			return
		}
		if len(stackNodes) > 0 {
			pruneStack(node)
		}
		evalLen := min(len(rawParams), 2)
		params := evalParams(rawParams[:evalLen], ctx.Refs, ctx.TypeChecker)
		stack.push(params)
		stackNodes = append(stackNodes, node)
	}

	// matchesSFCParam returns true when the receiver Identifier `obj`
	// (name-matched by the caller) actually refers to the SFC parameter
	// recorded with `paramSymbol`.
	matchesSFCParam := buildSFCMatcher(ctx.Refs, ctx.TypeChecker)

	// handleSFCUsage reports `props.X` / `context.X` accesses on `always`
	// mode. The receiver must be a bare Identifier matching the active
	// `propsName` / `contextName`; `(props).x` is unwrapped via
	// SkipParentheses (tsgo preserves what ESTree flattens).
	// Optional-chain accesses (`props?.x`) do NOT trigger — upstream's
	// `!node.optional` guard.
	handleSFCUsage := func(node *ast.Node) {
		propsName := stack.propsName()
		contextName := stack.contextName()
		if propsName == "" && contextName == "" {
			return
		}
		var objNode *ast.Node
		switch node.Kind {
		case ast.KindPropertyAccessExpression:
			objNode = node.AsPropertyAccessExpression().Expression
		case ast.KindElementAccessExpression:
			objNode = node.AsElementAccessExpression().Expression
		default:
			return
		}
		obj := ast.SkipParentheses(objNode)
		if obj.Kind != ast.KindIdentifier {
			return
		}
		objName := obj.AsIdentifier().Text
		if isAssignmentLHS(node) || isOptionalMember(node) {
			return
		}

		matched := false
		if propsName != "" && objName == propsName {
			paramSymbol, binderSymbol := stack.propsSymbol()
			matched = matchesSFCParam(obj, paramSymbol, binderSymbol)
		} else if contextName != "" && objName == contextName {
			paramSymbol, binderSymbol := stack.contextSymbol()
			matched = matchesSFCParam(obj, paramSymbol, binderSymbol)
		}
		if !matched {
			return
		}
		reportUseDestruct(node, objName)
	}

	// handleClassUsage reports `this.props.X` / `this.state.X` /
	// `this.context.X` accesses on `always` mode. The receiver chain must
	// match exactly: outer member's object is itself a member with `this`
	// as its receiver and one of the three known property names. Other
	// `this.X.Y` shapes are left alone.
	handleClassUsage := func(node *ast.Node) {
		var objNode *ast.Node
		switch node.Kind {
		case ast.KindPropertyAccessExpression:
			objNode = node.AsPropertyAccessExpression().Expression
		case ast.KindElementAccessExpression:
			objNode = node.AsElementAccessExpression().Expression
		default:
			return
		}
		obj := ast.SkipParentheses(objNode)
		if obj.Kind != ast.KindPropertyAccessExpression {
			return
		}
		inner := obj.AsPropertyAccessExpression()
		if ast.SkipParentheses(inner.Expression).Kind != ast.KindThisKeyword {
			return
		}
		name := reactutil.EsTreeName(inner.Name())
		if name != "props" && name != "state" && name != "context" {
			return
		}
		if isAssignmentLHS(node) {
			return
		}
		if opts.ignoreClassFields && isInClassProperty(node) {
			return
		}
		if reactutil.GetParentReactComponentScopeBasedOrStateless(node, pragma, createClass, wrappers, scopes) == nil {
			return
		}
		reportUseDestruct(node, name)
	}

	memberExprListener := func(node *ast.Node) {
		if len(stackNodes) > 0 {
			pruneStack(node)
			if len(stack.queue) > 0 {
				handleSFCUsage(node)
			}
		}
		handleClassUsage(node)
	}

	listeners := rule.RuleListeners{
		// MethodDeclaration is included so object-literal shorthand
		// methods (`{ Foo(props) {...} }`) participate in the SFC stack
		// — ESTree wraps these as FunctionExpression, tsgo doesn't.
		// `IsStatelessReactComponent`'s MethodDeclaration arm then
		// classifies them when the parent is ObjectLiteralExpression and
		// the key is a capitalized Identifier returning JSX.
		ast.KindFunctionDeclaration: handleStatelessComponent,
		ast.KindFunctionExpression:  handleStatelessComponent,
		ast.KindArrowFunction:       handleStatelessComponent,
		ast.KindMethodDeclaration:   handleStatelessComponent,

		ast.KindPropertyAccessExpression: memberExprListener,
		ast.KindElementAccessExpression:  memberExprListener,

		// Upstream `TSQualifiedName` listener: report `typeof props.X` in
		// SFC `always` mode. Only the leftmost QualifiedName in a chain
		// matches (its `Left` is an Identifier); outer wrappers in
		// `props.a.b` have a QualifiedName as `Left` and are skipped.
		ast.KindQualifiedName: func(node *ast.Node) {
			if len(stackNodes) == 0 {
				return
			}
			pruneStack(node)
			if len(stack.queue) == 0 {
				return
			}
			qn := node.AsQualifiedName()
			if qn.Left == nil || qn.Left.Kind != ast.KindIdentifier {
				return
			}
			propsName := stack.propsName()
			if propsName == "" || qn.Left.AsIdentifier().Text != propsName {
				return
			}
			if !findEnclosingTypeQuery(node) {
				return
			}
			reportUseDestruct(node, "props")
		},
	}

	if opts.destructureInSignature == "always" {
		listeners[ast.KindVariableDeclaration] = func(node *ast.Node) {
			vd := node.AsVariableDeclaration()
			if vd.Initializer == nil {
				return
			}
			name := vd.Name()
			if name == nil || name.Kind != ast.KindObjectBindingPattern {
				return
			}
			init := ast.SkipParentheses(vd.Initializer)
			if init.Kind != ast.KindIdentifier || init.AsIdentifier().Text != "props" {
				return
			}
			sfcComp := getEnclosingSFCComponent(node, pragma, wrappers, scopes)
			if sfcComp == nil {
				return
			}
			params := reactutil.FunctionParameters(sfcComp)
			if len(params) == 0 {
				return
			}
			param := params[0]
			if param == nil || param.Kind != ast.KindParameter {
				return
			}
			pd := param.AsParameterDeclaration()
			if pd.DotDotDotToken != nil {
				return
			}
			paramName := pd.Name()
			// SFC's first parameter must be an Identifier literally
			// named `props` for this gate to apply.
			if paramName == nil || paramName.Kind != ast.KindIdentifier ||
				paramName.AsIdentifier().Text != "props" {
				return
			}
			// Verify `init` is the sole reference to the `props`
			// parameter across the entire function scope (parameters,
			// return type, and body), excluding inner shadows.
			if !isOnlyPropsRef(ctx, sfcComp, param, paramName, init) {
				return
			}

			ctx.ReportNodeWithDeferredFixes(node, rule.RuleMessage{
				Id:          "destructureInSignature",
				Description: "Must destructure props in the function signature.",
			}, func() []rule.RuleFix {
				return buildDestructureInSignatureFixes(ctx, sfcComp, params, pd, paramName, node, vd, name)
			})
		}
	}

	return listeners
}
