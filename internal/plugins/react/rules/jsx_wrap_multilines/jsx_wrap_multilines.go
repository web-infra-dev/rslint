package jsx_wrap_multilines

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed jsx_wrap_multilines.schema.json
var schemaJSON []byte

type wrapOptions struct {
	declaration string
	assignment  string
	ret         string
	arrow       string
	condition   string
	logical     string
	prop        string
}

var defaultWrapOptions = wrapOptions{
	declaration: "parens",
	assignment:  "parens",
	ret:         "parens",
	arrow:       "parens",
	condition:   "ignore",
	logical:     "ignore",
	prop:        "ignore",
}

func applyOptionField(optsMap map[string]interface{}, key string, dst *string) {
	if val, ok := optsMap[key]; ok {
		switch v := val.(type) {
		case string:
			*dst = v
		case bool:
			if v {
				*dst = "parens"
			} else {
				*dst = "ignore"
			}
		}
	}
}

func getWrapOptions(ctx rule.RuleContext, raw []any) wrapOptions {
	if len(raw) == 0 {
		return defaultWrapOptions
	}
	return rule.CachedByOptions(ctx, raw, func() wrapOptions {
		opts := defaultWrapOptions
		optsMap, _ := raw[0].(map[string]interface{})
		if optsMap == nil {
			return opts
		}
		applyOptionField(optsMap, "declaration", &opts.declaration)
		applyOptionField(optsMap, "assignment", &opts.assignment)
		applyOptionField(optsMap, "return", &opts.ret)
		applyOptionField(optsMap, "arrow", &opts.arrow)
		applyOptionField(optsMap, "condition", &opts.condition)
		applyOptionField(optsMap, "logical", &opts.logical)
		applyOptionField(optsMap, "prop", &opts.prop)
		return opts
	})
}

