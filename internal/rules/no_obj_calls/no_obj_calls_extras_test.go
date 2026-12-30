package no_obj_calls

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
)

func TestSourceMayUseDeclaredNonCallableGlobal(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		code    string
		globals map[string]rule.GlobalAccess
		want    bool
	}{
		{name: "ordinary method call", code: `service.method()`, want: false},
		{name: "global identifier", code: `JSON.parse("{}")`, want: true},
		{name: "disabled global identifier", code: `JSON.parse("{}")`, globals: map[string]rule.GlobalAccess{"JSON": rule.GlobalAccessOff}},
		{name: "undeclared global object", code: `window["Ma" + "th"]()`},
		{name: "declared global object", code: `window["Ma" + "th"]()`, globals: map[string]rule.GlobalAccess{"window": rule.GlobalAccessReadonly}, want: true},
		{name: "escaped global identifier", code: `M\u0061th()`, want: true},
		{name: "computed global object access", code: `globalThis["Math"]()`, want: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/source.ts",
				PathKey:  "/source.ts",
			}, testCase.code, core.ScriptKindTS)
			ctx := rule.RuleContext{
				SourceFile: sourceFile,
				Globals:    rule.NewGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, testCase.globals, nil, nil),
			}
			if got := sourceMayUseDeclaredNonCallableGlobal(ctx); got != testCase.want {
				t.Fatalf("sourceMayUseDeclaredNonCallableGlobal(%q) = %v, want %v", testCase.code, got, testCase.want)
			}
		})
	}
}

type countingInlineGlobalsLoader struct {
	calls     int
	overrides map[string]rule.GlobalAccess
}

func (l *countingInlineGlobalsLoader) LoadInlineGlobals() (map[string]rule.GlobalAccess, []rule.InlineGlobal) {
	l.calls++
	return l.overrides, nil
}

func TestNoObjCallsSkipsLazyInlineGlobals(t *testing.T) {
	plain := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/plain.ts",
		PathKey:  "/plain.ts",
	}, "/* header */\nservice.method();\n", core.ScriptKindTS)
	loader := &countingInlineGlobalsLoader{}
	listeners := NoObjCallsRule.Run(rule.RuleContext{
		SourceFile: plain,
		Globals:    rule.NewLazyGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, nil, loader),
	}, nil)
	if listeners != nil {
		t.Fatalf("expected nil listeners on non-matching file, got %d", len(listeners))
	}
	if loader.calls != 0 {
		t.Fatalf("LoadInlineGlobals called %d times, want 0", loader.calls)
	}

	withMath := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/math.ts",
		PathKey:  "/math.ts",
	}, "/* global Math: off */\nMath();\n", core.ScriptKindTS)
	offLoader := &countingInlineGlobalsLoader{
		overrides: map[string]rule.GlobalAccess{"Math": rule.GlobalAccessOff},
	}
	offListeners := NoObjCallsRule.Run(rule.RuleContext{
		SourceFile: withMath,
		Globals:    rule.NewLazyGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, nil, offLoader),
	}, nil)
	if offListeners != nil {
		t.Fatalf("expected nil listeners when inline global disables Math, got %d", len(offListeners))
	}
	if offLoader.calls != 1 {
		t.Fatalf("LoadInlineGlobals called %d times for Math file, want 1", offLoader.calls)
	}

	// Dense files with 4,096 distinct numbers or identifiers must not false-positive
	// through the lexical pre-index and trigger whole-file reference tracking.
	for _, tc := range []struct {
		name   string
		format string
	}{
		{name: "4096 distinct numbers", format: "emit(%d);\n"},
		{name: "4096 distinct identifiers", format: "fn%d();\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sb strings.Builder
			for i := range 4096 {
				fmt.Fprintf(&sb, tc.format, i)
			}
			dense := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/dense.ts",
				PathKey:  "/dense.ts",
			}, sb.String(), core.ScriptKindTS)
			denseLoader := &countingInlineGlobalsLoader{}
			denseListeners := NoObjCallsRule.Run((rule.RuleContext{
				SourceFile: dense,
				Globals:    rule.NewLazyGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, nil, denseLoader),
			}).WithFileCache(rule.NewFileCache()), nil)
			if denseListeners != nil {
				t.Fatalf("expected nil listeners on %s file, got %d", tc.name, len(denseListeners))
			}
			if denseLoader.calls != 0 {
				t.Fatalf("LoadInlineGlobals called %d times on %s file, want 0", denseLoader.calls, tc.name)
			}
		})
	}
}
