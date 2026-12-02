// cspell:ignore Newable
package rule

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/program"
)

// defaultTypeScriptTypeGlobals matches the type-capable implicit variables
// seeded by @typescript-eslint/scope-manager 8.69's default esnext library,
// plus its special implicit `const` type used for const assertions.
// Keep it aligned when that dependency is upgraded.
var defaultTypeScriptTypeGlobals = [...]string{
	"AggregateError",
	"AggregateErrorConstructor",
	"Array",
	"ArrayBuffer",
	"ArrayBufferConstructor",
	"ArrayBufferLike",
	"ArrayBufferTypes",
	"ArrayBufferView",
	"ArrayConstructor",
	"ArrayIterator",
	"ArrayLike",
	"AsyncDisposable",
	"AsyncDisposableStack",
	"AsyncDisposableStackConstructor",
	"AsyncGenerator",
	"AsyncGeneratorFunction",
	"AsyncGeneratorFunctionConstructor",
	"AsyncIterable",
	"AsyncIterableIterator",
	"AsyncIterator",
	"AsyncIteratorObject",
	"Atomics",
	"Awaited",
	"BigInt",
	"BigInt64Array",
	"BigInt64ArrayConstructor",
	"BigIntConstructor",
	"BigIntToLocaleStringOptions",
	"BigUint64Array",
	"BigUint64ArrayConstructor",
	"Boolean",
	"BooleanConstructor",
	"BuiltinIteratorReturn",
	"CallableFunction",
	"Capitalize",
	"ClassAccessorDecoratorContext",
	"ClassAccessorDecoratorResult",
	"ClassAccessorDecoratorTarget",
	"ClassDecorator",
	"ClassDecoratorContext",
	"ClassFieldDecoratorContext",
	"ClassGetterDecoratorContext",
	"ClassMemberDecoratorContext",
	"ClassMethodDecoratorContext",
	"ClassSetterDecoratorContext",
	"ConcatArray",
	"ConstructorParameters",
	"DataView",
	"DataViewConstructor",
	"Date",
	"DateConstructor",
	"DecoratorContext",
	"DecoratorMetadata",
	"DecoratorMetadataObject",
	"Disposable",
	"DisposableStack",
	"DisposableStackConstructor",
	"Error",
	"ErrorConstructor",
	"ErrorOptions",
	"EvalError",
	"EvalErrorConstructor",
	"Exclude",
	"Extract",
	"FinalizationRegistry",
	"FinalizationRegistryConstructor",
	"FlatArray",
	"Float16Array",
	"Float16ArrayConstructor",
	"Float32Array",
	"Float32ArrayConstructor",
	"Float64Array",
	"Float64ArrayConstructor",
	"Function",
	"FunctionConstructor",
	"Generator",
	"GeneratorFunction",
	"GeneratorFunctionConstructor",
	"IArguments",
	"ImportAssertions",
	"ImportAttributes",
	"ImportCallOptions",
	"ImportMeta",
	"InstanceType",
	"Int16Array",
	"Int16ArrayConstructor",
	"Int32Array",
	"Int32ArrayConstructor",
	"Int8Array",
	"Int8ArrayConstructor",
	"Intl",
	"Iterable",
	"IterableIterator",
	"Iterator",
	"IteratorObject",
	"IteratorObjectConstructor",
	"IteratorResult",
	"IteratorReturnResult",
	"IteratorYieldResult",
	"JSON",
	"Lowercase",
	"Map",
	"MapConstructor",
	"MapIterator",
	"Math",
	"MethodDecorator",
	"NewableFunction",
	"NoInfer",
	"NonNullable",
	"Number",
	"NumberConstructor",
	"Object",
	"ObjectConstructor",
	"Omit",
	"OmitThisParameter",
	"ParameterDecorator",
	"Parameters",
	"Partial",
	"Pick",
	"Promise",
	"PromiseConstructor",
	"PromiseConstructorLike",
	"PromiseFulfilledResult",
	"PromiseLike",
	"PromiseRejectedResult",
	"PromiseSettledResult",
	"PromiseWithResolvers",
	"PropertyDecorator",
	"PropertyDescriptor",
	"PropertyDescriptorMap",
	"PropertyKey",
	"ProxyConstructor",
	"ProxyHandler",
	"RangeError",
	"RangeErrorConstructor",
	"Readonly",
	"ReadonlyArray",
	"ReadonlyMap",
	"ReadonlySet",
	"ReadonlySetLike",
	"Record",
	"ReferenceError",
	"ReferenceErrorConstructor",
	"Reflect",
	"RegExp",
	"RegExpConstructor",
	"RegExpExecArray",
	"RegExpIndicesArray",
	"RegExpMatchArray",
	"RegExpStringIterator",
	"Required",
	"ReturnType",
	"Set",
	"SetConstructor",
	"SetIterator",
	"SharedArrayBuffer",
	"SharedArrayBufferConstructor",
	"String",
	"StringConstructor",
	"StringIterator",
	"SuppressedError",
	"SuppressedErrorConstructor",
	"Symbol",
	"SymbolConstructor",
	"SyntaxError",
	"SyntaxErrorConstructor",
	"TemplateStringsArray",
	"Temporal",
	"ThisParameterType",
	"ThisType",
	"TypeError",
	"TypeErrorConstructor",
	"TypedPropertyDescriptor",
	"URIError",
	"URIErrorConstructor",
	"Uint16Array",
	"Uint16ArrayConstructor",
	"Uint32Array",
	"Uint32ArrayConstructor",
	"Uint8Array",
	"Uint8ArrayConstructor",
	"Uint8ClampedArray",
	"Uint8ClampedArrayConstructor",
	"Uncapitalize",
	"Uppercase",
	"WeakKey",
	"WeakKeyTypes",
	"WeakMap",
	"WeakMapConstructor",
	"WeakRef",
	"WeakRefConstructor",
	"WeakSet",
	"WeakSetConstructor",
	"const",
}

