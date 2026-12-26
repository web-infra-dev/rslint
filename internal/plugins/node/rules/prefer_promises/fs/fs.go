package fs

import (
	"cmp"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/node/nodeutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/referencetracker"
)

var fsModuleSpec = func() *nodeutil.ModuleTraceSpec[string] {
	properties := make(map[string]*referencetracker.TraceSpec[string], 30)
	for _, name := range []string{
		"access", "copyFile", "open", "rename", "truncate", "rmdir", "mkdir",
		"readdir", "readlink", "symlink", "lstat", "stat", "link", "unlink",
		"chmod", "lchmod", "lchown", "chown", "utimes", "realpath", "mkdtemp",
		"writeFile", "appendFile", "readFile", "cp", "glob", "lutimes", "opendir",
		"rm", "statfs",
	} {
		properties[name] = &referencetracker.TraceSpec[string]{
			Events: referencetracker.EventCall,
			Value:  name,
		}
	}
	return nodeutil.NewModuleTraceSpec(map[string]*referencetracker.TraceSpec[string]{
		"fs": {Properties: properties},
	})
}()

// https://github.com/eslint-community/eslint-plugin-n/blob/v18.3.0/lib/rules/prefer-promises/fs.js
var PreferPromisesFSRule = rule.Rule{
	Name:   "node/prefer-promises/fs",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		return rule.RuleListeners{rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
			type diagnostic struct {
				node *ast.Node
				name string
			}
			var diagnostics []diagnostic
			nodeutil.TrackModuleSpecs(ctx, nil, fsModuleSpec, func(ev referencetracker.Event[string]) {
				diagnostics = append(diagnostics, diagnostic{ev.Node, ev.Value})
			})
			// Module loaders and ESM imports are traced in separate passes.
			slices.SortStableFunc(diagnostics, func(a, b diagnostic) int {
				return cmp.Compare(a.node.Pos(), b.node.Pos())
			})
			for _, diagnostic := range diagnostics {
				ctx.ReportNode(diagnostic.node, rule.RuleMessage{
					Id:          "preferPromises",
					Description: "Use 'fs.promises." + diagnostic.name + "()' instead.",
				})
			}
		}}
	},
}
