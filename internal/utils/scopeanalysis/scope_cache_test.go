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
	// Declarations plus one filtered reference request (2 narrow builds) must
	// not materialize completeReferences.
	_ = Declarations(ctx)
	if got := CachedCompleteReferences(ctx); got != nil {
		t.Fatalf("CachedCompleteReferences after Declarations = %v, want nil", got)
	}
	_ = References(ctx, map[string]struct{}{"x": {}})
	if got := CachedCompleteReferences(ctx); got != nil {
		t.Fatalf("CachedCompleteReferences after Declarations + filtered References = %v, want nil", got)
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

func TestReferencesAdaptivePromotion(t *testing.T) {
	t.Run("single-rule laziness avoids over-building", func(t *testing.T) {
		declCtx := cacheContext()
		d1 := Declarations(declCtx)
		d2 := Declarations(declCtx)
		if d1 != d2 {
			t.Fatal("repeated Declarations did not reuse cached graph")
		}
		if got := len(stateFor(declCtx).managers); got != 1 {
			t.Fatalf("Declarations built %d graphs, want 1", got)
		}
		if CachedCompleteReferences(declCtx) != nil {
			t.Fatal("Declarations alone must not promote to completeReferences")
		}

		refCtx := cacheContext()
		r1 := References(refCtx, map[string]struct{}{"x": {}})
		r2 := References(refCtx, map[string]struct{}{"x": {}})
		if r1 != r2 {
			t.Fatal("repeated identical filtered References did not reuse cached graph")
		}
		if Declarations(refCtx) != r1 {
			t.Fatal("Declarations did not reuse filtered References graph")
		}
		if got := len(stateFor(refCtx).managers); got != 1 {
			t.Fatalf("identical filtered References built %d graphs, want 1", got)
		}
		if CachedCompleteReferences(refCtx) != nil {
			t.Fatal("single filtered References must not promote to completeReferences")
		}
		wantFiltered := scope.Build(refCtx.SourceFile, scope.Options{
			CollectReferences: true,
			ReferenceNames:    map[string]struct{}{"x": {}},
		})
		if !reflect.DeepEqual(r1, wantFiltered) {
			t.Fatal("single filtered References differs from uncached filtered build")
		}
	})

	t.Run("two filtered rules stay narrow without building full graph", func(t *testing.T) {
		var source strings.Builder
		source.WriteString("function f() { return arguments; }\nconst g = window;\n")
		for i := range 50 {
			name := "unrelated" + strconv.Itoa(i)
			source.WriteString("const " + name + " = 1; " + name + ";\n")
		}
		ctx := rule.RuleContext{SourceFile: tsParser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/two_rules.ts", PathKey: "/two_rules.ts",
		}, source.String(), core.ScriptKindTS)}.WithFileCache(rule.NewFileCache())

		argumentsSet := map[string]struct{}{"arguments": {}}
		globalSet := map[string]struct{}{"window": {}, "self": {}, "global": {}}

		first := References(ctx, argumentsSet)
		if got := len(first.References); got != 1 || first.References[0].Identifier.Text() != "arguments" {
			t.Fatalf("first filtered build collected %d refs, want 1 (arguments)", got)
		}
		if CachedCompleteReferences(ctx) != nil {
			t.Fatal("CachedCompleteReferences should be nil after 1st filtered References")
		}

		// Second distinct filtered miss (e.g. a 2-rule config) must stay narrow
		// instead of collecting all unrelated references in the file.
		second := References(ctx, globalSet)
		if second == first {
			t.Fatal("distinct filtered References reused incompatible filtered graph")
		}
		if got := len(second.References); got != 1 || second.References[0].Identifier.Text() != "window" {
			t.Fatalf("second filtered build collected %d refs, want 1 (window only)", got)
		}
		if CachedCompleteReferences(ctx) != nil {
			t.Fatal("CachedCompleteReferences must stay nil after 2 distinct filtered misses")
		}
		if got := len(stateFor(ctx).managers); got != 2 {
			t.Fatalf("after 2 filtered misses built %d graphs, want 2", got)
		}

		// Repeating either already-cached name set hits exact cache without promoting.
		if got := References(ctx, argumentsSet); got != first {
			t.Fatal("repeated first filtered References did not hit exact cache")
		}
		if got := References(ctx, globalSet); got != second {
			t.Fatal("repeated second filtered References did not hit exact cache")
		}
		if CachedCompleteReferences(ctx) != nil {
			t.Fatal("exact cache hits must not promote to completeReferences")
		}

		// Third distinct miss promotes directly to completeReferences.
		promoted := References(ctx, map[string]struct{}{"unrelated0": {}})
		if promoted == first || promoted == second {
			t.Fatal("third distinct miss did not build a promoted complete graph")
		}
		if got := CachedCompleteReferences(ctx); got != promoted {
			t.Fatalf("CachedCompleteReferences after 3rd miss = %p, want %p", got, promoted)
		}
		if got := len(stateFor(ctx).managers); got != 3 {
			t.Fatalf("after promotion built %d graphs, want 3", got)
		}
		wantComplete := scope.Build(ctx.SourceFile, scope.Options{CollectReferences: true})
		if !reflect.DeepEqual(promoted, wantComplete) {
			t.Fatal("promoted graph differs from complete scope.Build")
		}
		if len(promoted.References) != 52 {
			t.Fatalf("promoted graph collected %d refs, want 52", len(promoted.References))
		}

		// Fourth distinct query hits the promoted graph with 0 additional builds.
		if got := References(ctx, map[string]struct{}{"unrelated1": {}}); got != promoted {
			t.Fatal("fourth distinct References did not reuse promoted graph")
		}
		if got := len(stateFor(ctx).managers); got != 3 {
			t.Fatalf("total graphs built after 4th query = %d, want 3", got)
		}
	})

	t.Run("promotes on third distinct miss after Declarations", func(t *testing.T) {
		ctx := cacheContext()
		decl := Declarations(ctx)
		if got := len(stateFor(ctx).managers); got != 1 {
			t.Fatalf("after Declarations built %d graphs, want 1", got)
		}
		if CachedCompleteReferences(ctx) != nil {
			t.Fatal("CachedCompleteReferences should be nil after Declarations only")
		}

		// Second distinct build (first filtered References after Declarations) stays narrow.
		filtered := References(ctx, map[string]struct{}{"x": {}})
		if filtered == decl {
			t.Fatal("References after Declarations reused declaration-only graph")
		}
		if CachedCompleteReferences(ctx) != nil {
			t.Fatal("CachedCompleteReferences should remain nil after 2 narrow builds")
		}
		if got := len(stateFor(ctx).managers); got != 2 {
			t.Fatalf("after Declarations + filtered References built %d graphs, want 2", got)
		}
		wantFiltered := scope.Build(ctx.SourceFile, scope.Options{
			CollectReferences: true,
			ReferenceNames:    map[string]struct{}{"x": {}},
		})
		if !reflect.DeepEqual(filtered, wantFiltered) {
			t.Fatal("second narrow build differs from filtered scope.Build")
		}

		// Third distinct miss promotes to completeReferences.
		promoted := References(ctx, map[string]struct{}{"missing": {}})
		if promoted == decl || promoted == filtered {
			t.Fatal("third distinct miss did not build a promoted complete graph")
		}
		if got := CachedCompleteReferences(ctx); got != promoted {
			t.Fatalf("CachedCompleteReferences after promotion = %p, want %p", got, promoted)
		}
		if got := len(stateFor(ctx).managers); got != 3 {
			t.Fatalf("after promotion built %d graphs, want 3", got)
		}

		wantComplete := scope.Build(ctx.SourceFile, scope.Options{CollectReferences: true})
		if !reflect.DeepEqual(promoted, wantComplete) {
			t.Fatal("promoted graph differs from complete scope.Build")
		}

		// All subsequent queries share the promoted complete graph with 0 additional builds.
		if got := References(ctx, map[string]struct{}{"f": {}}); got != promoted {
			t.Fatal("subsequent filtered References did not reuse promoted graph")
		}
		if got := References(ctx, map[string]struct{}{"x": {}}); got != promoted {
			t.Fatal("re-queried filtered References did not reuse promoted graph")
		}
		if got := References(ctx, nil); got != promoted {
			t.Fatal("complete References did not reuse promoted graph")
		}
		if got := Get(ctx, scope.Options{CollectReferences: true}); got != promoted {
			t.Fatal("complete Get did not reuse promoted graph")
		}
		if got := Declarations(ctx); got != promoted {
			t.Fatal("Declarations did not reuse promoted graph")
		}
		if got := len(stateFor(ctx).managers); got != 3 {
			t.Fatalf("total graphs built = %d, want 3", got)
		}
	})

	t.Run("explicit complete Get builds completeReferences immediately", func(t *testing.T) {
		ctx := cacheContext()
		complete := Get(ctx, scope.Options{CollectReferences: true})
		if got := CachedCompleteReferences(ctx); got != complete {
			t.Fatalf("CachedCompleteReferences after explicit complete Get = %p, want %p", got, complete)
		}
		if got := References(ctx, map[string]struct{}{"x": {}}); got != complete {
			t.Fatal("filtered References did not reuse explicit complete Get")
		}
		if got := Declarations(ctx); got != complete {
			t.Fatal("Declarations did not reuse explicit complete Get")
		}
		if got := len(stateFor(ctx).managers); got != 1 {
			t.Fatalf("total graphs built = %d, want 1", got)
		}
	})

	t.Run("IncludeJSDoc builds remain isolated from promotion", func(t *testing.T) {
		ctx := cacheContext()
		withJSDoc := Get(ctx, scope.Options{CollectReferences: true, IncludeJSDoc: true})
		jsdocFilteredInitial := Get(ctx, scope.Options{
			CollectReferences: true,
			ReferenceNames:    map[string]struct{}{"x": {}},
			IncludeJSDoc:      true,
		})
		if withJSDoc == jsdocFilteredInitial {
			t.Fatal("distinct IncludeJSDoc builds collided")
		}
		if CachedCompleteReferences(ctx) != nil {
			t.Fatal("IncludeJSDoc builds must not populate CachedCompleteReferences")
		}

		// Two prior IncludeJSDoc builds must NOT count toward nonJSDocBuilds;
		// the 1st and 2nd non-JSDoc filtered requests must stay narrow.
		first := References(ctx, map[string]struct{}{"x": {}})
		if first == withJSDoc || first == jsdocFilteredInitial {
			t.Fatal("References reused IncludeJSDoc graph")
		}
		if CachedCompleteReferences(ctx) != nil {
			t.Fatal("IncludeJSDoc builds must not trigger promotion on 1st non-JSDoc References")
		}
		wantFirst := scope.Build(ctx.SourceFile, scope.Options{
			CollectReferences: true,
			ReferenceNames:    map[string]struct{}{"x": {}},
		})
		if !reflect.DeepEqual(first, wantFirst) {
			t.Fatal("first non-JSDoc References after IncludeJSDoc differs from filtered build")
		}

		second := References(ctx, map[string]struct{}{"missing": {}})
		if second == withJSDoc || second == jsdocFilteredInitial || second == first {
			t.Fatal("second non-JSDoc References reused incompatible graph")
		}
		if CachedCompleteReferences(ctx) != nil {
			t.Fatal("IncludeJSDoc builds must not trigger promotion on 2nd non-JSDoc References")
		}
		wantSecond := scope.Build(ctx.SourceFile, scope.Options{
			CollectReferences: true,
			ReferenceNames:    map[string]struct{}{"missing": {}},
		})
		if !reflect.DeepEqual(second, wantSecond) {
			t.Fatal("second non-JSDoc References after IncludeJSDoc differs from filtered build")
		}

		// Third distinct non-JSDoc miss promotes to non-JSDoc completeReferences.
		promoted := References(ctx, map[string]struct{}{"f": {}})
		if promoted == withJSDoc || promoted == first || promoted == second {
			t.Fatal("promoted graph must be a new non-JSDoc complete graph")
		}
		if got := CachedCompleteReferences(ctx); got != promoted {
			t.Fatalf("CachedCompleteReferences = %p, want %p", got, promoted)
		}

		// Subsequent IncludeJSDoc Get remains isolated and does not overwrite completeReferences.
		jsdocFiltered := Get(ctx, scope.Options{
			CollectReferences: true,
			ReferenceNames:    map[string]struct{}{"missing": {}},
			IncludeJSDoc:      true,
		})
		if jsdocFiltered == promoted || jsdocFiltered == first || jsdocFiltered == second {
			t.Fatal("filtered IncludeJSDoc Get collided with non-JSDoc graph")
		}
		if got := CachedCompleteReferences(ctx); got != promoted {
			t.Fatalf("CachedCompleteReferences changed after IncludeJSDoc Get: got %p, want %p", got, promoted)
		}
	})

	t.Run("uncached context behavior", func(t *testing.T) {
		sf := cacheContext().SourceFile
		uncached := rule.RuleContext{SourceFile: sf}
		got := References(uncached, map[string]struct{}{"x": {}})
		want := scope.Build(sf, scope.Options{
			CollectReferences: true,
			ReferenceNames:    map[string]struct{}{"x": {}},
		})
		if !reflect.DeepEqual(got, want) {
			t.Fatal("uncached filtered References did not stay filtered")
		}

		// An explicit Provider retains its own fileState even on an uncached RuleContext.
		provider := For(uncached)
		_ = provider.Declarations()
		second := provider.References(map[string]struct{}{"x": {}})
		if provider.state.completeReferences != nil {
			t.Fatal("Provider promoted prematurely on 2nd narrow build")
		}
		promoted := provider.References(map[string]struct{}{"missing": {}})
		if promoted == second {
			t.Fatal("Provider did not promote on 3rd distinct miss")
		}
		if provider.References(map[string]struct{}{"f": {}}) != promoted {
			t.Fatal("Provider did not reuse promoted graph on uncached RuleContext")
		}
	})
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
