// TestPreferArrowCallbackExtras locks in branches and edge shapes that the
// upstream test suite doesn't exercise. Each case carries an inline comment
// pointing at the specific branch / Dimension 4 row it covers, so future
// refactors can't silently regress them without breaking a named lock-in.
package prefer_arrow_callback

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestPreferArrowCallbackExtras(t *testing.T) {
	disallowUnboundThisMap := map[string]any{"allowUnboundThis": false}
	allowNamedMap := map[string]any{"allowNamedFunctions": true}

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&PreferArrowCallbackRule,
		[]rule_tester.ValidTestCase{
			// ---- Dimension 4: TS assertion wrappers are not transparent to ESLint's getCallbackInfo ----
			{Code: "foo((function() {}) as any);"},
			{Code: "foo((function() {})!);"},
			{Code: "foo((function() {}) satisfies Function);"},

			// ---- Dimension 4: generator and non-callback function container forms ----
			{Code: "foo(function* named() { yield 1; });"},
			{Code: "const callback = function() {};"},
			{Code: "const obj = { callback: function() {} };"},

			// Locks in upstream FunctionExpression:exit arm 1: allowNamedFunctions skips named callbacks.
			{Code: "foo(function keep() {});", Options: allowNamedMap},

			// Locks in upstream FunctionExpression:exit arm 3: recursive named functions are skipped.
			{Code: "foo(function recur(n) { return n ? recur(n - 1) : 0; });"},

			// Locks in upstream FunctionExpression:exit arm 3: recursive references from nested functions still count.
			{Code: "foo(function recur() { function inner() { return recur; } });"},

			// ---- Dimension 2: default parameters share the callback's `this`/`arguments` binding ----
			{Code: "foo(function(a = this.value) {});"},
			{Code: "foo(function(a = arguments[0]) {});"},

			// ---- Dimension 2: computed method names run in the outer callback scope ----
			{Code: "foo(function() { class C { [this.key]() {} } });"},
			{Code: "foo(function() { class C { [arguments[0]]() {} } });"},

			// Locks in upstream getCallbackInfo MemberExpression arm: non-bind members are not callbacks.
			{Code: "foo((function() {}).call);"},

			// Locks in upstream getCallbackInfo MemberExpression arm: `.bind` must be the callee.
			{Code: "foo((function() {}).bind.prop);"},

			// Locks in upstream FunctionExpression:exit arm 4: `arguments` in an arrow still belongs to the callback.
			{Code: "foo(function() { (() => arguments); });"},

			// Locks in upstream FunctionExpression:exit arm 4: implicit `arguments` remains unsafe even if a nested block shadows it.
			{Code: "foo(function() { arguments; { const arguments = 1; } });"},
			{Code: "foo(function() { { const arguments = 1; } return arguments; });"},
			{Code: "foo(function() { if (cond) { const arguments = 1; use(arguments); } return arguments; });"},
			{Code: "foo(function() { try {} catch (arguments) { use(arguments); } return arguments; });"},
			{Code: "foo(function() { for (let arguments of xs) { use(arguments); } return arguments; });"},
			{Code: "foo(function(a = arguments[0]) { const arguments = 1; });"},
			{Code: "foo(function() { class C { @dec(arguments) m() {} } });"},

			// ---- Real-user: dynamic `this` callbacks stay valid by default ----
			{Code: "button.addEventListener('click', function(event) { this.disabled = event.defaultPrevented; });"},
			{Code: "describe('suite', function() { this.timeout(1000); });"},
			{Code: "emitter.on('data', function(chunk) { this.emit('seen', chunk); });"},
		},
		[]rule_tester.InvalidTestCase{
			// ---- Dimension 4: single parenthesized callback expression ----
			invalidCase("foo((function() {}));", "foo((() => {}));", nil, 1),

			// ---- Dimension 4: multi-level parenthesized callback expression ----
			invalidCase("foo(((function(a) { return a; })));", "foo((((a) => { return a; })));", nil, 1),

			// ---- Dimension 4: optional call target with callback argument ----
			invalidCase("foo?.bar?.(function(value) { return value; });", "foo?.bar?.((value) => { return value; });", nil, 1),

			// ---- Dimension 4: optional `.bind(this)` access ----
			invalidCase("foo(function() { return this.value; }?.bind(this));", "foo(() => { return this.value; });", nil, 1),

			// ---- Dimension 4: async callback with TypeScript return type ----
			invalidCase("foo(async function(value: number): Promise<number> { return value; });", "foo(async (value: number): Promise<number> => { return value; });", nil, 1),

			// ---- Dimension 4: scanner-based parameter paren lookup; comment text contains `(` ----
			invalidCase("foo(function /* comment ( */ (value) { return value; });", "foo( /* comment ( */ (value) => { return value; });", nil, 1),

			// ---- Dimension 4: same-kind nesting boundary; nested function `this` does not block outer report ----
			invalidCase("foo(function() { return function() { this; }; });", "foo(() => { return function() { this; }; });", nil, 1),

			// ---- Dimension 4: nested function's own `arguments` does not block the outer callback report ----
			invalidCase("foo(function() { function inner() { arguments; } return 1; });", "foo(() => { function inner() { arguments; } return 1; });", nil, 1),

			// ---- Dimension 4: local declaration named `arguments` shadows the implicit arguments binding ----
			invalidCase("foo(function() { function arguments() {} return arguments; });", "foo(() => { function arguments() {} return arguments; });", nil, 1),

			// ---- Dimension 4: catch binding named `arguments` is local, not the callback's implicit arguments object ----
			invalidCase("foo(function() { try { throw 1; } catch (arguments) { return arguments; } });", "foo(() => { try { throw 1; } catch (arguments) { return arguments; } });", nil, 1),
			invalidCase("foo(function() { try {} catch (arguments) { return arguments; } });", "foo(() => { try {} catch (arguments) { return arguments; } });", nil, 1),

			// ---- Dimension 4: block/loop/function-scoped `arguments` bindings shadow the callback's implicit arguments ----
			invalidCase("foo(function() { for (let arguments of xs) { use(arguments); } });", "foo(() => { for (let arguments of xs) { use(arguments); } });", nil, 1),
			invalidCase("foo(function() { { const arguments = 1; return arguments; } });", "foo(() => { { const arguments = 1; return arguments; } });", nil, 1),
			invalidCase("foo(function() { { var arguments = 1; } return arguments; });", "foo(() => { { var arguments = 1; } return arguments; });", nil, 1),
			invalidCase("foo(function() { const arguments = 1; return arguments; });", "foo(() => { const arguments = 1; return arguments; });", nil, 1),
			invalidCase("foo(function() { class arguments {} return arguments; });", "foo(() => { class arguments {} return arguments; });", nil, 1),

			// ---- Dimension 4: nested method `this` must not block the outer callback report ----
			invalidCase("foo(function() { return { m() { return this.x; } }; });", "foo(() => { return { m() { return this.x; } }; });", nil, 1),

			// ---- Dimension 4: member/access key forms are N/A; keys inside the callback do not affect matching ----
			invalidCase("foo(function() { return { ['x']: 1, '#x': 2 }; });", "foo(() => { return { ['x']: 1, '#x': 2 }; });", nil, 1),

			// ---- Dimension 4: graceful degradation for body-absent TS declarations inside callbacks ----
			invalidCase("foo(function() { declare function nested(): void; });", "foo(() => { declare function nested(): void; });", nil, 1),

			// ---- Dimension 4: empty arguments list ----
			invalidCase("new Foo(function() {});", "new Foo((() => {}));", nil, 1),

			// ---- Real-user: Promise callback ----
			invalidCase("Promise.resolve(1).then(function(value) { return value + 1; });", "Promise.resolve(1).then((value) => { return value + 1; });", nil, 1),

			// ---- Real-user: Array callback with bare object options uses ESLint defaults ----
			invalidCase("items.forEach(function(item) { item.save(); });", "items.forEach((item) => { item.save(); });", map[string]any{}, 1),

			// ---- Real-user: timer callback with lexical `this` binding ----
			invalidCase("setTimeout(function() { this.flush(); }.bind(this), 0);", "setTimeout(() => { this.flush(); }, 0);", nil, 1),

			// ---- Real-user: async task callback ----
			invalidCase("queueMicrotask(async function() { await flush(); });", "queueMicrotask(async () => { await flush(); });", nil, 1),

			// ---- Real-user: new Promise executor keeps upstream's parenthesized arrow fix ----
			invalidCase("new Promise(function(resolve, reject) { resolve(reject); });", "new Promise(((resolve, reject) => { resolve(reject); }));", nil, 1),

			// ---- Real-user: #16718 Allman-style body with a named callback ----
			invalidCase(`
            test(
                function named()
                { return 1; }
            );
            `, `
            test(
                () =>
                { return 1; }
            );
            `, nil, 1),

			// ---- Real-user: #16718 Allman-style body with parameter comment ----
			invalidCase(`
            queue.push(
                function (
                    value
                ) // keep parameter layout
                { return value; }
            );
            `, `
            queue.push(
                (
                    value
                ) => // keep parameter layout
                { return value; }
            );
            `, nil, 1),

			// Locks in upstream getCallbackInfo LogicalExpression arm.
			invalidCase("foo(left && function() {});", "foo(left && (() => {}));", nil, 1),

			// Locks in upstream getCallbackInfo ConditionalExpression arm.
			invalidCase("foo(cond ? noop : function() {});", "foo(cond ? noop : () => {});", nil, 1),

			// Locks in upstream FunctionExpression:exit arm 5: allowUnboundThis=false reports unbound `this` but emits no fix.
			invalidCase("foo(function() { return this.value; });", "", disallowUnboundThisMap, 1),

			// ---- Real-user: dynamic `this` callbacks report without fix when allowUnboundThis=false ----
			invalidCase("button.addEventListener('click', function(event) { this.disabled = event.defaultPrevented; });", "", disallowUnboundThisMap, 1),

			// Locks in upstream FunctionExpression:exit arm 5: `this` in default params is also unbound callback `this`.
			invalidCase("foo(function(a = this.value) {});", "", disallowUnboundThisMap, 1),

			// Locks in upstream FunctionExpression:exit arm 5: `this` in computed method names is outer callback `this`.
			invalidCase("foo(function() { class C { [this.key]() {} } });", "", disallowUnboundThisMap, 1),

			// Locks in upstream fix arm: duplicate simple params report but are not fixed.
			invalidCase("foo(function(a, a) { return a; });", "", nil, 1),

			// Locks in upstream fix arm: `.bind(this)` containing comments reports but is not fixed.
			invalidCase("foo(function() { return this; }.bind(/* keep */ this));", "", nil, 1),

			// ---- Bug fix: token lookup before body must not be fooled by `//` in strings or `/*` inside block comments ----
			invalidCase(`foo("http://example.com", function() { return 1; });`, `foo("http://example.com", () => { return 1; });`, nil, 1),
			invalidCase(`foo(function() /* /* c */ { return 1; });`, `foo(() => /* /* c */ { return 1; });`, nil, 1),
			invalidCase(`foo(function(x = "a//b") { return x; });`, `foo((x = "a//b") => { return x; });`, nil, 1),
			invalidCase(`foo(function(x = "/*") /* /* c */ { return x; });`, `foo((x = "/*") => /* /* c */ { return x; });`, nil, 1),
			invalidCase(`foo(function(): "a//b" { return "a//b"; });`, `foo((): "a//b" => { return "a//b"; });`, nil, 1),
			invalidCase("foo(function() /* a */ /* b */ // c\n { return 1; });", "foo(() => /* a */ /* b */ // c\n { return 1; });", nil, 1),

			// ---- Bug fix: preserve generic type parameters and disambiguate `<T>` in TSX ----
			invalidCase(`foo(function<T>(x: T): T { return x; });`, `foo(<T>(x: T): T => { return x; });`, nil, 1),
			invalidCase(`foo(function<T extends () => void>(x: T) { return x; });`, `foo(<T extends () => void>(x: T) => { return x; });`, nil, 1),
			invalidCase(`foo(function named<T extends () => void>(x: T) { return x; });`, `foo(<T extends () => void>(x: T) => { return x; });`, nil, 1),
			invalidCase(`foo(function /* c */ <T>(x: T) { return x; });`, `foo( /* c */ <T>(x: T) => { return x; });`, nil, 1),
			invalidCase(`foo(async function<T>(x: T) { return x; });`, `foo(async <T>(x: T) => { return x; });`, nil, 1),
			invalidCase("foo(async function\n<T>(x: T) { return x; });", "", nil, 1),
			invalidCase(`foo(function<T>() { return this; }.bind(this));`, `foo(<T>() => { return this; });`, nil, 1),
			invalidCase(`new Promise(function<T>(resolve) {});`, `new Promise((<T>(resolve) => {}));`, nil, 1),
			{
				Code:   `foo(function<T>(x: T): T { return x; });`,
				Output: []string{`foo(<T,>(x: T): T => { return x; });`},
				Tsx:    true,
				Errors: preferArrowErrors(`foo(function<T>(x: T): T { return x; });`, 1),
			},
			{
				Code:   `foo(function<const T>(x: T) { return x; });`,
				Output: []string{`foo(<const T,>(x: T) => { return x; });`},
				Tsx:    true,
				Errors: preferArrowErrors(`foo(function<const T>(x: T) { return x; });`, 1),
			},
			{
				Code:   `foo(async function<T>(x: T) { return x; });`,
				Output: []string{`foo(async <T,>(x: T) => { return x; });`},
				Tsx:    true,
				Errors: preferArrowErrors(`foo(async function<T>(x: T) { return x; });`, 1),
			},
			{
				Code:   `foo(function<T /* c */>(x: T) { return x; });`,
				Output: []string{`foo(<T, /* c */>(x: T) => { return x; });`},
				Tsx:    true,
				Errors: preferArrowErrors(`foo(function<T /* c */>(x: T) { return x; });`, 1),
			},
			{
				Code:   `foo(function<T,>(x: T) { return x; });`,
				Output: []string{`foo(<T,>(x: T) => { return x; });`},
				Tsx:    true,
				Errors: preferArrowErrors(`foo(function<T,>(x: T) { return x; });`, 1),
			},
			{
				Code:   `foo(function<T extends () => void>(x: T) { return x; });`,
				Output: []string{`foo(<T extends () => void>(x: T) => { return x; });`},
				Tsx:    true,
				Errors: preferArrowErrors(`foo(function<T extends () => void>(x: T) { return x; });`, 1),
			},
			{
				Code:   `foo(function<T = string>(x: T) { return x; });`,
				Output: []string{`foo(<T = string>(x: T) => { return x; });`},
				Tsx:    true,
				Errors: preferArrowErrors(`foo(function<T = string>(x: T) { return x; });`, 1),
			},
			{
				Code:   `foo(function<T, U>(x: T, y: U) { return x; });`,
				Output: []string{`foo(<T, U>(x: T, y: U) => { return x; });`},
				Tsx:    true,
				Errors: preferArrowErrors(`foo(function<T, U>(x: T, y: U) { return x; });`, 1),
			},
			// ---- Bug fix: avoid TS7060 reserved arrow type parameter syntax in `.mts`/`.cts` ----
			{
				Code:     `foo(function<T>(x: T): T { return x; });`,
				FileName: "sample.mts",
				Output:   []string{`foo(<T,>(x: T): T => { return x; });`},
				Errors:   preferArrowErrors(`foo(function<T>(x: T): T { return x; });`, 1),
			},
			{
				Code:     `foo(function<T>(x: T): T { return x; });`,
				FileName: "sample.cts",
				Output:   []string{`foo(<T,>(x: T): T => { return x; });`},
				Errors:   preferArrowErrors(`foo(function<T>(x: T): T { return x; });`, 1),
			},
			{
				Code:     `foo(function<T = unknown>(x: T): T { return x; });`,
				FileName: "sample.mts",
				Output:   []string{`foo(<T = unknown,>(x: T): T => { return x; });`},
				Errors:   preferArrowErrors(`foo(function<T = unknown>(x: T): T { return x; });`, 1),
			},
			{
				Code:     `foo(function<T = unknown>(x: T): T { return x; });`,
				FileName: "sample.cts",
				Output:   []string{`foo(<T = unknown,>(x: T): T => { return x; });`},
				Errors:   preferArrowErrors(`foo(function<T = unknown>(x: T): T { return x; });`, 1),
			},
			{
				Code:     `foo(function<const T>(x: T) { return x; });`,
				FileName: "sample.mts",
				Output:   []string{`foo(<const T,>(x: T) => { return x; });`},
				Errors:   preferArrowErrors(`foo(function<const T>(x: T) { return x; });`, 1),
			},
			{
				Code:     `foo(function<T extends unknown>(x: T): T { return x; });`,
				FileName: "sample.mts",
				Output:   []string{`foo(<T extends unknown>(x: T): T => { return x; });`},
				Errors:   preferArrowErrors(`foo(function<T extends unknown>(x: T): T { return x; });`, 1),
			},
			{
				Code:     `foo(function<T,>(x: T): T { return x; });`,
				FileName: "sample.cts",
				Output:   []string{`foo(<T,>(x: T): T => { return x; });`},
				Errors:   preferArrowErrors(`foo(function<T,>(x: T): T { return x; });`, 1),
			},
			{
				Code:     `foo(function<T, U>(x: T, y: U) { return x; });`,
				FileName: "sample.mts",
				Output:   []string{`foo(<T, U>(x: T, y: U) => { return x; });`},
				Errors:   preferArrowErrors(`foo(function<T, U>(x: T, y: U) { return x; });`, 1),
			},
		},
	)
}

