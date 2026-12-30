// Package typescriptutil collects helpers shared across rules in the
// @typescript-eslint plugin. Anything specific to a single rule stays with
// the rule; whatever a second rule needs (or would naturally re-implement
// with the same semantics) lives here.
package typescriptutil

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

// IsReferenceToGlobalIdentifier mirrors typescript-eslint's
// `isReferenceToGlobalFunction` helper: an identifier counts as referring to
// a lib.d.ts-provided global only when no user-source declaration in the
// *current file* provides a binding for it.
//
// The check is layered to match the upstream ESLint scope-manager behavior
// across the cases tsgo's TypeChecker handles inconsistently:
//
//  1. The TypeChecker side — if `GetSymbolAtLocation` resolves the
//     identifier to a symbol whose declarations include any from the current
//     source file, treat the reference as locally bound. This covers
//     declaration merging (e.g. a same-file `interface Function {...}` that
//     augments the lib type) and value-side bindings (`class`, `let`,
//     `function`).
//
//  2. The lexical scope side — if any enclosing block, function body,
//     module declaration, or SourceFile statement list directly declares a
//     `type` alias, `interface`, `class`, `enum`, `namespace`, `var`,
//     `let`, `const`, `function`, or `import` with the same identifier
//     name, treat the reference as locally bound. This catches the
//     script-scope cases where a `type Number = 0 | 1` collides with the
//     lib `interface Number` and tsgo's checker resolves to the lib symbol
//     anyway — upstream's ESLint scope manager sees the local def and
//     stays silent.
//
// Returns true only when neither path finds a local binding (or the
// TypeChecker is unavailable AND the lexical walk also fails), matching
// upstream's "unresolved means global" fallback.
func IsReferenceToGlobalIdentifier(ctx rule.RuleContext, ident *ast.Node) bool {
	if ident == nil || ident.Kind != ast.KindIdentifier {
		return true
	}
	name := ident.AsIdentifier().Text

	if ctx.TypeChecker != nil {
		if sym := ctx.TypeChecker.GetSymbolAtLocation(ident); sym != nil {
			for _, decl := range sym.Declarations() {
				if decl == nil {
					continue
				}
				if ast.GetSourceFileOfNode(decl) == ctx.SourceFile {
					return false
				}
			}
		}
	}

	if hasLocalTypeOrValueDeclaration(ident, name) {
		return false
	}

	return true
}

// hasLocalTypeOrValueDeclaration walks from `ident` to the SourceFile,
// returning true when any enclosing scope holds a declaration that binds
// `name`. Unlike `utils.IsShadowed`, this also recognizes TypeScript-only
// type bindings — `type` aliases and `interface` declarations — that
// upstream's ESLint scope manager treats as shadows but tsgo's TypeChecker
// can miss when they conflict with a lib-provided global.
func hasLocalTypeOrValueDeclaration(ident *ast.Node, name string) bool {
	if utils.IsShadowed(ident, name) {
		return true
	}
	sf := ast.GetSourceFileOfNode(ident)
	bound := sf != nil && sf.IsBound() && len(sf.Diagnostics()) == 0
	for current := ident.Parent; current != nil; current = current.Parent {
		switch current.Kind {
		case ast.KindSourceFile:
			if bound && !utils.BoundContainerMayHaveBinding(current, name) {
				return false
			}
			sfNode := current.AsSourceFile()
			if sfNode != nil && sfNode.Statements != nil {
				if hasTypeOrInterfaceInStatements(sfNode.Statements.Nodes, name) {
					return true
				}
			}
			return false
		case ast.KindBlock:
			if bound {
				scope := current
				if current.Parent != nil &&
					(ast.IsFunctionLike(current.Parent) || current.Parent.Kind == ast.KindClassStaticBlockDeclaration) {
					scope = current.Parent
				}
				if scope.Locals().Get(name) == nil {
					continue
				}
			}
			block := current.AsBlock()
			if block != nil && block.Statements != nil {
				if hasTypeOrInterfaceInStatements(block.Statements.Nodes, name) {
					return true
				}
			}
		case ast.KindModuleBlock:
			if bound && current.Parent != nil && current.Parent.Kind == ast.KindModuleDeclaration &&
				!utils.BoundContainerMayHaveBinding(current.Parent, name) {
				continue
			}
			modBlock := current.AsModuleBlock()
			if modBlock != nil && modBlock.Statements != nil {
				if hasTypeOrInterfaceInStatements(modBlock.Statements.Nodes, name) {
					return true
				}
			}
		}
	}
	return false
}

