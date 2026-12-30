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

func resolveOptions(ctx rule.RuleContext, options []any) UnboundMethodOptions {
	if len(options) == 0 {
		return UnboundMethodOptions{}
	}
	return rule.CachedByOptions(ctx, options, func() UnboundMethodOptions {
		return parseOptions(options)
	})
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

type bindingPatternTypes struct {
	tc          *checker.Checker
	patternNode *ast.Node
	initNode    *ast.Node
	patternType *checker.Type
	initType    *checker.Type
	patternDone bool
	initDone    bool
}

func (b *bindingPatternTypes) getPatternType() *checker.Type {
	if !b.patternDone {
		b.patternType = b.tc.GetTypeAtLocation(b.patternNode)
		b.patternDone = true
	}
	return b.patternType
}

func (b *bindingPatternTypes) getInitType() *checker.Type {
	if !b.initDone {
		b.initType = b.tc.GetTypeAtLocation(b.initNode)
		b.initDone = true
	}
	return b.initType
}

type unboundMethodSharedKey struct{}

type dangerousPropKey struct {
	objectType *checker.Type
	name       string
}

// unboundMethodSharedCache holds shard-scoped, checker-invariant memo tables
// owned by one exclusive *checker.Checker lease via [rule.CachedByChecker].
type unboundMethodSharedCache struct {
	builtinSupported map[*checker.Type]bool
	anyBuiltin       map[*checker.Type]bool
	// dangerousProp[0] = ignoreStatic:false, dangerousProp[1] = ignoreStatic:true.
	// Values: 0 = safe, 1 = dangerous (firstParamIsThis=false), 2 = dangerous (firstParamIsThis=true).
	dangerousProp [2]map[dangerousPropKey]uint8
}

func (c *unboundMethodSharedCache) isBuiltinSupported(prog *program.Program, tc *checker.Checker, t *checker.Type) bool {
	if t == nil {
		return false
	}
	if cached, ok := c.builtinSupported[t]; ok {
		return cached
	}
	res := typeutil.IsBuiltinSymbolLike(prog, tc, t, supportedGlobalTypes...)
	if c.builtinSupported == nil {
		c.builtinSupported = make(map[*checker.Type]bool, 32)
	} else if len(c.builtinSupported) >= rule.CheckerCacheMaxEntries {
		clear(c.builtinSupported)
	}
	c.builtinSupported[t] = res
	return res
}

func (c *unboundMethodSharedCache) isAnyBuiltin(prog *program.Program, tc *checker.Checker, t *checker.Type) bool {
	if t == nil {
		return false
	}
	if cached, ok := c.anyBuiltin[t]; ok {
		return cached
	}
	res := typeutil.IsAnyBuiltinSymbolLike(prog, tc, t)
	if c.anyBuiltin == nil {
		c.anyBuiltin = make(map[*checker.Type]bool, 32)
	} else if len(c.anyBuiltin) >= rule.CheckerCacheMaxEntries {
		clear(c.anyBuiltin)
	}
	c.anyBuiltin[t] = res
	return res
}

func (c *unboundMethodSharedCache) getDangerousProp(ignoreStatic bool, objectType *checker.Type, name string) (uint8, bool) {
	idx := 0
	if ignoreStatic {
		idx = 1
	}
	m := c.dangerousProp[idx]
	if m == nil {
		return 0, false
	}
	v, ok := m[dangerousPropKey{objectType: objectType, name: name}]
	return v, ok
}

func (c *unboundMethodSharedCache) setDangerousProp(ignoreStatic bool, objectType *checker.Type, name string, val uint8) {
	idx := 0
	if ignoreStatic {
		idx = 1
	}
	m := c.dangerousProp[idx]
	if m == nil {
		m = make(map[dangerousPropKey]uint8, 64)
		c.dangerousProp[idx] = m
	} else if len(m) >= rule.CheckerCacheMaxEntries {
		clear(m)
	}
	m[dangerousPropKey{objectType: objectType, name: name}] = val
}

// CreateListeners lets adapters exempt member references without changing binding-pattern checks.
func CreateListeners(ctx rule.RuleContext, options []any, exempt func(*ast.Node) bool) rule.RuleListeners {
	opts := resolveOptions(ctx, options)
	prog := program.FromContext(&ctx)
	shared := rule.CachedByChecker(ctx, unboundMethodSharedKey{}, func() *unboundMethodSharedCache {
		return &unboundMethodSharedCache{}
	})

	isNativelyBound := func(object *ast.Node, objectType *checker.Type, property *ast.Node) bool {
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
			if members, ok := nativelyBoundMembers[runtimeObject.Text()]; ok {
				if _, ok := members[property.Text()]; ok {
					var objectSymbol *ast.Symbol
					if utils.IsHeritageQualifiedName(property.Parent) {
						objectSymbol = heritageValueSymbol(ctx.TypeChecker, runtimeObject)
					} else {
						objectSymbol = ctx.TypeChecker.GetSymbolAtLocation(runtimeObject)
					}
					if objectSymbol != nil && isNotImported(objectSymbol, ctx.SourceFile) {
						return true
					}
				}
			}
		}

		// if `${object.name}.${property.name}` doesn't match any of
		// the nativelyBoundMembers, then we fallback to type-level checks
		if objectType == nil {
			objectType = ctx.TypeChecker.GetTypeAtLocation(object)
		}
		return shared.isBuiltinSupported(prog, ctx.TypeChecker, objectType) &&
			shared.isAnyBuiltin(prog, ctx.TypeChecker, ctx.TypeChecker.GetTypeAtLocation(property))
	}

	findDangerousMethod := func(symbol *ast.Symbol) (bool, bool) {
		if symbol == nil {
			return false, false
		}
		return checkIfMethod(symbol, opts.IgnoreStatic)
	}

	reportUnbound := func(node *ast.Node, firstParamIsThis bool) {
		if firstParamIsThis {
			ctx.ReportNode(node, buildUnboundMessage())
		} else {
			ctx.ReportNode(node, buildUnboundWithoutThisAnnotationMessage())
		}
	}

	checkIfMethodAndReport := func(node *ast.Node, symbol *ast.Symbol) bool {
		dangerous, firstParamIsThis := findDangerousMethod(symbol)
		if !dangerous {
			return false
		}
		reportUnbound(node, firstParamIsThis)
		return true
	}

	findDangerousProperty := func(objectType *checker.Type, name string) (bool, bool) {
		if objectType == nil {
			return false, false
		}
		if cached, ok := shared.getDangerousProp(opts.IgnoreStatic, objectType, name); ok {
			return cached != 0, cached == 2
		}
		var dangerous, firstParamIsThis bool
		if objectType.Flags()&checker.TypeFlagsUnionOrIntersection == 0 {
			dangerous, firstParamIsThis = findDangerousMethod(checker.Checker_getPropertyOfType(ctx.TypeChecker, objectType, name))
		} else {
			for _, unionPart := range utils.UnionTypeParts(objectType) {
				for _, intersectionPart := range utils.IntersectionTypeParts(unionPart) {
					if d, f := findDangerousMethod(checker.Checker_getPropertyOfType(ctx.TypeChecker, intersectionPart, name)); d {
						dangerous, firstParamIsThis = true, f
						break
					}
				}
				if dangerous {
					break
				}
			}
		}
		var encoded uint8
		if dangerous {
			if firstParamIsThis {
				encoded = 2
			} else {
				encoded = 1
			}
		}
		shared.setDangerousProp(opts.IgnoreStatic, objectType, name, encoded)
		return dangerous, firstParamIsThis
	}

	checkBindingProperty := func(
		types *bindingPatternTypes,
		propertyName *ast.Node,
		parentIsAssignmentPatternLike bool,
	) {
		propName := propertyName.Text()
		var safeInitType *checker.Type
		if types.initNode != nil {
			initType := types.getInitType()
			if dangerous, firstParamIsThis := findDangerousMethod(checker.Checker_getPropertyOfType(ctx.TypeChecker, initType, propName)); dangerous {
				if !isNativelyBound(types.initNode, initType, propertyName) {
					reportUnbound(propertyName, firstParamIsThis)
					return
				}
				// In assignment patterns, we should also check the type of
				// Foo's nativelyBound method because initNode might be used as
				// default value:
				//   function ({ nativelyBound }: Foo = NativeObject) {}
				if !parentIsAssignmentPatternLike {
					return
				}
			} else if !parentIsAssignmentPatternLike {
				patternType := types.getPatternType()
				if patternType == initType && !utils.IsTypeFlagSet(patternType, checker.TypeFlagsUnionOrIntersection) {
					return
				}
				var patternDangerous, patternFirstParamIsThis bool
				utils.TypeRecurser(patternType, func(t *checker.Type) bool {
					if d, f := findDangerousMethod(checker.Checker_getPropertyOfType(ctx.TypeChecker, t, propName)); d {
						patternDangerous, patternFirstParamIsThis = true, f
						return true
					}
					return false
				})
				if patternDangerous && !isNativelyBound(types.initNode, initType, propertyName) {
					reportUnbound(propertyName, patternFirstParamIsThis)
				}
				return
			} else {
				safeInitType = initType
			}
		}

		patternType := types.getPatternType()
		if safeInitType != nil && patternType == safeInitType && !utils.IsTypeFlagSet(patternType, checker.TypeFlagsUnionOrIntersection) {
			return
		}
		utils.TypeRecurser(patternType, func(t *checker.Type) bool {
			return checkIfMethodAndReport(propertyName, checker.Checker_getPropertyOfType(ctx.TypeChecker, t, propName))
		})
	}

	checkMember := func(node *ast.Node) {
		if exempt != nil && exempt(node) {
			return
		}
		if isSafeUse(node) {
			return
		}
		object, property := utils.MemberExpressionParts(node)
		if node.Kind == ast.KindElementAccessExpression {
			keyType := ctx.TypeChecker.GetTypeAtLocation(property)
			var objectType *checker.Type
			for _, keyPart := range utils.UnionTypeParts(keyType) {
				if keyPart.Flags()&(checker.TypeFlagsStringLiteral|checker.TypeFlagsNumberLiteral) == 0 {
					continue
				}
				if objectType == nil {
					objectType = ctx.TypeChecker.GetTypeAtLocation(object)
				}
				if dangerous, firstParamIsThis := findDangerousProperty(objectType, checker.GetPropertyNameFromType(keyPart)); dangerous {
					if !isNativelyBound(object, objectType, property) {
						reportUnbound(node, firstParamIsThis)
					}
					return
				}
			}
			return
		}
		if ast.IsIdentifier(property) {
			objectType := ctx.TypeChecker.GetTypeAtLocation(object)
			if dangerous, firstParamIsThis := findDangerousProperty(objectType, property.Text()); dangerous {
				if !isNativelyBound(object, objectType, property) {
					reportUnbound(node, firstParamIsThis)
				}
			}
			return
		}
		if dangerous, firstParamIsThis := findDangerousMethod(ctx.TypeChecker.GetSymbolAtLocation(node)); dangerous {
			if !isNativelyBound(object, nil, property) {
				reportUnbound(node, firstParamIsThis)
			}
		}
	}

	var assignmentPatterns utils.AssignmentPatternCache

	return rule.RuleListeners{
		ast.KindPropertyAccessExpression: checkMember,
		ast.KindElementAccessExpression:  checkMember,
		ast.KindQualifiedName: func(node *ast.Node) {
			if !utils.IsHeritageQualifiedName(node) || isSafeUse(node) {
				return
			}
			if dangerous, firstParamIsThis := findDangerousMethod(heritageValueSymbol(ctx.TypeChecker, node)); dangerous {
				object, property := utils.MemberExpressionParts(node)
				if !isNativelyBound(object, nil, property) {
					reportUnbound(node, firstParamIsThis)
				}
			}
		},

		ast.KindObjectLiteralExpression: func(node *ast.Node) {
			if !ast.IsAssignmentExpression(node.Parent, true) || !assignmentPatterns.IsInAssignmentPattern(node) {
				return
			}

			// Unwrap parentheses and JS JSDoc cast wrappers so both the built-in
			// check and property-type lookup observe the same ESTree expression.
			types := bindingPatternTypes{
				tc:          ctx.TypeChecker,
				patternNode: node,
				initNode:    utils.ESTreeRuntimeExpression(node.Parent.AsBinaryExpression().Right),
			}

			for _, property := range node.AsObjectLiteralExpression().Properties.Nodes {
				if !ast.IsPropertyAssignment(property) && !ast.IsShorthandPropertyAssignment(property) {
					continue
				}

				if ast.IsIdentifier(property.Name()) {
					checkBindingProperty(&types, property.Name(), true)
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
				// Unwrap parentheses and JS JSDoc cast wrappers so both the built-in
				// check and property-type lookup observe the same ESTree expression.
				initNode = utils.ESTreeRuntimeExpression(node.Parent.Initializer())
			}

			types := bindingPatternTypes{
				tc:          ctx.TypeChecker,
				patternNode: node,
				initNode:    initNode,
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

				checkBindingProperty(&types, propertyName, parentIsAssignmentPatternLike)
			}
		},
	}
}
