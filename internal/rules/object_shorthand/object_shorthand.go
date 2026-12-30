package object_shorthand

import (
	_ "embed"
	"regexp"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
)

//go:embed object_shorthand.schema.json
var schemaJSON []byte

// https://eslint.org/docs/latest/rules/object-shorthand

// Option modes.
const (
	modeAlways             = "always"
	modeNever              = "never"
	modeMethods            = "methods"
	modeProperties         = "properties"
	modeConsistent         = "consistent"
	modeConsistentAsNeeded = "consistent-as-needed"
)

var jsdocStarRegex = regexp.MustCompile(`^\s*\*`)

type options struct {
	apply                     string
	ignoreConstructors        bool
	methodsIgnorePattern      *esregexp.RegExp
	avoidQuotes               bool
	avoidExplicitReturnArrows bool
}

var defaultOptions = options{apply: modeAlways}

func parseOptions(ctx rule.RuleContext, opts []any) options {
	if len(opts) == 0 {
		return defaultOptions
	}
	return rule.CachedByOptions(ctx, opts, func() options {
		o := options{apply: modeAlways}

		if s, ok := opts[0].(string); ok {
			o.apply = s
		}
		if len(opts) > 1 {
			if m, ok := opts[1].(map[string]interface{}); ok {
				applyObjectOptions(&o, m)
			}
		}

		return o
	})
}

func applyObjectOptions(o *options, m map[string]interface{}) {
	if v, ok := m["ignoreConstructors"].(bool); ok {
		o.ignoreConstructors = v
	}
	if v, ok := m["avoidQuotes"].(bool); ok {
		o.avoidQuotes = v
	}
	if v, ok := m["avoidExplicitReturnArrows"].(bool); ok {
		o.avoidExplicitReturnArrows = v
	}
	if v, ok := m["methodsIgnorePattern"].(string); ok && v != "" {
		// ECMAScript + Unicode mirrors upstream's `new RegExp(pattern, "u")`,
		// so lookaround, backreferences and `\p{...}` behave the same as in the
		// original rule (Go's RE2-based `regexp` supports none of them).
		// Upstream throws at rule-load time on an invalid pattern; rslint's
		// equivalent fail-fast surface is config validation, where the schema's
		// `format: "regex"` on methodsIgnorePattern rejects the config before
		// linting starts - so the compile-error branch here is only defensive.
		if re, err := esregexp.Compile(v, "u"); err == nil {
			o.methodsIgnorePattern = re
		}
	}
}

// isStringLiteralKey reports whether the property name node is a string
// literal (e.g. `'foo'`), including the computed form `['foo']`. Mirrors
// ESLint's `isStringLiteral(node.key)` check, which operates on the Literal
// node itself regardless of `node.computed`.
func isStringLiteralKey(nameNode *ast.Node) bool {
	if nameNode == nil {
		return false
	}
	if nameNode.Kind == ast.KindStringLiteral {
		return true
	}
	if nameNode.Kind == ast.KindComputedPropertyName {
		if expr := nameNode.AsComputedPropertyName().Expression; expr != nil {
			return expr.Kind == ast.KindStringLiteral
		}
	}
	return false
}

// propertyKind categorizes an object literal property for the purposes of
// this rule.
type propertyKind int

const (
	propKindOther           propertyKind = iota // getter/setter/spread - skip
	propKindLongformProp                        // { a: b }
	propKindLongformMethod                      // { a: function() {} } or { a: () => {} }
	propKindShorthandProp                       // { a }
	propKindShorthandMethod                     // { a() {} }
)

// propertyValue returns a PropertyAssignment's initializer with any
// enclosing parentheses stripped. ESLint's parser discards parentheses by
// default, so rules written against its AST reference `node.value` directly
// as an Identifier / FunctionExpression / ArrowFunction. tsgo preserves
// parentheses as `ParenthesizedExpression` nodes, so every check that looks
// at the value's shape must go through this unwrap first — otherwise code
// like `{a: (a)}` or `{a: (function(){})}` silently escapes the rule.
func propertyValue(pa *ast.PropertyAssignment) *ast.Node {
	if pa == nil || pa.Initializer == nil {
		return nil
	}
	return ast.SkipParentheses(pa.Initializer)
}

func classify(node *ast.Node) propertyKind {
	switch node.Kind {
	case ast.KindGetAccessor, ast.KindSetAccessor, ast.KindSpreadAssignment:
		return propKindOther
	case ast.KindShorthandPropertyAssignment:
		return propKindShorthandProp
	case ast.KindMethodDeclaration:
		return propKindShorthandMethod
	case ast.KindPropertyAssignment:
		value := propertyValue(node.AsPropertyAssignment())
		if value == nil {
			return propKindOther
		}
		switch value.Kind {
		case ast.KindFunctionExpression, ast.KindArrowFunction:
			return propKindLongformMethod
		}
		return propKindLongformProp
	}
	return propKindOther
}

// canHaveShorthand reports whether a property can have a shorthand form.
// Getters, setters and spread elements cannot.
func canHaveShorthand(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindGetAccessor, ast.KindSetAccessor, ast.KindSpreadAssignment:
		return false
	}
	return true
}

func isShorthandKind(k propertyKind) bool {
	return k == propKindShorthandProp || k == propKindShorthandMethod
}

