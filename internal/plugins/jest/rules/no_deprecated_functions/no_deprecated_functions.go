package no_deprecated_functions

import (
	"fmt"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	internalUtils "github.com/web-infra-dev/rslint/internal/utils"
)

// Message Builder

func buildErrorDeprecatedFunctionMessage(deprecation string, replacement string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "deprecatedFunction",
		Description: fmt.Sprintf("`%s` has been deprecated in favor of `%s`", deprecation, replacement),
	}
}

type deprecation struct {
	deprecated   string
	replacement  string
	minJestMajor int
}

var allDeprecations = []deprecation{
	{"jest.resetModuleRegistry", "jest.resetModules", 15},
	{"jest.addMatchers", "expect.extend", 17},
	{"require.requireMock", "jest.requireMock", 21},
	{"require.requireActual", "jest.requireActual", 21},
	{"jest.runTimersToTime", "jest.advanceTimersByTime", 22},
	{"jest.genMockFromModule", "jest.createMockFromModule", 26},
}

var allDeprecationsByName = func() map[string]deprecation {
	m := make(map[string]deprecation, len(allDeprecations))
	for _, d := range allDeprecations {
		m[d.deprecated] = d
	}
	return m
}()

// bracketStyleCalleeReplacement rewrites a dotted replacement callee for call sites that
// used a string-literal property (e.g. jest['resetModules'] vs jest.resetModules).
// It mirrors eslint-plugin-jest's two-segment case and extends it to longer chains:
// "a.b.c" -> "a['b']['c']".
func bracketStyleCalleeReplacement(replacement string) string {
	segments := strings.Split(replacement, ".")
	if len(segments) < 2 {
		return replacement
	}

	var b strings.Builder
	b.WriteString(segments[0])
	for i := 1; i < len(segments); i++ {
		fmt.Fprintf(&b, "['%s']", segments[i])
	}

	return b.String()
}

var NoDeprecatedFunctionsRule = rule.Rule{
	Name:   "jest/no-deprecated-functions",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !internalUtils.SourceFileMayHaveAnyIdentifierInContext(ctx, "jest", "require") {
			return nil
		}
		ruleCtx := ctx
		jestVersionLoaded := false
		jestMajor := 0
		getJestMajor := func() int {
			if !jestVersionLoaded {
				jestVersionLoaded = true
				jestMajor = utils.JestVersionMajor(utils.GetJestVersion(ruleCtx))
			}
			return jestMajor
		}

		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				callee := node.AsCallExpression().Expression
				if callee == nil {
					return
				}

				// Mirror eslint-plugin-jest's `node.callee.type === MemberExpression`
				// guard. Without this, double-call forms like `jest.resetModuleRegistry()()`
				// would be reported twice (once on the inner call, once on the outer)
				// because GetJestFnMemberEntries unwraps a CallExpression callee back
				// into the same member chain, and the outer fix would replace the
				// entire `jest.resetModuleRegistry()` callee, swallowing a pair of
				// parentheses.
				if callee.Kind != ast.KindPropertyAccessExpression && callee.Kind != ast.KindElementAccessExpression {
					return
				}

				entries := utils.GetJestFnMemberEntries(callee)
				if len(entries) < 2 {
					return
				}
				for _, entry := range entries {
					if entry.Call != nil || entry.TaggedTemplate != nil {
						return
					}
				}

				chain := utils.JoinJestFnMemberEntries(entries)
				dep, ok := allDeprecationsByName[chain]
				if !ok || getJestMajor() < dep.minJestMajor {
					return
				}
				replacement := dep.replacement

				ruleCtx.ReportNodeWithDeferredFixes(
					callee,
					buildErrorDeprecatedFunctionMessage(chain, replacement),
					func() []rule.RuleFix {
						replacementCallee := replacement
						last := entries[len(entries)-1]
						if last.Node != nil && (last.Node.Kind == ast.KindStringLiteral || last.Node.Kind == ast.KindNoSubstitutionTemplateLiteral) {
							replacementCallee = bracketStyleCalleeReplacement(replacement)
						}
						return []rule.RuleFix{
							rule.RuleFixReplace(ruleCtx.SourceFile, callee, replacementCallee),
						}
					},
				)
			},
		}
	},
}
