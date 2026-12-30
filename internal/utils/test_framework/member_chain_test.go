package test_framework

import (
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
)

func parseFirstCall(t *testing.T, code string) (*ast.SourceFile, *ast.Node) {
	t.Helper()
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, code, core.ScriptKindTS)

	call := findFirstNodeOfKind(sourceFile, ast.KindCallExpression)
	if call == nil {
		t.Fatalf("no call expression in %q", code)
	}
	return sourceFile, call
}

// parseFirstNodeOfKind returns the first node of kind in traversal order, so
// nested constructs resolve to the outermost one.
func parseFirstNodeOfKind(t *testing.T, code string, kind ast.Kind) *ast.Node {
	t.Helper()
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, code, core.ScriptKindTS)

	node := findFirstNodeOfKind(sourceFile, kind)
	if node == nil {
		t.Fatalf("no %v node in %q", kind, code)
	}
	return node
}

func findFirstNodeOfKind(sourceFile *ast.SourceFile, kind ast.Kind) *ast.Node {
	var found *ast.Node
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node.Kind == kind {
			found = node
			return true
		}
		return node.ForEachChild(visit)
	}
	sourceFile.AsNode().ForEachChild(visit)
	return found
}

func TestGetMemberEntries(t *testing.T) {
	tests := []struct {
		code      string
		wantNames []string
	}{
		{
			code:      "describe.only()",
			wantNames: []string{"describe", "only"},
		},
		{
			code:      `describe[ "only" ]("math", () => {})`,
			wantNames: []string{"describe", "only"},
		},
		{
			code:      "describe[\n  \"only\"\n](\"math\", () => {})",
			wantNames: []string{"describe", "only"},
		},
		{
			code:      "test.concurrent.only()",
			wantNames: []string{"test", "concurrent", "only"},
		},
	}

	for _, test := range tests {
		t.Run(test.code, func(t *testing.T) {
			_, call := parseFirstCall(t, test.code)
			entries := GetMemberEntries(call)
			names := make([]string, len(entries))
			for i, entry := range entries {
				names[i] = entry.Name
			}
			if !slices.Equal(names, test.wantNames) {
				t.Fatalf("member names = %v, want %v", names, test.wantNames)
			}
		})
	}
}

func TestGetMemberEntriesTaggedTemplates(t *testing.T) {
	bareTag := parseFirstNodeOfKind(t, "expect.any`foo`", ast.KindTaggedTemplateExpression)
	entries := GetMemberEntries(bareTag)
	if len(entries) != 2 || entries[0].Name != "expect" || entries[1].Name != "any" ||
		entries[0].TaggedTemplate != nil || entries[1].TaggedTemplate != bareTag || entries[1].Call != nil {
		t.Fatalf("GetMemberEntries(expect.any`foo`) = %#v", entries)
	}

	_, taggedExpect := parseFirstCall(t, "expect`hello`.toHaveLength(1)")
	entries = GetMemberEntries(taggedExpect)
	if len(entries) != 2 || entries[0].Name != "expect" || entries[0].TaggedTemplate == nil || entries[0].Call != nil ||
		entries[1].Name != "toHaveLength" || entries[1].TaggedTemplate != nil || entries[1].Call != taggedExpect {
		t.Fatalf("GetMemberEntries(expect`hello`.toHaveLength(1)) = %#v", entries)
	}

	_, taggedEach := parseFirstCall(t, "it.each`table`('name', () => {})")
	entries = GetMemberEntries(taggedEach)
	if len(entries) != 2 || entries[0].Name != "it" || entries[1].Name != "each" ||
		entries[1].TaggedTemplate == nil || entries[1].Call != taggedEach {
		t.Fatalf("GetMemberEntries(it.each`table`(...)) = %#v", entries)
	}

	// Chained calls keep the member's direct call rather than overwriting it
	// with the outer call, while still preserving the full chain for factories
	// such as `test.each(cases)(...)`.
	_, chainedOuter := parseFirstCall(t, "expect(a > b).toBe(true)(false)")
	entries = GetMemberEntries(chainedOuter)
	if len(entries) != 2 || entries[1].Name != "toBe" || entries[1].Call == nil || entries[1].Call == chainedOuter ||
		entries[1].Call != chainedOuter.AsCallExpression().Expression {
		t.Fatalf("GetMemberEntries(expect(a > b).toBe(true)(false)) = %#v", entries)
	}
	_, eachOuter := parseFirstCall(t, "test.each(cases)('name', () => {})")
	entries = GetMemberEntries(eachOuter)
	if len(entries) != 2 || entries[0].Name != "test" || entries[1].Name != "each" ||
		entries[1].Call != eachOuter.AsCallExpression().Expression {
		t.Fatalf("GetMemberEntries(test.each(cases)(...)) = %#v", entries)
	}

	rejected := []string{
		"expect(1)`foo`()",
		"expect(a > b).toBe(true)`foo`()",
		"expect(a > b).toBe(1)`foo`()(true)",
		"expect(a > b)`foo`.toBe(true)",
		"expect(a > b)`foo`().toBe(true)",
		"expect(a > b).not`foo`.toBe(true)",
		"expect(a > b)`foo`.not.toBe(true)",
		"expect(a > b)`foo`['toBe'](true)",
		"expect`foo`().toBe(true)",
		"it.each`table`('name', () => {})()",
		"it.each`a``b`('name', () => {})",
	}
	for _, code := range rejected {
		t.Run(code, func(t *testing.T) {
			_, call := parseFirstCall(t, code)
			if entries := GetMemberEntries(call); len(entries) != 0 {
				t.Fatalf("GetMemberEntries(%s) = %#v, want nil", code, entries)
			}
		})
	}
}