// hasTypeOrInterfaceInStatements scans a flat statement list for a
// `type X = ...` or `interface X { ... }` declaration with the given name.
// All other shadow shapes (var/let/const/function/class/enum/module/import)
// are already covered by `utils.IsShadowed`; this helper is the type-only
// extension.
func hasTypeOrInterfaceInStatements(statements []*ast.Node, name string) bool {
	for _, stmt := range statements {
		if stmt == nil {
			continue
		}
		switch stmt.Kind {
		case ast.KindTypeAliasDeclaration:
			if n := stmt.Name(); n != nil && n.Kind == ast.KindIdentifier && n.Text() == name {
				return true
			}
		case ast.KindInterfaceDeclaration:
			if n := stmt.Name(); n != nil && n.Kind == ast.KindIdentifier && n.Text() == name {
				return true
			}
		}
	}
	return false
}

// IsClassImplementsOrInterfaceExtends reports whether the given node sits in a
// heritage position typescript-eslint rules listen to as `TSClassImplements` or
// `TSInterfaceHeritage`:
//
//   - `class X implements ...`
//   - `interface X extends ...`
//
// `class X extends ...` is intentionally excluded: upstream does not register
// a listener for it. The compiler represents a valid type heritage target as
// TypeReference; malformed targets may remain ExpressionWithTypeArguments.
// Ordinary type references, including heritage type arguments, are excluded.
func IsClassImplementsOrInterfaceExtends(node *ast.Node) bool {
	parent := node.Parent
	if parent == nil || !ast.IsHeritageClause(parent) {
		return false
	}
	grand := parent.Parent
	switch {
	case grand == nil:
		return false
	case ast.IsInterfaceDeclaration(grand):
		return parent.AsHeritageClause().Token == ast.KindExtendsKeyword
	case ast.IsClassLike(grand):
		return parent.AsHeritageClause().Token == ast.KindImplementsKeyword
	}
	return false
}

const possiblyNullableCalleeFlags = checker.TypeFlagsUnionOrIntersection |
	checker.TypeFlagsNullable |
	checker.TypeFlagsVoid |
	checker.TypeFlagsInstantiable

func hasPredicateCandidateArg(callExpr *ast.CallExpression) bool {
	if callExpr == nil || callExpr.Arguments == nil || len(callExpr.Arguments.Nodes) == 0 {
		return false
	}
	if ast.IsSpreadElement(callExpr.Arguments.Nodes[0]) {
		return false
	}
	return callExpr.Expression != nil && callExpr.Expression.Kind != ast.KindImportKeyword
}

// calleeCallSignatures returns the candidate call signatures of callExpr's
// callee expression, matching checker.resolveCallExpression's non-null and
// apparent-type unwrapping. Returns checked=false for super(...) calls and
// calls inside `with` statements, where GetTypeAtLocation returns errorType
// even when Checker_getResolvedSignature still resolves the callee signature.
func calleeCallSignatures(tc *checker.Checker, callExpr *ast.CallExpression) (sigs []*checker.Signature, checked bool) {
	if callExpr.Expression.Kind == ast.KindSuperKeyword || callExpr.Expression.Flags&ast.NodeFlagsInWithStatement != 0 {
		return nil, false
	}
	calleeType := tc.GetTypeAtLocation(callExpr.Expression)
	if calleeType == nil || utils.IsTypeAnyType(calleeType) || utils.IsTypeUnknownType(calleeType) {
		return nil, true
	}
	if checker.Type_flags(calleeType)&possiblyNullableCalleeFlags != 0 {
		calleeType = tc.GetNonNullableType(calleeType)
	}
	apparent := tc.GetApparentType(calleeType)
	return utils.GetCallSignatures(tc, apparent), true
}

func declMayAssertTruthiness(decl *ast.Node) bool {
	if decl == nil {
		return false
	}
	// In JS/checkJs files, a JSDoc `@type` / `@typedef` / `@callback` signature
	// is attached via FunctionLikeData().FullSignature while decl.Type() stays nil.
	if data := decl.FunctionLikeData(); data != nil && data.FullSignature != nil {
		return true
	}
	typeNode := decl.Type()
	if typeNode == nil || !ast.IsTypePredicateNode(typeNode) {
		return false
	}
	tp := typeNode.AsTypePredicateNode()
	return tp.AssertsModifier != nil && tp.Type == nil && !ast.IsThisTypeNode(tp.ParameterName)
}

