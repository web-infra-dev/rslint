package ruleruntime

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
)

var _ rule.RefStoreBackend = (*RefStore)(nil)

// RefStore owns the per-file identifier-reference index for one linted source
// file: given a symbol declared in the file, it returns every identifier that
// references it, in source order.
//
// References are resolved with the binder's NameResolver — the same scope walk
// the checker performs for identifiers. Resolve tries this scope walk first;
// when it can't place an identifier and a TypeChecker was supplied to
// NewRefStore, it falls back to the checker. This is usually needed for
// cross-file, .d.ts, and standard-library globals; export specifiers also need
// it when a declaration-space-specific lookup continues past a same-named
// local binding. Without a checker, that fallback is a no-op and Resolve
// returns nil for those identifiers, the same as if they didn't resolve at
// all.
//
// References resolves symbols the same way internally, so it can return
// identifiers referencing a symbol obtained from the checker fallback too; for
// a symbol declared in this file the binder scope walk already answers for
// every identifier sharing its name, the one exception being a global script
// file's top-level symbols, which cost one checker call each to normalize
// onto their merged identity (see mergedSymbol).
//
// The store deals in raw binder symbols: query it with the symbol attached to
// a declaration node (node.Symbol()), not with checker.GetSymbolAtLocation
// results, which may be checker-merged and compare unequal — except for
// symbols Resolve obtained through the checker fallback itself, and for a
// global script file's top-level declarations, whose raw and merged
// identities the store reconciles (see mergedSymbol).
//
// Collection is lazy twice over: the single AST walk that gathers candidate
// identifiers runs on first use, and name resolution runs once per queried
// symbol name, so a rule asking about `x` never pays for resolving unrelated
// identifiers. A RefStore belongs to one lintFile invocation and is therefore
// used serially by that file's rule initializers and listeners.
type RefStore struct {
	sourceFile    *ast.SourceFile
	resolver      binder.NameResolver
	tc            *checker.Checker
	init          RefStoreInit
	walked        bool
	subtreeWalked int
	// candidates maps identifier text to the reference-position identifiers
	// still awaiting resolution; entries move into refs on first query.
	candidates map[string][]*ast.Node
	refs       map[*ast.Symbol][]*ast.Node
	// confinedRefs memoizes subtree-scoped reference lookups before (and across)
	// any subsequent full-file walk without colliding with refs population.
	confinedRefs map[*ast.Symbol][]*ast.Node
	// authoredImports maps each local name bound by an authored import
	// declaration in this file to its real bound symbol (preferring a runtime
	// import over a type-only import when both exist); nil until a JSDoc-
	// synthesized binding forces the question.
	authoredImports map[string]*ast.Symbol
	// merged maps a raw binder symbol onto the checker-merged symbol that
	// refs is keyed by for it; see mergedSymbol.
	merged map[*ast.Symbol]*ast.Symbol
	// Only needed when a merged symbol has both module flags.
	moduleFlags map[*ast.Node]ast.SymbolFlags
}

// NewRefStore creates the reference index for one source file. options must
// be the file's program options (the resolver consults script target and
// module settings during scope walks). tc is the file's TypeChecker, used as
// a fallback by Resolve for identifiers the binder scope walk can't place,
// and by References when asked about a symbol that fallback produced; nil
// disables both (Resolve then never falls back, and References behaves as if
// every such symbol were never queried). init supplies only declaration-less
// wrapper bindings and top-level scope facts resolved by the linter.
func newBinderNameResolver(sourceFile *ast.SourceFile, options *core.CompilerOptions) binder.NameResolver {
	resolver := binder.NameResolver{CompilerOptions: options}
	if ast.IsGlobalSourceFile(sourceFile.AsNode()) {
		// A script file's own top-level locals are never consulted by the
		// scope walk (they're conceptually merged into the global symbol
		// table), so the resolver must be handed this file's locals as its
		// globals table or a top-level `var`/function declaration never
		// resolves.
		resolver.Globals = sourceFile.Locals
	}
	return resolver
}

func NewRefStore(sourceFile *ast.SourceFile, options *core.CompilerOptions, tc *checker.Checker, init RefStoreInit) *rule.RefStore {
	return rule.WrapRefStore(&RefStore{
		sourceFile: sourceFile,
		resolver:   newBinderNameResolver(sourceFile, options),
		tc:         tc,
		init:       init,
	})
}

// References returns every identifier in the file that references sym, in
// source order. Declaration names are not references: the `a` of `var a = 1`
// is excluded while the `a` of a later `a = 2` is included. Treat the
// returned slice as read-only.
func (s *RefStore) References(sym *ast.Symbol) []*ast.Node {
	if s == nil || sym == nil {
		return nil
	}
	if refs, ok := s.confinedRefs[sym]; ok {
		return refs
	}
	if !s.walked {
		if container := s.confinedContainer(sym); container != nil {
			if span := container.End() - container.Pos(); span <= 0 {
				if s.confinedRefs == nil {
					s.confinedRefs = make(map[*ast.Symbol][]*ast.Node)
				}
				s.confinedRefs[sym] = nil
				return nil
			} else if fileSpan := s.sourceFile.End(); fileSpan <= 0 || s.subtreeWalked+span <= fileSpan {
				s.subtreeWalked += span
				refs := s.referencesInConfinedContainer(sym, container)
				if s.confinedRefs == nil {
					s.confinedRefs = make(map[*ast.Symbol][]*ast.Node)
				}
				s.confinedRefs[sym] = refs
				return refs
			}
		}
		s.walked = true
		s.collectCandidates()
	}
	s.resolvePending(sym.Name())
	// A symbol's name is not always the name its references are written with:
	// `export default function foo() {}` binds the declaration to an export
	// symbol named "default", while every reference still spells `foo`. Drain
	// the bucket of each declared name too, or those references stay pending
	// forever.
	for _, decl := range sym.Declarations() {
		if name := decl.Name(); name != nil && name.Kind == ast.KindIdentifier && name.Text() != sym.Name() {
			s.resolvePending(name.Text())
		}
	}
	if merged, ok := s.merged[sym]; ok {
		sym = merged
	}
	return s.refs[sym]
}

func (s *RefStore) resolveCandidateSymbol(id *ast.Node) *ast.Symbol {
	meaning := referenceMeaning(id)
	target, skippedBarrier := s.binderReferenceSymbol(id, meaning)
	if target == nil {
		return s.checkerReferenceSymbol(id, meaning, skippedBarrier)
	}
	return s.mergedSymbol(target, meaning)
}

func (s *RefStore) referencesInConfinedContainer(sym *ast.Symbol, container *ast.Node) []*ast.Node {
	name := sym.Name()
	var result []*ast.Node
	var visit func(n *ast.Node) bool
	visit = func(n *ast.Node) bool {
		if n.Kind == ast.KindIdentifier {
			if n.AsIdentifier().Text == name && scope.IsReferenceIdentifierInFile(s.sourceFile, n) && s.resolveCandidateSymbol(n) == sym {
				result = append(result, n)
			}
			return false
		}
		n.ForEachChild(visit)
		return false
	}
	visit(container)
	return result
}