func TestGetMemberEntriesRejectsDynamicElementAccess(t *testing.T) {
	_, call := parseFirstCall(t, "describe[getMode()]()")
	if entries := GetMemberEntries(call); entries != nil {
		t.Fatalf("dynamic element access entries = %#v, want nil", entries)
	}
}

func TestGetMemberEntriesRejectsNonIdentifierRoots(t *testing.T) {
	cases := []string{
		`/a/.test(text)`,
		`(/a/).test(text)`,
		`/a/["test"](text)`,
		`new RegExp("a").test(text)`,
		`this.test()`,
		`class C extends Base { m() { super.test(); } }`,
		`({ test() {} }).test()`,
		`[].describe()`,
		`"something".describe()`,
		"``.test()",
		`(a || b).test()`,
		`(cond ? a : b).test()`,
		`patterns[0].test(text)`,
		`map[getKey()].test(text)`,
		`a[""].test(text)`,
		`re!.test(text)`,
		`(re as RegExp).test(text)`,
		`import.meta.rstest.expect(1).toBe(1)`,
		`(/a/)().test(text)`,
		`this.expect(1).toBe(2)`,
	}
	for _, code := range cases {
		t.Run(code, func(t *testing.T) {
			_, call := parseFirstCall(t, code)
			if entries := GetMemberEntries(call); len(entries) != 0 {
				t.Fatalf("GetMemberEntries(%s) = %#v, want nil", code, entries)
			}
		})
	}
}

