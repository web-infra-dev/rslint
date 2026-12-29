package ruleruntime

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// newBoundRefStore parses source as fileName, binds it (populating symbols
// and per-file locals the way the linter guarantees before constructing a
// RefStore in production), and returns both the bound source file and its
// RefStore for direct inspection.
func newBoundRefStore(t *testing.T, fileName string, scriptKind core.ScriptKind, source string) (*ast.SourceFile, *rule.RefStore) {
	t.Helper()
	return newBoundRefStoreWithLanguageOptions(t, fileName, scriptKind, source, rule.LanguageOptions{})
}

func newBoundRefStoreWithLanguageOptions(t *testing.T, fileName string, scriptKind core.ScriptKind, source string, languageOptions rule.LanguageOptions) (*ast.SourceFile, *rule.RefStore) {
	t.Helper()
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: tspath.RootedFilePath(fileName),
		PathKey:  tspath.PathKey(fileName),
	}, source, scriptKind)
	binder.BindSourceFile(sourceFile)
	_, refsInit, _ := ResolveLanguageDefaults(fileName, languageOptions)
	return sourceFile, NewRefStore(sourceFile, &core.CompilerOptions{}, nil, refsInit)
}

// newCheckedRefStore builds a real Program (via the shared fixtures
// tsconfig, which includes the DOM lib) for source and returns its parsed
// source file, a type-aware RefStore, and a cleanup func the caller must
// defer. Unlike newBoundRefStore, this exercises the TypeChecker fallback:
// the source file is one among the fixtures project's files, so identifiers
// naming a lib/ambient global genuinely can't be resolved by the binder scope
// walk alone.
func newCheckedRefStore(t *testing.T, source string) (*ast.SourceFile, *rule.RefStore, func()) {
	t.Helper()
	return newCheckedRefStoreWithFile(t, "ref-store-tc-fallback.ts", source, "")
}

func newCheckedRefStoreWithFile(t *testing.T, fileName string, source string, tsconfig string) (*ast.SourceFile, *rule.RefStore, func()) {
	t.Helper()
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, fileName)
	overlay := map[string]string{filePath: source}
	tsconfigName := "tsconfig.json"
	if tsconfig != "" {
		tsconfigName = "tsconfig.ref-store-test.json"
		overlay[tspath.ResolvePath(rootDir.Dir, tsconfigName)] = tsconfig
	}
	fs := hostfs.NewOverlayVFS(rootDir.FS, overlay)

	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, tsconfigName, hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	if sourceFile == nil {
		t.Fatalf("GetSourceFile(%q) = nil", filePath)
	}
	tc, done := program.GetTypeChecker(t.Context())
	_, refsInit, _ := ResolveLanguageDefaults(sourceFile.FileName().AsString(), rule.LanguageOptions{})
	return sourceFile, NewRefStore(sourceFile, program.Options(), tc, refsInit), done
}

func newCheckedRefStoreFromFixture(t *testing.T, archive *txtarfs.Archive, prefix string, targetFile string) (*ast.SourceFile, *rule.RefStore, func()) {
	t.Helper()
	dir := tspath.NormalizePath(archive.Materialize(t, prefix))
	fs := bundled.WrapFS(osvfs.FS())

	program, err := hostfs.CreateProgram(true, fs, dir, "tsconfig.json", hostfs.CreateCompilerHost(dir, fs))
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	filePath := tspath.ResolvePath(dir, targetFile)
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	if sourceFile == nil {
		t.Fatalf("GetSourceFile(%q) = nil", filePath)
	}
	tc, done := program.GetTypeChecker(t.Context())
	_, refsInit, _ := ResolveLanguageDefaults(sourceFile.FileName().AsString(), rule.LanguageOptions{})
	return sourceFile, NewRefStore(sourceFile, program.Options(), tc, refsInit), done
}

// identifiers returns every Identifier node under root with the given text,
// in source order.
func identifiers(root *ast.Node, text string) []*ast.Node {
	var found []*ast.Node
	var visit func(n *ast.Node) bool
	visit = func(n *ast.Node) bool {
		if n.Kind == ast.KindIdentifier && n.Text() == text {
			found = append(found, n)
		}
		n.ForEachChild(visit)
		return false
	}
	root.ForEachChild(visit)
	return found
}

func TestRefStoreScriptFileGlobals(t *testing.T) {
	// A script file (no import/export) never puts its top-level locals in
	// scope during the resolver's walk — they're conceptually merged into
	// the global symbol table — so NewRefStore must hand the resolver this
	// file's locals as its Globals or the reference below never resolves.
	sourceFile, refs := newBoundRefStore(t, "/script.ts", core.ScriptKindTS, "var x = 1;\nx++;\n")

	occurrences := identifiers(sourceFile.AsNode(), "x")
	if len(occurrences) != 2 {
		t.Fatalf("expected 2 occurrences of x, got %d", len(occurrences))
	}
	declIdent, useIdent := occurrences[0], occurrences[1]
	sym := declIdent.Parent.Symbol()
	if sym == nil {
		t.Fatal("declaration identifier has no bound symbol")
	}

	got := refs.References(sym)
	if len(got) != 1 || got[0] != useIdent {
		t.Fatalf("References = %v, want [%v] (the `x++` use)", got, useIdent)
	}
}

func TestRefStoreGlobalReferenceUsesEffectiveProgramScope(t *testing.T) {
	t.Parallel()

	valueMeaning := ast.SymbolFlagsValue | ast.SymbolFlagsNamespace | ast.SymbolFlagsAlias
	tests := []struct {
		name       string
		source     string
		sourceType string
		want       bool
	}{
		{
			name:       "script type declaration joins global scope",
			source:     "type Boolean = string; Boolean(value);",
			sourceType: "script",
			want:       false,
		},
		{
			name:       "module type declaration has no value meaning",
			source:     "type Boolean = string; Boolean(value);",
			sourceType: "module",
			want:       true,
		},
		{
			name:       "module namespace declaration has value meaning",
			source:     "namespace Boolean {} Boolean(value);",
			sourceType: "module",
			want:       false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			sourceFile, refs := newBoundRefStoreWithLanguageOptions(
				t,
				"/effective-program-scope.ts",
				core.ScriptKindTS,
				test.source,
				rule.LanguageOptions{SourceType: test.sourceType},
			)
			occurrences := identifiers(sourceFile.AsNode(), "Boolean")
			if len(occurrences) != 2 {
				t.Fatalf("found %d Boolean identifiers, want 2", len(occurrences))
			}
			if got := refs.IsGlobalNameReference(occurrences[1], "Boolean", valueMeaning); got != test.want {
				t.Errorf("IsGlobalNameReference(Boolean) = %v, want %v", got, test.want)
			}
		})
	}
}

func TestRefStoreShorthandPropertyRead(t *testing.T) {
	// `{ x }` reads x; IsDeclarationName also treats this name as a
	// declaration (it declares the object's own property), so a naive
	// exclusion would discard this real reference.
	sourceFile, refs := newBoundRefStore(t, "/shorthand-read.ts", core.ScriptKindTS,
		"export {}; function f() { var x = 1; return { x }; }")

	occurrences := identifiers(sourceFile.AsNode(), "x")
	if len(occurrences) != 2 {
		t.Fatalf("expected 2 occurrences of x, got %d", len(occurrences))
	}
	declIdent, shorthandIdent := occurrences[0], occurrences[1]
	sym := declIdent.Parent.Symbol()
	if sym == nil {
		t.Fatal("declaration identifier has no bound symbol")
	}

	got := refs.References(sym)
	if len(got) != 1 || got[0] != shorthandIdent {
		t.Fatalf("References = %v, want [%v] (the `{ x }` shorthand read)", got, shorthandIdent)
	}
}

func TestRefStoreShorthandPropertyWrite(t *testing.T) {
	// `({ x } = obj)` writes to x once the object literal is reinterpreted
	// as an assignment pattern; this is a real reference distinct from the
	// declaration name.
	sourceFile, refs := newBoundRefStore(t, "/shorthand-write.ts", core.ScriptKindTS,
		"export {}; function f() { var x; ({ x } = { y: 1 }); return x; }")

	occurrences := identifiers(sourceFile.AsNode(), "x")
	if len(occurrences) != 3 {
		t.Fatalf("expected 3 occurrences of x, got %d", len(occurrences))
	}
	declIdent, writeIdent, useIdent := occurrences[0], occurrences[1], occurrences[2]
	sym := declIdent.Parent.Symbol()
	if sym == nil {
		t.Fatal("declaration identifier has no bound symbol")
	}

	got := refs.References(sym)
	if len(got) != 2 || got[0] != writeIdent || got[1] != useIdent {
		t.Fatalf("References = %v, want [%v %v] (the `{ x }` write and the later use)", got, writeIdent, useIdent)
	}
}

func TestRefStoreMetaPropertyExcluded(t *testing.T) {
	// `target` in `new.target` is a syntactic name, not an identifier that
	// can reference a same-named variable.
	sourceFile, refs := newBoundRefStore(t, "/meta-property.ts", core.ScriptKindTS,
		"export {}; function f() { var target = 1; if (new.target) {} return target; }")

	occurrences := identifiers(sourceFile.AsNode(), "target")
	if len(occurrences) != 3 {
		t.Fatalf("expected 3 occurrences of target, got %d", len(occurrences))
	}
	declIdent, metaIdent, useIdent := occurrences[0], occurrences[1], occurrences[2]
	if metaIdent.Parent == nil || metaIdent.Parent.Kind != ast.KindMetaProperty {
		t.Fatalf("expected the second `target` to be new.target's MetaProperty name, got parent kind %v", metaIdent.Parent.Kind)
	}
	sym := declIdent.Parent.Symbol()
	if sym == nil {
		t.Fatal("declaration identifier has no bound symbol")
	}

	got := refs.References(sym)
	if len(got) != 1 || got[0] != useIdent {
		t.Fatalf("References = %v, want [%v] (new.target's `target` must be excluded)", got, useIdent)
	}
}

func TestRefStoreImportAttributeNameExcluded(t *testing.T) {
	// `type` in an import attribute is a syntactic key, not a reference to a
	// same-named variable.
	sourceFile, refs := newBoundRefStore(t, "/import-attribute.ts", core.ScriptKindTS,
		`import data from "pkg" with { type: "json" }; var type = 1; type++;`)

	occurrences := identifiers(sourceFile.AsNode(), "type")
	if len(occurrences) != 3 {
		t.Fatalf("expected 3 occurrences of type, got %d", len(occurrences))
	}
	attributeIdent, declIdent, useIdent := occurrences[0], occurrences[1], occurrences[2]
	if attributeIdent.Parent == nil || attributeIdent.Parent.Kind != ast.KindImportAttribute {
		t.Fatalf("expected the first `type` to be an ImportAttribute name, got parent kind %v", attributeIdent.Parent.Kind)
	}
	sym := declIdent.Parent.Symbol()
	if sym == nil {
		t.Fatal("declaration identifier has no bound symbol")
	}

	got := refs.References(sym)
	if len(got) != 1 || got[0] != useIdent {
		t.Fatalf("References = %v, want [%v] (the import attribute key must be excluded)", got, useIdent)
	}
}

func TestRefStoreResolve(t *testing.T) {
	// Resolve is the forward counterpart to References: given a reference
	// identifier, find its declaring symbol.
	sourceFile, refs := newBoundRefStore(t, "/resolve.ts", core.ScriptKindTS,
		"export {}; function f() { var x = 1; return x; }")

	occurrences := identifiers(sourceFile.AsNode(), "x")
	if len(occurrences) != 2 {
		t.Fatalf("expected 2 occurrences of x, got %d", len(occurrences))
	}
	declIdent, useIdent := occurrences[0], occurrences[1]
	wantSym := declIdent.Parent.Symbol()
	if wantSym == nil {
		t.Fatal("declaration identifier has no bound symbol")
	}

	if got := refs.Resolve(useIdent); got != wantSym {
		t.Fatalf("Resolve(use) = %v, want %v", got, wantSym)
	}
	// Resolving the declaration name itself is meaningless the same way
	// References excludes it — declaration names aren't reference positions.
	if got := refs.Resolve(declIdent); got != nil {
		t.Fatalf("Resolve(decl) = %v, want nil", got)
	}
}

func TestRefStoreResolveShorthandPropertyWrite(t *testing.T) {
	// Resolve must handle shorthand destructuring writes the same way
	// References does: the shorthand name is a reference position even
	// though IsDeclarationName also treats it as one.
	sourceFile, refs := newBoundRefStore(t, "/resolve-shorthand.ts", core.ScriptKindTS,
		"export {}; function f() { var x; ({ x } = { y: 1 }); return x; }")

	occurrences := identifiers(sourceFile.AsNode(), "x")
	if len(occurrences) != 3 {
		t.Fatalf("expected 3 occurrences of x, got %d", len(occurrences))
	}
	declIdent, writeIdent := occurrences[0], occurrences[1]
	wantSym := declIdent.Parent.Symbol()
	if wantSym == nil {
		t.Fatal("declaration identifier has no bound symbol")
	}

	if got := refs.Resolve(writeIdent); got != wantSym {
		t.Fatalf("Resolve(shorthand write) = %v, want %v", got, wantSym)
	}
}

func TestRefStoreResolveExcludedPositions(t *testing.T) {
	// Property names, import bindings, and other non-reference positions
	// must resolve to nil, matching isReferencePosition's exclusions.
	sourceFile, refs := newBoundRefStore(t, "/resolve-excluded.ts", core.ScriptKindTS,
		"export {}; function f() { var x = 1; return { x: x }.x; }")

	occurrences := identifiers(sourceFile.AsNode(), "x")
	if len(occurrences) != 4 {
		t.Fatalf("expected 4 occurrences of x, got %d", len(occurrences))
	}
	// occurrences: [0] var x decl, [1] property key `x:`, [2] value `x`, [3] `.x` property access
	propertyKey, propertyAccess := occurrences[1], occurrences[3]

	if got := refs.Resolve(propertyKey); got != nil {
		t.Fatalf("Resolve(property key) = %v, want nil", got)
	}
	if got := refs.Resolve(propertyAccess); got != nil {
		t.Fatalf("Resolve(property access name) = %v, want nil", got)
	}
}

