package unbound_method

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

//go:embed unbound_method.schema.json
var schemaJSON []byte

//go:generate node ./generate-natively-bound-members.mjs

const baseMessage = "Avoid referencing unbound methods which may cause unintentional scoping of `this`."

func buildUnboundMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unbound",
		Description: baseMessage,
	}
}
func buildUnboundWithoutThisAnnotationMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unboundWithoutThisAnnotation",
		Description: baseMessage + "\nIf your function does not access `this`, you can annotate it with `this: void`, or consider using an arrow function instead.",
	}
}

type UnboundMethodOptions struct {
	IgnoreStatic bool
}

func parseOptions(options []any) UnboundMethodOptions {
	opts := UnboundMethodOptions{}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if value, ok := optsMap["ignoreStatic"].(bool); ok {
		opts.IgnoreStatic = value
	}
	return opts
}

func isNodeInsideTypeDeclaration(node *ast.Node) bool {
	for parent := node.Parent; parent != nil; parent = parent.Parent {
		switch parent.Kind {
		case ast.KindClassDeclaration:
			if utils.IncludesModifier(parent, ast.KindDeclareKeyword) {
				return true
			}
		case ast.KindMethodDeclaration:
			if utils.IncludesModifier(parent, ast.KindAbstractKeyword) {
				return true
			}
		case ast.KindFunctionDeclaration:
			if parent.Body() == nil {
				return true
			}
		case ast.KindFunctionType, ast.KindInterfaceDeclaration, ast.KindTypeAliasDeclaration:
			return true
		case ast.KindVariableStatement:
			if utils.IncludesModifier(parent, ast.KindDeclareKeyword) {
				return true
			}
		}
	}
	return false
}

func isSafeUse(node *ast.Node) bool {
	parent := node
	for {
		node = parent
		parent = parent.Parent
		if parent == nil {
			break
		}
		switch parent.Kind {
		case ast.KindParenthesizedExpression:
			continue
		case ast.KindQualifiedName:
			return utils.IsHeritageQualifiedName(parent)
		case ast.KindIfStatement,
			ast.KindForStatement,
			ast.KindPropertyAccessExpression,
			ast.KindElementAccessExpression,
			ast.KindSwitchStatement,
			ast.KindWhileStatement:
			return true
		case ast.KindPostfixUnaryExpression:
			operator := parent.AsPostfixUnaryExpression().Operator
			return operator == ast.KindPlusPlusToken || operator == ast.KindMinusMinusToken
		case ast.KindPrefixUnaryExpression:
			operator := parent.AsPrefixUnaryExpression().Operator
			return operator == ast.KindPlusPlusToken || operator == ast.KindMinusMinusToken || operator == ast.KindExclamationToken
		case ast.KindCallExpression:
			return parent.Expression() == node
		case ast.KindConditionalExpression:
			return parent.AsConditionalExpression().Condition == node
		case ast.KindTaggedTemplateExpression:
			return parent.AsTaggedTemplateExpression().Tag == node
		case ast.KindDeleteExpression, ast.KindTypeOfExpression, ast.KindVoidExpression:
			return true
		case ast.KindBinaryExpression:
			expr := parent.AsBinaryExpression()
			operatorKind := expr.OperatorToken.Kind
			switch operatorKind {
			case ast.KindAmpersandAmpersandToken:
				if expr.Left == node {
					// this is safe, as && will return the left if and only if it"s falsy
					return true
				}
				// in all other cases, it's likely the logical expression will return the method ref
				// so make sure the parent is a safe usage
				continue
			case ast.KindExclamationEqualsToken, ast.KindExclamationEqualsEqualsToken, ast.KindEqualsEqualsToken, ast.KindEqualsEqualsEqualsToken, ast.KindInstanceOfKeyword:
				return true
			}
			if ast.IsLogicalBinaryOperator(operatorKind) {
				continue
			}
			if ast.IsAssignmentExpression(parent, true) {
				return node == expr.Left || (ast.IsAccessExpression(node) && node.Expression().Kind == ast.KindSuperKeyword && ast.IsAccessExpression(expr.Left) && expr.Left.Expression().Kind == ast.KindThisKeyword)
			}
			return false
		case ast.KindNonNullExpression,
			ast.KindAsExpression,
			ast.KindTypeAssertionExpression:
			continue
		}
		return false
	}
	return false
}

func isNotImported(symbol *ast.Symbol, currentSourceFile *ast.SourceFile) bool {
	decl := symbol.ValueDeclaration()
	if decl == nil {
		// working around https://github.com/microsoft/TypeScript/issues/31294
		return false
	}

	return currentSourceFile != ast.GetSourceFileOfNode(decl)
}

// Heritage QualifiedNames resolve in type space in the compiler. ESTree still
// exposes member expressions here, so recover their value-space symbols for
// this rule, including names that do not form valid TypeScript base types.
func heritageValueSymbol(tc *checker.Checker, node *ast.Node) *ast.Symbol {
	if ast.IsIdentifier(node) {
		return tc.ResolveName(node.Text(), node, ast.SymbolFlagsValue, false)
	}
	if node.Kind != ast.KindQualifiedName {
		return nil
	}
	name := node.AsQualifiedName()
	object := heritageValueSymbol(tc, name.Left)
	if object == nil {
		return nil
	}
	return checker.Checker_getPropertyOfType(tc, tc.GetTypeOfSymbol(object), name.Right.Text())
}

