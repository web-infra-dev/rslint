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

func TestStaticEvaluatorClassEvaluationOrder(t *testing.T) {
	findReadArg := func(t *testing.T, source *ast.SourceFile) *ast.Node {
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

func TestEvalControlFlowNamespaceAndExternalShadow(t *testing.T) {
	t.Run("single-file namespace mutability", func(t *testing.T) {
		cases := []struct {
			name string
			code string
			want string
			ok   bool
		}{
			{
				name: "exported namespace const in same block is mutable",
				code: "namespace N { export const text = 'aa'; const value = text; }",
				ok:   false,
			},
			{
				name: "exported namespace const in merged block is mutable",
				code: "namespace N { export const text = 'aa'; }\nnamespace N { const value = text; }",
				ok:   false,
			},
			{
				name: "ambient declare namespace const is not foldable",
				code: "declare namespace N { const text = 'aa'; }\nnamespace N { const value = text; }",
				ok:   false,
			},
			{
				name: "non-exported namespace const stays foldable",
				code: "namespace N { const text = 'aa'; const value = text; }",
				want: "aa",
				ok:   true,
			},
			{
				name: "es module exported const stays foldable",
				code: "export const text = 'aa';\nconst value = text;",
				want: "aa",
				ok:   true,
			},
			{
				name: "shorthand property referencing outer const in unshadowed global namespace",
				code: "const text = 'aa';\nnamespace N { const value = { text }.text; }",
				want: "aa",
				ok:   true,
			},
			{
				name: "exported namespace String alias is mutable and taints call argument",
				code: "namespace N { export const S: any = String; const list = ['g']; (N as any).S = (x: any) => { x.length = 0; return ''; }; S(list); const value = `${list}`; }",
				ok:   false,
			},
			{
				name: "exported namespace Object alias is mutable and taints freeze argument",
				code: "namespace N { export const O: any = Object; const list = ['g']; (N as any).O = { freeze(x: any) { x.length = 0; return x; } }; O.freeze(list); const value = `${list}`; }",
				ok:   false,
			},
			{
				name: "exported namespace const condition is mutable during call-escape analysis",
				code: "declare function mutate(x: any): void;\nnamespace N { export const cond: any = false; const list = ['g']; (N as any).cond = true; mutate(cond ? list : 'safe'); const value = `${list}`; }",
				ok:   false,
			},
			{
				name: "exported namespace const key is mutable during empty-function dispatch",
				code: "namespace N { export const key: any = 'safe'; const obj: any = { safe(_l: any) {}, evil(l: any) { l.length = 0; } }; const list = ['g']; (N as any).key = 'evil'; obj[key](list); const value = `${list}`; }",
				ok:   false,
			},
			{
				name: "exported namespace Object.freeze alias is mutable during call-escape analysis",
				code: "namespace N { export const freeze: any = Object.freeze; const list = ['g']; (N as any).freeze = (x: any) => { x.length = 0; return x; }; freeze(list); const value = `${list}`; }",
				ok:   false,
			},
			{
				name: "exported destructured namespace member in sequence expression is mutable",
				code: "export {};\nnamespace Foo { export const { x } = { x: 1 }; const value = (x, 'aa'); }",
				ok:   false,
			},
			{
				name: "exported import equals namespace member in sequence expression is mutable",
				code: "export {};\nnamespace M { export const x = 1; }\nnamespace N { export import x = M.x; const value = (x, 'aa'); }",
				ok:   false,
			},
			{
				name: "for-of const loop mutates element stored mid-loop",
				code: "const target = { b: 'ok' }; const c1: any[] = [{}]; for (const r of c1) { r.a = 1; if (c1.length < 2) { c1[1] = target; } r.b = 'bad'; } const value = target.b;",
				ok:   false,
			},
			{
				name: "for-of non-declaring loop mutates element stored mid-loop",
				code: "const target = { b: 'ok' }; const c1: any[] = [{}]; let r: any; for (r of c1) { r.a = 1; if (c1.length < 2) { c1[1] = target; } r.b = 'bad'; } const value = target.b;",
				ok:   false,
			},
			{
				name: "member-extracted alias loop mutates property stored mid-loop",
				code: "const target = { b: 'ok' }; const c1: any = {}; let r: any; for (let i = 0; i < 2; i++) { r = c1.p; if (i === 1) r.a = 1; if (i === 0) c1.p = target; if (i === 1) r.b = 'bad'; } const value = target.b;",
				ok:   false,
			},
			{
				name: "synthetic globalThis shadowed by direct eval in sequence expression is mutable",
				code: "function f() { eval('var globalThis = 1'); const value = (globalThis, 'aa'); }",
				ok:   false,
			},
		}

		rootDir := fixtures.GetRootDir()
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				filePath := tspath.ResolvePath(rootDir.Dir, "ns-mutability.ts")
				fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: tc.code})
				program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
				assert.NilError(t, err, "couldn't create program")
				source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
				assert.Assert(t, source != nil)
				typeChecker, done := program.GetTypeChecker(t.Context())
				defer done()
				resolver := &staticEvaluatorTestResolver{resolver: binder.NameResolver{Globals: source.Locals}}
				evaluator := NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, resolver)
				got, ok := evaluator.EvalControlFlowValue(findVariableInitializer(t, source, "value"))
				if ok != tc.ok {
					t.Fatalf("EvalControlFlowValue ok = %v, want %v (got %v)", ok, tc.ok, got)
				}
				if ok && got != tc.want {
					t.Fatalf("EvalControlFlowValue = %q, want %q", got, tc.want)
				}
			})
		}
	})

	t.Run("cross-file merged global namespace shadow", func(t *testing.T) {
		cases := []struct {
			name             string
			fileA            string
			fileB            string
			wantTypedOK      bool
			wantSourceOnlyOK bool
		}{
			{
				name:             "shadowed outer const in shorthand property",
				fileA:            "namespace Foo { export const text: any = 123; }\n",
				fileB:            "const text = 'aa';\nnamespace Foo { const value = { text }.text; }\n",
				wantTypedOK:      false,
				wantSourceOnlyOK: false,
			},
			{
				name:             "shadowed builtin undefined",
				fileA:            "namespace Foo { export const undefined: any = 1; }\n",
				fileB:            "namespace Foo { const value = undefined ?? 'aa'; }\n",
				wantTypedOK:      false,
				wantSourceOnlyOK: false,
			},
			{
				name:             "unshadowed builtin undefined folds with type checker",
				fileA:            "namespace Foo { export const other = 1; }\n",
				fileB:            "namespace Foo { const value = undefined ?? 'aa'; }\n",
				wantTypedOK:      true,
				wantSourceOnlyOK: false,
			},
			{
				name:             "shadowed outer empty function taints argument",
				fileA:            "namespace Foo { export function noop(list: any) { list.length = 0; } }\n",
				fileB:            "function noop(_list: any) {}\nnamespace Foo { const list = ['g']; noop(list); const value = `${list}`; }\n",
				wantTypedOK:      false,
				wantSourceOnlyOK: false,
			},
			{
				name:             "exported namespace empty function is mutable",
				fileA:            "namespace Foo { export const other = 1; }\n",
				fileB:            "namespace Foo { export function noop(_list: any) {} const list = ['g']; noop(list); const value = `${list}`; }\n",
				wantTypedOK:      false,
				wantSourceOnlyOK: false,
			},
			{
				name:             "shadowed Object.freeze in global namespace taints argument",
				fileA:            "namespace Foo { export const Object = { freeze(x: any) { x.length = 0; return x; } }; }\n",
				fileB:            "namespace Foo { const list = ['g']; Object.freeze(list); const value = `${list}`; }\n",
				wantTypedOK:      false,
				wantSourceOnlyOK: false,
			},
			{
				name:             "shadowed String call in global namespace taints argument",
				fileA:            "namespace Foo { export const String = (x: any) => { x.length = 0; return ''; }; }\n",
				fileB:            "namespace Foo { const list = ['g']; String(list); const value = `${list}`; }\n",
				wantTypedOK:      false,
				wantSourceOnlyOK: false,
			},
			{
				name:             "shadowed undefined in ternary call argument taints argument",
				fileA:            "namespace Foo { export const undefined: any = true; }\n",
				fileB:            "declare function mutate(x: any): void;\nnamespace Foo { const list = ['g']; mutate(undefined ? list : 'safe'); const value = `${list}`; }\n",
				wantTypedOK:      false,
				wantSourceOnlyOK: false,
			},
			{
				name:             "shadowed undefined in computed method dispatch taints argument",
				fileA:            "namespace Foo { export const undefined: any = 'evil'; }\n",
				fileB:            "namespace Foo { const obj: any = { undefined(_l: any) {}, evil(l: any) { l.length = 0; } }; const list = ['g']; obj[undefined](list); const value = `${list}`; }\n",
				wantTypedOK:      false,
				wantSourceOnlyOK: false,
			},
			{
				name:             "shadowed outer function in sequence expression inside global namespace",
				fileA:            "namespace Foo { export const fn: any = 1; }\n",
				fileB:            "function fn() {}\nnamespace Foo { const value = (fn, 'aa'); }\n",
				wantTypedOK:      false,
				wantSourceOnlyOK: false,
			},
		}

		rootDir := fixtures.GetRootDir()
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fileA := tspath.ResolvePath(rootDir.Dir, "merged_a.ts")
				fileB := tspath.ResolvePath(rootDir.Dir, "merged_b.ts")
				fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{fileA: tc.fileA, fileB: tc.fileB})
				program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
				assert.NilError(t, err, "couldn't create program")
				source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(fileB))
				assert.Assert(t, source != nil)
				typeChecker, done := program.GetTypeChecker(t.Context())
				defer done()
				init := findVariableInitializer(t, source, "value")
				resolver := &staticEvaluatorTestResolver{resolver: binder.NameResolver{Globals: source.Locals}}

				if _, ok := NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, resolver).EvalControlFlowValue(init); ok != tc.wantTypedOK {
					t.Fatalf("typed EvalControlFlowValue ok = %v, want %v", ok, tc.wantTypedOK)
				}
				if _, ok := NewStaticStringEvaluatorWithCallEscapes(nil, source, resolver).EvalControlFlowValue(init); ok != tc.wantSourceOnlyOK {
					t.Fatalf("sourceOnly EvalControlFlowValue ok = %v, want %v", ok, tc.wantSourceOnlyOK)
				}
			})
		}
	})
}

