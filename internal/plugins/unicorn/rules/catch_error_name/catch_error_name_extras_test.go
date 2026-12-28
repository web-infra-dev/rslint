// TestCatchErrorNameExtras locks in branches and edge shapes that the upstream
// test suite does not exercise. Upstream-migrated cases live in
// catch_error_name_upstream_test.go.
package catch_error_name_test

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/catch_error_name"
	"github.com/web-infra-dev/rslint/internal/rule"
	ruleschema "github.com/web-infra-dev/rslint/internal/rule/schema"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func invalidTSX(code, output, original, fixed string) rule_tester.InvalidTestCase {
	result := invalid(code, output, original, fixed)
	result.Tsx = true
	return result
}

func invalidJSX(code, output, original, fixed string) rule_tester.InvalidTestCase {
	result := invalid(code, output, original, fixed)
	result.FileName = "catch-error-name.jsx"
	return result
}

func TestCatchErrorNameExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&catch_error_name.CatchErrorNameRule,
		[]rule_tester.ValidTestCase{
			// ---- Dimension 4: destructuring parameters are not identifiers ----
			{Code: "promise.catch(({message}) => message)"},
			// ---- Dimension 4: optional invocation is excluded ----
			{Code: "promise.catch?.(bad => bad)"},
			// N/A: literals and computed keys are not parameter-name shapes.
			// ---- Real-user: issue #1075 unreproducible missing-variable shape ----
			{Code: "try {} catch (_) {}"},
			// ---- Real-user: nested descriptive errors remain readable ----
			{Code: "try {} catch (outerError) { try {} catch (innerError) {} }"},
			// BMP special casing can expand one character to multiple characters.
			{Code: "try {} catch (xSSad) {}", Options: map[string]any{"name": "ßad"}},
			{Code: "try {} catch (_) { const x = <div _:attr=\"1\" /> }", Tsx: true},
			{Code: "try {} catch (_) { function g(_) { return <_:foo /> } }", Tsx: true},
			// Spread arguments make the apparent callback position indeterminate.
			{Code: "promise.catch(...xs, bad => bad)"},
			{Code: "promise.then(...xs, bad => bad)"},
		},
		[]rule_tester.InvalidTestCase{
			// Locks in upstream isPromiseCatchParameter() arm 1: catch callback.
			invalid("promise.catch(function (bad) { return bad })", "promise.catch(function (error) { return error })", "bad", "error"),
			// ESTree treats parentheses around a rejection handler as transparent.
			invalid("promise.catch((bad => use(bad)))", "promise.catch((error => use(error)))", "bad", "error"),
			// Locks in upstream isPromiseCatchParameter() arm 2: then rejection callback.
			invalid("promise.then(ok => ok, bad => bad)", "promise.then(ok => ok, error => error)", "bad", "error"),
			// Parameter initializers share the handler's function scope.
			invalid("promise.catch((bad, x = error) => use(bad, x))", "promise.catch((error_, x = error) => use(error_, x))", "bad", "error_"),
			invalid("promise.catch((bad, error = 1) => use(bad, error))", "promise.catch((error_, error = 1) => use(error_, error))", "bad", "error_"),
			invalid("promise.catch(<error,>(bad: error) => use(bad))", "promise.catch(<error,>(error_: error) => use(error_))", "bad", "error_"),
			invalidTSX("promise.catch((bad, x = <bad:foo />) => use(bad, x))", "promise.catch((error, x = <error:foo />) => use(error, x))", "bad", "error"),
			// Locks in upstream collision arm: append an underscore.
			invalid("const error = 1; try {} catch (bad) { use(bad, error) }", "const error = 1; try {} catch (error_) { use(error_, error) }", "bad", "error_"),
			// Locks in renameVariable() shorthand expansion.
			invalid("try {} catch (bad) { use({bad}) }", "try {} catch (error) { use({bad: error}) }", "bad", "error"),
			// Locks in getAvailableVariableName(): reserved words gain a suffix.
			invalid("try {} catch (bad) {}", "try {} catch (class_) {}", "bad", "class_", map[string]any{"name": "class"}),
			// Locks in unresolved references in the handler scope.
			invalid("try {} catch (err) { error(err) }", "try {} catch (error_) { error(error_) }", "err", "error_"),
			// Locks in declarations inside a Promise rejection handler.
			invalid("promise.catch(bad => { const error = 1; use(error) })", "promise.catch(error_ => { const error = 1; use(error) })", "bad", "error_"),
			// Nested scopes without references to the renamed parameter do not collide.
			invalid("try {} catch (bad) { function f() { const error = 1 } }", "try {} catch (error) { function f() { const error = 1 } }", "bad", "error"),
			invalid("try {} catch (bad) { { const error = 1 } }", "try {} catch (error) { { const error = 1 } }", "bad", "error"),
			// A nested scope that references the renamed parameter still participates.
			invalid("try {} catch (bad) { function f() { error(bad) } }", "try {} catch (error_) { function f() { error(error_) } }", "bad", "error_"),
			// Property keys and class fields are not bindings in the handler scope.
			invalid("try {} catch (err) { log({error: err}) }", "try {} catch (error) { log({error: error}) }", "err", "error"),
			invalid("try {} catch (err) { use(err); class A { error = 1 } }", "try {} catch (error) { use(error); class A { error = 1 } }", "err", "error"),
			// Type and interface declarations participate in TypeScript-ESLint's scope.
			invalid("try {} catch (err) { use(err); type error = string }", "try {} catch (error_) { use(error_); type error = string }", "err", "error_"),
			invalid("try {} catch (err) { use(err); interface error {} }", "try {} catch (error_) { use(error_); interface error {} }", "err", "error_"),
			invalid("type error = string; try {} catch (bad) { use(bad) }", "type error = string; try {} catch (error_) { use(error_) }", "bad", "error_"),
			invalid("interface error {}; try {} catch (bad) { use(bad) }", "interface error {}; try {} catch (error_) { use(error_) }", "bad", "error_"),
			invalid("namespace N { type error = string; try {} catch (bad) { use(bad) } }", "namespace N { type error = string; try {} catch (error_) { use(error_) } }", "bad", "error_"),
			invalid("namespace N { interface error {}; try {} catch (bad) { use(bad) } }", "namespace N { interface error {}; try {} catch (error_) { use(error_) } }", "bad", "error_"),
			invalid("namespace N { type error = string; try {} catch (bad) {} }", "namespace N { type error = string; try {} catch (error_) {} }", "bad", "error_"),
			invalid("switch (x) { case 1: type error = string; try {} catch (bad) { use(bad) } }", "switch (x) { case 1: type error = string; try {} catch (error_) { use(error_) } }", "bad", "error_"),
			invalid("switch (x) { case 1: type error = string; default: try {} catch (bad) { use(bad) } }", "switch (x) { case 1: type error = string; default: try {} catch (error_) { use(error_) } }", "bad", "error_"),
			invalid("switch (x) { case 1: interface error {}; default: try {} catch (bad) { use(bad) } }", "switch (x) { case 1: interface error {}; default: try {} catch (error_) { use(error_) } }", "bad", "error_"),
			invalid("switch (x) { case 1: try {} catch (bad) { use(bad) }; case 2: type error = string }", "switch (x) { case 1: try {} catch (error_) { use(error_) }; case 2: type error = string }", "bad", "error_"),
			invalid("function f<error>() { try {} catch (bad) { use(bad) } }", "function f<error>() { try {} catch (error_) { use(error_) } }", "bad", "error_"),
			// A catch parameter and type-space declarations in its body do not collide.
			invalid("try {} catch (bad) { type error = string }", "try {} catch (error) { type error = string }", "bad", "error"),
			invalid("try {} catch (bad) { interface error {} }", "try {} catch (error) { interface error {} }", "bad", "error"),
			invalid("try {} catch (bad) { enum error {} }", "try {} catch (error) { enum error {} }", "bad", "error"),
			// Namespace bodies expose their complete value-space bindings.
			invalid("namespace N { const error = 1; try {} catch (bad) { use(bad) } }", "namespace N { const error = 1; try {} catch (error_) { use(error_) } }", "bad", "error_"),
			invalid("namespace N { export const error = 1 } namespace N { try {} catch (bad) { use(bad, error) } }", "namespace N { export const error = 1 } namespace N { try {} catch (error_) { use(error_, error) } }", "bad", "error_"),
			invalid("namespace N { export const error = 1 } namespace N { try {} catch (bad) { use(bad) } }", "namespace N { export const error = 1 } namespace N { try {} catch (error_) { use(error_) } }", "bad", "error_"),
			invalid("namespace N { function error() {}; try {} catch (bad) { use(bad) } }", "namespace N { function error() {}; try {} catch (error_) { use(error_) } }", "bad", "error_"),
			invalid("namespace N { { var error = 1 }; try {} catch (bad) { use(bad) } }", "namespace N { { var error = 1 }; try {} catch (error_) { use(error_) } }", "bad", "error_"),
			invalid("namespace N { for (var error of xs) {}; try {} catch (bad) { use(bad) } }", "namespace N { for (var error of xs) {}; try {} catch (error_) { use(error_) } }", "bad", "error_"),
			// External references in descendant scopes remain collision candidates.
			invalid("try {} catch (bad) { use(bad); function f() { return error } }", "try {} catch (error_) { use(error_); function f() { return error } }", "bad", "error_"),
			invalid("promise.catch(bad => { use(bad); function f() { return error } })", "promise.catch(error_ => { use(error_); function f() { return error } })", "bad", "error_"),
			// Reserved and implicit names are suffixed when necessary.
			invalid("try {} catch (bad) { use(bad) }", "try {} catch (await_) { use(await_) }", "bad", "await_", map[string]any{"name": "await"}),
			invalid("try {} catch (bad) { use(bad) }", "try {} catch (undefined_) { use(undefined_) }", "bad", "undefined_", map[string]any{"name": "undefined"}),
			invalid("try {} catch (bad) { use(bad) }", "try {} catch (Readonly_) { use(Readonly_) }", "bad", "Readonly_", map[string]any{"name": "Readonly"}),
			func() rule_tester.InvalidTestCase {
				result := invalid("try {} catch (bad) { use(bad) }", "try {} catch (Readonly) { use(Readonly) }", "bad", "Readonly", map[string]any{"name": "Readonly"})
				result.FileName = "file.js"
				return result
			}(),
			invalid("promise.catch(function (bad) { use(bad) })", "promise.catch(function (arguments_) { use(arguments_) })", "bad", "arguments_", map[string]any{"name": "arguments"}),
			invalid("try {} catch (bad) { use(bad) }", "try {} catch (arguments_) { use(arguments_) }", "bad", "arguments_", map[string]any{"name": "arguments"}),
			// `var` declarations nested in a rejection handler still hoist to its scope.
			invalid("promise.catch(bad => { if (x) { var error = 1 } })", "promise.catch(error_ => { if (x) { var error = 1 } })", "bad", "error_"),
			invalid("promise.catch(function (bad) { if (x) { var error = 1 } })", "promise.catch(function (error_) { if (x) { var error = 1 } })", "bad", "error_"),
			// Lowercase intrinsic JSX tag names are not variable references.
			invalidTSX("try {} catch (bad) { use(bad); const x = <error /> }", "try {} catch (error) { use(error); const x = <error /> }", "bad", "error"),
			invalidTSX("try {} catch (_) { const x = <_:foo /> }", "try {} catch (error) { const x = <error:foo /> }", "_", "error"),
			invalidTSX("try {} catch (bad) { use(bad); const x = <bad:foo /> }", "try {} catch (error) { use(error); const x = <error:foo /> }", "bad", "error"),
			// Espree does not create references for namespaced JSX tag pieces, so
			// the fixer must leave the tag unchanged.
			invalidJSX("try {} catch (bad) { use(bad); const x = <bad:foo /> }", "try {} catch (error) { use(error); const x = <bad:foo /> }", "bad", "error"),
			// Namespaced JSX attributes are syntax, and shadowed tag namespaces do not refer to the handler parameter.
			invalidTSX("try {} catch (bad) { use(bad); const x = <div bad:attr=\"1\" /> }", "try {} catch (error) { use(error); const x = <div bad:attr=\"1\" /> }", "bad", "error"),
			invalidTSX("try {} catch (bad) { use(bad); const x = <div error:attr=\"1\" /> }", "try {} catch (error) { use(error); const x = <div error:attr=\"1\" /> }", "bad", "error"),
			invalidTSX("try {} catch (bad) { use(bad); [1].forEach(bad => { const x = <bad:foo /> }) }", "try {} catch (error) { use(error); [1].forEach(bad => { const x = <bad:foo /> }) }", "bad", "error"),
			// `eval` is not a valid binding name in strict-mode code, even when its global is disabled.
			func() rule_tester.InvalidTestCase {
				result := invalid("try {} catch (bad) { use(bad) }", "try {} catch (eval_) { use(eval_) }", "bad", "eval_", map[string]any{"name": "eval"})
				result.Globals = map[string]any{"eval": "off"}
				return result
			}(),
			// Intentional safety divergence: `using` redeclares a catch parameter under TypeScript.
			invalid("try {} catch (bad) { using error = f() }", "try {} catch (error_) { using error = f() }", "bad", "error_"),
			// Upstream upperFirst() operates on one UTF-16 code unit, so an astral
			// initial character is not uppercased for the descriptive-name suffix.
			invalid("try {} catch (descriptive𐐀) {}", "try {} catch (𐐨) {}", "descriptive𐐀", "𐐨", map[string]any{"name": "𐐨"}),
			// Intentional safety divergence: upstream chooses `error` here and emits
			// a syntactically invalid fix because the parameter has no references.
			invalid("try {} catch (bad) { const error = 1 }", "try {} catch (error_) { const error = 1 }", "bad", "error_"),
			// Parameter referenced only in another parameter's default still collides
			// with declarations in the function body.
			invalid("promise.catch((bad, fallback = bad) => { const error = 1; return fallback; });", "promise.catch((error_, fallback = error_) => { const error = 1; return fallback; });", "bad", "error_"),
			invalid("promise.catch((bad, fallback = bad) => { if (cond) { var error = 1; } return fallback; });", "promise.catch((error_, fallback = error_) => { if (cond) { var error = 1; } return fallback; });", "bad", "error_"),
			invalid("promise.catch((bad, fallback = bad) => { type error = string; return fallback; });", "promise.catch((error_, fallback = error_) => { type error = string; return fallback; });", "bad", "error_"),
			invalid("promise.catch(function (bad, fallback = bad) { const error = 1; return fallback; });", "promise.catch(function (error_, fallback = error_) { const error = 1; return fallback; });", "bad", "error_"),
			invalid("promise.then(ok => ok, (bad, fallback = bad) => { const error = 1; return fallback; });", "promise.then(ok => ok, (error_, fallback = error_) => { const error = 1; return fallback; });", "bad", "error_"),
			// Nested block declarations do not collide when the parameter is only referenced in a parameter default.
			invalid("promise.catch((bad, fallback = bad) => { { const error = 1; } return fallback; });", "promise.catch((error, fallback = error) => { { const error = 1; } return fallback; });", "bad", "error"),
			// Unicode-escaped promise method names must bypass the fast file gate and still report.
			invalid(`promise.c\u0061tch(bad => use(bad))`, `promise.c\u0061tch(error => use(error))`, "bad", "error"),
			invalid(`promise.t\u0068en(ok => ok, bad => use(bad))`, `promise.t\u0068en(ok => ok, error => use(error))`, "bad", "error"),
			// Chained promise handlers and interleaved catch clauses must preserve source order.
			{
				Code:   "promise.catch(a => use(a)).catch(b => use(b))",
				Output: []string{"promise.catch(error => use(error)).catch(error => use(error))"},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "catch-error-name",
						Message:   "The catch parameter `a` should be named `error`.",
						Line:      1,
						Column:    15,
						EndLine:   1,
						EndColumn: 16,
					},
					{
						MessageId: "catch-error-name",
						Message:   "The catch parameter `b` should be named `error`.",
						Line:      1,
						Column:    34,
						EndLine:   1,
						EndColumn: 35,
					},
				},
			},
			{
				Code:   "promise.then(ok => { try {} catch (x) {} }, b => use(b))",
				Output: []string{"promise.then(ok => { try {} catch (error) {} }, error => use(error))"},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "catch-error-name",
						Message:   "The catch parameter `x` should be named `error`.",
						Line:      1,
						Column:    36,
						EndLine:   1,
						EndColumn: 37,
					},
					{
						MessageId: "catch-error-name",
						Message:   "The catch parameter `b` should be named `error`.",
						Line:      1,
						Column:    45,
						EndLine:   1,
						EndColumn: 46,
					},
				},
			},
		},
	)
}

