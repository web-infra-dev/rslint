package no_misused_spread

import (
	_ "embed"
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/typescriptutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

//go:embed no_misused_spread.schema.json
var schemaJSON []byte

func buildAddAwaitMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "addAwait",
		Description: "Add await operator.",
	}
}
func buildNoArraySpreadInObjectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noArraySpreadInObject",
		Description: "Using the spread operator on an array in an object will result in a list of indices.",
	}
}
func buildNoClassDeclarationSpreadInObjectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noClassDeclarationSpreadInObject",
		Description: "Using the spread operator on class declarations will spread only their static properties, and will lose their class prototype.",
	}
}
func buildNoClassInstanceSpreadInObjectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noClassInstanceSpreadInObject",
		Description: "Using the spread operator on class instances will lose their class prototype.",
	}
}
func buildNoFunctionSpreadInObjectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noFunctionSpreadInObject",
		Description: "Using the spread operator on a function without additional properties can cause unexpected behavior. Did you forget to call the function?",
	}
}
func buildNoIterableSpreadInObjectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noIterableSpreadInObject",
		Description: "Using the spread operator on an Iterable in an object can cause unexpected behavior.",
	}
}
func buildNoMapSpreadInObjectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noMapSpreadInObject",
		Description: "Using the spread operator on a Map in an object will result in an empty object. Did you mean to use `Object.fromEntries(map)` instead?",
	}
}
func buildNoPromiseSpreadInObjectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noPromiseSpreadInObject",
		Description: "Using the spread operator on Promise in an object can cause unexpected behavior. Did you forget to await the promise?",
	}
}
func buildNoStringSpreadMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id: "noStringSpread",
		Description: "Using the spread operator on a string can mishandle special characters, as can `.split(\"\")`.\n" +
			"- `...` produces Unicode code points, which will decompose complex emojis into individual emojis\n" +
			"- .split(\"\") produces UTF-16 code units, which breaks rich characters in many languages\n" +
			"Consider using `Intl.Segmenter` for locale-aware string decomposition.\n" +
			"Otherwise, if you don't need to preserve emojis or other non-Ascii characters, disable this lint rule on this line or configure the 'allow' rule option.",
	}
}
func buildReplaceMapSpreadInObjectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "replaceMapSpreadInObject",
		Description: "Replace map spread in object with `Object.fromEntries()`",
	}
}

type NoMisusedSpreadOptions struct {
	Allow []typeutil.TypeOrValueSpecifier
}

func parseOptions(options []any) NoMisusedSpreadOptions {
	opts := NoMisusedSpreadOptions{
		Allow: []typeutil.TypeOrValueSpecifier{},
	}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if specifiers := typeutil.ParseTypeOrValueSpecifiers(optsMap["allow"]); specifiers != nil {
		opts.Allow = specifiers
	}
	return opts
}

func isString(t *checker.Type) bool {
	return utils.TypeRecurser(t, func(t *checker.Type) bool {
		return utils.IsTypeFlagSet(t, checker.TypeFlagsStringLike)
	})
}

func isPromise(program *program.Program, typeChecker *checker.Checker, t *checker.Type) bool {
	return utils.TypeRecurser(t, func(t *checker.Type) bool {
		return typeutil.IsPromiseLike(program, typeChecker, t)
	})
}

func isFunctionWithoutProps(typeChecker *checker.Checker, t *checker.Type) bool {
	return utils.TypeRecurser(t, func(t *checker.Type) bool {
		return len(utils.GetCallSignatures(typeChecker, t)) != 0 && len(checker.Checker_getPropertiesOfType(typeChecker, t)) == 0
	})
}

func isMap(program *program.Program, typeChecker *checker.Checker, t *checker.Type) bool {
	return utils.TypeRecurser(t, func(t *checker.Type) bool {
		return typeutil.IsBuiltinSymbolLike(program, typeChecker, t, "Map", "ReadonlyMap", "WeakMap")
	})
}

func isArray(typeChecker *checker.Checker, t *checker.Type) bool {
	return utils.TypeRecurser(t, func(t *checker.Type) bool {
		return checker.Checker_isArrayOrTupleType(typeChecker, t)
	})
}

func isIterable(typeChecker *checker.Checker, t *checker.Type) bool {
	return utils.TypeRecurser(t, func(t *checker.Type) bool {
		e := utils.GetWellKnownSymbolPropertyOfType(t, "iterator", typeChecker)

		return e != nil
	})
}