// isRedundantLongform reports whether a PropertyAssignment could be rewritten
// as a shorthand — i.e. its key and value carry the same name.
func isRedundantLongform(node *ast.Node) bool {
	if node.Kind == ast.KindMethodDeclaration {
		return true
	}
	if node.Kind == ast.KindPropertyAssignment {
		pa := node.AsPropertyAssignment()
		value := propertyValue(pa)
		if value == nil {
			return false
		}
		if value.Kind == ast.KindFunctionExpression {
			// Only anonymous FE counts as redundant (would become shorthand
			// method without losing the function's name).
			return value.AsFunctionExpression().Name() == nil
		}
		if value.Kind == ast.KindIdentifier {
			keyName, ok := utils.GetStaticPropertyName(pa.Name())
			if !ok {
				return false
			}
			return keyName == value.AsIdentifier().Text
		}
	}
	return false
}

// hasCommentsInsideText reports whether any `//` or `/*` sequence appears in
// the half-open source range [start, end). `utils.HasCommentsInRange` only
// checks leading/trailing comments anchored at a single position, so this
// raw-text scan is the simplest way to look for comments sprinkled *between*
// arbitrary children of a node (e.g. between the key, colon and value of a
// PropertyAssignment).
func hasCommentsInsideText(sourceText string, start, end int) bool {
	for i := start; i+1 < end; i++ {
		if sourceText[i] == '/' && (sourceText[i+1] == '/' || sourceText[i+1] == '*') {
			return true
		}
	}
	return false
}

// hasJSDocTypeAnnotationInside returns true when the node contains a JSDoc
// block comment with `@type` — these are type-suppression annotations that
// should block shorthand conversion.
//
// ESLint actually uses two subtly different JSDoc detection rules depending
// on the property-key kind:
//
//   - Identifier key (`{foo: foo}`): body matches `^\s*\*` — tolerates a
//     leading newline/whitespace before the first `*` (non-standard but
//     accepted).
//   - StringLiteral key (`{'foo': foo}`): body starts with `*` exactly — no
//     leading whitespace allowed.
//
// The `strict` parameter selects the StringLiteral-key behavior. Standard
// `/** … */` JSDoc works under both modes; the difference only shows up on
// unusual formats like `/*\n * @type … */` (leading newline before the `*`).
func hasJSDocTypeAnnotationInside(sourceText string, node *ast.Node, strict bool) bool {
	start, end := node.Pos(), node.End()
	if end > len(sourceText) {
		end = len(sourceText)
	}
	for i := start; i+1 < end; i++ {
		if sourceText[i] != '/' || sourceText[i+1] != '*' {
			continue
		}
		closeIdx := strings.Index(sourceText[i+2:end], "*/")
		if closeIdx < 0 {
			break
		}
		body := sourceText[i+2 : i+2+closeIdx]
		matchesJSDoc := strings.HasPrefix(body, "*")
		if !strict && !matchesJSDoc {
			matchesJSDoc = jsdocStarRegex.MatchString(body)
		}
		if matchesJSDoc && strings.Contains(body, "@type") {
			return true
		}
		i = i + 2 + closeIdx + 1 // skip past the closing `*/`
	}
	return false
}

// shouldIgnoreMethodName applies the `methodsIgnorePattern` option.
func shouldIgnoreMethodName(o options, nameNode *ast.Node) bool {
	if o.methodsIgnorePattern == nil {
		return false
	}
	name, ok := utils.GetStaticPropertyName(nameNode)
	if !ok {
		return false
	}
	return o.methodsIgnorePattern.TestOrTimeout(name)
}

// nearestNonArrowFunction returns the nearest enclosing non-arrow function
// whose body or parameter list contains node (skipping member names and
// decorators, which evaluate in the enclosing scope). Used only as a fallback
// when ctx.Refs is nil.
func nearestNonArrowFunction(node *ast.Node) *ast.Node {
	for prev, cur := node, node.Parent; cur != nil; prev, cur = cur, cur.Parent {
		if isNonArrowFunction(cur) {
			if prev == cur.Name() || prev.Kind == ast.KindDecorator {
				continue
			}
			return cur
		}
	}
	return nil
}

// nearestNonArrowFunctionBody returns the nearest enclosing non-arrow function
// whose body encloses node. Member names, decorators, type parameters,
// parameter default initializers, and return type annotations sit outside the
// body and are skipped automatically.
func nearestNonArrowFunctionBody(node *ast.Node) *ast.Node {
	for cur := node.Parent; cur != nil; cur = cur.Parent {
		if isNonArrowFunction(cur) {
			if body := cur.Body(); body != nil && node.Pos() >= body.Pos() && node.End() <= body.End() {
				return cur
			}
		}
	}
	return nil
}

// nearestNonArrowFunctionBodyWithValueArguments returns the nearest enclosing
// non-arrow function whose body encloses node AND whose `arguments` variable is
// value-capable in @typescript-eslint/scope-manager (i.e. not shadowed solely
// by a type-only `type arguments` / `interface arguments` / `<arguments>`
// declaration in that function's locals).
func nearestNonArrowFunctionBodyWithValueArguments(node *ast.Node) *ast.Node {
	for cur := node.Parent; cur != nil; cur = cur.Parent {
		if isNonArrowFunction(cur) {
			if body := cur.Body(); body != nil && node.Pos() >= body.Pos() && node.End() <= body.End() {
				if locals := cur.Locals(); locals != nil {
					if local := locals.Get("arguments"); local != nil &&
						local.Flags()&(ast.SymbolFlagsValue|ast.SymbolFlagsAlias) == 0 {
						continue
					}
				}
				return cur
			}
		}
	}
	return nil
}

