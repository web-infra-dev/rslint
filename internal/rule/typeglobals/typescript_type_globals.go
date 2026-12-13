// cspell:ignore Newable
package typeglobals

import (
	"context"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/program"
)

// defaultTypeScriptTypeGlobals matches the type-capable global declarations
// in tsgo's bundled esnext library, plus the implicit `const` type used for
// const assertions. TestDefaultTypeScriptTypeGlobals verifies it stays synced
// with the bundled esnext libraries whenever typescript-go is upgraded.
var defaultTypeScriptTypeGlobals = [...]string{
	"AbstractModuleSource",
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
	"IteratorConstructor",
	"IteratorObject",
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
	"RawJSON",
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
// global in tsgo's bundled esnext library (or the implicit `const` type).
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
func DefaultLibraryTypeGlobalsFor(p *program.Program, chk *checker.Checker) DefaultLibraryTypeGlobals {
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
			if sf.IsDeclarationFile && isExternal && sf.GlobalExports.Len() > 0 {
				umdFiles = append(umdFiles, sf)
			}
		}
		if len(umdFiles) > 0 {
			umdChecker := chk
			if umdChecker == nil && p.CanProvideTypeChecker(umdFiles[0]) {
				var done func()
				umdChecker, done = p.TypeCheckerForFileExclusive(context.Background(), umdFiles[0])
				defer done()
			}
			for _, sf := range umdFiles {
				for name, sym := range sf.GlobalExports.All() {
					if umdGlobalSuppliesType(p, umdChecker, name, sym) {
						names[name] = struct{}{}
					}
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

// umdGlobalSuppliesType reports whether a default-library UMD `export as
// namespace` symbol exposes a TypeScript type or namespace (rather than a
// value-only target such as `declare const api: ...; export = api;`). It
// delegates alias, re-export, ambient/wildcard module, and import-attribute
// resolution to tsgo's own checker rather than reimplementing them.
func umdGlobalSuppliesType(p *program.Program, chk *checker.Checker, globalName string, sym *ast.Symbol) bool {
	if sym == nil {
		return false
	}
	if chk == nil {
		return true
	}
	target := resolveUMDTarget(p, chk, globalName, sym, nil)
	if target == nil || chk.IsUnknownSymbol(target) {
		return false
	}
	return symbolSuppliesTargetType(p, globalName, target)
}

func symbolSuppliesTargetType(p *program.Program, globalName string, target *ast.Symbol) bool {
	if target == nil || target.CombinedLocalAndExportSymbolFlags()&(ast.SymbolFlagsType|ast.SymbolFlagsNamespace) == 0 {
		return false
	}
	// If a consuming non-lib script declares a global type with the same name
	// (`type Toolkit = string`), tsgo merges that user declaration onto the
	// resolved UMD target symbol. Check that at least one type/namespace
	// declaration actually comes from the target itself (including ExportSymbol
	// for `export interface ...`) rather than that colliding user script
	// declaration.
	hasTargetTypeDecl := func(decls []*ast.Node) bool {
		for _, decl := range decls {
			if decl == nil || !declSuppliesTypeOrNamespace(decl) {
				continue
			}
			sf := ast.GetSourceFileOfNode(decl)
			if decl.Parent != nil && sf != nil && !p.IsSourceFileDefaultLibrary(sf) && ast.IsGlobalSourceFile(decl.Parent) {
				if nameNode := decl.Name(); nameNode != nil && ast.IsIdentifier(nameNode) && nameNode.Text() == globalName {
					continue
				}
			}
			return true
		}
		return false
	}
	if len(target.Declarations()) == 0 && (target.ExportSymbol() == nil || len(target.ExportSymbol().Declarations()) == 0) {
		return true
	}
	if hasTargetTypeDecl(target.Declarations()) {
		return true
	}
	return target.ExportSymbol() != nil && target.ExportSymbol() != target && hasTargetTypeDecl(target.ExportSymbol().Declarations())
}

func declSuppliesTypeOrNamespace(decl *ast.Node) bool {
	switch decl.Kind {
	case ast.KindSourceFile,
		ast.KindInterfaceDeclaration,
		ast.KindTypeAliasDeclaration,
		ast.KindClassDeclaration,
		ast.KindClassExpression,
		ast.KindEnumDeclaration,
		ast.KindEnumMember,
		ast.KindModuleDeclaration,
		ast.KindTypeParameter:
		return true
	}
	return false
}

// resolveUMDTarget resolves a UMD alias symbol via tsgo's checker. When a
// consuming script declares a same-named global type (e.g. `type Toolkit = ...`),
// tsgo's initializeChecker can resolve the UMD alias before `declare global`,
// ambient modules, and pattern ambient modules are merged, caching stale targets
// on `aliasSymbolLinks`. Walking alias declarations with GetSymbolAtLocation and
// TryGetMemberInModuleExports always queries post-initialization checker state
// without reimplementing module resolution.
func resolveUMDTarget(p *program.Program, chk *checker.Checker, globalName string, sym *ast.Symbol, seen map[*ast.Symbol]bool) *ast.Symbol {
	if sym == nil || chk.IsUnknownSymbol(sym) {
		return nil
	}
	if symbolSuppliesTargetType(p, globalName, sym) {
		return sym
	}
	if sym.Flags()&ast.SymbolFlagsAlias == 0 {
		return sym
	}
	if seen == nil {
		seen = make(map[*ast.Symbol]bool)
	}
	if seen[sym] {
		return nil
	}
	seen[sym] = true
	defer delete(seen, sym)

	var found *ast.Symbol
	visitDecls := func(decls []*ast.Node) {
		for _, decl := range decls {
			if found != nil || decl == nil {
				continue
			}
			if next := resolveUMDAliasDecl(p, chk, globalName, decl, seen); next != nil && !chk.IsUnknownSymbol(next) {
				found = next
			}
		}
	}
	visitDecls(sym.Declarations())
	if found == nil && sym.ExportSymbol() != nil && sym.ExportSymbol() != sym {
		visitDecls(sym.ExportSymbol().Declarations())
	}
	if found != nil {
		return found
	}
	if target := chk.SkipAlias(sym); target != nil && !chk.IsUnknownSymbol(target) {
		return target
	}
	return nil
}

func resolveUMDAliasDecl(p *program.Program, chk *checker.Checker, globalName string, decl *ast.Node, seen map[*ast.Symbol]bool) *ast.Symbol {
	resolveModuleSym := func(modSym *ast.Symbol) *ast.Symbol {
		if modSym == nil || chk.IsUnknownSymbol(modSym) {
			return nil
		}
		if exportEq := modSym.Exports().Get(ast.InternalSymbolNameExportEquals); exportEq != nil {
			return resolveUMDTarget(p, chk, globalName, exportEq, seen)
		}
		return modSym
	}
	resolveModuleMember := func(specifier *ast.Node, memberName string) *ast.Symbol {
		if specifier == nil {
			return nil
		}
		modSym := chk.GetSymbolAtLocation(specifier)
		if modSym == nil || chk.IsUnknownSymbol(modSym) {
			return nil
		}
		if member := chk.TryGetMemberInModuleExports(memberName, modSym); member != nil {
			return resolveUMDTarget(p, chk, globalName, member, seen)
		}
		if exportEq := modSym.Exports().Get(ast.InternalSymbolNameExportEquals); exportEq != nil {
			if memberName == ast.InternalSymbolNameDefault {
				return resolveUMDTarget(p, chk, globalName, exportEq, seen)
			}
			if resolved := resolveUMDTarget(p, chk, globalName, exportEq, seen); resolved != nil {
				if member := chk.TryGetMemberInModuleExports(memberName, resolved); member != nil {
					return resolveUMDTarget(p, chk, globalName, member, seen)
				}
			}
		}
		return nil
	}

	switch decl.Kind {
	case ast.KindNamespaceExportDeclaration:
		if sf := ast.GetSourceFileOfNode(decl); sf != nil {
			return resolveModuleSym(sf.Symbol)
		}
	case ast.KindExportAssignment:
		expr := decl.AsExportAssignment().Expression
		if expr == nil || (!ast.IsEntityName(expr) && !ast.IsEntityNameExpression(expr)) {
			return nil
		}
		return resolveUMDEntityExpr(p, chk, globalName, expr, seen)
	case ast.KindImportEqualsDeclaration:
		ref := decl.AsImportEqualsDeclaration().ModuleReference
		if ref == nil {
			return nil
		}
		if ref.Kind == ast.KindExternalModuleReference {
			if expr := ref.AsExternalModuleReference().Expression; expr != nil {
				return resolveModuleSym(chk.GetSymbolAtLocation(expr))
			}
			return nil
		}
		return resolveUMDTarget(p, chk, globalName, chk.GetSymbolAtLocation(ref), seen)
	case ast.KindNamespaceImport:
		if importDecl := ast.FindAncestorKind(decl, ast.KindImportDeclaration); importDecl != nil {
			if spec := importDecl.AsImportDeclaration().ModuleSpecifier; spec != nil {
				return resolveModuleSym(chk.GetSymbolAtLocation(spec))
			}
		}
	case ast.KindNamespaceExport:
		if exportDecl := ast.FindAncestorKind(decl, ast.KindExportDeclaration); exportDecl != nil {
			if spec := exportDecl.AsExportDeclaration().ModuleSpecifier; spec != nil {
				return resolveModuleSym(chk.GetSymbolAtLocation(spec))
			}
		}
	case ast.KindImportClause:
		if importDecl := ast.FindAncestorKind(decl, ast.KindImportDeclaration); importDecl != nil {
			return resolveModuleMember(importDecl.AsImportDeclaration().ModuleSpecifier, ast.InternalSymbolNameDefault)
		}
	case ast.KindImportSpecifier:
		spec := decl.AsImportSpecifier()
		importDecl := ast.FindAncestorKind(decl, ast.KindImportDeclaration)
		if spec == nil || importDecl == nil {
			return nil
		}
		exportName := spec.PropertyName
		if exportName == nil {
			exportName = spec.Name()
		}
		if exportName == nil {
			return nil
		}
		return resolveModuleMember(importDecl.AsImportDeclaration().ModuleSpecifier, exportName.Text())
	case ast.KindExportSpecifier:
		spec := decl.AsExportSpecifier()
		if spec == nil {
			return nil
		}
		local := spec.PropertyName
		if local == nil {
			local = spec.Name()
		}
		if local == nil {
			return nil
		}
		if exportDecl := ast.FindAncestorKind(decl, ast.KindExportDeclaration); exportDecl != nil && exportDecl.AsExportDeclaration().ModuleSpecifier != nil {
			return resolveModuleMember(exportDecl.AsExportDeclaration().ModuleSpecifier, local.Text())
		}
		return resolveUMDTarget(p, chk, globalName, chk.GetSymbolAtLocation(local), seen)
	}
	return nil
}

// resolveUMDEntityExpr resolves an entity-name expression (such as `export =
// NS.Alias`) through tsgo's checker, falling back to module/namespace export
// lookup when `GetSymbolAtLocation` on a PropertyAccessExpression misses a
// type-only namespace export.
func resolveUMDEntityExpr(p *program.Program, chk *checker.Checker, globalName string, expr *ast.Node, seen map[*ast.Symbol]bool) *ast.Symbol {
	if expr == nil {
		return nil
	}
	if sym := chk.GetSymbolAtLocation(expr); sym != nil && !chk.IsUnknownSymbol(sym) {
		return resolveUMDTarget(p, chk, globalName, sym, seen)
	}
	if expr.Kind == ast.KindPropertyAccessExpression {
		pa := expr.AsPropertyAccessExpression()
		if pa != nil && pa.Name() != nil {
			if left := resolveUMDEntityExpr(p, chk, globalName, pa.Expression, seen); left != nil {
				if member := chk.TryGetMemberInModuleExports(pa.Name().Text(), left); member != nil {
					return resolveUMDTarget(p, chk, globalName, member, seen)
				}
			}
		}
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
