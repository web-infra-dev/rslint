package strict_void_return

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/typescriptutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed strict_void_return.schema.json
var schemaJSON []byte

func buildAsyncFuncMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "asyncFunc",
		Description: "Async function used in a context where a void function is expected.",
	}
}

func buildNonVoidFuncMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "nonVoidFunc",
		Description: "Value-returning function used in a context where a void function is expected.",
	}
}

func buildNonVoidReturnMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "nonVoidReturn",
		Description: "Value returned in a context where a void return is expected.",
	}
}

type StrictVoidReturnOptions struct {
	AllowReturnAny bool
}

func parseOptions(options []any) StrictVoidReturnOptions {
	opts := StrictVoidReturnOptions{}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if value, ok := optsMap["allowReturnAny"].(bool); ok {
		opts.AllowReturnAny = value
	}
	return opts
}

func isVoidType(t *checker.Type) bool {
	return utils.IsTypeFlagSet(t, checker.TypeFlagsVoid)
}

// nullishOrAny: VoidLike | Undefined | Null | Any | Never (mirrors upstream).
func isNullishOrAnyType(t *checker.Type) bool {
	return utils.IsTypeFlagSet(t, checker.TypeFlagsVoidLike|checker.TypeFlagsUndefined|checker.TypeFlagsNull|checker.TypeFlagsAny|checker.TypeFlagsNever)
}

type strictVoidReturnNonCallableKey struct{}

type strictVoidReturnChecker struct {
	ctx                    rule.RuleContext
	allowedReturnTypeFlags checker.TypeFlags
	checkerCache           *rule.CheckerCache
	nonCallable            *typescriptutil.NonCallableChecker

	// Fallback per-file memoization of isVoidReturningFunctionType when CheckerCache is nil.
	voidFnTypeCache map[*checker.Type]bool
}

const neverCallableTypeFlags = checker.TypeFlagsNull |
	checker.TypeFlagsUndefined |
	checker.TypeFlagsVoid |
	checker.TypeFlagsNever |
	checker.TypeFlagsAny |
	checker.TypeFlagsUnknown

func (c *strictVoidReturnChecker) isVoidReturningFunctionType(t *checker.Type) bool {
	if t == nil || checker.Type_flags(t)&neverCallableTypeFlags != 0 {
		return false
	}
	if c.checkerCache != nil {
		flags := c.checkerCache.TypeFlags(t)
		if flags&rule.TypeFlagVoidFnKnown != 0 {
			return flags&rule.TypeFlagVoidFnValue != 0
		}
	} else if cached, ok := c.voidFnTypeCache[t]; ok {
		return cached
	}
	tc := c.ctx.TypeChecker
	sigs := utils.CollectAllCallSignatures(tc, t)
	result := len(sigs) > 0
	for _, sig := range sigs {
		ret := checker.Checker_getReturnTypeOfSignature(tc, sig)
		for _, rt := range utils.UnionTypeParts(ret) {
			if !isVoidType(rt) {
				result = false
				break
			}
		}
		if !result {
			break
		}
	}
	if c.checkerCache != nil {
		val := rule.TypeFlagVoidFnKnown
		if result {
			val |= rule.TypeFlagVoidFnValue
		}
		c.checkerCache.SetTypeFlags(t, rule.TypeFlagVoidFnKnown|rule.TypeFlagVoidFnValue, val)
	} else {
		if c.voidFnTypeCache == nil {
			c.voidFnTypeCache = make(map[*checker.Type]bool, 16)
		}
		c.voidFnTypeCache[t] = result
	}
	return result
}

// walkStatements yields every non-block, non-control-flow statement in a
// function body, descending into nested blocks / switch cases / loops /
// try-catch-finally. Mirrors upstream walkStatements.ts so we visit every
// `return` reachable from the function head.
func walkStatements(stmts []*ast.Node, out *[]*ast.Node) {
	for _, s := range stmts {
		walkStatement(s, out)
	}
}

