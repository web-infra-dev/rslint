package prefer_import_in_mock

import (
	_ "embed"
	"fmt"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	rstestUtils "github.com/web-infra-dev/rslint/internal/plugins/rstest/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// Rstest's mock transform sees neither parentheses nor TypeScript's type-only
// syntax: `as`, `satisfies` and `!` are erased before it runs, and it reads
// through parentheses. So `(rs as any).mock('./dep')`, `rs!.mock('./dep')` and
// `(rs.mock)(('./dep'))` are rewritten exactly like the bare form.
// rstestUtils.ParseRstestPluginManagedCall reads the receiver and the callee
// that way; the argument here is read through utils.SkipAssertionsAndParens for
// the same reason.

//go:embed prefer_import_in_mock.schema.json
var schemaJSON []byte

// mockMethods are the module mock APIs whose first parameter is typed
// `string | Promise<T>`. `mockRequire` and `doMockRequire` take a `string`
// only — they mock the CommonJS entry, and a `Promise` is not part of their
// signature — so a path passed to either one stays as written.
var mockMethods = map[string]bool{
	"mock":   true,
	"doMock": true,
}

func buildPreferImportMessage(path string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "preferImport",
		Description: fmt.Sprintf("Replace %s with import(%s)", path, path),
		Data:        map[string]string{"path": path},
	}
}

var mockMethodNames = []string{"mock", "doMock"}

type options struct {
	Fixable bool
}

var defaultOptions = options{Fixable: true}

func resolveOptions(ctx rule.RuleContext, rawOptions []any) options {
	if len(rawOptions) == 0 {
		return defaultOptions
	}
	return rule.CachedByOptions(ctx, rawOptions, func() options {
		return parseOptions(rawOptions)
	})
}

func parseOptions(rawOptions []any) options {
	opts := defaultOptions
	if len(rawOptions) == 0 {
		return opts
	}

	optsMap, _ := rawOptions[0].(map[string]any)
	if fixable, ok := optsMap["fixable"].(bool); ok {
		opts.Fixable = fixable
	}

	return opts
}

var PreferImportInMockRule = rule.Rule{
	Name:   "rstest/prefer-import-in-mock",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, rawOptions []any) rule.RuleListeners {
		if !rstestUtils.MayContainRstestUtilities(ctx) ||
			!utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, mockMethodNames...) {
			return nil
		}
		opts := resolveOptions(ctx, rawOptions)
		ruleCtx := ctx

		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				argument, path := mockPathArgument(node)
				if path == nil {
					return
				}

				// The path is reused as written rather than re-emitted from
				// the parsed string value, so an escape sequence, a quote
				// inside the path, and the project's quote style all survive.
				pathText := utils.TrimmedNodeText(ruleCtx.SourceFile, path)
				message := buildPreferImportMessage(pathText)
				if !opts.Fixable {
					ruleCtx.ReportNode(argument, message)
					return
				}

				ruleCtx.ReportNodeWithDeferredFixes(argument, message, func() []rule.RuleFix {
					// The whole argument is replaced, so a `('./dep')` loses
					// its parentheses and a `'./dep' as string` loses an
					// assertion that no longer describes a promise. A comment
					// written in the space that goes would be deleted with it,
					// so the diagnostic then stands without a fix.
					argumentRange := utils.TrimNodeTextRange(ruleCtx.SourceFile, argument)
					pathRange := utils.TrimNodeTextRange(ruleCtx.SourceFile, path)
					if commentBetween(ruleCtx, argumentRange, pathRange) {
						return nil
					}
					return []rule.RuleFix{
						rule.RuleFixReplaceRange(argumentRange, "import("+pathText+")"),
					}
				})
			},
		}
	},
}

// mockPathArgument returns the first argument of a `rs.mock` / `rs.doMock`
// call that Rstest's mock transform rewrites, together with the plain string
// naming the module inside it. Both are nil when the call is anything else.
func mockPathArgument(node *ast.Node) (*ast.Node, *ast.Node) {
	utility := rstestUtils.ParseRstestPluginManagedCall(node)
	if utility == nil || !mockMethods[utility.Member] || !rstestUtils.IsTransformablePosition(node) {
		return nil, nil
	}
	call := node.AsCallExpression()

	// An explicit type argument, `rs.mock<{ value: number }>('./module')`,
	// already states the mocked module's shape. Wrapping the path would pin
	// that argument against the real module's type instead, so the call is
	// left alone.
	if call.TypeArguments != nil && len(call.TypeArguments.Nodes) > 0 {
		return nil, nil
	}

	if call.Arguments == nil {
		return nil, nil
	}
	// The transform reads the path and the optional factory out of the
	// argument list positionally. It gives up on a spread, whose elements are
	// only known at run time, and a third argument fails the build outright;
	// neither failure is repaired by wrapping the path.
	arguments := call.Arguments.Nodes
	if len(arguments) == 0 || len(arguments) > 2 {
		return nil, nil
	}
	for _, argument := range arguments {
		if argument == nil || argument.Kind == ast.KindSpreadElement {
			return nil, nil
		}
	}

	// A template literal path is rejected by Rstest's build even without a
	// substitution, so only a quoted string reaches this far.
	path := utils.SkipAssertionsAndParens(arguments[0])
	if path == nil || path.Kind != ast.KindStringLiteral {
		return nil, nil
	}
	return arguments[0], path
}

// commentBetween reports whether a comment sits inside outer but outside
// inner, which is exactly the text a whole-argument replacement would drop.
func commentBetween(ctx rule.RuleContext, outer core.TextRange, inner core.TextRange) bool {
	comments := ctx.Comments.All()
	return utils.HasCommentInSpan(comments, outer.Pos(), inner.Pos()) ||
		utils.HasCommentInSpan(comments, inner.End(), outer.End())
}
