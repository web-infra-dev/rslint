package rule

import (
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
)

// CommentStoreBackend provides the canonical, source-ordered comment list for
// one linted source file. Implementations are expected to populate lazily.
type CommentStoreBackend interface {
	All() []*ast.CommentRange
}

// CommentStore is a nil-safe handle to a file's comment list. A nil
// *CommentStore (such as on a manually assembled RuleContext) reports nil from
// All while still satisfying `ctx.Comments == nil` for explicit fallbacks.
type CommentStore struct {
	backend CommentStoreBackend
}

// WrapCommentStore wraps backend in a *CommentStore handle. A nil backend
// returns a nil *CommentStore.
func WrapCommentStore(backend CommentStoreBackend) *CommentStore {
	if backend == nil {
		return nil
	}
	return &CommentStore{backend: backend}
}

// All returns every real line or block comment in the source file, ordered by
// source position and deduplicated. Returns nil on a nil *CommentStore.
func (s *CommentStore) All() []*ast.CommentRange {
	if s == nil || s.backend == nil {
		return nil
	}
	return s.backend.All()
}

// InRange returns a read-only view of the comments overlapping the half-open
// source span [start, end), matching utils.CommentsInSpan in O(log C) time.
// Returns nil without materializing the backend comment list when s is nil or
// start >= end.
func (s *CommentStore) InRange(start, end int) []*ast.CommentRange {
	if s == nil || s.backend == nil || start >= end {
		return nil
	}
	comments := s.backend.All()
	if len(comments) == 0 {
		return nil
	}
	first := firstCommentOverlappingSpan(comments, start)
	if first == len(comments) || comments[first].Pos() >= end {
		return nil
	}
	last := first + sort.Search(len(comments)-first, func(i int) bool {
		return comments[first+i].Pos() >= end
	})
	return comments[first:last:last]
}

// HasInRange reports whether any comment overlaps the half-open source span
// [start, end), matching utils.HasCommentInSpan in O(log C) time. Returns
// false without materializing the backend comment list when s is nil or
// start >= end.
func (s *CommentStore) HasInRange(start, end int) bool {
	if s == nil || s.backend == nil || start >= end {
		return false
	}
	comments := s.backend.All()
	if len(comments) == 0 {
		return false
	}
	first := firstCommentOverlappingSpan(comments, start)
	return first < len(comments) && comments[first].Pos() < end
}

func firstCommentOverlappingSpan(comments []*ast.CommentRange, start int) int {
	first := sort.Search(len(comments), func(i int) bool { return comments[i].Pos() >= start })
	if first > 0 && comments[first-1].End() > start {
		return first - 1
	}
	return first
}

// DisableManagerBackend tracks inline disable/enable directives for one source
// file.
type DisableManagerBackend interface {
	IsRuleDisabled(ruleName string, pos int) bool
}

// DisableManager is a nil-safe handle to a file's inline disable directives. A
// nil *DisableManager reports false from IsRuleDisabled while still satisfying
// `ctx.DisableManager == nil`.
type DisableManager struct {
	backend DisableManagerBackend
}

// WrapDisableManager wraps backend in a *DisableManager handle. A nil backend
// returns a nil *DisableManager.
func WrapDisableManager(backend DisableManagerBackend) *DisableManager {
	if backend == nil {
		return nil
	}
	return &DisableManager{backend: backend}
}

// IsRuleDisabled reports whether ruleName is disabled at pos. Returns false on
// a nil *DisableManager.
func (dm *DisableManager) IsRuleDisabled(ruleName string, pos int) bool {
	if dm == nil || dm.backend == nil {
		return false
	}
	return dm.backend.IsRuleDisabled(ruleName, pos)
}

// SourceBOMBackend lazily answers whether a source file's text began with a
// byte order mark.
type SourceBOMBackend interface {
	Observed() bool
	Value() bool
}

// SourceBOM is a nil-safe handle to a file's lazy byte-order-mark answer.
// Rules should read this through [RuleContext.HasBOM].
type SourceBOM struct {
	backend SourceBOMBackend
}

// WrapSourceBOM wraps backend in a *SourceBOM handle. A nil backend returns a
// nil *SourceBOM.
func WrapSourceBOM(backend SourceBOMBackend) *SourceBOM {
	if backend == nil {
		return nil
	}
	return &SourceBOM{backend: backend}
}

// Observed reports whether Value has been evaluated. Returns false on a nil
// *SourceBOM.
func (s *SourceBOM) Observed() bool {
	if s == nil || s.backend == nil {
		return false
	}
	return s.backend.Observed()
}

// Value reports whether the file's source text began with a byte order mark.
// Returns false on a nil *SourceBOM.
func (s *SourceBOM) Value() bool {
	if s == nil || s.backend == nil {
		return false
	}
	return s.backend.Value()
}

// RefStoreBackend provides the per-file identifier-reference index for one
// linted source file. Implementations are expected to resolve lazily using raw
// binder symbols, with optional checker fallback where documented.
type RefStoreBackend interface {
	References(sym *ast.Symbol) []*ast.Node
	Resolve(node *ast.Node) *ast.Symbol
	ResolveTypeOrNamespace(node *ast.Node) *ast.Symbol
	ResolveInFile(node *ast.Node) *ast.Symbol
	ResolveInFileWithMeaning(node *ast.Node, meaning ast.SymbolFlags) *ast.Symbol
	ResolveNameInFile(location *ast.Node, name string) *ast.Symbol
	ResolveNameInFileWithMeaning(location *ast.Node, name string, meaning ast.SymbolFlags) *ast.Symbol
	HasImplicitWrapperBinding(name string) bool
	IsDefinedInFile(node *ast.Node) bool
	IsNameDefinedInFile(location *ast.Node, name string) bool
	IsNameDefinedInFileWithMeaning(location *ast.Node, name string, meaning ast.SymbolFlags) bool
	IsGlobalNameReference(location *ast.Node, name string, meaning ast.SymbolFlags) bool
	IsGlobalReference(node *ast.Node) bool
	HasNonGlobalProgramScope() bool
}