func TestRefStoreJsxNamespacedTagReferencesFollowTheParser(t *testing.T) {
	tests := []struct {
		name       string
		fileName   string
		scriptKind core.ScriptKind
		wantTag    bool
	}{
		{name: "TSESTree", fileName: "/jsx-namespaced.tsx", scriptKind: core.ScriptKindTSX, wantTag: true},
		{name: "Espree", fileName: "/jsx-namespaced.jsx", scriptKind: core.ScriptKindJSX, wantTag: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceFile, refs := newBoundRefStore(t, test.fileName, test.scriptKind,
				"export {}; function f() { var bar = 1; const el = <bar:qux />; return bar; }")

			occurrences := identifiers(sourceFile.AsNode(), "bar")
			if len(occurrences) != 3 {
				t.Fatalf("expected 3 occurrences of bar, got %d", len(occurrences))
			}
			declaration, tag, use := occurrences[0], occurrences[1], occurrences[2]
			if tag.Parent == nil || tag.Parent.Kind != ast.KindJsxNamespacedName {
				t.Fatalf("expected the second `bar` to be the JsxNamespacedName's namespace, got parent kind %v", tag.Parent.Kind)
			}
			symbol := declaration.Parent.Symbol()
			if symbol == nil {
				t.Fatal("declaration identifier has no bound symbol")
			}

			got := refs.References(symbol)
			want := []*ast.Node{use}
			if test.wantTag {
				want = []*ast.Node{tag, use}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("References = %v, want %v", got, want)
			}
		})
	}
}

func TestRefStoreJsxClosingTagReferencesFollowTheParser(t *testing.T) {
	tests := []struct {
		name       string
		fileName   string
		scriptKind core.ScriptKind
		wantClose  bool
	}{
		{name: "TSESTree", fileName: "/jsx-closing.tsx", scriptKind: core.ScriptKindTSX, wantClose: true},
		{name: "Espree", fileName: "/jsx-closing.jsx", scriptKind: core.ScriptKindJSX, wantClose: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceFile, refs := newBoundRefStore(t, test.fileName, test.scriptKind,
				"export {}; function f() { var Component = 1, ns = 2; const a = <Component></Component>; const b = <ns.Part></ns.Part>; return Component + ns; }")

			for _, name := range []string{"Component", "ns"} {
				occurrences := identifiers(sourceFile.AsNode(), name)
				if len(occurrences) != 4 {
					t.Fatalf("expected 4 occurrences of %s, got %d", name, len(occurrences))
				}
				declaration, opening, closing, use := occurrences[0], occurrences[1], occurrences[2], occurrences[3]
				symbol := declaration.Parent.Symbol()
				if symbol == nil {
					t.Fatalf("declaration identifier %s has no bound symbol", name)
				}
				want := []*ast.Node{opening, use}
				if test.wantClose {
					want = []*ast.Node{opening, closing, use}
				}
				if got := refs.References(symbol); !slices.Equal(got, want) {
					t.Fatalf("References(%s) = %v, want %v", name, got, want)
				}
			}
		})
	}
}

func TestRefStoreJsxNamespacedAttributeNamesRemainExcluded(t *testing.T) {
	for _, test := range []struct {
		name       string
		fileName   string
		scriptKind core.ScriptKind
	}{
		{name: "TSESTree", fileName: "/jsx-attribute.tsx", scriptKind: core.ScriptKindTSX},
		{name: "Espree", fileName: "/jsx-attribute.jsx", scriptKind: core.ScriptKindJSX},
	} {
		t.Run(test.name, func(t *testing.T) {
			sourceFile, refs := newBoundRefStore(t, test.fileName, test.scriptKind,
				`export {}; function f() { var attr = 1; const el = <Component attr:name="v" />; return attr; }`)
			occurrences := identifiers(sourceFile.AsNode(), "attr")
			if len(occurrences) != 3 {
				t.Fatalf("expected 3 occurrences of attr, got %d", len(occurrences))
			}
			declaration, attribute, use := occurrences[0], occurrences[1], occurrences[2]
			if attribute.Parent == nil || attribute.Parent.Kind != ast.KindJsxNamespacedName {
				t.Fatalf("expected the second `attr` to be a namespaced attribute, got parent kind %v", attribute.Parent.Kind)
			}
			symbol := declaration.Parent.Symbol()
			if got := refs.References(symbol); len(got) != 1 || got[0] != use {
				t.Fatalf("References = %v, want [%v]", got, use)
			}
		})
	}
}

func TestRefStoreExportAssignmentResolvesTypeOnlySymbol(t *testing.T) {
	// Export assignments resolve entity names in value, type, and namespace
	// space. An interface consumed by `export =` is therefore a real reference.
	sourceFile, refs := newBoundRefStore(t, "/export-assignment.ts", core.ScriptKindTS,
		"interface Foo { bar: string }\nexport = Foo;\n")

	occurrences := identifiers(sourceFile.AsNode(), "Foo")
	if len(occurrences) != 2 {
		t.Fatalf("expected 2 occurrences of Foo, got %d", len(occurrences))
	}
	declIdent, exportIdent := occurrences[0], occurrences[1]
	sym := declIdent.Parent.Symbol()
	if sym == nil {
		t.Fatal("declaration identifier has no bound symbol")
	}

	got := refs.References(sym)
	if len(got) != 1 || got[0] != exportIdent {
		t.Fatalf("References = %v, want [%v] (the `export = Foo` reference)", got, exportIdent)
	}
}

func TestRefStoreResolveTypeOrNamespaceUsesExactReferenceMeaning(t *testing.T) {
	tests := []struct {
		name         string
		source       string
		identifier   string
		wantResolved bool
	}{
		{
			name:         "direct export resolves type",
			source:       `export = Record;`,
			identifier:   "Record",
			wantResolved: true,
		},
		{
			name:       "parenthesized export is value-only",
			source:     `export = ((Record));`,
			identifier: "Record",
		},
		{
			name:       "import equals rejects type-only target",
			source:     `import Alias = Record;`,
			identifier: "Record",
		},
		{
			name:         "import equals resolves namespace target",
			source:       `import Alias = Intl.Collator;`,
			identifier:   "Intl",
			wantResolved: true,
		},
		{
			name:         "qualified type root resolves namespace",
			source:       `type T = Intl.CollatorOptions;`,
			identifier:   "Intl",
			wantResolved: true,
		},
		{
			name:       "type query remains value-only",
			source:     `type T = typeof Intl;`,
			identifier: "Intl",
		},
		{
			name:       "class extends remains value-only",
			source:     `class C extends Intl.Collator {}`,
			identifier: "Intl",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceFile, refs, done := newCheckedRefStore(t, test.source)
			defer done()
			occurrences := identifiers(sourceFile.AsNode(), test.identifier)
			if len(occurrences) != 1 {
				t.Fatalf("identifier occurrences = %d, want 1", len(occurrences))
			}
			resolved := refs.ResolveTypeOrNamespace(occurrences[0])
			if (resolved != nil) != test.wantResolved {
				t.Fatalf("ResolveTypeOrNamespace(%s) = %v, wantResolved %v", test.identifier, resolved, test.wantResolved)
			}
		})
	}
}

func TestRefStoreResolveTypeOrNamespaceKeepsTheExactTarget(t *testing.T) {
	t.Run("import equals uses namespace meaning", func(t *testing.T) {
		sourceFile, refs, done := newCheckedRefStore(t, `import Alias = Record;`)
		defer done()
		occurrences := identifiers(sourceFile.AsNode(), "Record")
		if len(occurrences) != 1 {
			t.Fatalf("identifier occurrences = %d, want 1", len(occurrences))
		}
		if got := refs.Resolve(occurrences[0]); got != nil {
			t.Fatalf("Resolve(type-only import-equals root) = %v, want nil", got)
		}
	})

	t.Run("local value shadows external type", func(t *testing.T) {
		sourceFile, refs, done := newCheckedRefStore(t, `const Record = 1; export default Record;`)
		defer done()
		occurrences := identifiers(sourceFile.AsNode(), "Record")
		if len(occurrences) != 2 {
			t.Fatalf("identifier occurrences = %d, want 2", len(occurrences))
		}
		if got := refs.ResolveTypeOrNamespace(occurrences[1]); got != nil {
			t.Fatalf("ResolveTypeOrNamespace(local value) = %v, want nil", got)
		}
		if got, want := refs.Resolve(occurrences[1]), occurrences[0].Parent.Symbol(); got != want {
			t.Fatalf("Resolve(local value) = %v, want %v", got, want)
		}
	})

	t.Run("local alias retains its authored identity", func(t *testing.T) {
		sourceFile, refs, done := newCheckedRefStore(t, `import type { T as Alias } from "./foo"; export default Alias;`)
		defer done()
		occurrences := identifiers(sourceFile.AsNode(), "Alias")
		if len(occurrences) != 2 {
			t.Fatalf("identifier occurrences = %d, want 2", len(occurrences))
		}
		got := refs.ResolveTypeOrNamespace(occurrences[1])
		want := occurrences[0].Parent.Symbol()
		if got == nil || got != want {
			t.Fatalf("ResolveTypeOrNamespace(local alias) = %v, want %v", got, want)
		}
	})
}

func TestRefStoreExportDefaultNamedFunction(t *testing.T) {
	// A named default export is bound to an export symbol named "default", so
	// looking its candidates up by symbol name finds nothing: the references
	// are bucketed under the name they are written with.
	sourceFile, refs := newBoundRefStore(t, "/export-default.ts", core.ScriptKindTS,
		"export default function foo() { foo = 1; }\nfoo = 2;\n")

	occurrences := identifiers(sourceFile.AsNode(), "foo")
	if len(occurrences) != 3 {
		t.Fatalf("expected 3 occurrences of foo, got %d", len(occurrences))
	}
	declIdent, innerIdent, outerIdent := occurrences[0], occurrences[1], occurrences[2]
	sym := declIdent.Parent.Symbol()
	if sym == nil {
		t.Fatal("declaration identifier has no bound symbol")
	}
	if sym.Name() != ast.InternalSymbolNameDefault {
		t.Fatalf("declaration symbol name = %q, want %q", sym.Name(), ast.InternalSymbolNameDefault)
	}

	got := refs.References(sym)
	if len(got) != 2 || got[0] != innerIdent || got[1] != outerIdent {
		t.Fatalf("References = %v, want [%v %v] (both assignments to foo)", got, innerIdent, outerIdent)
	}
}

func TestRefStoreLocalExportSpecifierRead(t *testing.T) {
	// `export { foo }` (no rename) reads the local `foo` — ESLint's
	// scope-manager marks this as a reference, unlike import/export bindings
	// in general.
	sourceFile, refs := newBoundRefStore(t, "/export-specifier-read.ts", core.ScriptKindTS,
		"var foo = 1;\nexport { foo };\n")

	occurrences := identifiers(sourceFile.AsNode(), "foo")
	if len(occurrences) != 2 {
		t.Fatalf("expected 2 occurrences of foo, got %d", len(occurrences))
	}
	declIdent, specifierIdent := occurrences[0], occurrences[1]
	if specifierIdent.Parent == nil || specifierIdent.Parent.Kind != ast.KindExportSpecifier {
		t.Fatalf("expected the second foo to be the ExportSpecifier name, got parent kind %v", specifierIdent.Parent.Kind)
	}
	sym := declIdent.Parent.Symbol()
	if sym == nil {
		t.Fatal("declaration identifier has no bound symbol")
	}

	if got := refs.Resolve(specifierIdent); got != sym {
		t.Fatalf("Resolve(export specifier name) = %v, want %v", got, sym)
	}
	got := refs.References(sym)
	if len(got) != 1 || got[0] != specifierIdent {
		t.Fatalf("References = %v, want [%v] (the `export { foo }` read)", got, specifierIdent)
	}
}

func TestRefStoreLocalExportSpecifierAliasReadsPropertyName(t *testing.T) {
	// `export { foo as bar }` reads the local `foo` through PropertyName;
	// `bar` is only the external export label and never a reference to
	// anything in this file.
	sourceFile, refs := newBoundRefStore(t, "/export-specifier-alias.ts", core.ScriptKindTS,
		"var foo = 1;\nexport { foo as bar };\n")

	fooOccurrences := identifiers(sourceFile.AsNode(), "foo")
	if len(fooOccurrences) != 2 {
		t.Fatalf("expected 2 occurrences of foo, got %d", len(fooOccurrences))
	}
	declIdent, propertyNameIdent := fooOccurrences[0], fooOccurrences[1]
	sym := declIdent.Parent.Symbol()
	if sym == nil {
		t.Fatal("declaration identifier has no bound symbol")
	}

	if got := refs.Resolve(propertyNameIdent); got != sym {
		t.Fatalf("Resolve(PropertyName foo) = %v, want %v", got, sym)
	}

	barOccurrences := identifiers(sourceFile.AsNode(), "bar")
	if len(barOccurrences) != 1 {
		t.Fatalf("expected 1 occurrence of bar, got %d", len(barOccurrences))
	}
	if got := refs.Resolve(barOccurrences[0]); got != nil {
		t.Fatalf("Resolve(export label bar) = %v, want nil (it's not a reference to anything)", got)
	}
}

func TestRefStoreReExportSpecifierExcluded(t *testing.T) {
	// `export { foo } from 'mod'` references the other module's binding, not
	// anything in this file, even though a same-named local exists here.
	sourceFile, refs := newBoundRefStore(t, "/re-export.ts", core.ScriptKindTS,
		`var foo = 1;
export { foo } from "./mod";
foo;
`)

	occurrences := identifiers(sourceFile.AsNode(), "foo")
	if len(occurrences) != 3 {
		t.Fatalf("expected 3 occurrences of foo, got %d", len(occurrences))
	}
	declIdent, specifierIdent, useIdent := occurrences[0], occurrences[1], occurrences[2]
	if specifierIdent.Parent == nil || specifierIdent.Parent.Kind != ast.KindExportSpecifier {
		t.Fatalf("expected the second foo to be the ExportSpecifier name, got parent kind %v", specifierIdent.Parent.Kind)
	}
	sym := declIdent.Parent.Symbol()
	if sym == nil {
		t.Fatal("declaration identifier has no bound symbol")
	}

	if got := refs.Resolve(specifierIdent); got != nil {
		t.Fatalf("Resolve(re-export specifier name) = %v, want nil", got)
	}
	got := refs.References(sym)
	if len(got) != 1 || got[0] != useIdent {
		t.Fatalf("References = %v, want [%v] (the re-export specifier must be excluded)", got, useIdent)
	}
}

func TestRefStoreReExportSpecifierAliasExcluded(t *testing.T) {
	// `export { foo as bar } from 'mod'` — neither the source name nor the
	// alias label references anything in this file.
	sourceFile, refs := newBoundRefStore(t, "/re-export-alias.ts", core.ScriptKindTS,
		`export { foo as bar } from "./mod";`)

	fooOccurrences := identifiers(sourceFile.AsNode(), "foo")
	if len(fooOccurrences) != 1 {
		t.Fatalf("expected 1 occurrence of foo, got %d", len(fooOccurrences))
	}
	if got := refs.Resolve(fooOccurrences[0]); got != nil {
		t.Fatalf("Resolve(re-export PropertyName foo) = %v, want nil", got)
	}

	barOccurrences := identifiers(sourceFile.AsNode(), "bar")
	if len(barOccurrences) != 1 {
		t.Fatalf("expected 1 occurrence of bar, got %d", len(barOccurrences))
	}
	if got := refs.Resolve(barOccurrences[0]); got != nil {
		t.Fatalf("Resolve(re-export label bar) = %v, want nil", got)
	}
}

