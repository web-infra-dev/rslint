package typescriptutil

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

type compiledTypesFixture struct {
	typeChecker   *checker.Checker
	sourceProgram *program.Program
	typesByName   map[string]*checker.Type
	release       func()
}

func compileTypesFixture(tb testing.TB, files map[string]string, entryFile string) compiledTypesFixture {
	tb.Helper()
	rootDir := fixtures.GetRootDir()
	virtualFiles := make(map[string]string, len(files))
	for name, content := range files {
		virtualFiles[tspath.ResolvePath(rootDir.Dir, name)] = content
	}
	fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
	host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
	compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
	if err != nil {
		tb.Fatalf("failed to create program: %v", err)
	}
	sourceFile := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, entryFile)))
	if sourceFile == nil {
		tb.Fatalf("failed to resolve entry file: %s", entryFile)
	}
	lintProgram := program.NewFromCompiler(compilerProgram)
	tc, release := compilerProgram.GetTypeCheckerForFile(tb.Context(), sourceFile)

	typesByName := make(map[string]*checker.Type)
	for _, stmt := range sourceFile.Statements.Nodes {
		switch stmt.Kind {
		case ast.KindTypeAliasDeclaration:
			decl := stmt.AsTypeAliasDeclaration()
			if decl != nil && decl.Name() != nil && decl.Type != nil {
				typesByName[decl.Name().Text()] = tc.GetTypeFromTypeNode(decl.Type)
			}
		case ast.KindInterfaceDeclaration:
			decl := stmt.AsInterfaceDeclaration()
			if decl != nil && decl.Name() != nil {
				if sym := tc.GetSymbolAtLocation(decl.Name()); sym != nil {
					typesByName[decl.Name().Text()] = tc.GetDeclaredTypeOfSymbol(sym)
				}
			}
		}
	}

	return compiledTypesFixture{
		typeChecker:   tc,
		sourceProgram: lintProgram,
		typesByName:   typesByName,
		release:       release,
	}
}

