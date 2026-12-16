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

	for _, declaration := range symbol.Declarations() {
		sourceFile := ast.GetSourceFileOfNode(declaration)
		if program.IsSourceFileDefaultLibrary(sourceFile) {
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
	for _, decl := range sym.Declarations() {
		if ast.IsInterfaceDeclaration(decl) && decl.AsInterfaceDeclaration().HeritageClauses != nil {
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
	if t == nil {
		return false
	}
	flags := checker.Type_flags(t)
	if flags&(checker.TypeFlagsIntersection|checker.TypeFlagsUnion|checker.TypeFlagsTypeParameter) != 0 {
		if flags&checker.TypeFlagsIntersection != 0 {
			for _, part := range t.Types() {
				if IsPromiseLike(program, typeChecker, part) {
					return true
				}
			}
			return false
		}
		if flags&checker.TypeFlagsUnion != 0 {
			for _, part := range t.Types() {
				if !IsPromiseLike(program, typeChecker, part) {
					return false
				}
			}
			return true
		}
		if constraint := checker.Checker_getBaseConstraintOfType(typeChecker, t); constraint != nil {
			return IsPromiseLike(program, typeChecker, constraint)
		}
		return false
	}
	symbol := checker.Type_symbol(t)
	if symbol == nil || isClassConstructorTypeWithFlags(t, flags, symbol) {
		return false
	}
	return isBuiltinNamedSymbol(program, typeChecker, symbol, "Promise")
}

func isBuiltinNamedType(
	program *program.Program,
	typeChecker *checker.Checker,
	t *checker.Type,
	symbolName string,
) bool {
	if t == nil {
		return false
	}
	flags := checker.Type_flags(t)
	if flags&(checker.TypeFlagsIntersection|checker.TypeFlagsUnion|checker.TypeFlagsTypeParameter) != 0 {
		if flags&checker.TypeFlagsIntersection != 0 {
			for _, part := range t.Types() {
				if isBuiltinNamedType(program, typeChecker, part, symbolName) {
					return true
				}
			}
			return false
		}
		if flags&checker.TypeFlagsUnion != 0 {
			for _, part := range t.Types() {
				if !isBuiltinNamedType(program, typeChecker, part, symbolName) {
					return false
				}
			}
			return true
		}
		if constraint := checker.Checker_getBaseConstraintOfType(typeChecker, t); constraint != nil {
			return isBuiltinNamedType(program, typeChecker, constraint, symbolName)
		}
		return false
	}
	return isBuiltinNamedSymbol(program, typeChecker, checker.Type_symbol(t), symbolName)
}

func isBuiltinNamedSymbol(
	program *program.Program,
	typeChecker *checker.Checker,
	symbol *ast.Symbol,
	symbolName string,
) bool {
	if symbol == nil {
		return false
	}
	if symbol.Name() == symbolName && IsSymbolFromDefaultLibrary(program, symbol) {
		return true
	}
	if symbol.Flags()&(ast.SymbolFlagsClass|ast.SymbolFlagsInterface) != 0 && SymbolMayHaveBaseTypes(symbol) {
		declaredType := checker.Checker_getDeclaredTypeOfSymbol(typeChecker, symbol)
		for _, baseType := range checker.Checker_getBaseTypes(typeChecker, declaredType) {
			if isBuiltinNamedType(program, typeChecker, baseType, symbolName) {
				return true
			}
		}
	}
	return false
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
	return IsBuiltinSymbolLikeRecurser(program, typeChecker, t, func(part *checker.Type) builtinPredicateMatches {
		if IsBuiltinSymbolLike(program, typeChecker, part, "PromiseConstructor") ||
			(isClassConstructorType(part) && IsBuiltinSymbolLike(program, typeChecker, part, "Promise")) {
			return builtinPredicateMatches_True
		}
		return builtinPredicateMatches_False
	})
}

func isClassConstructorType(t *checker.Type) bool {
	symbol := checker.Type_symbol(t)
	return symbol != nil && isClassConstructorTypeWithFlags(t, checker.Type_flags(t), symbol)
}

func isClassConstructorTypeWithFlags(t *checker.Type, flags checker.TypeFlags, symbol *ast.Symbol) bool {
	return flags&checker.TypeFlagsObject != 0 &&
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
	return IsBuiltinSymbolLike(program, typeChecker, t, "Error")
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
	return IsReadonlyTypeLike(program, typeChecker, t, func(subtype *checker.Type) bool {
		checker.Type_alias(subtype).TypeArguments()
		typeArgument := checker.Type_alias(subtype).TypeArguments()[0]

		return IsErrorLike(program, typeChecker, typeArgument) || IsReadonlyErrorLike(program, typeChecker, typeArgument)
	})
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
	return IsBuiltinSymbolLikeRecurser(program, typeChecker, t, func(subtype *checker.Type) builtinPredicateMatches {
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
	if len(symbolNames) == 1 {
		return isBuiltinNamedType(program, typeChecker, t, symbolNames[0])
	}
	return IsBuiltinSymbolLikeRecurser(program, typeChecker, t, func(subType *checker.Type) builtinPredicateMatches {
		symbol := checker.Type_symbol(subType)
		if symbol == nil {
			return builtinPredicateMatches_False
		}

		if slices.Contains(symbolNames, symbol.Name()) && IsSymbolFromDefaultLibrary(program, symbol) {
			return builtinPredicateMatches_True
		}

		return builtinPredicateMatches_Unknown
	})
}

func IsAnyBuiltinSymbolLike(
	program *program.Program,
	typeChecker *checker.Checker,
	t *checker.Type,
) bool {
	return IsBuiltinSymbolLikeRecurser(program, typeChecker, t, func(subType *checker.Type) builtinPredicateMatches {
		symbol := checker.Type_symbol(subType)
		if symbol == nil {
			return builtinPredicateMatches_False
		}

		if IsSymbolFromDefaultLibrary(program, symbol) {
			return builtinPredicateMatches_True
		}

		return builtinPredicateMatches_Unknown
	})
}

func IsBuiltinSymbolLikeRecurser(
	program *program.Program,
	typeChecker *checker.Checker,
	t *checker.Type,
	predicate func(subType *checker.Type) builtinPredicateMatches,
) bool {
	if t == nil {
		return false
	}

	flags := checker.Type_flags(t)
	if flags&(checker.TypeFlagsIntersection|checker.TypeFlagsUnion|checker.TypeFlagsTypeParameter) != 0 {
		if flags&checker.TypeFlagsIntersection != 0 {
			for _, part := range t.Types() {
				if IsBuiltinSymbolLikeRecurser(program, typeChecker, part, predicate) {
					return true
				}
			}
			return false
		}
		if flags&checker.TypeFlagsUnion != 0 {
			for _, part := range t.Types() {
				if !IsBuiltinSymbolLikeRecurser(program, typeChecker, part, predicate) {
					return false
				}
			}
			return true
		}
		if flags&checker.TypeFlagsTypeParameter != 0 {
			constraint := checker.Checker_getBaseConstraintOfType(typeChecker, t)
			if constraint != nil {
				return IsBuiltinSymbolLikeRecurser(program, typeChecker, constraint, predicate)
			}
			return false
		}
	}

	predicateResult := predicate(t)
	switch predicateResult {
	case builtinPredicateMatches_True:
		return true
	case builtinPredicateMatches_False:
		return false
	}

	symbol := checker.Type_symbol(t)
	if symbol != nil && symbol.Flags()&(ast.SymbolFlagsClass|ast.SymbolFlagsInterface) != 0 && SymbolMayHaveBaseTypes(symbol) {
		declaredType := checker.Checker_getDeclaredTypeOfSymbol(typeChecker, symbol)
		for _, baseType := range checker.Checker_getBaseTypes(typeChecker, declaredType) {
			if IsBuiltinSymbolLikeRecurser(program, typeChecker, baseType, predicate) {
				return true
			}
		}
	}
	return false
}