func TestRefStoreExportSpecifierResolvesTypeOnlySymbol(t *testing.T) {
	// `export { Foo }` can re-export a type-only local; referenceMeaning must
	// include SymbolFlagsType or this never resolves.
	sourceFile, refs := newBoundRefStore(t, "/export-specifier-type.ts", core.ScriptKindTS,
		"type Foo = {};\nexport { Foo };\n")

	occurrences := identifiers(sourceFile.AsNode(), "Foo")
	if len(occurrences) != 2 {
		t.Fatalf("expected 2 occurrences of Foo, got %d", len(occurrences))
	}
	declIdent, specifierIdent := occurrences[0], occurrences[1]
	sym := declIdent.Parent.Symbol()
	if sym == nil {
		t.Fatal("declaration identifier has no bound symbol")
	}

	got := refs.References(sym)
	if len(got) != 1 || got[0] != specifierIdent {
		t.Fatalf("References = %v, want [%v] (the `export { Foo }` reference to the type alias)", got, specifierIdent)
	}
}

func TestRefStoreTypeOnlyExportSpecifierExcludesValueOnlySymbol(t *testing.T) {
	// A type-only export cannot resolve to a value-only declaration. This is
	// declaration-space filtering, not merely read classification: the
	// specifier must be absent from the value symbol's reference list.
	for name, source := range map[string]string{
		"export type clause":   "let x;\nexport type { x };\nx = 1;\n",
		"inline type":          "let x;\nexport { type x };\nx = 1;\n",
		"aliased":              "let x;\nexport type { x as y };\nx = 1;\n",
		"value-only function":  "function x() {}\nexport type { x };\nx();\n",
		"inline function type": "function x() {}\nexport { type x };\nx();\n",
	} {
		t.Run(name, func(t *testing.T) {
			sourceFile, refs := newBoundRefStore(t, "/type-only-export.ts", core.ScriptKindTS, source)

			occurrences := identifiers(sourceFile.AsNode(), "x")
			if len(occurrences) != 3 {
				t.Fatalf("expected 3 occurrences of x, got %d", len(occurrences))
			}
			declIdent, specifierIdent, valueUseIdent := occurrences[0], occurrences[1], occurrences[2]
			sym := declIdent.Parent.Symbol()
			if sym == nil {
				t.Fatal("declaration identifier has no bound symbol")
			}

			if got := refs.Resolve(specifierIdent); got != nil {
				t.Fatalf("Resolve(type-only export specifier x) = %v, want nil for a value-only declaration", got)
			}
			got := refs.References(sym)
			if len(got) != 1 || got[0] != valueUseIdent {
				t.Fatalf("References = %v, want [%v] (only the value-space use)", got, valueUseIdent)
			}
		})
	}
}

func TestRefStoreTypeOnlyExportSpecifierResolvesTypeCapableSymbol(t *testing.T) {
	// Type aliases/interfaces, dual-space declarations, namespaces, merged
	// symbols, and import aliases are all type-capable in scope-manager's
	// model and must keep their type-only export reference.
	for name, source := range map[string]string{
		"type alias":          "type X = {};\nexport type { X };\n",
		"interface":           "interface X {}\nexport type { X };\n",
		"class":               "class X {}\nexport type { X };\n",
		"enum":                "enum X { A }\nexport type { X };\n",
		"namespace":           "namespace X {}\nexport type { X };\n",
		"function namespace":  "function X() {}\nnamespace X {}\nexport type { X };\n",
		"interface and value": "interface X {}\nlet X;\nexport type { X };\n",
		"import alias":        "import { Foo as X } from './missing';\nexport type { X };\n",
		"type import alias":   "import type { Foo as X } from './missing';\nexport type { X };\n",
	} {
		t.Run(name, func(t *testing.T) {
			sourceFile, refs := newBoundRefStore(t, "/type-only-export-type.ts", core.ScriptKindTS, source)
			occurrences := identifiers(sourceFile.AsNode(), "X")
			if len(occurrences) < 2 {
				t.Fatalf("expected at least 2 occurrences of X, got %d", len(occurrences))
			}
			declIdent, specifierIdent := occurrences[0], occurrences[len(occurrences)-1]
			sym := declIdent.Parent.Symbol()
			if sym == nil {
				t.Fatal("declaration identifier has no bound symbol")
			}

			if got := refs.Resolve(specifierIdent); got != sym {
				t.Fatalf("Resolve(type-only export specifier X) = %v, want %v", got, sym)
			}
			got := refs.References(sym)
			if len(got) != 1 || got[0] != specifierIdent {
				t.Fatalf("References = %v, want [%v] (the type-only export reference)", got, specifierIdent)
			}
		})
	}
}

func TestRefStoreTypeOnlyExportSpecifierWithCheckerExcludesValueOnlySymbol(t *testing.T) {
	// The checker fallback must not reintroduce the value binding after the
	// binder correctly rejects it.
	sourceFile, refs, done := newCheckedRefStore(t,
		"let x;\nexport type { x as y };\nx = 1;\n")
	defer done()

	occurrences := identifiers(sourceFile.AsNode(), "x")
	if len(occurrences) != 3 {
		t.Fatalf("expected 3 occurrences of x, got %d", len(occurrences))
	}
	declIdent, specifierIdent, writeIdent := occurrences[0], occurrences[1], occurrences[2]
	sym := declIdent.Parent.Symbol()
	if sym == nil {
		t.Fatal("declaration identifier has no bound symbol")
	}

	if got := refs.Resolve(specifierIdent); got != nil {
		t.Fatalf("Resolve(type-only export PropertyName x) = %v, want nil", got)
	}
	got := refs.References(sym)
	if len(got) != 1 || got[0] != writeIdent {
		t.Fatalf("References = %v, want [%v] (only the `x = 1` write)", got, writeIdent)
	}
}

func TestRefStoreTypeOnlyExportCheckerFallbackRespectsMeaningAndShadowing(t *testing.T) {
	// A local value-only HTMLElement does not shadow the outer/global
	// HTMLElement type. A broad checker lookup would pick the local value and
	// either misfile the reference or lose the real type target; the requested
	// declaration-space meaning must participate in the checker scope walk.
	sourceFile, refs, done := newCheckedRefStore(t,
		"let HTMLElement;\nexport type { HTMLElement as LocalHTMLElement };\n")
	defer done()

	occurrences := identifiers(sourceFile.AsNode(), "HTMLElement")
	if len(occurrences) != 2 {
		t.Fatalf("expected 2 occurrences of HTMLElement, got %d", len(occurrences))
	}
	declIdent, specifierIdent := occurrences[0], occurrences[1]
	localValue := declIdent.Parent.Symbol()
	if localValue == nil {
		t.Fatal("declaration identifier has no bound symbol")
	}

	target := refs.Resolve(specifierIdent)
	if target == nil {
		t.Fatal("Resolve(type-only export HTMLElement) = nil, want the global type symbol")
		return
	}
	if target == localValue {
		t.Fatal("type-only export resolved to the shadowing local value symbol")
	}
	if target.Flags()&(ast.SymbolFlagsType|ast.SymbolFlagsNamespace|ast.SymbolFlagsAlias) == 0 {
		t.Fatalf("resolved checker symbol flags = %v, want a type-capable symbol", target.Flags())
	}
	if got := refs.References(localValue); len(got) != 0 {
		t.Fatalf("References(local value) = %v, want none", got)
	}
	got := refs.References(target)
	if len(got) != 1 || got[0] != specifierIdent {
		t.Fatalf("References(global type) = %v, want [%v]", got, specifierIdent)
	}
}

func TestRefStoreNestedLocalExports(t *testing.T) {
	tests := []struct {
		name            string
		source          string
		identifier      string
		occurrenceCount int
		targetIndex     int
		localValueIndex int
	}{
		{
			name: "type export skips a value shadow",
			source: `
type X = {};
namespace N {
	let X;
	export type { X };
}`,
			identifier:      "X",
			occurrenceCount: 3,
			targetIndex:     0,
			localValueIndex: 1,
		},
		{
			name: "type export keeps its local type",
			source: `
namespace N {
	type X = {};
	export type { X };
}`,
			identifier:      "X",
			occurrenceCount: 2,
			targetIndex:     0,
			localValueIndex: -1,
		},
		{
			name: "deeply nested type export finds its lexical type",
			source: `
namespace Outer {
	type X = {};
	export namespace Inner {
		let X;
		export type { X };
	}
}`,
			identifier:      "X",
			occurrenceCount: 3,
			targetIndex:     0,
			localValueIndex: 1,
		},
		{
			name: "type export rejects its own value-only alias",
			source: `
namespace N {
	let x;
	export type { x };
}`,
			identifier:      "x",
			occurrenceCount: 2,
			targetIndex:     -1,
			localValueIndex: 0,
		},
		{
			name: "ordinary export keeps its local value",
			source: `
namespace N {
	const x = 1;
	export { x };
}`,
			identifier:      "x",
			occurrenceCount: 2,
			targetIndex:     0,
			localValueIndex: -1,
		},
		{
			name: "ordinary export finds its outer value",
			source: `
const x = 1;
namespace N {
	export { x };
}`,
			identifier:      "x",
			occurrenceCount: 2,
			targetIndex:     0,
			localValueIndex: -1,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceFile, refs := newBoundRefStore(t, "/nested-local-export.ts", core.ScriptKindTS, test.source)
			occurrences := identifiers(sourceFile.AsNode(), test.identifier)
			if len(occurrences) != test.occurrenceCount {
				t.Fatalf("identifier occurrences = %d, want %d", len(occurrences), test.occurrenceCount)
			}
			specifier := occurrences[len(occurrences)-1]

			if test.targetIndex < 0 {
				if got := refs.Resolve(specifier); got != nil {
					t.Fatalf("Resolve(export specifier) = %v, want nil", got)
				}
			} else {
				target := occurrences[test.targetIndex].Parent.Symbol()
				if target == nil {
					t.Fatal("target declaration identifier has no bound symbol")
				}
				if got := refs.Resolve(specifier); got != target {
					t.Fatalf("Resolve(export specifier) = %v, want %v", got, target)
				}
				if got := refs.References(target); len(got) != 1 || got[0] != specifier {
					t.Fatalf("References(target) = %v, want [%v]", got, specifier)
				}
			}

			if test.localValueIndex >= 0 {
				localValue := occurrences[test.localValueIndex].Parent.Symbol()
				if localValue == nil {
					t.Fatal("local value declaration identifier has no bound symbol")
				}
				if got := refs.References(localValue); len(got) != 0 {
					t.Fatalf("References(local value) = %v, want none", got)
				}
			}
		})
	}
}

func TestRefStoreNestedTypeOnlyExportsWithChecker(t *testing.T) {
	for _, test := range []struct {
		name       string
		identifier string
		source     string
		wantOuter  bool
	}{
		{
			name:       "skips own alias and resolves global type",
			identifier: "HTMLElement",
			source: `
namespace N {
	let HTMLElement;
	export type { HTMLElement };
}`,
			wantOuter: true,
		},
		{
			name:       "does not return own alias without outer type",
			identifier: "localValue",
			source: `
namespace N {
	let localValue;
	export type { localValue };
}`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			sourceFile, refs, done := newCheckedRefStore(t, test.source)
			defer done()

			occurrences := identifiers(sourceFile.AsNode(), test.identifier)
			if len(occurrences) != 2 {
				t.Fatalf("identifier occurrences = %d, want 2", len(occurrences))
			}
			localValue := occurrences[0].Parent.Symbol()
			specifier := occurrences[1]
			if localValue == nil {
				t.Fatal("local value declaration identifier has no bound symbol")
			}

			target := refs.Resolve(specifier)
			if !test.wantOuter {
				if target != nil {
					t.Fatalf("Resolve(type-only export) = %v, want nil", target)
				}
			} else {
				if target == nil || target == localValue || isOwnExportAlias(specifier, target) {
					t.Fatalf("Resolve(type-only export) = %v, want the outer type", target)
				}
				if target.Flags()&(ast.SymbolFlagsType|ast.SymbolFlagsNamespace|ast.SymbolFlagsAlias) == 0 {
					t.Fatalf("resolved checker symbol flags = %v, want a type-capable symbol", target.Flags())
				}
				if got := refs.References(target); len(got) != 1 || got[0] != specifier {
					t.Fatalf("References(outer type) = %v, want [%v]", got, specifier)
				}
			}
			if got := refs.References(localValue); len(got) != 0 {
				t.Fatalf("References(local value) = %v, want none", got)
			}
		})
	}
}

func TestRefStoreLocalExportCheckerFallbackResolvesGlobalValue(t *testing.T) {
	// The meaning-aware ExportSpecifier fallback also preserves ordinary
	// dual-space exports of globals; it must not be limited to type-only
	// syntax.
	sourceFile, refs, done := newCheckedRefStore(t,
		"export { window as browserWindow };\n")
	defer done()

	occurrences := identifiers(sourceFile.AsNode(), "window")
	if len(occurrences) != 1 {
		t.Fatalf("expected 1 occurrence of window, got %d", len(occurrences))
	}
	specifierIdent := occurrences[0]
	target := refs.Resolve(specifierIdent)
	if target == nil {
		t.Fatal("Resolve(local export window) = nil, want the global value symbol")
		return
	}
	if target.Flags()&ast.SymbolFlagsValue == 0 {
		t.Fatalf("resolved checker symbol flags = %v, want a value-capable symbol", target.Flags())
	}
	got := refs.References(target)
	if len(got) != 1 || got[0] != specifierIdent {
		t.Fatalf("References(global value) = %v, want [%v]", got, specifierIdent)
	}
}

func TestRefStoreGlobalNameReferenceSkipsOwnExportAlias(t *testing.T) {
	const typeMeaning = ast.SymbolFlagsType | ast.SymbolFlagsNamespace | ast.SymbolFlagsAlias
	for _, test := range []struct {
		name   string
		source string
		want   bool
	}{
		{
			name:   "implicit global type target",
			source: `export type { Record as Safe };`,
			want:   true,
		},
		{
			name:   "authored local type target",
			source: `type Record = {}; export type { Record as Safe };`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			sourceFile, refs := newBoundRefStore(t, "/export-global-name.ts", core.ScriptKindTS, test.source)
			occurrences := identifiers(sourceFile.AsNode(), "Record")
			specifier := occurrences[len(occurrences)-1]
			if got := refs.IsGlobalNameReference(specifier, "Record", typeMeaning); got != test.want {
				t.Fatalf("IsGlobalNameReference(Record) = %v, want %v", got, test.want)
			}
			if safe := identifiers(sourceFile.AsNode(), "Safe"); len(safe) == 1 &&
				refs.IsGlobalNameReference(safe[0], "Safe", typeMeaning) {
				t.Fatal("exported alias label Safe was treated as a global reference")
			}
		})
	}
}