func TestGetMemberEntriesFromRoot(t *testing.T) {
	matchImportMetaRstest := func(node *ast.Node) (MemberEntry, bool) {
		node = ast.SkipParentheses(node)
		if node == nil || node.Kind != ast.KindPropertyAccessExpression {
			return MemberEntry{}, false
		}
		prop := node.AsPropertyAccessExpression()
		if prop.Name() == nil || prop.Name().Text() != "rstest" {
			return MemberEntry{}, false
		}
		expr := ast.SkipParentheses(prop.Expression)
		if expr == nil || expr.Kind != ast.KindMetaProperty {
			return MemberEntry{}, false
		}
		return MemberEntry{Name: "rstest", Node: prop.Name()}, true
	}

	_, call := parseFirstCall(t, `import.meta.rstest.expect(1).toBe(1)`)
	entries := GetMemberEntriesFromRoot(call, false, matchImportMetaRstest)
	if got := JoinMemberEntries(entries); got != "rstest.expect.toBe" {
		t.Fatalf("GetMemberEntriesFromRoot = %q, want %q", got, "rstest.expect.toBe")
	}

	for _, code := range []string{
		`import.meta.other.rstest.expect(1).toBe(1)`,
		`expect(1).toBe(1)`,
		`(import.meta.rstest.expect(1) as any).resolves.toBe(1)`,
	} {
		_, c := parseFirstCall(t, code)
		if got := GetMemberEntriesFromRoot(c, false, matchImportMetaRstest); len(got) != 0 {
			t.Fatalf("GetMemberEntriesFromRoot(%s, false) = %#v, want nil", code, got)
		}
	}

	_, wrapped := parseFirstCall(t, `(import.meta.rstest.expect(1) as any).resolves.toBe(1)`)
	entries = GetMemberEntriesFromRoot(wrapped, true, matchImportMetaRstest)
	if got := JoinMemberEntries(entries); got != "rstest.expect.resolves.toBe" {
		t.Fatalf("GetMemberEntriesFromRoot(wrapped, true) = %q, want %q", got, "rstest.expect.resolves.toBe")
	}

	if got := GetMemberEntriesFromRoot(call, false, func(n *ast.Node) (MemberEntry, bool) {
		return MemberEntry{Name: "", Node: n}, true
	}); len(got) != 0 {
		t.Fatalf("empty root name entries = %#v, want nil", got)
	}
	if got := GetMemberEntriesFromRoot(call, false, func(*ast.Node) (MemberEntry, bool) {
		return MemberEntry{Name: "rstest", Node: nil}, true
	}); len(got) != 0 {
		t.Fatalf("nil root node entries = %#v, want nil", got)
	}

	_, identCall := parseFirstCall(t, `expect(1).toBe(1)`)
	if got := JoinMemberEntries(GetMemberEntriesFromRoot(identCall, false, nil)); got != "expect.toBe" {
		t.Fatalf("GetMemberEntriesFromRoot(nil matcher) = %q, want %q", got, "expect.toBe")
	}
}

func TestAccessorPropertyAndName(t *testing.T) {
	tests := []struct {
		code     string
		wantName string
		wantKind ast.Kind
	}{
		{`a.then()`, "then", ast.KindIdentifier},
		{`(a.then)()`, "then", ast.KindIdentifier},
		{`a["then"]()`, "then", ast.KindStringLiteral},
		{"a[`catch`]()", "catch", ast.KindNoSubstitutionTemplateLiteral},
		{`a[("then")]()`, "then", ast.KindStringLiteral},
		{`a[key]()`, "key", ast.KindIdentifier},
		{`a[0]()`, "", ast.KindNumericLiteral},
		{`a[getKey()]()`, "", ast.KindCallExpression},
	}
	for _, test := range tests {
		t.Run(test.code, func(t *testing.T) {
			_, call := parseFirstCall(t, test.code)
			propNode, name := AccessorPropertyAndName(call.AsCallExpression().Expression)
			if propNode == nil || propNode.Kind != test.wantKind || name != test.wantName {
				t.Fatalf("AccessorPropertyAndName(%s) = (%v, %q), want (%v, %q)", test.code, propNode, name, test.wantKind, test.wantName)
			}
		})
	}
	_, bareCall := parseFirstCall(t, `a()`)
	if propNode, name := AccessorPropertyAndName(bareCall.AsCallExpression().Expression); propNode != nil || name != "" {
		t.Fatalf("AccessorPropertyAndName(identifier) = (%v, %q), want (nil, \"\")", propNode, name)
	}
	if propNode, name := AccessorPropertyAndName(nil); propNode != nil || name != "" {
		t.Fatalf("AccessorPropertyAndName(nil) = (%v, %q), want (nil, \"\")", propNode, name)
	}
}