var supportedGlobalTypes = []string{
	"NumberConstructor",
	"ObjectConstructor",
	"StringConstructor",
	"SymbolConstructor",
	"ArrayConstructor",
	"Array",
	"ProxyConstructor",
	"Console",
	"DateConstructor",
	"Atomics",
	"Math",
	"JSON",
}

func checkMethod(valueDeclaration *ast.Node, ignoreStatic bool) ( /* dangerous */ bool /* firstParamIsThis */, bool) {
	thisParam := ast.GetThisParameter(valueDeclaration)
	firstParamIsThis := thisParam != nil
	thisArgIsVoid := utils.IsThisVoidParameter(thisParam)

	dangerous := !thisArgIsVoid && (!ignoreStatic || !utils.IncludesModifier(valueDeclaration, ast.KindStaticKeyword))

	return dangerous, firstParamIsThis
}

func checkIfMethod(symbol *ast.Symbol, ignoreStatic bool) ( /* dangerous */ bool /* firstParamIsThis */, bool) {
	valueDeclaration := symbol.ValueDeclaration()
	if valueDeclaration == nil {
		// working around https://github.com/microsoft/TypeScript/issues/31294
		return false, false
	}

	switch valueDeclaration.Kind {
	case ast.KindPropertyDeclaration:
		init := valueDeclaration.Initializer()
		if init == nil || !ast.IsFunctionExpression(init) {
			return false, false
		}
		// TypeScript-ESLint treats a function-valued property as dangerous without
		// consulting ignoreStatic or the function's parameters. The option applies
		// to method declarations, not to class fields.
		return true, true
	case ast.KindPropertyAssignment:
		assignee := valueDeclaration.Initializer()
		if !ast.IsFunctionExpression(assignee) {
			return false, false
		}

		return checkMethod(assignee, ignoreStatic)
	case ast.KindMethodDeclaration, ast.KindMethodSignature:
		return checkMethod(valueDeclaration, ignoreStatic)
	}

	return false, false
}

var UnboundMethodRule = rule.CreateRule(rule.Rule{
	Name:             "unbound-method",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		return CreateListeners(ctx, options, nil)
	},
})

