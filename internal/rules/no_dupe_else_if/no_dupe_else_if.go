package no_dupe_else_if

import (
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

// https://eslint.org/docs/latest/rules/no-dupe-else-if
var NoDupeElseIfRule = rule.Rule{
	Name:   "no-dupe-else-if",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "else") {
			return nil
		}
		ruleCtx := ctx
		sf := ruleCtx.SourceFile
		var matrixCache map[*ast.Node][][]*ast.Node
		return rule.RuleListeners{
			ast.KindIfStatement: func(node *ast.Node) {
				ifStmt := node.AsIfStatement()
				if ifStmt == nil || ifStmt.Expression == nil {
					return
				}
				if node.Parent == nil || node.Parent.Kind != ast.KindIfStatement {
					return
				}
				parentIf := node.Parent.AsIfStatement()
				if parentIf == nil || parentIf.ElseStatement != node {
					return
				}
				test := ifStmt.Expression

				// ESLint: when the current test is a top-level `&&`, each AND
				// operand is also checked independently. A branch is dead if
				// any of {whole test, A, B, ...} becomes fully covered.
				conditionsToCheck := []*ast.Node{test}
				if isLogicalOp(test, ast.KindAmpersandAmpersandToken) {
					conditionsToCheck = append(conditionsToCheck, splitByAnd(test)...)
				}

				// For each condition to check: list of OR-operands, each an AND-set.
				listToCheck := make([][][]*ast.Node, len(conditionsToCheck))
				for i, c := range conditionsToCheck {
					listToCheck[i] = toOrAndMatrix(c)
				}

				// Cache ancestor matrices only when another `else if` follows
				// (so 2-branch if/else-if chains allocate no map).
				hasNextElseIf := ifStmt.ElseStatement != nil && ifStmt.ElseStatement.Kind == ast.KindIfStatement

				current := node
				for current.Parent != nil && current.Parent.Kind == ast.KindIfStatement {
					parent := current.Parent
					parentIf := parent.AsIfStatement()
					if parentIf == nil || parentIf.ElseStatement != current {
						break
					}
					current = parent
					if parentIf.Expression == nil {
						break
					}

					var priorOrAnd [][]*ast.Node
					if matrixCache != nil {
						priorOrAnd = matrixCache[parent]
					}
					if priorOrAnd == nil {
						priorOrAnd = toOrAndMatrix(parentIf.Expression)
						if hasNextElseIf {
							if matrixCache == nil {
								matrixCache = make(map[*ast.Node][][]*ast.Node)
							}
							matrixCache[parent] = priorOrAnd
						}
					}

					// Cumulative filter: drop OR-operands already covered by
					// any ancestor's OR-operand (i.e. an ancestor operand that
					// is an AND-subset of ours implies ours).
					anyEmpty := false
					for i, orOperands := range listToCheck {
						filtered := orOperands[:0]
						for _, orOp := range orOperands {
							covered := false
							for _, priorOp := range priorOrAnd {
								if andSetIsSubset(priorOp, orOp, sf) {
									covered = true
									break
								}
							}
							if !covered {
								filtered = append(filtered, orOp)
							}
						}
						listToCheck[i] = filtered
						if len(filtered) == 0 {
							anyEmpty = true
						}
					}

					if anyEmpty {
						reportNode := utils.ESTreeRuntimeExpression(test)
						if reportNode == nil || ast.NodeIsMissing(reportNode) {
							reportNode = test
						}
						ruleCtx.ReportNode(reportNode, rule.RuleMessage{
							Id:          "unexpected",
							Description: "This branch can never execute. Its condition is a duplicate or covered by previous conditions in the if-else-if chain.",
						})
						return
					}
				}
			},
		}
	},
}

// toOrAndMatrix splits `node` by top-level `||` into OR-operands, then splits
// each OR-operand by top-level `&&` into AND-operands.
func toOrAndMatrix(node *ast.Node) [][]*ast.Node {
	orOps := splitByOr(node)
	matrix := make([][]*ast.Node, len(orOps))
	for i, o := range orOps {
		matrix[i] = splitByAnd(o)
	}
	return matrix
}

func splitByOr(node *ast.Node) []*ast.Node {
	return splitByLogicalOp(node, ast.KindBarBarToken)
}

func splitByAnd(node *ast.Node) []*ast.Node {
	return splitByLogicalOp(node, ast.KindAmpersandAmpersandToken)
}

