package utils_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func firstInitializerOf(t *testing.T, code string, scriptKind core.ScriptKind) *ast.Node {
	t.Helper()
	var sf *ast.SourceFile
	if scriptKind == core.ScriptKindJS {
		sf = parseJSFile(t, code)
	} else {
		fileName := "/test.ts"
		if scriptKind == core.ScriptKindTSX {
			fileName = "/test.tsx"
		}
		sf = parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: tspath.RootedFilePathFromAbsolute(fileName),
			PathKey:  tspath.PathKey(fileName),
		}, code, scriptKind)
	}
	decl := findFirstNodeOfKind(t, sf, ast.KindVariableDeclaration)
	init := decl.Initializer()
	if init == nil {
		t.Fatalf("expected initializer in %q", code)
	}
	return init
}

func TestSafeExpressionHelpers(t *testing.T) {
	t.Run("nil, root, detached, and type-position nodes", func(t *testing.T) {
		if utils.SkipSafeParensAndConstAssertions(nil) != nil ||
			utils.IsGuaranteedSafePrimitiveExpression(nil) ||
			utils.IsGuaranteedSafeNonGenericExpression(nil) {
			t.Fatal("nil node must return nil/false for all safe expression helpers")
		}

		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/test.ts",
			PathKey:  "/test.ts",
		}, `const x = 1;`, core.ScriptKindTS)
		if utils.SkipSafeParensAndConstAssertions(sf.AsNode()) != nil ||
			utils.IsGuaranteedSafePrimitiveExpression(sf.AsNode()) ||
			utils.IsGuaranteedSafeNonGenericExpression(sf.AsNode()) {
			t.Fatal("SourceFile root must return nil/false for all safe expression helpers")
		}

		factory := ast.NewNodeFactory(ast.NodeFactoryHooks{})
		detached := factory.NewNumericLiteral("1", ast.TokenFlagsNone)
		if utils.SkipSafeParensAndConstAssertions(detached) != nil ||
			utils.IsGuaranteedSafePrimitiveExpression(detached) ||
			utils.IsGuaranteedSafeNonGenericExpression(detached) {
			t.Fatal("detached node must return nil/false for all safe expression helpers")
		}

		// Negative numeric literal in type position (`type T = -1;`) is a
		// PrefixUnaryExpression inside LiteralType, not an expression context.
		typeSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/type.ts",
			PathKey:  "/type.ts",
		}, `type T = -1;`, core.ScriptKindTS)
		negInType := findFirstNodeOfKind(t, typeSF, ast.KindPrefixUnaryExpression)
		if utils.IsGuaranteedSafePrimitiveExpression(negInType) ||
			utils.IsGuaranteedSafeNonGenericExpression(negInType) {
			t.Fatal("PrefixUnaryExpression in type position must return false")
		}

		// Untagged template literal in tagged position must be rejected even when queried directly.
		tagSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/tag.ts",
			PathKey:  "/tag.ts",
		}, "const x = tag`plain`;", core.ScriptKindTS)
		taggedTpl := findFirstNodeOfKind(t, tagSF, ast.KindNoSubstitutionTemplateLiteral)
		if utils.IsGuaranteedSafePrimitiveExpression(taggedTpl) ||
			utils.IsGuaranteedSafeNonGenericExpression(taggedTpl) {
			t.Fatal("NoSubstitutionTemplateLiteral inside TaggedTemplateExpression must return false")
		}
	})

	tests := []struct {
		name       string
		code       string
		scriptKind core.ScriptKind
		wantPrim   bool
		wantNonGen bool
	}{
		// Primitive literals (with parens and const assertions)
		{name: "string literal", code: `const x = "a";`, wantPrim: true, wantNonGen: true},
		{name: "numeric literal", code: `const x = 42;`, wantPrim: true, wantNonGen: true},
		{name: "bigint literal", code: `const x = 42n;`, wantPrim: true, wantNonGen: true},
		{name: "true literal", code: `const x = true;`, wantPrim: true, wantNonGen: true},
		{name: "false literal", code: `const x = false;`, wantPrim: true, wantNonGen: true},
		{name: "null literal", code: `const x = null;`, wantPrim: true, wantNonGen: true},
		{name: "no-sub template literal", code: "const x = `plain`;", wantPrim: true, wantNonGen: true},
		{name: "parenthesized literal", code: `const x = ((1));`, wantPrim: true, wantNonGen: true},
		{name: "const-asserted literal", code: `const x = ("a") as const;`, wantPrim: true, wantNonGen: true},
		{name: "angle-bracket const-asserted literal", code: `const x = <const>1;`, wantPrim: true, wantNonGen: true},

		// void expressions (operand deferred by checkVoidExpression)
		{name: "void literal", code: `const x = void 0;`, wantPrim: true, wantNonGen: true},
		{name: "void call with arrow", code: `const x = void run(() => 1);`, wantPrim: true, wantNonGen: true},
		{name: "const-asserted void", code: `const x = (void 0) as const;`, wantPrim: true, wantNonGen: true},

		// Prefix unary chains over safe literals, void, or RegExp
		{name: "logical not literal", code: `const x = !0;`, wantPrim: true, wantNonGen: true},
		{name: "double not literal", code: `const x = !!false;`, wantPrim: true, wantNonGen: true},
		{name: "not void with arrow", code: `const x = !void run(() => 1);`, wantPrim: true, wantNonGen: true},
		{name: "not regexp literal", code: `const x = !/abc/;`},
		{name: "nested regexp truthiness", code: `const x = +(!/abc/);`},
		{name: "numeric regexp coercion", code: `const x = !+/abc/;`, wantPrim: true, wantNonGen: true},
		{name: "unary plus literal", code: `const x = +1;`, wantPrim: true, wantNonGen: true},
		{name: "unary minus literal", code: `const x = -1;`, wantPrim: true, wantNonGen: true},
		{name: "unary minus bigint", code: `const x = -1n;`, wantPrim: true, wantNonGen: true},
		{name: "const-asserted unary minus bigint", code: `const x = (-1n) as const;`, wantPrim: true, wantNonGen: true},
		{name: "nested unary minus", code: `const x = -(-1);`, wantPrim: true, wantNonGen: true},
		{name: "bitwise not literal", code: `const x = ~1;`, wantPrim: true, wantNonGen: true},
		{name: "not identifier rejected", code: `const x = !a;`, wantPrim: false, wantNonGen: false},
		{name: "unary plus identifier rejected", code: `const x = +a;`, wantPrim: false, wantNonGen: false},
		{name: "unary minus identifier rejected", code: `const x = -a;`, wantPrim: false, wantNonGen: false},
		{name: "bitwise not identifier rejected", code: `const x = ~a;`, wantPrim: false, wantNonGen: false},
		{name: "prefix increment rejected", code: `const x = ++a;`, wantPrim: false, wantNonGen: false},
		{name: "postfix increment rejected", code: `const x = a++;`, wantPrim: false, wantNonGen: false},
		{name: "non-null assertion rejected", code: `const x = a!;`, wantPrim: false, wantNonGen: false},

		// RegExp literals (non-generic only, not primitive/non-thenable)
		{name: "regexp literal", code: `const x = /foo/gi;`, wantPrim: false, wantNonGen: true},
		{name: "parenthesized regexp", code: `const x = (/foo/g);`, wantPrim: false, wantNonGen: true},
		{name: "const-asserted regexp", code: `const x = /foo/g as const;`, wantPrim: false, wantNonGen: true},

		// Compound, dynamic, and non-const-asserted expressions fall back to TypeChecker
		{name: "identifier rejected", code: `const x = a;`, wantPrim: false, wantNonGen: false},
		{name: "call rejected", code: `const x = helper();`, wantPrim: false, wantNonGen: false},
		{name: "typeof rejected", code: `const x = typeof 1;`, wantPrim: false, wantNonGen: false},
		{name: "typeof identifier rejected", code: `const x = typeof a;`, wantPrim: false, wantNonGen: false},
		{name: "delete rejected", code: `const x = delete obj.a;`, wantPrim: false, wantNonGen: false},
		{name: "comparison literals rejected", code: `const x = 1 === 2;`, wantPrim: false, wantNonGen: false},
		{name: "comparison identifier rejected", code: `const x = a === 1;`, wantPrim: false, wantNonGen: false},
		{name: "addition rejected", code: `const x = 1 + 2;`, wantPrim: false, wantNonGen: false},
		{name: "logical and rejected", code: `const x = true && false;`, wantPrim: false, wantNonGen: false},
		{name: "template expression rejected", code: "const x = `a${1}b`;", wantPrim: false, wantNonGen: false},
		{name: "tagged template rejected", code: "const x = tag`plain`;", wantPrim: false, wantNonGen: false},
		{name: "object literal rejected", code: `const x = { a: 1 };`, wantPrim: false, wantNonGen: false},
		{name: "array literal rejected", code: `const x = [1];`, wantPrim: false, wantNonGen: false},
		{name: "as any rejected", code: `const x = (1 as any) as const;`, wantPrim: false, wantNonGen: false},
		{name: "non-const assertion rejected", code: `const x = 1 as number;`, wantPrim: false, wantNonGen: false},

		// `with` statement rejects everything
		{name: "with literal", code: `with (obj) { const x = 1; }`, scriptKind: core.ScriptKindJS},
		{name: "with unary", code: `with (obj) { const x = !0; }`, scriptKind: core.ScriptKindJS},
		{name: "with void", code: `with (obj) { const x = void 0; }`, scriptKind: core.ScriptKindJS},
		{name: "with regexp", code: `with (obj) { const x = /foo/; }`, scriptKind: core.ScriptKindJS},

		// JSDoc casts reject everything (parsed as reparsed AsExpression/SatisfiesExpression)
		{name: "jsdoc cast on literal", code: `const x = /** @type {any} */ (1);`, scriptKind: core.ScriptKindJS},
		{name: "jsdoc cast on unary", code: `const x = /** @type {any} */ (!0);`, scriptKind: core.ScriptKindJS},
		{name: "jsdoc cast on void", code: `const x = /** @type {any} */ (void 0);`, scriptKind: core.ScriptKindJS},
		{name: "jsdoc cast on regexp", code: `const x = /** @type {any} */ (/foo/);`, scriptKind: core.ScriptKindJS},
		{name: "jsdoc satisfies on literal", code: "/** @satisfies {Missing} */\nconst x = 1;", scriptKind: core.ScriptKindJS},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			kind := tt.scriptKind
			if kind == core.ScriptKindUnknown {
				kind = core.ScriptKindTS
			}
			init := firstInitializerOf(t, tt.code, kind)
			if got := utils.IsGuaranteedSafePrimitiveExpression(init); got != tt.wantPrim {
				t.Errorf("IsGuaranteedSafePrimitiveExpression() = %v, want %v", got, tt.wantPrim)
			}
			if got := utils.IsGuaranteedSafeNonGenericExpression(init); got != tt.wantNonGen {
				t.Errorf("IsGuaranteedSafeNonGenericExpression() = %v, want %v", got, tt.wantNonGen)
			}
		})
	}
}

