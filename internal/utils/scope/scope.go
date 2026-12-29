// Package scope reconstructs ESLint's lexical scope model on top of the tsgo
// AST. rslint has no eslint-scope equivalent, so rules that need to reason
// about "which declaration does this name belong to" share the scope tree
// built here instead of each re-deriving one.
//
// The model deliberately mirrors eslint-scope / typescript-eslint's
// scope-manager rather than tsgo's binder: block scopes, catch scopes,
// function-expression-name scopes, class scopes, class static blocks, and
// class field initializers are all materialized, and `var` hoisting targets
// the nearest function/module/global scope. Concepts rslint does not expose
// (for example `parserOptions.globalReturn`) remain unmodeled.
package scope

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// DefKind classifies what syntactic construct introduced a binding. It maps to
// eslint-scope's `Definition#type` closely enough for rules to branch on it.
type DefKind int

const (
	DefVariable       DefKind = iota // var/let/const binding, binding element
	DefParameter                     // function parameter
	DefFunctionName                  // FunctionDeclaration name (outer scope)
	DefFnExprName                    // FunctionExpression name (inner scope only)
	DefClassName                     // ClassDeclaration name (outer scope)
	DefClassInnerName                // Class name visible inside class scope
	DefImport                        // Import specifier / default / namespace
	DefCatch                         // Catch parameter
	DefType                          // Interface, type alias
	DefEnumName                      // Enum declaration
	DefEnumMember                    // Member of an enum declaration
	DefNamespaceName                 // Module/namespace declaration
	DefTypeParameter                 // Generic type parameter
)

// DeclaresValue reports whether the binding exists in value space — whether an
// expression can read it. Mirrors eslint-scope's `Definition#isVariableDefinition`.
func (k DefKind) DeclaresValue() bool {
	switch k {
	case DefType, DefTypeParameter:
		return false
	}
	return true
}

// DeclaresType reports whether the binding exists in type space — whether a
// type annotation can name it. Mirrors eslint-scope's
// `Definition#isTypeDefinition`.
func (k DefKind) DeclaresType() bool {
	switch k {
	case DefClassName, DefClassInnerName, DefImport, DefType,
		DefEnumName, DefEnumMember, DefNamespaceName, DefTypeParameter:
		return true
	}
	return false
}

// Variable is a single declaration site. eslint-scope merges every declaration
// of a name within one scope into a single `Variable` carrying several `defs`;
// here each declaration is its own Variable and the merged view is
// [Scope.Declarations], which returns them in declaration order.
type Variable struct {
	Name    string
	ID      *ast.Node // identifier node of this declaration
	DefNode *ast.Node // declaration node (VariableDeclaration, FunctionDeclaration, ...)
	Parent  *ast.Node // parent of DefNode (for parsed import detection, parameter typing, etc.)
	Kind    DefKind

	IsValueBinding   bool // runtime value vs. type-only
	IsTypeOnlyImport bool // ImportSpecifier with `type` modifier
	DeclareModifier  bool // declaration is in an ambient context (`declare` / .d.ts)
	// Anonymous marks a binding declared without an identifier — a
	// string-literal enum member (`enum E { "A" = 1 }`). eslint-scope gives
	// those a variable with an empty `identifiers` list, so they take part in
	// name resolution but rules never report at their declaration site.
	Anonymous bool

	Scope *Scope
}

// Kind identifies what construct a scope belongs to.
type Kind int

const (
	KindGlobal                Kind = iota
	KindFunction                   // function-like bodies & their parameters
	KindFunctionType               // TS function/constructor types and call/construct/method signatures
	KindFunctionExprName           // FunctionExpression's name binding
	KindBlock                      // { ... } / for-init / switch case / enum body
	KindCatch                      // catch clause
	KindClass                      // class body: type parameters & inner class name
	KindModule                     // TS namespace
	KindType                       // TS type alias / interface: type parameters
	KindClassStaticBlock           // `static { ... }`
	KindClassFieldInitializer      // the initializer expression of a class field
	KindWith                       // the body environment of a with statement
)

const (
	smallScopeMapThreshold = 8
	// scopeNoBody marks a KindFunction scope whose AST node has no body
	// (overload / ambient signature), distinct from 0 (not precomputed).
	scopeNoBody int32 = -1
)

