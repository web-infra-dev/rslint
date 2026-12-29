package getter_return

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/accessor"
	"github.com/web-infra-dev/rslint/internal/utils/cfg"
)

//go:embed getter_return.schema.json
var schemaJSON []byte

// Options for getter-return rule
type Options struct {
	AllowImplicit bool `json:"allowImplicit"`
}

func parseOptions(options []any) Options {
	opts := Options{
		AllowImplicit: false,
	}

	if len(options) == 0 {
		return opts
	}

	optsMap, _ := options[0].(map[string]any)
	if v, ok := optsMap["allowImplicit"].(bool); ok {
		opts.AllowImplicit = v
	}
	return opts
}

func buildExpectedMessage(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "expected",
		Description: "Expected to return a value in " + name + ".",
		Data:        map[string]string{"name": name},
	}
}

func buildExpectedAlwaysMessage(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "expectedAlways",
		Description: "Expected " + name + " to always return a value.",
		Data:        map[string]string{"name": name},
	}
}

func reportEmptyReturns(ctx rule.RuleContext, funcNode *ast.Node, body *ast.Node) (string, rule.RuleMessage) {
	name := utils.GetFunctionNameWithKindCore(funcNode)
	message := buildExpectedMessage(name)
	ast.ForEachReturnStatement(body, func(stmt *ast.Node) bool {
		if stmt.Expression() == nil {
			ctx.ReportNode(stmt, message)
		}
		return false
	})
	return name, message
}

func eslintEndReachable(funcNode *ast.Node, body *ast.Node) bool {
	statements := body.Statements()
	if len(statements) == 0 {
		return true
	}
	switch statements[len(statements)-1].Kind {
	case ast.KindReturnStatement, ast.KindThrowStatement:
		return false
	}
	return cfg.Build(funcNode, cfg.Hooks[struct{}]{}).EndReachable
}

// reportGetterReturn mirrors ESLint's code-path checks for one getter. A bare
// return is reported at the return itself unless allowImplicit is enabled. If
// the function end is reachable, the missing path is reported at the function
// head and any kind of return selects expectedAlways.
func reportGetterReturn(ctx rule.RuleContext, funcNode *ast.Node, opts Options) {
	if funcNode == nil {
		return
	}

	body := funcNode.Body()
	if body == nil || body.Kind != ast.KindBlock {
		return
	}

	var name string
	var expected rule.RuleMessage
	hasExpected := false
	analysis := utils.AnalyzeFunctionReturns(funcNode)
	// The binder supplies the return kinds cheaply, while ESLint's code-path
	// shape is authoritative for whether the getter can reach its end.
	analysis.EndReachable = eslintEndReachable(funcNode, body)
	if !opts.AllowImplicit && analysis.HasEmptyReturn {
		name, expected = reportEmptyReturns(ctx, funcNode, body)
		hasExpected = true
	}

	if !analysis.EndReachable {
		return
	}

	if name == "" {
		name = utils.GetFunctionNameWithKindCore(funcNode)
	}
	message := expected
	if analysis.HasReturnWithValue || analysis.HasEmptyReturn {
		message = buildExpectedAlwaysMessage(name)
	} else if !hasExpected {
		message = buildExpectedMessage(name)
	}
	ctx.ReportRange(utils.GetFunctionHeadLoc(ctx.SourceFile, funcNode), message)
}

func checkPropertyDescriptor(ctx rule.RuleContext, node *ast.Node, opts Options) {
	if !accessor.IsPropertyDescriptor(ctx, node, true) {
		return
	}

	for _, property := range node.Properties() {
		if property == nil || property.Name() == nil {
			continue
		}
		name, ok := utils.GetStaticPropertyName(property.Name())
		if !ok || name != "get" {
			continue
		}

		var getter *ast.Node
		switch property.Kind {
		case ast.KindPropertyAssignment:
			getter = utils.ESTreeRuntimeExpression(property.Initializer())
			if getter == nil || (getter.Kind != ast.KindFunctionExpression && getter.Kind != ast.KindArrowFunction) {
				continue
			}
		case ast.KindMethodDeclaration:
			getter = property
		default:
			continue
		}
		reportGetterReturn(ctx, getter, opts)
	}
}

func buildGetterReturnListeners(ctx rule.RuleContext, opts Options) rule.RuleListeners {
	listeners := rule.RuleListeners{
		ast.KindGetAccessor: func(node *ast.Node) {
			reportGetterReturn(ctx, node, opts)
		},
	}
	if accessor.MayHavePropertyDescriptorCall(ctx.SourceFile) {
		listeners[ast.KindObjectLiteralExpression] = func(node *ast.Node) {
			checkPropertyDescriptor(ctx, node, opts)
		}
	}
	return listeners
}

// GetterReturnRule enforces return statements in getters.
var GetterReturnRule = rule.Rule{
	Name:   "getter-return",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "get") {
			return nil
		}
		return buildGetterReturnListeners(ctx, parseOptions(options))
	},
}
