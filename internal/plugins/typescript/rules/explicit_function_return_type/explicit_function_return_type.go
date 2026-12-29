package explicit_function_return_type

import (
	_ "embed"
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/typescriptutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed explicit_function_return_type.schema.json
var schemaJSON []byte

type options struct {
	allowConciseArrowFunctionExpressionsStartingWithVoid bool
	allowDirectConstAssertionInArrowFunctions            bool
	allowedNames                                         map[string]struct{}
	allowExpressions                                     bool
	allowFunctionsWithoutTypeParameters                  bool
	allowHigherOrderFunctions                            bool
	allowIIFEs                                           bool
	allowTypedFunctionExpressions                        bool
}

var defaultOptions = options{
	allowConciseArrowFunctionExpressionsStartingWithVoid: false,
	allowDirectConstAssertionInArrowFunctions:            true,
	allowedNames:                        nil,
	allowExpressions:                    false,
	allowFunctionsWithoutTypeParameters: false,
	allowHigherOrderFunctions:           true,
	allowIIFEs:                          false,
	allowTypedFunctionExpressions:       true,
}

func parseOptions(rawOpts []any) options {
	opts := defaultOptions

	if len(rawOpts) == 0 {
		return opts
	}
	optsMap, _ := rawOpts[0].(map[string]interface{})

	if v, ok := optsMap["allowConciseArrowFunctionExpressionsStartingWithVoid"].(bool); ok {
		opts.allowConciseArrowFunctionExpressionsStartingWithVoid = v
	}
	if v, ok := optsMap["allowDirectConstAssertionInArrowFunctions"].(bool); ok {
		opts.allowDirectConstAssertionInArrowFunctions = v
	}
	if v, ok := optsMap["allowedNames"].([]interface{}); ok && len(v) > 0 {
		allowed := make(map[string]struct{}, len(v))
		for _, name := range v {
			if s, ok := name.(string); ok {
				allowed[s] = struct{}{}
			}
		}
		if len(allowed) > 0 {
			opts.allowedNames = allowed
		}
	}
	if v, ok := optsMap["allowExpressions"].(bool); ok {
		opts.allowExpressions = v
	}
	if v, ok := optsMap["allowFunctionsWithoutTypeParameters"].(bool); ok {
		opts.allowFunctionsWithoutTypeParameters = v
	}
	if v, ok := optsMap["allowHigherOrderFunctions"].(bool); ok {
		opts.allowHigherOrderFunctions = v
	}
	if v, ok := optsMap["allowIIFEs"].(bool); ok {
		opts.allowIIFEs = v
	}
	if v, ok := optsMap["allowTypedFunctionExpressions"].(bool); ok {
		opts.allowTypedFunctionExpressions = v
	}
	return opts
}

var ExplicitFunctionReturnTypeRule = rule.CreateRule(rule.Rule{
	Name:   "explicit-function-return-type",
	Schema: rule.NewSchema(schemaJSON),
	Run:    run,
})

func run(ctx rule.RuleContext, rawOptions []any) rule.RuleListeners {
	var opts options
	if len(rawOptions) == 0 {
		opts = defaultOptions
	} else {
		opts = rule.CachedByOptions(ctx, rawOptions, func() options {
			return parseOptions(rawOptions)
		})
	}
	isJSFile := ast.IsSourceFileJS(ctx.SourceFile)
	var pending []*ast.Node

	report := func(node *ast.Node) {
		loc := utils.GetFunctionHeadLoc(ctx.SourceFile, node)
		ctx.ReportRange(loc, rule.RuleMessage{
			Id:          "missingReturnType",
			Description: "Missing return type on function.",
		})
	}

	isAllowedFunction := func(node *ast.Node) bool {
		if opts.allowFunctionsWithoutTypeParameters && len(utils.ESTreeTypeParameters(node)) == 0 {
			return true
		}
		if opts.allowIIFEs && isIIFE(node) {
			return true
		}
		if len(opts.allowedNames) == 0 {
			return false
		}
		return isNameAllowed(node, opts.allowedNames)
	}

	recordIfMissing := func(node *ast.Node) {
		if opts.allowHigherOrderFunctions && doesImmediatelyReturnFunctionExpression(node, isJSFile) {
			return
		}
		pending = append(pending, node)
	}

	// checkFunctionExpression handles ArrowFunction and FunctionExpression
	checkFunctionExpression := func(node *ast.Node) {
		if node.Body() == nil || utils.ESTreeType(node) != nil {
			return
		}

		// allowConciseArrowFunctionExpressionsStartingWithVoid
		if opts.allowConciseArrowFunctionExpressionsStartingWithVoid &&
			node.Kind == ast.KindArrowFunction {
			af := node.AsArrowFunction()
			if af.Body != nil && af.Body.Kind != ast.KindBlock {
				if ast.SkipParentheses(af.Body).Kind == ast.KindVoidExpression {
					return
				}
			}
		}

		if isAllowedFunction(node) {
			return
		}

		if opts.allowTypedFunctionExpressions &&
			(typescriptutil.IsValidFunctionExpressionReturnType(
				node,
				opts.allowTypedFunctionExpressions,
				opts.allowExpressions,
				opts.allowDirectConstAssertionInArrowFunctions,
			) || typescriptutil.AncestorHasReturnType(node)) {
			return
		}

		recordIfMissing(node)
	}

	// checkFunctionDeclaration handles FunctionDeclaration
	checkFunctionDeclaration := func(node *ast.Node) {
		if node.Body() == nil || utils.ESTreeType(node) != nil {
			return
		}
		if isAllowedFunction(node) {
			return
		}
		recordIfMissing(node)
	}

	// checkMethodOrAccessor handles MethodDeclaration and GetAccessor
	checkMethodOrAccessor := func(node *ast.Node) {
		if node.Body() == nil || utils.ESTreeType(node) != nil {
			return
		}
		if isAllowedFunction(node) {
			return
		}

		// In ESLint, object methods/getters are Property > FunctionExpression, so they go
		// through checkFunctionExpression. In tsgo they are MethodDeclaration/GetAccessor
		// directly inside ObjectLiteralExpression. Apply the same expression-path checks.
		if node.Parent != nil && node.Parent.Kind == ast.KindObjectLiteralExpression {
			if opts.allowTypedFunctionExpressions &&
				(isObjectMethodTyped(node, opts) || typescriptutil.AncestorHasReturnType(node) || opts.allowExpressions) {
				return
			}
		}

		recordIfMissing(node)
	}

	return rule.RuleListeners{
		ast.KindFunctionDeclaration: checkFunctionDeclaration,
		ast.KindFunctionExpression:  checkFunctionExpression,
		ast.KindArrowFunction:       checkFunctionExpression,
		ast.KindMethodDeclaration:   checkMethodOrAccessor,
		ast.KindGetAccessor:         checkMethodOrAccessor,
		rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
			if len(pending) == 0 {
				return
			}
			if len(pending) > 1 {
				// Preserve exact post-order (exit-listener) emission order for nested functions.
				sort.Slice(pending, func(i, j int) bool {
					a, b := pending[i], pending[j]
					if a.End() != b.End() {
						return a.End() < b.End()
					}
					return a.Pos() > b.Pos()
				})
			}
			for _, node := range pending {
				report(node)
			}
			pending = nil
		},
	}
}

