package related_getter_setter_pairs

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func buildMismatchMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "mismatch",
		Description: "`get()` type should be assignable to its equivalent `set()` type.",
	}
}

var RelatedGetterSetterPairsRule = rule.CreateRule(rule.Rule{
	Name:             "related-getter-setter-pairs",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		checkAccessorsPair := func(getter *ast.GetAccessorDeclaration, setter *ast.SetAccessorDeclaration) {
			getType := ctx.TypeChecker.GetTypeAtLocation(getter.AsNode())
			setType := ctx.TypeChecker.GetTypeAtLocation(setter.Parameters.Nodes[0])

			if !checker.Checker_isTypeAssignableTo(ctx.TypeChecker, getType, setType) {
				ctx.ReportNode(getter.Type, buildMismatchMessage())
			}
		}
		checkMembers := func(node *ast.Node) {
			members := node.Members()
			if len(members) < 2 {
				return
			}

			var getAccessors map[string]*ast.GetAccessorDeclaration
			var setAccessors map[string]*ast.SetAccessorDeclaration

			for _, member := range members {
				if ast.IsGetAccessorDeclaration(member) {
					m := member.AsGetAccessorDeclaration()
					if m.Type == nil {
						continue
					}
					name, _ := utils.GetNameFromMember(ctx.SourceFile, m.Name())
					if setAccessor, found := setAccessors[name]; found {
						checkAccessorsPair(m, setAccessor)
					} else {
						if getAccessors == nil {
							getAccessors = make(map[string]*ast.GetAccessorDeclaration, 2)
						}
						getAccessors[name] = m
					}
				} else if ast.IsSetAccessorDeclaration(member) {
					m := member.AsSetAccessorDeclaration()
					if m.Parameters == nil || len(m.Parameters.Nodes) != 1 {
						continue
					}
					name, _ := utils.GetNameFromMember(ctx.SourceFile, m.Name())
					if getAccessor, found := getAccessors[name]; found {
						checkAccessorsPair(getAccessor, m)
					} else {
						if setAccessors == nil {
							setAccessors = make(map[string]*ast.SetAccessorDeclaration, 2)
						}
						setAccessors[name] = m
					}
				}
			}
		}
		return rule.RuleListeners{
			ast.KindClassDeclaration:     checkMembers,
			ast.KindClassExpression:      checkMembers,
			ast.KindInterfaceDeclaration: checkMembers,
			ast.KindTypeLiteral:          checkMembers,
		}
	},
})