// IsDefaultTypeScriptTypeGlobal reports whether name is a type-capable
// implicit variable in typescript-eslint's default TypeScript scope.
func IsDefaultTypeScriptTypeGlobal(name string) bool {
	_, found := slices.BinarySearch(defaultTypeScriptTypeGlobals[:], name)
	return found
}

type defaultLibTypeGlobalsKey struct{}

// DefaultLibraryTypeGlobals holds the type-capable global names declared by a
// Program's effective default TypeScript library files. When Configured is
// false (such as a source-only Program with no tsconfig), Has falls back to
// IsDefaultTypeScriptTypeGlobal.
type DefaultLibraryTypeGlobals struct {
	configured bool
	names      map[string]struct{}
}

// Configured reports whether this set reflects an explicit TypeScript library
// configuration (default library files loaded, or `noLib: true` / `lib: []`).
func (g DefaultLibraryTypeGlobals) Configured() bool {
	return g.configured
}

// Has reports whether name is a type-capable default TypeScript library global
// for the Program this set was derived from.
func (g DefaultLibraryTypeGlobals) Has(name string) bool {
	if name == "" {
		return false
	}
	if g.configured {
		_, ok := g.names[name]
		return ok
	}
	return IsDefaultTypeScriptTypeGlobal(name)
}

// DefaultLibraryTypeGlobalsFor returns a per-Program cached view of the
// type-capable globals declared in p's effective default TypeScript libraries.
// Callers should fetch this once per file and query Has rather than re-entering
// the Program cache for each identifier.
func DefaultLibraryTypeGlobalsFor(p *program.Program) DefaultLibraryTypeGlobals {
	if p == nil || !p.IsValid() {
		return DefaultLibraryTypeGlobals{}
	}
	return program.Cached(p, defaultLibTypeGlobalsKey{}, func() DefaultLibraryTypeGlobals {
		var names map[string]struct{}
		hasDefaultLibs := false
		for _, sf := range p.SourceFiles() {
			if sf == nil || !p.IsSourceFileDefaultLibrary(sf) {
				continue
			}
			hasDefaultLibs = true
			if sf.Statements == nil {
				continue
			}
			if names == nil {
				names = make(map[string]struct{}, 256)
			}
			collectDefaultLibTypeNames(sf.Statements.Nodes, names, ast.IsExternalModule(sf))
		}
		if hasDefaultLibs {
			return DefaultLibraryTypeGlobals{
				configured: true,
				names:      names,
			}
		}
		if opts := p.Options(); opts != nil && opts.ConfigFilePath != "" &&
			(opts.NoLib.IsTrue() || (opts.Lib != nil && len(opts.Lib) == 0)) {
			return DefaultLibraryTypeGlobals{configured: true}
		}
		return DefaultLibraryTypeGlobals{}
	})
}

func collectDefaultLibTypeNames(statements []*ast.Node, names map[string]struct{}, externalModule bool) {
	for _, stmt := range statements {
		if stmt == nil {
			continue
		}
		if externalModule {
			// In an external-module library file (or ambient module body),
			// top-level declarations are module-private; only `declare global`
			// blocks and UMD `export as namespace` declarations enter the
			// global scope.
			switch stmt.Kind {
			case ast.KindModuleDeclaration:
				if ast.IsGlobalScopeAugmentation(stmt) {
					if block := moduleBlockStatements(stmt); block != nil {
						collectDefaultLibTypeNames(block, names, false)
					}
				}
			case ast.KindNamespaceExportDeclaration:
				if id := stmt.Name(); id != nil && ast.IsIdentifier(id) {
					names[id.Text()] = struct{}{}
				}
			}
			continue
		}
		switch stmt.Kind {
		case ast.KindInterfaceDeclaration,
			ast.KindTypeAliasDeclaration,
			ast.KindClassDeclaration,
			ast.KindEnumDeclaration,
			ast.KindNamespaceExportDeclaration:
			if id := stmt.Name(); id != nil && ast.IsIdentifier(id) {
				names[id.Text()] = struct{}{}
			}
		case ast.KindModuleDeclaration:
			if ast.IsGlobalScopeAugmentation(stmt) {
				if block := moduleBlockStatements(stmt); block != nil {
					collectDefaultLibTypeNames(block, names, false)
				}
				continue
			}
			if id := stmt.Name(); id != nil && ast.IsIdentifier(id) {
				names[id.Text()] = struct{}{}
				continue
			}
			// Ambient module declaration (`declare module "pkg" { ... }`):
			// its own members are module-private, but nested `global { ... }`
			// blocks augment the global scope.
			if block := moduleBlockStatements(stmt); block != nil {
				collectDefaultLibTypeNames(block, names, true)
			}
		}
	}
}

func moduleBlockStatements(moduleDecl *ast.Node) []*ast.Node {
	body := moduleDecl.Body()
	if body == nil || body.Kind != ast.KindModuleBlock {
		return nil
	}
	block := body.AsModuleBlock()
	if block == nil || block.Statements == nil {
		return nil
	}
	return block.Statements.Nodes
}
