// Package typescriptutil collects helpers shared across rules in the
// @typescript-eslint plugin. Anything specific to a single rule stays with
// the rule; whatever a second rule needs (or would naturally re-implement
// with the same semantics) lives here.
package typescriptutil

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// IsReferenceToGlobalIdentifier reports whether ident refers to a global
// binding rather than a declaration in the current file's enclosing lexical
// scopes.
//
// Delegating to ctx.Refs.ResolveInFile walks the binder's lexical scope tables
// in O(scope depth) using ident's own declaration space (value space for
// expressions such as `typeof X` and `String(...)`, type space for type
// annotations and `implements`/`extends` heritage clauses). That keeps
// type-only bindings (such as generic type parameters or `interface`
// declarations) from shadowing runtime value references, keeps value-only
// bindings from shadowing type references, avoids the binder's static-member
// early abort on class type parameters during value lookups, and ignores
// declarations in lib files or `declare global { ... }` blocks outside the
// augmentation itself.
func IsReferenceToGlobalIdentifier(ctx rule.RuleContext, ident *ast.Node) bool {
	if ident == nil || ident.Kind != ast.KindIdentifier || ctx.Refs == nil {
		return true
	}
	return ctx.Refs.ResolveInFile(ident) == nil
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

// FirstSpreadIndex returns the index of the first SpreadElement argument in a
// call expression, or -1 when there is none. Arguments before the first spread
// can still be mapped to parameters by index; arguments at or past it cannot.
//
// Extracted from no_unnecessary_condition because strict_boolean_expressions
// needs the same predicate-parameter mapping; mirrors typescript-eslint's
// `firstSpreadIndex` helper.
func FirstSpreadIndex(callExpr *ast.CallExpression) int {
	for i, arg := range callExpr.Arguments.Nodes {
		if ast.IsSpreadElement(arg) {
			return i
		}
	}
	return -1
}

// FindTruthinessAssertedArgument returns the argument node corresponding to a
// truthiness-assertion call (`function f(x): asserts x`), or nil when the call
// is not such an assertion. Mirrors typescript-eslint's
// `findTruthinessAssertedArgument`:
//   - the resolved signature must carry an `asserts` type predicate with no
//     `Type()` (a truthiness assertion, not a type guard);
//   - the asserted parameter index must map to an argument before any spread.
//
// Extracted from no_unnecessary_condition to satisfy the plugin's
// duplicate-across-rules rule (strict_boolean_expressions consumes the same
// helper for its CallExpression listener).
func FindTruthinessAssertedArgument(tc *checker.Checker, callExpr *ast.CallExpression) *ast.Node {
	sig := checker.Checker_getResolvedSignature(tc, callExpr.AsNode(), nil, checker.CheckModeNormal)
	if sig == nil {
		return nil
	}

	predicate := tc.GetTypePredicateOfSignature(sig)
	if predicate == nil {
		return nil
	}

	if predicate.Type() != nil {
		return nil
	}

	if predicate.Kind() != checker.TypePredicateKindAssertsIdentifier {
		return nil
	}

	paramIndex := predicate.ParameterIndex()
	spreadIdx := FirstSpreadIndex(callExpr)
	if spreadIdx >= 0 && int(paramIndex) >= spreadIdx {
		return nil
	}
	if int(paramIndex) >= len(callExpr.Arguments.Nodes) {
		return nil
	}
	return callExpr.Arguments.Nodes[paramIndex]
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
