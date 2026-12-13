// Ported from eslint-plugin-unicorn v80.0.0. See LICENSE.
package no_useless_undefined

import (
	_ "embed"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

//go:embed no_useless_undefined.schema.json
var schema []byte

var uselessUndefined = rule.RuleMessage{
	Id:          "no-useless-undefined",
	Description: "Do not use useless `undefined`.",
}

var NoUselessUndefinedRule = rule.Rule{
	Name:   "unicorn/no-useless-undefined",
	Schema: rule.NewSchema(schema),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		// Every diagnostic targets an `undefined` identifier, which in JS/TS
		// source must appear literally or with a `\u` Unicode escape.
		text := ctx.SourceFile.Text()
		if !strings.Contains(text, "undefined") && !strings.Contains(text, `\u`) {
			return nil
		}
		checkArguments, checkArrowBody := true, true
		if len(options) > 0 {
			option, _ := options[0].(map[string]any)
			if value, ok := option["checkArguments"].(bool); ok {
				checkArguments = value
			}
			if value, ok := option["checkArrowFunctionBody"].(bool); ok {
				checkArrowBody = value
			}
		}
		kind := core.GetScriptKindFromFileName(ctx.SourceFile.FileName())
		isTypeScript := kind == core.ScriptKindTS || kind == core.ScriptKindTSX
		var effects *staticeval.StaticStringEvaluator
		var keys unicornutil.ComputedKeyEvaluator
		visit := func(node *ast.Node) {
			switch node.Kind {
			case ast.KindReturnStatement:
				expression := node.AsReturnStatement().Expression
				if undefined := estreeUndefined(expression); undefined != nil {
					checkReturnStatement(ctx, node, undefined, expression)
				}
			case ast.KindYieldExpression:
				yield := node.AsYieldExpression()
				if yield.AsteriskToken == nil {
					if undefined := estreeUndefined(yield.Expression); undefined != nil {
						reportExpression(ctx, undefined, yield.Expression, "")
					}
				}
			case ast.KindArrowFunction:
				arrow := node.AsArrowFunction()
				if undefined := estreeUndefined(arrow.Body); undefined != nil && arrow.Type == nil {
					reportExpression(ctx, undefined, arrow.Body, " {}")
				}
			case ast.KindVariableDeclaration:
				declaration := node.AsVariableDeclaration()
				if undefined := estreeUndefined(declaration.Initializer); undefined != nil &&
					ast.IsVarLet(node) && ast.IsIdentifier(declaration.Name()) {
					reportInitializer(ctx, undefined, declaration.Name(), declaration.Initializer, isTypeScript)
				}
			case ast.KindParameter:
				parameter := node.AsParameterDeclaration()
				if undefined := estreeUndefined(parameter.Initializer); undefined != nil {
					reportInitializer(ctx, undefined, parameter.Name(), parameter.Initializer, isTypeScript)
				}
			case ast.KindBindingElement:
				element := node.AsBindingElement()
				if undefined := estreeUndefined(element.Initializer); undefined != nil {
					reportInitializer(ctx, undefined, element.Name(), element.Initializer, isTypeScript)
				}
			case ast.KindShorthandPropertyAssignment:
				property := node.AsShorthandPropertyAssignment()
				if undefined := estreeUndefined(property.ObjectAssignmentInitializer); undefined != nil &&
					utils.IsInDestructuringAssignment(node) {
					reportInitializer(ctx, undefined, property.Name(), property.ObjectAssignmentInitializer, isTypeScript)
				}
			case ast.KindBinaryExpression:
				binary := node.AsBinaryExpression()
				if binary.OperatorToken.Kind == ast.KindEqualsToken {
					if undefined := estreeUndefined(binary.Right); undefined != nil &&
						utils.IsDefaultValueInDestructuringAssignment(node) {
						reportInitializer(ctx, undefined, binary.Left, binary.Right, isTypeScript)
					}
				}
			case ast.KindConditionalExpression:
				checkConditionalExpression(ctx, node, &effects)
			case ast.KindCallExpression:
				checkLastArgument(ctx, node, &keys)
			}
		}
		listeners := make(rule.RuleListeners, 10)
		listeners[ast.KindReturnStatement] = visit
		listeners[ast.KindYieldExpression] = visit
		listeners[ast.KindVariableDeclaration] = visit
		listeners[ast.KindParameter] = visit
		listeners[ast.KindBindingElement] = visit
		listeners[ast.KindShorthandPropertyAssignment] = visit
		listeners[ast.KindBinaryExpression] = visit
		listeners[ast.KindConditionalExpression] = visit
		if checkArrowBody {
			listeners[ast.KindArrowFunction] = visit
		}
		if checkArguments && !isTypeScript {
			listeners[ast.KindCallExpression] = visit
		}
		return listeners
	},
}

