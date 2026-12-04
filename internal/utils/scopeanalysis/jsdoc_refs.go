package scopeanalysis

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
)

// JSDocBindingIndex lazily records which candidate top-level bindings in a
// JavaScript file are still referenced by tsgo-recognized JSDoc comments
// (reparsed JSDoc tags via `IncludeJSDoc: true`, plus comment-only `{@link}`,
// `{@linkcode}`, `{@linkplain}`, `@see`, and unattached `@extends`/`@augments`
// tags). Rules use it so fixes and suggestions do not delete imports or local
// bindings required by `checkJs` or JSDoc doc links.
type JSDocBindingIndex struct {
	ctx         rule.RuleContext
	manager     *scope.Manager
	candidates  []*ast.Node
	allImports  bool
	initialized bool
	referenced  map[*ast.Node]struct{}
	checkedRefs map[*ast.Node][]*ast.Node
}

// NewJSDocBindingIndex returns a lazy index for explicitly added top-level
// binding identifiers. Add must be called before the first Has query.
func NewJSDocBindingIndex(ctx rule.RuleContext) JSDocBindingIndex {
	return JSDocBindingIndex{ctx: ctx}
}

// NewJSDocImportIndex returns a lazy index covering every top-level import
// binding declared in manager.Global.
func NewJSDocImportIndex(ctx rule.RuleContext, manager *scope.Manager) JSDocBindingIndex {
	return JSDocBindingIndex{
		ctx:        ctx,
		manager:    manager,
		allImports: true,
	}
}

// Add registers a candidate top-level binding identifier to track.
func (idx *JSDocBindingIndex) Add(id *ast.Node) {
	if idx == nil || id == nil || id.Kind != ast.KindIdentifier {
		return
	}
	idx.candidates = append(idx.candidates, id)
}

// Has reports whether removing the top-level binding `id` would leave a
// tsgo-recognized JSDoc reference in the same JavaScript file unsatisfied.
func (idx *JSDocBindingIndex) Has(id *ast.Node) bool {
	if idx == nil || id == nil || idx.ctx.SourceFile == nil ||
		!ast.IsInJSFile(idx.ctx.SourceFile.AsNode()) {
		return false
	}
	idx.ensure()
	_, ok := idx.referenced[id]
	return ok
}

// HasCheckedOutside reports whether removing the top-level binding `id` would
// leave a tsgo-checked reparsed JSDoc reference outside `excluded` unsatisfied.
// Comment-only JSDoc references (`@see`, `{@link}`, unattached `@extends`) and
// reparsed `@typedef` declarations inside non-statement lists return false
// because tsgo may not count them as reads under `noUnusedLocals`.
func (idx *JSDocBindingIndex) HasCheckedOutside(id *ast.Node, excluded *ast.Node) bool {
	if idx == nil || id == nil || idx.ctx.SourceFile == nil ||
		!ast.IsInJSFile(idx.ctx.SourceFile.AsNode()) {
		return false
	}
	idx.ensure()
	for _, refNode := range idx.checkedRefs[id] {
		if excluded == nil || !isDescendantOrSelf(refNode, excluded) {
			return true
		}
	}
	return false
}

func isDescendantOrSelf(node, ancestor *ast.Node) bool {
	for cur := node; cur != nil; cur = cur.Parent {
		if cur == ancestor {
			return true
		}
		if cur.Kind == ast.KindSourceFile {
			return false
		}
	}
	return false
}

// isCheckedReparsedJSDocRef reports whether a reparsed JSDoc reference sits in
// a position tsgo's checker actually visits and counts as a read for
// `noUnusedLocals`. Reparsed `@typedef` / dotted-namespace declarations that
// remain inside expression lists (such as an array literal) are not checked as
// statements by tsgo.
func isCheckedReparsedJSDocRef(node *ast.Node) bool {
	for cur := node; cur != nil && cur.Kind != ast.KindSourceFile; cur = cur.Parent {
		if cur.Kind == ast.KindJSTypeAliasDeclaration ||
			(cur.Kind == ast.KindModuleDeclaration && cur.Flags&ast.NodeFlagsReparsed != 0) {
			if cur.Parent == nil {
				return false
			}
			switch cur.Parent.Kind {
			case ast.KindSourceFile, ast.KindBlock, ast.KindModuleBlock,
				ast.KindModuleDeclaration, ast.KindCaseClause, ast.KindDefaultClause:
			default:
				return false
			}
		}
	}
	return true
}

func isTypeNamespaceRoot(id *ast.Node) bool {
	if id == nil || id.Parent == nil || id.Parent.Kind != ast.KindQualifiedName {
		return false
	}
	qn := id.Parent.AsQualifiedName()
	return qn != nil && qn.Left == id && !ast.IsPartOfTypeQuery(id)
}

