package no_global_assign

import (
	"cmp"
	_ "embed"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed no_global_assign.schema.json
var schemaJSON []byte

type options struct {
	exceptions map[string]bool
}

func getOptions(ctx rule.RuleContext, rawOptions []any) options {
	if len(rawOptions) == 0 {
		return options{}
	}
	return rule.CachedByOptions(ctx, rawOptions, func() options {
		return parseOptions(rawOptions)
	})
}

func parseOptions(rawOptions []any) options {
	var opts options
	if len(rawOptions) == 0 {
		return opts
	}
	m, _ := rawOptions[0].(map[string]any)
	exceptions, _ := m["exceptions"].([]any)
	for _, e := range exceptions {
		if s, ok := e.(string); ok {
			// Allocate only once a real exception shows up, so files that
			// configure none never pay for the map.
			if opts.exceptions == nil {
				opts.exceptions = make(map[string]bool, len(exceptions))
			}
			opts.exceptions[s] = true
		}
	}
	return opts
}

// stackedTypeWrapperWriteExpression returns the direct assignment or update
// expression reached through more than one TypeScript target wrapper. ESLint's
// scope analysis unwraps one AsExpression, TypeAssertionExpression, or
// NonNullExpression from direct targets; parentheses do not count because
// ESTree does not preserve them.
func stackedTypeWrapperWriteExpression(node *ast.Node) *ast.Node {
	wrappers := 0
	current := node
	for parent := current.Parent; parent != nil; parent = current.Parent {
		switch parent.Kind {
		case ast.KindAsExpression, ast.KindTypeAssertionExpression, ast.KindNonNullExpression:
			wrappers++
		case ast.KindParenthesizedExpression:
		case ast.KindBinaryExpression:
			binary := parent.AsBinaryExpression()
			if binary == nil || binary.OperatorToken == nil || binary.Left != current {
				return nil
			}
			if wrappers > 1 && ast.IsAssignmentOperator(binary.OperatorToken.Kind) {
				return parent
			}
			return nil
		case ast.KindPrefixUnaryExpression:
			prefix := parent.AsPrefixUnaryExpression()
			if wrappers > 1 && prefix != nil && prefix.Operand == current &&
				(prefix.Operator == ast.KindPlusPlusToken || prefix.Operator == ast.KindMinusMinusToken) {
				return parent
			}
			return nil
		case ast.KindPostfixUnaryExpression:
			postfix := parent.AsPostfixUnaryExpression()
			if wrappers > 1 && postfix != nil && postfix.Operand == current &&
				(postfix.Operator == ast.KindPlusPlusToken || postfix.Operator == ast.KindMinusMinusToken) {
				return parent
			}
			return nil
		default:
			return nil
		}
		current = parent
	}
	return nil
}

// satisfiesWrappedDirectWriteExpression returns the direct assignment or
// update expression whose target reaches node through a satisfies expression.
// The shared write classifier follows the runtime semantics — satisfies is
// erased and the underlying binding is written — while this rule separately
// preserves ESLint scope-manager compatibility, which records no write for
// such a direct target. An assignment nested inside a satisfies expression is
// not returned: that inner assignment remains visible to ESLint.
func satisfiesWrappedDirectWriteExpression(node *ast.Node) *ast.Node {
	hasSatisfies := false
	current := node
	for parent := current.Parent; parent != nil; parent = current.Parent {
		switch parent.Kind {
		case ast.KindSatisfiesExpression:
			hasSatisfies = true
		case ast.KindParenthesizedExpression,
			ast.KindAsExpression,
			ast.KindTypeAssertionExpression,
			ast.KindNonNullExpression:
		case ast.KindBinaryExpression:
			binary := parent.AsBinaryExpression()
			if binary != nil && binary.OperatorToken != nil && binary.Left == current &&
				hasSatisfies && ast.IsAssignmentOperator(binary.OperatorToken.Kind) {
				return parent
			}
			return nil
		case ast.KindPrefixUnaryExpression:
			prefix := parent.AsPrefixUnaryExpression()
			if prefix != nil && prefix.Operand == current && hasSatisfies &&
				(prefix.Operator == ast.KindPlusPlusToken || prefix.Operator == ast.KindMinusMinusToken) {
				return parent
			}
			return nil
		case ast.KindPostfixUnaryExpression:
			postfix := parent.AsPostfixUnaryExpression()
			if postfix != nil && postfix.Operand == current && hasSatisfies &&
				(postfix.Operator == ast.KindPlusPlusToken || postfix.Operator == ast.KindMinusMinusToken) {
				return parent
			}
			return nil
		default:
			return nil
		}
		current = parent
	}
	return nil
}

// isVisitedByEnclosingWritePattern mirrors the child edges followed by
// typescript-eslint's PatternVisitor. A stacked direct write is still a write
// when an enclosing destructuring pattern visits it. Right-hand values,
// computed keys, member expressions, and call arguments are evaluation-only
// boundaries; a call callee and nodes handled by PatternVisitor's default
// visitor remain reachable.
func isVisitedByEnclosingWritePattern(node *ast.Node) bool {
	current := node
	for parent := current.Parent; parent != nil; parent = current.Parent {
		switch parent.Kind {
		case ast.KindBinaryExpression:
			binary := parent.AsBinaryExpression()
			if binary == nil || binary.OperatorToken == nil {
				return false
			}
			if binary.OperatorToken.Kind == ast.KindEqualsToken && binary.Left == current {
				// Do not skip parentheses: typescript-eslint converts a parenthesized
				// array or object on the left to an expression, not a pattern.
				if current.Kind == ast.KindArrayLiteralExpression || current.Kind == ast.KindObjectLiteralExpression {
					return true
				}
			}
			if ast.IsAssignmentOperator(binary.OperatorToken.Kind) && binary.Left != current {
				return false
			}

		case ast.KindForInStatement, ast.KindForOfStatement:
			statement := parent.AsForInOrOfStatement()
			if statement == nil || statement.Initializer != current {
				return false
			}
			return current.Kind == ast.KindArrayLiteralExpression || current.Kind == ast.KindObjectLiteralExpression

		case ast.KindParenthesizedExpression:
			paren := parent.AsParenthesizedExpression()
			if paren == nil || paren.Expression != current {
				return false
			}

		case ast.KindAsExpression:
			asExpression := parent.AsAsExpression()
			if asExpression == nil || asExpression.Expression != current {
				return false
			}

		case ast.KindTypeAssertionExpression:
			assertion := parent.AsTypeAssertion()
			if assertion == nil || assertion.Expression != current {
				return false
			}

		case ast.KindNonNullExpression:
			nonNull := parent.AsNonNullExpression()
			if nonNull == nil || nonNull.Expression != current {
				return false
			}

		case ast.KindSatisfiesExpression:
			satisfies := parent.AsSatisfiesExpression()
			if satisfies == nil || satisfies.Expression != current {
				return false
			}

		case ast.KindCallExpression:
			call := parent.AsCallExpression()
			if call == nil || call.Expression != current {
				return false
			}

		case ast.KindPropertyAssignment:
			property := parent.AsPropertyAssignment()
			if property == nil || property.Initializer != current {
				return false
			}

		case ast.KindShorthandPropertyAssignment:
			shorthand := parent.AsShorthandPropertyAssignment()
			if shorthand == nil || shorthand.Name() != current {
				return false
			}

		case ast.KindPropertyAccessExpression,
			ast.KindElementAccessExpression,
			ast.KindComputedPropertyName,
			ast.KindDecorator:
			return false
		}
		current = parent
	}
	return false
}

func buildGlobalShouldNotBeModifiedMessage(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "globalShouldNotBeModified",
		Description: "Read-only global '" + name + "' should not be modified.",
	}
}

