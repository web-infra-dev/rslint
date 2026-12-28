package no_bitwise

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoBitwiseExtras(t *testing.T) {
	allBinary := []any{"|", "&", "^", "<<", ">>", ">>>", "|=", "&=", "^=", "<<=", ">>=", ">>>="}
	allOps := append(append([]any{}, allBinary...), "~")

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoBitwiseRule,
		[]rule_tester.ValidTestCase{
			{
				Code:    `a | b; a & b; a ^ b; a << b; a >> b; a >>> b; a |= b; a &= b; a ^= b; a <<= b; a >>= b; a >>>= b; ~a;`,
				Options: []any{map[string]any{"allow": allOps}},
			},
			{
				Code:    `a | 0; ~a;`,
				Options: []any{map[string]any{"allow": []any{"~"}, "int32Hint": true}},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:    `~a;`,
				Options: []any{map[string]any{"allow": allBinary}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Message: "Unexpected use of '~'.", Line: 1, Column: 1},
				},
			},
			{
				Code:    `a >>>= b;`,
				Options: []any{map[string]any{"allow": []any{"~", "|", "&", "^", "<<", ">>", ">>>", "|=", "&=", "^=", "<<=", ">>="}}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Message: "Unexpected use of '>>>='.", Line: 1, Column: 1},
				},
			},
		},
	)
}

func TestNoBitwiseOptionsCacheAndListenerOmission(t *testing.T) {
	t.Parallel()

	optionCache := &rule.OptionCache{}
	fc := rule.NewFileCache()
	fc.Options = optionCache
	ctx := rule.RuleContext{}.WithFileCache(fc)

	allowTilde := []any{map[string]any{"allow": []any{"~"}}}
	listeners := NoBitwiseRule.Run(ctx, allowTilde)
	if listeners[ast.KindPrefixUnaryExpression] != nil {
		t.Fatal("expected KindPrefixUnaryExpression listener to be omitted when '~' is allowed")
	}
	if listeners[ast.KindBinaryExpression] == nil {
		t.Fatal("expected KindBinaryExpression listener to remain registered")
	}

	allBinary := []any{map[string]any{"allow": []any{"|", "&", "^", "<<", ">>", ">>>", "|=", "&=", "^=", "<<=", ">>=", ">>>="}}}
	listeners = NoBitwiseRule.Run(ctx, allBinary)
	if listeners[ast.KindBinaryExpression] != nil {
		t.Fatal("expected KindBinaryExpression listener to be omitted when all binary bitwise operators are allowed")
	}
	if listeners[ast.KindPrefixUnaryExpression] == nil {
		t.Fatal("expected KindPrefixUnaryExpression listener to remain registered when '~' is disallowed")
	}

	allOps := []any{map[string]any{"allow": []any{"|", "&", "^", "<<", ">>", ">>>", "|=", "&=", "^=", "<<=", ">>=", ">>>=", "~"}}}
	if listeners := NoBitwiseRule.Run(ctx, allOps); len(listeners) != 0 {
		t.Fatalf("expected no listeners when all bitwise operators are allowed, got %d", len(listeners))
	}
}