func jsdocLinkEvalScope(manager *scope.Manager, host *ast.Node) *scope.Scope {
	if host == nil {
		return manager.Global
	}
	// A JSDoc comment attached directly to a statement that opens a body scope
	// sits before that statement, so its lexical scope is the enclosing one.
	switch host.Kind {
	case ast.KindBlock, ast.KindSwitchStatement, ast.KindWithStatement,
		ast.KindForStatement, ast.KindForInStatement, ast.KindForOfStatement:
		if host.Parent != nil {
			return manager.EvaluationScope(host.Parent)
		}
		return manager.Global
	}
	return manager.EvaluationScope(host)
}

func declaresNamespaceLike(kind scope.DefKind) bool {
	return kind == scope.DefImport ||
		kind == scope.DefNamespaceName ||
		kind == scope.DefEnumName ||
		kind.DeclaresValue()
}

// recordNeededGlobalBindings marks any target binding in `decls` whose removal
// would leave a reference requiring (isValue, isType, isNamespace) unsatisfied
// by the non-target declarations in `decls`. For example, when a top-level
// `@typedef {string} Token` merges with an ES import:
//   - a type-only reference (`@typedef {Token} ApiToken`) is satisfied by the
//     local typedef;
//   - a value reference (`typeof Token`) still requires the imported binding;
//   - a namespace root (`Token.Model`) still requires the imported namespace.
func recordNeededGlobalBindings(
	decls []*scope.Variable,
	global *scope.Scope,
	targets map[*ast.Node]struct{},
	isValue, isType, isNamespace bool,
	referenced *map[*ast.Node]struct{},
	checkedRefNode *ast.Node,
	checkedRefs *map[*ast.Node][]*ast.Node,
) {
	if len(decls) == 0 || decls[0].Scope != global {
		return
	}
	hasTarget := false
	hasOtherValue := false
	hasOtherType := false
	hasOtherNamespace := false
	for _, decl := range decls {
		if _, isTarget := targets[decl.ID]; isTarget {
			hasTarget = true
			continue
		}
		if declaresNamespaceLike(decl.Kind) {
			hasOtherNamespace = true
		}
		if decl.Kind.DeclaresValue() {
			hasOtherValue = true
		}
		if decl.Kind.DeclaresType() {
			hasOtherType = true
		}
	}
	if !hasTarget {
		return
	}
	for _, decl := range decls {
		if _, isTarget := targets[decl.ID]; !isTarget {
			continue
		}
		needed := (isNamespace && declaresNamespaceLike(decl.Kind) && !hasOtherNamespace) ||
			(isValue && decl.Kind.DeclaresValue() && !hasOtherValue) ||
			(isType && decl.Kind.DeclaresType() && !hasOtherType)
		if needed {
			if *referenced == nil {
				*referenced = make(map[*ast.Node]struct{})
			}
			(*referenced)[decl.ID] = struct{}{}
			if checkedRefNode != nil && checkedRefs != nil {
				if *checkedRefs == nil {
					*checkedRefs = make(map[*ast.Node][]*ast.Node)
				}
				(*checkedRefs)[decl.ID] = append((*checkedRefs)[decl.ID], checkedRefNode)
			}
		}
	}
}

