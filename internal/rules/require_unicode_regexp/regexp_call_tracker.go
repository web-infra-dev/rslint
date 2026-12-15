package require_unicode_regexp

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/referencetracker"
)

func sourceMayUseRegexpConstructor(ctx rule.RuleContext) bool {
	return referencetracker.SourceMayUseGlobal(ctx, "RegExp")
}

func collectRegExpCalls(ctx rule.RuleContext) map[*ast.Node]int {
	var calls map[*ast.Node]int
	record := func(node *ast.Node) {
		if calls == nil {
			calls = make(map[*ast.Node]int)
		}
		calls[node]++
	}
	referencetracker.New(ctx).TrackGlobals(map[string]*referencetracker.Trace{
		"RegExp": {Call: record, Construct: record},
	})
	return calls
}
