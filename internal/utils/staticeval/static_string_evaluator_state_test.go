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
	if _, ok := evaluator.ResolveIdentifierInitializer(findVariableInitializer(t, sourceB, "copied")); ok {
		t.Fatal("ResolveIdentifierInitializer must not return an AST node from another source file")
	}
}

type crossFileRefStoreMock struct {
	resolver        binder.NameResolver
	shadowedGlobals map[string]bool
}

func (r *crossFileRefStoreMock) Resolve(node *ast.Node) *ast.Symbol {
	return r.resolver.Resolve(node, node.Text(), ast.SymbolFlagsValue|ast.SymbolFlagsAlias, nil, true, false)
}

func (r *crossFileRefStoreMock) IsGlobalNameReference(_ *ast.Node, name string, _ ast.SymbolFlags) bool {
	return !r.shadowedGlobals[name]
}

func TestStaticEvaluatorCrossFileBoundaries(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	fileA := tspath.ResolvePath(rootDir.Dir, "cross_a.ts")
	fileB := tspath.ResolvePath(rootDir.Dir, "cross_b.ts")
	fileC := tspath.ResolvePath(rootDir.Dir, "cross_c.ts")
	padding := strings.Repeat("// padding comment line for larger byte offsets in cross_a.ts\n", 12)
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
		fileA: padding + `const CROSS_CONST = "from-a";
const CROSS_ARR = ["from-a"];
CROSS_ARR[0] = "mutated-a";
const CROSS_MUT_OBJ = { key: "from-a" };
CROSS_MUT_OBJ.key = "mutated-a";
const CROSS_STR_CALL = String("from-str");
let CROSS_LET = "initial-a";
CROSS_LET = "reassigned-a";
let crossNoop = (arr: string[]) => {};
crossNoop = (arr: string[]) => { arr.push("mutated"); };
const crossTarget: any = {};
const crossAlias = crossTarget;
const crossObj = { nested: { value: "a" } };
const CROSS_BRIDGE = LOCAL_BLOCK_FN_CALL;
let CROSS_NAN = NaN;
const CROSS_NAN_ARR = [NaN];
let CROSS_SAFE_STR = "safe";
const foreignAliasOfLocal = localPatterns;
const foreignHolderAlias = localHolder;
const foreignSlot = 0;
`,
		fileB: `const localRef = CROSS_CONST;
const localArrRef = CROSS_ARR;
const localArrElem = CROSS_ARR[0];
const localObjProp = CROSS_MUT_OBJ.key;
const localLetRef = CROSS_LET;
const localStrCall = CROSS_STR_CALL;
const localCrossNaN = CROSS_NAN;
const localCrossNaNArrElem = CROSS_NAN_ARR[0];
const localCrossSafeStr = CROSS_SAFE_STR;
const localArr = ["safe"];
crossNoop(localArr);
const afterCrossNoop = localArr[0];
const localEscaped = ["local"];
crossAlias.stored = localEscaped;
crossObj.nested.value = "b";
const localAfterCrossWrite = localEscaped[0];
const localPatterns = ["[👍]"];
function mutateThroughForeignAlias() {
	foreignAliasOfLocal[0] = "safe";
	const readAfterForeignAliasMutation = localPatterns[foreignSlot];
	return readAfterForeignAliasMutation;
}
void mutateThroughForeignAlias;
const localHolder: any = {};
const localStoredThroughForeign = ["secret"];
declare function foreignEscape(v: unknown): void;
foreignHolderAlias.stored = localStoredThroughForeign;
foreignEscape(localHolder);
const localAfterForeignHolderEscape = localStoredThroughForeign[0];
if (Math.random() > 0.5) {
	function String() { return "block-fn"; }
	void String;
}
const LOCAL_BLOCK_FN_CALL = String("from-b");
const pingPongUse = CROSS_BRIDGE;
`,
		fileC: `export {};
const String = (_x: string) => "shadowed-in-c";
if (Math.random() > 0.5) {
	function Number() {}
	void Number;
}
const shadowedCrossRead = CROSS_STR_CALL;
const shadowedLocalRead = String("from-c");
void [shadowedCrossRead, shadowedLocalRead];
`,
	})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	assert.NilError(t, err, "couldn't create program")
	sourceA := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(fileA))
	sourceB := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(fileB))
	sourceC := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(fileC))
	assert.Assert(t, sourceA != nil && sourceB != nil && sourceC != nil)
	typeChecker, done := program.GetTypeChecker(t.Context())
	defer done()

	resolver := &staticEvaluatorTestResolver{resolver: binder.NameResolver{Globals: sourceB.Locals}}
	evaluator := NewStaticStringEvaluatorWithCallEscapes(typeChecker, sourceB, resolver)

	// Cross-file const primitive value evaluation still works.
	if got, ok := evaluator.Eval(findVariableInitializer(t, sourceB, "localRef")); !ok || got != "from-a" {
		t.Fatalf("Eval(localRef) = (%q, %v), want (\"from-a\", true)", got, ok)
	}
	if got, ok := evaluator.Eval(findVariableInitializer(t, sourceB, "localStrCall")); !ok || got != "from-str" {
		t.Fatalf("Eval(localStrCall) = (%q, %v), want (\"from-str\", true)", got, ok)
	}

	// Cross-file mutable bindings (let/var) and mutated const aggregates must NOT fold
	// because computeReferenceFlags only scans the current source file.
	if got, ok := evaluator.Eval(findVariableInitializer(t, sourceB, "localLetRef")); ok {
		t.Fatalf("Eval(localLetRef) = (%q, true), want (_, false) for cross-file reassigned let", got)
	}
	if got, ok := evaluator.Eval(findVariableInitializer(t, sourceB, "localArrElem")); ok {
		t.Fatalf("Eval(localArrElem) = (%q, true), want (_, false) for cross-file mutated array", got)
	}
	if got, ok := evaluator.EvalAtRead(findVariableInitializer(t, sourceB, "localArrElem")); ok {
		t.Fatalf("EvalAtRead(localArrElem) = (%q, true), want (_, false) for cross-file mutated array", got)
	}
	if got, ok := evaluator.Eval(findVariableInitializer(t, sourceB, "localObjProp")); ok {
		t.Fatalf("Eval(localObjProp) = (%q, true), want (_, false) for cross-file mutated object", got)
	}

	// Cross-file mutable NaN initializers and aggregates must not fold in
	// EvalValue, yet MayBeStaticNaN must stay conservative so NaN-sensitive
	// autofixes (e.g. unicorn/prefer-includes) do not corrupt runtime behavior.
	localCrossNaNInit := findVariableInitializer(t, sourceB, "localCrossNaN")
	if got, ok := evaluator.EvalValue(localCrossNaNInit); ok {
		t.Fatalf("EvalValue(localCrossNaN) = (%v, true), want (_, false)", got)
	}
	if !evaluator.MayBeStaticNaN(localCrossNaNInit) {
		t.Fatal("MayBeStaticNaN(localCrossNaN) = false, want true for cross-file let NaN")
	}
	localCrossNaNArrElemInit := findVariableInitializer(t, sourceB, "localCrossNaNArrElem")
	if got, ok := evaluator.EvalValue(localCrossNaNArrElemInit); ok {
		t.Fatalf("EvalValue(localCrossNaNArrElem) = (%v, true), want (_, false)", got)
	}
	if !evaluator.MayBeStaticNaN(localCrossNaNArrElemInit) {
		t.Fatal("MayBeStaticNaN(localCrossNaNArrElem) = false, want true for cross-file [NaN][0]")
	}
	localCrossSafeStrInit := findVariableInitializer(t, sourceB, "localCrossSafeStr")
	if got, ok := evaluator.EvalValue(localCrossSafeStrInit); ok {
		t.Fatalf("EvalValue(localCrossSafeStr) = (%v, true), want (_, false)", got)
	}
	if evaluator.MayBeStaticNaN(localCrossSafeStrInit) {
		t.Fatal("MayBeStaticNaN(localCrossSafeStr) = true, want false for cross-file let string")
	}

	// AST-node-returning APIs must stay within the current source file, while
	// ResolveInitializerAcrossFiles explicitly signals foreign ownership and
	// InNodeFile isolates file-local hooks when inspecting a foreign subtree.
	localRefInit := findVariableInitializer(t, sourceB, "localRef")
	if init, ok := evaluator.ResolveIdentifierInitializer(localRefInit); ok {
		t.Fatalf("ResolveIdentifierInitializer(localRef) unexpectedly returned cross-file node from %v", ast.GetSourceFileOfNode(init).FileName())
	}
	if init, sameFile, ok := evaluator.ResolveInitializerAcrossFiles(localRefInit); !ok || sameFile || ast.GetSourceFileOfNode(init) != sourceA {
		t.Fatalf("ResolveInitializerAcrossFiles(localRef) = (%v, sameFile=%v, ok=%v), want (sourceA node, false, true)", init, sameFile, ok)
	}
	if init, ok := evaluator.ResolveContainerInitializer(findVariableInitializer(t, sourceB, "localArrRef")); ok || init != nil {
		t.Fatalf("ResolveContainerInitializer(localArrRef) = (%v, %v), want (nil, false)", init, ok)
	}
	if evaluator.HasBuiltinArrayMethods(findVariableInitializer(t, sourceB, "localArrRef")) {
		t.Fatal("HasBuiltinArrayMethods(localArrRef) = true, want false for cross-file array")
	}

	// A cross-file function whose reassignment lives in cross_a.ts must not be
	// treated as an empty no-op function by escape analysis in cross_b.ts.
	if got, ok := evaluator.EvalAtRead(findVariableInitializer(t, sourceB, "afterCrossNoop")); ok {
		t.Fatalf("EvalAtRead(afterCrossNoop) = (%q, true), want (_, false)", got)
	}

	// Escape/reference scan with cross-file alias stores and larger byte offsets
	// in cross_a.ts must complete cleanly without comparing offsets across files.
	if got, ok := evaluator.EvalAtRead(findVariableInitializer(t, sourceB, "localAfterCrossWrite")); !ok || got != "local" {
		t.Fatalf("EvalAtRead(localAfterCrossWrite) = (%q, %v), want (\"local\", true)", got, ok)
	}

	// Mutations and property stores performed in sourceB through a foreign alias
	// declared in cross_a.ts must still invalidate the aliased local symbol.
	if got, ok := evaluator.EvalAtRead(findVariableInitializer(t, sourceB, "readAfterForeignAliasMutation")); ok {
		t.Fatalf("EvalAtRead(readAfterForeignAliasMutation) = (%q, true), want (_, false) after write through foreign alias", got)
	}
	if got, ok := evaluator.EvalAtRead(findVariableInitializer(t, sourceB, "localAfterForeignHolderEscape")); ok {
		t.Fatalf("EvalAtRead(localAfterForeignHolderEscape) = (%q, true), want (_, false) after store through foreign holder alias + escape", got)
	}

	// File-local hooks (RefStore.IsGlobalNameReference and HasBlockFunctionCopy)
	// configured for sourceC must each be isolated when evaluating foreign AST
	// nodes from cross_a.ts, while still applying to local expressions in sourceC.
	mockRefsC := &crossFileRefStoreMock{
		resolver:        binder.NameResolver{Globals: sourceC.Locals},
		shadowedGlobals: map[string]bool{"String": true},
	}
	evalCRefStore := NewStaticStringEvaluatorWithReferenceResolver(typeChecker, sourceC, mockRefsC)
	if got, ok := evalCRefStore.Eval(findVariableInitializer(t, sourceC, "shadowedCrossRead")); !ok || got != "from-str" {
		t.Fatalf("RefStore-isolated Eval(shadowedCrossRead) = (%q, %v), want (\"from-str\", true)", got, ok)
	}
	if got, ok := evalCRefStore.Eval(findVariableInitializer(t, sourceC, "shadowedLocalRead")); ok {
		t.Fatalf("RefStore Eval(shadowedLocalRead) = (%q, true), want (_, false) when shadowed locally", got)
	}

	evalCBlockFn := NewStaticStringEvaluatorWithSourceFile(typeChecker, sourceC)
	evalCBlockFn.HasBlockFunctionCopy = func(_ *ast.Node, name string) bool {
		return name == "String"
	}
	if got, ok := evalCBlockFn.Eval(findVariableInitializer(t, sourceC, "shadowedCrossRead")); !ok || got != "from-str" {
		t.Fatalf("HasBlockFunctionCopy-isolated Eval(shadowedCrossRead) = (%q, %v), want (\"from-str\", true)", got, ok)
	}
	foreignCallNode := findVariableInitializer(t, sourceA, "CROSS_STR_CALL")
	var inNodeFileGot string
	var inNodeFileOK bool
	evalCBlockFn.InNodeFile(foreignCallNode, func() {
		inNodeFileGot, inNodeFileOK = evalCBlockFn.Eval(foreignCallNode)
	})
	if !inNodeFileOK || inNodeFileGot != "from-str" {
		t.Fatalf("InNodeFile Eval(CROSS_STR_CALL) = (%q, %v), want (\"from-str\", true)", inNodeFileGot, inNodeFileOK)
	}
	if got, ok := evalCBlockFn.Eval(findVariableInitializer(t, sourceC, "shadowedLocalRead")); ok {
		t.Fatalf("HasBlockFunctionCopy Eval(shadowedLocalRead) = (%q, true), want (_, false) when copied locally", got)
	}

	// Ping-pong across files (sourceB -> sourceA -> sourceB): returning to
	// sourceB must re-enable sourceB's file-local hooks (HasBlockFunctionCopy).
	evalBPingPong := NewStaticStringEvaluatorWithSourceFile(typeChecker, sourceB)
	evalBPingPong.HasBlockFunctionCopy = func(_ *ast.Node, name string) bool {
		return name == "String"
	}
	if got, ok := evalBPingPong.Eval(findVariableInitializer(t, sourceB, "pingPongUse")); ok {
		t.Fatalf("ping-pong Eval(pingPongUse) = (%q, true), want (_, false) when sourceB's HasBlockFunctionCopy applies", got)
	}
	if got, ok := evalBPingPong.Eval(findVariableInitializer(t, sourceB, "localStrCall")); !ok || got != "from-str" {
		t.Fatalf("Eval(localStrCall) = (%q, %v), want (\"from-str\", true) for foreign String call", got, ok)
	}

	// Direct cross-file byte-offset helper check.
	if !evaluatedBy(findVariableInitializer(t, sourceA, "CROSS_CONST"), findVariableInitializer(t, sourceB, "localRef")) {
		t.Fatal("evaluatedBy across different source files must conservatively return true")
	}

	// Even when typeChecker == nil (source-only mode), stepping into a foreign
	// AST node must still isolate file-local hooks (referenceResolver and
	// HasBlockFunctionCopy) so foreign nodes never query local-file state.
	evalUntypedRefStore := NewStaticStringEvaluatorWithReferenceResolver(nil, sourceC, mockRefsC)
	evalUntypedRefStore.InNodeFile(foreignCallNode, func() {
		if got, ok := evalUntypedRefStore.Eval(foreignCallNode); !ok || got != "from-str" {
			t.Fatalf("untyped RefStore-isolated InNodeFile Eval(CROSS_STR_CALL) = (%q, %v), want (\"from-str\", true)", got, ok)
		}
	})
	if got, ok := evalUntypedRefStore.Eval(findVariableInitializer(t, sourceC, "shadowedLocalRead")); ok {
		t.Fatalf("untyped RefStore Eval(shadowedLocalRead) = (%q, true), want (_, false) when shadowed locally", got)
	}

	evalUntypedBlockFn := NewStaticStringEvaluatorWithSourceFile(nil, sourceC)
	evalUntypedBlockFn.HasBlockFunctionCopy = func(_ *ast.Node, name string) bool {
		return name == "String"
	}
	evalUntypedBlockFn.InNodeFile(foreignCallNode, func() {
		if got, ok := evalUntypedBlockFn.Eval(foreignCallNode); !ok || got != "from-str" {
			t.Fatalf("untyped HasBlockFunctionCopy-isolated InNodeFile Eval(CROSS_STR_CALL) = (%q, %v), want (\"from-str\", true)", got, ok)
		}
	})
	if got, ok := evalUntypedBlockFn.Eval(findVariableInitializer(t, sourceC, "shadowedLocalRead")); ok {
		t.Fatalf("untyped HasBlockFunctionCopy Eval(shadowedLocalRead) = (%q, true), want (_, false) when copied locally", got)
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

func TestEvalControlFlowArrayValueDeepAliasDAG(t *testing.T) {
	for _, tc := range []struct {
		name      string
		init      string
		wantArray bool
		wantKnown bool
	}{
		{name: "array", init: "[]", wantArray: true, wantKnown: true},
		{name: "object", init: "{}", wantArray: false, wantKnown: true},
		{name: "falsy-number", init: "0", wantArray: false, wantKnown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sb strings.Builder
			sb.WriteString("const a0 = " + tc.init + ";\n")
			for i := 1; i <= 30; i++ {
				prev := strconv.Itoa(i - 1)
				sb.WriteString("const a" + strconv.Itoa(i) + " = a" + prev + " || a" + prev + ";\n")
			}
			sb.WriteString("Object.freeze(a30);\n")
			source := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/dag.js",
				PathKey:  "/dag.js",
			}, sb.String(), core.ScriptKindJS)
			binder.BindSourceFile(source)
			resolver := &staticEvaluatorTestResolver{resolver: binder.NameResolver{Globals: source.Locals}}
			evaluator := NewStaticStringEvaluatorWithReferenceResolver(nil, source, resolver)
			arg := source.Statements.Nodes[len(source.Statements.Nodes)-1].AsExpressionStatement().Expression

			isArray, known := evaluator.EvalControlFlowArrayValue(arg)
			if isArray != tc.wantArray || known != tc.wantKnown {
				t.Fatalf("EvalControlFlowArrayValue = (%v, %v), want (%v, %v)", isArray, known, tc.wantArray, tc.wantKnown)
			}
			if evaluator.HasPotentiallyMutableMemberAccess(arg) {
				t.Fatal("HasPotentiallyMutableMemberAccess = true, want false")
			}
		})
	}
}

