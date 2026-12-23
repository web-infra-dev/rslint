package reactutil

import (
	"encoding/json"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
)

func TestParseReactVersion(t *testing.T) {
	t.Parallel()

	settings := func(values map[string]interface{}) map[string]interface{} {
		return map[string]interface{}{"react": values}
	}
	for _, testCase := range []struct {
		name     string
		settings map[string]interface{}
		want     [3]int
	}{
		{name: "absent defaults to latest", want: [3]int{999, 999, 999}},
		{name: "explicit string", settings: settings(map[string]interface{}{"version": "18.2"}), want: [3]int{18, 2, 0}},
		{name: "default version", settings: settings(map[string]interface{}{"defaultVersion": "18.2.0"}), want: [3]int{18, 2, 0}},
		{name: "explicit version wins over default", settings: settings(map[string]interface{}{"version": "19.0.0", "defaultVersion": "18.2.0"}), want: [3]int{19, 0, 0}},
		{name: "invalid explicit uses default", settings: settings(map[string]interface{}{"version": "invalid", "defaultVersion": "18.2.0"}), want: [3]int{18, 2, 0}},
		{name: "numeric version", settings: settings(map[string]interface{}{"version": 17}), want: [3]int{17, 0, 0}},
		{name: "decimal numeric version", settings: settings(map[string]interface{}{"version": 17.2}), want: [3]int{17, 2, 0}},
		{name: "decoded numeric version", settings: settings(map[string]interface{}{"version": json.Number("17.2")}), want: [3]int{17, 2, 0}},
		{name: "negative numeric version", settings: settings(map[string]interface{}{"version": -1, "defaultVersion": "18.2.0"}), want: [3]int{1, 0, 0}},
		{name: "false version is absent", settings: settings(map[string]interface{}{"version": false, "defaultVersion": "18.2.0"}), want: [3]int{18, 2, 0}},
		{name: "detect uses fallback", settings: settings(map[string]interface{}{"version": "detect", "defaultVersion": "18.2.0"}), want: [3]int{18, 2, 0}},
		{name: "detect without fallback remains latest", settings: settings(map[string]interface{}{"version": "detect"}), want: [3]int{999, 999, 999}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			major, minor, patch := ParseReactVersion(testCase.settings)
			if got := [3]int{major, minor, patch}; got != testCase.want {
				t.Fatalf("ParseReactVersion() = %v, want %v", got, testCase.want)
			}
		})
	}
}

// TestJsxAnnotationInComment pins the port of upstream pragmaUtil's
// `/@jsx\s+([^\s]+)/` to the cases where a compiled RE2 pattern would answer
// differently, or where the marker is only a prefix of a longer annotation.
func TestJsxAnnotationInComment(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		name  string
		value string
		want  string
	}{
		{name: "plain", value: " @jsx Preact.h ", want: "Preact.h"},
		{name: "tab separated", value: " @jsx\tPreact ", want: "Preact"},
		{name: "newline separated", value: " @jsx\nPreact ", want: "Preact"},
		{name: "javascript-only whitespace", value: " @jsx Preact ", want: "Preact"},
		{name: "no whitespace after marker", value: " @jsxPreact ", want: ""},
		{name: "longer marker is not a match", value: " @jsxFrag Preact.Fragment ", want: ""},
		{name: "later annotation after a non-match", value: " @jsxFrag F @jsx Preact ", want: "Preact"},
		{name: "nothing after the marker", value: " @jsx ", want: ""},
		{name: "absent", value: " nothing to see ", want: ""},
		{name: "non-identifier is still an annotation", value: " @jsx Foo-Bar ", want: "Foo-Bar"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got, found := jsxAnnotationInComment(testCase.value)
			if testCase.want == "" {
				if found {
					t.Fatalf("jsxAnnotationInComment(%q) = %q, true; want not found", testCase.value, got)
				}
				return
			}
			if !found || got != testCase.want {
				t.Fatalf("jsxAnnotationInComment(%q) = %q, %v; want %q, true", testCase.value, got, found, testCase.want)
			}
		})
	}
}

// TestIsJavaScriptIdentifier pins the port of upstream's
// `/^[_$a-zA-Z][_$a-zA-Z0-9]*$/`, which is ASCII-only and does not exclude
// reserved words.
func TestIsJavaScriptIdentifier(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		name string
		want bool
	}{
		{name: "React", want: true},
		{name: "_private", want: true},
		{name: "$dollar", want: true},
		{name: "h2", want: true},
		{name: "class", want: true},
		{name: "", want: false},
		{name: "2h", want: false},
		{name: "Foo-Bar", want: false},
		{name: "Preact.h", want: false},
		{name: "\u00e9lan", want: false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if got := isJavaScriptIdentifier(testCase.name); got != testCase.want {
				t.Fatalf("isJavaScriptIdentifier(%q) = %v, want %v", testCase.name, got, testCase.want)
			}
		})
	}
}

