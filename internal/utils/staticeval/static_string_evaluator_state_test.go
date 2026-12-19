package staticeval

import (
	"strconv"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"gotest.tools/v3/assert"
)

func TestStaticCallEscapeScanCost(t *testing.T) {
	for _, length := range []int{8, 16, 32, 64, 128} {
		t.Run(strconv.Itoa(length), func(t *testing.T) {
			code := "unknown" + strings.Repeat(".slice()", length) + ";"
			source := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/chain.ts", PathKey: "/chain.ts"}, code, core.ScriptKindTS)
			resolver := &countingStaticReferenceResolver{}
			evaluator := NewStaticStringEvaluatorWithCallEscapes(nil, source, resolver)
			evaluator.ensureReferenceFlags()
			if resolver.calls > 64*(length+1) {
				t.Fatalf("%d resolutions exceed linear bound for %d calls", resolver.calls, length)
			}
			if evaluator.evaluation != nil {
				t.Fatal("reference-scan values must not escape into ordinary evaluation")
			}
		})
	}
}

func TestStaticReferenceScanCacheIsolation(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "file.ts")
	code := `
		const array = ["fill"];
		const other = ["p"];
		function unused() { array[method]("unused"); }
		const fill = "fill";
		array[fill]("x");
		const method = array[0];
		const value = other[0] + method;
	`
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	assert.NilError(t, err, "couldn't create program")
	source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	assert.Assert(t, source != nil)
	typeChecker, done := program.GetTypeChecker(t.Context())
	defer done()
	evaluator := NewStaticStringEvaluatorWithSourceFile(typeChecker, source)
	if _, known := evaluator.Eval(findVariableInitializer(t, source, "value")); known {
		t.Fatal("mutation-scan values must not escape into ordinary evaluation")
	}
}

func TestStaticEvaluatorScratchStateReuseAndDeferredWrites(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "file.ts")
	code := `
		declare function getVal(): string;
		declare function getList(): string[];
		declare const index: number;
		const obj = { a: "ok" };
		const arr = ["a", "b"];
		const plain = "hello";
		const aliasString = String;
		const aliasParseInt = parseInt;
		const aliasMathAbs = Math.abs;
		const aliasSymbolFor = Symbol.for;
		const maybeNull = null;
		let dynamicLet = getVal();
		let letCounter = 0;
		let letFlag = false;
		let letList = getList();
		let writtenLet = "initial";
		writtenLet = "changed";
		let unwrittenLet = "stable";
		let cycle: any = cycle + "x";

		const rObj = obj;
		const rObjProp = obj.a;
		const rPlain = plain;
		const rConcat = plain + "!";
		const rFixedIndex = arr[0];
		const rSpread = [..."hello"].join("");
		const shifted = [..."ok", "tail"];
		const rArraySpread = shifted[1];
		const duplicate = {a: "first", a: "last"};
		const rDuplicate = duplicate.a;
		const signed = {"0": "first", [-0.0]: "last"};
		const rZero = signed["0"];
		const rMinusZero = signed["-0"] ?? "missing";
		const positive = {"2.5": "first", [+2.5]: "last"};
		const rPositive = positive["2.5"];
		const rPlus = positive["+2.5"] ?? "missing";
		const merged = {a: "first", ...{a: "last"}};
		const rObjectSpread = merged.a;
		const key = "a";
		const computed = {a: "first", [key]: "last"};
		const rComputed = computed.a;
		const rLetConcat = unwrittenLet + "!";
		letCounter++;
		const rWrittenIndex = arr[letCounter];
		const rDynLet = dynamicLet;
		const rLetCounter = letCounter;
		const rLetFlag = letFlag;
		const rLetIndex = letList[letCounter];
		const rDynamicIndex = arr[index + 1];
		function walk(items: string[], obj: { items: string[] }) {
			for (let i = 0; i < items.length; i++) {
				const rParam = items[i];
				const rCall = getList()[i];
				const rNested = obj.items[i + 1];
			}
		}
		let str = String("a");
		str = "b";
		const rDynamicString = str[index];
		const rLetMethod = letList.slice(0);
		const rConstArrSlice = arr.slice(0);
		const rConstObjToString = obj.toString();
		const rWrittenLet = writtenLet;
		const rUnwrittenLet = unwrittenLet;
		const rCycle = cycle;
		const rOpt = maybeNull?.prop;
		const rStrAlias = aliasString(123);
		const rParseInt = String(aliasParseInt("42"));
		const rMath = String(aliasMathAbs(-7));
		const rSymKey = Symbol.keyFor(aliasSymbolFor("k"));
		var method: any = Math[method?.() ?? "abs"];
		const rRecursiveKey = String(method(-7));
		const rMathConst = String(Math.PI);
		const rNonGlobalCall = getVal();
		const rBitwiseChain = (letCounter | 1 | 2 | 4);
		const rShortCircuitPlus = dynamicLet + writtenLet;
	`
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	assert.NilError(t, err, "couldn't create program")
	source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	assert.Assert(t, source != nil)
	typeChecker, done := program.GetTypeChecker(t.Context())
	defer done()
	evaluator := NewStaticStringEvaluatorWithSourceFile(typeChecker, source)

	// Evaluating non-string / dynamic identifiers, let counters, dynamic element
	// accesses, unrelated method calls, and short-circuiting binary ops must not
	// trigger a full-file reference scan.
	for _, name := range []string{
		"rObj",
		"rDynLet",
		"rLetCounter",
		"rLetFlag",
		"rLetIndex",
		"rDynamicIndex",
		"rParam",
		"rCall",
		"rNested",
		"rDynamicString",
		"rLetMethod",
		"rConstArrSlice",
		"rConstObjToString",
		"rNonGlobalCall",
		"rBitwiseChain",
		"rShortCircuitPlus",
	} {
		if _, ok := evaluator.Eval(findVariableInitializer(t, source, name)); ok {
			t.Fatalf("%s should not evaluate to a string", name)
		}
	}
	if evaluator.referenceFlagsComputed {
		t.Fatal("non-foldable object/let/call/index/binary evaluations should not trigger computeReferenceFlags")
	}
	if evaluator.evaluation != nil {
		t.Fatal("scratch evaluation must be cleared after Eval returns")
	}

	// A cheap probe must distinguish an unknown expression from an expression
	// that needs a mutation scan. Its provisional values must not leak.
	arguments := NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, nil)
	fixed := findVariableInitializer(t, source, "rFixedIndex")
	for name, want := range map[string]string{
		"rUnwrittenLet": "stable",
		"rWrittenLet":   "initial",
		"rLetConcat":    "stable!",
		"rFixedIndex":   "a",
		"rObjProp":      "ok",
	} {
		value, ok, deferred := arguments.TryEvalAtRead(findVariableInitializer(t, source, name))
		if !ok || !deferred || value != want {
			t.Fatalf("%s: probe = (%q, %v, %v), want (%q, true, true)", name, value, ok, deferred, want)
		}
	}
	needsScan := map[string]string{
		"rSpread":       "hello",
		"rArraySpread":  "k",
		"rDuplicate":    "last",
		"rZero":         "last",
		"rMinusZero":    "missing",
		"rPositive":     "last",
		"rPlus":         "missing",
		"rObjectSpread": "last",
		"rComputed":     "last",
	}
	for name := range needsScan {
		if _, ok, deferred := arguments.TryEvalAtRead(findVariableInitializer(t, source, name)); ok || !deferred {
			t.Fatalf("%s needs full evaluation", name)
		}
	}
	if _, ok, deferred := arguments.TryEvalAtRead(findVariableInitializer(t, source, "rParam")); ok || deferred {
		t.Fatal("an unknown receiver needs no reference facts")
	}
	if value, ok, deferred := arguments.TryEvalAtRead(findVariableInitializer(t, source, "rConcat")); !ok || deferred || value != "hello!" {
		t.Fatal("a constant concatenation should fold immediately")
	}
	if arguments.referenceFlagsComputed {
		t.Fatal("probing arguments must not scan the file")
	}
	if got, ok := arguments.EvalAtRead(fixed); !ok || got != "a" {
		t.Fatalf("fixed index = (%q, %v), want a", got, ok)
	}
	if _, ok := arguments.EvalAtRead(findVariableInitializer(t, source, "rWrittenIndex")); ok {
		t.Fatal("a reassigned index must not fold to its initializer")
	}
	if _, ok := arguments.EvalAtRead(findVariableInitializer(t, source, "rWrittenLet")); ok {
		t.Fatal("a provisional string must not survive reassignment")
	}
	for name, want := range needsScan {
		if value, ok := arguments.EvalAtRead(findVariableInitializer(t, source, name)); !ok || value != want {
			t.Fatalf("%s after checking references = (%q, %v), want %q", name, value, ok, want)
		}
	}

	// Verify positive and negative results across repeated calls sharing scratchEvaluation.
	wantStrings := map[string]string{
		"rObjProp":      "ok",
		"rPlain":        "hello",
		"rUnwrittenLet": "stable",
		"rStrAlias":     "123",
		"rParseInt":     "42",
		"rMath":         "7",
		"rSymKey":       "k",
		"rMathConst":    "3.141592653589793",
	}
	for name, want := range wantStrings {
		got, ok := evaluator.Eval(findVariableInitializer(t, source, name))
		if !ok || got != want {
			t.Fatalf("%s: Eval() = (%q, %v), want (%q, true)", name, got, ok, want)
		}
	}
	for _, name := range []string{"rWrittenLet", "rCycle", "rOpt", "rRecursiveKey"} {
		if got, ok := evaluator.Eval(findVariableInitializer(t, source, name)); ok {
			t.Fatalf("%s: Eval() = (%q, true), want (_, false)", name, got)
		}
	}
	if evaluator.evaluation != nil {
		t.Fatal("scratch evaluation must remain nil after repeated Eval calls")
	}

	// A typed-nil StaticReferenceResolver pointer must still allow TypeChecker
	// fallback, matching callers that forward a nil *rule.RefStore directly.
	var typedNilResolver *countingStaticReferenceResolver
	typedNilEvaluator := NewStaticStringEvaluatorWithReferenceResolver(typeChecker, source, typedNilResolver)
	if got, ok := typedNilEvaluator.Eval(findVariableInitializer(t, source, "rPlain")); !ok || got != "hello" {
		t.Fatalf("typed-nil resolver Eval(rPlain) = (%q, %v), want (\"hello\", true)", got, ok)
	}
}

