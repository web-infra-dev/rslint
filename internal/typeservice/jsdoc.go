package typeservice

import (
	"cmp"
	"iter"
	"slices"
	"sort"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/api/encoder"
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
)

func documentation(c *checker.Checker, declarations []*ast.Node, active map[*ast.Symbol]bool) DisplayParts {
	var single [1]*ast.Node
	declarations = documentationDeclarations(declarations, &single)
	var parts DisplayParts
	var comments []DisplayParts
	for _, decl := range declarations {
		nodes := jsDocCommentNodes(decl)
		if decl.Kind == ast.KindJSDocParameterTag || decl.Kind == ast.KindJSDocPropertyTag {
			nodes = []*ast.Node{decl}
		}
		if isJSDocTypeAlias(decl) {
			nodes = []*ast.Node{decl, decl.Parent}
		}
		if isJSDocOverloadSignature(decl) && decl.Parent.Parent != nil {
			nodes = []*ast.Node{decl.Parent.Parent}
		}
		for _, node := range nodes {
			var inheritDoc *ast.Node
			if node.Kind == ast.KindJSDoc {
				tags := docTags(node)
				if !isJSDocTypeAlias(decl) && belongsToTypeAlias(tags) {
					continue
				}
				if index := slices.IndexFunc(tags, isInheritDoc); index >= 0 {
					inheritDoc = tags[index]
				}
			}
			if node.CommentList() == nil && inheritDoc == nil {
				continue
			}
			comment := commentParts(c, node)
			if inheritDoc != nil {
				comment = append(comment, commentParts(c, inheritDoc)...)
			}
			if !slices.ContainsFunc(comments, func(existing DisplayParts) bool {
				return slices.EqualFunc(existing, comment, func(a, b DisplayPart) bool {
					return a.Text == b.Text && a.Kind == b.Kind
				})
			}) {
				comments = append(comments, comment)
			}
		}
	}
	for i, comment := range comments {
		if i > 0 {
			parts = append(parts, DisplayPart{Kind: "lineBreak", Text: "\n"})
		}
		parts = append(parts, comment...)
	}
	if c != nil && (len(parts) == 0 || hasInheritDoc(declarations)) {
		for _, inherited := range inheritedDeclarations(c, declarations, active, false, documentation) {
			if len(parts) != 0 {
				inherited = append(inherited, DisplayPart{Kind: "lineBreak", Text: "\n"})
			}
			parts = append(inherited, parts...)
		}
	}
	return parts
}

func jsDocTags(c *checker.Checker, declarations []*ast.Node, active map[*ast.Symbol]bool) JSDocTags {
	var single [1]*ast.Node
	declarations = documentationDeclarations(declarations, &single)
	var tags JSDocTags
	for _, decl := range declarations {
		nodes := declarationTags(decl)
		if !belongsToTypeAlias(nodes) {
			tags = appendTags(c, tags, nodes)
		}
	}
	if c != nil && (len(tags) == 0 || hasInheritDoc(declarations)) {
		for _, inherited := range inheritedDeclarations(c, declarations, active, true, jsDocTags) {
			tags = append(inherited, tags...)
		}
	}
	return tags
}

// Direct and inherited documentation must see the same authored declarations.
// The caller's slot avoids allocating a slice for a single signature or property.
func documentationDeclarations(declarations []*ast.Node, single *[1]*ast.Node) []*ast.Node {
	switch len(declarations) {
	case 0:
		return nil
	case 1:
		if declarations[0] == nil {
			return nil
		}
		single[0] = sourceJSDocDeclaration(declarations[0])
		return single[:]
	}
	unique := make([]*ast.Node, 0, len(declarations))
	seen := make(map[*ast.Node]bool, len(declarations))
	for _, declaration := range declarations {
		if declaration == nil {
			continue
		}
		declaration = sourceJSDocDeclaration(declaration)
		if !seen[declaration] {
			seen[declaration] = true
			unique = append(unique, declaration)
		}
	}
	return unique
}

// The parser attaches comments to their syntax owners. A variable declaration
// and its initializer may share the variable statement's comment. Earlier
// blocks on one owner contribute only JavaScript overload tags.
func jsDocCommentNodes(decl *ast.Node) []*ast.Node {
	var nodes []*ast.Node
	collect := func(docs []*ast.Node) {
		for i, doc := range docs {
			tags := docTags(doc)
			if i != len(docs)-1 {
				for _, tag := range tags {
					if tag.Kind == ast.KindJSDocOverloadTag {
						nodes = append(nodes, tag)
					}
				}
			} else if doc.Parent != nil && doc.Parent.Kind == ast.KindParenthesizedExpression && doc.Parent != decl &&
				slices.ContainsFunc(tags, isJSDocTypeAssertion) {
				for _, tag := range tags {
					if !isJSDocTypeAssertion(tag) {
						nodes = append(nodes, tag)
					}
				}
			} else {
				nodes = append(nodes, doc)
			}
		}
	}
	if ast.IsVariableLike(decl) && ast.HasInitializer(decl) {
		if initializer := decl.Initializer(); initializer != nil {
			collect(initializer.JSDoc(nil))
		}
	}
	for node := decl; node != nil && node.Parent != nil; node = ast.GetNextJSDocCommentLocation(node) {
		collect(node.JSDoc(nil))
		if node.Kind == ast.KindParameter || node.Kind == ast.KindTypeParameter {
			nodes = append(nodes, parameterTags(node)...)
			break
		}
	}
	return nodes
}

