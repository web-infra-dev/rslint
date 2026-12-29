package no_fallthrough

import (
	_ "embed"
	"sort"
	"strconv"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
)

//go:embed no_fallthrough.schema.json
var schemaJSON []byte

// defaultFallthroughPattern matches ESLint's default /falls?\s?through/iu
var defaultFallthroughPattern = esregexp.MustCompile(`falls?\s?through`, "iu")

// directivesPattern mirrors ESLint's shared directivesPattern (plus rslint
// disable/enable directives) so lint directive comments never satisfy a
// fallthrough commentPattern (e.g. `.*`).
var directivesPattern = esregexp.MustCompile(
	`^(?:eslint(?:-env|-enable|-disable(?:(?:-next)?-line)?)?|rslint(?:-enable|-disable(?:(?:-next)?-line)?)?|exported|globals?)(?:\s|$)`,
	"u",
)

type noFallthroughOptions struct {
	commentPattern                 *esregexp.RegExp
	allowEmptyCase                 bool
	reportUnusedFallthroughComment bool
}

func parseOptions(ctx rule.RuleContext, options []any) noFallthroughOptions {
	if len(options) == 0 {
		return noFallthroughOptions{
			commentPattern: defaultFallthroughPattern,
		}
	}

	return rule.CachedByOptions(ctx, options, func() noFallthroughOptions {
		opts := noFallthroughOptions{
			commentPattern:                 defaultFallthroughPattern,
			allowEmptyCase:                 false,
			reportUnusedFallthroughComment: false,
		}

		m, _ := options[0].(map[string]any)
		// Upstream builds `new RegExp(commentPattern, "u")`, so a configured
		// pattern is case-sensitive even though the default one is not. An
		// invalid pattern throws there while loading the rule; rslint's
		// equivalent fail-fast surface is config validation, where the schema's
		// `format: "regex"` on commentPattern rejects the config before linting
		// starts - so the compile-error branch here is only defensive.
		if pattern, ok := m["commentPattern"].(string); ok && pattern != "" {
			if compiled, err := esregexp.Compile(pattern, "u"); err == nil {
				opts.commentPattern = compiled
			}
		}
		if allow, ok := m["allowEmptyCase"].(bool); ok {
			opts.allowEmptyCase = allow
		}
		if report, ok := m["reportUnusedFallthroughComment"].(bool); ok {
			opts.reportUnusedFallthroughComment = report
		}

		return opts
	})
}

// https://eslint.org/docs/latest/rules/no-fallthrough
var NoFallthroughRule = rule.Rule{
	Name:   "no-fallthrough",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(ctx, options)

		return rule.RuleListeners{
			ast.KindSwitchStatement: func(node *ast.Node) {
				switchStmt := node.AsSwitchStatement()
				if switchStmt == nil || switchStmt.CaseBlock == nil {
					return
				}

				caseBlock := switchStmt.CaseBlock.AsCaseBlock()
				if caseBlock == nil || caseBlock.Clauses == nil {
					return
				}

				clauses := caseBlock.Clauses.Nodes
				sourceText := ctx.SourceFile.Text()
				var comments []*ast.CommentRange
				commentsLoaded := false

				for i := range len(clauses) - 1 {
					currentClause := clauses[i].CaseOrDefaultClauseData()
					if currentClause == nil {
						continue
					}

					statements := currentClause.Statements
					if statements == nil || len(statements.Nodes) == 0 {
						// Empty cases (no statements) are always allowed.
						continue
					}

					if opts.allowEmptyCase && isCaseBodyEmpty(statements.Nodes) {
						continue
					}

					// Determine if control flow can fall through to the next case.
					//
					// Primary: the binder sets FallthroughFlowNode when flow can reach
					// the end of a case (handles break/return/throw/continue, if-else
					// with both branches, unreachable code after a terminal, etc.).
					// If nil, definitely no fallthrough.
					//
					// Refinement: the binder is conservative about certain patterns
					// that ESLint's CodePath analysis handles (infinite loops with
					// literal truthy conditions, try blocks whose catch is unreachable).
					// When FallthroughFlowNode is set, apply targeted AST checks for
					// these patterns.
					isFallthrough := currentClause.FallthroughFlowNode != nil
					if isFallthrough && hasASTTerminal(statements.Nodes) {
						isFallthrough = false
					}

					// Only scan comments when control flow can fall through, or when
					// unused fallthrough comments must be reported.
					if !isFallthrough && !opts.reportUnusedFallthroughComment {
						continue
					}

					if !commentsLoaded {
						comments = ctx.Comments.All()
						commentsLoaded = true
					}

					nextClause := clauses[i+1]
					commentRange, hasComment := findFallthroughComment(ctx.SourceFile, sourceText, comments, statements.Nodes, nextClause, opts.commentPattern)

					if !isFallthrough {
						if hasComment {
							ctx.ReportRange(commentRange, rule.RuleMessage{
								Id:          "unusedFallthroughComment",
								Description: "Found a comment that would permit fallthrough, but case cannot fall through.",
							})
						}
						continue
					}

					if hasComment {
						continue
					}

					var msgID string
					var description string
					if nextClause.Kind == ast.KindDefaultClause {
						msgID = "default"
						description = "Expected a 'break' statement before 'default'."
					} else {
						msgID = "case"
						description = "Expected a 'break' statement before 'case'."
					}

					ctx.ReportNode(nextClause, rule.RuleMessage{
						Id:          msgID,
						Description: description,
					})
				}
			},
		}
	},
}

