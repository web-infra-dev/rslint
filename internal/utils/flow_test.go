package utils_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"gotest.tools/v3/assert"
)

// parseFunctionNode parses code and finds the first function-like node in the AST.
func parseFunctionNode(t *testing.T, code string) *ast.Node {
	t.Helper()
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "file.ts")
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{filePath: code})
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	assert.NilError(t, err, "couldn't create program for code: "+code)
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))

	var funcNode *ast.Node
	var findFunc func(node *ast.Node) bool
	findFunc = func(node *ast.Node) bool {
		if node == nil {
			return false
		}
		switch node.Kind {
		case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction,
			ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
			funcNode = node
			return true
		}
		return node.ForEachChild(findFunc)
	}
	for _, stmt := range sourceFile.Statements.Nodes {
		if findFunc(stmt) {
			break
		}
	}
	if funcNode == nil {
		t.Fatalf("no function-like node found in code: %s", code)
	}
	return funcNode
}

func TestAnalyzeFunctionReturns(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		code               string
		endReachable       bool
		hasReturnWithValue bool
		hasEmptyReturn     bool
	}{
		// Basic cases
		{
			name:         "empty function",
			code:         `function foo() {}`,
			endReachable: true,
		},
		{
			name:               "single return with value",
			code:               `function foo() { return 1; }`,
			hasReturnWithValue: true,
		},
		{
			name:           "single empty return",
			code:           `function foo() { return; }`,
			hasEmptyReturn: true,
		},
		{
			name: "throw only",
			code: `function foo() { throw new Error(); }`,
		},

		// Control flow
		{
			name:               "if-else both return",
			code:               `function foo() { if (x) { return 1; } else { return 2; } }`,
			hasReturnWithValue: true,
		},
		{
			name:               "if without else (falls through)",
			code:               `function foo() { if (x) { return 1; } }`,
			endReachable:       true,
			hasReturnWithValue: true,
		},
		{
			name:               "if-else one returns, one throws",
			code:               `function foo() { if (x) { return 1; } else { throw new Error(); } }`,
			hasReturnWithValue: true,
		},
		{
			name: "if-else both throw",
			code: `function foo() { if (x) { throw new Error("a"); } else { throw new Error("b"); } }`,
		},

		// Switch
		{
			name:               "switch with default, all return",
			code:               `function foo() { switch(x) { case 1: return 1; default: return 2; } }`,
			hasReturnWithValue: true,
		},
		{
			name:               "switch without default (falls through)",
			code:               `function foo() { switch(x) { case 1: return 1; } }`,
			endReachable:       true,
			hasReturnWithValue: true,
		},

		// Try/catch
		{
			name:               "try-catch both return",
			code:               `function foo() { try { return 1; } catch(e) { return 2; } }`,
			hasReturnWithValue: true,
		},
		{
			name:               "try returns, catch falls through",
			code:               `function foo() { try { return 1; } catch(e) { } }`,
			endReachable:       true,
			hasReturnWithValue: true,
		},
		{
			name:               "try returns, catch throws",
			code:               `function foo() { try { return 1; } catch(e) { throw e; } }`,
			hasReturnWithValue: true,
		},
		{
			name:               "finally with empty return overrides try",
			code:               `function foo() { try { return 1; } finally { return; } }`,
			hasReturnWithValue: true,
			hasEmptyReturn:     true,
		},
		{
			name:               "finally with return value",
			code:               `function foo() { try { return 1; } finally { return 2; } }`,
			hasReturnWithValue: true,
		},

		// Mixed returns
		{
			name:               "mixed return and empty return",
			code:               `function foo() { if (x) { return 1; } else { return; } }`,
			hasReturnWithValue: true,
			hasEmptyReturn:     true,
		},

		// Getter
		{
			name:               "getter with return",
			code:               `var foo = { get bar() { return 1; } }`,
			hasReturnWithValue: true,
		},
		{
			name:         "empty getter",
			code:         `var foo = { get bar() {} }`,
			endReachable: true,
		},

		// Arrow function with block body
		{
			name:               "arrow with block return",
			code:               `var foo = () => { return 1; }`,
			hasReturnWithValue: true,
		},
		{
			name:         "arrow with empty block",
			code:         `var foo = () => {}`,
			endReachable: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			funcNode := parseFunctionNode(t, tt.code)
			result := utils.AnalyzeFunctionReturns(funcNode)

			if result.EndReachable != tt.endReachable {
				t.Errorf("EndReachable: got %v, want %v", result.EndReachable, tt.endReachable)
			}
			if result.HasReturnWithValue != tt.hasReturnWithValue {
				t.Errorf("HasReturnWithValue: got %v, want %v", result.HasReturnWithValue, tt.hasReturnWithValue)
			}
			if result.HasEmptyReturn != tt.hasEmptyReturn {
				t.Errorf("HasEmptyReturn: got %v, want %v", result.HasEmptyReturn, tt.hasEmptyReturn)
			}
		})
	}
}