func isJSDocTypeAssertion(tag *ast.Node) bool {
	return tag.Kind == ast.KindJSDocTypeTag || tag.Kind == ast.KindJSDocSatisfiesTag
}

func parameterTags(parameter *ast.Node) []*ast.Node {
	var matches []*ast.Node
	name := parameter.Name()
	tags := declarationTags(parameter.Parent)
	if parameter.Kind == ast.KindTypeParameter {
		if name == nil {
			return matches
		}
		for _, tag := range tags {
			if tag.Kind == ast.KindJSDocTemplateTag && slices.ContainsFunc(tag.TypeParameters(), func(decl *ast.Node) bool {
				declName := decl.Name()
				return declName != nil && declName.Text() == name.Text()
			}) {
				matches = append(matches, tag)
			}
		}
		return matches
	}
	if !ast.IsIdentifier(name) {
		position := slices.Index(parameter.Parent.Parameters(), parameter)
		for _, tag := range tags {
			if tag.Kind == ast.KindJSDocParameterTag {
				if position == 0 {
					return []*ast.Node{tag}
				}
				position--
			}
		}
		return nil
	}
	for _, tag := range tags {
		if tag.Kind == ast.KindJSDocParameterTag && ast.IsIdentifier(tag.Name()) && tag.Name().Text() == name.Text() {
			matches = append(matches, tag)
		}
	}
	return matches
}

func declarationTags(decl *ast.Node) []*ast.Node {
	var tags []*ast.Node
	for _, node := range jsDocCommentNodes(decl) {
		if node.Kind == ast.KindJSDoc {
			tags = append(tags, docTags(node)...)
		} else {
			tags = append(tags, node)
		}
	}
	return tags
}

func docTags(node *ast.Node) []*ast.Node {
	if list := node.AsJSDoc().Tags; list != nil {
		return list.Nodes
	}
	return nil
}

// tsgo binds reparsed declarations and encodes their authored JSDoc separately.
// Keep their indices in the existing node table. Only a queried JS file needs them.
type jsDocIndices struct {
	source, bound []uint32
}

var jsDocIndicesKey = ast.NewSourceFileDataKey[*jsDocIndices]()

func fileJSDocIndices(file *ast.SourceFile, table *encoder.NodeIndexTable) *jsDocIndices {
	return file.GetOrComputeData(jsDocIndicesKey, func(*ast.SourceFile) *jsDocIndices {
		var indices jsDocIndices
		// The encoder also visits a shared comment on generated aliases. Keep
		// its handles only when the comment is visited on its actual parent.
		pending := make(map[*ast.Node]bool)
		inDoc, authored := false, false
		for i, n := range table.Nodes {
			if n == nil {
				continue
			}
			if n.Flags&ast.NodeFlagsHasJSDoc != 0 {
				for _, doc := range n.JSDoc(file) {
					if doc.Parent == n && doc.Flags&ast.NodeFlagsReparsed == 0 {
						pending[doc] = true
					}
				}
			}
			if n.Kind == ast.KindJSDoc {
				inDoc = n.Flags&ast.NodeFlagsReparsed == 0
				authored = pending[n]
				delete(pending, n)
			} else if n.Flags&ast.NodeFlagsJSDoc == 0 || n.Flags&ast.NodeFlagsReparsed != 0 {
				inDoc = false
			}
			if inDoc && authored {
				indices.source = append(indices.source, uint32(i))
			} else if !inDoc && n.Flags&ast.NodeFlagsReparsed != 0 {
				indices.bound = append(indices.bound, uint32(i))
			}
		}
		order := func(i, j uint32) int {
			return cmp.Compare(jsDocLookupPos(table.Nodes[i]), jsDocLookupPos(table.Nodes[j]))
		}
		slices.SortStableFunc(indices.source, order)
		slices.SortStableFunc(indices.bound, order)
		return &indices
	})
}

func jsDocLookupPos(node *ast.Node) int {
	if isJSDocOverloadSignature(node) {
		return node.Parent.TagName().Pos()
	}
	return node.Pos()
}

func jsDocAtPosition(indices []uint32, table *encoder.NodeIndexTable, pos int) []uint32 {
	end := sort.Search(len(indices), func(i int) bool { return jsDocLookupPos(table.Nodes[indices[i]]) > pos })
	start := end
	for start > 0 && jsDocLookupPos(table.Nodes[indices[start-1]]) == pos {
		start--
	}
	return indices[start:end]
}

func jsDocNodeIndex(node *ast.Node, file *ast.SourceFile, table *encoder.NodeIndexTable) uint32 {
	indices := fileJSDocIndices(file, table)
	candidates := jsDocAtPosition(indices.source, table, jsDocLookupPos(node))
	var match uint32
	for i := len(candidates) - 1; i >= 0; i-- {
		idx := candidates[i]
		source := table.Nodes[idx]
		if source == node || node.Flags&ast.NodeFlagsReparsed != 0 && isSourceJSDocNode(source, node) {
			return idx
		}
		// Descendants of a deep clone keep their source flags.
		if match == 0 && source.Kind == node.Kind && source.Loc == node.Loc {
			match = idx
		}
	}
	return match
}

