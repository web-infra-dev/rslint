package referencetracker

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

type writeTracker struct {
	seen    map[aliasTrace]bool
	active  map[*ast.Node]bool
	targets map[*ast.Node][]mutation
}

// NewForWrites resolves computed keys along the entire path to a write.
// Diagnostic walks retain eslint-utils' scope-free property lookup.
func NewForWrites(ctx rule.RuleContext) *Tracker {
	tracker := New(ctx)
	tracker.propertyEvaluator = rulectx.ForWithCallEscapes(ctx)
	tracker.writes = &writeTracker{seen: make(map[aliasTrace]bool), active: make(map[*ast.Node]bool)}
	return tracker
}

func isMemberWrite(member *ast.Node) bool {
	outer := utils.OutermostTransparentExpression(member)
	return utils.IsWriteReference(outer) || outer.Parent != nil && outer.Parent.Kind == ast.KindDeleteExpression
}

func (value *Trace) writeProperty(name string, known bool) {
	if !known {
		// An unknown key can overwrite any member of this receiver.
		value.Write()
	} else if child := value.Properties[name]; child != nil && child.Write != nil {
		child.Write()
	}
}

// Index each invocation by its effective target expression. For bind, the
// target can be captured at a different site from the eventual write.
type mutation struct {
	method string
	args   []*ast.Node
	result *ast.Node // Object methods return their target, Reflect methods do not.
}

func mutationTargets(ctx rule.RuleContext) map[*ast.Node][]mutation {
	tracker := NewForWrites(ctx)
	tracker.callLimit = 1
	tracker.writes.targets = make(map[*ast.Node][]mutation)
	methods := func(root *Trace, returnsTarget bool, names ...string) *Trace {
		for _, name := range names {
			root.Properties[name] = tracker.mutatorTrace(name, returnsTarget, nil)
		}
		return root
	}
	// Object and new Object return their argument when it is already an object.
	object := tracker.mutatorTrace("Object", true, nil)
	object.Construct = object.Call
	tracker.TrackGlobals(map[string]*Trace{
		"Object":  methods(object, true, "assign", "defineProperties", "defineProperty", "setPrototypeOf", "freeze", "seal", "preventExtensions"),
		"Reflect": methods(&Trace{Properties: make(map[string]*Trace)}, false, "deleteProperty", "set", "defineProperty", "setPrototypeOf"),
	})
	return tracker.writes.targets
}

// Follow an expression that returns another tracked value. An alias can
// point back to the very call that creates it, as in f = f.bind(null, g).
func (tracker *Tracker) trackResult(call *ast.Node, value *Trace) {
	if tracker.writes.active[call] {
		return
	}
	tracker.writes.active[call] = true
	tracker.TrackExpression(call, value)
	delete(tracker.writes.active, call)
}

func (tracker *Tracker) arrayElements(node *ast.Node) ([]*ast.Node, bool) {
	node = utils.SkipAssertionsAndParens(node)
	if init, ok := tracker.propertyNames().ResolveIdentifierInitializer(node); ok {
		node = utils.SkipAssertionsAndParens(init)
	}
	if ast.IsArrayLiteralExpression(node) {
		return node.AsArrayLiteralExpression().Elements.Nodes, true
	}
	return nil, false
}

func (tracker *Tracker) mutatorTrace(method string, returnsTarget bool, bound []*ast.Node) *Trace {
	record := func(call *ast.Node, args []*ast.Node) {
		if len(bound) != 0 {
			args = slices.Concat(bound, args)
		}
		if len(args) == 0 {
			return
		}
		if ast.IsSpreadElement(args[0]) {
			if elements, ok := tracker.arrayElements(args[0].Expression()); ok {
				args = slices.Concat(elements, args[1:])
				if len(args) == 0 {
					return
				}
			}
		}
		m := mutation{method: method, args: args}
		if returnsTarget {
			m.result = call
		}
		tracker.writes.targets[args[0]] = append(tracker.writes.targets[args[0]], m)
		if method == "set" && len(args) >= 4 {
			// Reflect.set can write through its optional receiver.
			tracker.writes.targets[args[3]] = append(tracker.writes.targets[args[3]], m)
		}
	}
	return &Trace{
		Call: func(call *ast.Node) { record(call, call.Arguments()) },
		Properties: map[string]*Trace{
			"call": {Call: func(call *ast.Node) {
				record(call, withoutThisArg(call.Arguments()))
			}},
			"apply": {Call: func(call *ast.Node) {
				args := call.Arguments()
				if utils.IsSpecificMemberAccess(ast.SkipParentheses(call.Expression()), "Reflect", "apply") {
					args = withoutThisArg(args)
				}
				if len(args) < 2 {
					record(call, nil)
				} else if elements, ok := tracker.arrayElements(args[1]); ok {
					record(call, elements)
				} else if len(bound) != 0 {
					// A bound target receives an unknown argument list.
					record(call, []*ast.Node{nil})
				}
			}},
			"bind": {Call: func(call *ast.Node) {
				args := slices.Concat(bound, withoutThisArg(call.Arguments()))
				tracker.trackResult(call, tracker.mutatorTrace(method, returnsTarget, args))
			}},
		},
	}
}

func withoutThisArg(args []*ast.Node) []*ast.Node {
	return args[min(1, len(args)):]
}

func (tracker *Tracker) trackArgument(call, node *ast.Node, value *Trace) {
	if value.Write != nil {
		tracker.trackMutations(node, value)
		return
	}
	// Reflect.apply(fn, receiver, args) invokes fn.apply(receiver, args).
	callee := ast.SkipParentheses(call.Expression())
	if apply := value.Properties["apply"]; apply != nil && len(call.Arguments()) > 0 && call.Arguments()[0] == node &&
		utils.IsSpecificMemberAccess(callee, "Reflect", "apply") && tracker.isGlobalReference(ast.SkipParentheses(utils.AccessExpressionObject(callee))) {
		tracker.invoke(call, apply)
	}
}

func (tracker *Tracker) trackMutations(target *ast.Node, value *Trace) {
	if tracker.writes.targets == nil {
		tracker.writes.targets = mutationTargets(tracker.ctx)
	}
	for _, m := range tracker.writes.targets[target] {
		if len(m.args) >= 2 {
			value.writeArguments(m.method, m.args, tracker.propertyNames())
		}
		if m.result != nil {
			tracker.trackResult(m.result, value)
		}
	}
}

func (value *Trace) writeArguments(method string, args []*ast.Node, evaluator *staticeval.StaticStringEvaluator) {
	switch method {
	case "Object", "freeze", "seal", "preventExtensions":
		return
	case "assign", "defineProperties":
		if method == "defineProperties" {
			args = args[:2]
		}
		for _, source := range args[1:] {
			source = utils.SkipAssertionsAndParens(source)
			if source == nil || !ast.IsObjectLiteralExpression(source) {
				value.Write()
				return
			}
			for _, property := range source.AsObjectLiteralExpression().Properties.Nodes {
				value.writeProperty(evaluator.EvalPropertyName(property.Name()))
			}
		}
	case "setPrototypeOf":
		value.Write()
	default:
		value.writeProperty(evaluator.EvalToString(args[1]))
	}
}
