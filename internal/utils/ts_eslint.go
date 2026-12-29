package utils

import (
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

type ConstraintTypeInfo struct {
	ConstraintType  *checker.Type
	IsTypeParameter bool
}

/**
 * Returns whether the type is a generic and what its constraint is.
 *
 * If the type is not a generic, `isTypeParameter` will be `false`, and
 * `constraintType` will be the same as the input type.
 *
 * If the type is a generic, and it is constrained, `isTypeParameter` will be
 * `true`, and `constraintType` will be the constraint type.
 *
 * If the type is a generic, but it is not constrained, `constraintType` will be
 * `undefined` (rather than an `unknown` type), due to https://github.com/microsoft/TypeScript/issues/60475
 *
 * Successor to {@link getConstrainedTypeAtLocation} due to https://github.com/typescript-eslint/typescript-eslint/issues/10438
 *
 * This is considered internal since it is unstable for now and may have breaking changes at any time.
 * Use at your own risk.
 *
 * @internal
 *
 */
func GetConstraintInfo(
	typeChecker *checker.Checker,
	t *checker.Type,
) (constraintType *checker.Type, isTypeParameter bool) {
	if checker.Type_flags(t)&checker.TypeFlagsTypeParameter != 0 {
		return checker.Checker_getBaseConstraintOfType(typeChecker, t), true
	}
	return t, false
}

type TypeAwaitable int32

const (
	TypeAwaitableAlways TypeAwaitable = iota
	TypeAwaitableNever
	TypeAwaitableMay
)

func NeedsToBeAwaited(
	typeChecker *checker.Checker,
	node *ast.Node,
	t *checker.Type,
) TypeAwaitable {
	constraintType, isTypeParameter := GetConstraintInfo(typeChecker, t)

	// unconstrained generic types should be treated as unknown
	if isTypeParameter && constraintType == nil {
		return TypeAwaitableMay
	}

	// `any` and `unknown` types may need to be awaited
	if IsTypeAnyType(constraintType) || IsTypeUnknownType(constraintType) {
		return TypeAwaitableMay
	}

	// 'thenable' values should always be be awaited
	if IsThenableType(typeChecker, node, constraintType) {
		return TypeAwaitableAlways
	}

	// anything else should not be awaited
	return TypeAwaitableNever
}

func GetConstrainedTypeAtLocation(typeChecker *checker.Checker, node *ast.Node) *checker.Type {
	nodeType := typeChecker.GetTypeAtLocation(node)

	constraint := checker.Checker_getBaseConstraintOfType(typeChecker, nodeType)
	if constraint != nil {
		return constraint
	}

	return nodeType
}

const (
	stringTypeTrue                      = -1
	stringTypeFalsePerm                 = -2
	stringTypeVisiting                  = -3
	recursiveStringTypeFlags            = checker.TypeFlagsTypeParameter | checker.TypeFlagsUnion | checker.TypeFlagsIntersection
	nonRecursiveFallbackStringTypeFlags = checker.TypeFlagsConditional | checker.TypeFlagsIndexedAccess | checker.TypeFlagsIndex | checker.TypeFlagsSubstitution
)

// stringTypeMemo tracks cycle detection and memoization for recursive
// IsStringTypeName evaluations. entries maps each visited recursive type to:
//   - stringTypeTrue (-1): finalized true
//   - stringTypeFalsePerm (-2): finalized false (independent of active cycles)
//   - stringTypeVisiting (-3): active on the current recursion stack
//   - >= 0: tentatively false at that epoch; valid while equal to epoch, and
//     invalidated in O(1) whenever any cycle target resolves to true and
//     increments epoch.
type stringTypeMemo struct {
	entries      map[*checker.Type]int
	cycleTargets map[*checker.Type]struct{}
	epoch        int
}

func fastPrimitiveTypeName(typeChecker *checker.Checker, t *checker.Type, flags checker.TypeFlags) (string, bool) {
	// Fast-path verified primitive/intrinsic flags whose TypeToString output is
	// fixed in tsgo's nodebuilder before any alias check. TypeFlagsAny is
	// deliberately excluded because it covers aliased `any`, `unresolved`, and
	// `intrinsic` marker types that serialize differently.
	switch flags {
	case checker.TypeFlagsUnknown:
		return "unknown", true
	case checker.TypeFlagsNumber:
		return "number", true
	case checker.TypeFlagsBigInt:
		return "bigint", true
	case checker.TypeFlagsVoid:
		return "void", true
	case checker.TypeFlagsUndefined:
		return "undefined", true
	case checker.TypeFlagsNull:
		return "null", true
	case checker.TypeFlagsNever:
		return "never", true
	case checker.TypeFlagsESSymbol:
		return "symbol", true
	case checker.TypeFlagsNonPrimitive:
		return "object", true
	case checker.TypeFlagsBoolean | checker.TypeFlagsUnion:
		if checker.Type_alias(t) == nil {
			return "boolean", true
		}
		return typeChecker.TypeToString(t), true
	}
	return "", false
}

func typeParameterConstraintType(typeChecker *checker.Checker, t *checker.Type) *checker.Type {
	// `type.getConstraint()` method doesn't return the constraint type of
	// the type parameter for some reason. So this gets the constraint type
	// via AST.
	symbol := checker.Type_symbol(t)
	if symbol == nil {
		return nil
	}
	decls := symbol.Declarations()
	if len(decls) > 0 && ast.IsTypeParameterDeclaration(decls[0]) {
		typeParamDecl := decls[0].AsTypeParameterDeclaration()
		if typeParamDecl.Constraint != nil {
			return checker.Checker_getTypeFromTypeNode(typeChecker, typeParamDecl.Constraint)
		}
	}
	return nil
}

/**
 * Get the type name of a given type.
 * @param typeChecker The context sensitive TypeScript TypeChecker.
 * @param type The type to get the name of.
 */
func GetTypeName(
	typeChecker *checker.Checker,
	t *checker.Type,
) string {
	if t == nil {
		return typeChecker.TypeToString(t)
	}
	flags := checker.Type_flags(t)

	// It handles `string` and string literal types as string.
	if flags&checker.TypeFlagsStringLike != 0 {
		return "string"
	}

	if name, ok := fastPrimitiveTypeName(typeChecker, t, flags); ok {
		return name
	}

	// If the type is a type parameter which extends primitive string types,
	// follow its constraint chain iteratively while guarding against circular
	// constraints (`T extends T`, `T extends U, U extends T`).
	if flags&checker.TypeFlagsTypeParameter != 0 {
		orig := t
		var seen map[*checker.Type]struct{}
		for hops := 0; flags&checker.TypeFlagsTypeParameter != 0; hops++ {
			constraint := typeParameterConstraintType(typeChecker, t)
			if constraint == nil {
				return typeChecker.TypeToString(t)
			}
			if constraint == t {
				return typeChecker.TypeToString(orig)
			}
			if hops > 0 {
				if seen == nil {
					seen = make(map[*checker.Type]struct{}, 4)
					seen[orig] = struct{}{}
				}
				if _, dup := seen[constraint]; dup {
					return typeChecker.TypeToString(orig)
				}
				seen[t] = struct{}{}
			}
			t = constraint
			flags = checker.Type_flags(t)
			if flags&checker.TypeFlagsStringLike != 0 {
				return "string"
			}
			if name, ok := fastPrimitiveTypeName(typeChecker, t, flags); ok {
				return name
			}
		}
	}

	// If the type is a union and all types in the union are string like,
	// return `string`. For example:
	// - `"a" | "b"` is string.
	// - `string | string[]` is not string.
	if flags&checker.TypeFlagsUnion != 0 {
		var memo stringTypeMemo
		if allUnionPartsStringTypeName(typeChecker, UnionTypeParts(t), &memo) {
			return "string"
		}
	}

	// If the type is an intersection and a type in the intersection is string
	// like, return `string`. For example: `string & {__htmlEscaped: void}`
	if flags&checker.TypeFlagsIntersection != 0 {
		var memo stringTypeMemo
		if someIntersectionPartStringTypeName(typeChecker, IntersectionTypeParts(t), &memo) {
			return "string"
		}
	}

	return typeChecker.TypeToString(t)
}

func allUnionPartsStringTypeName(typeChecker *checker.Checker, parts []*checker.Type, memo *stringTypeMemo) bool {
	for _, part := range parts {
		if ok, _ := isStringTypeNameRec(typeChecker, part, memo); !ok {
			return false
		}
	}
	return true
}

func someIntersectionPartStringTypeName(typeChecker *checker.Checker, parts []*checker.Type, memo *stringTypeMemo) bool {
	for _, part := range parts {
		if ok, _ := isStringTypeNameRec(typeChecker, part, memo); ok {
			return true
		}
	}
	return false
}

// symbolMayPrintAsString reports whether a symbol can serialize to `"string"`
// in TypeToString — either directly named `string`, or an anonymous class
// expression (`InternalSymbolNameClass`) or default export
// (`InternalSymbolNameDefault`) whose display name is derived from its binding
// or declaration name.
func symbolMayPrintAsString(sym *ast.Symbol) bool {
	if sym == nil {
		return false
	}
	name := sym.Name()
	return name == "string" || name == ast.InternalSymbolNameClass || name == ast.InternalSymbolNameDefault
}

// IsStringTypeName reports whether GetTypeName(typeChecker, t) == "string"
// without serializing unrelated non-string types via TypeToString.
//
// Cycle and diamond tracking state is allocated lazily only when descending
// into nested type parameters, unions, or intersections so flat primitive and
// object-union queries remain allocation-free.
func IsStringTypeName(
	typeChecker *checker.Checker,
	t *checker.Type,
) bool {
	if t == nil {
		return false
	}
	flags := checker.Type_flags(t)
	if flags&checker.TypeFlagsStringLike != 0 {
		return true
	}
	if flags&recursiveStringTypeFlags == 0 {
		if flags&nonRecursiveFallbackStringTypeFlags == 0 &&
			checker.Type_alias(t) == nil &&
			checker.Type_symbol(t) == nil {
			return false
		}
		return isNonRecursiveStringTypeName(typeChecker, t, flags)
	}
	var memo stringTypeMemo
	ok, _ := isStringTypeNameRec(typeChecker, t, &memo)
	return ok
}

func isNonRecursiveStringTypeName(typeChecker *checker.Checker, t *checker.Type, flags checker.TypeFlags) bool {
	// Only deferred/instantiable types that can serialize to `"string"` via
	// TypeToString need the printer fallback; other non-string types can only
	// print `"string"` when their alias, symbol, or parent enum symbol may
	// serialize as `"string"`.
	if flags&nonRecursiveFallbackStringTypeFlags != 0 {
		return typeChecker.TypeToString(t) == "string"
	}
	if alias := checker.Type_alias(t); alias != nil && symbolMayPrintAsString(alias.Symbol()) {
		return typeChecker.TypeToString(t) == "string"
	}
	if sym := checker.Type_symbol(t); sym != nil {
		if symbolMayPrintAsString(sym) || (flags&checker.TypeFlagsEnumLike != 0 && symbolMayPrintAsString(sym.Parent())) {
			return typeChecker.TypeToString(t) == "string"
		}
	}
	return false
}

// isStringTypeNameRec evaluates IsStringTypeName with lazy cycle detection and
// epoch-tagged tentative-false memoization. Returns (result, hitCycle), where
// hitCycle indicates that a false result depended on an active cycle or a
// tentative-false cache entry and must remain tentative until invalidated or
// discarded.
func isStringTypeNameRec(
	typeChecker *checker.Checker,
	t *checker.Type,
	memo *stringTypeMemo,
) (bool, bool) {
	if t == nil {
		return false, false
	}
	flags := checker.Type_flags(t)
	if flags&checker.TypeFlagsStringLike != 0 {
		return true, false
	}
	if flags&recursiveStringTypeFlags == 0 {
		return isNonRecursiveStringTypeName(typeChecker, t, flags), false
	}

	if memo.entries != nil {
		if val, ok := memo.entries[t]; ok {
			switch {
			case val == stringTypeVisiting:
				if memo.cycleTargets == nil {
					memo.cycleTargets = make(map[*checker.Type]struct{}, 4)
				}
				memo.cycleTargets[t] = struct{}{}
				return false, true
			case val == stringTypeTrue:
				return true, false
			case val == stringTypeFalsePerm:
				return false, false
			case val >= 0 && val == memo.epoch:
				return false, true
			}
			// Stale tentative-false entry (val < memo.epoch): re-evaluate t.
		}
		memo.entries[t] = stringTypeVisiting
	}

	entryEpoch := memo.epoch

	ensureTracked := func() {
		if memo.entries == nil {
			memo.entries = make(map[*checker.Type]int, 8)
			memo.entries[t] = stringTypeVisiting
		}
	}

	finish := func(res bool, hitCycle bool) (bool, bool) {
		if memo.entries == nil {
			return res, hitCycle
		}
		if res {
			memo.entries[t] = stringTypeTrue
			if _, wasTarget := memo.cycleTargets[t]; wasTarget {
				delete(memo.cycleTargets, t)
				memo.epoch++
			}
			return true, false
		}
		if hitCycle {
			delete(memo.cycleTargets, t)
			// Tag with entryEpoch so any mid-subtree cycle flip (which bumped
			// memo.epoch) automatically marks this tentative result stale.
			memo.entries[t] = entryEpoch
			return false, true
		}
		memo.entries[t] = stringTypeFalsePerm
		return false, false
	}

	if flags&checker.TypeFlagsTypeParameter != 0 {
		if constraint := typeParameterConstraintType(typeChecker, t); constraint != nil {
			if constraint == t {
				res := symbolMayPrintAsString(checker.Type_symbol(t)) && typeChecker.TypeToString(t) == "string"
				return finish(res, false)
			}
			if checker.Type_flags(constraint)&recursiveStringTypeFlags != 0 {
				ensureTracked()
			}
			res, hitCycle := isStringTypeNameRec(typeChecker, constraint, memo)
			if !res && hitCycle &&
				checker.Type_flags(constraint)&checker.TypeFlagsTypeParameter != 0 &&
				symbolMayPrintAsString(checker.Type_symbol(t)) {
				// Pure TypeParameter cycle (`<string extends U, U extends string>`):
				// GetTypeName falls back to TypeToString(orig).
				res = typeChecker.TypeToString(t) == "string"
			}
			return finish(res, hitCycle)
		}
		if symbolMayPrintAsString(checker.Type_symbol(t)) {
			return finish(typeChecker.TypeToString(t) == "string", false)
		}
		return finish(false, false)
	}

	if flags&checker.TypeFlagsUnion != 0 {
		if flags&checker.TypeFlagsBoolean != 0 {
			if alias := checker.Type_alias(t); alias != nil && symbolMayPrintAsString(alias.Symbol()) {
				return finish(typeChecker.TypeToString(t) == "string", false)
			}
			return finish(false, false)
		}
		parts := UnionTypeParts(t)
		allString := true
		hitCycle := false
		for _, part := range parts {
			if checker.Type_flags(part)&recursiveStringTypeFlags != 0 {
				ensureTracked()
			}
			ok, partCycle := isStringTypeNameRec(typeChecker, part, memo)
			if partCycle {
				hitCycle = true
			}
			if !ok {
				allString = false
				break
			}
		}
		if allString {
			return finish(true, false)
		}
		// A union containing an intersection that reduces to `never` (e.g.
		// `({ a: 1 } & { a: 2 }) | string`) simplifies inside TypeToString via
		// getReducedType and can serialize to `"string"`.
		if checker.Type_objectFlags(t)&checker.ObjectFlagsContainsIntersections != 0 {
			if typeChecker.TypeToString(t) == "string" {
				return finish(true, false)
			}
		}
		// A member union covering every member of a numeric enum named `string`
		// (e.g. `string.A | string.B`) collapses back to `"string"` inside
		// TypeToString's formatUnionTypes.
		for _, part := range parts {
			if checker.Type_flags(part)&checker.TypeFlagsEnumLike != 0 {
				if partSym := checker.Type_symbol(part); partSym != nil && symbolMayPrintAsString(partSym.Parent()) {
					if typeChecker.TypeToString(t) == "string" {
						return finish(true, false)
					}
					break
				}
			}
		}
		return finish(isNonRecursiveStringTypeName(typeChecker, t, flags), hitCycle)
	}

	if flags&checker.TypeFlagsIntersection != 0 {
		hitCycle := false
		for _, part := range IntersectionTypeParts(t) {
			if checker.Type_flags(part)&recursiveStringTypeFlags != 0 {
				ensureTracked()
			}
			ok, partCycle := isStringTypeNameRec(typeChecker, part, memo)
			if ok {
				return finish(true, false)
			}
			if partCycle {
				hitCycle = true
			}
		}
		return finish(isNonRecursiveStringTypeName(typeChecker, t, flags), hitCycle)
	}

	return finish(isNonRecursiveStringTypeName(typeChecker, t, flags), false)
}

/**
 * Gets the location of the head of the given for statement variant for reporting.
 *
 * - `for (const foo in bar) expressionOrBlock`
 *    ^^^^^^^^^^^^^^^^^^^^^^
 *
 * - `for (const foo of bar) expressionOrBlock`
 *    ^^^^^^^^^^^^^^^^^^^^^^
 *
 * - `for await (const foo of bar) expressionOrBlock`
 *    ^^^^^^^^^^^^^^^^^^^^^^^^^^^^
 *
 * - `for (let i = 0; i < 10; i++) expressionOrBlock`
 *    ^^^^^^^^^^^^^^^^^^^^^^^^^^^^
 */
func GetForStatementHeadLoc(
	sourceFile *ast.SourceFile,
	node *ast.Node,
) core.TextRange {
	var statement *ast.Node
	if ast.IsForStatement(node) {
		statement = node.AsForStatement().Statement
	} else {
		statement = node.AsForInOrOfStatement().Statement
	}
	return TrimNodeTextRange(sourceFile, node).WithEnd(statement.Pos())
}

/**
 * Gets the location of a function node's "head" for reporting.
 * Matches the behavior of typescript-eslint's getFunctionHeadLoc:
 *
 * - `function foo() {}`         → `function foo`
 * - `(function() {})`           → `function`
 * - `() => {}`                  → `=>`
 * - `class A { method() {} }`   → `method`
 * - `class A { get foo() {} }`  → `get foo`
 * - `class A { static async foo() {} }` → `static async foo`
 * - `class A { foo = () => {} }` → `foo = `
 * - `{ foo: function() {} }`    → `foo: function`
 * - `export default function() {}` → `function`
 */
func GetFunctionHeadLoc(sourceFile *ast.SourceFile, node *ast.Node) core.TextRange {
	// ESTree exposes neither parentheses nor hosted JSDoc cast wrappers, so the
	// function value still has the property that holds it as its parent.
	parent := ESTreeParent(node)

	switch node.Kind {
	case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
		start := NodeTextRangeSkippingDecorators(sourceFile, node)
		// @typescript-eslint represents accessors directly owned by an
		// interface or type literal as TSMethodSignature nodes. Its function-head
		// helper searches the complete signature for the first real `(` token, so
		// a parenthesized or call-expression computed key can end the range before
		// the parameter list. Use the parsed token tree here: a raw scanner would
		// misread `(` inside a regular-expression literal as punctuation.
		if isTypeAccessorSignature(node) {
			if parenPos := findFirstParsedOpenParenStart(sourceFile, node, start.Pos()); parenPos >= 0 {
				return start.WithEnd(parenPos)
			}
		}
		// Start scanning for the parameters `(` after any decorator factory
		// (e.g. `@dec()`), after the method name, and after any type parameter
		// list (so a `(` inside `<T extends () => void>` is not matched).
		searchFrom := start.Pos()
		if name := node.Name(); name != nil {
			searchFrom = name.End()
		}
		if tpEnd := typeParametersEnd(node); tpEnd > searchFrom {
			searchFrom = tpEnd
		}
		if parenPos := findOpenParenPosFrom(sourceFile, searchFrom, node.End()); parenPos >= 0 {
			return start.WithEnd(parenPos)
		}
		if node.Body() != nil {
			return start.WithEnd(node.Body().Pos())
		}
		return start

	case ast.KindArrowFunction:
		if holdsFunctionValue(parent) {
			start := NodeTextRangeSkippingDecorators(sourceFile, parent)
			return start.WithEnd(openingParenOfParamsPos(sourceFile, node))
		}
		af := node.AsArrowFunction()
		arrowRange := scanner.GetRangeOfTokenAtPosition(sourceFile, af.EqualsGreaterThanToken.Pos())
		return core.NewTextRange(arrowRange.Pos(), arrowRange.End())

	case ast.KindFunctionExpression:
		if holdsFunctionValue(parent) {
			start := NodeTextRangeSkippingDecorators(sourceFile, parent)
			if parenPos := findOpenParenPos(sourceFile, node); parenPos >= 0 {
				return start.WithEnd(parenPos)
			}
			if node.Body() != nil {
				return start.WithEnd(node.Body().Pos())
			}
			return start
		}
		start := TrimNodeTextRange(sourceFile, node)
		if parenPos := findOpenParenPos(sourceFile, node); parenPos >= 0 {
			return start.WithEnd(parenPos)
		}
		if node.Body() != nil {
			return start.WithEnd(node.Body().Pos())
		}
		return start

	case ast.KindFunctionDeclaration:
		start := FindFunctionKeywordPos(sourceFile, node)
		if parenPos := findOpenParenPos(sourceFile, node); parenPos >= 0 {
			return core.NewTextRange(start, parenPos)
		}
		if node.Body() != nil {
			return core.NewTextRange(start, node.Body().Pos())
		}
		return TrimNodeTextRange(sourceFile, node)

	case ast.KindFunctionType:
		// Mirror ESLint's astUtils.getFunctionHeadLoc fallback for
		// TSFunctionType: range from the node's start to the opening '(' of
		// its parameters. With no type parameters this collapses to a
		// zero-width position at '('; with `<T>(...)` the range covers the
		// type-parameter list, exactly as upstream produces.
		trimmed := TrimNodeTextRange(sourceFile, node)
		if parenPos := findOpenParenPos(sourceFile, node); parenPos >= 0 {
			return trimmed.WithEnd(parenPos)
		}
		return trimmed
	}

	return TrimNodeTextRange(sourceFile, node)
}

// BodyLikeRange returns the [pos, end) execution span for function-like and
// implicit scope-bearing nodes. Expressions in computed keys or decorators sit
// outside this span, so callers can attribute await/yield-like nodes to the
// enclosing runtime scope instead of the declaration they decorate.
func BodyLikeRange(node *ast.Node) (int, int, bool) {
	switch node.Kind {
	case ast.KindFunctionDeclaration,
		ast.KindFunctionExpression,
		ast.KindMethodDeclaration,
		ast.KindArrowFunction,
		ast.KindGetAccessor,
		ast.KindSetAccessor,
		ast.KindConstructor:
		body := node.Body()
		if body == nil {
			return 0, 0, false
		}
		pos := body.Pos()
		if params := node.ParameterList(); params != nil {
			pos = params.Loc.Pos()
		}
		return pos, body.End(), true
	case ast.KindPropertyDeclaration:
		init := node.AsPropertyDeclaration().Initializer
		if init == nil {
			return 0, 0, false
		}
		return init.Pos(), init.End(), true
	case ast.KindClassStaticBlockDeclaration:
		body := node.AsClassStaticBlockDeclaration().Body
		if body == nil {
			return 0, 0, false
		}
		return body.Pos(), body.End(), true
	}
	return 0, 0, false
}

// HasNonEmptyFunctionBody reports whether a function-like node has executable
// body content. Expression-bodied arrows count as non-empty; empty blocks and
// body-less declarations do not.
func HasNonEmptyFunctionBody(node *ast.Node) bool {
	body := node.Body()
	if body == nil {
		return false
	}
	if body.Kind != ast.KindBlock {
		return true
	}
	block := body.AsBlock()
	return block != nil && block.Statements != nil && len(block.Statements.Nodes) > 0
}

// GetFunctionNameWithKind mirrors ESLint's astUtils.getFunctionNameWithKind.
// It produces a human-readable description of the function used in diagnostic
// messages (e.g., `"function 'foo'"`, `"static private method '#bar'"`,
// `"arrow function"`, `"constructor"`). Modifier order matches ESLint:
// static, private, async, generator, then the function-kind keyword.
//
// For nameless function-likes, walks the parent (VariableDeclaration,
// PropertyAssignment, PropertyDeclaration, PropertySignature,
// TypeAliasDeclaration) to recover the binding name where ESLint does the
// same via its `getName` / `getOuterName` helpers.
//
// For a FunctionExpression assigned as the value of an object literal
// property (`var obj = { foo: function () {} }`), classifies the node as a
// "method" — ESTree models that case via `Property.value === FunctionExpression`
// and ESLint's classifier emits "method"; tsgo only collapses method-shorthand
// (`{ foo() {} }`) into MethodDeclaration, so we recover the same description
// from the parent.
//
// Callers that need the upper-cased form (e.g., as the leading {{name}}
// placeholder of a sentence) should apply UpperCaseFirstASCII — this helper
// returns the lower-cased form to keep call sites simple.
func GetFunctionNameWithKind(node *ast.Node) string {
	if node.Kind == ast.KindConstructor {
		return "constructor"
	}

	flags := ast.GetFunctionFlags(node)
	isAsync := flags&ast.FunctionFlagsAsync != 0
	isGenerator := flags&ast.FunctionFlagsGenerator != 0

	parent := ESTreeParent(node)
	isStatic, isPrivate := false, false
	// Direct class member (MethodDeclaration / GetAccessor / SetAccessor):
	// modifiers and private-key live on the function-like node itself.
	if parent != nil && (parent.Kind == ast.KindClassDeclaration || parent.Kind == ast.KindClassExpression) {
		switch node.Kind {
		case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
			isStatic = ast.HasSyntacticModifier(node, ast.ModifierFlagsStatic)
			if n := node.Name(); n != nil && n.Kind == ast.KindPrivateIdentifier {
				isPrivate = true
			}
		}
	}
	// Class field with arrow / function-expression initializer: modifiers and
	// private-key live on the surrounding PropertyDeclaration. Mirrors ESLint
	// v9's `parent.type === "PropertyDefinition" && parent.value === node`
	// branch in `astUtils.getFunctionNameWithKind`.
	if parent != nil && parent.Kind == ast.KindPropertyDeclaration &&
		!ast.HasSyntacticModifier(parent, ast.ModifierFlagsAccessor) {
		if grandparent := parent.Parent; grandparent != nil &&
			(grandparent.Kind == ast.KindClassDeclaration || grandparent.Kind == ast.KindClassExpression) {
			switch node.Kind {
			case ast.KindArrowFunction, ast.KindFunctionExpression:
				if ast.HasSyntacticModifier(parent, ast.ModifierFlagsStatic) {
					isStatic = true
				}
				if n := parent.Name(); n != nil && n.Kind == ast.KindPrivateIdentifier {
					isPrivate = true
				}
			}
		}
	}

	var tokens []string
	if isStatic {
		tokens = append(tokens, "static")
	}
	if isPrivate {
		tokens = append(tokens, "private")
	}
	if isAsync {
		tokens = append(tokens, "async")
	}
	if isGenerator {
		tokens = append(tokens, "generator")
	}

	switch node.Kind {
	case ast.KindGetAccessor:
		tokens = append(tokens, "getter")
	case ast.KindSetAccessor:
		tokens = append(tokens, "setter")
	case ast.KindMethodDeclaration:
		tokens = append(tokens, "method")
	case ast.KindArrowFunction:
		tokens = append(tokens, "arrow", "function")
	case ast.KindFunctionExpression:
		if parent != nil && parent.Kind == ast.KindPropertyAssignment {
			tokens = append(tokens, "method")
		} else {
			tokens = append(tokens, "function")
		}
	default:
		tokens = append(tokens, "function")
	}

	// Upstream reads the key of a `Property` / `MethodDefinition` /
	// `PropertyDefinition` parent, but has no `AccessorProperty` case, so an
	// auto-accessor's initializer is named only by whatever name it carries
	// itself.
	name := ""
	if parent != nil && parent.Kind == ast.KindPropertyDeclaration &&
		ast.HasSyntacticModifier(parent, ast.ModifierFlagsAccessor) {
		if n := node.Name(); n != nil && n.Kind == ast.KindIdentifier {
			name = n.AsIdentifier().Text
		}
	} else {
		name = getFunctionDisplayName(node)
	}
	if name != "" {
		tokens = append(tokens, fmt.Sprintf("'%s'", name))
	}

	return strings.Join(tokens, " ")
}

// IsES5Constructor mirrors ESLint's `astUtils.isES5Constructor`: a function
// with a name of its own whose first character differs from its own lowercase
// form is treated as an ES5-style constructor. Only a function declaration or
// function expression can carry such a name; every other function-like node
// (arrow, method, accessor) reports false.
func IsES5Constructor(node *ast.Node) bool {
	var name *ast.Node
	switch node.Kind {
	case ast.KindFunctionDeclaration:
		name = node.AsFunctionDeclaration().Name()
	case ast.KindFunctionExpression:
		name = node.AsFunctionExpression().Name()
	default:
		return false
	}
	if name == nil || !ast.IsIdentifier(name) {
		return false
	}
	return StartsWithUpperCase(name.AsIdentifier().Text)
}

// StartsWithUpperCase mirrors ESLint's `s[0] !== s[0].toLocaleLowerCase()`,
// which reads the first UTF-16 code unit. A character counts when it has a
// distinct lowercase form, so `Á` and the Roman numeral `Ⅰ` qualify while
// `_` and `$` do not. A character outside the BMP is read as a lone surrogate,
// which is its own lowercase form, so `𐐀` does not qualify.
func StartsWithUpperCase(s string) bool {
	r, size := utf8.DecodeRuneInString(s)
	if r > 0xFFFF {
		return false
	}
	first := s[:size]
	return ecmascript.StringToLocaleLowerCase(first) != first
}

// GetFunctionNameWithKindCore mirrors ESLint core's astUtils.getFunctionNameWithKind.
// It intentionally does not walk from a function expression or arrow function
// to an enclosing variable declaration when resolving names. Core rules such
// as complexity and max-params rely on that narrower behavior for message text.
func GetFunctionNameWithKindCore(node *ast.Node) string {
	if node.Kind == ast.KindConstructor {
		if !ast.HasSyntacticModifier(node, ast.ModifierFlagsStatic) {
			return "constructor"
		}
		// tsgo parses a `static` member named `constructor` as a
		// ConstructorDeclaration too, which every JS parser reads as an
		// ordinary static method keyed `constructor`. A constructor's
		// modifiers are not what ast.GetFunctionFlags looks at, so `async` is
		// read here; `*constructor` parses as a method and never lands here.
		tokens := []string{"static"}
		if ast.HasSyntacticModifier(node, ast.ModifierFlagsAsync) {
			tokens = append(tokens, "async")
		}
		return strings.Join(append(tokens, "method", "'constructor'"), " ")
	}

	// ESTree exposes neither parentheses nor wrappers synthesized from JSDoc
	// casts, so a function wrapped only in those nodes still has the surrounding
	// property as its parent.
	parent := ESTreeParent(node)
	if parent == nil {
		return "function"
	}

	tokens := []string{}

	isClassMember := isCoreDirectClassMember(node)
	isClassFieldValue := isCoreClassFieldInitializer(node, parent)
	if isClassMember || isClassFieldValue {
		owner := node
		if isClassFieldValue {
			owner = parent
		}
		if ast.HasSyntacticModifier(owner, ast.ModifierFlagsStatic) {
			tokens = append(tokens, "static")
		}
		if name := owner.Name(); name != nil && name.Kind == ast.KindPrivateIdentifier {
			tokens = append(tokens, "private")
		}
	}

	flags := ast.GetFunctionFlags(node)
	if flags&ast.FunctionFlagsAsync != 0 {
		tokens = append(tokens, "async")
	}
	if flags&ast.FunctionFlagsGenerator != 0 {
		tokens = append(tokens, "generator")
	}

	switch {
	case node.Kind == ast.KindGetAccessor:
		tokens = append(tokens, "getter")
	case node.Kind == ast.KindSetAccessor:
		tokens = append(tokens, "setter")
	case node.Kind == ast.KindMethodDeclaration:
		tokens = append(tokens, "method")
	case parent.Kind == ast.KindPropertyAssignment:
		tokens = append(tokens, "method")
	case isClassFieldValue:
		tokens = append(tokens, "method")
	case node.Kind == ast.KindArrowFunction:
		tokens = append(tokens, "arrow", "function")
	default:
		tokens = append(tokens, "function")
	}

	switch {
	case parent.Kind == ast.KindPropertyAssignment:
		appendCoreFunctionNameFromOwner(&tokens, parent, node)
	case isClassFieldValue:
		appendCoreFunctionNameFromOwner(&tokens, parent, node)
	case node.Kind == ast.KindMethodDeclaration ||
		node.Kind == ast.KindGetAccessor ||
		node.Kind == ast.KindSetAccessor:
		appendCoreFunctionNameFromOwner(&tokens, node, node)
	default:
		if id := coreFunctionNodeIdentifier(node); id != "" {
			tokens = append(tokens, fmt.Sprintf("'%s'", id))
		}
	}

	return strings.Join(tokens, " ")
}

func appendCoreFunctionNameFromOwner(tokens *[]string, owner *ast.Node, node *ast.Node) {
	if name := owner.Name(); name != nil {
		if name.Kind == ast.KindPrivateIdentifier {
			*tokens = append(*tokens, name.AsPrivateIdentifier().Text)
			return
		}
		if s, ok := GetStaticPropertyName(name); ok {
			*tokens = append(*tokens, fmt.Sprintf("'%s'", s))
			return
		}
	}
	if id := coreFunctionNodeIdentifier(node); id != "" {
		*tokens = append(*tokens, fmt.Sprintf("'%s'", id))
	}
}

func coreFunctionNodeIdentifier(node *ast.Node) string {
	switch node.Kind {
	case ast.KindFunctionDeclaration:
		if n := node.AsFunctionDeclaration().Name(); n != nil && n.Kind == ast.KindIdentifier {
			return n.AsIdentifier().Text
		}
	case ast.KindFunctionExpression:
		if n := node.AsFunctionExpression().Name(); n != nil && n.Kind == ast.KindIdentifier {
			return n.AsIdentifier().Text
		}
	}
	return ""
}

func isCoreDirectClassMember(node *ast.Node) bool {
	parent := node.Parent
	if parent == nil || (parent.Kind != ast.KindClassDeclaration && parent.Kind != ast.KindClassExpression) {
		return false
	}
	switch node.Kind {
	case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
		return true
	}
	return false
}

func isCoreClassFieldInitializer(node *ast.Node, parent *ast.Node) bool {
	if parent == nil ||
		parent.Kind != ast.KindPropertyDeclaration ||
		ast.HasSyntacticModifier(parent, ast.ModifierFlagsAccessor) {
		return false
	}
	switch node.Kind {
	case ast.KindArrowFunction, ast.KindFunctionExpression:
		initializer := parent.AsPropertyDeclaration().Initializer
		return initializer != nil &&
			(initializer == node || ESTreeRuntimeExpression(initializer) == node)
	}
	return false
}

// getFunctionDisplayName resolves the user-visible name of a function-like
// node — first by inspecting the node's own name, then by walking the parent
// for variable / property / type binding sites that ESLint's `getName` covers.
func getFunctionDisplayName(node *ast.Node) string {
	if n := node.Name(); n != nil {
		switch n.Kind {
		case ast.KindPrivateIdentifier:
			return n.AsPrivateIdentifier().Text
		case ast.KindIdentifier:
			return n.AsIdentifier().Text
		}
		if s, ok := GetStaticPropertyName(n); ok {
			return s
		}
	}
	parent := ESTreeParent(node)
	if parent == nil {
		return ""
	}
	switch parent.Kind {
	case ast.KindVariableDeclaration:
		if n := parent.Name(); n != nil && n.Kind == ast.KindIdentifier {
			return n.AsIdentifier().Text
		}
	case ast.KindPropertyAssignment, ast.KindPropertyDeclaration, ast.KindPropertySignature:
		if n := parent.Name(); n != nil {
			if n.Kind == ast.KindIdentifier {
				return n.AsIdentifier().Text
			}
			if n.Kind == ast.KindPrivateIdentifier {
				// PrivateIdentifier.Text already includes the leading '#',
				// matching ESLint's `getName` for PropertyDefinition with a
				// PrivateIdentifier key.
				return n.AsPrivateIdentifier().Text
			}
			if s, ok := GetStaticPropertyName(n); ok {
				return s
			}
		}
	case ast.KindTypeAliasDeclaration:
		if n := parent.Name(); n != nil && n.Kind == ast.KindIdentifier {
			return n.AsIdentifier().Text
		}
	}
	return ""
}

// UpperCaseFirstASCII returns s with its first byte mapped to upper case if
// the byte is an ASCII lowercase letter; otherwise returns s unchanged.
// Sufficient for ESLint's `astUtils.upperCaseFirst` since all function-kind
// tokens are ASCII English ("function", "method", "constructor", …).
func UpperCaseFirstASCII(s string) string {
	if s == "" {
		return s
	}
	r := s[0]
	if r >= 'a' && r <= 'z' {
		return string(r-('a'-'A')) + s[1:]
	}
	return s
}

// NodeTextRangeSkippingDecorators returns a TextRange whose start is the first
// non-decorator token of the node. This matches ESLint's
// node ranges, which exclude leading decorators.
func NodeTextRangeSkippingDecorators(sourceFile *ast.SourceFile, node *ast.Node) core.TextRange {
	fallback := TrimNodeTextRange(sourceFile, node)
	mods := node.Modifiers()
	if mods == nil || len(mods.Nodes) == 0 {
		return fallback
	}
	var lastDecoratorEnd int
	for _, mod := range mods.Nodes {
		if mod.Kind == ast.KindDecorator && mod.End() > lastDecoratorEnd {
			lastDecoratorEnd = mod.End()
		}
	}
	if lastDecoratorEnd == 0 {
		return fallback
	}
	tokenAfter := scanner.GetRangeOfTokenAtPosition(sourceFile, lastDecoratorEnd)
	return core.NewTextRange(tokenAfter.Pos(), fallback.End())
}

// holdsFunctionValue reports whether parent is the ESTree `Property` /
// `PropertyDefinition` that holds the function as its value, i.e. one of the
// node kinds upstream's getFunctionHeadLoc reports from the member's own start
// rather than from the function. An auto-accessor is excluded: upstream models
// it as `AccessorProperty`, a kind getFunctionHeadLoc has no case for, so its
// initializer is reported as a plain function.
func holdsFunctionValue(parent *ast.Node) bool {
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindPropertyAssignment:
		return true
	case ast.KindPropertyDeclaration:
		return !ast.HasSyntacticModifier(parent, ast.ModifierFlagsAccessor)
	}
	return false
}

