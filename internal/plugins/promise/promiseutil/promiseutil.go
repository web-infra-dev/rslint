package promiseutil

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/sourceindex"
)

const skipTransparent = ast.OEKParentheses

// UnwrapParensPreservingChain peels ParenthesizedExpression wrappers unless
// doing so would cross a parenthesized optional chain (e.g. `(p?.then(ok))`),
// which ESTree exposes as a ChainExpression rather than the inner
// CallExpression or MemberExpression.
func UnwrapParensPreservingChain(node *ast.Node) *ast.Node {
	if node == nil {
		return nil
	}
	hadParens := false
	for node != nil && node.Kind == ast.KindParenthesizedExpression {
		hadParens = true
		node = node.AsParenthesizedExpression().Expression
	}
	if node != nil && hadParens && ast.IsOptionalChain(node) {
		return nil
	}
	return node
}

// IsMemberCall reports whether node is a call expression whose callee is a
// non-computed dotted member with the given name, mirroring the simple
// MemberExpression checks in eslint-plugin-promise.
func IsMemberCall(node *ast.Node, memberName string) bool {
	if node == nil || !ast.IsCallExpression(node) {
		return false
	}
	callee := UnwrapParensPreservingChain(node.AsCallExpression().Expression)
	if callee == nil || !ast.IsPropertyAccessExpression(callee) {
		return false
	}
	name := callee.AsPropertyAccessExpression().Name()
	return name != nil && ast.IsIdentifier(name) && name.AsIdentifier().Text == memberName
}

// MemberPropertyName returns the ESTree `member.property.name` for a
// PropertyAccessExpression or ElementAccessExpression:
//   - Identifier property (dotted `a.then` or identifier-computed `a[then]`): its text.
//   - PrivateIdentifier property (dotted `a.#catch`): its name without the leading `#`,
//     matching ESTree PrivateIdentifier.name.
//   - Otherwise (string-literal `a["then"]`, complex computed expression, etc.): "".
func MemberPropertyName(node *ast.Node) string {
	if node == nil {
		return ""
	}
	switch node.Kind {
	case ast.KindPropertyAccessExpression:
		name := node.AsPropertyAccessExpression().Name()
		if name == nil {
			return ""
		}
		switch name.Kind {
		case ast.KindIdentifier:
			return name.AsIdentifier().Text
		case ast.KindPrivateIdentifier:
			return strings.TrimPrefix(name.AsPrivateIdentifier().Text, "#")
		}
	case ast.KindElementAccessExpression:
		arg := UnwrapParensPreservingChain(node.AsElementAccessExpression().ArgumentExpression)
		if arg != nil && ast.IsIdentifier(arg) {
			return arg.AsIdentifier().Text
		}
	}
	return ""
}

// memberAccessParts returns the receiver object and property node for a
// PropertyAccessExpression or ElementAccessExpression, mirroring ESTree's
// unified MemberExpression (both dotted and bracket access).
func memberAccessParts(node *ast.Node) (object *ast.Node, property *ast.Node, ok bool) {
	if node == nil {
		return nil, nil, false
	}
	switch node.Kind {
	case ast.KindPropertyAccessExpression:
		prop := node.AsPropertyAccessExpression()
		return prop.Expression, prop.Name(), true
	case ast.KindElementAccessExpression:
		elem := node.AsElementAccessExpression()
		return elem.Expression, ast.SkipOuterExpressions(elem.ArgumentExpression, skipTransparent), true
	default:
		return nil, nil, false
	}
}

// IsPromiseLikeCall mirrors eslint-plugin-promise's lib/is-promise helper.
// It recognizes .then/.catch/.finally chains, chained calls on a promise
// (including computed element-access and private-member calls), and Promise
// static calls, except Promise.withResolvers, which upstream intentionally excludes.
func IsPromiseLikeCall(node *ast.Node) bool {
	if node == nil || !ast.IsCallExpression(node) {
		return false
	}
	callee := UnwrapParensPreservingChain(node.AsCallExpression().Expression)
	rawObj, _, ok := memberAccessParts(callee)
	if !ok {
		return false
	}
	name := MemberPropertyName(callee)
	if name == "then" || name == "catch" || name == "finally" {
		return true
	}
	object := UnwrapParensPreservingChain(rawObj)
	if IsPromiseLikeCall(object) {
		return true
	}
	return object != nil && ast.IsIdentifier(object) && object.AsIdentifier().Text == "Promise" && IsPromiseStatic(name)
}

type fileSignalsKey struct{}

const (
	sigThen uint8 = 1 << iota
	sigCatch
	sigFinally
	sigPromise
	sigPromiseStatic
	sigWithResolvers
)

var promiseStaticNames = [...]string{"all", "allSettled", "any", "race", "reject", "resolve"}