// confinedContainer returns the non-program AST container whose Locals table
// exclusively owns sym when every declaration of sym is authored inside it,
// guaranteeing no identifier outside that subtree can reference sym. Returns
// nil for file-level, exported, namespace, member, ambient, merged, or
// checker-synthesized symbols.
func (s *RefStore) confinedContainer(sym *ast.Symbol) *ast.Node {
	if s.sourceFile == nil || sym == nil || sym.ExportSymbol() != nil || sym.Parent() != nil {
		return nil
	}
	const nonLocalFlags = ast.SymbolFlagsModule | ast.SymbolFlagsExportValue |
		ast.SymbolFlagsProperty | ast.SymbolFlagsMethod | ast.SymbolFlagsAccessor |
		ast.SymbolFlagsEnumMember | ast.SymbolFlagsSignature |
		ast.SymbolFlagsConstructor | ast.SymbolFlagsTransient
	if sym.Flags()&nonLocalFlags != 0 {
		return nil
	}
	if s.resolver.Globals != nil && s.resolver.Globals.Get(sym.Name()) == sym {
		return nil
	}
	decls := sym.Declarations()
	if len(decls) == 0 {
		return nil
	}
	first := decls[0]
	if !isAuthoredDeclarationNode(first) || ast.GetSourceFileOfNode(first) != s.sourceFile {
		return nil
	}
	name := sym.Name()
	var container *ast.Node
	for cur := first.Parent; cur != nil; cur = cur.Parent {
		if locals := cur.Locals(); locals != nil && locals.Get(name) == sym {
			container = cur
			break
		}
	}
	if container == nil || !isConfinedLocalContainer(container) {
		return nil
	}
	for _, decl := range decls[1:] {
		if !isAuthoredDeclarationNode(decl) || ast.GetSourceFileOfNode(decl) != s.sourceFile ||
			!ast.IsNodeDescendantOf(decl, container) {
			return nil
		}
	}
	return container
}

func isConfinedLocalContainer(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindBlock, ast.KindCatchClause,
		ast.KindForStatement, ast.KindForInStatement, ast.KindForOfStatement,
		ast.KindCaseBlock,
		ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction,
		ast.KindMethodDeclaration, ast.KindConstructor,
		ast.KindGetAccessor, ast.KindSetAccessor,
		ast.KindClassStaticBlockDeclaration:
		return true
	}
	return false
}

// resolvePending resolves every not-yet-resolved candidate identifier spelled
// name and files each one under the symbol it references. Candidates the
// binder scope walk can't place fall back to the TypeChecker when one is
// available.
func (s *RefStore) resolvePending(name string) {
	pending, ok := s.candidates[name]
	if !ok {
		return
	}
	delete(s.candidates, name)
	for _, id := range pending {
		if target := s.resolveCandidateSymbol(id); target != nil {
			s.refs[target] = append(s.refs[target], id)
		}
	}
}

// mergedSymbol returns the identity references to sym must be filed under.
//
// The checker merges a global script file's top-level declarations with the
// same-named lib.d.ts and cross-file globals into one symbol object, distinct
// from the file's raw binder symbol. Both identities can reach this index for
// a single name: in `Map; type Alias = Map<string, string>; interface Map<K,
// V> {}` the type reference binds to the file's own symbol, while the value
// reference has no local value meaning to bind to and only resolves through
// the checker fallback. Filing them apart would make References return
// whichever half happens to match the queried identity, so normalize onto the
// checker's identity here and record the mapping for References to follow.
//
// Only a symbol the resolver found in the file's own globals table can be
// merged this way, so every symbol of a module file and every nested scope
// skips the checker round trip; the rest pay it once per symbol by querying
// the checker's global table directly, independent of the reference site's
// enclosing scopes.
func (s *RefStore) mergedSymbol(sym *ast.Symbol, meaning ast.SymbolFlags) *ast.Symbol {
	if s.tc == nil || s.resolver.Globals == nil || s.resolver.Globals.Get(sym.Name()) != sym {
		return sym
	}
	// A symbol whose declarations in this file are all non-program-level
	// (e.g. a block-nested namespace that the binder hoisted into
	// SourceFile.Locals) must not coalesce onto the TypeChecker's global
	// symbol, or its local references would mix with outer global uses.
	if !hasAuthoredProgramDeclaration(sym, s.sourceFile) {
		return sym
	}
	if merged, ok := s.merged[sym]; ok {
		return merged
	}
	merged := s.tc.ResolveName(sym.Name(), nil, meaning, false /*excludeGlobals*/)
	if merged == nil || merged == sym || !sharesDeclaration(merged, sym) {
		merged = sym
	}
	if s.merged == nil {
		s.merged = make(map[*ast.Symbol]*ast.Symbol)
	}
	s.merged[sym] = merged
	return merged
}

// sharesDeclaration reports whether a and b have a declaration node in
// common, the mark of one being the merged form of the other.
func sharesDeclaration(a, b *ast.Symbol) bool {
	if a == nil || b == nil {
		return false
	}
	for _, decl := range b.Declarations() {
		for _, other := range a.Declarations() {
			if other == decl {
				return true
			}
		}
	}
	return false
}

// Resolve returns the symbol that a reference-position identifier resolves
// to — the forward counterpart to References, for rules that need "what
// declaration does this identifier refer to" rather than "what identifiers
// refer to this declaration." It uses the binder's scope walk first; when
// that can't place the identifier and a TypeChecker was supplied to
// NewRefStore, it falls back to the checker. That fallback is a real
// TypeChecker round-trip, unlike the binder-only common path.
//
// Returns nil for identifiers that aren't reference positions (declaration
// names, property keys, import bindings, re-export/alias-label names, labels,
// intrinsic JSX tags — see scope.IsReferenceIdentifier) and for names that don't
// resolve to any symbol.
func (s *RefStore) Resolve(node *ast.Node) *ast.Symbol {
	if s == nil || !scope.IsReferenceIdentifierInFile(s.sourceFile, node) {
		return nil
	}
	return s.resolveReference(node, referenceMeaning(node))
}

// ResolveTypeOrNamespace returns the symbol selected by node's exact
// TypeScript meaning only when that reference meaning, and the selected symbol
// itself, are type- or namespace-capable. It resolves with the full meaning
// first so a local value selected by a dual-space export cannot be bypassed by
// a second, narrower type lookup.
//
// Alias capability is read through the checker when available, but the alias
// symbol itself is returned so callers can still tell whether its declaration
// belongs to the linted file.
func (s *RefStore) ResolveTypeOrNamespace(node *ast.Node) *ast.Symbol {
	if s == nil || !scope.IsReferenceIdentifierInFile(s.sourceFile, node) {
		return nil
	}
	semanticMeaning := scope.TypeScriptReferenceMeaning(node)
	capability := typeOrNamespaceSymbolFlags(semanticMeaning)
	if capability == 0 {
		return nil
	}
	symbol := s.resolveReference(node, referenceMeaningForSemanticMeaning(node, semanticMeaning))
	if symbol == nil {
		return nil
	}
	flags := symbol.Flags()
	if flags&ast.SymbolFlagsAlias != 0 {
		if s.tc == nil {
			return nil
		}
		flags = s.tc.GetSymbolFlags(symbol, false /*excludeTypeOnlyMeanings*/)
	}
	if flags&capability == 0 {
		return nil
	}
	return symbol
}