func TestPreferArrowCallbackEditDemand(t *testing.T) {
	t.Parallel()

	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/edit-demand.ts",
		PathKey:  "/edit-demand.ts",
	}, `items.map(function(value) { return value + 1; });`, core.ScriptKindTS)
	var functionNode *ast.Node
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node.Kind == ast.KindFunctionExpression {
			functionNode = node
			return true
		}
		return node.ForEachChild(visit)
	}
	sourceFile.AsNode().ForEachChild(visit)
	if functionNode == nil {
		t.Fatal("fixture has no function expression")
	}

	run := func(demand rule.EditDemand) rule.RuleDiagnostic {
		t.Helper()

		comments := ruleruntime.NewCommentStore(sourceFile)
		var diagnostics []rule.RuleDiagnostic
		ctx := rule.RuleContext{
			SourceFile:     sourceFile,
			Comments:       comments,
			DisableManager: ruleruntime.NewDisableManager(sourceFile, comments),
		}.WithDiagnosticConsumer(PreferArrowCallbackRule.Name, rule.SeverityError, rule.DiagnosticConsumer{
			Demand: demand,
			Report: func(diagnostic rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, diagnostic)
			},
		})
		listener := PreferArrowCallbackRule.Run(ctx, nil)[ast.KindFunctionExpression]
		listener(functionNode)
		if len(diagnostics) != 1 {
			t.Fatalf("demand %d: diagnostics = %d, want 1", demand, len(diagnostics))
		}
		return diagnostics[0]
	}

	diagnosticsOnly := run(rule.EditDemandNone)
	autofixOnly := run(rule.EditDemandAutofix)
	suggestionOnly := run(rule.EditDemandSuggestion)
	allEdits := run(rule.EditDemandAll)

	withoutEdits := func(diagnostic rule.RuleDiagnostic) rule.RuleDiagnostic {
		diagnostic.FixesPtr = nil
		diagnostic.Suggestions = nil
		return diagnostic
	}
	for demand, diagnostic := range map[rule.EditDemand]rule.RuleDiagnostic{
		rule.EditDemandNone:       diagnosticsOnly,
		rule.EditDemandAutofix:    autofixOnly,
		rule.EditDemandSuggestion: suggestionOnly,
	} {
		if got, want := withoutEdits(diagnostic), withoutEdits(allEdits); !reflect.DeepEqual(got, want) {
			t.Errorf("demand %d changed diagnostic identity:\ngot  %#v\nwant %#v", demand, got, want)
		}
	}
	if diagnosticsOnly.FixesPtr != nil || suggestionOnly.FixesPtr != nil {
		t.Fatal("non-autofix demand materialized fixes")
	}
	if autofixOnly.FixesPtr == nil || !reflect.DeepEqual(autofixOnly.FixesPtr, allEdits.FixesPtr) {
		t.Fatal("autofix and all-edits demands produced different fixes")
	}
	if fixes := *allEdits.FixesPtr; len(fixes) == 0 {
		t.Fatal("all-edits demand produced no fixes")
	}
	for _, diagnostic := range []rule.RuleDiagnostic{diagnosticsOnly, autofixOnly, suggestionOnly, allEdits} {
		if diagnostic.Suggestions != nil {
			t.Fatal("autofix-only rule materialized suggestions")
		}
	}
}