func TestRefStoreExportedFunctionDeclaration(t *testing.T) {
	// A non-default export is bound to an export symbol too; the local symbol
	// left in the file's locals carries only the ExportValue marker, so
	// references must still resolve to the queried export symbol.
	sourceFile, refs := newBoundRefStore(t, "/export-named.ts", core.ScriptKindTS,
		"export function foo() {}\nfoo = 1;\n")

	occurrences := identifiers(sourceFile.AsNode(), "foo")
	if len(occurrences) != 2 {
		t.Fatalf("expected 2 occurrences of foo, got %d", len(occurrences))
	}
	declIdent, useIdent := occurrences[0], occurrences[1]
	sym := declIdent.Parent.Symbol()
	if sym == nil {
		t.Fatal("declaration identifier has no bound symbol")
	}

	got := refs.References(sym)
	if len(got) != 1 || got[0] != useIdent {
		t.Fatalf("References = %v, want [%v] (the `foo = 1` assignment)", got, useIdent)
	}
}

func TestRefStoreResolveCheckerFallback(t *testing.T) {
	// window is declared in lib.dom.d.ts, not this file — the binder scope
	// walk structurally can't resolve it, so this only succeeds through
	// Resolve's TypeChecker fallback.
	sourceFile, refs, done := newCheckedRefStore(t, "export {}; function f() { window; window = 1 as any; }")
	defer done()

	occurrences := identifiers(sourceFile.AsNode(), "window")
	if len(occurrences) != 2 {
		t.Fatalf("expected 2 occurrences of window, got %d", len(occurrences))
	}
	readIdent, writeIdent := occurrences[0], occurrences[1]

	sym := refs.Resolve(readIdent)
	if sym == nil {
		t.Fatal("Resolve(window) = nil, want the lib.dom.d.ts global symbol")
	}
	// Two different reference sites for the same external declaration must
	// resolve to the identical symbol object — References keys on this.
	if got := refs.Resolve(writeIdent); got != sym {
		t.Fatalf("Resolve(second window reference) = %v, want %v (same symbol object)", got, sym)
	}

	// The fallback must also make References work for this symbol, not just
	// Resolve: resolvePending has to drain the "window" candidate bucket
	// through the TypeChecker too, or these references would stay pending
	// forever and every rule asking "was this written" would silently see
	// nothing.
	got := refs.References(sym)
	if len(got) != 2 || got[0] != readIdent || got[1] != writeIdent {
		t.Fatalf("References = %v, want [%v %v] (both window references)", got, readIdent, writeIdent)
	}
}

func TestRefStoreResolveInFileNeverUsesCheckerFallback(t *testing.T) {
	// ResolveInFile must preserve local/import scope resolution while refusing
	// the same lib.dom symbol that Resolve finds through its checker fallback.
	sourceFile, refs, done := newCheckedRefStore(t, "export {}; const local = 1; local; window;")
	defer done()

	localOccurrences := identifiers(sourceFile.AsNode(), "local")
	if len(localOccurrences) != 2 {
		t.Fatalf("expected declaration + reference for local, got %d", len(localOccurrences))
	}
	if got := refs.ResolveInFile(localOccurrences[1]); got == nil {
		t.Fatal("ResolveInFile(local reference) = nil, want the current-file binding")
	}

	windowOccurrences := identifiers(sourceFile.AsNode(), "window")
	if len(windowOccurrences) != 1 {
		t.Fatalf("expected one window reference, got %d", len(windowOccurrences))
	}
	window := windowOccurrences[0]
	if got := refs.ResolveInFile(window); got != nil {
		t.Fatalf("ResolveInFile(window) = %v, want nil for a lib.d.ts binding", got)
	}
	if got := refs.Resolve(window); got == nil {
		t.Fatal("Resolve(window) = nil, want proof that the checker fallback is available")
	}
}

func TestRefStoreImplicitFileArguments(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		fileName string
		source   string
		want     []bool
	}{
		{
			name:     "commonjs top level arrow and function",
			fileName: "/file.cjs",
			source:   "arguments; (() => arguments)(); function f() { return arguments; }",
			want:     []bool{true, true, true},
		},
		{
			name:     "module top level arrow and function",
			fileName: "/file.js",
			source:   "arguments; (() => arguments)(); function f() { return arguments; }",
			want:     []bool{false, false, true},
		},
		{
			name:     "local declaration wins",
			fileName: "/file.cjs",
			source:   "let arguments = 1; arguments;",
			want:     []bool{false, true},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			sourceFile, refs := newBoundRefStore(t, test.fileName, core.ScriptKindJS, test.source)
			occurrences := identifiers(sourceFile.AsNode(), "arguments")
			if len(occurrences) != len(test.want) {
				t.Fatalf("found %d arguments identifiers, want %d", len(occurrences), len(test.want))
			}
			for i, node := range occurrences {
				if got := refs.IsDefinedInFile(node); got != test.want[i] {
					t.Errorf("IsDefinedInFile(arguments occurrence %d) = %v, want %v", i, got, test.want[i])
				}
			}
		})
	}
}

func TestRefStoreCommonJSGlobalReference(t *testing.T) {
	for _, test := range []struct {
		name   string
		source string
		want   bool
	}{
		{name: "wrapper global", source: "exports.foo = 1;", want: true},
		{name: "authored declaration", source: "const exports = {}; exports.foo = 1;"},
	} {
		t.Run(test.name, func(t *testing.T) {
			sourceFile, refs := newBoundRefStore(t, "/file.cjs", core.ScriptKindJS, test.source)
			exports := identifiers(sourceFile.AsNode(), "exports")
			reference := exports[len(exports)-1]
			if got := refs.IsGlobalReference(reference); got != test.want {
				t.Fatalf("IsGlobalReference(exports) = %v, want %v", got, test.want)
			}
		})
	}
}

func TestRefStoreGlobalReferenceProgramScopeSemantics(t *testing.T) {
	tests := []struct {
		name       string
		fileName   string
		scriptKind core.ScriptKind
		sourceType string
		source     string
		want       bool
	}{
		{
			name:       "authored import retained beside JSDoc import",
			fileName:   "/file.js",
			scriptKind: core.ScriptKindJS,
			sourceType: "module",
			source:     "/** @import { Promise } from \"x\" */\nimport { Promise } from \"y\";\nPromise;",
		},
		{
			name:       "type-only module declaration leaves value global",
			fileName:   "/file.ts",
			scriptKind: core.ScriptKindTS,
			sourceType: "module",
			source:     "interface Promise {} Promise;",
			want:       true,
		},
		{
			name:       "namespace module declaration binds value reference",
			fileName:   "/file.ts",
			scriptKind: core.ScriptKindTS,
			sourceType: "module",
			source:     "namespace Promise {} Promise;",
			want:       false,
		},
		{
			name:       "dotted namespace leaves built-in global uncontrollable",
			fileName:   "/file.ts",
			scriptKind: core.ScriptKindTS,
			sourceType: "script",
			source:     "namespace Promise.Inner {} Promise;",
			want:       true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: tspath.RootedFilePath(test.fileName),
				PathKey:  tspath.PathKey(test.fileName),
			}, test.source, test.scriptKind)
			binder.BindSourceFile(sourceFile)
			_, refsInit, _ := ResolveLanguageDefaults(test.fileName, rule.LanguageOptions{SourceType: test.sourceType})
			refs := NewRefStore(sourceFile, &core.CompilerOptions{}, nil, refsInit)
			occurrences := identifiers(sourceFile.AsNode(), "Promise")
			if len(occurrences) == 0 {
				t.Fatal("found no Promise identifier")
			}
			reference := occurrences[len(occurrences)-1]
			if got := refs.IsGlobalReference(reference); got != test.want {
				t.Fatalf("IsGlobalReference(Promise) = %v, want %v", got, test.want)
			}
		})
	}
}

func TestRefStoreResolveCheckerFallbackExcludedPositions(t *testing.T) {
	// A TypeChecker resolves a property key's own declaration name to the
	// property's symbol (its only declaration is that very key), not to
	// anything the identifier "references". Resolve must still treat it as a
	// non-reference position and return nil, the same as without a checker —
	// the TypeChecker fallback is only for reference positions the binder
	// scope walk can't place, not a way to resolve declaration names into
	// their own symbol.
	sourceFile, refs, done := newCheckedRefStore(t,
		"export {}; function f() { var obj = { foo: 2 }; return obj.foo; }")
	defer done()

	occurrences := identifiers(sourceFile.AsNode(), "foo")
	if len(occurrences) != 2 {
		t.Fatalf("expected 2 occurrences of foo, got %d", len(occurrences))
	}
	propertyKey := occurrences[0]

	if got := refs.Resolve(propertyKey); got != nil {
		t.Fatalf("Resolve(property key) = %v, want nil", got)
	}
}

func TestRefStoreResolveNoCheckerFallback(t *testing.T) {
	// Without a TypeChecker, Resolve stays binder-only: an identifier the
	// binder can't resolve stays unresolved.
	sourceFile, refs := newBoundRefStore(t, "/no-fallback.ts", core.ScriptKindTS,
		"export {}; function f() { window; }")

	occurrences := identifiers(sourceFile.AsNode(), "window")
	if len(occurrences) != 1 {
		t.Fatalf("expected 1 occurrence of window, got %d", len(occurrences))
	}
	if got := refs.Resolve(occurrences[0]); got != nil {
		t.Fatalf("Resolve(window) = %v, want nil (no TypeChecker supplied)", got)
	}
}

func TestRefStoreTypeOnlyHeritageQualifierSkipsValueShadow(t *testing.T) {
	for _, test := range []struct {
		name   string
		source string
	}{
		{
			name: "class implements",
			source: `
export {};
namespace N { export interface T {} }
function f() {
	let N = 0;
	class C implements N.T {}
}`,
		},
		{
			name: "interface extends",
			source: `
export {};
namespace N { export interface T {} }
function f() {
	let N = 0;
	interface I extends N.T {}
}`,
		},
		{
			name: "nested qualifier",
			source: `
export {};
namespace N { export namespace Inner { export interface T {} } }
function f() {
	let N = 0;
	class C implements N.Inner.T {}
}`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			sourceFile, refs := newBoundRefStore(t, "/type-only-heritage.ts", core.ScriptKindTS, test.source)
			occurrences := identifiers(sourceFile.AsNode(), "N")
			if len(occurrences) != 3 {
				t.Fatalf("identifier occurrences = %d, want 3", len(occurrences))
			}

			namespace := occurrences[0].Parent.Symbol()
			localValue := occurrences[1].Parent.Symbol()
			use := occurrences[2]
			if namespace == nil || localValue == nil {
				t.Fatal("declaration identifier has no bound symbol")
			}
			if got := refs.Resolve(use); got != namespace {
				t.Fatalf("Resolve(heritage qualifier) = %v, want namespace %v", got, namespace)
			}
			if got := refs.References(namespace); len(got) != 1 || got[0] != use {
				t.Fatalf("References(namespace) = %v, want [%v]", got, use)
			}
			if got := refs.References(localValue); len(got) != 0 {
				t.Fatalf("References(local value) = %v, want none", got)
			}
		})
	}
}

func TestRefStoreExpressionShapedTypeQualifierPreservesValueContexts(t *testing.T) {
	for _, test := range []struct {
		name   string
		source string
	}{
		{
			// Unlike `implements` and an interface's `extends`, a class
			// `extends` expression executes at runtime.
			name: "class extends",
			source: `
export {};
namespace N { export class Base {} }
function f() {
	const N = { Base: class {} };
	class C extends N.Base {}
	}`,
		},
		{
			// A type query names the runtime value even though the query itself
			// is type syntax.
			name: "type query",
			source: `
export {};
namespace N { export const value = 1; }
function f() {
	const N = { value: 1 };
	type T = typeof N.value;
}`,
		},
		{
			// An arbitrary expression inside `implements` is still a value use;
			// only a pure dotted entity name acts as a namespace qualifier.
			name: "call expression in implements",
			source: `
export {};
namespace N { export interface T {} }
function f() {
	function N() { return { T: class {} }; }
	class C implements N().T {}
}`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			sourceFile, refs := newBoundRefStore(t, "/value-qualifier.ts", core.ScriptKindTS, test.source)
			occurrences := identifiers(sourceFile.AsNode(), "N")
			if len(occurrences) != 3 {
				t.Fatalf("identifier occurrences = %d, want 3", len(occurrences))
			}
			namespace := occurrences[0].Parent.Symbol()
			localValue := occurrences[1].Parent.Symbol()
			use := occurrences[2]
			if namespace == nil || localValue == nil {
				t.Fatal("declaration identifier has no bound symbol")
			}
			if got := refs.Resolve(use); got != localValue {
				t.Fatalf("Resolve(value qualifier) = %v, want local value %v", got, localValue)
			}
			if got := refs.References(localValue); len(got) != 1 || got[0] != use {
				t.Fatalf("References(local value) = %v, want [%v]", got, use)
			}
			if got := refs.References(namespace); len(got) != 0 {
				t.Fatalf("References(namespace) = %v, want none", got)
			}
		})
	}
}

func TestRefStoreTypeOnlyHeritageQualifierCheckerFallbackRespectsMeaning(t *testing.T) {
	// The binder cannot see namespaces declared in lib files. Its namespace
	// lookup must fall back to a meaning-aware checker lookup rather than let
	// GetSymbolAtLocation select the same-named local value.
	sourceFile, refs, done := newCheckedRefStore(t, `
export {};
function f() {
	let Intl = 0;
	class C implements Intl.CollatorOptions {}
}`)
	defer done()

	occurrences := identifiers(sourceFile.AsNode(), "Intl")
	if len(occurrences) != 2 {
		t.Fatalf("identifier occurrences = %d, want 2", len(occurrences))
	}
	localValue := occurrences[0].Parent.Symbol()
	use := occurrences[1]
	if localValue == nil {
		t.Fatal("local declaration identifier has no bound symbol")
	}
	target := refs.Resolve(use)
	if target == nil || target == localValue {
		t.Fatalf("Resolve(heritage qualifier) = %v, want the global Intl namespace", target)
	}
	if target.Flags()&(ast.SymbolFlagsNamespace|ast.SymbolFlagsAlias) == 0 {
		t.Fatalf("resolved checker symbol flags = %v, want a namespace-capable symbol", target.Flags())
	}
	if got := refs.References(target); len(got) != 1 || got[0] != use {
		t.Fatalf("References(global namespace) = %v, want [%v]", got, use)
	}
	if got := refs.References(localValue); len(got) != 0 {
		t.Fatalf("References(local value) = %v, want none", got)
	}
}