func (s *RefStore) resolveReference(node *ast.Node, meaning ast.SymbolFlags) *ast.Symbol {
	sym, skippedBarrier := s.binderReferenceSymbol(node, meaning)
	if sym != nil {
		return sym
	}
	return s.checkerReferenceSymbol(node, meaning, skippedBarrier)
}

// ResolveInFile returns the symbol a reference-position identifier resolves to
// using only the binder's lexical scope walk. Unlike Resolve, it never asks the
// TypeChecker to supply a declaration from lib files, ambient .d.ts files, or
// another source file.
//
// Imported bindings and declarations authored in this source file are still
// visible because their binder symbols live in the file's own scope graph.
// This distinction is required by ESLint-compatible rules such as no-undef:
// their answer must not change merely because rslint happened to construct a
// TypeChecker for the file.
func (s *RefStore) ResolveInFile(node *ast.Node) *ast.Symbol {
	if s == nil || !scope.IsReferenceIdentifierInFile(s.sourceFile, node) {
		return nil
	}
	sym, _ := s.binderReferenceSymbol(node, referenceMeaning(node))
	return sym
}

// ResolveInFileWithMeaning is ResolveInFile with an explicit declaration-space
// meaning. It is for consumers whose reference model intentionally differs
// from TypeScript's checker semantics, such as ESLint scope variables that can
// independently be type-capable, value-capable, or both. Like ResolveInFile,
// it never consults the TypeChecker or declarations outside this source file.
func (s *RefStore) ResolveInFileWithMeaning(node *ast.Node, meaning ast.SymbolFlags) *ast.Symbol {
	if s == nil || !scope.IsReferenceIdentifierInFile(s.sourceFile, node) {
		return nil
	}
	sym, _ := s.binderReferenceSymbol(node, meaning)
	return sym
}

// ResolveNameInFile looks up a value by name at a source location, including
// implicit reads such as JSX factories that have no identifier node. Like
// ResolveInFile it only consults the file's binder.
func (s *RefStore) ResolveNameInFile(location *ast.Node, name string) *ast.Symbol {
	// Match tsgo's value reference lookup. An export or import alias in
	// a merged namespace can shadow a same-named outer function.
	return s.ResolveNameInFileWithMeaning(location, name, ast.SymbolFlagsValue|ast.SymbolFlagsExportValue|ast.SymbolFlagsAlias)
}

// ResolveNameInFileWithMeaning is ResolveNameInFile with an explicit
// declaration-space meaning. Like ResolveInFileWithMeaning, it never consults
// the TypeChecker or declarations outside this source file.
func (s *RefStore) ResolveNameInFileWithMeaning(location *ast.Node, name string, meaning ast.SymbolFlags) *ast.Symbol {
	if s == nil || location == nil || name == "" {
		return nil
	}
	sym, _ := s.resolveName(location, name, meaning)
	return sym
}

// HasImplicitWrapperBinding reports whether the resolved file wrapper supplies
// a declaration-less, non-global binding with name.
func (s *RefStore) HasImplicitWrapperBinding(name string) bool {
	return s != nil && name != "" && s.init.hasImplicitWrapperBinding(name)
}

// IsDefinedInFile reports whether a reference-position identifier is defined
// by the file's lexical scope graph or by a non-global binding supplied by its
// resolved file wrapper. It never consults the TypeChecker and does not
// manufacture an ast.Symbol for an implicit binding.
func (s *RefStore) IsDefinedInFile(node *ast.Node) bool {
	if s == nil || !scope.IsReferenceIdentifierInFile(s.sourceFile, node) {
		return false
	}
	if sym, _ := s.binderReferenceSymbol(node, referenceMeaning(node)); sym != nil {
		return true
	}
	return s.HasImplicitWrapperBinding(node.Text())
}

// IsNameDefinedInFile reports whether name is visible in the value scope at
// location through a declaration in this file or a binding supplied by the
// resolved file wrapper. Unlike IsDefinedInFile, location need not itself be a
// reference-position identifier. The TypeChecker is never consulted.
func (s *RefStore) IsNameDefinedInFile(location *ast.Node, name string) bool {
	return s.IsNameDefinedInFileWithMeaning(location, name, ast.SymbolFlagsValue)
}

// IsNameDefinedInFileWithMeaning is IsNameDefinedInFile for an explicit set of
// declaration spaces. Implicit wrapper bindings participate only in value
// lookups.
func (s *RefStore) IsNameDefinedInFileWithMeaning(location *ast.Node, name string, meaning ast.SymbolFlags) bool {
	if s == nil || location == nil || name == "" {
		return false
	}
	if sym, _ := s.resolveName(location, name, meaning); sym != nil {
		return true
	}
	return meaning&ast.SymbolFlagsValue != 0 && s.HasImplicitWrapperBinding(name)
}

// resolveName runs the binder scope walk for name at location and reconciles
// its departures from the scopes the source text actually spells. It also
// reports whether the walk stepped over any in-file scoping barrier so callers
// that fall back to the TypeChecker can replay those barriers from the
// original reference instead of bypassing nearer cross-file scopes.
//
// The first is a JavaScript scoping rule NameResolver deliberately leaves out:
// a parameter initializer cannot see a declaration made in the function body.
// TypeScript keeps that resolution so the checker can report "used before its
// declaration" against the right symbol, but scope-shaped consumers need the
// language answer — the parameter environment is the body environment's
// parent, so the name belongs to whatever encloses the function.
//
// The second is the declarations the parser synthesizes from JSDoc tags, which
// join a scope's symbol table without being written there.
//
// The rest are bindings the binder's symbol tables carry that the language
// declares nowhere the walk passes: a namespace re-export, a segment of a
// dotted namespace name, and a class expression's self-reference seen from the
// class's own decorators. Every skip resumes the walk from the scope that held
// the rejected binding, so an outer declaration of the same name is still
// found.
func (s *RefStore) resolveName(location *ast.Node, name string, meaning ast.SymbolFlags) (symbol *ast.Symbol, skippedBarrier bool) {
	for location != nil {
		result := s.resolver.Resolve(location, name, meaning, nil, true /*isUse*/, false /*excludeGlobals*/)
		if result == nil {
			return nil, skippedBarrier
		}
		if replacement, next, skipped := s.stepPastBarrier(location, name, meaning, result, false /*allowCheckerExports*/); skipped {
			if replacement != nil {
				return replacement, true
			}
			location = next
			skippedBarrier = true
			continue
		}
		return result, skippedBarrier
	}
	return nil, skippedBarrier
}

