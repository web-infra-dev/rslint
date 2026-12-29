package no_mixed_enums

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func buildMixedMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "mixed",
		Description: "Mixing number and string enums can be confusing.",
	}
}

type allowedType uint8

const (
	allowedTypeNumber allowedType = iota
	allowedTypeString
	allowedTypeUnknown
)

var NoMixedEnumsRule = rule.CreateRule(rule.Rule{
	Name:             "no-mixed-enums",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "enum") {
			return nil
		}
		return buildListeners(ctx)
	},
})

func buildListeners(ctx rule.RuleContext) rule.RuleListeners {
	getMemberType := func(node *ast.Node) allowedType {
		initializer := node.AsEnumMember().Initializer

		if initializer == nil {
			return allowedTypeNumber
		}

		switch initializer.Kind {
		case ast.KindNumericLiteral:
			return allowedTypeNumber
		case ast.KindStringLiteral:
			return allowedTypeString
		default:
			t := ctx.TypeChecker.GetTypeAtLocation(initializer)
			if utils.IsTypeFlagSet(t, checker.TypeFlagsStringLike) {
				return allowedTypeString
			}
			if utils.IsTypeFlagSet(t, checker.TypeFlagsNumberLike) {
				return allowedTypeNumber
			}
			return allowedTypeUnknown
		}
	}
	getDesiredTypeForDefinition := func(node *ast.Node, firstMember *ast.Node) allowedType {
		if name := node.Name(); name != nil {
			if symbol := ctx.TypeChecker.GetSymbolAtLocation(name); symbol != nil {
				for _, declaration := range symbol.Declarations() {
					if !ast.IsEnumDeclaration(declaration) {
						continue
					}
					if members := declaration.Members(); len(members) > 0 {
						return getMemberType(members[0])
					}
				}
			}
		}

		return getMemberType(firstMember)
	}
	return rule.RuleListeners{
		ast.KindEnumDeclaration: func(node *ast.Node) {
			members := node.Members()
			if len(members) == 0 {
				return
			}

			desiredType := getDesiredTypeForDefinition(node, members[0])
			if desiredType == allowedTypeUnknown {
				return
			}

			for _, member := range members {
				currentType := getMemberType(member)
				if currentType == allowedTypeUnknown {
					return
				}

				if currentType != desiredType {
					init := member.AsEnumMember().Initializer
					if init == nil {
						init = member
					}
					ctx.ReportNode(init, buildMixedMessage())
					return
				}
			}
		},
	}
}
