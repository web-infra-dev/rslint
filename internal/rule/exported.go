package rule

import (
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
)

// InlineExported describes one name declared by `/* exported */` comments.
// NameRanges contains one exact name range per comment that lists the name, in
// source order. Repeating a name within one comment still contributes only its
// first range, matching ESLint's comment metadata.
type InlineExported struct {
	Name       string
	NameRanges []core.TextRange
}

// Exported is the file's complete `/* exported */` view: the names an inline
// directive marks as intentionally global, plus the declaration metadata behind
// them. Its zero value declares no names.
//
// The directive is ESLint's script-only escape hatch for code that shares
// globals across separately loaded files: a name listed here is declared in one
// file and consumed by another, so the rules that would otherwise call it
// unused, or call declaring it a global-scope pollution, leave it alone.
//
// ESLint applies it by looking each name up in the global scope and setting
// `eslintUsed` and `eslintExported` on the variable it finds, which silently
// drops names bound anywhere else — a module's top-level bindings live in the
// module scope, so the directive does nothing there. rslint has no such
// per-variable flag, so this view answers for the raw name alone. A rule
// holding a binding's raw binder symbol should ask
// [RuleContext.IsExportedGlobalBinding], which performs that lookup; Has is for
// rules that have no binding to resolve, such as no-implicit-globals'
// assignment to a read-only global.
type Exported struct {
	data *exportedData
}

// InlineExportedLoader lazily parses inline `/* exported */` comments for one
// file. It is invoked at most once per [Exported] view when a caller queries
// Has or Declarations.
type InlineExportedLoader interface {
	LoadInlineExported() (map[string]bool, []InlineExported)
}

// exportedData is initialized once per file and shared by its rule contexts.
type exportedData struct {
	names           map[string]bool
	declarations    []InlineExported
	hasInlineLoader bool
	inlineOnce      sync.Once
	inlineLoader    InlineExportedLoader
}

func (d *exportedData) ensureInline() {
	if !d.hasInlineLoader {
		return
	}
	d.inlineOnce.Do(func() {
		if d.inlineLoader != nil {
			d.names, d.declarations = d.inlineLoader.LoadInlineExported()
			d.inlineLoader = nil
		}
	})
}

// NewExported constructs the per-file exported view. The map and slice are
// treated as read-only and may be shared with the comment store that produced
// them.
func NewExported(names map[string]bool, declarations []InlineExported) Exported {
	if names == nil && declarations == nil {
		return Exported{}
	}
	return Exported{data: &exportedData{names: names, declarations: declarations}}
}

// NewLazyExported constructs a per-file exported view whose inline
// `/* exported */` comments are parsed lazily on the first Has or Declarations
// query. A nil loader returns the empty zero-value Exported view.
func NewLazyExported(inlineLoader InlineExportedLoader) Exported {
	if inlineLoader == nil {
		return Exported{}
	}
	return Exported{data: &exportedData{
		hasInlineLoader: true,
		inlineLoader:    inlineLoader,
	}}
}

// Has reports whether an `/* exported */` comment in this file lists name.
func (e Exported) Has(name string) bool {
	if e.data == nil {
		return false
	}
	e.data.ensureInline()
	return e.data.names[name]
}

// Declarations returns every parsed inline exported declaration in source
// order, including repeated names and their source ranges. Treat it as
// read-only.
func (e Exported) Declarations() []InlineExported {
	if e.data == nil {
		return nil
	}
	e.data.ensureInline()
	return e.data.declarations
}