func walkStatement(s *ast.Node, out *[]*ast.Node) {
	if s == nil {
		return
	}
	switch s.Kind {
	case ast.KindBlock:
		walkStatements(s.AsBlock().Statements.Nodes, out)
	case ast.KindSwitchStatement:
		for _, clause := range s.AsSwitchStatement().CaseBlock.AsCaseBlock().Clauses.Nodes {
			walkStatements(clause.CaseOrDefaultClauseData().Statements.Nodes, out)
		}
	case ast.KindIfStatement:
		ifs := s.AsIfStatement()
		walkStatement(ifs.ThenStatement, out)
		if ifs.ElseStatement != nil {
			walkStatement(ifs.ElseStatement, out)
		}
	case ast.KindWhileStatement, ast.KindDoStatement,
		ast.KindForStatement, ast.KindForInStatement,
		ast.KindForOfStatement, ast.KindWithStatement,
		ast.KindLabeledStatement:
		if body := s.Statement(); body != nil {
			walkStatement(body, out)
		}
	case ast.KindTryStatement:
		try := s.AsTryStatement()
		walkStatement(try.TryBlock, out)
		if try.CatchClause != nil {
			walkStatement(try.CatchClause.AsCatchClause().Block, out)
		}
		if try.FinallyBlock != nil {
			walkStatement(try.FinallyBlock, out)
		}
	default:
		*out = append(*out, s)
	}
}

// reportIfNonVoidFunction reports the appropriate diagnostic on funcNode
// when its actual return type isn't void/never/undefined (or any, when
// allowReturnAny is on). Mirrors upstream's switch but extends "function
// literal" to cover tsgo's MethodDeclaration / GetAccessor / SetAccessor
// / Constructor — upstream maps these onto a synthetic FunctionExpression
// via MethodDefinition.value, while tsgo represents the method as the
// function-like itself.
func (c *strictVoidReturnChecker) reportIfNonVoidFunction(funcNode *ast.Node) {
	// tsgo preserves ParenthesizedExpression nodes that ESTree flattens.
	// Strip parens so the IsArrowFunction / IsFunctionExpression branch
	// detection (and downstream report-on-body / -head logic) sees the
	// real function-like node — e.g. `((() => 1))` must report at `1`,
	// not at the outer `(`.
	funcNode = ast.SkipParentheses(funcNode)
	tc := c.ctx.TypeChecker
	actualType := checker.Checker_getApparentType(tc, tc.GetTypeAtLocation(funcNode))

	sigs := utils.CollectAllCallSignatures(tc, actualType)
	if len(sigs) == 0 {
		return
	}
	allReturnsAllowed := true
	for _, sig := range sigs {
		ret := checker.Checker_getReturnTypeOfSignature(tc, sig)
		for _, part := range utils.UnionTypeParts(ret) {
			if !utils.IsTypeFlagSet(part, c.allowedReturnTypeFlags) {
				allReturnsAllowed = false
				break
			}
		}
		if !allReturnsAllowed {
			break
		}
	}
	if allReturnsAllowed {
		return
	}

	isArrow := ast.IsArrowFunction(funcNode)
	isFuncExpr := ast.IsFunctionExpression(funcNode)
	isMethodLike := funcNode.Kind == ast.KindMethodDeclaration ||
		funcNode.Kind == ast.KindGetAccessor ||
		funcNode.Kind == ast.KindSetAccessor ||
		funcNode.Kind == ast.KindConstructor
	if !isArrow && !isFuncExpr && !isMethodLike {
		c.ctx.ReportNode(funcNode, buildNonVoidFuncMessage())
		return
	}

	flags := ast.GetFunctionFlags(funcNode)
	if flags&ast.FunctionFlagsGenerator != 0 {
		c.ctx.ReportRange(utils.GetFunctionHeadLoc(c.ctx.SourceFile, funcNode), buildNonVoidFuncMessage())
		return
	}
	if flags&ast.FunctionFlagsAsync != 0 {
		c.ctx.ReportRange(utils.GetFunctionHeadLoc(c.ctx.SourceFile, funcNode), buildAsyncFuncMessage())
		return
	}

	body := funcNode.Body()
	if isArrow && body != nil && body.Kind != ast.KindBlock {
		// Concise arrow body: strip parens (tsgo preserves; ESTree flattens).
		c.ctx.ReportNode(ast.SkipParentheses(body), buildNonVoidReturnMessage())
		return
	}

	// Explicit non-void return-type annotation short-circuits the walk.
	if typeAnnotation := funcNode.Type(); typeAnnotation != nil && typeAnnotation.Kind != ast.KindVoidKeyword {
		c.ctx.ReportNode(typeAnnotation, buildNonVoidFuncMessage())
		return
	}

	if body == nil || body.Kind != ast.KindBlock {
		return
	}

	var stmtBuf [16]*ast.Node
	stmts := stmtBuf[:0]
	walkStatements(body.AsBlock().Statements.Nodes, &stmts)
	for _, stmt := range stmts {
		if stmt.Kind != ast.KindReturnStatement {
			continue
		}
		ret := stmt.AsReturnStatement()
		if ret.Expression == nil {
			continue
		}
		retType := tc.GetTypeAtLocation(ret.Expression)
		if utils.IsTypeFlagSet(retType, c.allowedReturnTypeFlags) {
			continue
		}
		returnKeyword := scanner.GetRangeOfTokenAtPosition(c.ctx.SourceFile, stmt.Pos())
		c.ctx.ReportRange(returnKeyword, buildNonVoidReturnMessage())
	}
}

