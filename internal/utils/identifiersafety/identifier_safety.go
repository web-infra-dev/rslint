package identifiersafety

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/cfg"
	"github.com/web-infra-dev/rslint/internal/utils/jsxruntime"
)

type safeAccessRange struct {
	minPos int
	maxEnd int
}

type safeAccessInfo struct {
	readAlways  bool
	writeAlways bool
	readRanges  []safeAccessRange
	writeRanges []safeAccessRange
}

// IdentifierSafety checks whether an identifier access can throw due to
// dynamic lookup, an unresolved name, a temporal dead zone or an immutable
// binding. It caches initialized source ranges per symbol within one root.
type IdentifierSafety struct {
	ctx           *rule.RuleContext
	root          *ast.Node
	isModule      bool
	checkedWith   bool
	rootInWith    bool
	bySymbolCache map[*ast.Symbol]safeAccessInfo
}

// NewIdentifierSafety shares binding and initialization checks within one
// code path. The CFG handles dynamic lookups inside a with statement.
func NewIdentifierSafety(ctx *rule.RuleContext, root *ast.Node) *IdentifierSafety {
	return &IdentifierSafety{ctx: ctx, root: root, isModule: ast.IsExternalModule(ctx.SourceFile)}
}

// EmitOptions supplies the runtime operations that depend on this file's
// compiler configuration and the bindings visible at a JSX opening.
func (c *IdentifierSafety) EmitOptions(jsx jsxruntime.JSXRuntime) cfg.EmitOptions {
	emit := cfg.EmitOptions{
		AutomaticJSX: jsx.Automatic,
	}
	if utils.SourceFileMayHaveIdentifierInContext(*c.ctx, "class") {
		if prog := program.FromContext(c.ctx); prog != nil {
			opts := prog.Options()
			emit.AssignClassFields = opts != nil && !opts.GetUseDefineForClassFields()
			emit.LegacyDecorators = opts != nil && opts.ExperimentalDecorators.IsTrue()
		}
	}
	// Automatic helpers are imports. A CommonJS getter or an uninitialized
	// live binding in a module cycle can throw before argument evaluation.
	if !jsx.DirectFactory() {
		return emit
	}
	// A lint pragma can name a namespace even when its spelling is a single
	// identifier. Only the compiler or a file pragma proves a direct call.
	compiler := jsxruntime.CompilerJSXRuntimeFor(*c.ctx)
	if compiler.DirectFactory() && compiler.Factory == jsx.Factory {
		emit.SafeJSXLookup = func(opening *ast.Node) bool {
			if c.hasOuterWith() || !c.safeJSXBinding(opening, jsx.Factory) {
				return false
			}
			if opening.Kind == ast.KindJsxOpeningFragment {
				return jsx.DirectFragment() && compiler.DirectFragment() && compiler.Fragment == jsx.Fragment &&
					c.safeJSXBinding(opening, jsx.Fragment)
			}
			tag := opening.TagName()
			return ast.IsJsxNamespacedName(tag) || (ast.IsIdentifier(tag) &&
				(scanner.IsIntrinsicJsxName(tag.Text()) || c.safeJSXBinding(opening, tag.Text())))
		}
	}
	return emit
}

func (c *IdentifierSafety) safeJSXBinding(opening *ast.Node, name string) bool {
	// The binder sees exports shared across declarations of a namespace.
	// Such a read can become N.h or exports.h and invoke a getter.
	sym := c.ctx.Refs.ResolveNameInFile(opening, name)
	if sym == nil || len(sym.Declarations()) != 1 ||
		ast.GetCombinedModifierFlags(sym.Declarations()[0])&ast.ModifierFlagsExport != 0 {
		return false
	}
	return c.safeReadAt(sym, opening)
}

func (c *IdentifierSafety) hasOuterWith() bool {
	if !c.checkedWith {
		c.checkedWith = true
		c.rootInWith = ast.FindAncestorKind(c.root, ast.KindWithStatement) != nil
	}
	return c.rootInWith
}

func (c *IdentifierSafety) symbolInfo(sym *ast.Symbol) safeAccessInfo {
	info, ok := c.bySymbolCache[sym]
	if !ok {
		if c.bySymbolCache == nil {
			c.bySymbolCache = make(map[*ast.Symbol]safeAccessInfo)
		}
		info = c.computeSymbolInfo(sym)
		c.bySymbolCache[sym] = info
	}
	return info
}