func TestComputeReferenceFlagsMultiCallIsolationAndTypeSkipping(t *testing.T) {
	code := `
		import { helper } from "./dep";
		export { helper };
		interface Base { tag: string; }
		type Alias<T> = { value: T };
		const escapedBefore = ["a"];
		const escapedAfter = ["b"];
		const stable = ["c"];
		class Impl implements Base {
			tag: string = "ok";
			method(x: Alias<string>) {
				return x;
			}
		}
		unknownCall(escapedBefore);
		const r1 = escapedBefore[0];
		const r2 = escapedAfter[0];
		unknownCall(escapedAfter);
		const r3 = stable[0];
		export default r3;
	`
	source := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/multi-call.ts",
		PathKey:  "/multi-call.ts",
	}, code, core.ScriptKindTS)
	binder.BindSourceFile(source)
	resolver := &staticEvaluatorTestResolver{resolver: binder.NameResolver{Globals: source.Locals}}
	evaluator := NewStaticStringEvaluatorWithCallEscapes(nil, source, resolver)

	if got, ok := evaluator.EvalAtRead(findVariableInitializer(t, source, "r1")); ok {
		t.Fatalf("EvalAtRead(r1) = (%q, true), want (_, false) after earlier escape call", got)
	}
	if got, ok := evaluator.EvalAtRead(findVariableInitializer(t, source, "r2")); !ok || got != "b" {
		t.Fatalf("EvalAtRead(r2) = (%q, %v), want (\"b\", true) before later escape call", got, ok)
	}
	if got, ok := evaluator.EvalAtRead(findVariableInitializer(t, source, "r3")); !ok || got != "c" {
		t.Fatalf("EvalAtRead(r3) = (%q, %v), want (\"c\", true) for unescaped binding", got, ok)
	}
}

