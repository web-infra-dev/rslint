//nolint:misspell // cspell:ignore utton alse Clıck SSPROP ÜATTR üattr ONMOUSEDOWN ONDOUBLECLICK ondoubleclick
package jsxa11yutil

import (
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

func parseFirstJsxRoot(t *testing.T, code string) (*ast.Node, string) {
	t.Helper()
	sf := parser.ParseSourceFile(
		ast.SourceFileParseOptions{
			FileName: "/test.tsx",
			PathKey:  "/test.tsx",
		},
		code,
		core.ScriptKindTSX,
	)
	var root *ast.Node
	var walk func(*ast.Node)
	walk = func(n *ast.Node) {
		if n == nil || root != nil {
			return
		}
		if n.Kind == ast.KindJsxElement || n.Kind == ast.KindJsxSelfClosingElement || n.Kind == ast.KindJsxFragment {
			root = n
			return
		}
		n.ForEachChild(func(c *ast.Node) bool {
			walk(c)
			return root != nil
		})
	}
	walk(sf.AsNode())
	if root == nil {
		t.Fatalf("no JSX node found in %q", code)
	}
	return root, sf.Text()
}

func parseAttrs(t *testing.T, code string) ([]*ast.Node, string) {
	t.Helper()
	root, src := parseFirstJsxRoot(t, code)
	_, attrs := OpeningElementOf(root)
	return attrs, src
}

func parseAttr(t *testing.T, code, name string) (*ast.Node, string) {
	t.Helper()
	attrs, src := parseAttrs(t, code)
	attr := FindAttributeByName(attrs, name)
	if attr == nil {
		t.Fatalf("attribute %q not found in %q", name, code)
	}
	return attr, src
}

// Bug 1: distinct per-expression synthesis for MemberExpression,
// ElementAccessExpression, CallExpression, and JSX nodes + depth safety.
func TestStaticEvalDistinctExpressionSynthesis(t *testing.T) {
	tests := []struct {
		name string
		code string
		want bool
	}{
		// Distinct member accesses must not compare equal under === / ==.
		{"member eq distinct", `<X p={props.tab === Tab.Inactive} />`, false},
		{"member loose eq distinct", `<X p={props.tab == Tab.Inactive} />`, false},
		{"member neq distinct", `<X p={item.status !== Status.Empty} />`, true},
		{"member loose neq distinct", `<X p={item.status != Status.Empty} />`, true},
		{"member eq identical", `<X p={props.tab === props.tab} />`, true},
		{"member optional vs non-optional", `<X p={props?.tab === props.tab} />`, false},
		{"member reserved global object distinct", `<X p={Object.keys === Array.keys} />`, false},
		{"member reserved prop name distinct", `<X p={props.String === props.Number} />`, false},
		{"member parenthesized object", `<X p={(props).tab === props.tab} />`, true},
		// Element access expressions (MemberExpression.js joins with `.` / `?.`).
		{"element access distinct index", `<X p={arr[0] === arr[1]} />`, false},
		{"element access identical index", `<X p={arr[0] === arr[0]} />`, true},
		{"element access matches dotted property access", `<X p={obj[a.b] === obj.a.b} />`, true},
		{"element access string key matches property access", `<X p={props["name"] === props.name} />`, true},
		{"element access optional matches optional property", `<X p={props?.["name"] === props?.name} />`, true},
		// Distinct call expressions (CallExpression.js joins with `, ` per Array.prototype.join).
		{"call eq distinct callee", `<X p={getA() === getB()} />`, false},
		{"call eq distinct args", `<X p={t("a") === t("b")} />`, false},
		{"call eq identical", `<X p={t("a") === t("a")} />`, true},
		{"call eq spread args join empty", `<X p={fn(...a) === fn(...b)} />`, true},
		{"call eq single spread equals zero args", `<X p={fn(...a) === fn()} />`, true},
		{"call eq spread with distinct trailing arg", `<X p={fn(...a, x) === fn(...b, y)} />`, false},
		{"call eq null and undefined args join empty", `<X p={fn(null, x) === fn(undefined, x)} />`, true},
		{"call optional vs non-optional", `<X p={fn?.() === fn()} />`, false},
		// Distinct JSX nodes (JSXElement.js omits attributes, keeps tag + children).
		{"jsx self-closing distinct tag", `<X p={<Foo /> === <Bar />} />`, false},
		{"jsx self-closing omits attributes", `<X p={<Icon name="a" /> === <Icon name="b" />} />`, true},
		{"jsx self-closing vs empty paired", `<X p={<Foo /> === <Foo></Foo>} />`, false},
		{"jsx paired distinct child", `<X p={<span>a</span> === <span>b</span>} />`, false},
		{"jsx paired expression child unwraps braces", `<X p={<span>{a}</span> === <span>a</span>} />`, true},
		{"jsx fragment distinct child", `<X p={<>a</> === <>b</>} />`, false},
		{"jsx identical tag", `<X p={<Foo /> === <Foo />} />`, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			attr, _ := parseAttr(t, tc.code, "p")
			got, ok := PropStaticBoolValue(attr)
			if !ok || got != tc.want {
				t.Fatalf("PropStaticBoolValue(%s) = (%v, %v), want (%v, true)", tc.code, got, ok, tc.want)
			}
		})
	}

	// Synthesized strings for member / call / JSX remain non-empty strings.
	for _, code := range []string{
		`<iframe title={props.title} />`,
		`<iframe title={arr[0]} />`,
		`<iframe title={getTitle("a")} />`,
		`<iframe title={<Span />} />`,
		`<iframe title={<></>} />`,
	} {
		attr, _ := parseAttr(t, code, "title")
		if !PropValueIsTruthyString(attr) {
			t.Errorf("PropValueIsTruthyString(%s) = false, want true", code)
		}
	}

	// Depth and byte/node caps prevent stack overflow and avoid falsely equating
	// distinct oversized expressions whose prefixes collide past the cap.
	deep := "a" + strings.Repeat(".b", 200)
	attr, _ := parseAttr(t, `<X p={`+deep+`} />`, "p")
	_ = PropValueIsTruthy(attr)

	// Two distinct oversized expressions sharing an identical >4KB prefix must
	// not spuriously compare equal once truncation kicks in (both via call
	// synthesis and via `+` concatenation).
	bigPrefix := strings.Repeat("a", 4500)
	bigEqCode := `<X p={fn("` + bigPrefix + `1") === fn("` + bigPrefix + `2")} />`
	attr, _ = parseAttr(t, bigEqCode, "p")
	if got, ok := PropStaticBoolValue(attr); !ok || got {
		t.Errorf("oversized call equality = (%v, %v), want (false, true)", got, ok)
	}
	exactCapPrefix := strings.Repeat("a", 4096)
	concatEqCode := `<X p={"` + exactCapPrefix + `" + "a" === "` + exactCapPrefix + `" + "b"} />`
	attr, _ = parseAttr(t, concatEqCode, "p")
	if got, ok := PropStaticBoolValue(attr); !ok || got {
		t.Errorf("oversized concat equality = (%v, %v), want (false, true)", got, ok)
	}
	concatLeCode := `<X p={"` + exactCapPrefix + `" + "b" <= "` + exactCapPrefix + `" + "a"} />`
	attr, _ = parseAttr(t, concatLeCode, "p")
	if got, ok := PropStaticBoolValue(attr); !ok || got {
		t.Errorf("oversized concat <= = (%v, %v), want (false, true)", got, ok)
	}

	// Non-comparing predicates stay lazy on jvExprString and jvArray (0 allocations).
	memberAttr, _ := parseAttr(t, `<iframe title={a.b.c.d.e} />`, "title")
	arrayAttr, _ := parseAttr(t, `<div p={[1, 2, 3]} />`, "p")
	if allocs := testing.AllocsPerRun(20, func() {
		if !PropValueIsTruthyString(memberAttr) {
			t.Fatal("expected truthy string")
		}
		if !PropValueIsTruthy(memberAttr) {
			t.Fatal("expected truthy")
		}
		if PropValueIsNullish(memberAttr) {
			t.Fatal("expected non-nullish")
		}
		if !PropValueIsTruthy(arrayAttr) {
			t.Fatal("expected truthy array")
		}
		if PropValueIsTruthyString(arrayAttr) {
			t.Fatal("expected non-string array")
		}
		if PropValueIsNullish(arrayAttr) {
			t.Fatal("expected non-nullish array")
		}
	}); allocs != 0 {
		t.Errorf("non-comparing predicates allocated %v times, want 0", allocs)
	}
}

// Bug 2: rawTemplateLiteralText / rawTemplateSegmentText skip leading trivia.
func TestRawTemplateTriviaSkipping(t *testing.T) {
	tests := []struct {
		code       string
		wantLit    float64
		wantLitOK  bool
		wantTab    float64
		wantTabOK  bool
		wantHasTab bool
	}{
		{"<div tabIndex={ `0` } />", 0, true, 0, true, true},
		{"<div tabIndex={ `1` } />", 1, true, 1, true, true},
		{"<div tabIndex={ /* c */ `2` } />", 2, true, 2, true, true},
		{"<div tabIndex={`1${ \"\" }`} />", 1, true, 1, true, true},
		{"<div tabIndex={ `1${ \"\" /* c */ }2` } />", 12, true, 12, true, true},
		{"<div tabIndex={ `1${ \"\" }2${ \"\" }3` } />", 123, true, 123, true, true},
		// Escaped raw tab still fails Number() even with leading whitespace.
		{"<div tabIndex={ `\\t1\\t` } />", 0, false, 0, false, false},
		// Tagged templates delegate to TemplateLiteral's `quasi.value.raw`
		// (escape-preserving), NOT cooked text.
		{"<div tabIndex={tag`\\t1\\t`} />", 0, false, 0, false, false},
		{"<div tabIndex={tag`\\t0\\t`} />", 0, false, 0, false, false},
		{"<div tabIndex={tag`\\t1${\"\"}`} />", 0, false, 0, false, false},
		{"<div tabIndex={[tag`\\t1\\t`]} />", 0, false, 0, false, true},
		{"<div tabIndex={tag`1`} />", 1, true, 1, true, true},
		{"<div tabIndex={tag` 1 `} />", 1, true, 1, true, true},
		{"<div tabIndex={[tag`1`]} />", 1, true, 1, true, true},
	}
	for _, tc := range tests {
		t.Run(tc.code, func(t *testing.T) {
			attrs, src := parseAttrs(t, tc.code)
			attr := FindAttributeByName(attrs, "tabIndex")
			if lit, ok := LiteralPropToNumber(attr, src); ok != tc.wantLitOK || (ok && lit != tc.wantLit) {
				t.Errorf("LiteralPropToNumber(%s) = (%v, %v), want (%v, %v)", tc.code, lit, ok, tc.wantLit, tc.wantLitOK)
			}
			if tab, ok := GetTabIndex(attr, src); ok != tc.wantTabOK || (ok && tab != tc.wantTab) {
				t.Errorf("GetTabIndex(%s) = (%v, %v), want (%v, %v)", tc.code, tab, ok, tc.wantTab, tc.wantTabOK)
			}
			if has := HasUpstreamTabIndexValue(attrs, src); has != tc.wantHasTab {
				t.Errorf("HasUpstreamTabIndexValue(%s) = %v, want %v", tc.code, has, tc.wantHasTab)
			}
		})
	}
}

