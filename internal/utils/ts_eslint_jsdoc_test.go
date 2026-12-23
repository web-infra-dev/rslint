package utils_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestGetFunctionNameWithKindCoreJSDocCasts(t *testing.T) {
	tests := []struct {
		name string
		code string
		kind ast.Kind
		want string
	}{
		{
			name: "class field arrow",
			code: "class C { field = /** @type {Function} */ (() => {}) }",
			kind: ast.KindArrowFunction,
			want: "method 'field'",
		},
		{
			name: "static private async class field arrow",
			code: "class C { static #field = /** @type {Function} */ (async () => {}) }",
			kind: ast.KindArrowFunction,
			want: "static private async method #field",
		},
		{
			name: "class field async generator function prefers owner name",
			code: "class C { field = /** @type {Function} */ (async function* named() {}) }",
			kind: ast.KindFunctionExpression,
			want: "async generator method 'field'",
		},
		{
			name: "object property arrow",
			code: "const value = { field: /** @type {Function} */ (() => {}) };",
			kind: ast.KindArrowFunction,
			want: "method 'field'",
		},
		{
			name: "dynamic class field falls back to function name",
			code: "class C { [key] = /** @type {Function} */ (function named() {}) }",
			kind: ast.KindFunctionExpression,
			want: "method 'named'",
		},
		{
			name: "nested type and satisfies casts",
			code: "class C { field = /** @type {Function} */ (/** @satisfies {Function} */ (() => {})) }",
			kind: ast.KindArrowFunction,
			want: "method 'field'",
		},
		{
			name: "auto accessor remains a plain arrow function",
			code: "class C { static accessor #field = /** @type {Function} */ (async () => {}) }",
			kind: ast.KindArrowFunction,
			want: "async arrow function",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sourceFile := parseJSFile(t, tt.code)
			node := findFirstNodeOfKind(t, sourceFile, tt.kind)
			if got := utils.GetFunctionNameWithKindCore(node); got != tt.want {
				t.Fatalf("GetFunctionNameWithKindCore() = %q, want %q", got, tt.want)
			}
		})
	}
}

func findFirstNodeOfKind(t *testing.T, sourceFile *ast.SourceFile, kind ast.Kind) *ast.Node {
	t.Helper()
	var found *ast.Node
	var visit func(*ast.Node)
	visit = func(node *ast.Node) {
		if found != nil || node == nil {
			return
		}
		if node.Kind == kind {
			found = node
			return
		}
		node.ForEachChild(func(child *ast.Node) bool {
			visit(child)
			return found != nil
		})
	}
	visit(&sourceFile.Node)
	if found == nil {
		t.Fatalf("missing node of kind %v", kind)
	}
	return found
}

func TestIsUnsafeAssignmentParenthesizedNewMap(t *testing.T) {
	t.Parallel()

	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "unsafe-assignment-new-map.ts")
	code := `
declare const raw: Map<any, any>;
const direct: Map<string, number> = new Map();
const paren: Map<string, number> = (new Map());
const doubleParen: Map<string, number> = ((new Map()));
const parenCallee: Map<string, number> = new (Map)();
const explicitAny: Map<string, number> = (new Map<any, any>());
const parenRaw: Map<string, number> = (raw);
`
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatalf("CreateProgram() error = %v", err)
	}
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	typeChecker, done := program.GetTypeChecker(t.Context())
	defer done()

	tests := []struct {
		varName    string
		wantUnsafe bool
	}{
		{varName: "direct", wantUnsafe: false},
		{varName: "paren", wantUnsafe: false},
		{varName: "doubleParen", wantUnsafe: false},
		{varName: "parenCallee", wantUnsafe: false},
		{varName: "explicitAny", wantUnsafe: true},
		{varName: "parenRaw", wantUnsafe: true},
	}

	decls := map[string]*ast.VariableDeclaration{}
	utils.VisitDescendants(sourceFile.AsNode(), func(node *ast.Node) bool {
		if node.Kind == ast.KindVariableDeclaration {
			vd := node.AsVariableDeclaration()
			if vd != nil && vd.Name() != nil && ast.IsIdentifier(vd.Name()) {
				decls[vd.Name().AsIdentifier().Text] = vd
			}
		}
		return true
	})

	for _, tt := range tests {
		vd, ok := decls[tt.varName]
		if !ok {
			t.Fatalf("missing variable declaration %q", tt.varName)
		}
		receiverType := typeChecker.GetTypeAtLocation(vd.AsNode())
		senderType := typeChecker.GetTypeAtLocation(vd.Initializer)
		_, _, unsafe := utils.IsUnsafeAssignment(senderType, receiverType, typeChecker, vd.Initializer)
		if unsafe != tt.wantUnsafe {
			t.Errorf("IsUnsafeAssignment(%s) unsafe = %v, want %v", tt.varName, unsafe, tt.wantUnsafe)
		}
	}
}