// referenceIsTypeReadonly implements the baseline uncached traversal (with
// GetPropertyOfType / GetTypeOfPropertyOfType re-lookups) as a ground-truth oracle.
func referenceIsTypeReadonly(
	typeChecker *checker.Checker,
	t *checker.Type,
	options ReadonlynessOptions,
	sourceProgram *program.Program,
	seen map[*checker.Type]struct{},
) readonlyness {
	if t == nil {
		return readonlynessMutable
	}
	seen[t] = struct{}{}

	if alias := checker.Type_alias(t); alias != nil && alias.Symbol() != nil {
		aliasName := alias.Symbol().Name()
		for _, specifier := range options.Allow {
			if utils.Some(specifier.Name, func(name string) bool { return name == aliasName }) {
				return readonlynessReadonly
			}
		}
	}
	if typeutil.TypeMatchesSomeSpecifier(t, options.Allow, nil, sourceProgram) {
		return readonlynessReadonly
	}

	flags := checker.Type_flags(t)
	if flags&checker.TypeFlagsUnion != 0 {
		for _, part := range t.Types() {
			if _, ok := seen[part]; ok {
				continue
			}
			if referenceIsTypeReadonly(typeChecker, part, options, sourceProgram, seen) != readonlynessReadonly {
				return readonlynessMutable
			}
		}
		return readonlynessReadonly
	}

	if flags&checker.TypeFlagsIntersection != 0 {
		parts := t.Types()
		containsArrayOrTuple := utils.Some(parts, func(part *checker.Type) bool {
			return typeChecker.IsArrayType(part) || checker.IsTupleType(part)
		})
		if containsArrayOrTuple {
			for _, part := range parts {
				if _, ok := seen[part]; ok {
					continue
				}
				if referenceIsTypeReadonly(typeChecker, part, options, sourceProgram, seen) != readonlynessReadonly {
					return readonlynessMutable
				}
			}
			return readonlynessReadonly
		}
		return referenceIsReadonlyObject(typeChecker, t, options, sourceProgram, seen)
	}

	if flags&checker.TypeFlagsConditional != 0 {
		conditional := t.AsConditionalType()
		root := checker.ConditionalType_root(conditional)
		node := checker.ConditionalRoot_node(root)
		for _, part := range []*checker.Type{
			typeChecker.GetTypeFromTypeNode(node.TrueType),
			typeChecker.GetTypeFromTypeNode(node.FalseType),
		} {
			if _, ok := seen[part]; ok {
				continue
			}
			if referenceIsTypeReadonly(typeChecker, part, options, sourceProgram, seen) != readonlynessReadonly {
				return readonlynessMutable
			}
		}
		return readonlynessReadonly
	}

	if flags&checker.TypeFlagsObject == 0 {
		return readonlynessReadonly
	}

	if len(typeChecker.GetSignaturesOfType(t, checker.SignatureKindCall)) > 0 &&
		len(typeChecker.GetPropertiesOfType(t)) == 0 {
		return readonlynessReadonly
	}

	if typeChecker.IsArrayType(t) {
		if symbol := checker.Type_symbol(t); symbol != nil && symbol.Name() == "Array" {
			return readonlynessMutable
		}
		for _, argument := range typeChecker.GetTypeArguments(t) {
			if _, ok := seen[argument]; ok {
				continue
			}
			if referenceIsTypeReadonly(typeChecker, argument, options, sourceProgram, seen) == readonlynessMutable {
				return readonlynessMutable
			}
		}
		return readonlynessReadonly
	}
	if checker.IsTupleType(t) {
		if !t.TargetTupleType().IsReadonly() {
			return readonlynessMutable
		}
		for _, argument := range typeChecker.GetTypeArguments(t) {
			if _, ok := seen[argument]; ok {
				continue
			}
			if referenceIsTypeReadonly(typeChecker, argument, options, sourceProgram, seen) == readonlynessMutable {
				return readonlynessMutable
			}
		}
		return readonlynessReadonly
	}

	return referenceIsReadonlyObject(typeChecker, t, options, sourceProgram, seen)
}

func referenceIsReadonlyObject(
	typeChecker *checker.Checker,
	t *checker.Type,
	options ReadonlynessOptions,
	sourceProgram *program.Program,
	seen map[*checker.Type]struct{},
) readonlyness {
	properties := typeChecker.GetPropertiesOfType(t)
	for _, property := range properties {
		if options.TreatMethodsAsReadonly && isMethodProperty(property) {
			continue
		}
		if isPrivateProperty(property) {
			continue
		}
		if !isPropertyReadonly(typeChecker, t, property.Name()) {
			return readonlynessMutable
		}
	}
	for _, property := range properties {
		if isPrivateProperty(property) {
			continue
		}
		if strings.HasPrefix(property.Name(), ast.InternalSymbolNamePrefix+"@") {
			continue
		}
		propertyType := typeChecker.GetTypeOfPropertyOfType(t, property.Name())
		if propertyType == nil {
			return readonlynessMutable
		}
		if _, ok := seen[propertyType]; ok {
			continue
		}
		if referenceIsTypeReadonly(typeChecker, propertyType, options, sourceProgram, seen) == readonlynessMutable {
			return readonlynessMutable
		}
	}
	for _, indexInfo := range typeChecker.GetIndexInfosOfType(t) {
		keyFlags := checker.Type_flags(indexInfo.KeyType())
		if keyFlags&(checker.TypeFlagsString|checker.TypeFlagsNumber) == 0 {
			continue
		}
		if !indexInfo.IsReadonly() {
			return readonlynessMutable
		}
		indexType := indexInfo.ValueType()
		if indexType == t {
			continue
		}
		if _, ok := seen[indexType]; ok {
			continue
		}
		if referenceIsTypeReadonly(typeChecker, indexType, options, sourceProgram, seen) == readonlynessMutable {
			return readonlynessMutable
		}
	}
	return readonlynessReadonly
}