// openingParenOfParamsPos mirrors ESLint's astUtils.getOpeningParenOfParams for
// arrow functions: the first `(` of the arrow, except that a single-parameter
// arrow takes the token immediately before that parameter instead — the `(`
// that opens the list, or, for the parenless `x => …` form, whatever precedes
// the arrow, so a wrapping `(` still counts while `async` leaves the parameter
// itself as the boundary.
func openingParenOfParamsPos(sourceFile *ast.SourceFile, node *ast.Node) int {
	af := node.AsArrowFunction()
	if af.Parameters == nil || len(af.Parameters.Nodes) != 1 {
		if parenPos := findOpenParenPos(sourceFile, node); parenPos >= 0 {
			return parenPos
		}
		return af.EqualsGreaterThanToken.Pos()
	}

	param := af.Parameters.Nodes[0]
	paramStart := TrimNodeTextRange(sourceFile, param).Pos()
	if before, ok := TokenBeforeNode(sourceFile, param); ok &&
		before.Kind == ast.KindOpenParenToken {
		return before.Start
	}
	return paramStart
}

// typeParametersEnd returns the end position of the last source-authored type
// parameter on node (excluding JSDoc @template nodes), or -1 if none exist.
func typeParametersEnd(node *ast.Node) int {
	end := -1
	for _, tp := range node.TypeParameters() {
		if tp != nil && !IsJSDocSyntaxNode(tp) && tp.End() > end {
			end = tp.End()
		}
	}
	return end
}

