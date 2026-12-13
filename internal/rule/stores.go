package rule

import "github.com/microsoft/TypeScript/tsc/shim/ast"

// CommentStore provides the canonical, source-ordered comment list for one
// linted source file. Implementations are expected to populate lazily.
type CommentStore interface {
	All() []*ast.CommentRange
}

// DisableManager tracks inline disable/enable directives for one source file.
type DisableManager interface {
	IsRuleDisabled(ruleName string, pos int) bool
}

// SourceBOM lazily answers whether a source file's text began with a byte order
// mark. Rules should read this through [RuleContext.HasBOM].
type SourceBOM interface {
	Value() bool
}

// RefStore provides the per-file identifier-reference index for one linted
// source file. Implementations are expected to resolve lazily using raw binder
// symbols, with optional checker fallback where documented.
type RefStore interface {
	References(sym *ast.Symbol) []*ast.Node
	Resolve(node *ast.Node) *ast.Symbol
	ResolveTypeOrNamespace(node *ast.Node) *ast.Symbol
	ResolveInFile(node *ast.Node) *ast.Symbol
	ResolveInFileWithMeaning(node *ast.Node, meaning ast.SymbolFlags) *ast.Symbol
	ResolveNameInFile(location *ast.Node, name string) *ast.Symbol
	HasImplicitWrapperBinding(name string) bool
	IsDefinedInFile(node *ast.Node) bool
	IsNameDefinedInFile(location *ast.Node, name string) bool
	IsNameDefinedInFileWithMeaning(location *ast.Node, name string, meaning ast.SymbolFlags) bool
	IsGlobalNameReference(location *ast.Node, name string, meaning ast.SymbolFlags) bool
	IsGlobalReference(node *ast.Node) bool
	HasNonGlobalProgramScope() bool
}