// isArgumentsIdentifier reports whether the node is an Identifier whose
// text is literally "arguments". The caller decides whether it is a real
// reference (see classifyArgumentsReference).
func isArgumentsIdentifier(node *ast.Node) bool {
	return node.Kind == ast.KindIdentifier && node.AsIdentifier().Text == "arguments"
}

func isNonArrowFunction(node *ast.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindFunctionDeclaration, ast.KindFunctionExpression,
		ast.KindMethodDeclaration, ast.KindGetAccessor,
		ast.KindSetAccessor, ast.KindConstructor:
		return true
	}
	return false
}

func symbolsShareDeclaration(a, b *ast.Symbol) bool {
	if a == nil || b == nil {
		return false
	}
	if a == b {
		return true
	}
	for _, decl := range b.Declarations() {
		for _, other := range a.Declarations() {
			if other == decl {
				return true
			}
		}
	}
	return false
}

// argumentsBindingScope returns the nearest enclosing AST scope container that
// owns sym (via its Locals table, module Exports table, or a named
// FunctionExpression's self-binding). Because tsgo's binder attaches a
// function's parameters and top-level body declarations to the function node
// itself while nested blocks, loops, catch clauses, and arrow functions have
// their own Locals tables, the returned node matches ESLint's owning scope.
func argumentsBindingScope(ref *ast.Node, sym *ast.Symbol) *ast.Node {
	for node := ref.Parent; node != nil; node = node.Parent {
		if locals := node.Locals(); locals != nil {
			if symbolsShareDeclaration(locals.Get("arguments"), sym) {
				return node
			}
		}
		if owner := node.Symbol(); owner != nil && owner.Exports() != nil {
			if symbolsShareDeclaration(owner.Exports().Get("arguments"), sym) {
				return node
			}
		}
		if node.Kind == ast.KindFunctionExpression && symbolsShareDeclaration(node.Symbol(), sym) {
			return node
		}
	}
	return nil
}

// isSafeLocalArgumentsBinding reports whether sym is a parameter or
// block-scoped lexical binding (let/const/using/catch/class) that continues to
// shadow a method's implicit `arguments` when its owning arrow is converted to
// a method. Function-scoped `var arguments` and `function arguments()` do not
// qualify because converting the arrow to a method merges them with or exposes
// the method's implicit `arguments` object.
func isSafeLocalArgumentsBinding(sym *ast.Symbol) bool {
	if sym == nil || len(sym.Declarations()) == 0 {
		return false
	}
	hasValueDecl := false
	for _, decl := range sym.Declarations() {
		if !isSafeLocalArgumentsDeclaration(decl) {
			if isTypeOnlyDeclaration(decl) {
				continue
			}
			return false
		}
		hasValueDecl = true
	}
	return hasValueDecl
}

func isTypeOnlyDeclaration(decl *ast.Node) bool {
	if decl == nil {
		return false
	}
	switch decl.Kind {
	case ast.KindTypeAliasDeclaration, ast.KindInterfaceDeclaration,
		ast.KindTypeParameter, ast.KindJSTypeAliasDeclaration:
		return true
	}
	return false
}

func isSafeLocalArgumentsDeclaration(decl *ast.Node) bool {
	if decl == nil {
		return false
	}
	if decl.Kind == ast.KindBindingElement {
		decl = ast.FindAncestor(decl.Parent, func(n *ast.Node) bool {
			return n.Kind == ast.KindParameter || n.Kind == ast.KindVariableDeclaration
		})
		if decl == nil {
			return false
		}
	}
	switch decl.Kind {
	case ast.KindParameter, ast.KindClassDeclaration:
		return true
	case ast.KindVariableDeclaration:
		if decl.Parent == nil {
			return false
		}
		if decl.Parent.Kind == ast.KindCatchClause {
			return true
		}
		return decl.Parent.Kind == ast.KindVariableDeclarationList &&
			decl.Parent.Flags&ast.NodeFlagsBlockScoped != 0
	}
	return false
}

// nearestEnclosingArrowOrScope returns the nearest enclosing ArrowFunction for
// a non-arrow local block scope (such as a block-scoped `function arguments()`
// inside an arrow body), or scopeNode itself when already an arrow or file.
func nearestEnclosingArrowOrScope(scopeNode *ast.Node) *ast.Node {
	if scopeNode == nil || scopeNode.Kind == ast.KindArrowFunction || scopeNode.Kind == ast.KindSourceFile {
		return scopeNode
	}
	for cur := scopeNode.Parent; cur != nil; cur = cur.Parent {
		if cur.Kind == ast.KindArrowFunction {
			return cur
		}
		if isNonArrowFunction(cur) || cur.Kind == ast.KindSourceFile {
			break
		}
	}
	return scopeNode
}

