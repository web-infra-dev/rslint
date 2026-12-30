package scopeanalysis

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	tsParser "github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
)

func cacheContext() rule.RuleContext {
	return rule.RuleContext{SourceFile: tsParser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/scope.tsx", PathKey: "/scope.tsx",
	}, `const x = 1; function f(a = x) { let x = a; return x; } f(x); missing;`, core.ScriptKindTSX)}.WithFileCache(rule.NewFileCache())
}

func TestGetKeysAndIsolation(t *testing.T) {
	ctx := cacheContext()
	options := []scope.Options{
		{},
		{CollectReferences: true},
		{CollectReferences: true, ReferenceNames: map[string]struct{}{}},
		{CollectReferences: true, ReferenceNames: map[string]struct{}{"x": {}}},
		{CollectReferences: true, ReferenceNames: map[string]struct{}{"x": {}, "missing": {}}},
	}
	for _, reverse := range []bool{false, true} {
		ctx := ctx.WithFileCache(rule.NewFileCache())
		managers := make([]*scope.Manager, len(options))
		for step := range options {
			i := step
			if reverse {
				i = len(options) - step - 1
			}
			managers[i] = Get(ctx, options[i])
			want := scope.Build(ctx.SourceFile, options[i])
			if !reflect.DeepEqual(managers[i], want) {
				t.Fatalf("options %d differ from uncached build", i)
			}
			for _, reference := range managers[i].References {
				managers[i].Acquire(reference.Identifier)
				want.Acquire(reference.Identifier)
			}
			if !reflect.DeepEqual(managers[i], want) {
				t.Fatalf("options %d differ after Acquire", i)
			}
		}
		for i, manager := range managers {
			if manager != Get(ctx, options[i]) {
				t.Fatalf("options %d not reused", i)
			}
			for j := range i {
				if manager == managers[j] {
					t.Fatalf("options %d and %d incorrectly shared", i, j)
				}
			}
			if manager == Get(ctx.WithFileCache(rule.NewFileCache()), options[i]) {
				t.Fatal("different file passes shared a manager")
			}
		}
	}
	uncached := rule.RuleContext{SourceFile: ctx.SourceFile}
	first := Get(uncached, scope.Options{})
	second := Get(uncached, scope.Options{})
	if first == second {
		t.Fatal("uncached context shared a manager")
	}
}

func TestGetNameSetContent(t *testing.T) {
	ctx := cacheContext()
	names := map[string]struct{}{"x": {}, "missing": {}}
	first := Get(ctx, scope.Options{CollectReferences: true, ReferenceNames: names})
	second := Get(ctx, scope.Options{CollectReferences: true, ReferenceNames: map[string]struct{}{"missing": {}, "x": {}}})
	if first != second {
		t.Fatal("equivalent name sets did not share")
	}
	delete(names, "missing")
	if first == Get(ctx, scope.Options{CollectReferences: true, ReferenceNames: names}) {
		t.Fatal("mutated name set reused stale manager")
	}
	if Get(ctx, scope.Options{}) != Get(ctx, scope.Options{ReferenceNames: names}) {
		t.Fatal("ignored names changed declaration-only cache")
	}
	for _, pair := range [][2][]string{{{"x\x00y"}, {"x", "y"}}, {{""}, {}}, {{"a", "bc"}, {"ab", "c"}}} {
		var values [2]*scope.Manager
		for i, set := range pair {
			names := make(map[string]struct{}, len(set))
			for _, name := range set {
				names[name] = struct{}{}
			}
			values[i] = Get(ctx, scope.Options{CollectReferences: true, ReferenceNames: names})
		}
		if values[0] == values[1] {
			t.Fatal("different name sets collided")
		}
	}
}

func TestDeclarationsReusesAnyExistingTree(t *testing.T) {
	ctx := cacheContext()
	filtered := Get(ctx, scope.Options{
		CollectReferences: true,
		ReferenceNames:    map[string]struct{}{"x": {}},
	})
	if got := Declarations(ctx); got != filtered {
		t.Fatal("declaration query did not reuse the existing scope tree")
	}

	ctx = ctx.WithFileCache(rule.NewFileCache())
	declarations := Declarations(ctx)
	if got := Get(ctx, scope.Options{}); got != declarations {
		t.Fatal("declaration query did not publish its scope tree")
	}
}

func TestReferencesReusesOnlyCompleteReferences(t *testing.T) {
	ctx := cacheContext()
	complete := Get(ctx, scope.Options{CollectReferences: true})
	if got := References(ctx, map[string]struct{}{"x": {}}); got != complete {
		t.Fatal("filtered query did not reuse complete references")
	}

	ctx = ctx.WithFileCache(rule.NewFileCache())
	first := References(ctx, map[string]struct{}{"x": {}})
	second := References(ctx, map[string]struct{}{"missing": {}})
	if first == second {
		t.Fatal("incompatible filtered queries shared a manager")
	}
}