// Bug 3: HTML entity decoding across all JSX attribute extractors and JsxText.
func TestEntityDecodingAcrossExtractors(t *testing.T) {
	// AltAttributeIsValid: `&#102;alse` decodes to "false" → bool false → invalid.
	attr, _ := parseAttr(t, `<img alt="&#102;alse" />`, "alt")
	if AltAttributeIsValid(attr) {
		t.Error(`AltAttributeIsValid(alt="&#102;alse") = true, want false`)
	}
	// Expression-wrapped JS strings must NOT decode HTML entities.
	attr, _ = parseAttr(t, `<img alt={"&#102;alse"} />`, "alt")
	if !AltAttributeIsValid(attr) {
		t.Error(`AltAttributeIsValid(alt={"&#102;alse"}) = false, want true`)
	}

	// PropStaticStringValue: `&#105;mage` → "image"; `&nbsp;` → U+00A0.
	attr, _ = parseAttr(t, `<input type="&#105;mage" />`, "type")
	if s, ok := PropStaticStringValue(attr); !ok || s != "image" {
		t.Errorf(`PropStaticStringValue(type="&#105;mage") = (%q, %v), want ("image", true)`, s, ok)
	}
	attr, _ = parseAttr(t, `<button aria-label="&nbsp;" />`, "aria-label")
	if s, ok := PropStaticStringValue(attr); !ok || s != "\u00a0" {
		t.Errorf(`PropStaticStringValue(aria-label="&nbsp;") = (%q, %v), want ("\u00a0", true)`, s, ok)
	}

	// PropStaticBoolValue: `&#102;alse` → (false, true); `&#116;rue` → (true, true).
	attr, _ = parseAttr(t, `<div autoFocus="&#102;alse" />`, "autoFocus")
	if b, ok := PropStaticBoolValue(attr); !ok || b {
		t.Errorf(`PropStaticBoolValue(autoFocus="&#102;alse") = (%v, %v), want (false, true)`, b, ok)
	}
	attr, _ = parseAttr(t, `<div autoFocus="&#116;rue" />`, "autoFocus")
	if b, ok := PropStaticBoolValue(attr); !ok || !b {
		t.Errorf(`PropStaticBoolValue(autoFocus="&#116;rue") = (%v, %v), want (true, true)`, b, ok)
	}

	// LiteralPropJSNumber: `&#50;` → 2.
	attr, _ = parseAttr(t, `<select size="&#50;" />`, "size")
	if n, ok := LiteralPropJSNumber(attr); !ok || n != 2 {
		t.Errorf(`LiteralPropJSNumber(size="&#50;") = (%v, %v), want (2, true)`, n, ok)
	}

	// PropValueIsTruthy: `&#102;alse` → false.
	attr, _ = parseAttr(t, `<div accessKey="&#102;alse" />`, "accessKey")
	if PropValueIsTruthy(attr) {
		t.Error(`PropValueIsTruthy(accessKey="&#102;alse") = true, want false`)
	}

	// PropValueIsTruthyString: `&#116;rue` coerces to bool true (not string) → false.
	attr, _ = parseAttr(t, `<iframe title="&#116;rue" />`, "title")
	if PropValueIsTruthyString(attr) {
		t.Error(`PropValueIsTruthyString(title="&#116;rue") = true, want false`)
	}

	// LiteralPropTruthy: `&#102;alse` → false.
	attr, _ = parseAttr(t, `<object title="&#102;alse" />`, "title")
	if LiteralPropTruthy(attr) {
		t.Error(`LiteralPropTruthy(title="&#102;alse") = true, want false`)
	}

	// LiteralPropAriaValue: `&#116;rue` → Bool(true), `&#98;utton` → String("button").
	attr, _ = parseAttr(t, `<div aria-hidden="&#116;rue" />`, "aria-hidden")
	if v := LiteralPropAriaValue(attr); v.Kind != AriaLiteralBool || !v.Bool {
		t.Errorf(`LiteralPropAriaValue(aria-hidden="&#116;rue") = %+v, want Bool(true)`, v)
	}
	attr, _ = parseAttr(t, `<div role="&#98;utton" />`, "role")
	if v := LiteralPropAriaValue(attr); v.Kind != AriaLiteralString || v.Str != "button" {
		t.Errorf(`LiteralPropAriaValue(role="&#98;utton") = %+v, want String("button")`, v)
	}

	// MayHaveAccessibleLabel: `<button>&nbsp;</button>` decodes to NBSP, which
	// trims to empty → false; `<button>&amp;</button>` decodes to "&" → true;
	// `<button aria-label="&nbsp;" />` trims to empty → false.
	elemType := func(n *ast.Node) string { return reactutil.GetJsxElementTypeString(n) }
	root, _ := parseFirstJsxRoot(t, `<button>&nbsp;</button>`)
	if MayHaveAccessibleLabel(root, 0, 2, nil, nil, elemType, nil) {
		t.Error(`MayHaveAccessibleLabel(<button>&nbsp;</button>) = true, want false`)
	}
	root, _ = parseFirstJsxRoot(t, `<button>&amp;</button>`)
	if !MayHaveAccessibleLabel(root, 0, 2, nil, nil, elemType, nil) {
		t.Error(`MayHaveAccessibleLabel(<button>&amp;</button>) = false, want true`)
	}
	root, _ = parseFirstJsxRoot(t, `<button aria-label="&nbsp;" />`)
	if MayHaveAccessibleLabel(root, 0, 2, nil, nil, elemType, nil) {
		t.Error(`MayHaveAccessibleLabel(<button aria-label="&nbsp;" />) = true, want false`)
	}
}

// Bug 4: staticEvalUnary applies JS ToNumber / ToInt32 coercion on non-number operands.
func TestStaticEvalUnaryToNumber(t *testing.T) {
	tests := []struct {
		code    string
		wantNaN bool
		want    float64
	}{
		{`<div p={+"1"} />`, false, 1},
		{`<div p={+true} />`, false, 1},
		{`<div p={+false} />`, false, 0},
		{`<div p={+null} />`, false, 0},
		{`<div p={+"1.5"} />`, false, 1.5},
		{`<div p={+"abc"} />`, true, 0},
		{`<div p={+undefined} />`, true, 0},
		{`<div p={-"1"} />`, false, -1},
		{`<div p={-true} />`, false, -1},
		{`<div p={-"abc"} />`, true, 0},
		{`<div p={~"1"} />`, false, -2},
		{`<div p={~true} />`, false, -2},
		{`<div p={~null} />`, false, -1},
		{`<div p={~undefined} />`, false, -1},
		{`<div p={~"abc"} />`, false, -1},
		// Array operands preserve elements until unary ToNumber conversion.
		{`<div p={+[5]} />`, false, 5},
		{`<div p={+[1]} />`, false, 1},
		{`<div p={+[]} />`, false, 0},
		{`<div p={+[null]} />`, false, 0},
		{`<div p={+[1, 2]} />`, true, 0},
		{`<div p={+[null, 5]} />`, true, 0},
		{`<div p={-[5]} />`, false, -5},
		{`<div p={~[5]} />`, false, -6},
		{`<div p={~[]} />`, false, -1},
		// Raw template text is preserved inside unary expressions.
		{"<div p={+tag`\\x31`} />", true, 0},
		{"<div p={+`\\x31`} />", true, 0},
	}
	for _, tc := range tests {
		t.Run(tc.code, func(t *testing.T) {
			attr, _ := parseAttr(t, tc.code, "p")
			v := LiteralPropAriaValue(attr)
			if v.Kind != AriaLiteralNumber {
				t.Fatalf("LiteralPropAriaValue(%s).Kind = %v, want AriaLiteralNumber", tc.code, v.Kind)
			}
			if tc.wantNaN {
				if !math.IsNaN(v.Num) {
					t.Fatalf("LiteralPropAriaValue(%s).Num = %v, want NaN", tc.code, v.Num)
				}
			} else if v.Num != tc.want {
				t.Fatalf("LiteralPropAriaValue(%s).Num = %v, want %v", tc.code, v.Num, tc.want)
			}
		})
	}

	// Non-integer unary `+"1.5"` must be filtered by GetTabIndex Step 1 integer check.
	attr, src := parseAttr(t, `<div tabIndex={+"1.5"} />`, "tabIndex")
	if _, ok := GetTabIndex(attr, src); ok {
		t.Error(`GetTabIndex(tabIndex={+"1.5"}) resolved, want undefined`)
	}
	// `~"abc"` is -1 (truthy, integer) in JS.
	attr, src = parseAttr(t, `<div tabIndex={~"abc"} />`, "tabIndex")
	if v, ok := GetTabIndex(attr, src); !ok || v != -1 {
		t.Errorf(`GetTabIndex(tabIndex={~"abc"}) = (%v, %v), want (-1, true)`, v, ok)
	}
	// `+[1]` resolves to 1 (valid integer tabIndex in Step 1).
	attrs, src := parseAttrs(t, `<div tabIndex={+[1]} />`)
	if !HasUpstreamTabIndexValue(attrs, src) {
		t.Error(`HasUpstreamTabIndexValue(tabIndex={+[1]}) = false, want true`)
	}
	if v, ok := GetTabIndex(FindAttributeByName(attrs, "tabIndex"), src); !ok || v != 1 {
		t.Errorf(`GetTabIndex(tabIndex={+[1]}) = (%v, %v), want (1, true)`, v, ok)
	}
	// `+tag`\x31`` evaluates to NaN → invalid alt.
	attr, _ = parseAttr(t, "<img alt={+tag`\\x31`} />", "alt")
	if AltAttributeIsValid(attr) {
		t.Error("AltAttributeIsValid(alt={+tag`\\x31`}) = true, want false")
	}
}

// Bug 5: literalPropValue must not boolean-coerce tagged no-substitution templates.
func TestTaggedTemplateNoBooleanCoercion(t *testing.T) {
	for _, raw := range []string{"true", "false", "TRUE", "FALSE"} {
		code := "<div p={tag`" + raw + "`} />"
		attr, _ := parseAttr(t, code, "p")
		v := LiteralPropAriaValue(attr)
		if v.Kind != AriaLiteralString || v.Str != raw {
			t.Errorf("LiteralPropAriaValue(%s) = %+v, want String(%q)", code, v, raw)
		}
		if LiteralPropIsExactlyTrue(attr) {
			t.Errorf("LiteralPropIsExactlyTrue(%s) = true, want false", code)
		}
	}
}