func (idx *JSDocBindingIndex) ensure() {
	if idx.initialized {
		return
	}
	idx.initialized = true

	file := idx.ctx.SourceFile
	// Fast path: a valid JSDoc comment must start with `/**`. Skip the second
	// scope build completely for JavaScript files with no JSDoc comments.
	if file == nil || !strings.Contains(file.Text(), "/**") {
		return
	}

	targets := make(map[*ast.Node]struct{})
	candidateNames := make(map[string]struct{})
	targetsByName := make(map[string][]*ast.Node)
	addTarget := func(id *ast.Node) {
		if id == nil || id.Kind != ast.KindIdentifier {
			return
		}
		if _, seen := targets[id]; seen {
			return
		}
		name := id.Text()
		if name == "" {
			return
		}
		targets[id] = struct{}{}
		candidateNames[name] = struct{}{}
		targetsByName[name] = append(targetsByName[name], id)
	}
	if idx.allImports && idx.manager != nil && idx.manager.Global != nil {
		for _, decl := range idx.manager.Global.Vars {
			if decl.Kind == scope.DefImport {
				addTarget(decl.ID)
			}
		}
	}
	for _, id := range idx.candidates {
		addTarget(id)
	}
	if len(targets) == 0 {
		return
	}

	jsdocManager := Get(idx.ctx, scope.Options{
		CollectReferences: true,
		ReferenceNames:    candidateNames,
		IncludeJSDoc:      true,
	})
	if jsdocManager == nil || jsdocManager.Global == nil {
		return
	}
	for _, ref := range jsdocManager.References {
		if len(ref.Declarations) == 0 || ref.Declarations[0].Scope != jsdocManager.Global {
			continue
		}
		if ast.FindAncestor(ref.Identifier, utils.IsJSDocCommentSyntax) == nil {
			continue
		}
		var checkedRefNode *ast.Node
		if isCheckedReparsedJSDocRef(ref.Identifier) {
			checkedRefNode = ref.Identifier
		}
		recordNeededGlobalBindings(
			ref.Declarations,
			jsdocManager.Global,
			targets,
			ref.IsValueReference(),
			ref.IsTypeReference(),
			isTypeNamespaceRoot(ref.Identifier),
			&idx.referenced,
			checkedRefNode,
			&idx.checkedRefs,
		)
	}
	if len(idx.referenced) == len(targets) {
		return
	}

	hasUnreferencedTarget := func(name string) bool {
		for _, id := range targetsByName[name] {
			if _, seen := idx.referenced[id]; !seen {
				return true
			}
		}
		return false
	}

	// Scan comment-only JSDoc references that tsgo's checker/LS inspects
	// directly in comments (`{@link}`, `{@linkcode}`, `{@linkplain}`, `@see`,
	// and unattached `@extends`/`@augments`). Walking via
	// `ast.ForEachChildAndJSDoc` covers every AST node (including export
	// specifiers, catch bindings, parameters, and trailing EOF comments).
	var walkComments func(*ast.Node, *ast.Node) bool
	walkComments = func(node, host *ast.Node) bool {
		if node == nil {
			return false
		}
		if node.Kind == ast.KindJSDoc {
			var evalScope *scope.Scope
			var visitName func(*ast.Node, scope.ReferenceSpace) bool
			visitName = func(n *ast.Node, defaultSpace scope.ReferenceSpace) bool {
				if n == nil || ast.IsTagName(n) {
					return false
				}
				if n.Kind == ast.KindIdentifier {
					if !scope.IsReferenceIdentifier(n) {
						return false
					}
					name := n.Text()
					if !hasUnreferencedTarget(name) {
						return false
					}
					space := defaultSpace
					if scope.InTypePosition(n) && !ast.IsJSDocNameReferenceContext(n) {
						if ast.IsPartOfTypeQuery(n) {
							space = scope.ReferenceValue
						} else {
							space = scope.ReferenceType
						}
					}
					if evalScope == nil {
						evalScope = jsdocLinkEvalScope(jsdocManager, host)
					}
					decls := jsdocManager.ResolveFromScope(evalScope, n.Pos(), name, space)
					recordNeededGlobalBindings(
						decls,
						jsdocManager.Global,
						targets,
						space.IncludesValue(),
						space.IncludesType(),
						isTypeNamespaceRoot(n),
						&idx.referenced,
						nil,
						nil,
					)
					return len(idx.referenced) == len(targets)
				}
				return n.ForEachChild(func(child *ast.Node) bool {
					return visitName(child, defaultSpace)
				})
			}
			var findRefs func(*ast.Node) bool
			findRefs = func(n *ast.Node) bool {
				if n == nil {
					return false
				}
				switch n.Kind {
				case ast.KindJSDocLink, ast.KindJSDocLinkCode, ast.KindJSDocLinkPlain:
					if name := n.Name(); name != nil {
						return visitName(name, scope.ReferenceDual)
					}
					return false
				case ast.KindJSDocSeeTag:
					if see := n.AsJSDocSeeTag(); see != nil {
						if see.NameExpression != nil && visitName(see.NameExpression, scope.ReferenceDual) {
							return true
						}
						if see.Comment != nil {
							for _, part := range see.Comment.Nodes {
								if findRefs(part) {
									return true
								}
							}
						}
					}
					return false
				case ast.KindJSDocAugmentsTag:
					if cn := n.ClassName(); cn != nil && visitName(cn, scope.ReferenceDual) {
						return true
					}
					if comment := n.CommentList(); comment != nil {
						for _, part := range comment.Nodes {
							if findRefs(part) {
								return true
							}
						}
					}
					return false
				}
				return n.ForEachChild(findRefs)
			}
			return findRefs(node)
		}
		if utils.IsJSDocCommentSyntax(node) {
			return false
		}
		return ast.ForEachChildAndJSDoc(node, file, func(child *ast.Node) bool {
			return walkComments(child, node)
		})
	}
	ast.ForEachChildAndJSDoc(file.AsNode(), file, func(child *ast.Node) bool {
		return walkComments(child, file.AsNode())
	})
}
