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
		var umdFiles []*ast.SourceFile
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
			isExternal := ast.IsExternalModule(sf)
			collectDefaultLibTypeNames(sf.Statements.Nodes, names, isExternal)
			if sf.IsDeclarationFile && isExternal && len(sf.GlobalExports) > 0 {
				umdFiles = append(umdFiles, sf)
			}
		}
		for _, sf := range umdFiles {
			if umdExportsSupplyType(sf, names) {
				for name := range sf.GlobalExports {
					names[name] = struct{}{}
				}
			}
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
			// blocks contribute to the global scope here. Valid top-level UMD
			// `export as namespace` declarations are handled via tsgo's bound
			// `SourceFile.GlobalExports`.
			if stmt.Kind == ast.KindModuleDeclaration && ast.IsGlobalScopeAugmentation(stmt) {
				if block := moduleBlockStatements(stmt); block != nil {
					collectDefaultLibTypeNames(block, names, false)
				}
			}
			continue
		}
		switch stmt.Kind {
		case ast.KindInterfaceDeclaration,
			ast.KindTypeAliasDeclaration,
			ast.KindClassDeclaration,
			ast.KindEnumDeclaration:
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

// umdExportsSupplyType reports whether a bound `.d.ts` external module's UMD
// `export as namespace` global exposes a type or namespace (rather than a
// value-only target such as `declare const runtime: ...; export = runtime;`).
func umdExportsSupplyType(sf *ast.SourceFile, globalTypes map[string]struct{}) bool {
	if sf.Symbol == nil || sf.Symbol.Exports == nil {
		return true
	}
	exportEquals := sf.Symbol.Exports[ast.InternalSymbolNameExportEquals]
	if exportEquals == nil {
		// Without `export =`, `export as namespace` aliases the module's own
		// ValueModule symbol (SymbolFlags.Value | SymbolFlags.Namespace), which
		// matches `declare namespace` in TypeScript.
		return true
	}
	decl := exportEquals.ValueDeclaration
	if decl == nil && len(exportEquals.Declarations) > 0 {
		decl = exportEquals.Declarations[0]
	}
	if decl == nil || decl.Kind != ast.KindExportAssignment {
		return false
	}
	ea := decl.AsExportAssignment()
	if ea == nil || !ea.IsExportEquals || ea.Expression == nil {
		return false
	}
	// Do not unwrap parentheses: `export = (Runtime)` is value-only in TS.
	sym := resolveBoundEntitySymbol(sf, sf.AsNode(), ea.Expression, nil)
	if sym == nil {
		if ast.IsIdentifier(ea.Expression) {
			_, ok := globalTypes[ea.Expression.Text()]
			return ok
		}
		return false
	}
	return symbolSuppliesType(sf, sym, globalTypes, nil)
}

func symbolSuppliesType(sf *ast.SourceFile, sym *ast.Symbol, globalTypes map[string]struct{}, seen map[*ast.Symbol]bool) bool {
	if sym == nil {
		return false
	}
	flags := sym.CombinedLocalAndExportSymbolFlags()
	if flags&(ast.SymbolFlagsType|ast.SymbolFlagsNamespace) != 0 {
		return true
	}
	if flags&ast.SymbolFlagsAlias == 0 {
		return false
	}
	if seen == nil {
		seen = make(map[*ast.Symbol]bool)
	}
	if seen[sym] {
		return false
	}
	seen[sym] = true
	for _, decl := range symbolDeclarations(sym) {
		if decl == nil {
			continue
		}
		if decl.Kind == ast.KindImportEqualsDeclaration {
			ie := decl.AsImportEqualsDeclaration()
			if ie == nil || ie.ModuleReference == nil {
				continue
			}
			if ie.ModuleReference.Kind == ast.KindExternalModuleReference {
				return true
			}
			if target := resolveBoundEntitySymbol(sf, decl.Parent, ie.ModuleReference, seen); target != nil {
				if symbolSuppliesType(sf, target, globalTypes, seen) {
					return true
				}
			} else if ast.IsIdentifier(ie.ModuleReference) {
				if _, ok := globalTypes[ie.ModuleReference.Text()]; ok {
					return true
				}
			}
			continue
		}
		// External ES import (`import { Foo }`, `import Foo`, `import * as NS`)
		// may refer to a type or namespace in another file.
		return true
	}
	return false
}

func symbolDeclarations(sym *ast.Symbol) []*ast.Node {
	if sym == nil {
		return nil
	}
	if len(sym.Declarations) > 0 {
		return sym.Declarations
	}
	if sym.ExportSymbol != nil {
		return sym.ExportSymbol.Declarations
	}
	return nil
}

func symbolExportMember(sym *ast.Symbol, name string) *ast.Symbol {
	if sym == nil {
		return nil
	}
	if sym.Exports != nil {
		if member := sym.Exports[name]; member != nil {
			return member
		}
	}
	if sym.ExportSymbol != nil && sym.ExportSymbol.Exports != nil {
		return sym.ExportSymbol.Exports[name]
	}
	return nil
}

func lookupBoundSymbolInScope(sf *ast.SourceFile, scopeNode *ast.Node, name string) *ast.Symbol {
	for current := scopeNode; current != nil; current = current.Parent {
		if current.Kind == ast.KindModuleDeclaration {
			if locals := current.Locals(); locals != nil {
				if sym := locals[name]; sym != nil {
					return sym
				}
			}
			if sym := symbolExportMember(current.Symbol(), name); sym != nil {
				return sym
			}
		}
	}
	if sf != nil && sf.Locals != nil {
		return sf.Locals[name]
	}
	return nil
}

func resolveBoundEntitySymbol(sf *ast.SourceFile, scopeNode *ast.Node, expr *ast.Node, seen map[*ast.Symbol]bool) *ast.Symbol {
	if sf == nil || expr == nil {
		return nil
	}
	switch expr.Kind {
	case ast.KindIdentifier:
		return lookupBoundSymbolInScope(sf, scopeNode, expr.Text())
	case ast.KindPropertyAccessExpression:
		pa := expr.AsPropertyAccessExpression()
		if pa == nil || pa.Name() == nil || !ast.IsIdentifier(pa.Name()) {
			return nil
		}
		return resolveQualifiedMember(sf, scopeNode, pa.Expression, pa.Name().Text(), seen)
	case ast.KindQualifiedName:
		qn := expr.AsQualifiedName()
		if qn == nil || qn.Right == nil || !ast.IsIdentifier(qn.Right) {
			return nil
		}
		return resolveQualifiedMember(sf, scopeNode, qn.Left, qn.Right.Text(), seen)
	default:
		return nil
	}
}

func resolveQualifiedMember(sf *ast.SourceFile, scopeNode *ast.Node, left *ast.Node, memberName string, seen map[*ast.Symbol]bool) *ast.Symbol {
	parent := resolveBoundEntitySymbol(sf, scopeNode, left, seen)
	if parent == nil {
		return nil
	}
	if member := symbolExportMember(parent, memberName); member != nil {
		return member
	}
	// If the qualifier is an alias (`import NS = RealNS` or `import * as Other`),
	// unwrap local aliases or preserve external module aliases conservatively.
	if parent.CombinedLocalAndExportSymbolFlags()&ast.SymbolFlagsAlias == 0 {
		return nil
	}
	if seen == nil {
		seen = make(map[*ast.Symbol]bool)
	}
	if seen[parent] {
		return nil
	}
	seen[parent] = true
	for _, decl := range symbolDeclarations(parent) {
		if decl == nil {
			continue
		}
		if decl.Kind == ast.KindImportEqualsDeclaration {
			ie := decl.AsImportEqualsDeclaration()
			if ie == nil || ie.ModuleReference == nil {
				continue
			}
			if ie.ModuleReference.Kind == ast.KindExternalModuleReference {
				return parent
			}
			target := resolveBoundEntitySymbol(sf, decl.Parent, ie.ModuleReference, seen)
			if member := symbolExportMember(target, memberName); member != nil {
				return member
			}
			continue
		}
		// External ES namespace/default/named import qualifier (`Other.Sub`).
		return parent
	}
	return nil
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