// Bug 6: JSXSpreadChild (`{...children}`) must not match JSXExpressionContainer.
func TestJsxSpreadChildNotExpressionContainer(t *testing.T) {
	elemType := func(n *ast.Node) string { return reactutil.GetJsxElementTypeString(n) }

	// HasAccessibleChild
	root, _ := parseFirstJsxRoot(t, `<a>{...children}</a>`)
	if HasAccessibleChild(root, elemType) {
		t.Error(`HasAccessibleChild(<a>{...children}</a>) = true, want false`)
	}
	root, _ = parseFirstJsxRoot(t, `<a>{children}</a>`)
	if !HasAccessibleChild(root, elemType) {
		t.Error(`HasAccessibleChild(<a>{children}</a>) = false, want true`)
	}

	// MayHaveAccessibleLabel
	root, _ = parseFirstJsxRoot(t, `<button>{...children}</button>`)
	if MayHaveAccessibleLabel(root, 0, 2, nil, nil, elemType, nil) {
		t.Error(`MayHaveAccessibleLabel(<button>{...children}</button>) = true, want false`)
	}
	root, _ = parseFirstJsxRoot(t, `<button>{children}</button>`)
	if !MayHaveAccessibleLabel(root, 0, 2, nil, nil, elemType, nil) {
		t.Error(`MayHaveAccessibleLabel(<button>{children}</button>) = false, want true`)
	}

	// MayContainChildComponent
	inputMatcher := CompileMinimatchPatterns([]string{"input"})[0]
	root, _ = parseFirstJsxRoot(t, `<label>{...children}</label>`)
	if MayContainChildComponent(root, inputMatcher, 2, elemType, nil) {
		t.Error(`MayContainChildComponent(<label>{...children}</label>) = true, want false`)
	}
	root, _ = parseFirstJsxRoot(t, `<label>{children}</label>`)
	if !MayContainChildComponent(root, inputMatcher, 2, elemType, nil) {
		t.Error(`MayContainChildComponent(<label>{children}</label>) = false, want true`)
	}
}

// Bug 7: FindAttributeByName and AttributeInitializer support methods, getters,
// and setters inside literal object spreads.
func TestLiteralSpreadMethodAndAccessorProps(t *testing.T) {
	cases := []struct {
		code string
		prop string
	}{
		{`<div {...{ onClick() {} }} />`, "onClick"},
		{`<div {...{ get onClick() { return fn; } }} />`, "onClick"},
		{`<div {...{ set onClick(v) {} }} />`, "onClick"},
		{`<img {...{ alt() {} }} />`, "alt"},
		{`<img {...{ get alt() { return "x"; } }} />`, "alt"},
		{`<img {...{ set alt(v) {} }} />`, "alt"},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			attr, _ := parseAttr(t, tc.code, tc.prop)
			if AttributeInitializer(attr) == nil {
				t.Fatalf("AttributeInitializer(%s) = nil, want non-nil", tc.code)
			}
			if PropValueIsNullish(attr) {
				t.Errorf("PropValueIsNullish(%s) = true, want false", tc.code)
			}
			if !PropValueIsTruthy(attr) {
				t.Errorf("PropValueIsTruthy(%s) = false, want true", tc.code)
			}
			// FunctionExpression is non-literal (noop → null) in LITERAL_TYPES.
			if LiteralPropTruthy(attr) {
				t.Errorf("LiteralPropTruthy(%s) = true, want false", tc.code)
			}
			if tc.prop == "alt" && !AltAttributeIsValid(attr) {
				t.Errorf("AltAttributeIsValid(%s) = false, want true", tc.code)
			}
		})
	}
}

// Bug 8: ecmascript.StringToNumber parity in tabindex / tabindex_no_positive.
func TestTabIndexStringToNumberParity(t *testing.T) {
	// Strings Go's strconv.ParseFloat accepts but JS Number() rejects as NaN.
	for _, bad := range []string{"1_0", "+0x1p2", "inf", "Inf", "-inf"} {
		code := `<div tabIndex="` + bad + `" />`
		attr, src := parseAttr(t, code, "tabIndex")
		if v, ok := LiteralPropToNumber(attr, src); ok {
			t.Errorf("LiteralPropToNumber(%s) = (%v, true), want (_, false)", code, v)
		}
		if v, ok := GetTabIndex(attr, src); ok {
			t.Errorf("GetTabIndex(%s) = (%v, true), want (_, false)", code, v)
		}
		// Also test Step 2 path via conditional expression.
		condCode := `<div tabIndex={cond ? "` + bad + `" : -1} />`
		condAttr, condSrc := parseAttr(t, condCode, "tabIndex")
		if v, ok := GetTabIndex(condAttr, condSrc); ok {
			t.Errorf("GetTabIndex(%s) = (%v, true), want (_, false)", condCode, v)
		}
	}

	// Overflow / underflow / >64-bit hex literals accepted by JS Number().
	attr, src := parseAttr(t, `<div tabIndex="1e1000" />`, "tabIndex")
	if v, ok := LiteralPropToNumber(attr, src); !ok || !math.IsInf(v, 1) {
		t.Errorf(`LiteralPropToNumber("1e1000") = (%v, %v), want (+Inf, true)`, v, ok)
	}
	if _, ok := GetTabIndex(attr, src); ok {
		t.Error(`GetTabIndex("1e1000") resolved, want undefined (Infinity is not integer)`)
	}

	attr, src = parseAttr(t, `<div tabIndex="1e-1000" />`, "tabIndex")
	if v, ok := LiteralPropToNumber(attr, src); !ok || v != 0 {
		t.Errorf(`LiteralPropToNumber("1e-1000") = (%v, %v), want (0, true)`, v, ok)
	}
	if v, ok := GetTabIndex(attr, src); !ok || v != 0 {
		t.Errorf(`GetTabIndex("1e-1000") = (%v, %v), want (0, true)`, v, ok)
	}

	attr, src = parseAttr(t, `<div tabIndex="0x10000000000000000" />`, "tabIndex")
	if v, ok := LiteralPropToNumber(attr, src); !ok || v <= 0 {
		t.Errorf(`LiteralPropToNumber("0x10000000000000000") = (%v, %v), want (>0, true)`, v, ok)
	}
	if v, ok := GetTabIndex(attr, src); !ok || v <= 0 {
		t.Errorf(`GetTabIndex("0x10000000000000000") = (%v, %v), want (>0, true)`, v, ok)
	}
}

// Bug 9: ArrayExpression null filtering, undefined retention, and nesting.
func TestArrayLiteralSemantics(t *testing.T) {
	roleCases := []struct {
		code string
		want string
	}{
		{`<div role={[null, "button"]} />`, "button"},
		{`<div role={[undefined, "button"]} />`, ",button"},
		{`<div role={["button", undefined]} />`, "button,"},
		{`<div role={[["button"]]} />`, "button"},
		{`<div role={[[null, "button"]]} />`, ",button"},
		{`<div role={[, "button"]} />`, ",button"},
		{"<div role={[[`but\\x74on`]]} />", `but\x74on`},
	}
	for _, tc := range roleCases {
		t.Run(tc.code, func(t *testing.T) {
			attr, _ := parseAttr(t, tc.code, "role")
			got, ok := LiteralPropArrayAsString(attr)
			if !ok || got != tc.want {
				t.Errorf("LiteralPropArrayAsString(%s) = (%q, %v), want (%q, true)", tc.code, got, ok, tc.want)
			}
		})
	}

	// tabindex-no-positive (LITERAL_TYPES.ArrayExpression filters top-level null).
	attr, src := parseAttr(t, `<div tabIndex={[null, 5]} />`, "tabIndex")
	if v, ok := LiteralPropToNumber(attr, src); !ok || v != 5 {
		t.Errorf(`LiteralPropToNumber([null, 5]) = (%v, %v), want (5, true)`, v, ok)
	}
	// GetTabIndex Step 2 uses getPropValue (TYPES.ArrayExpression — NO null filter).
	if v, ok := GetTabIndex(attr, src); ok {
		t.Errorf(`GetTabIndex([null, 5]) = (%v, true), want (_, false)`, v)
	}

	// `[undefined, 5]`, `[, 5]`, `[...arr, 5]`, nested `[[null, 5]]`, and
	// binary expressions (which never return null in BinaryExpression.js)
	// must NOT drop the first element to leave `[5]`.
	for _, code := range []string{
		`<div tabIndex={[undefined, 5]} />`,
		`<div tabIndex={[, 5]} />`,
		`<div tabIndex={[...arr, 5]} />`,
		`<div tabIndex={[[null, 5]]} />`,
		`<div tabIndex={["2" - 1, 5]} />`,
		`<div tabIndex={["abc" - 1, 5]} />`,
		`<div tabIndex={[[2] - 1, 5]} />`,
		`<div tabIndex={[a in b, 5]} />`,
		`<div tabIndex={[a instanceof B, 5]} />`,
	} {
		a, s := parseAttr(t, code, "tabIndex")
		if v, ok := LiteralPropToNumber(a, s); ok {
			t.Errorf("LiteralPropToNumber(%s) = (%v, true), want (_, false)", code, v)
		}
	}
}

// Binary numeric coercion and UTF-16 string ordering in staticEvalBinary.
func TestStaticEvalBinaryCoercionAndUTF16Order(t *testing.T) {
	boolCases := []struct {
		name string
		code string
		want bool
	}{
		// Numeric coercions across binary arithmetic and bitwise ops.
		{"string minus number", `<X p={"2" - 1 === 1} />`, true},
		{"string div number", `<X p={"6" / 2 === 3} />`, true},
		{"string mul string", `<X p={"2" * "3" === 6} />`, true},
		{"bool plus number", `<X p={true + 1 === 2} />`, true},
		{"null plus number", `<X p={null + 1 === 1} />`, true},
		{"array plus number stringifies", `<X p={[1] + 2 === "12"} />`, true},
		{"string bitwise or", `<X p={("2" | 1) === 3} />`, true},
		{"array greater than number", `<X p={[5] > 1} />`, true},
		// JS UTF-16 code-unit order: emoji U+1F600 (0xD83D 0xDE00) < fullwidth Z U+FF3A (0xFF3A).
		{"call utf16 gt", `<X p={t("😀") > t("Ｚ")} />`, false},
		{"call utf16 gte", `<X p={t("😀") >= t("Ｚ")} />`, false},
		{"call utf16 lt", `<X p={t("😀") < t("Ｚ")} />`, true},
		{"call utf16 lte", `<X p={t("😀") <= t("Ｚ")} />`, true},
		{"literal utf16 gt", `<X p={"😀" > "Ｚ"} />`, false},
		{"literal utf16 lt", `<X p={"😀" < "Ｚ"} />`, true},
	}
	for _, tc := range boolCases {
		t.Run(tc.name, func(t *testing.T) {
			attr, _ := parseAttr(t, tc.code, "p")
			got, ok := PropStaticBoolValue(attr)
			if !ok || got != tc.want {
				t.Fatalf("PropStaticBoolValue(%s) = (%v, %v), want (%v, true)", tc.code, got, ok, tc.want)
			}
		})
	}

	// CRLF normalization in raw template text matches ECMA-262 TRV.
	attr, src := parseAttr(t, "<div tabIndex={`\r\n1\r\n`} />", "tabIndex")
	if v, ok := LiteralPropToNumber(attr, src); !ok || v != 1 {
		t.Errorf("LiteralPropToNumber(CRLF template) = (%v, %v), want (1, true)", v, ok)
	}
}