// signatureMayAssertTruthiness reports whether sig's declaration carries an
// explicit `asserts x` (untyped identifier assertion) return type predicate,
// or a JSDoc FullSignature that may supply one. In TypeScript, assertion
// predicates are never inferred from function bodies and never synthesized by
// composite union/intersection signatures, so this AST check is an exact
// necessary condition that avoids resolving signatures or running TS 5.5 body
// inference on ordinary calls.
func signatureMayAssertTruthiness(sig *checker.Signature) bool {
	return declMayAssertTruthiness(checker.Signature_declaration(sig))
}

func resolveCallPredicateArgument(tc *checker.Checker, callExpr *ast.CallExpression) (*ast.Node, *checker.TypePredicate) {
	sig := checker.Checker_getResolvedSignature(tc, callExpr.AsNode(), nil, checker.CheckModeNormal)
	if sig == nil {
		return nil, nil
	}
	pred := tc.GetTypePredicateOfSignature(sig)
	if pred == nil || (pred.Kind() != checker.TypePredicateKindIdentifier && pred.Kind() != checker.TypePredicateKindAssertsIdentifier) {
		return nil, nil
	}
	index := int(pred.ParameterIndex())
	if index < 0 || index >= len(callExpr.Arguments.Nodes) {
		return nil, nil
	}
	if slices.ContainsFunc(callExpr.Arguments.Nodes[:index+1], ast.IsSpreadElement) {
		return nil, nil
	}
	return callExpr.Arguments.Nodes[index], pred
}

func declMayHaveTypePredicate(decl *ast.Node) bool {
	if decl == nil || ast.NodeIsSynthesized(decl) || ast.IsInJSFile(decl) {
		return true
	}
	if data := decl.FunctionLikeData(); data != nil && data.FullSignature != nil {
		return true
	}
	// TS 5.5 can infer type predicates from unannotated function bodies, so a
	// missing return type annotation may still yield a type predicate.
	typeNode := decl.Type()
	return typeNode == nil || ast.IsTypePredicateNode(typeNode)
}

func signatureMayHaveTypePredicate(sig *checker.Signature) bool {
	return declMayHaveTypePredicate(checker.Signature_declaration(sig))
}

// calleeNonCompositeCallSignatures returns candidate call signatures only when
// the callee is known not to synthesize composite union signatures (which
// copy left.declaration even when a later union constituent holds a type
// predicate). Returns (nil, true) for any/unknown callees (no predicate
// possible) and (nil, false) whenever composite signatures or `with`/`super`
// require full signature resolution.
func calleeNonCompositeCallSignatures(tc *checker.Checker, callExpr *ast.CallExpression) (sigs []*checker.Signature, checked bool) {
	if callExpr.Expression.Kind == ast.KindSuperKeyword || callExpr.Expression.Flags&ast.NodeFlagsInWithStatement != 0 {
		return nil, false
	}
	calleeType := tc.GetTypeAtLocation(callExpr.Expression)
	if calleeType == nil || utils.IsTypeAnyType(calleeType) || utils.IsTypeUnknownType(calleeType) {
		return nil, true
	}
	if checker.Type_flags(calleeType)&possiblyNullableCalleeFlags != 0 {
		calleeType = tc.GetNonNullableType(calleeType)
	}
	apparent := tc.GetApparentType(calleeType)
	if apparent == nil || !utils.IsObjectType(apparent) ||
		apparent.ObjectFlags()&(checker.ObjectFlagsMapped|checker.ObjectFlagsReverseMapped) != 0 {
		return nil, false
	}
	return utils.GetCallSignatures(tc, apparent), true
}

// CallPredicateArgument resolves an identifier predicate once and maps
// its parameter to the call argument. A spread at or before the parameter
// makes the correspondence ambiguous.
func CallPredicateArgument(tc *checker.Checker, callExpr *ast.CallExpression) (*ast.Node, *checker.TypePredicate) {
	if !hasPredicateCandidateArg(callExpr) {
		return nil, nil
	}
	if callExpr.Expression.Flags&ast.NodeFlagsInWithStatement == 0 {
		if callExpr.Expression.Kind == ast.KindIdentifier {
			if sym := tc.GetSymbolAtLocation(callExpr.Expression); sym != nil && sym.Flags() == ast.SymbolFlagsFunction {
				if decls := sym.Declarations(); len(decls) > 0 && !slices.ContainsFunc(decls, declMayHaveTypePredicate) {
					return nil, nil
				}
			}
		}
		if sigs, checked := calleeNonCompositeCallSignatures(tc, callExpr); checked {
			if !slices.ContainsFunc(sigs, signatureMayHaveTypePredicate) {
				return nil, nil
			}
		}
	}
	return resolveCallPredicateArgument(tc, callExpr)
}