// checkExpressionContextual queries node's contextual type directly (callers
// that already ruled out non-callable expressions use this to avoid repeating
// syntactic classification). Returns true if the contextual type was a
// void-returning function.
func (c *strictVoidReturnChecker) checkExpressionContextual(node *ast.Node) bool {
	expected := checker.Checker_getContextualType(c.ctx.TypeChecker, node, checker.ContextFlagsNone)
	if expected != nil && c.isVoidReturningFunctionType(expected) {
		c.reportIfNonVoidFunction(node)
		return true
	}
	return false
}

// checkExpressionNode skips syntactically non-callable expressions and then
// checks node against its contextual type.
func (c *strictVoidReturnChecker) checkExpressionNode(node *ast.Node) bool {
	if c.nonCallable.IsGuaranteedNonCallable(c.ctx.TypeChecker, node) {
		return false
	}
	return c.checkExpressionContextual(node)
}

// checkFunctionCallNode mirrors upstream's overload-aware argument check.
// We iterate every call/construct signature on the callee, evaluate the
// expected return types per argument index, then decide per-argument whether
// the slot is void-only (after collapsing nullish/any/type-params down to void).
func (c *strictVoidReturnChecker) checkFunctionCallNode(callNode *ast.Node) {
	args := callNode.Arguments()
	if len(args) == 0 {
		return
	}

	tc := c.ctx.TypeChecker
	// Fast skip when every argument is a spread or guaranteed non-callable.
	firstCandidate := -1
	for i, argNode := range args {
		if argNode.Kind != ast.KindSpreadElement && !c.nonCallable.IsGuaranteedNonCallable(tc, argNode) {
			firstCandidate = i
			break
		}
	}
	if firstCandidate < 0 {
		return
	}

	calleeExpr := callNode.Expression()
	funcType := tc.GetTypeAtLocation(calleeExpr)

	isCall := ast.IsCallExpression(callNode)
	var allSignatures []*checker.Signature
	if !funcType.IsUnion() {
		if isCall {
			allSignatures = utils.GetCallSignatures(tc, funcType)
		} else {
			allSignatures = utils.GetConstructSignatures(tc, funcType)
		}
	} else {
		for _, t := range funcType.Types() {
			if isCall {
				allSignatures = append(allSignatures, utils.GetCallSignatures(tc, t)...)
			} else {
				allSignatures = append(allSignatures, utils.GetConstructSignatures(tc, t)...)
			}
		}
	}

	hasSingleSignature := len(allSignatures) == 1

	for argIdx := firstCandidate; argIdx < len(args); argIdx++ {
		argNode := args[argIdx]
		if argNode.Kind == ast.KindSpreadElement || (argIdx > firstCandidate && c.nonCallable.IsGuaranteedNonCallable(tc, argNode)) {
			continue
		}

		// Inspect every signature's argIdx-th param call-signature return type
		// so we can detect `(() => void) | (() => any)`-style overloads where
		// contextual type alone would mislead us. Upstream notes that
		// `checker.getResolvedSignature` can't be used here because it prefers
		// an early `() => void` over a later `() => Promise<void>`.
		allSignaturesReturnVoid := true
		hasVoid := false
		allRestNullishOrAny := true
		for _, sig := range allSignatures {
			params := checker.Signature_parameters(sig)
			if argIdx >= len(params) {
				continue
			}
			paramType := tc.GetTypeOfSymbolAtLocation(params[argIdx], calleeExpr)
			for _, ps := range utils.CollectAllCallSignatures(tc, paramType) {
				t := checker.Checker_getReturnTypeOfSignature(tc, ps)
				if isVoidType(t) {
					hasVoid = true
				}
				if !isNullishOrAnyType(t) {
					allRestNullishOrAny = false
					if !utils.IsTypeFlagSet(t, checker.TypeFlagsTypeParameter) {
						allSignaturesReturnVoid = false
					}
				}
			}
		}

		// Only trust contextual type when there is one signature, or every
		// signature returns void for this slot — `getContextualType` picks
		// the first overload's return type even if a later overload matches.
		if hasSingleSignature || allSignaturesReturnVoid {
			if c.checkExpressionContextual(argNode) {
				continue
			}
		}

		// Fallback: treat the slot as void if at least one signature
		// returns void and every other signature returns nullish/any.
		if hasVoid && allRestNullishOrAny {
			c.reportIfNonVoidFunction(argNode)
		}
	}
}

