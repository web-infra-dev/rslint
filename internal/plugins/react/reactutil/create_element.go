package reactutil

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	scopeAnalysis "github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

// IsCreateElementCall reports whether the callee is `<pragma>.createElement`
// or a bare `createElement` resolved to a pragma-destructured binding
// (`import { createElement } from 'react'`, `const { createElement } = React`,
// `const createElement = React.createElement`, or
// `const { createElement } = require('react')`).
//
// Pass an empty pragma to default to "React"; pass GetReactPragmaFromContext(ctx)
// to honor both file-level `@jsx` comment pragmas and `settings.react.pragma`.
//
// Parentheses are transparently skipped on both the callee and the pragma
// identifier (e.g. `(React).createElement` / `(React.createElement)(...)`),
// matching ESLint's paren flattening. TS expression wrappers
// (`as` / `satisfies` / `<T>x` / `x!`) are NOT skipped, so
// `(React as any).createElement` is NOT recognized — mirroring upstream, where
// `node.callee.object.name` is undefined on a wrapped receiver.
// Optional-chain pragma access (`React?.createElement(...)`, and the optional
// call `React.createElement?.(...)`) IS recognized, matching upstream: espree
// exposes `node.callee` as a `MemberExpression` (optional flag set). The one
// exception is a *parenthesized* optional chain — `(React?.createElement)(...)`
// — where the parens freeze the chain into a `ChainExpression` callee that
// upstream does not match; this variant rejects it too.
//
// This non-checker variant resolves bare `createElement(...)` bindings via
// `scopes` (`IsDestructuredFromPragmaImport` with `tc == nil`). Use
// `IsCreateElementCallWithChecker` when a TypeChecker is available, or
// `NewCreateElementCallMatcher` for cached eslint-plugin-react variable lookup.
func IsCreateElementCall(callee *ast.Node, pragma string, scopes scopeAnalysis.Provider) bool {
	return isPragmaFactoryCallCore(callee, pragma, nil, scopes, nil, createElementOnly)
}

// IsCreateElementCallWithChecker is the TypeChecker-backed variant of
// [IsCreateElementCall]. When `tc` is non-nil, bare `createElement(arg)`
// bindings are resolved through the TypeChecker instead of `scopes`.
func IsCreateElementCallWithChecker(
	callee *ast.Node,
	pragma string,
	tc *checker.Checker,
	scopes scopeAnalysis.Provider,
) bool {
	return isPragmaFactoryCallCore(callee, pragma, tc, scopes, nil, createElementOnly)
}

// NewCreateElementCallMatcher returns a per-file matcher with the definition
// lookup used by eslint-plugin-react. Bindings are resolved lazily and cached,
// independently of whether this file has a TypeChecker.
func NewCreateElementCallMatcher(ctx rule.RuleContext, scopes scopeAnalysis.Provider) func(*ast.Node) bool {
	pragma := GetReactPragmaFromContext(ctx)
	isImported := newPragmaImportMatcher(ctx, scopes, pragma, "createElement")
	return func(callee *ast.Node) bool {
		return isPragmaFactoryCallCore(callee, pragma, nil, scopes, isImported, createElementOnly)
	}
}

// IsCreateOrCloneElementCall reports whether the callee resolves to
// `<pragma>.createElement` / `<pragma>.cloneElement` (configured pragma)
// or — when `tc` is non-nil — a bare `createElement` / `cloneElement`
// identifier imported / destructured from the pragma module. Mirrors
// upstream `eslint-plugin-react`'s `isCreateCloneElement` predicate used
// by `no-array-index-key`, INCLUDING upstream's acceptance of optional
// chains (`React?.cloneElement(...)`) — upstream listens on
// `'CallExpression, OptionalCallExpression'` and gates on
// `node.type === 'MemberExpression' || node.type === 'OptionalMemberExpression'`.
//
// Parens are skipped on the pragma sub-expression so `(React).cloneElement`
// is recognized (ESTree flattens parens). TS-only expression wrappers
// (`as` / `satisfies` / `<T>x` / `x!`) on the pragma identifier are NOT
// skipped — that would over-match relative to ESLint's JS-only AST and
// is a divergence we deliberately avoid.
func IsCreateOrCloneElementCall(
	callee *ast.Node,
	pragma string,
	tc *checker.Checker,
	scopes scopeAnalysis.Provider,
) bool {
	return isPragmaFactoryCallCore(callee, pragma, tc, scopes, nil, createOrCloneElement)
}