func TestMemberChainTransparentExpressionPolicy(t *testing.T) {
	tests := []string{
		`(expect(value) as any).resolves.toBe(1)`,
		`(<any>expect(value)).resolves.toBe(1)`,
		`(expect(value) satisfies unknown).resolves.toBe(1)`,
		`expect(value)!.resolves.toBe(1)`,
		`(((expect(value) as any)!) satisfies unknown).resolves.toBe(1)`,
	}
	for _, code := range tests {
		t.Run(code, func(t *testing.T) {
			_, call := parseFirstCall(t, code)
			if entries := GetMemberEntries(call); len(entries) != 0 {
				t.Fatalf("default member entries = %#v, want nil past transparent wrapper", entries)
			}
			entries := GetMemberEntriesThroughTransparentExpressions(call)
			names := make([]string, len(entries))
			for i, entry := range entries {
				names[i] = entry.Name
			}
			want := []string{"expect", "resolves", "toBe"}
			if !slices.Equal(names, want) {
				t.Fatalf("transparent member names = %v, want %v", names, want)
			}

			root := ResolveFirstIdentifierThroughTransparentExpressions(call.AsCallExpression().Expression)
			if root == nil || root.Kind != ast.KindIdentifier || root.AsIdentifier().Text != "expect" {
				t.Fatalf("transparent first identifier = %#v, want expect", root)
			}
		})
	}
}

func TestTransparentTraversalDoesNotCrossNonReceiverPositions(t *testing.T) {
	tests := []struct {
		code string
		want string
	}{
		{`consume(expect(value) as any)`, "consume"},
		{`receiver[expect(value) as any]()`, "receiver"},
	}
	for _, test := range tests {
		t.Run(test.code, func(t *testing.T) {
			_, call := parseFirstCall(t, test.code)
			root := ResolveFirstIdentifierThroughTransparentExpressions(call.AsCallExpression().Expression)
			if root == nil || root.Kind != ast.KindIdentifier || root.AsIdentifier().Text != test.want {
				t.Fatalf("first identifier = %#v, want %s", root, test.want)
			}
		})
	}
}

func TestResolveFirstIdentifier(t *testing.T) {
	_, call := parseFirstCall(t, "((test).each)`table`('name', () => {})")
	identifier := ResolveFirstIdentifier(call.AsCallExpression().Expression)
	if identifier == nil || identifier.Kind != ast.KindIdentifier || identifier.AsIdentifier().Text != "test" {
		t.Fatalf("first identifier = %#v, want test", identifier)
	}

	_, commaCall := parseFirstCall(t, "(ignored, test)()")
	identifier = ResolveFirstIdentifier(commaCall.AsCallExpression().Expression)
	if identifier == nil || identifier.Kind != ast.KindIdentifier || identifier.AsIdentifier().Text != "test" {
		t.Fatalf("comma expression identifier = %#v, want test", identifier)
	}

	_, logicalCall := parseFirstCall(t, "(ignored || test)()")
	if identifier := ResolveFirstIdentifier(logicalCall.AsCallExpression().Expression); identifier != nil {
		t.Fatalf("logical expression identifier = %#v, want nil", identifier)
	}

	_, missingReceiverCall := parseFirstCall(t, "().test()")
	if identifier := ResolveFirstIdentifier(missingReceiverCall.AsCallExpression().Expression); identifier != nil {
		t.Fatalf("missing receiver identifier = %#v, want nil", identifier)
	}
}

func TestCalleeChainName(t *testing.T) {
	tests := []struct {
		code string
		want string
	}{
		{`foo();`, "foo"},
		{`foo.bar();`, "foo.bar"},
		{`foo.bar.baz();`, "foo.bar.baz"},
		{`foo["bar"]();`, "foo.bar"},
		{"foo[`bar`]();", "foo.bar"},
		// Identifier keys are supported accessor names upstream, matching
		// getNodeName's treatment of computed identifier properties.
		{`foo[bar]();`, "foo.bar"},
		// Unsupported computed keys break the chain entirely.
		{`foo[bar.baz]();`, ""},
		{`foo[1]();`, ""},
		{"foo[`bar${x}`]();", ""},
		// Calls and news are peeled.
		{`foo().bar();`, "foo.bar"},
		{`new Foo().bar();`, "Foo.bar"},
		// new (require("x")).y() parses entirely as a NewExpression, so the
		// outer call has to be forced with parentheses to exercise the peel.
		{`(new (require("x")).y)();`, "require.y"},
		// Parentheses and optional chaining.
		{`(foo.bar)();`, "foo.bar"},
		{`foo?.bar();`, "foo.bar"},
		// Tagged templates resolve through their tag.
		{"foo.bar`x`();", "foo.bar"},
		// A non-identifier root or incomplete property access yields no name.
		{`"str".includes();`, ""},
		{`foo.();`, ""},
	}
	for _, test := range tests {
		t.Run(test.code, func(t *testing.T) {
			_, call := parseFirstCall(t, test.code)
			if got := CalleeChainName(call.AsCallExpression().Expression); got != test.want {
				t.Errorf("CalleeChainName = %q, want %q", got, test.want)
			}
		})
	}

	if got := CalleeChainName(nil); got != "" {
		t.Errorf("CalleeChainName(nil) = %q, want empty", got)
	}
}

