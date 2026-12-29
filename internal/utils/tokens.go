package utils

import (
	"sync"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

// SourceToken is a source-backed token with its kind, byte span, and text.
type SourceToken struct {
	Kind       ast.Kind
	Start, End int
	Text       string
}

const (
	defaultTokenSearchChildrenCap = 64
	maxPooledTokenSearchChildren  = 1024
)

type tokenSearchState struct {
	scanner     *scanner.Scanner
	children    []*ast.Node
	maxChildren int
	searchPos   int
	nextPos     int
	collectFunc func(*ast.Node) bool
}

var tokenSearchStatePool sync.Pool

func acquireTokenSearchState() *tokenSearchState {
	if st, ok := tokenSearchStatePool.Get().(*tokenSearchState); ok {
		if st.children == nil {
			st.children = make([]*ast.Node, 0, defaultTokenSearchChildrenCap)
		}
		return st
	}
	st := &tokenSearchState{
		children: make([]*ast.Node, 0, defaultTokenSearchChildrenCap),
	}
	st.collectFunc = st.collectChild
	return st
}

func releaseTokenSearchState(st *tokenSearchState) {
	if st.maxChildren > 0 {
		clear(st.children[:st.maxChildren])
		st.maxChildren = 0
	}
	if cap(st.children) > maxPooledTokenSearchChildren {
		st.children = nil
	} else {
		st.children = st.children[:0]
	}
	if st.scanner != nil {
		st.scanner.Reset()
	}
	st.searchPos = 0
	st.nextPos = 0
	tokenSearchStatePool.Put(st)
}

func (st *tokenSearchState) collectChild(child *ast.Node) bool {
	if child.Flags&ast.NodeFlagsReparsed != 0 {
		return false
	}
	if child.Pos() >= st.searchPos {
		st.nextPos = child.Pos()
		return true
	}
	st.children = append(st.children, child)
	return false
}

func (st *tokenSearchState) resetScanner(sourceFile *ast.SourceFile, pos int) *scanner.Scanner {
	if st.scanner == nil {
		st.scanner = scanner.NewScanner()
	} else {
		st.scanner.Reset()
	}
	s := st.scanner
	s.SetText(sourceFile.Text())
	s.SetLanguageVariant(sourceFile.LanguageVariant)
	s.ResetPos(pos)
	s.Scan()
	return s
}

func (st *tokenSearchState) lastTokenInGap(
	sourceFile *ast.SourceFile,
	gapStart int,
	gapEnd int,
	searchPos int,
) (SourceToken, bool) {
	if gapStart < 0 {
		gapStart = 0
	}
	sourceText := sourceFile.Text()
	if gapEnd > len(sourceText) {
		gapEnd = len(sourceText)
	}
	if gapStart >= gapEnd || gapStart >= searchPos {
		return SourceToken{}, false
	}
	s := st.resetScanner(sourceFile, gapStart)
	var bestKind ast.Kind
	var bestStart, bestEnd int
	found := false
	for pos := gapStart; pos < gapEnd && pos < searchPos; {
		kind := s.Token()
		tokenStart := s.TokenStart()
		tokenEnd := s.TokenEnd()
		if tokenStart >= searchPos {
			break
		}
		if tokenStart < tokenEnd {
			if tokenEnd > searchPos {
				break
			}
			bestKind = kind
			bestStart = tokenStart
			bestEnd = tokenEnd
			found = true
		}
		if tokenEnd <= pos {
			break
		}
		pos = tokenEnd
		if pos < gapEnd && pos < searchPos {
			s.Scan()
		}
	}
	if !found {
		return SourceToken{}, false
	}
	return SourceToken{
		Kind:  bestKind,
		Start: bestStart,
		End:   bestEnd,
		Text:  sourceText[bestStart:bestEnd],
	}, true
}

type childSegment struct {
	single *ast.Node
	list   []*ast.Node
}

func singleSegment(n *ast.Node) childSegment {
	return childSegment{single: n}
}

func listSegment(list *ast.NodeList) childSegment {
	if list == nil {
		return childSegment{}
	}
	return childSegment{list: list.Nodes}
}

func modifierSegment(mods *ast.ModifierList) childSegment {
	if mods == nil {
		return childSegment{}
	}
	return childSegment{list: mods.Nodes}
}

// previousTokenInList searches a NodeList slice in reverse order starting from
// searchPos, checking the trailing gap up to nextPos and all intra-list gaps,
// while leaving the leading gap before the first non-reparsed element to the
// caller via the returned nextPos.
func (st *tokenSearchState) previousTokenInList(
	sourceFile *ast.SourceFile,
	children []*ast.Node,
	nextPos int,
	searchPos int,
) (SourceToken, bool, int) {
	firstIdx := 0
	for firstIdx < len(children) && children[firstIdx].Flags&ast.NodeFlagsReparsed != 0 {
		firstIdx++
	}
	if firstIdx == len(children) {
		return SourceToken{}, false, nextPos
	}
	firstPos := children[firstIdx].Pos()
	if firstPos >= searchPos {
		return SourceToken{}, false, firstPos
	}

	// Binary search children[firstIdx:] for the split index where every
	// non-reparsed node before idx has Pos() < searchPos and every non-reparsed
	// node at/after idx has Pos() >= searchPos.
	lo, hi := firstIdx, len(children)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		r := mid
		for r < hi && children[r].Flags&ast.NodeFlagsReparsed != 0 {
			r++
		}
		if r == hi || children[r].Pos() >= searchPos {
			hi = mid
		} else {
			lo = r + 1
		}
	}
	idx := lo

	gapEnd := nextPos
	for j := idx; j < len(children); j++ {
		if children[j].Flags&ast.NodeFlagsReparsed == 0 {
			gapEnd = children[j].Pos()
			break
		}
	}

	i := idx - 1
	for i >= firstIdx && children[i].Flags&ast.NodeFlagsReparsed != 0 {
		i--
	}

	if i >= firstIdx {
		gapStart := children[i].End()
		if gapStart < gapEnd && gapStart < searchPos {
			if tok, ok := st.lastTokenInGap(sourceFile, gapStart, gapEnd, searchPos); ok {
				return tok, true, firstPos
			}
		}
	}

	for i >= firstIdx {
		child := children[i]
		if child.Pos() < child.End() {
			if tok, ok := st.previousTokenBeforeNode(sourceFile, child, searchPos); ok {
				return tok, true, firstPos
			}
		}
		prev := i - 1
		for prev >= firstIdx && children[prev].Flags&ast.NodeFlagsReparsed != 0 {
			prev--
		}
		if prev >= firstIdx {
			prevEnd := children[prev].End()
			if prevEnd < child.Pos() && prevEnd < searchPos {
				if tok, ok := st.lastTokenInGap(sourceFile, prevEnd, child.Pos(), searchPos); ok {
					return tok, true, firstPos
				}
			}
		}
		i = prev
	}

	return SourceToken{}, false, firstPos
}