// JsxWrapMultilinesRule enforces parentheses around multiline JSX.
var JsxWrapMultilinesRule = rule.Rule{
	Name:   "react/jsx-wrap-multilines",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !reactutil.SourceFileMayHaveJSX(ctx.SourceFile) {
			return nil
		}
		ruleCtx := ctx
		opts := getWrapOptions(ruleCtx, options)

		lineStarts := ruleCtx.SourceFile.ECMALineMap()

		isMultiline := func(node *ast.Node) bool {
			trimmed := utils.TrimNodeTextRange(ruleCtx.SourceFile, node)
			startLine := scanner.ComputeLineOfPosition(lineStarts, trimmed.Pos())
			endLine := scanner.ComputeLineOfPosition(lineStarts, trimmed.End())
			return startLine != endLine
		}

		isJSX := reactutil.IsJsxLike

		// Unwrap parenthesized expression to get the inner JSX node
		unwrapParens := func(node *ast.Node) *ast.Node {
			n := node
			for n != nil && n.Kind == ast.KindParenthesizedExpression {
				n = n.AsParenthesizedExpression().Expression
			}
			return n
		}

		isWrappedInParens := func(node *ast.Node) bool {
			return node.Parent != nil && node.Parent.Kind == ast.KindParenthesizedExpression
		}

		isParensOnSeparateLines := func(node *ast.Node) bool {
			if node.Parent == nil || node.Parent.Kind != ast.KindParenthesizedExpression {
				return false
			}
			paren := node.Parent
			parenTrimmed := utils.TrimNodeTextRange(ruleCtx.SourceFile, paren)
			innerTrimmed := utils.TrimNodeTextRange(ruleCtx.SourceFile, node)

			// Check that opening paren is followed by newline
			parenStartLine := scanner.ComputeLineOfPosition(lineStarts, parenTrimmed.Pos())
			innerStartLine := scanner.ComputeLineOfPosition(lineStarts, innerTrimmed.Pos())
			if parenStartLine == innerStartLine {
				return false
			}

			// Check that closing paren is preceded by newline
			innerEndLine := scanner.ComputeLineOfPosition(lineStarts, innerTrimmed.End())
			parenEndLine := scanner.ComputeLineOfPosition(lineStarts, parenTrimmed.End())
			return innerEndLine != parenEndLine
		}

		text := ruleCtx.SourceFile.Text()

		checkJSX := func(jsxNode *ast.Node, setting string) {
			if setting == "ignore" {
				return
			}
			if jsxNode == nil || !isMultiline(jsxNode) {
				return
			}

			wrapped := isWrappedInParens(jsxNode)

			switch setting {
			case "parens":
				if !wrapped {
					ruleCtx.ReportNodeWithDeferredFixes(jsxNode, rule.RuleMessage{
						Id:          "missingParens",
						Description: "Missing parentheses around multilines JSX",
					}, func() []rule.RuleFix {
						jsxTrimmed := utils.TrimNodeTextRange(ruleCtx.SourceFile, jsxNode)
						return []rule.RuleFix{
							{Text: "(", Range: core.NewTextRange(jsxTrimmed.Pos(), jsxTrimmed.Pos())},
							{Text: ")", Range: core.NewTextRange(jsxTrimmed.End(), jsxTrimmed.End())},
						}
					})
				}
			case "parens-new-line":
				if !wrapped {
					ruleCtx.ReportNodeWithDeferredFixes(jsxNode, rule.RuleMessage{
						Id:          "missingParens",
						Description: "Missing parentheses around multilines JSX",
					}, func() []rule.RuleFix {
						jsxTrimmed := utils.TrimNodeTextRange(ruleCtx.SourceFile, jsxNode)
						// Get indentation of the JSX node's line
						jsxLine := scanner.ComputeLineOfPosition(lineStarts, jsxTrimmed.Pos())
						jsxLineStart := int(lineStarts[jsxLine])
						indentEnd := jsxLineStart
						for indentEnd < jsxTrimmed.Pos() && (text[indentEnd] == ' ' || text[indentEnd] == '\t') {
							indentEnd++
						}
						outerIndent := text[jsxLineStart:indentEnd]
						return []rule.RuleFix{
							{Text: "(\n" + outerIndent, Range: core.NewTextRange(jsxTrimmed.Pos(), jsxTrimmed.Pos())},
							{Text: "\n" + outerIndent + ")", Range: core.NewTextRange(jsxTrimmed.End(), jsxTrimmed.End())},
						}
					})
				} else if !isParensOnSeparateLines(jsxNode) {
					ruleCtx.ReportNode(jsxNode, rule.RuleMessage{
						Id:          "parensOnNewLines",
						Description: "Parentheses around JSX should be on separate lines",
					})
				}
			case "never":
				if wrapped {
					ruleCtx.ReportNodeWithDeferredFixes(jsxNode, rule.RuleMessage{
						Id:          "extraParens",
						Description: "Expected no parentheses around multilines JSX",
					}, func() []rule.RuleFix {
						jsxTrimmed := utils.TrimNodeTextRange(ruleCtx.SourceFile, jsxNode)
						parenTrimmed := utils.TrimNodeTextRange(ruleCtx.SourceFile, jsxNode.Parent)
						return []rule.RuleFix{
							{
								Text:  text[jsxTrimmed.Pos():jsxTrimmed.End()],
								Range: core.NewTextRange(parenTrimmed.Pos(), parenTrimmed.End()),
							},
						}
					})
				}
			}
		}

		listeners := rule.RuleListeners{}

		// VariableDeclaration → "declaration"
		if opts.declaration != "ignore" {
			listeners[ast.KindVariableDeclaration] = func(node *ast.Node) {
				decl := node.AsVariableDeclaration()
				if decl.Initializer == nil {
					return
				}
				init := unwrapParens(decl.Initializer)
				if opts.condition == "ignore" && init.Kind == ast.KindConditionalExpression {
					cond := init.AsConditionalExpression()
					consequent := unwrapParens(cond.WhenTrue)
					if isJSX(consequent) {
						checkJSX(consequent, opts.declaration)
					}
					alternate := unwrapParens(cond.WhenFalse)
					if isJSX(alternate) {
						checkJSX(alternate, opts.declaration)
					}
					return
				}
				if isJSX(init) {
					checkJSX(init, opts.declaration)
				}
			}
		}

		// BinaryExpression → "assignment" or "logical"
		if opts.assignment != "ignore" || opts.logical != "ignore" {
			listeners[ast.KindBinaryExpression] = func(node *ast.Node) {
				bin := node.AsBinaryExpression()
				opKind := bin.OperatorToken.Kind

				// Check for logical operators: &&, ||, ??
				if opKind == ast.KindAmpersandAmpersandToken || opKind == ast.KindBarBarToken || opKind == ast.KindQuestionQuestionToken {
					if opts.logical != "ignore" {
						rightUnwrapped := unwrapParens(bin.Right)
						if isJSX(rightUnwrapped) {
							checkJSX(rightUnwrapped, opts.logical)
						}
					}
					return
				}

				// Check for assignment operators
				if ast.IsAssignmentExpression(node, false) {
					if opts.assignment != "ignore" {
						rightUnwrapped := unwrapParens(bin.Right)
						if opts.condition == "ignore" && rightUnwrapped.Kind == ast.KindConditionalExpression {
							cond := rightUnwrapped.AsConditionalExpression()
							consequent := unwrapParens(cond.WhenTrue)
							if isJSX(consequent) {
								checkJSX(consequent, opts.assignment)
							}
							alternate := unwrapParens(cond.WhenFalse)
							if isJSX(alternate) {
								checkJSX(alternate, opts.assignment)
							}
						} else if isJSX(rightUnwrapped) {
							checkJSX(rightUnwrapped, opts.assignment)
						}
					}
				}
			}
		}

		// ReturnStatement → "return"
		if opts.ret != "ignore" {
			listeners[ast.KindReturnStatement] = func(node *ast.Node) {
				ret := node.AsReturnStatement()
				if ret.Expression == nil {
					return
				}
				expr := unwrapParens(ret.Expression)
				if isJSX(expr) {
					checkJSX(expr, opts.ret)
				}
			}
		}

		// ArrowFunction → "arrow"
		if opts.arrow != "ignore" {
			listeners[ast.KindArrowFunction] = func(node *ast.Node) {
				body := node.Body()
				if body == nil {
					return
				}
				// Only check expression bodies (not block bodies)
				if body.Kind == ast.KindBlock {
					return
				}
				expr := unwrapParens(body)
				if isJSX(expr) {
					checkJSX(expr, opts.arrow)
				}
			}
		}

		// ConditionalExpression → "condition"
		if opts.condition != "ignore" {
			listeners[ast.KindConditionalExpression] = func(node *ast.Node) {
				cond := node.AsConditionalExpression()
				consequent := unwrapParens(cond.WhenTrue)
				if isJSX(consequent) {
					checkJSX(consequent, opts.condition)
				}
				alternate := unwrapParens(cond.WhenFalse)
				if isJSX(alternate) {
					checkJSX(alternate, opts.condition)
				}
			}
		}

		// JsxExpression in JsxAttribute → "prop"
		if opts.prop != "ignore" {
			listeners[ast.KindJsxExpression] = func(node *ast.Node) {
				// Only check if parent is a JsxAttribute
				if node.Parent == nil || !ast.IsJsxAttribute(node.Parent) {
					return
				}
				jsxExpr := node.AsJsxExpression()
				if jsxExpr.Expression == nil {
					return
				}
				expr := unwrapParens(jsxExpr.Expression)
				if isJSX(expr) {
					checkJSX(expr, opts.prop)
				}
			}
		}

		return listeners
	},
}
