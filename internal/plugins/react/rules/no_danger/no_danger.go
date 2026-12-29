package no_danger

import (
	_ "embed"
	"path"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

//go:embed no_danger.schema.json
var schemaJSON []byte

var dangerousProps = map[string]bool{
	"dangerouslySetInnerHTML": true,
}

type dangerOptions struct {
	customComponentNames []string
}

func getDangerOptions(ctx rule.RuleContext, options []any) dangerOptions {
	if len(options) == 0 {
		return dangerOptions{}
	}
	return rule.CachedByOptions(ctx, options, func() dangerOptions {
		var customComponentNames []string
		optsMap, _ := options[0].(map[string]interface{})
		if arr, ok := optsMap["customComponentNames"].([]interface{}); ok {
			customComponentNames = make([]string, 0, len(arr))
			for _, item := range arr {
				if name, ok := item.(string); ok {
					customComponentNames = append(customComponentNames, name)
				}
			}
		}
		return dangerOptions{customComponentNames: customComponentNames}
	})
}

var NoDangerRule = rule.Rule{
	Name:   "react/no-danger",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !reactutil.SourceFileMayHaveJSX(ctx.SourceFile) ||
			!utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "dangerouslySetInnerHTML") {
			return nil
		}
		ruleCtx := ctx
		customComponentNames := getDangerOptions(ruleCtx, options).customComponentNames

		return rule.RuleListeners{
			ast.KindJsxAttribute: func(node *ast.Node) {
				attrName := reactutil.GetJsxPropName(node)
				if !dangerousProps[attrName] {
					return
				}

				parent := reactutil.GetJsxParentElement(node)
				if parent == nil {
					return
				}

				matched := reactutil.IsDOMComponent(parent)
				if !matched && len(customComponentNames) > 0 {
					functionName := getTagNameText(ruleCtx.SourceFile, reactutil.GetJsxTagName(parent))
					for _, pattern := range customComponentNames {
						// path.Match mirrors minimatch for the simple patterns this rule
						// accepts in practice (`*`, `Foo*`, `*Foo`, exact names). Component
						// names never contain `/`, so the separator restriction is moot.
						if ok, err := path.Match(pattern, functionName); ok && err == nil {
							matched = true
							break
						}
					}
				}
				if !matched {
					return
				}

				ruleCtx.ReportNode(node, rule.RuleMessage{
					Id:          "dangerousProp",
					Description: "Dangerous property '" + attrName + "' found",
				})
			},
		}
	},
}

// getTagNameText returns the full, structurally-correct tag-name string to
// match against `customComponentNames`.
//
// NOTE: Unlike eslint-plugin-react/no-danger, which only flattens one level
// of member access (`${nodeName.object.name}.${nodeName.property.name}` —
// producing `"undefined.C"` for `<A.B.C>`) and passes an Identifier AST node
// (not a string) into minimatch for `<ns:name>` — which throws `f.split is
// not a function` at runtime — rslint reads the raw source text. This gives
// the intuitive names (`"A.B.C"`, `"ns:name"`) so patterns like `["A.B.C"]`,
// `["A.*"]`, or `["svg:path"]` behave as users would expect. Divergence
// documented in no_danger.md.
func getTagNameText(sourceFile *ast.SourceFile, tagName *ast.Node) string {
	if tagName == nil {
		return ""
	}
	if tagName.Kind == ast.KindIdentifier {
		return tagName.AsIdentifier().Text
	}
	trimmed := utils.TrimNodeTextRange(sourceFile, tagName)
	return ecmascript.StringTrim(sourceFile.Text()[trimmed.Pos():trimmed.End()])
}