// ECMA-262 7.2.14 abstract equality (`==` / `!=`) coercion in jsLooseEqualsDepth.
func TestStaticEvalAbstractLooseEquality(t *testing.T) {
	cases := []struct {
		name string
		code string
		want bool
	}{
		{"single-element array == number", `<X p={[1] == 1} />`, true},
		{"single-element array != number", `<X p={[1] != 1} />`, false},
		{"empty array == 0", `<X p={[] == 0} />`, true},
		{"single-element array == string", `<X p={[1] == "1"} />`, true},
		{"empty array == false", `<X p={[] == false} />`, true},
		{"string == number", `<X p={"1" == 1} />`, true},
		{"true == 1", `<X p={true == 1} />`, true},
		{"false == empty string", `<X p={false == ""} />`, true},
		{"null == undefined", `<X p={null == undefined} />`, true},
		{"null == 0 is false", `<X p={null == 0} />`, false},
		{"null == false is false", `<X p={null == false} />`, false},
		{"undefined == 0 is false", `<X p={undefined == 0} />`, false},
		{"bigint == number", `<X p={1n == 1} />`, true},
		{"bigint == string", `<X p={1n == "1"} />`, true},
		{"bigint == non-integer float is false", `<X p={1n == 1.5} />`, false},
		{"bigint == float beyond 2^53 exact unequal", `<X p={9007199254740993n == 9007199254740992} />`, false},
		{"bigint == float beyond 2^53 exact equal", `<X p={9007199254740992n == 9007199254740992} />`, true},
		{"array == bigint", `<X p={[1] == 1n} />`, true},
		{"array == array distinct refs", `<X p={[] == []} />`, false},
		{"object == string", `<X p={({} == "[object Object]")} />`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			attr, _ := parseAttr(t, tc.code, "p")
			got, ok := PropStaticBoolValue(attr)
			if !ok || got != tc.want {
				t.Fatalf("PropStaticBoolValue(%s) = (%v, %v), want (%v, true)", tc.code, got, ok, tc.want)
			}
		})
	}
}

// Truncated strings must never coerce to numbers in jsValueToNumber / GetTabIndex,
// while remaining truthy strings when truncated at depth/byte limits.
func TestTruncatedStringNumericAndTruthyGuards(t *testing.T) {
	// `+("1" + "0".repeat(4096) + "x")` truncates before `"x"` → must yield NaN, not +Infinity.
	bigZeroExpr := `<div p={+("1" + "` + strings.Repeat("0", 4096) + `" + "x")} />`
	attr, _ := parseAttr(t, bigZeroExpr, "p")
	v := LiteralPropAriaValue(attr)
	if v.Kind != AriaLiteralNumber || !math.IsNaN(v.Num) {
		t.Errorf("LiteralPropAriaValue(truncated +num) = %+v, want AriaLiteralNumber(NaN)", v)
	}
	altAttr, _ := parseAttr(t, `<img alt={+("1" + "`+strings.Repeat("0", 4096)+`" + "x")} />`, "alt")
	if AltAttributeIsValid(altAttr) {
		t.Error("AltAttributeIsValid(truncated +num) = true, want false")
	}

	// `tabIndex={" ".repeat(4096) + "x"}` truncates before `"x"` → must yield NaN (not 0).
	bigSpaceTab := `<div tabIndex={"` + strings.Repeat(" ", 4096) + `" + "x"} />`
	tabAttr, tabSrc := parseAttr(t, bigSpaceTab, "tabIndex")
	if n, ok := GetTabIndex(tabAttr, tabSrc); ok {
		t.Errorf("GetTabIndex(truncated whitespace+x) = (%v, true), want (_, false)", n)
	}

	// Assignment in Step 1 (`literalPropValue`) whose RHS truncates must not coerce to 0.
	bigAssignTab := `<div tabIndex={a = "` + strings.Repeat(" ", 4096) + `" + "x"} />`
	assignAttrs, assignSrc := parseAttrs(t, bigAssignTab)
	if n, ok := GetTabIndex(FindAttributeByName(assignAttrs, "tabIndex"), assignSrc); ok {
		t.Errorf("GetTabIndex(truncated assignment) = (%v, true), want (_, false)", n)
	}
	if HasUpstreamTabIndexValue(assignAttrs, assignSrc) {
		t.Error("HasUpstreamTabIndexValue(truncated assignment) = true, want false")
	}

	// Deep NonNullExpression truncated at maxStaticEvalDepth stays a truthy string.
	deepNonNull := strings.Repeat("(", 80) + "x" + strings.Repeat(")!", 80)
	nonNullAttr, _ := parseAttr(t, `<iframe title={`+deepNonNull+`} />`, "title")
	if !PropValueIsTruthyString(nonNullAttr) {
		t.Error("PropValueIsTruthyString(deep non-null) = false, want true")
	}
	if !PropValueIsTruthy(nonNullAttr) {
		t.Error("PropValueIsTruthy(deep non-null) = false, want true")
	}
}

// Mutual recursion between staticEvalDepth, exprStringWriter, numeric coercion,
// and equality comparisons must stay bounded by maxStaticEvalDepth without
// stack overflow.
func TestStaticEvalMutualRecursionDepthSafety(t *testing.T) {
	const n = 200
	cases := []struct {
		name string
		expr string
	}{
		{"unary plus nested arrays", strings.Repeat("+[", n) + "1" + strings.Repeat("]", n)},
		{"binary minus nested arrays", strings.Repeat("[1 - ", n) + "1" + strings.Repeat("]", n)},
		{"nested call string concat", strings.Repeat(`fn("" + `, n) + `"x"` + strings.Repeat(")", n)},
		{"nested call strict eq", strings.Repeat("fn(", n) + "1" + strings.Repeat(" === 1)", n)},
		{"nested call loose eq", strings.Repeat("fn(", n) + "1" + strings.Repeat(" == 1)", n)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			attr, src := parseAttr(t, `<div tabIndex={`+tc.expr+`} />`, "tabIndex")
			_ = PropValueIsTruthy(attr)
			_, _ = PropStaticStringValue(attr)
			_, _ = LiteralPropToNumber(attr, src)
			_, _ = GetTabIndex(attr, src)
		})
	}
}

// GetElementType polymorphicPropValue must not materialize array literals into
// matching HTML tag names (`<Box as={["img"]} />` must not resolve to `"img"`).
func TestPolymorphicPropValueArrayDoesNotMatchTag(t *testing.T) {
	settings := map[string]interface{}{
		"jsx-a11y": map[string]interface{}{
			"polymorphicPropName": "as",
		},
	}
	for _, code := range []string{
		`<Box as={["img"]} />`,
		`<Box as={[null, "img"]} />`,
		`<Box as={[]} />`,
	} {
		root, _ := parseFirstJsxRoot(t, code)
		opening, _ := OpeningElementOf(root)
		got := GetElementType(opening, settings)
		if got != "[object Array]" {
			t.Errorf("GetElementType(%s) = %q, want %q", code, got, "[object Array]")
		}
	}
	// Plain string polymorphic prop still resolves normally.
	root, _ := parseFirstJsxRoot(t, `<Box as="img" />`)
	opening, _ := OpeningElementOf(root)
	if got := GetElementType(opening, settings); got != "img" {
		t.Errorf(`GetElementType(<Box as="img" />) = %q, want "img"`, got)
	}
}

// PropIsStaticallyDisabled only accepts proven constant false / "false" values
// and rejects dynamic runtime comparisons (`items.length > 0`, `row.id === selected.id`).
func TestPropIsStaticallyDisabled(t *testing.T) {
	disabled := []string{
		`<input autoFocus={false} />`,
		`<input autoFocus="false" />`,
		`<input autoFocus="FALSE" />`,
		`<input autoFocus="&#102;alse" />`,
		`<input autoFocus={"false"} />`,
		"<input autoFocus={`false`} />",
		`<input autoFocus={1 > 2} />`,
		`<input autoFocus={!("x")} />`,
		`<input autoFocus={true && false} />`,
		`<input autoFocus={false || false} />`,
		`<input autoFocus={true ? false : true} />`,
		`<input autoFocus={false as boolean} />`,
		`<input autoFocus={"missing" in { name: 1 }} />`,
		`<input autoFocus={{} instanceof Array} />`,
		"<input autoFocus={`\\n` !== \"\\n\"} />",
		`<input autoFocus={"map" in Array} />`,
		`<input autoFocus={"call" in Math} />`,
	}
	for _, code := range disabled {
		attr, _ := parseAttr(t, code, "autoFocus")
		if !PropIsStaticallyDisabled(attr) {
			t.Errorf("PropIsStaticallyDisabled(%s) = false, want true", code)
		}
	}

	notDisabled := []string{
		`<input autoFocus />`,
		`<input autoFocus={true} />`,
		`<input autoFocus={items.length > 0} />`,
		`<input autoFocus={row.id === selected.id} />`,
		`<input autoFocus={!isEditing} />`,
		`<input autoFocus={cond ? false : true} />`,
		`<input autoFocus={a && false} />`,
		`<input autoFocus={[x] == 1} />`,
		`<input autoFocus={"name" in { name: 1 }} />`,
		`<input autoFocus={[] instanceof Array} />`,
		`<input autoFocus={"a" in obj} />`,
		`<input autoFocus={x instanceof Array} />`,
		`<input autoFocus={(2!) > 1} />`,
		`<input autoFocus={(2 satisfies number) > 1} />`,
		`<input autoFocus={false satisfies boolean} />`,
		`<input autoFocus={"false"!} />`,
		`<input autoFocus={null} />`,
		`<input autoFocus={0} />`,
		`<input autoFocus="" />`,
		// Built-in singletons equal themselves (`true`), nested JS string literals
		// do NOT boolean-coerce in constantOnly mode, and object ToPrimitive is indeterminate.
		`<input autoFocus={Math === Math} />`,
		`<input autoFocus={Array === Array} />`,
		`<input autoFocus={Object === Object} />`,
		`<input autoFocus={!!"false"} />`,
		`<input autoFocus={"false" !== false} />`,
		`<input autoFocus={"FALSE" !== "false"} />`,
		`<input autoFocus={"FALSE" in { FALSE: 1 }} />`,
		`<input autoFocus={"false" && true} />`,
		`<input autoFocus={({ valueOf: () => 1 }) > 0} />`,
		`<input autoFocus={({ valueOf: () => 1 }) == 1} />`,
		// Exponentiation (`**`) and template escape semantics in constantOnly mode.
		`<input autoFocus={2 ** 3 > 1} />`,
		`<input autoFocus={n ** 2 > 0} />`,
		"<input autoFocus={`\\n` === \"\\n\"} />",
		"<input autoFocus={`${\"a\"}\\n` === \"a\\n\"} />",
		`<input autoFocus={"isArray" in Array} />`,
		`<input autoFocus={"max" in Math} />`,
		`<input autoFocus={"f16round" in Math} />`,
	}
	for _, code := range notDisabled {
		attr, _ := parseAttr(t, code, "autoFocus")
		if PropIsStaticallyDisabled(attr) {
			t.Errorf("PropIsStaticallyDisabled(%s) = true, want false", code)
		}
	}
}