// Scope is one node of the scope tree.
type Scope struct {
	Kind         Kind
	Block        *ast.Node
	Parent       *Scope
	lookupParent *Scope

	// Vars lists every declaration in this scope in declaration order.
	Vars []*Variable
	// byName groups Vars by binding name, preserving declaration order.
	// Populated only when a scope exceeds smallScopeMapThreshold declarations
	// or contains duplicate binding names; smaller unique-name scopes resolve
	// directly over Vars without allocating a map.
	byName map[string][]*Variable
	// References holds the identifier references that appear directly in this
	// scope. Populated only when [Options.CollectReferences] is set.
	References []*Reference

	// GlobalAugmentation is true inside a `declare global { ... }` chain.
	GlobalAugmentation bool
	// hasLookupParent reports whether lookupParent was computed by [Build].
	hasLookupParent bool

	varCount uint32
	refCount uint32
	// bodyPos caches Block.Body().Pos()+1 for KindFunction scopes built by
	// [Build] (or scopeNoBody when bodyless), avoiding per-reference Body()
	// dispatch in bindsAt. Fits in existing struct tail padding.
	bodyPos int32
}

// Add records a declaration in this scope.
func (s *Scope) Add(v *Variable) {
	v.Scope = s
	s.Vars = append(s.Vars, v)
	if s.byName != nil {
		s.byName[v.Name] = append(s.byName[v.Name], v)
		return
	}
	if len(s.Vars) > smallScopeMapThreshold {
		s.buildByName()
		return
	}
	for _, existing := range s.Vars[:len(s.Vars)-1] {
		if existing.Name == v.Name {
			s.buildByName()
			return
		}
	}
}

func (s *Scope) buildByName() {
	byName := make(map[string][]*Variable, len(s.Vars))
	for i, v := range s.Vars {
		if existing := byName[v.Name]; len(existing) == 0 {
			byName[v.Name] = s.Vars[i : i+1 : i+1]
		} else {
			byName[v.Name] = append(existing, v)
		}
	}
	s.byName = byName
}

// Declarations returns every declaration of `name` in this scope, in
// declaration order — eslint-scope's `Variable#defs` for that name. Treat the
// returned slice as read-only.
func (s *Scope) Declarations(name string) []*Variable {
	if s == nil || len(s.Vars) == 0 {
		return nil
	}
	if s.byName != nil {
		return s.byName[name]
	}
	for i, v := range s.Vars {
		if v.Name == name {
			return s.Vars[i : i+1 : i+1]
		}
	}
	return nil
}

// VariableScope returns the nearest ancestor (or self) that acts as a `var`
// hoist target — eslint-scope's `Scope#variableScope`, which also models an
// execution context. Class static blocks and class field initializers are
// variable scopes, matching eslint-scope's `class-static-block` and
// `class-field-initializer` scope types.
func (s *Scope) VariableScope() *Scope {
	for current := s; current != nil; current = current.Parent {
		switch current.Kind {
		case KindFunction, KindFunctionType, KindModule, KindGlobal, KindClassStaticBlock, KindClassFieldInitializer:
			return current
		}
	}
	return nil
}

// Reference is one identifier that reads or writes a binding. Declaration
// identifiers are not references — eslint-scope models them as references with
// `init: true`, and every consumer of that flag skips them.
type Reference struct {
	// Identifier is the referencing identifier node.
	Identifier *ast.Node
	// From is the scope the reference is evaluated in.
	From *Scope
	// Declarations holds every declaration of the resolved binding, in
	// declaration order; nil when the name resolves to nothing in this file.
	Declarations []*Variable

	// isValueReference is true when the identifier can name a value — every
	// expression position, plus `typeof X` and `export { x }`.
	isValueReference bool
	// isTypeReference is true when the identifier can name a type — every type
	// position, plus `export { x }`, which exports whichever space `x` lives in.
	isTypeReference bool
	// implicitBinding is true when this reference bound to a runtime function's
	// implicit `arguments` object rather than an explicit declaration or outer
	// global.
	implicitBinding bool
}

// Resolved returns the first declaration of the binding this reference
// resolves to — eslint-scope's `reference.resolved.defs[0]` — or nil when the
// reference is unresolved.
func (r *Reference) Resolved() *Variable {
	if len(r.Declarations) == 0 {
		return nil
	}
	return r.Declarations[0]
}

