package accessor

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
)

func parseBoundTS(code string) *ast.SourceFile {
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, code, core.ScriptKindTS)
	binder.BindSourceFile(sf)
	return sf
}

func parseBoundJS(code string) *ast.SourceFile {
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.js",
		PathKey:  "/test.js",
	}, code, core.ScriptKindJS)
	binder.BindSourceFile(sf)
	return sf
}

func findObjectLiterals(sf *ast.SourceFile) []*ast.Node {
	var objects []*ast.Node
	var visit func(*ast.Node)
	visit = func(n *ast.Node) {
		if n.Kind == ast.KindObjectLiteralExpression {
			objects = append(objects, n)
		}
		n.ForEachChild(func(child *ast.Node) bool {
			visit(child)
			return false
		})
	}
	visit(sf.AsNode())
	return objects
}

func TestMayHavePropertyDescriptorCallInContext(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		code string
		want bool
	}{
		{name: "plain code", code: "const x = { a: 1 };", want: false},
		{name: "create without Object or Reflect", code: "store.create(x, { a: 1 });", want: false},
		{name: "Object without descriptor method", code: "Object.keys(x);", want: false},
		{name: "Object.defineProperty", code: "Object.defineProperty(o, 'k', {});", want: true},
		{name: "Reflect.defineProperty", code: "Reflect.defineProperty(o, 'k', {});", want: true},
		{name: "Object.defineProperties", code: "Object.defineProperties(o, { k: {} });", want: true},
		{name: "Object.create", code: "Object.create(null, { k: {} });", want: true},
		// cspell:disable-next-line
		{name: "bracket template escaped", code: "Object[`define\\x50roperty`](o, 'k', {});", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf := parseBoundTS(tc.code)
			ctx := rule.RuleContext{SourceFile: sf}
			if got := MayHavePropertyDescriptorCallInContext(ctx); got != tc.want {
				t.Fatalf("MayHavePropertyDescriptorCallInContext(%q) = %v, want %v", tc.code, got, tc.want)
			}
		})
	}
}

func TestIsPropertyDescriptor(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name              string
		isJS              bool
		code              string
		langOpts          rule.LanguageOptions
		targetIndex       int // which ObjectLiteralExpression in source order to inspect
		wantSyntactic     bool
		wantRequireGlobal bool
	}{
		{
			name:              "direct Object.defineProperty",
			code:              "Object.defineProperty(o, 'x', { set(v) {} });",
			targetIndex:       0,
			wantSyntactic:     true,
			wantRequireGlobal: true,
		},
		{
			name:              "parenthesized direct descriptor",
			code:              "Object.defineProperty(o, 'x', (({ set(v) {} })));",
			targetIndex:       0,
			wantSyntactic:     true,
			wantRequireGlobal: true,
		},
		{
			name:              "parenthesized callee receiver key and descriptor",
			code:              "(Object)?.[('defineProperty')](o, 'x', ({ get() {} }));",
			targetIndex:       0,
			wantSyntactic:     true,
			wantRequireGlobal: true,
		},
		{
			name:              "parenthesized nested Object.create descriptor",
			code:              "Object.create(null, ({ x: ({ set(v) {} }) }));",
			targetIndex:       1, // inner descriptor
			wantSyntactic:     true,
			wantRequireGlobal: true,
		},
		{
			name:              "parenthesized nested Object.defineProperties descriptor",
			code:              "Object.defineProperties(o, ({ x: ({ get() {} }) }));",
			targetIndex:       1,
			wantSyntactic:     true,
			wantRequireGlobal: true,
		},
		{
			name:              "outer map of Object.create is not itself a descriptor",
			code:              "Object.create(null, ({ x: ({ set(v) {} }) }));",
			targetIndex:       0,
			wantSyntactic:     false,
			wantRequireGlobal: false,
		},
		{
			name:              "shadowed Object",
			code:              "function f(Object: any) { Object.defineProperty(o, 'x', { set(v) {} }); }",
			targetIndex:       0,
			wantSyntactic:     true,
			wantRequireGlobal: false,
		},
		{
			name:              "Reflect unavailable in ES5",
			code:              "Reflect.defineProperty(o, 'x', { set(v) {} });",
			langOpts:          rule.LanguageOptions{ECMAVersion: 5},
			targetIndex:       0,
			wantSyntactic:     true,
			wantRequireGlobal: false,
		},
		{
			name:              "wrong argument index",
			code:              "Object.defineProperty({ set(v) {} }, 'x', {});",
			targetIndex:       0,
			wantSyntactic:     false,
			wantRequireGlobal: false,
		},
		{
			name:              "JS JSDoc @type cast on direct descriptor",
			isJS:              true,
			code:              "Object.defineProperty(o, 'x', /** @type {any} */ ({ set(v) {} }));",
			targetIndex:       0,
			wantSyntactic:     true,
			wantRequireGlobal: true,
		},
		{
			name:              "JS JSDoc @satisfies cast on nested descriptor and map",
			isJS:              true,
			code:              "Object.create(null, /** @type {any} */ ({ x: /** @satisfies {PropertyDescriptor} */ ({ set(v) {} }) }));",
			targetIndex:       1,
			wantSyntactic:     true,
			wantRequireGlobal: true,
		},
		{
			name:              "authored TS as-expression is not unwrapped",
			code:              "Object.defineProperty(o, 'x', { set(v) {} } as any);",
			targetIndex:       0,
			wantSyntactic:     false,
			wantRequireGlobal: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var sf *ast.SourceFile
			if tc.isJS {
				sf = parseBoundJS(tc.code)
			} else {
				sf = parseBoundTS(tc.code)
			}
			objects := findObjectLiterals(sf)
			if tc.targetIndex >= len(objects) {
				t.Fatalf("found %d object literals, want index %d", len(objects), tc.targetIndex)
			}
			comments := ruleruntime.NewCommentStore(sf)
			ctx := rule.RuleContext{
				SourceFile:      sf,
				Comments:        comments,
				LanguageOptions: tc.langOpts,
				Globals:         rule.NewGlobals(tc.langOpts, rule.GlobalsInit{}, nil, nil, nil),
			}
			target := objects[tc.targetIndex]
			if got := IsPropertyDescriptor(ctx, target, false); got != tc.wantSyntactic {
				t.Errorf("IsPropertyDescriptor(requireGlobal=false) = %v, want %v", got, tc.wantSyntactic)
			}
			if got := IsPropertyDescriptor(ctx, target, true); got != tc.wantRequireGlobal {
				t.Errorf("IsPropertyDescriptor(requireGlobal=true) = %v, want %v", got, tc.wantRequireGlobal)
			}
		})
	}

	if IsPropertyDescriptor(rule.RuleContext{}, nil, false) {
		t.Fatal("IsPropertyDescriptor(nil) = true, want false")
	}
}