type pragmaFactoryNames int

const (
	createElementOnly pragmaFactoryNames = iota
	createOrCloneElement
)

func (k pragmaFactoryNames) matches(name string) bool {
	switch k {
	case createElementOnly:
		return name == "createElement"
	case createOrCloneElement:
		return name == "createElement" || name == "cloneElement"
	}
	return false
}

func isPragmaFactoryCallCore(
	callee *ast.Node,
	pragma string,
	tc *checker.Checker,
	scopes scopeAnalysis.Provider,
	isImported func(*ast.Node) bool,
	names pragmaFactoryNames,
) bool {
	if callee == nil {
		return false
	}
	if pragma == "" {
		pragma = DefaultReactPragma
	}
	callee = utils.ESTreeCallCallee(callee)
	if callee == nil {
		return false
	}

	// Bare callee: `createElement(arg)` / `cloneElement(arg)` — recognized
	// only when destructured from the pragma module. Mirrors upstream's
	// second branch of `isCreateElement` / `isCreateCloneElement`.
	if callee.Kind == ast.KindIdentifier {
		if !names.matches(callee.AsIdentifier().Text) {
			return false
		}
		if isImported != nil {
			return isImported(callee)
		}
		return IsDestructuredFromPragmaImport(callee, pragma, tc, scopes)
	}

	// Member-access callee: `<pragma>.<name>(arg)` or
	// `<pragma>[name](arg)`. Optional-chain access
	// (`React?.createElement(...)`) is accepted — upstream's `isCreateElement`
	// / `isCreateCloneElement` see `node.callee` as a (possibly optional)
	// MemberExpression and match it just the same. For computed access,
	// upstream reads `node.callee.property.name`, so an identifier argument is
	// also a match while a string literal argument is not.
	var nameNode, pragmaExpr *ast.Node
	switch callee.Kind {
	case ast.KindPropertyAccessExpression:
		prop := callee.AsPropertyAccessExpression()
		nameNode = prop.Name()
		// JSDoc casts and parentheses are absent from ESTree, while an authored
		// TypeScript wrapper on the receiver remains visible and does not match.
		pragmaExpr = utils.ESTreeRuntimeExpression(prop.Expression)
	case ast.KindElementAccessExpression:
		access := callee.AsElementAccessExpression()
		// ESTree's MemberExpression property has a `name` only when the
		// computed property is an Identifier. String literals such as
		// React["createElement"] therefore remain unmatched.
		nameNode = utils.ESTreeRuntimeExpression(access.ArgumentExpression)
		pragmaExpr = utils.ESTreeRuntimeExpression(access.Expression)
	default:
		return false
	}
	if nameNode == nil || pragmaExpr == nil {
		return false
	}
	// ESTree exposes .name on both Identifier and PrivateIdentifier keys.
	var propertyName string
	switch nameNode.Kind {
	case ast.KindIdentifier:
		propertyName = nameNode.Text()
	case ast.KindPrivateIdentifier:
		propertyName = strings.TrimPrefix(nameNode.Text(), "#")
	default:
		return false
	}
	if !names.matches(propertyName) {
		return false
	}
	// JSDoc casts and parentheses are absent from ESTree, while an authored
	// TypeScript wrapper on the receiver remains visible and does not match.
	return pragmaExpr.Kind == ast.KindIdentifier && pragmaExpr.AsIdentifier().Text == pragma
}
