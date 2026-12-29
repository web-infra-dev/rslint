package no_underscore_dangle

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
)

func TestNoUnderscoreDangleOptionsCacheAndListenerOmission(t *testing.T) {
	t.Parallel()

	optionCache := &rule.OptionCache{}
	fc1 := rule.NewFileCache()
	fc1.Options = optionCache
	fc2 := rule.NewFileCache()
	fc2.Options = optionCache

	if got := getOptions(rule.RuleContext{}.WithFileCache(fc1), nil); got.allow != nil {
		t.Fatal("expected empty options to keep allow map nil")
	}

	opts := []any{map[string]any{"allow": []any{"_id", "__typename"}}}
	first := getOptions(rule.RuleContext{}.WithFileCache(fc1), opts)
	second := getOptions(rule.RuleContext{}.WithFileCache(fc2), opts)
	if !first.isAllowed("_id") || !second.isAllowed("__typename") || second.isAllowed("_other") {
		t.Fatalf("unexpected cached allow lookup: %+v", second.allow)
	}
	if reflect.ValueOf(first.allow).Pointer() != reflect.ValueOf(second.allow).Pointer() {
		t.Fatal("expected getOptions to reuse the same cached allow map across distinct FileCaches")
	}

	// Default allowFunctionParams: true omits FunctionExpression, ArrowFunction, and Constructor listeners.
	defaultListeners := NoUnderscoreDangleRule.Run(rule.RuleContext{}.WithFileCache(fc1), nil)
	for _, kind := range []ast.Kind{
		ast.KindFunctionExpression,
		ast.KindArrowFunction,
		ast.KindConstructor,
		ast.KindPropertyDeclaration,
		ast.KindMethodDeclaration,
		ast.KindGetAccessor,
		ast.KindSetAccessor,
	} {
		if defaultListeners[kind] != nil {
			t.Errorf("expected listener for %v to be omitted under default options", kind)
		}
	}

	// allowFunctionParams: false registers all parameter-bearing function listeners.
	disallowParams := []any{map[string]any{"allowFunctionParams": false}}
	paramListeners := NoUnderscoreDangleRule.Run(rule.RuleContext{}.WithFileCache(fc1), disallowParams)
	for _, kind := range []ast.Kind{
		ast.KindFunctionExpression,
		ast.KindArrowFunction,
		ast.KindConstructor,
		ast.KindMethodDeclaration,
		ast.KindGetAccessor,
		ast.KindSetAccessor,
	} {
		if paramListeners[kind] == nil {
			t.Errorf("expected listener for %v when allowFunctionParams is false", kind)
		}
	}
	if paramListeners[ast.KindPropertyDeclaration] != nil {
		t.Error("expected KindPropertyDeclaration to remain omitted when enforceInClassFields is false")
	}

	// enforceInClassFields: true registers PropertyDeclaration.
	classFieldListeners := NoUnderscoreDangleRule.Run(rule.RuleContext{}.WithFileCache(fc1), []any{map[string]any{"enforceInClassFields": true}})
	if classFieldListeners[ast.KindPropertyDeclaration] == nil {
		t.Error("expected KindPropertyDeclaration listener when enforceInClassFields is true")
	}
}