// splitByLogicalOp flattens a binary expression tree along a single logical
// operator. Parentheses at the root are transparent to the split (matching
// ESLint's ESTree-based behavior, where parens don't appear as nodes).
func splitByLogicalOp(node *ast.Node, op ast.Kind) []*ast.Node {
	if node == nil {
		return nil
	}
	inner := utils.ESTreeRuntimeExpression(node)
	if inner != nil && inner.Kind == ast.KindBinaryExpression {
		bin := inner.AsBinaryExpression()
		if bin != nil && bin.OperatorToken != nil && bin.OperatorToken.Kind == op {
			return append(splitByLogicalOp(bin.Left, op), splitByLogicalOp(bin.Right, op)...)
		}
	}
	return []*ast.Node{node}
}

// isLogicalOp reports whether `node` (ignoring outer parentheses) is a binary
// expression with the given logical operator.
func isLogicalOp(node *ast.Node, op ast.Kind) bool {
	if node == nil {
		return false
	}
	inner := utils.ESTreeRuntimeExpression(node)
	if inner == nil || inner.Kind != ast.KindBinaryExpression {
		return false
	}
	bin := inner.AsBinaryExpression()
	return bin != nil && bin.OperatorToken != nil && bin.OperatorToken.Kind == op
}

// nodesEqual mirrors ESLint's recursive `equal`: `||` and `&&` are treated as
// commutative at any depth; everything else falls back to ordered token stream
// equality independent of nested statement structure.
func nodesEqual(a, b *ast.Node, sf *ast.SourceFile) bool {
	if a == nil || b == nil {
		return a == b
	}
	ua := utils.ESTreeRuntimeExpression(a)
	ub := utils.ESTreeRuntimeExpression(b)
	if ua == nil || ub == nil {
		return ua == ub
	}
	if ua.Kind != ub.Kind {
		return false
	}
	if ua.Kind == ast.KindBinaryExpression {
		ba := ua.AsBinaryExpression()
		bb := ub.AsBinaryExpression()
		if ba != nil && bb != nil && ba.OperatorToken != nil && bb.OperatorToken != nil &&
			ba.OperatorToken.Kind == bb.OperatorToken.Kind &&
			(ba.OperatorToken.Kind == ast.KindBarBarToken ||
				ba.OperatorToken.Kind == ast.KindAmpersandAmpersandToken) {
			return (nodesEqual(ba.Left, bb.Left, sf) && nodesEqual(ba.Right, bb.Right, sf)) ||
				(nodesEqual(ba.Left, bb.Right, sf) && nodesEqual(ba.Right, bb.Left, sf))
		}
	}
	return equalNodeTokens(sf, ua, ub)
}

