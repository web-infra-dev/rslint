package referencetracker

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

func (tracker *Tracker) trackMemberWrite(member *ast.Node, value *Trace, name string, known bool) {
	outer := utils.OutermostTransparentExpression(member)
	if !utils.IsWriteReference(outer) && (outer.Parent == nil || outer.Parent.Kind != ast.KindDeleteExpression) {
		return
	}
	// Only write safety uses scope. Reads follow eslint-utils, which
	// does not resolve identifiers in computed property names.
	if !known {
		name, known = rulectx.ForWithCallEscapes(tracker.ctx).EvalAccessExpressionName(member)
	}
	value.writeProperty(name, known)
}

func (value *Trace) writeProperty(name string, known bool) {
	if !known {
		// An unknown key can overwrite any member of this receiver.
		value.Write()
	} else if child := value.Properties[name]; child != nil && child.Write != nil {
		child.Write()
	}
}

// Resolve mutators with the same alias and shadowing rules as their targets.
// Only build the index when a tracked receiver is passed to a call.
func mutationCalls(ctx rule.RuleContext) map[*ast.Node][]string {
	calls := make(map[*ast.Node][]string)
	methods := func(names ...string) *Trace {
		properties := make(map[string]*Trace, len(names))
		for _, name := range names {
			properties[name] = &Trace{Call: func(call *ast.Node) {
				calls[call] = append(calls[call], name)
			}}
		}
		return &Trace{Properties: properties}
	}
	tracker := New(ctx)
	tracker.callLimit = 1
	tracker.propertyEvaluator = rulectx.ForWithCallEscapes(ctx)
	tracker.TrackGlobals(map[string]*Trace{
		"Object":  methods("assign", "defineProperties", "defineProperty", "setPrototypeOf"),
		"Reflect": methods("deleteProperty", "set", "defineProperty", "setPrototypeOf"),
	})
	return calls
}

func (tracker *Tracker) trackMutation(call, argument *ast.Node, value *Trace) {
	args := call.Arguments()
	// Object and Reflect mutators take the target first. Reflect.set
	// can also write through its optional fourth argument.
	if len(args) < 2 || args[0] != argument && (len(args) < 4 || args[3] != argument) {
		return
	}
	if tracker.mutators == nil {
		tracker.mutators = mutationCalls(tracker.ctx)
	}
	for _, method := range tracker.mutators[call] {
		if args[0] == argument || method == "set" {
			value.writeArguments(method, args, rulectx.ForWithCallEscapes(tracker.ctx))
		}
	}
}

func (value *Trace) writeArguments(method string, args []*ast.Node, evaluator *staticeval.StaticStringEvaluator) {
	switch method {
	case "assign", "defineProperties":
		if method == "defineProperties" {
			args = args[:2]
		}
		for _, source := range args[1:] {
			source = utils.SkipAssertionsAndParens(source)
			if !ast.IsObjectLiteralExpression(source) {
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