func boundJSDocDeclaration(source *ast.Node) *ast.Node {
	if source.Flags&ast.NodeFlagsJavaScriptFile != 0 {
		file := ast.GetSourceFileOfNode(source)
		if file == nil {
			return nil
		}
		table := encoder.GetNodeIndexTable(file)
		indices := fileJSDocIndices(file, table)
		for _, idx := range jsDocAtPosition(indices.bound, table, jsDocLookupPos(source)) {
			if node := table.Nodes[idx]; isSourceJSDocNode(source, node) {
				return node
			}
		}
	}
	return nil
}

func boundJSDocSymbol(source *ast.Node) *ast.Symbol {
	if reparsed := ast.GetReparsedNodeForNode(source); reparsed != source {
		if sym := reparsed.Symbol(); sym != nil {
			return sym
		}
	}
	// tsgo reparses `@overload` tags into function/method/constructor declarations
	// whose symbol is the host function (not TypeScript 6's synthetic `__type`
	// literal symbol), so do not misreport the host function symbol here.
	if isJSDocOverloadSignature(source) {
		return nil
	}
	bound := boundJSDocDeclaration(source)
	if bound == nil {
		return nil
	}
	// Array JSDocTypeLiteral (`@typedef {Object[]}`) reparses to
	// ArrayTypeNode(ElementType: TypeLiteralNode) at the same Loc; the
	// __type symbol lives on the inner TypeLiteralNode.
	if source.Kind == ast.KindJSDocTypeLiteral && bound.Kind == ast.KindArrayType {
		if elem := bound.AsArrayTypeNode().ElementType; elem != nil {
			bound = elem
		}
	}
	return bound.Symbol()
}

func isJSDocOverloadSignature(node *ast.Node) bool {
	return node.Kind == ast.KindJSDocSignature && node.Parent != nil && node.Parent.Kind == ast.KindJSDocOverloadTag
}

func sourceJSDocDeclaration(node *ast.Node) *ast.Node {
	// Children cloned under a generated import can keep only the JSDoc flag.
	if node.Flags&ast.NodeFlagsReparsed != 0 || node.Flags&ast.NodeFlagsJSDoc != 0 && node.Flags&ast.NodeFlagsJavaScriptFile != 0 {
		file := ast.GetSourceFileOfNode(node)
		if file == nil {
			return node
		}
		table := encoder.GetNodeIndexTable(file)
		if index := jsDocNodeIndex(node, file, table); index != 0 {
			return table.Nodes[index]
		}
	}
	return node
}

// tsgo binds JSDoc parameters on generated declarations. The authored nodes
// retain the enclosing JS scope, including locals of the documented function.
func jsDocLocalScopes(location *ast.Node, resolveTemplateNames bool) iter.Seq2[*ast.Node, ast.SymbolTable] {
	return func(yield func(*ast.Node, ast.SymbolTable) bool) {
		for n := location; n != nil && n.Flags&ast.NodeFlagsJSDoc != 0; n = n.Parent {
			var bound *ast.Node
			switch n.Kind {
			case ast.KindJSDocSignature, ast.KindJSDocCallbackTag, ast.KindJSDocTypedefTag:
				bound = boundJSDocDeclaration(n)
			case ast.KindJSDocTemplateTag:
				// resolveName uses the first alias in the enclosing comment.
				// getSymbolsInScope only walks the template's syntactic parents.
				if resolveTemplateNames && n.Parent != nil && n.Parent.Kind == ast.KindJSDoc {
					tags := docTags(n.Parent)
					if i := slices.IndexFunc(tags, isJSDocTypeAlias); i >= 0 {
						bound = boundJSDocDeclaration(tags[i])
					}
				}
			default:
				if n.LocalsContainerData() != nil {
					bound = ast.GetReparsedNodeForNode(n)
				}
			}
			if bound != nil && bound != n && bound.Locals().Len() > 0 && !yield(n, bound.Locals()) {
				return
			}
		}
	}
}

// scopeAnchor walks past unbound JSDoc container declarations (such as
// KindModuleDeclaration synthesized for `@typedef A.B` / `@callback A.B` or
// unbound JSDoc ClassExpression) without skipping bound reparsed JSDoc nodes
// or returning nil for a non-nil location.
func scopeAnchor(location *ast.Node) *ast.Node {
	if location == nil {
		return nil
	}
	anchor := location
	for cur := location; cur != nil && cur.Flags&ast.NodeFlagsJSDoc != 0; cur = cur.Parent {
		if isUnboundScopeContainer(cur) && cur.Parent != nil {
			anchor = cur.Parent
		}
	}
	return anchor
}