// CreateListeners lets adapters exempt member references without changing binding-pattern checks.
func CreateListeners(ctx rule.RuleContext, options []any, exempt func(*ast.Node) bool) rule.RuleListeners {
	opts := parseOptions(options)

	isNativelyBound := func(object *ast.Node, property *ast.Node) bool {
		if object == nil || property == nil {
			return false
		}

		// We can't rely entirely on the type-level checks made at the end of this
		// function, because sometimes type declarations don't come from the
		// default library, but come from, for example, "@types/node". And we can't
		// tell if a method is unbound just by looking at its signature declared in
		// the interface.
		//
		// Unwrap parentheses and JS JSDoc cast wrappers only for this syntactic
		// global lookup so `object` retains its cast type for the fallback below.
		//
		// See related discussion https://github.com/typescript-eslint/typescript-eslint/pull/8952#discussion_r1576543310
		if runtimeObject := utils.ESTreeRuntimeExpression(object); runtimeObject != nil &&
			ast.IsIdentifier(runtimeObject) && ast.IsIdentifier(property) {
			objectSymbol := ctx.TypeChecker.GetSymbolAtLocation(runtimeObject)
			if utils.IsHeritageQualifiedName(property.Parent) {
				objectSymbol = heritageValueSymbol(ctx.TypeChecker, runtimeObject)
			}
			notImported := objectSymbol != nil && isNotImported(objectSymbol, ctx.SourceFile)

			if notImported {
				if members, ok := nativelyBoundMembers[runtimeObject.Text()]; ok {
					if _, ok := members[property.Text()]; ok {
						return true
					}
				}
			}
		}

		// if `${object.name}.${property.name}` doesn't match any of
		// the nativelyBoundMembers, then we fallback to type-level checks
		return typeutil.IsBuiltinSymbolLike(program.FromContext(&ctx), ctx.TypeChecker, ctx.TypeChecker.GetTypeAtLocation(object), supportedGlobalTypes...) && typeutil.IsAnyBuiltinSymbolLike(program.FromContext(&ctx), ctx.TypeChecker, ctx.TypeChecker.GetTypeAtLocation(property))
	}

	checkIfMethodAndReport := func(node *ast.Node, symbol *ast.Symbol) bool {
		if symbol == nil {
			return false
		}

		dangerous, firstParamIsThis := checkIfMethod(symbol, opts.IgnoreStatic)

		if !dangerous {
			return false
		}

		if firstParamIsThis {
			ctx.ReportNode(node, buildUnboundMessage())
		} else {
			ctx.ReportNode(node, buildUnboundWithoutThisAnnotationMessage())
		}
		return true
	}

	checkBindingProperty := func(patternNode *ast.Node, initNode *ast.Node, propertyName *ast.Node, parentIsAssignmentPatternLike bool) {
		// Unwrap parentheses and JS JSDoc cast wrappers so both the built-in
		// check and property-type lookup observe the same ESTree expression.
		initNode = utils.ESTreeRuntimeExpression(initNode)
		if initNode != nil {
			if !isNativelyBound(initNode, propertyName) {
				reported := checkIfMethodAndReport(propertyName, checker.Checker_getPropertyOfType(ctx.TypeChecker, ctx.TypeChecker.GetTypeAtLocation(initNode), propertyName.Text()))
				if reported {
					return
				}
				// In assignment patterns, we should also check the type of
				// Foo's nativelyBound method because initNode might be used as
				// default value:
				//   function ({ nativelyBound }: Foo = NativeObject) {}
			} else if !parentIsAssignmentPatternLike {
				return
			}
		}

		utils.TypeRecurser(ctx.TypeChecker.GetTypeAtLocation(patternNode), func(t *checker.Type) bool {
			return checkIfMethodAndReport(propertyName, checker.Checker_getPropertyOfType(ctx.TypeChecker, t, propertyName.Text()))
		})
	}

	checkMember := func(node *ast.Node) {
		if exempt != nil && exempt(node) {
			return
		}
		object, property := utils.MemberExpressionParts(node)
		if isSafeUse(node) || isNativelyBound(object, property) {
			return
		}
		objectType := ctx.TypeChecker.GetTypeAtLocation(object)
		checkProperty := func(name string) bool {
			unionParts := []*checker.Type{objectType}
			if objectType.Flags()&checker.TypeFlagsUnion != 0 {
				unionParts = objectType.Types()
			}
			for _, unionPart := range unionParts {
				intersectionParts := []*checker.Type{unionPart}
				if unionPart.Flags()&checker.TypeFlagsIntersection != 0 {
					intersectionParts = unionPart.Types()
				}
				for _, intersectionPart := range intersectionParts {
					if checkIfMethodAndReport(node, checker.Checker_getPropertyOfType(ctx.TypeChecker, intersectionPart, name)) {
						return true
					}
				}
			}
			return false
		}
		if node.Kind == ast.KindElementAccessExpression {
			keyType := ctx.TypeChecker.GetTypeAtLocation(property)
			keyParts := []*checker.Type{keyType}
			if keyType.Flags()&checker.TypeFlagsUnion != 0 {
				keyParts = keyType.Types()
			}
			for _, keyPart := range keyParts {
				if keyPart.Flags()&(checker.TypeFlagsStringLiteral|checker.TypeFlagsNumberLiteral) == 0 {
					continue
				}
				if checkProperty(checker.GetPropertyNameFromType(keyPart)) {
					break
				}
			}
			return
		}
		if ast.IsIdentifier(property) {
			checkProperty(property.Text())
			return
		}
		checkIfMethodAndReport(node, ctx.TypeChecker.GetSymbolAtLocation(node))
	}

	return rule.RuleListeners{
		ast.KindPropertyAccessExpression: checkMember,
		ast.KindElementAccessExpression:  checkMember,
		ast.KindQualifiedName: func(node *ast.Node) {
			if !utils.IsHeritageQualifiedName(node) {
				return
			}
			object, property := utils.MemberExpressionParts(node)
			if isSafeUse(node) || isNativelyBound(object, property) {
				return
			}
			checkIfMethodAndReport(node, heritageValueSymbol(ctx.TypeChecker, node))
		},

		rule.ListenerOnAllowPattern(ast.KindObjectLiteralExpression): func(node *ast.Node) {
			if !ast.IsAssignmentExpression(node.Parent, true) {
				return
			}

			initNode := node.Parent.AsBinaryExpression().Right

			for _, property := range node.AsObjectLiteralExpression().Properties.Nodes {
				if !ast.IsPropertyAssignment(property) && !ast.IsShorthandPropertyAssignment(property) {
					continue
				}

				if ast.IsIdentifier(property.Name()) {
					checkBindingProperty(node, initNode, property.Name(), true)
				}
			}
		},
		ast.KindObjectBindingPattern: func(node *ast.Node) {
			if isNodeInsideTypeDeclaration(node) {
				return
			}

			var initNode *ast.Node

			parentIsAssignmentPatternLike := ast.IsBindingElement(node.Parent) || ast.IsParameterDeclaration(node.Parent)
			if ast.IsVariableDeclaration(node.Parent) || parentIsAssignmentPatternLike {
				initNode = node.Parent.Initializer()
			}

			for _, property := range node.AsBindingPattern().Elements.Nodes {
				if !ast.IsBindingElement(property) {
					continue
				}

				bindingElem := property.AsBindingElement()
				propertyName := bindingElem.PropertyName
				if propertyName == nil {
					propertyName = bindingElem.Name()
				}
				if bindingElem.DotDotDotToken != nil || !ast.IsIdentifier(propertyName) {
					continue
				}

				checkBindingProperty(node, initNode, propertyName, parentIsAssignmentPatternLike)
			}
		},
	}
}
