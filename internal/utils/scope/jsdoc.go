package scope

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// jsdocFunctionHost mirrors TypeScript-Go's reparser `getFunctionLikeHost` so
// IncludeJSDoc traversal attaches statement-level JSDoc tags to the exact
// function scope that `checkJs` uses.
func jsdocFunctionHost(host *ast.Node) *ast.Node {
	if host == nil {
		return nil
	}
	fun := host
	switch host.Kind {
	case ast.KindVariableStatement:
		list := host.AsVariableStatement().DeclarationList
		if list == nil || list.AsVariableDeclarationList().Declarations == nil ||
			len(list.AsVariableDeclarationList().Declarations.Nodes) == 0 {
			return nil
		}
		fun = list.AsVariableDeclarationList().Declarations.Nodes[0].Initializer()
	case ast.KindPropertyAssignment, ast.KindPropertyDeclaration:
		fun = host.Initializer()
	case ast.KindExportAssignment, ast.KindReturnStatement:
		fun = host.Expression()
	case ast.KindExpressionStatement:
		fun = ast.GetRightMostAssignedExpression(host.Expression())
	}
	for fun != nil && fun.Kind == ast.KindSatisfiesExpression {
		fun = fun.Expression()
	}
	if fun != nil && ast.IsFunctionLike(fun) {
		return fun
	}
	return nil
}

func paramTagReparsedOnHost(host *ast.Node, paramTag *ast.Node) bool {
	fun := jsdocFunctionHost(host)
	if fun == nil {
		return false
	}
	if fnData := fun.FunctionLikeData(); fnData != nil && fnData.FullSignature != nil {
		return false
	}
	tagName := paramTag.Name()
	if tagName != nil && tagName.Kind == ast.KindQualifiedName {
		root := tagName
		for root.Kind == ast.KindQualifiedName {
			root = root.AsQualifiedName().Left
		}
		if root.Kind == ast.KindIdentifier {
			for _, param := range fun.Parameters() {
				if param != nil && param.Type() != nil &&
					param.Name() != nil && param.Name().Kind == ast.KindIdentifier &&
					param.Name().Text() == root.Text() {
					return true
				}
			}
		}
		return false
	}
	for _, param := range fun.Parameters() {
		if param == nil || param.Type() == nil {
			continue
		}
		if param.Name() == nil || param.Name().Kind != ast.KindIdentifier {
			return true
		}
		if tagName != nil && tagName.Kind == ast.KindIdentifier && param.Name().Text() == tagName.Text() {
			return true
		}
	}
	return false
}

func jsdocHasStandaloneTag(doc *ast.Node) bool {
	if doc == nil || doc.Kind != ast.KindJSDoc {
		return false
	}
	tags := doc.AsJSDoc().Tags
	if tags == nil {
		return false
	}
	for _, tag := range tags.Nodes {
		switch tag.Kind {
		case ast.KindJSDocTypedefTag, ast.KindJSDocCallbackTag, ast.KindJSDocOverloadTag:
			return true
		}
	}
	return false
}

func (b *builder) findScopeForBlock(block *ast.Node) *Scope {
	if block == nil {
		return nil
	}
	for i := len(b.manager.Scopes) - 1; i >= 0; i-- {
		s := b.manager.Scopes[i]
		if s.Block == block {
			return s
		}
	}
	return nil
}

// visitExtraJSDocForHost resolves the hosted function scope (if any) for a
// statement/property/declaration carrying JSDoc comments before visiting its
// comment-only JSDoc tags and links.
func (b *builder) visitExtraJSDocForHost(node *ast.Node, outer *Scope) {
	if b.pruneJSDoc || !b.isJSFile || node == nil || node.Flags&ast.NodeFlagsHasJSDoc == 0 {
		return
	}
	inner := outer
	if fun := jsdocFunctionHost(node); fun != nil && fun != node {
		if funScope := b.findScopeForBlock(fun); funScope != nil {
			inner = funScope
		}
	}
	b.visitExtraJSDoc(node, outer, inner)
}

