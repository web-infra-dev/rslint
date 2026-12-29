package max_expects

import (
	_ "embed"
	"fmt"
	"strconv"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	internalUtils "github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed max_expects.schema.json
var schemaJSON []byte

const defaultMax = 5

// CallKind is the role a call expression plays in assertion counting.
type CallKind uint8

const (
	CallNone CallKind = iota
	// CallTest is a final test registration; its callback gets its own count.
	CallTest
	// CallHook is a lifecycle hook registration; its body counts like a test
	// body, with a count of its own.
	CallHook
	// CallAssertion is a completed assertion that counts once.
	CallAssertion
)

// Runtime is the framework adapter for one file.
type Runtime struct {
	Classify func(*ast.Node) CallKind
	// TestCallbacks and HookCallbacks return the functions the framework
	// resolved as test and hook callbacks, including ones referenced by name.
	// Each is called at most once, on the first function the traversal enters.
	TestCallbacks func() map[*ast.Node]bool
	HookCallbacks func() map[*ast.Node]bool
}

type Config struct {
	Name    string
	MayRun  func(rule.RuleContext) bool
	Prepare func(rule.RuleContext) Runtime
}

type options struct {
	Max int
}

type frameKind uint8

const (
	frameInactive frameKind = iota
	frameTestCallback
	frameDetachedFunction
	frameRegistrationFallback
)

// owner is the node whose exit tears the frame down: the registration call for
// a fallback frame, the function itself for a callback or detached frame. Node
// identity is stable across the traversal and the traversal is strictly nested,
// so matching the owner on exit is enough to pair enter with exit — no separate
// record of what each enter did is needed.
//
// activationOwner is the function that positionally activated a fallback frame;
// its exit deactivates the frame again without popping it.
type countFrame struct {
	kind                   frameKind
	count                  int
	active                 bool
	owner                  *ast.Node
	activationOwner        *ast.Node
	callbackCandidateRoots []*ast.Node
}

type frameStack struct {
	frames []countFrame
}

type functionPushKind uint8

const (
	functionPushNone functionPushKind = iota
	functionPushTestCallback
	functionPushDetached
	functionActivateRegistrationFallback
)

func parseOptions(rawOptions []any) options {
	opts := options{Max: defaultMax}
	if len(rawOptions) == 0 {
		return opts
	}

	optsMap, _ := rawOptions[0].(map[string]any)
	if maxVal, ok := internalUtils.CoerceIntegral(optsMap["max"]); ok && maxVal >= 1 {
		opts.Max = maxVal
	}

	return opts
}

func buildExceededMaxAssertionMessage(count, maxAllowed int) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "exceededMaxAssertion",
		Description: fmt.Sprintf("Too many assertion calls (%d) - maximum allowed is %d", count, maxAllowed),
		Data: map[string]string{
			"count": strconv.Itoa(count),
			"max":   strconv.Itoa(maxAllowed),
		},
	}
}

func newFrameStack() frameStack {
	return frameStack{
		frames: []countFrame{{
			kind:   frameInactive,
			active: false,
		}},
	}
}

func (stack *frameStack) top() *countFrame {
	return &stack.frames[len(stack.frames)-1]
}

func (stack *frameStack) push(kind frameKind, active bool, owner *ast.Node, callbackCandidateRoots []*ast.Node) {
	stack.frames = append(stack.frames, countFrame{
		kind:                   kind,
		count:                  0,
		active:                 active,
		owner:                  owner,
		callbackCandidateRoots: callbackCandidateRoots,
	})
}

func (stack *frameStack) pop() {
	if len(stack.frames) <= 1 {
		return
	}
	stack.frames = stack.frames[:len(stack.frames)-1]
}

func (stack *frameStack) increment() int {
	top := stack.top()
	if !top.active {
		return 0
	}
	top.count++
	return top.count
}

