package typeutil

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/program"
)

func IsSymbolFromDefaultLibrary(
	program *program.Program,
	symbol *ast.Symbol,
) bool {
	if symbol == nil {
		return false
	}

	var lastFile *ast.SourceFile
	for _, declaration := range symbol.Declarations() {
		sourceFile := ast.GetSourceFileOfNode(declaration)
		if sourceFile == nil || sourceFile == lastFile {
			continue
		}
		lastFile = sourceFile
		if sourceFile.IsDeclarationFile && program.IsSourceFileDefaultLibrary(sourceFile) {
			return true
		}
	}

	return false
}

// AddDefaultLibraryGlobals adds value-space globals from the program's active
// TypeScript default libraries to dst. Symbols are collected from a default-lib
// source location so a same-named declaration in the linted module cannot hide
// the global from GetSymbolsInScope.
func AddDefaultLibraryGlobals(dst map[string]bool, program *program.Program, typeChecker *checker.Checker) {
	addDefaultLibraryGlobalNames(dst, program, typeChecker, ast.SymbolFlagsValue)
}

// AddDefaultLibraryTypeGlobalNames adds the type-space subset of active
// TypeScript default-library global names to dst.
func AddDefaultLibraryTypeGlobalNames(dst map[string]bool, program *program.Program, typeChecker *checker.Checker) {
	addDefaultLibraryGlobalNames(dst, program, typeChecker, ast.SymbolFlagsType)
}

func addDefaultLibraryGlobalNames(dst map[string]bool, program *program.Program, typeChecker *checker.Checker, flags ast.SymbolFlags) {
	if dst == nil || program == nil || typeChecker == nil {
		return
	}

	for _, sourceFile := range program.SourceFiles() {
		if !program.IsSourceFileDefaultLibrary(sourceFile) {
			continue
		}
		for _, symbol := range typeChecker.GetSymbolsInScope(sourceFile.AsNode(), flags) {
			if symbol != nil && symbol.Name() != "" && IsSymbolFromDefaultLibrary(program, symbol) {
				dst[symbol.Name()] = true
			}
		}
		// Default libraries share one global scope, so one library location
		// exposes the full active set.
		return
	}
}

// SymbolMayHaveBaseTypes reports whether a class or interface symbol could
// produce a non-empty Checker_getBaseTypes(declaredType) slice. In tsgo's
// Checker.getBaseTypes, a non-class interface symbol resolves base types
// exclusively from extends heritage clauses on its InterfaceDeclaration nodes.
// Checking this avoids calling Checker_getBaseTypes (which also resets
// ObjectFlagsMembersResolved on first resolution) for non-extending interfaces.
func SymbolMayHaveBaseTypes(sym *ast.Symbol) bool {
	if sym == nil {
		return false
	}
	if sym.Flags()&ast.SymbolFlagsClass != 0 {
		return true
	}
	if sym.Flags()&ast.SymbolFlagsInterface == 0 {
		return false
	}
	for _, decl := range sym.Declarations() {
		if ast.IsInterfaceDeclaration(decl) && decl.AsInterfaceDeclaration().HeritageClauses != nil {
			return true
		}
	}
	return false
}

// nonBuiltinSymbolTypeFlags identifies types that never carry a symbol and
// cannot match any symbol-based builtin check (including intrinsic `boolean`,
// whose union representation `true | false` consists solely of boolean literals
// without symbols).
const nonBuiltinSymbolTypeFlags = checker.TypeFlagsIntrinsic |
	checker.TypeFlagsBoolean |
	checker.TypeFlagsBooleanLiteral

func hasExtendsHeritageClause(clauses *ast.NodeList) bool {
	if clauses == nil {
		return false
	}
	for _, clause := range clauses.Nodes {
		if clause.AsHeritageClause().Token == ast.KindExtendsKeyword {
			return true
		}
	}
	return false
}