// forEachBaseMemberType mirrors upstream's getBaseTypesOfClassMember:
// for a class member, yield each (base class / implemented interface)'s
// corresponding member type. Walks heritage clauses (both extends and
// implements) so behaviour matches upstream regardless of whether the
// override comes through extension or interface implementation.
func (c *strictVoidReturnChecker) forEachBaseMemberType(memberNode *ast.Node, fn func(baseMemberType *checker.Type) bool) {
	parent := memberNode.Parent
	if parent == nil {
		return
	}
	heritageClauses := utils.GetHeritageClauses(parent)
	if heritageClauses == nil || len(heritageClauses.Nodes) == 0 {
		return
	}
	name := memberNode.Name()
	if name == nil {
		return
	}
	tc := c.ctx.TypeChecker
	memberSymbol := tc.GetSymbolAtLocation(name)
	if memberSymbol == nil {
		return
	}
	memberName := memberSymbol.Name()
	for _, clause := range heritageClauses.Nodes {
		for _, baseTypeNode := range clause.AsHeritageClause().Types.Nodes {
			baseType := tc.GetTypeAtLocation(baseTypeNode)
			baseMemberSymbol := checker.Checker_getPropertyOfType(tc, baseType, memberName)
			if baseMemberSymbol == nil {
				continue
			}
			baseMemberType := tc.GetTypeOfSymbolAtLocation(baseMemberSymbol, memberNode)
			if fn(baseMemberType) {
				return
			}
		}
	}
}

// checkClassMember handles methods, getters, setters: only reports when
// the member overrides a void-returning member of an extended class or
// implemented interface. The standalone contextual-type case is handled
// by checkClassPropertyNode for fields.
func (c *strictVoidReturnChecker) checkClassMember(memberNode *ast.Node) {
	if memberNode.Body() == nil {
		return
	}
	c.forEachBaseMemberType(memberNode, func(baseMemberType *checker.Type) bool {
		if c.isVoidReturningFunctionType(baseMemberType) {
			c.reportIfNonVoidFunction(memberNode)
			return true // at most one error
		}
		return false
	})
}

