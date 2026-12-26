package text_encoder

import (
	"cmp"
	_ "embed"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/node/nodeutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/referencetracker"
)

//go:embed text_encoder.schema.json
var schemaJSON []byte

var (
	textEncoderGlobalSpec = referencetracker.NewGlobalTraceSpec(map[string]*referencetracker.TraceSpec[struct{}]{
		"TextEncoder": {Events: referencetracker.EventRead},
	})
	textEncoderModuleSpec = nodeutil.NewModuleTraceSpec(map[string]*referencetracker.TraceSpec[struct{}]{
		"util": {Properties: map[string]*referencetracker.TraceSpec[struct{}]{
			"TextEncoder": {Events: referencetracker.EventRead},
		}},
	})
)

// https://github.com/eslint-community/eslint-plugin-n/blob/v18.3.0/lib/rules/prefer-global/text-encoder.js
var TextEncoderRule = rule.Rule{
	Name:   "node/prefer-global/text-encoder",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		preferModule := len(options) > 0 && options[0] == "never"
		return rule.RuleListeners{rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
			message := rule.RuleMessage{
				Id:          "preferGlobal",
				Description: "Unexpected use of 'require(\"util\").TextEncoder'. Use the global variable 'TextEncoder' instead.",
			}
			if preferModule {
				message = rule.RuleMessage{
					Id:          "preferModule",
					Description: "Unexpected use of the global variable 'TextEncoder'. Use 'require(\"util\").TextEncoder' instead.",
				}
			}
			var nodes []*ast.Node
			collect := func(ev referencetracker.Event[struct{}]) {
				nodes = append(nodes, ev.Node)
			}
			if preferModule {
				if !referencetracker.SourceMayUseGlobal(ctx, "TextEncoder") {
					return
				}
				referencetracker.NewSpecTracker(referencetracker.New(ctx), collect).TrackGlobals(textEncoderGlobalSpec)
			} else {
				nodeutil.TrackModuleSpecs(ctx, nil, textEncoderModuleSpec, collect)
			}
			slices.SortStableFunc(nodes, func(a, b *ast.Node) int { return cmp.Compare(a.Pos(), b.Pos()) })
			for _, node := range nodes {
				ctx.ReportNode(node, message)
			}
		}}
	},
}
