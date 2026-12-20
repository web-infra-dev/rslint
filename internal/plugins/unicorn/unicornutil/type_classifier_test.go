package unicornutil

import (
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