// SafeGlobalRead recognizes immutable globals even in a try block,
// where local references still follow the rule's ordinary throw policy.
func (c *IdentifierSafety) SafeGlobalRead(node *ast.Node) bool {
	switch node.Text() {
	case "undefined", "Infinity", "NaN":
		return !c.hasOuterWith() &&
			c.ctx.Globals.Access(node.Text()) == rule.GlobalAccessReadonly &&
			c.ctx.Refs.IsGlobalReference(node)
	}
	return false
}

func (c *IdentifierSafety) SafeRead(node *ast.Node) bool {
	sym := c.ctx.Refs.ResolveInFile(node)
	if sym == nil {
		return c.SafeGlobalRead(node)
	}
	return c.safeReadAt(sym, node)
}

func (c *IdentifierSafety) safeReadAt(sym *ast.Symbol, node *ast.Node) bool {
	info := c.symbolInfo(sym)
	if info.readAlways {
		return true
	}
	pos, end := node.Pos(), node.End()
	for _, r := range info.readRanges {
		if r.minPos <= pos && end <= r.maxEnd {
			return true
		}
	}
	return false
}

// A var declaration stores through an existing binding. Its safety follows
// from the var scope, never from its position in a destructuring pattern.
func initializesBinding(decl *ast.Node) bool {
	return ast.IsParameterDeclaration(decl) || ast.IsVariableDeclaration(decl) &&
		(ast.IsCatchClause(decl.Parent) || decl.Parent.Flags&ast.NodeFlagsBlockScoped != 0)
}

func (c *IdentifierSafety) SafeWrite(node *ast.Node) bool {
	if node == nil || node.Kind != ast.KindIdentifier {
		return false
	}
	// Initializing a block-scoped variable, parameter, or catch binding cannot
	// fail with TypeError on `const`/`using` or a read-only global property.
	// Non-block-scoped `var` declarations still resolve through their symbol so
	// top-level script `var` bindings (which write to `globalThis`) remain unsafe.
	var sym *ast.Symbol
	if parent := node.Parent; parent != nil && parent.Name() == node {
		switch parent.Kind {
		case ast.KindVariableDeclaration, ast.KindBindingElement:
			if initializesBinding(ast.GetRootDeclaration(parent)) {
				return true
			}
			sym = parent.Symbol()
		}
	}
	if sym == nil {
		sym = c.ctx.Refs.ResolveInFile(node)
	}
	if sym == nil {
		return false
	}
	info := c.symbolInfo(sym)
	if info.writeAlways {
		return true
	}
	pos, end := node.Pos(), node.End()
	for _, r := range info.writeRanges {
		if r.minPos <= pos && end <= r.maxEnd {
			return true
		}
	}
	return false
}