// ResolvedIdentifier returns the first declaration identifier of the binding
// this reference resolves to — eslint-scope's
// reference.resolved.identifiers[0]. A binding may have definitions without
// identifiers (for example a string-literal enum member), so this can differ
// from [Reference.Resolved] and can be nil even when Resolved is not.
func (r *Reference) ResolvedIdentifier() *ast.Node {
	if r == nil {
		return nil
	}
	for _, declaration := range r.Declarations {
		if declaration != nil && !declaration.Anonymous && declaration.ID != nil &&
			declaration.ID.Kind == ast.KindIdentifier {
			return declaration.ID
		}
	}
	return nil
}

// IsValueReference reports whether the identifier can resolve in value space.
// Value and type references are independent: a reference may be both.
func (r *Reference) IsValueReference() bool {
	return r != nil && r.isValueReference
}

// IsTypeReference reports whether the identifier can resolve in type space.
// Value and type references are independent: a reference may be both.
func (r *Reference) IsTypeReference() bool {
	return r != nil && r.isTypeReference
}

// IsImplicitBinding reports whether the reference bound to a non-arrow
// function's implicit `arguments` object. Such references have nil
// Declarations because no AST node declares `arguments`, but they do not
// escape to outer variables or globals.
func (r *Reference) IsImplicitBinding() bool {
	return r != nil && r.implicitBinding
}

// Options selects optional analysis passes.
type Options struct {
	// CollectReferences populates [Scope.References] and [Manager.References].
	// Rules that only inspect declarations leave it off so the extra
	// identifier walk and resolution pass are skipped.
	CollectReferences bool
	// ReferenceNames limits collected references to these exact binding names.
	// A nil map collects every name. Scope construction and declaration
	// collection remain complete, so filtering cannot change how retained
	// references resolve.
	ReferenceNames map[string]struct{}
	// IncludeJSDoc retains TypeScript-Go's reparsed JSDoc declarations,
	// annotations, and cast wrappers in JavaScript files instead of pruning
	// them to match ESTree. Leave false for ESLint-compatible rule analysis;
	// set true when inspecting whether a JavaScript binding is still referenced
	// by TypeScript's JSDoc checker (`checkJs`).
	IncludeJSDoc bool
}

// Manager owns a built scope tree.
type Manager struct {
	SourceFile *ast.SourceFile
	// Global is the file's outermost scope. rslint collapses ESLint's module
	// scope into it.
	Global *Scope
	// Scopes lists every scope in creation order, which is a pre-order walk of
	// the scope tree.
	Scopes []*Scope
	// References lists every reference in the file, in the order the builder
	// discovered them. Populated only when [Options.CollectReferences] is set.
	References []*Reference
	// PatternTargets maps identifiers in assignment-pattern assertion types to
	// the assertion. scope-manager treats these as writes to the pattern,
	// including its default assignments. Allocated only for that syntax.
	PatternTargets map[*ast.Node]*ast.Node
	// byBlock is the lazy index used by Acquire.
	byBlock map[*ast.Node]*Scope
}

// Build analyzes `sf` and returns its scope tree.
func Build(sf *ast.SourceFile, opts Options) *Manager {
	m := &Manager{SourceFile: sf}
	b := &builder{
		manager:           m,
		collectReferences: opts.CollectReferences,
		isJSFile:          sf != nil && ast.IsInJSFile(sf.AsNode()),
		pruneJSDoc:        !opts.IncludeJSDoc,
		mayHaveVar:        utils.SourceFileMayHaveIdentifier(sf, "var"),
		referenceNames:    opts.ReferenceNames,
	}
	m.Global = b.buildProgram(sf)
	if opts.CollectReferences {
		m.resolveReferences()
	}
	return m
}

// resolveReferences links each reference to the innermost enclosing scope that
// declares its name in a way the reference can bind to, and populates each
// scope's References slice from one contiguous backing slab.
func (m *Manager) resolveReferences() {
	if len(m.References) == 0 {
		return
	}
	slab := make([]*Reference, len(m.References))
	offset := 0
	for _, s := range m.Scopes {
		if n := int(s.refCount); n > 0 {
			s.References = slab[offset : offset : offset+n]
			offset += n
		}
	}
	for _, ref := range m.References {
		ref.From.References = append(ref.From.References, ref)
		ref.Declarations, ref.implicitBinding = m.resolveName(
			ref.From,
			ref.Identifier.Pos(),
			ref.Identifier.AsIdentifier().Text,
			ref.isValueReference,
			ref.isTypeReference,
		)
	}
}