// symbolMayHaveExtendsBaseTypes reports whether Checker_getBaseTypes on
// Checker_getDeclaredTypeOfSymbol(sym) can return a non-empty slice.
// In tsgo's Checker.getBaseTypes, classes resolve base types solely from a
// KindExtendsKeyword heritage clause on their class-like declaration, and
// interfaces solely from HeritageClauses on InterfaceDeclaration nodes.
func symbolMayHaveExtendsBaseTypes(sym *ast.Symbol) bool {
	if sym == nil {
		return false
	}
	if sym.Flags()&(ast.SymbolFlagsClass|ast.SymbolFlagsInterface) == 0 {
		return false
	}
	for _, decl := range sym.Declarations() {
		switch decl.Kind {
		case ast.KindInterfaceDeclaration:
			if decl.AsInterfaceDeclaration().HeritageClauses != nil {
				return true
			}
		case ast.KindClassDeclaration:
			if hasExtendsHeritageClause(decl.AsClassDeclaration().HeritageClauses) {
				return true
			}
		case ast.KindClassExpression:
			if hasExtendsHeritageClause(decl.AsClassExpression().HeritageClauses) {
				return true
			}
		}
	}
	return false
}

func declaredTypeForBaseLookup(typeChecker *checker.Checker, t *checker.Type, symbol *ast.Symbol) *checker.Type {
	if checker.Type_flags(t)&checker.TypeFlagsObject != 0 {
		objFlags := checker.Type_objectFlags(t)
		if objFlags&checker.ObjectFlagsReference != 0 {
			if target := t.Target(); target != nil && target.AsInterfaceType() != nil && checker.Type_objectFlags(target)&checker.ObjectFlagsClassOrInterface != 0 && checker.Type_symbol(target) == symbol {
				return target
			}
		} else if objFlags&checker.ObjectFlagsClassOrInterface != 0 && t.AsInterfaceType() != nil {
			return t
		}
	}
	return checker.Checker_getDeclaredTypeOfSymbol(typeChecker, symbol)
}

type builtinSymbolMatchKind uint8

const (
	matchSymbolSingle builtinSymbolMatchKind = iota
	matchSymbolNames
	matchSymbolAny
	matchPromiseInstance
	matchPromiseConstructor
)

type builtinSymbolQuery struct {
	program *program.Program
	name    string
	names   []string
	kind    builtinSymbolMatchKind
}

type builtinVisitState uint8

const (
	builtinVisitUnseen builtinVisitState = iota
	builtinVisitVisiting
	builtinVisitVisitingCycle
	builtinVisitFalse
	builtinVisitTrue
)

// builtinSingleBranchMemoThreshold allows shallow single-branch chains (e.g.
// single inheritance or a constrained type parameter) to complete without
// allocating a memo table, while ensuring deep or cyclic single-branch chains
// switch to cycle-tracked traversal well before risking stack overflow.
const builtinSingleBranchMemoThreshold = 16

// builtinMemo tracks visiting/resolved states during type-graph traversal and
// invalidates tentative false entries created inside an active cycle if the
// cycle anchor later resolves to true through another branch.
type builtinMemo struct {
	states       map[*checker.Type]builtinVisitState
	tentative    []*checker.Type
	activeCycles int
}

func newBuiltinMemo(root *checker.Type) *builtinMemo {
	return &builtinMemo{
		states: map[*checker.Type]builtinVisitState{
			root: builtinVisitVisiting,
		},
	}
}

func (m *builtinMemo) visit(t *checker.Type, fn func() bool) bool {
	switch m.states[t] {
	case builtinVisitTrue:
		return true
	case builtinVisitFalse:
		return false
	case builtinVisitVisiting:
		m.states[t] = builtinVisitVisitingCycle
		m.activeCycles++
		return false
	case builtinVisitVisitingCycle:
		return false
	}

	mark := len(m.tentative)
	m.states[t] = builtinVisitVisiting
	matched := fn()
	wasCycleTarget := m.states[t] == builtinVisitVisitingCycle
	if wasCycleTarget {
		m.activeCycles--
	}
	if matched {
		if wasCycleTarget {
			for _, x := range m.tentative[mark:] {
				if m.states[x] == builtinVisitFalse {
					delete(m.states, x)
				}
			}
			m.tentative = m.tentative[:mark]
		}
		m.states[t] = builtinVisitTrue
	} else {
		m.states[t] = builtinVisitFalse
		if m.activeCycles > 0 {
			m.tentative = append(m.tentative, t)
		} else {
			m.tentative = m.tentative[:0]
		}
	}
	return matched
}