func TestIsArrayMethodCallWithPredicate(t *testing.T) {
	t.Parallel()

	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "array-predicate-call.ts")
	code := `
declare const arr: number[];
declare const maybeArr: number[] | undefined;
declare const declaredMethod: 'filter';
arr.filter(x => x > 0);
(arr.filter)(x => x > 0);
((arr.some))(x => x > 0);
(arr["every"])(x => x > 0);
(arr["filter" as const])(x => x > 0);
(arr.filter)?.(x => x > 0);
maybeArr?.filter(x => x > 0);
(maybeArr?.filter)(x => x > 0);
(arr.map)(x => x + 1);
(arr[declaredMethod])(x => x > 0);
arr[declaredMethod](x => x > 0);
`
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatalf("CreateProgram() error = %v", err)
	}
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	typeChecker, done := program.GetTypeChecker(t.Context())
	defer done()

	if utils.IsArrayMethodCallWithPredicate(typeChecker, nil) {
		t.Fatal("IsArrayMethodCallWithPredicate(tc, nil) = true, want false")
	}
	if utils.IsArrayMethodCallWithPredicateName(typeChecker, nil, "filter") {
		t.Fatal("IsArrayMethodCallWithPredicateName(tc, nil, filter) = true, want false")
	}

	tests := []struct {
		callText string
		want     bool
	}{
		{callText: `arr.filter(x => x > 0)`, want: true},
		{callText: `(arr.filter)(x => x > 0)`, want: true},
		{callText: `((arr.some))(x => x > 0)`, want: true},
		{callText: `(arr["every"])(x => x > 0)`, want: true},
		{callText: `(arr["filter" as const])(x => x > 0)`, want: true},
		{callText: `(arr.filter)?.(x => x > 0)`, want: true},
		{callText: `maybeArr?.filter(x => x > 0)`, want: true},
		{callText: `(maybeArr?.filter)(x => x > 0)`, want: false},
		{callText: `(arr.map)(x => x + 1)`, want: false},
		{callText: `(arr[declaredMethod])(x => x > 0)`, want: false},
		{callText: `arr[declaredMethod](x => x > 0)`, want: false},
	}

	for _, tt := range tests {
		call := findNodeWithText(t, sourceFile, tt.callText)
		if got := utils.IsArrayMethodCallWithPredicate(typeChecker, call.AsCallExpression()); got != tt.want {
			t.Errorf("IsArrayMethodCallWithPredicate(%s) = %v, want %v", tt.callText, got, tt.want)
		}
	}

	// Verify IsArrayMethodCallWithPredicateName accepts externally resolved names (e.g. from staticeval).
	declCall := findNodeWithText(t, sourceFile, `arr[declaredMethod](x => x > 0)`).AsCallExpression()
	if !utils.IsArrayMethodCallWithPredicateName(typeChecker, utils.ESTreeCallCallee(declCall.Expression), "filter") {
		t.Errorf("IsArrayMethodCallWithPredicateName(..., \"filter\") = false, want true")
	}
	if utils.IsArrayMethodCallWithPredicateName(typeChecker, utils.ESTreeCallCallee(declCall.Expression), "map") {
		t.Errorf("IsArrayMethodCallWithPredicateName(..., \"map\") = true, want false")
	}
}
