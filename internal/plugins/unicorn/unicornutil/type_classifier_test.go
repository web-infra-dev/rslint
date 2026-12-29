package unicornutil

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
	"gotest.tools/v3/assert"
)

func TestClassifyType(t *testing.T) {
	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "type-classifier.ts")
	code := `
export {};
declare const stringValue: string;
declare const numberValue: number;
declare const unknownValue: unknown;
declare const mixedValue: string | number;
declare const nonTargetUnion: number | boolean;
declare const nullableString: string | null;
declare const nullishOnly: null | undefined;
declare const undefinedOnly: undefined;
function constrainedNullish<T extends undefined>(empty: T) { return empty; }
declare const stringIntersection: string & {brand: true};
function constrained<T extends string>(value: T) { return value; }
interface Text extends String {}
declare const inheritedString: Text;
class ClassText extends String {}
interface Map<T> extends Array<T> {}
function inheritedMapTarget(xs: Map<number>) { return xs; }
declare const inheritedClassString: ClassText;
declare const inheritedClassConstructor: typeof ClassText;
void stringValue;
void numberValue;
void unknownValue;
void mixedValue;
void nonTargetUnion;
void nullableString;
void nullishOnly;
void undefinedOnly;
void stringIntersection;
void inheritedString;
void inheritedClassString;
void inheritedClassConstructor;
`
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", hostfs.CreateCompilerHost(root.Dir, fs))
	assert.NilError(t, err)
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	assert.Assert(t, sourceFile != nil)
	typeChecker, done := program.GetTypeChecker(t.Context())
	defer done()

	options := TypeClassifierOptions{
		TargetTypeNames: utils.NewSetFromItems("String"),
		IsTargetType: func(t *checker.Type) bool {
			return utils.IsTypeFlagSet(t, checker.TypeFlagsStringLike)
		},
		HeritageSymbolFlags: ast.SymbolFlagsClass | ast.SymbolFlagsInterface,
	}
	ctx := rule.RuleContext{SourceFile: sourceFile, TypeChecker: typeChecker}
	tests := []struct {
		name string
		want TypeClass
	}{
		{name: "stringValue", want: TypeTarget},
		{name: "numberValue", want: TypeNonTarget},
		{name: "unknownValue", want: TypeUnknown},
		{name: "mixedValue", want: TypeUnknown},
		{name: "nonTargetUnion", want: TypeNonTarget},
		{name: "nullableString", want: TypeUnknown},
		{name: "stringIntersection", want: TypeTarget},
		{name: "value", want: TypeTarget},
		{name: "inheritedString", want: TypeTarget},
		{name: "inheritedClassString", want: TypeTarget},
		{name: "inheritedClassConstructor", want: TypeNonTarget},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			node := findReferenceIdentifier(t, sourceFile, test.name)
			got := ClassifyType(ctx, typeChecker.GetTypeAtLocation(node), options)
			if got != test.want {
				t.Fatalf("ClassifyType(%s) = %v, want %v", test.name, got, test.want)
			}
		})
	}

	options.TreatMixedUnionAsNonTarget = true
	mixed := findReferenceIdentifier(t, sourceFile, "mixedValue")
	assert.Equal(t, ClassifyType(ctx, typeChecker.GetTypeAtLocation(mixed), options), TypeNonTarget)
	options.AllowNullishInMixedUnion = true
	nullable := findReferenceIdentifier(t, sourceFile, "nullableString")
	assert.Equal(t, ClassifyType(ctx, typeChecker.GetTypeAtLocation(nullable), options), TypeTarget)
	assert.Equal(t, ClassifyType(ctx, typeChecker.GetTypeAtLocation(findReferenceIdentifier(t, sourceFile, "undefinedOnly")), options), TypeNullish)
	assert.Equal(t, ClassifyType(ctx, typeChecker.GetTypeAtLocation(findReferenceIdentifier(t, sourceFile, "nullishOnly")), options), TypeNullish)
	assert.Equal(t, ClassifyType(ctx, typeChecker.GetTypeAtLocation(findReferenceIdentifier(t, sourceFile, "empty")), options), TypeNullish)

	arrayOptions := TypeClassifierOptions{
		TargetTypeNames:          utils.NewSetFromItems("Array", "ReadonlyArray"),
		NonTargetTypeNames:       utils.NewSetFromItems("Map"),
		HeritageSymbolFlags:      ast.SymbolFlagsInterface,
		AllowNullishInMixedUnion: true,
		IsTargetType: func(t *checker.Type) bool {
			return checker.Checker_isArrayOrTupleType(typeChecker, t)
		},
	}
	xs := findReferenceIdentifier(t, sourceFile, "xs")
	if got := ClassifyType(ctx, typeChecker.GetTypeAtLocation(xs), arrayOptions); got != TypeTarget {
		t.Fatalf("ClassifyType(local Map extending Array) = %v, want %v", got, TypeTarget)
	}
}

func TestClassifyTypeAnnotationIsTarget(t *testing.T) {
	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "type-annotation-target.ts")
	code := `
type Num = number;
declare const plainNumber: number;
declare const literalNumber: 5;
declare const aliasedNumber: Num;
declare const mixedNumber: number | string;
declare const nullableNumber: number | undefined;
declare const plainString: string;
`
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", hostfs.CreateCompilerHost(root.Dir, fs))
	assert.NilError(t, err)
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	assert.Assert(t, sourceFile != nil)

	ctx := rule.RuleContext{
		SourceFile: sourceFile,
		Refs:       ruleruntime.NewRefStore(sourceFile, &core.CompilerOptions{}, nil, ruleruntime.RefStoreInit{}),
	}
	options := TypeClassifierOptions{
		TargetTypeNames: utils.NewSetFromItems("number"),
		IsTargetTypeAnnotation: func(node *ast.Node) bool {
			return node.Kind == ast.KindNumberKeyword ||
				(node.Kind == ast.KindLiteralType && ast.IsNumericLiteral(node.AsLiteralTypeNode().Literal))
		},
	}

	annotations := make(map[string]*ast.Node)
	var collect func(*ast.Node) bool
	collect = func(node *ast.Node) bool {
		if node != nil && ast.IsVariableDeclaration(node) && ast.IsIdentifier(node.Name()) {
			annotations[node.Name().Text()] = node.Type()
		}
		return node.ForEachChild(collect)
	}
	collect(sourceFile.AsNode())

	assert.Equal(t, ClassifyTypeAnnotation(ctx, annotations["plainNumber"], options), TypeTarget)
	assert.Equal(t, ClassifyTypeAnnotation(ctx, annotations["literalNumber"], options), TypeTarget)
	assert.Equal(t, ClassifyTypeAnnotation(ctx, annotations["aliasedNumber"], options), TypeTarget)
	assert.Equal(t, ClassifyTypeAnnotation(ctx, annotations["mixedNumber"], options), TypeUnknown)
	assert.Equal(t, ClassifyTypeAnnotation(ctx, annotations["nullableNumber"], options), TypeUnknown)
	assert.Equal(t, ClassifyTypeAnnotation(ctx, annotations["plainString"], options), TypeNonTarget)

	options.TreatMixedUnionAsNonTarget = true
	assert.Equal(t, ClassifyTypeAnnotation(ctx, annotations["mixedNumber"], options), TypeNonTarget)
	options.AllowNullishInMixedUnion = true
	assert.Equal(t, ClassifyTypeAnnotation(ctx, annotations["nullableNumber"], options), TypeTarget)
}