// checkClassPropertyNode handles class fields: compare both against the
// base class/interface member and the field's contextual type.
func (c *strictVoidReturnChecker) checkClassPropertyNode(propNode *ast.Node) {
	prop := propNode.AsPropertyDeclaration()
	if prop.Initializer == nil || c.nonCallable.IsGuaranteedNonCallable(c.ctx.TypeChecker, prop.Initializer) {
		return
	}
	reported := false
	c.forEachBaseMemberType(propNode, func(baseMemberType *checker.Type) bool {
		if c.isVoidReturningFunctionType(baseMemberType) {
			c.reportIfNonVoidFunction(prop.Initializer)
			reported = true
			return true
		}
		return false
	})
	if reported {
		return
	}
	// Unannotated non-static class fields in TS files have no contextual type.
	if prop.Type == nil && !ast.IsStatic(propNode) && !ast.IsInJSFile(propNode) {
		return
	}
	c.checkExpressionContextual(prop.Initializer)
}

var StrictVoidReturnRule = rule.CreateRule(rule.Rule{
	Name:             "strict-void-return",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)

		allowedReturnTypeFlags := checker.TypeFlagsVoid | checker.TypeFlagsNever | checker.TypeFlagsUndefined
		if opts.AllowReturnAny {
			allowedReturnTypeFlags |= checker.TypeFlagsAny
		}

		nonCallable := rule.CachedByChecker(ctx, strictVoidReturnNonCallableKey{}, func() *typescriptutil.NonCallableChecker {
			return &typescriptutil.NonCallableChecker{}
		})
		c := &strictVoidReturnChecker{
			ctx:                    ctx,
			allowedReturnTypeFlags: allowedReturnTypeFlags,
			checkerCache:           ctx.CheckerCache(),
			nonCallable:            nonCallable,
		}

		// classMemberListener wraps a class-member callback with a parent-kind
		// gate so that method shorthand / accessors in object literals get
		// routed through the object-literal listener instead.
		classMemberListener := func(fn func(*ast.Node)) func(*ast.Node) {
			return func(node *ast.Node) {
				if parent := node.Parent; parent == nil || (!ast.IsClassDeclaration(parent) && !ast.IsClassExpression(parent)) {
					return
				}
				fn(node)
			}
		}

		return rule.RuleListeners{
			ast.KindArrayLiteralExpression: func(node *ast.Node) {
				checkedArrayContext := false
				for _, el := range node.AsArrayLiteralExpression().Elements.Nodes {
					if el == nil || el.Kind == ast.KindOmittedExpression || el.Kind == ast.KindSpreadElement {
						continue
					}
					if c.nonCallable.IsGuaranteedNonCallable(ctx.TypeChecker, el) {
						continue
					}
					if !checkedArrayContext {
						checkedArrayContext = true
						if checker.Checker_getContextualType(ctx.TypeChecker, node, checker.ContextFlagsNone) == nil {
							return
						}
					}
					c.checkExpressionContextual(el)
				}
			},
			ast.KindArrowFunction: func(node *ast.Node) {
				body := node.Body()
				if body != nil && body.Kind != ast.KindBlock {
					c.checkExpressionNode(body)
				}
			},
			ast.KindBinaryExpression: func(node *ast.Node) {
				bin := node.AsBinaryExpression()
				op := bin.OperatorToken.Kind
				if !ast.IsAssignmentOperator(op) {
					return
				}
				// In TypeScript files, compound arithmetic/bitwise assignments
				// (`+=`, `-=`, etc.) never provide a contextual type to the RHS.
				if !ast.IsInJSFile(node) &&
					op != ast.KindEqualsToken &&
					op != ast.KindAmpersandAmpersandEqualsToken &&
					op != ast.KindBarBarEqualsToken &&
					op != ast.KindQuestionQuestionEqualsToken {
					return
				}
				c.checkExpressionNode(bin.Right)
			},
			ast.KindCallExpression: c.checkFunctionCallNode,
			ast.KindNewExpression:  c.checkFunctionCallNode,
			ast.KindJsxAttribute: func(node *ast.Node) {
				init := node.AsJsxAttribute().Initializer
				if init == nil || init.Kind != ast.KindJsxExpression {
					return
				}
				expr := init.AsJsxExpression().Expression
				if expr == nil || c.nonCallable.IsGuaranteedNonCallable(ctx.TypeChecker, expr) {
					return
				}
				// Query the JsxExpression wrapper for its contextual type, then
				// dispatch reportIfNonVoidFunction on the inner expression —
				// tsgo's getContextualType on the inner expression doesn't always
				// resolve through the JSX attribute slot.
				expected := checker.Checker_getContextualType(ctx.TypeChecker, init, checker.ContextFlagsNone)
				if expected != nil && c.isVoidReturningFunctionType(expected) {
					c.reportIfNonVoidFunction(expr)
				}
			},
			// Class methods / getters / setters / constructor — same handler,
			// the wrapper gates on parent kind so object-literal members are
			// routed through the object-literal listener instead.
			ast.KindMethodDeclaration: classMemberListener(c.checkClassMember),
			ast.KindGetAccessor:       classMemberListener(c.checkClassMember),
			ast.KindSetAccessor:       classMemberListener(c.checkClassMember),
			ast.KindConstructor:       classMemberListener(c.checkClassMember),
			ast.KindObjectLiteralExpression: func(node *ast.Node) {
				isJS := ast.IsInJSFile(node)
				var objType *checker.Type
				resolvedObjType := false
				ensureObjType := func() *checker.Type {
					if !resolvedObjType {
						resolvedObjType = true
						objType = checker.Checker_getContextualType(ctx.TypeChecker, node, checker.ContextFlagsNone)
					}
					return objType
				}

				for _, prop := range node.AsObjectLiteralExpression().Properties.Nodes {
					switch prop.Kind {
					case ast.KindSpreadAssignment:
						continue
					case ast.KindPropertyAssignment:
						init := prop.AsPropertyAssignment().Initializer
						if init == nil || c.nonCallable.IsGuaranteedNonCallable(ctx.TypeChecker, init) {
							continue
						}
						if !isJS && ensureObjType() == nil {
							return
						}
						c.checkExpressionContextual(init)
					case ast.KindShorthandPropertyAssignment:
						if !isJS && ensureObjType() == nil {
							return
						}
						// `{ cb }` — check the identifier against the contextual prop type.
						c.checkExpressionContextual(prop.Name())
					case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
						name := prop.Name()
						if name == nil || name.Kind == ast.KindComputedPropertyName {
							continue
						}
						ot := ensureObjType()
						if ot == nil {
							if !isJS {
								return
							}
							continue
						}
						propSymbol := checker.Checker_getPropertyOfType(ctx.TypeChecker, ot, name.Text())
						if propSymbol == nil {
							continue
						}
						propExpectedType := ctx.TypeChecker.GetTypeOfSymbolAtLocation(propSymbol, prop)
						if c.isVoidReturningFunctionType(propExpectedType) {
							c.reportIfNonVoidFunction(prop)
						}
					}
				}
			},
			ast.KindPropertyDeclaration: c.checkClassPropertyNode,
			ast.KindReturnStatement: func(node *ast.Node) {
				expr := node.AsReturnStatement().Expression
				if expr == nil || c.nonCallable.IsGuaranteedNonCallable(ctx.TypeChecker, expr) {
					return
				}
				if !ast.IsInJSFile(node) {
					fn := ast.GetContainingFunction(node)
					if fn == nil || typescriptutil.UnannotatedFunctionHasNoContextualReturn(fn) {
						return
					}
				}
				c.checkExpressionContextual(expr)
			},
			ast.KindVariableDeclaration: func(node *ast.Node) {
				decl := node.AsVariableDeclaration()
				if decl.Initializer == nil || c.nonCallable.IsGuaranteedNonCallable(ctx.TypeChecker, decl.Initializer) {
					return
				}
				if !ast.IsInJSFile(node) && decl.Type == nil && !ast.IsBindingPattern(decl.Name()) {
					return
				}
				c.checkExpressionContextual(decl.Initializer)
			},
		}
	},
})