// classifyArgumentsReference classifies an `arguments` identifier reference
// inside an arrow function, returning:
//   - blocksDiagnostic: true when the reference resolves to an `arguments`
//     variable owned by ESLint's `Program` scope (global-scope binding or
//     effective declared global) or by an enclosing non-arrow function scope
//     (matching ESLint's `enterFunction` on Program / FunctionDeclaration /
//     FunctionExpression, including type references to an enclosing function's
//     `<arguments>` type parameter or implicit `arguments`).
//   - safeArgScope: when blocksDiagnostic is false and node is a runtime value
//     reference resolving to a parameter or block-scoped lexical binding (or
//     SourceFile for unresolved / wrapper `arguments`), the owning scope node.
//     Autofix is safe only if safeArgScope lies inside (or equals) the candidate
//     arrow being converted.
//   - unsafeOwnScope: when blocksDiagnostic is false and node is a runtime value
//     reference resolving to a non-shadowing local binding (`var arguments` or
//     `function arguments()`), the owning arrow/scope node. Autofix is unsafe
//     both for that arrow itself and for any nested arrow inside it.
func classifyArgumentsReference(ctx rule.RuleContext, node *ast.Node) (blocksDiagnostic bool, safeArgScope, unsafeOwnScope *ast.Node) {
	if !scope.IsReferenceIdentifier(node) {
		return false, nil, nil
	}
	isValueRef := scope.TypeScriptReferenceMeaning(node)&ast.SemanticMeaningValue != 0
	isTypeQuery := ast.IsPartOfTypeQuery(node)
	// TypeScript erases type references and `typeof` type queries (`keyof typeof
	// arguments`) at compile time, whereas runtime JS expressions (`arguments[0]`,
	// unary `typeof arguments`) read runtime `arguments`.
	isRuntimeValueRef := isValueRef && !isTypeQuery
	if ctx.Refs == nil {
		if (isRuntimeValueRef && nearestNonArrowFunction(node) != nil) ||
			(!isRuntimeValueRef && nearestNonArrowFunctionBody(node) != nil) ||
			ctx.Globals.Access("arguments").IsDeclared() {
			return true, nil, nil
		}
		if isRuntimeValueRef {
			return false, ctx.SourceFile.AsNode(), nil
		}
		return false, nil, nil
	}
	sym := ctx.Refs.ResolveInFile(node)
	var bindingScope *ast.Node
	if sym != nil && len(sym.Declarations()) > 0 {
		bindingScope = argumentsBindingScope(node, sym)
	}
	if !isValueRef {
		// In @typescript-eslint/scope-manager (FunctionScope), a function's
		// implicit `arguments` variable only shadows type references inside
		// the function's body (not in its parameter list, default parameter
		// initializers, type parameters, or return type).
		if enclosingFn := nearestNonArrowFunctionBody(node); enclosingFn != nil {
			if bindingScope == nil || bindingScope.Pos() < enclosingFn.Pos() || bindingScope.End() > enclosingFn.End() {
				return true, nil, nil
			}
		}
	}
	if sym == nil {
		if !ctx.Refs.HasImplicitWrapperBinding("arguments") && ctx.Globals.Access("arguments").IsDeclared() {
			return true, nil, nil
		}
		if isRuntimeValueRef {
			// Unresolved (or CommonJS wrapper) runtime value reference:
			// converting any enclosing arrow to a method would introduce an
			// implicit `arguments` binding and change runtime behavior (e.g.
			// unary `typeof arguments`).
			return false, ctx.SourceFile.AsNode(), nil
		}
		return false, nil, nil
	}
	// Synthetic implicit `arguments` symbol supplied by an enclosing non-arrow
	// function (RefStore already steps over computed property names and
	// decorators of methods/accessors).
	if len(sym.Declarations()) == 0 {
		if !isTypeQuery {
			return true, nil, nil
		}
		// In @typescript-eslint/scope-manager, FunctionScope.isValidResolution
		// rejects resolving a TypeQuery preceding `fn.body` (e.g. in a default
		// parameter initializer) to `fn`'s implicit `arguments`, and a
		// function-local type-only `arguments` declaration makes `fn`'s
		// `arguments` variable non-value (`isValueVariable == false`). Walk
		// outward to any further enclosing function body with a value-capable
		// `arguments`, or fall through to a non-module Program binding / global.
		if nearestNonArrowFunctionBodyWithValueArguments(node) != nil {
			return true, nil, nil
		}
		if !ctx.Refs.HasNonGlobalProgramScope() {
			if locals := ctx.SourceFile.AsNode().Locals(); locals != nil {
				if progSym := locals.Get("arguments"); progSym != nil &&
					progSym.Flags()&(ast.SymbolFlagsValue|ast.SymbolFlagsAlias) != 0 {
					return true, nil, nil
				}
			}
		}
		if !ctx.Refs.HasImplicitWrapperBinding("arguments") && ctx.Globals.Access("arguments").IsDeclared() {
			return true, nil, nil
		}
		return false, nil, nil
	}
	// For explicit authored bindings, both runtime value references and
	// TypeQuery (`typeof arguments...`) resolve in value space: converting the
	// arrow to a method introduces `arguments: IArguments` and breaks
	// references to outer bindings (runtime shadowing or TS2339 on namespace
	// members), so use `isValueRef` rather than `isRuntimeValueRef`.
	if bindingScope == nil {
		if isValueRef {
			return false, ctx.SourceFile.AsNode(), nil
		}
		return false, nil, nil
	}
	if bindingScope.Kind == ast.KindSourceFile {
		if !ctx.Refs.HasNonGlobalProgramScope() {
			return true, nil, nil
		}
		if isValueRef {
			return false, bindingScope, nil
		}
		return false, nil, nil
	}
	if isNonArrowFunction(bindingScope) {
		return true, nil, nil
	}
	if !isValueRef {
		return false, nil, nil
	}
	if isSafeLocalArgumentsBinding(sym) {
		return false, bindingScope, nil
	}
	return false, nil, nearestEnclosingArrowOrScope(bindingScope)
}

type lexicalInfo struct {
	blocksDiagnostic  bool
	outermostArgScope *ast.Node
	unsafeOwnScope    *ast.Node
}

func pickOutermostScope(cur, candidate *ast.Node) *ast.Node {
	if candidate == nil {
		return cur
	}
	if cur == nil || candidate.Pos() < cur.Pos() || (candidate.Pos() == cur.Pos() && candidate.End() > cur.End()) {
		return candidate
	}
	return cur
}