func (st *tokenSearchState) previousTokenInNodeList(
	sourceFile *ast.SourceFile,
	list *ast.NodeList,
	containerStart int,
	containerEnd int,
	searchPos int,
) (SourceToken, bool) {
	var children []*ast.Node
	if list != nil {
		children = list.Nodes
	}
	tok, ok, nextPos := st.previousTokenInList(sourceFile, children, containerEnd, searchPos)
	if ok {
		return tok, true
	}
	if containerStart < nextPos && containerStart < searchPos {
		return st.lastTokenInGap(sourceFile, containerStart, nextPos, searchPos)
	}
	return SourceToken{}, false
}

// previousTokenInSegments walks an ordered sequence of child segments (matching
// the node's ForEachChild order) in reverse, binary-searching each NodeList
// segment and scanning each inter-segment and leading gap at most once.
func (st *tokenSearchState) previousTokenInSegments(
	sourceFile *ast.SourceFile,
	segments []childSegment,
	containerStart int,
	containerEnd int,
	searchPos int,
) (SourceToken, bool) {
	nextPos := containerEnd
	for p := len(segments) - 1; p >= 0; p-- {
		seg := segments[p]
		if seg.single != nil {
			child := seg.single
			if child.Flags&ast.NodeFlagsReparsed != 0 {
				continue
			}
			if child.Pos() >= searchPos {
				nextPos = child.Pos()
				continue
			}
			if child.End() < nextPos && child.End() < searchPos {
				if tok, ok := st.lastTokenInGap(sourceFile, child.End(), nextPos, searchPos); ok {
					return tok, true
				}
			}
			if child.Pos() < child.End() {
				if tok, ok := st.previousTokenBeforeNode(sourceFile, child, searchPos); ok {
					return tok, true
				}
			}
			nextPos = child.Pos()
			continue
		}
		if len(seg.list) == 0 {
			continue
		}
		tok, ok, updatedNextPos := st.previousTokenInList(sourceFile, seg.list, nextPos, searchPos)
		if ok {
			return tok, true
		}
		nextPos = updatedNextPos
	}
	if containerStart < nextPos && containerStart < searchPos {
		return st.lastTokenInGap(sourceFile, containerStart, nextPos, searchPos)
	}
	return SourceToken{}, false
}

func hasNonReparsedNode(nodes []*ast.Node) bool {
	for _, n := range nodes {
		if n.Flags&ast.NodeFlagsReparsed == 0 {
			return true
		}
	}
	return false
}