type fileSignals struct {
	idx      *sourceindex.SourceTextIndex
	computed uint8
	present  uint8
}

func signalsForFile(ctx rule.RuleContext) *fileSignals {
	return rule.CachedByFile(ctx, fileSignalsKey{}, func() *fileSignals {
		return &fileSignals{}
	})
}

func (s *fileSignals) index(ctx rule.RuleContext) *sourceindex.SourceTextIndex {
	if s.idx == nil {
		s.idx = sourceindex.For(ctx)
	}
	return s.idx
}

func (s *fileSignals) hasIdent(ctx rule.RuleContext, bit uint8, name string) bool {
	if s.computed&bit == 0 {
		if s.index(ctx).MayHaveIdentifier(name) {
			s.present |= bit
		}
		s.computed |= bit
	}
	return s.present&bit != 0
}

func (s *fileSignals) hasPromiseStatic(ctx rule.RuleContext) bool {
	if s.computed&sigPromiseStatic == 0 {
		if s.index(ctx).MayHaveAnyIdentifier(promiseStaticNames[:]...) {
			s.present |= sigPromiseStatic
		}
		s.computed |= sigPromiseStatic
	}
	return s.present&sigPromiseStatic != 0
}

// MayHaveThen is a per-file memoized, sound pre-filter for Identifier("then").
func MayHaveThen(ctx rule.RuleContext) bool {
	return signalsForFile(ctx).hasIdent(ctx, sigThen, "then")
}

// MayHaveFinally is a per-file memoized, sound pre-filter for Identifier("finally").
func MayHaveFinally(ctx rule.RuleContext) bool {
	return signalsForFile(ctx).hasIdent(ctx, sigFinally, "finally")
}

// MayHavePromise is a per-file memoized, sound pre-filter for Identifier("Promise").
func MayHavePromise(ctx rule.RuleContext) bool {
	return signalsForFile(ctx).hasIdent(ctx, sigPromise, "Promise")
}

// MayHaveThenOrCatch is a per-file memoized, sound pre-filter for
// Identifier("then") or Identifier("catch").
func MayHaveThenOrCatch(ctx rule.RuleContext) bool {
	s := signalsForFile(ctx)
	return s.hasIdent(ctx, sigThen, "then") ||
		s.hasIdent(ctx, sigCatch, "catch")
}

// MayHaveThenCatchOrFinally is a per-file memoized, sound pre-filter for
// Identifier("then"), Identifier("catch"), or Identifier("finally").
func MayHaveThenCatchOrFinally(ctx rule.RuleContext) bool {
	s := signalsForFile(ctx)
	return s.hasIdent(ctx, sigThen, "then") ||
		s.hasIdent(ctx, sigCatch, "catch") ||
		s.hasIdent(ctx, sigFinally, "finally")
}

// MayHavePromiseLikeCall is a per-file memoized, sound pre-filter for whether
// ctx.SourceFile can contain any call satisfying IsPromiseLikeCall.
func MayHavePromiseLikeCall(ctx rule.RuleContext) bool {
	s := signalsForFile(ctx)
	if s.hasIdent(ctx, sigThen, "then") ||
		s.hasIdent(ctx, sigCatch, "catch") ||
		s.hasIdent(ctx, sigFinally, "finally") {
		return true
	}
	return s.hasIdent(ctx, sigPromise, "Promise") && s.hasPromiseStatic(ctx)
}

// MayHavePromiseStaticOrWithResolvers is a per-file memoized, sound pre-filter
// for Promise static methods including Promise.withResolvers.
func MayHavePromiseStaticOrWithResolvers(ctx rule.RuleContext) bool {
	s := signalsForFile(ctx)
	return s.hasPromiseStatic(ctx) || s.hasIdent(ctx, sigWithResolvers, "withResolvers")
}

func IsPromiseStatic(name string) bool {
	switch name {
	case "all", "allSettled", "any", "race", "reject", "resolve":
		return true
	default:
		return false
	}
}

// IsMemberCallWithObjectName mirrors eslint-plugin-promise's lib/is-member-call-with-object-name.
// It reports whether node is a call expression whose callee's root object is an identifier
// named objectName, following both dotted and computed member chains recursively.
func IsMemberCallWithObjectName(objectName string, node *ast.Node) bool {
	if node == nil || !ast.IsCallExpression(node) {
		return false
	}
	callee := UnwrapParensPreservingChain(node.AsCallExpression().Expression)
	rawObj, _, ok := memberAccessParts(callee)
	if !ok {
		return false
	}
	obj := UnwrapParensPreservingChain(rawObj)
	if obj == nil {
		return false
	}
	if ast.IsIdentifier(obj) && obj.AsIdentifier().Text == objectName {
		return true
	}
	return IsMemberCallWithObjectName(objectName, obj)
}
