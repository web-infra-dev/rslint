// Package valid_expect_with_promise shares the options, diagnostics, and
// strict thenable check of valid-expect-with-promise. Adapters retain
// ownership of expect-chain parsing and of what counts as a Promise subject.
package valid_expect_with_promise

import (
	_ "embed"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed valid_expect_with_promise.schema.json
var schemaJSON []byte

var Schema = rule.NewSchema(schemaJSON)

type Options struct {
	CheckThenables bool
}

func ParseOptions(options []any) Options {
	var opts Options
	if len(options) > 0 {
		if option, ok := options[0].(map[string]any); ok {
			opts.CheckThenables, _ = option["checkThenables"].(bool)
		}
	}
	return opts
}

var PoorlyExpectedPromiseMessage = rule.RuleMessage{
	Id:          "poorlyExpectedPromise",
	Description: "Subject is a promise so resolve or reject should be used",
}

func UnneededRejectResolveMessage(modifier string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unneededRejectResolve",
		Description: "Subject is not a promise so " + modifier + " is not needed",
		Data:        map[string]string{"modifier": modifier},
	}
}

// IsNonPromiseLiteral reports whether node is a syntactic primitive literal
// whose TypeScript type can never satisfy IsBuiltinSymbolLike("Promise"),
// IsPromiseLike, or (when checkThenables is true) IsStrictThenable.
//
// Only parentheses are unwrapped: TypeScript assertions (`as`, `<T>`, `!`,
// `satisfies`) can change the expression's type and are never unwrapped.
func IsNonPromiseLiteral(node *ast.Node, checkThenables bool) bool {
	node = ast.SkipParentheses(node)
	if node == nil {
		return false
	}
	if node.Kind == ast.KindNullKeyword || node.Kind == ast.KindVoidExpression {
		return true
	}
	if checkThenables {
		// Primitive wrapper interfaces (Number, String, Boolean, BigInt) can
		// be augmented with a `then` method in ambient declarations, so only
		// `null` and `void ...` are guaranteed non-thenable without consulting
		// the checker.
		return false
	}
	switch node.Kind {
	case ast.KindNumericLiteral,
		ast.KindBigIntLiteral,
		ast.KindStringLiteral,
		ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateExpression,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindTypeOfExpression:
		return true
	case ast.KindPrefixUnaryExpression:
		switch node.AsPrefixUnaryExpression().Operator {
		case ast.KindExclamationToken, ast.KindPlusToken, ast.KindMinusToken, ast.KindTildeToken:
			return true
		}
	}
	return false
}

func markVisitedType(t, prev *checker.Type, visited map[*checker.Type]struct{}) map[*checker.Type]struct{} {
	if visited != nil {
		visited[t] = struct{}{}
		return visited
	}
	if prev == nil {
		return nil
	}
	v := make(map[*checker.Type]struct{}, 4)
	v[prev] = struct{}{}
	v[t] = struct{}{}
	return v
}

// IsStrictThenable reports whether typ has a `then` method accepting both a
// fulfillment and a rejection callback. A single-callback chainable is
// deliberately excluded, unlike utils.IsThenableType.
func IsStrictThenable(typeChecker *checker.Checker, node *ast.Node, typ *checker.Type) bool {
	return isStrictThenableVisited(typeChecker, node, typ, nil, nil)
}

func isStrictThenableVisited(typeChecker *checker.Checker, node *ast.Node, typ, prev *checker.Type, visited map[*checker.Type]struct{}) bool {
	if typ == nil || typ == prev {
		return false
	}
	if visited != nil {
		if _, seen := visited[typ]; seen {
			return false
		}
	}
	if utils.IsIntersectionType(typ) {
		nextVisited := markVisitedType(typ, prev, visited)
		if visited != nil {
			defer delete(visited, typ)
		}
		for _, part := range typ.Types() {
			if isStrictThenableVisited(typeChecker, node, part, typ, nextVisited) {
				return true
			}
		}
		return false
	}
	if utils.IsUnionType(typ) {
		nextVisited := markVisitedType(typ, prev, visited)
		if visited != nil {
			defer delete(visited, typ)
		}
		for _, part := range typ.Types() {
			if !isStrictThenableVisited(typeChecker, node, part, typ, nextVisited) {
				return false
			}
		}
		return true
	}
	if utils.IsTypeParameter(typ) {
		constraint := checker.Checker_getBaseConstraintOfType(typeChecker, typ)
		if constraint == nil {
			return false
		}
		nextVisited := markVisitedType(typ, prev, visited)
		if visited != nil {
			defer delete(visited, typ)
		}
		return isStrictThenableVisited(typeChecker, node, constraint, typ, nextVisited)
	}
	then := checker.Checker_getPropertyOfType(typeChecker, typ, "then")
	if then == nil {
		return false
	}
	for _, part := range utils.UnionTypeParts(typeChecker.GetTypeOfSymbolAtLocation(then, node)) {
		for _, signature := range checker.Checker_getSignaturesOfType(typeChecker, part, checker.SignatureKindCall) {
			parameters := checker.Signature_parameters(signature)
			if len(parameters) >= 2 && isFunctionParameter(typeChecker, node, parameters[0]) && isFunctionParameter(typeChecker, node, parameters[1]) {
				return true
			}
		}
	}
	return false
}

func isFunctionParameter(typeChecker *checker.Checker, node *ast.Node, parameter *ast.Symbol) bool {
	typ := checker.Checker_getApparentType(typeChecker, typeChecker.GetTypeOfSymbolAtLocation(parameter, node))
	return slices.ContainsFunc(utils.UnionTypeParts(typ), func(part *checker.Type) bool {
		return len(checker.Checker_getSignaturesOfType(typeChecker, part, checker.SignatureKindCall)) > 0
	})
}