func resolveName(c *checker.Checker, name string, location *ast.Node, meaning ast.SymbolFlags, excludeGlobals bool) *ast.Symbol {
	for source, locals := range jsDocLocalScopes(location, meaning&ast.SymbolFlagsTypeParameter != 0) {
		if local := locals.Get(name); visibleJSDocLocal(local, meaning) {
			// Name resolution inside a parameter or return annotation sees
			// type parameters. Value parameters are visible on the signature itself.
			if source.Kind == ast.KindJSDocSignature && source != location && local.Flags()&ast.SymbolFlagsVariable != 0 {
				continue
			}
			// Inside a written function, mapped or conditional type, let the
			// checker decide whether this local is visible at the exact location.
			if source.Kind != ast.KindJSDocSignature && !ast.IsJSDocTag(source) &&
				c.ResolveName(name, ast.GetReparsedNodeForNode(location), meaning, excludeGlobals) != local {
				continue
			}
			return local
		}
	}
	anchor := scopeAnchor(location)
	if anchor != nil && isUnboundScopeContainer(anchor) {
		return nil
	}
	return c.ResolveName(name, anchor, meaning, excludeGlobals)
}

func symbolsInScope(c *checker.Checker, location *ast.Node, meaning ast.SymbolFlags) []*ast.Symbol {
	anchor := scopeAnchor(location)
	if anchor == nil || isUnboundScopeContainer(anchor) {
		return nil
	}
	symbols := c.GetSymbolsInScope(anchor, meaning)
	var inner ast.SymbolTable
	for _, locals := range jsDocLocalScopes(location, false) {
		for name, sym := range locals.All() {
			if visibleJSDocLocal(sym, meaning) && inner.Get(name) == nil {
				if inner == nil {
					inner = ast.NewSymbolTable()
				}
				inner.Set(name, sym)
			}
		}
	}
	if inner.Len() > 0 {
		symbols = slices.DeleteFunc(symbols, func(sym *ast.Symbol) bool { return inner.Get(sym.Name()) != nil })
		symbols = slices.AppendSeq(symbols, inner.Values())
	}
	slices.SortFunc(symbols, c.CompareSymbols)
	return symbols
}

func visibleJSDocLocal(symbol *ast.Symbol, meaning ast.SymbolFlags) bool {
	return symbol != nil && symbol.Name() != ast.InternalSymbolNameThis && symbol.CombinedLocalAndExportSymbolFlags()&meaning != 0
}

func isSourceJSDocNode(source, node *ast.Node) bool {
	if isJSDocOverloadSignature(source) {
		// The native overload declaration uses just the @overload tag name's range.
		if ast.IsFunctionLike(node) && node.Loc == source.Parent.TagName().Loc {
			return true
		}
	}
	if source.Loc != node.Loc {
		return false
	}
	if source.Kind == node.Kind {
		return true
	}
	switch source.Kind {
	case ast.KindJSDocTypedefTag, ast.KindJSDocCallbackTag:
		return node.Kind == ast.KindJSTypeAliasDeclaration
	case ast.KindJSDocImportTag:
		return node.Kind == ast.KindJSImportDeclaration
	case ast.KindJSDocPropertyTag, ast.KindJSDocParameterTag:
		return node.Kind == ast.KindPropertySignature || node.Kind == ast.KindParameter
	case ast.KindJSDocSignature:
		return node.Kind == ast.KindFunctionType
	case ast.KindJSDocTypeLiteral:
		return node.Kind == ast.KindTypeLiteral || node.Kind == ast.KindArrayType
	}
	return false
}

func isJSDocTypeAlias(tag *ast.Node) bool {
	return tag.Kind == ast.KindJSDocTypedefTag || tag.Kind == ast.KindJSDocCallbackTag
}

func belongsToTypeAlias(tags []*ast.Node) bool {
	return slices.ContainsFunc(tags, isJSDocTypeAlias) && !slices.ContainsFunc(tags, func(tag *ast.Node) bool {
		return tag.Kind == ast.KindJSDocParameterTag || tag.Kind == ast.KindJSDocReturnTag
	})
}

func isInheritDoc(tag *ast.Node) bool {
	name := tag.TagName().Text()
	// cspell:ignore inheritdoc
	return name == "inheritDoc" || name == "inheritdoc"
}

func hasInheritDoc(declarations []*ast.Node) bool {
	return slices.ContainsFunc(declarations, func(decl *ast.Node) bool {
		return slices.ContainsFunc(declarationTags(decl), isInheritDoc)
	})
}