func buildCyclicDiamondCode(depth int, poisonRoot bool) string {
	var sb strings.Builder
	for i := range depth {
		fmt.Fprintf(&sb, "interface L%d {\n  readonly left: A%d;\n  readonly right: B%d;\n", i, i, i)
		if i == 0 && poisonRoot {
			sb.WriteString("  readonly z_bad: string[];\n")
		}
		sb.WriteString("}\n")
		next := fmt.Sprintf("L%d", i+1)
		if i == depth-1 {
			next = "L0"
		}
		fmt.Fprintf(&sb, "interface A%d { readonly next: %s; readonly tuple: readonly [string, %s]; }\n", i, next, next)
		fmt.Fprintf(&sb, "interface B%d { readonly next: %s; readonly union: %s | number; }\n", i, next, next)
	}
	return sb.String()
}

func TestIsTypeReadonlyCycleSafeMemoization(t *testing.T) {
	t.Parallel()

	t.Run("open-scc-poisoned-ancestor-does-not-pollute-memo", func(t *testing.T) {
		t.Parallel()
		const code = `
interface A {
  readonly b: B;
  readonly d2: D2;
  readonly z_bad: { mutable: string };
}
interface B {
  readonly a: A;
  readonly c: C;
}
interface C {
  readonly b: B;
}
interface D2 {
  readonly c: C;
}
interface CleanCycleA {
  readonly next: CleanCycleB;
}
interface CleanCycleB {
  readonly next: CleanCycleA | readonly CleanCycleB[];
}
`
		fixture := compileTypesFixture(t, map[string]string{"main.ts": code}, "main.ts")
		defer fixture.release()

		orders := [][]string{
			{"A", "B", "C", "D2", "CleanCycleA", "CleanCycleB"},
			{"B", "C", "D2", "A", "CleanCycleB", "CleanCycleA"},
			{"C", "D2", "B", "A", "CleanCycleA", "CleanCycleB"},
			{"D2", "A", "C", "B", "CleanCycleB", "CleanCycleA"},
		}
		want := map[string]bool{
			"A":           false,
			"B":           false,
			"C":           false,
			"D2":          false,
			"CleanCycleA": true,
			"CleanCycleB": true,
		}

		for _, order := range orders {
			shared := newTypeReadonlyChecker(fixture.typeChecker, ReadonlynessOptions{}, fixture.sourceProgram)
			for _, name := range order {
				typ := fixture.typesByName[name]
				if typ == nil {
					t.Fatalf("missing type %s", name)
				}
				if got := IsTypeReadonly(fixture.typeChecker, typ, ReadonlynessOptions{}, fixture.sourceProgram); got != want[name] {
					t.Fatalf("IsTypeReadonly(%s) = %v, want %v", name, got, want[name])
				}
				if got := shared.check(typ) == readonlynessReadonly; got != want[name] {
					t.Fatalf("shared.check(%s) in order %v = %v, want %v", name, order, got, want[name])
				}
			}
		}
	})

	t.Run("deep-diamond-inside-cycle-readonly-and-poisoned", func(t *testing.T) {
		t.Parallel()
		for _, poisoned := range []bool{false, true} {
			code := buildCyclicDiamondCode(22, poisoned)
			fixture := compileTypesFixture(t, map[string]string{"main.ts": code}, "main.ts")
			want := !poisoned
			shared := newTypeReadonlyChecker(fixture.typeChecker, ReadonlynessOptions{}, fixture.sourceProgram)
			for i := range 22 {
				name := fmt.Sprintf("L%d", i)
				typ := fixture.typesByName[name]
				if got := IsTypeReadonly(fixture.typeChecker, typ, ReadonlynessOptions{}, fixture.sourceProgram); got != want {
					fixture.release()
					t.Fatalf("poisoned=%v IsTypeReadonly(%s) = %v, want %v", poisoned, name, got, want)
				}
				if got := shared.check(typ) == readonlynessReadonly; got != want {
					fixture.release()
					t.Fatalf("poisoned=%v shared.check(%s) = %v, want %v", poisoned, name, got, want)
				}
			}
			fixture.release()
		}
	})

	t.Run("value-module-export-type-star-and-mapped-modifiers", func(t *testing.T) {
		t.Parallel()
		files := map[string]string{
			"types.ts": `
export const value = 1;
`,
			"mod.ts": `
export type * from './types';
export const count = 1;
`,
			"main.ts": `
import * as Mod from './mod';
type ModType = typeof Mod;
interface Base {
  readonly keep: string;
  method(): void;
}
type Remapped = { [K in keyof Base as ` + "`re_${K & string}`" + `]: Base[K] };
type ExplicitPlus = { +readonly [K in keyof Base as ` + "`re_${K & string}`" + `]: Base[K] };
type Filtered = { [K in keyof Base as K extends 'keep' ? K : never]: Base[K] };
`,
		}
		fixture := compileTypesFixture(t, files, "main.ts")
		defer fixture.release()

		for _, tc := range []struct {
			name        string
			treatMethod bool
		}{
			{"ModType", false},
			{"Remapped", false},
			{"ExplicitPlus", false},
			{"Filtered", false},
			{"Base", false},
			{"Base", true},
		} {
			opts := ReadonlynessOptions{TreatMethodsAsReadonly: tc.treatMethod}
			typ := fixture.typesByName[tc.name]
			if typ == nil {
				t.Fatalf("missing type %s", tc.name)
			}
			want := referenceIsTypeReadonly(fixture.typeChecker, typ, opts, fixture.sourceProgram, make(map[*checker.Type]struct{})) == readonlynessReadonly
			got := IsTypeReadonly(fixture.typeChecker, typ, opts, fixture.sourceProgram)
			if got != want {
				t.Fatalf("%s (treatMethods=%v): got %v, want %v", tc.name, tc.treatMethod, got, want)
			}
		}
	})

	t.Run("allowlist-root-miss-and-child-hit", func(t *testing.T) {
		t.Parallel()
		const code = `
interface Left { a: number }
interface Right { b: string }
interface ReadonlyRight { readonly b: string }
interface AllowedLeaf { mutable: string[] }
type Both = Left & Right;
type AllowedBoth = Left & Right;
type UnionWithAllowed = AllowedLeaf | ReadonlyRight;
type ReadonlyArrayOfAllowed = readonly AllowedLeaf[];
interface ObjectWithAllowed { readonly leaf: AllowedLeaf }
`
		fixture := compileTypesFixture(t, map[string]string{"main.ts": code}, "main.ts")
		defer fixture.release()

		opts := ReadonlynessOptions{
			Allow: typeutil.ParseTypeOrValueSpecifiers([]any{"AllowedBoth", "AllowedLeaf"}),
		}
		for _, name := range []string{
			"Both",
			"AllowedBoth",
			"UnionWithAllowed",
			"ReadonlyArrayOfAllowed",
			"ObjectWithAllowed",
		} {
			typ := fixture.typesByName[name]
			if typ == nil {
				t.Fatalf("missing type %s", name)
			}
			want := referenceIsTypeReadonly(fixture.typeChecker, typ, opts, fixture.sourceProgram, make(map[*checker.Type]struct{})) == readonlynessReadonly
			got := IsTypeReadonly(fixture.typeChecker, typ, opts, fixture.sourceProgram)
			if got != want {
				t.Fatalf("%s: got %v, want %v", name, got, want)
			}
		}
	})
}