func TestPreferArrowCallbackGatingAndNilGuards(t *testing.T) {
	noFnSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/no_fn.ts",
		PathKey:  "/no_fn.ts",
	}, `foo(() => 1); class C { bar() {} }`, core.ScriptKindTS)
	noFnCtx := (rule.RuleContext{SourceFile: noFnSF}).WithReporter("prefer-arrow-callback", rule.SeverityError, func(rule.RuleDiagnostic) {})
	if listeners := PreferArrowCallbackRule.Run(noFnCtx, nil); len(listeners) != 0 {
		t.Fatalf("file without function registered %d listeners, want 0", len(listeners))
	}

	withFnSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/with_fn.ts",
		PathKey:  "/with_fn.ts",
	}, `foo(function() {});`, core.ScriptKindTS)
	withFnCtx := (rule.RuleContext{SourceFile: withFnSF}).WithReporter("prefer-arrow-callback", rule.SeverityError, func(rule.RuleDiagnostic) {})
	if listeners := PreferArrowCallbackRule.Run(withFnCtx, nil); len(listeners) == 0 {
		t.Fatal("file with function registered 0 listeners")
	}

	// Nil argument in CallExpression.Arguments must not panic in callHasSingleThisArg.
	factory := ast.NewNodeFactory(ast.NodeFactoryHooks{})
	callWithNilArg := factory.NewCallExpression(
		factory.NewIdentifier("bind"),
		nil,
		nil,
		factory.NewNodeList([]*ast.Node{nil}),
		ast.NodeFlagsNone,
	)
	if callHasSingleThisArg(callWithNilArg) {
		t.Fatal("callHasSingleThisArg(nil arg) = true, want false")
	}

	// ParenthesizedExpression wrapping nil Expression must not panic either.
	emptyParen := factory.NewParenthesizedExpression(nil)
	callWithNilParenArg := factory.NewCallExpression(
		factory.NewIdentifier("bind"),
		nil,
		nil,
		factory.NewNodeList([]*ast.Node{emptyParen}),
		ast.NodeFlagsNone,
	)
	if callHasSingleThisArg(callWithNilParenArg) {
		t.Fatal("callHasSingleThisArg(nil paren arg) = true, want false")
	}

	// bindMemberDirectlyWrapsNode with nil or empty-paren receiver must not panic.
	fnExpr := factory.NewFunctionExpression(nil, nil, nil, nil, nil, nil, nil, nil)
	memberWithNilExpr := factory.NewPropertyAccessExpression(nil, nil, factory.NewIdentifier("bind"), ast.NodeFlagsNone)
	if bindMemberDirectlyWrapsNode(memberWithNilExpr, fnExpr) {
		t.Fatal("bindMemberDirectlyWrapsNode(nil expr) = true, want false")
	}
	memberWithEmptyParen := factory.NewPropertyAccessExpression(emptyParen, nil, factory.NewIdentifier("bind"), ast.NodeFlagsNone)
	if bindMemberDirectlyWrapsNode(memberWithEmptyParen, fnExpr) {
		t.Fatal("bindMemberDirectlyWrapsNode(emptyParen) = true, want false")
	}
}

