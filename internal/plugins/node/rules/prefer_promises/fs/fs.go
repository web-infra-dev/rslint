package fs

import (
	"cmp"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/node/nodeutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/referencetracker"
)

var fsModuleSpec = func() *nodeutil.ModuleTraceSpec[*rule.RuleMessage] {
	properties := make(map[string]*referencetracker.TraceSpec[*rule.RuleMessage], 30)
	for _, name := range []string{
		"access", "copyFile", "open", "rename", "truncate", "rmdir", "mkdir",
		"readdir", "readlink", "symlink", "lstat", "stat", "link", "unlink",
		"chmod", "lchmod", "lchown", "chown", "utimes", "realpath", "mkdtemp",
		"writeFile", "appendFile", "readFile", "cp", "glob", "lutimes", "opendir",
		"rm", "statfs",
	} {
		msg := &rule.RuleMessage{
			Id:          "preferPromises",
			Description: "Use 'fs.promises." + name + "()' instead.",
		}
		properties[name] = &referencetracker.TraceSpec[*rule.RuleMessage]{
			Events: referencetracker.EventCall,
			Value:  msg,
		}
	}
	return nodeutil.NewModuleTraceSpec(map[string]*referencetracker.TraceSpec[*rule.RuleMessage]{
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
				node    *ast.Node
				message *rule.RuleMessage
			}
			var diagnostics []diagnostic
			nodeutil.TrackModuleSpecs(ctx, nil, fsModuleSpec, func(ev referencetracker.Event[*rule.RuleMessage]) {
				diagnostics = append(diagnostics, diagnostic{ev.Node, ev.Value})
			})
			// Module loaders and ESM imports are traced in separate passes.
			slices.SortStableFunc(diagnostics, func(a, b diagnostic) int {
				return cmp.Compare(a.node.Pos(), b.node.Pos())
			})
			for _, diagnostic := range diagnostics {
				ctx.ReportNode(diagnostic.node, *diagnostic.message)
			}
		}}
	},
}
