package jsx_uses_react

import (
	"github.com/web-infra-dev/rslint/internal/rule"
)

// JsxUsesReactRule is a no-op in rslint.
//
// In ESLint, this rule (eslint-plugin-react) marks the JSX pragma as used
// whenever JSX appears, so no-unused-vars does not flag it. Native JSX-aware
// rules resolve implicit classic JSX factory references directly in each JSX
// node's lexical scope:
//   - Core `no-unused-vars` and `no-useless-assignment` consult file pragmas,
//     then explicit `settings.react` overrides, then compiler options, and
//     require an explicit classic runtime or factory declaration in bare
//     `preserve` or unconfigured files.
//   - TypeScript-aligned rules (`@typescript-eslint/no-unused-vars`,
//     `@typescript-eslint/consistent-type-imports`,
//     `unicorn/prefer-export-from`, and `block-scoped-var` for TSX) consult
//     file pragmas, then explicit `tsconfig.json` compiler options, then
//     `settings.react` overrides (in bare `preserve`, `react-native`, or
//     unconfigured files), conservatively defaulting to classic `React` unless
//     an automatic runtime is selected.
//
// Automatic JSX does not consume the classic factory. This rule exists for
// configuration compatibility; enabling it alone does not select the JSX
// runtime.
var JsxUsesReactRule = rule.Rule{
	Name:   "react/jsx-uses-react",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		return rule.RuleListeners{}
	},
}