func TestPreferArrowCallbackArgumentsScopingUntyped(t *testing.T) {
	t.Parallel()

	runUntyped := func(code string) int {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/untyped.ts",
			PathKey:  "/untyped.ts",
		}, code, core.ScriptKindTS)
		comments := ruleruntime.NewCommentStore(sf)
		count := 0
		ctx := (rule.RuleContext{
			SourceFile:     sf,
			Comments:       comments,
			DisableManager: ruleruntime.NewDisableManager(sf, comments),
		}).WithFileCache(rule.NewFileCache()).WithReporter(PreferArrowCallbackRule.Name, rule.SeverityError, func(rule.RuleDiagnostic) {
			count++
		})
		listeners := PreferArrowCallbackRule.Run(ctx, nil)
		if len(listeners) == 0 {
			return 0
		}
		var walk func(*ast.Node) bool
		walk = func(n *ast.Node) bool {
			if fn := listeners[n.Kind]; fn != nil {
				fn(n)
			}
			return n.ForEachChild(walk)
		}
		walk(sf.AsNode())
		return count
	}

	tests := []struct {
		code string
		want int
	}{
		// Outer `arguments` still reads the callback's own implicit `arguments`.
		{`foo(function() { { const arguments = 1; } return arguments; });`, 0},
		{`foo(function() { arguments; { const arguments = 1; } });`, 0},
		{`foo(function() { if (cond) { const arguments = 1; use(arguments); } return arguments; });`, 0},
		{`foo(function() { try {} catch (arguments) { use(arguments); } return arguments; });`, 0},
		{`foo(function() { for (let arguments of xs) { use(arguments); } return arguments; });`, 0},
		{`foo(function(a = arguments[0]) { const arguments = 1; });`, 0},
		{`foo(function() { return (() => arguments)(); });`, 0},
		{`foo(function() { type arguments = number; return arguments; });`, 0},
		{`foo(function() { class C { [arguments[0]]() {} } });`, 0},
		{`foo(function() { class C { @dec(arguments) m() {} } });`, 0},
		// Shadowed or inner-function `arguments` does not read the callback's own implicit `arguments`.
		{`foo(function() { try {} catch (arguments) { return arguments; } });`, 1},
		{`foo(function() { for (let arguments of xs) { use(arguments); } });`, 1},
		{`foo(function() { { const arguments = 1; return arguments; } });`, 1},
		{`foo(function() { { var arguments = 1; } return arguments; });`, 1},
		{`foo(function(arguments) { return arguments; });`, 1},
		{`foo(function() { function arguments() {} return arguments; });`, 1},
		{`foo(function() { class arguments {} return arguments; });`, 1},
		{`foo(function() { function inner() { return arguments; } return inner; });`, 1},
		{`foo(function() { const o = { arguments: 1 }; return o.arguments; });`, 1},
	}

	for _, tc := range tests {
		if got := runUntyped(tc.code); got != tc.want {
			t.Errorf("untyped %s: got %d diagnostics, want %d", tc.code, got, tc.want)
		}
	}
}