func functionPushForNode(node *ast.Node, testCallbacks, hookCallbacks map[*ast.Node]bool) functionPushKind {
	if node == nil || node.Body() == nil {
		return functionPushNone
	}
	if testCallbacks[node] || hookCallbacks[node] {
		return functionPushTestCallback
	}

	switch node.Kind {
	case ast.KindFunctionExpression, ast.KindArrowFunction:
		parent := node.Parent
		for parent != nil && ast.IsOuterExpression(parent, ast.OEKParentheses|ast.OEKAssertions) {
			parent = parent.Parent
		}
		if parent != nil && parent.Kind == ast.KindCallExpression {
			return functionPushNone
		}
		return functionPushDetached
	case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
		return functionPushDetached
	case ast.KindFunctionDeclaration:
		return functionPushNone
	default:
		return functionPushNone
	}
}

func isObjectLiteralLike(node *ast.Node) bool {
	node = internalUtils.SkipAssertionsAndParens(node)
	return node != nil && node.Kind == ast.KindObjectLiteralExpression
}

func containsFallbackFunction(node *ast.Node) bool {
	if node == nil {
		return false
	}
	if ast.IsFunctionExpressionOrArrowFunction(node) && node.Body() != nil {
		return true
	}
	found := false
	node.ForEachChild(func(child *ast.Node) bool {
		if containsFallbackFunction(child) {
			found = true
			return true
		}
		return false
	})
	return found
}

// fallbackCandidateRoot is the argument subtree a callback may be found in. An
// object literal is never one: it is the options argument of an overload, and
// a function inside it is a property, not the registered callback.
func fallbackCandidateRoot(node *ast.Node) *ast.Node {
	node = internalUtils.SkipAssertionsAndParens(node)
	if node == nil || isObjectLiteralLike(node) {
		return nil
	}
	return node
}

// hookFallbackCandidateRoots answers the same question for a lifecycle hook,
// whose callback is the first argument rather than the second.
func hookFallbackCandidateRoots(call *ast.CallExpression) []*ast.Node {
	if call == nil || call.Arguments == nil || len(call.Arguments.Nodes) == 0 {
		return nil
	}
	if root := fallbackCandidateRoot(call.Arguments.Nodes[0]); root != nil {
		return []*ast.Node{root}
	}
	return nil
}

func registrationFallbackCandidateRoots(call *ast.CallExpression) []*ast.Node {
	if call == nil || call.Arguments == nil {
		return nil
	}

	args := call.Arguments.Nodes
	if len(args) < 2 || len(args) > 3 {
		return nil
	}

	candidateRoot := fallbackCandidateRoot

	if len(args) == 2 {
		if root := candidateRoot(args[1]); root != nil {
			return []*ast.Node{root}
		}
		return nil
	}

	if isObjectLiteralLike(args[1]) {
		if root := candidateRoot(args[2]); root != nil {
			return []*ast.Node{root}
		}
		return nil
	}

	// Prefer a function nested in the third argument: it identifies `(name,
	// options, callback)`, including when options is a variable or arbitrary
	// expression. Otherwise a function nested in the second argument identifies
	// a wrapped callback-first registration whose third argument is a timeout.
	// With no inline function in either position, keeping the overload-shaped
	// third root is harmless because it cannot activate the fallback frame.
	callbackIndex := 2
	if !containsFallbackFunction(args[2]) && containsFallbackFunction(args[1]) {
		callbackIndex = 1
	}
	if root := candidateRoot(args[callbackIndex]); root != nil {
		return []*ast.Node{root}
	}
	return nil
}

func nodeWithinSubtree(node *ast.Node, root *ast.Node) bool {
	for current := node; current != nil; current = current.Parent {
		if current == root {
			return true
		}
	}
	return false
}

func canActivateRegistrationFallback(frame *countFrame, node *ast.Node) bool {
	if frame == nil || frame.kind != frameRegistrationFallback || frame.active || frame.owner == nil {
		return false
	}
	for _, root := range frame.callbackCandidateRoots {
		if root != nil && nodeWithinSubtree(node, root) {
			return true
		}
	}
	return false
}

