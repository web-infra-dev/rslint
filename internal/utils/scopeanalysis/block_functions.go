package scopeanalysis

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
)

// BlockFunctionCopies records the variable scopes where Annex B can create
// or update a binding in addition to a block function's lexical declaration.
type BlockFunctionCopies struct {
	scopes *scope.Manager
	owners map[string]map[*ast.Node]bool
}

type blockFunctionsKey struct{}

// BlockFunctions shares the copies across rules. The binder's container list
// lets ordinary scripts skip building a scope graph when there are no candidates.
func BlockFunctions(ctx rule.RuleContext) BlockFunctionCopies {
	if ctx.SourceFile == nil {
		return BlockFunctionCopies{}
	}
	sourceType := ctx.LanguageOptions.EffectiveSourceType()
	if sourceType == "module" {
		return BlockFunctionCopies{}
	}
	return rule.CachedByFile(ctx, blockFunctionsKey{}, func() BlockFunctionCopies {
		var copies BlockFunctionCopies
		for fn := ctx.SourceFile.AsNode(); fn != nil; fn = fn.LocalsContainerData().NextContainer {
			if !ast.IsFunctionDeclaration(fn) || fn.Name() == nil || fn.Body() == nil ||
				ast.IsSourceFile(fn.Parent) || ast.IsFunctionBlock(fn.Parent) ||
				ast.GetFunctionFlags(fn)&(ast.FunctionFlagsAsync|ast.FunctionFlagsGenerator) != 0 ||
				utils.IsInStrictModeWithSourceType(fn, ctx.SourceFile, sourceType) {
				continue
			}
			if copies.scopes == nil {
				copies.scopes = Declarations(ctx)
			}
			name := fn.Name().Text()
			target := blockFunctionTarget(copies.scopes.Acquire(fn.Parent), fn)
			if target == nil {
				continue
			}
			if copies.owners == nil {
				copies.owners = make(map[string]map[*ast.Node]bool)
			}
			if copies.owners[name] == nil {
				copies.owners[name] = make(map[*ast.Node]bool)
			}
			copies.owners[name][target.Block] = true
		}
		return copies
	})
}

// IsEmpty reports whether no Annex B block-function copies apply in the file.
func (copies BlockFunctionCopies) IsEmpty() bool {
	return len(copies.owners) == 0
}

// Has reports whether a function or the file receives a copy of name.
func (copies BlockFunctionCopies) Has(owner *ast.Node, name string) bool {
	return copies.owners[name][owner]
}

// Affects checks the lookup at a read or the site of a proposed replacement.
// A nearer declaration hides the copy. Parameter defaults run before the body.
func (copies BlockFunctionCopies) Affects(node *ast.Node, name string) bool {
	owners := copies.owners[name]
	if len(owners) == 0 {
		return false
	}
	from := copies.scopes.EvaluationScope(node)
	decls := copies.scopes.ResolveValueFromScope(from, node.Pos(), name)
	var stop *scope.Scope
	if len(decls) != 0 {
		stop = decls[0].Scope.Parent
	}
	return copies.crosses(from, stop, node, name)
}

// Shadows reports whether a copy intercepts ref before it reaches binding.
func (copies BlockFunctionCopies) Shadows(ref *scope.Reference, binding *scope.Scope) bool {
	return copies.crosses(ref.From, binding, ref.Identifier, ref.Identifier.Text())
}

func (copies BlockFunctionCopies) crosses(from, stop *scope.Scope, node *ast.Node, name string) bool {
	owners := copies.owners[name]
	if len(owners) == 0 {
		return false
	}
	for s := from; s != nil && s != stop; s = s.Parent {
		if !owners[s.Block] {
			continue
		}
		if s.Kind == scope.KindGlobal || s.Kind == scope.KindFunction && node.Pos() >= s.Block.Body().Pos() {
			return true
		}
	}
	return false
}

func blockFunctionTarget(enclosing *scope.Scope, fn *ast.Node) *scope.Scope {
	// A function used directly as an if branch has an implicit block.
	if !ast.IsIfStatement(fn.Parent) {
		if enclosing.Kind != scope.KindBlock {
			return nil
		}
		enclosing = enclosing.Parent
	}
	target := enclosing.VariableScope()
	if target == nil || (target.Kind != scope.KindGlobal && target.Kind != scope.KindFunction) {
		return nil
	}
	for current := enclosing; current != nil; current = current.Parent {
		if slices.ContainsFunc(current.Declarations(fn.Name().Text()), func(decl *scope.Variable) bool {
			return blocksAnnexBCopy(decl, current == target)
		}) {
			return nil
		}
		if current == target {
			return target
		}
	}
	return nil
}

func blocksAnnexBCopy(decl *scope.Variable, isTargetScope bool) bool {
	if !decl.IsValueBinding || decl.DeclareModifier {
		return false
	}
	switch decl.Kind {
	case scope.DefFunctionName:
		// Unbraced if branches each have their own implicit block.
		return !isTargetScope && !ast.IsIfStatement(decl.DefNode.Parent)
	case scope.DefVariable:
		return !utils.IsVarKeyword(utils.GetDeclListForSymbolDecl(decl.DefNode))
	case scope.DefCatch:
		// A simple catch parameter permits a same-name var declaration.
		catch := decl.Scope.Block.AsCatchClause()
		return !ast.IsIdentifier(catch.VariableDeclaration.Name())
	default:
		return true
	}
}