func TestDeclarationsReusesCompleteReferences(t *testing.T) {
	ctx := cacheContext()
	complete := Get(ctx, scope.Options{CollectReferences: true})
	if got := Declarations(ctx); got != complete {
		t.Fatal("declaration query did not reuse complete references")
	}
	if len(complete.References) == 0 {
		t.Fatal("complete reference manager lost its references")
	}

	jsdocCtx := cacheContext()
	withJSDoc := Get(jsdocCtx, scope.Options{CollectReferences: true, IncludeJSDoc: true})
	withoutJSDoc := Get(jsdocCtx, scope.Options{CollectReferences: true})
	if withJSDoc == withoutJSDoc {
		t.Fatal("IncludeJSDoc manager collided with default ESTree manager")
	}
	if got := Declarations(jsdocCtx); got != withoutJSDoc {
		t.Fatal("Declarations reused IncludeJSDoc manager instead of default manager")
	}
	if got := References(jsdocCtx, map[string]struct{}{"x": {}}); got != withoutJSDoc {
		t.Fatal("References reused IncludeJSDoc manager instead of default manager")
	}
}

func TestJSDocBindingIndex(t *testing.T) {
	makeCtx := func(fileName, code string, kind core.ScriptKind) rule.RuleContext {
		return rule.RuleContext{
			SourceFile: tsParser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: tspath.RootedFilePath(fileName),
				PathKey:  tspath.PathKey(fileName),
			}, code, kind),
		}.WithFileCache(rule.NewFileCache())
	}

	t.Run("non-JS and JSDoc-free fast paths", func(t *testing.T) {
		tsCtx := makeCtx("/a.ts", "import {Foo} from 'm';\n/** @type {Foo} */\nexport const x = 1;", core.ScriptKindTS)
		tsMgr := Get(tsCtx, scope.Options{CollectReferences: true})
		tsIdx := NewJSDocImportIndex(tsCtx, tsMgr)
		if tsIdx.Has(tsMgr.Global.Declarations("Foo")[0].ID) {
			t.Fatal("expected TS file to return false")
		}
		if len(stateFor(tsCtx).managers) != 1 {
			t.Fatal("expected TS file fast path to skip IncludeJSDoc build")
		}

		plainCtx := makeCtx("/a.js", "import {Foo} from 'm';\nexport const x = 1;", core.ScriptKindJS)
		plainMgr := Get(plainCtx, scope.Options{CollectReferences: true})
		plainIdx := NewJSDocImportIndex(plainCtx, plainMgr)
		if plainIdx.Has(plainMgr.Global.Declarations("Foo")[0].ID) {
			t.Fatal("expected JSDoc-free JS file to return false")
		}
		if len(stateFor(plainCtx).managers) != 1 {
			t.Fatal("expected JSDoc-free JS file fast path to skip IncludeJSDoc build")
		}
	})

	t.Run("merged typedef before import differentiates type, value, and namespace refs", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			code string
			want bool
		}{
			{
				name: "type-only satisfied by local typedef",
				code: "/** @typedef {string} Foo */\nimport {Foo} from 'm';\n/** @type {Foo} */\nexport const x = 1;",
				want: false,
			},
			{
				name: "typeof requires import",
				code: "/** @typedef {string} Foo */\nimport {Foo} from 'm';\n/** @type {typeof Foo} */\nexport const x = 1;",
				want: true,
			},
			{
				name: "namespace root requires import",
				code: "/** @typedef {string} Foo */\nimport {Foo} from 'm';\n/** @type {Foo.Item} */\nexport const x = 1;",
				want: true,
			},
			{
				name: "doc link requires import",
				code: "/** @typedef {string} Foo */\nimport {Foo} from 'm';\n/** See {@link Foo} */\nexport const x = 1;",
				want: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := makeCtx("/merged.js", tc.code, core.ScriptKindJS)
				mgr := Get(ctx, scope.Options{CollectReferences: true})
				idx := NewJSDocImportIndex(ctx, mgr)
				got := idx.Has(mgr.Global.Declarations("Foo")[0].ID)
				if got != tc.want {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
			})
		}
	})

	t.Run("explicit local variable candidates respect value and namespace spaces", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			code string
			want bool
		}{
			{
				name: "typeof variable",
				code: "export const alias = 1;\n/** @type {typeof alias} */\nlet x;",
				want: true,
			},
			{
				name: "type-only with local typedef does not require const",
				code: "/** @typedef {string} alias */\nexport const alias = 1;\n/** @type {alias} */\nlet x;",
				want: false,
			},
			{
				name: "namespace root requires const when no dotted typedef namespace exists",
				code: "/** @typedef {string} alias */\nexport const alias = {};\n/** @type {alias.Item} */\nlet x;",
				want: true,
			},
			{
				name: "dotted typedef namespace satisfies namespace root",
				code: "/** @typedef {number} alias.Item */\nexport const alias = {};\n/** @type {alias.Item} */\nlet x;",
				want: false,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := makeCtx("/var.js", tc.code, core.ScriptKindJS)
				mgr := Get(ctx, scope.Options{CollectReferences: true})
				aliasID := mgr.Global.Declarations("alias")[0].ID
				idx := NewJSDocBindingIndex(ctx)
				idx.Add(aliasID)
				if got := idx.Has(aliasID); got != tc.want {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
			})
		}
	})

	t.Run("detects comment-only JSDoc refs and nested dotted typedefs", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			code string
			want bool
		}{
			{
				name: "bare @see",
				code: "import {Model} from 'm';\n/** @see Model */\nexport const version = 1;\nexport {Model};",
				want: true,
			},
			{
				name: "inline {@link}",
				code: "import {Model} from 'm';\n/** See {@link Model} */\nexport const version = 1;\nexport {Model};",
				want: true,
			},
			{
				name: "nested dotted @typedef A.B.C",
				code: "import {Model} from 'm';\n/** @typedef {Model} A.B.C */\nexport {Model};",
				want: true,
			},
			{
				name: "attached @extends type argument",
				code: "import {Base, Model} from 'm';\n/** @extends {Base<Model>} */\nexport class Sub extends Base {}\nexport {Model};",
				want: true,
			},
			{
				name: "unattached @extends on parenthesized base",
				code: "import {Base, Model} from 'm';\n/** @extends {Base<Model>} */\nexport class Sub extends (Base) {}\nexport {Model};",
				want: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := makeCtx("/refs.js", tc.code, core.ScriptKindJS)
				mgr := Get(ctx, scope.Options{CollectReferences: true})
				modelID := mgr.Global.Declarations("Model")[0].ID
				idx := NewJSDocImportIndex(ctx, mgr)
				if got := idx.Has(modelID); got != tc.want {
					t.Fatalf("Has = %v, want %v", got, tc.want)
				}
			})
		}
	})
}

