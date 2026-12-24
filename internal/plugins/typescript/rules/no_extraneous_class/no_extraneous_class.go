package no_extraneous_class

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed no_extraneous_class.schema.json
var schemaJSON []byte

type NoExtraneousClassOptions struct {
	AllowConstructorOnly bool `json:"allowConstructorOnly"`
	AllowEmpty           bool `json:"allowEmpty"`
	AllowStaticOnly      bool `json:"allowStaticOnly"`
	AllowWithDecorator   bool `json:"allowWithDecorator"`
}

func parseOptions(options []any) NoExtraneousClassOptions {
	opts := NoExtraneousClassOptions{
		AllowConstructorOnly: false,
		AllowEmpty:           false,
		AllowStaticOnly:      false,
		AllowWithDecorator:   false,
	}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]interface{})
	if allowConstructorOnly, ok := optsMap["allowConstructorOnly"].(bool); ok {
		opts.AllowConstructorOnly = allowConstructorOnly
	}
	if allowEmpty, ok := optsMap["allowEmpty"].(bool); ok {
		opts.AllowEmpty = allowEmpty
	}
	if allowStaticOnly, ok := optsMap["allowStaticOnly"].(bool); ok {
		opts.AllowStaticOnly = allowStaticOnly
	}
	if allowWithDecorator, ok := optsMap["allowWithDecorator"].(bool); ok {
		opts.AllowWithDecorator = allowWithDecorator
	}
	return opts
}

var NoExtraneousClassRule = rule.CreateRule(rule.Rule{
	Name:   "no-extraneous-class",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)

		checkClass := func(node *ast.Node) {
			// Skip classes that extend another class
			if clauses := utils.GetHeritageClauses(node); clauses != nil {
				for _, clause := range clauses.Nodes {
					if hc := clause.AsHeritageClause(); hc != nil && hc.Token == ast.KindExtendsKeyword {
						return
					}
				}
			}

			// Skip decorated classes when allowWithDecorator is enabled
			if opts.AllowWithDecorator && ast.HasDecorators(node) {
				return
			}

			// Report on the identifier for named class declarations, and on the class node
			// itself for anonymous declarations and all class expressions (matching upstream).
			reportNode := node
			if node.Kind == ast.KindClassDeclaration && node.Name() != nil {
				reportNode = node.Name()
			}

			// Exclude SemicolonClassElement nodes, which ESTree omits from ClassBody.body.
			members := utils.ESTreeMembers(node.Members())
			if len(members) == 0 {
				if !opts.AllowEmpty {
					ctx.ReportNode(reportNode, rule.RuleMessage{
						Id:          "empty",
						Description: "Unexpected empty class.",
					})
				}
				return
			}

			onlyStatic := true
			onlyConstructor := true

			for _, member := range members {
				isStatic := ast.HasSyntacticModifier(member, ast.ModifierFlagsStatic)
				if member.Kind == ast.KindConstructor && !isStatic {
					constructor := member.AsConstructorDeclaration()
					if constructor != nil && constructor.Parameters != nil {
						for _, param := range constructor.Parameters.Nodes {
							if ast.HasSyntacticModifier(param, ast.ModifierFlagsParameterPropertyModifier) {
								onlyConstructor = false
								onlyStatic = false
								break
							}
						}
					}
				} else {
					onlyConstructor = false
					switch member.Kind {
					case ast.KindPropertyDeclaration,
						ast.KindMethodDeclaration,
						ast.KindGetAccessor,
						ast.KindSetAccessor:
						if !isStatic || ast.HasSyntacticModifier(member, ast.ModifierFlagsAbstract) {
							onlyStatic = false
						}
					case ast.KindIndexSignature:
						onlyStatic = false
					case ast.KindClassStaticBlockDeclaration, ast.KindConstructor:
						// Static blocks and `static constructor()` remain static-only.
					default:
						onlyStatic = false
					}
				}

				if !onlyStatic && !onlyConstructor {
					break
				}
			}

			if onlyConstructor {
				if !opts.AllowConstructorOnly {
					ctx.ReportNode(reportNode, rule.RuleMessage{
						Id:          "onlyConstructor",
						Description: "Unexpected class with only a constructor.",
					})
				}
				return
			}

			if onlyStatic && !opts.AllowStaticOnly {
				ctx.ReportNode(reportNode, rule.RuleMessage{
					Id:          "onlyStatic",
					Description: "Unexpected class with only static properties.",
				})
			}
		}

		return rule.RuleListeners{
			ast.KindClassDeclaration: checkClass,
			ast.KindClassExpression:  checkClass,
		}
	},
})