func (q *builtinSymbolQuery) visitMemo(
	typeChecker *checker.Checker,
	t *checker.Type,
	memo *builtinMemo,
	depth int,
) bool {
	return memo.visit(t, func() bool {
		return q.matches(typeChecker, t, memo, depth)
	})
}

func (q *builtinSymbolQuery) matches(
	typeChecker *checker.Checker,
	t *checker.Type,
	memo *builtinMemo,
	depth int,
) bool {
	if t == nil {
		return false
	}
	flags := checker.Type_flags(t)
	if flags&nonBuiltinSymbolTypeFlags != 0 {
		return false
	}

	nextQuery := q
	var candidates []*checker.Type
	switch {
	case flags&checker.TypeFlagsUnion != 0:
		parts := t.Types()
		if memo == nil && (len(parts) == 1 || depth == 0) && depth < builtinSingleBranchMemoThreshold {
			for _, part := range parts {
				if !q.matches(typeChecker, part, nil, depth+1) {
					return false
				}
			}
			return true
		}
		if memo == nil {
			memo = newBuiltinMemo(t)
		}
		for _, part := range parts {
			if !q.visitMemo(typeChecker, part, memo, depth+1) {
				return false
			}
		}
		return true
	case flags&checker.TypeFlagsIntersection != 0:
		candidates = t.Types()
	case flags&checker.TypeFlagsTypeParameter != 0:
		constraint := checker.Checker_getBaseConstraintOfType(typeChecker, t)
		if constraint == nil {
			return false
		}
		if memo == nil && depth < builtinSingleBranchMemoThreshold {
			return q.matches(typeChecker, constraint, nil, depth+1)
		}
		if memo == nil {
			memo = newBuiltinMemo(t)
		}
		return q.visitMemo(typeChecker, constraint, memo, depth+1)
	default:
		if q.kind == matchPromiseConstructor {
			qCtor := builtinSymbolQuery{program: q.program, name: "PromiseConstructor", kind: matchSymbolSingle}
			if qCtor.matches(typeChecker, t, nil, 0) {
				return true
			}
			if !isClassConstructorType(t) {
				return false
			}
			qPromise := builtinSymbolQuery{program: q.program, name: "Promise", kind: matchSymbolSingle}
			return qPromise.matches(typeChecker, t, nil, 0)
		}
		if q.kind == matchPromiseInstance {
			if isClassConstructorType(t) {
				return false
			}
			// Base types of a non-constructor leaf match via standard symbol
			// matching without re-applying the constructor exclusion.
			sub := builtinSymbolQuery{program: q.program, name: "Promise", kind: matchSymbolSingle}
			nextQuery = &sub
			memo = nil
		}
		symbol := checker.Type_symbol(t)
		if symbol == nil {
			return false
		}
		var nameMatches bool
		switch nextQuery.kind {
		case matchSymbolSingle:
			nameMatches = symbol.Name() == nextQuery.name
		case matchSymbolNames:
			nameMatches = slices.Contains(nextQuery.names, symbol.Name())
		case matchSymbolAny:
			nameMatches = true
		}
		if nameMatches && IsSymbolFromDefaultLibrary(nextQuery.program, symbol) {
			return true
		}
		if !symbolMayHaveExtendsBaseTypes(symbol) {
			return false
		}
		declared := declaredTypeForBaseLookup(typeChecker, t, symbol)
		candidates = checker.Checker_getBaseTypes(typeChecker, declared)
	}

	if len(candidates) == 0 {
		return false
	}
	// Shallow single-branch inheritance needs no map. Once paths branch or
	// exceed the depth threshold, track visiting/resolved states so diamonds
	// visit shared bases once and cycles terminate safely.
	if memo == nil {
		if len(candidates) == 1 && depth < builtinSingleBranchMemoThreshold {
			return nextQuery.matches(typeChecker, candidates[0], nil, depth+1)
		}
		memo = newBuiltinMemo(t)
	}
	for _, part := range candidates {
		if nextQuery.visitMemo(typeChecker, part, memo, depth+1) {
			return true
		}
	}
	return false
}