// previousTokenInBinaryExpression handles BinaryExpression without touching
// st.children and iteratively tail-loops through left-associated chains (such
// as long `||`, `&&`, `+`, or `,` expressions) in O(1) stack depth and 0 B
// heap allocations.
func (st *tokenSearchState) previousTokenInBinaryExpression(
	sourceFile *ast.SourceFile,
	node *ast.Node,
	searchPos int,
) (SourceToken, bool) {
	cur := node
	for {
		bin := cur.AsBinaryExpression()
		if (bin.Modifiers() != nil && hasNonReparsedNode(bin.Modifiers().Nodes)) ||
			(bin.Type != nil && bin.Type.Flags&ast.NodeFlagsReparsed == 0) {
			segs := [5]childSegment{
				modifierSegment(bin.Modifiers()),
				singleSegment(bin.Left),
				singleSegment(bin.Type),
				singleSegment(bin.OperatorToken),
				singleSegment(bin.Right),
			}
			return st.previousTokenInSegments(sourceFile, segs[:], cur.Pos(), cur.End(), searchPos)
		}

		nextPos := cur.End()
		if right := bin.Right; right != nil && right.Flags&ast.NodeFlagsReparsed == 0 {
			if right.Pos() >= searchPos {
				nextPos = right.Pos()
			} else {
				if right.End() < nextPos && right.End() < searchPos {
					if tok, ok := st.lastTokenInGap(sourceFile, right.End(), nextPos, searchPos); ok {
						return tok, true
					}
				}
				if right.Pos() < right.End() {
					if tok, ok := st.previousTokenBeforeNode(sourceFile, right, searchPos); ok {
						return tok, true
					}
				}
				nextPos = right.Pos()
			}
		}

		if op := bin.OperatorToken; op != nil && op.Flags&ast.NodeFlagsReparsed == 0 {
			if op.Pos() >= searchPos {
				nextPos = op.Pos()
			} else {
				if op.End() < nextPos && op.End() < searchPos {
					if tok, ok := st.lastTokenInGap(sourceFile, op.End(), nextPos, searchPos); ok {
						return tok, true
					}
				}
				if op.Pos() < op.End() {
					if tok, ok := st.previousTokenBeforeNode(sourceFile, op, searchPos); ok {
						return tok, true
					}
				}
				nextPos = op.Pos()
			}
		}

		if left := bin.Left; left != nil && left.Flags&ast.NodeFlagsReparsed == 0 {
			if left.Pos() >= searchPos {
				nextPos = left.Pos()
			} else {
				if left.End() < nextPos && left.End() < searchPos {
					if tok, ok := st.lastTokenInGap(sourceFile, left.End(), nextPos, searchPos); ok {
						return tok, true
					}
				}
				if left.Pos() < left.End() {
					if left.Kind == ast.KindBinaryExpression && cur.Pos() == left.Pos() {
						cur = left
						continue
					}
					if tok, ok := st.previousTokenBeforeNode(sourceFile, left, searchPos); ok {
						return tok, true
					}
				}
				nextPos = left.Pos()
			}
		}

		if cur.Pos() < nextPos && cur.Pos() < searchPos {
			return st.lastTokenInGap(sourceFile, cur.Pos(), nextPos, searchPos)
		}
		return SourceToken{}, false
	}
}