func inheritedDeclarations[T ~[]E, E any](c *checker.Checker, declarations []*ast.Node, active map[*ast.Symbol]bool, tags bool, read func(*checker.Checker, []*ast.Node, map[*ast.Symbol]bool) T) []T {
	var result []T
	seen := make(map[*ast.Symbol]bool)
	for _, declaration := range declarations {
		owner, member := declaration.Parent, declaration.Symbol()
		if owner == nil || member == nil {
			continue
		}
		if owner.Kind == ast.KindConstructor {
			owner = owner.Parent
		}
		if owner == nil || !ast.IsClassOrInterfaceLike(owner) {
			continue
		}
		bases := ast.GetExtendsHeritageClauseElements(owner)
		if ast.IsClassLike(owner) {
			bases = append(slices.Clip(bases), ast.GetImplementsHeritageClauseElements(owner)...)
		}
		accessor := declaration.Kind == ast.KindGetAccessor || declaration.Kind == ast.KindSetAccessor
		for _, base := range bases {
			t := c.GetTypeAtLocation(base)
			if t == nil {
				continue
			}
			if ast.HasStaticModifier(declaration) && t.Symbol() != nil {
				t = c.GetTypeOfSymbol(t.Symbol())
			}
			symbol := c.GetPropertyOfType(t, member.Name())
			if symbol == nil || seen[symbol] {
				continue
			}
			seen[symbol] = true
			baseDeclarations, _ := symbolDeclarations(symbol, false)
			if !accessor && tags && len(baseDeclarations) != 1 {
				continue
			}
			if active[symbol] {
				break
			}
			active[symbol] = true
			var parts T
			if accessor {
				matching := slices.DeleteFunc(slices.Clone(baseDeclarations), func(decl *ast.Node) bool {
					return decl.Kind != declaration.Kind
				})
				parts = read(c, matching, active)
			}
			if len(parts) == 0 {
				parts = read(c, baseDeclarations, active)
			}
			result = append(result, parts)
			delete(active, symbol)
			break
		}
	}
	return result
}

func appendTags(c *checker.Checker, result JSDocTags, tags []*ast.Node) JSDocTags {
	for _, tag := range tags {
		result = append(result, JSDocTag{Name: tag.TagName().Text(), Text: tagParts(c, tag)})
		if (tag.Kind == ast.KindJSDocParameterTag || tag.Kind == ast.KindJSDocPropertyTag) && tag.AsJSDocParameterOrPropertyTag().IsNameFirst {
			expression := tag.AsJSDocParameterOrPropertyTag().TypeExpression
			if expression != nil {
				if typ := expression.Type(); typ != nil && typ.Kind == ast.KindJSDocTypeLiteral {
					result = appendTags(c, result, typ.AsJSDocTypeLiteral().JSDocPropertyTags)
				}
			}
		}
	}
	return result
}

func tagParts(c *checker.Checker, tag *ast.Node) DisplayParts {
	var node *ast.Node
	kind := "text"
	switch tag.Kind {
	case ast.KindJSDocThrowsTag:
		node = tag.AsJSDocThrowsTag().TypeExpression
	case ast.KindJSDocImplementsTag:
		node = tag.AsJSDocImplementsTag().ClassName
	case ast.KindJSDocAugmentsTag:
		node = tag.AsJSDocAugmentsTag().ClassName
	case ast.KindJSDocTypeTag:
		node = tag.AsJSDocTypeTag().TypeExpression
	case ast.KindJSDocSatisfiesTag:
		node = tag.AsJSDocSatisfiesTag().TypeExpression
	case ast.KindJSDocSeeTag:
		node = tag.AsJSDocSeeTag().NameExpression
	case ast.KindJSDocTypedefTag, ast.KindJSDocCallbackTag:
		node, kind = tag.Name(), "aliasName"
	case ast.KindJSDocParameterTag:
		node, kind = tag.Name(), "parameterName"
	case ast.KindJSDocPropertyTag:
		node, kind = tag.Name(), "propertyName"
	case ast.KindJSDocTemplateTag:
		var parts DisplayParts
		if constraint := tag.AsJSDocTemplateTag().Constraint; constraint != nil {
			parts = append(parts, DisplayPart{Kind: "text", Text: scanner.GetTextOfNode(constraint)})
		}
		for i, parameter := range tag.TypeParameters() {
			if i > 0 {
				parts = append(parts, DisplayPart{Kind: "punctuation", Text: ","})
			}
			if len(parts) != 0 {
				parts = append(parts, DisplayPart{Kind: "space", Text: " "})
			}
			parts = append(parts, DisplayPart{Kind: "typeParameterName", Text: scanner.GetTextOfNode(parameter)})
		}
		if comment := commentParts(c, tag); len(comment) != 0 {
			parts = append(parts, DisplayPart{Kind: "space", Text: " "})
			parts = append(parts, comment...)
		}
		return parts
	}
	comment := commentParts(c, tag)
	if node == nil {
		return comment
	}
	name := scanner.GetTextOfNode(node)
	if len(comment) == 0 {
		return DisplayParts{{Kind: "text", Text: name}}
	}
	if name == "http" || name == "https" {
		return append(DisplayParts{{Kind: "text", Text: name}}, comment...)
	}
	return append(DisplayParts{{Kind: kind, Text: name}, {Kind: "space", Text: " "}}, comment...)
}

func commentParts(c *checker.Checker, node *ast.Node) DisplayParts {
	var parts DisplayParts
	for _, comment := range node.Comments() {
		switch comment.Kind {
		case ast.KindJSDocText:
			parts = append(parts, DisplayPart{Kind: "text", Text: comment.Text()})
		case ast.KindJSDocLink, ast.KindJSDocLinkCode, ast.KindJSDocLinkPlain:
			parts = append(parts, linkParts(c, comment)...)
		}
	}
	return parts
}