func TestClassifyQualifiedJSDocTypeAnnotation(t *testing.T) {
	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "jsdoc-qualified-type.js")
	code := `
/**
 * @param {Intl.NumberFormat} formatter
 * @param {number} opts.count
 * @param {number} limit
 */
function run(formatter, opts, limit) {
	return [formatter, opts, limit];
}
`
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", hostfs.CreateCompilerHost(root.Dir, fs))
	assert.NilError(t, err)
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	assert.Assert(t, sourceFile != nil)

	ctx := rule.RuleContext{
		SourceFile: sourceFile,
		Refs:       ruleruntime.NewRefStore(sourceFile, &core.CompilerOptions{}, nil, ruleruntime.RefStoreInit{}),
	}
	params := make(map[string]*ast.Node)
	var collect func(*ast.Node) bool
	collect = func(node *ast.Node) bool {
		if node != nil && ast.IsParameterDeclaration(node) && ast.IsIdentifier(node.Name()) {
			params[node.Name().Text()] = node
		}
		return node.ForEachChild(collect)
	}
	collect(sourceFile.AsNode())

	options := TypeClassifierOptions{
		TargetTypeNames:          utils.NewSetFromItems("number"),
		AllowNullishInMixedUnion: true,
		IsTargetTypeAnnotation: func(node *ast.Node) bool {
			return node.Kind == ast.KindNumberKeyword
		},
	}

	formatterAnnotation, _ := ValueTypeAnnotation(ctx, params["formatter"])
	assert.Assert(t, formatterAnnotation != nil)
	assert.Equal(t, ClassifyTypeAnnotation(ctx, formatterAnnotation, options), TypeUnknown)

	limitAnnotation, _ := ValueTypeAnnotation(ctx, params["limit"])
	assert.Assert(t, limitAnnotation != nil)
	assert.Equal(t, ClassifyTypeAnnotation(ctx, limitAnnotation, options), TypeTarget)
}

func TestIsIndexedCollectionWithOptionsAndMayContainIteratorType(t *testing.T) {
	root := fixtures.GetRootDir()
	tsPath := tspath.ResolvePath(root.Dir, "indexed-and-iterator.ts")
	tsCode := `
declare const nullableTypedArray: Uint8Array | undefined;
declare const nullableStringArray: string[] | null;
declare const nullableSet: Set<number> | undefined;
declare const mixedSet: Uint8Array | Set<number>;
declare const arrayOrIterator: string[] | IteratorObject<string>;
declare const plainArray: string[];
declare const target: { get prop(): number; plain: number } | undefined;
class Box { accessor acc = 1; }
declare const box: Box;
void nullableTypedArray;
void nullableStringArray;
void nullableSet;
void mixedSet;
void arrayOrIterator;
void plainArray;
void target?.["prop"];
void target?.["plain"];
void box["acc"];
function shadowed() {
	interface IteratorObject<T> { some(cb: (x: T) => boolean): boolean; }
	declare const localIter: string[] | IteratorObject<string>;
	void localIter;
}
`
	jsPath := tspath.ResolvePath(root.Dir, "jsdoc-variadic-and-iter.js")
	jsCode := `
/** @param {...RegExp} restOk */
function f1(...restOk) { void restOk; }
/** @param {...RegExp} restMutated */
function f2(...restMutated) { restMutated = source; void restMutated; }
/** @param {...RegExp} nonRest */
function f3(nonRest) { void nonRest; }
/** @param {any} anyRest */
function f4(...anyRest) { void anyRest; }
/** @type {string[] | IteratorObject<string>} */
const jsIterUnion = getValues();
void jsIterUnion;
`
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{tsPath: tsCode, jsPath: jsCode})
	program, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", hostfs.CreateCompilerHost(root.Dir, fs))
	assert.NilError(t, err)
	chk, release := program.GetTypeCheckerForFile(t.Context(), program.GetSourceFile(tspath.RootedFilePathFromAbsolute(tsPath)))
	defer release()

	tsSF := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(tsPath))
	tsCtx := rule.RuleContext{
		SourceFile:  tsSF,
		TypeChecker: chk,
		Refs:        ruleruntime.NewRefStore(tsSF, program.Options(), chk, ruleruntime.RefStoreInit{}),
	}

	allowNullish := ArrayReceiverOptions{AllowNullishInMixedUnion: true, ReadJSDoc: true}
	assert.Assert(t, IsIndexedCollectionWithOptions(tsCtx, findReferenceIdentifier(t, tsSF, "nullableTypedArray"), allowNullish))
	assert.Assert(t, IsIndexedCollectionWithOptions(tsCtx, findReferenceIdentifier(t, tsSF, "nullableStringArray"), allowNullish))
	assert.Assert(t, !IsIndexedCollectionWithOptions(tsCtx, findReferenceIdentifier(t, tsSF, "nullableSet"), allowNullish))
	assert.Assert(t, !IsIndexedCollectionWithOptions(tsCtx, findReferenceIdentifier(t, tsSF, "mixedSet"), allowNullish))

	assert.Assert(t, !MayContainIteratorType(nil, findReferenceIdentifier(t, tsSF, "arrayOrIterator")))
	assert.Assert(t, MayContainIteratorType(&tsCtx, findReferenceIdentifier(t, tsSF, "arrayOrIterator")))
	assert.Assert(t, !MayContainIteratorType(&tsCtx, findReferenceIdentifier(t, tsSF, "plainArray")))
	assert.Assert(t, !MayContainIteratorType(&tsCtx, findReferenceIdentifier(t, tsSF, "localIter")))

	// AccessHasGetter on ElementAccessExpression (optional getter, plain prop, TS auto-accessor).
	var elemAccesses []*ast.Node
	var collectElem func(*ast.Node) bool
	collectElem = func(node *ast.Node) bool {
		if node != nil && node.Kind == ast.KindElementAccessExpression {
			elemAccesses = append(elemAccesses, node)
		}
		return node.ForEachChild(collectElem)
	}
	collectElem(tsSF.AsNode())
	assert.Equal(t, len(elemAccesses), 3)
	assert.Assert(t, AccessHasGetter(chk, elemAccesses[0]))
	assert.Assert(t, !AccessHasGetter(chk, elemAccesses[1]))
	assert.Assert(t, AccessHasGetter(chk, elemAccesses[2]))

	jsSF := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(jsPath))
	jsCtx := rule.RuleContext{
		SourceFile:  jsSF,
		TypeChecker: chk,
		Refs:        ruleruntime.NewRefStore(jsSF, program.Options(), chk, ruleruntime.RefStoreInit{}),
	}
	restOpts := ArrayReceiverOptions{CheckArrayProducers: true, ReadJSDoc: true}
	assert.Assert(t, IsArrayWithOptions(jsCtx, findReferenceIdentifier(t, jsSF, "restOk"), restOpts))
	assert.Assert(t, !IsArrayWithOptions(jsCtx, findReferenceIdentifier(t, jsSF, "restMutated"), restOpts))
	assert.Assert(t, !IsArrayWithOptions(jsCtx, findReferenceIdentifier(t, jsSF, "nonRest"), restOpts))
	assert.Assert(t, !IsArrayWithOptions(jsCtx, findReferenceIdentifier(t, jsSF, "anyRest"), restOpts))
	assert.Assert(t, MayContainIteratorType(&jsCtx, findReferenceIdentifier(t, jsSF, "jsIterUnion")))
}