// isReadonlyGlobal reports whether name resolves to a global variable that may
// not be assigned to: one the config or a `/* global */` comment declares
// readonly, or an ECMAScript built-in, which is readonly unless one of those
// two sources says otherwise. `writable` lifts the restriction and `off`
// removes the global entirely, so neither reports.
func isReadonlyGlobal(ctx *rule.RuleContext, name string) bool {
	return ctx.Globals.Access(name) == utils.GlobalAccessReadonly
}

// NoGlobalAssignRule disallows assignments to native objects or read-only global variables
var NoGlobalAssignRule = rule.Rule{
	Name:   "no-global-assign",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, rawOptions []any) rule.RuleListeners {
		opts := getOptions(ctx, rawOptions)
		// A single-entry cache covers the common case of repeated writes to one
		// global without allocating maps for files that report once.
		cache := struct {
			name         string
			globalSymbol *ast.Symbol
			message      rule.RuleMessage
			messageBuilt bool
		}{}
		var shadows *utils.ShadowCache
		isShadowed := func(node *ast.Node, name string) bool {
			if ctx.SourceFile == nil {
				return utils.IsShadowed(node, name)
			}
			if shadows == nil {
				shadows = utils.NewShadowCache(ctx.SourceFile)
			}
			return shadows.IsShadowed(node, name)
		}

		type pendingGlobalReport struct {
			node    *ast.Node
			message rule.RuleMessage
		}
		var pending []pendingGlobalReport

		checkNode := func(node *ast.Node, checkWrappers bool, deferReport bool) {
			name := node.Text()
			if (len(opts.exceptions) > 0 && opts.exceptions[name]) || !isReadonlyGlobal(&ctx, name) {
				return
			}

			if checkWrappers {
				if write := stackedTypeWrapperWriteExpression(node); write != nil &&
					!isVisitedByEnclosingWritePattern(write) {
					return
				}
				if write := satisfiesWrappedDirectWriteExpression(node); write != nil &&
					!isVisitedByEnclosingWritePattern(write) {
					return
				}
			}

			// A real lexical declaration or a resolved implicit binding (notably
			// CommonJS's wrapper-local `arguments`) shadows an effective global
			// of the same name and is not governed by its readonly setting.
			if ctx.Refs != nil && ctx.Refs.IsDefinedInFile(node) {
				return
			}

			if cache.name != name {
				cache.name = name
				cache.messageBuilt = false
				if ctx.Refs != nil && ctx.TypeChecker != nil {
					cache.globalSymbol = ctx.TypeChecker.GetGlobalSymbol(name, ast.SymbolFlagsValue, nil)
				}
			}

			if ctx.Refs == nil || ctx.TypeChecker == nil || cache.globalSymbol == nil {
				// Keep the syntax fallback's scope semantics, but share its name
				// and declaration scans across writes in this file.
				if isShadowed(node, name) {
					return
				}
			} else {
				// Resolve uses the binder's scope walk first, so a local shadow
				// produces its own symbol; only an unshadowed reference falls back
				// to the checker global cached above.
				if ctx.Refs.Resolve(node) != cache.globalSymbol {
					return
				}
			}

			if !cache.messageBuilt {
				cache.message = buildGlobalShouldNotBeModifiedMessage(name)
				cache.messageBuilt = true
			}
			if !deferReport && len(pending) == 0 {
				ctx.ReportNode(node, cache.message)
				return
			}
			pending = append(pending, pendingGlobalReport{node: node, message: cache.message})
		}

		checkDeferred := func(node *ast.Node) {
			checkNode(node, true, true)
		}

		checkTarget := func(target *ast.Node, allowDestructuring bool) {
			if target == nil {
				return
			}
			if target.Kind == ast.KindIdentifier {
				checkNode(target, false, false)
				return
			}
			if target.Kind == ast.KindPropertyAccessExpression || target.Kind == ast.KindElementAccessExpression {
				return
			}
			utils.ForEachDirectWriteTarget(target, allowDestructuring, checkDeferred)
		}

		checkForInOf := func(node *ast.Node) {
			stmt := node.AsForInOrOfStatement()
			if stmt == nil || stmt.Initializer == nil || stmt.Initializer.Kind == ast.KindVariableDeclarationList {
				return
			}
			checkTarget(stmt.Initializer, true)
		}

		return rule.RuleListeners{
			ast.KindBinaryExpression: func(node *ast.Node) {
				binary := node.AsBinaryExpression()
				if binary == nil || binary.OperatorToken == nil {
					return
				}
				op := binary.OperatorToken.Kind
				if !ast.IsAssignmentOperator(op) {
					return
				}
				checkTarget(binary.Left, op == ast.KindEqualsToken)
			},
			ast.KindPrefixUnaryExpression: func(node *ast.Node) {
				prefix := node.AsPrefixUnaryExpression()
				if prefix == nil || (prefix.Operator != ast.KindPlusPlusToken && prefix.Operator != ast.KindMinusMinusToken) {
					return
				}
				checkTarget(prefix.Operand, false)
			},
			ast.KindPostfixUnaryExpression: func(node *ast.Node) {
				postfix := node.AsPostfixUnaryExpression()
				if postfix == nil || (postfix.Operator != ast.KindPlusPlusToken && postfix.Operator != ast.KindMinusMinusToken) {
					return
				}
				checkTarget(postfix.Operand, false)
			},
			ast.KindForInStatement: checkForInOf,
			ast.KindForOfStatement: checkForInOf,
			ast.KindEndOfFile: func(*ast.Node) {
				if len(pending) == 0 {
					return
				}
				slices.SortStableFunc(pending, func(a, b pendingGlobalReport) int {
					return cmp.Compare(a.node.Pos(), b.node.Pos())
				})
				for _, report := range pending {
					ctx.ReportNode(report.node, report.message)
				}
				pending = nil
			},
		}
	},
}
