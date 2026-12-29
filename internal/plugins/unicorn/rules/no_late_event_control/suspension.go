package no_late_event_control

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
)

var (
	afterSuspension = rule.RuleMessage{
		Id:          "after-suspension",
		Description: "has no effect after the handler suspends. Call it before `await` or `yield` while the event is still being dispatched.",
	}
	inGenerator = rule.RuleMessage{
		Id:          "in-generator",
		Description: "is not called during event dispatch inside a generator function. Use a normal function handler instead.",
	}
	inNestedFunction = rule.RuleMessage{
		Id:          "in-nested-function",
		Description: "may run after synchronous event dispatch has finished. Call it in the outer handler before deferring work.",
	}
)

type handlerTiming struct {
	// firstSuspension caches the earliest post-order suspension node
	// (await, yield, or `for await`) whose enclosing execution context is the
	// key handler, or nil when none exists.
	firstSuspension map[*ast.Node]*ast.Node
	loops           map[*ast.Node]bool
}

func (timing *handlerTiming) hasSuspensionBefore(node, handler *ast.Node) bool {
	if handler == nil {
		return false
	}
	first, known := timing.firstSuspension[handler]
	if !known {
		first = findFirstSuspensionInHandler(handler)
		if timing.firstSuspension == nil {
			timing.firstSuspension = make(map[*ast.Node]*ast.Node)
		}
		timing.firstSuspension[handler] = first
	}
	return nodeExitsBefore(first, node, handler)
}

func findFirstSuspensionInHandler(handler *ast.Node) *ast.Node {
	var found *ast.Node
	var walk func(node *ast.Node) bool
	walk = func(node *ast.Node) bool {
		if node == nil {
			return false
		}
		if ast.IsFunctionLikeDeclaration(node) || ast.IsPropertyDeclaration(node) {
			if node.ForEachChild(func(child *ast.Node) bool {
				return !startsExecutionContext(node, child) && walk(child)
			}) {
				return true
			}
		} else if node.ForEachChild(walk) {
			return true
		}
		switch node.Kind {
		case ast.KindAwaitExpression, ast.KindYieldExpression:
			found = node
			return true
		case ast.KindForOfStatement:
			if isAsyncIteration(node) {
				found = node
				return true
			}
		}
		return false
	}
	if ast.IsFunctionLikeDeclaration(handler) || ast.IsPropertyDeclaration(handler) {
		handler.ForEachChild(func(child *ast.Node) bool {
			return startsExecutionContext(handler, child) && walk(child)
		})
	} else {
		walk(handler)
	}
	return found
}

// nodeExitsBefore reports whether AST node a exits strictly before b in a
// post-order traversal of stop.
func nodeExitsBefore(a, b, stop *ast.Node) bool {
	if a == nil || b == nil || a == b {
		return false
	}
	for curr := b.Parent; curr != nil && curr != stop; curr = curr.Parent {
		if curr == a {
			return false
		}
	}
	for curr := a.Parent; curr != nil && curr != stop; curr = curr.Parent {
		if curr == b {
			return true
		}
	}
	return a.Pos() < b.Pos()
}

func (timing *handlerTiming) lateCall(node, handler *ast.Node) rule.RuleMessage {
	context, child := enclosingExecutionContext(node)
	if context != handler {
		return inNestedFunction
	}
	flags := ast.GetFunctionFlags(handler)
	if flags&ast.FunctionFlagsGenerator != 0 {
		if child == handler.Body() {
			return inGenerator
		}
		return rule.RuleMessage{}
	}
	if timing.hasSuspensionBefore(node, handler) || flags&ast.FunctionFlagsAsync != 0 && timing.isInsideSuspendingLoop(node, handler) {
		return afterSuspension
	}
	return rule.RuleMessage{}
}

func enclosingExecutionContext(node *ast.Node) (*ast.Node, *ast.Node) {
	for child, parent := node, node.Parent; parent != nil; child, parent = parent, parent.Parent {
		if startsExecutionContext(parent, child) {
			return parent, child
		}
	}
	return nil, nil
}

func startsExecutionContext(parent, child *ast.Node) bool {
	if ast.IsFunctionLikeDeclaration(parent) {
		// Method names and decorators run during object or class evaluation.
		return child != parent.Name() && !ast.IsDecorator(child)
	}
	// Instance fields run at construction. The field name and static fields
	// run during class evaluation.
	return ast.IsPropertyDeclaration(parent) && child == parent.Initializer() && !ast.IsStatic(parent)
}

func (timing *handlerTiming) isInsideSuspendingLoop(node, handler *ast.Node) bool {
	for child, parent := node, node.Parent; parent != nil && parent != handler; child, parent = parent, parent.Parent {
		if !isRepeatedLoopPart(parent, child) {
			continue
		}
		suspends, known := timing.loops[parent]
		if !known {
			suspends = containsSuspension(parent)
			if timing.loops == nil {
				timing.loops = make(map[*ast.Node]bool)
			}
			timing.loops[parent] = suspends
		}
		if suspends {
			return true
		}
	}
	return false
}

func isRepeatedLoopPart(loop, child *ast.Node) bool {
	switch loop.Kind {
	case ast.KindForStatement:
		return child != loop.Initializer()
	case ast.KindForInStatement, ast.KindForOfStatement:
		return child != loop.Expression()
	case ast.KindWhileStatement, ast.KindDoStatement:
		return true
	}
	return false
}

func containsSuspension(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindAwaitExpression, ast.KindYieldExpression:
		return true
	case ast.KindForOfStatement:
		if isAsyncIteration(node) {
			return true
		}
	}
	if ast.IsFunctionLikeDeclaration(node) || ast.IsPropertyDeclaration(node) {
		return node.ForEachChild(func(child *ast.Node) bool {
			return !startsExecutionContext(node, child) && containsSuspension(child)
		})
	}
	return node.ForEachChild(containsSuspension)
}

func isAsyncIteration(node *ast.Node) bool {
	return node.AsForInOrOfStatement().AwaitModifier != nil
}
