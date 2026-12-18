package staticeval

import (
	"fmt"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"gotest.tools/v3/assert"
)

func TestStaticMathBuiltinComposition(t *testing.T) {
	cases := []struct{ method, arguments, want string }{
		{"abs", "-1", "1"},
		{"acos", "1", "0"},
		{"acosh", "1", "0"},
		{"asin", "0", "0"},
		{"asinh", "0", "0"},
		{"atan", "0", "0"},
		{"atanh", "0", "0"},
		{"atan2", "0, 1", "0"},
		{"cbrt", "8", "2"},
		{"ceil", "1.1", "2"},
		{"clz32", "1", "31"},
		{"cos", "0", "1"},
		{"cosh", "0", "1"},
		{"exp", "0", "1"},
		{"expm1", "0", "0"},
		{"f16round", "1.00048828125", "1"},
		{"floor", "1.9", "1"},
		{"fround", "1.5", "1.5"},
		{"hypot", "3, 4", "5"},
		{"imul", "4294967295, 5", "-5"},
		{"log", "1", "0"},
		{"log10", "10", "1"},
		{"log1p", "0", "0"},
		{"log2", "8", "3"},
		{"max", "1, 2", "2"},
		{"min", "1, 2", "1"},
		{"pow", "2, 3", "8"},
		{"round", "1.5", "2"},
		{"sign", "-2", "-1"},
		{"sin", "0", "0"},
		{"sinh", "0", "0"},
		{"sqrt", "9", "3"},
		{"tan", "0", "0"},
		{"tanh", "0", "0"},
		{"trunc", "1.9", "1"},
	}
	var code strings.Builder
	code.WriteString("const mathAlias = Math;\n")
	for index, test := range cases {
		fmt.Fprintf(&code, "const method%d = mathAlias.%s;\n", index, test.method)
		fmt.Fprintf(&code, "const direct%d = Math.%s(%s);\n", index, test.method, test.arguments)
		fmt.Fprintf(&code, "const alias%d = method%d(%s);\n", index, index, test.arguments)
		fmt.Fprintf(&code, "const unary%d = +Math.%s(%s);\n", index, test.method, test.arguments)
		fmt.Fprintf(&code, "const string%d = String(alias%d);\n", index, index)
	}
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "file.ts")
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code.String()})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	assert.NilError(t, err, "couldn't create program")
	source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	assert.Assert(t, source != nil)
	typeChecker, done := program.GetTypeChecker(t.Context())
	defer done()
	evaluator := NewStaticStringEvaluatorWithSourceFile(typeChecker, source)
	for index, test := range cases {
		t.Run(test.method, func(t *testing.T) {
			for _, form := range []string{"direct", "alias", "unary", "string"} {
				name := fmt.Sprintf("%s%d", form, index)
				got, known := evaluator.EvalToString(findVariableInitializer(t, source, name))
				if !known || got != test.want {
					t.Fatalf("%s = (%q, %v), want %q", name, got, known, test.want)
				}
			}
		})
	}
}