// findOpenParenPos finds the position of the parameter-list '(' token in a
// function node, starting after any source-authored type parameter list so a
// '(' inside `<T extends () => void>` or `<T = () => void>` is skipped
// (matching ESLint's astUtils.getOpeningParenOfParams).
func findOpenParenPos(sourceFile *ast.SourceFile, node *ast.Node) int {
	start := node.Pos()
	if tpEnd := typeParametersEnd(node); tpEnd > start {
		start = tpEnd
	}
	return findOpenParenPosFrom(sourceFile, start, node.End())
}

// findOpenParenPosFrom scans for the first '(' token within [start, end).
func findOpenParenPosFrom(sourceFile *ast.SourceFile, start int, end int) int {
	s := scanner.GetScannerForSourceFile(sourceFile, start)
	for s.TokenStart() < end {
		if s.Token() == ast.KindOpenParenToken {
			return s.TokenStart()
		}
		s.Scan()
	}
	return -1
}

func isTypeAccessorSignature(node *ast.Node) bool {
	if node.Kind != ast.KindGetAccessor && node.Kind != ast.KindSetAccessor {
		return false
	}
	parent := node.Parent
	return parent != nil &&
		(parent.Kind == ast.KindInterfaceDeclaration || parent.Kind == ast.KindTypeLiteral)
}

// findFirstParsedOpenParenStart walks parser-owned children in source order. The
// parsed tree preserves lexical context for regular expressions and templates,
// unlike scanning an arbitrary source range from scratch.
func findFirstParsedOpenParenStart(sourceFile *ast.SourceFile, node *ast.Node, minimum int) int {
	sourceText := sourceFile.Text()
	parenPos := -1
	forEachToken(node, func(token *ast.Node) bool {
		if token.Kind != ast.KindOpenParenToken || ast.NodeIsMissing(token) || token.Flags&ast.NodeFlagsSynthesized != 0 {
			return false
		}
		trimmed := TrimNodeTextRange(sourceFile, token)
		if trimmed.Pos() < minimum || trimmed.Pos() >= trimmed.End() ||
			trimmed.End() > len(sourceText) || sourceText[trimmed.Pos()] != '(' {
			return false
		}
		parenPos = trimmed.Pos()
		return true
	}, sourceFile)
	return parenPos
}

// ESTreeFunctionRange returns a function's range, including a method's function
// value but excluding its key, modifiers, and decorators.
func ESTreeFunctionRange(sourceFile *ast.SourceFile, node *ast.Node) core.TextRange {
	var start int
	switch node.Kind {
	case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
		start = scanner.SkipTrivia(sourceFile.Text(), node.Name().End())
		if node.QuestionToken() != nil {
			start = scanner.SkipTrivia(sourceFile.Text(), node.QuestionToken().End())
		}
	case ast.KindConstructor:
		keywordStart := node.Pos()
		if modifiers := node.Modifiers(); modifiers != nil {
			keywordStart = modifiers.End()
		}
		keyword := scanner.GetRangeOfTokenAtPosition(sourceFile, keywordStart)
		start = scanner.SkipTrivia(sourceFile.Text(), keyword.End())
	default:
		start = FindFunctionKeywordPos(sourceFile, node)
	}
	return core.NewTextRange(start, node.End())
}

// FindFunctionKeywordPos returns the start position of the function head,
// skipping `export` and `default` keywords and decorators preceding them.
// Decorators after those keywords and other modifiers like `async`
// and `declare` are kept because they are part of the function signature
// (matching ESLint's behavior where FunctionDeclaration.loc excludes export/default).
func FindFunctionKeywordPos(sourceFile *ast.SourceFile, node *ast.Node) int {
	start := node.Pos()
	if modifiers := node.Modifiers(); modifiers != nil {
		for _, modifier := range modifiers.Nodes {
			if modifier.Kind == ast.KindExportKeyword || modifier.Kind == ast.KindDefaultKeyword {
				start = modifier.End()
			}
		}
	}
	return scanner.SkipTrivia(sourceFile.Text(), start)
}

var arrayPredicateFunctions = []string{"every", "filter", "find", "findIndex", "findLast", "findLastIndex", "some"}

func IsArrayMethodCallWithPredicate(
	typeChecker *checker.Checker,
	node *ast.CallExpression,
) bool {
	if node == nil {
		return false
	}
	callee := ESTreeCallCallee(node.Expression)
	if callee == nil || !ast.IsAccessExpression(callee) {
		return false
	}

	propertyName, ok := AccessExpressionStaticName(callee)
	if !ok {
		return false
	}

	return IsArrayMethodCallWithPredicateName(typeChecker, callee, propertyName)
}

// IsArrayMethodCallWithPredicateName checks whether an already-unwrapped access
// expression with a statically resolved propertyName invokes an array predicate
// method (every, filter, find, findIndex, findLast, findLastIndex, some) on an
// array or tuple receiver. Rules with access to staticeval should resolve
// computed keys via staticeval and pass the resulting name here (see
// typescriptutil.IsArrayMethodCallWithPredicate).
func IsArrayMethodCallWithPredicateName(
	typeChecker *checker.Checker,
	callee *ast.Node,
	propertyName string,
) bool {
	if typeChecker == nil || callee == nil || !ast.IsAccessExpression(callee) {
		return false
	}
	if !slices.Contains(arrayPredicateFunctions, propertyName) {
		return false
	}

	t := GetConstrainedTypeAtLocation(typeChecker, callee.Expression())
	return TypeRecurser(t, func(t *checker.Type) bool {
		return checker.Checker_isArrayOrTupleType(typeChecker, t)
	})
}

func IsRestParameterDeclaration(decl *ast.Declaration) bool {
	return ast.IsParameterDeclaration(decl) && decl.AsParameterDeclaration().DotDotDotToken != nil
}

// GetDeclaration returns the first declaration of the symbol at `node`.
//
// Returns nil when `typeChecker` or `node` is nil. Rules with optional
// type info (those that do not set `RequiresTypeInfo: true`) may run in a
// source generation that cannot provide a TypeChecker. Rather than requiring
// every caller to nil-guard manually, this helper degrades gracefully:
// no checker → no declaration → caller falls back to structural checks.
// The `node == nil` guard mirrors the same convention already used by
// `GetReferenceSymbol` in shadowing.go.
func GetDeclaration(
	typeChecker *checker.Checker,
	node *ast.Node,
) *ast.Declaration {
	if typeChecker == nil || node == nil {
		return nil
	}
	symbol := typeChecker.GetSymbolAtLocation(node)
	if symbol == nil {
		return nil
	}
	if len(symbol.Declarations()) > 0 {
		return symbol.Declarations()[0]
	}
	return nil
}

func isArrayTypeWithElementFlag(
	isArray bool,
	typeArgs []*checker.Type,
	flag checker.TypeFlags,
) bool {
	if !isArray || len(typeArgs) == 0 {
		return false
	}
	return IsTypeFlagSet(typeArgs[0], flag)
}

/**
 * @returns true if the type is `any[]`
 */
func IsTypeAnyArrayType(
	t *checker.Type,
	typeChecker *checker.Checker,
) bool {
	if !checker.Checker_isArrayType(typeChecker, t) {
		return false
	}
	return isArrayTypeWithElementFlag(true, checker.Checker_getTypeArguments(typeChecker, t), checker.TypeFlagsAny)
}

/**
 * @returns true if the type is `unknown[]`
 */
func IsTypeUnknownArrayType(
	t *checker.Type,
	typeChecker *checker.Checker,
) bool {
	if !checker.Checker_isArrayType(typeChecker, t) {
		return false
	}
	return isArrayTypeWithElementFlag(true, checker.Checker_getTypeArguments(typeChecker, t), checker.TypeFlagsUnknown)
}

type unsafeAssignmentPair struct {
	t        *checker.Type
	receiver *checker.Type
}

/**
 * Does a simple check to see if there is an any being assigned to a non-any type.
 *
 * This also checks generic positions to ensure there's no unsafe sub-assignments.
 * Note: in the case of generic positions, it makes the assumption that the two types are the same.
 *
 * @example See tests for examples
 *
 * @returns false if it's safe, or an object with the two types if it's unsafe
 */
func IsUnsafeAssignment(
	t *checker.Type,
	receiverT *checker.Type,
	typeChecker *checker.Checker,
	senderNode *ast.Node,
) (receiver *checker.Type, sender *checker.Type, unsafe bool) {
	if t == receiverT {
		return nil, nil, false
	}
	var visited map[unsafeAssignmentPair]struct{}
	return isUnsafeAssignmentWorker(
		t,
		receiverT,
		typeChecker,
		senderNode,
		unsafeAssignmentPair{},
		&visited,
	)
}

func isUnsafeAssignmentWorker(
	t *checker.Type,
	receiver *checker.Type,
	typeChecker *checker.Checker,
	senderNode *ast.Node,
	root unsafeAssignmentPair,
	visited *map[unsafeAssignmentPair]struct{},
) (*checker.Type, *checker.Type, bool) {
	if t == receiver {
		return nil, nil, false
	}
	if IsTypeAnyType(t) {
		// Allow assignment of any ==> unknown.
		if IsTypeUnknownType(receiver) {
			return nil, nil, false
		}

		if !IsTypeAnyType(receiver) {
			return receiver, t, true
		}
		return nil, nil, false
	}

	if !IsTypeReference(t) || !IsTypeReference(receiver) {
		return nil, nil, false
	}

	// TODO - figure out how to handle cases like this,
	// where the types are assignable, but not the same type
	/*
	   function foo(): ReadonlySet<number> { return new Set<any>(); }

	   // and

	   type Test<T> = { prop: T }
	   type Test2 = { prop: string }
	   declare const a: Test<any>;
	   const b: Test2 = a;
	*/

	if t.Target() != receiver.Target() {
		// if the type references are different, assume safe, as we won't know how to compare the two types
		// the generic positions might not be equivalent for both types
		return nil, nil, false
	}

	if senderNode != nil {
		unwrapped := ast.SkipParentheses(senderNode)
		if unwrapped != nil && ast.IsNewExpression(unwrapped) && unwrapped.Expression() != nil {
			callee := ast.SkipParentheses(unwrapped.Expression())
			if callee != nil && ast.IsIdentifier(callee) && callee.Text() == "Map" && len(unwrapped.Arguments()) == 0 && unwrapped.TypeArguments() == nil {
				// special case to handle `new Map()`
				// unfortunately Map's default empty constructor is typed to return `Map<any, any>` :(
				// https://github.com/typescript-eslint/typescript-eslint/issues/2109#issuecomment-634144396
				return nil, nil, false
			}
		}
	}

	typeArguments := checker.Checker_getTypeArguments(typeChecker, t)
	if len(typeArguments) == 0 {
		return nil, nil, false
	}
	receiverTypeArguments := checker.Checker_getTypeArguments(typeChecker, receiver)
	if len(receiverTypeArguments) < len(typeArguments) {
		return nil, nil, false
	}

	pair := unsafeAssignmentPair{t: t, receiver: receiver}
	if *visited != nil {
		if _, seen := (*visited)[pair]; seen {
			return nil, nil, false
		}
		(*visited)[pair] = struct{}{}
	} else if root.t == nil {
		root = pair
	} else {
		if pair == root {
			return nil, nil, false
		}
		m := make(map[unsafeAssignmentPair]struct{}, 4)
		m[root] = struct{}{}
		m[pair] = struct{}{}
		*visited = m
	}

	for i, arg := range typeArguments {
		receiverArg := receiverTypeArguments[i]

		_, _, unsafe := isUnsafeAssignmentWorker(arg, receiverArg, typeChecker, senderNode, root, visited)
		if unsafe {
			return receiver, t, true
		}
	}

	return nil, nil, false
}

const (
	maxTypeReferenceAnyDepth  = 3
	maxTypeReferenceAnyVisits = 64
)

// TypeReferenceMayContainAny reports whether t is `any` or a TypeReference
// that may contain `any` in a generic type-argument position inspected by
// IsUnsafeAssignment.
//
// It returns false only when t is guaranteed not to reach `any` through nested
// non-deferred TypeReference arguments within maxTypeReferenceAnyDepth levels
// and maxTypeReferenceAnyVisits total visits. Deferred TypeReferences, deeper
// nesting, and wide/fanout references conservatively return true so callers
// never trigger deferred type instantiation (TS2589) or exponential walks.
func TypeReferenceMayContainAny(tc *checker.Checker, t *checker.Type) bool {
	budget := maxTypeReferenceAnyVisits
	return typeReferenceMayContainAnyWorker(tc, t, 0, &budget)
}