func (st *tokenSearchState) previousTokenBeforeNode(
	sourceFile *ast.SourceFile,
	node *ast.Node,
	searchPos int,
) (SourceToken, bool) {
	if ast.IsTokenKind(node.Kind) {
		trimmed := TrimNodeTextRange(sourceFile, node)
		if trimmed.Pos() < trimmed.End() && trimmed.End() <= searchPos {
			return SourceToken{
				Kind:  node.Kind,
				Start: trimmed.Pos(),
				End:   trimmed.End(),
				Text:  sourceFile.Text()[trimmed.Pos():trimmed.End()],
			}, true
		}
		return SourceToken{}, false
	}

	switch node.Kind {
	// Single-NodeList containers (exact ForEachChild match).
	case ast.KindBlock:
		return st.previousTokenInNodeList(sourceFile, node.AsBlock().Statements, node.Pos(), node.End(), searchPos)
	case ast.KindModuleBlock:
		return st.previousTokenInNodeList(sourceFile, node.AsModuleBlock().Statements, node.Pos(), node.End(), searchPos)
	case ast.KindCaseBlock:
		return st.previousTokenInNodeList(sourceFile, node.AsCaseBlock().Clauses, node.Pos(), node.End(), searchPos)
	case ast.KindDefaultClause:
		return st.previousTokenInNodeList(sourceFile, node.AsDefaultClause().Statements, node.Pos(), node.End(), searchPos)
	case ast.KindArrayLiteralExpression:
		return st.previousTokenInNodeList(sourceFile, node.AsArrayLiteralExpression().Elements, node.Pos(), node.End(), searchPos)
	case ast.KindObjectLiteralExpression:
		return st.previousTokenInNodeList(sourceFile, node.AsObjectLiteralExpression().Properties, node.Pos(), node.End(), searchPos)
	case ast.KindJsxAttributes:
		return st.previousTokenInNodeList(sourceFile, node.AsJsxAttributes().Properties, node.Pos(), node.End(), searchPos)
	case ast.KindTypeLiteral:
		return st.previousTokenInNodeList(sourceFile, node.AsTypeLiteralNode().Members, node.Pos(), node.End(), searchPos)
	case ast.KindUnionType:
		return st.previousTokenInNodeList(sourceFile, node.AsUnionTypeNode().Types, node.Pos(), node.End(), searchPos)
	case ast.KindIntersectionType:
		return st.previousTokenInNodeList(sourceFile, node.AsIntersectionTypeNode().Types, node.Pos(), node.End(), searchPos)
	case ast.KindTupleType:
		return st.previousTokenInNodeList(sourceFile, node.AsTupleTypeNode().Elements, node.Pos(), node.End(), searchPos)
	case ast.KindNamedImports:
		return st.previousTokenInNodeList(sourceFile, node.AsNamedImports().Elements, node.Pos(), node.End(), searchPos)
	case ast.KindNamedExports:
		return st.previousTokenInNodeList(sourceFile, node.AsNamedExports().Elements, node.Pos(), node.End(), searchPos)
	case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
		return st.previousTokenInNodeList(sourceFile, node.AsBindingPattern().Elements, node.Pos(), node.End(), searchPos)
	case ast.KindVariableDeclarationList:
		return st.previousTokenInNodeList(sourceFile, node.AsVariableDeclarationList().Declarations, node.Pos(), node.End(), searchPos)

	// Composite wide-NodeList containers (exact ForEachChild segment order).
	case ast.KindSourceFile:
		sf := node.AsSourceFile()
		segs := [2]childSegment{
			listSegment(sf.Statements),
			singleSegment(sf.EndOfFileToken),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindJsxElement:
		el := node.AsJsxElement()
		segs := [3]childSegment{
			singleSegment(el.OpeningElement),
			listSegment(el.Children),
			singleSegment(el.ClosingElement),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindJsxFragment:
		frag := node.AsJsxFragment()
		segs := [3]childSegment{
			singleSegment(frag.OpeningFragment),
			listSegment(frag.Children),
			singleSegment(frag.ClosingFragment),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindCaseClause:
		cc := node.AsCaseClause()
		segs := [2]childSegment{
			singleSegment(cc.Expression),
			listSegment(cc.Statements),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindTemplateExpression:
		te := node.AsTemplateExpression()
		segs := [2]childSegment{
			singleSegment(te.Head),
			listSegment(te.TemplateSpans),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindCallExpression:
		ce := node.AsCallExpression()
		segs := [4]childSegment{
			singleSegment(ce.Expression),
			singleSegment(ce.QuestionDotToken),
			listSegment(ce.TypeArguments),
			listSegment(ce.Arguments),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindNewExpression:
		ne := node.AsNewExpression()
		segs := [3]childSegment{
			singleSegment(ne.Expression),
			listSegment(ne.TypeArguments),
			listSegment(ne.Arguments),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindClassDeclaration:
		cd := node.AsClassDeclaration()
		segs := [5]childSegment{
			modifierSegment(cd.Modifiers()),
			singleSegment(cd.Name()),
			listSegment(cd.TypeParameters),
			listSegment(cd.HeritageClauses),
			listSegment(cd.Members),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindClassExpression:
		ce := node.AsClassExpression()
		segs := [5]childSegment{
			modifierSegment(ce.Modifiers()),
			singleSegment(ce.Name()),
			listSegment(ce.TypeParameters),
			listSegment(ce.HeritageClauses),
			listSegment(ce.Members),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindInterfaceDeclaration:
		id := node.AsInterfaceDeclaration()
		segs := [5]childSegment{
			modifierSegment(id.Modifiers()),
			singleSegment(id.Name()),
			listSegment(id.TypeParameters),
			listSegment(id.HeritageClauses),
			listSegment(id.Members),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindEnumDeclaration:
		ed := node.AsEnumDeclaration()
		segs := [3]childSegment{
			modifierSegment(ed.Modifiers()),
			singleSegment(ed.Name()),
			listSegment(ed.Members),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)

	// Iterative binary-expression chain handling (O(1) stack, 0 allocs).
	case ast.KindBinaryExpression:
		return st.previousTokenInBinaryExpression(sourceFile, node, searchPos)

	// Parameters-bearing function & signature nodes (exact ForEachChild order).
	case ast.KindFunctionDeclaration:
		fn := node.AsFunctionDeclaration()
		segs := [8]childSegment{
			modifierSegment(fn.Modifiers()),
			singleSegment(fn.AsteriskToken),
			singleSegment(fn.Name()),
			listSegment(fn.TypeParameters),
			listSegment(fn.Parameters),
			singleSegment(fn.Type),
			singleSegment(fn.FullSignature),
			singleSegment(fn.Body),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindFunctionExpression:
		fn := node.AsFunctionExpression()
		segs := [8]childSegment{
			modifierSegment(fn.Modifiers()),
			singleSegment(fn.AsteriskToken),
			singleSegment(fn.Name()),
			listSegment(fn.TypeParameters),
			listSegment(fn.Parameters),
			singleSegment(fn.Type),
			singleSegment(fn.FullSignature),
			singleSegment(fn.Body),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindArrowFunction:
		fn := node.AsArrowFunction()
		segs := [7]childSegment{
			modifierSegment(fn.Modifiers()),
			listSegment(fn.TypeParameters),
			listSegment(fn.Parameters),
			singleSegment(fn.Type),
			singleSegment(fn.FullSignature),
			singleSegment(fn.EqualsGreaterThanToken),
			singleSegment(fn.Body),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindMethodDeclaration:
		fn := node.AsMethodDeclaration()
		segs := [9]childSegment{
			modifierSegment(fn.Modifiers()),
			singleSegment(fn.AsteriskToken),
			singleSegment(fn.Name()),
			singleSegment(fn.PostfixToken),
			listSegment(fn.TypeParameters),
			listSegment(fn.Parameters),
			singleSegment(fn.Type),
			singleSegment(fn.FullSignature),
			singleSegment(fn.Body),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindConstructor:
		fn := node.AsConstructorDeclaration()
		segs := [6]childSegment{
			modifierSegment(fn.Modifiers()),
			listSegment(fn.TypeParameters),
			listSegment(fn.Parameters),
			singleSegment(fn.Type),
			singleSegment(fn.FullSignature),
			singleSegment(fn.Body),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindGetAccessor:
		fn := node.AsGetAccessorDeclaration()
		segs := [7]childSegment{
			modifierSegment(fn.Modifiers()),
			singleSegment(fn.Name()),
			listSegment(fn.TypeParameters),
			listSegment(fn.Parameters),
			singleSegment(fn.Type),
			singleSegment(fn.FullSignature),
			singleSegment(fn.Body),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindSetAccessor:
		fn := node.AsSetAccessorDeclaration()
		segs := [7]childSegment{
			modifierSegment(fn.Modifiers()),
			singleSegment(fn.Name()),
			listSegment(fn.TypeParameters),
			listSegment(fn.Parameters),
			singleSegment(fn.Type),
			singleSegment(fn.FullSignature),
			singleSegment(fn.Body),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindCallSignature:
		sig := node.AsCallSignatureDeclaration()
		segs := [3]childSegment{
			listSegment(sig.TypeParameters),
			listSegment(sig.Parameters),
			singleSegment(sig.Type),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindConstructSignature:
		sig := node.AsConstructSignatureDeclaration()
		segs := [3]childSegment{
			listSegment(sig.TypeParameters),
			listSegment(sig.Parameters),
			singleSegment(sig.Type),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindMethodSignature:
		sig := node.AsMethodSignatureDeclaration()
		segs := [6]childSegment{
			modifierSegment(sig.Modifiers()),
			singleSegment(sig.Name()),
			singleSegment(sig.PostfixToken),
			listSegment(sig.TypeParameters),
			listSegment(sig.Parameters),
			singleSegment(sig.Type),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindFunctionType:
		sig := node.AsFunctionTypeNode()
		segs := [3]childSegment{
			listSegment(sig.TypeParameters),
			listSegment(sig.Parameters),
			singleSegment(sig.Type),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindConstructorType:
		sig := node.AsConstructorTypeNode()
		segs := [4]childSegment{
			modifierSegment(sig.Modifiers()),
			listSegment(sig.TypeParameters),
			listSegment(sig.Parameters),
			singleSegment(sig.Type),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)

	// Common fixed-child expression wrappers (avoid st.children churn in deep chains).
	case ast.KindParenthesizedExpression:
		segs := [1]childSegment{singleSegment(node.AsParenthesizedExpression().Expression)}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindPrefixUnaryExpression:
		segs := [1]childSegment{singleSegment(node.AsPrefixUnaryExpression().Operand)}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindPropertyAccessExpression:
		pa := node.AsPropertyAccessExpression()
		segs := [3]childSegment{
			singleSegment(pa.Expression),
			singleSegment(pa.QuestionDotToken),
			singleSegment(pa.Name()),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindElementAccessExpression:
		ea := node.AsElementAccessExpression()
		segs := [3]childSegment{
			singleSegment(ea.Expression),
			singleSegment(ea.QuestionDotToken),
			singleSegment(ea.ArgumentExpression),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	case ast.KindConditionalExpression:
		ce := node.AsConditionalExpression()
		segs := [5]childSegment{
			singleSegment(ce.Condition),
			singleSegment(ce.QuestionToken),
			singleSegment(ce.WhenTrue),
			singleSegment(ce.ColonToken),
			singleSegment(ce.WhenFalse),
		}
		return st.previousTokenInSegments(sourceFile, segs[:], node.Pos(), node.End(), searchPos)
	}

	base := len(st.children)
	st.searchPos = searchPos
	st.nextPos = node.End()
	node.ForEachChild(st.collectFunc)
	end := len(st.children)
	if end > st.maxChildren {
		st.maxChildren = end
	}
	nextPos := st.nextPos

	gapStart := node.Pos()
	if end > base {
		gapStart = st.children[end-1].End()
	}
	if gapStart < nextPos && gapStart < searchPos {
		if tok, ok := st.lastTokenInGap(sourceFile, gapStart, nextPos, searchPos); ok {
			st.children = st.children[:base]
			return tok, true
		}
	}

	for i := end - 1; i >= base; i-- {
		child := st.children[i]
		if child.Pos() < child.End() {
			if tok, ok := st.previousTokenBeforeNode(sourceFile, child, searchPos); ok {
				st.children = st.children[:base]
				return tok, true
			}
		}
		prevEnd := node.Pos()
		if i > base {
			prevEnd = st.children[i-1].End()
		}
		if prevEnd < child.Pos() && prevEnd < searchPos {
			if tok, ok := st.lastTokenInGap(sourceFile, prevEnd, child.Pos(), searchPos); ok {
				st.children = st.children[:base]
				return tok, true
			}
		}
	}

	st.children = st.children[:base]
	return SourceToken{}, false
}

// Range returns the token's source span.
func (t SourceToken) Range() core.TextRange {
	return core.NewTextRange(t.Start, t.End)
}

// TokensOfNode returns all parser tokens contained in node, in source order.
func TokensOfNode(sourceFile *ast.SourceFile, node *ast.Node) []SourceToken {
	tokens := []SourceToken{}
	sourceText := sourceFile.Text()
	ForEachToken(node, func(token *ast.Node) {
		trimmed := TrimNodeTextRange(sourceFile, token)
		if trimmed.Pos() >= trimmed.End() {
			return
		}
		tokens = append(tokens, SourceToken{
			Kind:  token.Kind,
			Start: trimmed.Pos(),
			End:   trimmed.End(),
			Text:  sourceText[trimmed.Pos():trimmed.End()],
		})
	}, sourceFile)
	return tokens
}

// TokenAtOrAfter returns the first non-trivia token at or after pos.
func TokenAtOrAfter(sourceFile *ast.SourceFile, pos int) (SourceToken, bool) {
	sourceText := sourceFile.Text()
	if pos < 0 {
		pos = 0
	}
	if pos >= len(sourceText) {
		return SourceToken{}, false
	}

	start := scanner.SkipTrivia(sourceText, pos)
	if start >= len(sourceText) {
		return SourceToken{}, false
	}

	tokenRange := scanner.GetRangeOfTokenAtPosition(sourceFile, start)
	if tokenRange.Pos() >= tokenRange.End() || tokenRange.End() > len(sourceText) {
		return SourceToken{}, false
	}
	return SourceToken{
		Kind:  scanner.ScanTokenAtPosition(sourceFile, start),
		Start: tokenRange.Pos(),
		End:   tokenRange.End(),
		Text:  sourceText[tokenRange.Pos():tokenRange.End()],
	}, true
}

// TokenBeforePosition returns the last non-trivia parser token whose end is
// not after pos. Reading the parsed tree preserves lexical context across
// templates and recognizes regular-expression literals as single tokens without
// populating a per-file token cache.
func TokenBeforePosition(sourceFile *ast.SourceFile, pos int) (SourceToken, bool) {
	if sourceFile == nil {
		return SourceToken{}, false
	}
	return PreviousTokenBefore(sourceFile, sourceFile.AsNode(), pos)
}

// TokenBeforeNode returns the last non-trivia parser token before node,
// matching TokenBeforePosition(sourceFile, TrimNodeTextRange(sourceFile, node).Pos())
// while climbing from node.Parent upward instead of descending from the file
// root. Falls back to TokenBeforePosition for reparsed, JSDoc, or detached
// nodes whose parent chain does not reach sourceFile.
func TokenBeforeNode(sourceFile *ast.SourceFile, node *ast.Node) (SourceToken, bool) {
	if sourceFile == nil || node == nil {
		return SourceToken{}, false
	}
	if node.Flags&(ast.NodeFlagsReparsed|ast.NodeFlagsJSDoc) != 0 {
		return TokenBeforePosition(sourceFile, TrimNodeTextRange(sourceFile, node).Pos())
	}
	limit := node.Pos()
	if limit <= 0 {
		return SourceToken{}, false
	}

	var st *tokenSearchState
	cur := node
	for cur.Parent != nil {
		parent := cur.Parent
		if parent.Flags&(ast.NodeFlagsReparsed|ast.NodeFlagsJSDoc) != 0 {
			if st != nil {
				releaseTokenSearchState(st)
			}
			return TokenBeforePosition(sourceFile, TrimNodeTextRange(sourceFile, node).Pos())
		}
		if parent.Pos() < limit {
			if st == nil {
				st = acquireTokenSearchState()
			}
			if tok, ok := st.previousTokenBeforeNode(sourceFile, parent, limit); ok {
				releaseTokenSearchState(st)
				return tok, true
			}
			limit = parent.Pos()
		}
		cur = parent
	}
	if st != nil {
		releaseTokenSearchState(st)
	}
	if cur != sourceFile.AsNode() {
		return TokenBeforePosition(sourceFile, TrimNodeTextRange(sourceFile, node).Pos())
	}
	return SourceToken{}, false
}

// PreviousTokenBefore returns the last token in node whose end is not after pos.
// It walks the parsed tree in reverse order using a pooled scanner for
// inter-child gaps, achieving O(log W + depth) without calling
// SourceFile.GetOrCreateToken or retaining per-file token caches.
func PreviousTokenBefore(sourceFile *ast.SourceFile, node *ast.Node, pos int) (SourceToken, bool) {
	if sourceFile == nil || node == nil {
		return SourceToken{}, false
	}
	nodeStart := node.Pos()
	nodeEnd := node.End()
	if nodeStart < 0 || nodeStart >= nodeEnd || pos <= nodeStart {
		return SourceToken{}, false
	}
	if ast.IsTokenKind(node.Kind) {
		trimmed := TrimNodeTextRange(sourceFile, node)
		if trimmed.Pos() < trimmed.End() && trimmed.End() <= pos {
			return SourceToken{
				Kind:  node.Kind,
				Start: trimmed.Pos(),
				End:   trimmed.End(),
				Text:  sourceFile.Text()[trimmed.Pos():trimmed.End()],
			}, true
		}
		return SourceToken{}, false
	}
	st := acquireTokenSearchState()
	tok, ok := st.previousTokenBeforeNode(sourceFile, node, pos)
	releaseTokenSearchState(st)
	return tok, ok
}

func canSkipLeadingSpaceCheck(src string, pos int, replacement string) bool {
	if pos <= 0 || replacement == "" || pos > len(src) {
		return true
	}
	// Fast path: when whitespace or a line terminator immediately precedes pos,
	// no non-trivia token can touch pos, avoiding an AST/token lookup.
	switch src[pos-1] {
	case ' ', '\t', '\n', '\r', '\v', '\f':
		return true
	default:
		if src[pos-1] >= utf8.RuneSelf {
			if prevRune, _ := utf8.DecodeLastRuneInString(src[:pos]); ecmascript.IsWhiteSpaceOrLineTerminator(prevRune) {
				return true
			}
		}
	}
	firstRune, _ := utf8.DecodeRuneInString(replacement)
	return ecmascript.IsWhiteSpaceOrLineTerminator(firstRune)
}

// NeedsLeadingSpaceBefore reports whether inserting or replacing with
// replacement at pos in sourceFile would merge with the immediately preceding
// non-trivia token (when no whitespace or comment separates that token from pos).
func NeedsLeadingSpaceBefore(sourceFile *ast.SourceFile, pos int, replacement string) bool {
	if sourceFile == nil || canSkipLeadingSpaceCheck(sourceFile.Text(), pos, replacement) {
		return false
	}
	before, ok := TokenBeforePosition(sourceFile, pos)
	return ok && before.End == pos && !CanTokenTextsBeAdjacent(before.Text, replacement)
}

// NeedsLeadingSpaceBeforeNode reports whether inserting or replacing node with
// replacement would merge with the immediately preceding non-trivia token. It
// matches NeedsLeadingSpaceBefore(sourceFile, TrimNodeTextRange(sourceFile, node).Pos(), replacement)
// while climbing from node.Parent via TokenBeforeNode instead of descending
// from the SourceFile root.
func NeedsLeadingSpaceBeforeNode(sourceFile *ast.SourceFile, node *ast.Node, replacement string) bool {
	if sourceFile == nil || node == nil {
		return false
	}
	pos := TrimNodeTextRange(sourceFile, node).Pos()
	if canSkipLeadingSpaceCheck(sourceFile.Text(), pos, replacement) {
		return false
	}
	before, ok := TokenBeforeNode(sourceFile, node)
	return ok && before.End == pos && !CanTokenTextsBeAdjacent(before.Text, replacement)
}

// SafeReplacementText adds a single leading or trailing space when replacing
// node with replacement would otherwise merge with an adjacent token.
func SafeReplacementText(sourceFile *ast.SourceFile, node *ast.Node, replacement string) string {
	nodeRange := TrimNodeTextRange(sourceFile, node)
	output := replacement

	if NeedsLeadingSpaceBeforeNode(sourceFile, node, output) {
		output = " " + output
	}

	if output != "" {
		if lastRune, _ := utf8.DecodeLastRuneInString(output); !ecmascript.IsWhiteSpaceOrLineTerminator(lastRune) {
			if after, ok := TokenAtOrAfter(sourceFile, nodeRange.End()); ok &&
				after.Start == nodeRange.End() &&
				!CanTokenTextsBeAdjacent(output, after.Text) {
				output += " "
			}
		}
	}

	return output
}

// CanTokenTextsBeAdjacent is a small source-text analogue of ESLint's
// astUtils.canTokensBeAdjacent. It returns false for token pairs that would
// merge into a different token if printed without whitespace.
func CanTokenTextsBeAdjacent(left string, right string) bool {
	left = ecmascript.StringTrim(left)
	right = ecmascript.StringTrim(right)
	if left == "" || right == "" {
		return true
	}

	leftRune, _ := utf8.DecodeLastRuneInString(left)
	rightRune, _ := utf8.DecodeRuneInString(right)
	if leftRune == utf8.RuneError || rightRune == utf8.RuneError {
		return true
	}

	leftIsIdentPart := scanner.IsIdentifierPart(leftRune) || endsWithEscapedIdentifierPart(left)
	rightIsIdentPart := scanner.IsIdentifierPart(rightRune) || startsWithEscapedIdentifier(right)

	if leftIsIdentPart && rightIsIdentPart {
		return false
	}
	// Keep a regexp delimiter distinct from a word-like token, and keep a
	// trailing decimal point (`1.`) from swallowing a following identifier,
	// keyword, or digit (while still allowing `.`, `?.`, and `...` before
	// identifiers).
	if (leftIsIdentPart && rightRune == '/' && startsWithRegularExpressionLiteral(right)) ||
		(endsWithTrailingDecimalPoint(left) && rightIsIdentPart) {
		return false
	}
	if (leftRune == '+' && rightRune == '+') || (leftRune == '-' && rightRune == '-') {
		return false
	}
	if leftRune == '/' {
		if rightIsIdentPart {
			return !endsWithRegularExpressionLiteral(left)
		}
		// Only a `/` punctuator can merge with a following `/` or `*` into a
		// comment delimiter; the closing `/` of a regex literal already ends
		// its token (e.g. `/a/**b` is exponentiation, not `/*`).
		if rightRune == '/' || rightRune == '*' {
			return endsWithRegularExpressionLiteral(left)
		}
	}
	return true
}

func endsWithTrailingDecimalPoint(text string) bool {
	if len(text) < 2 || text[len(text)-1] != '.' {
		return false
	}
	i := len(text) - 2
	if text[i] < '0' || text[i] > '9' {
		return false
	}
	for i > 0 {
		if text[i-1] >= '0' && text[i-1] <= '9' {
			i--
			continue
		}
		if text[i-1] == '_' && i >= 2 && text[i-2] >= '0' && text[i-2] <= '9' {
			i -= 2
			continue
		}
		break
	}
	if i == 0 {
		return true
	}
	prev, _ := utf8.DecodeLastRuneInString(text[:i])
	return !scanner.IsIdentifierPart(prev) && prev != '.'
}

func endsWithEscapedIdentifierPart(text string) bool {
	if len(text) < 5 || text[len(text)-1] != '}' {
		return false
	}
	i := len(text) - 2
	for i >= 0 && IsHexDigit(text[i]) {
		i--
	}
	if i == len(text)-2 || i < 2 || text[i] != '{' || text[i-1] != 'u' || text[i-2] != '\\' {
		return false
	}
	var cp uint32
	for _, b := range []byte(text[i+1 : len(text)-1]) {
		cp = (cp << 4) | parseHexByte(b)
		if cp > 0x10FFFF {
			return false
		}
	}
	return scanner.IsIdentifierPart(rune(cp))
}

func startsWithRegularExpressionLiteral(text string) bool {
	tokens := tokensOfText(text)
	return len(tokens) > 0 &&
		tokens[0].Start == 0 &&
		tokens[0].Kind == ast.KindRegularExpressionLiteral &&
		ecmascript.IsValidRegexLiteral(tokens[0].Text)
}

func endsWithRegularExpressionLiteral(text string) bool {
	tokens := tokensOfText(text)
	return len(tokens) > 0 &&
		tokens[len(tokens)-1].End == len(text) &&
		tokens[len(tokens)-1].Kind == ast.KindRegularExpressionLiteral &&
		ecmascript.IsValidRegexLiteral(tokens[len(tokens)-1].Text)
}

func tokensOfText(text string) []SourceToken {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/token-adjacency.ts",
		PathKey:  "/token-adjacency.ts",
	}, text, core.ScriptKindTS)
	return TokensOfNode(sourceFile, sourceFile.AsNode())
}

func startsWithEscapedIdentifier(text string) bool {
	if text == "" || text[0] != '\\' {
		return false
	}
	s := scanner.NewScanner()
	s.SetText(text)
	kind := s.Scan()
	return (kind == ast.KindIdentifier || ast.IsKeywordKind(kind)) && s.TokenStart() == 0
}

// IsSameLine reports whether two positions are on the same ECMAScript line.
func IsSameLine(sourceFile *ast.SourceFile, a int, b int) bool {
	lineMap := sourceFile.ECMALineMap()
	return scanner.ComputeLineOfPosition(lineMap, a) == scanner.ComputeLineOfPosition(lineMap, b)
}
