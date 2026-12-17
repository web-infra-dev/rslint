package promise_function_async

import (
	_ "embed"
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed promise_function_async.schema.json
var schemaJSON []byte

func buildMissingAsyncMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "missingAsync",
		Description: "Functions that return promises must be async.",
	}
}

type PromiseFunctionAsyncOptions struct {
	AllowAny bool
	// TODO(port): TypeOrValueSpecifier
	AllowedPromiseNames       []string
	CheckArrowFunctions       bool
	CheckFunctionDeclarations bool
	CheckFunctionExpressions  bool
	CheckMethodDeclarations   bool
}

func parseOptions(options []any) PromiseFunctionAsyncOptions {
	opts := PromiseFunctionAsyncOptions{
		AllowAny:                  true,
		AllowedPromiseNames:       []string{},
		CheckArrowFunctions:       true,
		CheckFunctionDeclarations: true,
		CheckFunctionExpressions:  true,
		CheckMethodDeclarations:   true,
	}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if value, ok := optsMap["allowAny"].(bool); ok {
		opts.AllowAny = value
	}
	if raw, ok := optsMap["allowedPromiseNames"].([]any); ok {
		opts.AllowedPromiseNames = utils.ToStringSlice(raw)
	}
	if value, ok := optsMap["checkArrowFunctions"].(bool); ok {
		opts.CheckArrowFunctions = value
	}
	if value, ok := optsMap["checkFunctionDeclarations"].(bool); ok {
		opts.CheckFunctionDeclarations = value
	}
	if value, ok := optsMap["checkFunctionExpressions"].(bool); ok {
		opts.CheckFunctionExpressions = value
	}
	if value, ok := optsMap["checkMethodDeclarations"].(bool); ok {
		opts.CheckMethodDeclarations = value
	}
	return opts
}

var PromiseFunctionAsyncRule = rule.CreateRule(rule.Rule{
	Name:             "promise-function-async",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)

		allAllowedPromiseNames := utils.NewSetWithSizeHint[string](len(opts.AllowedPromiseNames))
		allAllowedPromiseNames.Add("Promise")
		for _, name := range opts.AllowedPromiseNames {
			allAllowedPromiseNames.Add(name)
		}

		var containsAllTypesByName func(t *checker.Type, matchAnyInstead bool) bool
		containsAllTypesByName = func(t *checker.Type, matchAnyInstead bool) bool {
			if utils.IsTypeFlagSet(t, checker.TypeFlagsAnyOrUnknown) {
				return false
			}

			if utils.IsTypeFlagSet(t, checker.TypeFlagsObject) && checker.Type_objectFlags(t)&checker.ObjectFlagsReference != 0 {
				t = t.Target()
			}

			symbol := checker.Type_symbol(t)
			if symbol != nil && allAllowedPromiseNames.Has(symbol.Name()) {
				return true
			}

			predicate := func(t *checker.Type) bool {
				return containsAllTypesByName(t, matchAnyInstead)
			}

			if utils.IsUnionType(t) || utils.IsIntersectionType(t) {
				if matchAnyInstead {
					return utils.Every(t.Types(), predicate)
				}
				return utils.Some(t.Types(), predicate)
			}

			if checker.Type_objectFlags(t)&checker.ObjectFlagsClassOrInterface == 0 {
				return false
			}

			bases := checker.Checker_getBaseTypes(ctx.TypeChecker, t)
			if matchAnyInstead {
				return utils.Some(bases, predicate)
			}
			return len(bases) > 0 && utils.Every(bases, predicate)
		}

		listeners := make(rule.RuleListeners, 3)

		validateNode := func(node *ast.Node) {
			if utils.IncludesModifier(node, ast.KindAsyncKeyword) || node.Body() == nil {
				return
			}

			// Inferring the return type can read a parameter captured from an outer callback.
			utils.ResolveContextualParameters(&ctx, node)
			t := ctx.TypeChecker.GetTypeAtLocation(node)
			signatures := utils.GetCallSignatures(ctx.TypeChecker, t)
			if len(signatures) == 0 {
				return
			}

			everySignatureReturnsPromise := true
			for _, signature := range signatures {
				returnType := checker.Checker_getReturnTypeOfSignature(ctx.TypeChecker, signature)
				if !opts.AllowAny && utils.IsTypeFlagSet(returnType, checker.TypeFlagsAnyOrUnknown) {
					// Report without auto fixer because the return type is unknown
					ctx.ReportRange(utils.GetFunctionHeadLoc(ctx.SourceFile, node), buildMissingAsyncMessage())
					return
				}

				// require all potential return types to be promise/any/unknown
				everySignatureReturnsPromise = everySignatureReturnsPromise && containsAllTypesByName(
					returnType,
					// If no return type is explicitly set, we check if any parts of the return type match a Promise (instead of requiring all to match).
					node.Type() != nil,
				)
			}

			if !everySignatureReturnsPromise {
				return
			}

			insertAt := utils.TrimNodeTextRange(ctx.SourceFile, node).Pos()
			text := "async "
			if ast.IsFunctionDeclaration(node) {
				// Export modifiers belong to ESTree's wrapper, not the function.
				insertAt = utils.FindFunctionKeywordPos(ctx.SourceFile, node)
			} else if ast.IsMethodDeclaration(node) {
				insertAt = utils.TrimNodeTextRange(ctx.SourceFile, node.Name()).Pos()
			}
			if previous, ok := utils.TokenBeforePosition(ctx.SourceFile, insertAt); ok {
				needsSpace := previous.End == insertAt && !utils.CanTokenTextsBeAdjacent(previous.Text, text)
				if ast.IsMethodDeclaration(node) {
					// Retain upstream's method formatting. Comments alone do not
					// count as whitespace, but gaps around them do.
					end := previous.End
					comments := ctx.Comments.All()
					i := sort.Search(len(comments), func(i int) bool { return comments[i].End() > end })
					for ; i < len(comments) && comments[i].Pos() == end && comments[i].End() <= insertAt; i++ {
						end = comments[i].End()
					}
					needsSpace = end == insertAt
				}
				if needsSpace {
					text = " " + text
				}
			}
			insertion := node.Loc.WithPos(insertAt).WithEnd(insertAt)
			ctx.ReportRangeWithFixes(utils.GetFunctionHeadLoc(ctx.SourceFile, node), buildMissingAsyncMessage(), rule.RuleFixReplaceRange(insertion, text))
		}

		if opts.CheckArrowFunctions {
			listeners[ast.KindArrowFunction] = validateNode
		}

		if opts.CheckFunctionDeclarations {
			listeners[ast.KindFunctionDeclaration] = validateNode
		}

		if opts.CheckFunctionExpressions {
			listeners[ast.KindFunctionExpression] = validateNode
		}

		if opts.CheckMethodDeclarations {
			listeners[ast.KindMethodDeclaration] = func(node *ast.Node) {
				if utils.IncludesModifier(node, ast.KindAbstractKeyword) {
					// Abstract method can't be async
					return
				}
				validateNode(node)
			}
		}

		return listeners
	},
})