// stepPastBarrier reports whether result is a binding the binder/checker scope
// walk surfaces but JavaScript or ESLint scoping does not expose at location.
// When skipped is true, callers either return replacement directly (e.g. a
// named function expression's own name, a function's `arguments`, or a merged
// module export that lives on the same container node) or resume lookup at
// next (nil when the skipped binding sat at file scope).
func (s *RefStore) stepPastBarrier(
	location *ast.Node,
	name string,
	meaning ast.SymbolFlags,
	result *ast.Symbol,
	allowCheckerExports bool,
) (replacement *ast.Symbol, next *ast.Node, skipped bool) {
	if scope := jsdocOnlyScope(result, name, s.sourceFile); scope != nil {
		if scope == s.sourceFile.AsNode() {
			if authored := s.authoredImportSymbol(name); authored != nil {
				if authored.Flags()&meaning != 0 {
					return authored, nil, true
				}
				return nil, scope.Parent, true
			}
		}
		if fallback := s.scopeFallbackBinding(scope, location, name, meaning, result, allowCheckerExports); fallback != nil {
			return fallback, nil, true
		}
		return nil, scope.Parent, true
	}
	if result.Flags()&ast.SymbolFlagsAlias != 0 && isExportAliasOnly(result) && symbolDeclaredOnlyInFile(result, s.sourceFile) {
		return nil, outerExportScopeLocation(result.Declarations()[0]), true
	}
	if s.isHiddenNamespace(location, result, meaning) {
		// The checker can return the same script binding again when the
		// lookup has already reached the global symbol table.
		if location == nil {
			return nil, nil, true
		}
		if scope := bindingScope(location, result, name); scope != nil {
			if fallback := s.scopeFallbackBinding(scope, location, name, meaning, result, allowCheckerExports); fallback != nil {
				return fallback, nil, true
			}
			return nil, scope.Parent, true
		}
	}
	if class := classExpressionNameInOwnDecorator(location, result); class != nil {
		return nil, class.Parent, true
	}
	if fn := bodyOnlyParameterBarrier(location, result); fn != nil {
		// A named function expression's own name and a function's implicit
		// `arguments` live outside the body, so they survive the barrier;
		// everything else resolves from the scope holding the function.
		if own := s.scopeFallbackBinding(fn, location, name, meaning, result, allowCheckerExports); own != nil {
			return own, nil, true
		}
		return nil, fn.Parent, true
	}
	if member := s.computedPropertyMemberBarrier(location, result); member != nil {
		return nil, member.Parent, true
	}
	return nil, nil, false
}

func symbolDeclaredOnlyInFile(symbol *ast.Symbol, sf *ast.SourceFile) bool {
	if symbol == nil || len(symbol.Declarations()) == 0 || sf == nil {
		return false
	}
	for _, decl := range symbol.Declarations() {
		if ast.GetSourceFileOfNode(decl) != sf {
			return false
		}
	}
	return true
}

// isExportAliasOnly reports whether every declaration of symbol is an export
// specifier or a namespace export. A namespace's `export { X } from 'y'`,
// `export * as X from 'y'`, and bare `export { X }` add X to what the namespace
// exports without declaring it inside — ESLint's scope manager creates no
// variable for them, so the scope walk has to step over the binding and resume
// outside the namespace.
func isExportAliasOnly(symbol *ast.Symbol) bool {
	if len(symbol.Declarations()) == 0 {
		return false
	}
	for _, declaration := range symbol.Declarations() {
		if declaration.Kind != ast.KindExportSpecifier && declaration.Kind != ast.KindNamespaceExport {
			return false
		}
	}
	return true
}

// isHiddenNamespace reports whether only lexically hidden namespaces
// contribute to the requested meaning.
func (s *RefStore) isHiddenNamespace(location *ast.Node, symbol *ast.Symbol, meaning ast.SymbolFlags) bool {
	if symbol.Flags()&ast.SymbolFlagsModule == 0 {
		return false
	}
	sf := s.sourceFile
	hidden := false
	exportSym := symbol.ExportSymbol()
	for _, decl := range symbol.Declarations() {
		if decl.Kind == ast.KindModuleDeclaration && ast.GetSourceFileOfNode(decl) == sf {
			// A dotted segment never declares a lexical binding, even in a block.
			if utils.IsQualifiedNamespaceSegment(decl) {
				hidden = true
				continue
			}
			if block := utils.LexicalBlockOfNamespace(decl); block != nil {
				if ast.IsNodeDescendantOf(location, block) {
					if s.declarationMeaning(decl)&meaning != 0 {
						return false
					}
					continue
				}
				hidden = true
				continue
			}
		}
		if !isAuthoredDeclarationNode(decl) {
			continue
		}
		if decl.Kind == ast.KindExportSpecifier || decl.Kind == ast.KindNamespaceExport {
			continue
		}
		declMeaning := s.declarationMeaning(decl)
		// Merged namespaces share type exports. An erased namespace creates
		// a lexical shadow for calls only in the block that declares it.
		if declMeaning == ast.SymbolFlagsNamespaceModule && meaning&ast.SymbolFlagsValue == ast.SymbolFlagsValue &&
			decl.Parent.Kind == ast.KindModuleBlock && ast.GetSourceFileOfNode(decl) == sf && !ast.IsNodeDescendantOf(location, decl.Parent) {
			hidden = true
			continue
		}
		// The actual value/type meaning of an exported declaration lives on
		// the export symbol. Its local proxy carries only ExportValue.
		if exportSym != nil && decl.LocalSymbol() == symbol {
			declMeaning = ast.SymbolFlagsExportValue
		}
		if declMeaning&meaning != 0 {
			return false
		}
	}
	return hidden
}

func (s *RefStore) declarationMeaning(decl *ast.Node) ast.SymbolFlags {
	switch decl.Kind {
	case ast.KindInterfaceDeclaration:
		return ast.SymbolFlagsInterface
	case ast.KindTypeAliasDeclaration, ast.KindJSTypeAliasDeclaration:
		return ast.SymbolFlagsTypeAlias
	case ast.KindTypeParameter:
		return ast.SymbolFlagsTypeParameter
	case ast.KindModuleDeclaration:
		// The binder already computed the instance state. Only a symbol
		// merging both kinds of namespace needs a per-declaration answer.
		if flags := decl.Symbol().Flags() & ast.SymbolFlagsModule; flags != ast.SymbolFlagsModule {
			return flags
		}
		if flags, ok := s.moduleFlags[decl]; ok {
			return flags
		}
		flags := ast.SymbolFlagsNamespaceModule
		if ast.IsInstantiatedModule(decl, true) {
			flags = ast.SymbolFlagsValueModule
		}
		if s.moduleFlags == nil {
			s.moduleFlags = make(map[*ast.Node]ast.SymbolFlags)
		}
		s.moduleFlags[decl] = flags
		return flags
	case ast.KindVariableDeclaration, ast.KindBindingElement, ast.KindParameter:
		return ast.SymbolFlagsVariable
	case ast.KindFunctionDeclaration, ast.KindFunctionExpression:
		return ast.SymbolFlagsFunction
	case ast.KindClassDeclaration, ast.KindClassExpression:
		return ast.SymbolFlagsClass
	case ast.KindEnumDeclaration:
		return ast.SymbolFlagsEnum
	case ast.KindImportClause, ast.KindImportSpecifier, ast.KindNamespaceImport,
		ast.KindImportEqualsDeclaration, ast.KindExportSpecifier, ast.KindNamespaceExport:
		return ast.SymbolFlagsAlias
	default:
		return ast.SymbolFlagsAll
	}
}