func TestRefStoreMergedGlobalSymbolIdentity(t *testing.T) {
	// A global script file's `interface Map` merges with lib.d.ts's `Map`,
	// and the two reference sites below reach that one declaration by
	// different routes: the type reference through the binder scope walk
	// (the file's own locals are the resolver's globals table), the value
	// reference only through the checker fallback, since the local interface
	// carries no value meaning. Both identities must index into one bucket
	// or References returns whichever half matches the queried symbol.
	sourceFile, refs, done := newCheckedRefStore(t,
		"Map;\ntype Alias = Map<string, string>;\ninterface Map<K, V> {}\n")
	defer done()

	occurrences := identifiers(sourceFile.AsNode(), "Map")
	if len(occurrences) != 3 {
		t.Fatalf("expected 3 occurrences of Map, got %d", len(occurrences))
	}
	valueRef, typeRef := occurrences[0], occurrences[1]

	fromChecker := refs.Resolve(valueRef)
	if fromChecker == nil {
		t.Fatal("Resolve(value Map) = nil, want the merged lib.d.ts symbol")
	}
	fromBinder := refs.Resolve(typeRef)
	if fromBinder == nil {
		t.Fatal("Resolve(type Map) = nil, want the file's interface symbol")
	}

	want := []*ast.Node{valueRef, typeRef}
	for _, sym := range []*ast.Symbol{fromChecker, fromBinder} {
		got := refs.References(sym)
		if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("References = %v, want %v (both the value and the type reference)", got, want)
		}
	}
}

func TestRefStoreCheckerFallbackRespectsBodyOnlyParameterBarrier(t *testing.T) {
	t.Run("default parameter reads global undefined past body function", func(t *testing.T) {
		sourceFile, refs, done := newCheckedRefStore(t, `
export function f(x = undefined < 5) {
	function undefined() {}
	return x;
}`)
		defer done()

		occurrences := identifiers(sourceFile.AsNode(), "undefined")
		if len(occurrences) != 2 {
			t.Fatalf("expected 2 occurrences of undefined, got %d", len(occurrences))
		}
		paramRef, bodyDecl := occurrences[0], occurrences[1]
		bodySym := bodyDecl.Parent.Symbol()
		if bodySym == nil {
			t.Fatal("body declaration has no bound symbol")
		}

		target := refs.Resolve(paramRef)
		if target == nil {
			t.Fatal("Resolve(param undefined) = nil, want global undefined symbol")
		}
		if target == bodySym || utils.IsValueSymbolDeclaredInFile(target, sourceFile) {
			t.Fatalf("Resolve(param undefined) = %v, want global symbol rather than body function %v", target, bodySym)
		}
		if got := refs.References(bodySym); len(got) != 0 {
			t.Fatalf("References(body function) = %v, want none", got)
		}
		if got := refs.References(target); !slices.Equal(got, []*ast.Node{paramRef}) {
			t.Fatalf("References(global undefined) = %v, want [%v]", got, paramRef)
		}
	})

	t.Run("default parameter reads lib global past body function and merges with outer use", func(t *testing.T) {
		sourceFile, refs, done := newCheckedRefStore(t, `
window;
export function f(x = window) {
	function window() {}
	return x;
}`)
		defer done()

		occurrences := identifiers(sourceFile.AsNode(), "window")
		if len(occurrences) != 3 {
			t.Fatalf("expected 3 occurrences of window, got %d", len(occurrences))
		}
		outerRef, paramRef, bodyDecl := occurrences[0], occurrences[1], occurrences[2]
		bodySym := bodyDecl.Parent.Symbol()
		outerSym := refs.Resolve(outerRef)
		if outerSym == nil || bodySym == nil {
			t.Fatalf("missing expected symbols: outer=%v body=%v", outerSym, bodySym)
		}

		if got := refs.Resolve(paramRef); got != outerSym {
			t.Fatalf("Resolve(param window) = %v, want global window %v", got, outerSym)
		}
		if got := refs.References(bodySym); len(got) != 0 {
			t.Fatalf("References(body function) = %v, want none", got)
		}
		if got := refs.References(outerSym); !slices.Equal(got, []*ast.Node{outerRef, paramRef}) {
			t.Fatalf("References(global window) = %v, want [%v %v]", got, outerRef, paramRef)
		}
	})

	t.Run("default parameter unresolved identifier stays nil past body function", func(t *testing.T) {
		sourceFile, refs, done := newCheckedRefStore(t, `
export function f(x = unknownName) {
	function unknownName() {}
	return x;
}`)
		defer done()

		occurrences := identifiers(sourceFile.AsNode(), "unknownName")
		if len(occurrences) != 2 {
			t.Fatalf("expected 2 occurrences of unknownName, got %d", len(occurrences))
		}
		paramRef, bodyDecl := occurrences[0], occurrences[1]
		bodySym := bodyDecl.Parent.Symbol()
		if got := refs.Resolve(paramRef); got != nil {
			t.Fatalf("Resolve(param unknownName) = %v, want nil", got)
		}
		if got := refs.References(bodySym); len(got) != 0 {
			t.Fatalf("References(body function) = %v, want none", got)
		}
	})

	t.Run("shorthand property in default parameter skips body function", func(t *testing.T) {
		sourceFile, refs, done := newCheckedRefStore(t, `
export function f(x = { window }) {
	function window() {}
	return x;
}`)
		defer done()

		occurrences := identifiers(sourceFile.AsNode(), "window")
		if len(occurrences) != 2 {
			t.Fatalf("expected 2 occurrences of window, got %d", len(occurrences))
		}
		shorthandRef, bodyDecl := occurrences[0], occurrences[1]
		bodySym := bodyDecl.Parent.Symbol()
		target := refs.Resolve(shorthandRef)
		if target == nil || target == bodySym || utils.IsValueSymbolDeclaredInFile(target, sourceFile) {
			t.Fatalf("Resolve(shorthand window) = %v, want global window rather than body function %v", target, bodySym)
		}
		if got := refs.References(bodySym); len(got) != 0 {
			t.Fatalf("References(body function) = %v, want none", got)
		}
	})

	t.Run("nested default parameters skip both body barriers and cross-file declarations", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			source string
			count  int
		}{
			{
				name: "both inner and outer declare body function",
				source: `
export function outer(y = function inner(x = window) { function window() {} return x; }) {
	function window() {}
	return y;
}`,
				count: 3,
			},
			{
				name: "only inner declares body function while outer has large body",
				source: `
export function outer(y = function inner(x = window) { function window() {} return x; }) {
	return y;
}`,
				count: 2,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sourceFile, refs, done := newCheckedRefStore(t, tc.source)
				defer done()

				occurrences := identifiers(sourceFile.AsNode(), "window")
				if len(occurrences) != tc.count {
					t.Fatalf("expected %d occurrences of window, got %d", tc.count, len(occurrences))
				}
				paramRef := occurrences[0]
				target := refs.Resolve(paramRef)
				if target == nil || utils.IsValueSymbolDeclaredInFile(target, sourceFile) {
					t.Fatalf("Resolve(nested param window) = %v, want global window", target)
				}
				for _, decl := range occurrences[1:] {
					bodySym := decl.Parent.Symbol()
					if got := refs.References(bodySym); len(got) != 0 {
						t.Fatalf("References(body function) = %v, want none", got)
					}
				}
			})
		}
	})

	t.Run("named function expression self-binding survives body-only barrier", func(t *testing.T) {
		sourceFile, refs, done := newCheckedRefStore(t, `
export const g = function window(x = window) {
	function window() {}
	return x;
};`)
		defer done()

		occurrences := identifiers(sourceFile.AsNode(), "window")
		if len(occurrences) != 3 {
			t.Fatalf("expected 3 occurrences of window, got %d", len(occurrences))
		}
		fnExprDecl, paramRef, bodyDecl := occurrences[0], occurrences[1], occurrences[2]
		fnExprSym := fnExprDecl.Parent.Symbol()
		bodySym := bodyDecl.Parent.Symbol()
		if got := refs.Resolve(paramRef); got != fnExprSym {
			t.Fatalf("Resolve(param window) = %v, want function expression symbol %v", got, fnExprSym)
		}
		if got := refs.References(bodySym); len(got) != 0 {
			t.Fatalf("References(body function) = %v, want none", got)
		}
	})

	t.Run("same-named parameter still shadows global", func(t *testing.T) {
		sourceFile, refs, done := newCheckedRefStore(t, `
export function f(x = window, window = 1) {
	function window() {}
	return x;
}`)
		defer done()

		occurrences := identifiers(sourceFile.AsNode(), "window")
		if len(occurrences) != 3 {
			t.Fatalf("expected 3 occurrences of window, got %d", len(occurrences))
		}
		paramRef, paramDecl := occurrences[0], occurrences[1]
		paramSym := paramDecl.Parent.Symbol()
		if got := refs.Resolve(paramRef); got != paramSym {
			t.Fatalf("Resolve(param window) = %v, want parameter symbol %v", got, paramSym)
		}
	})

	t.Run("es2019 scope-change default parameter skips body var", func(t *testing.T) {
		tsconfig := `{
  "compilerOptions": {
    "target": "es2019",
    "module": "commonjs",
    "lib": ["es2019", "DOM"],
    "types": []
  },
  "files": ["ref-store-es2019.ts"]
}`
		sourceFile, refs, done := newCheckedRefStoreWithFile(t, "ref-store-es2019.ts", `
export function f(a: any, x = a ?? undefined) {
	var undefined = 1;
	return x;
}`, tsconfig)
		defer done()

		occurrences := identifiers(sourceFile.AsNode(), "undefined")
		if len(occurrences) != 2 {
			t.Fatalf("expected 2 occurrences of undefined, got %d", len(occurrences))
		}
		paramRef, bodyDecl := occurrences[0], occurrences[1]
		bodySym := bodyDecl.Parent.Symbol()
		target := refs.Resolve(paramRef)
		if target == nil || target == bodySym || utils.IsValueSymbolDeclaredInFile(target, sourceFile) {
			t.Fatalf("Resolve(param undefined) = %v, want global undefined rather than body var %v", target, bodySym)
		}
		if got := refs.References(bodySym); len(got) != 0 {
			t.Fatalf("References(body var) = %v, want none", got)
		}
	})
}

func TestRefStoreCheckerFallbackRespectsOtherScopingBarriers(t *testing.T) {
	t.Run("class expression own decorator skips class self-binding", func(t *testing.T) {
		tsconfig := `{
  "compilerOptions": {
    "target": "esnext",
    "module": "commonjs",
    "lib": ["esnext", "DOM"],
    "types": []
  },
  "files": ["ref-store-decorator.ts"]
}`
		sourceFile, refs, done := newCheckedRefStoreWithFile(t, "ref-store-decorator.ts", `
declare function dec(v: any): any;
export const C = @dec(window) class window {};`, tsconfig)
		defer done()

		occurrences := identifiers(sourceFile.AsNode(), "window")
		if len(occurrences) != 2 {
			t.Fatalf("expected 2 occurrences of window, got %d", len(occurrences))
		}
		decRef, classDecl := occurrences[0], occurrences[1]
		classSym := classDecl.Parent.Symbol()
		target := refs.Resolve(decRef)
		if target == nil || target == classSym || utils.IsValueSymbolDeclaredInFile(target, sourceFile) {
			t.Fatalf("Resolve(decorator window) = %v, want global window rather than class %v", target, classSym)
		}
		if got := refs.References(classSym); len(got) != 0 {
			t.Fatalf("References(class expression) = %v, want none", got)
		}
	})

	t.Run("qualified namespace segment in module resolves global", func(t *testing.T) {
		sourceFile, refs, done := newCheckedRefStore(t, `
export {};
namespace window.Inner { export const x = 1; }
window;`)
		defer done()

		occurrences := identifiers(sourceFile.AsNode(), "window")
		if len(occurrences) != 2 {
			t.Fatalf("expected 2 occurrences of window, got %d", len(occurrences))
		}
		nsDecl, useRef := occurrences[0], occurrences[1]
		nsSym := nsDecl.Parent.Symbol()
		target := refs.Resolve(useRef)
		if target == nil || target == nsSym || utils.IsValueSymbolDeclaredInFile(target, sourceFile) {
			t.Fatalf("Resolve(window) = %v, want global window rather than qualified namespace %v", target, nsSym)
		}
	})

	t.Run("qualified namespace segment in script stays nil without global", func(t *testing.T) {
		sourceFile, refs, done := newCheckedRefStore(t, `
namespace OnlyLocalDotted.Inner { export const x = 1; }
OnlyLocalDotted;`)
		defer done()

		occurrences := identifiers(sourceFile.AsNode(), "OnlyLocalDotted")
		if len(occurrences) != 2 {
			t.Fatalf("expected 2 occurrences of OnlyLocalDotted, got %d", len(occurrences))
		}
		if got := refs.Resolve(occurrences[1]); got != nil {
			t.Fatalf("Resolve(OnlyLocalDotted) = %v, want nil", got)
		}
	})

	t.Run("namespace re-export alias skips to global", func(t *testing.T) {
		sourceFile, refs, done := newCheckedRefStore(t, `
export namespace N {
	export { window } from "./mod";
	export const w = window;
}`)
		defer done()

		occurrences := identifiers(sourceFile.AsNode(), "window")
		if len(occurrences) != 2 {
			t.Fatalf("expected 2 occurrences of window, got %d", len(occurrences))
		}
		aliasSpec, useRef := occurrences[0], occurrences[1]
		aliasSym := aliasSpec.Parent.Symbol()
		target := refs.Resolve(useRef)
		if target == nil || target == aliasSym || utils.IsValueSymbolDeclaredInFile(target, sourceFile) {
			t.Fatalf("Resolve(window) = %v, want global window rather than export alias %v", target, aliasSym)
		}
	})

	t.Run("JSDoc import in module resolves global and in script without global stays nil", func(t *testing.T) {
		tsconfig := `{
  "compilerOptions": {
    "target": "esnext",
    "allowJs": true,
    "checkJs": true,
    "lib": ["esnext", "DOM"],
    "types": []
  },
  "files": ["ref-store-jsdoc.js"]
}`
		sourceFile, refs, done := newCheckedRefStoreWithFile(t, "ref-store-jsdoc.js", `
/** @import { window } from "./mod" */
export const w = window;`, tsconfig)
		defer done()

		occurrences := identifiers(sourceFile.AsNode(), "window")
		if len(occurrences) == 0 {
			t.Fatal("expected at least 1 occurrence of window")
		}
		target := refs.Resolve(occurrences[len(occurrences)-1])
		if target == nil || utils.IsValueSymbolDeclaredInFile(target, sourceFile) {
			t.Fatalf("Resolve(window) = %v, want global window", target)
		}

		scriptFile, scriptRefs, scriptDone := newCheckedRefStoreWithFile(t, "ref-store-jsdoc.js", `
/** @import { onlyFromJSDoc } from "./mod" */
onlyFromJSDoc;`, tsconfig)
		defer scriptDone()

		scriptOccurrences := identifiers(scriptFile.AsNode(), "onlyFromJSDoc")
		if len(scriptOccurrences) == 0 {
			t.Fatal("expected at least 1 occurrence of onlyFromJSDoc")
		}
		if got := scriptRefs.Resolve(scriptOccurrences[len(scriptOccurrences)-1]); got != nil {
			t.Fatalf("Resolve(onlyFromJSDoc) = %v, want nil", got)
		}
	})

	t.Run("with statement still blocks checker fallback after barrier", func(t *testing.T) {
		sourceFile, refs, done := newCheckedRefStore(t, `
function f(obj: any) {
	with (obj) {
		function g(x = window) {
			function window() {}
			return x;
		}
	}
}`)
		defer done()

		occurrences := identifiers(sourceFile.AsNode(), "window")
		if len(occurrences) != 2 {
			t.Fatalf("expected 2 occurrences of window, got %d", len(occurrences))
		}
		if got := refs.Resolve(occurrences[0]); got != nil {
			t.Fatalf("Resolve(window inside with) = %v, want nil", got)
		}
	})
}

