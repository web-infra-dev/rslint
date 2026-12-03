// cspell:ignore Newable
package rule

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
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
		resolver := newUMDResolver(p, names)
		for _, sf := range umdFiles {
			if resolver.umdExportsSupplyType(sf) {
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
// analysis: a concrete symbol declared in `sf`, a module (`isModule`, with
// `sym` holding the file or ambient module symbol), a global fallback
// identifier (`globalName`), or an unresolved external target (`unresolved`,
// treated conservatively as potentially type-bearing).
type boundTarget struct {
	sf         *ast.SourceFile
	sym        *ast.Symbol
	globalName string
	isModule   bool
	unresolved bool
}

// found reports whether a member or export lookup produced a target.
func (t boundTarget) found() bool {
	return t.sym != nil || t.unresolved
}

func moduleTarget(sf *ast.SourceFile) boundTarget {
	if sf == nil || sf.Symbol == nil {
		return boundTarget{unresolved: true}
	}
	return boundTarget{sf: sf, sym: sf.Symbol, isModule: true}
}

type moduleExportKey struct {
	module *ast.Symbol
	name   string
}

// umdResolver follows bound declarations across a Program's files without a
// checker. activeSymbols and activeExports guard the current resolution path
// against cycles; exports memoizes completed module-export lookups whose
// traversal never hit such a guard, so shared `export *` branches are searched
// once without caching a result that a cycle cut short.
type umdResolver struct {
	p             *program.Program
	globalTypes   map[string]struct{}
	activeSymbols map[*ast.Symbol]struct{}
	activeExports map[moduleExportKey]struct{}
	cycleCuts     int
	exports       map[moduleExportKey]boundTarget
	ambient       map[string]boundTarget
	patterns      []ambientPattern
}

// ambientPattern is a binder-recorded `declare module "prefix*suffix"` with
// the global script file that declares it.
type ambientPattern struct {
	sf     *ast.SourceFile
	module *ast.PatternAmbientModule
}

func newUMDResolver(p *program.Program, globalTypes map[string]struct{}) *umdResolver {
	return &umdResolver{
		p:             p,
		globalTypes:   globalTypes,
		activeSymbols: make(map[*ast.Symbol]struct{}),
		activeExports: make(map[moduleExportKey]struct{}),
		exports:       make(map[moduleExportKey]boundTarget),
		ambient:       make(map[string]boundTarget),
	}
}

// enterPath marks key as being resolved on the current path. It reports false,
// counting a cycle cut, when key is already on that path.
func enterPath[K comparable](r *umdResolver, active map[K]struct{}, key K) bool {
	if _, ok := active[key]; ok {
		r.cycleCuts++
		return false
	}
	active[key] = struct{}{}
	return true
}

// umdExportsSupplyType reports whether a bound `.d.ts` external module's UMD
// `export as namespace` global exposes a type or namespace (rather than a
// value-only target such as `declare const runtime: ...; export = runtime;`).
func (r *umdResolver) umdExportsSupplyType(sf *ast.SourceFile) bool {
	return r.suppliesType(moduleTarget(sf))
}

func (r *umdResolver) suppliesType(target boundTarget) bool {
	if target.unresolved {
		return true
	}
	if target.sym == nil {
		_, ok := r.globalTypes[target.globalName]
		return target.globalName != "" && ok
	}
	if target.isModule {
		exportEquals := target.sym.Exports[ast.InternalSymbolNameExportEquals]
		if exportEquals == nil {
			// Without `export =`, `export as namespace` aliases the module's own
			// ValueModule symbol (SymbolFlags.Value | SymbolFlags.Namespace), which
			// matches `declare namespace` in TypeScript.
			return true
		}
		return r.suppliesType(boundTarget{sf: target.sf, sym: exportEquals})
	}

	flags := target.sym.CombinedLocalAndExportSymbolFlags()
	if flags&(ast.SymbolFlagsType|ast.SymbolFlagsNamespace) != 0 {
		return true
	}
	if flags&ast.SymbolFlagsAlias == 0 || !enterPath(r, r.activeSymbols, target.sym) {
		return false
	}
	defer delete(r.activeSymbols, target.sym)

	found := false
	forEachSymbolDeclaration(target.sym, func(decl *ast.Node) bool {
		hop, ok := r.resolveAliasDecl(target.sf, decl)
		found = ok && r.suppliesType(hop)
		return found
	})
	return found
}

func (r *umdResolver) resolveAliasDecl(sf *ast.SourceFile, decl *ast.Node) (boundTarget, bool) {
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
			return r.resolveModule(sf, emr.Expression), true
		}
		return r.resolveEntity(sf, decl.Parent, ie.ModuleReference), true

	case ast.KindNamespaceImport:
		importDecl := ast.FindAncestorKind(decl, ast.KindImportDeclaration)
		if importDecl == nil {
			return boundTarget{unresolved: true}, true
		}
		return r.resolveModule(sf, importDecl.AsImportDeclaration().ModuleSpecifier), true

	case ast.KindNamespaceExport:
		exportDecl := ast.FindAncestorKind(decl, ast.KindExportDeclaration)
		if exportDecl == nil {
			return boundTarget{unresolved: true}, true
		}
		return r.resolveModule(sf, exportDecl.AsExportDeclaration().ModuleSpecifier), true

	case ast.KindImportClause:
		importDecl := ast.FindAncestorKind(decl, ast.KindImportDeclaration)
		if importDecl == nil {
			return boundTarget{unresolved: true}, true
		}
		module := r.resolveModule(sf, importDecl.AsImportDeclaration().ModuleSpecifier)
		return r.resolveMember(module, ast.InternalSymbolNameDefault), true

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
		module := r.resolveModule(sf, importDecl.AsImportDeclaration().ModuleSpecifier)
		return r.resolveMember(module, exportName.Text()), true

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
			module := r.resolveModule(sf, exportDecl.AsExportDeclaration().ModuleSpecifier)
			return r.resolveMember(module, local.Text()), true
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
		// Resolve from the declaring container so `export =` inside an ambient
		// module sees that module's locals.
		return r.resolveEntity(sf, decl.Parent, ea.Expression), true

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

// resolveModule mirrors the checker's resolveExternalModule order: a
// non-relative name first matches a global ambient module declaration, then
// the Program's module resolution, then a wildcard ambient module pattern.
func (r *umdResolver) resolveModule(sf *ast.SourceFile, specifier *ast.Node) boundTarget {
	if r.p == nil || sf == nil || specifier == nil || !ast.IsStringLiteralLike(specifier) {
		return boundTarget{unresolved: true}
	}
	name := specifier.Text()
	importAttrs, attrsKnown := importAttributeValues(specifier.Parent)
	hasAttrs := !attrsKnown || len(importAttrs) > 0
	if hasAttrs && r.hasMatchingPatternAmbientModule(name, importAttrs, attrsKnown) {
		// A matching wildcard ambient module can override an attributed import
		// (even when a file resolves); stay conservative instead of modeling
		// full attribute-type subtype ranking across competing declarations.
		return boundTarget{unresolved: true}
	}
	if !tspath.IsExternalModuleNameRelative(name) {
		if ambient := r.ambientModule(name); ambient.found() {
			return ambient
		}
	}
	resolved := r.p.GetResolvedModuleFromModuleSpecifier(sf, specifier)
	if resolved == nil || resolved.ResolvedFileName == "" {
		resolved = r.p.ResolveModuleName(name, sf.FileName(), r.p.GetModeForUsageLocation(sf, specifier))
	}
	if resolved != nil && resolved.ResolvedFileName != "" {
		if target := r.p.GetSourceFileForResolvedModule(resolved.ResolvedFileName); target != nil {
			return moduleTarget(target)
		}
	}
	if hasAttrs {
		return boundTarget{unresolved: true}
	}
	if pattern := r.patternAmbientModule(name); pattern.found() {
		return pattern
	}
	return boundTarget{unresolved: true}
}

// ambientModule finds `declare module "name"` in the Program's global script
// files, where the binder records it in file locals under the quoted name the
// checker merges into its globals. Declarations merged across files resolve
// conservatively as unresolved.
func (r *umdResolver) ambientModule(name string) boundTarget {
	if target, ok := r.ambient[name]; ok {
		return target
	}
	key := "\"" + name + "\""
	var target boundTarget
	for _, sf := range r.p.SourceFiles() {
		if sf == nil || ast.IsExternalModule(sf) {
			continue
		}
		sym := sf.Locals[key]
		if sym == nil || sym.Flags&ast.SymbolFlagsValueModule == 0 {
			continue
		}
		if target.sym != nil {
			target = boundTarget{unresolved: true}
			break
		}
		target = boundTarget{sf: sf, sym: sym, isModule: true}
	}
	r.ambient[name] = target
	return target
}

func (r *umdResolver) ensurePatterns() []ambientPattern {
	if r.patterns == nil {
		r.patterns = []ambientPattern{}
		for _, sf := range r.p.SourceFiles() {
			if sf == nil {
				continue
			}
			for _, module := range sf.PatternAmbientModules {
				r.patterns = append(r.patterns, ambientPattern{sf: sf, module: module})
			}
		}
	}
	return r.patterns
}

func (r *umdResolver) hasMatchingPatternAmbientModule(name string, importAttrs map[string]string, attrsKnown bool) bool {
	for i := range r.ensurePatterns() {
		candidate := r.patterns[i].module
		if !candidate.Pattern.Matches(name) {
			continue
		}
		if !attrsKnown || patternAttributesMatch(candidate.Symbol, importAttrs) {
			return true
		}
	}
	return false
}

// patternAmbientModule mirrors the checker's tryResolvePatternAmbientModule
// for imports without attributes: among the binder's `PatternAmbientModules`
// matching name, skip patterns that require import attributes (which a plain
// import cannot satisfy), then pick the longest prefix as
// core.FindBestPatternMatch does. The checker merges separate declarations of
// the same pattern, so those stay conservatively unresolved.
func (r *umdResolver) patternAmbientModule(name string) boundTarget {
	patterns := r.ensurePatterns()
	var best *ambientPattern
	merged := false
	for i := range patterns {
		candidate := &patterns[i]
		if !candidate.module.Pattern.Matches(name) || !patternAttributesMatch(candidate.module.Symbol, nil) {
			continue
		}
		switch {
		case best == nil || candidate.module.Pattern.StarIndex > best.module.Pattern.StarIndex:
			best, merged = candidate, false
		case candidate.module.Pattern.Text == best.module.Pattern.Text &&
			candidate.module.Symbol != best.module.Symbol:
			merged = true
		}
	}
	switch {
	case best == nil:
		return boundTarget{}
	case merged:
		return boundTarget{unresolved: true}
	default:
		return boundTarget{sf: best.sf, sym: best.module.Symbol, isModule: true}
	}
}

// importAttributeValues extracts string-literal import attributes from an
// import/export declaration (nil when absent or empty `with {}`). Returns
// ok=false when an attribute value cannot be read statically.
func importAttributeValues(importer *ast.Node) (attrs map[string]string, ok bool) {
	if importer == nil {
		return nil, true
	}
	switch importer.Kind {
	case ast.KindImportDeclaration, ast.KindJSImportDeclaration, ast.KindExportDeclaration:
		node := ast.GetImportAttributes(importer)
		if node == nil || node.Kind != ast.KindImportAttributes {
			return nil, true
		}
		list := node.AsImportAttributes().Attributes
		if list == nil || len(list.Nodes) == 0 {
			return nil, true
		}
		attrs = make(map[string]string, len(list.Nodes))
		for _, elem := range list.Nodes {
			attr := elem.AsImportAttribute()
			if attr == nil || attr.Name() == nil || attr.Value == nil || !ast.IsStringLiteralLike(attr.Value) {
				return nil, false
			}
			attrs[attr.Name().Text()] = attr.Value.Text()
		}
		return attrs, true
	}
	return nil, true
}

// patternAttributesMatch reports whether an import carrying importAttrs could
// satisfy a `declare module "pattern" with { ... }` symbol's attribute type.
// Valid declaration attribute types only permit required string-literal
// property signatures (tsgo `checkGrammarImportAttributesType`); unexpected
// forms return true conservatively.
func patternAttributesMatch(module *ast.Symbol, importAttrs map[string]string) bool {
	for _, decl := range module.Declarations {
		if !ast.IsModuleDeclaration(decl) {
			continue
		}
		attrs := decl.AsModuleDeclaration().Attributes
		if attrs == nil {
			continue
		}
		if attrs.Kind != ast.KindTypeLiteral {
			return true
		}
		for _, member := range attrs.Members() {
			if member.Kind != ast.KindPropertySignature {
				return true
			}
			prop := member.AsPropertySignatureDeclaration()
			if prop == nil || prop.QuestionToken() != nil || prop.Name() == nil {
				return true
			}
			val, exists := importAttrs[prop.Name().Text()]
			if !exists {
				return false
			}
			if prop.Type == nil || prop.Type.Kind != ast.KindLiteralType {
				return true
			}
			lit := prop.Type.AsLiteralTypeNode().Literal
			if lit == nil || !ast.IsStringLiteralLike(lit) {
				return true
			}
			if val != lit.Text() {
				return false
			}
		}
	}
	return true
}

func (r *umdResolver) resolveMember(target boundTarget, memberName string) boundTarget {
	if target.unresolved {
		return boundTarget{unresolved: true}
	}
	if target.sym == nil {
		return boundTarget{}
	}
	if target.isModule {
		return r.resolveModuleExport(target, memberName)
	}
	if member := symbolExportMember(target.sym, memberName); member != nil {
		return boundTarget{sf: target.sf, sym: member}
	}
	if target.sym.CombinedLocalAndExportSymbolFlags()&ast.SymbolFlagsAlias == 0 ||
		!enterPath(r, r.activeSymbols, target.sym) {
		return boundTarget{}
	}
	defer delete(r.activeSymbols, target.sym)

	var resolved boundTarget
	forEachSymbolDeclaration(target.sym, func(decl *ast.Node) bool {
		if hop, ok := r.resolveAliasDecl(target.sf, decl); ok {
			resolved = r.resolveMember(hop, memberName)
		}
		return resolved.found()
	})
	return resolved
}

func (r *umdResolver) resolveModuleExport(module boundTarget, exportName string) boundTarget {
	key := moduleExportKey{module: module.sym, name: exportName}
	if cached, ok := r.exports[key]; ok {
		return cached
	}
	if !enterPath(r, r.activeExports, key) {
		return boundTarget{}
	}
	cycleCuts := r.cycleCuts
	resolved := r.lookupModuleExport(module, exportName)
	delete(r.activeExports, key)
	if r.cycleCuts == cycleCuts {
		r.exports[key] = resolved
	}
	return resolved
}

func (r *umdResolver) lookupModuleExport(module boundTarget, exportName string) boundTarget {
	exports := module.sym.Exports
	if sym := exports[exportName]; sym != nil {
		return boundTarget{sf: module.sf, sym: sym}
	}
	if exportEquals := exports[ast.InternalSymbolNameExportEquals]; exportEquals != nil {
		target := boundTarget{sf: module.sf, sym: exportEquals}
		if exportName == ast.InternalSymbolNameDefault {
			return target
		}
		if resolved := r.resolveMember(target, exportName); resolved.found() {
			return resolved
		}
	}
	// In JS/TS, `export *` never re-exports `default`.
	exportStar := exports[ast.InternalSymbolNameExportStar]
	if exportName == ast.InternalSymbolNameDefault || exportStar == nil {
		return boundTarget{}
	}
	var resolved boundTarget
	sawUnresolved := false
	forEachSymbolDeclaration(exportStar, func(decl *ast.Node) bool {
		if decl.Kind != ast.KindExportDeclaration {
			return false
		}
		ed := decl.AsExportDeclaration()
		if ed == nil || ed.ModuleSpecifier == nil {
			return false
		}
		target := r.resolveModule(module.sf, ed.ModuleSpecifier)
		if target.unresolved {
			sawUnresolved = true
			return false
		}
		resolved = r.resolveMember(target, exportName)
		return resolved.found()
	})
	if !resolved.found() && sawUnresolved {
		return boundTarget{unresolved: true}
	}
	return resolved
}

func (r *umdResolver) resolveEntity(sf *ast.SourceFile, scopeNode *ast.Node, expr *ast.Node) boundTarget {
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
		return r.resolveMember(r.resolveEntity(sf, scopeNode, pa.Expression), pa.Name().Text())
	case ast.KindQualifiedName:
		qn := expr.AsQualifiedName()
		if qn == nil || qn.Right == nil || !ast.IsIdentifier(qn.Right) {
			return boundTarget{}
		}
		return r.resolveMember(r.resolveEntity(sf, scopeNode, qn.Left), qn.Right.Text())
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