// TestGetReactPragmaFromContextCommentAnnotations covers annotation ordering
// and settings isolation when contexts reuse a SourceFile.
func TestGetReactPragmaFromContextCommentAnnotations(t *testing.T) {
	t.Parallel()

	settingsPragma := func(pragma string) map[string]interface{} {
		return map[string]interface{}{
			"react": map[string]interface{}{"pragma": pragma},
		}
	}
	for _, testCase := range []struct {
		name              string
		source            string
		settings          map[string]interface{}
		want              string
		wantOtherSettings string
	}{
		{
			name:              "no annotation",
			source:            "value;",
			settings:          settingsPragma("Baz"),
			want:              "Baz",
			wantOtherSettings: "Other",
		},
		{
			name:              "marker without matching comment",
			source:            "const value = '@jsx Foo'; /* @jsxFrag Bar */",
			settings:          settingsPragma("Baz"),
			want:              "Baz",
			wantOtherSettings: "Other",
		},
		{
			name:   "hashbang annotation",
			source: "#!/usr/bin/env node @jsx Foo\nvalue;",
			want:   "Foo",
		},
		{
			name:   "dotted hashbang annotation",
			source: "#!/usr/bin/env node @jsx this.h\nvalue;",
			want:   "this",
		},
		{
			name:     "hashbang wins over comments and settings",
			source:   "#!/usr/bin/env node @jsx Foo\n/* @jsx Bar */\nvalue;",
			settings: settingsPragma("Baz"),
			want:     "Foo",
		},
		{
			name:     "invalid hashbang annotation still wins",
			source:   "#!/usr/bin/env node @jsx Foo-Bar\n/* @jsx Bar */\nvalue;",
			settings: settingsPragma("Baz"),
			want:     DefaultReactPragma,
		},
		{
			name:     "invalid first comment annotation still wins",
			source:   "/* @jsx Foo-Bar */\n/* @jsx Bar */\nvalue;",
			settings: settingsPragma("Baz"),
			want:     DefaultReactPragma,
		},
		{
			name:   "non-matching hashbang falls through to comment",
			source: "#!/usr/bin/env node @jsxFrag Foo.Fragment\n/* @jsx Bar */\nvalue;",
			want:   "Bar",
		},
		{
			name:   "unterminated block annotation",
			source: "/* @jsx Foo",
			want:   "Foo",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/pragma.tsx",
				PathKey:  "/pragma.tsx",
			}, testCase.source, core.ScriptKindTSX)
			ctx := rule.RuleContext{
				SourceFile: sourceFile,
				Comments:   ruleruntime.NewCommentStore(sourceFile),
				Settings:   testCase.settings,
			}
			if got := GetReactPragmaFromContext(ctx); got != testCase.want {
				t.Fatalf("GetReactPragmaFromContext() = %q, want %q", got, testCase.want)
			}
			otherContext := rule.RuleContext{
				SourceFile: sourceFile,
				Comments:   ruleruntime.NewCommentStore(sourceFile),
				Settings:   settingsPragma("Other"),
			}
			want := testCase.wantOtherSettings
			if want == "" {
				want = testCase.want
			}
			if got := GetReactPragmaFromContext(otherContext); got != want {
				t.Fatalf("GetReactPragmaFromContext() with other settings = %q, want %q", got, want)
			}
		})
	}
}

func TestMethodNoopAtReactVersion(t *testing.T) {
	t.Parallel()

	noop := MethodNoopAtReactVersion(16, 3, 0)
	reactSettings := func(values map[string]interface{}) map[string]interface{} {
		return map[string]interface{}{"react": values}
	}

	for _, testCase := range []struct {
		name     string
		settings map[string]interface{}
		want     bool
	}{
		{name: "nil settings stays active", settings: nil, want: false},
		{name: "non-map react setting stays active", settings: map[string]interface{}{"react": true}, want: false},
		{name: "empty react settings stays active", settings: reactSettings(map[string]interface{}{}), want: false},
		{name: "string version below cutoff stays active", settings: reactSettings(map[string]interface{}{"version": "16.2.0"}), want: false},
		{name: "string version at cutoff is noop", settings: reactSettings(map[string]interface{}{"version": "16.3.0"}), want: true},
		{name: "sentinel version stays active", settings: reactSettings(map[string]interface{}{"version": "999.999.999"}), want: false},
		{name: "numeric integer version above cutoff is noop", settings: reactSettings(map[string]interface{}{"version": 17}), want: true},
		{name: "numeric float version at cutoff is noop", settings: reactSettings(map[string]interface{}{"version": 16.3}), want: true},
		{name: "numeric float version below cutoff stays active", settings: reactSettings(map[string]interface{}{"version": 16.2}), want: false},
		{name: "json.Number version above cutoff is noop", settings: reactSettings(map[string]interface{}{"version": json.Number("18.2")}), want: true},
		{name: "defaultVersion above cutoff is noop", settings: reactSettings(map[string]interface{}{"defaultVersion": "18.2.0"}), want: true},
		{name: "defaultVersion below cutoff stays active", settings: reactSettings(map[string]interface{}{"defaultVersion": "16.2.0"}), want: false},
		{name: "detect with defaultVersion above cutoff is noop", settings: reactSettings(map[string]interface{}{"version": "detect", "defaultVersion": "18.2.0"}), want: true},
		{name: "detect without defaultVersion stays active", settings: reactSettings(map[string]interface{}{"version": "detect"}), want: false},
		{name: "boolean true version stays active", settings: reactSettings(map[string]interface{}{"version": true}), want: false},
		{name: "boolean false version stays active", settings: reactSettings(map[string]interface{}{"version": false}), want: false},
		{name: "invalid version without defaultVersion stays active", settings: reactSettings(map[string]interface{}{"version": "invalid"}), want: false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			if got := noop(testCase.settings); got != testCase.want {
				t.Fatalf("MethodNoopAtReactVersion(16, 3, 0)(%#v) = %v, want %v", testCase.settings, got, testCase.want)
			}
		})
	}
}