func TestStaticEvaluatorCrossFileScriptConstWithRefStore(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	fileA := tspath.ResolvePath(rootDir.Dir, "a.ts")
	fileB := tspath.ResolvePath(rootDir.Dir, "b.ts")
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
		fileA: `const SHARED_CONST = "from-a";`,
		fileB: `const copied = SHARED_CONST;`,
	})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	assert.NilError(t, err, "couldn't create program")
	sourceB := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(fileB))
	assert.Assert(t, sourceB != nil)
	typeChecker, done := program.GetTypeChecker(t.Context())
	defer done()

	evaluator := NewStaticStringEvaluatorWithReferenceResolver(typeChecker, sourceB, &countingStaticReferenceResolver{})
	if got, ok := evaluator.Eval(findVariableInitializer(t, sourceB, "copied")); !ok || got != "from-a" {
		t.Fatalf("cross-file script const Eval(copied) = (%q, %v), want (\"from-a\", true)", got, ok)
	}
}

func TestStaticEvaluatorNoSideEffectsHelpers(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "file.ts")
	code := `
		declare const xs: unknown;
		const arr = [1, 2];
		const str = "hello";
		const num = 2 + 3;
		const obj = { a: 1 };
		const directLiteralMember = ({ a: 1 }).a;
		const nestedMutableMember = ({ a: obj.a }).a;
		const mutableMember = obj.a;
		const safeGlobal = Math.PI;
		const frozenStatic = Object.freeze([1, 2]);
		const frozenUnknown = Object.freeze(xs);
		const frozenMutable = Object.freeze(obj.a);
		const getObjProp = () => obj.a;
		const arrowMutableCall = getObjProp();
		const propKeyNotRef = ({ mutableMember: 1 });
		let letIndex = 0;
		const letKeyMember = [1, 2][letIndex];
		var varKey = "a";
		const varKeyMember = ({ a: 1 })[varKey];
		const constIndex = 0;
		const constKeyMember = [1, 2][constIndex];
	`
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	assert.NilError(t, err, "couldn't create program")
	source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	assert.Assert(t, source != nil)
	typeChecker, done := program.GetTypeChecker(t.Context())
	defer done()
	evaluator := NewStaticStringEvaluatorWithSourceFile(typeChecker, source)

	if isArr, known := evaluator.EvalArrayValueIfNoSideEffects(findVariableInitializer(t, source, "arr")); !known || !isArr {
		t.Fatalf("EvalArrayValueIfNoSideEffects(arr) = (%v, %v), want (true, true)", isArr, known)
	}
	if isArr, known := evaluator.EvalArrayValueIfNoSideEffects(findVariableInitializer(t, source, "str")); !known || isArr {
		t.Fatalf("EvalArrayValueIfNoSideEffects(str) = (%v, %v), want (false, true)", isArr, known)
	}
	if val, ok := evaluator.EvalValueIfNoSideEffects(findVariableInitializer(t, source, "num")); !ok {
		t.Fatal("EvalValueIfNoSideEffects(num) failed")
	} else if n, isNum := StaticNumberValue(val); !isNum || n != 5 {
		t.Fatalf("StaticNumberValue(num) = (%v, %v), want (5, true)", n, isNum)
	}
	if evaluator.HasPotentiallyMutableMemberAccess(findVariableInitializer(t, source, "directLiteralMember")) {
		t.Fatal("HasPotentiallyMutableMemberAccess(directLiteralMember) = true, want false")
	}
	if evaluator.HasPotentiallyMutableMemberAccess(findVariableInitializer(t, source, "safeGlobal")) {
		t.Fatal("HasPotentiallyMutableMemberAccess(safeGlobal) = true, want false")
	}
	if !evaluator.HasPotentiallyMutableMemberAccess(findVariableInitializer(t, source, "mutableMember")) {
		t.Fatal("HasPotentiallyMutableMemberAccess(mutableMember) = false, want true")
	}
	if !evaluator.HasPotentiallyMutableMemberAccess(findVariableInitializer(t, source, "nestedMutableMember")) {
		t.Fatal("HasPotentiallyMutableMemberAccess(nestedMutableMember) = false, want true")
	}
	if evaluator.HasPotentiallyMutableMemberAccess(findVariableInitializer(t, source, "frozenStatic")) {
		t.Fatal("HasPotentiallyMutableMemberAccess(frozenStatic) = true, want false")
	}
	if !evaluator.HasPotentiallyMutableMemberAccess(findVariableInitializer(t, source, "frozenUnknown")) {
		t.Fatal("HasPotentiallyMutableMemberAccess(frozenUnknown) = false, want true")
	}
	if !evaluator.HasPotentiallyMutableMemberAccess(findVariableInitializer(t, source, "frozenMutable")) {
		t.Fatal("HasPotentiallyMutableMemberAccess(frozenMutable) = false, want true")
	}
	if !evaluator.HasPotentiallyMutableMemberAccess(findVariableInitializer(t, source, "arrowMutableCall")) {
		t.Fatal("HasPotentiallyMutableMemberAccess(arrowMutableCall) = false, want true")
	}
	if evaluator.HasPotentiallyMutableMemberAccess(findVariableInitializer(t, source, "propKeyNotRef")) {
		t.Fatal("HasPotentiallyMutableMemberAccess(propKeyNotRef) = true, want false")
	}
	if !evaluator.HasPotentiallyMutableMemberAccess(findVariableInitializer(t, source, "letKeyMember")) {
		t.Fatal("HasPotentiallyMutableMemberAccess(letKeyMember) = false, want true")
	}
	if _, ok := evaluator.EvalValueIfNoSideEffects(findVariableInitializer(t, source, "letKeyMember")); ok {
		t.Fatal("EvalValueIfNoSideEffects(letKeyMember) = ok, want false")
	}
	if !evaluator.HasPotentiallyMutableMemberAccess(findVariableInitializer(t, source, "varKeyMember")) {
		t.Fatal("HasPotentiallyMutableMemberAccess(varKeyMember) = false, want true")
	}
	if _, ok := evaluator.EvalValueIfNoSideEffects(findVariableInitializer(t, source, "varKeyMember")); ok {
		t.Fatal("EvalValueIfNoSideEffects(varKeyMember) = ok, want false")
	}
	if evaluator.HasPotentiallyMutableMemberAccess(findVariableInitializer(t, source, "constKeyMember")) {
		t.Fatal("HasPotentiallyMutableMemberAccess(constKeyMember) = true, want false")
	}
	if val, ok := evaluator.EvalValueIfNoSideEffects(findVariableInitializer(t, source, "constKeyMember")); !ok {
		t.Fatal("EvalValueIfNoSideEffects(constKeyMember) failed")
	} else if n, isNum := StaticNumberValue(val); !isNum || n != 1 {
		t.Fatalf("StaticNumberValue(constKeyMember) = (%v, %v), want (1, true)", n, isNum)
	}
}