func isClassInstance(typeChecker *checker.Checker, t *checker.Type) bool {
	return utils.TypeRecurser(t, func(t *checker.Type) bool {
		// If the type itself has a construct signature, it's a class(-like)
		if len(utils.GetConstructSignatures(typeChecker, t)) != 0 {
			return false
		}

		symbol := checker.Type_symbol(t)
		if symbol == nil || symbol.Declarations() == nil {
			return false
		}

		// If the type's symbol has a construct signature, the type is an instance
		for _, decl := range symbol.Declarations() {
			if len(utils.GetConstructSignatures(typeChecker, typeChecker.GetTypeOfSymbolAtLocation(symbol, decl))) != 0 {
				return true
			}
		}
		return false
	})
}

func isClassDeclaration(t *checker.Type) bool {
	return utils.TypeRecurser(t, func(t *checker.Type) bool {
		if utils.IsObjectType(t) && checker.Type_objectFlags(t)&checker.ObjectFlagsInstantiationExpressionType != 0 {
			return true
		}

		symbol := checker.Type_symbol(t)
		return symbol != nil && symbol.ValueDeclaration() != nil && (ast.IsClassExpression(symbol.ValueDeclaration()) || ast.IsClassDeclaration(symbol.ValueDeclaration()))
	})
}

// Rebuilding a sole-spread object from only its inner expression would drop
// comments in the braces, spread trivia, or parentheses stripped from the argument.
func mapSpreadNeedsCommentPreservation(ctx *rule.RuleContext, object, inner *ast.Node) bool {
	objectRange := utils.TrimNodeTextRange(ctx.SourceFile, object)
	innerRange := utils.TrimNodeTextRange(ctx.SourceFile, inner)
	comments := ctx.Comments.All()
	start := sort.Search(len(comments), func(i int) bool { return comments[i].End() > objectRange.Pos() })
	for _, comment := range comments[start:] {
		if comment.Pos() >= objectRange.End() {
			break
		}
		if comment.Pos() < innerRange.Pos() || comment.End() > innerRange.End() {
			return true
		}
	}
	return false
}

func mapSpreadFixesPreservingComments(ctx *rule.RuleContext, spread, argument *ast.Node) []rule.RuleFix {
	object := spread.Parent
	// Keep every comment and newline in place. Parentheses replace the braces
	// so a leading line comment cannot introduce ASI after return/throw/yield.
	fixes := []rule.RuleFix{
		rule.RuleFixReplaceRange(scanner.GetRangeOfTokenAtPosition(ctx.SourceFile, object.Pos()), "("),
		rule.RuleFixReplaceRange(scanner.GetRangeOfTokenAtPosition(ctx.SourceFile, spread.Pos()), "Object.fromEntries("),
		rule.RuleFixInsertAfter(argument, ")"),
		rule.RuleFixReplaceRange(object.Loc.WithPos(object.End()-1), ")"),
	}
	if token, ok := utils.TokenAtOrAfter(ctx.SourceFile, argument.End()); ok && token.Kind == ast.KindCommaToken {
		// A trailing object comma must not become a comma expression inside ().
		fixes = append(fixes, rule.RuleFixRemoveRange(token.Range()))
	}
	return fixes
}

