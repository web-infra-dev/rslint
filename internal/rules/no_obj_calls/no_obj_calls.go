package no_obj_calls

import (
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/referencetracker"
)

var nonCallableGlobalNames = [...]string{
	"Atomics",
	"JSON",
	"Math",
	"Reflect",
	"Intl",
	"Temporal",
	"globalThis",
}

var nonCallableGlobalSet = func() map[string]bool {
	set := make(map[string]bool, len(nonCallableGlobalNames))
	for _, name := range nonCallableGlobalNames {
		set[name] = true
	}
	return set
}()

// nonCallableCandidateNames orders the most frequent built-in and global
// object roots first so matching files short-circuit in the fewest scans.
var nonCallableCandidateNames = [...]string{
	"Math",
	"JSON",
	"window",
	"globalThis",
	"self",
	"global",
	"Reflect",
	"Intl",
	"Atomics",
	"Temporal",
}

// Include declared global objects because a computed property can hide the built-in name.
// Check source text before Globals.Access so files without any candidate
// identifier never trigger lazy inline /* global */ directive parsing.
func sourceMayUseDeclaredNonCallableGlobal(ctx rule.RuleContext) bool {
	if !utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, nonCallableCandidateNames[:]...) {
		return false
	}
	for _, name := range nonCallableCandidateNames {
		if utils.SourceFileMayHaveIdentifier(ctx.SourceFile, name) && ctx.Globals.Access(name).IsDeclared() {
			return true
		}
	}
	return false
}

type trackedCall struct {
	node       *ast.Node
	globalName string
}

func collectCalls(ctx rule.RuleContext) []trackedCall {
	tracker := referencetracker.NewForReports(ctx)
	tracker.PreloadGlobals(nonCallableCandidateNames[:]...)

	var activeGlobalObjects [len(referencetracker.GlobalObjectNames)]bool
	hasGlobalObject := false
	for i, name := range referencetracker.GlobalObjectNames {
		if tracker.HasGlobalObjectCandidate(name, nonCallableGlobalSet) {
			activeGlobalObjects[i] = true
			hasGlobalObject = true
		}
	}

	var activeDirect [len(nonCallableGlobalNames)]bool
	hasDirect := false
	for i, name := range nonCallableGlobalNames {
		if tracker.HasGlobalReferenceCandidates(name) {
			activeDirect[i] = true
			hasDirect = true
		}
	}
	if !hasDirect && !hasGlobalObject {
		return nil
	}

	var calls []trackedCall
	callsNeedSort := false

	traces := make(map[string]*referencetracker.Trace, len(nonCallableGlobalNames))
	for i, name := range nonCallableGlobalNames {
		if !hasGlobalObject && !activeDirect[i] {
			continue
		}
		globalName := name
		record := func(node *ast.Node) {
			if len(calls) > 0 && calls[len(calls)-1].node.Pos() > node.Pos() {
				callsNeedSort = true
			}
			calls = append(calls, trackedCall{node: node, globalName: globalName})
		}
		traces[name] = &referencetracker.Trace{
			Call:      record,
			Construct: record,
		}
	}

	for i, name := range nonCallableGlobalNames {
		if activeDirect[i] {
			tracker.TrackGlobal(name, traces[name])
		}
	}
	if hasGlobalObject {
		globalObject := &referencetracker.Trace{Properties: traces}
		for i, name := range referencetracker.GlobalObjectNames {
			if activeGlobalObjects[i] {
				tracker.TrackGlobal(name, globalObject)
			}
		}
	}

	if callsNeedSort {
		sort.SliceStable(calls, func(i, j int) bool {
			return calls[i].node.Pos() < calls[j].node.Pos()
		})
	}
	return calls
}

func getCalleeName(node *ast.Node) string {
	node = ast.SkipParentheses(node)
	if node == nil {
		return "undefined"
	}
	switch node.Kind {
	case ast.KindPropertyAccessExpression:
		if name := node.AsPropertyAccessExpression().Name(); name != nil {
			return name.Text()
		}
		return "null"
	case ast.KindElementAccessExpression:
		argument := ast.SkipParentheses(node.AsElementAccessExpression().ArgumentExpression)
		if name, ok := utils.GetStaticExpressionValue(argument); ok {
			return name
		}
		// ESLint's reporting helper is deliberately narrower than
		// ReferenceTracker's computed-key evaluator and returns null for
		// folded/TS-wrapped keys.
		return "null"
	case ast.KindIdentifier:
		return node.AsIdentifier().Text
	}
	return "undefined"
}

func reportCall(
	ctx rule.RuleContext,
	node *ast.Node,
	globalName string,
	lastRefName *string,
	lastRefGlobal *string,
	lastRefMessage *rule.RuleMessage,
) {
	var callee *ast.Node
	switch node.Kind {
	case ast.KindCallExpression:
		callee = node.AsCallExpression().Expression
	case ast.KindNewExpression:
		callee = node.AsNewExpression().Expression
	default:
		return
	}

	name := getCalleeName(callee)
	textRange := node.Loc.WithPos(scanner.SkipTrivia(ctx.SourceFile.Text(), node.Pos()))
	if name == globalName {
		ctx.ReportRange(textRange, directCallMessages[globalName])
		return
	}
	if name != *lastRefName || globalName != *lastRefGlobal {
		*lastRefName = name
		*lastRefGlobal = globalName
		*lastRefMessage = rule.RuleMessage{
			Id:          "unexpectedRefCall",
			Description: "'" + name + "' is reference to '" + globalName + "', which is not a function.",
		}
	}
	ctx.ReportRange(textRange, *lastRefMessage)
}

var directCallMessages = func() map[string]rule.RuleMessage {
	messages := make(map[string]rule.RuleMessage, len(nonCallableGlobalNames))
	for _, name := range nonCallableGlobalNames {
		messages[name] = rule.RuleMessage{
			Id:          "unexpectedCall",
			Description: "'" + name + "' is not a function.",
		}
	}
	return messages
}()

// https://eslint.org/docs/latest/rules/no-obj-calls
var NoObjCallsRule = rule.Rule{
	Name:   "no-obj-calls",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !sourceMayUseDeclaredNonCallableGlobal(ctx) {
			return nil
		}

		calls := collectCalls(ctx)
		if len(calls) == 0 {
			return nil
		}
		// Copy after early exits so ctx does not escape on the fast path.
		ruleCtx := ctx
		return rule.RuleListeners{
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				var lastRefName, lastRefGlobal string
				var lastRefMessage rule.RuleMessage
				for _, call := range calls {
					reportCall(ruleCtx, call.node, call.globalName, &lastRefName, &lastRefGlobal, &lastRefMessage)
				}
			},
		}
	},
}
