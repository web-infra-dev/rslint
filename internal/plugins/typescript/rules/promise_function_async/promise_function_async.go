package promise_function_async

import (
	_ "embed"
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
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

type visitState uint8

const (
	visitActive visitState = iota + 1
	visitFalse
	visitTrue
)

// isSyntacticNonPromiseReturnType reports whether typeNode is guaranteed by
// TypeScript syntax alone to resolve to a non-any, non-unknown, non-object
// primitive/void/never/undefined/null type (never matching any allowed Promise
// name and never triggering allowAny: false).
func isSyntacticNonPromiseReturnType(typeNode *ast.Node) bool {
	for typeNode != nil && typeNode.Kind == ast.KindParenthesizedType {
		typeNode = typeNode.AsParenthesizedTypeNode().Type
	}
	if typeNode == nil {
		return false
	}
	switch typeNode.Kind {
	case ast.KindStringKeyword,
		ast.KindNumberKeyword,
		ast.KindBooleanKeyword,
		ast.KindBigIntKeyword,
		ast.KindSymbolKeyword,
		ast.KindVoidKeyword,
		ast.KindNeverKeyword,
		ast.KindUndefinedKeyword,
		ast.KindNullKeyword,
		ast.KindTypePredicate:
		return true
	case ast.KindLiteralType:
		lit := typeNode.AsLiteralTypeNode().Literal
		if lit == nil {
			return false
		}
		switch lit.Kind {
		case ast.KindNullKeyword,
			ast.KindTrueKeyword,
			ast.KindFalseKeyword,
			ast.KindStringLiteral,
			ast.KindNoSubstitutionTemplateLiteral,
			ast.KindNumericLiteral,
			ast.KindBigIntLiteral:
			return true
		}
	case ast.KindUnionType:
		types := typeNode.AsUnionTypeNode().Types
		if types == nil || len(types.Nodes) == 0 {
			return false
		}
		for _, member := range types.Nodes {
			if !isSyntacticNonPromiseReturnType(member) {
				return false
			}
		}
		return true
	}
	return false
}

type classComputedMemberCache struct {
	singleNode *ast.Node
	singleHas  bool
	many       map[*ast.Node]bool
}

func (c *classComputedMemberCache) hasComputedMember(classNode *ast.Node) bool {
	return c.lookupOrScan(classNode, scanClassHasComputedMember)
}

func (c *classComputedMemberCache) lookupOrScan(classNode *ast.Node, scan func(*ast.Node) bool) bool {
	if c.many != nil {
		if has, ok := c.many[classNode]; ok {
			return has
		}
		has := scan(classNode)
		c.many[classNode] = has
		return has
	}
	if c.singleNode == classNode {
		return c.singleHas
	}
	has := scan(classNode)
	if c.singleNode == nil {
		c.singleNode = classNode
		c.singleHas = has
		return has
	}
	c.many = make(map[*ast.Node]bool, 4)
	c.many[c.singleNode] = c.singleHas
	c.many[classNode] = has
	return has
}

func scanClassHasComputedMember(classNode *ast.Node) bool {
	for _, member := range classNode.Members() {
		if memberName := member.Name(); memberName != nil && ast.IsComputedPropertyName(memberName) {
			return true
		}
	}
	return false
}

// canSkipNonPromiseReturnType reports whether node's resolved call signatures
// are guaranteed to consist solely of node's own explicit non-Promise primitive
// return type annotation, allowing validateNode to skip GetTypeAtLocation.
func canSkipNonPromiseReturnType(
	tc *checker.Checker,
	node *ast.Node,
	computedCache *classComputedMemberCache,
) bool {
	if ast.IsInJSFile(node) || !isSyntacticNonPromiseReturnType(node.Type()) {
		return false
	}
	switch node.Kind {
	case ast.KindArrowFunction, ast.KindFunctionExpression:
		return true
	case ast.KindFunctionDeclaration:
		sym := checker.Checker_getSymbolOfDeclaration(tc, node)
		return sym != nil && len(sym.Declarations()) == 1 && sym.Declarations()[0] == node
	case ast.KindMethodDeclaration:
		name := node.Name()
		if name == nil || ast.IsComputedPropertyName(name) {
			return false
		}
		parent := node.Parent
		if parent == nil {
			return false
		}
		switch parent.Kind {
		case ast.KindObjectLiteralExpression:
			sym := checker.Checker_getSymbolOfDeclaration(tc, node)
			return sym != nil && len(sym.Declarations()) == 1 && sym.Declarations()[0] == node
		case ast.KindClassDeclaration, ast.KindClassExpression:
			if name.Kind != ast.KindPrivateIdentifier && computedCache.hasComputedMember(parent) {
				return false
			}
			sym := checker.Checker_getSymbolOfDeclaration(tc, node)
			return sym != nil && len(sym.Declarations()) == 1 && sym.Declarations()[0] == node
		}
	}
	return false
}

type compiledOptions struct {
	opts                   PromiseFunctionAsyncOptions
	allAllowedPromiseNames *utils.Set[string]
}

var defaultCompiledOptions = buildCompiledOptions(nil)

func buildCompiledOptions(options []any) compiledOptions {
	opts := parseOptions(options)
	names := utils.NewSetWithSizeHint[string](len(opts.AllowedPromiseNames) + 1)
	names.Add("Promise")
	for _, name := range opts.AllowedPromiseNames {
		names.Add(name)
	}
	return compiledOptions{
		opts:                   opts,
		allAllowedPromiseNames: names,
	}
}

func getOptions(ctx rule.RuleContext, options []any) compiledOptions {
	if len(options) == 0 {
		return defaultCompiledOptions
	}
	return rule.CachedByOptions(ctx, options, func() compiledOptions {
		return buildCompiledOptions(options)
	})
}

var PromiseFunctionAsyncRule = rule.CreateRule(rule.Rule{
	Name:             "promise-function-async",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		compiled := getOptions(ctx, options)
		opts := compiled.opts
		if !opts.CheckArrowFunctions && !opts.CheckFunctionDeclarations && !opts.CheckFunctionExpressions && !opts.CheckMethodDeclarations {
			return nil
		}
		return buildListeners(ctx, compiled)
	},
})