// `in`, `instanceof`, BigInt arithmetic/shifts/ordering, nested TS wrappers,
// `**` upstream fallback, reserved global stringification (`Math`), and
// truncated role/label edge cases.
func TestStaticEvalInInstanceofBigIntAndWrappers(t *testing.T) {
	boolCases := []struct {
		name string
		code string
		want bool
	}{
		// `in` operator on object literals and arrays.
		{"in object own key", `<X p={"name" in { name: 1 }} />`, true},
		{"in object missing key", `<X p={"missing" in { name: 1 }} />`, false},
		{"in object spread literal key", `<X p={"name" in { ...{ name: 1 } }} />`, true},
		{"in object prototype key", `<X p={"toString" in {}} />`, true},
		{"in array length", `<X p={"length" in []} />`, true},
		{"in array length eq false", `<X p={("length" in []) === false} />`, false},
		{"in array index present", `<X p={0 in ["a"]} />`, true},
		{"in array index out of bounds", `<X p={1 in ["a"]} />`, false},
		{"in array sparse hole", `<X p={0 in [, "a"]} />`, false},
		{"in array prototype method", `<X p={"map" in []} />`, true},
		{"in array object prototype method", `<X p={"toString" in []} />`, true},
		{"in array non-existent key", `<X p={"foo" in []} />`, false},
		{"in new expression prototype key", `<X p={"toString" in new Foo()} />`, true},
		{"in new expression missing key", `<X p={"foo" in new Foo()} />`, false},
		// `in` on reserved built-in constructors and Math.
		{"in Array constructor instance method is false", `<X p={"map" in Array} />`, false},
		{"in Array constructor static method is true", `<X p={"isArray" in Array} />`, true},
		{"in Array constructor Function.prototype is true", `<X p={"call" in Array} />`, true},
		{"in Array constructor Object.prototype is true", `<X p={"toString" in Array} />`, true},
		{"in Object constructor static method is true", `<X p={"keys" in Object} />`, true},
		{"in Object constructor missing key is false", `<X p={"foo" in Object} />`, false},
		{"in Date constructor static method is true", `<X p={"now" in Date} />`, true},
		{"in Number constructor static method is true", `<X p={"isNaN" in Number} />`, true},
		{"in String constructor static method is true", `<X p={"fromCharCode" in String} />`, true},
		{"in Math own method is true", `<X p={"max" in Math} />`, true},
		{"in Math ES2025 f16round is true", `<X p={"f16round" in Math} />`, true},
		{"in Math constant PI is true", `<X p={"PI" in Math} />`, true},
		{"in Math random is true", `<X p={"random" in Math} />`, true},
		{"in Math Function.prototype is false", `<X p={"call" in Math} />`, false},
		{"in Math Object.prototype is true", `<X p={"toString" in Math} />`, true},
		// `instanceof` operator.
		{"array instanceof Array", `<X p={[] instanceof Array} />`, true},
		{"array instanceof Object", `<X p={[] instanceof Object} />`, true},
		{"object instanceof Object", `<X p={{} instanceof Object} />`, true},
		{"object instanceof Array", `<X p={{} instanceof Array} />`, false},
		{"primitive instanceof String", `<X p={"x" instanceof String} />`, false},
		{"x instanceof Math is false", `<X p={{} instanceof Math} />`, false},
		{"new Foo instanceof Array is false", `<X p={new Foo() instanceof Array} />`, false},
		{"object instanceof anon fn is false", `<X p={{} instanceof (function() {})} />`, false},
		// Built-in singleton identity.
		{"Math === Math", `<X p={Math === Math} />`, true},
		{"Math == Math", `<X p={Math == Math} />`, true},
		{"Array === Array", `<X p={Array === Array} />`, true},
		{"Object === Object", `<X p={Object === Object} />`, true},
		{"Math === Object is false", `<X p={Math === Object} />`, false},
		{"regex === regex is false", `<X p={/a/ === /a/} />`, false},
		{"anon fn === anon fn is false", `<X p={(() => {}) === (() => {})} />`, false},
		// Exact BigInt arithmetic, shifts, and ordering.
		{"bigint div truncates toward zero", `<X p={1n / 2n === 0n} />`, true},
		{"bigint neg div truncates toward zero", `<X p={-5n / 2n === -2n} />`, true},
		{"bigint neg rem keeps dividend sign", `<X p={-5n % 2n === -1n} />`, true},
		{"bigint lsh 32 bits exact", `<X p={(1n << 32n) === 4294967296n} />`, true},
		{"bigint rsh neg floors", `<X p={(-5n >> 1n) === -3n} />`, true},
		{"bigint exact lte beyond 2^53", `<X p={9007199254740993n <= 9007199254740992n} />`, false},
		{"bigint exact gt beyond 2^53", `<X p={9007199254740993n > 9007199254740992n} />`, true},
		{"bigint exact gt float beyond 2^53", `<X p={9007199254740993n > 9007199254740992} />`, true},
		{"bigint lt fractional float", `<X p={1n < 1.5} />`, true},
		// Nested TS wrappers unwrap on recursive operands.
		{"nested satisfies in relational", `<X p={(2 satisfies number) < 1} />`, false},
		{"nested non-null in relational", `<X p={(2!) > 1} />`, true},
		// Reserved global object stringification (`Math` → "[object Math]").
		{"Math == 'Math' is false", `<X p={Math == "Math"} />`, false},
		{"Math == '[object Math]' is true", `<X p={Math == "[object Math]"} />`, true},
		{"Array == 'Array' is false", `<X p={Array == "Array"} />`, false},
	}
	for _, tc := range boolCases {
		t.Run(tc.name, func(t *testing.T) {
			attr, _ := parseAttr(t, tc.code, "p")
			got, ok := PropStaticBoolValue(attr)
			if !ok || got != tc.want {
				t.Fatalf("PropStaticBoolValue(%s) = (%v, %v), want (%v, true)", tc.code, got, ok, tc.want)
			}
		})
	}

	// `1n / 2n` is 0n (falsy) → AltAttributeIsValid false, tabIndex `[1n / 2n]` is 0.
	attr, _ := parseAttr(t, `<img alt={1n / 2n} />`, "alt")
	if AltAttributeIsValid(attr) {
		t.Error("AltAttributeIsValid(alt={1n / 2n}) = true, want false")
	}
	tabAttr, tabSrc := parseAttr(t, `<div tabIndex={[1n / 2n]} />`, "tabIndex")
	if v, ok := LiteralPropToNumber(tabAttr, tabSrc); !ok || v != 0 {
		t.Errorf("LiteralPropToNumber([1n / 2n]) = (%v, %v), want (0, true)", v, ok)
	}
	// Huge BigInt shift and division by zero must not panic or OOM.
	for _, expr := range []string{`1n / 0n`, `1n % 0n`, `1n << 2000000n`, `1n >>> 1n`, `1n + 2`} {
		a, _ := parseAttr(t, `<X p={`+expr+`} />`, "p")
		_ = PropValueIsTruthy(a)
	}
	// `**` falls back to undefined per jsx-ast-utils@3.3.5 BinaryExpression.js.
	attr, _ = parseAttr(t, `<div accessKey={size ** 0} />`, "accessKey")
	if PropValueIsTruthy(attr) {
		t.Error("PropValueIsTruthy(accessKey={size ** 0}) = true, want false")
	}

	// Truncated role array with 256 nulls or >4KB whitespace still exposes trailing invalid token.
	nullPaddedRole := `<div role={["button",` + strings.Repeat("null,", 256) + `"invalid"]} />`
	roleAttr, _ := parseAttr(t, nullPaddedRole, "role")
	if got, ok := LiteralPropArrayAsString(roleAttr); !ok || got != "button,invalid" {
		t.Errorf("LiteralPropArrayAsString(256 nulls) = (%q, %v), want (%q, true)", got, ok, "button,invalid")
	}
	spacePaddedRole := `<div role={["button " + "` + strings.Repeat(" ", 4096) + `" + "invalid"]} />`
	roleAttr, _ = parseAttr(t, spacePaddedRole, "role")
	if got, ok := LiteralPropArrayAsString(roleAttr); !ok || !strings.Contains(got, "invalid") {
		t.Errorf("LiteralPropArrayAsString(4KB spaces + invalid) = (%q, %v), want token containing invalid", got, ok)
	}
	// Empty tokens from consecutive/leading/trailing spaces in truncated arrays are preserved.
	for _, code := range []string{
		`<div role={["button " + "` + strings.Repeat(" ", 4096) + `" + "button"]} />`,
		`<div role={[" " + "` + strings.Repeat(" ", 4096) + `" + "button"]} />`,
		`<div role={["button" + "` + strings.Repeat(" ", 4096) + `"]} />`,
	} {
		a, _ := parseAttr(t, code, "role")
		got, ok := LiteralPropArrayAsString(a)
		if !ok {
			t.Fatalf("LiteralPropArrayAsString(%s) ok=false, want true", code)
		}
		hasEmpty := false
		for _, tok := range strings.Split(got, " ") {
			if tok == "" {
				hasEmpty = true
				break
			}
		}
		if !hasEmpty {
			t.Errorf("LiteralPropArrayAsString(%s) = %q, want empty token preserved in Split(\" \")", code, got)
		}
	}
	// Truncated role array with conditional branch follows the taken branch.
	condTruncRole := `<div role={[true ? ("` + strings.Repeat("row ", 1023) + `" + "main" + " invalid") : "row"]} />`
	roleAttr, _ = parseAttr(t, condTruncRole, "role")
	if got, ok := LiteralPropArrayAsString(roleAttr); !ok || !strings.Contains(got, "invalid") {
		t.Errorf("LiteralPropArrayAsString(conditional truncated) = (%q, %v), want token containing invalid", got, ok)
	}
	// `+("map" in [])` evaluates to 1 (`"map"` is on Array.prototype).
	mapTabAttr, mapTabSrc := parseAttr(t, `<div tabIndex={+("map" in [])} />`, "tabIndex")
	if v, ok := LiteralPropToNumber(mapTabAttr, mapTabSrc); !ok || v != 1 {
		t.Errorf(`LiteralPropToNumber(+("map" in [])) = (%v, %v), want (1, true)`, v, ok)
	}
	// Single-element >4KB string literal array passes its existing string to
	// StringToNumber without truncating at the 4KB writer cap, while invalid
	// suffixes and synthesized >4KB strings still reject.
	longZeroOne := strings.Repeat("0", 4096) + "1"
	longArrAttr, longArrSrc := parseAttr(t, `<div tabIndex={["`+longZeroOne+`"]} />`, "tabIndex")
	if v, ok := LiteralPropToNumber(longArrAttr, longArrSrc); !ok || v != 1 {
		t.Errorf("LiteralPropToNumber([0×4096+'1']) = (%v, %v), want (1, true)", v, ok)
	}
	if v, ok := GetTabIndex(longArrAttr, longArrSrc); !ok || v != 1 {
		t.Errorf("GetTabIndex([0×4096+'1']) = (%v, %v), want (1, true)", v, ok)
	}
	longNullArrAttr, longNullArrSrc := parseAttr(t, `<div tabIndex={[null, "`+longZeroOne+`"]} />`, "tabIndex")
	if v, ok := LiteralPropToNumber(longNullArrAttr, longNullArrSrc); !ok || v != 1 {
		t.Errorf("LiteralPropToNumber([null, 0×4096+'1']) = (%v, %v), want (1, true)", v, ok)
	}
	if v, ok := GetTabIndex(longNullArrAttr, longNullArrSrc); ok {
		t.Errorf("GetTabIndex([null, 0×4096+'1']) = (%v, %v), want (0, false)", v, ok)
	}
	longBadAttr, longBadSrc := parseAttr(t, `<div tabIndex={["`+strings.Repeat("0", 4096)+`x"]} />`, "tabIndex")
	if v, ok := LiteralPropToNumber(longBadAttr, longBadSrc); ok {
		t.Errorf("LiteralPropToNumber([0×4096+'x']) = (%v, %v), want (0, false)", v, ok)
	}
	longSynthAttr, longSynthSrc := parseAttr(t, `<div tabIndex={["`+strings.Repeat("0", 4096)+`" + "1"]} />`, "tabIndex")
	if v, ok := LiteralPropToNumber(longSynthAttr, longSynthSrc); ok {
		t.Errorf("LiteralPropToNumber([0×4096 + '1']) = (%v, %v), want (0, false)", v, ok)
	}
	longNestedAttr, longNestedSrc := parseAttr(t, `<div tabIndex={[["`+longZeroOne+`"]]} />`, "tabIndex")
	if v, ok := LiteralPropToNumber(longNestedAttr, longNestedSrc); !ok || v != 1 {
		t.Errorf("LiteralPropToNumber([[0×4096+'1']]) = (%v, %v), want (1, true)", v, ok)
	}
	// Single-pass evalArrayToNumber preserves >4KB literal strings returned by
	// ConditionalExpression / LogicalExpression while keeping synthesized `+`
	// capped at 4KB and `[true]` / `[false]` coercing to NaN.
	longOneSpaces := "1" + strings.Repeat(" ", 4096)
	for _, tc := range []struct {
		name string
		code string
		want float64
		ok   bool
	}{
		{"conditional >4KB literal", `<div tabIndex={[true ? "` + longOneSpaces + `" : "0"]} />`, 1, true},
		{"logical >4KB literal", `<div tabIndex={[true && "` + longOneSpaces + `"]} />`, 1, true},
		{"null-filtered conditional >4KB literal", `<div tabIndex={[null, true ? "` + longOneSpaces + `" : "0"]} />`, 1, true},
		{"nested conditional >4KB literal", `<div tabIndex={[[true ? "` + longOneSpaces + `" : "0"]]} />`, 1, true},
		{"synthesized concat >4KB stays capped", `<div tabIndex={[true ? ("1" + "` + strings.Repeat(" ", 4096) + `") : "0"]} />`, 0, false},
		{"bool true in array is NaN", `<div tabIndex={[true]} />`, 0, false},
		{"bool false in array is NaN", `<div tabIndex={[false]} />`, 0, false},
		{"null in array is 0", `<div tabIndex={[null]} />`, 0, true},
		{"undefined in array is 0", `<div tabIndex={[undefined]} />`, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, s := parseAttr(t, tc.code, "tabIndex")
			if v, ok := LiteralPropToNumber(a, s); ok != tc.ok || (tc.ok && v != tc.want) {
				t.Errorf("LiteralPropToNumber(%s) = (%v, %v), want (%v, %v)", tc.name, v, ok, tc.want, tc.ok)
			}
		})
	}
	// Nested `+[+[...[1]...]]` must evaluate linearly (never O(2^N) double-evaluating
	// elements through separate array conversion passes).
	nestedUnarySrc := `<div tabIndex={` + strings.Repeat("+[", 20) + "1" + strings.Repeat("]", 20) + `} />`
	nestedUnaryAttr, nestedUnaryFullSrc := parseAttr(t, nestedUnarySrc, "tabIndex")
	var nestedVal float64
	var nestedOK bool
	allocs := testing.AllocsPerRun(1, func() {
		nestedVal, nestedOK = LiteralPropToNumber(nestedUnaryAttr, nestedUnaryFullSrc)
	})
	if !nestedOK || nestedVal != 1 {
		t.Errorf("LiteralPropToNumber(+[×20 1]) = (%v, %v), want (1, true)", nestedVal, nestedOK)
	}
	if allocs > 500 {
		t.Errorf("LiteralPropToNumber(+[×20 1]) allocated %.0f times, want linear (< 500)", allocs)
	}

	// Truncated aria-label with >4KB leading spaces distinguishes trailing text vs whitespace-only.
	elemType := func(n *ast.Node) string { return reactutil.GetJsxElementTypeString(n) }
	labelWithText := `<button aria-label={"` + strings.Repeat(" ", 4096) + `" + "Save"} />`
	root, _ := parseFirstJsxRoot(t, labelWithText)
	if !MayHaveAccessibleLabel(root, 0, 2, nil, nil, elemType, nil) {
		t.Error("MayHaveAccessibleLabel(4KB spaces + Save) = false, want true")
	}
	labelWithZero := `<button aria-label={"` + strings.Repeat(" ", 4096) + `" + 0} />`
	root, _ = parseFirstJsxRoot(t, labelWithZero)
	if !MayHaveAccessibleLabel(root, 0, 2, nil, nil, elemType, nil) {
		t.Error("MayHaveAccessibleLabel(4KB spaces + 0) = false, want true")
	}
	labelSpacesOnly := `<button aria-label={"` + strings.Repeat(" ", 4096) + `" + "` + strings.Repeat(" ", 1000) + `"} />`
	root, _ = parseFirstJsxRoot(t, labelSpacesOnly)
	if MayHaveAccessibleLabel(root, 0, 2, nil, nil, elemType, nil) {
		t.Error("MayHaveAccessibleLabel(5KB spaces only) = true, want false")
	}
}