func typeReferenceMayContainAnyWorker(tc *checker.Checker, t *checker.Type, depth int, budget *int) bool {
	if t == nil {
		return false
	}
	if IsTypeAnyType(t) {
		return true
	}
	if !IsTypeReference(t) {
		return false
	}
	if *budget <= 0 || depth >= maxTypeReferenceAnyDepth || !checker.IsNonDeferredTypeReference(t) {
		return true
	}
	*budget--
	typeArgs := checker.Checker_getTypeArguments(tc, t)
	if len(typeArgs) > *budget {
		return true
	}
	for _, arg := range typeArgs {
		if *budget <= 0 {
			return true
		}
		*budget--
		if typeReferenceMayContainAnyWorker(tc, arg, depth+1, budget) {
			return true
		}
	}
	return false
}

// IsGuaranteedSafeLiteral reports whether node is a primitive literal expression
// whose checker type is guaranteed to be a non-`any`, non-TypeReference primitive
// (never inside a `with` statement, JSDoc-reparsed clone, or non-expression position).
func IsGuaranteedSafeLiteral(node *ast.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindNumericLiteral,
		ast.KindStringLiteral,
		ast.KindNoSubstitutionTemplateLiteral,
		ast.KindBigIntLiteral,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindNullKeyword:
		if node.Parent == nil {
			return false
		}
		if node.Kind == ast.KindNoSubstitutionTemplateLiteral &&
			ast.IsTaggedTemplateExpression(node.Parent) &&
			node.Parent.AsTaggedTemplateExpression().Template == node {
			return false
		}
		return node.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) == 0 &&
			ast.IsInExpressionContext(node)
	default:
		return false
	}
}

const maxPureExprWalkNodes = 32

// SkipParensSafe unwraps ParenthesizedExpression wrappers while rejecting any
// node inside a `with` statement or JSDoc-reparsed subtree.
func SkipParensSafe(node *ast.Node) *ast.Node {
	for node != nil {
		if node.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
			return nil
		}
		if node.Kind == ast.KindParenthesizedExpression {
			node = node.Expression()
			continue
		}
		return node
	}
	return nil
}

// SkipParensAndConstAssertionsSafe unwraps ParenthesizedExpression and
// `as const` / `<const>` assertions while rejecting any node inside a `with`
// statement or JSDoc-reparsed subtree.
func SkipParensAndConstAssertionsSafe(node *ast.Node) *ast.Node {
	for node != nil {
		if node.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
			return nil
		}
		if node.Kind == ast.KindParenthesizedExpression || ast.IsConstAssertion(node) {
			node = node.Expression()
			continue
		}
		return node
	}
	return nil
}

// HasNoContextualTargets reports whether node (within a bounded AST walk)
// contains no nested functions, object literals, class expressions, JSX nodes,
// `with`-statement nodes, or JSDoc-reparsed nodes. Skipping GetTypeAtLocation
// on an expression whose operands satisfy this cannot suppress contextual
// typing side effects for any descendant.
func HasNoContextualTargets(node *ast.Node) bool {
	if node == nil || node.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
		return false
	}
	switch node.Kind {
	case ast.KindIdentifier,
		ast.KindNumericLiteral,
		ast.KindStringLiteral,
		ast.KindNoSubstitutionTemplateLiteral,
		ast.KindBigIntLiteral,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindNullKeyword,
		ast.KindThisKeyword,
		ast.KindRegularExpressionLiteral:
		return true
	}
	remaining := maxPureExprWalkNodes
	return hasNoContextualTargetsWithBudget(node, &remaining)
}

func hasNoContextualTargetsWithBudget(node *ast.Node, remaining *int) bool {
	if node == nil {
		return false
	}
	var visit func(*ast.Node) bool
	visit = func(n *ast.Node) bool {
		if *remaining <= 0 {
			return true
		}
		*remaining--
		if n.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
			return true
		}
		switch n.Kind {
		case ast.KindArrowFunction,
			ast.KindFunctionExpression,
			ast.KindObjectLiteralExpression,
			ast.KindClassExpression,
			ast.KindJsxElement,
			ast.KindJsxSelfClosingElement,
			ast.KindJsxFragment:
			return true
		}
		return n.ForEachChild(visit)
	}
	return !visit(node)
}

func isInExpressionContextSafe(node *ast.Node) bool {
	return node != nil && node.Parent != nil && ast.IsInExpressionContext(node)
}

// isPureLiteralPrefixChain reports whether node is a safe literal, `void expr`,
// or unary `+`/`-`/`~`/`!` chain applied to one (valid in both TS and JS).
func isPureLiteralPrefixChain(node *ast.Node) bool {
	for {
		node = SkipParensAndConstAssertionsSafe(node)
		if node == nil {
			return false
		}
		if IsGuaranteedSafeLiteral(node) {
			return true
		}
		switch node.Kind {
		case ast.KindVoidExpression:
			return isInExpressionContextSafe(node)
		case ast.KindPrefixUnaryExpression:
			prefix := node.AsPrefixUnaryExpression()
			switch prefix.Operator {
			case ast.KindPlusToken, ast.KindMinusToken, ast.KindTildeToken, ast.KindExclamationToken:
				node = prefix.Operand
				continue
			}
		}
		return false
	}
}

// IsPureBooleanBinaryOperator reports whether op is a comparison or relational
// binary operator whose TypeScript result type in CheckModeTypeOnly is always
// `boolean` (never `any`, `TypeReference`, or `never`).
func IsPureBooleanBinaryOperator(op ast.Kind) bool {
	switch op {
	case ast.KindEqualsEqualsEqualsToken,
		ast.KindExclamationEqualsEqualsToken,
		ast.KindEqualsEqualsToken,
		ast.KindExclamationEqualsToken,
		ast.KindLessThanToken,
		ast.KindLessThanEqualsToken,
		ast.KindGreaterThanToken,
		ast.KindGreaterThanEqualsToken,
		ast.KindInstanceOfKeyword,
		ast.KindInKeyword:
		return true
	default:
		return false
	}
}

// IsPurePrimitiveExpression reports whether evaluating node via
// Checker.GetTypeAtLocation is syntactically guaranteed to yield a single
// TypeFlagsPrimitive type (never `any`, `TypeReference`, or a non-boolean union
// such as `number | bigint` or `typeofType`), with no contextual-typing side
// effects on operands.
func IsPurePrimitiveExpression(node *ast.Node) bool {
	if isPureLiteralPrefixChain(node) {
		return true
	}
	node = SkipParensAndConstAssertionsSafe(node)
	if node == nil || ast.IsInJSFile(node) || !isInExpressionContextSafe(node) {
		return false
	}
	switch node.Kind {
	case ast.KindDeleteExpression:
		return HasNoContextualTargets(node.Expression())
	case ast.KindPrefixUnaryExpression:
		prefix := node.AsPrefixUnaryExpression()
		switch prefix.Operator {
		case ast.KindExclamationToken, ast.KindPlusToken:
			return HasNoContextualTargets(prefix.Operand)
		}
	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		if IsPureBooleanBinaryOperator(binary.OperatorToken.Kind) {
			return HasNoContextualTargets(binary.Left) && HasNoContextualTargets(binary.Right)
		}
	}
	return false
}

// IsPureScalarExpression reports whether evaluating node via
// Checker.GetTypeAtLocation is syntactically guaranteed to yield a non-`any`,
// non-TypeReference scalar type (primitive, `typeof` literal union, `number |
// bigint`, or `RegExp`), with no contextual-typing side effects on operands.
func IsPureScalarExpression(node *ast.Node) bool {
	if IsPurePrimitiveExpression(node) {
		return true
	}
	node = SkipParensAndConstAssertionsSafe(node)
	if node == nil || ast.IsInJSFile(node) || !isInExpressionContextSafe(node) {
		return false
	}
	switch node.Kind {
	case ast.KindRegularExpressionLiteral:
		return true
	case ast.KindTypeOfExpression:
		return HasNoContextualTargets(node.Expression())
	case ast.KindPrefixUnaryExpression:
		prefix := node.AsPrefixUnaryExpression()
		switch prefix.Operator {
		case ast.KindMinusToken, ast.KindTildeToken, ast.KindPlusPlusToken, ast.KindMinusMinusToken:
			return HasNoContextualTargets(prefix.Operand)
		}
	case ast.KindPostfixUnaryExpression:
		postfix := node.AsPostfixUnaryExpression()
		switch postfix.Operator {
		case ast.KindPlusPlusToken, ast.KindMinusMinusToken:
			return HasNoContextualTargets(postfix.Operand)
		}
	}
	return false
}

// IsSideEffectFreeTemplateExpression reports whether node (unwrapping only
// parentheses, never `as const`) is a non-JS TemplateExpression whose spans
// contain no contextual targets. Callers must only use this in positions proven
// to have no const context, template-literal context, or contextual type (so
// checkTemplateExpression cannot invoke getTemplateLiteralType / TS2590).
func IsSideEffectFreeTemplateExpression(node *ast.Node) bool {
	node = SkipParensSafe(node)
	if node == nil || node.Kind != ast.KindTemplateExpression || ast.IsInJSFile(node) || !isInExpressionContextSafe(node) {
		return false
	}
	remaining := maxPureExprWalkNodes
	for _, span := range node.AsTemplateExpression().TemplateSpans.Nodes {
		if !hasNoContextualTargetsWithBudget(span.Expression(), &remaining) {
			return false
		}
	}
	return true
}

// IsSideEffectFreeFunction reports whether node is a (possibly parenthesized)
// arrow function or function expression whose signature has no context-sensitive
// parameters, destructuring parameters, or parameter initializers.
func IsSideEffectFreeFunction(node *ast.Node) bool {
	node = SkipParensSafe(node)
	if node == nil {
		return false
	}
	if node.Kind != ast.KindArrowFunction && node.Kind != ast.KindFunctionExpression {
		return false
	}
	if ast.HasContextSensitiveParameters(node) {
		return false
	}
	for _, param := range node.Parameters() {
		if !ast.IsIdentifier(param.Name()) || param.Type() == nil || param.Initializer() != nil {
			return false
		}
	}
	return true
}

// IsContextFreeSideEffectFreeFunction reports whether node is a non-JS,
// non-generator arrow function or function expression whose type is guaranteed
// to be an anonymous function type (never `any` or a TypeReference) and whose
// checker evaluation performs neither contextual parameter typing nor
// contextual return-body checking (either it has an explicit return type
// annotation, or its block body contains no value-returning `return expr;`).
func IsContextFreeSideEffectFreeFunction(node *ast.Node) bool {
	fn := SkipParensAndConstAssertionsSafe(node)
	if fn == nil || ast.IsInJSFile(fn) || !isInExpressionContextSafe(fn) {
		return false
	}
	if !IsSideEffectFreeFunction(fn) {
		return false
	}
	if ast.GetFunctionFlags(fn)&ast.FunctionFlagsGenerator != 0 {
		return false
	}
	if fn.Type() != nil {
		return true
	}
	body := fn.Body()
	if body == nil || !ast.IsBlock(body) {
		return false
	}
	return !ast.ForEachReturnStatement(body, func(ret *ast.Node) bool {
		return ret.Expression() != nil
	})
}

func objectPropertyNameMayBeThen(name *ast.Node) bool {
	if name == nil {
		return true
	}
	switch name.Kind {
	case ast.KindIdentifier, ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral:
		return name.Text() == "then"
	case ast.KindNumericLiteral, ast.KindBigIntLiteral, ast.KindPrivateIdentifier:
		return false
	default:
		// ComputedPropertyName or unknown syntax may dynamically evaluate to "then".
		return true
	}
}

// IsSideEffectFreeObjectLiteral reports whether node is a non-JS, non-spread
// ObjectLiteralExpression (bounded in AST size) containing only simple property
// and shorthand assignments with no contextual-typing targets (no methods,
// accessors, nested functions, classes, or JSX). When forbidThen is true,
// top-level properties named "then" or with computed property names are also
// rejected so the object cannot be a thenable via own properties.
func IsSideEffectFreeObjectLiteral(node *ast.Node, forbidThen bool) bool {
	remaining := maxPureExprWalkNodes
	return isSideEffectFreeObjectLiteralWithBudget(node, forbidThen, &remaining)
}

func isSideEffectFreeObjectLiteralWithBudget(node *ast.Node, forbidThen bool, remaining *int) bool {
	obj := SkipParensAndConstAssertionsSafe(node)
	if obj == nil || obj.Kind != ast.KindObjectLiteralExpression || ast.IsInJSFile(obj) || !isInExpressionContextSafe(obj) {
		return false
	}
	if *remaining <= 0 {
		return false
	}
	*remaining--
	props := obj.AsObjectLiteralExpression().Properties
	if props == nil {
		return true
	}
	for _, prop := range props.Nodes {
		if *remaining <= 0 {
			return false
		}
		*remaining--
		if prop.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
			return false
		}
		switch prop.Kind {
		case ast.KindPropertyAssignment:
			name := prop.Name()
			if forbidThen && objectPropertyNameMayBeThen(name) {
				return false
			}
			if ast.IsComputedPropertyName(name) && !hasNoContextualTargetsWithBudget(name.Expression(), remaining) {
				return false
			}
			init := prop.Initializer()
			if inner := SkipParensAndConstAssertionsSafe(init); inner != nil && inner.Kind == ast.KindObjectLiteralExpression {
				if !isSideEffectFreeObjectLiteralWithBudget(init, false, remaining) {
					return false
				}
			} else if !hasNoContextualTargetsWithBudget(init, remaining) {
				return false
			}
		case ast.KindShorthandPropertyAssignment:
			shorthand := prop.AsShorthandPropertyAssignment()
			if shorthand.ObjectAssignmentInitializer != nil {
				return false
			}
			if forbidThen && objectPropertyNameMayBeThen(shorthand.Name()) {
				return false
			}
		default:
			// Reject SpreadAssignment, MethodDeclaration, GetAccessor, SetAccessor.
			return false
		}
	}
	return true
}

/**
 * Returns the contextual type of a given node.
 * Contextual type is the type of the target the node is going into.
 * i.e. the type of a called function's parameter, or the defined type of a variable declaration
 */
func GetContextualType(
	typeChecker *checker.Checker,
	node *ast.Node,
) *checker.Type {
	parent := node.Parent

	if ast.IsCallExpression(parent) || ast.IsNewExpression(parent) {
		if node == parent.Expression() {
			// is the callee, so has no contextual type
			return nil
		}
	} else if ast.IsVariableDeclaration(parent) || ast.IsPropertyDeclaration(parent) || ast.IsParameterDeclaration(parent) {
		if t := parent.Type(); t != nil {
			return checker.Checker_getTypeFromTypeNode(typeChecker, t)
		}
		return nil
	} else if parent.Kind == ast.KindJsxExpression {
		// For JSX expressions, get the contextual type of the node itself
		// The contextual type flows from the JSX attribute down to the expression
		return checker.Checker_getContextualType(typeChecker, node, checker.ContextFlagsNone)
	} else if ast.IsIdentifier(node) && (ast.IsPropertyAssignment(parent) || ast.IsShorthandPropertyAssignment(parent)) {
		return checker.Checker_getContextualType(typeChecker, node, checker.ContextFlagsNone)
	} else if ast.IsBinaryExpression(parent) && parent.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken && parent.AsBinaryExpression().Right == node {
		// is RHS of assignment
		return typeChecker.GetTypeAtLocation(parent.AsBinaryExpression().Left)
	} else if parent.Kind != ast.KindJsxExpression && !ast.IsTemplateSpan(parent) {
		// parent is not something we know we can get the contextual type of
		return nil
	}
	// TODO - support return statement checking

	return checker.Checker_getContextualType(typeChecker, node, checker.ContextFlagsNone)
}

func GetThisExpression(
	node *ast.Node,
) *ast.Node {
	for {
		node = ast.SkipParentheses(node)

		if ast.IsCallExpression(node) {
			node = node.Expression()
		} else if node.Kind == ast.KindThisKeyword {
			return node
		} else if ast.IsAccessExpression(node) {
			node = node.Expression()
		} else {
			break
		}
	}

	return nil
}

/*
 * If passed an enum member, returns the type of the parent. Otherwise,
 * returns itself.
 *
 * For example:
 * - `Fruit` --> `Fruit`
 * - `Fruit.Apple` --> `Fruit`
 */
func getBaseEnumType(typeChecker *checker.Checker, t *checker.Type) *checker.Type {
	symbol := checker.Type_symbol(t)
	if !IsSymbolFlagSet(symbol, ast.SymbolFlagsEnumMember) {
		return t
	}

	return typeChecker.GetTypeAtLocation(
		symbol.ValueDeclaration().Parent,
	)
}

/**
 * Retrieve only the Enum literals from a type. for example:
 * - 123 --> []
 * - {} --> []
 * - Fruit.Apple --> [Fruit.Apple]
 * - Fruit.Apple | Vegetable.Lettuce --> [Fruit.Apple, Vegetable.Lettuce]
 * - Fruit.Apple | Vegetable.Lettuce | 123 --> [Fruit.Apple, Vegetable.Lettuce]
 * - T extends Fruit --> [Fruit]
 */
func GetEnumLiterals(t *checker.Type) []*checker.Type {
	return Filter(
		UnionTypeParts(t),
		func(subType *checker.Type) bool {
			return IsTypeFlagSet(subType, checker.TypeFlagsEnumLiteral)
		},
	)
}

