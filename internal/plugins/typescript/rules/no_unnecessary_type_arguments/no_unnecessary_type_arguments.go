package no_unnecessary_type_arguments

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func buildUnnecessaryTypeParameterMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unnecessaryTypeParameter",
		Description: "This is the default value for this type parameter, so it can be omitted.",
	}
}

func isTypeContextDeclaration(decl *ast.Node) bool {
	return ast.IsTypeAliasDeclaration(decl) || ast.IsInterfaceDeclaration(decl)
}

func isInTypeContext(node *ast.Node) bool {
	return ast.IsTypeReferenceNode(node) || ast.IsInterfaceDeclaration(node.Parent) || ast.IsTypeReferenceNode(node.Parent) || (ast.IsHeritageClause(node.Parent) && node.Parent.AsHeritageClause().Token == ast.KindImplementsKeyword)
}

type symbolTypeParamsKey struct {
	symbol        *ast.Symbol
	inTypeContext bool
}

type typeParamsCacheKey struct{}

type noUnnecessaryTypeArgsCache struct {
	typeParams map[symbolTypeParamsKey][]*ast.Node
}

func (c *noUnnecessaryTypeArgsCache) set(key symbolTypeParamsKey, params []*ast.Node) {
	if c.typeParams == nil {
		c.typeParams = make(map[symbolTypeParamsKey][]*ast.Node, 16)
	} else if len(c.typeParams) >= rule.CheckerCacheMaxEntries {
		clear(c.typeParams)
	}
	c.typeParams[key] = params
}

var NoUnnecessaryTypeArgumentsRule = rule.CreateRule(rule.Rule{
	Name:             "no-unnecessary-type-arguments",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if ctx.SourceFile != nil && strings.IndexByte(ctx.SourceFile.Text(), '<') < 0 {
			return nil
		}
		return buildListeners(ctx)
	},
})