func TestRefStoreMergedGlobalSymbolIdentityPastParameterBarrier(t *testing.T) {
	sourceFile, refs, done := newCheckedRefStore(t, `
interface Map<K, V> {}
var Map: any;
function f(x = Map) {
	function Map() {}
	return x;
}
type Alias = Map<string, string>;
`)
	defer done()

	occurrences := identifiers(sourceFile.AsNode(), "Map")
	if len(occurrences) != 5 {
		t.Fatalf("expected 5 occurrences of Map, got %d", len(occurrences))
	}
	topDecl, paramRef, bodyDecl, typeRef := occurrences[0], occurrences[2], occurrences[3], occurrences[4]
	topSym := topDecl.Parent.Symbol()
	bodySym := bodyDecl.Parent.Symbol()
	if topSym == nil || bodySym == nil {
		t.Fatalf("missing expected symbols: top=%v body=%v", topSym, bodySym)
	}

	if got := refs.References(bodySym); len(got) != 0 {
		t.Fatalf("References(body function Map) = %v, want none", got)
	}
	want := []*ast.Node{paramRef, typeRef}
	if got := refs.References(topSym); !slices.Equal(got, want) {
		t.Fatalf("References(top-level Map) = %v, want %v", got, want)
	}
}

func TestRefStoreCheckerFallbackFindsNearerCrossFileNamespaceMember(t *testing.T) {
	archive := txtarfs.MustParseFile(t, "testdata/ref_store_cross_file_namespace.txtar")

	t.Run("dotted namespace barrier does not skip merged enclosing namespace", func(t *testing.T) {
		sourceFile, refs, done := newCheckedRefStoreFromFixture(t, archive, "dotted-namespace", "input.ts")
		defer done()

		occurrences := identifiers(sourceFile.AsNode(), "Flag")
		if len(occurrences) != 2 {
			t.Fatalf("expected 2 occurrences of Flag, got %d", len(occurrences))
		}
		flagUse := occurrences[1]
		target := refs.Resolve(flagUse)
		if target == nil {
			t.Fatal("Resolve(Flag) = nil, want Options.Flag from other.d.ts")
		}
		if utils.IsValueSymbolDeclaredInFile(target, sourceFile) {
			t.Fatalf("Resolve(Flag) = %v, want cross-file Options.Flag", target)
		}
		if got := refs.References(target); !slices.Equal(got, []*ast.Node{flagUse}) {
			t.Fatalf("References(Options.Flag) = %v, want [%v]", got, flagUse)
		}
	})

	t.Run("parameter barrier still finds merged enclosing namespace member", func(t *testing.T) {
		sourceFile, refs, done := newCheckedRefStoreFromFixture(t, archive, "parameter-barrier", "input.ts")
		defer done()

		occurrences := identifiers(sourceFile.AsNode(), "Flag")
		if len(occurrences) != 2 {
			t.Fatalf("expected 2 occurrences of Flag, got %d", len(occurrences))
		}
		paramRef, bodyDecl := occurrences[0], occurrences[1]
		bodySym := bodyDecl.Parent.Symbol()
		target := refs.Resolve(paramRef)
		if target == nil || target == bodySym || utils.IsValueSymbolDeclaredInFile(target, sourceFile) {
			t.Fatalf("Resolve(param Flag) = %v, want cross-file Options.Flag rather than body function %v", target, bodySym)
		}
		if got := refs.References(bodySym); len(got) != 0 {
			t.Fatalf("References(body function) = %v, want none", got)
		}
		if got := refs.References(target); !slices.Equal(got, []*ast.Node{paramRef}) {
			t.Fatalf("References(Options.Flag) = %v, want [%v]", got, paramRef)
		}
	})

	t.Run("block-nested namespace barrier still finds merged enclosing namespace member", func(t *testing.T) {
		sourceFile, refs, done := newCheckedRefStoreFromFixture(t, archive, "block-nested-namespace", "input.ts")
		defer done()

		occurrences := identifiers(sourceFile.AsNode(), "Flag")
		if len(occurrences) != 2 {
			t.Fatalf("expected 2 occurrences of Flag, got %d", len(occurrences))
		}
		blockDecl, flagUse := occurrences[0], occurrences[1]
		blockSym := blockDecl.Parent.Symbol()
		target := refs.Resolve(flagUse)
		if target == nil || target == blockSym || utils.IsValueSymbolDeclaredInFile(target, sourceFile) {
			t.Fatalf("Resolve(Flag) = %v, want cross-file Options.Flag rather than block-nested %v", target, blockSym)
		}
		if got := refs.References(blockSym); len(got) != 0 {
			t.Fatalf("References(block-nested Flag) = %v, want none", got)
		}
		if got := refs.References(target); !slices.Equal(got, []*ast.Node{flagUse}) {
			t.Fatalf("References(Options.Flag) = %v, want [%v]", got, flagUse)
		}
	})
}

func TestRefStoreBlockNestedNamespaceDoesNotLeakOutsideBlock(t *testing.T) {
	for _, sourceType := range []string{"module", "script"} {
		t.Run(sourceType, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/block-ns.ts",
				PathKey:  "/block-ns.ts",
			}, `{ namespace Math {} Math(); } Math();
function f() { { namespace JSON {} JSON(); } JSON(); }
switch (x) { case 0: namespace Reflect {} Reflect(); } Reflect();`, core.ScriptKindTS)
			binder.BindSourceFile(sourceFile)
			_, refsInit, _ := ResolveLanguageDefaults(sourceFile.FileName().AsString(), rule.LanguageOptions{SourceType: sourceType})
			refs := NewRefStore(sourceFile, &core.CompilerOptions{}, nil, refsInit)

			for _, name := range []string{"Math", "JSON", "Reflect"} {
				ids := identifiers(sourceFile.AsNode(), name)
				if len(ids) != 3 {
					t.Fatalf("%s: expected 3 identifiers (decl, inner, outer), got %d", name, len(ids))
				}
				innerRef, outerRef := ids[1], ids[2]
				if refs.IsGlobalReference(innerRef) {
					t.Errorf("%s inner reference inside block should be shadowed by block-nested namespace", name)
				}
				if !refs.IsGlobalReference(outerRef) {
					t.Errorf("%s outer reference outside block should remain a global reference", name)
				}
			}
		})
	}

	t.Run("block-nested namespace inside function still resolves outer lexical binding", func(t *testing.T) {
		sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/block-ns-outer.ts",
			PathKey:  "/block-ns-outer.ts",
		}, `const Math = () => {}; function f() { { namespace Math {} } Math(); }`, core.ScriptKindTS)
		binder.BindSourceFile(sourceFile)
		_, refsInit, _ := ResolveLanguageDefaults(sourceFile.FileName().AsString(), rule.LanguageOptions{SourceType: "module"})
		refs := NewRefStore(sourceFile, &core.CompilerOptions{}, nil, refsInit)

		ids := identifiers(sourceFile.AsNode(), "Math")
		if len(ids) != 3 {
			t.Fatalf("expected 3 Math identifiers, got %d", len(ids))
		}
		outerDecl, callRef := ids[0], ids[2]
		if got, want := refs.ResolveInFile(callRef), outerDecl.Parent.Symbol(); got != want {
			t.Fatalf("ResolveInFile(callRef) = %v, want outer const Math %v", got, want)
		}
		if refs.IsGlobalReference(callRef) {
			t.Fatal("outer const Math must still shadow the global")
		}
	})

	t.Run("script-mode TC block-nested namespace does not merge into global References", func(t *testing.T) {
		sourceFile, refs, done := newCheckedRefStore(t, `{ namespace parseInt { export const x = 1; } parseInt = Math; parseInt(); } parseInt("1");`)
		defer done()

		ids := identifiers(sourceFile.AsNode(), "parseInt")
		if len(ids) != 4 {
			t.Fatalf("expected 4 parseInt identifiers, got %d", len(ids))
		}
		declId, writeId, innerCallId, outerCallId := ids[0], ids[1], ids[2], ids[3]
		nsSym := declId.Parent.Symbol()
		if nsSym == nil {
			t.Fatal("block-nested namespace symbol is nil")
		}
		if got := refs.References(nsSym); !slices.Equal(got, []*ast.Node{writeId, innerCallId}) {
			t.Fatalf("References(block-nested parseInt) = %v, want [%v %v] (must not include outer parseInt)", got, writeId, innerCallId)
		}
		if refs.IsGlobalReference(innerCallId) {
			t.Fatal("inner parseInt() should be shadowed by block-nested namespace")
		}
		if !refs.IsGlobalReference(outerCallId) {
			t.Fatal("outer parseInt(\"1\") should remain a global reference")
		}
	})

	t.Run("function expression self-binding and arguments survive block-nested namespace skip", func(t *testing.T) {
		sourceFile, refs := newBoundRefStore(t, "/block-ns-fn-self.ts", core.ScriptKindTS, `export {};
const f = function Math() { { namespace Math {} } Math(); };
const g = function JSON(x = JSON()) { { namespace JSON {} } };
function h() { { namespace arguments {} } return arguments; }`)

		mathIds := identifiers(sourceFile.AsNode(), "Math")
		if len(mathIds) != 3 {
			t.Fatalf("expected 3 Math identifiers, got %d", len(mathIds))
		}
		fnMathSym := mathIds[0].Parent.Symbol()
		if got := refs.ResolveInFile(mathIds[2]); got != fnMathSym {
			t.Fatalf("ResolveInFile(Math() in function Math) = %v, want %v", got, fnMathSym)
		}
		if refs.IsGlobalReference(mathIds[2]) {
			t.Fatal("Math() inside named function expression Math must not be global")
		}

		jsonIds := identifiers(sourceFile.AsNode(), "JSON")
		if len(jsonIds) != 3 {
			t.Fatalf("expected 3 JSON identifiers, got %d", len(jsonIds))
		}
		fnJSONSym := jsonIds[0].Parent.Symbol()
		if got := refs.ResolveInFile(jsonIds[1]); got != fnJSONSym {
			t.Fatalf("ResolveInFile(JSON() in param default of function JSON) = %v, want %v", got, fnJSONSym)
		}
		if refs.IsGlobalReference(jsonIds[1]) {
			t.Fatal("JSON() in param default of named function expression JSON must not be global")
		}

		argIds := identifiers(sourceFile.AsNode(), "arguments")
		if len(argIds) != 2 {
			t.Fatalf("expected 2 arguments identifiers, got %d", len(argIds))
		}
		if got := refs.ResolveInFile(argIds[1]); got == nil {
			t.Fatal("ResolveInFile(arguments) = nil, want implicit arguments symbol")
		}
		if !refs.IsDefinedInFile(argIds[1]) {
			t.Fatal("IsDefinedInFile(arguments) = false, want true")
		}
		if refs.IsGlobalReference(argIds[1]) {
			t.Fatal("IsGlobalReference(arguments) inside function = true, want false")
		}
	})

	t.Run("merged with type-only or dotted namespace still steps past block-nested namespace", func(t *testing.T) {
		tests := []struct {
			name       string
			source     string
			sourceType string
			callIndex  int
		}{
			{
				name:       "module interface merged with block-nested namespace",
				source:     `export {}; interface Math {} { namespace Math {} } Math(); type T = Math;`,
				sourceType: "module",
				callIndex:  2,
			},
			{
				name:       "module type alias merged with block-nested namespace",
				source:     `export {}; type Math = number; { namespace Math {} } Math();`,
				sourceType: "module",
				callIndex:  2,
			},
			{
				name:       "function type parameter merged with block-nested namespace",
				source:     `export {}; function f<Math>() { { namespace Math {} } Math(); }`,
				sourceType: "module",
				callIndex:  2,
			},
			{
				name:       "module dotted namespace merged with block-nested namespace",
				source:     `export {}; namespace Math.Sub {} { namespace Math {} } Math();`,
				sourceType: "module",
				callIndex:  2,
			},
			{
				name:       "script dotted namespace merged with block-nested namespace",
				source:     `namespace Math.Sub {} { namespace Math {} } Math();`,
				sourceType: "script",
				callIndex:  2,
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				sourceFile, refs := newBoundRefStoreWithLanguageOptions(t, "/merged-block-ns.ts", core.ScriptKindTS, tc.source, rule.LanguageOptions{SourceType: tc.sourceType})
				ids := identifiers(sourceFile.AsNode(), "Math")
				if len(ids) <= tc.callIndex {
					t.Fatalf("expected > %d Math identifiers, got %d", tc.callIndex, len(ids))
				}
				if !refs.IsGlobalReference(ids[tc.callIndex]) {
					t.Errorf("Math() call should remain a global reference")
				}
				if len(ids) > tc.callIndex+1 {
					// Type reference `type T = Math` must still resolve to `interface Math`.
					if got := refs.ResolveInFile(ids[tc.callIndex+1]); got == nil {
						t.Errorf("type reference to interface Math should still resolve")
					}
				}
			})
		}
	})

	t.Run("nested statement and loop scopes confine block-nested namespaces", func(t *testing.T) {
		tests := []struct {
			name       string
			source     string
			sourceType string
			wantGlobal bool
		}{
			{"labeled inside block", `{ label: namespace Math {} } Math();`, "module", true},
			{"labeled inside switch case", `switch (1) { case 0: label: namespace Math {} } Math();`, "module", true},
			{"if inside block", `{ if (1) namespace Math {} } Math();`, "module", true},
			{"for-let loop body", `for (let i = 0; i < 1; i++) namespace Math {} Math();`, "module", true},
			{"for-const-in loop body", `for (const k in {}) namespace Math {} Math();`, "module", true},
			{"for-const-of loop body", `for (const k of []) namespace Math {} Math();`, "module", true},
			{"with statement body", `with ({}) namespace Math {} Math();`, "script", true},
			{"with statement object expression", `with (Math()) namespace Math {}`, "script", true},
			{"class static block inner block", `class C { static { { namespace Math {} } Math(); } }`, "module", true},
			{"top-level bare if binds in container", `if (1) namespace Math {} Math();`, "module", false},
			{"top-level for-var binds in container", `for (var i = 0; i < 1; i++) namespace Math {} Math();`, "module", false},
			{"class static block direct body binds in static block", `class C { static { namespace Math {} Math(); } }`, "module", false},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				sourceFile, refs := newBoundRefStoreWithLanguageOptions(t, "/nested-stmt-ns.ts", core.ScriptKindTS, tc.source, rule.LanguageOptions{SourceType: tc.sourceType})
				ids := identifiers(sourceFile.AsNode(), "Math")
				if len(ids) != 2 {
					t.Fatalf("expected 2 Math identifiers, got %d", len(ids))
				}
				callRef := ids[1]
				if tc.name == "with statement object expression" {
					callRef = ids[0]
				}
				if got := refs.IsGlobalReference(callRef); got != tc.wantGlobal {
					t.Errorf("IsGlobalReference(Math) = %v, want %v", got, tc.wantGlobal)
				}
			})
		}
	})

	t.Run("a dotted namespace merged with an interface creates no local value", func(t *testing.T) {
		sf, refs := newBoundRefStore(t, "/dotted-block.ts", core.ScriptKindTS,
			`export {}; interface Math {} { namespace Math.N {} Math(); } Math();`)
		ids := identifiers(sf.AsNode(), "Math")
		if len(ids) != 4 || !refs.IsGlobalReference(ids[2]) || !refs.IsGlobalReference(ids[3]) {
			t.Error("both calls should resolve to the global Math")
		}
	})

	t.Run("skipping a merged export resumes outside the referencing namespace", func(t *testing.T) {
		sf, refs := newBoundRefStore(t, "/merged-block.ts", core.ScriptKindTS, `
export {};
namespace N { export namespace Math { export type T = 1; } }
{
  const Math = () => {};
  namespace N { Math(); }
}
Math();`)
		ids := identifiers(sf.AsNode(), "Math")
		if len(ids) != 4 {
			t.Fatalf("expected 4 Math identifiers, got %d", len(ids))
		}
		if refs.IsGlobalReference(ids[2]) || refs.ResolveInFile(ids[2]) != ids[1].Parent.Symbol() {
			t.Error("the call inside the block should resolve to the block-local Math")
		}
		if !refs.IsGlobalReference(ids[3]) {
			t.Error("the last call should resolve to the global Math")
		}
	})

	t.Run("type-only namespace exports shadow values only in their own declaration", func(t *testing.T) {
		sf, refs := newBoundRefStore(t, "/sibling-ns.ts", core.ScriptKindTS, `
export namespace N { export namespace Array { export type Item = string; } Array(); }
export namespace N { Array(3); type T = Array.Item; }`)
		ids := identifiers(sf.AsNode(), "Array")
		if len(ids) != 4 {
			t.Fatalf("expected 4 Array identifiers, got %d", len(ids))
		}
		if refs.IsGlobalReference(ids[1]) || !refs.IsGlobalReference(ids[2]) {
			t.Error("only the sibling call should resolve to the global Array")
		}
		if refs.ResolveInFile(ids[3]) != ids[0].Parent.Symbol() {
			t.Error("Array.Item should still resolve to the merged namespace export")
		}
	})

	t.Run("same-file merged namespace export and export default survive block-nested namespace skip", func(t *testing.T) {
		sourceFile, refs := newBoundRefStore(t, "/merged-ns-export.ts", core.ScriptKindTS, `namespace Options { export const Math = () => {}; }
namespace Options { { namespace Math {} } Math(); }`)
		ids := identifiers(sourceFile.AsNode(), "Math")
		if len(ids) != 3 {
			t.Fatalf("expected 3 Math identifiers, got %d", len(ids))
		}
		exportSym := ids[0].Parent.Symbol()
		if got := refs.ResolveInFile(ids[2]); got != exportSym {
			t.Fatalf("ResolveInFile(Math()) = %v, want exported Options.Math %v", got, exportSym)
		}
		if refs.IsGlobalReference(ids[2]) {
			t.Fatal("Math() should resolve to merged Options.Math, not global")
		}

		defFile, defRefs := newBoundRefStore(t, "/default-export-ns.ts", core.ScriptKindTS, `export default function Math() {}
{ namespace Math {} }
Math();`)
		defIds := identifiers(defFile.AsNode(), "Math")
		if len(defIds) != 3 {
			t.Fatalf("expected 3 Math identifiers, got %d", len(defIds))
		}
		if defRefs.ResolveInFile(defIds[2]) == nil {
			t.Fatal("ResolveInFile(Math()) = nil, want export default function Math")
		}
		if defRefs.IsGlobalReference(defIds[2]) {
			t.Fatal("Math() should resolve to export default function Math, not global")
		}
	})

	t.Run("exported declarations merged with block-nested instantiated namespace still resolve to export", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			source string
		}{
			{
				name:   "export const with block-nested instantiated namespace",
				source: `export const foo = Math; { namespace foo { export const x = 1; } } foo();`,
			},
			{
				name:   "namespace export const with block-nested instantiated namespace",
				source: `namespace ns { export const foo = Math; { namespace foo { export const x = 1; } } foo(); }`,
			},
			{
				name:   "export default function with block-nested instantiated namespace",
				source: `export default function foo() {} { namespace foo { export const x = 1; } } foo();`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sf, refs := newBoundRefStore(t, "/export-proxy-block-ns.ts", core.ScriptKindTS, tc.source)
				ids := identifiers(sf.AsNode(), "foo")
				if len(ids) != 3 {
					t.Fatalf("expected 3 foo identifiers, got %d", len(ids))
				}
				exportSym := ids[0].Parent.Symbol()
				if exportSym == nil {
					t.Fatal("exported declaration symbol is nil")
				}
				if got := refs.ResolveInFile(ids[2]); got != exportSym {
					t.Fatalf("ResolveInFile(foo()) = %v, want export symbol %v", got, exportSym)
				}
				if got := refs.References(exportSym); !slices.Equal(got, []*ast.Node{ids[2]}) {
					t.Fatalf("References(exportSym) = %v, want [%v]", got, ids[2])
				}
			})
		}
	})

	t.Run("dotted namespace merged with type-only declaration is stepped over", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			source string
		}{
			{
				name:   "module scope",
				source: `export {}; interface Math {} namespace Math.Sub {} Math();`,
			},
			{
				name:   "function scope",
				source: `export {}; function f() { interface Math {} namespace Math.Sub {} Math(); }`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sf, refs := newBoundRefStore(t, "/dotted-merged-type.ts", core.ScriptKindTS, tc.source)
				ids := identifiers(sf.AsNode(), "Math")
				if len(ids) != 3 {
					t.Fatalf("expected 3 Math identifiers, got %d", len(ids))
				}
				if !refs.IsGlobalReference(ids[2]) {
					t.Fatal("Math() should remain a global reference")
				}
			})
		}
	})

	t.Run("value-only function does not keep block-nested namespace visible for namespace lookup", func(t *testing.T) {
		sf, refs := newBoundRefStore(t, "/fn-merged-block-ns.ts", core.ScriptKindTS, `export {}; function Foo() {} { namespace Foo { export type T = number; } } type X = Foo.T;`)
		ids := identifiers(sf.AsNode(), "Foo")
		if len(ids) != 3 {
			t.Fatalf("expected 3 Foo identifiers, got %d", len(ids))
		}
		if got := refs.ResolveInFile(ids[2]); got != nil {
			t.Fatalf("ResolveInFile(Foo in type X = Foo.T) = %v, want nil", got)
		}
	})
}