/**
 * A type can have 0 or more enum types. For example:
 * - 123 --> []
 * - {} --> []
 * - Fruit.Apple --> [Fruit]
 * - Fruit.Apple | Vegetable.Lettuce --> [Fruit, Vegetable]
 * - Fruit.Apple | Vegetable.Lettuce | 123 --> [Fruit, Vegetable]
 * - T extends Fruit --> [Fruit]
 */
func GetEnumTypes(
	typeChecker *checker.Checker,
	t *checker.Type,
) []*checker.Type {
	return Map(GetEnumLiterals(t), func(t *checker.Type) *checker.Type { return getBaseEnumType(typeChecker, t) })
}

type DiscriminatedAnyType uint8

const (
	DiscriminatedAnyTypeAny DiscriminatedAnyType = iota
	DiscriminatedAnyTypePromiseAny
	DiscriminatedAnyTypeAnyArray
	DiscriminatedAnyTypeSafe
)

/**
  * @returns `DiscriminatedAnyTypeAny ` if the type is `any`, `DiscriminatedAnyTypeAnyArray` if the type is `any[]` or `readonly any[]`, `DiscriminatedAnyTypePromiseAny` if the type is `Promise<any>`,
*          otherwise it returns `DiscriminatedAnyTypeSafe`.
*/
func DiscriminateAnyType(
	t *checker.Type,
	typeChecker *checker.Checker,
	node *ast.Node,
) DiscriminatedAnyType {
	var visited map[*checker.Type]struct{}
	return discriminateAnyTypeWorker(t, typeChecker, node, nil, &visited)
}

func discriminateAnyTypeWorker(
	t *checker.Type,
	typeChecker *checker.Checker,
	node *ast.Node,
	root *checker.Type,
	visited *map[*checker.Type]struct{},
) DiscriminatedAnyType {
	if *visited != nil {
		if _, seen := (*visited)[t]; seen {
			return DiscriminatedAnyTypeSafe
		}
		// Match upstream's pre-check `visited.add(t)` once the visited map is
		// allocated (depth >= 2), so a later union branch reaching the same
		// `any` type sees it as already visited and returns Safe.
		(*visited)[t] = struct{}{}
	} else if root != nil && root == t {
		return DiscriminatedAnyTypeSafe
	}
	if IsTypeAnyType(t) {
		return DiscriminatedAnyTypeAny
	}
	if IsTypeAnyArrayType(t, typeChecker) {
		return DiscriminatedAnyTypeAnyArray
	}

	if discriminateAnyTypeParts(t, t, typeChecker, node, root, visited) {
		return DiscriminatedAnyTypePromiseAny
	}

	return DiscriminatedAnyTypeSafe
}

func discriminateAnyTypeParts(
	part *checker.Type,
	outer *checker.Type,
	typeChecker *checker.Checker,
	node *ast.Node,
	root *checker.Type,
	visited *map[*checker.Type]struct{},
) bool {
	if IsTypeFlagSet(part, checker.TypeFlagsUnionOrIntersection) {
		for _, subtype := range part.Types() {
			if discriminateAnyTypeParts(subtype, outer, typeChecker, node, root, visited) {
				return true
			}
		}
		return false
	}
	if !IsThenableType(typeChecker, node, part) {
		return false
	}
	awaitedType := checker.Checker_getAwaitedType(typeChecker, part)
	if awaitedType == nil || awaitedType == outer || awaitedType == root {
		return false
	}
	nextRoot := root
	if *visited != nil {
		(*visited)[outer] = struct{}{}
	} else if root == nil {
		nextRoot = outer
	} else {
		m := make(map[*checker.Type]struct{}, 4)
		m[root] = struct{}{}
		m[outer] = struct{}{}
		*visited = m
	}
	return discriminateAnyTypeWorker(awaitedType, typeChecker, node, nextRoot, visited) == DiscriminatedAnyTypeAny
}

func GetParentFunctionNode(
	node *ast.Node,
) *ast.Node {
	current := node.Parent
	for current != nil {
		if ast.IsFunctionLikeDeclaration(current) {
			return current
		}

		current = current.Parent
	}

	return nil
}

func IsHigherPrecedenceThanAwait(node *ast.Node) bool {
	nodePrecedence := ast.GetExpressionPrecedence(node)
	awaitPrecedence := ast.GetOperatorPrecedence(ast.KindAwaitExpression, ast.KindUnknown, ast.OperatorPrecedenceFlagsNone)
	return nodePrecedence > awaitPrecedence
}

// EslintLikePrecedence returns a numeric precedence matching ESLint's
// astUtils.getPrecedence so behavior parity holds for tsgo nodes that ESLint
// classifies (e.g. ArrowFunction = 1, ConditionalExpression = 3). Returns -1
// for TypeScript-only kinds (AsExpression, etc.) so callers wrap them in
// parentheses defensively, matching ESLint's behavior on unknown node types.
func EslintLikePrecedence(node *ast.Node) int {
	if node == nil {
		return -1
	}

	// ESTree represents the complete optional chain with a ChainExpression.
	// tsgo marks chain links with NodeFlagsOptionalChain. Trailing non-null
	// assertions belong to that chain too, including repeated assertions.
	// Parentheses terminate a chain, so only skip non-null wrappers here.
	if ast.IsOptionalChain(ast.SkipOuterExpressions(node, ast.OEKNonNullAssertions)) {
		return 18
	}

	switch node.Kind {
	case ast.KindArrowFunction:
		return 1
	case ast.KindYieldExpression:
		return 1
	case ast.KindConditionalExpression:
		return 3
	case ast.KindBinaryExpression:
		bin := node.AsBinaryExpression()
		if bin.OperatorToken == nil {
			return -1
		}
		return EslintLikeBinaryOperatorPrecedence(bin.OperatorToken.Kind)
	case ast.KindPrefixUnaryExpression:
		op := node.AsPrefixUnaryExpression().Operator
		if op == ast.KindPlusPlusToken || op == ast.KindMinusMinusToken {
			return 17
		}
		return 16
	case ast.KindPostfixUnaryExpression:
		return 17
	case ast.KindAwaitExpression, ast.KindDeleteExpression,
		ast.KindVoidExpression, ast.KindTypeOfExpression:
		return 16
	case ast.KindCallExpression:
		return 18
	case ast.KindNewExpression:
		return 19
	case ast.KindIdentifier, ast.KindThisKeyword, ast.KindSuperKeyword,
		ast.KindNullKeyword, ast.KindTrueKeyword, ast.KindFalseKeyword,
		ast.KindNumericLiteral, ast.KindStringLiteral, ast.KindBigIntLiteral,
		ast.KindRegularExpressionLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateExpression, ast.KindArrayLiteralExpression,
		ast.KindObjectLiteralExpression, ast.KindFunctionExpression,
		ast.KindClassExpression, ast.KindParenthesizedExpression,
		ast.KindPropertyAccessExpression, ast.KindElementAccessExpression,
		ast.KindTaggedTemplateExpression, ast.KindSpreadElement,
		ast.KindMetaProperty, ast.KindJsxElement,
		ast.KindJsxSelfClosingElement, ast.KindJsxFragment:
		return 20
	}
	// TypeScript-specific (AsExpression, SatisfiesExpression,
	// TypeAssertionExpression, ...) and any other kind ESLint does not
	// classify: return -1 to force wrapping for safety.
	return -1
}

// EslintLikeBinaryOperatorPrecedence returns the precedence ESLint's
// astUtils.getPrecedence assigns to a binary expression with the given operator
// token, on the same scale as [EslintLikePrecedence]. Fixers that need the
// precedence of an operator they are about to write — rather than of an
// existing node — call this with the new operator, mirroring upstream's
// `getPrecedence({ type: "BinaryExpression", operator })`.
//
// tsgo also models comma expressions and assignments as BinaryExpression; those
// map to ESTree's SequenceExpression (0) and AssignmentExpression (1).
func EslintLikeBinaryOperatorPrecedence(operator ast.Kind) int {
	if operator == ast.KindCommaToken {
		return 0
	}
	if ast.IsAssignmentOperator(operator) {
		return 1
	}
	switch operator {
	case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
		return 4
	case ast.KindAmpersandAmpersandToken:
		return 5
	case ast.KindBarToken:
		return 6
	case ast.KindCaretToken:
		return 7
	case ast.KindAmpersandToken:
		return 8
	case ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken,
		ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken:
		return 9
	case ast.KindLessThanToken, ast.KindLessThanEqualsToken,
		ast.KindGreaterThanToken, ast.KindGreaterThanEqualsToken,
		ast.KindInKeyword, ast.KindInstanceOfKeyword:
		return 10
	case ast.KindLessThanLessThanToken, ast.KindGreaterThanGreaterThanToken,
		ast.KindGreaterThanGreaterThanGreaterThanToken:
		return 11
	case ast.KindPlusToken, ast.KindMinusToken:
		return 12
	case ast.KindAsteriskToken, ast.KindSlashToken, ast.KindPercentToken:
		return 13
	case ast.KindAsteriskAsteriskToken:
		return 15
	}
	// Upstream's switch has no case for the remaining operators, so it falls
	// through to the UnaryExpression case.
	return 16
}

func IsStrongPrecedenceNode(innerNode *ast.Node) bool {
	return ast.IsLiteralKind(innerNode.Kind) ||
		ast.IsBooleanLiteral(innerNode) ||
		ast.IsParenthesizedExpression(innerNode) ||
		innerNode.Kind == ast.KindIdentifier ||
		innerNode.Kind == ast.KindTypeReference ||
		innerNode.Kind == ast.KindTypeOperator ||
		innerNode.Kind == ast.KindArrayLiteralExpression ||
		innerNode.Kind == ast.KindObjectLiteralExpression ||
		innerNode.Kind == ast.KindPropertyAccessExpression ||
		innerNode.Kind == ast.KindElementAccessExpression ||
		innerNode.Kind == ast.KindCallExpression ||
		innerNode.Kind == ast.KindNewExpression ||
		innerNode.Kind == ast.KindTaggedTemplateExpression ||
		innerNode.Kind == ast.KindExpressionWithTypeArguments
}

func IsParenlessArrowFunction(node *ast.Node) bool {
	if !ast.IsArrowFunction(node) {
		return false
	}

	n := node.AsArrowFunction()

	return n.Parameters.End() == n.EqualsGreaterThanToken.Pos()
}

type MemberNameType uint8

const (
	MemberNameTypePrivate MemberNameType = iota
	MemberNameTypeQuoted
	MemberNameTypeNormal
	MemberNameTypeExpression
)

/**
 * Gets a string name representation of the name of the given MethodDefinition
 * or PropertyDefinition node, with handling for computed property names.
 */
func GetNameFromMember(sourceFile *ast.SourceFile, member *ast.Node) (string, MemberNameType) {
	if member == nil {
		return "", MemberNameTypeExpression
	}
	switch member.Kind {
	case ast.KindIdentifier:
		return member.AsIdentifier().Text, MemberNameTypeNormal
	case ast.KindPrivateIdentifier:
		return member.AsPrivateIdentifier().Text, MemberNameTypePrivate
	case ast.KindStringLiteral, ast.KindNumericLiteral, ast.KindBigIntLiteral:
		if text, ok := GetStaticExpressionValue(member); ok {
			return formatLiteralMemberName(text)
		}
	case ast.KindComputedPropertyName:
		expr := ast.SkipParentheses(member.AsComputedPropertyName().Expression)
		if expr != nil {
			if IsESTreeLiteralKind(expr.Kind) {
				if text, ok := GetStaticExpressionValue(expr); ok {
					return formatLiteralMemberName(text)
				}
			}
			// Mirror @typescript-eslint's getNameFromMember, where ESTree's
			// `member.key` is the inner expression without `[` / `]` or
			// surrounding whitespace.
			if sourceFile == nil {
				return "", MemberNameTypeExpression
			}
			r := TrimNodeTextRange(sourceFile, expr)
			return sourceFile.Text()[r.Pos():r.End()], MemberNameTypeExpression
		}
	}

	if sourceFile == nil {
		return "", MemberNameTypeExpression
	}
	r := TrimNodeTextRange(sourceFile, member)
	return sourceFile.Text()[r.Pos():r.End()], MemberNameTypeExpression
}

func formatLiteralMemberName(text string) (string, MemberNameType) {
	if !scanner.IsValidIdentifier(text) {
		return "\"" + text + "\"", MemberNameTypeQuoted
	}
	return text, MemberNameTypeNormal
}

// GetPropertyDisplayName resolves a property-name node to the diagnostic name
// ESLint emits for statically-known member keys. Private identifiers keep their
// leading "#"; dynamic computed keys return "".
func GetPropertyDisplayName(name *ast.Node) string {
	if name == nil {
		return ""
	}
	if name.Kind == ast.KindIdentifier {
		return name.AsIdentifier().Text
	}
	if name.Kind == ast.KindPrivateIdentifier {
		return name.AsPrivateIdentifier().Text
	}
	if s, ok := GetStaticPropertyName(name); ok {
		return s
	}
	return ""
}

// GetPropertyInfo extracts the property node and formatted property name from a PropertyAccessExpression
// or ElementAccessExpression. Returns the property node and a formatted string like ".propertyName" or "[index]".
// Returns (nil, "") if the node is neither a property access nor an element access expression.
//
// Note: When called from ast.KindPropertyAccessExpression or ast.KindElementAccessExpression listeners,
// the returned property is guaranteed to be non-nil because:
//   - PropertyAccessExpression.Name() always returns a valid Identifier node
//   - ElementAccessExpression.ArgumentExpression always exists (after SkipParentheses)
//
// The nil return case only applies when called with nodes of other types.
func GetPropertyInfo(sourceFile *ast.SourceFile, node *ast.Node) (*ast.Node, string) {
	var property *ast.Node
	var propertyName string

	if ast.IsPropertyAccessExpression(node) {
		property = node.Name()
		loc := TrimNodeTextRange(sourceFile, property)
		propertyName = "." + sourceFile.Text()[loc.Pos():loc.End()]
	} else if ast.IsElementAccessExpression(node) {
		property = ast.SkipParentheses(node.AsElementAccessExpression().ArgumentExpression)
		loc := TrimNodeTextRange(sourceFile, property)
		propertyName = "[" + sourceFile.Text()[loc.Pos():loc.End()] + "]"
	}

	return property, propertyName
}

// IsSymbolDeclaredInFile reports whether the given symbol has at least one
// declaration in the specified source file. Use this to distinguish locally
// declared symbols (shadowed) from globals provided by lib.d.ts.
//
// Declarations inside a `declare global` block or a module augmentation don't
// count: they extend the augmented symbol rather than bind a name in the
// enclosing file's scope, so a reference in that file still reaches the
// ambient declaration.
func IsSymbolDeclaredInFile(symbol *ast.Symbol, sf *ast.SourceFile) bool {
	if symbol == nil {
		return false
	}
	for _, decl := range symbol.Declarations() {
		if ast.GetSourceFileOfNode(decl) == sf && !isInAmbientAugmentation(decl) {
			return true
		}
	}
	return false
}

// IsValueSymbolDeclaredInFile reports whether the given symbol has at least
// one value-introducing declaration in the specified source file. Use this
// where a local declaration only counts when it shadows a built-in *value*;
// use IsSymbolDeclaredInFile when any local declaration counts.
//
// Only interfaces and type aliases are skipped as never value-introducing. A
// file can locally re-open an ambient global's type this way — for example
// `interface Map {}` in a global script — and declaration merging attaches
// that type-only declaration to the same (checker-resolved) symbol as the
// ambient value. The call site still resolves to the global value, not the
// file's type-only declaration, so these don't count here.
//
// A namespace declaration counts unconditionally, even one with no
// instantiated (value-producing) content of its own, matching how
// typescript-eslint's scope analysis treats it: syntactically, any
// `namespace`/`module` declaration can hold a value, so it's never treated as
// type-only regardless of what it happens to contain.
//
// Augmentation declarations are skipped as well, for the reason
// IsSymbolDeclaredInFile gives.
func IsValueSymbolDeclaredInFile(symbol *ast.Symbol, sf *ast.SourceFile) bool {
	return valueSymbolDeclaredInFile(symbol, sf, false)
}

// IsRuntimeValueSymbolDeclaredInFile is IsValueSymbolDeclaredInFile with
// type-only imports excluded as well. Use it where a local declaration only
// counts when the binding survives to runtime: `import type { x } from "m"`
// and `import { type x } from "m"` name x in the type world only, so such a
// file neither obtains the module's value nor shadows a global of that name.
//
// IsValueSymbolDeclaredInFile keeps counting them, because a caller asking
// whether a name is locally declared at all is usually guarding against a
// redeclaration the checker would flag, not against a runtime shadow.
func IsRuntimeValueSymbolDeclaredInFile(symbol *ast.Symbol, sf *ast.SourceFile) bool {
	return valueSymbolDeclaredInFile(symbol, sf, true)
}

func valueSymbolDeclaredInFile(symbol *ast.Symbol, sf *ast.SourceFile, skipTypeOnlyImports bool) bool {
	if symbol == nil {
		return false
	}
	for _, decl := range symbol.Declarations() {
		switch decl.Kind {
		case ast.KindInterfaceDeclaration, ast.KindTypeAliasDeclaration:
			continue
		}
		if skipTypeOnlyImports && ast.IsTypeOnlyImportDeclaration(decl) {
			continue
		}
		if ast.GetSourceFileOfNode(decl) == sf && !isInAmbientAugmentation(decl) {
			return true
		}
	}
	return false
}