func linkParts(c *checker.Checker, link *ast.Node) DisplayParts {
	kind := "link"
	switch link.Kind {
	case ast.KindJSDocLinkCode:
		kind = "linkcode"
	case ast.KindJSDocLinkPlain:
		kind = "linkplain"
	}
	parts := DisplayParts{{Kind: "link", Text: "{@" + kind + " "}}
	name, text := link.Name(), link.Text()
	if name == nil {
		if text != "" {
			parts = append(parts, DisplayPart{Kind: "linkText", Text: text})
		}
	} else {
		suffix := linkNameSuffix(text)
		nameText, label := scanner.GetTextOfNode(name)+text[:suffix], text[suffix:]
		if rest, found := strings.CutPrefix(label, "|"); found {
			label = strings.TrimLeft(rest, " ")
		}
		if target := linkTarget(c, name); target != nil {
			parts = append(parts, DisplayPart{Kind: "linkName", Text: nameText, Target: target})
			if label != "" {
				parts = append(parts, DisplayPart{Kind: "linkText", Text: label})
			}
		} else {
			if suffix == 0 || strings.HasPrefix(text[suffix:], "|") && !strings.HasSuffix(nameText, " ") {
				nameText += " "
			}
			parts = append(parts, DisplayPart{Kind: "linkText", Text: nameText + label})
		}
	}
	return append(parts, DisplayPart{Kind: "link", Text: "}"})
}

func linkNameSuffix(text string) int {
	switch {
	case strings.HasPrefix(text, "://"):
		if bar := strings.IndexByte(text, '|'); bar >= 0 {
			return bar
		}
		return len(text)
	case strings.HasPrefix(text, "()"):
		return 2
	case strings.HasPrefix(text, "<"):
		depth := 0
		for i := range len(text) {
			switch text[i] {
			case '<':
				depth++
			case '>':
				depth--
				if depth == 0 {
					return i + 1
				}
			}
		}
	}
	return 0
}

func linkTarget(c *checker.Checker, name *ast.Node) *DisplayPartTarget {
	if c == nil {
		return nil
	}
	symbol := c.GetSymbolAtLocation(name)
	if symbol == nil {
		return nil
	}
	symbol = c.SkipAlias(symbol)
	declaration := symbolTargetDeclaration(symbol)
	if declaration == nil {
		return nil
	}
	declaration = sourceJSDocDeclaration(declaration)
	file := ast.GetSourceFileOfNode(declaration)
	if file == nil {
		return nil
	}
	positions := file.GetPositionMap()
	start := positions.UTF8ToUTF16(scanner.GetTokenPosOfNode(declaration, file, false))
	end := positions.UTF8ToUTF16(declaration.End())
	length := uint32(0)
	if end > start {
		length = uint32(end - start)
	}
	return &DisplayPartTarget{File: file.FileName().AsString(), Start: uint32(start), Length: length}
}

// jsDocHeritageEntityName reports whether node is an entity name (or right-hand
// identifier of one) inside a JSDoc @extends/@augments/@implements tag's
// ClassName TypeReference. tsgo parses those tags as TypeReference rather than
// ExpressionWithTypeArguments, so symbol/type queries need heritage-aware
// handling for namespace prefixes, value-only constructors, index-signature
// members, and unresolved names.
func jsDocHeritageEntityName(node *ast.Node) (entity *ast.Node, tag *ast.Node, isOuterName bool) {
	if node == nil || (node.Kind != ast.KindIdentifier && node.Kind != ast.KindQualifiedName) {
		return nil, nil, false
	}
	for node.Parent != nil && ast.IsRightSideOfQualifiedNameOrPropertyAccess(node) {
		node = node.Parent
	}
	cur := node
	for cur.Parent != nil && cur.Parent.Kind == ast.KindQualifiedName {
		cur = cur.Parent
	}
	if cur.Parent == nil || cur.Parent.Kind != ast.KindTypeReference ||
		cur.Parent.AsTypeReferenceNode().TypeName != cur {
		return nil, nil, false
	}
	tag = cur.Parent.Parent
	if tag == nil || (tag.Kind != ast.KindJSDocAugmentsTag && tag.Kind != ast.KindJSDocImplementsTag) {
		return nil, nil, false
	}
	return node, tag, node == cur
}

type jsDocHeritageOptions struct {
	strictNullChecks         bool
	noUncheckedIndexedAccess bool
}