func TestRefStoreComputedPropertyMemberBarrier(t *testing.T) {
	t.Run("skips own body declarations in computed method name", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			source string
		}{
			{name: "object method const", source: `const obj = { [foo]() { const foo = 1; } };`},
			{name: "class method const", source: `class C { [foo]() { const foo = 1; } }`},
			{name: "getter const", source: `class C { get [foo]() { const foo = 1; } }`},
			{name: "setter const", source: `class C { set [foo](v: any) { const foo = 1; } }`},
			{name: "arrow inside computed key", source: `const obj = { [(() => foo)()]() { const foo = 1; } };`},
			{name: "method parameter", source: `const obj = { [foo](foo: any) {} };`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sf, refs := newBoundRefStore(t, "/computed-key-barrier.ts", core.ScriptKindTS, tc.source)
				ids := identifiers(sf.AsNode(), "foo")
				if len(ids) != 2 {
					t.Fatalf("expected 2 foo identifiers, got %d", len(ids))
				}
				if got := refs.ResolveInFile(ids[0]); got != nil {
					t.Fatalf("ResolveInFile(computed key foo) = %v, want nil", got)
				}
			})
		}
	})

	t.Run("resolves outer declaration past own body declaration", func(t *testing.T) {
		sf, refs := newBoundRefStore(t, "/computed-key-outer.ts", core.ScriptKindTS, `const foo = 1; const obj = { [foo]() { const foo = 2; } };`)
		ids := identifiers(sf.AsNode(), "foo")
		if len(ids) != 3 {
			t.Fatalf("expected 3 foo identifiers, got %d", len(ids))
		}
		outerSym := ids[0].Parent.Symbol()
		if got := refs.ResolveInFile(ids[1]); got != outerSym {
			t.Fatalf("ResolveInFile(computed key foo) = %v, want outer %v", got, outerSym)
		}
	})

	t.Run("preserves declarations nested inside the computed key itself", func(t *testing.T) {
		sf, refs := newBoundRefStore(t, "/computed-key-inner-decl.ts", core.ScriptKindTS, `const obj = { [(() => { const foo = 1; return foo; })()]() { const foo = 2; } };`)
		ids := identifiers(sf.AsNode(), "foo")
		if len(ids) != 3 {
			t.Fatalf("expected 3 foo identifiers, got %d", len(ids))
		}
		innerSym := ids[0].Parent.Symbol()
		if got := refs.ResolveInFile(ids[1]); got != innerSym {
			t.Fatalf("ResolveInFile(inner key foo) = %v, want inner %v", got, innerSym)
		}
	})

	t.Run("skips own implicit arguments and finds outer arguments binding", func(t *testing.T) {
		sf, refs := newBoundRefStore(t, "/computed-key-args-none.ts", core.ScriptKindTS, `class C { [arguments[0]]() {} }`)
		ids := identifiers(sf.AsNode(), "arguments")
		if len(ids) != 1 {
			t.Fatalf("expected 1 arguments identifier, got %d", len(ids))
		}
		if got := refs.ResolveInFile(ids[0]); got != nil {
			t.Fatalf("ResolveInFile(top-level computed key arguments) = %v, want nil", got)
		}

		sfOuter, refsOuter := newBoundRefStore(t, "/computed-key-args-outer.ts", core.ScriptKindTS, `declare const arguments: any; class C { [arguments[0]]() {} }`)
		outerIDs := identifiers(sfOuter.AsNode(), "arguments")
		if len(outerIDs) != 2 {
			t.Fatalf("expected 2 arguments identifiers, got %d", len(outerIDs))
		}
		outerSym := outerIDs[0].Parent.Symbol()
		if got := refsOuter.ResolveInFile(outerIDs[1]); got != outerSym {
			t.Fatalf("ResolveInFile(computed key arguments) = %v, want outer %v", got, outerSym)
		}

		sfInnerFn, refsInnerFn := newBoundRefStore(t, "/computed-key-args-inner-fn.ts", core.ScriptKindTS, `const obj = { [(function() { return arguments[0]; })()]() {} };`)
		innerFnIDs := identifiers(sfInnerFn.AsNode(), "arguments")
		if len(innerFnIDs) != 1 {
			t.Fatalf("expected 1 arguments identifier, got %d", len(innerFnIDs))
		}
		if got := refsInnerFn.ResolveInFile(innerFnIDs[0]); got == nil {
			t.Fatal("ResolveInFile(arguments inside inner function in computed key) = nil, want arguments symbol")
		}
	})
}

func TestRefStoreJSDocImportBeforeAuthoredImportResolvesToAuthoredSymbol(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source string
	}{
		{
			name:   "named import after JSDoc @import",
			source: "/** @import { join } from 'node:path' */\nimport { join } from 'node:path';\njoin('a', 'b');",
		},
		{
			name:   "default import after JSDoc @import",
			source: "/** @import { join } from 'node:path' */\nimport join from 'node:path';\njoin('a', 'b');",
		},
		{
			name:   "namespace import after JSDoc @import",
			source: "/** @import { join } from 'node:path' */\nimport * as join from 'node:path';\njoin('a', 'b');",
		},
		{
			name:   "aliased import after JSDoc @import",
			source: "/** @import { join } from 'node:path' */\nimport { resolve as join } from 'node:path';\njoin('a', 'b');",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sf, refs := newBoundRefStore(t, "/jsdoc-import-collision.js", core.ScriptKindJS, tc.source)
			ids := identifiers(sf.AsNode(), "join")
			if len(ids) != 3 {
				t.Fatalf("expected 3 join identifiers (JSDoc @import, authored import, call), got %d", len(ids))
			}
			jsdocSym := ids[0].Parent.Symbol()
			authoredDecl := ids[1].Parent
			authoredSym := authoredDecl.Symbol()
			use := ids[2]
			if authoredSym == nil {
				t.Fatal("authored import declaration has nil symbol")
			}
			if authoredSym == jsdocSym {
				t.Fatal("expected binder to create a distinct symbol for the colliding authored import")
			}
			if got := refs.ResolveInFile(use); got != authoredSym {
				t.Fatalf("ResolveInFile(join) = %v, want authored import symbol %v", got, authoredSym)
			}
			if got := refs.References(authoredSym); !slices.Equal(got, []*ast.Node{use}) {
				t.Fatalf("References(authoredSym) = %v, want [%v]", got, use)
			}
		})
	}
}