func TestIsFunctionEndReachable(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		code     string
		expected bool
	}{
		{"empty function", `function foo() {}`, true},
		{"return only", `function foo() { return 1; }`, false},
		{"throw only", `function foo() { throw new Error(); }`, false},
		{"if without else", `function foo() { if (x) { return 1; } }`, true},
		{"if-else both return", `function foo() { if (x) { return 1; } else { return 2; } }`, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			funcNode := parseFunctionNode(t, tt.code)
			result := utils.IsFunctionEndReachable(funcNode)
			if result != tt.expected {
				t.Errorf("IsFunctionEndReachable: got %v, want %v", result, tt.expected)
			}
		})
	}

	// Test nil case separately
	t.Run("nil node", func(t *testing.T) {
		result := utils.IsFunctionEndReachable(nil)
		if result != true {
			t.Errorf("IsFunctionEndReachable(nil): got %v, want true", result)
		}
	})
}

func TestCanBlockThrow(t *testing.T) {
	t.Parallel()

	if utils.CanBlockThrow(nil) {
		t.Fatal("CanBlockThrow(nil) = true, want false")
	}

	tests := []struct {
		name string
		code string
		want bool
	}{
		{name: "empty block falls through", code: `function f() {}`, want: true},
		{name: "empty statement falls through", code: `function f() { ; }`, want: true},
		{name: "bare return", code: `function f() { return; }`, want: false},
		{name: "break", code: `function f() { while (c) { break; } }`, want: false},
		{name: "continue", code: `function f() { while (c) { continue; } }`, want: false},
		{name: "return with expression", code: `function f() { return foo(); }`, want: true},
		{name: "return with literal cannot throw", code: `function f() { return 1; }`, want: false},
		{name: "return with arrow function cannot throw", code: `function f() { return () => work(); }`, want: false},
		{name: "return with function expression cannot throw", code: `function f() { return function() { work(); }; }`, want: false},
		{name: "return with this cannot throw", code: `function f() { return this; }`, want: false},
		{name: "return with object method cannot throw", code: `function f() { return { m() { work(); } }; }`, want: false},
		{name: "return with object spread invoking getter can throw", code: `function f() { return { ...{ get value() { throw 1; } } }; }`, want: true},
		{name: "return with simple class expression cannot throw", code: `function f() { return class { m() { work(); } }; }`, want: false},
		{name: "return with class static literal field cannot throw", code: `function f() { return class { static x = 1; }; }`, want: false},
		{name: "return with class static block can throw", code: `function f() { return class { static { throw 1; } }; }`, want: true},
		{name: "return with class static throwing field can throw", code: `function f() { return class { static x = boom(); }; }`, want: true},
		{name: "return with class extending identifier can throw", code: `function f() { return class extends Base {}; }`, want: true},
		{name: "return with class computed key call can throw", code: `function f() { return class { [work()]() {} }; }`, want: true},
		{name: "return with class static computed prototype method can throw", code: `function f() { return class { static ['prototype']() {} }; }`, want: true},
		{name: "return with class static computed concat prototype method can throw", code: `function f() { return class { static ['proto' + 'type']() {} }; }`, want: true},
		{name: "return with class static prototype field can throw", code: `function f() { return class { static ['prototype'] = 1; }; }`, want: true},
		{name: "return with class static non-prototype computed method cannot throw", code: `function f() { return class { static ['other']() {} }; }`, want: false},
		{name: "return with class instance prototype method cannot throw", code: `function f() { return class { ['prototype']() {} }; }`, want: false},
		{name: "using declaration before literal return can throw", code: `function f() { using resource = {}; return 1; }`, want: true},
		{name: "await using declaration before literal return can throw", code: `async function f() { await using resource = {}; return 1; }`, want: true},
		{name: "return with bigint literal cannot throw", code: `function f() { return 1n; }`, want: false},
		{name: "return with bigint addition cannot throw", code: `function f() { return 1n + 2n; }`, want: false},
		{name: "return with bigint subtraction cannot throw", code: `function f() { return 1n - 2n; }`, want: false},
		{name: "return with bigint multiplication cannot throw", code: `function f() { return 2n * 3n; }`, want: false},
		{name: "return with bigint plus string cannot throw", code: `function f() { return 1n + "a"; }`, want: false},
		{name: "return with bigint division by nonzero literal cannot throw", code: `function f() { return 1n / 2n; }`, want: false},
		{name: "return with bigint division by negative nonzero literal cannot throw", code: `function f() { return 1n / -2n; }`, want: false},
		{name: "return with bigint exponentiation by nonnegative literal cannot throw", code: `function f() { return 2n ** 3n; }`, want: false},
		{name: "return with bigint exponentiation by zero cannot throw", code: `function f() { return 2n ** 0n; }`, want: false},
		{name: "return with unary minus bigint cannot throw", code: `function f() { return -1n; }`, want: false},
		{name: "return with bitwise not bigint cannot throw", code: `function f() { return ~1n; }`, want: false},
		{name: "return with bigint comparison cannot throw", code: `function f() { return 1n === 1n; }`, want: false},
		{name: "return with bigint division by zero can throw", code: `function f() { return 1n / 0n; }`, want: true},
		{name: "return with bigint division by hex zero can throw", code: `function f() { return 1n / 0x0n; }`, want: true},
		{name: "return with bigint division by computed zero can throw", code: `function f() { return 1n / (1n - 1n); }`, want: true},
		{name: "return with bigint remainder by zero can throw", code: `function f() { return 1n % 0n; }`, want: true},
		{name: "return with bigint negative exponentiation can throw", code: `function f() { return 2n ** -1n; }`, want: true},
		{name: "return with bigint negated conditional exponentiation can throw", code: `function f() { return 2n ** -(false ? 0n : 1n); }`, want: true},
		{name: "return with bigint negated logical-or exponentiation can throw", code: `function f() { return 2n ** -(0n || 1n); }`, want: true},
		{name: "return with bigint unsigned right shift can throw", code: `function f() { return 1n >>> 1n; }`, want: true},
		{name: "return with mixed bigint addition can throw", code: `function f() { return 1n + 1; }`, want: true},
		{name: "return with unary plus bigint can throw", code: `function f() { return +1n; }`, want: true},
		{name: "return with unary plus object can throw", code: `function f() { return +{ valueOf() { throw 1; } }; }`, want: true},
		{name: "return with await thenable can reject", code: `async function f() { return await { then(resolve: any, reject: any) { reject(1); } }; }`, want: true},
		{name: "return with await object can reject", code: `async function f() { return await {}; }`, want: true},
		{name: "return with await this can reject", code: `async function f() { return await this; }`, want: true},
		{name: "return with await primitive cannot reject", code: `async function f() { return await 1; }`, want: false},
		{name: "return with in null can throw", code: `function f() { return 'key' in null; }`, want: true},
		{name: "return with in primitive can throw", code: `function f() { return 'key' in 1; }`, want: true},
		{name: "return with object lhs in object can throw", code: `function f() { return ({ toString() { throw 1; } } as any) in {}; }`, want: true},
		{name: "return with string in object literal cannot throw", code: `function f() { return 'key' in {}; }`, want: false},
		{name: "return with instanceof primitive can throw", code: `function f() { return (0 as any) instanceof (1 as any); }`, want: true},
		{name: "return with instanceof object literal can throw", code: `function f() { return (0 as any) instanceof ({} as any); }`, want: true},
		{name: "return with template interpolating object can throw", code: "function f() { return `${{ toString() { throw 1; } }}`; }", want: true},
		{name: "return with typeof identifier can throw", code: `function f() { return typeof x; }`, want: true},
		{name: "return with typeof literal cannot throw", code: `function f() { return typeof 1; }`, want: false},
		{name: "return with yield can throw", code: `function* f() { return yield 1; }`, want: true},
		{name: "const literal then return literal cannot throw", code: `function f() { const x = 1; return 2; }`, want: false},
		{name: "function decl then return literal cannot throw", code: `function f() { function g() { work(); } return 1; }`, want: false},
		{name: "empty nested block followed by throwing stmt", code: `function f() { {} foo(); }`, want: true},
		{name: "empty-stmt nested block followed by throwing stmt", code: `function f() { { ; } foo(); }`, want: true},
		{name: "empty nested block followed by bare return", code: `function f() { {} return; }`, want: false},
		{name: "terminating nested block before throwing stmt", code: `function f() { { return; } foo(); }`, want: false},
		{name: "nested try with clean terminating finally", code: `function f() { try { a(); } finally { return; } }`, want: false},
		{name: "nested try with literal return in finally", code: `function f() { try { work(); } finally { return 1; } }`, want: false},
		{name: "nested try with call return in finally", code: `function f() { try { work(); } finally { return getValue(); } }`, want: true},
		{name: "nested try with throwing finally", code: `function f() { try { a(); } finally { throw e; } }`, want: true},
		{name: "nested try with expr before terminal in finally", code: `function f() { try { a(); } finally { foo(); return; } }`, want: true},
		{name: "nested try with throwing catch", code: `function f() { try { a(); } catch (e) { throw e; } }`, want: true},
		{name: "nested try with empty catch", code: `function f() { try { a(); } catch (e) {} }`, want: true},
		{name: "nested try with destructuring catch", code: `function f() { try { throw e; } catch ({ x }) { return; } }`, want: true},
		{name: "nested empty try with throwing catch reaches outer catch", code: `function f() { try {} catch (e) { throw e; } return; }`, want: true},
		{name: "nested empty try with clean returning catch followed by return", code: `function f() { try {} catch (e) { return; } return; }`, want: false},
		{name: "nested empty try with empty catch followed by return", code: `function f() { try {} catch (e) {} return; }`, want: false},
		{name: "nested empty try with destructuring catch reaches outer catch", code: `function f() { try {} catch ({ x }) { return; } return; }`, want: true},
		{name: "nested empty try with throwing catch overridden by literal finally return", code: `function f() { try {} catch (e) { throw e; } finally { return 1; } }`, want: false},
		{name: "nested try always throwing with clean terminating catch", code: `function f() { try { throw e; } catch (e) { return; } }`, want: false},
		{name: "nested try always throwing with clean catch before stmt", code: `function f() { try { throw e; } catch (e) { return; } foo(); }`, want: false},
		{name: "nested try clean return with unreachable throwing catch", code: `function f() { try { return; } catch (e) { throw e; } }`, want: false},
		{name: "nested try clean return with empty finally", code: `function f() { try { return; } finally {} }`, want: false},
		{name: "local process.exit does not make following throwing statement unreachable", code: `function f(process: any) { try { process.exit(1); } catch (e) { return; } foo(); }`, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/test.ts",
				PathKey:  "/test.ts",
			}, tt.code, core.ScriptKindTS)
			fn := sourceFile.Statements.Nodes[0]
			block := fn.Body()
			// For break/continue tests, inspect the loop body block directly.
			if len(block.Statements()) == 1 && block.Statements()[0].Kind == ast.KindWhileStatement {
				block = block.Statements()[0].AsWhileStatement().Statement
			}
			if got := utils.CanBlockThrow(block); got != tt.want {
				t.Errorf("CanBlockThrow(%s) = %v, want %v", tt.code, got, tt.want)
			}
		})
	}
	// Test derived vs base class constructor `this` binding reachability.
	t.Run("derived and base constructor this", func(t *testing.T) {
		t.Parallel()
		ctorTests := []struct {
			name string
			code string
			want bool
		}{
			{
				name: "derived constructor return this can throw",
				code: `class C extends Object { constructor() { try { return this; } catch (e) { log(e); super(); } } }`,
				want: true,
			},
			{
				name: "derived constructor arrow return this can throw",
				code: `class C extends Object { constructor() { const f = () => { try { return this; } catch (e) { log(e); } }; super(); } }`,
				want: true,
			},
			{
				name: "derived constructor object computed method name void this can throw",
				code: `class B extends A { constructor() { try { return { [void this]() {} }; } catch (e) { log(e); super(); } } }`,
				want: true,
			},
			{
				name: "derived constructor class computed method name void this can throw",
				code: `class B extends A { constructor() { try { return class C { [void this]() {} }; } catch (e) { log(e); super(); } } }`,
				want: true,
			},
			{
				name: "derived constructor class computed field name void this can throw",
				code: `class B extends A { constructor() { try { return class C { [void this] = 1; }; } catch (e) { log(e); super(); } } }`,
				want: true,
			},
			{
				name: "derived constructor class extends void this can throw",
				code: `class B extends A { constructor() { try { return class C extends (void this) {}; } catch (e) { log(e); super(); } } }`,
				want: true,
			},
			{
				name: "derived constructor nested class static field void this cannot throw",
				code: `class B extends A { constructor() { try { return class C { static x = void this; }; } catch (e) { log(e); super(); } } }`,
				want: false,
			},
			{
				name: "derived constructor nested class instance field void this cannot throw",
				code: `class B extends A { constructor() { try { return class C { x = void this; }; } catch (e) { log(e); super(); } } }`,
				want: false,
			},
			{
				name: "derived constructor nested class instance field arrow return this cannot throw",
				code: `class B extends A { constructor() { class C { x = () => { try { return this; } catch (e) { log(e); } }; } super(); } }`,
				want: false,
			},
			{
				name: "derived constructor nested normal function return this cannot throw",
				code: `class C extends Object { constructor() { const f = function() { try { return this; } catch (e) { log(e); } }; super(); } }`,
				want: false,
			},
			{
				name: "base constructor return this cannot throw",
				code: `class C { constructor() { try { return this; } catch (e) { log(e); } } }`,
				want: false,
			},
		}
		for _, tc := range ctorTests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
					FileName: "/ctor.ts",
					PathKey:  "/ctor.ts",
				}, tc.code, core.ScriptKindTS)
				var tryBlock *ast.Node
				var findTry func(*ast.Node)
				findTry = func(n *ast.Node) {
					if n == nil || tryBlock != nil {
						return
					}
					if n.Kind == ast.KindTryStatement {
						tryBlock = n.AsTryStatement().TryBlock
						return
					}
					n.ForEachChild(func(child *ast.Node) bool {
						findTry(child)
						return tryBlock != nil
					})
				}
				findTry(&sf.Node)
				if tryBlock == nil {
					t.Fatalf("missing try statement in %s", tc.code)
				}
				if got := utils.CanBlockThrow(tryBlock); got != tc.want {
					t.Errorf("CanBlockThrow(%s) = %v, want %v", tc.code, got, tc.want)
				}
			})
		}
	})
}