func TestStaticGroupKeyMatchesKeysEqual(t *testing.T) {
	t.Parallel()

	code := `class C {
  get a() { return 1; }
  set "a"(v) {}
  get 1() { return 1; }
  set "1"(v) {}
  get #priv() { return 1; }
  set #\u0070riv(v) {}
  get #other() { return 1; }
  get [dyn]() { return 1; }
  set [dyn](v) {}
  get [foo + bar]() { return 1; }
}`

	for _, tc := range []struct {
		name string
		sf   *ast.SourceFile
	}{
		{name: "TS", sf: parseBoundTS(code)},
		{name: "JS", sf: parseBoundJS(code)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var accessors []*ast.Node
			var visit func(*ast.Node)
			visit = func(n *ast.Node) {
				if n.Kind == ast.KindGetAccessor || n.Kind == ast.KindSetAccessor {
					accessors = append(accessors, n)
				}
				n.ForEachChild(func(child *ast.Node) bool {
					visit(child)
					return false
				})
			}
			visit(tc.sf.AsNode())
			if len(accessors) != 10 {
				t.Fatalf("expected 10 accessors, got %d", len(accessors))
			}
			keys := make([]Key, len(accessors))
			for i, a := range accessors {
				keys[i] = MakeKey(a)
			}
			for i := range keys {
				ki, oki := keys[i].StaticGroupKey(tc.sf)
				if keys[i].Kind == KeyDynamic && oki {
					t.Errorf("dynamic key %d unexpectedly produced StaticGroupKey %+v", i, ki)
				}
				if keys[i].Kind != KeyDynamic && !oki {
					t.Errorf("non-dynamic key %d (%+v) did not produce StaticGroupKey", i, keys[i])
				}
				for j := range keys {
					kj, okj := keys[j].StaticGroupKey(tc.sf)
					want := KeysEqual(tc.sf, keys[i], keys[j])
					if oki && okj {
						if got := (ki == kj); got != want {
							t.Errorf("keys[%d] vs keys[%d]: StaticGroupKey equal=%v, KeysEqual=%v", i, j, got, want)
						}
					} else if oki != okj && want {
						t.Errorf("keys[%d] vs keys[%d]: mismatched StaticGroupKey ok (%v vs %v) but KeysEqual=true", i, j, oki, okj)
					}
				}
			}
		})
	}
}
