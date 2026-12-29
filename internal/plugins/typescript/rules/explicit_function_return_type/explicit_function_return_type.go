package explicit_function_return_type

import (
	_ "embed"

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

type functionInfo struct {
	needsReturnType      bool
	hasReturn            bool
	returnsOnlyFunctions bool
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
	var functionStack []functionInfo

	enterFunction := func(node *ast.Node) {
		functionStack = append(functionStack, functionInfo{
			needsReturnType: node.Body() != nil &&
				utils.ESTreeType(node) == nil &&
				node.Kind != ast.KindConstructor &&
				node.Kind != ast.KindSetAccessor,
			returnsOnlyFunctions: true,
		})
	}

	popFunctionInfo := func() (functionInfo, bool) {
		if len(functionStack) == 0 {
			return functionInfo{}, false
		}
		last := len(functionStack) - 1
		info := functionStack[last]
		functionStack = functionStack[:last]
		return info, true
	}

	report := func(node *ast.Node) {
		loc := utils.GetFunctionHeadLoc(ctx.SourceFile, node)
		ctx.ReportRange(loc, rule.RuleMessage{
			Id:          "missingReturnType",
			Description: "Missing return type on function.",
		})
	}

	// checkFunctionReturnType checks whether the function needs a return type,
	// including the allowHigherOrderFunctions exemption.
	// Returns true if the function is valid (no error should be reported).
	checkFunctionReturnType := func(node *ast.Node, info functionInfo) bool {
		if !info.needsReturnType {
			return true
		}
		return opts.allowHigherOrderFunctions && doesImmediatelyReturnFunctionExpression(node, info)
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

	// exitFunctionExpression handles ArrowFunction and FunctionExpression exit
	exitFunctionExpression := func(node *ast.Node) {
		info, ok := popFunctionInfo()
		if !ok {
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

		if !checkFunctionReturnType(node, info) {
			report(node)
		}
	}

	// exitFunctionDeclaration handles FunctionDeclaration exit
	exitFunctionDeclaration := func(node *ast.Node) {
		info, ok := popFunctionInfo()
		if !ok {
			return
		}
		if isAllowedFunction(node) {
			return
		}
		if opts.allowTypedFunctionExpressions && utils.ESTreeType(node) != nil {
			return
		}
		if !checkFunctionReturnType(node, info) {
			report(node)
		}
	}

	// exitMethodOrAccessor handles MethodDeclaration and GetAccessor exit
	exitMethodOrAccessor := func(node *ast.Node) {
		info, ok := popFunctionInfo()
		if !ok {
			return
		}
		if isAllowedFunction(node) {
			return
		}

		// In ESLint, object methods/getters are Property > FunctionExpression, so they go
		// through exitFunctionExpression. In tsgo they are MethodDeclaration/GetAccessor
		// directly inside ObjectLiteralExpression. Apply the same expression-path checks.
		if node.Parent != nil && node.Parent.Kind == ast.KindObjectLiteralExpression {
			if opts.allowTypedFunctionExpressions &&
				(isObjectMethodTyped(node, opts) || typescriptutil.AncestorHasReturnType(node) || opts.allowExpressions) {
				return
			}
		}

		if !checkFunctionReturnType(node, info) {
			report(node)
		}
	}

	// Constructors and setters never need return types — just pop the stack.
	exitConstructorOrSetter := func(_ *ast.Node) {
		popFunctionInfo()
	}

	listeners := rule.RuleListeners{
		// Enter listeners - push to stack
		ast.KindFunctionDeclaration: enterFunction,
		ast.KindFunctionExpression:  enterFunction,
		ast.KindArrowFunction:       enterFunction,
		ast.KindMethodDeclaration:   enterFunction,
		ast.KindGetAccessor:         enterFunction,
		ast.KindConstructor:         enterFunction,
		ast.KindSetAccessor:         enterFunction,

		// Exit listeners
		rule.ListenerOnExit(ast.KindFunctionDeclaration): exitFunctionDeclaration,
		rule.ListenerOnExit(ast.KindFunctionExpression):  exitFunctionExpression,
		rule.ListenerOnExit(ast.KindArrowFunction):       exitFunctionExpression,
		rule.ListenerOnExit(ast.KindMethodDeclaration):   exitMethodOrAccessor,
		rule.ListenerOnExit(ast.KindGetAccessor):         exitMethodOrAccessor,
		rule.ListenerOnExit(ast.KindConstructor):         exitConstructorOrSetter,
		rule.ListenerOnExit(ast.KindSetAccessor):         exitConstructorOrSetter,
	}

	if opts.allowHigherOrderFunctions {
		listeners[ast.KindReturnStatement] = func(node *ast.Node) {
			if len(functionStack) == 0 {
				return
			}
			info := &functionStack[len(functionStack)-1]
			if !info.needsReturnType {
				return
			}
			info.hasReturn = true
			if info.returnsOnlyFunctions {
				argument := node.Expression()
				info.returnsOnlyFunctions = argument != nil &&
					typescriptutil.IsFunction(utils.ESTreeRuntimeExpression(argument))
			}
		}
	}

	return listeners
}

func doesImmediatelyReturnFunctionExpression(node *ast.Node, info functionInfo) bool {
	if node.Kind == ast.KindArrowFunction {
		body := node.AsArrowFunction().Body
		if body != nil && body.Kind != ast.KindBlock {
			return typescriptutil.IsFunction(utils.ESTreeRuntimeExpression(body))
		}
	}
	return info.hasReturn && info.returnsOnlyFunctions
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