func TestRefStoreConfinedLocalAutoScoping(t *testing.T) {
	findFirstKind := func(root *ast.Node, kind ast.Kind) *ast.Node {
		var found *ast.Node
		var visit func(*ast.Node) bool
		visit = func(n *ast.Node) bool {
			if n.Kind == kind {
				found = n
				return true
			}
			return n.ForEachChild(visit)
		}
		root.ForEachChild(visit)
		return found
	}

	t.Run("catch binding avoids full-file walk and matches full index", func(t *testing.T) {
		source := `
const e = 1;
const a = e + 1;
const b = e + 2;
function helper(e: number) { return e + 3; }
function run() {
  try { work(); } catch (e) { log(e); e = 2; }
}
`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/catch-subtree.ts",
			PathKey:  "/catch-subtree.ts",
		}, source, core.ScriptKindTS)
		binder.BindSourceFile(sf)
		_, refsInit, _ := ResolveLanguageDefaults("/catch-subtree.ts", rule.LanguageOptions{})
		store := &RefStore{
			sourceFile: sf,
			resolver:   binder.NameResolver{CompilerOptions: &core.CompilerOptions{}},
			init:       refsInit,
		}
		catchNode := findFirstKind(sf.AsNode(), ast.KindCatchClause)
		if catchNode == nil {
			t.Fatal("missing CatchClause")
		}
		catchSym := catchNode.AsCatchClause().VariableDeclaration.Symbol()

		// Cold path: References auto-scopes to CatchClause without walking the file.
		coldRefs := store.References(catchSym)
		if store.walked {
			t.Fatal("confined catch binding should not trigger full-file walk")
		}
		if len(coldRefs) != 2 {
			t.Fatalf("cold References = %d refs, want 2", len(coldRefs))
		}
		// Trigger full-file index via top-level `e`, then verify warm path matches exactly.
		topDecl := findFirstKind(sf.AsNode(), ast.KindVariableDeclaration)
		_ = store.References(topDecl.Symbol())
		if !store.walked {
			t.Fatal("top-level binding should trigger full-file walk")
		}
		warmRefs := store.References(catchSym)
		if !slices.Equal(coldRefs, warmRefs) {
			t.Fatalf("cold=%v != warm=%v", coldRefs, warmRefs)
		}
	})

	t.Run("Annex B var redeclaration inside catch keeps outer write on hoisted var symbol", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			source string
		}{
			{
				name:   "function scope",
				source: `function f() { try {} catch (e) { var e = 1; e = 2; } e = 3; }`,
			},
			{
				name:   "script top level",
				source: `try {} catch (e) { var e = 1; e = 2; } e = 3;`,
			},
			{
				name:   "module top level",
				source: `export {}; try {} catch (e) { var e = 1; e = 2; } e = 3;`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sf, refs := newBoundRefStore(t, "/annex-b.js", core.ScriptKindJS, tc.source)
				catchNode := findFirstKind(sf.AsNode(), ast.KindCatchClause)
				catchSym := catchNode.AsCatchClause().VariableDeclaration.Symbol()
				es := identifiers(sf.AsNode(), "e")
				// es: [0]=catch(e), [1]=var e, [2]=e=2 (inside catch), [3]=e=3 (outside catch)
				if len(es) != 4 {
					t.Fatalf("expected 4 e identifiers, got %d", len(es))
				}
				varSym := es[1].Parent.Symbol()
				if catchSym == varSym {
					t.Fatal("expected distinct symbols for catch binding and hoisted var")
				}
				gotCatch := refs.References(catchSym)
				if !slices.Equal(gotCatch, []*ast.Node{es[2]}) {
					t.Fatalf("References(catchSym) = %v, want [%v]", gotCatch, es[2])
				}
				gotVar := refs.References(varSym)
				if !slices.Equal(gotVar, []*ast.Node{es[3]}) {
					t.Fatalf("References(varSym) = %v, want [%v]", gotVar, es[3])
				}
			})
		}
	})

	t.Run("Annex B with TypeChecker agrees between cold auto-scope and warm full index", func(t *testing.T) {
		sf, refs, done := newCheckedRefStore(t, `export const top = 1; export function f() { try {} catch (e) { var e: any = 1; e = 2; } e = 3; }`)
		defer done()
		catchNode := findFirstKind(sf.AsNode(), ast.KindCatchClause)
		catchSym := catchNode.AsCatchClause().VariableDeclaration.Symbol()
		es := identifiers(sf.AsNode(), "e")
		if len(es) != 4 {
			t.Fatalf("expected 4 e identifiers, got %d", len(es))
		}
		cold := refs.References(catchSym)
		if !slices.Equal(cold, []*ast.Node{es[2]}) {
			t.Fatalf("checked cold References(catchSym) = %v, want [%v]", cold, es[2])
		}
		// Force full-file walk via top-level export and compare.
		topSym := identifiers(sf.AsNode(), "top")[0].Parent.Symbol()
		_ = refs.References(topSym)
		varSym := es[1].Parent.Symbol()
		if gotVar := refs.References(varSym); !slices.Equal(gotVar, []*ast.Node{es[3]}) {
			t.Fatalf("checked References(varSym) = %v, want [%v]", gotVar, es[3])
		}
		warm := refs.References(catchSym)
		if !slices.Equal(cold, warm) {
			t.Fatalf("checked cold=%v != warm=%v", cold, warm)
		}
	})

	t.Run("destructured catch default references sibling inside CatchClause", func(t *testing.T) {
		sf, refs := newBoundRefStore(t, "/catch-default.ts", core.ScriptKindTS, `const a = 0; try {} catch ({ a, b = (a = 1) }) { void b; }`)
		as := identifiers(sf.AsNode(), "a")
		if len(as) != 3 {
			t.Fatalf("expected 3 a identifiers, got %d", len(as))
		}
		catchASym := as[1].Parent.Symbol()
		got := refs.References(catchASym)
		if !slices.Equal(got, []*ast.Node{as[2]}) {
			t.Fatalf("References(catch a) = %v, want [%v]", got, as[2])
		}
	})

	t.Run("budget cap transitions repeated confined queries to full index", func(t *testing.T) {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/budget.ts",
			PathKey:  "/budget.ts",
		}, `export function f() { let a; let b; let c; a = 1; b = 2; c = 3; return a + b + c; }`, core.ScriptKindTS)
		binder.BindSourceFile(sf)
		_, refsInit, _ := ResolveLanguageDefaults("/budget.ts", rule.LanguageOptions{})
		store := &RefStore{
			sourceFile: sf,
			resolver:   binder.NameResolver{CompilerOptions: &core.CompilerOptions{}},
			init:       refsInit,
		}
		aSym := identifiers(sf.AsNode(), "a")[0].Parent.Symbol()
		bSym := identifiers(sf.AsNode(), "b")[0].Parent.Symbol()
		cSym := identifiers(sf.AsNode(), "c")[0].Parent.Symbol()

		gotA := store.References(aSym)
		if store.walked {
			t.Fatal("first subtree walk within file budget should not materialize full index")
		}
		gotB := store.References(bSym)
		if !store.walked {
			t.Fatal("second full-function subtree walk exceeding file budget should transition to full index")
		}
		gotC := store.References(cSym)
		if len(gotA) != 2 || len(gotB) != 2 || len(gotC) != 2 {
			t.Fatalf("ref counts = (%d, %d, %d), want (2, 2, 2)", len(gotA), len(gotB), len(gotC))
		}
	})

	t.Run("auto-scoping avoids full-file walk for confined local bindings", func(t *testing.T) {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/auto-scope.ts",
			PathKey:  "/auto-scope.ts",
		}, `
const top = 1;
const filler1 = top + 1;
const filler2 = top + 2;
export function run() {
  if (filler1 > 0) {
    let local = 0;
    local = 1;
    console.log(local);
  }
  if (filler2 > 0) {
    var hoisted = 0;
  }
  return hoisted;
}
`, core.ScriptKindTS)
		binder.BindSourceFile(sf)
		_, refsInit, _ := ResolveLanguageDefaults("/auto-scope.ts", rule.LanguageOptions{})
		store := &RefStore{
			sourceFile: sf,
			resolver:   binder.NameResolver{CompilerOptions: &core.CompilerOptions{}},
			init:       refsInit,
		}
		localIDs := identifiers(sf.AsNode(), "local")
		localSym := localIDs[0].Parent.Symbol()
		gotLocal := store.References(localSym)
		if store.walked {
			t.Fatal("confined block-scoped let should not trigger full-file walk")
		}
		if !slices.Equal(gotLocal, []*ast.Node{localIDs[1], localIDs[2]}) {
			t.Fatalf("References(local) = %v, want [%v, %v]", gotLocal, localIDs[1], localIDs[2])
		}
		hoistedIDs := identifiers(sf.AsNode(), "hoisted")
		hoistedSym := hoistedIDs[0].Parent.Symbol()
		gotHoisted := store.References(hoistedSym)
		if store.walked {
			t.Fatal("confined function-scoped var should not trigger full-file walk")
		}
		if !slices.Equal(gotHoisted, []*ast.Node{hoistedIDs[1]}) {
			t.Fatalf("References(hoisted) = %v, want [%v]", gotHoisted, hoistedIDs[1])
		}
	})

	t.Run("memoizes confined lookups and stays clean across full-walk transition", func(t *testing.T) {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/confined-memo.ts",
			PathKey:  "/confined-memo.ts",
		}, `
export const top = 1;
export function first() {
  let shared = 1;
  shared += 2;
  return shared + top;
}
export function second() {
  let shared = 10;
  return shared;
}
`, core.ScriptKindTS)
		binder.BindSourceFile(sf)
		_, refsInit, _ := ResolveLanguageDefaults("/confined-memo.ts", rule.LanguageOptions{})
		store := &RefStore{
			sourceFile: sf,
			resolver:   binder.NameResolver{CompilerOptions: &core.CompilerOptions{}},
			init:       refsInit,
		}
		sharedIDs := identifiers(sf.AsNode(), "shared")
		if len(sharedIDs) != 5 {
			t.Fatalf("expected 5 shared identifiers, got %d", len(sharedIDs))
		}
		firstSym := sharedIDs[0].Parent.Symbol()
		secondSym := sharedIDs[3].Parent.Symbol()
		topSym := identifiers(sf.AsNode(), "top")[0].Parent.Symbol()

		gotFirst1 := store.References(firstSym)
		walkedAfterFirst := store.subtreeWalked
		if store.walked {
			t.Fatal("first confined lookup must not trigger full walk")
		}
		// Repeat lookup many times — must reuse memo without growing subtreeWalked or triggering full walk.
		for range 10 {
			gotRepeat := store.References(firstSym)
			if !slices.Equal(gotRepeat, gotFirst1) {
				t.Fatalf("repeated confined lookup = %v, want %v", gotRepeat, gotFirst1)
			}
			if store.subtreeWalked != walkedAfterFirst || store.walked {
				t.Fatalf("repeated confined lookup re-walked subtree: walked=%v subtreeWalked=%d (want %d)",
					store.walked, store.subtreeWalked, walkedAfterFirst)
			}
		}

		// Now trigger full walk via top-level symbol, then query both same-named locals.
		gotTop := store.References(topSym)
		if !store.walked || len(gotTop) != 1 {
			t.Fatalf("expected full walk with 1 top ref, got walked=%v refs=%d", store.walked, len(gotTop))
		}
		gotSecond := store.References(secondSym)
		if !slices.Equal(gotSecond, []*ast.Node{sharedIDs[4]}) {
			t.Fatalf("References(second shared) = %v, want [%v]", gotSecond, sharedIDs[4])
		}
		gotFirstAfterWalk := store.References(firstSym)
		if !slices.Equal(gotFirstAfterWalk, []*ast.Node{sharedIDs[1], sharedIDs[2]}) {
			t.Fatalf("References(first shared after full walk) = %v, want [%v, %v]",
				gotFirstAfterWalk, sharedIDs[1], sharedIDs[2])
		}
	})

	t.Run("IsGlobalNameReference skips authoredImports allocation for unbound names", func(t *testing.T) {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/no-imports.ts",
			PathKey:  "/no-imports.ts",
		}, `
export const a = 1;
export const b = 2;
export function run() { return console.log(a + b); }
`, core.ScriptKindTS)
		binder.BindSourceFile(sf)
		_, refsInit, _ := ResolveLanguageDefaults("/no-imports.ts", rule.LanguageOptions{})
		store := &RefStore{
			sourceFile: sf,
			resolver:   binder.NameResolver{CompilerOptions: &core.CompilerOptions{}},
			init:       refsInit,
		}
		consoleID := identifiers(sf.AsNode(), "console")[0]
		if !store.IsGlobalNameReference(consoleID, "console", ast.SymbolFlagsValue) {
			t.Fatal("expected console to be a global reference")
		}
		if store.authoredImports != nil {
			t.Fatal("expected authoredImports map to remain nil when name is absent from file locals/exports")
		}
	})

	t.Run("IsGlobalNameReference still detects export import equals binding", func(t *testing.T) {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/export-import-eq.ts",
			PathKey:  "/export-import-eq.ts",
		}, `
namespace NS { export const Item = 1; }
export import ExpEq = NS.Item;
export const use = ExpEq;
`, core.ScriptKindTS)
		binder.BindSourceFile(sf)
		_, refsInit, _ := ResolveLanguageDefaults("/export-import-eq.ts", rule.LanguageOptions{})
		store := &RefStore{
			sourceFile: sf,
			resolver:   binder.NameResolver{CompilerOptions: &core.CompilerOptions{}},
			init:       refsInit,
		}
		useID := identifiers(sf.AsNode(), "ExpEq")[1]
		if store.IsGlobalNameReference(useID, "ExpEq", ast.SymbolFlagsValue) {
			t.Fatal("export import equals binding must not be reported as a global reference")
		}
	})
}

func BenchmarkRefStoreCatchSubtree(b *testing.B) {
	var sb strings.Builder
	for i := range 250 {
		fmt.Fprintf(&sb, "export function fn%d(e: number, x: number) { const v = e + x; return v * 2 + e; }\n", i)
	}
	sb.WriteString("export function target() { try { fn0(1, 2); } catch (e) { console.error(e); } }\n")
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/bench-catch.ts",
		PathKey:  "/bench-catch.ts",
	}, sb.String(), core.ScriptKindTS)
	binder.BindSourceFile(sf)
	_, refsInit, _ := ResolveLanguageDefaults("/bench-catch.ts", rule.LanguageOptions{})
	var catchNode *ast.Node
	var findCatch func(*ast.Node) bool
	findCatch = func(n *ast.Node) bool {
		if n.Kind == ast.KindCatchClause {
			catchNode = n
			return true
		}
		return n.ForEachChild(findCatch)
	}
	sf.AsNode().ForEachChild(findCatch)
	catchSym := catchNode.AsCatchClause().VariableDeclaration.Symbol()

	b.Run("References_auto_scoped_cold", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			refs := NewRefStore(sf, &core.CompilerOptions{}, nil, refsInit)
			_ = refs.References(catchSym)
		}
	})

	b.Run("References_full_index_warm", func(b *testing.B) {
		topSym := sf.Statements.Nodes[0].Symbol()
		b.ReportAllocs()
		for b.Loop() {
			refs := NewRefStore(sf, &core.CompilerOptions{}, nil, refsInit)
			_ = refs.References(topSym)
			_ = refs.References(catchSym)
		}
	})
}
