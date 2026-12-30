package prefer_return_this_type

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
)

func buildUseThisTypeMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "useThisType",
		Description: "Use `this` type instead.",
	}
}

var PreferReturnThisTypeRule = rule.CreateRule(rule.Rule{
	Name:             "prefer-return-this-type",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		var tryGetNameInTypeNode func(name string, node *ast.Node) *ast.Node
		tryGetNameInTypeNode = func(name string, node *ast.Node) *ast.Node {
			node = ast.SkipParentheses(node)

			if ast.IsTypeReferenceNode(node) {
				n := node.AsTypeReferenceNode().TypeName
				if ast.IsIdentifier(n) && n.AsIdentifier().Text == name {
					return node
				}
			} else if node.Kind == ast.KindUnionType {
				for _, t := range node.AsUnionTypeNode().Types.Nodes {
					if found := tryGetNameInTypeNode(name, t); found != nil {
						return found
					}
				}
			}

			return nil
		}

		checkFunction := func(fn *ast.Node, originalClass *ast.ClassDeclaration) {
			returnType := fn.Type()
			body := fn.Body()
			if returnType == nil || body == nil {
				return
			}
			nameNode := originalClass.Name()
			if nameNode == nil {
				return
			}
			className := nameNode.Text()
			if className == "" {
				return
			}

			node := tryGetNameInTypeNode(className, returnType)
			if node == nil {
				return
			}

			params := fn.Parameters()
			if len(params) >= 1 {
				firstArg := params[0].Name()
				if firstArg != nil && ast.IsIdentifier(firstArg) && firstArg.AsIdentifier().Text == "this" {
					return
				}
			}

			classTypeObj := ctx.TypeChecker.GetTypeAtLocation(originalClass.AsNode())
			if classTypeObj == nil {
				return
			}
			classType := classTypeObj.AsInterfaceType()
			if classType == nil {
				return
			}

			if ast.IsBlock(body) {
				hasReturnThis := false
				hasReturnClassType := ast.ForEachReturnStatement(body, func(stmt *ast.Node) bool {
					expr := stmt.Expression()
					if expr == nil {
						return false
					}

					if expr.Kind == ast.KindThisKeyword {
						hasReturnThis = true
						return false
					}

					t := ctx.TypeChecker.GetTypeAtLocation(expr)
					if classType.AsType() == t {
						return true
					}

					if checker.InterfaceType_thisType(classType) == t {
						hasReturnThis = true
					}
					return false
				})

				if hasReturnClassType || !hasReturnThis {
					return
				}
			} else {
				t := ctx.TypeChecker.GetTypeAtLocation(body)
				if checker.InterfaceType_thisType(classType) != t {
					return
				}
			}

			ctx.ReportNodeWithDeferredFixes(node, buildUseThisTypeMessage(), func() []rule.RuleFix {
				return []rule.RuleFix{rule.RuleFixReplace(ctx.SourceFile, node, "this")}
			})
		}

		return rule.RuleListeners{
			ast.KindPropertyDeclaration: func(node *ast.Node) {
				if !ast.IsClassDeclaration(node.Parent) {
					return
				}

				property := node.AsPropertyDeclaration()

				if property.Initializer == nil {
					return
				}

				if ast.IsFunctionExpression(property.Initializer) || ast.IsArrowFunction(property.Initializer) {
					checkFunction(property.Initializer, node.Parent.AsClassDeclaration())
				}
			},
			ast.KindMethodDeclaration: func(node *ast.Node) {
				if !ast.IsClassDeclaration(node.Parent) {
					return
				}
				checkFunction(node, node.Parent.AsClassDeclaration())
			},
		}
	},
})
