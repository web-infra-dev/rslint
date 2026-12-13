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