var NoMisusedSpreadRule = rule.CreateRule(rule.Rule{
	Name:             "no-misused-spread",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)

		checkArrayOrCallSpread := func(node *ast.Node) {
			t := utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, node.AsSpreadElement().Expression)
			if !typeutil.TypeMatchesSomeSpecifier(t, opts.Allow, nil, program.FromContext(&ctx)) && isString(t) {
				ctx.ReportNode(node, buildNoStringSpreadMessage())
			}
		}

		insertAwaitFix := func(node *ast.Node) []rule.RuleFix {
			if utils.IsHigherPrecedenceThanAwait(node) {
				return []rule.RuleFix{
					rule.RuleFixInsertBefore(ctx.SourceFile, node, "await "),
				}
			}
			return []rule.RuleFix{
				rule.RuleFixInsertBefore(ctx.SourceFile, node, "await ("),
				rule.RuleFixInsertAfter(node, ")"),
			}
		}

		getMapSpreadSuggestions := func(node *ast.Node, argument *ast.Node, t *checker.Type) []rule.RuleSuggestion {
			// TODO(port): do we need this loop?
			for _, t := range utils.UnionTypeParts(t) {
				if !isMap(program.FromContext(&ctx), ctx.TypeChecker, t) {
					return []rule.RuleSuggestion{}
				}
			}

			// ESTree omits parentheses. Replace the complete target instead of
			// inserting around tsgo nodes, whose ranges include leading trivia.
			inner := ast.SkipParentheses(argument)
			text := utils.TrimNodeTextRange(ctx.SourceFile, inner)
			code := ctx.SourceFile.Text()[text.Pos():text.End()]
			if !utils.IsStrongPrecedenceNode(inner) {
				code = "(" + code + ")"
			}
			target := inner
			if ast.IsObjectLiteralExpression(node.Parent) && len(node.Parent.AsObjectLiteralExpression().Properties.Nodes) == 1 {
				target = node.Parent
				if mapSpreadNeedsCommentPreservation(&ctx, target, inner) {
					return []rule.RuleSuggestion{{
						Message:  buildReplaceMapSpreadInObjectMessage(),
						FixesArr: mapSpreadFixesPreservingComments(&ctx, node, argument),
					}}
				}
			}
			code = "Object.fromEntries(" + code + ")"
			if typescriptutil.IsWeakPrecedenceParent(target) {
				code = "(" + code + ")"
			}
			if target == node.Parent {
				// The replacement starts with an identifier where the object used
				// to start with `{`, as in `return{ ...map }`.
				code = utils.SafeReplacementText(ctx.SourceFile, target, code)
			}
			return []rule.RuleSuggestion{{
				Message:  buildReplaceMapSpreadInObjectMessage(),
				FixesArr: []rule.RuleFix{rule.RuleFixReplace(ctx.SourceFile, target, code)},
			}}
		}

		checkObjectSpread := func(node *ast.Node, argument *ast.Node) {
			t := utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, argument)

			if typeutil.TypeMatchesSomeSpecifier(t, opts.Allow, nil, program.FromContext(&ctx)) {
				return
			}

			if isPromise(program.FromContext(&ctx), ctx.TypeChecker, t) {
				ctx.ReportNodeWithSuggestions(node, buildNoPromiseSpreadInObjectMessage(), rule.RuleSuggestion{
					Message:  buildAddAwaitMessage(),
					FixesArr: insertAwaitFix(ast.SkipParentheses(argument)),
				})

				return
			}

			if isFunctionWithoutProps(ctx.TypeChecker, t) {
				ctx.ReportNode(node, buildNoFunctionSpreadInObjectMessage())

				return
			}

			if isMap(program.FromContext(&ctx), ctx.TypeChecker, t) {
				ctx.ReportNodeWithSuggestions(node, buildNoMapSpreadInObjectMessage(), getMapSpreadSuggestions(node, argument, t)...)

				return
			}

			if isArray(ctx.TypeChecker, t) {
				ctx.ReportNode(node, buildNoArraySpreadInObjectMessage())

				return
			}

			// Don't report when the type is string, since TS will flag it already
			if isIterable(ctx.TypeChecker, t) && !isString(t) {
				ctx.ReportNode(node, buildNoIterableSpreadInObjectMessage())

				return
			}

			if isClassInstance(ctx.TypeChecker, t) {
				ctx.ReportNode(node, buildNoClassInstanceSpreadInObjectMessage())

				return
			}

			if isClassDeclaration(t) {
				ctx.ReportNode(node, buildNoClassDeclarationSpreadInObjectMessage())

				return
			}
		}

		return rule.RuleListeners{
			rule.ListenerOnNotAllowPattern(ast.KindArrayLiteralExpression): func(node *ast.Node) {
				for _, element := range node.AsArrayLiteralExpression().Elements.Nodes {
					if ast.IsSpreadElement(element) {
						checkArrayOrCallSpread(element)
					}
				}
			},
			ast.KindCallExpression: func(node *ast.Node) {
				for _, element := range node.AsCallExpression().Arguments.Nodes {
					if ast.IsSpreadElement(element) {
						checkArrayOrCallSpread(element)
					}
				}
			},
			ast.KindJsxSpreadAttribute: func(node *ast.Node) {
				checkObjectSpread(node, node.AsJsxSpreadAttribute().Expression)
			},
			rule.ListenerOnNotAllowPattern(ast.KindObjectLiteralExpression): func(node *ast.Node) {
				for _, element := range node.AsObjectLiteralExpression().Properties.Nodes {
					if ast.IsSpreadAssignment(element) {
						checkObjectSpread(element, element.AsSpreadAssignment().Expression)
					}
				}
			},
		}
	},
})