func bodyReturnsOnlyFunctions(body *ast.Node, isJSFile bool) bool {
	hasReturn := false
	returnsNonFunction := false
	var visit ast.Visitor
	visit = func(node *ast.Node) bool {
		if returnsNonFunction || node == nil || utils.IsJSDocSyntaxNode(node) {
			return returnsNonFunction
		}
		if isJSFile {
			switch node.Kind {
			case ast.KindParenthesizedExpression, ast.KindAsExpression, ast.KindSatisfiesExpression:
				if expr := utils.JSDocTypeCastExpression(node); expr != nil {
					return visit(expr)
				}
			}
		}
		switch node.Kind {
		case ast.KindFunctionDeclaration,
			ast.KindFunctionExpression,
			ast.KindArrowFunction,
			ast.KindMethodDeclaration,
			ast.KindGetAccessor,
			ast.KindSetAccessor,
			ast.KindConstructor:
			return false
		case ast.KindReturnStatement:
			hasReturn = true
			argument := node.Expression()
			if argument == nil || !typescriptutil.IsFunction(utils.ESTreeRuntimeExpression(argument)) {
				returnsNonFunction = true
				return true
			}
			return false
		}
		return node.ForEachChild(visit)
	}
	body.ForEachChild(visit)
	return hasReturn && !returnsNonFunction
}