// Bug 10: staticEvalBinary returns jvString for assignment expressions.
func TestStaticEvalAssignmentIsString(t *testing.T) {
	for _, tc := range []struct {
		code string
		want string
	}{
		{`<iframe title={x = "hello"} />`, "x = hello"},
		{`<iframe title={x += "world"} />`, "x += world"},
		{`<iframe title={x ||= "fallback"} />`, "x ||= fallback"},
	} {
		attr, _ := parseAttr(t, tc.code, "title")
		if !PropValueIsTruthyString(attr) {
			t.Errorf("PropValueIsTruthyString(%s) = false, want true", tc.code)
		}
		if s, ok := PropStaticStringValue(attr); !ok || s != tc.want {
			t.Errorf("PropStaticStringValue(%s) = (%q, %v), want (%q, true)", tc.code, s, ok, tc.want)
		}
	}
}

// Bug 11: IsDisabledElement and AttributeIsExplicitUndefined handle TS assertions
// and expressions resolving to undefined.
func TestIsDisabledElementAndExplicitUndefined(t *testing.T) {
	notDisabled := []string{
		`<button disabled={undefined} />`,
		`<button disabled={undefined as any} />`,
		`<button disabled={void 0} />`,
		`<button disabled={typeof x} />`,
		`<button disabled={false || undefined} />`,
		`<button disabled={true && undefined} />`,
		`<button disabled={false ? true : undefined} />`,
		`<button disabled={null ?? undefined} />`,
		`<button {...{ disabled: undefined as any }} />`,
		`<button {...{ disabled: void 0 }} />`,
	}
	for _, code := range notDisabled {
		attrs, _ := parseAttrs(t, code)
		if IsDisabledElement(attrs) {
			t.Errorf("IsDisabledElement(%s) = true, want false", code)
		}
	}

	disabled := []string{
		`<button disabled />`,
		`<button disabled={false} />`,
		`<button disabled={null} />`,
		`<button disabled={undefined!} />`,
		`<button disabled={someVar} />`,
		`<button aria-disabled="&#116;rue" />`,
	}
	for _, code := range disabled {
		attrs, _ := parseAttrs(t, code)
		if !IsDisabledElement(attrs) {
			t.Errorf("IsDisabledElement(%s) = false, want true", code)
		}
	}

	// AttributeIsExplicitUndefined unwraps TS type assertions but not `!`.
	attr, _ := parseAttr(t, `<button disabled={undefined as any} />`, "disabled")
	if !AttributeIsExplicitUndefined(attr) {
		t.Error(`AttributeIsExplicitUndefined(disabled={undefined as any}) = false, want true`)
	}
	attr, _ = parseAttr(t, `<button disabled={undefined!} />`, "disabled")
	if AttributeIsExplicitUndefined(attr) {
		t.Error(`AttributeIsExplicitUndefined(disabled={undefined!}) = true, want false`)
	}
}

// Bug 12: IsContentEditable checks double quotes and honors first-match semantics
// including literal object spreads.
func TestIsContentEditable(t *testing.T) {
	editable := []string{
		`<div contentEditable="true" />`,
		`<div contenteditable="true" />`,
		`<div {...{ contentEditable: "true" }} />`,
		`<div {...{ contentEditable: ("true") }} />`,
	}
	for _, code := range editable {
		attrs, _ := parseAttrs(t, code)
		if !IsContentEditable(attrs) {
			t.Errorf("IsContentEditable(%s) = false, want true", code)
		}
	}

	notEditable := []string{
		`<div contentEditable='true' />`,
		`<div {...{ contentEditable: 'true' }} />`,
		`<div {...{ contentEditable: "false" }} contentEditable="true" />`,
		`<div {...{ contentEditable: true }} contentEditable="true" />`,
		`<div {...{ contentEditable() {} }} contentEditable="true" />`,
		`<div {...{ contentEditable: "\x74rue" }} />`,
		`<div {...{ contentEditable: "\u0074rue" }} />`,
		`<div {...{ contentEditable: "tru\e" }} />`,
		"<div {...{ contentEditable: \"tr\\\nue\" }} />",
		`<div {...{ contentEditable: "\164rue" }} />`,
		`<div contentEditable="&#116;rue" />`,
		`<div contentEditable={"true"} />`,
		`<div contentEditable />`,
	}
	for _, code := range notEditable {
		attrs, _ := parseAttrs(t, code)
		if IsContentEditable(attrs) {
			t.Errorf("IsContentEditable(%s) = true, want false", code)
		}
	}
}

func referenceIsInteractiveElement(tagName string, attrs []*ast.Node) bool {
	if !IsDOMElement(tagName) {
		return false
	}
	for _, s := range interactiveElementRoleSchemas {
		if s.Name == tagName && schemaMatchesAttrs(s, attrs) {
			return true
		}
	}
	for _, s := range nonInteractiveElementRoleSchemas {
		if s.Name == tagName && schemaMatchesAttrs(s, attrs) {
			return false
		}
	}
	for _, s := range interactiveElementAXSchemas {
		if s.Name == tagName && schemaMatchesAttrs(s, attrs) {
			return true
		}
	}
	return false
}

func referenceIsNonInteractiveElement(tagName string, attrs []*ast.Node) bool {
	if !IsDOMElement(tagName) || tagName == "header" {
		return false
	}
	if tagName != "td" {
		for _, s := range strictNonInteractiveElementRoleSchemas {
			if s.Name == tagName && schemaMatchesAttrs(s, attrs) {
				return true
			}
		}
		for _, s := range interactiveElementRoleSchemas {
			if s.Name == tagName && schemaMatchesAttrs(s, attrs) {
				return false
			}
		}
	}
	for _, s := range nonInteractiveElementAXSchemas {
		if s.Name == tagName && schemaMatchesAttrs(s, attrs) {
			return true
		}
	}
	return false
}

