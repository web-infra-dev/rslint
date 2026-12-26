package url

import (
	"cmp"
	_ "embed"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/node/nodeutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/referencetracker"
)

//go:embed url.schema.json
var schemaJSON []byte

var (
	urlGlobalSpec = referencetracker.NewGlobalTraceSpec(map[string]*referencetracker.TraceSpec[struct{}]{
		"URL": {Events: referencetracker.EventRead},
	})
	urlModuleSpec = nodeutil.NewModuleTraceSpec(map[string]*referencetracker.TraceSpec[struct{}]{
		"url": {Properties: map[string]*referencetracker.TraceSpec[struct{}]{
			"URL": {Events: referencetracker.EventRead},
		}},
	})
)

// https://github.com/eslint-community/eslint-plugin-n/blob/v18.3.0/lib/rules/prefer-global/url.js
var PreferGlobalURLRule = rule.Rule{
	Name:   "node/prefer-global/url",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		preferModule := len(options) > 0 && options[0] == "never"
		message := rule.RuleMessage{
			Id:          "preferGlobal",
			Description: "Unexpected use of 'require(\"url\").URL'. Use the global variable 'URL' instead.",
		}
		if preferModule {
			message = rule.RuleMessage{
				Id:          "preferModule",
				Description: "Unexpected use of the global variable 'URL'. Use 'require(\"url\").URL' instead.",
			}
		}
		return rule.RuleListeners{rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
			var references []*ast.Node
			collect := func(ev referencetracker.Event[struct{}]) {
				// JSDoc types are comments in ESLint, not global reads.
				if !utils.IsJSDocSyntaxNode(ev.Node) {
					references = append(references, ev.Node)
				}
			}
			if preferModule {
				if !referencetracker.SourceMayUseGlobal(ctx, "URL") {
					return
				}
				referencetracker.NewSpecTracker(referencetracker.New(ctx), collect).TrackGlobals(urlGlobalSpec)
			} else {
				nodeutil.TrackModuleSpecs(ctx, nil, urlModuleSpec, collect)
			}
			slices.SortStableFunc(references, func(a, b *ast.Node) int { return cmp.Compare(a.Pos(), b.Pos()) })
			for _, node := range references {
				ctx.ReportNode(node, message)
			}
		}}
	},
}