func TestIsFunction(t *testing.T) {
	functionForms := []struct {
		name string
		code string
		kind ast.Kind
	}{
		{"function declaration", `function f() {}`, ast.KindFunctionDeclaration},
		{"function expression", `const f = function () {};`, ast.KindFunctionExpression},
		{"arrow function", `const f = () => {};`, ast.KindArrowFunction},
		{"method declaration", `class C { m() {} }`, ast.KindMethodDeclaration},
		{"constructor", `class C { constructor() {} }`, ast.KindConstructor},
		{"get accessor", `class C { get p() { return 1; } }`, ast.KindGetAccessor},
		{"set accessor", `class C { set p(v) {} }`, ast.KindSetAccessor},
	}
	for _, form := range functionForms {
		t.Run(form.name, func(t *testing.T) {
			if !IsFunction(parseFirstNodeOfKind(t, form.code, form.kind)) {
				t.Errorf("IsFunction should be true for %s", form.name)
			}
		})
	}

	nonFunctionForms := []struct {
		name string
		code string
		kind ast.Kind
	}{
		{"call expression", `f();`, ast.KindCallExpression},
		{"class declaration", `class C {}`, ast.KindClassDeclaration},
		{"identifier", `x;`, ast.KindIdentifier},
		{"property access", `a.b;`, ast.KindPropertyAccessExpression},
	}
	for _, form := range nonFunctionForms {
		t.Run(form.name, func(t *testing.T) {
			if IsFunction(parseFirstNodeOfKind(t, form.code, form.kind)) {
				t.Errorf("IsFunction should be false for %s", form.name)
			}
		})
	}

	if IsFunction(nil) {
		t.Error("IsFunction(nil) should be false")
	}
}

func TestGetMemberEntriesDeepChainAndAllocations(t *testing.T) {
	const depth = 64
	var sb strings.Builder
	sb.WriteString("root")
	want := make([]string, depth)
	want[0] = "root"
	for i := 1; i < depth; i++ {
		if i%3 == 0 {
			sb.WriteString(`["p`)
			sb.WriteString(strings.Repeat("x", i%4+1))
			sb.WriteString(`"]`)
			want[i] = "p" + strings.Repeat("x", i%4+1)
		} else {
			name := "m" + strings.Repeat("y", i%3+1)
			sb.WriteByte('.')
			sb.WriteString(name)
			want[i] = name
		}
	}
	sb.WriteString("()")

	_, call := parseFirstCall(t, sb.String())
	entries := GetMemberEntries(call)
	if len(entries) != depth {
		t.Fatalf("len(entries) = %d, want %d", len(entries), depth)
	}
	for i, name := range want {
		if entries[i].Name != name {
			t.Fatalf("entries[%d].Name = %q, want %q", i, entries[i].Name, name)
		}
	}
	if entries[depth-1].Call != call {
		t.Fatalf("last entry Call = %v, want outer call", entries[depth-1].Call)
	}

	allocs := testing.AllocsPerRun(50, func() {
		if got := GetMemberEntries(call); len(got) != depth {
			t.Fatalf("len = %d", len(got))
		}
	})
	if allocs != 1 {
		t.Fatalf("deep chain GetMemberEntries allocated %.0f times, want 1", allocs)
	}

	_, rejectedDynamic := parseFirstCall(t, "a.b.c.d.e.f.g.h[getKey()]()")
	rejectedAllocs := testing.AllocsPerRun(50, func() {
		if got := GetMemberEntries(rejectedDynamic); len(got) != 0 {
			t.Fatalf("rejected chain returned %d entries", len(got))
		}
	})
	if rejectedAllocs != 0 {
		t.Fatalf("rejected dynamic key chain allocated %.0f times, want 0", rejectedAllocs)
	}

	_, rejectedTag := parseFirstCall(t, "a.b.c().d.e`tag`()")
	if got := GetMemberEntries(rejectedTag); len(got) != 0 {
		t.Fatalf("tagged template after prior call returned %#v, want nil", got)
	}

	// If matchRoot returns an entry with Call or TaggedTemplate already set,
	// a subsequent tagged template must reject the chain just like a regular
	// prior call/tag segment.
	_, taggedAfterRoot := parseFirstCall(t, "root.each`table`('a', () => {})")
	matchRootWithCall := func(node *ast.Node) (MemberEntry, bool) {
		if node != nil && node.Kind == ast.KindIdentifier && node.AsIdentifier().Text == "root" {
			return MemberEntry{Name: "root", Node: node, Call: node}, true
		}
		return MemberEntry{}, false
	}
	if got := GetMemberEntriesFromRoot(taggedAfterRoot, false, matchRootWithCall); len(got) != 0 {
		t.Fatalf("matchRoot with pre-populated Call allowed tagged template: %#v", got)
	}
	matchRootWithTag := func(node *ast.Node) (MemberEntry, bool) {
		if node != nil && node.Kind == ast.KindIdentifier && node.AsIdentifier().Text == "root" {
			return MemberEntry{Name: "root", Node: node, TaggedTemplate: node}, true
		}
		return MemberEntry{}, false
	}
	if got := GetMemberEntriesFromRoot(taggedAfterRoot, false, matchRootWithTag); len(got) != 0 {
		t.Fatalf("matchRoot with pre-populated TaggedTemplate allowed tagged template: %#v", got)
	}
}

