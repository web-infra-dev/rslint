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
		if utils.SkipSafeParensAndConstAssertions(nil) != nil ||
			utils.IsGuaranteedSafePrimitiveExpression(nil) ||
			utils.IsGuaranteedSafeNonGenericExpression(nil) ||
			utils.IsGuaranteedSafePlainTemplate(nil) {
			t.Fatal("nil node must return nil/false for all safe expression helpers")
		}

		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/test.ts",
			PathKey:  "/test.ts",
		}, `const x = 1;`, core.ScriptKindTS)
		if utils.SkipSafeParensAndConstAssertions(sf.AsNode()) != nil ||
			utils.IsGuaranteedSafePrimitiveExpression(sf.AsNode()) ||
			utils.IsGuaranteedSafeNonGenericExpression(sf.AsNode()) ||
			utils.IsGuaranteedSafePlainTemplate(sf.AsNode()) {
			t.Fatal("SourceFile root must return nil/false for all safe expression helpers")
		}

		factory := ast.NewNodeFactory(ast.NodeFactoryHooks{})
		detached := factory.NewNumericLiteral("1", ast.TokenFlagsNone)
		if utils.SkipSafeParensAndConstAssertions(detached) != nil ||
			utils.IsGuaranteedSafePrimitiveExpression(detached) ||
			utils.IsGuaranteedSafeNonGenericExpression(detached) ||
			utils.IsGuaranteedSafePlainTemplate(detached) {
			t.Fatal("detached node must return nil/false for all safe expression helpers")
		}
	})

	tests := []struct {
		name         string
		code         string
		scriptKind   core.ScriptKind
		wantPrim     bool
		wantNonGen   bool
		wantTemplate bool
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

		// void / typeof / delete
		{name: "void literal", code: `const x = void 0;`, wantPrim: true, wantNonGen: true},
		{name: "void call with arrow", code: `const x = void run(() => 1);`, wantPrim: true, wantNonGen: true},
		{name: "typeof literal", code: `const x = typeof 1;`, wantPrim: true, wantNonGen: true},
		{name: "typeof pure template", code: "const x = typeof `a${1}`;", wantPrim: true, wantNonGen: true},
		{name: "typeof identifier rejected", code: `const x = typeof a;`, wantPrim: false, wantNonGen: false},
		{name: "typeof member access rejected", code: `const x = typeof a.b.c;`, wantPrim: false, wantNonGen: false},
		{name: "typeof call rejected", code: `const x = typeof getVal();`, wantPrim: false, wantNonGen: false},
		{name: "typeof with arrow rejected", code: `const x = typeof run(() => 1);`, wantPrim: false, wantNonGen: false},
		{name: "delete literal", code: `const x = delete 1;`, wantPrim: true, wantNonGen: true},
		{name: "delete property rejected", code: `const x = delete obj.a;`, wantPrim: false, wantNonGen: false},
		{name: "delete computed key rejected", code: `const x = delete obj[k];`, wantPrim: false, wantNonGen: false},

		// Prefix unary (pure constant trees only)
		{name: "logical not literal", code: `const x = !0;`, wantPrim: true, wantNonGen: true},
		{name: "double not literal", code: `const x = !!false;`, wantPrim: true, wantNonGen: true},
		{name: "not void with arrow", code: `const x = !void run(() => 1);`, wantPrim: true, wantNonGen: true},
		{name: "unary plus literal", code: `const x = +1;`, wantPrim: true, wantNonGen: true},
		{name: "unary minus literal", code: `const x = -1;`, wantPrim: true, wantNonGen: true},
		{name: "unary minus bigint", code: `const x = -1n;`, wantPrim: true, wantNonGen: true},
		{name: "bitwise not literal", code: `const x = ~1;`, wantPrim: true, wantNonGen: true},
		{name: "not identifier rejected", code: `const x = !a;`, wantPrim: false, wantNonGen: false},
		{name: "unary plus identifier rejected", code: `const x = +a;`, wantPrim: false, wantNonGen: false},
		{name: "unary minus identifier rejected", code: `const x = -a;`, wantPrim: false, wantNonGen: false},
		{name: "bitwise not identifier rejected", code: `const x = ~a;`, wantPrim: false, wantNonGen: false},
		{name: "prefix increment rejected", code: `const x = ++a;`, wantPrim: false, wantNonGen: false},
		{name: "postfix increment rejected", code: `const x = a++;`, wantPrim: false, wantNonGen: false},
		{name: "non-null assertion rejected", code: `const x = a!;`, wantPrim: false, wantNonGen: false},

		// Comparison / relational / instanceof / in (pure constant trees only)
		{name: "strict equal literals", code: `const x = 1 === 2;`, wantPrim: true, wantNonGen: true},
		{name: "strict not equal literals", code: `const x = "a" !== "b";`, wantPrim: true, wantNonGen: true},
		{name: "loose equal literals", code: `const x = null == false;`, wantPrim: true, wantNonGen: true},
		{name: "loose not equal literals", code: `const x = 1 != 2;`, wantPrim: true, wantNonGen: true},
		{name: "less than literals", code: `const x = 1 < 2;`, wantPrim: true, wantNonGen: true},
		{name: "less than or equal literals", code: `const x = 1 <= 2;`, wantPrim: true, wantNonGen: true},
		{name: "greater than literals", code: `const x = 2 > 1;`, wantPrim: true, wantNonGen: true},
		{name: "greater than or equal literals", code: `const x = 2 >= 1;`, wantPrim: true, wantNonGen: true},
		{name: "nested pure comparison", code: `const x = (!0 === true) as const;`, wantPrim: true, wantNonGen: true},
		{name: "comparison with pure template", code: "const x = `a${1}` === 'a1';", wantPrim: true, wantNonGen: true},
		{name: "comparison with identifier rejected", code: `const x = a === 1;`, wantPrim: false, wantNonGen: false},
		{name: "comparison with member access rejected", code: `const x = a.length > 0;`, wantPrim: false, wantNonGen: false},
		{name: "comparison with call rejected", code: `const x = helper() === 1;`, wantPrim: false, wantNonGen: false},
		{name: "comparison with new rejected", code: `const x = new Foo() === null;`, wantPrim: false, wantNonGen: false},
		{name: "comparison with object literal rejected", code: `const x = ({} === {});`, wantPrim: false, wantNonGen: false},
		{name: "comparison with array literal rejected", code: `const x = ([] === []);`, wantPrim: false, wantNonGen: false},
		{name: "comparison with tagged template rejected", code: "const x = tag`a` === 'a';", wantPrim: false, wantNonGen: false},
		{name: "comparison with non-const assertion rejected", code: `const x = (1 as Foo) === 1;`, wantPrim: false, wantNonGen: false},
		{name: "instanceof with identifier rejected", code: `const x = a instanceof Foo;`, wantPrim: false, wantNonGen: false},
		{name: "in with identifier rejected", code: `const x = "k" in obj;`, wantPrim: false, wantNonGen: false},

		// Unsafe / non-guaranteed binary operators
		{name: "addition rejected", code: `const x = 1 + 2;`, wantPrim: false, wantNonGen: false},
		{name: "subtraction rejected", code: `const x = 1n - 1;`, wantPrim: false, wantNonGen: false},
		{name: "multiplication rejected", code: `const x = 2 * 3;`, wantPrim: false, wantNonGen: false},
		{name: "logical and rejected", code: `const x = true && false;`, wantPrim: false, wantNonGen: false},
		{name: "logical or rejected", code: `const x = true || false;`, wantPrim: false, wantNonGen: false},
		{name: "nullish coalescing rejected", code: `const x = null ?? 1;`, wantPrim: false, wantNonGen: false},
		{name: "assignment rejected", code: `const x = (a = 1);`, wantPrim: false, wantNonGen: false},
		{name: "comma operator rejected", code: `const x = (1, 2);`, wantPrim: false, wantNonGen: false},
		{name: "as any rejected", code: `const x = (1 as any) as const;`, wantPrim: false, wantNonGen: false},

		// RegExp literals
		{name: "regexp literal", code: `const x = /foo/gi;`, wantPrim: false, wantNonGen: true},
		{name: "parenthesized regexp", code: `const x = (/foo/g);`, wantPrim: false, wantNonGen: true},
		{name: "const-asserted regexp", code: `const x = /foo/g as const;`, wantPrim: false, wantNonGen: true},

		// Template expressions (pure constant substitutions only)
		{name: "pure constant template expression", code: "const x = `a${1}b${true}c`;", wantPrim: false, wantNonGen: false, wantTemplate: true},
		{name: "parenthesized pure constant template", code: "const x = (`a${-1}c`);", wantPrim: false, wantNonGen: false, wantTemplate: true},
		{name: "template with identifier rejected", code: "const x = `a${b}c`;", wantPrim: false, wantNonGen: false, wantTemplate: false},
		{name: "template with call rejected", code: "const x = `a${helper()}c`;", wantPrim: false, wantNonGen: false, wantTemplate: false},
		{name: "const-asserted template rejected", code: "const x = `a${1}c` as const;", wantPrim: false, wantNonGen: false, wantTemplate: false},
		{name: "tagged template rejected", code: "const x = tag`a${1}c`;", wantPrim: false, wantNonGen: false, wantTemplate: false},

		// `with` statement rejects everything
		{name: "with typeof", code: `with (obj) { const x = typeof 1; }`, scriptKind: core.ScriptKindJS},
		{name: "with comparison", code: `with (obj) { const x = 1 === 2; }`, scriptKind: core.ScriptKindJS},
		{name: "with regexp", code: `with (obj) { const x = /foo/; }`, scriptKind: core.ScriptKindJS},
		{name: "with template", code: "with (obj) { const x = `a${1}`; }", scriptKind: core.ScriptKindJS},

		// JSDoc casts reject everything (parsed as reparsed AsExpression/SatisfiesExpression)
		{name: "jsdoc cast on comparison", code: `const x = /** @type {any} */ (1 === 2);`, scriptKind: core.ScriptKindJS},
		{name: "jsdoc cast on typeof", code: `const x = /** @type {any} */ (typeof 1);`, scriptKind: core.ScriptKindJS},
		{name: "jsdoc cast on regexp", code: `const x = /** @type {any} */ (/foo/);`, scriptKind: core.ScriptKindJS},
		{name: "jsdoc cast on template", code: "const x = /** @type {any} */ (`a${1}`);", scriptKind: core.ScriptKindJS},
		{name: "jsdoc satisfies on comparison", code: "/** @satisfies {Missing} */\nconst x = 1 === 2;", scriptKind: core.ScriptKindJS},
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
			if got := utils.IsGuaranteedSafePlainTemplate(init); got != tt.wantTemplate {
				t.Errorf("IsGuaranteedSafePlainTemplate() = %v, want %v", got, tt.wantTemplate)
			}
		})
	}

	t.Run("direct inner template inside tagged, const containers, or element access is rejected", func(t *testing.T) {
		for _, code := range []string{
			"const x = tag`a${1}`;",
			"const x = (`a${1}`) as const;",
			"const x = [`a${1}`] as const;",
			"const x = [...`a${1}`] as const;",
			"const x = { a: `a${1}` } as const;",
			"const x = { a: [`a${1}`] } as const;",
			"const x = `${`a${1}`}` as const;",
			"const x = obj[`a${1}`];",
			"const x = obj[(`a${1}`)];",
		} {
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/test.ts",
				PathKey:  "/test.ts",
			}, code, core.ScriptKindTS)
			// Find the innermost TemplateExpression so nested-template const context is also tested.
			var tpl *ast.Node
			var visit func(*ast.Node) bool
			visit = func(n *ast.Node) bool {
				if n.Kind == ast.KindTemplateExpression {
					tpl = n
				}
				return n.ForEachChild(visit)
			}
			sf.AsNode().ForEachChild(visit)
			if tpl == nil {
				t.Fatalf("no TemplateExpression in %q", code)
			}
			if utils.IsGuaranteedSafePlainTemplate(tpl) {
				t.Errorf("IsGuaranteedSafePlainTemplate(%q) = true, want false", code)
			}
		}
	})

	t.Run("oversized pure constant subtree exceeds budget and falls back to false", func(t *testing.T) {
		expr := "true"
		for range 70 {
			expr = fmt.Sprintf("(!%s)", expr)
		}
		code := "const x = " + expr + ";"
		init := firstInitializerOf(t, code, core.ScriptKindTS)
		if utils.IsGuaranteedSafePrimitiveExpression(init) {
			t.Fatal("oversized pure constant tree must fall back to false")
		}
	})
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
const prim_void = void anyVal;
const prim_typeof_num = typeof 1;
const prim_typeof_tpl = typeof ` + "`a${1}`" + `;
const prim_delete_lit = delete 1;
const prim_not_num = !0;
const prim_not_void = !void anyVal;
const prim_plus_num = +1;
const prim_plus_str = +"1";
const prim_plus_big = +1n;
const prim_minus_num = -1;
const prim_minus_big = -1n;
const prim_tilde_num = ~1;
const prim_tilde_big = ~1n;
const prim_eq_strict = 1 === 2;
const prim_neq_strict = "a" !== "b";
const prim_eq_loose = null == false;
const prim_neq_loose = 1 != 2;
const prim_lt = 1 < 2;
const prim_lte = 1 <= 2;
const prim_gt = 2 > 1;
const prim_gte = 2 >= 1;
const prim_nested_cmp = (!0 === true) as const;
const prim_tpl_cmp = ` + "`a${1}`" + ` === "a1";

const re_plain = /abc/gi;
const re_const = (/abc/g) as const;

const tpl_plain = ` + "`a${1}b${true}c${-2}`" + `;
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