func buildListeners(ctx rule.RuleContext, compiled compiledOptions) rule.RuleListeners {
	opts := compiled.opts
	allAllowedPromiseNames := compiled.allAllowedPromiseNames

	var containsAllTypesByNameRec func(t *checker.Type, matchAnyInstead bool, root *checker.Type, states *map[*checker.Type]visitState) (bool, bool)
	containsAllTypesByNameRec = func(t *checker.Type, matchAnyInstead bool, root *checker.Type, states *map[*checker.Type]visitState) (bool, bool) {
		if utils.IsTypeFlagSet(t, checker.TypeFlagsAnyOrUnknown) {
			return false, false
		}

		if utils.IsTypeFlagSet(t, checker.TypeFlagsObject) && checker.Type_objectFlags(t)&checker.ObjectFlagsReference != 0 {
			t = t.Target()
		}

		symbol := checker.Type_symbol(t)
		if symbol != nil && allAllowedPromiseNames.Has(symbol.Name()) {
			return true, false
		}

		if *states != nil {
			switch (*states)[t] {
			case visitActive:
				return false, true
			case visitTrue:
				return true, false
			case visitFalse:
				return false, false
			}
		} else if root == t {
			return false, true
		}

		var children []*checker.Type
		var requireAll bool
		if utils.IsUnionType(t) || utils.IsIntersectionType(t) {
			children = t.Types()
			requireAll = matchAnyInstead
		} else {
			if checker.Type_objectFlags(t)&checker.ObjectFlagsClassOrInterface == 0 {
				return false, false
			}
			if !typeutil.SymbolMayHaveBaseTypes(symbol) {
				return false, false
			}
			children = checker.Checker_getBaseTypes(ctx.TypeChecker, t)
			if len(children) == 0 {
				return false, false
			}
			requireAll = !matchAnyInstead
		}

		if *states != nil {
			(*states)[t] = visitActive
		} else if root != nil {
			m := make(map[*checker.Type]visitState, 4)
			m[root] = visitActive
			m[t] = visitActive
			*states = m
		}

		nextRoot := root
		if nextRoot == nil {
			nextRoot = t
		}

		var matched, hitCycle bool
		if requireAll {
			matched = true
			for _, child := range children {
				ok, childCycle := containsAllTypesByNameRec(child, matchAnyInstead, nextRoot, states)
				if childCycle {
					hitCycle = true
				}
				if !ok {
					matched = false
					break
				}
			}
		} else {
			for _, child := range children {
				ok, childCycle := containsAllTypesByNameRec(child, matchAnyInstead, nextRoot, states)
				if ok {
					matched = true
					break
				}
				if childCycle {
					hitCycle = true
				}
			}
		}

		if *states != nil {
			switch {
			case matched:
				(*states)[t] = visitTrue
				return true, false
			case hitCycle:
				delete(*states, t)
				return false, true
			default:
				(*states)[t] = visitFalse
				return false, false
			}
		}

		if matched {
			return true, false
		}
		return false, hitCycle
	}

	containsAllTypesByName := func(t *checker.Type, matchAnyInstead bool) bool {
		var states map[*checker.Type]visitState
		matched, _ := containsAllTypesByNameRec(t, matchAnyInstead, nil, &states)
		return matched
	}

	listeners := make(rule.RuleListeners, 4)

	var computedCache classComputedMemberCache

	validateNode := func(node *ast.Node) {
		if utils.IncludesModifier(node, ast.KindAsyncKeyword) || node.Body() == nil {
			return
		}

		if canSkipNonPromiseReturnType(ctx.TypeChecker, node, &computedCache) {
			return
		}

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

			if everySignatureReturnsPromise {
				// require all potential return types to be promise/any/unknown
				everySignatureReturnsPromise = containsAllTypesByName(
					returnType,
					// If no return type is explicitly set, we check if any parts of the return type match a Promise (instead of requiring all to match).
					node.Type() != nil,
				)
				if !everySignatureReturnsPromise && opts.AllowAny {
					return
				}
			}
		}

		if !everySignatureReturnsPromise {
			return
		}

		ctx.ReportRangeWithDeferredFixes(utils.GetFunctionHeadLoc(ctx.SourceFile, node), buildMissingAsyncMessage(), func() []rule.RuleFix {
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
			return []rule.RuleFix{rule.RuleFixReplaceRange(insertion, text)}
		})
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
}