func TestStaticNumberAndParseFloatBuiltins(t *testing.T) {
	code := `
const numAlias = Number;
const pfAlias = parseFloat;
const numPfAlias = Number.parseFloat;
const key = "parseFloat";

const numEmpty = Number();
const numBad = Number("bad");
const numAliasBad = numAlias("bad");
const numOne = Number("1");
const numBigInt = Number(123n);
const numNegBigInt = Number(-42n);
const numUndefined = Number(undefined);
const numNull = Number(null);
const numObj = Number({});
const numNullProto = Number({ __proto__: null });
const numSymbol = Number(Symbol.iterator);
const numUnknown = Number("bad", unknownCall());
const pfEmpty = parseFloat();
const pfBad = parseFloat("bad");
const pfAliasBad = pfAlias("bad");
const pfNum = parseFloat(" 3.5px");
const numPfBad = Number.parseFloat("bad");
const numPfAliasBad = numPfAlias("bad");
const numPfComputed = Number[key]("bad");
const numPfVal = numAlias.parseFloat("-0x10");
const numPfNegZeroCheck = 1 / numPfVal;
const numPfSymbol = Number.parseFloat(Symbol.iterator);
const charCodeMissing = "".charCodeAt(0);
const charCodeA = "a".charCodeAt(0);
const dateAlias = Date;
const dateParseAlias = Date.parse;
const dateParseEmpty = Date.parse("");
const dateParseNoArg = Date.parse();
const dateParseAliasEmpty = dateParseAlias("");
const dateParseObjAlias = dateAlias.parse("bad");
const dateParseISO = Date.parse("2020-01-01");
const dateParseHour24ZeroFrac = Date.parse("2024-01-01T24:00:00.0000Z");
const dateParseHour24NonZeroFrac = Date.parse("2024-01-01T24:00:00.0001Z");
const dateParseAmbiguous = Date.parse("0000-00-00 00:00:00");
const dateParseAmbiguousAlias = dateParseAmbiguous;
const dateParseDiv = Date.parse("2024-13-01 00:00:00") / 1000;
const dateParseFloor = Math.floor(Date.parse("2024-13-01 00:00:00") / 1000);
const dateParseFallbackZero = Date.parse("2024-13-01 00:00:00") || 0;
const dateParseBitOrZero = Date.parse("2024-13-01 00:00:00") | 0;
const dateParseIsNaNCall = Number.isNaN(Date.parse("2024-13-01 00:00:00"));
const numIsNaNTrue = Number.isNaN(NaN);
const numIsNaNStr = Number.isNaN("bad");
const numIsFiniteOne = Number.isFinite(1);
const numIsFiniteInf = Number.isFinite(Infinity);
const globalIsNaNStr = isNaN("bad");
const globalIsFiniteStr = isFinite("1");
const globalIsNaNSym = isNaN(Symbol.iterator);
const boolEmpty = Boolean();
const boolZero = Boolean(0);
const boolOne = Boolean(1);
const boolNaN = Boolean(NaN);
const boolObj = Boolean({});
const boolSym = Boolean(Symbol.iterator);
const boolAlias = Boolean;
const boolAliasZero = boolAlias(0);
const boolCondNaN = Boolean(0) ? 1 : NaN;
const dateParseUTCString = Date.parse("Thu, 01 Jan 1970 00:00:00 GMT");
const dateParseLocal = Date.parse("2020-01-01T00:00:00");
const dateParseLocalStart = Date.parse("2024-02-01T00:00:00");
const dateParseLocalEnd = Date.parse("2024-01-01T00:00:00");
const dateParseInvalidISO = Date.parse("2024-13-01T00:00:00");
const dateParseElapsedNaN = dateParseInvalidISO - dateParseLocalStart;
const dateParseFallbackUndef = Number(dateParseLocalEnd >= dateParseLocalStart ? dateParseLocalEnd - dateParseLocalStart : undefined);
const dateParseFallbackInfRem = (dateParseLocalEnd >= dateParseLocalStart ? dateParseLocalEnd - dateParseLocalStart : Infinity) % 1000;
const dateParseSpaceStart = Date.parse("2024-01-01 00:00:00");
const dateParseSpaceEnd = Date.parse("2024-13-01 00:00:00");
const dateParseCondNaN = dateParseSpaceStart ? dateParseSpaceEnd - dateParseSpaceStart : 0;
const dateParseCondCmpNaN = dateParseSpaceStart > 0 ? dateParseSpaceEnd - dateParseSpaceStart : 0;
const dateParseCondNegNaN = !dateParseSpaceStart ? 0 : dateParseSpaceEnd - dateParseSpaceStart;
const dateParseCondIsNaN = Number.isNaN(dateParseSpaceStart) ? 0 : dateParseSpaceEnd - dateParseSpaceStart;
const dateParseToFixedNum = Number((dateParseSpaceEnd / 1000).toFixed(2));
const dateParseToFixedStr = (dateParseSpaceEnd / 1000).toFixed(2);
const dateParseBoolCondNaN = Boolean(dateParseSpaceEnd) ? dateParseSpaceEnd : NaN;
const dateParseBoolCondDynNaN = Boolean(dateParseSpaceEnd) ? dynamicNum : NaN;
const dateParseBoolCondSafe = Boolean(dateParseSpaceEnd) ? 1 : 0;
const dateParseFreeze = Object.freeze(dateParseSpaceEnd);
const dateParseDynamicToFixed = Number((dynamicNum / 1000).toFixed(2));
const dateParseCustomCall = customFn(dateParseSpaceEnd);
const closedNaNToFixed = Number((NaN).toFixed(2));
const closedInfToFixed = Number((Infinity).toFixed(2));
const closedNewDateBad = +new Date("bad");
const closedNewDateObj = new Date("bad");
const closedDateCallNum = Number(Date());
const closedObjectKeysNum = Number(Object.keys({ a: 1, b: 2 }).toString());
const closedDecodeURINum = Number(decodeURIComponent("%20bad"));
const closedObjectIsCond = Object.is(1, 1) ? NaN : 0;
const closedArrayFlatNaN = [NaN].flat()[0];
const closedArrayFindNaN = [NaN].find(Number.isNaN);
const closedPlainObjMethod = { toFixed: Number }.toFixed("bad");
const closedBuiltinRef = Math.sin;
const closedProtoRef = Array.prototype.slice;
const closedNumberNormNaN = Number["NaN".normalize()];
const closedNumberAliasNaN = numAlias.NaN;
const closedNumberAliasNormNaN = numAlias["NaN".normalize()];
const closedNumberAliasMax = numAlias.MAX_VALUE;
const dynamicNumberLookup = Number[dynamicStr];
const closedPrefixConcat = "ts=" + dateParseSpaceEnd;
const throwingUnaryBigInt = +1n;
const throwingBinaryBigInt = 1n + 1;
const throwingMathBigInt = Math.floor(1n);
const runtimeDateNow = Date.now();
const runtimeMathRandom = Math.random();
const runtimeJSONParse = JSON.parse("1");
let dateParseReassigned = Date.parse("2024-13-01 00:00:00") / 1000;
dateParseReassigned = 1;
const dateParseReassignedRead = dateParseReassigned;
const dateParseDynamic = Date.parse(dynamicStr);
const dateParseSymbol = Date.parse(Symbol.iterator as any);
const emptyArr: number[] = [];
const arrAtEmpty = Number([].at(0));
const arrAtAliasEmpty = Number(emptyArr.at(0));
const arrAtNeg = [1, 2].at(-1);
const arrAtOutOfBounds = Number([1, 2].at(-3));
const arrToStringNaN = Number([1, 2].toString());
const arrSliceNaN = Number([1, 2].slice(0));
const arrSliceOne = Number([1, 2].slice(1));
const arrSliceThreeFirst = [1, 2, 3].slice()[0];
const arrSliceThreeThird = [1, 2, 3].slice().at(2);
const arrSliceSparseHole = Number([1, , 3, 4].slice().at(1));
const arrSliceSparseFourth = [1, , 3, 4].slice()[3];
const strAtEmpty = Number("".at(0));
const strAtNeg = "abc".at(-1);
const strCodePointEmpty = Number("".codePointAt(0));
const strCodePointEmoji = "😀".codePointAt(0);
const strTrimStartNaN = Number("  bad ".trimStart());
{
  const Number = (v: string) => v;
  const parseFloat = (v: string) => v;
  const Date = { parse: (_v: string) => 1 };
  const shadowedNum = Number("bad");
  const shadowedPf = parseFloat("bad");
  const shadowedDateParse = Date.parse("");
}
{
  const Number = String;
  const reboundNumber = Number(123);
}
`
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "file.ts")
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	assert.NilError(t, err, "couldn't create program")
	source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	assert.Assert(t, source != nil)
	typeChecker, done := program.GetTypeChecker(t.Context())
	defer done()
	evaluator := NewStaticStringEvaluatorWithSourceFile(typeChecker, source)

	for _, tc := range []struct {
		name      string
		want      string
		wantKnown bool
	}{
		{"numEmpty", "0", true},
		{"numBad", "NaN", true},
		{"numAliasBad", "NaN", true},
		{"numOne", "1", true},
		{"numBigInt", "123", true},
		{"numNegBigInt", "-42", true},
		{"numUndefined", "NaN", true},
		{"numNull", "0", true},
		{"numObj", "NaN", true},
		{"numNullProto", "", false},
		{"numSymbol", "", false},
		{"numUnknown", "", false},
		{"pfEmpty", "NaN", true},
		{"pfBad", "NaN", true},
		{"pfAliasBad", "NaN", true},
		{"pfNum", "3.5", true},
		{"numPfBad", "NaN", true},
		{"numPfAliasBad", "NaN", true},
		{"numPfComputed", "NaN", true},
		{"numPfNegZeroCheck", "-Infinity", true},
		{"numPfSymbol", "", false},
		{"numIsNaNTrue", "true", true},
		{"numIsNaNStr", "false", true},
		{"numIsFiniteOne", "true", true},
		{"numIsFiniteInf", "false", true},
		{"globalIsNaNStr", "true", true},
		{"globalIsFiniteStr", "true", true},
		{"globalIsNaNSym", "", false},
		{"boolEmpty", "false", true},
		{"boolZero", "false", true},
		{"boolOne", "true", true},
		{"boolNaN", "false", true},
		{"boolObj", "true", true},
		{"boolSym", "true", true},
		{"boolAliasZero", "false", true},
		{"boolCondNaN", "NaN", true},
		{"charCodeMissing", "NaN", true},
		{"charCodeA", "97", true},
		{"dateParseEmpty", "NaN", true},
		{"dateParseNoArg", "NaN", true},
		{"dateParseAliasEmpty", "NaN", true},
		{"dateParseObjAlias", "NaN", true},
		{"dateParseISO", "1577836800000", true},
		{"dateParseUTCString", "0", true},
		{"dateParseHour24ZeroFrac", "1704153600000", true},
		{"dateParseHour24NonZeroFrac", "NaN", true},
		{"dateParseLocal", "", false},
		{"dateParseSymbol", "", false},
		{"arrAtEmpty", "NaN", true},
		{"arrAtAliasEmpty", "NaN", true},
		{"arrAtNeg", "2", true},
		{"arrAtOutOfBounds", "NaN", true},
		{"arrToStringNaN", "NaN", true},
		{"arrSliceNaN", "NaN", true},
		{"arrSliceOne", "2", true},
		{"arrSliceThreeFirst", "1", true},
		{"arrSliceThreeThird", "3", true},
		{"arrSliceSparseHole", "NaN", true},
		{"arrSliceSparseFourth", "4", true},
		{"strAtEmpty", "NaN", true},
		{"strAtNeg", "c", true},
		{"strCodePointEmpty", "NaN", true},
		{"strCodePointEmoji", "128512", true},
		{"strTrimStartNaN", "NaN", true},
		{"shadowedNum", "", false},
		{"shadowedPf", "", false},
		{"shadowedDateParse", "", false},
		{"reboundNumber", "123", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, known := evaluator.EvalToString(findVariableInitializer(t, source, tc.name))
			if known != tc.wantKnown || (tc.wantKnown && got != tc.want) {
				t.Fatalf("%s = (%q, %v), want (%q, %v)", tc.name, got, known, tc.want, tc.wantKnown)
			}
		})
	}

	for _, tc := range []struct {
		name string
		want bool
	}{
		{"numBad", true},
		{"dateParseEmpty", true},
		{"dateParseHour24NonZeroFrac", true},
		{"dateParseAmbiguous", true},
		{"dateParseAmbiguousAlias", true},
		{"dateParseDiv", true},
		{"dateParseFloor", true},
		{"dateParseFallbackZero", false},
		{"dateParseBitOrZero", false},
		{"dateParseIsNaNCall", false},
		{"dateParseUTCString", false},
		{"dateParseISO", false},
		{"dateParseHour24ZeroFrac", false},
		{"dateParseLocal", false},
		{"dateParseElapsedNaN", true},
		{"dateParseFallbackUndef", true},
		{"dateParseFallbackInfRem", true},
		{"dateParseCondNaN", true},
		{"dateParseCondCmpNaN", true},
		{"dateParseCondNegNaN", true},
		{"dateParseCondIsNaN", true},
		{"dateParseToFixedNum", true},
		{"dateParseToFixedStr", false},
		{"dateParseBoolCondNaN", true},
		{"dateParseBoolCondDynNaN", true},
		{"dateParseBoolCondSafe", false},
		{"dateParseFreeze", true},
		{"dateParseDynamicToFixed", false},
		{"dateParseCustomCall", false},
		{"closedNaNToFixed", true},
		{"closedInfToFixed", true},
		{"closedNewDateBad", true},
		{"closedNewDateObj", false},
		{"closedDateCallNum", true},
		{"closedObjectKeysNum", true},
		{"closedDecodeURINum", true},
		{"closedObjectIsCond", true},
		{"closedArrayFlatNaN", true},
		{"closedArrayFindNaN", true},
		{"closedPlainObjMethod", true},
		{"closedBuiltinRef", false},
		{"closedProtoRef", false},
		{"closedNumberNormNaN", true},
		{"closedNumberAliasNaN", true},
		{"closedNumberAliasNormNaN", true},
		{"closedNumberAliasMax", false},
		{"dynamicNumberLookup", false},
		{"closedPrefixConcat", false},
		{"throwingUnaryBigInt", false},
		{"throwingBinaryBigInt", false},
		{"throwingMathBigInt", false},
		{"runtimeDateNow", false},
		{"runtimeMathRandom", false},
		{"runtimeJSONParse", false},
		{"numSymbol", false},
		{"numNullProto", false},
		{"dateParseSymbol", false},
		{"boolCondNaN", true},
		{"dateParseReassignedRead", false},
		{"dateParseDynamic", false},
		{"shadowedDateParse", false},
		{"numOne", false},
	} {
		t.Run("MayBeStaticNaN/"+tc.name, func(t *testing.T) {
			if got := evaluator.MayBeStaticNaN(findVariableInitializer(t, source, tc.name)); got != tc.want {
				t.Fatalf("MayBeStaticNaN(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestMayBeStaticNaNSharedBranchDAG(t *testing.T) {
	buildDAG := func(levels int, leafB string) string {
		var sb strings.Builder
		sb.WriteString("const flag = Array.isArray([]);\n")
		fmt.Fprintf(&sb, "const a0 = 1, b0 = %s;\n", leafB)
		for i := 1; i <= levels; i++ {
			p := i - 1
			fmt.Fprintf(&sb, "const a%d = flag ? a%d : b%d;\n", i, p, p)
			if i < levels {
				fmt.Fprintf(&sb, "const b%d = flag ? b%d : a%d;\n", i, p, p)
			}
		}
		return sb.String()
	}

	rootDir := fixtures.GetRootDir()
	for _, tc := range []struct {
		name          string
		levels        int
		leafB         string
		want          bool
		wantExhausted bool
		maxSteps      int
	}{
		{name: "14-level non-NaN DAG stays linear", levels: 14, leafB: "2", want: false, wantExhausted: false, maxSteps: 90},
		{name: "20-level non-NaN DAG stays linear", levels: 20, leafB: "2", want: false, wantExhausted: false, maxSteps: 130},
		{name: "20-level NaN DAG detects NaN", levels: 20, leafB: "NaN", want: true, wantExhausted: false, maxSteps: 130},
		{name: "160-level DAG hits step budget and fails closed", levels: 160, leafB: "2", want: true, wantExhausted: true, maxSteps: maxStaticNaNWalkSteps},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code := buildDAG(tc.levels, tc.leafB)
			filePath := tspath.ResolvePath(rootDir.Dir, "dag.ts")
			fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
			program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
			assert.NilError(t, err, "couldn't create program")
			source := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
			assert.Assert(t, source != nil)
			typeChecker, done := program.GetTypeChecker(t.Context())
			defer done()

			evaluator := NewStaticStringEvaluatorWithSourceFile(typeChecker, source)
			target := findVariableInitializer(t, source, fmt.Sprintf("a%d", tc.levels))
			var state staticNaNWalkState
			got := evaluator.mayBeStaticNaN(target, true, &state)
			if got != tc.want {
				t.Fatalf("mayBeStaticNaN(a%d) = %v, want %v", tc.levels, got, tc.want)
			}
			if state.nanExhausted != tc.wantExhausted {
				t.Fatalf("nanExhausted = %v, want %v (nanSteps=%d)", state.nanExhausted, tc.wantExhausted, state.nanSteps)
			}
			if state.nanSteps > tc.maxSteps {
				t.Fatalf("nanSteps = %d, exceeded max %d", state.nanSteps, tc.maxSteps)
			}
		})
	}
}
