package utils

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
)

func TestIsInUnparenthesizedConstructorCallee(t *testing.T) {
	tests := []struct {
		code   string
		target string
		want   bool
	}{
		{"new foo.bar", "foo.bar", true},
		{"new foo.bar.baz", "foo.bar", true},
		{"new (foo.bar)", "foo.bar", false},
		{"new Box(foo.bar)", "foo.bar", false},
		{"new foo.bar`tpl`", "foo.bar", true},
		{"new (foo.bar as any).baz", "foo.bar", false},
		{"new (foo as any).bar", "foo as any", false},
		{"foo.bar()", "foo.bar", false},
	}

	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			sf := parseAutofixTestFile(tt.code, core.ScriptKindTS)
			node := findFirstNodeWithText(t, sf, tt.target)
			if got := IsInUnparenthesizedConstructorCallee(node); got != tt.want {
				t.Errorf("IsInUnparenthesizedConstructorCallee(%q in %q) = %v, want %v", tt.target, tt.code, got, tt.want)
			}
		})
	}

	if IsInUnparenthesizedConstructorCallee(nil) {
		t.Error("IsInUnparenthesizedConstructorCallee(nil) = true, want false")
	}
}

func TestShouldAddParenthesesToMemberExpressionObject(t *testing.T) {
	tests := []struct {
		name string
		code string
		want bool
	}{
		{"identifier", "consume(value)", false},
		{"call", "consume(getValue())", false},
		{"dynamic import", "consume(import('value'))", true},
		{"new with arguments", "consume(new Value())", false},
		{"new without arguments", "consume(new Value)", true},
		{"decimal integer", "consume(1)", true},
		{"decimal integer with separator", "consume(1_000)", true},
		{"decimal fraction", "consume(1.5)", false},
		{"hex integer", "consume(0x1)", false},
		{"object", "consume({value: 1})", true},
		{"class", "consume(class {})", true},
		{"arrow", "consume(x => x)", true},
		{"conditional", "consume(a ? b : c)", true},
		{"string", `consume("value")`, false},
		{"bigint", "consume(1n)", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sf := parseAutofixTestFile(tt.code, core.ScriptKindTS)
			call := findFirstNodeWithText(t, sf, tt.code)
			if got := ShouldAddParenthesesToMemberExpressionObject(sf, call.Arguments()[0]); got != tt.want {
				t.Errorf("ShouldAddParenthesesToMemberExpressionObject(%q) = %v, want %v", tt.code, got, tt.want)
			}
		})
	}
}

func TestShouldAddParenthesesToMemberExpressionObjectAtAndDeclarationLike(t *testing.T) {
	declTests := []struct {
		name   string
		code   string
		target string
		want   bool
	}{
		{"object literal", "consume({a: 1})", "{a: 1}", true},
		{"function expression", "consume(function() {})", "function() {}", true},
		{"async function expression", "consume(async function() {})", "async function() {}", true},
		{"class expression", "consume(class {})", "class {}", true},
		{"let bracket member", "consume(let[0])", "let[0]", true},
		{"plain let identifier", "consume(let)", "let", false},
		{"plain async identifier", "consume(async)", "async", false},
		{"plain identifier", "consume(foo)", "foo", false},
		{"array literal", "consume([1])", "[1]", false},
	}

	for _, tt := range declTests {
		t.Run(tt.name, func(t *testing.T) {
			sf := parseAutofixTestFile(tt.code, core.ScriptKindJS)
			node := findFirstNodeWithText(t, sf, tt.target)
			if got := StartsWithDeclarationLikeToken(sf, node); got != tt.want {
				t.Errorf("StartsWithDeclarationLikeToken(%q) = %v, want %v", tt.target, got, tt.want)
			}
		})
	}

	if StartsWithDeclarationLikeToken(nil, nil) {
		t.Error("StartsWithDeclarationLikeToken(nil, nil) = true, want false")
	}

	// Ensure lookahead stays within node.End(): the bare `let` identifier
	// inside `let[0]` does not itself include `[`, and `async` does not read
	// past its own node boundary into a following `function`.
	{
		sf := parseAutofixTestFile("consume(let[0])", core.ScriptKindJS)
		elem := findFirstNodeWithText(t, sf, "let[0]")
		if !StartsWithDeclarationLikeToken(sf, elem) {
			t.Error("StartsWithDeclarationLikeToken(let[0]) = false, want true")
		}
		if StartsWithDeclarationLikeToken(sf, elem.Expression()) {
			t.Error("StartsWithDeclarationLikeToken(bare let inside let[0]) = true, want false")
		}

		sfAsync := parseAutofixTestFile("async\nfunction f() {}", core.ScriptKindJS)
		asyncIdent := findFirstNodeWithText(t, sfAsync, "async")
		if StartsWithDeclarationLikeToken(sfAsync, asyncIdent) {
			t.Error("StartsWithDeclarationLikeToken(async before newline function) = true, want false")
		}
	}

	atTests := []struct {
		code string
		call string
		want bool
	}{
		{`target({pattern: /x/}.pattern);`, `target({pattern: /x/}.pattern)`, true},
		{`!target({pattern: /x/}.pattern);`, `target({pattern: /x/}.pattern)`, false},
		{`const f = () => target({pattern: /x/}.pattern);`, `target({pattern: /x/}.pattern)`, true},
		{`if (target({pattern: /x/}.pattern)) {}`, `target({pattern: /x/}.pattern)`, false},
		{`export default target(class {}.name);`, `target(class {}.name)`, true},
		{`for (target(let[0]);;) {}`, `target(let[0])`, true},
		{`target(function() {});`, `target(function() {})`, true},
		{`target((value as RegExp)!);`, `target((value as RegExp)!)`, false},
	}

	for _, tt := range atTests {
		t.Run(tt.code, func(t *testing.T) {
			sf := parseAutofixTestFile(tt.code, core.ScriptKindTS)
			call := findFirstNodeWithText(t, sf, tt.call)
			if !ast.IsCallExpression(call) {
				t.Fatalf("%q is not a call expression", tt.call)
			}
			if got := ShouldAddParenthesesToMemberExpressionObjectAt(sf, ESTreeRuntimeExpression(call.Arguments()[0]), call.Expression()); got != tt.want {
				t.Errorf("ShouldAddParenthesesToMemberExpressionObjectAt(%q) = %v, want %v", tt.code, got, tt.want)
			}
		})
	}
}