func (b *builder) addJSDocTemplateTagParams(tag *ast.Node, s *Scope) {
	if tag == nil || tag.Kind != ast.KindJSDocTemplateTag {
		return
	}
	for _, tp := range tag.TypeParameters() {
		if tp == nil {
			continue
		}
		tpDecl := tp.AsTypeParameterDeclaration()
		if tpDecl == nil || tpDecl.Name() == nil || tpDecl.Name().Kind != ast.KindIdentifier {
			continue
		}
		b.addVar(s, Variable{
			Name:           tpDecl.Name().Text(),
			ID:             tpDecl.Name(),
			DefNode:        tp,
			Parent:         tp.Parent,
			Kind:           DefTypeParameter,
			IsValueBinding: false,
		})
	}
}

func (b *builder) visitJSDocTemplateTagTypes(tag *ast.Node, s *Scope) {
	if tag == nil || tag.Kind != ast.KindJSDocTemplateTag {
		return
	}
	if constraint := tag.AsJSDocTemplateTag().Constraint; constraint != nil {
		b.visitExpression(constraint.Type(), s)
	}
	for _, tp := range tag.TypeParameters() {
		if tp == nil {
			continue
		}
		if tpDecl := tp.AsTypeParameterDeclaration(); tpDecl != nil && tpDecl.DefaultType != nil {
			b.visitExpression(tpDecl.DefaultType, s)
		}
	}
}

// standaloneDocLinkScope builds a scope for `{@link}` / `@see` references
// inside a standalone `@typedef`, `@callback`, or `@overload` JSDoc block so
// links to that block's own `@template` or signature `@param` names resolve
// locally instead of matching an outer import.
func (b *builder) standaloneDocLinkScope(doc *ast.Node, outer *Scope) *Scope {
	tags := doc.AsJSDoc().Tags
	if tags == nil {
		return outer
	}
	var linkScope *Scope
	ensureScope := func() *Scope {
		if linkScope == nil {
			linkScope = b.push(KindType, doc, outer)
		}
		return linkScope
	}
	for _, tag := range tags.Nodes {
		switch tag.Kind {
		case ast.KindJSDocTemplateTag:
			b.addJSDocTemplateTagParams(tag, ensureScope())
		case ast.KindJSDocCallbackTag, ast.KindJSDocOverloadTag:
			var te *ast.Node
			if tag.Kind == ast.KindJSDocOverloadTag {
				te = tag.AsJSDocOverloadTag().TypeExpression
			} else {
				te = tag.AsJSDocCallbackTag().TypeExpression
			}
			if te == nil || te.Kind != ast.KindJSDocSignature {
				continue
			}
			for _, param := range te.Parameters() {
				if param == nil || param.Kind != ast.KindJSDocParameterTag {
					continue
				}
				utils.CollectBindingNames(param.Name(), func(id *ast.Node, name string) {
					b.addVar(ensureScope(), Variable{
						Name:           name,
						ID:             id,
						DefNode:        param,
						Parent:         param.Parent,
						Kind:           DefParameter,
						IsValueBinding: true,
					})
				})
			}
		}
	}
	if linkScope != nil {
		return linkScope
	}
	return outer
}