func doesImmediatelyReturnFunctionExpression(node *ast.Node, isJSFile bool) bool {
	body := node.Body()
	if body == nil {
		return false
	}
	if node.Kind == ast.KindArrowFunction && body.Kind != ast.KindBlock {
		return typescriptutil.IsFunction(utils.ESTreeRuntimeExpression(body))
	}
	return bodyReturnsOnlyFunctions(body, isJSFile)
}

// isIIFE checks if a function node is the callee of an immediately invoked call expression.
func isIIFE(node *ast.Node) bool {
	parent := typescriptutil.GetEffectiveParent(node)
	if parent == nil || parent.Kind != ast.KindCallExpression {
		return false
	}
	callee := utils.ESTreeRuntimeExpression(parent.AsCallExpression().Expression)
	return callee == node
}

// isObjectMethodTyped checks if an object method is in a typed context.
// This handles the tsgo-specific case where object method shorthand (e.g., { foo() {} })
// is a MethodDeclaration inside ObjectLiteralExpression.
//
// NOTE: IsConstructorArgument is intentionally NOT checked here. In ESLint,
// isConstructorArgument is only for direct function arguments to new expressions
// (e.g., `new Foo(() => {})`), not for methods inside objects passed to new expressions
// (e.g., `new Proxy(obj, { get() {} })`).
func isObjectMethodTyped(node *ast.Node, opts options) bool {
	if !opts.allowTypedFunctionExpressions {
		return false
	}
	objectExpr := node.Parent
	if objectExpr == nil || objectExpr.Kind != ast.KindObjectLiteralExpression {
		return false
	}
	parent := typescriptutil.GetEffectiveParent(objectExpr)
	if parent == nil {
		return false
	}
	return typescriptutil.IsTypedParent(parent, node) ||
		typescriptutil.IsPropertyOfObjectWithType(parent, node)
}

// isNameAllowed checks if a function's name is in the allowed names set.
func isNameAllowed(node *ast.Node, allowedNames map[string]struct{}) bool {
	var funcName string

	switch node.Kind {
	case ast.KindArrowFunction, ast.KindFunctionExpression:
		// Check if the function expression has a name
		if node.Kind == ast.KindFunctionExpression {
			fe := node.AsFunctionExpression()
			if fe.Name() != nil && fe.Name().Kind == ast.KindIdentifier {
				funcName = fe.Name().AsIdentifier().Text
			}
		}
		if funcName == "" {
			parent := typescriptutil.GetEffectiveParent(node)
			if parent == nil {
				return false
			}
			switch parent.Kind {
			case ast.KindVariableDeclaration:
				decl := parent.AsVariableDeclaration()
				if decl.Name() != nil && decl.Name().Kind == ast.KindIdentifier {
					funcName = decl.Name().AsIdentifier().Text
				}
			case ast.KindMethodDeclaration:
				md := parent.AsMethodDeclaration()
				if md.Name() != nil && md.Name().Kind == ast.KindIdentifier {
					funcName = md.Name().AsIdentifier().Text
				}
			case ast.KindPropertyDeclaration:
				pd := parent.AsPropertyDeclaration()
				if pd.Name() != nil && pd.Name().Kind == ast.KindIdentifier {
					funcName = pd.Name().AsIdentifier().Text
				}
			case ast.KindPropertyAssignment:
				pa := parent.AsPropertyAssignment()
				if pa.Name() != nil && pa.Name().Kind == ast.KindIdentifier {
					funcName = pa.Name().AsIdentifier().Text
				}
			}
		}
	case ast.KindFunctionDeclaration:
		fd := node.AsFunctionDeclaration()
		if fd.Name() != nil && fd.Name().Kind == ast.KindIdentifier {
			funcName = fd.Name().AsIdentifier().Text
		}
	case ast.KindMethodDeclaration:
		md := node.AsMethodDeclaration()
		if md.Name() != nil && md.Name().Kind == ast.KindIdentifier {
			funcName = md.Name().AsIdentifier().Text
		}
	case ast.KindGetAccessor:
		ga := node.AsGetAccessorDeclaration()
		if ga.Name() != nil && ga.Name().Kind == ast.KindIdentifier {
			funcName = ga.Name().AsIdentifier().Text
		}
	}

	if funcName == "" {
		return false
	}
	_, ok := allowedNames[funcName]
	return ok
}