// isInAmbientAugmentation reports whether node sits inside a `declare global`
// block or a `declare module "..."` augmentation.
func isInAmbientAugmentation(node *ast.Node) bool {
	for parent := node.Parent; parent != nil; parent = parent.Parent {
		if parent.Kind == ast.KindModuleDeclaration &&
			(ast.IsGlobalScopeAugmentation(parent) || ast.IsExternalModuleAugmentation(parent)) {
			return true
		}
	}
	return false
}

// GetStaticPropertyName extracts the static name from a property name node.
// It handles Identifier, StringLiteral, NumericLiteral, and ComputedPropertyName
// (with static string, numeric, BigInt, or template literal expressions).
// Explicit-radix numeric literals use their source token when available because
// tsgo's normalized NumericLiteral.Text no longer retains the digit sequence.
// Returns the name and whether it's a static (non-computed or statically-computable) name.
func GetStaticPropertyName(nameNode *ast.Node) (string, bool) {
	switch nameNode.Kind {
	case ast.KindIdentifier:
		return nameNode.AsIdentifier().Text, true
	case ast.KindStringLiteral:
		return nameNode.AsStringLiteral().Text, true
	case ast.KindNumericLiteral:
		return numericLiteralPropertyName(nameNode), true
	case ast.KindBigIntLiteral:
		return NormalizeBigIntLiteral(nameNode.AsBigIntLiteral().Text), true
	case ast.KindComputedPropertyName:
		// ESLint's AST has no parenthesized-expression node, so `[('a')]`
		// names the same static property as `['a']`.
		expr := ast.SkipParentheses(nameNode.AsComputedPropertyName().Expression)
		switch expr.Kind {
		case ast.KindStringLiteral:
			return expr.AsStringLiteral().Text, true
		case ast.KindNumericLiteral:
			return numericLiteralPropertyName(expr), true
		case ast.KindBigIntLiteral:
			return NormalizeBigIntLiteral(expr.AsBigIntLiteral().Text), true
		case ast.KindNoSubstitutionTemplateLiteral:
			return expr.AsNoSubstitutionTemplateLiteral().Text, true
		case ast.KindNullKeyword:
			return "null", true
		case ast.KindTrueKeyword:
			return "true", true
		case ast.KindFalseKeyword:
			return "false", true
		case ast.KindRegularExpressionLiteral:
			return RegExpLiteralStringValue(expr.AsRegularExpressionLiteral().Text), true
		}
		return "", false
	default:
		return "", false
	}
}

// numericLiteralPropertyName returns the static property name represented by a
// tsgo NumericLiteral. NumericLiteral.Text is already normalized, so explicit
// radix literals have lost the source digit sequence needed to reproduce the
// property-name rounding above 2^53. TokenFlags let us recover the raw token
// only for those literals; detached or synthesized nodes retain the existing
// Text-based fallback.
func numericLiteralPropertyName(node *ast.Node) string {
	literal := node.AsNumericLiteral()
	explicitRadix := literal.TokenFlags & (ast.TokenFlagsBinarySpecifier |
		ast.TokenFlagsOctalSpecifier |
		ast.TokenFlagsHexSpecifier)
	if explicitRadix != 0 {
		sourceFile := ast.GetSourceFileOfNode(node)
		if sourceFile != nil && node.Pos() >= 0 && node.Pos() < node.End() && node.End() <= len(sourceFile.Text()) {
			raw := scanner.GetSourceTextOfNodeFromSourceFile(sourceFile, node, false)
			if value, ok := radixLiteralValue(raw); ok {
				return ecmascript.NumberToString(value)
			}
		}
	}
	return NormalizeNumericLiteral(literal.Text)
}

// radixLiteralValue mirrors Acorn's readInt for an explicit binary, octal, or
// hexadecimal literal. The multiplication and addition stay in separate
// statements because JavaScript rounds each Number operation independently;
// combining them permits a fused multiply-add with a different result.
// Numeric separators do not contribute to the value.
func radixLiteralValue(raw string) (float64, bool) {
	if len(raw) < 3 || raw[0] != '0' {
		return 0, false
	}

	var radix int
	switch raw[1] {
	case 'b', 'B':
		radix = 2
	case 'o', 'O':
		radix = 8
	case 'x', 'X':
		radix = 16
	default:
		return 0, false
	}

	value := 0.0
	digits := 0
	previousSeparator := false
	for i := 2; i < len(raw); i++ {
		if raw[i] == '_' {
			if digits == 0 || previousSeparator {
				return 0, false
			}
			previousSeparator = true
			continue
		}
		digit := radixDigitValue(raw[i])
		if digit < 0 || digit >= radix {
			return 0, false
		}
		value *= float64(radix)
		value += float64(digit)
		digits++
		previousSeparator = false
	}
	return value, digits > 0 && !previousSeparator
}

func radixDigitValue(ch byte) int {
	switch {
	case ch >= '0' && ch <= '9':
		return int(ch - '0')
	case ch >= 'a' && ch <= 'f':
		return int(ch-'a') + 10
	case ch >= 'A' && ch <= 'F':
		return int(ch-'A') + 10
	default:
		return -1
	}
}