// estreeUndefined returns the underlying `undefined` Identifier if node
// evaluates directly to one after unwrapping ESTree-transparent parentheses
// and JSDoc casts, or nil otherwise.
func estreeUndefined(node *ast.Node) *ast.Node {
	if node == nil {
		return nil
	}
	switch node.Kind {
	case ast.KindIdentifier:
		if node.AsIdentifier().Text == "undefined" {
			return node
		}
		return nil
	case ast.KindParenthesizedExpression, ast.KindAsExpression, ast.KindSatisfiesExpression:
		unwrapped := utils.ESTreeRuntimeExpression(node)
		if unwrapped != nil && unwrapped.Kind == ast.KindIdentifier && unwrapped.AsIdentifier().Text == "undefined" {
			return unwrapped
		}
	}
	return nil
}

func checkReturnStatement(ctx rule.RuleContext, returnStmt, node, expression *ast.Node) {
	if function := ast.GetContainingFunction(returnStmt); function != nil {
		annotation := function.Type()
		if function.Kind == ast.KindGetAccessor && (annotation == nil || utils.IsJSDocSyntaxNode(annotation)) {
			// A getter without an explicit TypeScript return type keeps `return undefined`
			// to avoid conflicting with `getter-return`.
			return
		}
		if annotation != nil {
			annotation = ast.SkipTypeParentheses(annotation)
			// An explicit union or other value type retains the explicit return.
			if annotation.Kind != ast.KindUndefinedKeyword && annotation.Kind != ast.KindVoidKeyword {
				return
			}
		}
	}
	reportExpression(ctx, node, expression, "")
}

func checkLastArgument(ctx rule.RuleContext, node *ast.Node, keys *unicornutil.ComputedKeyEvaluator) {
	call := node.AsCallExpression()
	if call.Arguments == nil || len(call.Arguments.Nodes) == 0 {
		return
	}
	args := call.Arguments.Nodes
	argument := args[len(args)-1]
	undefined := estreeUndefined(argument)
	if undefined == nil {
		return
	}
	callee := utils.ESTreeRuntimeExpression(call.Expression)
	if callee == nil || callee.Kind == ast.KindImportKeyword {
		return
	}
	var name string
	switch callee.Kind {
	case ast.KindIdentifier:
		name = callee.Text()
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		var known bool
		name, known = utils.AccessExpressionStaticName(callee)
		if !known && ast.IsElementAccessExpression(callee) {
			name, _ = keys.Eval(callee.AsElementAccessExpression().ArgumentExpression)
		}
		// Only the first argument of a non-optional .bind() is the thisArg.
		if name == "bind" && call.QuestionDotToken == nil && len(args) > 1 {
			return
		}
		if keepsReflectArgument(ctx, callee.Expression(), name, args) {
			return
		}
	}
	if ignoresTrailingUndefined(name) || !unicornutil.IsGlobalReference(ctx, undefined) {
		return
	}
	ctx.ReportNodeWithDeferredFixes(undefined, uselessUndefined, func() []rule.RuleFix {
		return lastArgumentFix(ctx, argument, len(args) == 1)
	})
}

func keepsReflectArgument(ctx rule.RuleContext, receiver *ast.Node, name string, args []*ast.Node) bool {
	if name != "get" && name != "construct" {
		return false
	}
	if !utils.IsBuiltinGlobalCallee(receiver, "Reflect", func(name string) bool {
		return ctx.Globals.Access(name).IsDeclared()
	}) {
		return false
	}
	// Only the third argument supplies the receiver or newTarget. A spread
	// can supply some of the preceding arguments at runtime.
	preceding, spread := 0, false
	for _, arg := range args[:len(args)-1] {
		if ast.IsSpreadElement(arg) {
			spread = true
		} else {
			preceding++
		}
	}
	return preceding == 2 || (spread && preceding < 2)
}

func ignoresTrailingUndefined(name string) bool {
	switch name {
	// Assertions and APIs for which omitting the argument can change behavior.
	case "is", "equal", "notEqual", "strictEqual", "notStrictEqual", "propertyVal",
		"notPropertyVal", "not", "include", "property", "toBe", "toHaveBeenCalledWith",
		"toContain", "toContainEqual", "toEqual", "same", "notSame", "strictSame", "strictNotSame",
		"push", "unshift", "includes", "concat", "splice", "toSpliced", "lastIndexOf", "reduce", "reduceRight",
		"String", "fromCharCode", "fromCodePoint", "Number", "max", "min", "hypot",
		"Array", "of", "from", "structuredClone", "add", "has", "delete", "set", "createContext", "useRef", "ref":
		return true
	}
	return strings.HasPrefix(name, "set") && len(name) > 3 && name[3] >= 'A' && name[3] <= 'Z'
}