func generateRandomCyclicTypeGraph(seed uint64, nodeCount int) (string, []string) {
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	var sb strings.Builder
	names := make([]string, nodeCount)
	for i := range nodeCount {
		names[i] = fmt.Sprintf("T%d", i)
	}

	refExpr := func(selfIdx int) string {
		switch rng.IntN(10) {
		case 0:
			return "string"
		case 1:
			return "number"
		case 2:
			return "string[]"
		case 3:
			return fmt.Sprintf("readonly %s[]", names[rng.IntN(nodeCount)])
		case 4:
			return fmt.Sprintf("readonly [%s, %s]", names[rng.IntN(nodeCount)], names[rng.IntN(nodeCount)])
		case 5:
			return fmt.Sprintf("[%s]", names[rng.IntN(nodeCount)])
		case 6:
			return fmt.Sprintf("Readonly<%s>", names[rng.IntN(nodeCount)])
		default:
			target := rng.IntN(nodeCount)
			if target == selfIdx && nodeCount > 1 {
				target = (target + 1) % nodeCount
			}
			return names[target]
		}
	}

	// Use interfaces for object nodes so arbitrary mutual recursion is always legal TypeScript,
	// and wrap half of the nodes in union/intersection/object type aliases referencing interfaces.
	ifaceCount := max(2, nodeCount*2/3)
	for i := range ifaceCount {
		fmt.Fprintf(&sb, "interface %s {\n", names[i])
		propCount := 1 + rng.IntN(3)
		for p := range propCount {
			ro := "readonly "
			if rng.IntN(6) == 0 {
				ro = ""
			}
			if rng.IntN(8) == 0 {
				fmt.Fprintf(&sb, "  m%d(): void;\n", p)
			} else {
				fmt.Fprintf(&sb, "  %sp%d: %s;\n", ro, p, refExpr(i))
			}
		}
		if rng.IntN(5) == 0 {
			ro := "readonly "
			if rng.IntN(3) == 0 {
				ro = ""
			}
			target := names[rng.IntN(ifaceCount)]
			fmt.Fprintf(&sb, "  %s[key: string]: unknown;\n", ro)
			_ = target
		}
		sb.WriteString("}\n")
	}

	for i := ifaceCount; i < nodeCount; i++ {
		a := names[rng.IntN(ifaceCount)]
		b := names[rng.IntN(ifaceCount)]
		switch rng.IntN(3) {
		case 0:
			fmt.Fprintf(&sb, "type %s = %s | %s | null;\n", names[i], a, b)
		case 1:
			fmt.Fprintf(&sb, "type %s = %s & { readonly tag%d: %s };\n", names[i], a, i, b)
		default:
			fmt.Fprintf(&sb, "type %s = readonly [%s, Readonly<%s>];\n", names[i], a, b)
		}
	}
	return sb.String(), names
}