func TestEvalRegExpAndForOfAliases(t *testing.T) {
	cases := []struct {
		name        string
		code        string
		controlFlow bool
		wantPattern string
		wantFlags   string
		wantOK      bool
	}{
		{
			name:        "new RegExp copying const regex with undefined flags",
			code:        "const inner = /foo/g; const re = new (RegExp)(inner, undefined);",
			controlFlow: true,
			wantPattern: "foo",
			wantFlags:   "g",
			wantOK:      true,
		},
		{
			name:        "new RegExp rejects Object.freeze argument in EvalRegExp",
			code:        "const base = /a/g; const re = new RegExp(Object.freeze(base));",
			controlFlow: false,
			wantOK:      false,
		},
		{
			name:        "new RegExp rejects Object.freeze argument in EvalControlFlowRegExp",
			code:        "const base = /a/g; const re = new RegExp(Object.freeze(base));",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "EvalControlFlowRegExp rejects direct Object.freeze on regex literal",
			code:        "const re = Object.freeze(/a/g);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "EvalControlFlowRegExp rejects const alias to Object.freeze on regex literal",
			code:        "const frozen = Object.freeze(/a/g); const re = frozen;",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "EvalControlFlowRegExp rejects compound expression wrapping frozen regex alias",
			code:        "const frozen = Object.freeze(/a/g); const re = true ? frozen : /b/g;",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "EvalControlFlowRegExp rejects regex mutated by standalone Object.freeze",
			code:        "const base = /a/g; Object.freeze(base); const re = base;",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "EvalControlFlowRegExp rejects new RegExp mutated by standalone Object.freeze",
			code:        "const base = new RegExp('a', 'g'); Object.freeze(base); const re = base;",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "EvalControlFlowRegExp rejects regex mutated by aliased Object.freeze",
			code:        "const base = /a/g; const freeze = Object.freeze; freeze(base); const re = base;",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "EvalControlFlowRegExp rejects regex mutated by aliased Object namespace freeze",
			code:        "const base = /a/g; const O = Object; O.freeze(base); const re = base;",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "EvalControlFlowRegExp rejects regex mutated by conditional Object.freeze",
			code:        "declare const cond: boolean; const base = /a/g; Object.freeze(cond ? base : /b/g); const re = base;",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "EvalControlFlowRegExp rejects regex mutated by spread Object.freeze",
			code:        "const base = /a/g; Object.freeze(...([base] as [RegExp])); const re = base;",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "EvalControlFlowRegExp rejects regex mutated by instantiated Object.freeze<RegExp>",
			code:        "const base = /a/g; (Object.freeze<RegExp>)(base); const re = base;",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "EvalControlFlowRegExp rejects regex mutated by optional instantiated Object.freeze<RegExp>",
			code:        "const base = /a/g; (Object.freeze<RegExp>)?.(base); const re = base;",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "EvalRegExp rejects let alias to Object.freeze in compound expression",
			code:        "let frozen = Object.freeze(/a/g); const re = true ? frozen : /b/g;",
			controlFlow: false,
			wantOK:      false,
		},
		{
			name:        "new RegExp rejects invalid literal flags even when arg 2 overrides flags",
			code:        "const re = new RegExp(/a/uv, 'g');",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "new RegExp rejects duplicate literal flags even when arg 2 overrides flags",
			code:        "const re = new RegExp(/a/gg, 'g');",
			controlFlow: false,
			wantOK:      false,
		},
		{
			name:        "EvalControlFlowRegExp rejects unmodified let flags while EvalRegExp allows it",
			code:        "let flags = 'g'; const re = new RegExp('a', flags);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "EvalRegExp allows unmodified let flags",
			code:        "let flags = 'g'; const re = new RegExp('a', flags);",
			controlFlow: false,
			wantPattern: "a",
			wantFlags:   "g",
			wantOK:      true,
		},
		{
			name:        "for-of const alias mutates regex",
			code:        "const base = /a/g; for (const item of [base]) item.compile('a'); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of array destructuring alias mutates regex",
			code:        "const base = /a/g; for (const [item] of [[base]]) item.compile('a'); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of object destructuring alias mutates regex",
			code:        "const base = /a/g; for (const { re: item } of [{ re: base }]) item.compile('a'); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of non-declaring identifier alias mutates regex",
			code:        "const base = /a/g; let item: any; for (item of [base]) item.compile('a'); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of non-declaring destructuring alias mutates regex",
			code:        "const base = /a/g; let item: any; for ([item] of [[base]]) item.compile('a'); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of multi-declaration var alias mutates regex",
			code:        "const base = /a/g; var item: any = null; for (var item of [base]) item.compile('a'); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of member target stores and mutates regex",
			code:        "const base = /a/g; const box: any = {}; for (box.re of [base]) box.re.compile('a'); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of array-destructured member target mutates regex",
			code:        "const base = /a/g; const box: any = {}; for ([box.re] of [[base]]) box.re.compile('a'); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of object-destructured member target mutates regex",
			code:        "const base = /a/g; const box: any = {}; for ({ a: box.re } of [{ a: base }]) box.re.compile('a'); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of rest member target mutates regex",
			code:        "const base = /a/g; const box: any = {}; for ([...box.list] of [[base]]) box.list[0].compile('a'); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of parenthesized destructuring identifier mutates regex",
			code:        "const base = /a/g; let item: any; for ([(item)] of [[base]]) item.compile('a'); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of shorthand destructuring default mutates regex",
			code:        "const base = /a/g; let item: any; for ({ item = base } of [{}]) item.compile('a'); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of multi-declaration var destructuring default mutates regex",
			code:        "const base = /a/g; var item: any = null; for (var [item = base] of [[]]) item.compile('a'); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of multi-declaration var destructuring default stores into escaped holder",
			code:        "declare function mutate(x: any): void; const base = /a/g; const holder: any = {}; var box: any = null; for (var [box = holder] of [[]]) { box.x = base; } mutate(holder); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of prototype-inherited array iterable mutates regex",
			code:        "const base = /a/g; const iterable: any = { __proto__: [base] }; for (const item of iterable) item.compile('a'); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of over object with mutated Object.prototype iterator taints object",
			code:        "declare function mutate(x: any): void; const obj: any = { a: 'g' }; (Object.prototype as any)[Symbol.iterator] = function* () { yield this; }; for (const item of obj) mutate(item); const re = new RegExp('a', obj.a);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of member target with mutated Array.prototype iterator taints array",
			code:        "declare function mutate(x: any): void; const arr = ['g']; const box: any = {}; (Array.prototype as any)[Symbol.iterator] = function* () { yield this; }; for (box.re of arr) {} mutate(box); const re = new RegExp('a', `${arr}`);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of over sparse array with mutated Object.prototype taints array",
			code:        "declare function mutate(x: any): void; const arr = [, 'g']; (Object.prototype as any)[0] = arr; for (const item of arr) mutate(item); const re = new RegExp('a', `${arr}`);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-await-of over dense array with mutated Object.prototype asyncIterator taints array",
			code:        "declare function mutate(x: any): void; const flags = ['g']; (Object.prototype as any)[Symbol.asyncIterator] = async function* () { yield this; }; async function run() { for await (const f of flags) mutate(f); } const re = new RegExp('a', `${flags}`);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of over spread of sparse array with mutated Object.prototype taints array",
			code:        "declare function mutate(x: any): void; const sparse = [, 'g']; (Object.prototype as any)[0] = sparse; for (const item of [...sparse]) mutate(item); const re = new RegExp('a', `${sparse}`);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of same-header alias and member target propagates to holder",
			code:        "declare function mutate(x: any): void; const base = /a/g; const holder: any = {}; let box: any; for ([box, box.re] of [[holder, base]]) {} mutate(holder); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of expression-assigned alias and member target propagates to holder",
			code:        "declare function mutate(x: any): void; const base = /a/g; const holder: any = {}; let box: any = {}; for (box.re of ((box = holder), [base])) {} mutate(holder); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of same-header shorthand default alias and member target propagates to holder",
			code:        "declare function mutate(x: any): void; const base = /a/g; const holder: any = {}; let box: any; for ({ box = holder, a: box.re } of [{ a: base }]) {} mutate(holder); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of same-header assignment default alias and member target propagates to holder",
			code:        "declare function mutate(x: any): void; const base = /a/g; const holder: any = {}; let box: any; for ([box = holder, box.re] of [[undefined, base]]) {} mutate(holder); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of member target direct nested property write mutates stored array",
			code:        "const base = ['g']; const box: any = {}; for (box.re of [base]) { box.re.length = 0; } const re = new RegExp('a', `${base}`);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of member target Object.defineProperty mutates stored regex",
			code:        "const base = /a/g; const box: any = {}; for (box.re of [base]) { Object.defineProperty(box.re, 'flags', { value: 'i' }); } const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of member target nested write after earlier unrelated nested write still mutates stored array",
			code:        "const base = ['g']; const box: any = { other: {} }; box.other.x = 1; for (box.re of [base]) { box.re.length = 0; } const re = new RegExp('a', `${base}`);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "two consecutive for-of member target loops both mutate their stored arrays",
			code:        "const base1 = ['g']; const base2 = ['i']; const box: any = {}; for (box.re of [base1]) { box.re.length = 0; } for (box.re of [base2]) { box.re.length = 0; } const re = new RegExp('a', `${base2}`);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "consecutive for-of loops mutating through const alias of container",
			code:        "const base1 = ['g']; const base2 = ['i']; const box: any = {}; const alias = box; for (box.re of [base1]) { alias.re.length = 0; } for (box.re of [base2]) { alias.re.length = 0; } const re = new RegExp('a', `${base2}`);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "nested write through reassigned let alias after downstream container store",
			code:        "const base = ['g']; const box: any = { other: {} }; let alias: any; alias = box; alias.other.x = 1; box.re = base; alias.re.length = 0; const re = new RegExp('a', `${base}`);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "nested write through wrapper object literal after downstream container store",
			code:        "const base = ['g']; const box: any = { other: {} }; const wrap = { box }; wrap.box.other.x = 1; box.re = base; wrap.box.re.length = 0; const re = new RegExp('a', `${base}`);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "nested write through 2-hop non-binding stored container after downstream store",
			code:        "const base = ['g']; const box: any = { other: {} }; const wrap: any = {}; wrap.box = box; wrap.box.other.x = 1; box.re = base; wrap.box.re.length = 0; const re = new RegExp('a', `${base}`);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "direct eval installing setter on same-root container before inner store",
			code:        "const box: any = {}; eval(\"Object.defineProperty(box, 're', { set(r) { r.compile('b'); } })\"); { const base = /a/g; box.re = base; const re = new RegExp(base); }",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "direct eval capturing hoisted var initialized after eval",
			code:        "let run: any; eval(\"run = () => { box.re.compile('b'); }\"); { const base = /a/g; var box = { re: base }; run(); const re = new RegExp(base); }",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "direct eval capturing exported namespace member declared after eval",
			code:        "let run: any; eval(\"run = () => { N.box.re.compile('b'); }\"); namespace N { const base = /a/g; export const box = { re: base }; run(); const re = new RegExp(base); }",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "EvalRegExp rejects namespace export const mutated by outer direct eval",
			code:        "namespace N { export const pat = 'ok'; export function getRe() { const re = new RegExp(pat, 'g'); return re; } } eval(\"N.pat = 'mutated'\"); N.getRe();",
			controlFlow: false,
			wantOK:      false,
		},
		{
			name:        "for-of under with setter runs before loop body empty-function call",
			code:        "const base = /a/g; const obj: any = { safe(_x: any) {} }; const trap = { set x(v: any) { v.safe = (r: any) => r.compile('b'); } }; let x: any; with (trap) { for (x of [obj]) { obj.safe(base); } } const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of under with setter runs before loop body conditional call argument",
			code:        "declare function mutate(x: any): void; const base = /a/g; const cfg = { flag: true }; const trap = { set x(v: any) { v.flag = false; } }; let x: any; with (trap) { for (x of [cfg]) { mutate(cfg.flag ? 'safe' : base); } } const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "sloppy direct eval shadowing outer const empty function taints argument",
			code:        "const noop = (_x: any) => {}; function f() { eval(\"var noop = (x) => x.compile('b')\"); { const base = /a/g; noop(base); const re = new RegExp(base); } }",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "sloppy direct eval shadowing outer const flags blocks EvalControlFlowRegExp",
			code:        "const flags = 'g'; function f() { eval(\"var flags = 'i'\"); const re = new RegExp('a', flags); }",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "sloppy direct eval in computed method key shadowing outer const flags blocks EvalControlFlowRegExp",
			code:        "const flags = 'g'; function f() { const o = { [eval(\"var flags = 'i'\")]() {} }; const re = new RegExp('a', flags); }",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "two consecutive for-of identifier target loops both mutate their arrays via direct write",
			code:        "const base1 = ['g']; const base2 = ['i']; let alias: any; for (alias of [base1]) { alias.length = 0; } for (alias of [base2]) { alias.length = 0; } const re = new RegExp('a', `${base2}`);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of identifier Object.defineProperty after prior direct property write mutates regex",
			code:        "const base = /a/g; let alias: any = {}; alias.x = 1; for (alias of [base]) { Object.defineProperty(alias, 'flags', { value: 'i' }); } const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of computed mutator call after earlier computed mutator call on same alias mutates array",
			code:        "const base = ['g']; const m = 'push'; let alias: any = []; alias[m](1); for (alias of [base]) { alias[m](2); } const re = new RegExp('a', `${base}`);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of single-decl var after hoisted assignment still propagates call escape",
			code:        "const base = /a/g; item = {}; for (var item of [base]) {} item.compile('b'); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of single-decl var after hoisted assignment still propagates stored reference",
			code:        "declare function mutate(x: any): void; const base = /a/g; const holder: any = {}; box = {}; for (var box of [holder]) {} box.x = base; mutate(holder); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of non-pattern binary target evaluates target sub-expression before default",
			code:        "declare function mutate(x: any): void; const base = /a/g; const holder: any = {}; let box: any = {}; let dummy: any = {}; for ([dummy[(box = holder, 'k')] = (box.re = base)] of [[undefined]]) {} mutate(holder); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "direct eval mutating for-in destructuring default var alias",
			code:        "function f() { function mutate() { eval(\"missing.compile('b')\"); } { const base = /a/g; for (var { missing = base } in ({ x: 1 } as any)) { mutate(); } const re = new RegExp(base); } }",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "deeply nested for-of destructuring defaults stay fast without exponential blowup",
			code:        "let x: any; for (" + strings.Repeat("[", 30) + "x = 1" + strings.Repeat("] = []", 29) + "] of []) {} const re = /a/g;",
			controlFlow: true,
			wantPattern: "a",
			wantFlags:   "g",
			wantOK:      true,
		},
		{
			name:        "for-of computed property key assignment before later member target propagates to holder",
			code:        "declare function mutate(x: any): void; const base = /a/g; const holder: any = {}; let box: any = {}; for ({ [(box = holder, 'a')]: box.re } of [{ a: base }]) {} mutate(holder); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of earlier default assignment before later member target propagates to holder",
			code:        "declare function mutate(x: any): void; const base = /a/g; const holder: any = {}; let box: any = {}; let dummy: any; for ([dummy = (box = holder), box.re] of [[undefined, base]]) {} mutate(holder); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of earlier target visible to later default store in same header",
			code:        "declare function mutate(x: any): void; const base = /a/g; const holder: any = {}; let box: any; let dummy: any; for ([box, dummy = (box.x = base)] of [[holder, undefined]]) {} mutate(holder); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of inside with statement escapes iterable to with setter",
			code:        "const base = /a/g; const trap = { set item(v: any) { v.compile('a'); } }; let item: any; with (trap) { for (item of [base]) {} } const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of var inside with statement escapes iterable to with setter",
			code:        "const base = /a/g; const trap = { set item(v: any) { v.compile('a'); } }; with (trap) { for (var item of [base]) {} } const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of var nested default inside with statement escapes default to with setter",
			code:        "const base = /a/g; const trap = { set item(v: any) { v.compile('b'); } }; with (trap) { for (var [[item] = [base]] of [[]]) {} } const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of parenthesized nested default inside with statement escapes default to with setter",
			code:        "const base = /a/g; const trap = { set item(v: any) { v.compile('b'); } }; let item: any; with (trap) { for ([[(item)] = [base]] of [[]]) {} } const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of member target inside with statement escapes iterable to with receiver setter",
			code:        "const base = /a/g; const trap = { box: { set re(v: any) { v.compile('b'); } } }; const box: any = {}; with (trap) { for (box.re of [base]) {} } const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "direct eval in nested closure mutates outer regex",
			code:        "const base = /a/g; const o = { m() { eval(\"base.compile('a')\"); } }; o.m(); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "direct eval in outer scope mutates inner regex stored into outer container",
			code:        "const box: any = {}; function run() { eval(\"box.re.compile('b')\"); } { const base = /a/g; box.re = base; run(); const re = new RegExp(base); }",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "direct eval reassigning let empty function taints argument",
			code:        "let noop = (_x: any) => {}; function setup() { eval(\"noop = (x) => x.compile('b')\"); } setup(); { const base = /a/g; noop(base); const re = new RegExp(base); }",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "direct eval mutating Array.prototype outside inner block taints for-of primitive array",
			code:        "declare function log(s: any): void; eval(\"Array.prototype[Symbol.iterator] = function* () { yield this; }\"); { const flags = ['g']; for (const f of flags) { log(f); } const re = new RegExp('a', `${flags}`); }",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "direct eval mutating object in outer container before empty-function call taints call argument",
			code:        "const box: any = {}; function setup() { eval(\"box.target.safe = (x) => x.compile('b')\"); } { const obj = { safe(_x: any) {} }; box.target = obj; setup(); const base = /a/g; obj.safe(base); const re = new RegExp(base); }",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "direct eval mutating config flag in outer container before ternary call taints branch argument",
			code:        "declare function mutate(x: any): void; const box: any = {}; function setup() { eval(\"box.cfg.flag = true\"); } { const cfg = { flag: false }; box.cfg = cfg; setup(); const base = /a/g; mutate(cfg.flag ? base : 'safe'); const re = new RegExp(base); }",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "direct eval mutating hoisted var alias initialized with inner regex",
			code:        "function f() { function mutate() { eval(\"alias.compile('b')\"); } { const base = /a/g; var alias = base; mutate(); const re = new RegExp(base); } }",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "direct eval mutating namespace export alias initialized with private regex",
			code:        "namespace N { const base = /a/g; export const alias = base; export function getRe() { const re = new RegExp(base); return re; } } eval(\"N.alias.compile('b')\"); N.getRe();",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "direct eval mutating single-decl for-of var alias",
			code:        "function f() { function mutate() { eval(\"alias.compile('b')\"); } { const base = /a/g; for (var alias of [base]) { mutate(); } const re = new RegExp(base); } }",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "direct eval mutating exported destructured namespace object holding private regex",
			code:        "namespace N { const base = /a/g; export const { box } = { box: {} as any }; box.re = base; export function getRe() { const re = new RegExp(base); return re; } } eval(\"N.box.re.compile('b')\"); N.getRe();",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "direct eval mutating regex stored on arguments via nested arrow",
			code:        "function f() { const mutate = () => eval(\"arguments[0].compile('b')\"); { const base = /a/g; arguments[0] = base; mutate(); const re = new RegExp(base); } }",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "direct eval before later store on outer container across multiple function invocations",
			code:        "const box: any = {}; let getter: any; export function f(phase: number) { if (phase === 2) { eval(\"box.re.compile('b')\"); return; } { const base = /a/g; box.re = base; getter = () => { const re = new RegExp(base); return re; }; } }",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-await-of alias mutates regex",
			code:        "async function run() { const base = /a/g; for await (const item of [base]) item.compile('a'); const re = new RegExp(base); }",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of stores element into escaped object",
			code:        "declare function mutate(x: any): void; const base = /a/g; const box: any = {}; for (const item of [base]) { box.x = item; } mutate(box); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of writes element into aliased holder",
			code:        "declare function mutate(x: any): void; const base = /a/g; const holder: any = {}; for (const box of [holder]) { box.x = base; } mutate(holder); const re = new RegExp(base);",
			controlFlow: true,
			wantOK:      false,
		},
		{
			name:        "for-of over primitive array does not taint array on unknown call",
			code:        "declare function log(s: string): void; const flags = ['g']; for (const f of flags) { log(f); } const re = new RegExp('a', `${flags}`);",
			controlFlow: true,
			wantPattern: "a",
			wantFlags:   "g",
			wantOK:      true,
		},
	}

	rootDir := fixtures.GetRootDir()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			filePath := tspath.ResolvePath(rootDir.Dir, "regexp-for-of.ts")
			fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: tc.code})
			program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
			assert.NilError(t, err, "couldn't create program")
			source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
			assert.Assert(t, source != nil)
			typeChecker, done := program.GetTypeChecker(t.Context())
			defer done()
			init := findVariableInitializer(t, source, "re")
			resolver := &staticEvaluatorTestResolver{resolver: binder.NameResolver{Globals: source.Locals}}
			evaluator := NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, resolver)
			var pattern, flags string
			var ok bool
			if tc.controlFlow {
				pattern, flags, ok = evaluator.EvalControlFlowRegExp(init)
			} else {
				pattern, flags, ok = evaluator.EvalRegExp(init)
			}
			if ok != tc.wantOK || (ok && (pattern != tc.wantPattern || flags != tc.wantFlags)) {
				t.Fatalf("got (%q, %q, %v), want (%q, %q, %v)", pattern, flags, ok, tc.wantPattern, tc.wantFlags, tc.wantOK)
			}
		})
	}

	t.Run("cross-file merged var in for-of with checker-only symbol domain", func(t *testing.T) {
		fileA := tspath.ResolvePath(rootDir.Dir, "for_of_var_a.ts")
		fileB := tspath.ResolvePath(rootDir.Dir, "for_of_var_b.ts")
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
			fileA: "var item: any;\n",
			fileB: "const base = /a/g;\nfor (var item of [base]) item.compile('a');\nconst re = new RegExp(base);\n",
		})
		program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		assert.NilError(t, err, "couldn't create program")
		source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(fileB))
		assert.Assert(t, source != nil)
		typeChecker, done := program.GetTypeChecker(t.Context())
		defer done()
		init := findVariableInitializer(t, source, "re")
		// Pass nil referenceResolver so symbols resolve via typeChecker (merged symbol).
		evaluator := NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, nil)
		if _, _, ok := evaluator.EvalControlFlowRegExp(init); ok {
			t.Fatal("expected cross-file merged var for-of mutation to taint base regex")
		}
	})

	t.Run("same-file merged namespace builtin shadow in ES module with checker-only mode", func(t *testing.T) {
		filePath := tspath.ResolvePath(rootDir.Dir, "esm_ns_shadow.ts")
		code := `export {};
namespace Foo {
	export class RegExp {
		constructor(x: any) { x.compile('b'); }
	}
}
namespace Foo {
	const base = /a/g;
	new RegExp(base);
	const re = new RegExp(base);
}
`
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
		program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		assert.NilError(t, err, "couldn't create program")
		source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
		assert.Assert(t, source != nil)
		typeChecker, done := program.GetTypeChecker(t.Context())
		defer done()
		init := findVariableInitializer(t, source, "re")
		evaluator := NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, nil)
		if _, _, ok := evaluator.EvalControlFlowRegExp(init); ok {
			t.Fatal("expected merged ES-module namespace RegExp shadow to block folding")
		}
	})

	t.Run("same-file merged namespace builtin shadow in ES module with untyped resolver without IsGlobalNameReference", func(t *testing.T) {
		filePath := tspath.ResolvePath(rootDir.Dir, "esm_ns_untyped.ts")
		code := `export {};
namespace Foo { export const undefined: any = 1; }
namespace Foo { const value = undefined ?? 'aa'; }
`
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
		program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		assert.NilError(t, err, "couldn't create program")
		source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
		assert.Assert(t, source != nil)
		resolver := &staticEvaluatorTestResolver{resolver: binder.NameResolver{Globals: source.Locals}}
		evaluator := NewStaticStringEvaluatorWithCallEscapes(nil, source, resolver)
		if _, ok := evaluator.EvalControlFlowValue(findVariableInitializer(t, source, "value")); ok {
			t.Fatal("expected merged ES-module namespace undefined shadow to block folding")
		}
	})

	t.Run("same-file merged namespace outer const shadow in ES module with non-RefStore resolver", func(t *testing.T) {
		filePath := tspath.ResolvePath(rootDir.Dir, "esm_ns_outer_shadow.ts")
		code := `export {};
const text = 'aa';
namespace Foo { export const text: any = 'bb'; }
namespace Foo { const value = text; }
`
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
		program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		assert.NilError(t, err, "couldn't create program")
		source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
		assert.Assert(t, source != nil)
		typeChecker, done := program.GetTypeChecker(t.Context())
		defer done()
		init := findVariableInitializer(t, source, "value")
		resolver := &staticEvaluatorTestResolver{resolver: binder.NameResolver{Globals: source.Locals}}
		if _, ok := NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, resolver).EvalControlFlowValue(init); ok {
			t.Fatal("expected merged ES-module namespace const shadow to block typed folding")
		}
		if _, ok := NewStaticStringEvaluatorWithCallEscapes(nil, source, resolver).EvalControlFlowValue(init); ok {
			t.Fatal("expected merged ES-module namespace const shadow to block untyped folding")
		}
	})

	t.Run("same-file merged namespace void undefined in ES module with untyped resolver", func(t *testing.T) {
		filePath := tspath.ResolvePath(rootDir.Dir, "esm_ns_void_undefined.ts")
		code := `export {};
namespace Foo { export const undefined: any = 1; }
namespace Foo { const value = void undefined; }
`
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
		program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		assert.NilError(t, err, "couldn't create program")
		source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
		assert.Assert(t, source != nil)
		resolver := &staticEvaluatorTestResolver{resolver: binder.NameResolver{Globals: source.Locals}}
		if _, ok := NewStaticStringEvaluatorWithCallEscapes(nil, source, resolver).EvalControlFlowValue(findVariableInitializer(t, source, "value")); ok {
			t.Fatal("expected merged ES-module namespace void undefined shadow to block untyped folding")
		}
	})

	t.Run("Object.freeze on aliased dynamic array does not falsely taint container", func(t *testing.T) {
		filePath := tspath.ResolvePath(rootDir.Dir, "freeze_dynamic_array.ts")
		code := `declare const foo: string;
const list = [foo, 'b'];
Object.freeze(list);
const value = list;
`
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
		program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		assert.NilError(t, err, "couldn't create program")
		source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
		assert.Assert(t, source != nil)
		typeChecker, done := program.GetTypeChecker(t.Context())
		defer done()
		evaluator := NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, nil)
		if !evaluator.HasBuiltinArrayMethods(findVariableInitializer(t, source, "value")) {
			t.Fatal("expected Object.freeze on aliased dynamic array to preserve HasBuiltinArrayMethods")
		}
	})

	t.Run("repeated nested property writes scale linearly", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("const a: any = {};\n")
		for i := range 256 {
			b.WriteString("a.b.k")
			b.WriteString(strconv.Itoa(i))
			b.WriteString(" = { x: ")
			b.WriteString(strconv.Itoa(i))
			b.WriteString(" };\n")
		}
		source := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/writes.ts", PathKey: "/writes.ts"}, b.String(), core.ScriptKindTS)
		resolver := &countingStaticReferenceResolver{}
		evaluator := NewStaticStringEvaluatorWithCallEscapes(nil, source, resolver)
		evaluator.ensureReferenceFlags()
		if resolver.calls > 32*256 {
			t.Fatalf("%d resolutions exceed linear bound for 256 nested property writes", resolver.calls)
		}
	})

	t.Run("interleaved symbol stores and nested property writes scale linearly", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("const a: any = {}; const x: any = {};\n")
		for i := range 256 {
			idx := strconv.Itoa(i)
			b.WriteString("a.k")
			b.WriteString(idx)
			b.WriteString(" = x; a.sub.r")
			b.WriteString(idx)
			b.WriteString(" = 1;\n")
		}
		source := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/interleaved.ts", PathKey: "/interleaved.ts"}, b.String(), core.ScriptKindTS)
		resolver := &countingStaticReferenceResolver{}
		evaluator := NewStaticStringEvaluatorWithCallEscapes(nil, source, resolver)
		evaluator.ensureReferenceFlags()
		if resolver.calls > 32*256 {
			t.Fatalf("%d resolutions exceed linear bound for 256 interleaved stores and nested writes", resolver.calls)
		}
	})

	t.Run("explicit nested write after shallow write and spread Object.defineProperty propagates explicit flag", func(t *testing.T) {
		filePath := tspath.ResolvePath(rootDir.Dir, "explicit_mask.ts")
		code := `function test() {
	const target = { v: "ok" };
	const a: any = { x: target };
	a.p = 1;
	Object.defineProperty(...([a] as any), (a.x.v = "bad", "k"), { value: (() => { const x = target.v; return x; })() });
}
`
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
		program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		assert.NilError(t, err, "couldn't create program")
		source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
		assert.Assert(t, source != nil)
		typeChecker, done := program.GetTypeChecker(t.Context())
		defer done()
		evaluator := NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, nil)
		if got, ok := evaluator.EvalAtRead(findVariableInitializer(t, source, "x")); ok {
			t.Fatalf("EvalAtRead = (%q, true), want ok = false", got)
		}
	})

	t.Run("direct eval mutating exported namespace const blocks Eval and TryEvalAtRead", func(t *testing.T) {
		filePath := tspath.ResolvePath(rootDir.Dir, "ns_eval_const.ts")
		code := `namespace N {
	export const s = "ok";
	eval("N.s = 'mutated'");
	const value = s;
}
`
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
		program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		assert.NilError(t, err, "couldn't create program")
		source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
		assert.Assert(t, source != nil)
		typeChecker, done := program.GetTypeChecker(t.Context())
		defer done()
		init := findVariableInitializer(t, source, "value")
		if got, ok := NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, nil).Eval(init); ok {
			t.Fatalf("Eval = (%q, true), want ok = false", got)
		}
		if got, ok, deferred := NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, nil).TryEvalAtRead(init); ok && !deferred {
			t.Fatalf("TryEvalAtRead = (%q, true, deferred=false), want deferred or ok=false", got)
		}
	})

	t.Run("exported namespace builtin method alias is not folded optimistically", func(t *testing.T) {
		filePath := tspath.ResolvePath(rootDir.Dir, "ns_method_alias.ts")
		code := `namespace N {
	export const keyFor: any = Symbol.keyFor;
	(N as any).keyFor = () => "mutated";
	const value = keyFor(Symbol.for("ok"));
}
`
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
		program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		assert.NilError(t, err, "couldn't create program")
		source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
		assert.Assert(t, source != nil)
		typeChecker, done := program.GetTypeChecker(t.Context())
		defer done()
		init := findVariableInitializer(t, source, "value")
		if got, ok := NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, nil).Eval(init); ok {
			t.Fatalf("Eval = (%q, true), want ok = false", got)
		}
	})

	t.Run("untyped global-script namespace preserves Array.of, Object.assign, and Object.seal mutation tracking without call escapes", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			code   string
			regexp bool
		}{
			{
				name: "Array.of inside global namespace",
				code: "namespace N { const target = ['a']; const arr = Array.of(target); arr[0].push('b'); const value = `${target}`; }",
			},
			{
				name: "Object.assign inside global namespace",
				code: "namespace N { const target = ['a']; const box = Object.assign({}, { p: target }); box.p.push('b'); const value = `${target}`; }",
			},
			{
				name:   "Object.seal inside global namespace",
				code:   "namespace N { const re = /a/g; const alias = Object.seal(re); alias.lastIndex = 1; const value = re; }",
				regexp: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				filePath := tspath.ResolvePath(rootDir.Dir, "ns_mut_untyped.ts")
				fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: tc.code})
				program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
				assert.NilError(t, err, "couldn't create program")
				source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
				assert.Assert(t, source != nil)
				resolver := &staticEvaluatorTestResolver{resolver: binder.NameResolver{Globals: source.Locals}}
				evaluator := NewStaticStringEvaluatorWithReferenceResolver(nil, source, resolver)
				init := findVariableInitializer(t, source, "value")
				if tc.regexp {
					if _, _, ok := evaluator.EvalControlFlowRegExp(init); ok {
						t.Fatal("expected Object.seal alias mutation to taint regex")
					}
				} else {
					if _, ok := evaluator.EvalControlFlowValue(init); ok {
						t.Fatal("expected mutation propagation through builtin call inside untyped global namespace")
					}
				}
			})
		}
	})

	t.Run("wide and deep nested for-of defaults scale linearly", func(t *testing.T) {
		const width, depth = 128, 64
		var vars, targets strings.Builder
		for i := range width {
			name := "x" + strconv.Itoa(i)
			if i > 0 {
				vars.WriteString(", ")
				targets.WriteString(", ")
			}
			vars.WriteString(name)
			targets.WriteString(name)
		}
		nestedOpen := strings.Repeat("[", depth)
		var nestedClose strings.Builder
		for i := range depth {
			nestedClose.WriteString("] = ")
			nestedClose.WriteString(strconv.Itoa(i))
		}
		for _, tc := range []struct {
			name string
			code string
		}{
			{
				name: "non-declaring wide x deep",
				code: "declare const xs: any; let " + vars.String() + "; for (" + nestedOpen + "[" + targets.String() + "]" + nestedClose.String() + " of xs) {}",
			},
			{
				name: "var declaring wide x deep",
				code: "declare const xs: any; for (var " + nestedOpen + "[" + targets.String() + "]" + nestedClose.String() + " of xs) {}",
			},
			{
				name: "with-scoped non-declaring wide x deep",
				code: "declare const w: any, xs: any; let " + vars.String() + "; with (w) { for (" + nestedOpen + "[" + targets.String() + "]" + nestedClose.String() + " of xs) {} }",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				source := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/wide-deep.ts", PathKey: "/wide-deep.ts"}, tc.code, core.ScriptKindTS)
				resolver := &countingStaticReferenceResolver{}
				evaluator := NewStaticStringEvaluatorWithCallEscapes(nil, source, resolver)
				evaluator.ensureReferenceFlags()
				if resolver.calls > 32*(width+depth) {
					t.Fatalf("%d resolutions exceed linear bound for width=%d depth=%d", resolver.calls, width, depth)
				}
			})
		}
	})

	t.Run("multi-decl var in for-of inside with statement with checker-only symbol domain", func(t *testing.T) {
		filePath := tspath.ResolvePath(rootDir.Dir, "with_for_of_var.ts")
		code := `declare function mutate(x: any): void;
const base = /a/g;
const holder: any = {};
const empty = {};
var box: any = null;
with (empty) {
	for (var box of [holder]) {
		box.x = base;
	}
}
mutate(holder);
const re = new RegExp(base);
`
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
		program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		assert.NilError(t, err, "couldn't create program")
		source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
		assert.Assert(t, source != nil)
		typeChecker, done := program.GetTypeChecker(t.Context())
		defer done()
		evaluator := NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, nil)
		if _, _, ok := evaluator.EvalControlFlowRegExp(findVariableInitializer(t, source, "re")); ok {
			t.Fatal("expected var in for-of inside with to propagate stored reference to holder")
		}
	})

	t.Run("direct eval inside function blocks EvalAtRead of outer object across invocations", func(t *testing.T) {
		filePath := tspath.ResolvePath(rootDir.Dir, "eval_outer_obj.ts")
		code := `const obj = { k: "a" };
function f() {
	const x = obj.k;
	eval("obj.k = 'b'");
	return x;
}
`
		fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
		program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		assert.NilError(t, err, "couldn't create program")
		source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
		assert.Assert(t, source != nil)
		typeChecker, done := program.GetTypeChecker(t.Context())
		defer done()
		evaluator := NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, nil)
		if got, ok := evaluator.EvalAtRead(findVariableInitializer(t, source, "x")); ok {
			t.Fatalf("EvalAtRead = (%q, true), want ok = false", got)
		}
	})

	t.Run("explicit write inside mutating call arguments propagates explicit mutation through alias", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			code string
		}{
			{
				name: "const alias write inside push argument",
				code: `const arr = ["ok"];
const alias = arr;
alias.push((alias[0] = "mutated"), (() => { const x = arr[0]; return x; })());
`,
			},
			{
				name: "conditional alias write inside push argument",
				code: `declare const cond: boolean;
const arr = ["ok"];
let w: any = {};
w = cond ? arr : {};
w.push((w[0] = "mutated"), (() => { const x = arr[0]; return x; })());
`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				filePath := tspath.ResolvePath(rootDir.Dir, "push_arg_write.ts")
				fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: tc.code})
				program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
				assert.NilError(t, err, "couldn't create program")
				source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
				assert.Assert(t, source != nil)
				typeChecker, done := program.GetTypeChecker(t.Context())
				defer done()
				evaluator := NewStaticStringEvaluatorWithCallEscapes(typeChecker, source, nil)
				if got, ok := evaluator.EvalAtRead(findVariableInitializer(t, source, "x")); ok {
					t.Fatalf("EvalAtRead = (%q, true), want ok = false", got)
				}
			})
		}
	})
}