// IsPromiseLike recognizes Promise instances, not their constructors.
func IsPromiseLike(
	program *program.Program,
	typeChecker *checker.Checker,
	t *checker.Type) bool {
	q := builtinSymbolQuery{program: program, name: "Promise", kind: matchPromiseInstance}
	return q.matches(typeChecker, t, nil, 0)
}

/**
 * @example
 * ```ts
 * const value = Promise
 * value.reject
 * // ^ PromiseConstructorLike
 * ```
 */
func IsPromiseConstructorLike(
	program *program.Program,
	typeChecker *checker.Checker,
	t *checker.Type,
) bool {
	q := builtinSymbolQuery{program: program, kind: matchPromiseConstructor}
	return q.matches(typeChecker, t, nil, 0)
}

func isClassConstructorType(t *checker.Type) bool {
	symbol := checker.Type_symbol(t)
	return symbol != nil && checker.Type_flags(t)&checker.TypeFlagsObject != 0 &&
		checker.Type_objectFlags(t)&checker.ObjectFlagsAnonymous != 0 &&
		symbol.Flags()&ast.SymbolFlagsClass != 0
}

/**
 * @example
 * ```ts
 * class Foo extends Error {}
 * new Foo()
 * //   ^ ErrorLike
 * ```
 */
func IsErrorLike(
	program *program.Program,
	typeChecker *checker.Checker,
	t *checker.Type) bool {
	q := builtinSymbolQuery{program: program, name: "Error", kind: matchSymbolSingle}
	return q.matches(typeChecker, t, nil, 0)
}

/**
 * @example
 * ```ts
 * type T = Readonly<Error>
 * //   ^ ReadonlyErrorLike
 * ```
 */
func IsReadonlyErrorLike(
	program *program.Program,
	typeChecker *checker.Checker,
	t *checker.Type,
) bool {
	return isReadonlyErrorLike(program, typeChecker, t, nil)
}

func isReadonlyErrorLike(
	program *program.Program,
	typeChecker *checker.Checker,
	t *checker.Type,
	memo *builtinMemo,
) bool {
	if t == nil {
		return false
	}
	eval := func() bool {
		return IsReadonlyTypeLike(program, typeChecker, t, func(subtype *checker.Type) bool {
			typeArgument := checker.Type_alias(subtype).TypeArguments()[0]
			if IsErrorLike(program, typeChecker, typeArgument) {
				return true
			}
			if typeArgument == t {
				return false
			}
			if memo == nil {
				memo = newBuiltinMemo(t)
			}
			return isReadonlyErrorLike(program, typeChecker, typeArgument, memo)
		})
	}
	if memo == nil {
		return eval()
	}
	return memo.visit(t, eval)
}

/**
 * @example
 * ```ts
 * type T = Readonly<{ foo: 'bar' }>
 * //   ^ ReadonlyTypeLike
 * ```
 */
func IsReadonlyTypeLike(
	program *program.Program,
	typeChecker *checker.Checker,
	t *checker.Type,
	predicate func(subType *checker.Type) bool,
) bool {
	return IsBuiltinTypeAliasLike(program, typeChecker, t, func(subtype *checker.Type) bool {
		return checker.Type_alias(subtype).Symbol().Name() == "Readonly" && predicate(subtype)
	})
}

type builtinPredicateMatches uint8

const (
	builtinPredicateMatches_Unknown builtinPredicateMatches = iota
	builtinPredicateMatches_False
	builtinPredicateMatches_True
)

func IsBuiltinTypeAliasLike(
	program *program.Program,
	typeChecker *checker.Checker,
	t *checker.Type,
	predicate func(subType *checker.Type) bool,
) bool {
	return matchesBuiltinType(typeChecker, t, func(subtype *checker.Type) builtinPredicateMatches {
		aliasSymbol := checker.Type_alias(subtype)
		if aliasSymbol == nil || len(aliasSymbol.TypeArguments()) == 0 {
			return builtinPredicateMatches_False
		}

		if IsSymbolFromDefaultLibrary(program, aliasSymbol.Symbol()) && predicate(subtype) {
			return builtinPredicateMatches_True
		}

		return builtinPredicateMatches_Unknown
	})
}