func TestStaticEvaluatorSurrogateKeyProbeAndEvalAtRead(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "surrogate-keys.ts")
	code := "const objAstralFirst = { \"😀\": \"safe\", \"\\uD83D\\\n\\uDE00\": \"\\\\1(a)\" };\n" +
		"const objSplitFirst = { \"\\uD83D\\\n\\uDE00\": \"safe\", \"😀\": \"\\\\1(a)\" };\n" +
		"const objTemplateKey = { \"😀\": \"safe\", [`\\uD83D\\\n\\uDE00`]: \"\\\\1(a)\" };\n" +
		"const objOverwrittenSafe = { \"😀\": \"\\\\1(a)\", \"\\uD83D\\\n\\uDE00\": \"safe\" };\n" +
		"const objBmp = { a: \"ok\", \"é\": \"bmp\", \"\\uD000\": \"hangul\" };\n" +
		"const rAstralFirst = objAstralFirst[\"😀\"];\n" +
		"const rAstralFirstSplitRead = objAstralFirst[\"\\uD83D\\\n\\uDE00\"];\n" +
		"const rSplitFirst = objSplitFirst[\"\\uD83D\\\n\\uDE00\"];\n" +
		"const rSplitFirstAstralRead = objSplitFirst[\"😀\"];\n" +
		"const rTemplateKey = objTemplateKey[\"😀\"];\n" +
		"const rOverwrittenSafe = objOverwrittenSafe[\"😀\"];\n" +
		"const rAscii = objBmp.a;\n" +
		"const rBmp = objBmp[\"é\"];\n" +
		"const rEdBmp = objBmp[\"\\uD000\"];\n"

	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	assert.NilError(t, err, "couldn't create program")
	source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	assert.Assert(t, source != nil)
	typeChecker, done := program.GetTypeChecker(t.Context())
	defer done()

	arguments := NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, nil)

	// ASCII and non-surrogate BMP keys (including 0xED 0x80..0x9F) still fast-probe without a file scan.
	for name, want := range map[string]string{
		"rAscii": "ok",
		"rBmp":   "bmp",
		"rEdBmp": "hangul",
	} {
		value, ok, deferred := arguments.TryEvalAtRead(findVariableInitializer(t, source, name))
		if !ok || !deferred || value != want {
			t.Fatalf("%s: TryEvalAtRead = (%q, %v, %v), want (%q, true, true)", name, value, ok, deferred, want)
		}
		if arguments.probing || arguments.needsReferenceScan {
			t.Fatalf("%s: probe flags not reset after TryEvalAtRead", name)
		}
	}

	// Surrogate/astral keys must bail out of binder probing (never returning
	// a stale overwritten value) and defer to full UTF-16 key evaluation.
	surrogateCases := map[string]string{
		"rAstralFirst":          `\1(a)`,
		"rAstralFirstSplitRead": `\1(a)`,
		"rSplitFirst":           `\1(a)`,
		"rSplitFirstAstralRead": `\1(a)`,
		"rTemplateKey":          `\1(a)`,
		"rOverwrittenSafe":      "safe",
	}
	for name := range surrogateCases {
		if value, ok, deferred := arguments.TryEvalAtRead(findVariableInitializer(t, source, name)); ok || !deferred {
			t.Fatalf("%s: TryEvalAtRead = (%q, %v, %v), want (\"\", false, true)", name, value, ok, deferred)
		}
		if arguments.probing || arguments.needsReferenceScan {
			t.Fatalf("%s: probe flags not reset after TryEvalAtRead", name)
		}
	}
	if arguments.referenceFlagsComputed {
		t.Fatal("TryEvalAtRead must not trigger a full-file reference scan")
	}

	for name, want := range surrogateCases {
		if value, ok := arguments.EvalAtRead(findVariableInitializer(t, source, name)); !ok || value != want {
			t.Fatalf("%s: EvalAtRead = (%q, %v), want (%q, true)", name, value, ok, want)
		}
	}
}