// RefStore is a nil-safe handle to a file's identifier-reference index. A nil
// *RefStore (such as on a manually assembled RuleContext) returns zero values
// from every method without panicking while still satisfying `ctx.Refs == nil`
// for rules with explicit fallbacks.
type RefStore struct {
	backend RefStoreBackend
}

// WrapRefStore wraps backend in a *RefStore handle. A nil backend returns a nil
// *RefStore.
func WrapRefStore(backend RefStoreBackend) *RefStore {
	if backend == nil {
		return nil
	}
	return &RefStore{backend: backend}
}

func (s *RefStore) References(sym *ast.Symbol) []*ast.Node {
	if s == nil || s.backend == nil {
		return nil
	}
	return s.backend.References(sym)
}

func (s *RefStore) Resolve(node *ast.Node) *ast.Symbol {
	if s == nil || s.backend == nil {
		return nil
	}
	return s.backend.Resolve(node)
}

func (s *RefStore) ResolveTypeOrNamespace(node *ast.Node) *ast.Symbol {
	if s == nil || s.backend == nil {
		return nil
	}
	return s.backend.ResolveTypeOrNamespace(node)
}

func (s *RefStore) ResolveInFile(node *ast.Node) *ast.Symbol {
	if s == nil || s.backend == nil {
		return nil
	}
	return s.backend.ResolveInFile(node)
}

func (s *RefStore) ResolveInFileWithMeaning(node *ast.Node, meaning ast.SymbolFlags) *ast.Symbol {
	if s == nil || s.backend == nil {
		return nil
	}
	return s.backend.ResolveInFileWithMeaning(node, meaning)
}

func (s *RefStore) ResolveNameInFile(location *ast.Node, name string) *ast.Symbol {
	if s == nil || s.backend == nil {
		return nil
	}
	return s.backend.ResolveNameInFile(location, name)
}

func (s *RefStore) ResolveNameInFileWithMeaning(location *ast.Node, name string, meaning ast.SymbolFlags) *ast.Symbol {
	if s == nil || s.backend == nil {
		return nil
	}
	return s.backend.ResolveNameInFileWithMeaning(location, name, meaning)
}

func (s *RefStore) HasImplicitWrapperBinding(name string) bool {
	if s == nil || s.backend == nil {
		return false
	}
	return s.backend.HasImplicitWrapperBinding(name)
}

func (s *RefStore) IsDefinedInFile(node *ast.Node) bool {
	if s == nil || s.backend == nil {
		return false
	}
	return s.backend.IsDefinedInFile(node)
}

func (s *RefStore) IsNameDefinedInFile(location *ast.Node, name string) bool {
	if s == nil || s.backend == nil {
		return false
	}
	return s.backend.IsNameDefinedInFile(location, name)
}

func (s *RefStore) IsNameDefinedInFileWithMeaning(location *ast.Node, name string, meaning ast.SymbolFlags) bool {
	if s == nil || s.backend == nil {
		return false
	}
	return s.backend.IsNameDefinedInFileWithMeaning(location, name, meaning)
}

func (s *RefStore) IsGlobalNameReference(location *ast.Node, name string, meaning ast.SymbolFlags) bool {
	if s == nil || s.backend == nil {
		return false
	}
	return s.backend.IsGlobalNameReference(location, name, meaning)
}

func (s *RefStore) IsGlobalReference(node *ast.Node) bool {
	if s == nil || s.backend == nil {
		return false
	}
	return s.backend.IsGlobalReference(node)
}

func (s *RefStore) HasNonGlobalProgramScope() bool {
	if s == nil || s.backend == nil {
		return false
	}
	return s.backend.HasNonGlobalProgramScope()
}

// FileState bundles the per-file rule-package handles and lazy view storage
// into one embeddable struct so the linter allocates all per-file runtime state
// in a single heap object.
type FileState struct {
	Comments       CommentStore
	DisableManager DisableManager
	Refs           RefStore
	BOM            SourceBOM
	FileCache      FileCache
	globals        globalsData
	exported       exportedData
}

// Init wires backends and immutable per-file inputs into s and returns the
// Globals and Exported views backed by s. Callers must call Init at most once
// before any handle or view is accessed.
func (s *FileState) Init(
	comments CommentStoreBackend,
	disableManager DisableManagerBackend,
	refs RefStoreBackend,
	bom SourceBOMBackend,
	cwd string,
	environment *RuleEnvironment,
	options *OptionCache,
	languageOptions LanguageOptions,
	globalsInit GlobalsInit,
	configGlobals map[string]GlobalAccess,
	inlineGlobals InlineGlobalsLoader,
	inlineExported InlineExportedLoader,
) (Globals, Exported) {
	s.Comments.backend = comments
	s.DisableManager.backend = disableManager
	s.Refs.backend = refs
	s.BOM.backend = bom
	s.FileCache.processCurrentDirectory = cwd
	s.FileCache.environment = environment
	s.FileCache.Options = options

	s.globals.languageOptions = languageOptions
	s.globals.init = globalsInit
	s.globals.configOverrides = configGlobals
	s.globals.hasInlineLoader = inlineGlobals != nil
	s.globals.inlineLoader = inlineGlobals

	var exported Exported
	if inlineExported != nil {
		s.exported.hasInlineLoader = true
		s.exported.inlineLoader = inlineExported
		exported = Exported{data: &s.exported}
	}
	return Globals{data: &s.globals}, exported
}
