package no_var_requires

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
)

//go:embed no_var_requires.schema.json
var schemaJSON []byte

type Options struct {
	Allow []string `json:"allow"`
}

type parsedOptions struct {
	allowPatterns []*esregexp.RegExp
}

func parseOptions(options []any) parsedOptions {
	if len(options) == 0 {
		return parsedOptions{}
	}
	optMap, _ := options[0].(map[string]interface{})
	allowSlice, ok := optMap["allow"].([]interface{})
	if !ok || len(allowSlice) == 0 {
		return parsedOptions{}
	}
	patterns := make([]*esregexp.RegExp, 0, len(allowSlice))
	for _, item := range allowSlice {
		if str, ok := item.(string); ok {
			if re, err := esregexp.Compile(str, "u"); err == nil {
				patterns = append(patterns, re)
			}
		}
	}
	return parsedOptions{allowPatterns: patterns}
}

// Keep listener construction outside Run so ctx does not escape on files
// rejected by the identifier fast path.
func buildListeners(ctx rule.RuleContext, allowPatterns []*esregexp.RegExp) rule.RuleListeners {
	isImportPathAllowed := func(importPath string) bool {
		for _, pattern := range allowPatterns {
			if pattern.TestOrTimeout(importPath) {
				return true
			}
		}
		return false
	}

	return rule.RuleListeners{
		ast.KindCallExpression: func(node *ast.Node) {
			callExpr := node.AsCallExpression()
			callee := ast.SkipParentheses(callExpr.Expression)
			if callee == nil || callee.Kind != ast.KindIdentifier || callee.Text() != "require" {
				return
			}

			// Only literal strings and templates without substitutions are
			// static here. Their AST text is already decoded, including an
			// empty string; parentheses are transparent in the upstream AST.
			if args := callExpr.Arguments; args != nil && len(args.Nodes) > 0 {
				arg := ast.SkipParentheses(args.Nodes[0])
				if value, ok := utils.GetStaticStringLiteralValue(arg); ok && isImportPathAllowed(value) {
					return
				}
			}

			// ESTree omits parentheses. Match the immediate semantic parent,
			// rather than treating every descendant of a variable as an import.
			parent := node.Parent
			for parent != nil && parent.Kind == ast.KindParenthesizedExpression {
				parent = parent.Parent
			}
			if parent == nil {
				return
			}
			switch parent.Kind {
			case ast.KindCallExpression, ast.KindPropertyAccessExpression,
				ast.KindElementAccessExpression, ast.KindNewExpression,
				ast.KindAsExpression, ast.KindTypeAssertionExpression,
				ast.KindVariableDeclaration:
				// findVariable in typescript-eslint counts identifiers in
				// both type and value spaces. Keep lookup lexical to this
				// file so ambient globals from other files never hide reports.
				symbol := ctx.Refs.ResolveInFileWithMeaning(callee,
					ast.SymbolFlagsValue|ast.SymbolFlagsType|ast.SymbolFlagsNamespace|ast.SymbolFlagsAlias)
				if symbol != nil && len(symbol.Declarations()) > 0 {
					return
				}
				ctx.ReportNode(node, rule.RuleMessage{
					Description: "Require statement not part of import statement.",
					Id:          "noVarReqs",
				})
			}
		},
	}
}

var NoVarRequiresRule = rule.CreateRule(rule.Rule{
	Name:   "no-var-requires",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "require") {
			return nil
		}

		var allowPatterns []*esregexp.RegExp
		if len(options) > 0 {
			parsed := rule.CachedByOptions(ctx, options, func() parsedOptions {
				return parseOptions(options)
			})
			allowPatterns = parsed.allowPatterns
		}
		return buildListeners(ctx, allowPatterns)
	},
})