// isCaseBodyEmpty checks if all statements in a case are empty statements.
func isCaseBodyEmpty(nodes []*ast.Node) bool {
	for _, stmt := range nodes {
		if stmt.Kind != ast.KindEmptyStatement {
			return false
		}
	}
	return true
}

// ============================================================================
// AST-based refinements for patterns the binder's flow analysis misses.
// These only run when FallthroughFlowNode is non-nil (binder says "maybe
// fallthrough") and cover:
//   - Infinite loops with literal truthy conditions (while("x"), while(1_000))
//   - Try blocks whose catch is unreachable (try { break; } catch(e) { ... })
//   - Nested try/finally where finally overrides with a terminal
// ============================================================================

// hasASTTerminal checks if any statement in the list is a terminal that the
// binder's flow analysis missed.
func hasASTTerminal(nodes []*ast.Node) bool {
	for _, stmt := range nodes {
		if isASTTerminal(stmt) {
			return true
		}
	}
	return false
}

// isASTTerminal checks if a statement is terminal using AST heuristics,
// covering patterns the binder is conservative about.
func isASTTerminal(node *ast.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindBlock:
		return hasASTTerminal(node.Statements())

	case ast.KindIfStatement:
		ifStmt := node.AsIfStatement()
		if ifStmt.ElseStatement == nil {
			return false
		}
		return isASTTerminal(ifStmt.ThenStatement) && isASTTerminal(ifStmt.ElseStatement)

	case ast.KindLabeledStatement:
		ls := node.AsLabeledStatement()
		if ls != nil && ls.Statement != nil {
			return isASTTerminal(ls.Statement)
		}
		return false

	case ast.KindWhileStatement:
		ws := node.AsWhileStatement()
		return ws != nil && isAlwaysTruthy(ws.Expression) && !hasBreakInLoopBody(node)

	case ast.KindForStatement:
		fs := node.AsForStatement()
		return fs != nil && isAlwaysTruthy(fs.Condition) && !hasBreakInLoopBody(node)

	case ast.KindDoStatement:
		ds := node.AsDoStatement()
		return ds != nil && isAlwaysTruthy(ds.Expression) && !hasBreakInLoopBody(node)

	case ast.KindTryStatement:
		return isTryASTTerminal(node)
	}
	return false
}

// isTryASTTerminal handles try/catch/finally patterns the binder misses:
//   - finally with a terminal overrides the try/catch completion
//   - try body that cannot throw makes the catch unreachable
func isTryASTTerminal(node *ast.Node) bool {
	ts := node.AsTryStatement()
	if ts == nil {
		return false
	}

	// If finally has a terminal, it overrides try/catch completion.
	if ts.FinallyBlock != nil && utils.BlockEndsWithTerminal(ts.FinallyBlock) {
		return true
	}

	// If the try body cannot throw before its terminal, catch is unreachable.
	if ts.TryBlock != nil && !utils.CanBlockThrow(ts.TryBlock) {
		return true
	}

	return false
}

// isAlwaysTruthy checks if an expression is a literal that is always truthy.
// The binder handles `true` and missing conditions (for(;;)), but not other
// literal types like non-zero numbers or non-empty strings.
func isAlwaysTruthy(node *ast.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindTrueKeyword:
		return true
	case ast.KindNumericLiteral:
		text := strings.ReplaceAll(node.Text(), "_", "")
		if val, err := strconv.ParseInt(text, 0, 64); err == nil {
			return val != 0
		}
		if val, err := strconv.ParseFloat(text, 64); err == nil {
			return val != 0
		}
		return false
	case ast.KindStringLiteral:
		return len(node.Text()) > 0
	}
	return false
}