// Merged namespaces share exports, but each declaration has its own enclosing
// scopes. Resume the lookup on the reference's path, even when a sibling
// declaration contributed the hidden export.
func bindingScope(location *ast.Node, symbol *ast.Symbol, name string) *ast.Node {
	for node := location; node != nil; node = node.Parent {
		if locals := node.Locals(); locals != nil && (locals.Get(name) == symbol || sharesDeclaration(locals.Get(name), symbol)) {
			return node
		}
		if owner := node.Symbol(); owner != nil && owner.Exports() != nil && (owner.Exports().Get(name) == symbol || sharesDeclaration(owner.Exports().Get(name), symbol)) {
			return node
		}
	}
	return nil
}

// scopeFallbackBinding checks the bindings that NameResolver inspects on scope
// AFTER scope.Locals() (module exports, export-default local names, a
// function's implicit `arguments`, and a named FunctionExpression's self name),
// so stepping over a rejected local binding does not skip past them.
func (s *RefStore) scopeFallbackBinding(
	scope *ast.Node,
	location *ast.Node,
	name string,
	meaning ast.SymbolFlags,
	skipped *ast.Symbol,
	allowCheckerExports bool,
) *ast.Symbol {
	switch scope.Kind {
	case ast.KindSourceFile:
		if !ast.IsExternalOrCommonJSModule(scope.AsSourceFile()) {
			return nil
		}
		return s.moduleScopeExportFallback(scope, location, name, meaning, skipped, allowCheckerExports)
	case ast.KindModuleDeclaration:
		return s.moduleScopeExportFallback(scope, location, name, meaning, skipped, allowCheckerExports)
	case ast.KindMethodDeclaration, ast.KindConstructor, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindFunctionDeclaration:
		if meaning&ast.SymbolFlagsVariable != 0 && name == "arguments" {
			return s.argumentsSymbol(allowCheckerExports)
		}
	case ast.KindFunctionExpression:
		if meaning&ast.SymbolFlagsVariable != 0 && name == "arguments" {
			return s.argumentsSymbol(allowCheckerExports)
		}
		return functionExpressionSelfBinding(scope, name, meaning)
	}
	return nil
}

func (s *RefStore) argumentsSymbol(allowCheckerExports bool) *ast.Symbol {
	if allowCheckerExports && s.tc != nil {
		return s.tc.GetArgumentsSymbol()
	}
	if s.resolver.ArgumentsSymbol == nil {
		sym := ast.NewSymbol()
		sym.SetName("arguments")
		sym.SetFlags(ast.SymbolFlagsProperty | ast.SymbolFlagsTransient)
		s.resolver.ArgumentsSymbol = sym
	}
	return s.resolver.ArgumentsSymbol
}

func (s *RefStore) moduleScopeExportFallback(
	scope *ast.Node,
	location *ast.Node,
	name string,
	meaning ast.SymbolFlags,
	skipped *ast.Symbol,
	allowCheckerExports bool,
) *ast.Symbol {
	moduleSymbol := scope.Symbol()
	if moduleSymbol == nil {
		return nil
	}
	if allowCheckerExports && s.tc != nil {
		if merged := s.tc.GetMergedSymbol(moduleSymbol); merged != nil {
			moduleSymbol = merged
		}
	}
	moduleExports := moduleSymbol.Exports()
	if moduleExports == nil {
		return nil
	}
	isExternalOrAmbientModule := ast.IsSourceFile(scope) ||
		(ast.IsModuleDeclaration(scope) && scope.Flags&ast.NodeFlagsAmbient != 0 && !ast.IsGlobalScopeAugmentation(scope))
	if isExternalOrAmbientModule {
		if defSym := moduleExports.Get(ast.InternalSymbolNameDefault); defSym != nil {
			if localSymbol := binder.GetLocalSymbolForExportDefault(defSym); localSymbol != nil && defSym.Flags()&meaning != 0 && localSymbol.Name() == name {
				if !isSameOrNonProxyOverlap(defSym, skipped) {
					return defSym
				}
			}
		}
		if moduleExport := moduleExports.Get(name); moduleExport != nil &&
			moduleExport.Flags() == ast.SymbolFlagsAlias &&
			(ast.GetDeclarationOfKind(moduleExport, ast.KindExportSpecifier) != nil ||
				ast.GetDeclarationOfKind(moduleExport, ast.KindNamespaceExport) != nil) {
			return nil
		}
	}
	if name == ast.InternalSymbolNameDefault {
		return nil
	}
	exported := moduleExports.Get(name)
	if exported == nil || exported.Flags()&(meaning&ast.SymbolFlagsModuleMember) == 0 {
		return nil
	}
	if ast.IsSourceFile(scope) && scope.AsSourceFile().CommonJSModuleIndicator != nil && exported.Flags()&ast.SymbolFlagsType == 0 {
		return nil
	}
	if isSameOrNonProxyOverlap(exported, skipped) {
		return nil
	}
	if !hasAuthoredDeclaration(exported) && symbolDeclaredOnlyInFile(exported, s.sourceFile) {
		return nil
	}
	if exported.Flags()&ast.SymbolFlagsAlias != 0 && isExportAliasOnly(exported) && symbolDeclaredOnlyInFile(exported, s.sourceFile) {
		return nil
	}
	if s.isHiddenNamespace(location, exported, meaning) {
		return nil
	}
	return exported
}

// isSameOrNonProxyOverlap reports whether candidate is the skipped symbol
// itself or shares a declaration with it for a reason other than skipped being
// candidate's own ExportValue local proxy in container.Locals.
func isSameOrNonProxyOverlap(candidate, skipped *ast.Symbol) bool {
	if candidate == skipped {
		return true
	}
	if skipped != nil {
		if exportSym := skipped.ExportSymbol(); exportSym != nil && (exportSym == candidate || sharesDeclaration(exportSym, candidate)) {
			return false
		}
	}
	return sharesDeclaration(candidate, skipped)
}

// classExpressionNameInOwnDecorator returns the class expression that binds
// result to its own name while location sits in one of that class's
// decorators. A class's decorators are evaluated in the scope holding the
// class, so the name a class expression binds for itself does not reach them,
// but TypeScript's resolver keeps that self-reference visible throughout the
// class node — decorators included.
func classExpressionNameInOwnDecorator(location *ast.Node, result *ast.Symbol) *ast.Node {
	if len(result.Declarations()) != 1 || result.Declarations()[0].Kind != ast.KindClassExpression {
		return nil
	}
	class := result.Declarations()[0]
	for node := location; node != nil; node = node.Parent {
		if node.Kind == ast.KindDecorator && node.Parent == class {
			return class
		}
	}
	return nil
}

