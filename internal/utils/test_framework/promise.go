package test_framework

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	internalUtils "github.com/web-infra-dev/rslint/internal/utils"
)

// IsPromiseChainMethodCall reports calls to promise-chain methods (`then`,
// `catch`, `finally`) within their arity, including 0-argument pass-through
// calls such as `p.then()`.
func IsPromiseChainMethodCall(node *ast.Node) bool {
	if node == nil || node.Kind != ast.KindCallExpression {
		return false
	}
	call := node.AsCallExpression()
	name := promiseChainMethodName(call.Expression)
	if name == "" {
		return false
	}

	argumentCount := 0
	if call.Arguments != nil {
		argumentCount = len(call.Arguments.Nodes)
	}

	switch name {
	case "then":
		return argumentCount < 3
	case "catch", "finally":
		return argumentCount < 2
	default:
		return false
	}
}

// IsPromiseChainCall reports promise-chain method calls: the callee is a
// member access of then / catch / finally with a statically known name, and
// the argument count is within the method's arity — at least 1, at most 2 for
// then and at most 1 for catch / finally.
func IsPromiseChainCall(node *ast.Node) bool {
	if !IsPromiseChainMethodCall(node) {
		return false
	}
	args := node.AsCallExpression().Arguments
	return args != nil && len(args.Nodes) > 0
}

func promiseChainMethodName(callee *ast.Node) string {
	callee = internalUtils.SkipAssertionsAndParens(callee)
	if callee == nil {
		return ""
	}

	switch callee.Kind {
	case ast.KindPropertyAccessExpression:
		name := callee.AsPropertyAccessExpression().Name()
		if name != nil && name.Kind == ast.KindIdentifier {
			return name.AsIdentifier().Text
		}
	case ast.KindElementAccessExpression:
		key := internalUtils.SkipAssertionsAndParens(callee.AsElementAccessExpression().ArgumentExpression)
		if key == nil {
			return ""
		}
		switch key.Kind {
		case ast.KindStringLiteral:
			return key.AsStringLiteral().Text
		case ast.KindNoSubstitutionTemplateLiteral:
			return key.AsNoSubstitutionTemplateLiteral().Text
		}
	}
	return ""
}

// AbruptCompletionPropagatesFailure reports whether a failure produced at node
// can escape boundary. An enclosing catch can suppress an awaited rejection, a
// rejection surfaced by a `for await` loop, or an explicit throw, but cannot
// intercept the later rejection of a returned promise. A finally block that may
// return, break, or continue suppresses any of those pending completions on
// that path.
func AbruptCompletionPropagatesFailure(node, boundary *ast.Node) bool {
	catchCanSuppress := node != nil &&
		(node.Kind == ast.KindAwaitExpression || node.Kind == ast.KindThrowStatement ||
			node.Kind == ast.KindForOfStatement)
	current := node
	for current != nil && current.Parent != nil && current.Parent != boundary {
		parent := current.Parent
		if parent.Kind == ast.KindTryStatement {
			tryStatement := parent.AsTryStatement()
			if tryStatement != nil {
				if tryStatement.FinallyBlock != nil &&
					tryStatement.FinallyBlock != current &&
					statementMaySuppressFailure(tryStatement.FinallyBlock) {
					return false
				}
				if catchCanSuppress &&
					tryStatement.TryBlock == current && tryStatement.CatchClause != nil {
					catchClause := tryStatement.CatchClause.AsCatchClause()
					if catchClause == nil || !statementAlwaysThrows(catchClause.Block) {
						return false
					}
				}
			}
		}
		current = parent
	}
	return true
}

func statementAlwaysThrows(node *ast.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindThrowStatement:
		return true
	case ast.KindBlock:
		for _, statement := range node.Statements() {
			if statementAlwaysThrows(statement) {
				return true
			}
			if statementMaySuppressFailure(statement) {
				return false
			}
		}
		return false
	case ast.KindIfStatement:
		ifStatement := node.AsIfStatement()
		return ifStatement != nil &&
			ifStatement.ElseStatement != nil &&
			statementAlwaysThrows(ifStatement.ThenStatement) &&
			statementAlwaysThrows(ifStatement.ElseStatement)
	case ast.KindTryStatement:
		tryStatement := node.AsTryStatement()
		if tryStatement == nil {
			return false
		}
		if tryStatement.FinallyBlock != nil {
			if statementAlwaysThrows(tryStatement.FinallyBlock) {
				return true
			}
			if statementMaySuppressFailure(tryStatement.FinallyBlock) {
				return false
			}
		}
		return statementAlwaysThrows(tryStatement.TryBlock) &&
			(tryStatement.CatchClause == nil ||
				statementAlwaysThrows(tryStatement.CatchClause.AsCatchClause().Block))
	default:
		return false
	}
}

func statementMaySuppressFailure(node *ast.Node) bool {
	return statementMaySuppressFailureIn(node, false, false, nil)
}

func statementMaySuppressFailureIn(
	node *ast.Node,
	insideLoop bool,
	insideSwitch bool,
	localLabels []string,
) bool {
	if node == nil || IsFunction(node) {
		return false
	}
	switch node.Kind {
	case ast.KindReturnStatement:
		return true
	case ast.KindBreakStatement:
		label := node.AsBreakStatement().Label
		if label != nil {
			return !slices.Contains(localLabels, label.Text())
		}
		return !insideLoop && !insideSwitch
	case ast.KindContinueStatement:
		label := node.AsContinueStatement().Label
		if label != nil {
			return !slices.Contains(localLabels, label.Text())
		}
		return !insideLoop
	case ast.KindLabeledStatement:
		labeled := node.AsLabeledStatement()
		if labeled == nil {
			return false
		}
		nextLabels := localLabels
		if labeled.Label != nil {
			nextLabels = append(localLabels[:len(localLabels):len(localLabels)], labeled.Label.Text())
		}
		return statementMaySuppressFailureIn(labeled.Statement, insideLoop, insideSwitch, nextLabels)
	case ast.KindSwitchStatement:
		sw := node.AsSwitchStatement()
		if sw == nil {
			return false
		}
		return statementMaySuppressFailureIn(sw.CaseBlock, insideLoop, true, localLabels)
	case ast.KindForStatement,
		ast.KindForInStatement,
		ast.KindForOfStatement,
		ast.KindWhileStatement,
		ast.KindDoStatement:
		return statementMaySuppressFailureIn(node.Statement(), true, insideSwitch, localLabels)
	}
	found := false
	node.ForEachChild(func(child *ast.Node) bool {
		if statementMaySuppressFailureIn(child, insideLoop, insideSwitch, localLabels) {
			found = true
			return true
		}
		return false
	})
	return found
}