func TestComputeReferenceFlagsClassHeaderBeforeBodyWithoutCallEscapes(t *testing.T) {
	// Computed member names evaluate before static blocks in JS, so
	// mutationCandidates must preserve header-before-body order even when
	// trackCallEscapes is false. Otherwise alias[pop]() would mark ops mutated
	// before sizes[ops[0]](3) resolves ops[0] to "push", leaving sizes
	// erroneously treated as an unmodified empty array.
	code := `
		const ops = ['push'];
		const alias = ops;
		const pop = 'pop';
		const sizes = [];
		class C {
			static { alias[pop](); }
			[sizes[ops[0]](3)]() {}
		}
		const result = +sizes || 'empty';
	`
	source := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/class-header-order.js",
		PathKey:  "/class-header-order.js",
	}, code, core.ScriptKindJS)
	binder.BindSourceFile(source)
	resolver := &staticEvaluatorTestResolver{resolver: binder.NameResolver{Globals: source.Locals}}
	evaluator := NewStaticStringEvaluatorWithReferenceResolver(nil, source, resolver)

	if got, ok := evaluator.EvalControlFlowValue(findVariableInitializer(t, source, "result")); ok {
		t.Fatalf("EvalControlFlowValue(result) = (%#v, true), want (_, false) because sizes is mutated by computed member name", got)
	}
}