// NormalizeNumericLiteral parses a numeric literal text and returns its
// ECMAScript Number string representation, matching ESLint's String(node.value)
// behavior. For example, "0x1" -> "1", "1.0" -> "1", "1e2" -> "100",
// "1e-7" -> "1e-7", and "1e21" -> "1e+21".
func NormalizeNumericLiteral(text string) string {
	// ParseFloat doesn't handle JS hex (0x), octal (0o) or binary (0b)
	// prefixes — it only reads hexadecimal floats, which require a `p`
	// exponent. Use big.Int to handle arbitrary precision, then convert to
	// float64 to match JavaScript's String(Number(...)) behavior.
	if len(text) > 2 && text[0] == '0' && (text[1] == 'x' || text[1] == 'X' || text[1] == 'o' || text[1] == 'O' || text[1] == 'b' || text[1] == 'B') {
		if n, ok := new(big.Int).SetString(text, 0); ok {
			f, _ := new(big.Float).SetInt(n).Float64()
			return ecmascript.NumberToString(f)
		}
		return text
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil {
		// ParseFloat returns +/-Inf with ErrRange for overflow (e.g. 1e309).
		// Only return raw text for true parse failures.
		if !math.IsInf(f, 0) {
			return text
		}
	}
	return ecmascript.NumberToString(f)
}

// NormalizeBigIntLiteral normalizes a BigInt literal to its decimal string
// representation, matching ESLint's String(node.value) behavior.
// e.g., "1n" -> "1", "0x1n" -> "1", "0o1n" -> "1", "0b1n" -> "1"
//
// Uses big.Int (not strconv.ParseInt) since BigInt literals are arbitrary
// precision and routinely exceed int64, e.g. 0x10000000000000000n (2^64).
func NormalizeBigIntLiteral(text string) string {
	s := strings.TrimSuffix(text, "n")
	if n, ok := new(big.Int).SetString(s, 0); ok {
		return n.String()
	}
	return s
}

// GetStaticExpressionValue returns the static string value of a literal expression,
// or ("", false) if the value cannot be statically determined.
//
// Unlike [GetStaticPropertyName], which is designed for property name nodes
// (Identifier, ComputedPropertyName, etc.) and treats Identifier as a static name,
// this function is for arbitrary value expressions — it only recognizes
// compile-time-constant literals and does NOT treat Identifier as static
// (since a[b] where b is a variable is dynamic).
//
// Supported node kinds:
//   - StringLiteral: returns the string value
//   - NumericLiteral: returns the normalized numeric string (e.g. "0x1" → "1"),
//     recovering explicit-radix source tokens when needed for exact JavaScript
//     rounding above 2^53
//   - NoSubstitutionTemplateLiteral: returns the template text
//   - RegularExpressionLiteral: returns RegExp.prototype.toString's canonical
//     value (e.g. /foo/mi becomes /foo/im) for property-key coercion
//   - NullKeyword / TrueKeyword / FalseKeyword: return "null" / "true" / "false"
//   - BigIntLiteral: returns the normalized decimal string (e.g. "1n" → "1")
//
// This is the expression-level complement to [GetStaticPropertyName]:
// use GetStaticPropertyName for property name nodes (object keys, class members),
// and GetStaticExpressionValue for value positions (element access arguments, etc.).
// Mirrors ESLint's `astUtils.getStaticStringValue`.
func GetStaticExpressionValue(node *ast.Node) (string, bool) {
	if node == nil {
		return "", false
	}
	node = ast.SkipParentheses(node)
	if node == nil {
		return "", false
	}
	switch node.Kind {
	case ast.KindStringLiteral:
		return node.AsStringLiteral().Text, true
	case ast.KindNumericLiteral:
		return numericLiteralPropertyName(node), true
	case ast.KindNoSubstitutionTemplateLiteral:
		return node.AsNoSubstitutionTemplateLiteral().Text, true
	case ast.KindRegularExpressionLiteral:
		return RegExpLiteralStringValue(node.AsRegularExpressionLiteral().Text), true
	case ast.KindNullKeyword:
		return "null", true
	case ast.KindTrueKeyword:
		return "true", true
	case ast.KindFalseKeyword:
		return "false", true
	case ast.KindBigIntLiteral:
		return NormalizeBigIntLiteral(node.AsBigIntLiteral().Text), true
	}
	return "", false
}

// IsSameReference reports whether two AST nodes refer to the same runtime value.
// It recursively compares member expression chains (PropertyAccessExpression,
// ElementAccessExpression), walking through the object/property structure.
//
// disableStaticComputedKey mirrors ESLint's astUtils.isSameReference parameter
// of the same name. When false (the common case), a.b and a['b'] (and a[0] /
// a['0']) compare equal via their shared static property name. When true, that
// fast path is skipped and a.b / a['b'] are compared structurally instead —
// same access-expression Kind (non-computed vs computed) and the same
// property node — so a.b and a['b'] are no longer considered the same
// reference even though they name the same runtime property. ESLint rules use
// `true` for backward compatibility in specific contexts (e.g. operator-assignment).
//
// Behavior details:
//   - Parenthesized expressions and type assertions (as, <T>, satisfies, the
//     non-null `!` operator) are transparently unwrapped on both sides via
//     [ast.SkipOuterExpressions].
//   - Optional chaining is ignored: a.b and a?.b are considered the same reference,
//     matching ESLint's isSameReference semantics.
//   - When disableStaticComputedKey is false, cross-syntax comparison is
//     supported via static property names: a.b and a['b'] are the same
//     reference; a[0] and a['0'] likewise.
//   - `this` and `super` each compare equal to themselves, so this.a / this.a
//     and super.a / super.a are the same reference.
//   - For non-static element access (a[x]), falls back to comparing the argument
//     nodes recursively (same Kind + same Identifier/ThisKeyword/literal value).
//   - Function calls break the chain: a.b() and a.b() are NOT the same reference,
//     because each call may return a different value.
//
// This implements the same logic as ESLint's astUtils.isSameReference combined
// with astUtils.getStaticPropertyName, adapted for the TypeScript AST.
func IsSameReference(left, right *ast.Node, disableStaticComputedKey bool) bool {
	left = ast.SkipOuterExpressions(left, ast.OEKParentheses|ast.OEKAssertions)
	right = ast.SkipOuterExpressions(right, ast.OEKParentheses|ast.OEKAssertions)

	if left == nil || right == nil {
		return false
	}

	// Base cases: Identifier, PrivateIdentifier, ThisKeyword, SuperKeyword, and literal keys
	// (e.g. `x[0]` vs `x[0]`, reached recursively when disableStaticComputedKey
	// skips the static-name fast path below).
	if left.Kind == ast.KindIdentifier && right.Kind == ast.KindIdentifier {
		return left.AsIdentifier().Text == right.AsIdentifier().Text
	}
	if left.Kind == ast.KindPrivateIdentifier && right.Kind == ast.KindPrivateIdentifier {
		return left.AsPrivateIdentifier().Text == right.AsPrivateIdentifier().Text
	}
	if left.Kind == right.Kind &&
		(left.Kind == ast.KindThisKeyword || left.Kind == ast.KindSuperKeyword) {
		return true
	}
	if left.Kind == right.Kind &&
		(left.Kind == ast.KindNullKeyword || left.Kind == ast.KindTrueKeyword || left.Kind == ast.KindFalseKeyword) {
		return true
	}
	if left.Kind == right.Kind && isSameReferenceLiteralKind(left.Kind) {
		return sameReferenceLiteralValue(left, right)
	}

	// Member expression comparison.
	if ast.IsAccessExpression(left) && ast.IsAccessExpression(right) {
		if !disableStaticComputedKey {
			// Try static property name comparison first (handles cross-type: a.b vs a['b']).
			leftName, leftOK := AccessExpressionStaticName(left)
			if leftOK {
				rightName, rightOK := AccessExpressionStaticName(right)
				if rightOK && leftName == rightName {
					return IsSameReference(AccessExpressionObject(left), AccessExpressionObject(right), disableStaticComputedKey)
				}
				return false
			}
		}

		// Non-static (or disabled): same computed-ness (same Kind), same object,
		// and the same property node (e.g. a[x] = a[x], or a.b = a.b when disabled).
		if left.Kind != right.Kind {
			return false
		}
		if !IsSameReference(AccessExpressionObject(left), AccessExpressionObject(right), disableStaticComputedKey) {
			return false
		}
		switch left.Kind {
		case ast.KindPropertyAccessExpression:
			return IsSameReference(left.AsPropertyAccessExpression().Name(), right.AsPropertyAccessExpression().Name(), disableStaticComputedKey)
		case ast.KindElementAccessExpression:
			return IsSameReference(left.AsElementAccessExpression().ArgumentExpression, right.AsElementAccessExpression().ArgumentExpression, disableStaticComputedKey)
		}
	}

	return false
}

// isSameReferenceLiteralKind reports whether kind is one of the node kinds
// [sameReferenceLiteralValue] handles. This intentionally excludes
// NoSubstitutionTemplateLiteral even though [ast.IsLiteralKind] considers it a
// literal: ESTree gives a no-substitution template literal (a backtick string
// with no interpolation) its own "TemplateLiteral" type, distinct from
// "Literal", and ESLint's isSameReference switch has no case for
// "TemplateLiteral" — it falls through to `default: return false`. So two
// matching no-substitution template-literal computed keys are NOT the same
// reference when disableStaticComputedKey skips the static-name fast path,
// matching upstream.
func isSameReferenceLiteralKind(kind ast.Kind) bool {
	switch kind {
	case ast.KindStringLiteral, ast.KindNumericLiteral, ast.KindBigIntLiteral, ast.KindRegularExpressionLiteral:
		return true
	}
	return false
}

// sameReferenceLiteralValue compares two same-Kind literal nodes by value, for
// use as a property key in [IsSameReference]. Unlike [AreNodesStructurallyEqual],
// this only needs the leaf-literal cases: a literal can never contain a nested
// access expression worth recursing into. Callers must first confirm
// [isSameReferenceLiteralKind] to stay aligned with ESLint's isSameReference,
// which has no "TemplateLiteral" case.
func sameReferenceLiteralValue(left, right *ast.Node) bool {
	switch left.Kind {
	case ast.KindStringLiteral:
		return left.AsStringLiteral().Text == right.AsStringLiteral().Text
	case ast.KindNumericLiteral:
		leftValue, leftOK := GetStaticExpressionValue(left)
		rightValue, rightOK := GetStaticExpressionValue(right)
		return leftOK && rightOK && leftValue == rightValue
	case ast.KindBigIntLiteral:
		return NormalizeBigIntLiteral(left.AsBigIntLiteral().Text) == NormalizeBigIntLiteral(right.AsBigIntLiteral().Text)
	case ast.KindRegularExpressionLiteral:
		return left.Text() == right.Text()
	}
	return false
}

// AccessExpressionStaticName returns the static property name of an access expression
// (PropertyAccessExpression or ElementAccessExpression), or ("", false) if not static.
// Element access arguments are unwrapped through parentheses and TS assertions
// because ESTree-based helpers treat those wrappers as transparent.
//
// A private name has no static name: ESLint's getStaticPropertyName accepts a
// dotted key only when it is an `Identifier`, and ESTree gives `#x` its own
// `PrivateIdentifier` type, so upstream falls through to its string-value
// branch and answers null. That keeps `obj.#x` and `obj['#x']` in separate
// equivalence classes, as the language does.
func AccessExpressionStaticName(node *ast.Node) (string, bool) {
	switch node.Kind {
	case ast.KindPropertyAccessExpression:
		name := node.AsPropertyAccessExpression().Name()
		if name != nil && name.Kind != ast.KindPrivateIdentifier {
			return name.Text(), true
		}
	case ast.KindElementAccessExpression:
		return GetStaticExpressionValue(SkipAssertionsAndParens(node.AsElementAccessExpression().ArgumentExpression))
	}
	return "", false
}

// IsIntegerElementAccess reports whether node is an element access whose key
// is a numeric literal with a finite integer JavaScript Number value.
// Parentheses around the key are transparent because ESTree discards them;
// unary signs and TypeScript assertion wrappers remain distinct expressions.
func IsIntegerElementAccess(node *ast.Node) bool {
	if node == nil || !ast.IsElementAccessExpression(node) {
		return false
	}

	argument := node.AsElementAccessExpression().ArgumentExpression
	if argument == nil {
		return false
	}
	argument = ast.SkipParentheses(argument)
	if !ast.IsNumericLiteral(argument) {
		return false
	}

	value, ok := parseNumericLiteralFloat(argument.AsNumericLiteral().Text)
	if !ok || math.IsInf(value, 0) || math.IsNaN(value) {
		return false
	}
	return value == math.Trunc(value)
}

func parseNumericLiteralFloat(text string) (float64, bool) {
	if text == "" || ecmascript.StringTrim(text) != text {
		return 0, false
	}
	// NumericLiteral tokens never carry a leading sign (signs are parsed as
	// PrefixUnaryExpression) or named values such as "Infinity"/"NaN".
	first := text[0]
	if (first < '0' || first > '9') && first != '.' {
		return 0, false
	}
	if strings.ContainsRune(text, '_') {
		cleaned, ok := stripNumericSeparators(text)
		if !ok {
			return 0, false
		}
		text = cleaned
	}
	return ecmascript.StringToNumber(text)
}

func stripNumericSeparators(text string) (string, bool) {
	isHex := len(text) >= 2 && text[0] == '0' && (text[1] == 'x' || text[1] == 'X')
	var b strings.Builder
	b.Grow(len(text))
	for i := range len(text) {
		if text[i] != '_' {
			b.WriteByte(text[i])
			continue
		}
		if i == 0 || i == len(text)-1 ||
			!isNumericSeparatorDigit(text[i-1], isHex) ||
			!isNumericSeparatorDigit(text[i+1], isHex) {
			return "", false
		}
	}
	return b.String(), true
}

func isNumericSeparatorDigit(ch byte, isHex bool) bool {
	if ch >= '0' && ch <= '9' {
		return true
	}
	return isHex && ((ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F'))
}

// AccessExpressionObject returns the object expression of an access expression.
func AccessExpressionObject(node *ast.Node) *ast.Node {
	switch node.Kind {
	case ast.KindPropertyAccessExpression:
		return node.AsPropertyAccessExpression().Expression
	case ast.KindElementAccessExpression:
		return node.AsElementAccessExpression().Expression
	}
	return nil
}

// CollectBindingNames recursively extracts all identifier names from a binding
// pattern (ObjectBindingPattern, ArrayBindingPattern) or plain Identifier.
// For each identifier found, it calls the callback with the identifier node and its name.
func CollectBindingNames(nameNode *ast.Node, callback func(ident *ast.Node, name string)) {
	if nameNode == nil {
		return
	}

	switch nameNode.Kind {
	case ast.KindIdentifier:
		name := nameNode.AsIdentifier().Text
		if name != "" {
			callback(nameNode, name)
		}

	case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
		bp := nameNode.AsBindingPattern()
		if bp == nil || bp.Elements == nil {
			return
		}
		for _, child := range bp.Elements.Nodes {
			if child != nil && child.Kind == ast.KindBindingElement {
				bindingElem := child.AsBindingElement()
				if bindingElem != nil && bindingElem.Name() != nil {
					CollectBindingNames(bindingElem.Name(), callback)
				}
			}
		}
	}
}

// GetESTreeBindingIdentifierRange returns the source range that TSESTree gives
// to a declaration identifier. TSESTree folds a non-rest parameter's optional
// marker/type annotation and a variable's definite-assignment marker/type
// annotation into the Identifier range, while tsgo stores those pieces on the
// parent declaration. Binding-pattern identifiers and rest parameters retain
// the plain identifier range.
func GetESTreeBindingIdentifierRange(sourceFile *ast.SourceFile, identifier *ast.Node) core.TextRange {
	if identifier == nil {
		return core.TextRange{}
	}
	textRange := TrimNodeTextRange(sourceFile, identifier)
	if identifier.Kind != ast.KindIdentifier || identifier.Parent == nil {
		return textRange
	}

	end := textRange.End()
	switch identifier.Parent.Kind {
	case ast.KindVariableDeclaration:
		declaration := identifier.Parent.AsVariableDeclaration()
		if declaration == nil || declaration.Name() != identifier {
			return textRange
		}
		if declaration.ExclamationToken != nil && declaration.ExclamationToken.End() > end {
			end = declaration.ExclamationToken.End()
		}
		if declaration.Type != nil && !IsJSDocCommentSyntax(declaration.Type) && declaration.Type.End() > end {
			end = declaration.Type.End()
		}

	case ast.KindParameter:
		parameter := identifier.Parent.AsParameterDeclaration()
		if parameter == nil || parameter.Name() != identifier || parameter.DotDotDotToken != nil {
			return textRange
		}
		if parameter.QuestionToken != nil && !IsJSDocCommentSyntax(parameter.QuestionToken) && parameter.QuestionToken.End() > end {
			end = parameter.QuestionToken.End()
		}
		if parameter.Type != nil && !IsJSDocCommentSyntax(parameter.Type) && parameter.Type.End() > end {
			end = parameter.Type.End()
		}
	}

	return core.NewTextRange(textRange.Pos(), end)
}

// ConstructorKeywordRange returns the source range of the `constructor` keyword
// token in a ConstructorDeclaration (skipping any leading modifiers, decorators,
// and trivia). It returns false for non-keyword constructor names such as
// string-literal (`"constructor"() {}`) or computed (`["constructor"]() {}`)
// declarations, which ESTree does not represent as an Identifier key.
func ConstructorKeywordRange(sourceFile *ast.SourceFile, node *ast.Node) (core.TextRange, bool) {
	if sourceFile == nil || node == nil || node.Kind != ast.KindConstructor {
		return core.TextRange{}, false
	}
	start := node.Pos()
	for _, modifier := range node.ModifierNodes() {
		if !IsJSDocCommentSyntax(modifier) && modifier.End() > start {
			start = modifier.End()
		}
	}
	if start < 0 || start >= node.End() || node.End() > len(sourceFile.Text()) {
		return core.TextRange{}, false
	}
	s := scanner.GetScannerForSourceFile(sourceFile, start)
	if s.Token() != ast.KindConstructorKeyword || s.TokenEnd() > node.End() {
		return core.TextRange{}, false
	}
	return core.NewTextRange(s.TokenStart(), s.TokenEnd()), true
}

// ForEachVariableDeclarationBinding visits every identifier bound by a
// VariableDeclarationList in source order. The declaration argument is the
// top-level VariableDeclaration that owns the identifier, including when the
// identifier is nested inside an object or array binding pattern.
func ForEachVariableDeclarationBinding(declarationList *ast.Node, callback func(declaration *ast.Node, identifier *ast.Node, name string)) {
	if declarationList == nil || callback == nil {
		return
	}
	if declarationList.Kind != ast.KindVariableDeclarationList {
		return
	}
	list := declarationList.AsVariableDeclarationList()
	if list == nil || list.Declarations == nil {
		return
	}
	for _, declaration := range list.Declarations.Nodes {
		if declaration == nil || declaration.Kind != ast.KindVariableDeclaration {
			continue
		}
		variable := declaration.AsVariableDeclaration()
		if variable == nil || variable.Name() == nil {
			continue
		}
		nameNode := variable.Name()
		if nameNode.Kind == ast.KindIdentifier {
			if name := nameNode.AsIdentifier().Text; name != "" {
				callback(declaration, nameNode, name)
			}
			continue
		}
		CollectBindingNames(nameNode, func(identifier *ast.Node, name string) {
			callback(declaration, identifier, name)
		})
	}
}

// IsNullLiteral checks if a node is the null keyword, unwrapping parentheses.
func IsNullLiteral(node *ast.Node) bool {
	if node == nil {
		return false
	}
	return ast.SkipParentheses(node).Kind == ast.KindNullKeyword
}

// FindEnclosingScope finds the nearest function-like, class static block,
// module block, or source file scope for a node. Uses the tsgo public
// function IsFunctionLikeOrClassStaticBlockDeclaration.
// This is commonly needed by rules that walk write references or check
// variable scoping (e.g. prefer-const, no-var, no-class-assign).
func FindEnclosingScope(node *ast.Node) *ast.Node {
	return ast.FindAncestor(node.Parent, func(n *ast.Node) bool {
		if ast.IsFunctionLikeOrClassStaticBlockDeclaration(n) {
			return true
		}
		switch n.Kind {
		case ast.KindSourceFile, ast.KindModuleBlock:
			return true
		}
		return false
	})
}

// IsDeclarationIdentifier checks if the node is the name (identifier) of a declaration.
// Unlike ast.IsDeclarationName(), this returns false for ShorthandPropertyAssignment
// names since they are both declaration names AND value references.
func IsDeclarationIdentifier(node *ast.Node) bool {
	if node == nil || node.Parent == nil {
		return false
	}
	parent := node.Parent
	switch parent.Kind {
	case ast.KindVariableDeclaration:
		return parent.AsVariableDeclaration().Name() == node
	case ast.KindFunctionDeclaration:
		return parent.AsFunctionDeclaration().Name() == node
	case ast.KindParameter:
		return parent.AsParameterDeclaration().Name() == node
	case ast.KindClassDeclaration:
		return parent.AsClassDeclaration().Name() == node
	case ast.KindClassExpression:
		return parent.AsClassExpression().Name() == node
	case ast.KindFunctionExpression:
		return parent.AsFunctionExpression().Name() == node
	case ast.KindInterfaceDeclaration:
		return parent.AsInterfaceDeclaration().Name() == node
	case ast.KindTypeAliasDeclaration:
		return parent.AsTypeAliasDeclaration().Name() == node
	case ast.KindEnumDeclaration:
		return parent.AsEnumDeclaration().Name() == node
	case ast.KindModuleDeclaration:
		return parent.AsModuleDeclaration().Name() == node
	case ast.KindCatchClause:
		return parent.AsCatchClause().VariableDeclaration == node
	case ast.KindImportSpecifier:
		return parent.AsImportSpecifier().Name() == node
	case ast.KindImportClause:
		return parent.AsImportClause().Name() == node
	case ast.KindBindingElement:
		return parent.AsBindingElement().Name() == node
	case ast.KindNamespaceImport:
		return parent.AsNamespaceImport().Name() == node
	case ast.KindImportEqualsDeclaration:
		return parent.AsImportEqualsDeclaration().Name() == node
	case ast.KindEnumMember:
		return parent.AsEnumMember().Name() == node
	case ast.KindTypeParameter:
		return parent.AsTypeParameterDeclaration().Name() == node
	}
	return false
}

// GetDeclarationIdentifier returns the name node of a declaration.
func GetDeclarationIdentifier(decl *ast.Node) *ast.Node {
	if decl == nil {
		return nil
	}
	switch decl.Kind {
	case ast.KindVariableDeclaration:
		return decl.AsVariableDeclaration().Name()
	case ast.KindFunctionDeclaration:
		return decl.AsFunctionDeclaration().Name()
	case ast.KindClassDeclaration:
		return decl.AsClassDeclaration().Name()
	case ast.KindClassExpression:
		return decl.AsClassExpression().Name()
	case ast.KindInterfaceDeclaration:
		return decl.AsInterfaceDeclaration().Name()
	case ast.KindTypeAliasDeclaration:
		return decl.AsTypeAliasDeclaration().Name()
	case ast.KindEnumDeclaration:
		return decl.AsEnumDeclaration().Name()
	case ast.KindModuleDeclaration:
		return decl.AsModuleDeclaration().Name()
	case ast.KindImportSpecifier:
		return decl.AsImportSpecifier().Name()
	case ast.KindImportClause:
		return decl.AsImportClause().Name()
	case ast.KindNamespaceImport:
		return decl.AsNamespaceImport().Name()
	case ast.KindImportEqualsDeclaration:
		return decl.AsImportEqualsDeclaration().Name()
	case ast.KindParameter:
		return decl.AsParameterDeclaration().Name()
	case ast.KindBindingElement:
		return decl.AsBindingElement().Name()
	case ast.KindTypeParameter:
		return decl.AsTypeParameterDeclaration().Name()
	}
	return nil
}

// GetImportBindingNodes returns the local binding identifier nodes declared by
// an import statement. Returns nil for side-effect imports (e.g. `import 'foo'`).
// Handles ImportDeclaration (default, named, namespace) and ImportEqualsDeclaration.
func GetImportBindingNodes(node *ast.Node) []*ast.Node {
	var nodes []*ast.Node
	switch node.Kind {
	case ast.KindImportDeclaration:
		importDecl := node.AsImportDeclaration()
		if importDecl.ImportClause == nil {
			return nil
		}
		clause := importDecl.ImportClause.AsImportClause()
		if clause == nil {
			return nil
		}
		if clause.Name() != nil {
			nodes = append(nodes, clause.Name())
		}
		if clause.NamedBindings != nil {
			nb := clause.NamedBindings
			switch nb.Kind {
			case ast.KindNamespaceImport:
				nsImport := nb.AsNamespaceImport()
				if nsImport != nil && nsImport.Name() != nil {
					nodes = append(nodes, nsImport.Name())
				}
			case ast.KindNamedImports:
				namedImports := nb.AsNamedImports()
				if namedImports != nil && namedImports.Elements != nil {
					for _, elem := range namedImports.Elements.Nodes {
						importSpec := elem.AsImportSpecifier()
						if importSpec != nil && importSpec.Name() != nil {
							nodes = append(nodes, importSpec.Name())
						}
					}
				}
			}
		}
	case ast.KindImportEqualsDeclaration:
		importEquals := node.AsImportEqualsDeclaration()
		if importEquals.Name() != nil {
			nodes = append(nodes, importEquals.Name())
		}
	}
	return nodes
}

// VisitDestructuringIdentifiers calls fn for each identifier target in a
// destructuring assignment pattern (object/array literal on the left side
// of an assignment expression). Handles shorthand properties, renamed
// properties, default values, rest/spread, and arbitrary nesting.
// This does NOT handle declaration-level destructuring (BindingPattern) —
// use CollectBindingNames for that.
func VisitDestructuringIdentifiers(node *ast.Node, fn func(*ast.Node)) {
	node.ForEachChild(func(child *ast.Node) bool {
		switch child.Kind {
		case ast.KindIdentifier:
			fn(child)
		case ast.KindShorthandPropertyAssignment:
			shorthand := child.AsShorthandPropertyAssignment()
			if shorthand != nil && shorthand.Name() != nil {
				fn(shorthand.Name())
			}
		case ast.KindPropertyAssignment:
			pa := child.AsPropertyAssignment()
			if pa != nil && pa.Initializer != nil {
				if pa.Initializer.Kind == ast.KindIdentifier {
					fn(pa.Initializer)
				} else {
					VisitDestructuringIdentifiers(pa.Initializer, fn)
				}
			}
		case ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression, ast.KindSpreadElement:
			VisitDestructuringIdentifiers(child, fn)
		case ast.KindSpreadAssignment:
			child.ForEachChild(func(gc *ast.Node) bool {
				if gc.Kind == ast.KindIdentifier {
					fn(gc)
				}
				return false
			})
		case ast.KindBinaryExpression:
			// Default value: [x = 5] → visit left side only
			be := child.AsBinaryExpression()
			if be != nil && be.Left != nil {
				if be.Left.Kind == ast.KindIdentifier {
					fn(be.Left)
				} else {
					VisitDestructuringIdentifiers(be.Left, fn)
				}
			}
		}
		return false
	})
}

// IsSpecificMemberAccess reports whether `node` is a member access of the
// form `<objectName>.<methodName>`. Both dot (`Object.defineProperty`) and
// bracket-with-static-string (`Object['defineProperty']`) forms are matched,
// each transparently unwrapping parentheses (e.g. `(Object).defineProperty`)
// and optional chaining (`Object?.defineProperty`, `Object?.['defineProperty']`).
// Mirrors ESLint's `astUtils.isSpecificMemberAccess`.
//
// If `objectName` is the empty string, the object identity check is skipped
// — any expression on the left of the method is accepted — matching ESLint's
// behavior when the `objectName` argument is `null`.
func IsSpecificMemberAccess(node *ast.Node, objectName, methodName string) bool {
	node = ast.SkipParentheses(node)
	if node == nil {
		return false
	}
	var obj *ast.Node
	switch node.Kind {
	case ast.KindPropertyAccessExpression:
		pae := node.AsPropertyAccessExpression()
		name := pae.Name()
		if name == nil || !ast.IsIdentifier(name) || name.AsIdentifier().Text != methodName {
			return false
		}
		obj = pae.Expression
	case ast.KindElementAccessExpression:
		eae := node.AsElementAccessExpression()
		argText, ok := GetStaticExpressionValue(ast.SkipParentheses(eae.ArgumentExpression))
		if !ok || argText != methodName {
			return false
		}
		obj = eae.Expression
	default:
		return false
	}
	if objectName == "" {
		return true
	}
	obj = ast.SkipParentheses(obj)
	return obj != nil && ast.IsIdentifier(obj) && obj.AsIdentifier().Text == objectName
}

// AreNodesStructurallyEqual reports whether two AST subtrees have identical
// syntactic shape and leaf values, transparently unwrapping
// ParenthesizedExpression on both sides at every level. Useful for rules that
// compare computed keys, duplicate case expressions, or any pattern that must
// be evaluated at the source-syntax level rather than by semantic reference
// identity (for which see [IsSameReference]).
//
// Leaf comparison:
//   - Identifier / PrivateIdentifier: `.Text` equality.
//   - StringLiteral / NoSubstitutionTemplateLiteral / TemplateHead / Middle /
//     Tail / RegularExpressionLiteral: textual equality.
//   - NumericLiteral: normalized numeric value equality (e.g. `0x10` == `16`).
//   - BigIntLiteral: normalized bigint value equality (e.g. `0x1n` == `1n`).
//   - All other kinds (keyword tokens, punctuation tokens, composite nodes):
//     Kind must match, and the non-nil children visited by [ast.Node.ForEachChild]
//     must be pairwise structurally equal in order.
//
// Comments and whitespace are not part of the AST and are therefore ignored
// (so `a+b` and `a + b` compare equal). Optional chaining IS preserved
// (`a.b` != `a?.b`). Type-only syntax (`as T`, `<T>x`, `x!`, `x satisfies T`)
// is compared as-is — callers that want to see through it should strip it
// first via [ast.SkipOuterExpressions] before calling this helper.
func AreNodesStructurallyEqual(a, b *ast.Node) bool {
	if a == nil || b == nil {
		return a == b
	}
	a = ast.SkipParentheses(a)
	b = ast.SkipParentheses(b)
	if a == nil || b == nil {
		return a == b
	}
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case ast.KindIdentifier:
		return a.AsIdentifier().Text == b.AsIdentifier().Text
	case ast.KindPrivateIdentifier:
		return a.AsPrivateIdentifier().Text == b.AsPrivateIdentifier().Text
	case ast.KindStringLiteral:
		return a.AsStringLiteral().Text == b.AsStringLiteral().Text
	case ast.KindNoSubstitutionTemplateLiteral:
		return a.AsNoSubstitutionTemplateLiteral().Text == b.AsNoSubstitutionTemplateLiteral().Text
	case ast.KindNumericLiteral:
		// Note: tsgo already normalizes numeric literals at parse time
		// (`0x1` / `1e2` / `1.0` are all stored as their decimal form).
		// Normalize again to be explicit about the intent; two literals
		// that differ only in source form (e.g. `0x1` vs `1`) are treated
		// as equal here. This is slightly more forgiving than ESLint's
		// token-level comparison, which would see them as distinct — but
		// the raw source form is not recoverable from the tsgo AST
		// without a *SourceFile, which we deliberately don't take.
		return NormalizeNumericLiteral(a.AsNumericLiteral().Text) ==
			NormalizeNumericLiteral(b.AsNumericLiteral().Text)
	case ast.KindBigIntLiteral:
		return NormalizeBigIntLiteral(a.AsBigIntLiteral().Text) ==
			NormalizeBigIntLiteral(b.AsBigIntLiteral().Text)
	case ast.KindTemplateHead, ast.KindTemplateMiddle, ast.KindTemplateTail,
		ast.KindRegularExpressionLiteral:
		return a.Text() == b.Text()
	case ast.KindPrefixUnaryExpression:
		// tsgo stores the operator as a Kind field, not as a child node, so
		// ForEachChild would otherwise collapse `+x` and `-x` (both have one
		// child, the Operand). Compare the Operator field before recursing.
		ap, bp := a.AsPrefixUnaryExpression(), b.AsPrefixUnaryExpression()
		return ap.Operator == bp.Operator && AreNodesStructurallyEqual(ap.Operand, bp.Operand)
	case ast.KindPostfixUnaryExpression:
		// Same gotcha as PrefixUnaryExpression — ForEachChild omits Operator.
		ap, bp := a.AsPostfixUnaryExpression(), b.AsPostfixUnaryExpression()
		return ap.Operator == bp.Operator && AreNodesStructurallyEqual(ap.Operand, bp.Operand)
	case ast.KindMetaProperty:
		// `new.target` and `import.meta` both use MetaProperty; the meta
		// keyword lives in KeywordToken (Kind), which ForEachChild doesn't
		// visit. In practice `name` (target vs meta) already distinguishes
		// them, but compare the keyword explicitly for principled alignment.
		am, bm := a.AsMetaProperty(), b.AsMetaProperty()
		return am.KeywordToken == bm.KeywordToken && AreNodesStructurallyEqual(am.Name(), bm.Name())
	}
	// Composite / pure-token kinds: compare children pairwise. Token kinds
	// without children (operators, keywords) fall through the empty loop and
	// return true, which is correct — Kind already uniquely identifies them.
	var aKids, bKids []*ast.Node
	a.ForEachChild(func(c *ast.Node) bool {
		aKids = append(aKids, c)
		return false
	})
	b.ForEachChild(func(c *ast.Node) bool {
		bKids = append(bKids, c)
		return false
	})
	if len(aKids) != len(bKids) {
		return false
	}
	for i := range aKids {
		if !AreNodesStructurallyEqual(aKids[i], bKids[i]) {
			return false
		}
	}
	return true
}

// HasSameTokens reports whether two nodes produce the same parser token stream,
// matching ESLint's `sourceCode.getTokens(a)` vs `sourceCode.getTokens(b)`
// semantics. Literal spellings remain source-sensitive; Identifier,
// PrivateIdentifier, and JSXText values follow the parser dialect exposed for
// the source file (Espree for JS/JSX, typescript-eslint for TS/TSX). Unlike
// [AreNodesStructurallyEqual], this helper distinguishes:
//
//   - `'a'` vs `"a"` (different quote style)
//   - `0x1` vs `1` (different numeric source form)
//   - `1n` vs `0x1n` (different bigint source form)
//   - `1e2` vs `100` / `1.0` vs `1`
//
// Implementation: we recurse on the AST using [ast.SkipParentheses] and
// [ast.Node.ForEachChild]. At leaf nodes (no children — identifiers,
// literals, keyword tokens) we compare their parser-visible token values. For
// composite nodes we
// recurse on children pairwise AND scan the "gaps" between children
// (and before/after the first/last child) with [scanner.Scanner] to pick
// up punctuation, keyword tokens, and operators that tsgo's ForEachChild
// does not visit — `(` `)` `,` `.` between children of a CallExpression,
// the `+`/`-` operator of a PrefixUnaryExpression, the `new`/`import`
// keyword of a MetaProperty, and so on. Whitespace and comments in a
// gap are trivia (scanner skips them), so the comparison is
// whitespace-insensitive exactly like ESLint's `getTokens`.
//
// Parens: stripped once at the top level (matches ESLint / ESTree, where
// outer parens wrapping an operand aren't nodes and their tokens fall
// outside the operand's range). Parens INSIDE a compound expression —
// e.g. `(x).y` — ARE visible tokens in ESLint's view, and preserved here
// by the recursion not calling SkipParentheses again.
//
// Templates: TemplateExpression / TemplateSpan children already cover
// the whole template source range contiguously, so the gap between any
// two children inside a template is empty. This means gap scanning never
// enters template-expression context and thus never needs the scanner's
// `ReScanTemplateToken` (which isn't exposed through the shim).
//
// Use this helper when porting an ESLint rule whose oracle is token-level
// equality (e.g. `no-self-compare`'s `hasSameTokens`); use
// [AreNodesStructurallyEqual] when the rule's oracle is structural AST
// equality and literal-form / trivia differences should NOT matter (e.g.
// duplicate case detection).
func HasSameTokens(sourceFile *ast.SourceFile, a, b *ast.Node) bool {
	a = ESTreeRuntimeExpression(a)
	b = ESTreeRuntimeExpression(b)
	if a == nil || b == nil {
		return a == b
	}
	cmp := tokenComparator{sf: sourceFile, identifiers: compareParserIdentifierValues}
	return cmp.equal(a, b, a.End(), b.End())
}

// HasSameTokensWithDecodedIdentifiers compares the same token structure as
// [HasSameTokens], but treats escaped Identifier and PrivateIdentifier
// spellings with the same decoded text as equal in every script kind. It is
// intended for semantic safety checks where an identifier escape cannot
// change the meaning of generated code; it does not model TypeScript parser
// token equality.
func HasSameTokensWithDecodedIdentifiers(sourceFile *ast.SourceFile, a, b *ast.Node) bool {
	a = ESTreeRuntimeExpression(a)
	b = ESTreeRuntimeExpression(b)
	if a == nil || b == nil {
		return a == b
	}
	cmp := tokenComparator{sf: sourceFile, identifiers: compareDecodedIdentifierValues}
	return cmp.equal(a, b, a.End(), b.End())
}

// HasSameStatementTokens reports whether two statements produce the same
// parser token stream and AST structure, ignoring comments, formatting, and
// a single optional trailing semicolon on each statement. Statements with no
// remaining tokens (such as `;`) never compare equal.
func HasSameStatementTokens(sourceFile *ast.SourceFile, a, b *ast.Node) bool {
	if a == nil || b == nil || a.Kind != b.Kind || a.Kind == ast.KindEmptyStatement {
		return false
	}
	aLimit := statementEndWithoutTrailingSemicolon(sourceFile, a)
	bLimit := statementEndWithoutTrailingSemicolon(sourceFile, b)
	text := sourceFile.Text()
	if aLimit <= scanner.SkipTrivia(text, a.Pos()) || bLimit <= scanner.SkipTrivia(text, b.Pos()) {
		return false
	}
	cmp := tokenComparator{sf: sourceFile, identifiers: compareParserIdentifierValues}
	return cmp.equal(a, b, aLimit, bLimit)
}

type identifierTokenComparison uint8

const (
	compareParserIdentifierValues identifierTokenComparison = iota
	compareDecodedIdentifierValues
)

type tokenComparator struct {
	sf          *ast.SourceFile
	identifiers identifierTokenComparison
	sa, sb      *scanner.Scanner
}

// equal is the recursive core. It does NOT call SkipParentheses on its inputs —
// parens nested inside a compound expression are visible tokens in ESLint's
// per-node getTokens view (e.g. `(x).y` has tokens `[(, x, ), ., y]`), so a
// recursive paren strip would collapse them. aLimit/bLimit clamp the comparison
// end (used by HasSameStatementTokens to ignore an optional trailing semicolon).
func (c *tokenComparator) equal(a, b *ast.Node, aLimit, bLimit int) bool {
	if a == nil || b == nil {
		return a == b
	}
	if isJSXTextKind(a.Kind) || isJSXTextKind(b.Kind) {
		if !isJSXTextKind(a.Kind) || !isJSXTextKind(b.Kind) {
			return false
		}
		left := c.sf.Text()[a.Pos():a.End()]
		right := c.sf.Text()[b.Pos():b.End()]
		switch c.sf.ScriptKind {
		case core.ScriptKindJS, core.ScriptKindJSX:
			return ecmascript.JSXTextTokenValuesEqual(left, right)
		case core.ScriptKindTS, core.ScriptKindTSX:
			// @typescript-eslint/parser exposes the unmodified source spelling.
			return left == right
		default:
			// Preserve the previous raw-text and exact-kind behavior for script
			// kinds that do not map to either supported parser dialect.
			return a.Kind == b.Kind && left == right
		}
	}
	if a.Kind != b.Kind {
		return false
	}
	if ast.IsTokenKind(a.Kind) {
		switch a.Kind {
		case ast.KindIdentifier:
			if a.AsIdentifier().Text != b.AsIdentifier().Text {
				return false
			}
			return c.identifiers == compareDecodedIdentifierValues ||
				!usesRawIdentifierTokenValues(c.sf) ||
				scanner.GetSourceTextOfNodeFromSourceFile(c.sf, a, false) ==
					scanner.GetSourceTextOfNodeFromSourceFile(c.sf, b, false)
		case ast.KindPrivateIdentifier:
			if a.AsPrivateIdentifier().Text != b.AsPrivateIdentifier().Text {
				return false
			}
			return c.identifiers == compareDecodedIdentifierValues ||
				!usesRawIdentifierTokenValues(c.sf) ||
				scanner.GetSourceTextOfNodeFromSourceFile(c.sf, a, false) ==
					scanner.GetSourceTextOfNodeFromSourceFile(c.sf, b, false)
		}
		return scanner.GetSourceTextOfNodeFromSourceFile(c.sf, a, false) ==
			scanner.GetSourceTextOfNodeFromSourceFile(c.sf, b, false)
	}

	aEnd := min(a.End(), aLimit)
	bEnd := min(b.End(), bLimit)

	var aBuf, bBuf [4]*ast.Node
	aKids := appendCompareChildren(aBuf[:0], a)
	bKids := appendCompareChildren(bBuf[:0], b)
	if len(aKids) != len(bKids) {
		return false
	}
	// Empty composites (`[]`, `{}`, `class {}`, `return;`, `<>`, etc.) have no
	// child nodes via ForEachChild and fall through directly to the trailing
	// gap scan, which skips whitespace and comments as trivia.
	prevA, prevB := a.Pos(), b.Pos()
	for i := range aKids {
		aChildStart := min(aKids[i].Pos(), aEnd)
		bChildStart := min(bKids[i].Pos(), bEnd)
		if !c.sameTokensInRange(prevA, aChildStart, prevB, bChildStart) {
			return false
		}
		if !c.equal(aKids[i], bKids[i], aEnd, bEnd) {
			return false
		}
		prevA = min(aKids[i].End(), aEnd)
		prevB = min(bKids[i].End(), bEnd)
	}
	return c.sameTokensInRange(prevA, aEnd, prevB, bEnd)
}

func usesRawIdentifierTokenValues(sourceFile *ast.SourceFile) bool {
	return sourceFile.ScriptKind == core.ScriptKindTS || sourceFile.ScriptKind == core.ScriptKindTSX
}

func isJSXTextKind(kind ast.Kind) bool {
	return kind == ast.KindJsxText || kind == ast.KindJsxTextAllWhiteSpaces
}

func unwrapJSDocTypeCastAssertion(node *ast.Node) *ast.Node {
	for node != nil && (node.Kind == ast.KindAsExpression || node.Kind == ast.KindSatisfiesExpression) {
		inner := JSDocTypeCastExpression(node)
		if inner == nil {
			break
		}
		node = inner
	}
	return node
}

func appendCompareChildren(dst []*ast.Node, node *ast.Node) []*ast.Node {
	node.ForEachChild(func(child *ast.Node) bool {
		child = unwrapJSDocTypeCastAssertion(child)
		if child == nil || IsJSDocCommentSyntax(child) {
			return false
		}
		dst = append(dst, child)
		return false
	})
	return dst
}

func statementEndWithoutTrailingSemicolon(sourceFile *ast.SourceFile, stmt *ast.Node) int {
	end := stmt.End()
	text := sourceFile.Text()
	if end <= stmt.Pos() || end > len(text) || text[end-1] != ';' {
		return end
	}
	// Verify the trailing ';' is a real semicolon token rather than part of an
	// unterminated non-semicolon token leaf (e.g. an unclosed string at EOF).
	current := stmt
	for {
		if ast.IsTokenKind(current.Kind) {
			if current.Kind == ast.KindSemicolonToken {
				return end - 1
			}
			return end
		}
		var lastChild *ast.Node
		current.ForEachChild(func(child *ast.Node) bool {
			child = unwrapJSDocTypeCastAssertion(child)
			if child != nil && !IsJSDocCommentSyntax(child) {
				lastChild = child
			}
			return false
		})
		if lastChild == nil || lastChild.End() != end {
			return end - 1
		}
		current = lastChild
	}
}

func trimASCIIWhitespace(s string) string {
	start := 0
	for start < len(s) {
		switch s[start] {
		case ' ', '\t', '\n', '\r':
			start++
		default:
			goto trimEnd
		}
	}
	return ""
trimEnd:
	end := len(s)
	for end > start {
		switch s[end-1] {
		case ' ', '\t', '\n', '\r':
			end--
		default:
			return s[start:end]
		}
	}
	return ""
}

// sameTokensInRange reports whether scanning [aStart, aEnd) and
// [bStart, bEnd) produces the same sequence of (kind, raw text) pairs.
// Slicing each gap bounds the scanner to the gap so adjacent tokens across
// child boundaries (such as `>>` or `>=` at nested TypeScript generic ends)
// are not fused. Trivia (whitespace, comments) is skipped by the scanner,
// matching ESLint's `getTokens` which excludes comments by default.
func (c *tokenComparator) sameTokensInRange(aStart, aEnd, bStart, bEnd int) bool {
	text := c.sf.Text()
	var aText, bText string
	if aStart < aEnd {
		aText = trimASCIIWhitespace(text[aStart:aEnd])
	}
	if bStart < bEnd {
		bText = trimASCIIWhitespace(text[bStart:bEnd])
	}
	if aText == bText {
		return true
	}

	if c.sa == nil {
		c.sa = scanner.NewScanner()
		c.sa.SetLanguageVariant(c.sf.LanguageVariant)
	}
	if c.sb == nil {
		c.sb = scanner.NewScanner()
		c.sb.SetLanguageVariant(c.sf.LanguageVariant)
	}
	c.sa.SetText(aText)
	c.sb.SetText(bText)
	c.sa.Scan()
	c.sb.Scan()

	for {
		la := c.sa.Token() != ast.KindEndOfFile
		lb := c.sb.Token() != ast.KindEndOfFile
		if !la && !lb {
			return true
		}
		if la != lb || c.sa.Token() != c.sb.Token() || c.sa.TokenText() != c.sb.TokenText() {
			return false
		}
		c.sa.Scan()
		c.sb.Scan()
	}
}

// IsArgumentOfSpecificCall reports whether `node` sits at argument position
// `index` of a call to `<objectName>.<methodName>(...)` — covering optional
// chaining and parenthesized callee expressions, e.g. `(Object?.defineProperty)(...)`.
// This is the common shape for detecting property-descriptor arguments in
// `Object.defineProperty` / `Reflect.defineProperty`, mutation targets in
// `Object.assign`, and similar well-known API calls.
func IsArgumentOfSpecificCall(node *ast.Node, index int, objectName, methodName string) bool {
	if node == nil || index < 0 {
		return false
	}
	parent := ESTreeParent(node)
	if parent == nil || parent.Kind != ast.KindCallExpression {
		return false
	}
	call := parent.AsCallExpression()
	if call.Arguments == nil {
		return false
	}
	args := call.Arguments.Nodes
	unwrapped := ESTreeRuntimeExpression(node)
	if unwrapped == nil || index >= len(args) || ESTreeRuntimeExpression(args[index]) != unwrapped {
		return false
	}
	return IsSpecificMemberAccess(call.Expression, objectName, methodName)
}