func buildListeners(ctx rule.RuleContext) rule.RuleListeners {
	typeParamsCache := rule.CachedByChecker(ctx, typeParamsCacheKey{}, func() *noUnnecessaryTypeArgsCache {
		return &noUnnecessaryTypeArgsCache{}
	})

	typeParametersFromDecl := func(symbol *ast.Symbol, decl *ast.Node) ([]*ast.Node, bool) {
		if ast.IsTypeAliasDeclaration(decl) || ast.IsInterfaceDeclaration(decl) || ast.IsClassLike(decl) {
			return decl.TypeParameters(), true
		}

		if ast.IsVariableDeclaration(decl) {
			t := checker.Checker_getTypeOfSymbol(ctx.TypeChecker, symbol)
			signatures := utils.GetConstructSignatures(ctx.TypeChecker, t)
			if len(signatures) == 0 {
				return nil, false
			}
			sigDecl := checker.Signature_declaration(signatures[0])
			if sigDecl != nil {
				return sigDecl.TypeParameters(), true
			}
		}

		return nil, false
	}

	getTypeParametersFromType := func(node *ast.Node, nodeName *ast.Node) []*ast.Node {
		symbol := ctx.TypeChecker.GetSymbolAtLocation(nodeName)
		if symbol == nil {
			return nil
		}

		if symbol.Flags()&ast.SymbolFlagsAlias != 0 {
			var found bool
			symbol, found = ctx.TypeChecker.ResolveAlias(symbol)
			if !found {
				return nil
			}
		}

		nodeInTypeContext := isInTypeContext(node)
		cacheKey := symbolTypeParamsKey{symbol: symbol, inTypeContext: nodeInTypeContext}
		if typeParamsCache.typeParams != nil {
			if cached, ok := typeParamsCache.typeParams[cacheKey]; ok {
				return cached
			}
		}

		var params []*ast.Node
		declarations := symbol.Declarations()
		if len(declarations) == 1 {
			params, _ = typeParametersFromDecl(symbol, declarations[0])
		} else if len(declarations) > 1 {
			// Two-pass linear scan preserves declaration order within the
			// preferred and fallback partitions without cloning or sorting.
			found := false
			for _, decl := range declarations {
				if isTypeContextDeclaration(decl) == nodeInTypeContext {
					if p, ok := typeParametersFromDecl(symbol, decl); ok {
						params = p
						found = true
						break
					}
				}
			}
			if !found {
				for _, decl := range declarations {
					if isTypeContextDeclaration(decl) != nodeInTypeContext {
						if p, ok := typeParametersFromDecl(symbol, decl); ok {
							params = p
							break
						}
					}
				}
			}
		}

		typeParamsCache.set(cacheKey, params)
		return params
	}

	getTypeParametersFromCall := func(node *ast.Node) []*ast.Node {
		signature := checker.Checker_getResolvedSignature(ctx.TypeChecker, node, nil, checker.CheckModeNormal)
		if signature != nil {
			if declaration := checker.Signature_declaration(signature); declaration != nil {
				return declaration.TypeParameters()
			}
		}
		if ast.IsNewExpression(node) {
			return getTypeParametersFromType(node, node.AsNewExpression().Expression)
		}
		return nil
	}

	getTypeForComparison := func(t *checker.Type) (*checker.Type, []*checker.Type) {
		if utils.IsTypeReference(t) {
			return t.Target(), checker.Checker_getTypeArguments(ctx.TypeChecker, t)
		}
		return t, nil
	}

	checkArgsAndParameters := func(arguments *ast.NodeList, parameters []*ast.Node) {
		if arguments == nil || parameters == nil || len(arguments.Nodes) == 0 || len(parameters) == 0 {
			return
		}

		// Just check the last one. Must specify previous type parameters if the last one is specified.
		i := len(arguments.Nodes) - 1
		// More type arguments than parameters is a type error in the source;
		// upstream's `param?.default` short-circuits to undefined there, so bail
		// out instead of indexing past the parameter list.
		if i >= len(parameters) {
			return
		}
		arg := arguments.Nodes[i]
		if utils.IsJSDocSyntaxNode(arg) {
			return
		}
		param := parameters[i]

		defaultType := param.AsTypeParameterDeclaration().DefaultType
		if defaultType == nil {
			return
		}

		paramType := ctx.TypeChecker.GetTypeAtLocation(defaultType)
		argType := ctx.TypeChecker.GetTypeAtLocation(arg)

		// Identical types are unnecessary. Otherwise compare the resolved
		// type-reference target and its type arguments (matching upstream's
		// getTypeForComparison): differing target, arity, or any argument
		// means the explicit type argument is not the default.
		if paramType != argType {
			paramTarget, paramTypeArguments := getTypeForComparison(paramType)
			argTarget, argTypeArguments := getTypeForComparison(argType)
			if paramTarget != argTarget || len(paramTypeArguments) != len(argTypeArguments) {
				return
			}
			for idx := range paramTypeArguments {
				if paramTypeArguments[idx] != argTypeArguments[idx] {
					return
				}
			}
		}

		ctx.ReportNodeWithDeferredFixes(arg, buildUnnecessaryTypeParameterMessage(), func() []rule.RuleFix {
			var removeRange core.TextRange
			if i == 0 {
				removeRange = scanner.GetRangeOfTokenAtPosition(ctx.SourceFile, arguments.End()).WithPos(arguments.Pos() - 1)
			} else {
				removeRange = arg.Loc.WithPos(arguments.Nodes[i-1].End())
			}
			return []rule.RuleFix{rule.RuleFixRemoveRange(removeRange)}
		})

	}

	checkWithType := func(node *ast.Node, nodeName *ast.Node, typeArgs *ast.NodeList) {
		if typeArgs == nil || len(typeArgs.Nodes) == 0 || utils.IsJSDocSyntaxNode(typeArgs.Nodes[len(typeArgs.Nodes)-1]) {
			return
		}
		checkArgsAndParameters(typeArgs, getTypeParametersFromType(node, nodeName))
	}

	checkWithCall := func(node *ast.Node, typeArgs *ast.NodeList) {
		if typeArgs == nil || len(typeArgs.Nodes) == 0 || utils.IsJSDocSyntaxNode(typeArgs.Nodes[len(typeArgs.Nodes)-1]) {
			return
		}
		checkArgsAndParameters(typeArgs, getTypeParametersFromCall(node))
	}

	return rule.RuleListeners{
		ast.KindExpressionWithTypeArguments: func(node *ast.Node) {
			// TypeScript instantiation expressions (e.g. `const Bar = Foo<number>;`)
			// also parse as KindExpressionWithTypeArguments in tsgo, whereas upstream
			// skips TSInstantiationExpression and only checks heritage clauses.
			if !ast.IsHeritageClause(node.Parent) {
				return
			}
			expr := node.AsExpressionWithTypeArguments()
			checkWithType(node, expr.Expression, expr.TypeArguments)
		},
		ast.KindTypeReference: func(node *ast.Node) {
			expr := node.AsTypeReferenceNode()
			checkWithType(node, expr.TypeName, expr.TypeArguments)
		},

		ast.KindCallExpression: func(node *ast.Node) {
			expr := node.AsCallExpression()
			checkWithCall(node, expr.TypeArguments)
		},
		ast.KindNewExpression: func(node *ast.Node) {
			expr := node.AsNewExpression()
			checkWithCall(node, expr.TypeArguments)
		},
		ast.KindTaggedTemplateExpression: func(node *ast.Node) {
			expr := node.AsTaggedTemplateExpression()
			checkWithCall(node, expr.TypeArguments)
		},
		ast.KindJsxOpeningElement: func(node *ast.Node) {
			expr := node.AsJsxOpeningElement()
			checkWithCall(node, expr.TypeArguments)
		},
		ast.KindJsxSelfClosingElement: func(node *ast.Node) {
			expr := node.AsJsxSelfClosingElement()
			checkWithCall(node, expr.TypeArguments)
		},
	}
}