// IsExportedGlobalBinding reports whether an `/* exported */` comment in this
// file lists name and symbol is bound in the file's global scope. Together
// those are the lookup ESLint performs before marking a variable: it resolves
// each listed name against the global scope, so a name bound anywhere else — a
// module's or a CommonJS wrapper's top level, a block, a function body, or a
// TypeScript type scope — is silently dropped.
//
// symbol must be the raw binder symbol attached to the declaration, not a
// checker-merged symbol or an alias target. A rule that wants the directive's
// effect asks this about the binding it holds, then applies whatever the flag
// means for it: no-unused-vars and no-useless-assignment read it as a use,
// prefer-const as "may be reassigned from another file", and
// no-implicit-globals as "this global is intentional".
func (ctx *RuleContext) IsExportedGlobalBinding(symbol *ast.Symbol, name string) bool {
	return ctx != nil && ctx.Exported.Has(name) && ctx.IsGlobalScopeBinding(symbol, name)
}

// IsGlobalScopeBinding reports whether the raw binder symbol is bound directly
// in the outer global scope selected for this file. A module program scope and a
// JavaScript CommonJS wrapper are deliberately non-global. TypeScript-flavoured
// CommonJS files retain the global program scope supplied by their parser.
//
// The symbol owner is authoritative. In particular, tsgo's generic block-scope
// helpers do not model TypeScript's type, mapped, conditional, enum, and
// signature scopes, so syntactic container fallbacks would turn their internal
// bindings into globals. A missing owner therefore fails closed.
func (ctx *RuleContext) IsGlobalScopeBinding(symbol *ast.Symbol, name string) bool {
	if ctx == nil || symbol == nil || ctx.SourceFile == nil {
		return false
	}
	if ctx.Refs != nil {
		// RefStore carries the effective source-goal decision. In particular,
		// sourceType: "script" keeps TypeScript's `import x = require()` in the
		// global program scope even though ts-go marks it as an external module
		// indicator based on syntax alone.
		if ctx.Refs.HasNonGlobalProgramScope() {
			return false
		}
	} else {
		// Manually assembled contexts may omit RefStore. Use the normalized
		// source goal as the fallback, including the JS-only CommonJS wrapper.
		sourceType := ctx.LanguageOptions.EffectiveSourceType()
		if sourceType == "module" ||
			(sourceType == "commonjs" && isJavaScriptSourceExtension(ctx.SourceFile.FileName().AsString())) {
			return false
		}
	}
	source := ctx.SourceFile.AsNode()
	// The overwhelmingly common case is a source-file local. Avoid walking
	// outward from its declaration; the fallback also covers declarations
	// represented by a source-file export symbol.
	if locals := source.Locals(); locals != nil {
		local := locals.Get(name)
		// A named default export's export facet is stored under "default",
		// while its paired local retains name in this table.
		if local == symbol || (local != nil && local.ExportSymbol() == symbol) {
			return true
		}
	}
	return bindingScope(symbol, name) == source
}

func isJavaScriptSourceExtension(fileName string) bool {
	end := len(fileName)
	for end > 0 && (fileName[end-1] == '/' || fileName[end-1] == '\\') {
		end--
	}
	base := fileName[:end]
	if sep := strings.LastIndexAny(base, "/\\"); sep >= 0 {
		base = base[sep+1:]
	}
	dot := strings.LastIndexByte(base, '.')
	if dot < 0 {
		return false
	}
	switch base[dot:] {
	case ".js", ".jsx", ".mjs", ".cjs":
		return true
	default:
		return false
	}
}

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

// bindingScope returns the node whose symbol table binds name to symbol —
// either as a local or, for a namespace member, as an export.
func bindingScope(symbol *ast.Symbol, name string) *ast.Node {
	if len(symbol.Declarations()) == 0 {
		return nil
	}
	for node := symbol.Declarations()[0].Parent; node != nil; node = node.Parent {
		if locals := node.Locals(); locals != nil && (locals.Get(name) == symbol || sharesDeclaration(locals.Get(name), symbol)) {
			return node
		}
		if owner := node.Symbol(); owner != nil && owner.Exports() != nil && (owner.Exports().Get(name) == symbol || sharesDeclaration(owner.Exports().Get(name), symbol)) {
			return node
		}
	}
	return nil
}
