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
			if umdExportsSupplyType(p, sf, names) {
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

// boundTarget represents a resolved bound entity during default-lib UMD export
// analysis: a concrete symbol in `sf`, a whole module (`isModule`), a global
// fallback identifier (`globalName`), or an unresolved external target
// (`unresolved`, treated conservatively as potentially type-bearing).
type boundTarget struct {
	sf         *ast.SourceFile
	sym        *ast.Symbol
	globalName string
	isModule   bool
	unresolved bool
}

type moduleExportKey struct {
	sf   *ast.SourceFile
	name string
}

type umdResolutionStack struct {
	files   map[*ast.SourceFile]bool
	symbols map[*ast.Symbol]bool
	exports map[moduleExportKey]bool
}

// umdExportsSupplyType reports whether a bound `.d.ts` external module's UMD
// `export as namespace` global exposes a type or namespace (rather than a
// value-only target such as `declare const runtime: ...; export = runtime;`).
func umdExportsSupplyType(p *program.Program, sf *ast.SourceFile, globalTypes map[string]struct{}) bool {
	return targetSuppliesType(p, boundTarget{sf: sf, isModule: true}, globalTypes, &umdResolutionStack{})
}

func targetSuppliesType(p *program.Program, target boundTarget, globalTypes map[string]struct{}, active *umdResolutionStack) bool {
	if target.unresolved {
		return true
	}
	if target.isModule {
		if target.sf == nil {
			return false
		}
		if active.files == nil {
			active.files = make(map[*ast.SourceFile]bool)
		}
		if active.files[target.sf] {
			return false
		}
		active.files[target.sf] = true
		defer delete(active.files, target.sf)

		if target.sf.Symbol == nil || target.sf.Symbol.Exports == nil {
			return true
		}
		exportEquals := target.sf.Symbol.Exports[ast.InternalSymbolNameExportEquals]
		if exportEquals == nil {
			// Without `export =`, `export as namespace` aliases the module's own
			// ValueModule symbol (SymbolFlags.Value | SymbolFlags.Namespace), which
			// matches `declare namespace` in TypeScript.
			return true
		}
		return targetSuppliesType(p, boundTarget{sf: target.sf, sym: exportEquals}, globalTypes, active)
	}
	if target.sym == nil {
		if target.globalName != "" {
			_, ok := globalTypes[target.globalName]
			return ok
		}
		return false
	}

	flags := target.sym.CombinedLocalAndExportSymbolFlags()
	if flags&(ast.SymbolFlagsType|ast.SymbolFlagsNamespace) != 0 {
		return true
	}
	if flags&ast.SymbolFlagsAlias == 0 {
		return false
	}
	if active.symbols == nil {
		active.symbols = make(map[*ast.Symbol]bool)
	}
	if active.symbols[target.sym] {
		return false
	}
	active.symbols[target.sym] = true
	defer delete(active.symbols, target.sym)

	found := false
	forEachSymbolDeclaration(target.sym, func(decl *ast.Node) bool {
		hop, ok := resolveAliasDecl(p, target.sf, decl, active)
		if ok && targetSuppliesType(p, hop, globalTypes, active) {
			found = true
			return true
		}
		return false
	})
	return found
}

func resolveAliasDecl(p *program.Program, sf *ast.SourceFile, decl *ast.Node, active *umdResolutionStack) (boundTarget, bool) {
	switch decl.Kind {
	case ast.KindImportEqualsDeclaration:
		ie := decl.AsImportEqualsDeclaration()
		if ie == nil || ie.ModuleReference == nil {
			return boundTarget{}, false
		}
		if ie.ModuleReference.Kind == ast.KindExternalModuleReference {
			emr := ie.ModuleReference.AsExternalModuleReference()
			if emr == nil || emr.Expression == nil {
				return boundTarget{}, false
			}
			return resolveModuleTarget(p, sf, emr.Expression), true
		}
		return resolveEntityTarget(p, sf, decl.Parent, ie.ModuleReference, active), true

	case ast.KindNamespaceImport:
		importDecl := ast.FindAncestorKind(decl, ast.KindImportDeclaration)
		if importDecl == nil {
			return boundTarget{unresolved: true}, true
		}
		return resolveModuleTarget(p, sf, importDecl.AsImportDeclaration().ModuleSpecifier), true

	case ast.KindNamespaceExport:
		exportDecl := ast.FindAncestorKind(decl, ast.KindExportDeclaration)
		if exportDecl == nil {
			return boundTarget{unresolved: true}, true
		}
		return resolveModuleTarget(p, sf, exportDecl.AsExportDeclaration().ModuleSpecifier), true

	case ast.KindImportClause:
		importDecl := ast.FindAncestorKind(decl, ast.KindImportDeclaration)
		if importDecl == nil {
			return boundTarget{unresolved: true}, true
		}
		modTarget := resolveModuleTarget(p, sf, importDecl.AsImportDeclaration().ModuleSpecifier)
		return resolveTargetMember(p, modTarget, ast.InternalSymbolNameDefault, active), true

	case ast.KindImportSpecifier:
		importDecl := ast.FindAncestorKind(decl, ast.KindImportDeclaration)
		if importDecl == nil {
			return boundTarget{unresolved: true}, true
		}
		spec := decl.AsImportSpecifier()
		if spec == nil {
			return boundTarget{}, false
		}
		exportName := spec.PropertyName
		if exportName == nil {
			exportName = spec.Name()
		}
		if !isModuleExportName(exportName) {
			return boundTarget{}, false
		}
		modTarget := resolveModuleTarget(p, sf, importDecl.AsImportDeclaration().ModuleSpecifier)
		return resolveTargetMember(p, modTarget, exportName.Text(), active), true

	case ast.KindExportSpecifier:
		spec := decl.AsExportSpecifier()
		if spec == nil {
			return boundTarget{}, false
		}
		local := spec.PropertyName
		if local == nil {
			local = spec.Name()
		}
		exportDecl := ast.FindAncestorKind(decl, ast.KindExportDeclaration)
		if exportDecl != nil && exportDecl.AsExportDeclaration().ModuleSpecifier != nil {
			if !isModuleExportName(local) {
				return boundTarget{}, false
			}
			modTarget := resolveModuleTarget(p, sf, exportDecl.AsExportDeclaration().ModuleSpecifier)
			return resolveTargetMember(p, modTarget, local.Text(), active), true
		}
		if local == nil || !ast.IsIdentifier(local) {
			return boundTarget{}, false
		}
		sym := lookupBoundSymbolInScope(sf, decl.Parent, local.Text())
		if sym == nil {
			return boundTarget{globalName: local.Text()}, true
		}
		return boundTarget{sf: sf, sym: sym}, true

	case ast.KindExportAssignment:
		ea := decl.AsExportAssignment()
		if ea == nil || ea.Expression == nil {
			return boundTarget{}, false
		}
		// Do not unwrap parentheses: `export = (Runtime)` is value-only in TS.
		return resolveEntityTarget(p, sf, sf.AsNode(), ea.Expression, active), true

	default:
		if ast.IsAliasSymbolDeclaration(decl) {
			return boundTarget{unresolved: true}, true
		}
		return boundTarget{}, false
	}
}

func isModuleExportName(node *ast.Node) bool {
	return node != nil && (ast.IsIdentifier(node) || ast.IsStringLiteral(node))
}

func resolveModuleTarget(p *program.Program, sf *ast.SourceFile, specifier *ast.Node) boundTarget {
	targetSF := resolveModuleTargetFile(p, sf, specifier)
	if targetSF == nil {
		return boundTarget{unresolved: true}
	}
	return boundTarget{sf: targetSF, isModule: true}
}

func resolveModuleTargetFile(p *program.Program, sf *ast.SourceFile, specifier *ast.Node) *ast.SourceFile {
	if p == nil || sf == nil || specifier == nil || !ast.IsStringLiteralLike(specifier) {
		return nil
	}
	resolved := p.GetResolvedModuleFromModuleSpecifier(sf, specifier)
	if resolved == nil || resolved.ResolvedFileName == "" {
		mode := p.GetModeForUsageLocation(sf, specifier)
		resolved = p.ResolveModuleName(specifier.Text(), sf.FileName(), mode)
	}
	if resolved == nil || resolved.ResolvedFileName == "" {
		return nil
	}
	return p.GetSourceFileForResolvedModule(resolved.ResolvedFileName)
}

func resolveTargetMember(p *program.Program, target boundTarget, memberName string, active *umdResolutionStack) boundTarget {
	if target.unresolved {
		return boundTarget{unresolved: true}
	}
	if target.isModule {
		return resolveModuleExport(p, target.sf, memberName, active)
	}
	if target.sym == nil {
		return boundTarget{}
	}
	if member := symbolExportMember(target.sym, memberName); member != nil {
		return boundTarget{sf: target.sf, sym: member}
	}
	if target.sym.CombinedLocalAndExportSymbolFlags()&ast.SymbolFlagsAlias == 0 {
		return boundTarget{}
	}
	if active.symbols == nil {
		active.symbols = make(map[*ast.Symbol]bool)
	}
	if active.symbols[target.sym] {
		return boundTarget{}
	}
	active.symbols[target.sym] = true
	defer delete(active.symbols, target.sym)

	var resolvedTarget boundTarget
	forEachSymbolDeclaration(target.sym, func(decl *ast.Node) bool {
		hop, ok := resolveAliasDecl(p, target.sf, decl, active)
		if !ok {
			return false
		}
		if resolved := resolveTargetMember(p, hop, memberName, active); resolved.sym != nil || resolved.isModule || resolved.unresolved {
			resolvedTarget = resolved
			return true
		}
		return false
	})
	return resolvedTarget
}

func resolveModuleExport(p *program.Program, sf *ast.SourceFile, exportName string, active *umdResolutionStack) boundTarget {
	if sf == nil || sf.Symbol == nil || sf.Symbol.Exports == nil {
		return boundTarget{}
	}
	key := moduleExportKey{sf: sf, name: exportName}
	if active.exports == nil {
		active.exports = make(map[moduleExportKey]bool)
	}
	if active.exports[key] {
		return boundTarget{}
	}
	active.exports[key] = true
	defer delete(active.exports, key)

	if sym := sf.Symbol.Exports[exportName]; sym != nil {
		return boundTarget{sf: sf, sym: sym}
	}
	if exportEquals := sf.Symbol.Exports[ast.InternalSymbolNameExportEquals]; exportEquals != nil {
		if exportName == ast.InternalSymbolNameDefault {
			return boundTarget{sf: sf, sym: exportEquals}
		}
		if resolved := resolveTargetMember(p, boundTarget{sf: sf, sym: exportEquals}, exportName, active); resolved.sym != nil || resolved.isModule || resolved.unresolved {
			return resolved
		}
	}
	// In JS/TS, `export *` never re-exports `default`.
	if exportName == ast.InternalSymbolNameDefault {
		return boundTarget{}
	}
	if exportStar := sf.Symbol.Exports[ast.InternalSymbolNameExportStar]; exportStar != nil {
		var resolvedTarget boundTarget
		sawUnresolved := false
		forEachSymbolDeclaration(exportStar, func(decl *ast.Node) bool {
			if decl.Kind != ast.KindExportDeclaration {
				return false
			}
			ed := decl.AsExportDeclaration()
			if ed == nil || ed.ModuleSpecifier == nil {
				return false
			}
			targetSF := resolveModuleTargetFile(p, sf, ed.ModuleSpecifier)
			if targetSF == nil {
				sawUnresolved = true
				return false
			}
			if resolved := resolveModuleExport(p, targetSF, exportName, active); resolved.sym != nil || resolved.isModule || resolved.unresolved {
				resolvedTarget = resolved
				return true
			}
			return false
		})
		if resolvedTarget.sym != nil || resolvedTarget.isModule || resolvedTarget.unresolved {
			return resolvedTarget
		}
		if sawUnresolved {
			return boundTarget{unresolved: true}
		}
	}
	return boundTarget{}
}

func resolveEntityTarget(p *program.Program, sf *ast.SourceFile, scopeNode *ast.Node, expr *ast.Node, active *umdResolutionStack) boundTarget {
	if sf == nil || expr == nil {
		return boundTarget{}
	}
	switch expr.Kind {
	case ast.KindIdentifier:
		name := expr.Text()
		if sym := lookupBoundSymbolInScope(sf, scopeNode, name); sym != nil {
			return boundTarget{sf: sf, sym: sym}
		}
		return boundTarget{globalName: name}
	case ast.KindPropertyAccessExpression:
		pa := expr.AsPropertyAccessExpression()
		if pa == nil || pa.Name() == nil || !ast.IsIdentifier(pa.Name()) {
			return boundTarget{}
		}
		parent := resolveEntityTarget(p, sf, scopeNode, pa.Expression, active)
		return resolveTargetMember(p, parent, pa.Name().Text(), active)
	case ast.KindQualifiedName:
		qn := expr.AsQualifiedName()
		if qn == nil || qn.Right == nil || !ast.IsIdentifier(qn.Right) {
			return boundTarget{}
		}
		parent := resolveEntityTarget(p, sf, scopeNode, qn.Left, active)
		return resolveTargetMember(p, parent, qn.Right.Text(), active)
	default:
		return boundTarget{}
	}
}

func forEachSymbolDeclaration(sym *ast.Symbol, visit func(*ast.Node) bool) {
	if sym == nil {
		return
	}
	for _, decl := range sym.Declarations {
		if decl != nil && visit(decl) {
			return
		}
	}
	if sym.ExportSymbol != nil && sym.ExportSymbol != sym {
		for _, decl := range sym.ExportSymbol.Declarations {
			if decl != nil && visit(decl) {
				return
			}
		}
	}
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

func isPureExportSpecifierSymbol(sym *ast.Symbol) bool {
	sawDecl := false
	nonExportSpec := false
	forEachSymbolDeclaration(sym, func(decl *ast.Node) bool {
		sawDecl = true
		if decl.Kind != ast.KindExportSpecifier && decl.Kind != ast.KindNamespaceExport {
			nonExportSpec = true
			return true
		}
		return false
	})
	return sawDecl && !nonExportSpec
}

func lookupBoundSymbolInScope(sf *ast.SourceFile, scopeNode *ast.Node, name string) *ast.Symbol {
	for current := scopeNode; current != nil; current = current.Parent {
		if current.Kind == ast.KindModuleDeclaration {
			if locals := current.Locals(); locals != nil {
				if sym := locals[name]; sym != nil {
					return sym
				}
			}
			if sym := symbolExportMember(current.Symbol(), name); sym != nil && !isPureExportSpecifierSymbol(sym) {
				return sym
			}
		}
	}
	if sf != nil {
		if sf.Locals != nil {
			if sym := sf.Locals[name]; sym != nil {
				return sym
			}
		}
		// Top-level `export import Alias = ...` is bound in sf.Symbol.Exports
		// rather than sf.Locals; exclude pure export specifiers so `export { X }`
		// never resolves to itself.
		if sym := symbolExportMember(sf.Symbol, name); sym != nil && !isPureExportSpecifierSymbol(sym) {
			return sym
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