func IsBuiltinSymbolLike(
	program *program.Program,
	typeChecker *checker.Checker,
	t *checker.Type,
	symbolNames ...string,
) bool {
	switch len(symbolNames) {
	case 0:
		return false
	case 1:
		q := builtinSymbolQuery{program: program, name: symbolNames[0], kind: matchSymbolSingle}
		return q.matches(typeChecker, t, nil, 0)
	default:
		q := builtinSymbolQuery{program: program, names: symbolNames, kind: matchSymbolNames}
		return q.matches(typeChecker, t, nil, 0)
	}
}

func IsAnyBuiltinSymbolLike(
	program *program.Program,
	typeChecker *checker.Checker,
	t *checker.Type,
) bool {
	q := builtinSymbolQuery{program: program, kind: matchSymbolAny}
	return q.matches(typeChecker, t, nil, 0)
}

func matchesBuiltinType(
	typeChecker *checker.Checker,
	t *checker.Type,
	predicate func(subType *checker.Type) builtinPredicateMatches,
) bool {
	return matchesBuiltinTypeVisit(typeChecker, t, predicate, nil, 0)
}

func matchesBuiltinTypeVisitMemo(
	typeChecker *checker.Checker,
	t *checker.Type,
	predicate func(subType *checker.Type) builtinPredicateMatches,
	memo *builtinMemo,
	depth int,
) bool {
	return memo.visit(t, func() bool {
		return matchesBuiltinTypeVisit(typeChecker, t, predicate, memo, depth)
	})
}

func matchesBuiltinTypeVisit(
	typeChecker *checker.Checker,
	t *checker.Type,
	predicate func(subType *checker.Type) builtinPredicateMatches,
	memo *builtinMemo,
	depth int,
) bool {
	if t == nil {
		return false
	}

	var candidates []*checker.Type
	flags := checker.Type_flags(t)
	switch {
	case flags&checker.TypeFlagsUnion != 0:
		parts := t.Types()
		if memo == nil && (len(parts) == 1 || depth == 0) && depth < builtinSingleBranchMemoThreshold {
			for _, part := range parts {
				if !matchesBuiltinTypeVisit(typeChecker, part, predicate, nil, depth+1) {
					return false
				}
			}
			return true
		}
		if memo == nil {
			memo = newBuiltinMemo(t)
		}
		for _, part := range parts {
			if !matchesBuiltinTypeVisitMemo(typeChecker, part, predicate, memo, depth+1) {
				return false
			}
		}
		return true
	case flags&checker.TypeFlagsIntersection != 0:
		candidates = t.Types()
	case flags&checker.TypeFlagsTypeParameter != 0:
		constraint := checker.Checker_getBaseConstraintOfType(typeChecker, t)
		if constraint == nil {
			return false
		}
		if memo == nil && depth < builtinSingleBranchMemoThreshold {
			return matchesBuiltinTypeVisit(typeChecker, constraint, predicate, nil, depth+1)
		}
		if memo == nil {
			memo = newBuiltinMemo(t)
		}
		return matchesBuiltinTypeVisitMemo(typeChecker, constraint, predicate, memo, depth+1)
	default:
		switch predicate(t) {
		case builtinPredicateMatches_True:
			return true
		case builtinPredicateMatches_False:
			return false
		}
		symbol := checker.Type_symbol(t)
		if !symbolMayHaveExtendsBaseTypes(symbol) {
			return false
		}
		declared := declaredTypeForBaseLookup(typeChecker, t, symbol)
		candidates = checker.Checker_getBaseTypes(typeChecker, declared)
	}

	if len(candidates) == 0 {
		return false
	}
	// Shallow single-branch inheritance needs no map. Once paths branch or
	// exceed the depth threshold, track visiting/resolved states so diamonds
	// visit shared bases once and cycles terminate safely.
	if memo == nil {
		if len(candidates) == 1 && depth < builtinSingleBranchMemoThreshold {
			return matchesBuiltinTypeVisit(typeChecker, candidates[0], predicate, nil, depth+1)
		}
		memo = newBuiltinMemo(t)
	}
	for _, part := range candidates {
		if matchesBuiltinTypeVisitMemo(typeChecker, part, predicate, memo, depth+1) {
			return true
		}
	}
	return false
}
