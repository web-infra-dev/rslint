package no_restricted_jest_methods

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	jestUtils "github.com/web-infra-dev/rslint/internal/plugins/jest/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	rslintUtils "github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed no_restricted_jest_methods.schema.json
var schemaJSON []byte

type restrictedMethod struct {
	Message string
	HasMsg  bool
}

func buildRestrictedJestMethodMessage(method string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "restrictedJestMethod",
		Description: "Use of `" + method + "` is disallowed",
		Data: map[string]string{
			"restriction": method,
		},
	}
}

func buildRestrictedJestMethodWithMessage(method string, message string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "restrictedJestMethodWithMessage",
		Description: message,
		Data: map[string]string{
			"message":     message,
			"restriction": method,
		},
	}
}

const maxPreFilterNames = 8

type parsedOptions struct {
	methods map[string]restrictedMethod
	names   []string
}

func resolveOptions(ctx rule.RuleContext, options []any) parsedOptions {
	if len(options) == 0 {
		return parsedOptions{}
	}
	return rule.CachedByOptions(ctx, options, func() parsedOptions {
		return parseOptions(options)
	})
}

func parseOptions(options []any) parsedOptions {
	if len(options) == 0 {
		return parsedOptions{}
	}

	raw, ok := options[0].(map[string]interface{})
	if !ok {
		return parsedOptions{}
	}

	restricted := make(map[string]restrictedMethod, len(raw))
	for method, rawMessage := range raw {
		if rawMessage == nil {
			restricted[method] = restrictedMethod{}
			continue
		}

		message, ok := rawMessage.(string)
		if !ok {
			continue
		}

		if message == "" {
			restricted[method] = restrictedMethod{}
			continue
		}

		restricted[method] = restrictedMethod{
			Message: message,
			HasMsg:  true,
		}
	}

	var names []string
	if len(restricted) > 0 && len(restricted) <= maxPreFilterNames {
		names = make([]string, 0, len(restricted))
		for method := range restricted {
			if method == "" {
				names = nil
				break
			}
			names = append(names, method)
		}
	}

	return parsedOptions{methods: restricted, names: names}
}

func isNestedJestFnCall(node *ast.Node) bool {
	if node == nil || node.Parent == nil {
		return false
	}

	parent := node.Parent
	for parent != nil && parent.Kind == ast.KindParenthesizedExpression {
		parent = parent.Parent
	}

	if parent == nil {
		return false
	}

	return parent.Kind == ast.KindCallExpression ||
		parent.Kind == ast.KindPropertyAccessExpression ||
		parent.Kind == ast.KindElementAccessExpression
}

var NoRestrictedJestMethodsRule = rule.Rule{
	Name:   "jest/no-restricted-jest-methods",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if len(options) == 0 || !jestUtils.MayContainJestUtilities(ctx) {
			return nil
		}
		restricted := resolveOptions(ctx, options)
		if len(restricted.methods) == 0 {
			return nil
		}
		if len(restricted.names) > 0 &&
			!rslintUtils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, restricted.names...) {
			return nil
		}
		return runNoRestrictedJestMethods(ctx, restricted.methods)
	},
}

func runNoRestrictedJestMethods(ctx rule.RuleContext, restrictedMethods map[string]restrictedMethod) rule.RuleListeners {
	analysis := jestUtils.GetJestCallAnalysis(ctx)

	return rule.RuleListeners{
		ast.KindCallExpression: func(node *ast.Node) {
			if isNestedJestFnCall(node) {
				return
			}

			jestFnCall := analysis.ParseFnCall(node)
			if jestFnCall == nil || jestFnCall.Kind != jestUtils.JestFnTypeJest || len(jestFnCall.Members) == 0 {
				return
			}

			method := jestFnCall.Members[0]
			restriction, ok := restrictedMethods[method]
			if !ok {
				return
			}

			reportRange, ok := jestUtils.JestFnMemberEntriesRange(ctx.SourceFile, jestFnCall.MemberEntries)
			if !ok {
				return
			}

			if restriction.HasMsg {
				ctx.ReportRange(reportRange, buildRestrictedJestMethodWithMessage(method, restriction.Message))
			} else {
				ctx.ReportRange(reportRange, buildRestrictedJestMethodMessage(method))
			}
		},
	}
}