func (c *IdentifierSafety) computeSymbolInfo(sym *ast.Symbol) safeAccessInfo {
	var info safeAccessInfo
	hasImmutableDecl := false
	for _, binding := range sym.Declarations() {
		decl := ast.GetRootDeclaration(binding)
		if decl.Flags&ast.NodeFlagsAmbient != 0 {
			continue
		}
		// An earlier element is initialized before later defaults in the
		// same pattern. An enclosing default runs before its own pattern,
		// so the range must stop at each pattern boundary.
		if ast.IsBindingElement(binding) && initializesBinding(decl) && cfg.RunsSynchronouslyIn(decl, c.root) {
			for part := binding; ast.IsBindingElement(part); part = part.Parent.Parent {
				r := safeAccessRange{minPos: part.End(), maxEnd: part.Parent.End()}
				info.readRanges = append(info.readRanges, r)
				info.writeRanges = append(info.writeRanges, r)
			}
		}
		switch decl.Kind {
		case ast.KindParameter:
			fn := decl.Parent
			if fn == nil {
				continue
			}
			if fn != c.root && c.hasOuterWith() {
				continue
			}
			if body := fn.Body(); body != nil {
				r := safeAccessRange{minPos: body.Pos(), maxEnd: body.End()}
				info.readRanges = append(info.readRanges, r)
				info.writeRanges = append(info.writeRanges, r)
			}
			if fn == c.root {
				r := safeAccessRange{minPos: decl.End(), maxEnd: fn.End()}
				info.readRanges = append(info.readRanges, r)
				info.writeRanges = append(info.writeRanges, r)
			}

		case ast.KindFunctionDeclaration:
			fnRoot := cfg.RootOf(decl)
			if decl.Body() != nil && fnRoot != nil && (fnRoot.Kind != ast.KindSourceFile || c.isModule) &&
				(cfg.RunsSynchronouslyIn(decl, c.root) || !c.hasOuterWith()) {
				info.readAlways = true
				info.writeAlways = true
			}

		case ast.KindFunctionExpression:
			hasImmutableDecl = true
			if body := decl.Body(); body != nil && (decl == c.root || !c.hasOuterWith()) {
				info.readRanges = append(info.readRanges, safeAccessRange{minPos: body.Pos(), maxEnd: body.End()})
			}

		case ast.KindClassExpression, ast.KindImportSpecifier, ast.KindImportClause, ast.KindNamespaceImport:
			hasImmutableDecl = true

		case ast.KindClassDeclaration:
			if ast.HasSyntacticModifier(decl, ast.ModifierFlagsAmbient) {
				continue
			}
			if r, ok := precedingListRange(decl, c.root); ok {
				info.readRanges = append(info.readRanges, r)
				info.writeRanges = append(info.writeRanges, r)
			}

		case ast.KindVariableDeclaration:
			parent := decl.Parent
			if parent == nil {
				continue
			}
			if parent.Kind == ast.KindCatchClause {
				if block := parent.AsCatchClause().Block; block != nil && (cfg.RunsSynchronouslyIn(parent, c.root) || !c.hasOuterWith()) {
					r := safeAccessRange{minPos: block.Pos(), maxEnd: block.End()}
					info.readRanges = append(info.readRanges, r)
					info.writeRanges = append(info.writeRanges, r)
				}
				continue
			}
			if parent.Kind != ast.KindVariableDeclarationList {
				continue
			}
			stmt := parent.Parent
			if stmt != nil && (stmt.Flags&ast.NodeFlagsAmbient != 0 || ast.HasSyntacticModifier(stmt, ast.ModifierFlagsAmbient)) {
				continue
			}
			if parent.Flags&ast.NodeFlagsBlockScoped == 0 {
				// Non-ambient `var` is hoisted and initialized to `undefined` on
				// entering its var-scope (function, static block, or ES module).
				// Exclude script-level `var`, which binds on the global object.
				varRoot := cfg.RootOf(decl)
				if varRoot != nil && (varRoot.Kind != ast.KindSourceFile || c.isModule) &&
					(cfg.RunsSynchronouslyIn(decl, c.root) || !c.hasOuterWith()) {
					info.readAlways = true
					info.writeAlways = true
				}
				continue
			}
			mutable := !ast.IsVarConstLike(parent)
			if !mutable {
				hasImmutableDecl = true
			}
			if stmt == nil || !cfg.RunsSynchronouslyIn(stmt, c.root) {
				continue
			}
			addRange := func(r safeAccessRange) {
				info.readRanges = append(info.readRanges, r)
				if mutable {
					info.writeRanges = append(info.writeRanges, r)
				}
			}
			switch stmt.Kind {
			case ast.KindVariableStatement:
				if r, ok := precedingListRange(stmt, c.root); ok {
					addRange(r)
				}
				addRange(safeAccessRange{minPos: decl.End(), maxEnd: parent.End()})
			case ast.KindForStatement:
				if stmt.AsForStatement().Initializer == parent {
					// Later declarators in the same initializer also see this binding.
					addRange(safeAccessRange{minPos: decl.End(), maxEnd: stmt.End()})
				}
			case ast.KindForInStatement, ast.KindForOfStatement:
				if body := stmt.AsForInOrOfStatement().Statement; body != nil {
					addRange(safeAccessRange{minPos: body.Pos(), maxEnd: body.End()})
				}
			}
		}
	}
	if hasImmutableDecl {
		info.writeAlways = false
		info.writeRanges = nil
	}
	return info
}

func precedingListRange(stmt *ast.Node, root *ast.Node) (safeAccessRange, bool) {
	parent := stmt.Parent
	if parent == nil {
		return safeAccessRange{}, false
	}
	switch parent.Kind {
	case ast.KindBlock, ast.KindSourceFile, ast.KindCaseClause, ast.KindDefaultClause:
	default:
		return safeAccessRange{}, false
	}
	if !cfg.RunsSynchronouslyIn(stmt, root) {
		return safeAccessRange{}, false
	}
	return safeAccessRange{minPos: stmt.End(), maxEnd: parent.End()}, true
}
