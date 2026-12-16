package utils_test

import (
	"fmt"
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
	t.Run("nil, root, and detached nodes", func(t *testing.T) {
		if utils.IsGuaranteedSafePrimitiveExpression(nil) ||
			utils.IsGuaranteedSafeNonGenericExpression(nil) ||
			utils.IsGuaranteedSafeRegExpLiteral(nil) ||
			utils.IsGuaranteedSafePlainTemplate(nil) {
			t.Fatal("nil node must return false for all safe expression helpers")
		}

		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/test.ts",
			PathKey:  "/test.ts",
		}, `const x = 1;`, core.ScriptKindTS)
		if utils.IsGuaranteedSafePrimitiveExpression(sf.AsNode()) ||
			utils.IsGuaranteedSafeNonGenericExpression(sf.AsNode()) ||
			utils.IsGuaranteedSafeRegExpLiteral(sf.AsNode()) ||
			utils.IsGuaranteedSafePlainTemplate(sf.AsNode()) {
			t.Fatal("SourceFile root must return false for all safe expression helpers")
		}

		factory := ast.NewNodeFactory(ast.NodeFactoryHooks{})
		detached := factory.NewNumericLiteral("1", ast.TokenFlagsNone)
		if utils.IsGuaranteedSafePrimitiveExpression(detached) ||
			utils.IsGuaranteedSafeNonGenericExpression(detached) ||
			utils.IsGuaranteedSafeRegExpLiteral(detached) ||
			utils.IsGuaranteedSafePlainTemplate(detached) {
			t.Fatal("detached node must return false for all safe expression helpers")
		}
	})

	tests := []struct {
		name         string
		code         string
		scriptKind   core.ScriptKind
		wantPrim     bool
		wantNonTR    bool
		wantRegExp   bool
		wantTemplate bool
	}{
		// Primitive literals (with parens and const assertions)
		{name: "string literal", code: `const x = "a";`, wantPrim: true, wantNonTR: true},
		{name: "numeric literal", code: `const x = 42;`, wantPrim: true, wantNonTR: true},
		{name: "bigint literal", code: `const x = 42n;`, wantPrim: true, wantNonTR: true},
		{name: "true literal", code: `const x = true;`, wantPrim: true, wantNonTR: true},
		{name: "false literal", code: `const x = false;`, wantPrim: true, wantNonTR: true},
		{name: "null literal", code: `const x = null;`, wantPrim: true, wantNonTR: true},
		{name: "no-sub template literal", code: "const x = `plain`;", wantPrim: true, wantNonTR: true},
		{name: "parenthesized literal", code: `const x = ((1));`, wantPrim: true, wantNonTR: true},
		{name: "const-asserted literal", code: `const x = ("a") as const;`, wantPrim: true, wantNonTR: true},
		{name: "angle-bracket const-asserted literal", code: `const x = <const>1;`, wantPrim: true, wantNonTR: true},

		// void / typeof / delete
		{name: "void literal", code: `const x = void 0;`, wantPrim: true, wantNonTR: true},
		{name: "void call with arrow", code: `const x = void run(() => 1);`, wantPrim: true, wantNonTR: true},
		{name: "typeof identifier", code: `const x = typeof a;`, wantPrim: true, wantNonTR: true},
		{name: "typeof member access", code: `const x = typeof a.b.c;`, wantPrim: true, wantNonTR: true},
		{name: "typeof call without fn", code: `const x = typeof getVal(a, b);`, wantPrim: true, wantNonTR: true},
		{name: "typeof with arrow rejected", code: `const x = typeof run(() => 1);`, wantPrim: false, wantNonTR: false},
		{name: "typeof with method rejected", code: `const x = typeof run({ m() { return 1; } });`, wantPrim: false, wantNonTR: false},
		{name: "typeof with class expr rejected", code: `const x = typeof (class {});`, wantPrim: false, wantNonTR: false},
		{name: "delete property", code: `const x = delete obj.a;`, wantPrim: true, wantNonTR: true},
		{name: "delete computed key", code: `const x = delete obj[k];`, wantPrim: true, wantNonTR: true},
		{name: "delete with arrow rejected", code: `const x = delete obj[keyOf(() => 1)];`, wantPrim: false, wantNonTR: false},

		// Prefix and postfix unary
		{name: "logical not", code: `const x = !a;`, wantPrim: true, wantNonTR: true},
		{name: "double not", code: `const x = !!a.b;`, wantPrim: true, wantNonTR: true},
		{name: "not void with arrow", code: `const x = !void run(() => 1);`, wantPrim: true, wantNonTR: true},
		{name: "unary plus", code: `const x = +a;`, wantPrim: true, wantNonTR: true},
		{name: "unary minus", code: `const x = -a;`, wantPrim: true, wantNonTR: true},
		{name: "bitwise not", code: `const x = ~a;`, wantPrim: true, wantNonTR: true},
		{name: "prefix increment", code: `const x = ++a;`, wantPrim: true, wantNonTR: true},
		{name: "prefix decrement", code: `const x = --a;`, wantPrim: true, wantNonTR: true},
		{name: "postfix increment", code: `const x = a++;`, wantPrim: true, wantNonTR: true},
		{name: "postfix decrement", code: `const x = a--;`, wantPrim: true, wantNonTR: true},
		{name: "unary not with arrow rejected", code: `const x = !items.some(item => item.ok);`, wantPrim: false, wantNonTR: false},
		{name: "non-null assertion rejected", code: `const x = a!;`, wantPrim: false, wantNonTR: false},

		// Comparison / relational / instanceof / in binary operators
		{name: "strict equal", code: `const x = a === b;`, wantPrim: true, wantNonTR: true},
		{name: "strict not equal", code: `const x = a !== b;`, wantPrim: true, wantNonTR: true},
		{name: "loose equal", code: `const x = a == b;`, wantPrim: true, wantNonTR: true},
		{name: "loose not equal", code: `const x = a != b;`, wantPrim: true, wantNonTR: true},
		{name: "less than", code: `const x = a < b;`, wantPrim: true, wantNonTR: true},
		{name: "less than or equal", code: `const x = a <= b;`, wantPrim: true, wantNonTR: true},
		{name: "greater than", code: `const x = a > b;`, wantPrim: true, wantNonTR: true},
		{name: "greater than or equal", code: `const x = a >= b;`, wantPrim: true, wantNonTR: true},
		{name: "instanceof", code: `const x = a instanceof Foo;`, wantPrim: true, wantNonTR: true},
		{name: "in operator", code: `const x = k in obj;`, wantPrim: true, wantNonTR: true},
		{name: "comparison with as const", code: `const x = (a === b) as const;`, wantPrim: true, wantNonTR: true},
		{name: "comparison with call without fn", code: `const x = Object.keys(obj).length === 0;`, wantPrim: true, wantNonTR: true},
		{name: "comparison with arrow in lhs rejected", code: `const x = items.find(i => i.ok) !== undefined;`, wantPrim: false, wantNonTR: false},
		{name: "comparison with function expr in rhs rejected", code: `const x = 1 === run(function () { return 1; });`, wantPrim: false, wantNonTR: false},

		// Unsafe / non-guaranteed binary operators
		{name: "addition rejected", code: `const x = a + b;`, wantPrim: false, wantNonTR: false},
		{name: "subtraction rejected", code: `const x = a - b;`, wantPrim: false, wantNonTR: false},
		{name: "multiplication rejected", code: `const x = a * b;`, wantPrim: false, wantNonTR: false},
		{name: "division rejected", code: `const x = a / b;`, wantPrim: false, wantNonTR: false},
		{name: "modulo rejected", code: `const x = a % b;`, wantPrim: false, wantNonTR: false},
		{name: "exponentiation rejected", code: `const x = a ** b;`, wantPrim: false, wantNonTR: false},
		{name: "bitwise and rejected", code: `const x = a & b;`, wantPrim: false, wantNonTR: false},
		{name: "bitwise or rejected", code: `const x = a | b;`, wantPrim: false, wantNonTR: false},
		{name: "bitwise xor rejected", code: `const x = a ^ b;`, wantPrim: false, wantNonTR: false},
		{name: "shift left rejected", code: `const x = a << b;`, wantPrim: false, wantNonTR: false},
		{name: "logical and rejected", code: `const x = a && b;`, wantPrim: false, wantNonTR: false},
		{name: "logical or rejected", code: `const x = a || b;`, wantPrim: false, wantNonTR: false},
		{name: "nullish coalescing rejected", code: `const x = a ?? b;`, wantPrim: false, wantNonTR: false},
		{name: "assignment rejected", code: `const x = (a = b);`, wantPrim: false, wantNonTR: false},
		{name: "comma operator rejected", code: `const x = (a, b);`, wantPrim: false, wantNonTR: false},
		{name: "as any rejected", code: `const x = (1 as any) as const;`, wantPrim: false, wantNonTR: false},

		// RegExp literals
		{name: "regexp literal", code: `const x = /foo/gi;`, wantPrim: false, wantNonTR: true, wantRegExp: true},
		{name: "parenthesized regexp", code: `const x = (/foo/g);`, wantPrim: false, wantNonTR: true, wantRegExp: true},
		{name: "const-asserted regexp", code: `const x = /foo/g as const;`, wantPrim: false, wantNonTR: true, wantRegExp: true},

		// Template expressions
		{name: "template expression", code: "const x = `a${b}c`;", wantPrim: false, wantNonTR: false, wantTemplate: true},
		{name: "parenthesized template expression", code: "const x = (`a${b}c`);", wantPrim: false, wantNonTR: false, wantTemplate: true},
		{name: "const-asserted template expression rejected", code: "const x = `a${b}c` as const;", wantPrim: false, wantNonTR: false, wantTemplate: false},
		{name: "tagged template expression rejected", code: "const x = tag`a${b}c`;", wantPrim: false, wantNonTR: false, wantTemplate: false},
		{name: "template expression with arrow rejected", code: "const x = `a${run(() => 1)}c`;", wantPrim: false, wantNonTR: false, wantTemplate: false},

		// `with` statement rejects everything
		{name: "with typeof", code: `with (obj) { const x = typeof a; }`, scriptKind: core.ScriptKindJS},
		{name: "with comparison", code: `with (obj) { const x = a === b; }`, scriptKind: core.ScriptKindJS},
		{name: "with regexp", code: `with (obj) { const x = /foo/; }`, scriptKind: core.ScriptKindJS},
		{name: "with template", code: "with (obj) { const x = `a${b}`; }", scriptKind: core.ScriptKindJS},

		// JSDoc casts reject everything
		{name: "jsdoc cast on comparison", code: `const x = /** @type {any} */ (a === b);`, scriptKind: core.ScriptKindJS},
		{name: "jsdoc cast on typeof", code: `const x = /** @type {any} */ (typeof a);`, scriptKind: core.ScriptKindJS},
		{name: "jsdoc cast on regexp", code: `const x = /** @type {any} */ (/foo/);`, scriptKind: core.ScriptKindJS},
		{name: "jsdoc cast on template", code: "const x = /** @type {any} */ (`a${b}`);", scriptKind: core.ScriptKindJS},
		{name: "jsdoc satisfies on comparison", code: "/** @satisfies {Missing} */\nconst x = a === b;", scriptKind: core.ScriptKindJS},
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
			if got := utils.IsGuaranteedSafeNonGenericExpression(init); got != tt.wantNonTR {
				t.Errorf("IsGuaranteedSafeNonGenericExpression() = %v, want %v", got, tt.wantNonTR)
			}
			if got := utils.IsGuaranteedSafeRegExpLiteral(init); got != tt.wantRegExp {
				t.Errorf("IsGuaranteedSafeRegExpLiteral() = %v, want %v", got, tt.wantRegExp)
			}
			if got := utils.IsGuaranteedSafePlainTemplate(init); got != tt.wantTemplate {
				t.Errorf("IsGuaranteedSafePlainTemplate() = %v, want %v", got, tt.wantTemplate)
			}
		})
	}

	t.Run("direct inner template inside tagged, const assertion, or element access is rejected", func(t *testing.T) {
		for _, code := range []string{
			"const x = tag`a${b}`;",
			"const x = (`a${b}`) as const;",
			"const x = obj[`a${b}`];",
			"const x = obj[(`a${b}`)];",
		} {
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/test.ts",
				PathKey:  "/test.ts",
			}, code, core.ScriptKindTS)
			tpl := findFirstNodeOfKind(t, sf, ast.KindTemplateExpression)
			if utils.IsGuaranteedSafePlainTemplate(tpl) {
				t.Errorf("IsGuaranteedSafePlainTemplate(%q) = true, want false", code)
			}
		}
	})

	t.Run("oversized subtree exceeds budget and falls back to false", func(t *testing.T) {
		parts := make([]string, 80)
		for i := range parts {
			parts[i] = fmt.Sprintf("a%d", i)
		}
		code := "const x = (" + strings.Join(parts, " + ") + ") === 0;"
		init := firstInitializerOf(t, code, core.ScriptKindTS)
		if utils.IsGuaranteedSafePrimitiveExpression(init) {
			t.Fatal("oversized comparison operand must fall back to false")
		}
	})
}