// visitExtraJSDoc visits JSDoc constructs that TypeScript-Go's reparser does
// not mirror into the main AST when Options.IncludeJSDoc is enabled:
//   - `{@link}` / `{@linkcode}` / `{@linkplain}` and `@see` references inside
//     any JSDoc block or tag description (including `@param`, `@typedef`,
//     `@callback`, and `@overload` descriptions);
//   - unattached `@extends` / `@augments` tags;
//   - unmatched `@param` tags in the trailing JSDoc block;
//   - hosted tags (`@type`, `@param`, `@returns`, `@this`, `@satisfies`,
//     `@implements`, `@template`) in earlier JSDoc blocks before the last one.
func (b *builder) visitExtraJSDoc(node *ast.Node, outerScope, innerScope *Scope) {
	if b.pruneJSDoc || !b.isJSFile || node == nil || node.Flags&ast.NodeFlagsHasJSDoc == 0 {
		return
	}
	docs := node.JSDoc(b.manager.SourceFile)
	if len(docs) == 0 {
		return
	}
	lastDoc := docs[len(docs)-1]

	// Collect `@template` parameters declared in earlier non-standalone JSDoc
	// blocks so hosted tags in those blocks share their generic scope.
	earlierHostedScope := innerScope
	var earlierTemplates []*ast.Node
	for _, doc := range docs[:len(docs)-1] {
		if jsdocHasStandaloneTag(doc) {
			continue
		}
		tags := doc.AsJSDoc().Tags
		if tags == nil {
			continue
		}
		for _, tag := range tags.Nodes {
			if tag.Kind == ast.KindJSDocTemplateTag {
				earlierTemplates = append(earlierTemplates, tag)
			}
		}
	}
	if len(earlierTemplates) > 0 {
		earlierHostedScope = b.push(KindType, docs[0], innerScope)
		for _, tag := range earlierTemplates {
			b.addJSDocTemplateTagParams(tag, earlierHostedScope)
		}
		for _, tag := range earlierTemplates {
			b.visitJSDocTemplateTagTypes(tag, earlierHostedScope)
		}
	}

	for _, doc := range docs {
		earlierDoc := doc != lastDoc
		standalone := jsdocHasStandaloneTag(doc)

		linkScope := innerScope
		switch {
		case standalone:
			linkScope = b.standaloneDocLinkScope(doc, outerScope)
		case earlierDoc:
			linkScope = earlierHostedScope
		}

		// Scan the entire JSDoc block — including descriptions of `@param`,
		// `@typedef`, `@callback`, and `@overload` tags — for `{@link*}` and
		// `@see` name references.
		var visitLinks func(*ast.Node) bool
		visitLinks = func(n *ast.Node) bool {
			if n == nil {
				return false
			}
			switch n.Kind {
			case ast.KindJSDocLink, ast.KindJSDocLinkCode, ast.KindJSDocLinkPlain:
				if name := n.Name(); name != nil {
					b.visitExpression(name, linkScope)
				}
				return false
			case ast.KindJSDocSeeTag:
				if see := n.AsJSDocSeeTag(); see != nil {
					if see.NameExpression != nil {
						b.visitExpression(see.NameExpression, linkScope)
					}
					if see.Comment != nil {
						for _, part := range see.Comment.Nodes {
							visitLinks(part)
						}
					}
				}
				return false
			}
			n.ForEachChild(visitLinks)
			return false
		}
		visitLinks(doc)

		tags := doc.AsJSDoc().Tags
		if tags == nil {
			continue
		}
		for _, tag := range tags.Nodes {
			switch tag.Kind {
			case ast.KindJSDocTypedefTag, ast.KindJSDocCallbackTag,
				ast.KindJSDocOverloadTag, ast.KindJSDocImportTag,
				ast.KindJSDocSeeTag, ast.KindJSDocTemplateTag:
				// Standalone tags are reparsed by tsgo from every block;
				// `@see` and earlier `@template` constraints are handled above.
			case ast.KindJSDocAugmentsTag:
				if cn := tag.ClassName(); cn != nil {
					b.visitExpression(cn, innerScope)
				}
			case ast.KindJSDocTypeTag:
				if earlierDoc && !standalone {
					if te := tag.TypeExpression(); te != nil {
						b.visitExpression(te.Type(), outerScope)
					}
				}
			case ast.KindJSDocParameterTag:
				if (earlierDoc && !standalone) || (!earlierDoc && !paramTagReparsedOnHost(node, tag)) {
					if te := tag.TypeExpression(); te != nil {
						b.visitExpression(te.Type(), earlierHostedScope)
					}
				}
			case ast.KindJSDocReturnTag, ast.KindJSDocSatisfiesTag:
				if earlierDoc && !standalone {
					if te := tag.TypeExpression(); te != nil {
						b.visitExpression(te.Type(), earlierHostedScope)
					}
				}
			case ast.KindJSDocThisTag:
				if earlierDoc && !standalone {
					if te := tag.AsJSDocThisTag().TypeExpression; te != nil {
						b.visitExpression(te.Type(), earlierHostedScope)
					}
				}
			case ast.KindJSDocImplementsTag:
				if earlierDoc && !standalone {
					if cn := tag.ClassName(); cn != nil {
						b.visitExpression(cn, earlierHostedScope)
					}
				}
			}
		}
	}
}