func TestFirstIdentifierCachePathCompressionLinear(t *testing.T) {
	t.Parallel()

	buildChainCalls := func(n int) []*ast.Node {
		code := `test("batch", () => Promise.resolve()` + strings.Repeat(`.then(() => expect(1).toBe(1))`, n) + `);`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/chain.ts",
			PathKey:  "/chain.ts",
		}, code, core.ScriptKindTS)
		var calls []*ast.Node
		var visit func(*ast.Node) bool
		visit = func(node *ast.Node) bool {
			if node.Kind == ast.KindCallExpression {
				calls = append(calls, node)
			}
			return node.ForEachChild(visit)
		}
		sf.AsNode().ForEachChild(visit)
		return calls
	}

	measureSteps := func(t *testing.T, n int, mode chainRootMode, reverse bool) int {
		t.Helper()
		calls := buildChainCalls(n)
		if reverse {
			slices.Reverse(calls)
		}
		cache := GetFirstIdentifierCache(rule.RuleContext{}.WithFileCache(rule.NewFileCache()))
		totalSteps := 0
		for _, call := range calls {
			expr := call.AsCallExpression().Expression
			got, steps := resolveChainRootCounted(expr, mode, cache, nil, nil)
			want := resolveFirstIdentifier(expr, mode == chainRootThroughTransparent)
			if mode == chainRootMemberOnly {
				want, _ = resolveChainRootCounted(expr, mode, nil, nil, nil)
			}
			if got != want {
				t.Fatalf("cached root = %v, want %v", got, want)
			}
			totalSteps += steps
		}
		return totalSteps
	}

	for _, mode := range []chainRootMode{chainRootDefault, chainRootThroughTransparent, chainRootMemberOnly} {
		for _, reverse := range []bool{false, true} {
			steps128 := measureSteps(t, 128, mode, reverse)
			steps256 := measureSteps(t, 256, mode, reverse)
			// Linear path compression visits each AST chain link O(1) times:
			// doubling n must keep steps roughly 2x (never 4x quadratic).
			if steps256 > steps128*5/2 {
				t.Fatalf("mode=%d reverse=%t non-linear chain steps: n=128 -> %d, n=256 -> %d", mode, reverse, steps128, steps256)
			}
			if steps256 > 256*10 {
				t.Fatalf("mode=%d reverse=%t excessive chain steps at n=256: %d", mode, reverse, steps256)
			}
		}
	}

	// Verify semantic boundaries across the three modes.
	_, commaCall := parseFirstCall(t, "(ignored, test)()")
	cache := &FirstIdentifierCache{}
	if got := cache.Resolve(commaCall.AsCallExpression().Expression); got == nil || got.AsIdentifier().Text != "test" {
		t.Fatalf("Resolve(comma) = %v, want test", got)
	}
	if got := cache.ResolveMemberChainRoot(commaCall.AsCallExpression().Expression); got != nil {
		t.Fatalf("ResolveMemberChainRoot(comma) = %v, want nil", got)
	}

	_, castCall := parseFirstCall(t, "(expect as any)(1)")
	if got := cache.Resolve(castCall.AsCallExpression().Expression); got != nil {
		t.Fatalf("Resolve(as) = %v, want nil", got)
	}
	if got := cache.ResolveThroughTransparentExpressions(castCall.AsCallExpression().Expression); got == nil || got.AsIdentifier().Text != "expect" {
		t.Fatalf("ResolveThroughTransparentExpressions(as) = %v, want expect", got)
	}

	// GetFirstIdentifierCache shares state across callers with the same FileCache.
	ctx := rule.RuleContext{}.WithFileCache(rule.NewFileCache())
	firstCache := GetFirstIdentifierCache(ctx)
	secondCache := GetFirstIdentifierCache(ctx)
	if firstCache != secondCache {
		t.Fatal("expected GetFirstIdentifierCache to reuse cached instance per FileCache")
	}
}