func TestIsTypeReadonlyRandomizedCyclicParity(t *testing.T) {
	t.Parallel()

	for seed := range uint64(20) {
		code, names := generateRandomCyclicTypeGraph(seed, 14)
		fixture := compileTypesFixture(t, map[string]string{"main.ts": code}, "main.ts")

		for _, treatMethods := range []bool{false, true} {
			opts := ReadonlynessOptions{TreatMethodsAsReadonly: treatMethods}
			forwardChecker := newTypeReadonlyChecker(fixture.typeChecker, opts, fixture.sourceProgram)
			reverseChecker := newTypeReadonlyChecker(fixture.typeChecker, opts, fixture.sourceProgram)

			expected := make([]bool, len(names))
			for i, name := range names {
				typ := fixture.typesByName[name]
				if typ == nil {
					fixture.release()
					t.Fatalf("seed=%d: missing type %s\ncode:\n%s", seed, name, code)
				}
				want := referenceIsTypeReadonly(fixture.typeChecker, typ, opts, fixture.sourceProgram, make(map[*checker.Type]struct{})) == readonlynessReadonly
				expected[i] = want

				if got := IsTypeReadonly(fixture.typeChecker, typ, opts, fixture.sourceProgram); got != want {
					fixture.release()
					t.Fatalf("seed=%d treatMethods=%v IsTypeReadonly(%s) = %v, want %v\ncode:\n%s", seed, treatMethods, name, got, want, code)
				}
				if got := forwardChecker.check(typ) == readonlynessReadonly; got != want {
					fixture.release()
					t.Fatalf("seed=%d treatMethods=%v forwardChecker.check(%s) = %v, want %v\ncode:\n%s", seed, treatMethods, name, got, want, code)
				}
			}
			for i := len(names) - 1; i >= 0; i-- {
				typ := fixture.typesByName[names[i]]
				if got := reverseChecker.check(typ) == readonlynessReadonly; got != expected[i] {
					fixture.release()
					t.Fatalf("seed=%d treatMethods=%v reverseChecker.check(%s) = %v, want %v\ncode:\n%s", seed, treatMethods, names[i], got, expected[i], code)
				}
			}
		}
		fixture.release()
	}
}