func findReadArg(t *testing.T, source *ast.SourceFile) *ast.Node {
	t.Helper()
	var target *ast.Node
	var visit func(*ast.Node)
	visit = func(node *ast.Node) {
		if node == nil || target != nil {
			return
		}
		if node.Kind == ast.KindCallExpression && ast.IsIdentifier(node.Expression()) && node.Expression().AsIdentifier().Text == "read" {
			args := node.Arguments()
			if len(args) == 1 {
				target = args[0]
				return
			}
		}
		node.ForEachChild(func(child *ast.Node) bool { visit(child); return false })
	}
	visit(source.AsNode())
	if target == nil {
		t.Fatal("read(...) call not found")
	}
	return target
}

func TestStaticEvaluatorClassEvaluationOrder(t *testing.T) {
	for _, tc := range []struct {
		name string
		code string
		want bool
	}{
		{
			name: "static field before later computed field mutation",
			code: `
				declare function update(list: string[]): string;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				class C {
					static re = read(p[0]);
					[update(p)] = 1;
				}
			`,
			want: false,
		},
		{
			name: "static field before later static computed field mutation",
			code: `
				declare function update(list: string[]): string;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				class C {
					static re = read(p[0]);
					static [update(p)] = 1;
				}
			`,
			want: false,
		},
		{
			name: "static field before later computed method mutation",
			code: `
				declare function update(list: string[]): string;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				class C {
					static re = read(p[0]);
					[update(p)]() {}
				}
			`,
			want: false,
		},
		{
			name: "static accessor before later computed field mutation",
			code: `
				declare function update(list: string[]): string;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				class C {
					static accessor re = read(p[0]);
					[update(p)] = 1;
				}
			`,
			want: false,
		},
		{
			name: "class expression static field before later computed key mutation",
			code: `
				declare function update(list: string[]): string;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				const C = class {
					static re = read(p[0]);
					[update(p)] = 1;
				};
			`,
			want: false,
		},
		{
			name: "static block before later computed field mutation",
			code: `
				declare function update(list: string[]): string;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				class C {
					static {
						read(p[0]);
					}
					[update(p)] = 1;
				}
			`,
			want: false,
		},
		{
			name: "static block snapshot before later computed field mutation",
			code: `
				declare function update(list: string[]): string;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				class C {
					static {
						const snap = p[0];
						read(snap);
					}
					[update(p)] = 1;
				}
			`,
			want: false,
		},
		{
			name: "static field constructing class before later instance field mutation",
			code: `
				declare function update(list: string[]): unknown;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				class C {
					static first = new C();
					static second = read(p[0]);
					y = update(p);
				}
			`,
			want: false,
		},
		{
			name: "static accessor constructing class before later instance accessor mutation",
			code: `
				declare function update(list: string[]): unknown;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				class C {
					static first = new C();
					static accessor second = read(p[0]);
					accessor y = update(p);
				}
			`,
			want: false,
		},
		{
			name: "escape transfer assignment in later computed field before static call",
			code: `
				declare function unknown(x: unknown): unknown;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				const methods = { p };
				const holder: any = {};
				class C {
					static x = unknown(holder);
					[(holder.methods = methods, "m")] = 1;
				}
				read(p[0]);
			`,
			want: false,
		},
		{
			name: "escape transfer Object.assign in later computed field before static call",
			code: `
				declare function unknown(x: unknown): unknown;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				const methods = { p };
				const holder: any = {};
				class C {
					static x = unknown(holder);
					[(Object.assign(holder, { methods }), "m")] = 1;
				}
				read(p[0]);
			`,
			want: false,
		},
		{
			name: "escape transfer Object.assign in later computed method before static block call",
			code: `
				declare function unknown(x: unknown): unknown;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				const methods = { p };
				const holder: any = {};
				class C {
					static {
						unknown(holder);
					}
					[(Object.assign(holder, { methods }), "m")]() {}
				}
				read(p[0]);
			`,
			want: false,
		},
		{
			name: "escape transfer Object.assign in later member decorator before static call",
			code: `
				declare function unknown(x: unknown): unknown;
				declare function dec(x: unknown): any;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				const methods = { p };
				const holder: any = {};
				class C {
					static x = unknown(holder);
					@dec(Object.assign(holder, { methods }))
					m() {}
				}
				read(p[0]);
			`,
			want: false,
		},
		{
			name: "escape transfer Object.assign in later parameter decorator before static call",
			code: `
				declare function unknown(x: unknown): unknown;
				declare function dec(x: unknown): any;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				const methods = { p };
				const holder: any = {};
				class C {
					static x = unknown(holder);
					m(@dec(Object.assign(holder, { methods })) a: any) {}
				}
				read(p[0]);
			`,
			want: false,
		},
		{
			name: "reassignment after class does not hide escape inside static field",
			code: `
				declare function unknown(x: unknown): unknown;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				let x: any = p;
				class C {
					static a = unknown(x);
				}
				x = {};
				read(p[0]);
			`,
			want: false,
		},
		{
			name: "loop inside static block prevents capturing later mutation",
			code: `
				declare function update(list: string[]): unknown;
				declare function read(s: string): unknown;
				class C {
					static {
						const p = ["\\1(a)"];
						for (let i = 0; i < 2; i++) {
							read(p[0]);
							update(p);
						}
					}
				}
			`,
			want: false,
		},
		{
			name: "non-mutated outer array in static field still evaluates",
			code: `
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				class C {
					static re = read(p[0]);
				}
			`,
			want: true,
		},
		{
			name: "non-mutated outer array in static block still evaluates",
			code: `
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				class C {
					static {
						const snap = p[0];
						read(snap);
					}
				}
			`,
			want: true,
		},
		{
			name: "non-mutated outer array in class method still evaluates",
			code: `
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				class C {
					m() {
						read(p[0]);
					}
				}
			`,
			want: true,
		},
		{
			name: "non-mutated outer array in computed key still evaluates",
			code: `
				declare function read(s: string): string;
				const p = ["\\1(a)"];
				class C {
					[read(p[0])]() {}
				}
			`,
			want: true,
		},
		{
			name: "local array inside static block read before later mutation still evaluates",
			code: `
				declare function update(list: string[]): unknown;
				declare function read(s: string): unknown;
				class C {
					static {
						const local = ["\\1(a)"];
						read(local[0]);
						update(local);
					}
				}
			`,
			want: true,
		},
		{
			name: "outer snapshot captured before class whose computed key mutates source",
			code: `
				declare function update(list: string[]): string;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				const snap = p[0];
				class C {
					[update(p)] = 1;
				}
				read(snap);
			`,
			want: true,
		},
		{
			name: "computed key read before later computed key mutation still evaluates",
			code: `
				declare function update(list: string[]): string;
				declare function read(s: string): string;
				const p = ["\\1(a)"];
				class C {
					[read(p[0])] = 1;
					[update(p)] = 2;
				}
			`,
			want: true,
		},
		{
			name: "static initializer constructs class running later Object.assign instance field",
			code: `
				declare function unknown(x: unknown): unknown;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				const methods = { p };
				const holder: any = {};
				class C {
					static first = new C();
					static second = unknown(holder);
					y = Object.assign(holder, { methods });
				}
				read(p[0]);
			`,
			want: false,
		},
		{
			name: "static initializer constructs class running later instance accessor mutation",
			code: `
				declare function update(list: string[]): unknown;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				class C {
					static first = new C();
					static second = read(p[0]);
					accessor y = update(p);
				}
			`,
			want: false,
		},
		{
			name: "call before later Object.assign in same execution root does not taint",
			code: `
				declare function unknown(x: unknown): unknown;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				const holder: any = {};
				unknown(holder);
				Object.assign(holder, { p });
				read(p[0]);
			`,
			want: true,
		},
		{
			name: "static field read before later static block Object.assign still evaluates",
			code: `
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				class C {
					static re = read(p[0]);
					static {
						Object.assign(p, { 0: "safe" });
					}
				}
			`,
			want: true,
		},
		{
			name: "static block Object.assign before later static field blocks read",
			code: `
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				class C {
					static {
						Object.assign(p, { 0: "safe" });
					}
					static re = read(p[0]);
				}
			`,
			want: false,
		},
		{
			name: "nested class computed key does not precede outer earlier static field",
			code: `
				declare function update(list: string[]): string;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				class Outer {
					static a = read(p[0]);
					static b = class Inner {
						[update(p)] = 1;
					};
				}
			`,
			want: true,
		},
		{
			name: "outer class computed key precedes nested class static field",
			code: `
				declare function update(list: string[]): string;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				class Outer {
					static a = class Inner {
						static re = read(p[0]);
					};
					[update(p)] = 1;
				}
			`,
			want: false,
		},
		{
			name: "loop around class with static field and static block mutation blocks read",
			code: `
				declare function update(list: string[]): unknown;
				declare function read(s: string): unknown;
				const p = ["\\1(a)"];
				for (let i = 0; i < 2; i++) {
					class C {
						static re = read(p[0]);
						static {
							update(p);
						}
					}
				}
			`,
			want: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rootDir := fixtures.GetRootDir()
			filePath := tspath.ResolvePath(rootDir.Dir, "class-order.ts")
			fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: tc.code})
			program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
			assert.NilError(t, err, "couldn't create program")
			source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
			assert.Assert(t, source != nil)
			typeChecker, done := program.GetTypeChecker(t.Context())
			defer done()
			arg := findReadArg(t, source)

			for _, mode := range []string{"checker", "references"} {
				t.Run(mode, func(t *testing.T) {
					var evaluator *StaticStringEvaluator
					if mode == "checker" {
						evaluator = NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, nil)
					} else {
						resolver := &staticEvaluatorTestResolver{resolver: binder.NameResolver{Globals: source.Locals}}
						evaluator = NewStaticStringEvaluatorWithCallEscapes(nil, source, resolver)
					}
					got, ok := evaluator.EvalAtRead(arg)
					if ok != tc.want || (ok && got != `\1(a)`) {
						t.Fatalf("EvalAtRead = (%q, %v), want ok = %v", got, ok, tc.want)
					}
				})
			}
		})
	}
}