func TestCheckInterfaceHeritageAndObjectLiteralGetter(t *testing.T) {
	root := fixtures.GetRootDir()
	tsPath := tspath.ResolvePath(root.Dir, "interface-heritage.ts")
	tsCode := `
export {};
interface Scores extends Array<number> {}
interface Bytes extends Uint8Array {}
interface MultiPart { tag: string }
interface MultiPart extends Array<number> {}
class SubArray extends Array<number> {}
class MergedArray extends Array<number> {}
interface MergedArray { tag: string }
interface MergedFirst extends Array<number> {}
class MergedFirst extends Array<number> {}
interface BadHeritage extends (Array)<number> {}
declare const state: {
	scores: Scores;
	bytes: Bytes;
	multi: MultiPart;
	sub: SubArray;
	merged: MergedArray;
	mergedFirst: MergedFirst;
};
declare const directMulti: MultiPart;
declare const directMergedFirst: MergedFirst;
declare const directBad: BadHeritage;
void state.scores;
void state.bytes;
void state.multi;
void state.sub;
void state.merged;
void state.mergedFirst;
void directMulti;
void directMergedFirst;
void directBad;

const KEY = "id";
const sym = Symbol("s");
class Box {
	get id() { return 1; }
	get [sym]() { return 2; }
	plain = 3;
}
declare const box: Box;
void box[KEY];
void box[sym];
void box["plain"];
`
	jsPath := tspath.ResolvePath(root.Dir, "obj-getter.js")
	jsCode := `
const key = "ok";
const box = { get ok() { return true; }, plain: 1 };
const alias = box;
const overwrittenByGetter = { ok: false, get ok() { return true; } };
const overwrittenByData = { get ok() { return true; }, ok: true };
const setterThenData = { set ok(v) {}, ok: true };
const getterThenSetter = { get ok() { return true; }, set ok(v) {} };
const computedGetter = { get [key]() { return true; } };
void ({ get ok() { return true; } }).ok;
void box.ok;
void box["ok"];
void box.plain;
void alias.ok;
void overwrittenByGetter.ok;
void overwrittenByData.ok;
void setterThenData.ok;
void getterThenSetter.ok;
void computedGetter.ok;
const List = Array;
class Items extends Array {}
function logicalCheck(config) {
	void (config && new List(1, 2));
	void (config && new Items(1, 2));
}
`
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{tsPath: tsCode, jsPath: jsCode})
	program, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", hostfs.CreateCompilerHost(root.Dir, fs))
	assert.NilError(t, err)
	tsSF := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(tsPath))
	chk, release := program.GetTypeCheckerForFile(t.Context(), tsSF)
	defer release()

	tsCtx := rule.RuleContext{
		SourceFile:  tsSF,
		TypeChecker: chk,
		Refs:        ruleruntime.NewRefStore(tsSF, program.Options(), chk, ruleruntime.RefStoreInit{}),
	}
	var propAccesses []*ast.Node
	var elemAccesses []*ast.Node
	var collectTS func(*ast.Node) bool
	collectTS = func(node *ast.Node) bool {
		if node != nil {
			switch node.Kind {
			case ast.KindPropertyAccessExpression:
				propAccesses = append(propAccesses, node)
			case ast.KindElementAccessExpression:
				elemAccesses = append(elemAccesses, node)
			}
		}
		return node.ForEachChild(collectTS)
	}
	collectTS(tsSF.AsNode())
	assert.Equal(t, len(propAccesses), 6)

	ifaceOpts := ArrayReceiverOptions{CheckInterfaceHeritage: true, ReadJSDoc: true}
	assert.Assert(t, !IsKnownNonIndexedCollectionWithOptions(tsCtx, propAccesses[0], ifaceOpts)) // state.scores
	assert.Assert(t, !IsKnownNonIndexedCollectionWithOptions(tsCtx, propAccesses[1], ifaceOpts)) // state.bytes
	assert.Assert(t, !IsKnownNonIndexedCollectionWithOptions(tsCtx, propAccesses[2], ifaceOpts)) // state.multi
	assert.Assert(t, IsKnownNonIndexedCollectionWithOptions(tsCtx, propAccesses[3], ifaceOpts))  // state.sub
	assert.Assert(t, IsKnownNonIndexedCollectionWithOptions(tsCtx, propAccesses[4], ifaceOpts))  // state.merged
	assert.Assert(t, IsKnownNonIndexedCollectionWithOptions(tsCtx, propAccesses[5], ifaceOpts))  // state.mergedFirst
	assert.Assert(t, !IsKnownNonIndexedCollectionWithOptions(tsCtx, findReferenceIdentifier(t, tsSF, "directMulti"), ifaceOpts))
	assert.Assert(t, IsKnownNonIndexedCollectionWithOptions(tsCtx, findReferenceIdentifier(t, tsSF, "directMergedFirst"), ifaceOpts))
	// Malformed heritage must not panic.
	_ = IsKnownNonIndexedCollectionWithOptions(tsCtx, findReferenceIdentifier(t, tsSF, "directBad"), ifaceOpts)

	assert.Equal(t, len(elemAccesses), 3)
	assert.Assert(t, AccessHasGetter(chk, elemAccesses[0]))  // box[KEY]
	assert.Assert(t, AccessHasGetter(chk, elemAccesses[1]))  // box[sym]
	assert.Assert(t, !AccessHasGetter(chk, elemAccesses[2])) // box["plain"]

	jsSF := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(jsPath))
	refs := ruleruntime.NewRefStore(jsSF, program.Options(), nil, ruleruntime.RefStoreInit{})
	evaluator := staticeval.NewStaticStringEvaluatorWithReferenceResolver(nil, jsSF, refs)
	var accesses []*ast.Node
	var binaries []*ast.Node
	var collectJS func(*ast.Node) bool
	collectJS = func(node *ast.Node) bool {
		if node != nil {
			if ast.IsAccessExpression(node) {
				accesses = append(accesses, node)
			} else if ast.IsBinaryExpression(node) {
				binaries = append(binaries, node)
			}
		}
		return node.ForEachChild(collectJS)
	}
	collectJS(jsSF.AsNode())
	assert.Equal(t, len(accesses), 10)
	assert.Assert(t, ObjectLiteralAccessHasGetter(evaluator, accesses[0]))  // inline getter
	assert.Assert(t, ObjectLiteralAccessHasGetter(evaluator, accesses[1]))  // box.ok
	assert.Assert(t, ObjectLiteralAccessHasGetter(evaluator, accesses[2]))  // box["ok"]
	assert.Assert(t, !ObjectLiteralAccessHasGetter(evaluator, accesses[3])) // box.plain
	assert.Assert(t, ObjectLiteralAccessHasGetter(evaluator, accesses[4]))  // alias.ok
	assert.Assert(t, ObjectLiteralAccessHasGetter(evaluator, accesses[5]))  // overwrittenByGetter.ok
	assert.Assert(t, !ObjectLiteralAccessHasGetter(evaluator, accesses[6])) // overwrittenByData.ok
	assert.Assert(t, !ObjectLiteralAccessHasGetter(evaluator, accesses[7])) // setterThenData.ok
	assert.Assert(t, ObjectLiteralAccessHasGetter(evaluator, accesses[8]))  // getterThenSetter.ok
	assert.Assert(t, ObjectLiteralAccessHasGetter(evaluator, accesses[9]))  // computedGetter.ok

	jsCtx := rule.RuleContext{SourceFile: jsSF, Refs: refs}
	prodOpts := ArrayReceiverOptions{CheckArrayProducers: true, ReadJSDoc: true}
	assert.Equal(t, len(binaries), 2)
	assert.Assert(t, !IsKnownNonIndexedCollectionWithOptions(jsCtx, binaries[0], prodOpts)) // config && new List(1, 2) stays unknown
	assert.Assert(t, !IsKnownNonIndexedCollectionWithOptions(jsCtx, binaries[1], prodOpts)) // config && new Items(1, 2) stays unknown
}