func BenchmarkIsTypeReadonly(b *testing.B) {
	b.Run("CyclicDiamondDAG", func(b *testing.B) {
		code := buildCyclicDiamondCode(18, false)
		fixture := compileTypesFixture(b, map[string]string{"main.ts": code}, "main.ts")
		defer fixture.release()

		rootType := fixture.typesByName["L0"]
		opts := ReadonlynessOptions{}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if !IsTypeReadonly(fixture.typeChecker, rootType, opts, fixture.sourceProgram) {
				b.Fatal("expected L0 to be readonly")
			}
		}
	})

	b.Run("ComplexMappedAndSharedObjectGraph", func(b *testing.B) {
		var sb strings.Builder
		sb.WriteString("interface Leaf {\n")
		for i := range 20 {
			fmt.Fprintf(&sb, "  readonly field%d: string | number | readonly [string, number];\n", i)
		}
		sb.WriteString("}\n")
		sb.WriteString("type MappedLeaf = Readonly<Leaf>;\n")
		sb.WriteString("interface NodeA {\n  readonly leaf: MappedLeaf;\n  readonly sibling: NodeB;\n")
		for i := range 12 {
			fmt.Fprintf(&sb, "  readonly shared%d: MappedLeaf | readonly MappedLeaf[];\n", i)
		}
		sb.WriteString("}\n")
		sb.WriteString("interface NodeB {\n  readonly back: NodeA;\n  readonly leaf: MappedLeaf;\n}\n")

		fixture := compileTypesFixture(b, map[string]string{"main.ts": sb.String()}, "main.ts")
		defer fixture.release()

		target := fixture.typesByName["NodeA"]
		opts := ReadonlynessOptions{TreatMethodsAsReadonly: true}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if !IsTypeReadonly(fixture.typeChecker, target, opts, fixture.sourceProgram) {
				b.Fatal("expected NodeA to be readonly")
			}
		}
	})
}

func BenchmarkReadonlyParameterShapes(b *testing.B) {
	const source = `
type MutableArray = number[];
type ReadonlyArrayParam = readonly number[];
type MutableTuple = [number, string];
type ReadonlyTuple = readonly [number, string];
type PrimitiveUnion = string | number | undefined;
type Callback = (x: number) => void;
interface OneMutable { value: number }
interface OneReadonly { readonly value: number }
interface Self { readonly next: Self }
interface Shared { readonly a: Self; readonly b: Self }
`
	fixture := compileTypesFixture(b, map[string]string{"main.ts": source}, "main.ts")
	defer fixture.release()

	for _, tc := range []struct {
		name string
		want bool
	}{
		{"MutableArray", false},
		{"ReadonlyArrayParam", true},
		{"MutableTuple", false},
		{"ReadonlyTuple", true},
		{"PrimitiveUnion", true},
		{"Callback", true},
		{"OneMutable", false},
		{"OneReadonly", true},
		{"Self", true},
		{"Shared", true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			typ := fixture.typesByName[tc.name]
			if typ == nil {
				b.Fatalf("missing type %s", tc.name)
			}
			opts := ReadonlynessOptions{}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if got := IsTypeReadonly(fixture.typeChecker, typ, opts, fixture.sourceProgram); got != tc.want {
					b.Fatalf("%s: got %v, want %v", tc.name, got, tc.want)
				}
			}
		})
	}
}