// FindTruthinessAssertedArgument returns the argument of an 'asserts x'
// call. Typed predicates such as 'asserts x is T' assert a different fact.
func FindTruthinessAssertedArgument(tc *checker.Checker, callExpr *ast.CallExpression) *ast.Node {
	if !hasPredicateCandidateArg(callExpr) {
		return nil
	}
	// Pure function declarations (`function f(...)`) can only assert truthiness
	// if one of their declarations carries an explicit `asserts x` return type
	// (or a JSDoc FullSignature). Checking symbol declarations avoids full
	// identifier type checking and call-signature resolution on direct calls.
	// Calls inside `with` bypass both shortcuts because GetTypeAtLocation returns
	// errorType while Checker_getResolvedSignature still resolves the signature.
	if callExpr.Expression.Flags&ast.NodeFlagsInWithStatement == 0 {
		if callExpr.Expression.Kind == ast.KindIdentifier {
			if sym := tc.GetSymbolAtLocation(callExpr.Expression); sym != nil && sym.Flags() == ast.SymbolFlagsFunction {
				if decls := sym.Declarations(); len(decls) > 0 && !slices.ContainsFunc(decls, declMayAssertTruthiness) {
					return nil
				}
			}
		}
		if sigs, checked := calleeCallSignatures(tc, callExpr); checked {
			if !slices.ContainsFunc(sigs, signatureMayAssertTruthiness) {
				return nil
			}
		}
	}
	arg, pred := resolveCallPredicateArgument(tc, callExpr)
	if pred != nil && pred.Kind() == checker.TypePredicateKindAssertsIdentifier && pred.Type() == nil {
		return arg
	}
	return nil
}

// IsWeakPrecedenceParent mirrors typescript-eslint's `isWeakPrecedenceParent`
// inside `getWrappingFixer`: it asks whether `node`'s parent might silently
// rebind operator precedence after `node` is rewrapped, so the caller can
// decide whether to wrap the replacement in parens. The list is kept in sync
// with upstream's set:
//
//   - any unary/binary/conditional/await/typeof/void/delete parent
//   - a property access whose object IS `node`
//   - an element access whose expression IS `node`
//   - a call/new whose callee IS `node`
//   - a tagged template whose tag IS `node`
//
// Pairs with utils.IsStrongPrecedenceNode (which decides the inverse: whether
// the INNER expression already binds tight enough to skip its inner paren).
func IsWeakPrecedenceParent(node *ast.Node) bool {
	if node == nil {
		return false
	}
	parent := node.Parent
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindPrefixUnaryExpression,
		ast.KindPostfixUnaryExpression,
		ast.KindBinaryExpression,
		ast.KindConditionalExpression,
		ast.KindAwaitExpression,
		ast.KindTypeOfExpression,
		ast.KindVoidExpression,
		ast.KindDeleteExpression:
		return true
	}
	if ast.IsPropertyAccessExpression(parent) {
		return parent.AsPropertyAccessExpression().Expression == node
	}
	if ast.IsElementAccessExpression(parent) {
		return parent.AsElementAccessExpression().Expression == node
	}
	if ast.IsCallExpression(parent) || ast.IsNewExpression(parent) {
		return parent.Expression() == node
	}
	if ast.IsTaggedTemplateExpression(parent) {
		return parent.AsTaggedTemplateExpression().Tag == node
	}
	return false
}

// getBaseTypesForType returns the direct base types of a class or interface
// type (unwrapping generic type references), and nil for any other type.
func getBaseTypesForType(tc *checker.Checker, t *checker.Type) []*checker.Type {
	if t == nil || !utils.IsObjectType(t) {
		return nil
	}
	target := t
	if utils.IsTypeReference(t) {
		target = t.Target()
	}
	if checker.Type_objectFlags(target)&checker.ObjectFlagsClassOrInterface == 0 {
		return nil
	}
	return checker.Checker_getBaseTypes(tc, target)
}