func TestIsKnownNonArrayWithOptionsAndThisSyntax(t *testing.T) {
	root := fixtures.GetRootDir()
	jsPath := tspath.ResolvePath(root.Dir, "this-syntax-js.js")
	tsPath := tspath.ResolvePath(root.Dir, "this-syntax-ts.ts")
	jsCode := `
const obj = {
	method() { return this; },
	fn: function() { return this; },
	arrow: () => this,
};
class Custom {
	field = this;
	method() { return this; }
}
class Sub extends Array {
	field = this;
	static s = this;
	static { void this; }
	method() { return this; }
	static sm() { return this; }
}
void new Uint8Array();
`
	tsCode := `
interface Custom { splice(i: number): string[]; }
interface MergedArray { tag: string; }
class MergedArray extends Array<number> {}
function withCustom(this: Custom) { return this; }
function withArray(this: string[]) { return this; }
declare const bytes: Uint8Array;
declare const mixed: string[] | Custom;
void bytes;
void mixed;
void new MergedArray();
`
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{jsPath: jsCode, tsPath: tsCode})
	program, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", hostfs.CreateCompilerHost(root.Dir, fs))
	assert.NilError(t, err)

	opts := ArrayReceiverOptions{
		CheckArrayProducers:        true,
		CheckClassHeritage:         true,
		CheckClassSyntax:           true,
		ReadJSDoc:                  true,
		TreatMixedUnionAsNonTarget: true,
	}

	jsSF := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(jsPath))
	jsCtx := rule.RuleContext{
		SourceFile: jsSF,
		Refs:       ruleruntime.NewRefStore(jsSF, program.Options(), nil, ruleruntime.RefStoreInit{}),
	}
	var jsThis []*ast.Node
	var jsNew *ast.Node
	var walkJS func(*ast.Node) bool
	walkJS = func(node *ast.Node) bool {
		if node != nil {
			switch node.Kind {
			case ast.KindThisKeyword:
				jsThis = append(jsThis, node)
			case ast.KindNewExpression:
				jsNew = node
			}
		}
		return node.ForEachChild(walkJS)
	}
	walkJS(jsSF.AsNode())
	assert.Equal(t, len(jsThis), 10)
	assert.Assert(t, IsKnownNonArrayWithOptions(jsCtx, jsThis[0], opts))  // obj.method
	assert.Assert(t, IsKnownNonArrayWithOptions(jsCtx, jsThis[1], opts))  // obj.fn
	assert.Assert(t, !IsKnownNonArrayWithOptions(jsCtx, jsThis[2], opts)) // obj.arrow (outer this -> unknown)
	assert.Assert(t, IsKnownNonArrayWithOptions(jsCtx, jsThis[3], opts))  // Custom.field
	assert.Assert(t, IsKnownNonArrayWithOptions(jsCtx, jsThis[4], opts))  // Custom.method
	assert.Assert(t, !IsKnownNonArrayWithOptions(jsCtx, jsThis[5], opts)) // Sub.field
	assert.Assert(t, IsKnownNonArrayWithOptions(jsCtx, jsThis[6], opts))  // Sub.s (static field)
	assert.Assert(t, IsKnownNonArrayWithOptions(jsCtx, jsThis[7], opts))  // Sub static block
	assert.Assert(t, !IsKnownNonArrayWithOptions(jsCtx, jsThis[8], opts)) // Sub.method
	assert.Assert(t, IsKnownNonArrayWithOptions(jsCtx, jsThis[9], opts))  // Sub.sm (static method)
	assert.Assert(t, IsKnownNonArrayWithOptions(jsCtx, jsNew, opts))      // new Uint8Array()

	tsSF := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(tsPath))
	tsCtx := rule.RuleContext{
		SourceFile: tsSF,
		Refs:       ruleruntime.NewRefStore(tsSF, program.Options(), nil, ruleruntime.RefStoreInit{}),
	}
	var tsThis []*ast.Node
	var tsNew *ast.Node
	var walkTS func(*ast.Node) bool
	walkTS = func(node *ast.Node) bool {
		if node != nil {
			switch node.Kind {
			case ast.KindThisKeyword:
				tsThis = append(tsThis, node)
			case ast.KindNewExpression:
				tsNew = node
			}
		}
		return node.ForEachChild(walkTS)
	}
	walkTS(tsSF.AsNode())
	assert.Equal(t, len(tsThis), 2)
	assert.Assert(t, IsKnownNonArrayWithOptions(tsCtx, tsThis[0], opts))  // withCustom
	assert.Assert(t, !IsKnownNonArrayWithOptions(tsCtx, tsThis[1], opts)) // withArray
	assert.Assert(t, IsKnownNonArrayWithOptions(tsCtx, findReferenceIdentifier(t, tsSF, "bytes"), opts))
	assert.Assert(t, IsKnownNonArrayWithOptions(tsCtx, findReferenceIdentifier(t, tsSF, "mixed"), opts))
	assert.Assert(t, !IsKnownNonArrayWithOptions(tsCtx, tsNew, opts)) // new MergedArray()
}