func NewRule(config Config) rule.Rule {
	return rule.Rule{
		Name:   config.Name,
		Schema: rule.NewSchema(schemaJSON),
		Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
			if config.MayRun != nil && !config.MayRun(ctx) {
				return nil
			}
			ruleCtx := ctx
			opts := parseOptions(options)
			runtime := config.Prepare(ruleCtx)
			var testCallbacks, hookCallbacks map[*ast.Node]bool
			callbacksResolved := false

			stack := newFrameStack()

			enterFunction := func(node *ast.Node) {
				if !callbacksResolved {
					testCallbacks = runtime.TestCallbacks()
					hookCallbacks = runtime.HookCallbacks()
					callbacksResolved = true
				}
				kind := functionPushForNode(node, testCallbacks, hookCallbacks)
				// A callback the parser could not resolve is recognised by position:
				// any function inside the registration's callback argument activates
				// the registration frame. That has to be checked on the detached
				// branch as well, because only a function whose immediate parent is
				// the wrapping call reaches functionPushNone — nesting it in a `new`,
				// an array, an object property, or a conditional makes it detached,
				// and pushing an inactive frame there would leave the body uncounted.
				if (kind == functionPushNone || kind == functionPushDetached) &&
					node != nil &&
					node.Body() != nil &&
					canActivateRegistrationFallback(stack.top(), node) {
					kind = functionActivateRegistrationFallback
				}
				switch kind {
				case functionPushTestCallback:
					stack.push(frameTestCallback, true, node, nil)
				case functionPushDetached:
					stack.push(frameDetachedFunction, stack.top().active, node, nil)
				case functionActivateRegistrationFallback:
					// Each activating function is a separate candidate callback,
					// such as either branch of a conditional, so it starts its own
					// count instead of continuing a sibling's.
					top := stack.top()
					top.active = true
					top.count = 0
					top.activationOwner = node
				}
			}

			// A function that changed no state owns neither the top frame nor its
			// activation, so both comparisons miss and the exit is a no-op.
			exitFunction := func(node *ast.Node) {
				top := stack.top()
				if top.owner == node {
					stack.pop()
					return
				}
				if top.activationOwner == node {
					top.active = false
					top.activationOwner = nil
				}
			}

			return rule.RuleListeners{
				ast.KindFunctionDeclaration:                      enterFunction,
				rule.ListenerOnExit(ast.KindFunctionDeclaration): exitFunction,
				ast.KindFunctionExpression:                       enterFunction,
				rule.ListenerOnExit(ast.KindFunctionExpression):  exitFunction,
				ast.KindArrowFunction:                            enterFunction,
				rule.ListenerOnExit(ast.KindArrowFunction):       exitFunction,
				ast.KindMethodDeclaration:                        enterFunction,
				rule.ListenerOnExit(ast.KindMethodDeclaration):   exitFunction,
				ast.KindGetAccessor:                              enterFunction,
				rule.ListenerOnExit(ast.KindGetAccessor):         exitFunction,
				ast.KindSetAccessor:                              enterFunction,
				rule.ListenerOnExit(ast.KindSetAccessor):         exitFunction,
				ast.KindConstructor:                              enterFunction,
				rule.ListenerOnExit(ast.KindConstructor):         exitFunction,
				ast.KindCallExpression: func(node *ast.Node) {
					switch runtime.Classify(node) {
					case CallTest:
						stack.push(
							frameRegistrationFallback,
							false,
							node,
							registrationFallbackCandidateRoots(node.AsCallExpression()),
						)
					case CallHook:
						// A hook body is test code and gets its own tally, the same as
						// a test body. Hooks have no resolved callback set, so the frame
						// is activated positionally, through the same candidate roots.
						stack.push(
							frameRegistrationFallback,
							false,
							node,
							hookFallbackCandidateRoots(node.AsCallExpression()),
						)
					case CallAssertion:
						count := stack.increment()
						if count > opts.Max {
							ruleCtx.ReportNode(node, buildExceededMaxAssertionMessage(count, opts.Max))
						}
					}
				},
				// Only a registration call owns a frame; every ordinary call misses
				// the comparison and does no bookkeeping at all.
				rule.ListenerOnExit(ast.KindCallExpression): func(node *ast.Node) {
					if stack.top().owner == node {
						stack.pop()
					}
				},
			}
		},
	}
}
