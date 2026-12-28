package es_syntax

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// nonMatchingPrimitiveFlags covers intrinsic/primitive flags whose TypeToString
// result never matches any built-in prototype class name in features.go. Enum
// flags are checked separately so enum types retain their existing fallback.
const nonMatchingPrimitiveFlags = checker.TypeFlagsNumber |
	checker.TypeFlagsNumberLiteral |
	checker.TypeFlagsBoolean |
	checker.TypeFlagsBooleanLiteral |
	checker.TypeFlagsBigInt |
	checker.TypeFlagsBigIntLiteral |
	checker.TypeFlagsESSymbol |
	checker.TypeFlagsUniqueESSymbol |
	checker.TypeFlagsVoid |
	checker.TypeFlagsUndefined |
	checker.TypeFlagsNull |
	checker.TypeFlagsNever |
	checker.TypeFlagsNonPrimitive

// Like es-x, obvious receivers take precedence over optional project types.
// Source-only lint continues to use the small syntax-based inference above.
func (c *syntaxChecker) matchesPrototype(member, object *ast.Node, inferred, class string, aggressive bool) bool {
	object = utils.ESTreeRuntimeExpression(object)
	switch object.Kind {
	case ast.KindArrayLiteralExpression, ast.KindRegularExpressionLiteral, ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral, ast.KindTemplateExpression, ast.KindFunctionExpression, ast.KindArrowFunction:
		return inferred == class
	}
	if c.ctx.TypeChecker == nil {
		return inferred == class || inferred == "" && aggressive
	}
	if symbol := c.ctx.TypeChecker.GetSymbolAtLocation(propertyKey(member)); symbol != nil {
		for _, declaration := range symbol.Declarations() {
			if declaration.Parent != nil && c.typeMatches(c.ctx.TypeChecker.GetTypeAtLocation(declaration.Parent), class, aggressive, nil) {
				return true
			}
		}
	}
	return c.typeMatches(c.ctx.TypeChecker.GetTypeAtLocation(object), class, aggressive, nil)
}

func (c *syntaxChecker) typeMatches(t *checker.Type, class string, aggressive bool, seen map[*checker.Type]bool) bool {
	// es-x accepts any matching union/intersection arm and named interfaces.
	// IsBuiltinSymbolLike instead requires every union arm and a library symbol.
	if t == nil || (seen != nil && seen[t]) {
		return false
	}
	typeFlags := checker.Type_flags(t)
	if typeFlags&(checker.TypeFlagsAny|checker.TypeFlagsUnknown) != 0 {
		return aggressive
	}
	if typeFlags&checker.TypeFlagsStringLike != 0 {
		return class == "String"
	}
	if typeFlags&nonMatchingPrimitiveFlags != 0 && typeFlags&checker.TypeFlagsEnumLike == 0 {
		return false
	}
	symbol := checker.Type_symbol(t)
	if symbol != nil && symbol.Flags()&(ast.SymbolFlagsFunction|ast.SymbolFlagsMethod) != 0 || len(utils.GetCallSignatures(c.ctx.TypeChecker, t)) > 0 {
		return class == "Function"
	}
	isObject := typeFlags&checker.TypeFlagsObject != 0
	flags := checker.Type_objectFlags(t)
	if isObject && flags&checker.ObjectFlagsAnonymous != 0 {
		return false
	}
	if isObject && flags&(checker.ObjectFlagsArrayLiteral|checker.ObjectFlagsEvolvingArray|checker.ObjectFlagsTuple) != 0 {
		return class == "Array"
	}
	if utils.IsTypeReference(t) && t.Target() != t {
		if seen == nil {
			seen = make(map[*checker.Type]bool, 4)
		}
		seen[t] = true
		return c.typeMatches(t.Target(), class, aggressive, seen)
	}
	if constraint, parameter := utils.GetConstraintInfo(c.ctx.TypeChecker, t); parameter {
		if constraint == nil || constraint == t {
			return false
		}
		if seen == nil {
			seen = make(map[*checker.Type]bool, 4)
		}
		seen[t] = true
		return c.typeMatches(constraint, class, aggressive, seen)
	}
	if typeFlags&checker.TypeFlagsUnionOrIntersection != 0 {
		if seen == nil {
			seen = make(map[*checker.Type]bool, 4)
		}
		seen[t] = true
		for _, part := range t.Types() {
			if c.typeMatches(part, class, aggressive, seen) {
				return true
			}
		}
		return false
	}
	if isObject && flags&checker.ObjectFlagsClassOrInterface != 0 && symbol != nil {
		if strings.Contains(class, ".") {
			return c.ctx.TypeChecker.GetFullyQualifiedName(symbol) == class
		}
		return symbol.Name() == class || symbol.Name() == "Readonly"+class || class == "Function" && symbol.Name() == "CallableFunction"
	}
	return c.ctx.TypeChecker.TypeToString(t) == class
}