// MatchesTypeOrBaseType reports whether t or any of its transitive class or
// interface base types satisfies match. It allocates a visited set only when
// t has base types to traverse, and handles cyclic/diamond hierarchies safely.
//
// Mirrors typescript-eslint's `matchesTypeOrBaseType` helper shared by
// no-base-to-string and restrict-template-expressions.
func MatchesTypeOrBaseType(tc *checker.Checker, t *checker.Type, match func(*checker.Type) bool) bool {
	if t == nil {
		return false
	}
	if match(t) {
		return true
	}

	baseTypes := getBaseTypesForType(tc, t)
	if len(baseTypes) == 0 {
		return false
	}

	seen := make(map[*checker.Type]struct{}, len(baseTypes)+1)
	seen[t] = struct{}{}
	return matchesAnyBaseType(tc, baseTypes, match, seen)
}

func matchesAnyBaseType(tc *checker.Checker, baseTypes []*checker.Type, match func(*checker.Type) bool, seen map[*checker.Type]struct{}) bool {
	for _, base := range baseTypes {
		if _, ok := seen[base]; ok {
			continue
		}
		seen[base] = struct{}{}
		if match(base) {
			return true
		}
		if next := getBaseTypesForType(tc, base); len(next) > 0 {
			if matchesAnyBaseType(tc, next, match, seen) {
				return true
			}
		}
	}
	return false
}

// IsArrayMethodCallWithPredicate reports whether node invokes an array
// predicate method (`every`, `filter`, `find`, `findIndex`, `findLast`,
// `findLastIndex`, `some`) on an array or tuple receiver, mirroring
// @typescript-eslint's `isArrayMethodCallWithPredicate`.
//
// Dotted accesses take the zero-allocation syntactic fast path; computed keys
// are resolved via `staticeval` (`rulectx.ForWithCallEscapes(ctx).EvalAccessExpressionName`),
// matching upstream's `getStaticMemberAccessValue` (so unmodified constant
// objects/tuples like `const methods = { pick: 'filter' } as const; xs[methods.pick]`
// match, while ambient `declare const method: 'filter'` and call-mutated objects
// do not).
func IsArrayMethodCallWithPredicate(ctx rule.RuleContext, node *ast.CallExpression) bool {
	if node == nil || ctx.TypeChecker == nil {
		return false
	}
	return IsArrayMethodCalleeWithPredicate(ctx, utils.ESTreeCallCallee(node.Expression))
}

// IsArrayMethodCalleeWithPredicate checks an already-unwrapped call callee
// (produced by utils.ESTreeCallCallee) for an array predicate method call,
// letting callers that pre-filter non-access callees avoid unwrapping twice.
func IsArrayMethodCalleeWithPredicate(ctx rule.RuleContext, callee *ast.Node) bool {
	if ctx.TypeChecker == nil || callee == nil || !ast.IsAccessExpression(callee) {
		return false
	}

	var (
		propertyName string
		ok           bool
	)
	if callee.Kind == ast.KindElementAccessExpression {
		propertyName, ok = rulectx.ForWithCallEscapes(ctx).EvalAccessExpressionName(callee)
	} else {
		propertyName, ok = utils.AccessExpressionStaticName(callee)
	}
	if !ok {
		return false
	}
	return utils.IsArrayMethodCallWithPredicateName(ctx.TypeChecker, callee, propertyName)
}

// IsUndefinedLiteral reports whether node (after unwrapping parentheses) is an
// unshadowed `undefined` identifier. When no TypeChecker or Program is
// available, any `undefined` identifier is treated as the global literal; when
// type information is present, every declaration of its symbol must come from
// a declaration file (`.d.ts`) so local parameters or variables named
// `undefined` return false.
func IsUndefinedLiteral(ctx rule.RuleContext, node *ast.Node) bool {
	if node == nil {
		return false
	}
	node = ast.SkipParentheses(node)
	if node == nil || node.Kind != ast.KindIdentifier {
		return false
	}
	id := node.AsIdentifier()
	if id == nil || id.Text != "undefined" {
		return false
	}
	if ctx.TypeChecker == nil || program.FromContext(&ctx) == nil {
		return true
	}
	sym := ctx.TypeChecker.GetSymbolAtLocation(node)
	if sym == nil || len(sym.Declarations()) == 0 {
		return true
	}
	for _, decl := range sym.Declarations() {
		if decl == nil {
			return false
		}
		sourceFile := ast.GetSourceFileOfNode(decl)
		if sourceFile == nil || !sourceFile.IsDeclarationFile {
			return false
		}
	}
	return true
}
