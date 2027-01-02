package no_top_level_await

import (
	_ "embed"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/node/nodeutil"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/packagejson"
)

//go:embed no_top_level_await.schema.json
var schemaJSON []byte

// https://github.com/eslint-community/eslint-plugin-n/blob/v18.3.0/lib/rules/no-top-level-await.js
var NoTopLevelAwaitRule = rule.Rule{
	Name:   "node/no-top-level-await",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifierInContext(ctx, "await") {
			return nil
		}
		var opts map[string]any
		if len(options) > 0 {
			opts, _ = options[0].(map[string]any)
		}
		ignoreBin, _ := opts["ignoreBin"].(bool)
		if ignoreBin && strings.HasPrefix(ctx.SourceFile.Text(), "#!/usr/bin/env") {
			return nil
		}
		fileName := ctx.SourceFile.FileName().AsString()
		if fileName == "<input>" {
			return nil
		}

		// Copy after early exits so ctx does not escape on the fast path.
		ruleCtx := ctx
		publishedChecked := false
		isPublished := false
		checkPublished := func() bool {
			if !publishedChecked {
				publishedChecked = true
				program := lintprogram.FromContext(&ruleCtx)
				if program == nil {
					return false
				}
				pkg := packagejson.FindNearestValid(program, fileName)
				if pkg == nil {
					return false
				}
				relative := tspath.GetRelativePathFromDirectory(pkg.Directory(), fileName, tspath.CaseSensitive)
				converted, ok := nodeutil.ConvertPathForContext(ruleCtx, relative, options)
				if !ok {
					return false
				}
				absolute := tspath.ResolvePath(pkg.Directory(), converted)
				if ignoreBin && nodeutil.IsBinFile(program, pkg, absolute) || nodeutil.IsUnpublished(program, pkg, absolute) {
					return false
				}
				isPublished = true
			}
			return isPublished
		}

		report := func(node *ast.Node) {
			for child, parent := node, node.Parent; parent != nil; child, parent = parent, parent.Parent {
				// ESTree keeps computed method names and member decorators
				// outside the method's FunctionExpression.
				if ast.IsFunctionLikeDeclaration(parent) && child != parent.Name() && child.Kind != ast.KindDecorator {
					return
				}
			}
			if !checkPublished() {
				return
			}
			start := scanner.GetTokenPosOfNode(node, ruleCtx.SourceFile, false)
			ruleCtx.ReportRange(node.Loc.WithPos(start), rule.RuleMessage{
				Id:          "forbidden",
				Description: "Top-level `await` is forbidden in published modules.",
			})
		}
		return rule.RuleListeners{
			ast.KindAwaitExpression: report,
			ast.KindForOfStatement: func(node *ast.Node) {
				if node.AsForInOrOfStatement().AwaitModifier != nil {
					report(node)
				}
			},
			ast.KindVariableDeclarationList: func(node *ast.Node) {
				if ast.IsVarAwaitUsing(node) {
					// ESTree's statement declaration includes its semicolon;
					// a declaration in a loop header ends at the list itself.
					if node.Parent.Kind == ast.KindVariableStatement {
						node = node.Parent
					}
					report(node)
				}
			},
		}
	},
}