func TestLogicalArrayReceiverNullishAndFalsy(t *testing.T) {
	root := fixtures.GetRootDir()
	tsPath := tspath.ResolvePath(root.Dir, "logical-array-ts.ts")
	jsPath := tspath.ResolvePath(root.Dir, "logical-array-js.js")
	tsCode := `
export {};
declare const arrOrNull: number[] | null;
declare const arrOrUndefined: number[] | undefined;
declare const arrOrFalse: number[] | false;
declare const arrOrBool: number[] | boolean;
declare const numOrNull: number | null;
declare const num: number;
declare const str: string;
declare const flag: boolean;
declare const onlyNullish: null | undefined;
function getMaybeArr() { return Math.random() > 0.5 ? [1, 2] : null; }
const inferredNullable = getMaybeArr();
const custom = { splice() { return []; } };
const nullishCoalesceArr = arrOrNull ?? [1, 2];
const nullishCoalesceUndefinedArr = arrOrUndefined ?? [1, 2];
const nullishCoalesceInferred = inferredNullable ?? [1, 2];
const nullishCoalesceNull = null ?? [1, 2];
const nullishCoalesceUndefined = undefined ?? [1, 2];
const nullishCoalesceVoid = void 0 ?? [1, 2];
const nullishCoalesceOnlyNullish = onlyNullish ?? [1, 2];
const nullishCoalesceFalse = false ?? [1, 2];
const nullishCoalesceZero = 0 ?? [1, 2];
const nullishCoalesceNum = num ?? [1, 2];
const nullishCoalesceNumOrNull = numOrNull ?? [1, 2];
const nullishCoalesceCustom = null ?? custom;
const nullishCoalesceArrNull = arrOrNull ?? null;
const orFalse = false || [1, 2];
const orZero = 0 || [1, 2];
const orNegZero = -0 || [1, 2];
const orEmptyStr = "" || [1, 2];
const orEmptyTpl = ` + "``" + ` || [1, 2];
const orZeroBigInt = 0n || [1, 2];
const orNaN = NaN || [1, 2];
const orNull = null || [1, 2];
const orUndefined = undefined || [1, 2];
const orArrOrFalse = arrOrFalse || [1, 2];
const orArrOrNull = arrOrNull || [1, 2];
const orArrOrBool = arrOrBool || [1, 2];
const orStr = str || [1, 2];
const orNum = num || [1, 2];
const orFlag = flag || [1, 2];
const orTrue = true || [1, 2];
const orOne = 1 || [1, 2];
const orNonEmpty = "x" || [1, 2];
const orOneBigInt = 1n || [1, 2];
const nestedNullishThenOr = (arrOrNull ?? false) || [1, 2];
const nestedOrThenNullish = (arrOrNull || false) ?? [1, 2];
declare const backup: unknown;
const nestedNullishBackup = (arrOrNull ?? backup) ?? [1, 2];
const nestedArrFallback = (arrOrNull ?? arrOrUndefined) ?? [1, 2];
`
	jsCode := `
const custom = { splice() { return []; } };
const f = false;
const n = null;
const nullishNull = null ?? [1, 2];
const nullishUndefined = undefined ?? [1, 2];
const nullishVoid = void 0 ?? [1, 2];
const nullishConstNull = n ?? [1, 2];
const nullishFalse = false ?? [1, 2];
const orFalse = false || [1, 2];
const orConstFalse = f || [1, 2];
const orZero = 0 || [1, 2];
const orEmpty = "" || [1, 2];
const orZeroBigInt = 0n || [1, 2];
const orHexZeroBigInt = 0x0n || [1, 2];
const orNegZeroBigInt = -0n || [1, 2];
const orNaN = NaN || [1, 2];
const orTrue = true || [1, 2];
const orCustom = unknownArr || custom;
function unknownFallback(flag, backup) {
	const nullableItems = flag ? [1] : null;
	const falsyItems = flag ? [1] : false;
	const conditionalNullOrBackup = flag ? null : backup;
	const nullishUnknownFallback = nullableItems ?? backup;
	const orUnknownFallback = falsyItems || backup;
	const nullUnknownFallback = null ?? backup;
	const falseUnknownFallback = false || backup;
	const conditionalNullishArray = conditionalNullOrBackup ?? [1, 2];
	const nestedNullBackupNullish = (null ?? backup) ?? [1, 2];
	const nestedNullBackupOr = (null ?? backup) || [1, 2];
	const nestedFalseBackupOr = (false || backup) || [1, 2];
	return [
		nullishUnknownFallback,
		orUnknownFallback,
		nullUnknownFallback,
		falseUnknownFallback,
		conditionalNullishArray,
		nestedNullBackupNullish,
		nestedNullBackupOr,
		nestedFalseBackupOr,
	];
}
function shadowed(undefined, NaN) {
	const shadowedUndef = undefined ?? [1, 2];
	const shadowedNaN = NaN || [1, 2];
	return [shadowedUndef, shadowedNaN];
}
with ({ undefined: custom }) {
	const withUndef = undefined ?? [1, 2];
	void withUndef;
}
with ({ NaN: custom }) {
	const withNaN = NaN || [1, 2];
	void withNaN;
}
`
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{tsPath: tsCode, jsPath: jsCode})
	program, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", hostfs.CreateCompilerHost(root.Dir, fs))
	assert.NilError(t, err)

	opts := ArrayReceiverOptions{
		CheckArrayProducers:        true,
		CheckClassHeritage:         true,
		CheckClassSyntax:           true,
		ReadJSDoc:                  true,
		TreatMixedUnionAsNonTarget: true,
	}

	collectInits := func(sf *ast.SourceFile) map[string]*ast.Node {
		inits := make(map[string]*ast.Node)
		var walk func(*ast.Node) bool
		walk = func(n *ast.Node) bool {
			if n != nil && ast.IsVariableDeclaration(n) && ast.IsIdentifier(n.Name()) && n.Initializer() != nil {
				inits[n.Name().Text()] = n.Initializer()
			}
			return n.ForEachChild(walk)
		}
		walk(sf.AsNode())
		return inits
	}

	tsSF := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(tsPath))
	chk, release := program.GetTypeCheckerForFile(t.Context(), tsSF)
	defer release()
	tsInits := collectInits(tsSF)

	for _, withChecker := range []bool{true, false} {
		var tc *checker.Checker
		if withChecker {
			tc = chk
		}
		tsCtx := rule.RuleContext{
			SourceFile:  tsSF,
			TypeChecker: tc,
			Refs:        ruleruntime.NewRefStore(tsSF, program.Options(), tc, ruleruntime.RefStoreInit{}),
		}
		for _, tcCase := range []struct {
			name        string
			wantNonArr  bool
			wantIsArr   bool
			checkerOnly bool
		}{
			{name: "nullishCoalesceArr", wantNonArr: false, wantIsArr: true},
			{name: "nullishCoalesceUndefinedArr", wantNonArr: false, wantIsArr: true},
			{name: "nullishCoalesceInferred", wantNonArr: false, wantIsArr: true, checkerOnly: true},
			{name: "nullishCoalesceNull", wantNonArr: false, wantIsArr: true},
			{name: "nullishCoalesceUndefined", wantNonArr: false, wantIsArr: true},
			{name: "nullishCoalesceVoid", wantNonArr: false, wantIsArr: true},
			{name: "nullishCoalesceOnlyNullish", wantNonArr: false, wantIsArr: true},
			{name: "nullishCoalesceFalse", wantNonArr: true, wantIsArr: false},
			{name: "nullishCoalesceZero", wantNonArr: true, wantIsArr: false},
			{name: "nullishCoalesceNum", wantNonArr: true, wantIsArr: false},
			{name: "nullishCoalesceNumOrNull", wantNonArr: true, wantIsArr: false},
			{name: "nullishCoalesceCustom", wantNonArr: true, wantIsArr: false},
			{name: "nullishCoalesceArrNull", wantNonArr: true, wantIsArr: false},
			{name: "orFalse", wantNonArr: false, wantIsArr: true},
			{name: "orZero", wantNonArr: false, wantIsArr: true},
			{name: "orNegZero", wantNonArr: false, wantIsArr: true},
			{name: "orEmptyStr", wantNonArr: false, wantIsArr: true},
			{name: "orEmptyTpl", wantNonArr: false, wantIsArr: true},
			{name: "orZeroBigInt", wantNonArr: false, wantIsArr: true},
			{name: "orNaN", wantNonArr: false, wantIsArr: true},
			{name: "orNull", wantNonArr: false, wantIsArr: true},
			{name: "orUndefined", wantNonArr: false, wantIsArr: true},
			{name: "orArrOrFalse", wantNonArr: false, wantIsArr: true},
			{name: "orArrOrNull", wantNonArr: false, wantIsArr: true},
			{name: "orArrOrBool", wantNonArr: true, wantIsArr: false},
			{name: "orStr", wantNonArr: true, wantIsArr: false},
			{name: "orNum", wantNonArr: true, wantIsArr: false},
			{name: "orFlag", wantNonArr: true, wantIsArr: false},
			{name: "orTrue", wantNonArr: true, wantIsArr: false},
			{name: "orOne", wantNonArr: true, wantIsArr: false},
			{name: "orNonEmpty", wantNonArr: true, wantIsArr: false},
			{name: "orOneBigInt", wantNonArr: true, wantIsArr: false},
			{name: "nestedNullishThenOr", wantNonArr: false, wantIsArr: true},
			{name: "nestedOrThenNullish", wantNonArr: true, wantIsArr: false},
			{name: "nestedNullishBackup", wantNonArr: true, wantIsArr: false},
			{name: "nestedArrFallback", wantNonArr: false, wantIsArr: true},
		} {
			if tcCase.checkerOnly && !withChecker {
				continue
			}
			expr := tsInits[tcCase.name]
			assert.Assert(t, expr != nil, tcCase.name)
			if got := IsKnownNonArrayWithOptions(tsCtx, expr, opts); got != tcCase.wantNonArr {
				t.Errorf("ts(checker=%v) IsKnownNonArrayWithOptions(%s) = %v, want %v", withChecker, tcCase.name, got, tcCase.wantNonArr)
			}
			if got := IsArrayWithOptions(tsCtx, expr, opts); got != tcCase.wantIsArr {
				t.Errorf("ts(checker=%v) IsArrayWithOptions(%s) = %v, want %v", withChecker, tcCase.name, got, tcCase.wantIsArr)
			}
		}
	}

	jsSF := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(jsPath))
	jsCtx := rule.RuleContext{
		SourceFile: jsSF,
		Refs:       ruleruntime.NewRefStore(jsSF, program.Options(), nil, ruleruntime.RefStoreInit{}),
	}
	jsInits := collectInits(jsSF)
	for _, tcCase := range []struct {
		name       string
		wantNonArr bool
		wantIsArr  bool
	}{
		{name: "nullishNull", wantNonArr: false, wantIsArr: true},
		{name: "nullishUndefined", wantNonArr: false, wantIsArr: true},
		{name: "nullishVoid", wantNonArr: false, wantIsArr: true},
		{name: "nullishConstNull", wantNonArr: false, wantIsArr: true},
		{name: "nullishFalse", wantNonArr: true, wantIsArr: false},
		{name: "orFalse", wantNonArr: false, wantIsArr: true},
		{name: "orConstFalse", wantNonArr: false, wantIsArr: true},
		{name: "orZero", wantNonArr: false, wantIsArr: true},
		{name: "orEmpty", wantNonArr: false, wantIsArr: true},
		{name: "orZeroBigInt", wantNonArr: false, wantIsArr: true},
		{name: "orHexZeroBigInt", wantNonArr: false, wantIsArr: true},
		{name: "orNegZeroBigInt", wantNonArr: false, wantIsArr: true},
		{name: "orNaN", wantNonArr: false, wantIsArr: true},
		{name: "orTrue", wantNonArr: true, wantIsArr: false},
		{name: "orCustom", wantNonArr: true, wantIsArr: false},
		// Unproven fallbacks must NOT be simplified by stripping nullish/falsy from left.
		{name: "nullishUnknownFallback", wantNonArr: true, wantIsArr: false},
		{name: "orUnknownFallback", wantNonArr: true, wantIsArr: false},
		{name: "nullUnknownFallback", wantNonArr: true, wantIsArr: false},
		{name: "falseUnknownFallback", wantNonArr: true, wantIsArr: false},
		// Nested/conditional expressions whose stripped left stays unknown must fall back
		// to unstripped classification so mixed unions stay non-target.
		{name: "conditionalNullishArray", wantNonArr: true, wantIsArr: false},
		{name: "nestedNullBackupNullish", wantNonArr: true, wantIsArr: false},
		{name: "nestedNullBackupOr", wantNonArr: true, wantIsArr: false},
		{name: "nestedFalseBackupOr", wantNonArr: true, wantIsArr: false},
		// Shadowed `undefined` and `NaN` parameters and `with` bindings must NOT be stripped.
		{name: "shadowedUndef", wantNonArr: false, wantIsArr: false},
		{name: "shadowedNaN", wantNonArr: false, wantIsArr: false},
		{name: "withUndef", wantNonArr: false, wantIsArr: false},
		{name: "withNaN", wantNonArr: false, wantIsArr: false},
	} {
		expr := jsInits[tcCase.name]
		assert.Assert(t, expr != nil, tcCase.name)
		if got := IsKnownNonArrayWithOptions(jsCtx, expr, opts); got != tcCase.wantNonArr {
			t.Errorf("js IsKnownNonArrayWithOptions(%s) = %v, want %v", tcCase.name, got, tcCase.wantNonArr)
		}
		if got := IsArrayWithOptions(jsCtx, expr, opts); got != tcCase.wantIsArr {
			t.Errorf("js IsArrayWithOptions(%s) = %v, want %v", tcCase.name, got, tcCase.wantIsArr)
		}
	}

	// Long inline `??` / `||` chains must not hit exponential O(2^N) step blowup.
	chainCode := "const nonTargetChain = 1" + strings.Repeat(" ?? [1]", 25) + ";\n" +
		"const unknownChain = unknownValue" + strings.Repeat(" ?? [1]", 25) + ";\n" +
		"const nestedNullBackupChain = (null ?? backup)" + strings.Repeat(" ?? [1]", 25) + ";\n" +
		"const nullishChain = null" + strings.Repeat(" ?? [1]", 25) + ";\n" +
		"const orNonTargetChain = 1" + strings.Repeat(" || [1]", 25) + ";\n"
	chainSF := parseTestJavaScript(chainCode)
	chainCtx := rule.RuleContext{
		SourceFile: chainSF,
		Refs:       ruleruntime.NewRefStore(chainSF, program.Options(), nil, ruleruntime.RefStoreInit{}),
	}
	chainInits := collectInits(chainSF)
	for _, tcCase := range []struct {
		name       string
		wantNonArr bool
		wantIsArr  bool
	}{
		{name: "nonTargetChain", wantNonArr: true, wantIsArr: false},
		{name: "unknownChain", wantNonArr: false, wantIsArr: false},
		{name: "nestedNullBackupChain", wantNonArr: true, wantIsArr: false},
		{name: "nullishChain", wantNonArr: false, wantIsArr: true},
		{name: "orNonTargetChain", wantNonArr: true, wantIsArr: false},
	} {
		expr := chainInits[tcCase.name]
		assert.Assert(t, expr != nil, tcCase.name)
		state := &arrayReceiverWalkState{options: opts}
		_ = classifyArrayReceiverInner(chainCtx, expr, arrayTargets, knownNonArrayNames, state)
		if state.hitLimit {
			t.Errorf("chain(%s) hit maxArrayReceiverSteps (%d steps)", tcCase.name, state.steps)
		}
		if got := IsKnownNonArrayWithOptions(chainCtx, expr, opts); got != tcCase.wantNonArr {
			t.Errorf("chain IsKnownNonArrayWithOptions(%s) = %v, want %v", tcCase.name, got, tcCase.wantNonArr)
		}
		if got := IsArrayWithOptions(chainCtx, expr, opts); got != tcCase.wantIsArr {
			t.Errorf("chain IsArrayWithOptions(%s) = %v, want %v", tcCase.name, got, tcCase.wantIsArr)
		}
	}
}

