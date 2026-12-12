package jsx_uses_vars

import (
	"github.com/web-infra-dev/rslint/internal/rule"
)

// JsxUsesVarsRule is a no-op in rslint.
//
// In ESLint, this rule prevents variables used in JSX from being marked as
// unused by no-unused-vars, since Espree/eslint-scope does not treat JSX tag
// names as variable references. In rslint, native rules (`no-unused-vars`,
// `@typescript-eslint/no-unused-vars`, `no-useless-assignment`, etc.) recognize
// JSX component references directly at the syntax and scope level without
// requiring type information. This rule exists only for configuration
// compatibility.
var JsxUsesVarsRule = rule.Rule{
	Name:   "react/jsx-uses-vars",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		return rule.RuleListeners{}
	},
}