func TestCatchErrorNameRejectsInvalidIgnorePattern(t *testing.T) {
	options := []any{map[string]any{"ignore": []any{"["}}}
	err := ruleschema.Validate(catch_error_name.CatchErrorNameRule.Schema, options)
	if err == nil || !strings.Contains(err.Error(), "ignore") {
		t.Fatalf("expected invalid ignore regexp to be rejected, got %v", err)
	}
}

func BenchmarkCatchErrorName(b *testing.B) {
	var coldSrc strings.Builder
	for range 200 {
		coldSrc.WriteString("export function compute(a: number, b: number) { const sum = a + b; return sum * 2; }\n")
	}
	warmSrc := coldSrc.String() + "try { run(); } catch (error) { log(error); }\n"
	parse := func(code string) *ast.SourceFile {
		return parser.ParseSourceFile(
			ast.SourceFileParseOptions{FileName: "/bench.ts", PathKey: "/bench.ts"},
			code,
			core.ScriptKindTS,
		)
	}
	coldSF := parse(coldSrc.String())
	warmSF := parse(warmSrc)
	cache := rule.NewFileCache()
	cache.Options = &rule.OptionCache{}
	opts := []any{map[string]any{"ignore": []any{"^ignore", "^err[0-9]+$"}}}

	dispatch := func(sf *ast.SourceFile, listeners rule.RuleListeners) {
		if len(listeners) == 0 {
			return
		}
		var visit ast.Visitor
		visit = func(node *ast.Node) bool {
			if fn := listeners[node.Kind]; fn != nil {
				fn(node)
			}
			node.ForEachChild(visit)
			if fn := listeners[rule.ListenerOnExit(node.Kind)]; fn != nil {
				fn(node)
			}
			return false
		}
		sf.AsNode().ForEachChild(visit)
		if fn := listeners[rule.ListenerOnExit(ast.KindEndOfFile)]; fn != nil {
			fn(sf.AsNode())
		}
	}

	b.Run("cold_file", func(b *testing.B) {
		ctx := rule.RuleContext{SourceFile: coldSF}.WithFileCache(cache)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			dispatch(coldSF, catch_error_name.CatchErrorNameRule.Run(ctx, opts))
		}
	})
	b.Run("warm_file_with_catch", func(b *testing.B) {
		ctx := rule.RuleContext{SourceFile: warmSF}.WithFileCache(cache)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			dispatch(warmSF, catch_error_name.CatchErrorNameRule.Run(ctx, opts))
		}
	})
}
