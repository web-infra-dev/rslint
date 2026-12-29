package ruleruntime

import (
	"reflect"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
)

func parseCommentStoreSource(t *testing.T, source string) *ast.SourceFile {
	t.Helper()
	return parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, source, core.ScriptKindTS)
}

func TestCommentStoreCollectsOnceInSourceOrder(t *testing.T) {
	source := "const fake = '/* not a comment */';\n" +
		"const other = '// still not a comment'; // first\n" +
		"/* second */ const value = 1;\n"
	raw := newCommentStore(parseCommentStoreSource(t, source))
	store := rule.WrapCommentStore(raw)
	if raw.scanned {
		t.Fatal("new comment store was already scanned")
	}

	comments := store.All()
	if !raw.scanned {
		t.Fatal("comment store did not record its scan")
	}
	var texts []string
	for _, comment := range comments {
		texts = append(texts, source[comment.Pos():comment.End()])
	}
	if want := []string{"// first", "/* second */"}; !reflect.DeepEqual(texts, want) {
		t.Fatalf("comments = %#v, want %#v", texts, want)
	}

	again := store.All()
	if len(again) != len(comments) || (len(again) > 0 && again[0] != comments[0]) {
		t.Fatal("second All call did not reuse the cached comment list")
	}
}

func TestCommentStoreWithoutCommentsFastPath(t *testing.T) {
	raw := newCommentStore(parseCommentStoreSource(t, "const quotient = 8 / 2;\nconst value = 'plain';\n"))
	store := rule.WrapCommentStore(raw)
	if comments := store.All(); len(comments) != 0 {
		t.Fatalf("comments = %#v, want none", comments)
	}
	if !raw.scanned {
		t.Fatal("fast path for a file without comments did not cache its result")
	}
}

func TestDisableManagerDefersOrdinaryComments(t *testing.T) {
	source := "// an ordinary comment\nalert('hello')\n"
	sourceFile := parseCommentStoreSource(t, source)
	raw := newCommentStore(sourceFile)
	store := rule.WrapCommentStore(raw)
	manager := NewDisableManager(sourceFile, store)
	if raw.scanned {
		t.Fatal("constructing DisableManager scanned comments")
	}

	if manager.IsRuleDisabled("no-alert", strings.Index(source, "alert")) {
		t.Fatal("ordinary comment disabled a rule")
	}
	if raw.scanned {
		t.Fatal("ordinary comment caused the comment store to scan")
	}
}

func TestDisableManagerLazilyParsesDirective(t *testing.T) {
	source := "// eslint-disable-next-line no-alert\nalert('hello')\n"
	sourceFile := parseCommentStoreSource(t, source)
	raw := newCommentStore(sourceFile)
	store := rule.WrapCommentStore(raw)
	manager := NewDisableManager(sourceFile, store)
	if raw.scanned {
		t.Fatal("constructing DisableManager scanned comments")
	}

	if !manager.IsRuleDisabled("no-alert", strings.LastIndex(source, "alert")) {
		t.Fatal("disable-next-line directive was not applied")
	}
	if !raw.scanned {
		t.Fatal("disable check did not lazily scan directive comments")
	}
}

func TestMayContainDisableDirective(t *testing.T) {
	tests := []struct {
		name string
		text string
		want bool
	}{
		{name: "rslint disable", text: "// rslint-disable no-alert", want: true},
		{name: "rslint enable", text: "/* rslint-enable */", want: true},
		{name: "eslint disable", text: "// eslint-disable-next-line no-alert", want: true},
		{name: "eslint enable", text: "/* eslint-enable no-alert */", want: true},
		{name: "unsupported prefix", text: "// lint-disable no-alert"},
		{name: "wrong case", text: "// ESLint-disable no-alert"},
		{name: "ordinary comment", text: "// lint rules are useful"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := mayContainDisableDirective(test.text); got != test.want {
				t.Fatalf("mayContainDisableDirective(%q) = %v, want %v", test.text, got, test.want)
			}
		})
	}
}

func TestNewFileRuntimeBundlesStoresAndPreservesLazyBehavior(t *testing.T) {
	source := "/* global myGlobal:writable */\n/* exported myExport */\n// eslint-disable-next-line no-alert\nalert(myGlobal);\n"
	sf := parseCommentStoreSource(t, source)
	opts := &core.CompilerOptions{}
	env := &rule.RuleEnvironment{
		Globals: map[string]rule.GlobalAccess{"cfgGlobal": rule.GlobalAccessReadonly},
	}
	var optionCache rule.OptionCache

	rt, _, globals, exported := NewFileRuntime(sf, nil, opts, nil, "/repo", env, &optionCache)
	if rt.comments.scanned {
		t.Fatal("NewFileRuntime eagerly scanned comments")
	}
	if got := globals.Access("myGlobal"); got != rule.GlobalAccessWritable {
		t.Fatalf("globals.Access(myGlobal) = %v, want writable", got)
	}
	if got := globals.Access("cfgGlobal"); got != rule.GlobalAccessReadonly {
		t.Fatalf("globals.Access(cfgGlobal) = %v, want readonly", got)
	}
	if !exported.Has("myExport") {
		t.Fatal("exported.Has(myExport) = false, want true")
	}
	if !rt.DisableManager().IsRuleDisabled("no-alert", strings.LastIndex(source, "alert")) {
		t.Fatal("DisableManager did not apply eslint-disable-next-line")
	}
	if rt.BOM().Value() {
		t.Fatal("BOM().Value() = true with nil fs, want false")
	}
	if rt.FileCache().Options != &optionCache {
		t.Fatal("FileCache did not retain OptionCache pointer")
	}

	// Verify bundled allocation count (1 FileRuntime heap object; language defaults
	// use static/stack state).
	plainSF := parseCommentStoreSource(t, "const x = 1;\n")
	allocs := testing.AllocsPerRun(50, func() {
		bundled, _, _, _ := NewFileRuntime(plainSF, nil, opts, nil, "/repo", env, &optionCache)
		if bundled.Comments() == nil || bundled.Refs() == nil {
			t.Fatal("missing bundled handles")
		}
	})
	if allocs > 1 {
		t.Fatalf("NewFileRuntime allocated %v times per file, want <= 1", allocs)
	}
}