func TestClassifyTypeCyclicHeritageAndTypeParameters(t *testing.T) {
	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "type-classifier-cycles.ts")
	code := `
export {};
interface CycA extends CycB {}
interface CycB extends CycA {}
class ClsA extends ClsB {}
class ClsB extends ClsA {}
interface GenA<T> extends GenB<T[]> {}
interface GenB<T> extends GenA<T[]> {}
interface CycToString extends CycA, String {}
declare const ifaceCycle: CycA;
declare const classCycle: ClsA;
declare const genericCycle: GenA<number>;
declare const cycleWithTarget: CycToString;
function mutualParams<T extends U, U extends T>(mutualVal: T) { return mutualVal; }
function selfParam<T extends T>(selfVal: T) { return selfVal; }
function unionCycle<T extends U | string, U extends T | number>(unionVal: T) { return unionVal; }
function booleanCycle<T extends U, U extends T>(boolVal: T) { return boolVal; }
void ifaceCycle;
void classCycle;
void genericCycle;
void cycleWithTarget;
`
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", hostfs.CreateCompilerHost(root.Dir, fs))
	assert.NilError(t, err)
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	assert.Assert(t, sourceFile != nil)
	typeChecker, done := program.GetTypeChecker(t.Context())
	defer done()

	ctx := rule.RuleContext{
		SourceFile:  sourceFile,
		TypeChecker: typeChecker,
		Refs:        ruleruntime.NewRefStore(sourceFile, program.Options(), typeChecker, ruleruntime.RefStoreInit{}),
	}
	options := TypeClassifierOptions{
		TargetTypeNames: utils.NewSetFromItems("String"),
		IsTargetType: func(t *checker.Type) bool {
			return utils.IsTypeFlagSet(t, checker.TypeFlagsStringLike)
		},
		HeritageSymbolFlags: ast.SymbolFlagsClass | ast.SymbolFlagsInterface,
	}

	for _, test := range []struct {
		name string
		want TypeClass
	}{
		{name: "ifaceCycle", want: TypeNonTarget},
		{name: "classCycle", want: TypeNonTarget},
		{name: "genericCycle", want: TypeNonTarget},
		{name: "cycleWithTarget", want: TypeTarget},
		{name: "mutualVal", want: TypeUnknown},
		{name: "selfVal", want: TypeUnknown},
		{name: "unionVal", want: TypeUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			node := findReferenceIdentifier(t, sourceFile, test.name)
			got := ClassifyType(ctx, typeChecker.GetTypeAtLocation(node), options)
			if got != test.want {
				t.Fatalf("ClassifyType(%s) = %v, want %v", test.name, got, test.want)
			}
			// Exercise string and boolean classifiers on the same cyclic types.
			_ = IsKnownNonString(ctx, node)
			_ = isBooleanType(ctx, typeChecker.GetTypeAtLocation(node))
		})
	}
	boolNode := findReferenceIdentifier(t, sourceFile, "boolVal")
	assert.Assert(t, !isBooleanType(ctx, typeChecker.GetTypeAtLocation(boolNode)))
}