func TestPreIndexedElementSchemaParity(t *testing.T) {
	attrVariants := []string{
		"",
		`href="/x"`,
		`href=""`,
		`type="button"`,
		`type="checkbox"`,
		`type="text"`,
		`type="hidden"`,
		`type="email" list="d"`,
		`aria-label="x"`,
		`aria-labelledby="id"`,
		`name="f"`,
		`alt=""`,
		`alt="img"`,
		`usemap="#m"`,
		`multiple`,
		`size="3"`,
		`multiple size="3"`,
		`scope="col"`,
		`scope="row"`,
		`{...props}`,
		`{...{ href: "/x" }}`,
	}
	parsedAttrs := make([][]*ast.Node, len(attrVariants))
	for i, v := range attrVariants {
		attrs, _ := parseAttrs(t, "<x "+v+" />")
		parsedAttrs[i] = attrs
	}

	tags := append([]string{"CustomComponent", "DIV", "Header", "A", ""}, DomElements...)
	for _, tag := range tags {
		for i, attrs := range parsedAttrs {
			gotInter := IsInteractiveElement(tag, attrs)
			wantInter := referenceIsInteractiveElement(tag, attrs)
			if gotInter != wantInter {
				t.Errorf("IsInteractiveElement(%q, %q) = %v, want %v", tag, attrVariants[i], gotInter, wantInter)
			}
			gotNonInter := IsNonInteractiveElement(tag, attrs)
			wantNonInter := referenceIsNonInteractiveElement(tag, attrs)
			if gotNonInter != wantNonInter {
				t.Errorf("IsNonInteractiveElement(%q, %q) = %v, want %v", tag, attrVariants[i], gotNonInter, wantNonInter)
			}
		}
	}
}

func TestPropNameSetParityAndZeroAlloc(t *testing.T) {
	exact64 := "on" + strings.Repeat("a", 62)
	exact65 := "on" + strings.Repeat("b", 63)
	shrinkFrom66 := "ON" + strings.Repeat("I", 32) // matched by 66-byte "on" + 32x Turkish dotless ı
	longName := "on" + strings.Repeat("VeryLongHandler", 6)
	entries := append([]string{"", "onClick", "onKeyDown", "ßProp", "üAttr", exact64, exact65, shrinkFrom66, longName}, InteractiveEventHandlerNames...)
	set := NewPropNameSet(entries)

	queries := []string{
		"",
		"onClick",
		"ONCLICK",
		"onclick",
		"onClıck", // Turkish dotless ı uppercases to I -> ONCLICK
		"onKeyDown",
		"onMouseMove",
		"onChange",
		"className",
		"id",
		"ssProp",
		"SSPROP",
		"ßProp",
		"ÜATTR",
		"üattr",
		exact64,
		strings.ToUpper(exact64),
		exact64[:63] + "Z",
		exact65,
		strings.ToUpper(exact65),
		exact65[:64] + "Z",
		"on" + strings.Repeat("ı", 32), // 66 UTF-8 bytes -> 34 ASCII bytes "ON" + 32x "I"
		longName,
		strings.ToUpper(longName),
		longName + "Extra",
		"o",
		"on",
		"onSomethingWayTooLongForStandardHandlers",
	}
	for _, q := range queries {
		want := false
		for _, e := range entries {
			if ecmascript.EqualsWhenUppercased(q, e) {
				want = true
				break
			}
		}
		if got := set.Has(q); got != want {
			t.Errorf("PropNameSet.Has(%q) = %v, want %v", q, got, want)
		}
	}

	// Empty set always returns false.
	var empty PropNameSet
	if empty.Has("onClick") || empty.Has("") {
		t.Error("empty PropNameSet.Has returned true")
	}

	// ASCII lookups (hits and misses, including 64-byte and 65-byte boundaries)
	// must not allocate.
	miss64 := "on" + strings.Repeat("z", 62)
	miss65 := "on" + strings.Repeat("z", 63)
	hit64Mixed := "On" + strings.Repeat("a", 62)
	hit65Mixed := "On" + strings.Repeat("b", 63)
	if allocs := testing.AllocsPerRun(50, func() {
		if !InteractiveEventHandlerSet.Has("onClick") {
			t.Fatal("expected hit")
		}
		if !InteractiveEventHandlerSet.Has("ONKEYDOWN") {
			t.Fatal("expected hit")
		}
		if InteractiveEventHandlerSet.Has("className") {
			t.Fatal("expected miss")
		}
		if InteractiveEventHandlerSet.Has("onChange") {
			t.Fatal("expected miss")
		}
		if InteractiveEventHandlerSet.Has("on") {
			t.Fatal("expected miss")
		}
		if InteractiveEventHandlerSet.Has(miss64) {
			t.Fatal("expected 64-byte miss")
		}
		if InteractiveEventHandlerSet.Has(miss65) {
			t.Fatal("expected 65-byte miss")
		}
		if !set.Has(hit64Mixed) {
			t.Fatal("expected 64-byte hit")
		}
		if !set.Has(hit65Mixed) {
			t.Fatal("expected 65-byte hit")
		}
		if set.Has(miss64) {
			t.Fatal("expected 64-byte miss on set with long entries")
		}
		if set.Has(miss65) {
			t.Fatal("expected 65-byte miss on set with long entries")
		}
	}); allocs != 0 {
		t.Errorf("PropNameSet.Has allocated %v times, want 0", allocs)
	}

	// 128 distinct 65-byte ASCII handlers must resolve in O(1) with 0 allocs.
	long128 := make([]string, 128)
	for i := range 128 {
		long128[i] = fmt.Sprintf("onHandler%03d%s", i, strings.Repeat("x", 53))
	}
	longSet := NewPropNameSet(long128)
	hitFirst := "ON" + long128[0][2:]
	hitLast := "ON" + long128[127][2:]
	missLong := "onHandler999" + strings.Repeat("x", 53)
	for _, h := range long128 {
		if !longSet.Has(h) {
			t.Fatalf("longSet.Has(%q) = false, want true", h)
		}
	}
	if longSet.Has(missLong) {
		t.Fatalf("longSet.Has(%q) = true, want false", missLong)
	}
	if allocs := testing.AllocsPerRun(50, func() {
		if !longSet.Has(hitFirst) || !longSet.Has(hitLast) {
			t.Fatal("expected 65-byte hit")
		}
		if longSet.Has(missLong) {
			t.Fatal("expected 65-byte miss")
		}
	}); allocs != 0 {
		t.Errorf("PropNameSet.Has (128x 65-byte entries) allocated %v times, want 0", allocs)
	}
}

func TestHasNonNullInteractiveHandlerEdgeCases(t *testing.T) {
	set := NewPropNameSet([]string{"onClick", "onMouseDown"})
	cases := []struct {
		code            string
		wantWithSpreads bool
		wantStrict      bool
	}{
		{`<div />`, false, false},
		{`<div className="x" />`, false, false},
		{`<div onClick={fn} />`, true, true},
		{`<div onclick={fn} />`, true, true},
		{`<div onClick={null} />`, false, false},
		{`<div onClick={undefined} />`, false, false},
		// Duplicate direct attributes: first occurrence wins per upstream getProp.
		{`<div onClick={null} onClick={fn} />`, false, false},
		{`<div onclick={null} onClick={fn} />`, false, false},
		{`<div onClick={undefined} onClick={fn} />`, false, false},
		// Multiple distinct nullish handlers followed by duplicates of each.
		{`<div onClick={null} onMouseDown={null} ONCLICK={fn} ONMOUSEDOWN={fn} />`, false, false},
		// First handler nullish, second distinct handler non-null.
		{`<div onClick={null} onMouseDown={fn} />`, true, true},
		// Spread-only: opaque under hasProp(spreadStrict: true) in both modes.
		{`<div {...{ onClick: fn }} />`, false, false},
		// Literal spread before direct: differs between resolveLiteralSpreads=true vs false.
		{`<div {...{ onClick: null }} onClick={fn} />`, false, true},
		{`<div {...{ onClick: fn }} onClick={null} />`, true, false},
		{`<div {...{ onClick: null }} onClick={fn} onClick={fn2} />`, false, true},
		{`<div {...{ onClick: null }} {...{ onMouseDown: fn }} onClick={fn} onMouseDown={null} />`, true, true},
		// Duplicate keys inside the same literal spread: first key wins (matches FindAttributeByName).
		{`<div {...{ onClick: null, onClick: fn }} onClick={fn2} />`, false, true},
		{`<div {...{ onClick: fn, onClick: null }} onClick={null} />`, true, false},
		// Nested spread + property inside literal spread (SpreadAssignment ignored, identifier matched).
		{`<div {...{ ...inner, onClick: fn }} onClick={null} />`, true, false},
		{`<div {...{ ...inner, onClick: null }} onClick={fn} />`, false, true},
		// Methods, getters, shorthand, computed identifier vs computed string key in literal spread.
		{`<div {...{ onClick() {} }} onClick={null} />`, true, false},
		{`<div {...{ get onClick() { return fn; } }} onClick={null} />`, true, false},
		{`<div {...{ onClick }} onClick={null} />`, true, false},
		{`<div {...{ [onClick]: fn }} onClick={null} />`, true, false},
		{`<div {...{ ["onClick"]: fn }} onClick={null} />`, false, false},
		// Parenthesized object literal vs TS-wrapped (opaque) spread.
		{`<div {...({ onClick: null })} onClick={fn} />`, false, true},
		{`<div {...({ onClick: null } as any)} onClick={fn} />`, true, true},
		// Direct before literal spread: first occurrence is direct in both modes.
		{`<div onClick={null} {...{ onClick: fn }} />`, false, false},
		{`<div onClick={null} {...{ onClick: fn }} onClick={fn2} />`, false, false},
		// Non-literal spread before direct: opaque, falls through to direct.
		{`<div {...props} onClick={fn} />`, true, true},
		{`<div {...props} onClick={null} />`, false, false},
		{`<li {...rest} onMouseDown={null} onMouseUp={null} onKeyDown={null} onClick={fn} />`, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			attrs, _ := parseAttrs(t, tc.code)
			if got := HasNonNullInteractiveHandler(attrs, &set, true); got != tc.wantWithSpreads {
				t.Errorf("HasNonNullInteractiveHandler(%s, resolveLiteralSpreads=true) = %v, want %v", tc.code, got, tc.wantWithSpreads)
			}
			if got := HasNonNullInteractiveHandler(attrs, &set, false); got != tc.wantStrict {
				t.Errorf("HasNonNullInteractiveHandler(%s, resolveLiteralSpreads=false) = %v, want %v", tc.code, got, tc.wantStrict)
			}
		})
	}

	// "key" is excluded from literal spread expansion in FindAttributeByName.
	keySet := NewPropNameSet([]string{"key"})
	keyAttrs, _ := parseAttrs(t, `<li {...{ key: null }} key="x" />`)
	if !HasNonNullInteractiveHandler(keyAttrs, &keySet, true) {
		t.Error(`HasNonNullInteractiveHandler(<li {...{ key: null }} key="x" />, {"key"}, true) = false, want true`)
	}

	// Non-literal spread followed by 127 distinct nullish handlers + final non-null
	// handler must stay single-pass O(N) with exact parity.
	manyHandlers := make([]string, 128)
	var restSB strings.Builder
	restSB.WriteString("<li {...rest} ")
	for i := range 127 {
		h := fmt.Sprintf("onCustom%d", i)
		manyHandlers[i] = h
		fmt.Fprintf(&restSB, "%s={null} ", h)
	}
	manyHandlers[127] = "onClick"
	restSB.WriteString("onClick={fn} />")
	manySet := NewPropNameSet(manyHandlers)
	restAttrs, _ := parseAttrs(t, restSB.String())
	if !HasNonNullInteractiveHandler(restAttrs, &manySet, true) {
		t.Error("non-literal spread + 127 nullish handlers + onClick={fn} = false, want true")
	}
	if !HasNonNullInteractiveHandler(restAttrs, &manySet, false) {
		t.Error("non-literal spread + 127 nullish handlers + onClick={fn} (strict) = false, want true")
	}

	// Regression for quadratic prefix re-scan: 512 unrelated data-* props
	// followed by 512 duplicate casings of a nullish handler.
	var sb strings.Builder
	sb.WriteString("<div ")
	for i := range 512 {
		fmt.Fprintf(&sb, `data-p%d="v" `, i)
	}
	sb.WriteString(`onDoubleClick={null} `)
	for i := range 511 {
		if i%2 == 0 {
			sb.WriteString(`ONDOUBLECLICK={fn} `)
		} else {
			sb.WriteString(`ondoubleclick={fn} `)
		}
	}
	sb.WriteString("/>")
	longAttrs, _ := parseAttrs(t, sb.String())
	if HasNonNullInteractiveHandler(longAttrs, &InteractiveEventHandlerSet, true) {
		t.Error("512 data-* + 512 duplicate nullish onDoubleClick (resolveLiteralSpreads=true) = true, want false")
	}
	if HasNonNullInteractiveHandler(longAttrs, &InteractiveEventHandlerSet, false) {
		t.Error("512 data-* + 512 duplicate nullish onDoubleClick (resolveLiteralSpreads=false) = true, want false")
	}
	// Single nullish handler repeated 512 times must not allocate.
	if allocs := testing.AllocsPerRun(20, func() {
		if HasNonNullInteractiveHandler(longAttrs, &InteractiveEventHandlerSet, false) {
			t.Fatal("expected false")
		}
	}); allocs != 0 {
		t.Errorf("HasNonNullInteractiveHandler (single nullish handler duplicates) allocated %v times, want 0", allocs)
	}

	// Same stress shape with a preceding literal spread overriding to null.
	var spreadSB strings.Builder
	spreadSB.WriteString("<div {...{ onDoubleClick: null }} ")
	for i := range 512 {
		fmt.Fprintf(&spreadSB, `data-p%d="v" `, i)
	}
	for i := range 512 {
		if i%2 == 0 {
			spreadSB.WriteString(`onDoubleClick={fn} `)
		} else {
			spreadSB.WriteString(`ONDOUBLECLICK={fn} `)
		}
	}
	spreadSB.WriteString("/>")
	spreadLongAttrs, _ := parseAttrs(t, spreadSB.String())
	if HasNonNullInteractiveHandler(spreadLongAttrs, &InteractiveEventHandlerSet, true) {
		t.Error("literal spread null + 512 data-* + 512 direct onDoubleClick (resolveLiteralSpreads=true) = true, want false")
	}
	if !HasNonNullInteractiveHandler(spreadLongAttrs, &InteractiveEventHandlerSet, false) {
		t.Error("literal spread null + 512 data-* + 512 direct onDoubleClick (resolveLiteralSpreads=false) = false, want true")
	}

	// Spread-only elements (and trailing spreads after a nullish direct handler)
	// must not scan spread properties or allocate literalSpreadProps.
	var spreadOnlySB strings.Builder
	spreadOnlySB.WriteString("<li {...{ onClick")
	for i := range 127 {
		fmt.Fprintf(&spreadOnlySB, ", k%d: %d", i, i)
	}
	spreadOnlySB.WriteString(` }} className="x" />`)
	spreadOnlyAttrs, _ := parseAttrs(t, spreadOnlySB.String())
	if HasNonNullInteractiveHandler(spreadOnlyAttrs, &InteractiveEventHandlerSet, true) {
		t.Error("spread-only literal element returned true, want false")
	}
	if allocs := testing.AllocsPerRun(50, func() {
		if HasNonNullInteractiveHandler(spreadOnlyAttrs, &InteractiveEventHandlerSet, true) {
			t.Fatal("expected false")
		}
	}); allocs != 0 {
		t.Errorf("HasNonNullInteractiveHandler (spread-only element) allocated %v times, want 0", allocs)
	}

	// Interleaved literal spreads and multiple direct handlers preserve exact
	// first-occurrence precedence when flushing the spread cursor monotonically.
	interleavedFalse, _ := parseAttrs(t, `<li {...{ onClick: null }} onMouseDown={null} {...{ onMouseDown: fn }} onClick={fn2} />`)
	if HasNonNullInteractiveHandler(interleavedFalse, &set, true) {
		t.Error("interleaved nullish spreads + direct handlers = true, want false")
	}
	interleavedTrue, _ := parseAttrs(t, `<li onClick={null} {...{ onClick: fn, onMouseDown: fn2 }} onMouseDown={null} />`)
	if !HasNonNullInteractiveHandler(interleavedTrue, &set, true) {
		t.Error("direct nullish onClick + literal spread onMouseDown + direct nullish onMouseDown = false, want true")
	}
}