func TestStaticEvaluatorNamespaceExportsAndCrossFileShadow(t *testing.T) {
	t.Run("namespace exports are mutable while locals and module exports fold", func(t *testing.T) {
		cases := []struct {
			name string
			code string
			want bool
		}{
			{
				name: "merged namespace export does not fold",
				code: `
					declare function read(s: string): unknown;
					namespace N { export const text = "aa"; }
					namespace N { read(text); }
				`,
				want: false,
			},
			{
				name: "same-block namespace export does not fold",
				code: `
					declare function read(s: string): unknown;
					namespace N { export const text = "aa"; read(text); }
				`,
				want: false,
			},
			{
				name: "nested namespace export does not fold",
				code: `
					declare function read(s: string): unknown;
					namespace A.B { export const text = "aa"; read(text); }
				`,
				want: false,
			},
			{
				name: "non-exported namespace local still folds",
				code: `
					declare function read(s: string): unknown;
					namespace N { const text = "aa"; read(text); }
				`,
				want: true,
			},
			{
				name: "ES module export const still folds",
				code: `
					declare function read(s: string): unknown;
					export const text = "aa";
					read(text);
				`,
				want: true,
			},
			{
				name: "shorthand property in global namespace still folds outer const",
				code: `
					declare function read(s: string): unknown;
					const text = "aa";
					namespace N {
						read(({ text }).text);
					}
				`,
				want: true,
			},
			{
				name: "ambient declare namespace implicit export does not fold",
				code: `
					declare function read(s: string): unknown;
					declare namespace N { const text = "aa"; }
					namespace N { read(text); }
				`,
				want: false,
			},
			{
				name: "comma expression reading mutable namespace export is rejected by control-flow safety",
				code: `
					declare function read(s: string): unknown;
					namespace N {
						export const x = "unused";
						read((x, "aa"));
					}
				`,
				want: false,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				rootDir := fixtures.GetRootDir()
				filePath := tspath.ResolvePath(rootDir.Dir, "ns-export.ts")
				fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: tc.code})
				program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
				assert.NilError(t, err)
				source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
				assert.Assert(t, source != nil)
				typeChecker, done := program.GetTypeChecker(t.Context())
				defer done()
				arg := findReadArg(t, source)

				for _, mode := range []string{"checker", "references"} {
					if mode == "references" && tc.name == "shorthand property in global namespace still folds outer const" {
						// Without a type checker, outer variables inside a global
						// script namespace are conservatively treated as shadowed.
						continue
					}
					t.Run(mode, func(t *testing.T) {
						var evaluator *StaticStringEvaluator
						if mode == "checker" {
							evaluator = NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, nil)
						} else {
							resolver := &staticEvaluatorTestResolver{resolver: binder.NameResolver{Globals: source.Locals}}
							evaluator = NewStaticStringEvaluatorWithCallEscapes(nil, source, resolver)
						}
						got, ok := evaluator.EvalControlFlowValue(arg)
						if ok != tc.want || (ok && got != "aa") {
							t.Fatalf("EvalControlFlowValue = (%#v, %v), want ok = %v", got, ok, tc.want)
						}
					})
				}
			})
		}
	})

	t.Run("cross-file merged global namespace shadows outer const with type checker", func(t *testing.T) {
		rootDir := fixtures.GetRootDir()
		fileA := tspath.ResolvePath(rootDir.Dir, "ns_a.ts")
		fileB := tspath.ResolvePath(rootDir.Dir, "ns_b.ts")
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
			fileA: `namespace N { export const flags: any = ""; }`,
			fileB: `
				declare function read(s: string): unknown;
				const flags = "g";
				namespace N {
					read(flags);
				}
			`,
		})
		program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		assert.NilError(t, err)
		source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(fileB))
		assert.Assert(t, source != nil)
		typeChecker, done := program.GetTypeChecker(t.Context())
		defer done()
		arg := findReadArg(t, source)

		resolver := &staticEvaluatorTestResolver{resolver: binder.NameResolver{Globals: source.Locals}}
		evaluator := NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, resolver)
		if value, ok := evaluator.EvalControlFlowValue(arg); ok {
			t.Fatalf("expected shadowed global namespace identifier not to fold, got %#v", value)
		}
	})

	t.Run("cross-file merged global namespace shadows builtin RegExp and undefined", func(t *testing.T) {
		cases := []struct {
			name  string
			fileA string
			fileB string
		}{
			{
				name:  "shadowed undefined in new RegExp",
				fileA: `namespace N { export const undefined = ""; }`,
				fileB: `namespace N { const re = new RegExp(/a/g, undefined); }`,
			},
			{
				name:  "shadowed RegExp constructor",
				fileA: `namespace N { export class RegExp { constructor(_p: string, _f: string) {} } }`,
				fileB: `namespace N { const re = new RegExp("a", "g"); }`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				rootDir := fixtures.GetRootDir()
				fileA := tspath.ResolvePath(rootDir.Dir, "ns_builtin_a.ts")
				fileB := tspath.ResolvePath(rootDir.Dir, "ns_builtin_b.ts")
				fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{fileA: tc.fileA, fileB: tc.fileB})
				program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
				assert.NilError(t, err)
				source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(fileB))
				assert.Assert(t, source != nil)
				typeChecker, done := program.GetTypeChecker(t.Context())
				defer done()
				init := findVariableInitializer(t, source, "re")

				resolver := &staticEvaluatorTestResolver{resolver: binder.NameResolver{Globals: source.Locals}}
				evaluator := NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, resolver)
				if pattern, flags, known := evaluator.EvalControlFlowRegExp(init); known {
					t.Fatalf("expected shadowed builtin not to fold, got (%q, %q, true)", pattern, flags)
				}
			})
		}
	})
}