func TestSafeExpressionHelpersSoundnessAgainstTypeChecker(t *testing.T) {
	code := `
declare const anyVal: any;

const prim_str = "hi";
const prim_num = 1;
const prim_big = 1n;
const prim_bool = true;
const prim_null = null;
const prim_no_sub = ` + "`plain`" + `;
const prim_const_str = ("hi") as const;
const prim_angle_const = <const>1;
const prim_void = void anyVal;
const prim_not_num = !0;
const prim_not_void = !void anyVal;
const prim_plus_void = +void anyVal;
const prim_minus_void = -void anyVal;
const prim_tilde_void = ~void anyVal;
const prim_not_plus_re = !+/abc/;
const prim_plus_re = +/abc/;
const prim_minus_re = -/abc/;
const prim_tilde_re = ~/abc/;
const prim_plus_num = +1;
const prim_plus_str = +"1";
const prim_plus_big = +1n;
const prim_minus_num = -1;
const prim_minus_big = -1n;
const prim_minus_big_const = (-1n) as const;
const prim_minus_nested = -(-1);
const prim_tilde_num = ~1;
const prim_tilde_big = ~1n;

const re_plain = /abc/gi;
const re_parens = (/abc/g);
const re_const = (/abc/g) as const;
`

	for _, strict := range []bool{true, false} {
		name := "strict"
		if !strict {
			name = "unstrict"
		}
		t.Run(name, func(t *testing.T) {
			rootDir := tspath.NormalizePath(t.TempDir())
			entryPath := tspath.NormalizePath(filepath.Join(rootDir, "check.ts"))
			baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
			fs := hostfs.NewOverlayVFS(baseFS, map[string]string{entryPath: code})
			host := hostfs.CreateCompilerHost(rootDir, fs)
			opts := &core.CompilerOptions{
				Target: core.ScriptTargetES2020,
			}
			if strict {
				opts.Strict = core.TSTrue
			} else {
				opts.Strict = core.TSFalse
				opts.StrictNullChecks = core.TSFalse
				opts.NoImplicitAny = core.TSFalse
			}
			prog, err := hostfs.CreateProgramFromOptionsLenient(false, opts, []string{entryPath}, host)
			if err != nil {
				t.Fatalf("create program: %v", err)
			}
			sf := prog.GetSourceFile(tspath.RootedFilePathFromAbsolute(entryPath))
			if sf == nil {
				t.Fatal("missing source file")
			}
			tc, done := prog.GetTypeChecker(t.Context())
			defer done()

			checked := 0
			var visit func(*ast.Node) bool
			visit = func(n *ast.Node) bool {
				if n.Kind == ast.KindVariableDeclaration && n.Initializer() != nil && ast.IsIdentifier(n.Name()) {
					varName := n.Name().AsIdentifier().Text
					init := n.Initializer()
					switch {
					case strings.HasPrefix(varName, "prim_"):
						if !utils.IsGuaranteedSafePrimitiveExpression(init) {
							t.Errorf("%s: IsGuaranteedSafePrimitiveExpression = false, want true", varName)
						}
						if !utils.IsGuaranteedSafeNonGenericExpression(init) {
							t.Errorf("%s: IsGuaranteedSafeNonGenericExpression = false, want true", varName)
						}
					case strings.HasPrefix(varName, "re_"):
						if utils.IsGuaranteedSafePrimitiveExpression(init) {
							t.Errorf("%s: IsGuaranteedSafePrimitiveExpression = true, want false", varName)
						}
						if !utils.IsGuaranteedSafeNonGenericExpression(init) {
							t.Errorf("%s: IsGuaranteedSafeNonGenericExpression = false, want true", varName)
						}
					default:
						return false
					}

					exprType := tc.GetTypeAtLocation(init)
					if utils.IsTypeAnyType(exprType) {
						t.Errorf("%s: checker yielded any/errorType (%s)", varName, tc.TypeToString(exprType))
					}
					if utils.IsTypeAnyArrayType(exprType, tc) {
						t.Errorf("%s: checker yielded any[] (%s)", varName, tc.TypeToString(exprType))
					}
					if strings.HasPrefix(varName, "re_") {
						if utils.IsTypeReference(exprType) && len(checker.Checker_getTypeArguments(tc, exprType)) != 0 {
							t.Errorf("%s: checker yielded generic TypeReference with args (%s)", varName, tc.TypeToString(exprType))
						}
					} else if utils.IsTypeReference(exprType) {
						t.Errorf("%s: checker yielded TypeReference (%s)", varName, tc.TypeToString(exprType))
					}
					if strings.HasPrefix(varName, "prim_") {
						if !utils.IsTypeFlagSet(exprType, checker.TypeFlagsPrimitive|checker.TypeFlagsNever) {
							t.Errorf("%s: checker yielded non-primitive type (%s)", varName, tc.TypeToString(exprType))
						}
						if utils.IsThenableType(tc, init, exprType) {
							t.Errorf("%s: checker yielded thenable (%s)", varName, tc.TypeToString(exprType))
						}
					}
					checked++
				}
				return n.ForEachChild(visit)
			}
			sf.AsNode().ForEachChild(visit)
			if checked == 0 {
				t.Fatal("expected to check test variable declarations")
			}
		})
	}
}