func TestStatementListCompletion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		code string
		want utils.Completion
	}{
		// Labeled blocks with unconditional / conditional break targeting the label.
		{
			name: "labeled block unconditional break falls through to return",
			code: `function f() { outer: { break outer; } return 1; }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "labeled block conditional break falls through without return",
			code: `function f() { outer: { if (x) break outer; return 1; } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "labeled block conditional break followed by return terminates",
			code: `function f() { outer: { if (x) break outer; return 1; } return 2; }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "labeled block if-else break vs return without trailing return",
			code: `function f() { outer: { if (x) { break outer; } else { return 1; } } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "labeled block if-else break vs return with trailing return",
			code: `function f() { outer: { if (x) { break outer; } else { return 1; } } return 2; }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "nested labels breaking outer skips middle return and hits outer return",
			code: `function f() { outer: { inner: { break outer; } return 1; } return 2; }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "nested labels conditional break to outer falls through",
			code: `function f() { outer: { inner: { if (x) break outer; return 1; } return 2; } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "nested labels mixed break outer and break top falls through",
			code: `function f() { top: { outer: { if (a) break outer; break top; } return 1; } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "nested labels mixed break outer and break top with trailing return",
			code: `function f() { top: { outer: { if (a) break outer; break top; } return 1; } return 2; }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "labeled block dead break after return still terminates",
			code: `function f() { outer: { return 1; break outer; } }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "inner labeled break does not abort outer labeled block",
			code: `function f() { outer: { inner: { break inner; } return 1; } }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "loop inside labeled block breaking outer falls through",
			code: `function f() { outer: { for (const x of xs) { if (x) break outer; } return 1; } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "labeled infinite loop with labeled continue still terminates",
			code: `function f() { outer: while (true) { continue outer; } }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "do-while false with labeled block continuing loop falls through",
			code: `function f() { do { outer: { if (a) break outer; continue; } return 1; } while (false); }`,
			want: utils.CompletionFallsThrough,
		},
		// Switch cases with break/continue inside try/catch/finally.
		{
			name: "switch case conditional break inside try falls through",
			code: `function f() { switch (x) { case 1: try { if (c) break; return 1; } catch (e) { return 2; } default: return 3; } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "switch case unconditional break inside try falls through",
			code: `function f() { switch (x) { case 1: try { break; } catch (e) { return 2; } default: return 3; } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "switch case conditional break inside catch falls through",
			code: `function f() { switch (x) { case 1: try { foo(); return 1; } catch (e) { if (c) break; return 2; } default: return 3; } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "switch case unconditional break inside finally overrides try return",
			code: `function f() { switch (x) { case 1: try { return 1; } finally { break; } default: return 3; } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "switch case conditional break inside finally falls through",
			code: `function f() { switch (x) { case 1: try { return 1; } finally { if (c) break; } default: return 3; } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "switch case finally return overrides try conditional break",
			code: `function f() { switch (x) { case 1: try { if (c) break; return 1; } finally { return 2; } default: return 3; } }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "switch case unreachable catch break does not break termination",
			code: `function f() { switch (x) { case 1: try { return 1; } catch (e) { break; } default: return 3; } }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "switch inside loop with conditional continue falls through",
			code: `function f() { while (cond) { switch (x) { case 1: if (c) continue; return 1; default: return 2; } } }`,
			want: utils.CompletionFallsThrough,
		},
		// Partial-stop branches keep exploring subsequent reachable statements.
		{
			name: "if-else break vs fallthrough followed by labeled break to outer",
			code: `function f() { outer: { switch (x) { case 1: if (a) { break; } else { foo(); } break outer; default: return 1; } return 2; } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "nested label partial break followed by break to top",
			code: `function f() { top: { mid: { inner: { if (a) break mid; } break top; } return 1; } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "try-finally with conditional break to outer label followed by return",
			code: `function f() { top: { try { foo(); } finally { if (c) break top; } return 1; } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "try-finally returning try with conditional break to outer label",
			code: `function f() { top: { try { return 1; } finally { if (c) break top; } } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "do-while false with conditional unlabeled continue falls through",
			code: `function f() { do { if (a) continue; return 1; } while (false); }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "do-while false with conditional labeled continue falls through",
			code: `function f() { lbl: do { if (a) continue lbl; return 1; } while (false); }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "do-while true with conditional labeled continue still terminates",
			code: `function f() { lbl: do { if (a) continue lbl; return 1; } while (true); }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "switch case if-else break vs fallthrough falls into returning next case",
			code: `function f() { switch (x) { case 1: if (a) { break; } else { foo(); } case 2: return 1; default: return 2; } }`,
			want: utils.CompletionFallsThrough,
		},
		// Unreachable catch in switch arm when returning a newly created function/arrow.
		{
			name: "switch case try returning arrow has unreachable catch break",
			code: `function f() { switch (x) { case 0: try { return () => work(); } catch { break; } default: return () => 2; } }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "switch case try returning function expression has unreachable catch break",
			code: `function f() { switch (x) { case 0: try { return function() { work(); }; } catch { break; } default: return () => 2; } }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "switch case try returning call has reachable catch break",
			code: `function f() { switch (x) { case 0: try { return work(); } catch { break; } default: return () => 2; } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "switch case empty try has reachable catch break",
			code: `function f() { switch (x) { case 0: try {} catch { break; } return 1; default: return 2; } }`,
			want: utils.CompletionFallsThrough,
		},
		// process.exit() / process.abort() exemption kept separate from jump reachability.
		{
			name: "local process.exit followed by break exits infinite loop",
			code: `function f(process: any) { for (;;) { if (process.done) { process.exit(); break; } process.step(); } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "local process.abort followed by break exits infinite loop",
			code: `function f(process: any) { for (;;) { if (process.done) { process.abort(); break; } process.step(); } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "straight-line process.exit terminates",
			code: `function f() { process.exit(); }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "straight-line process.exit followed by statement still terminates",
			code: `function f() { process.exit(); foo(); }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "block-wrapped process.exit terminates",
			code: `function f() { { process.exit(); } }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "labeled block without break preserves process.exit",
			code: `function f() { lbl: { process.exit(); } }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "labeled block with process.exit then break falls through",
			code: `function f() { lbl: { process.exit(); break lbl; } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "if branch process.exit merges into non-exempted post-if segment",
			code: `function f() { if (a) { process.exit(); } else { return 1; } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "if branch process.exit followed by throw terminates",
			code: `function f() { if (a) { process.exit(); } throw new Error(); }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "if branch return followed by process.exit terminates",
			code: `function f() { if (a) { return 1; } process.exit(); }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "process.exit followed by non-returning if falls through",
			code: `function f() { process.exit(); if (a) { foo(); } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "switch default-only process.exit terminates",
			code: `function f() { switch (x) { default: process.exit(); } }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "switch case with process.exit then break falls through",
			code: `function f() { switch (x) { case 1: process.exit(); break; default: return 1; } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "do-while false with process.exit falls through",
			code: `function f() { do { process.exit(); } while (false); }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "while-true with process.exit and no break terminates",
			code: `function f() { while (true) { process.exit(); } }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "try return with finally process.exit terminates",
			code: `function f() { try { return 1; } finally { process.exit(); } }`,
			want: utils.CompletionTerminates,
		},
		{
			name: "try fallthrough with finally process.exit falls through",
			code: `function f() { try { foo(); } finally { process.exit(); } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "try returning bigint negated conditional exponent reaches catch",
			code: `function f() { try { return 2n ** -(false ? 0n : 1n); } catch (e) { handle(e); } }`,
			want: utils.CompletionFallsThrough,
		},
		{
			name: "try returning bigint negated logical-or exponent reaches catch",
			code: `function f() { try { return 2n ** -(0n || 1n); } catch (e) { handle(e); } }`,
			want: utils.CompletionFallsThrough,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/test.ts",
				PathKey:  "/test.ts",
			}, tt.code, core.ScriptKindTS)
			fn := sourceFile.Statements.Nodes[0]
			if got := utils.StatementListCompletion(fn.Body().Statements()); got != tt.want {
				t.Errorf("StatementListCompletion(%s) = %v, want %v", tt.code, got, tt.want)
			}
		})
	}

	// Lock in linear-time O(AST size) completion analysis on deeply nested
	// labeled blocks (an exponential traversal over 40 nested labels would hang).
	t.Run("depth-40 nested labeled blocks stays linear", func(t *testing.T) {
		t.Parallel()
		var sb strings.Builder
		sb.WriteString("function f() { ")
		for i := range 40 {
			fmt.Fprintf(&sb, "l%d: { ", i)
		}
		sb.WriteString("foo(); ")
		for range 40 {
			sb.WriteString("} ")
		}
		sb.WriteString("}")
		sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/deep.ts",
			PathKey:  "/deep.ts",
		}, sb.String(), core.ScriptKindTS)
		fn := sourceFile.Statements.Nodes[0]
		if got := utils.StatementListCompletion(fn.Body().Statements()); got != utils.CompletionFallsThrough {
			t.Errorf("StatementListCompletion(depth-40 labels) = %v, want CompletionFallsThrough", got)
		}
	})

	// Lock in linear-time O(AST size) completion + throw analysis on deeply
	// nested try/catch blocks (an exponential traversal over 25 layers would hang).
	t.Run("depth-25 nested try/catch stays linear", func(t *testing.T) {
		t.Parallel()
		body := "work();"
		for range 25 {
			body = "try { " + body + " } catch { return; } work();"
		}
		sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/deep-try.ts",
			PathKey:  "/deep-try.ts",
		}, "function f() { "+body+" }", core.ScriptKindTS)
		fn := sourceFile.Statements.Nodes[0]
		if got := utils.StatementListCompletion(fn.Body().Statements()); got != utils.CompletionFallsThrough {
			t.Errorf("StatementListCompletion(depth-25 try) = %v, want CompletionFallsThrough", got)
		}
		if !utils.CanBlockThrow(fn.Body()) {
			t.Errorf("CanBlockThrow(depth-25 try) = false, want true")
		}
	})
}