func findReferenceIdentifier(t *testing.T, sourceFile *ast.SourceFile, name string) *ast.Node {
	t.Helper()
	var found *ast.Node
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node == nil {
			return false
		}
		if ast.IsIdentifier(node) && node.AsIdentifier().Text == name && !ast.IsDeclarationName(node) {
			parent := node.Parent
			if parent != nil &&
				(parent.Kind == ast.KindVoidExpression || parent.Kind == ast.KindReturnStatement) {
				found = node
				return true
			}
		}
		return node.ForEachChild(visit)
	}
	visit(sourceFile.AsNode())
	if found == nil {
		t.Fatalf("missing reference identifier %q", name)
	}
	return found
}

func TestClosureJSDocCommentCloserDoesNotPanic(t *testing.T) {
	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "jsdoc-closure-comment-closer.js")
	code := `
/** @param {function(*=/): void} x */
function f(x) {
	return x;
}

/** @type {function(*=/): void} */
const g = () => {};
void g;

/** @param {function(number=): void} h */
function validOptional(h) {
	return h;
}
`
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", hostfs.CreateCompilerHost(root.Dir, fs))
	assert.NilError(t, err)
	sf := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	assert.Assert(t, sf != nil)
	ctx := rule.RuleContext{
		SourceFile: sf,
		Refs:       ruleruntime.NewRefStore(sf, program.Options(), nil, ruleruntime.RefStoreInit{}),
	}

	isNonDOM := NewNonDOMNodeCheck(ctx)
	// Must not panic when dropping `=` from `*=/` would fuse a premature `*/`.
	_ = isNonDOM(findReferenceIdentifier(t, sf, "x"))
	_ = isNonDOM(findReferenceIdentifier(t, sf, "g"))
	// Normal optional Closure function parameters must still classify as non-DOM.
	assert.Equal(t, isNonDOM(findReferenceIdentifier(t, sf, "h")), true)

	// Exercise value_annotation.go's adaptClosureCallableTag and parseCallableJSDoc too.
	params := map[string]*ast.Node{}
	var declG *ast.Node
	var collect func(*ast.Node) bool
	collect = func(node *ast.Node) bool {
		if node == nil {
			return false
		}
		if ast.IsParameterDeclaration(node) && node.Name() != nil && ast.IsIdentifier(node.Name()) {
			params[node.Name().Text()] = node
		}
		if ast.IsVariableDeclaration(node) && node.Name() != nil && ast.IsIdentifier(node.Name()) && node.Name().Text() == "g" {
			declG = node
		}
		return node.ForEachChild(collect)
	}
	collect(sf.AsNode())

	assert.Assert(t, params["x"] != nil)
	assert.Assert(t, declG != nil)
	_, _ = valueTypeAnnotation(ctx, params["x"], true)
	_, _ = valueTypeAnnotation(ctx, declG, true)

	validAnn, _ := valueTypeAnnotation(ctx, params["h"], true)
	assert.Assert(t, validAnn != nil, "expected valid Closure function annotation to remain recoverable")

	// Malformed synthetic comments must not panic when parsing yields no statements.
	_ = parseCallableJSDoc("/** */", nil)
	_ = parseCallableJSDoc("/** unclosed", nil)

	// Exercise boolean_annotation.go's closureCallableAnnotation and synthetic parse guards.
	boolFilePath := tspath.ResolvePath(root.Dir, "jsdoc-boolean-closure-comment-closer.js")
	boolCode := `
/** @type {function(): boolean} */
const validBoolFn = () => true;
void validBoolFn;

/** @param {function(): boolean} validParam */
function useValidParam(validParam) {
	return validParam();
}

/** @type {function(): boolean */
const unclosedTypeFn = () => ({});
void unclosedTypeFn;

/** @param {function(*=/): boolean} closingParam */
function useClosingParam(closingParam) {
	return closingParam();
}
`
	boolFS := hostfs.NewOverlayVFS(root.FS, map[string]string{boolFilePath: boolCode})
	boolProgram, err := hostfs.CreateProgram(true, boolFS, root.Dir, "tsconfig.json", hostfs.CreateCompilerHost(root.Dir, boolFS))
	assert.NilError(t, err)
	boolSF := boolProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(boolFilePath))
	assert.Assert(t, boolSF != nil)
	boolCtx := rule.RuleContext{
		SourceFile: boolSF,
		Refs:       ruleruntime.NewRefStore(boolSF, boolProgram.Options(), nil, ruleruntime.RefStoreInit{}),
	}

	var validVarDecl, unclosedVarDecl, validParamDecl, closingParamDecl *ast.Node
	var collectBool func(*ast.Node) bool
	collectBool = func(node *ast.Node) bool {
		if node == nil {
			return false
		}
		if ast.IsVariableDeclaration(node) && node.Name() != nil && ast.IsIdentifier(node.Name()) {
			switch node.Name().Text() {
			case "validBoolFn":
				validVarDecl = node
			case "unclosedTypeFn":
				unclosedVarDecl = node
			}
		}
		if ast.IsParameterDeclaration(node) && node.Name() != nil && ast.IsIdentifier(node.Name()) {
			switch node.Name().Text() {
			case "validParam":
				validParamDecl = node
			case "closingParam":
				closingParamDecl = node
			}
		}
		return node.ForEachChild(collectBool)
	}
	collectBool(boolSF.AsNode())
	assert.Assert(t, validVarDecl != nil && unclosedVarDecl != nil && validParamDecl != nil && closingParamDecl != nil)

	adaptedVar, _ := booleanValueAnnotation(boolCtx, validVarDecl)
	assert.Assert(t, adaptedVar != nil && adaptedVar.Kind == ast.KindFunctionType)
	adaptedParam, _ := booleanValueAnnotation(boolCtx, validParamDecl)
	assert.Assert(t, adaptedParam != nil && adaptedParam.Kind == ast.KindFunctionType)

	// Unclosed JSDoc, comment-closer text, and nil SourceFile must not panic.
	_, _ = booleanValueAnnotation(boolCtx, unclosedVarDecl)
	_, _ = booleanValueAnnotation(boolCtx, closingParamDecl)
	if got, _ := closureCallableAnnotation(rule.RuleContext{}, validVarDecl); got != nil {
		t.Fatal("nil SourceFile must return nil annotation")
	}
	for _, malformed := range []string{"boolean */ ; /*", "boolean */", "*/ class C {}"} {
		if got := parseClosureCallableReturnType(malformed, validVarDecl); got != nil {
			t.Fatalf("parseClosureCallableReturnType(%q) = %v, want nil", malformed, got)
		}
	}
	if got := parseClosureCallableReturnType("boolean", validVarDecl); got == nil || got.Kind != ast.KindFunctionType || got.Parent != validVarDecl {
		t.Fatalf("parseClosureCallableReturnType(\"boolean\") = %v, want valid FunctionType bound to declaration", got)
	}
}