// hasBreakInLoopBody checks if the loop body contains a break that targets
// this loop (unlabeled or matching the loop's label).
func hasBreakInLoopBody(loopNode *ast.Node) bool {
	var loopLabels []string
	for p := loopNode.Parent; p != nil && ast.IsLabeledStatement(p); p = p.Parent {
		ls := p.AsLabeledStatement()
		if ls != nil && ls.Label != nil {
			loopLabels = append(loopLabels, ls.Label.Text())
		}
	}

	found := false
	forEachDescendant(loopNode, func(n *ast.Node) bool {
		if found {
			return false
		}
		if ast.IsSwitchStatement(n) || ast.IsIterationStatement(n, false) {
			return false
		}
		if ast.IsFunctionLike(n) {
			return false
		}
		if n.Kind == ast.KindBreakStatement {
			bs := n.AsBreakStatement()
			if bs == nil || bs.Label == nil {
				found = true
			} else {
				label := bs.Label.Text()
				for _, l := range loopLabels {
					if label == l {
						found = true
						break
					}
				}
			}
			return false
		}
		return true
	})
	return found
}

// forEachDescendant walks all descendants of a node depth-first.
// If fn returns false for a node, its children are not visited.
func forEachDescendant(node *ast.Node, fn func(*ast.Node) bool) {
	if node == nil {
		return
	}
	node.ForEachChild(func(child *ast.Node) bool {
		if fn(child) {
			forEachDescendant(child, fn)
		}
		return false
	})
}

// findFallthroughComment mirrors ESLint's getFallthroughComment:
//  1. When the case body is a single BlockStatement, inspect the last comment
//     immediately before its closing `}` first.
//  2. Otherwise (or if that comment did not match), inspect the last comment
//     immediately before the next case/default keyword.
//
// Each candidate is tested on its extracted comment value (without delimiters)
// and rejected if it is an ESLint/rslint directive comment. Returns the matched
// comment's source range so unusedFallthroughComment reports on the comment itself.
func findFallthroughComment(
	sourceFile *ast.SourceFile,
	sourceText string,
	comments []*ast.CommentRange,
	statements []*ast.Node,
	nextClause *ast.Node,
	pattern *esregexp.RegExp,
) (core.TextRange, bool) {
	if len(comments) == 0 || len(statements) == 0 {
		return core.TextRange{}, false
	}

	if len(statements) == 1 && statements[0].Kind == ast.KindBlock {
		block := statements[0]
		closeBracePos := block.End() - 1
		if closeBracePos >= 0 && closeBracePos < len(sourceText) && sourceText[closeBracePos] == '}' {
			var innerStart int
			if blockStmts := block.Statements(); len(blockStmts) > 0 {
				innerStart = blockStmts[len(blockStmts)-1].End()
			} else {
				innerStart = scanner.GetRangeOfTokenAtPosition(sourceFile, block.Pos()).End()
			}
			if comment := lastCommentInSpan(comments, innerStart, closeBracePos); isFallthroughComment(sourceText, comment, pattern) {
				return comment.TextRange, true
			}
		}
	}

	lastStmt := statements[len(statements)-1]
	nextKeywordPos := scanner.GetRangeOfTokenAtPosition(sourceFile, nextClause.Pos()).Pos()
	if comment := lastCommentInSpan(comments, lastStmt.End(), nextKeywordPos); isFallthroughComment(sourceText, comment, pattern) {
		return comment.TextRange, true
	}
	return core.TextRange{}, false
}

func isFallthroughComment(sourceText string, comment *ast.CommentRange, pattern *esregexp.RegExp) bool {
	if comment == nil {
		return false
	}
	value := utils.CommentValue(sourceText, comment)
	if directivesPattern.TestOrTimeout(ecmascript.StringTrim(value)) {
		return false
	}
	return pattern.TestOrTimeout(value)
}

// lastCommentInSpan returns the last comment wholly contained in [start, end),
// or nil if none exists. comments must be sorted by Pos().
func lastCommentInSpan(comments []*ast.CommentRange, start, end int) *ast.CommentRange {
	if start >= end || len(comments) == 0 {
		return nil
	}
	idx := sort.Search(len(comments), func(i int) bool {
		return comments[i].Pos() >= end
	})
	if idx == 0 {
		return nil
	}
	last := comments[idx-1]
	if last.Pos() >= start && last.End() <= end {
		return last
	}
	return nil
}