// andSetIsSubset reports whether every element of `sub` has a structurally
// equal element in `super`, per nodesEqual semantics.
func andSetIsSubset(sub, super []*ast.Node, sf *ast.SourceFile) bool {
	for _, s := range sub {
		found := false
		for _, t := range super {
			if nodesEqual(s, t, sf) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

const (
	defaultCursorFramesCap   = 16
	defaultCursorChildrenCap = 64
	maxPooledCursorFrames    = 256
	maxPooledCursorChildren  = 1024
)

type streamToken struct {
	kind    ast.Kind
	raw     string
	decoded string
}

type tokenFrame struct {
	childStart int
	childEnd   int
	childIdx   int
	pos        int
	end        int
}

type nodeTokenCursor struct {
	src         string
	frames      []tokenFrame
	childBuf    []*ast.Node
	maxChildren int
	collectFunc func(*ast.Node) bool
	sc          *scanner.Scanner
	inGap       bool
}

type tokenStreamComparator struct {
	a nodeTokenCursor
	b nodeTokenCursor
}

var tokenStreamComparatorPool sync.Pool

func acquireTokenStreamComparator() *tokenStreamComparator {
	if cmp, ok := tokenStreamComparatorPool.Get().(*tokenStreamComparator); ok {
		if cmp.a.frames == nil {
			cmp.a.frames = make([]tokenFrame, 0, defaultCursorFramesCap)
		}
		if cmp.a.childBuf == nil {
			cmp.a.childBuf = make([]*ast.Node, 0, defaultCursorChildrenCap)
		}
		if cmp.b.frames == nil {
			cmp.b.frames = make([]tokenFrame, 0, defaultCursorFramesCap)
		}
		if cmp.b.childBuf == nil {
			cmp.b.childBuf = make([]*ast.Node, 0, defaultCursorChildrenCap)
		}
		return cmp
	}
	cmp := &tokenStreamComparator{}
	cmp.a.frames = make([]tokenFrame, 0, defaultCursorFramesCap)
	cmp.a.childBuf = make([]*ast.Node, 0, defaultCursorChildrenCap)
	cmp.a.collectFunc = cmp.a.collectChild
	cmp.b.frames = make([]tokenFrame, 0, defaultCursorFramesCap)
	cmp.b.childBuf = make([]*ast.Node, 0, defaultCursorChildrenCap)
	cmp.b.collectFunc = cmp.b.collectChild
	return cmp
}

func releaseTokenStreamComparator(cmp *tokenStreamComparator) {
	cmp.a.reset()
	cmp.b.reset()
	tokenStreamComparatorPool.Put(cmp)
}

func (c *nodeTokenCursor) reset() {
	if c.maxChildren > 0 {
		clear(c.childBuf[:c.maxChildren])
		c.maxChildren = 0
	}
	if cap(c.childBuf) > maxPooledCursorChildren {
		c.childBuf = nil
	} else {
		c.childBuf = c.childBuf[:0]
	}
	if cap(c.frames) > maxPooledCursorFrames {
		c.frames = nil
	} else {
		c.frames = c.frames[:0]
	}
	if c.sc != nil {
		c.sc.Reset()
	}
	c.src = ""
	c.inGap = false
}

func (c *nodeTokenCursor) collectChild(child *ast.Node) bool {
	child = unwrapJSDocTypeCastAssertion(child)
	if child == nil || utils.IsJSDocCommentSyntax(child) {
		return false
	}
	c.childBuf = append(c.childBuf, child)
	return false
}

func (c *nodeTokenCursor) init(src string, root *ast.Node) {
	c.src = src
	c.frames = c.frames[:0]
	c.childBuf = c.childBuf[:0]
	c.maxChildren = 0
	c.inGap = false
	if root == nil {
		return
	}
	if ast.IsTokenKind(root.Kind) {
		c.childBuf = append(c.childBuf, root)
		c.maxChildren = 1
		end := min(max(root.End(), 0), len(src))
		c.frames = append(c.frames, tokenFrame{
			childStart: 0,
			childEnd:   1,
			childIdx:   0,
			pos:        end,
			end:        end,
		})
		return
	}
	c.pushComposite(root)
}

func (c *nodeTokenCursor) pushComposite(node *ast.Node) {
	childStart := len(c.childBuf)
	node.ForEachChild(c.collectFunc)
	childEnd := len(c.childBuf)
	if childEnd > c.maxChildren {
		c.maxChildren = childEnd
	}
	pos := min(max(node.Pos(), 0), len(c.src))
	end := min(max(node.End(), pos), len(c.src))
	c.frames = append(c.frames, tokenFrame{
		childStart: childStart,
		childEnd:   childEnd,
		childIdx:   childStart,
		pos:        pos,
		end:        end,
	})
}

func (c *nodeTokenCursor) popFrame() {
	last := len(c.frames) - 1
	c.childBuf = c.childBuf[:c.frames[last].childStart]
	c.frames = c.frames[:last]
}

func (c *nodeTokenCursor) startGap(gapStart, gapEnd int) bool {
	if gapStart < 0 {
		gapStart = 0
	}
	if gapEnd > len(c.src) {
		gapEnd = len(c.src)
	}
	if gapStart >= gapEnd {
		return false
	}
	gapText := trimASCIIWhitespace(c.src[gapStart:gapEnd])
	if gapText == "" {
		return false
	}
	if c.sc == nil {
		c.sc = scanner.NewScanner()
	}
	c.sc.SetLanguageVariant(core.LanguageVariantStandard)
	c.sc.SetText(gapText)
	c.sc.Scan()
	if c.sc.Token() == ast.KindEndOfFile {
		return false
	}
	c.inGap = true
	return true
}

func (c *nodeTokenCursor) nextGapToken() streamToken {
	kind := c.sc.Token()
	raw := c.sc.TokenText()
	var decoded string
	if kind == ast.KindIdentifier || kind == ast.KindPrivateIdentifier {
		decoded = c.sc.TokenValue()
	}
	prevEnd := c.sc.TokenEnd()
	c.sc.Scan()
	if c.sc.Token() == ast.KindEndOfFile || c.sc.TokenEnd() <= prevEnd {
		c.inGap = false
	}
	return streamToken{kind: kind, raw: raw, decoded: decoded}
}

func (c *nodeTokenCursor) next() (streamToken, bool) {
	if c.inGap {
		return c.nextGapToken(), true
	}
	for len(c.frames) > 0 {
		top := &c.frames[len(c.frames)-1]
		if top.childIdx < top.childEnd {
			child := c.childBuf[top.childIdx]
			gapEnd := min(child.Pos(), top.end)
			if top.pos < gapEnd {
				gapStart := top.pos
				top.pos = gapEnd
				if c.startGap(gapStart, gapEnd) {
					return c.nextGapToken(), true
				}
			}
			top.childIdx++
			if childEnd := min(child.End(), top.end); childEnd > top.pos {
				top.pos = childEnd
			}
			if ast.IsTokenKind(child.Kind) {
				if tok, ok := leafToken(c.src, child); ok {
					return tok, true
				}
				continue
			}
			c.pushComposite(child)
			continue
		}
		gapStart, gapEnd := top.pos, top.end
		c.popFrame()
		if c.startGap(gapStart, gapEnd) {
			return c.nextGapToken(), true
		}
	}
	return streamToken{}, false
}

// equalNodeTokens compares the ordered parser token streams of a and b without
// requiring matching nested AST structure (e.g. ASI-split statements inside
// callbacks), matching ESLint's astUtils.equalTokens semantics.
func equalNodeTokens(sf *ast.SourceFile, a, b *ast.Node) bool {
	if a == nil || b == nil {
		return a == b
	}
	src := sf.Text()
	if ast.IsTokenKind(a.Kind) && ast.IsTokenKind(b.Kind) {
		ta, okA := leafToken(src, a)
		tb, okB := leafToken(src, b)
		if !okA || !okB {
			return okA == okB
		}
		return streamTokensEqual(sf, ta, tb)
	}
	cmp := acquireTokenStreamComparator()
	defer releaseTokenStreamComparator(cmp)
	cmp.a.init(src, a)
	cmp.b.init(src, b)
	for {
		ta, okA := cmp.a.next()
		tb, okB := cmp.b.next()
		if !okA || !okB {
			return okA == okB
		}
		if !streamTokensEqual(sf, ta, tb) {
			return false
		}
	}
}

func leafToken(src string, node *ast.Node) (streamToken, bool) {
	if node == nil || ast.NodeIsMissing(node) {
		return streamToken{}, false
	}
	pos, end := node.Pos(), node.End()
	if pos < 0 || pos >= end || end > len(src) {
		return streamToken{}, false
	}
	if isJSXTextKind(node.Kind) {
		return streamToken{kind: node.Kind, raw: src[pos:end]}, true
	}
	pos = scanner.SkipTrivia(src, pos)
	if pos >= end {
		return streamToken{}, false
	}
	tok := streamToken{
		kind: node.Kind,
		raw:  src[pos:end],
	}
	switch node.Kind {
	case ast.KindIdentifier:
		tok.decoded = node.AsIdentifier().Text
	case ast.KindPrivateIdentifier:
		tok.decoded = node.AsPrivateIdentifier().Text
	}
	return tok, true
}

func streamTokensEqual(sf *ast.SourceFile, a, b streamToken) bool {
	if isJSXTextKind(a.kind) || isJSXTextKind(b.kind) {
		if !isJSXTextKind(a.kind) || !isJSXTextKind(b.kind) {
			return false
		}
		switch sf.ScriptKind {
		case core.ScriptKindJS, core.ScriptKindJSX:
			return ecmascript.JSXTextTokenValuesEqual(a.raw, b.raw)
		case core.ScriptKindTS, core.ScriptKindTSX:
			return a.raw == b.raw
		default:
			return a.kind == b.kind && a.raw == b.raw
		}
	}
	if a.kind == b.kind {
		if a.raw == b.raw {
			return true
		}
		if (a.kind == ast.KindIdentifier || a.kind == ast.KindPrivateIdentifier) &&
			!usesRawIdentifierTokenValues(sf) {
			return a.decoded == b.decoded
		}
		return false
	}
	// Context-dependent keywords (e.g. `get`, `async`, `static`) can parse as
	// KindIdentifier on one side of an ASI split and as a keyword token on the
	// other, while ESTree assigns both the same context-free token type.
	return isIdentifierOrKeywordKind(a.kind) && isIdentifierOrKeywordKind(b.kind) && a.raw == b.raw
}

func isIdentifierOrKeywordKind(kind ast.Kind) bool {
	return kind == ast.KindIdentifier || ast.IsKeywordKind(kind)
}

func isJSXTextKind(kind ast.Kind) bool {
	return kind == ast.KindJsxText || kind == ast.KindJsxTextAllWhiteSpaces
}

func usesRawIdentifierTokenValues(sf *ast.SourceFile) bool {
	return sf.ScriptKind == core.ScriptKindTS || sf.ScriptKind == core.ScriptKindTSX
}

func unwrapJSDocTypeCastAssertion(node *ast.Node) *ast.Node {
	for node != nil && (node.Kind == ast.KindAsExpression || node.Kind == ast.KindSatisfiesExpression) {
		inner := utils.JSDocTypeCastExpression(node)
		if inner == nil {
			break
		}
		node = inner
	}
	return node
}

func trimASCIIWhitespace(s string) string {
	start := 0
	for start < len(s) {
		switch s[start] {
		case ' ', '\t', '\n', '\r':
			start++
		default:
			goto trimEnd
		}
	}
	return ""
trimEnd:
	end := len(s)
	for end > start {
		switch s[end-1] {
		case ' ', '\t', '\n', '\r':
			end--
		default:
			return s[start:end]
		}
	}
	return ""
}