// jsdocOnlyScope returns the scope whose symbol table binds name to symbol when
// every declaration of symbol was synthesized from a JSDoc tag. ESLint reads
// that text as a comment and declares nothing, so the binding has to be stepped
// over. It returns nil when the symbol has a declaration the file spells, and
// when no enclosing scope table claims it — leaving that symbol in place rather
// than guessing where the walk should resume.
func jsdocOnlyScope(symbol *ast.Symbol, name string, sf *ast.SourceFile) *ast.Node {
	if len(symbol.Declarations()) == 0 || hasAuthoredDeclaration(symbol) || !symbolDeclaredOnlyInFile(symbol, sf) {
		return nil
	}
	for node := symbol.Declarations()[0].Parent; node != nil; node = node.Parent {
		if locals := node.Locals(); locals != nil && (locals.Get(name) == symbol || sharesDeclaration(locals.Get(name), symbol)) {
			return node
		}
	}
	// JSDoc template parameters on classes are resolved from the class's type
	// parameter environment rather than a Locals table. A reparsed clone is
	// attached directly to the class, so leave the class before looking for an
	// authored outer declaration.
	declaration := symbol.Declarations()[0]
	if declaration.Kind == ast.KindTypeParameter && declaration.Parent != nil && ast.IsClassLike(declaration.Parent) {
		return declaration.Parent
	}
	return nil
}

// authoredImportSymbol returns the bound symbol of an authored import
// declaration introducing name. Two aliases cannot share one table slot, so
// when a JSDoc `@import` tag precedes a real import of the same name, the
// binder keeps the synthesized symbol in SourceFile.Locals and creates a
// separate symbol attached to the authored declaration node. Returning that
// authored symbol lets every RefStore consumer observe the real declaration.
func (s *RefStore) authoredImportSymbol(name string) *ast.Symbol {
	if s.authoredImports == nil {
		s.authoredImports = collectAuthoredImportBindings(s.sourceFile)
	}
	return s.authoredImports[name]
}

func (s *RefStore) hasAuthoredImportBinding(name string) bool {
	if s.authoredImports != nil {
		return s.authoredImports[name] != nil
	}
	if sf := s.sourceFile; sf != nil && sf.IsBound() && len(sf.Diagnostics()) == 0 {
		if sf.Locals.Get(name) == nil && (sf.Symbol == nil || sf.Symbol.Exports().Get(name) == nil) {
			return false
		}
	}
	return s.authoredImportSymbol(name) != nil
}

// collectAuthoredImportBindings gathers every local binding symbol introduced
// by an import declaration written in the file. The declarations reparsed from
// `@import` tags carry their own node kind, so they never enter this map.
func collectAuthoredImportBindings(sourceFile *ast.SourceFile) map[string]*ast.Symbol {
	bindings := make(map[string]*ast.Symbol)
	if sourceFile == nil || sourceFile.Statements == nil {
		return bindings
	}
	record := func(decl *ast.Node) {
		if decl == nil {
			return
		}
		name := decl.Name()
		if name == nil || name.Kind != ast.KindIdentifier {
			return
		}
		sym := decl.Symbol()
		if sym == nil {
			return
		}
		key := name.Text()
		if existing, ok := bindings[key]; ok && !isTypeOnlyImportSymbol(existing) {
			return
		}
		bindings[key] = sym
	}
	for _, statement := range sourceFile.Statements.Nodes {
		switch statement.Kind {
		case ast.KindImportEqualsDeclaration:
			record(statement)
		case ast.KindImportDeclaration:
			clause := statement.AsImportDeclaration().ImportClause
			if clause == nil {
				continue
			}
			record(clause)
			named := clause.AsImportClause().NamedBindings
			if named == nil {
				continue
			}
			switch named.Kind {
			case ast.KindNamespaceImport:
				record(named)
			case ast.KindNamedImports:
				if elements := named.AsNamedImports().Elements; elements != nil {
					for _, elem := range elements.Nodes {
						record(elem)
					}
				}
			}
		}
	}
	return bindings
}

func isTypeOnlyImportSymbol(sym *ast.Symbol) bool {
	if sym == nil || len(sym.Declarations()) == 0 {
		return false
	}
	for _, decl := range sym.Declarations() {
		if !ast.IsTypeOnlyImportDeclaration(decl) {
			return false
		}
	}
	return true
}

// bodyOnlyParameterBarrier returns the function whose body holds every
// declaration of result while location sits in that function's parameter list,
// which is the shape where the scope walk crossed a boundary the language does
// not. It returns nil when no such function encloses location.
func bodyOnlyParameterBarrier(location *ast.Node, result *ast.Symbol) *ast.Node {
	if len(result.Declarations()) == 0 {
		return nil
	}
	for node := location; node != nil; node = node.Parent {
		if node.Kind != ast.KindParameter || node.Parent == nil || !ast.IsFunctionLike(node.Parent) {
			continue
		}
		fn := node.Parent
		if body := fn.Body(); body != nil && declaredOnlyWithin(result, body) {
			return fn
		}
	}
	return nil
}

// declaredOnlyWithin reports whether every declaration of symbol lies inside
// body. A symbol that also has a declaration outside it — a parameter of the
// same name, a type parameter, a merged outer declaration — stays visible from
// the parameter list.
func declaredOnlyWithin(symbol *ast.Symbol, body *ast.Node) bool {
	var bodyFile *ast.SourceFile
	for _, decl := range symbol.Declarations() {
		if decl.Pos() < body.Pos() || decl.End() > body.End() {
			return false
		}
		if bodyFile == nil {
			bodyFile = ast.GetSourceFileOfNode(body)
		}
		if ast.GetSourceFileOfNode(decl) != bodyFile {
			return false
		}
	}
	return true
}

func anyDeclaredWithin(symbol *ast.Symbol, container *ast.Node) bool {
	var containerFile *ast.SourceFile
	for _, decl := range symbol.Declarations() {
		if decl.Pos() >= container.Pos() && decl.End() <= container.End() {
			if containerFile == nil {
				containerFile = ast.GetSourceFileOfNode(container)
			}
			if ast.GetSourceFileOfNode(decl) == containerFile {
				return true
			}
		}
	}
	return false
}

