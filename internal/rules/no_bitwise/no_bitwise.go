// cspell:ignore noinline

package no_bitwise

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
)

//go:embed no_bitwise.schema.json
var schemaJSON []byte

const (
	bitwiseBitBar uint16 = 1 << iota
	bitwiseBitAmpersand
	bitwiseBitCaret
	bitwiseBitShl
	bitwiseBitShr
	bitwiseBitUnsignedShr
	bitwiseBitBarEquals
	bitwiseBitAmpersandEquals
	bitwiseBitCaretEquals
	bitwiseBitShlEquals
	bitwiseBitShrEquals
	bitwiseBitUnsignedShrEquals
	bitwiseBitTilde

	bitwiseAllBinaryMask = bitwiseBitBar |
		bitwiseBitAmpersand |
		bitwiseBitCaret |
		bitwiseBitShl |
		bitwiseBitShr |
		bitwiseBitUnsignedShr |
		bitwiseBitBarEquals |
		bitwiseBitAmpersandEquals |
		bitwiseBitCaretEquals |
		bitwiseBitShlEquals |
		bitwiseBitShrEquals |
		bitwiseBitUnsignedShrEquals
)

// bitwiseBinaryOperatorBit maps binary bitwise operator AST kinds to their
// allowMask bit, or 0 for non-bitwise operators.
func bitwiseBinaryOperatorBit(kind ast.Kind) uint16 {
	switch kind {
	case ast.KindBarToken:
		return bitwiseBitBar
	case ast.KindAmpersandToken:
		return bitwiseBitAmpersand
	case ast.KindCaretToken:
		return bitwiseBitCaret
	case ast.KindLessThanLessThanToken:
		return bitwiseBitShl
	case ast.KindGreaterThanGreaterThanToken:
		return bitwiseBitShr
	case ast.KindGreaterThanGreaterThanGreaterThanToken:
		return bitwiseBitUnsignedShr
	case ast.KindBarEqualsToken:
		return bitwiseBitBarEquals
	case ast.KindAmpersandEqualsToken:
		return bitwiseBitAmpersandEquals
	case ast.KindCaretEqualsToken:
		return bitwiseBitCaretEquals
	case ast.KindLessThanLessThanEqualsToken:
		return bitwiseBitShlEquals
	case ast.KindGreaterThanGreaterThanEqualsToken:
		return bitwiseBitShrEquals
	case ast.KindGreaterThanGreaterThanGreaterThanEqualsToken:
		return bitwiseBitUnsignedShrEquals
	default:
		return 0
	}
}

func bitwiseOperatorNameBit(op string) uint16 {
	switch op {
	case "|":
		return bitwiseBitBar
	case "&":
		return bitwiseBitAmpersand
	case "^":
		return bitwiseBitCaret
	case "<<":
		return bitwiseBitShl
	case ">>":
		return bitwiseBitShr
	case ">>>":
		return bitwiseBitUnsignedShr
	case "|=":
		return bitwiseBitBarEquals
	case "&=":
		return bitwiseBitAmpersandEquals
	case "^=":
		return bitwiseBitCaretEquals
	case "<<=":
		return bitwiseBitShlEquals
	case ">>=":
		return bitwiseBitShrEquals
	case ">>>=":
		return bitwiseBitUnsignedShrEquals
	case "~":
		return bitwiseBitTilde
	default:
		return 0
	}
}

type noBitwiseOptions struct {
	allowMask uint16
	int32Hint bool
}

func getOptions(ctx rule.RuleContext, options []any) noBitwiseOptions {
	if len(options) == 0 {
		return noBitwiseOptions{}
	}
	return rule.CachedByOptions(ctx, options, func() noBitwiseOptions {
		return parseOptions(options)
	})
}

func parseOptions(options []any) noBitwiseOptions {
	var result noBitwiseOptions
	if len(options) == 0 {
		return result
	}

	optsMap, _ := options[0].(map[string]any)

	if raw, ok := optsMap["allow"].([]any); ok {
		for _, v := range raw {
			if s, ok := v.(string); ok {
				result.allowMask |= bitwiseOperatorNameBit(s)
			}
		}
	}

	if b, ok := optsMap["int32Hint"].(bool); ok {
		result.int32Hint = b
	}

	return result
}

// isZeroNumericLiteral reports whether the node — after unwrapping parentheses
// — is a numeric literal whose value is 0. Used by the int32Hint branch to
// detect the `x | 0` typecasting idiom.
//
// Parens are unwrapped because ESTree (ESLint's AST) is transparent to them;
// `x | (0)` has `right.type === 'Literal'` in ESLint, so we must match.
//
// TS-go's parser stores NumericLiteral.Text in decimal form (e.g. `0x0`,
// `0b0`, `0o0`, `0.0`, `0e0` all surface as "0"), so a plain text compare
// suffices. BigInt literals (`0n`) are a distinct AST kind and remain
// excluded, matching ESLint (where `0n !== 0`).
func isZeroNumericLiteral(node *ast.Node) bool {
	if node == nil {
		return false
	}
	unwrapped := ast.SkipParentheses(node)
	if !ast.IsNumericLiteral(unwrapped) {
		return false
	}
	return unwrapped.AsNumericLiteral().Text == "0"
}

func buildUnexpectedMessage(operator string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unexpected",
		Description: "Unexpected use of '" + operator + "'.",
	}
}

var unexpectedTildeMessage = buildUnexpectedMessage("~")

// NoBitwiseRule disallows bitwise operators.
// https://eslint.org/docs/latest/rules/no-bitwise
var NoBitwiseRule = rule.Rule{
	Name:   "no-bitwise",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := getOptions(ctx, options)
		needBinary := opts.allowMask&bitwiseAllBinaryMask != bitwiseAllBinaryMask
		needUnary := opts.allowMask&bitwiseBitTilde == 0
		if !needBinary && !needUnary {
			return nil
		}
		return buildListeners(ctx, opts, needBinary, needUnary)
	},
}

// Keep listener construction out of Run so the early-return path does not heap-allocate ctx.
//
//go:noinline
func buildListeners(ctx rule.RuleContext, opts noBitwiseOptions, needBinary, needUnary bool) rule.RuleListeners {
	listeners := make(rule.RuleListeners, 2)
	if needBinary {
		listeners[ast.KindBinaryExpression] = func(node *ast.Node) {
			binary := node.AsBinaryExpression()
			if binary == nil || binary.OperatorToken == nil {
				return
			}
			opKind := binary.OperatorToken.Kind
			bit := bitwiseBinaryOperatorBit(opKind)
			if bit == 0 || opts.allowMask&bit != 0 {
				return
			}
			// int32Hint: allow the `x | 0` integer-cast idiom when enabled.
			if opts.int32Hint && opKind == ast.KindBarToken && isZeroNumericLiteral(binary.Right) {
				return
			}
			ctx.ReportNode(node, buildUnexpectedMessage(scanner.TokenToString(opKind)))
		}
	}
	if needUnary {
		listeners[ast.KindPrefixUnaryExpression] = func(node *ast.Node) {
			prefix := node.AsPrefixUnaryExpression()
			if prefix == nil || prefix.Operator != ast.KindTildeToken {
				return
			}
			ctx.ReportNode(node, unexpectedTildeMessage)
		}
	}

	return listeners
}