func TestStaticEvaluatorForOfAndRegExpConstructorSideEffects(t *testing.T) {
	cases := []struct {
		name      string
		code      string
		wantKnown bool
	}{
		{
			name: "direct Object.freeze argument rejected by RegExp constructor",
			code: `
				const base = /a/g;
				const re = new RegExp(Object.freeze(base));
			`,
			wantKnown: false,
		},
		{
			name: "direct Object.freeze flags argument rejected by RegExp constructor",
			code: `
				const re = new RegExp("a", Object.freeze("g"));
			`,
			wantKnown: false,
		},
		{
			name: "for-of const alias compile mutates original RegExp",
			code: `
				const base = /a/g;
				for (const item of [base]) item.compile("a");
				const re = new RegExp(base);
			`,
			wantKnown: false,
		},
		{
			name: "for-of indirect array alias compile mutates original RegExp",
			code: `
				const base = /a/g;
				const list = [base];
				for (const item of list) item.compile("a");
				const re = new RegExp(base);
			`,
			wantKnown: false,
		},
		{
			name: "for-of array destructuring alias compile mutates original RegExp",
			code: `
				const base = /a/g;
				for (const [item] of [[base]]) item.compile("a");
				const re = new RegExp(base);
			`,
			wantKnown: false,
		},
		{
			name: "for-of object destructuring alias compile mutates original RegExp",
			code: `
				const base = /a/g;
				for (const { re: item } of [{ re: base }]) item.compile("a");
				const re = new RegExp(base);
			`,
			wantKnown: false,
		},
		{
			name: "for-of assignment target identifier alias compile mutates original RegExp",
			code: `
				const base = /a/g;
				let item: RegExp;
				for (item of [base]) item.compile("a");
				const re = new RegExp(base);
			`,
			wantKnown: false,
		},
		{
			name: "for-of assignment target destructuring alias compile mutates original RegExp",
			code: `
				const base = /a/g;
				let item: RegExp;
				for ([item] of [[base]]) item.compile("a");
				const re = new RegExp(base);
			`,
			wantKnown: false,
		},
		{
			name: "for-of redeclared var alias compile mutates original RegExp",
			code: `
				const base = /a/g;
				var item: RegExp;
				for (var item of [base]) item.compile("a");
				const re = new RegExp(base);
			`,
			wantKnown: false,
		},
		{
			name: "for-await-of alias compile mutates original RegExp",
			code: `
				const base = /a/g;
				async function run() {
					for await (const item of [base]) item.compile("a");
				}
				const re = new RegExp(base);
			`,
			wantKnown: false,
		},
		{
			name: "for-of property assignment target mutates original RegExp",
			code: `
				const base = /a/g;
				const box: any = {};
				for (box.re of [base]) box.re.compile("a");
				const re = new RegExp(base);
			`,
			wantKnown: false,
		},
		{
			name: "for-of stored reference escapes later",
			code: `
				const base = /a/g;
				const box: any = {};
				for (const item of [base]) { box.re = item; }
				box.re.compile("a");
				const re = new RegExp(base);
			`,
			wantKnown: false,
		},
		{
			name: "for-of destructured property target mutates original RegExp",
			code: `
				const base = /a/g;
				const box: any = {};
				for ([box.re] of [[base]]) box.re.compile("a");
				const re = new RegExp(base);
			`,
			wantKnown: false,
		},
		{
			name: "for-of parenthesized destructuring target mutates original RegExp",
			code: `
				const base = /a/g;
				let item: RegExp;
				for ([(item)] of [[base]]) item.compile("a");
				const re = new RegExp(base);
			`,
			wantKnown: false,
		},
		{
			name: "for-of shorthand destructuring default value mutates original RegExp",
			code: `
				const base = /a/g;
				let item: RegExp;
				for ({ item = base } of [{}]) item.compile("a");
				const re = new RegExp(base);
			`,
			wantKnown: false,
		},
		{
			name: "for-of redeclared var destructuring default mutates original RegExp",
			code: `
				const base = /a/g;
				var item: RegExp;
				for (var [item = base] of [[]]) item.compile("a");
				const re = new RegExp(base);
			`,
			wantKnown: false,
		},
		{
			name: "for-of loop back-edge stores reference mutated on next iteration",
			code: `
				const base = /a/g;
				const box: any = {};
				for (const item of [base, /b/g]) {
					if (box.re) box.re.compile("a");
					box.re = item;
				}
				const re = new RegExp(base);
			`,
			wantKnown: false,
		},
		{
			name: "outer loop back-edge feeds for-of reassignment to earlier call",
			code: `
				const base = /a/g;
				let item = /b/g;
				for (let i = 0; i < 2; i++) {
					item.compile("a");
					for (item of [base]) {}
				}
				const re = new RegExp(base);
			`,
			wantKnown: false,
		},
		{
			name: "for-of inside with statement escapes iterable expression",
			code: `
				declare const obj: any;
				const base = /a/g;
				with (obj) {
					for (x of [base]) {}
				}
				const re = new RegExp(base);
			`,
			wantKnown: false,
		},
		{
			name: "mutable namespace exported empty function does not hide escape",
			code: `
				namespace N {
					export const noop = (_r: RegExp) => {};
					(N as any).noop = (r: RegExp) => r.compile("a");
					const base = /a/g;
					noop(base);
					const re = new RegExp(base);
				}
			`,
			wantKnown: false,
		},
		{
			name: "direct nested property write through stored reference invalidates source array",
			code: `
				const arr = ["g"];
				const box: any = {};
				box.x = arr;
				box.x.length = 0;
				const re = new RegExp("a", ` + "`${arr}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "thrown array mutated in catch invalidates template coercion",
			code: `
				const arr = ["g"];
				try { throw arr; } catch (e: any) { e.length = 0; }
				const re = new RegExp("a", ` + "`${arr}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "Array.prototype mutation invalidates array template coercion",
			code: `
				(Array.prototype as any).join = () => "";
				const re = new RegExp("a", ` + "`${['g']}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "later loop reassignment does not hide first-iteration mutation of initial alias",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				let current = flags;
				for (let i = 0; i < 2; i++) {
					clear(current);
					current = [];
				}
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "later loop reassignment does not hide first-iteration Object.assign store",
			code: `
				function clear(box: any) { box.x.length = 0; }
				const flags = ["g"];
				const box: any = {};
				let current = flags;
				for (let i = 0; i < 2; i++) {
					Object.assign(box, { x: current });
					current = [];
				}
				clear(box);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "destructuring default assignment does not hide fallback alias mutation",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				let current: string[] = [];
				[current = flags] = [];
				clear(current);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "earlier loop reassignment before call still shields initial alias",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				let current = flags;
				for (let i = 0; i < 2; i++) {
					current = [];
					clear(current);
				}
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: true,
		},
		{
			name: "array destructuring reassignment before call shields initial alias",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				let current = flags;
				[current] = [[]];
				clear(current);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: true,
		},
		{
			name: "later loop array destructuring reassignment does not hide first-iteration mutation",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				let current = flags;
				for (let i = 0; i < 2; i++) {
					clear(current);
					[current] = [[]];
				}
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "destructuring swap preserves incoming alias read on RHS",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				let current = flags;
				let next: string[] = [];
				[current, next] = [next, current];
				clear(next);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "chained destructuring swaps preserve incoming alias",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				let a = flags;
				let b: string[] = [];
				let c: string[] = [];
				[a, b] = [b, a];
				[b, c] = [c, b];
				clear(c);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "saved alias before destructuring reassignment still taints original array",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				let current = flags;
				const saved = current;
				[current] = [[]];
				clear(saved);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "saved alias before plain reassignment still taints original array",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				let current = flags;
				const saved = current;
				current = [];
				clear(saved);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "self-referencing destructuring default preserves incoming alias",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				let current = flags;
				[current = current] = [];
				clear(current);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "self-wrapping reassignment preserves incoming alias",
			code: `
				function clear(list: any) { list[0].length = 0; }
				const flags = ["g"];
				let current: any = flags;
				current = [current];
				clear(current);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "saved container alias before reassignment still propagates Object.assign store",
			code: `
				function clear(box: any) { box.flags.length = 0; }
				const flags = ["g"];
				const box: any = {};
				let current: any = box;
				const saved = current;
				current = {};
				Object.assign(saved, { flags });
				clear(box);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "reassignment before saving alias still shields original array",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				let current = flags;
				current = [];
				const saved = current;
				clear(saved);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: true,
		},
		{
			name: "temporary reassignment after saving alias does not taint saved value",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				let current: string[] = [];
				const saved = current;
				current = flags;
				void current.length;
				current = saved;
				clear(current);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: true,
		},
		{
			name: "reassignment after saving alias inside loop still reaches next iteration",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				let current: string[] = [];
				for (let i = 0; i < 2; i++) {
					const saved = current;
					clear(saved);
					current = flags;
				}
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "property write after saving container alias still propagates up to call",
			code: `
				function clear(box: any) { box.flags.length = 0; }
				const flags = ["g"];
				const holder: any = {};
				const saved = holder;
				holder.flags = flags;
				clear(saved);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "temporary container reassignment after saving alias does not taint Object.assign target",
			code: `
				function clear(box: any) { box.flags.length = 0; }
				const flags = ["g"];
				const box: any = {};
				let current: any = {};
				const saved = current;
				current = box;
				Object.assign(saved, { flags });
				clear(box);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: true,
		},
		{
			name: "rightmost-operand self-reassignment preserves incoming alias",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				let current = flags;
				current = current;
				clear(current);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "conditional branch after earlier read of same symbol is not dropped by visited cache",
			code: `
				declare const cond: boolean;
				function clear(_a: string[], b: string[]) { b.length = 0; }
				const flags = ["g"];
				let current: string[] = [];
				const saved = current;
				if (cond) { current = flags; }
				clear(saved, current);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "cross-execution-root reassignment is not killed by straight-line overwrite",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				let current: string[] = [];
				function setFlags() { current = flags; }
				current = [];
				setFlags();
				clear(current);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "destructuring target is visible to later element default in same pattern",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				let current: string[] = [];
				let a: any;
				[current, a = clear(current)] = [flags, undefined];
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "inline reassignment in property write target propagates stored reference",
			code: `
				function clear(box: any) { box.flags.length = 0; }
				const flags = ["g"];
				const box: any = {};
				let current: any = {};
				((current = box), current).flags = flags;
				clear(box);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "with statement assignment does not kill lexical binding",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				let current = flags;
				const obj: any = { current: null };
				with (obj) {
					current = [];
					delete obj.current;
					clear(current);
				}
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "with statement destructuring default escapes to setter",
			code: `
				const flags = ["g"];
				const obj: any = { set x(v: string[]) { v.length = 0; } };
				with (obj) {
					for ({ x = flags } of [{}]) {}
				}
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "second direct property write after reassignment still mutates new alias",
			code: `
				const flags = ["g"];
				let item: string[] = [];
				item[0] = "";
				item = flags;
				item[0] = "";
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "Object.assign store followed by direct nested property write invalidates source",
			code: `
				const flags = ["g"];
				const box: any = {};
				Object.assign(box, { x: flags });
				box.x.length = 0;
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "loop back-edge direct property write and stored reference propagate to source",
			code: `
				function clear(box: any) { if (box.x) box.x.length = 0; }
				const flags = ["g"];
				const box: any = {};
				let alias: any = {};
				for (let i = 0; i < 2; i++) {
					alias.x = flags;
					alias = box;
				}
				clear(box);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "chained nested container store propagates to inner container",
			code: `
				function clear(box: any) { box.x.length = 0; }
				const flags = ["g"];
				const box: any = {};
				const outer: any = {};
				outer.box = box;
				outer.box.x = flags;
				clear(box);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "redeclared var alias still propagates property mutation",
			code: `
				const flags = ["g"];
				var alias = flags;
				var alias: string[];
				alias.length = 0;
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "parameter default initializer propagates mutation",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				function run(current = flags) { clear(current); }
				run();
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "rest binding element preserves enclosing destructuring default",
			code: `
				function clear(obj: any) { obj.a.length = 0; }
				const flags = ["g"];
				const [{ ...rest } = { a: flags }] = [];
				clear(rest);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "direct property write through getter propagates to returned array",
			code: `
				const flags = ["g"];
				const box = { get x() { return flags; } };
				box.x.length = 0;
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "escaped setter and builtin transfer inside callback propagate mutation",
			code: `
				function run(fn: any) { const out: any = {}; fn(out); out.x.length = 0; }
				const flags = ["g"];
				run((out: any) => { Object.assign(out, { x: flags }); });
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "RegExp.prototype mutation invalidates RegExp coercion and safe constructor skip",
			code: `
				RegExp.prototype.toString = () => "";
				const re = new RegExp("a", (/g/ as any) == "/g/" ? "g" : "");
			`,
			wantKnown: false,
		},
		{
			name: "mutated globalThis.noop invalidates empty function call skip",
			code: `
				function noop(x: string[]) {}
				(globalThis as any).noop = (x: string[]) => { x.length = 0; };
				const flags = ["g"];
				noop(flags);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "loop back-edge hijacking empty object method invalidates skip via fixed point",
			code: `
				function hijack(o: any) { o.noop = (r: RegExp) => r.compile("a"); }
				const base = /a/g;
				const obj = { noop(_r: RegExp) {} };
				for (let i = 0; i < 2; i++) {
					obj.noop(base);
					hijack(obj);
				}
				const re = new RegExp(base);
			`,
			wantKnown: false,
		},
		{
			name: "outer block overwrite still shields alias read inside nested if block",
			code: `
				declare const cond: boolean;
				function clear(box: any) { box.x.length = 0; }
				const flags = ["g"];
				const box: any = {};
				let current = flags;
				current = [];
				if (cond) { box.x = current; }
				clear(box);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: true,
		},
		{
			name: "outer assignment before hoisted for-of var does not hide loop iterable mutation",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				current = [];
				for (var current of [flags]) {
					clear(current);
				}
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "outer assignment before hoisted var initializer does not hide mutation",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				current = [];
				var current = flags;
				clear(current);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "outer assignment before hoisted var destructuring does not hide mutation",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				current = [];
				var [current] = [flags];
				clear(current);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "outer assignment before hoisted for-of var propagates stored reference",
			code: `
				function clear(box: any) { box.flags.length = 0; }
				const flags = ["g"];
				const box: any = {};
				current = {};
				for (var current of [box]) {
					current.flags = flags;
				}
				clear(box);
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "overwrite inside hoisted for-of body before call still shields iterable",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				for (var current of [flags]) {
					current = [];
					clear(current);
				}
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: true,
		},
		{
			name: "hoisted var initializer after call does not taint earlier cleared alias",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				current = [];
				clear(current);
				var current = flags;
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: true,
		},
		{
			name: "unconditional reassignment inside nested function shields outer declaration",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				let current = flags;
				function reset() {
					current = [];
					clear(current);
				}
				reset();
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: true,
		},
		{
			name: "unconditional reassignment before call inside loop shields later hoisted var in same loop",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				for (let i = 0; i < 2; i++) {
					current = [];
					clear(current);
					var current = flags;
				}
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: true,
		},
		{
			name: "unconditional reassignment before call inside loop shields later assignment in same loop",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				let current: string[] = [];
				for (let i = 0; i < 2; i++) {
					current = [];
					clear(current);
					current = flags;
				}
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: true,
		},
		{
			name: "outer reassignment before loop does not shield inner loop back-edge hoisted var",
			code: `
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				current = [];
				for (let i = 0; i < 2; i++) {
					clear(current);
					var current = flags;
				}
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "async function suspension between overwrite and call still allows outer hoisted var",
			code: `
				declare const p: Promise<void>;
				function clear(list: string[]) { list.length = 0; }
				const flags = ["g"];
				async function reset() {
					current = [];
					await p;
					clear(current);
				}
				reset();
				var current = flags;
				const re = new RegExp("a", ` + "`${flags}`" + `);
			`,
			wantKnown: false,
		},
		{
			name: "for-of without mutation or escape does not taint original RegExp",
			code: `
				const base = /a/g;
				for (const item of [base]) { void item; }
				const re = new RegExp(base);
			`,
			wantKnown: true,
		},
		{
			name: "for-of mutating unrelated RegExp does not taint original RegExp",
			code: `
				const base = /a/g;
				const other = /b/g;
				for (const item of [other]) item.compile("b");
				const re = new RegExp(base);
			`,
			wantKnown: true,
		},
		{
			name: "mutation before for-of rebinds loop variable does not taint original RegExp",
			code: `
				const base = /a/g;
				let item = /b/g;
				item.compile("b");
				for (item of [base]) {}
				const re = new RegExp(base);
			`,
			wantKnown: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rootDir := fixtures.GetRootDir()
			filePath := tspath.ResolvePath(rootDir.Dir, "for-of-regexp.ts")
			fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: tc.code})
			program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
			assert.NilError(t, err)
			source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
			assert.Assert(t, source != nil)
			typeChecker, done := program.GetTypeChecker(t.Context())
			defer done()
			init := findVariableInitializer(t, source, "re")

			for _, mode := range []string{"checker", "references"} {
				t.Run(mode, func(t *testing.T) {
					var evaluator *StaticStringEvaluator
					if mode == "checker" {
						evaluator = NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, nil)
					} else {
						resolver := &staticEvaluatorTestResolver{resolver: binder.NameResolver{Globals: source.Locals}}
						evaluator = NewStaticStringEvaluatorWithCallEscapes(nil, source, resolver)
					}
					pattern, flags, known := evaluator.EvalControlFlowRegExp(init)
					if known != tc.wantKnown || (known && (pattern != "a" || flags != "g")) {
						t.Fatalf("EvalControlFlowRegExp = (%q, %q, %v), want known = %v", pattern, flags, known, tc.wantKnown)
					}
				})
			}
		})
	}

	t.Run("for-of over primitive-only array does not taint array elements or builtin methods", func(t *testing.T) {
		rootDir := fixtures.GetRootDir()
		filePath := tspath.ResolvePath(rootDir.Dir, "for-of-primitives.ts")
		code := `
			declare function log(s: string): void;
			declare function read(s: string): unknown;
			const flags = ["g", "i"];
			for (const f of flags) { log(f); }
			read(flags[0]);
		`
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
		program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		assert.NilError(t, err)
		source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
		assert.Assert(t, source != nil)
		typeChecker, done := program.GetTypeChecker(t.Context())
		defer done()
		arg := findReadArg(t, source)
		arrExpr := arg.AsElementAccessExpression().Expression

		for _, mode := range []string{"checker", "references"} {
			t.Run(mode, func(t *testing.T) {
				var evaluator *StaticStringEvaluator
				if mode == "checker" {
					evaluator = NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, nil)
				} else {
					resolver := &staticEvaluatorTestResolver{resolver: binder.NameResolver{Globals: source.Locals}}
					evaluator = NewStaticStringEvaluatorWithCallEscapes(nil, source, resolver)
				}
				if got, ok := evaluator.EvalAtRead(arg); !ok || got != "g" {
					t.Fatalf("EvalAtRead(flags[0]) = (%q, %v), want (\"g\", true)", got, ok)
				}
				if !evaluator.HasBuiltinArrayMethods(arrExpr) {
					t.Fatalf("HasBuiltinArrayMethods(flags) = false, want true")
				}
			})
		}
	})
}