func TestResolveFirstIdentifierUncachedDeepChainZeroAllocs(t *testing.T) {
	code := `test("batch", () => Promise.resolve()` + strings.Repeat(`.then(() => expect(1).toBe(1))`, 256) + `);`
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/deep-chain.ts",
		PathKey:  "/deep-chain.ts",
	}, code, core.ScriptKindTS)

	var outerThenExpr *ast.Node
	var allCalls []*ast.Node
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node.Kind == ast.KindCallExpression {
			allCalls = append(allCalls, node)
			if outerThenExpr == nil {
				expr := node.AsCallExpression().Expression
				if expr.Kind == ast.KindPropertyAccessExpression && expr.AsPropertyAccessExpression().Name().Text() == "then" {
					outerThenExpr = expr
				}
			}
		}
		return node.ForEachChild(visit)
	}
	sf.AsNode().ForEachChild(visit)
	if outerThenExpr == nil {
		t.Fatal("failed to locate outer .then() expression")
	}

	matcher := CompileAssertMatcher([]string{"expect"})

	if allocs := testing.AllocsPerRun(10, func() {
		root := ResolveFirstIdentifier(outerThenExpr)
		if root == nil || root.AsIdentifier().Text != "Promise" {
			t.Fatalf("ResolveFirstIdentifier = %v, want Promise", root)
		}
	}); allocs != 0 {
		t.Fatalf("uncached deep ResolveFirstIdentifier allocated %.0f times, want 0", allocs)
	}

	if allocs := testing.AllocsPerRun(10, func() {
		root := ResolveFirstIdentifierThroughTransparentExpressions(outerThenExpr)
		if root == nil || root.AsIdentifier().Text != "Promise" {
			t.Fatalf("ResolveFirstIdentifierThroughTransparentExpressions = %v, want Promise", root)
		}
	}); allocs != 0 {
		t.Fatalf("uncached deep ResolveFirstIdentifierThroughTransparentExpressions allocated %.0f times, want 0", allocs)
	}

	if allocs := testing.AllocsPerRun(10, func() {
		if matcher.MayMatchCallee(outerThenExpr) {
			t.Fatal("expected Promise.resolve()...then() not to match expect")
		}
	}); allocs != 0 {
		t.Fatalf("uncached deep MayMatchCallee allocated %.0f times, want 0", allocs)
	}

	// Verify cached MayMatchCalleeWithCache matches uncached MayMatchCallee across
	// every call in the deep chain.
	cache := GetFirstIdentifierCache(rule.RuleContext{}.WithFileCache(rule.NewFileCache()))
	for _, call := range allCalls {
		expr := call.AsCallExpression().Expression
		if got, want := matcher.MayMatchCalleeWithCache(expr, cache), matcher.MayMatchCallee(expr); got != want {
			t.Fatalf("MayMatchCalleeWithCache = %t, want %t", got, want)
		}
	}
}
