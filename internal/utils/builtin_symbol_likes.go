package utils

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

	for _, declaration := range symbol.Declarations {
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
			if symbol != nil && symbol.Name != "" && IsSymbolFromDefaultLibrary(program, symbol) {
				dst[symbol.Name] = true
			}
		}
		// Default libraries share one global scope, so one library location
		// exposes the full active set.
		return
	}
}

// IsPromiseLike recognizes Promise instances, not their constructors.
func IsPromiseLike(
	program *program.Program,
	typeChecker *checker.Checker,
	t *checker.Type) bool {
	return IsBuiltinSymbolLikeRecurser(program, typeChecker, t, func(part *checker.Type) builtinPredicateMatches {
		if !isClassConstructorType(part) && IsBuiltinSymbolLike(program, typeChecker, part, "Promise") {
			return builtinPredicateMatches_True
		}
		return builtinPredicateMatches_False
	})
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
	return IsObjectType(t) && checker.Type_objectFlags(t)&checker.ObjectFlagsAnonymous != 0 &&
		symbol != nil && symbol.Flags&ast.SymbolFlagsClass != 0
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
		return checker.Type_alias(subtype).Symbol().Name == "Readonly" && predicate(subtype)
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
	return isBuiltinSymbolLike(program, typeChecker, t, symbolNames)
}

func isBuiltinSymbolLike(
	program *program.Program,
	typeChecker *checker.Checker,
	t *checker.Type,
	symbolNames []string,
) bool {
	if t == nil {
		return false
	}

	flags := checker.Type_flags(t)
	if flags&(checker.TypeFlagsIntersection|checker.TypeFlagsUnion|checker.TypeFlagsTypeParameter) != 0 {
		if flags&checker.TypeFlagsIntersection != 0 {
			for _, part := range t.Types() {
				if isBuiltinSymbolLike(program, typeChecker, part, symbolNames) {
					return true
				}
			}
			return false
		}
		if flags&checker.TypeFlagsUnion != 0 {
			for _, part := range t.Types() {
				if !isBuiltinSymbolLike(program, typeChecker, part, symbolNames) {
					return false
				}
			}
			return true
		}
		if flags&checker.TypeFlagsTypeParameter != 0 {
			constraint := checker.Checker_getBaseConstraintOfType(typeChecker, t)
			if constraint != nil {
				return isBuiltinSymbolLike(program, typeChecker, constraint, symbolNames)
			}
			return false
		}
	}

	symbol := checker.Type_symbol(t)
	if symbol == nil {
		return false
	}

	if slices.Contains(symbolNames, symbol.Name) && IsSymbolFromDefaultLibrary(program, symbol) {
		return true
	}

	if symbol.Flags&(ast.SymbolFlagsClass|ast.SymbolFlagsInterface) != 0 {
		declaredType := checker.Checker_getDeclaredTypeOfSymbol(typeChecker, symbol)
		for _, baseType := range checker.Checker_getBaseTypes(typeChecker, declaredType) {
			if isBuiltinSymbolLike(program, typeChecker, baseType, symbolNames) {
				return true
			}
		}
	}
	return false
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
	if symbol != nil && symbol.Flags&(ast.SymbolFlagsClass|ast.SymbolFlagsInterface) != 0 {
		declaredType := checker.Checker_getDeclaredTypeOfSymbol(typeChecker, symbol)
		for _, baseType := range checker.Checker_getBaseTypes(typeChecker, declaredType) {
			if IsBuiltinSymbolLikeRecurser(program, typeChecker, baseType, predicate) {
				return true
			}
		}
	}
	return false
}