var ObjectShorthandRule = rule.Rule{
	Name:   "object-shorthand",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, ruleOptions []any) rule.RuleListeners {
		opts := parseOptions(ctx, ruleOptions)
		sourceText := ctx.SourceFile.Text()

		applyToMethods := opts.apply == modeMethods || opts.apply == modeAlways
		applyToProps := opts.apply == modeProperties || opts.apply == modeAlways
		applyNever := opts.apply == modeNever
		applyConsistent := opts.apply == modeConsistent
		applyConsistentAsNeeded := opts.apply == modeConsistentAsNeeded
		trackLexical := opts.avoidExplicitReturnArrows && applyToMethods
		isJSFile := ast.IsSourceFileJS(ctx.SourceFile)
		mayHaveArguments := trackLexical && utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "arguments")
		var lexicalMemo map[*ast.Node]lexicalInfo

		var analyzeArrowLexical func(arrow *ast.Node) lexicalInfo
		analyzeArrowLexical = func(arrow *ast.Node) lexicalInfo {
			if cached, ok := lexicalMemo[arrow]; ok {
				return cached
			}
			var info lexicalInfo
			var visit ast.Visitor
			visit = func(node *ast.Node) bool {
				if info.blocksDiagnostic || node == nil || utils.IsJSDocSyntaxNode(node) {
					return info.blocksDiagnostic
				}
				if isJSFile {
					switch node.Kind {
					case ast.KindParenthesizedExpression, ast.KindAsExpression, ast.KindSatisfiesExpression:
						if expr := utils.JSDocTypeCastExpression(node); expr != nil {
							return visit(expr)
						}
					}
				}
				switch node.Kind {
				case ast.KindThisKeyword, ast.KindSuperKeyword:
					info.blocksDiagnostic = true
					return true
				case ast.KindMetaProperty:
					if mp := node.AsMetaProperty(); mp != nil && mp.KeywordToken == ast.KindNewKeyword {
						info.blocksDiagnostic = true
						return true
					}
				case ast.KindIdentifier:
					if mayHaveArguments && isArgumentsIdentifier(node) {
						blocks, safeScope, unsafeScope := classifyArgumentsReference(ctx, node)
						if blocks {
							info.blocksDiagnostic = true
							return true
						}
						info.outermostArgScope = pickOutermostScope(info.outermostArgScope, safeScope)
						info.unsafeOwnScope = pickOutermostScope(info.unsafeOwnScope, unsafeScope)
					}
				case ast.KindArrowFunction:
					sub := analyzeArrowLexical(node)
					if sub.blocksDiagnostic {
						info.blocksDiagnostic = true
						return true
					}
					info.outermostArgScope = pickOutermostScope(info.outermostArgScope, sub.outermostArgScope)
					info.unsafeOwnScope = pickOutermostScope(info.unsafeOwnScope, sub.unsafeOwnScope)
					return false
				case ast.KindFunctionDeclaration, ast.KindFunctionExpression,
					ast.KindMethodDeclaration, ast.KindGetAccessor,
					ast.KindSetAccessor, ast.KindConstructor:
					if mods := node.Modifiers(); mods != nil {
						for _, m := range mods.Nodes {
							if m != nil && m.Kind == ast.KindDecorator && visit(m) {
								return true
							}
						}
					}
					if name := node.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
						return visit(name)
					}
					return false
				}
				return node.ForEachChild(visit)
			}
			arrow.ForEachChild(visit)
			if lexicalMemo == nil {
				lexicalMemo = make(map[*ast.Node]lexicalInfo, 4)
			}
			lexicalMemo[arrow] = info
			return info
		}

		// Messages.
		msgExpectedPropertyShorthand := rule.RuleMessage{
			Id:          "expectedPropertyShorthand",
			Description: "Expected property shorthand.",
		}
		msgExpectedMethodShorthand := rule.RuleMessage{
			Id:          "expectedMethodShorthand",
			Description: "Expected method shorthand.",
		}
		msgExpectedPropertyLongform := rule.RuleMessage{
			Id:          "expectedPropertyLongform",
			Description: "Expected longform property syntax.",
		}
		msgExpectedMethodLongform := rule.RuleMessage{
			Id:          "expectedMethodLongform",
			Description: "Expected longform method syntax.",
		}
		msgExpectedLiteralMethodLongform := rule.RuleMessage{
			Id:          "expectedLiteralMethodLongform",
			Description: "Expected longform method syntax for string literal keys.",
		}
		msgExpectedAllPropertiesShorthanded := rule.RuleMessage{
			Id:          "expectedAllPropertiesShorthanded",
			Description: "Expected shorthand for all properties.",
		}
		msgUnexpectedMix := rule.RuleMessage{
			Id:          "unexpectedMix",
			Description: "Unexpected mix of shorthand and non-shorthand properties.",
		}

		// -------- Autofix helpers --------

		// keyText returns the full textual representation of a property name,
		// including the surrounding brackets for ComputedPropertyName.
		keyText := func(nameNode *ast.Node) string {
			if nameNode == nil {
				return ""
			}
			r := utils.TrimNodeTextRange(ctx.SourceFile, nameNode)
			return sourceText[r.Pos():r.End()]
		}

		// fixShorthandProperty rewrites `{ key: value }` into `{ value }` when
		// key === value.name. Returns nil when any comment is present inside the
		// PropertyAssignment — replacing the whole node would drop it.
		fixShorthandProperty := func(node *ast.Node, valueName string) []rule.RuleFix {
			if hasCommentsInsideText(sourceText, node.Pos(), node.End()) {
				return nil
			}
			return []rule.RuleFix{rule.RuleFixReplace(ctx.SourceFile, node, valueName)}
		}

		// fixPropertyToLongform rewrites `{ x }` into `{ x: x }` for the
		// ShorthandPropertyAssignment case (`"never"` option).
		fixPropertyToLongform := func(node *ast.Node) []rule.RuleFix {
			sp := node.AsShorthandPropertyAssignment()
			if sp == nil {
				return nil
			}
			name := sp.Name()
			if name == nil || name.Kind != ast.KindIdentifier {
				return nil
			}
			ident := name.AsIdentifier().Text
			return []rule.RuleFix{rule.RuleFixInsertAfter(name, ": "+ident)}
		}

		// fixMethodToLongform rewrites a MethodDeclaration (`{ foo() {} }`) into
		// `{ foo: function() {} }` for the `"never"` / `avoidQuotes` cases.
		fixMethodToLongform := func(node *ast.Node) []rule.RuleFix {
			method := node.AsMethodDeclaration()
			if method == nil || method.Body == nil {
				return nil
			}

			isAsync := ast.HasSyntacticModifier(node, ast.ModifierFlagsAsync)
			isGenerator := method.AsteriskToken != nil

			nameNode := method.Name()
			if nameNode == nil {
				return nil
			}

			// Range to replace: start of node → end of name.
			nodeRange := utils.TrimNodeTextRange(ctx.SourceFile, node)
			nameRange := utils.TrimNodeTextRange(ctx.SourceFile, nameNode)

			keyStr := keyText(nameNode)
			header := "function"
			if isAsync {
				header = "async function"
			}
			if isGenerator {
				header += "*"
			}

			replaceRange := core.NewTextRange(nodeRange.Pos(), nameRange.End())
			return []rule.RuleFix{rule.RuleFixReplaceRange(replaceRange, keyStr+": "+header)}
		}

		// fixFunctionToMethod rewrites a PropertyAssignment whose initializer
		// is a FunctionExpression into a MethodDeclaration shorthand. Handles
		// `{a: (function(){})}` by unwrapping the outer parentheses.
		fixFunctionToMethod := func(node *ast.Node) []rule.RuleFix {
			pa := node.AsPropertyAssignment()
			fn := propertyValue(pa)
			if fn == nil || fn.Kind != ast.KindFunctionExpression {
				return nil
			}
			nameNode := pa.Name()
			if nameNode == nil {
				return nil
			}
			// Disallow fix if a comment sits between the key and the function.
			keyRange := utils.TrimNodeTextRange(ctx.SourceFile, nameNode)
			fnRange := utils.TrimNodeTextRange(ctx.SourceFile, fn)
			if utils.HasCommentsInRange(ctx.SourceFile, core.NewTextRange(keyRange.End(), fnRange.Pos())) {
				return nil
			}

			fe := fn.AsFunctionExpression()
			if fe == nil || fe.Body == nil {
				return nil
			}
			isAsync := ast.HasSyntacticModifier(fn, ast.ModifierFlagsAsync)
			isGenerator := fe.AsteriskToken != nil

			prefix := ""
			if isAsync {
				prefix += "async "
			}
			if isGenerator {
				prefix += "*"
			}

			// The tail we want to keep is everything after `function` (and
			// `*` when generator). For generators, AsteriskToken gives us a
			// precise end position; otherwise we scan for the `function`
			// keyword past any leading modifiers (e.g. `async`).
			var headerEnd int
			if isGenerator {
				headerEnd = fe.AsteriskToken.End()
			} else {
				kwEnd, ok := positionAfterFunctionKeyword(ctx.SourceFile, fn)
				if !ok {
					return nil
				}
				headerEnd = kwEnd
			}

			nodeRange := utils.TrimNodeTextRange(ctx.SourceFile, node)
			keyStr := keyText(nameNode)
			tail := sourceText[headerEnd:fnRange.End()]

			return []rule.RuleFix{rule.RuleFixReplaceRange(
				core.NewTextRange(nodeRange.Pos(), nodeRange.End()),
				prefix+keyStr+tail,
			)}
		}

		// fixArrowToMethod rewrites `{ foo: (a) => { return; } }` into
		// `{ foo(a) { return; } }`. Also handles extra parentheses around the
		// arrow (`{ foo: ((a) => { … }) }`). The caller is responsible for
		// verifying the arrow has no lexical identifiers.
		fixArrowToMethod := func(node *ast.Node) []rule.RuleFix {
			pa := node.AsPropertyAssignment()
			fn := propertyValue(pa)
			if fn == nil || fn.Kind != ast.KindArrowFunction {
				return nil
			}
			arrow := fn.AsArrowFunction()
			if arrow == nil || arrow.Body == nil {
				return nil
			}
			if arrow.Body.Kind != ast.KindBlock {
				return nil
			}

			nameNode := pa.Name()
			if nameNode == nil {
				return nil
			}
			keyRange := utils.TrimNodeTextRange(ctx.SourceFile, nameNode)
			fnRange := utils.TrimNodeTextRange(ctx.SourceFile, fn)
			if utils.HasCommentsInRange(ctx.SourceFile, core.NewTextRange(keyRange.End(), fnRange.Pos())) {
				return nil
			}

			isAsync := ast.HasSyntacticModifier(fn, ast.ModifierFlagsAsync)
			if arrow.EqualsGreaterThanToken == nil {
				return nil
			}

			// The AST already identifies the `=>` token, so we can slice the
			// arrow's source text around it directly. This preserves TypeScript
			// type annotations and default values without re-parsing.
			paramsStart := fnRange.Pos()
			if mods := arrow.Modifiers(); isAsync && mods != nil && len(mods.Nodes) > 0 {
				// Skip past the `async` modifier so the params start at `(`.
				paramsStart = mods.End()
			}

			arrowTokenPos := arrow.EqualsGreaterThanToken.Pos()
			arrowTokenEnd := arrow.EqualsGreaterThanToken.End()

			paramsText := ecmascript.StringTrim(sourceText[paramsStart:arrowTokenPos])
			bodyText := strings.TrimLeft(sourceText[arrowTokenEnd:fnRange.End()], " \t")

			// Wrap a single identifier parameter in parentheses: `x => …`.
			// Generic arrows start with `<T>(...)`, which must not be wrapped.
			if len(paramsText) == 0 || (paramsText[0] != '(' && paramsText[0] != '<') {
				paramsText = "(" + paramsText + ")"
			}

			prefix := ""
			if isAsync {
				prefix = "async "
			}

			nodeRange := utils.TrimNodeTextRange(ctx.SourceFile, node)
			keyStr := keyText(nameNode)
			replacement := prefix + keyStr + paramsText + " " + bodyText

			return []rule.RuleFix{rule.RuleFixReplaceRange(
				core.NewTextRange(nodeRange.Pos(), nodeRange.End()),
				replacement,
			)}
		}

		// -------- Reporting --------

		reportMix := func(obj *ast.Node) {
			ctx.ReportNode(obj, msgUnexpectedMix)
		}
		reportAllShorthand := func(obj *ast.Node) {
			ctx.ReportNode(obj, msgExpectedAllPropertiesShorthanded)
		}

		checkConsistency := func(obj *ast.Node, checkRedundancy bool) {
			ol := obj.AsObjectLiteralExpression()
			if ol == nil || ol.Properties == nil {
				return
			}
			var considered []*ast.Node
			for _, p := range ol.Properties.Nodes {
				if canHaveShorthand(p) {
					considered = append(considered, p)
				}
			}
			if len(considered) == 0 {
				return
			}
			shorthandCount := 0
			for _, p := range considered {
				if isShorthandKind(classify(p)) {
					shorthandCount++
				}
			}
			if shorthandCount == len(considered) {
				return // all shorthand — consistent
			}
			if shorthandCount > 0 {
				reportMix(obj)
				return
			}
			if !checkRedundancy {
				return
			}
			// All longform; report if every property is redundant.
			allRedundant := true
			for _, p := range considered {
				if !isRedundantLongform(p) {
					allRedundant = false
					break
				}
			}
			if allRedundant {
				reportAllShorthand(obj)
			}
		}

		// -------- Property-level checks --------

		handleProperty := func(node *ast.Node) {
			// Only properties directly inside an object literal are considered.
			if node.Parent == nil || node.Parent.Kind != ast.KindObjectLiteralExpression {
				return
			}

			kind := classify(node)
			if kind == propKindOther {
				return
			}

			isConcise := kind == propKindShorthandProp || kind == propKindShorthandMethod

			// Computed keys can only fail the method checks.
			if node.Kind == ast.KindPropertyAssignment {
				pa := node.AsPropertyAssignment()
				if pa != nil && pa.Name() != nil && pa.Name().Kind == ast.KindComputedPropertyName {
					if pa.Initializer != nil &&
						pa.Initializer.Kind != ast.KindFunctionExpression &&
						pa.Initializer.Kind != ast.KindArrowFunction {
						return
					}
				}
			}

			if isConcise {
				// Shorthand — may need to be converted to longform.
				if kind == propKindShorthandMethod {
					method := node.AsMethodDeclaration()
					var keyNode *ast.Node
					if method != nil {
						keyNode = method.Name()
					}
					if applyNever || (opts.avoidQuotes && isStringLiteralKey(keyNode)) {
						msg := msgExpectedMethodLongform
						if !applyNever && opts.avoidQuotes {
							msg = msgExpectedLiteralMethodLongform
						}
						if fixes := fixMethodToLongform(node); fixes != nil {
							ctx.ReportNodeWithFixes(node, msg, fixes...)
						} else {
							ctx.ReportNode(node, msg)
						}
					}
				} else if applyNever {
					// `{ x }` → `{ x: x }`
					if fixes := fixPropertyToLongform(node); fixes != nil {
						ctx.ReportNodeWithFixes(node, msgExpectedPropertyLongform, fixes...)
					} else {
						ctx.ReportNode(node, msgExpectedPropertyLongform)
					}
				}
				return
			}

			// Longform — may need to be converted to shorthand.
			pa := node.AsPropertyAssignment()
			value := propertyValue(pa) // unwraps parentheses
			if value == nil {
				return
			}
			valueKind := value.Kind

			// Method-shorthand: `{ foo: function() {} }` / `{ foo: () => {} }`
			if applyToMethods && (valueKind == ast.KindFunctionExpression || valueKind == ast.KindArrowFunction) {
				if valueKind == ast.KindFunctionExpression {
					// Named FunctionExpression: skip.
					if value.AsFunctionExpression().Name() != nil {
						return
					}
				}

				nameNode := pa.Name()
				if opts.ignoreConstructors && nameNode != nil && nameNode.Kind == ast.KindIdentifier {
					if utils.IsConstructorName(nameNode.AsIdentifier().Text) {
						return
					}
				}
				if shouldIgnoreMethodName(opts, nameNode) {
					return
				}
				if opts.avoidQuotes && isStringLiteralKey(nameNode) {
					return
				}

				if valueKind == ast.KindFunctionExpression {
					ctx.ReportNodeWithDeferredFixes(node, msgExpectedMethodShorthand, func() []rule.RuleFix {
						return fixFunctionToMethod(node)
					})
					return
				}

				// ArrowFunction — only when avoidExplicitReturnArrows is enabled
				// and the body is a block, and the arrow does not use lexical
				// identifiers.
				arrow := value.AsArrowFunction()
				if arrow == nil || arrow.Body == nil || arrow.Body.Kind != ast.KindBlock {
					return
				}
				if !opts.avoidExplicitReturnArrows {
					return
				}
				lex := analyzeArrowLexical(value)
				if lex.blocksDiagnostic {
					return
				}
				withholdFix := (lex.outermostArgScope != nil &&
					(lex.outermostArgScope.Pos() < value.Pos() || lex.outermostArgScope.End() > value.End())) ||
					(lex.unsafeOwnScope != nil &&
						(lex.unsafeOwnScope == value ||
							lex.unsafeOwnScope.Pos() < value.Pos() || lex.unsafeOwnScope.End() > value.End()))
				if withholdFix {
					// References an unresolved, outer, or non-shadowing (`var` /
					// `function`) `arguments` value binding: keep the ESLint
					// diagnostic while withholding the unsafe autofix because
					// converting to a method introduces an implicit `arguments`
					// binding that changes runtime semantics.
					ctx.ReportNode(node, msgExpectedMethodShorthand)
					return
				}
				ctx.ReportNodeWithDeferredFixes(node, msgExpectedMethodShorthand, func() []rule.RuleFix {
					return fixArrowToMethod(node)
				})
				return
			}

			// Property-shorthand: `{ foo: foo }` → `{ foo }`
			if !applyToProps {
				return
			}
			if valueKind != ast.KindIdentifier {
				return
			}
			valueIdent := value.AsIdentifier()
			if valueIdent == nil {
				return
			}
			nameNode := pa.Name()
			if nameNode == nil {
				return
			}

			switch nameNode.Kind {
			case ast.KindIdentifier:
				if nameNode.AsIdentifier().Text != valueIdent.Text {
					return
				}
				// Identifier-key branch uses the tolerant `^\s*\*` check —
				// leading whitespace/newline before the first `*` is allowed
				// (matches ESLint's `JSDOC_COMMENT_REGEX`).
				if hasJSDocTypeAnnotationInside(sourceText, node, false /*strict*/) {
					return
				}
				if fixes := fixShorthandProperty(node, valueIdent.Text); fixes != nil {
					ctx.ReportNodeWithFixes(node, msgExpectedPropertyShorthand, fixes...)
				} else {
					ctx.ReportNode(node, msgExpectedPropertyShorthand)
				}
			case ast.KindStringLiteral:
				if nameNode.AsStringLiteral().Text != valueIdent.Text {
					return
				}
				if opts.avoidQuotes {
					return
				}
				// StringLiteral-key branch uses the strict `startsWith("*")`
				// check — matches ESLint's tighter predicate in this branch.
				if hasJSDocTypeAnnotationInside(sourceText, node, true /*strict*/) {
					return
				}
				if fixes := fixShorthandProperty(node, valueIdent.Text); fixes != nil {
					ctx.ReportNodeWithFixes(node, msgExpectedPropertyShorthand, fixes...)
				} else {
					ctx.ReportNode(node, msgExpectedPropertyShorthand)
				}
			}
		}

		// -------- Listeners --------

		listeners := make(rule.RuleListeners, 4)

		if applyNever || opts.avoidQuotes {
			listeners[ast.KindMethodDeclaration] = handleProperty
		}

		if applyToMethods || applyToProps {
			listeners[ast.KindPropertyAssignment] = handleProperty
		}

		if applyNever {
			listeners[ast.KindShorthandPropertyAssignment] = func(n *ast.Node) {
				// Skip destructuring binding: `let {a, b} = o`.
				if n.Parent != nil && n.Parent.Kind != ast.KindObjectLiteralExpression {
					return
				}
				handleProperty(n)
			}
		}

		if applyConsistent {
			listeners[ast.KindObjectLiteralExpression] = func(n *ast.Node) {
				checkConsistency(n, false)
			}
		} else if applyConsistentAsNeeded {
			listeners[ast.KindObjectLiteralExpression] = func(n *ast.Node) {
				checkConsistency(n, true)
			}
		}

		return listeners
	},
}

// positionAfterFunctionKeyword returns the end offset of the `function`
// keyword inside a FunctionExpression. Used when splicing a property value
// like `async function foo()` into a method shorthand — everything past this
// position (parameters, body, type annotations) is preserved verbatim.
//
// Returns (-1, false) if the token at the expected position is not
// `function`, which only happens with malformed input.
func positionAfterFunctionKeyword(sourceFile *ast.SourceFile, fn *ast.Node) (int, bool) {
	pos := fn.Pos()
	// The FunctionExpression's range starts before any modifiers; advance past
	// the modifier list (e.g. `async`) if present.
	if fe := fn.AsFunctionExpression(); fe != nil {
		if mods := fe.Modifiers(); mods != nil && len(mods.Nodes) > 0 {
			pos = mods.End()
		}
	}
	kwRange := scanner.GetRangeOfTokenAtPosition(sourceFile, pos)
	if scanner.ScanTokenAtPosition(sourceFile, pos) != ast.KindFunctionKeyword {
		return -1, false
	}
	return kwRange.End(), true
}
