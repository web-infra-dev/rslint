// Ported from eslint-plugin-unicorn v81.0.2, rules/utils/is-url.js. See LICENSE.
package no_invalid_url_protocol_comparison

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

func urlImport(module, name string) unicornutil.TypeClass {
	if (module == "node:url" || module == "url") && name == "URL" {
		return unicornutil.TypeTarget
	}
	return unicornutil.TypeUnknown
}

var urlOptions = unicornutil.TypeClassifierOptions{
	TargetTypeNames:    utils.NewSetFromItems("URL"),
	ClassifyTypeImport: urlImport,
	IsTargetTypeAnnotation: func(node *ast.Node) bool {
		if node.Kind != ast.KindImportType {
			return false
		}
		ref := node.AsImportTypeNode()
		return !ref.IsTypeOf && ref.Qualifier != nil && ast.IsIdentifier(ref.Qualifier) && ast.IsLiteralTypeNode(ref.Argument) &&
			urlImport(utils.GetStaticStringValue(ref.Argument.AsLiteralTypeNode().Literal), ref.Qualifier.Text()) == unicornutil.TypeTarget
	},
}

func declaration(ctx rule.RuleContext, id *ast.Node) *ast.Node {
	if ctx.Refs == nil || !ast.IsIdentifier(id) {
		return nil
	}
	sym := ctx.Refs.ResolveInFile(id)
	if sym == nil || len(sym.Declarations()) != 1 {
		return nil
	}
	return sym.Declarations()[0]
}

func urlConstructor(ctx rule.RuleContext, expr *ast.Node) bool {
	id := utils.ESTreeRuntimeExpression(expr)
	if !ast.IsIdentifier(id) {
		return false
	}
	if id.Text() == "URL" && unicornutil.IsGlobalReference(ctx, id) {
		return true
	}
	decl := declaration(ctx, id)
	if decl == nil || !ast.IsImportSpecifier(decl) || ast.IsTypeOnlyImportDeclaration(decl) {
		return false
	}
	name := decl.PropertyName()
	if name == nil {
		name = decl.Name()
	}
	imp := ast.FindAncestorKind(decl, ast.KindImportDeclaration)
	return ast.IsIdentifier(name) && imp != nil && urlImport(utils.GetStaticStringValue(imp.ModuleSpecifier()), name.Text()) == unicornutil.TypeTarget
}

// A generic parameter constrained to URL may be instantiated with a subclass.
func annotationType(ctx rule.RuleContext, annotation *ast.Node) unicornutil.TypeClass {
	if annotation.Kind == ast.KindTypeReference && ctx.Refs != nil {
		id := annotation.AsTypeReferenceNode().TypeName
		if ast.IsIdentifier(id) {
			sym := ctx.Refs.ResolveInFileWithMeaning(id, ast.SymbolFlagsType)
			if sym != nil && sym.Flags()&ast.SymbolFlagsTypeParameter != 0 {
				return unicornutil.TypeNonTarget
			}
		}
	}
	return unicornutil.ClassifyTypeAnnotation(ctx, annotation, urlOptions)
}

func isURL(ctx rule.RuleContext, node *ast.Node) bool {
	return urlValues{}.check(ctx, node)
}

// Cache const initializers so a chain of conditionals sharing the same aliases
// does not repeatedly walk both branches of every preceding declaration.
type urlValues map[*ast.Node]bool

func (values urlValues) check(ctx rule.RuleContext, node *ast.Node) bool {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil {
		return false
	}
	var annotation *ast.Node
	switch node.Kind {
	case ast.KindNewExpression:
		return urlConstructor(ctx, node.Expression())
	case ast.KindNonNullExpression, ast.KindSatisfiesExpression:
		return values.check(ctx, node.Expression())
	case ast.KindAsExpression, ast.KindTypeAssertionExpression:
		kind := annotationType(ctx, node.Type())
		if kind == unicornutil.TypeUnknown {
			return values.check(ctx, node.Expression())
		}
		return kind == unicornutil.TypeTarget
	case ast.KindConditionalExpression:
		expr := node.AsConditionalExpression()
		return values.check(ctx, expr.WhenTrue) && values.check(ctx, expr.WhenFalse)
	case ast.KindBinaryExpression:
		if b := node.AsBinaryExpression(); b.OperatorToken.Kind == ast.KindCommaToken {
			return values.check(ctx, b.Right)
		}
	case ast.KindIdentifier:
		decl := declaration(ctx, node)
		if decl == nil || decl.Pos() >= node.Pos() {
			return false
		}
		if ast.IsVariableDeclaration(decl) || decl.Kind == ast.KindParameter {
			annotation = decl.Type()
			if ast.IsVariableDeclaration(decl) && ast.IsIdentifier(decl.Name()) {
				if !ast.IsVarConst(decl) && annotation == nil {
					return false
				}
				if init := decl.AsVariableDeclaration().Initializer; init != nil && ast.IsVarConst(decl) && init.End() <= node.Pos() {
					if _, seen := values[init]; !seen {
						values[init] = values.check(ctx, init)
					}
					if values[init] {
						return true
					}
				}
			}
		}
	case ast.KindCallExpression:
		if decl := declaration(ctx, utils.ESTreeRuntimeExpression(node.Expression())); decl != nil && ast.IsFunctionDeclaration(decl) {
			annotation = decl.Type()
		}
	}
	if annotation != nil {
		// A local URL alias may shadow the DOM type even in a global script.
		if kind := annotationType(ctx, annotation); kind != unicornutil.TypeUnknown {
			return kind == unicornutil.TypeTarget
		}
	}
	// The checker can establish a URL after flow narrowing or destructuring.
	if ctx.TypeChecker == nil {
		return false
	}
	t := ctx.TypeChecker.GetTypeAtLocation(node)
	if t == nil || utils.IsTypeParameter(t) {
		return false
	}
	return unicornutil.ClassifyType(ctx, t, unicornutil.TypeClassifierOptions{
		IsTargetType: func(t *checker.Type) bool {
			sym := checker.Type_symbol(t)
			return sym != nil && sym.Name() == "URL" && typeutil.IsSymbolFromDefaultLibrary(program.FromContext(&ctx), sym)
		},
	}) == unicornutil.TypeTarget
}