// isDefaultedAssignmentDeclaration mirrors TypeScript 6's
// getAssignmentDeclarationKind(expr) !== None for `lhs = lhs || rhs` and
// `lhs = lhs ?? rhs` assignments. Prototype and CommonJS export assignments
// are only recognized in JS files, whereas ordinary property assignments
// (including through literal element accesses like `api["my-lib"].Widget`)
// apply in both JS and TS files.
func isDefaultedAssignmentDeclaration(expr *ast.Node) bool {
	if expr == nil || expr.Kind != ast.KindBinaryExpression {
		return false
	}
	bin := expr.AsBinaryExpression()
	if bin.OperatorToken == nil || bin.OperatorToken.Kind != ast.KindEqualsToken ||
		bin.Left == nil || !ast.IsAccessExpression(bin.Left) {
		return false
	}
	isJS := ast.IsInJSFile(expr)
	lhs := bin.Left
	if lhs.Expression() == nil {
		return false
	}
	if lhs.Expression().Kind == ast.KindThisKeyword {
		return isJS
	}
	if ast.IsModuleExportsAccessExpression(lhs) {
		return isJS
	}
	if !ast.IsBindableStaticNameExpression(lhs.Expression(), true /*excludeThisKeyword*/) {
		return false
	}
	if ast.IsPrototypeAccess(lhs.Expression()) {
		return isJS
	}
	nextToLast := lhs
	for nextToLast.Expression() != nil && !ast.IsIdentifier(nextToLast.Expression()) {
		nextToLast = nextToLast.Expression()
	}
	if id := nextToLast.Expression(); id != nil && ast.IsIdentifier(id) {
		isExportsRoot := id.Text() == "exports"
		if !isExportsRoot && id.Text() == "module" && ast.IsAccessExpression(nextToLast) {
			if name := ast.GetElementOrPropertyAccessName(nextToLast); name != nil && name.Text() == "exports" {
				isExportsRoot = true
			}
		}
		if isExportsRoot && ast.IsBindableStaticAccessExpression(lhs, false /*excludeThisKeyword*/) {
			return isJS
		}
	}
	return ast.IsBindableStaticNameExpression(lhs, true /*excludeThisKeyword*/) ||
		(ast.IsElementAccessExpression(lhs) && ast.IsDynamicName(lhs))
}

// effectiveJSDocHost mirrors TypeScript 6's getEffectiveJSDocHost for checking
// whether a JSDoc @extends/@augments tag is attached to a class-like host.
func effectiveJSDocHost(node *ast.Node) *ast.Node {
	jsDoc := ast.GetJSDocRoot(node)
	if jsDoc == nil || jsDoc.Parent == nil {
		return nil
	}
	host := jsDoc.Parent
	jsDocs := host.JSDoc(nil)
	if len(jsDocs) == 0 || jsDocs[len(jsDocs)-1] != jsDoc {
		return nil
	}
	if host.Kind == ast.KindExpressionStatement {
		expr := host.Expression()
		if expr != nil && expr.Kind == ast.KindBinaryExpression {
			bin := expr.AsBinaryExpression()
			if bin.OperatorToken != nil {
				if isDefaultedAssignmentDeclaration(expr) &&
					bin.Right != nil && bin.Right.Kind == ast.KindBinaryExpression {
					rhs := bin.Right.AsBinaryExpression()
					if rhs.OperatorToken != nil &&
						(rhs.OperatorToken.Kind == ast.KindBarBarToken || rhs.OperatorToken.Kind == ast.KindQuestionQuestionToken) {
						return rhs.Right
					}
				}
				if bin.OperatorToken.Kind == ast.KindEqualsToken {
					return ast.GetRightMostAssignedExpression(expr)
				}
			}
		}
	}
	switch host.Kind {
	case ast.KindVariableStatement:
		if list := host.AsVariableStatement().DeclarationList; list != nil {
			if decls := list.AsVariableDeclarationList().Declarations; decls != nil && len(decls.Nodes) > 0 {
				if init := decls.Nodes[0].Initializer(); init != nil {
					return init
				}
				return decls.Nodes[0]
			}
		}
	case ast.KindPropertyDeclaration, ast.KindPropertyAssignment:
		if init := host.Initializer(); init != nil {
			return init
		}
	}
	return host
}

func canResolveJSDocHeritageIdentifierAsValue(tag *ast.Node, isOuter bool) bool {
	if !isOuter {
		return true
	}
	if tag == nil || tag.Kind != ast.KindJSDocAugmentsTag {
		return false
	}
	host := effectiveJSDocHost(tag)
	return host != nil && ast.IsClassLike(host)
}

func isResolvedJSDocHeritageSymbol(c *checker.Checker, sym *ast.Symbol) bool {
	return sym != nil && !c.IsUnknownSymbol(sym) && sym.CheckFlags()&ast.CheckFlagsUnresolved == 0
}

func safeTypeOfSymbolAtLocation(c *checker.Checker, sym *ast.Symbol, location *ast.Node) *checker.Type {
	if sym == nil || (sym.Flags()&ast.SymbolFlagsAlias != 0 && !canResolveAlias(c, sym)) {
		return c.GetErrorType()
	}
	return c.GetTypeOfSymbolAtLocation(sym, location)
}

// safeTypeOfPropertySymbol matches checkPropertyAccessExpressionOrQualifiedName
// (which calls c.getTypeOfSymbol rather than GetTypeOfSymbolAtLocation), keeping
// optional property missing/undefined types intact under exactOptionalPropertyTypes.
func safeTypeOfPropertySymbol(c *checker.Checker, sym *ast.Symbol) *checker.Type {
	if sym == nil || (sym.Flags()&ast.SymbolFlagsAlias != 0 && !canResolveAlias(c, sym)) {
		return c.GetErrorType()
	}
	return checker.Checker_getTypeOfSymbol(c, sym)
}