// computedPropertyMemberBarrier returns the method or accessor whose own
// bindings or implicit `arguments` were matched while location sits inside
// that member's computed property name. A computed key evaluates in the
// enclosing scope before the member exists, so none of the member's own
// declarations (body, parameters, type parameters) or implicit `arguments`
// are visible there.
func (s *RefStore) computedPropertyMemberBarrier(location *ast.Node, result *ast.Symbol) *ast.Node {
	isArguments := result == s.resolver.ArgumentsSymbol || (s.tc != nil && result == s.tc.GetArgumentsSymbol())
	hasDecls := len(result.Declarations()) > 0
	if !isArguments && !hasDecls {
		return nil
	}
	var prevChild *ast.Node
	for node := location; node != nil; node = node.Parent {
		if isArguments && ast.IsFunctionLike(node) && node.Kind != ast.KindArrowFunction &&
			prevChild != nil && prevChild != node.Name() && prevChild.Kind != ast.KindDecorator {
			// An enclosing non-arrow function inside the computed key supplies
			// its own `arguments` binding.
			return nil
		}
		if node.Kind == ast.KindComputedPropertyName && node.Parent != nil {
			member := node.Parent
			if ast.IsFunctionLike(member) && member.Name() == node {
				if isArguments {
					return member
				}
				if declaredOnlyWithin(result, member) && !anyDeclaredWithin(result, node) {
					return member
				}
			}
		}
		prevChild = node
	}
	return nil
}

// functionExpressionSelfBinding returns the symbol a named function expression
// binds for its own name. The binder keeps that symbol off the function's
// locals table, so a scope walk restarted outside the function would otherwise
// lose it.
func functionExpressionSelfBinding(fn *ast.Node, name string, meaning ast.SymbolFlags) *ast.Symbol {
	if meaning&ast.SymbolFlagsFunction == 0 || !ast.IsFunctionExpression(fn) {
		return nil
	}
	if fnName := fn.Name(); fnName != nil && fnName.Text() == name {
		return fn.Symbol()
	}
	return nil
}

// IsGlobalNameReference reports whether name at location refers to an
// environment global rather than to a declaration in this file, mirroring
// ESLint's sourceCode.isGlobalReference for the given declaration spaces.
//
// A global program scope needs its own answer: ESLint keeps that file's
// top-level declarations and the configured globals in one global-scope
// variable, so any definition of the name there — a type-only `interface` or
// `type` included — clears the global reference. Inner scopes and module
// program scopes hold separate variables, and a value reference only resolves
// to one declared in a requested space, so a type-only declaration there
// leaves it global.
func (s *RefStore) IsGlobalNameReference(location *ast.Node, name string, meaning ast.SymbolFlags) bool {
	if s == nil || location == nil || name == "" {
		return false
	}
	if location.Parent != nil && location.Parent.Kind == ast.KindExportSpecifier && !isLocalExportTarget(location) {
		return false
	}
	if !s.HasNonGlobalProgramScope() && s.hasAuthoredProgramDefinition(name) {
		return false
	}
	// When a JSDoc import and an authored import bind the same local name,
	// ts-go can retain only the synthesized declaration on the resolved symbol.
	// The source scan is the authoritative evidence that the local exists.
	if s.hasAuthoredImportBinding(name) {
		return false
	}
	resolved, _ := s.resolveName(location, name, meaning)
	// A local export specifier declares its own alias at the same identifier
	// location that references the local target. That alias is not an authored
	// lexical definition which can shadow an environment global; continue past
	// it with the same guard used by ordinary RefStore reference resolution.
	if location.Kind == ast.KindIdentifier && location.Text() == name && isLocalExportTarget(location) {
		resolved, _ = s.binderReferenceSymbol(location, meaning)
	}
	if hasAuthoredDeclaration(resolved) || (resolved != nil && resolved == s.resolver.ArgumentsSymbol) {
		return false
	}
	return meaning&ast.SymbolFlagsValue == 0 || !s.HasImplicitWrapperBinding(name)
}

func isLocalExportTarget(location *ast.Node) bool {
	if location == nil || location.Parent == nil ||
		location.Parent.Kind != ast.KindExportSpecifier || utils.IsReExportSpecifier(location.Parent) {
		return false
	}
	if propertyName := location.Parent.PropertyName(); propertyName != nil {
		return propertyName == location
	}
	return location.Parent.Name() == location
}

// hasAuthoredProgramDefinition reports whether the file spells a definition
// that typescript-eslint places in its global Program scope. Dotted namespace
// segments and block-nested namespaces are present in ts-go's file locals, but
// typescript-eslint creates no program-scope variable definition for them.
func (s *RefStore) hasAuthoredProgramDefinition(name string) bool {
	if s.sourceFile == nil {
		return false
	}
	return hasAuthoredProgramDeclaration(s.sourceFile.Locals.Get(name), s.sourceFile)
}

func hasAuthoredProgramDeclaration(symbol *ast.Symbol, sf *ast.SourceFile) bool {
	if symbol == nil {
		return false
	}
	for _, decl := range symbol.Declarations() {
		if !isAuthoredDeclarationNode(decl) {
			continue
		}
		if decl.Kind == ast.KindExportSpecifier || decl.Kind == ast.KindNamespaceExport {
			continue
		}
		if decl.Kind == ast.KindModuleDeclaration {
			if utils.IsQualifiedNamespaceSegment(decl) {
				continue
			}
			if utils.LexicalBlockOfNamespace(decl) != nil && (sf == nil || ast.GetSourceFileOfNode(decl) == sf) {
				continue
			}
		}
		return true
	}
	return false
}

// IsGlobalReference is IsGlobalNameReference using the declaration-space
// meaning implied by node's syntactic reference position.
func (s *RefStore) IsGlobalReference(node *ast.Node) bool {
	if s == nil || !scope.IsReferenceIdentifierInFile(s.sourceFile, node) {
		return false
	}
	meaning := referenceMeaning(node)
	// ESLint's global-reference check treats a namespace declaration as a
	// controllable value binding, but ordinary RefStore expression resolution
	// must not. Keeping this meaning local prevents namespace-only symbols from
	// changing every Resolve consumer's answer.
	if ast.IsExpressionNode(node) {
		meaning |= ast.SymbolFlagsNamespace
	}
	return s.IsGlobalNameReference(node, node.Text(), meaning)
}

// hasAuthoredDeclaration reports whether symbol has a declaration the file
// actually spells in syntax. A JSDoc tag such as `@typedef` or `@import` is
// reparsed into synthesized declaration nodes that join the file's symbol
// table; ESLint reads that same text as a comment and creates no scope variable
// for it, so a symbol declared only that way defines nothing. A SourceFile
// declaration is likewise synthesized for the CommonJS `exports` wrapper.
func hasAuthoredDeclaration(symbol *ast.Symbol) bool {
	if symbol == nil {
		return false
	}
	for _, decl := range symbol.Declarations() {
		if isAuthoredDeclarationNode(decl) {
			return true
		}
	}
	return false
}

func isAuthoredDeclarationNode(decl *ast.Node) bool {
	return decl != nil && decl.Kind != ast.KindSourceFile && !isJSDocSynthesized(decl)
}

// isJSDocSynthesized reports whether the parser produced node from a JSDoc
// tag. Only the root of a reparsed subtree carries the flag — the import
// specifier a `@import` tag binds is a deep clone inside a flagged clause — so
// the answer comes from the ancestor chain.
func isJSDocSynthesized(node *ast.Node) bool {
	for current := node; current != nil; current = current.Parent {
		if current.Flags&ast.NodeFlagsReparsed != 0 {
			return true
		}
	}
	return false
}

