package callback_return

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed callback_return.schema.json
var schemaJSON []byte

var missingReturn = rule.RuleMessage{
	Id:          "missingReturn",
	Description: "Expected return with your callback function.",
}

type parsedOptions struct {
	names               map[string]struct{}
	plainNames          []string
	allPlainIdentifiers bool
}

var defaultOptions = parsedOptions{
	names: map[string]struct{}{
		"callback": {},
		"cb":       {},
		"next":     {},
	},
	plainNames:          []string{"callback", "cb", "next"},
	allPlainIdentifiers: true,
}

func isPlainASCIIIdentifier(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		isStart := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == '$'
		if !isStart && (i == 0 || c < '0' || c > '9') {
			return false
		}
	}
	return true
}

func parseOptions(ctx rule.RuleContext, options []any) parsedOptions {
	if len(options) == 0 {
		return defaultOptions
	}
	return rule.CachedByOptions(ctx, options, func() parsedOptions {
		raw, ok := options[0].([]any)
		if !ok {
			return defaultOptions
		}
		if len(raw) == 0 {
			return parsedOptions{}
		}
		names := make(map[string]struct{}, len(raw))
		plainNames := make([]string, 0, len(raw))
		allPlain := true
		for _, item := range raw {
			s, ok := item.(string)
			if !ok {
				continue
			}
			if _, dup := names[s]; dup {
				continue
			}
			names[s] = struct{}{}
			if allPlain {
				if isPlainASCIIIdentifier(s) {
					plainNames = append(plainNames, s)
				} else {
					allPlain = false
					plainNames = nil
				}
			}
		}
		return parsedOptions{
			names:               names,
			plainNames:          plainNames,
			allPlainIdentifiers: allPlain && len(plainNames) > 0,
		}
	})
}

// https://github.com/eslint-community/eslint-plugin-n/blob/v18.3.0/lib/rules/callback-return.js
var CallbackReturnRule = rule.Rule{
	Name:   "node/callback-return",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(ctx, options)
		if len(opts.names) == 0 {
			return nil
		}
		if opts.allPlainIdentifiers && !utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, opts.plainNames...) {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx

		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				callee := utils.ESTreeCallCallee(node.AsCallExpression().Expression)
				if opts.allPlainIdentifiers {
					if callee == nil || callee.Kind != ast.KindIdentifier {
						return
					}
					name := callee.Text()
					if _, ok := opts.names[name]; !ok || scanner.GetSourceTextOfNodeFromSourceFile(ruleCtx.SourceFile, callee, false) != name {
						return
					}
				} else if !hasIdentifierReceiver(callee) {
					return
				} else if _, ok := opts.names[scanner.GetSourceTextOfNodeFromSourceFile(ruleCtx.SourceFile, callee, false)]; !ok {
					return
				}

				closest := ast.FindAncestor(node.Parent, func(parent *ast.Node) bool {
					switch parent.Kind {
					case ast.KindReturnStatement, ast.KindArrowFunction:
						return true
					case ast.KindBlock:
						return parent.Parent.Kind != ast.KindClassStaticBlockDeclaration
					}
					return false
				})
				if closest != nil {
					if closest.Kind != ast.KindBlock {
						return
					}
					statements := closest.AsBlock().Statements.Nodes
					if len(statements) > 0 {
						last := statements[len(statements)-1]
						if isCallbackExpression(node, last) && utils.IsFunctionLikeContainer(closest.Parent) {
							return
						}
						if last.Kind == ast.KindReturnStatement && len(statements) > 1 &&
							isCallbackExpression(node, statements[len(statements)-2]) {
							return
						}
					}
				}

				for child, parent := node, node.Parent; parent != nil; child, parent = parent, parent.Parent {
					// ESTree places method keys and decorators outside the function value.
					if utils.IsFunctionLikeContainer(parent) && parent.Body() != nil &&
						parent.Name() != child && child.Kind != ast.KindDecorator {
						ruleCtx.ReportNode(node, missingReturn)
						return
					}
				}
			},
		}
	},
}

// Upstream restricts the receiver chain, but accepts any property syntax.
// Callback names are matched against source text, including spaces and comments.
func hasIdentifierReceiver(node *ast.Node) bool {
	for node != nil {
		if node.Kind == ast.KindIdentifier {
			return true
		}
		object, _ := utils.MemberExpressionParts(node)
		node = utils.ESTreeCallCallee(object)
	}
	return false
}

func isCallbackExpression(call, statement *ast.Node) bool {
	// Optional calls have a ChainExpression wrapper in ESTree.
	if statement.Kind != ast.KindExpressionStatement || ast.IsOptionalChain(call) {
		return false
	}
	expression := utils.ESTreeRuntimeExpression(statement.AsExpressionStatement().Expression)
	if expression == call {
		return true
	}
	if expression.Kind == ast.KindBinaryExpression {
		binary := expression.AsBinaryExpression()
		// Assignments and sequences are separate expression kinds in ESTree.
		return !ast.IsAssignmentOperator(binary.OperatorToken.Kind) && binary.OperatorToken.Kind != ast.KindCommaToken &&
			utils.ESTreeRuntimeExpression(binary.Right) == call
	}
	return false
}