func TestLiteralCoerceSingleNormalizationNonASCII(t *testing.T) {
	// ASCII true/false variants coerce without allocating.
	if allocs := testing.AllocsPerRun(50, func() {
		if v := jsxAstUtilsLiteralCoerce("true"); v.Kind != jvBool || !v.Bool {
			t.Fatal("expected true")
		}
		if v := jsxAstUtilsLiteralCoerce("TRUE"); v.Kind != jvBool || !v.Bool {
			t.Fatal("expected true")
		}
		if v := jsxAstUtilsLiteralCoerce("FaLsE"); v.Kind != jvBool || v.Bool {
			t.Fatal("expected false")
		}
		if v := jsxAstUtilsLiteralCoerce("Button"); v.Kind != jvString || v.Str != "Button" {
			t.Fatal("expected string")
		}
	}); allocs != 0 {
		t.Errorf("jsxAstUtilsLiteralCoerce (ASCII) allocated %v times, want 0", allocs)
	}

	// Non-ASCII strings must return unchanged and normalize at most once.
	nonASCII := "打开菜单"
	if v := jsxAstUtilsLiteralCoerce(nonASCII); v.Kind != jvString || v.Str != nonASCII {
		t.Errorf("jsxAstUtilsLiteralCoerce(%q) = %+v, want jvString(%q)", nonASCII, v, nonASCII)
	}
	baselineAllocs := testing.AllocsPerRun(50, func() {
		_ = ecmascript.StringToLowerCase(nonASCII)
	})
	gotAllocs := testing.AllocsPerRun(50, func() {
		_ = jsxAstUtilsLiteralCoerce(nonASCII)
	})
	if gotAllocs > baselineAllocs {
		t.Errorf("jsxAstUtilsLiteralCoerce(%q) allocated %v times, want <= %v (single StringToLowerCase)", nonASCII, gotAllocs, baselineAllocs)
	}
}

func TestGetElementTypeSettingsCachingAndParity(t *testing.T) {
	settingsCases := []struct {
		name               string
		settings           map[string]interface{}
		wantCachedAllowMap bool
	}{
		{"nil settings", nil, false},
		{"non-a11y settings", map[string]interface{}{"react": map[string]interface{}{"version": "18"}}, false},
		{"empty a11y settings", map[string]interface{}{"jsx-a11y": map[string]interface{}{}}, false},
		{"non-string components only", map[string]interface{}{"jsx-a11y": map[string]interface{}{"components": map[string]interface{}{"Foo": 123}}}, false},
		{"components only", map[string]interface{}{"jsx-a11y": map[string]interface{}{"components": map[string]interface{}{"Link": "a", "Empty": ""}}}, false},
		{"polymorphic only", map[string]interface{}{"jsx-a11y": map[string]interface{}{"polymorphicPropName": "as"}}, false},
		{"polymorphic with empty allowList", map[string]interface{}{"jsx-a11y": map[string]interface{}{"polymorphicPropName": "as", "polymorphicAllowList": []interface{}{}}}, false},
		{"polymorphic with allowList and components", map[string]interface{}{
			"jsx-a11y": map[string]interface{}{
				"polymorphicPropName":  "as",
				"polymorphicAllowList": []interface{}{"Box", "Text"},
				"components":           map[string]interface{}{"CustomImg": "img", "Link": "a"},
			},
		}, true},
	}
	jsxSnippets := []string{
		`<div />`,
		`<Link />`,
		`<Empty />`,
		`<Box as="button" />`,
		`<Box as="CustomImg" />`,
		`<Other as="button" />`,
		`<Box as={dynamicVar} />`,
		`<Box as={["img"]} />`,
	}

	for _, sc := range settingsCases {
		t.Run(sc.name, func(t *testing.T) {
			env := &rule.RuleEnvironment{Settings: sc.settings}
			fc := rule.NewFileCacheWithEnvironment("/", env)
			ctx := rule.RuleContext{Settings: sc.settings}.WithFileCache(fc)

			first := GetElementTypeSettings(ctx)
			second := GetElementTypeSettings(ctx)
			otherFileCtx := rule.RuleContext{Settings: sc.settings}.WithFileCache(rule.NewFileCacheWithEnvironment("/", env))
			acrossFiles := GetElementTypeSettings(otherFileCtx)
			if sc.wantCachedAllowMap {
				if len(first.polymorphicAllowList) == 0 {
					t.Fatal("expected non-empty polymorphicAllowList")
				}
				if reflect.ValueOf(first.polymorphicAllowList).Pointer() != reflect.ValueOf(second.polymorphicAllowList).Pointer() {
					t.Error("GetElementTypeSettings did not reuse cached polymorphicAllowList across calls on same FileCache")
				}
				if reflect.ValueOf(first.polymorphicAllowList).Pointer() != reflect.ValueOf(acrossFiles.polymorphicAllowList).Pointer() {
					t.Error("GetElementTypeSettings did not reuse cached polymorphicAllowList across files sharing RuleEnvironment")
				}
			}
			for _, snippet := range jsxSnippets {
				root, _ := parseFirstJsxRoot(t, snippet)
				opening, _ := OpeningElementOf(root)
				got := first.ElementType(opening)
				want := GetElementType(opening, sc.settings)
				if got != want {
					t.Errorf("ElementType(%s) = %q, want %q", snippet, got, want)
				}
			}
		})
	}

	// Regression: GetElementTypeSettings with 128 configured components must
	// borrow the immutable components map directly with 0 allocations per file
	// (no per-file map copy or FileCache allocation).
	largeComponents := make(map[string]interface{}, 128)
	for i := range 128 {
		largeComponents[fmt.Sprintf("Comp%d", i)] = "div"
	}
	largeSettings := map[string]interface{}{
		"jsx-a11y": map[string]interface{}{
			"components": largeComponents,
		},
	}
	env := &rule.RuleEnvironment{Settings: largeSettings}
	fc := rule.NewFileCacheWithEnvironment("/", env)
	ctx := rule.RuleContext{Settings: largeSettings}.WithFileCache(fc)
	var sink ElementTypeSettings
	if allocs := testing.AllocsPerRun(50, func() {
		sink = GetElementTypeSettings(ctx)
	}); allocs != 0 {
		t.Errorf("GetElementTypeSettings with 128 components allocated %v times, want 0", allocs)
	}
	if reflect.ValueOf(sink.components).Pointer() != reflect.ValueOf(largeComponents).Pointer() {
		t.Error("GetElementTypeSettings copied components map instead of referencing settings directly")
	}
}