func TestSafeExpressionHelpersSoundnessAgainstTypeChecker(t *testing.T) {
	code := `
declare const anyVal: any;
declare const unkVal: unknown;
declare const nevVal: never;
declare const bigVal: bigint;
declare const symVal: symbol;
declare const errVal: MissingType;
declare const objVal: { a?: number; [k: string]: any };
declare let numOrAny: any;
type Digit = '0' | '1' | '2' | '3' | '4' | '5' | '6' | '7' | '8' | '9';
declare const d: Digit;

const prim_str = "hi";
const prim_num = 1;
const prim_big = 1n;
const prim_bool = true;
const prim_null = null;
const prim_no_sub = ` + "`plain`" + `;
const prim_void = void anyVal;
const prim_typeof_any = typeof anyVal;
const prim_typeof_err = typeof errVal;
const prim_delete_any = delete objVal.a;
const prim_not_any = !anyVal;
const prim_not_err = !errVal;
const prim_not_nev = !nevVal;
const prim_plus_any = +anyVal;
const prim_plus_err = +errVal;
const prim_plus_big = +bigVal;
const prim_minus_any = -anyVal;
const prim_minus_err = -errVal;
const prim_minus_big = -bigVal;
const prim_minus_unk = -unkVal;
const prim_tilde_any = ~anyVal;
const prim_tilde_big = ~bigVal;
const prim_pre_inc = ++numOrAny;
const prim_pre_dec = --numOrAny;
const prim_post_inc = numOrAny++;
const prim_post_dec = numOrAny--;
const prim_eq_strict = anyVal === errVal;
const prim_neq_strict = anyVal !== unkVal;
const prim_eq_loose = anyVal == symVal;
const prim_neq_loose = anyVal != bigVal;
const prim_lt = anyVal < errVal;
const prim_lte = anyVal <= bigVal;
const prim_gt = unkVal > anyVal;
const prim_gte = symVal >= anyVal;
const prim_instanceof = anyVal instanceof Error;
const prim_in = anyVal in objVal;

const re_plain = /abc/gi;
const re_const = (/abc/g) as const;

const tpl_plain = ` + "`${d}${d}${d}${d}${d}_${anyVal}`" + `;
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
						if !utils.IsGuaranteedSafeRegExpLiteral(init) || !utils.IsGuaranteedSafeNonGenericExpression(init) {
							t.Errorf("%s: expected RegExp literal to satisfy NonGeneric helpers", varName)
						}
					case strings.HasPrefix(varName, "tpl_"):
						if utils.IsGuaranteedSafePrimitiveExpression(init) || utils.IsGuaranteedSafeNonGenericExpression(init) {
							t.Errorf("%s: template expression must not satisfy general safe helpers", varName)
						}
						if !utils.IsGuaranteedSafePlainTemplate(init) {
							t.Errorf("%s: IsGuaranteedSafePlainTemplate = false, want true", varName)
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
						for _, part := range utils.UnionTypeParts(exprType) {
							if !utils.IsTypeFlagSet(part, checker.TypeFlagsPrimitive|checker.TypeFlagsNever) {
								t.Errorf("%s: checker yielded non-primitive constituent (%s)", varName, tc.TypeToString(part))
							}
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