func TestProductionCodeUsesScopeAnalysisFacade(t *testing.T) {
	root := moduleRoot(t)
	var violations []string
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "internal/utils/scopeanalysis/") {
			return nil
		}

		contents, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for index, line := range strings.Split(string(contents), "\n") {
			if strings.Contains(line, "scope.Build(") {
				violations = append(violations, rel+":"+strconv.Itoa(index+1))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 0 {
		t.Fatalf("production code must construct scope managers through scopeanalysis, not scope.Build:\n  %s", strings.Join(violations, "\n  "))
	}
}

func TestCachedCompleteReferencesNonMaterializing(t *testing.T) {
	ctx := cacheContext()
	if got := CachedCompleteReferences(ctx); got != nil {
		t.Fatalf("CachedCompleteReferences before any build = %v, want nil", got)
	}
	// Declarations and filtered reference requests must not satisfy CachedCompleteReferences.
	_ = Declarations(ctx)
	if got := CachedCompleteReferences(ctx); got != nil {
		t.Fatalf("CachedCompleteReferences after Declarations = %v, want nil", got)
	}
	_ = References(ctx, map[string]struct{}{"x": {}})
	if got := CachedCompleteReferences(ctx); got != nil {
		t.Fatalf("CachedCompleteReferences after filtered References = %v, want nil", got)
	}
	// Complete reference build makes it immediately visible.
	complete := References(ctx, nil)
	if got := CachedCompleteReferences(ctx); got != complete {
		t.Fatalf("CachedCompleteReferences after complete References = %p, want %p", got, complete)
	}
	// Provider.Context() preserves file cache sharing without materializing.
	freshCtx := cacheContext()
	provider := For(freshCtx)
	if CachedCompleteReferences(provider.Context()) != nil {
		t.Fatal("Provider.Context() must not materialize completeReferences")
	}
	if (Provider{}).Context().SourceFile != nil {
		t.Fatal("zero Provider.Context() must have nil SourceFile")
	}
}

func TestBlockFunctionsNilSourceFileReturnsEmpty(t *testing.T) {
	for _, cached := range []bool{false, true} {
		ctx := rule.RuleContext{
			LanguageOptions: rule.LanguageOptions{SourceType: "script"},
		}
		if cached {
			ctx = ctx.WithFileCache(rule.NewFileCache())
		}
		copies := BlockFunctions(ctx)
		if copies.Has(nil, "f") {
			t.Fatalf("cached=%v: expected empty BlockFunctionCopies for nil SourceFile", cached)
		}
	}
}

func BenchmarkGet(b *testing.B) {
	ctx := rule.RuleContext{SourceFile: tsParser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/scope.ts", PathKey: "/scope.ts",
	}, strings.Repeat(`{ let x = value; function f(a = x) { let y = a; return y; } f(x); }`, 100), core.ScriptKindTS)}
	for _, shared := range []bool{false, true} {
		name := "uncached"
		if shared {
			name = "shared"
		}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				pass := ctx
				if shared {
					pass = ctx.WithFileCache(rule.NewFileCache())
				}
				for range 5 {
					Get(pass, scope.Options{CollectReferences: true})
				}
			}
		})
	}
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not find go.mod")
		}
		dir = parent
	}
}