// ResolveValueAt resolves a synthetic value-space lookup of `name` evaluated
// at `node` (for example an implicit JSX factory reference), applying the same
// lexical scoping, parameter-default, and implicit `arguments` rules as real
// identifier references.
func (m *Manager) ResolveValueAt(node *ast.Node, name string) []*Variable {
	if m == nil || node == nil || name == "" {
		return nil
	}
	return m.ResolveValueFromScope(m.EvaluationScope(node), node.Pos(), name)
}

// ResolveValueFromScope resolves a synthetic value-space lookup of `name` at
// source position `pos` starting from lexical scope `start`, applying the same
// function-header visibility and implicit `arguments` rules as real references.
func (m *Manager) ResolveValueFromScope(start *Scope, pos int, name string) []*Variable {
	return m.ResolveFromScope(start, pos, name, ReferenceValue)
}

// ResolveFromScope resolves a synthetic lookup of `name` in `space` at source
// position `pos` starting from lexical scope `start`, applying the same
// function-header visibility and implicit `arguments` rules as real references.
func (m *Manager) ResolveFromScope(start *Scope, pos int, name string, space ReferenceSpace) []*Variable {
	if m == nil || start == nil || name == "" {
		return nil
	}
	decls, _ := m.resolveName(start, pos, name, space.IncludesValue(), space.IncludesType())
	return decls
}

func (s *Scope) nextLookupScope() *Scope {
	if s.hasLookupParent {
		return s.lookupParent
	}
	return s.Parent
}

func (m *Manager) resolveName(start *Scope, pos int, name string, isValue, isType bool) ([]*Variable, bool) {
	current := start
	if current != nil && current.hasLookupParent && len(current.Vars) == 0 && !current.hasImplicitArguments() {
		current = current.lookupParent
	}
	for ; current != nil; current = current.nextLookupScope() {
		if declarations := current.Declarations(name); len(declarations) > 0 && current.bindsAt(pos, isValue, isType, declarations) {
			return declarations, false
		}
		if isValue && name == "arguments" && current.hasImplicitArguments() {
			return nil, true
		}
	}
	return nil, false
}

// hasImplicitArguments reports whether `s` is an ordinary (non-arrow) runtime
// function that provides its own `arguments` binding. Arrow functions,
// bodyless signatures, class field initializers, and static blocks inherit
// `arguments` lexically instead.
func (s *Scope) hasImplicitArguments() bool {
	if s.Kind != KindFunction || s.Block == nil || s.Block.Kind == ast.KindArrowFunction {
		return false
	}
	if s.bodyPos != 0 {
		return s.bodyPos > 0
	}
	return s.Block.Body() != nil
}

// bindsAt reports whether `declarations` — every declaration of a name in this
// scope — can resolve a reference at `pos`. When it can't, resolution carries
// on to the enclosing scope, as eslint-scope's `delegateToUpperScope` does.
//
// In a function header (parameter defaults, annotations, or return types before
// the body starts), declarations inside the function body are not yet visible
// (`function f(a = x) { const x = 2; }` reads outer `x`). Both visibility at
// `pos` and value/type space compatibility must hold for the same declaration.
func (s *Scope) bindsAt(pos int, isValue, isType bool, declarations []*Variable) bool {
	bodyPos := -1
	if s.Kind == KindFunction {
		if s.bodyPos > 0 {
			if bp := int(s.bodyPos - 1); pos < bp {
				bodyPos = bp
			}
		} else if s.bodyPos == 0 && s.Block != nil {
			if body := s.Block.Body(); body != nil && pos < body.Pos() {
				bodyPos = body.Pos()
			}
		}
	}
	for _, declaration := range declarations {
		if bodyPos >= 0 && (declaration.ID == nil || declaration.ID.Pos() >= bodyPos) {
			continue
		}
		if (isValue && declaration.Kind.DeclaresValue()) ||
			(isType && declaration.Kind.DeclaresType()) {
			return true
		}
	}
	return false
}