// nonNullJSDocReceiverType mirrors checker.checkNonNullType without emitting
// diagnostics: under strictNullChecks, `unknown` yields the error type (rather
// than `{}`), and only actually nullable types have null/undefined stripped so
// unconstrained type parameters are not narrowed to `T & {}`.
func nonNullJSDocReceiverType(c *checker.Checker, t *checker.Type, strictNullChecks bool) *checker.Type {
	if t == nil {
		return c.GetErrorType()
	}
	if strictNullChecks && t.Flags()&checker.TypeFlagsUnknown != 0 {
		return c.GetErrorType()
	}
	if c.IsNullableType(t) {
		nonNullable := c.GetNonNullableType(t)
		if nonNullable.Flags()&(checker.TypeFlagsNullable|checker.TypeFlagsNever) != 0 {
			return c.GetErrorType()
		}
		return nonNullable
	}
	return t
}

// jsDocHeritageEntityType resolves the expression type of a non-outer prefix
// inside a JSDoc heritage qualified name, including nullable receivers and
// index-signature members without a declaration (mapped types, unions,
// intersections).
func jsDocHeritageEntityType(c *checker.Checker, entity *ast.Node, opts jsDocHeritageOptions) *checker.Type {
	if entity == nil {
		return c.GetErrorType()
	}
	switch entity.Kind {
	case ast.KindIdentifier:
		sym := jsDocHeritageSymbol(c, entity, opts)
		return safeTypeOfSymbolAtLocation(c, sym, entity)
	case ast.KindQualifiedName:
		qn := entity.AsQualifiedName()
		leftType := jsDocHeritageEntityType(c, qn.Left, opts)
		if leftType == nil || leftType == c.GetErrorType() {
			return c.GetErrorType()
		}
		if leftType.Flags()&checker.TypeFlagsAny != 0 {
			return leftType
		}
		nonNullLeft := nonNullJSDocReceiverType(c, leftType, opts.strictNullChecks)
		if nonNullLeft == c.GetErrorType() {
			return c.GetErrorType()
		}
		if prop := c.GetPropertyOfType(nonNullLeft, qn.Right.Text()); isResolvedJSDocHeritageSymbol(c, prop) {
			return safeTypeOfPropertySymbol(c, prop)
		}
		if info := checker.Checker_getApplicableIndexInfoForName(c, nonNullLeft, qn.Right.Text()); info != nil {
			valType := info.ValueType()
			if opts.noUncheckedIndexedAccess {
				valType = checker.Checker_getNullableType(c, valType, checker.TypeFlagsUndefined)
			}
			return valType
		}
		return c.GetErrorType()
	}
	return c.GetErrorType()
}

func jsDocHeritageSymbol(c *checker.Checker, native *ast.Node, opts jsDocHeritageOptions) *ast.Symbol {
	sym := c.GetSymbolAtLocation(native)
	entity, tag, isOuter := jsDocHeritageEntityName(native)
	if entity == nil {
		return sym
	}
	if isResolvedJSDocHeritageSymbol(c, sym) {
		return sym
	}
	switch entity.Kind {
	case ast.KindIdentifier:
		meaning := ast.SymbolFlagsAlias
		if canResolveJSDocHeritageIdentifierAsValue(tag, isOuter) {
			meaning |= ast.SymbolFlagsValue
		}
		if valSym := resolveName(c, entity.Text(), entity, meaning, false); isResolvedJSDocHeritageSymbol(c, valSym) {
			return valSym
		}
	case ast.KindQualifiedName:
		qn := entity.AsQualifiedName()
		leftType := jsDocHeritageEntityType(c, qn.Left, opts)
		if leftType != nil && leftType != c.GetErrorType() {
			nonNullLeft := nonNullJSDocReceiverType(c, leftType, opts.strictNullChecks)
			if nonNullLeft == c.GetErrorType() {
				return nil
			}
			if prop := c.GetPropertyOfType(nonNullLeft, qn.Right.Text()); isResolvedJSDocHeritageSymbol(c, prop) {
				return prop
			}
			if indexSym := checker.Checker_getApplicableIndexSymbol(c, leftType, checker.Checker_getStringLiteralType(c, qn.Right.Text())); isResolvedJSDocHeritageSymbol(c, indexSym) {
				return indexSym
			}
		}
	}
	return nil
}

func isUnresolvedIntrinsicType(t *checker.Type) bool {
	return t != nil && t.Flags()&checker.TypeFlagsIntrinsic != 0 && t.AsIntrinsicType().IntrinsicName() == "unresolved"
}

func jsDocHeritageType(c *checker.Checker, native *ast.Node, target *ast.Node, opts jsDocHeritageOptions) *checker.Type {
	if entity, _, isOuter := jsDocHeritageEntityName(native); entity != nil {
		if !isOuter {
			return jsDocHeritageEntityType(c, entity, opts)
		}
		t := c.GetTypeAtLocation(target)
		if isUnresolvedIntrinsicType(t) {
			return c.GetErrorType()
		}
		return t
	}
	t := c.GetTypeAtLocation(target)
	if native.Kind == ast.KindTypeReference && native.Parent != nil &&
		(native.Parent.Kind == ast.KindJSDocAugmentsTag || native.Parent.Kind == ast.KindJSDocImplementsTag) &&
		isUnresolvedIntrinsicType(t) {
		return c.GetErrorType()
	}
	return t
}