// HasNonGlobalProgramScope reports whether program-level declarations should
// be treated as living outside the global scope. Module syntax and resolved
// language defaults can both contribute; an authored global program scope
// (script, or commonjs on TypeScript-flavoured extensions) forces global
// program scope instead.
func (s *RefStore) HasNonGlobalProgramScope() bool {
	if s == nil || s.init.globalTopLevelScope {
		return false
	}
	return ast.IsExternalModule(s.sourceFile) || s.init.nonGlobalTopLevelScope
}

// binderReferenceSymbol resolves one reference without checker work. A named
// export nested in a namespace needs one extra guard: the binder exposes that
// export's own alias in the namespace's Exports table. If no local declaration
// matches the requested meaning, NameResolver can otherwise return the alias
// being declared instead of continuing to an outer lexical declaration.
func (s *RefStore) binderReferenceSymbol(node *ast.Node, meaning ast.SymbolFlags) (*ast.Symbol, bool) {
	target, skippedBarrier := s.resolveName(node, node.Text(), meaning)
	if !isOwnExportAlias(node, target) {
		return target, skippedBarrier
	}
	outer := outerExportScopeLocation(node)
	if outer == nil {
		return nil, false
	}
	target, _ = s.resolveName(outer, node.Text(), meaning)
	return target, true
}

// checkerReferenceSymbol resolves a reference the binder-only scope walk
// could not place. Most identifiers can use GetReferenceSymbol, whose
// GetSymbolAtLocation fallback understands their syntactic context.
//
// When the binder walk stepped past an in-file scoping barrier (such as a
// body-only declaration seen from a parameter initializer), the checker lookup
// replays those barriers starting from node so it can still find nearer
// cross-file merged scopes without re-selecting the rejected local symbol.
//
// Export specifiers are also different: GetSymbolAtLocation returns the export
// alias symbol rather than the local binding, and
// GetExportSpecifierLocalTargetSymbol searches all declaration spaces at
// once. The latter is also insufficient for a type-only export: a local
// value-only binding could win that broad lookup even when an outer/global
// type binding is the actual target. ResolveName applies meaning during the
// scope walk, preserving both declaration-space selection and shadowing.
func (s *RefStore) checkerReferenceSymbol(node *ast.Node, meaning ast.SymbolFlags, skippedBarrier bool) *ast.Symbol {
	if s.tc == nil {
		return nil
	}
	if node.Parent != nil && node.Parent.Kind == ast.KindExportSpecifier {
		target := s.resolveCheckerName(node, node.Text(), meaning)
		if !isOwnExportAlias(node, target) {
			return target
		}
		outer := outerExportScopeLocation(node)
		if outer == nil {
			return nil
		}
		return s.resolveCheckerName(outer, node.Text(), meaning)
	}
	if skippedBarrier {
		if node.Flags&ast.NodeFlagsInWithStatement != 0 {
			return nil
		}
		return s.resolveCheckerName(node, node.Text(), meaning)
	}
	return utils.GetReferenceSymbol(node, s.tc)
}

// resolveCheckerName resolves name through the TypeChecker starting at
// location (or directly against the global table when location is nil),
// stepping over the same in-file barriers as resolveName.
func (s *RefStore) resolveCheckerName(location *ast.Node, name string, meaning ast.SymbolFlags) *ast.Symbol {
	for {
		result := s.tc.ResolveName(name, location, meaning, false /*excludeGlobals*/)
		if result == nil {
			return nil
		}
		replacement, next, skipped := s.stepPastBarrier(location, name, meaning, result, true /*allowCheckerExports*/)
		if !skipped {
			return result
		}
		if replacement != nil {
			return replacement
		}
		if location == nil || next == location {
			return nil
		}
		location = next
	}
}

// isOwnExportAlias identifies the alias symbol declared by node's own export
// specifier. It is a declaration result, not the local target that the
// specifier references.
func isOwnExportAlias(node *ast.Node, symbol *ast.Symbol) bool {
	if node == nil || node.Parent == nil || node.Parent.Kind != ast.KindExportSpecifier || symbol == nil {
		return false
	}
	for _, declaration := range symbol.Declarations() {
		if declaration == node.Parent {
			return true
		}
	}
	return false
}

// outerExportScopeLocation returns the first location outside the namespace
// containing a local export specifier. Top-level module exports have no outer
// lexical scope to retry.
func outerExportScopeLocation(node *ast.Node) *ast.Node {
	for current := node.Parent; current != nil; current = current.Parent {
		if current.Kind == ast.KindModuleDeclaration {
			return current.Parent
		}
		if current.Kind == ast.KindSourceFile {
			return nil
		}
	}
	return nil
}

// collectCandidates walks the file once and buckets by name every identifier
// that occupies a reference position.
func (s *RefStore) collectCandidates() {
	s.candidates = make(map[string][]*ast.Node)
	s.refs = make(map[*ast.Symbol][]*ast.Node)
	var visit func(n *ast.Node) bool
	visit = func(n *ast.Node) bool {
		if scope.IsReferenceIdentifierInFile(s.sourceFile, n) {
			text := n.AsIdentifier().Text
			s.candidates[text] = append(s.candidates[text], n)
		}
		n.ForEachChild(visit)
		return false
	}
	s.sourceFile.AsNode().ForEachChild(visit)
}

// referenceMeaning mirrors the meaning the checker's
// getSymbolOfNameOrPropertyAccessExpression would resolve this identifier
// with. SymbolFlagsAlias is always included: the plain binder lookup cannot
// resolve alias targets, so import aliases must match on the alias symbol
// itself (which is also what the reference consumers track).
func referenceMeaning(n *ast.Node) ast.SymbolFlags {
	return referenceMeaningForSemanticMeaning(n, scope.TypeScriptReferenceMeaning(n))
}

func referenceMeaningForSemanticMeaning(n *ast.Node, meaning ast.SemanticMeaning) ast.SymbolFlags {
	if n.Parent != nil && n.Parent.Kind == ast.KindTypePredicate {
		// `x is T` — the x names a parameter.
		return ast.SymbolFlagsFunctionScopedVariable
	}
	return symbolFlagsForSemanticMeaning(meaning) | ast.SymbolFlagsAlias
}

func symbolFlagsForSemanticMeaning(meaning ast.SemanticMeaning) ast.SymbolFlags {
	var flags ast.SymbolFlags
	if meaning&ast.SemanticMeaningValue != 0 {
		flags |= ast.SymbolFlagsValue
	}
	if meaning&ast.SemanticMeaningType != 0 {
		flags |= ast.SymbolFlagsType
	}
	if meaning&ast.SemanticMeaningNamespace != 0 {
		flags |= ast.SymbolFlagsNamespace
	}
	return flags
}

func typeOrNamespaceSymbolFlags(meaning ast.SemanticMeaning) ast.SymbolFlags {
	return symbolFlagsForSemanticMeaning(meaning & (ast.SemanticMeaningType | ast.SemanticMeaningNamespace))
}
