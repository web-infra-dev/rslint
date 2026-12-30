package no_conditional_expect_test

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/rules/no_conditional_expect"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoConditionalExpectRule(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&no_conditional_expect.NoConditionalExpectRule,
		[]rule_tester.ValidTestCase{
			// A callback name that resolves to an uninitialized declaration must
			// not reach SkipParentheses in the pending-name walk.
			{Code: `it("case", cb);
let cb;`},
			{Code: `let cb;
it("case", cb);`},
			{Code: `
      it('foo', () => {
        expect(1).toBe(2);
      });
    `},
			{Code: `
      it('foo', () => {
        expect(!true).toBe(false);
      });
    `},
			{Code: `
      it('foo', () => {
        process.env.FAIL && setNum(1);

        expect(num).toBe(2);
      });
    `},
			{Code: `
      function getValue() {
        let num = 2;

        process.env.FAIL && setNum(1);

        return num;
      }

      it('foo', () => {
        expect(getValue()).toBe(2);
      });
    `},
			{Code: `
      it('foo', () => {
        process.env.FAIL || setNum(1);

        expect(num).toBe(2);
      });
    `},
			{Code: `
      function getValue() {
        let num = 2;

        process.env.FAIL || setNum(1);

        return num;
      }

      it('foo', () => {
        expect(getValue()).toBe(2);
      });
    `},
			{Code: `
      it('foo', () => {
        const num = process.env.FAIL ? 1 : 2;

        expect(num).toBe(2);
      });
    `},
			{Code: `
      function getValue() {
        return process.env.FAIL ? 1 : 2
      }

      it('foo', () => {
        expect(getValue()).toBe(2);
      });
    `},
			{Code: `
      it('foo', () => {
        let num;

        switch(process.env.FAIL) {
          case true:
            num = 1;
            break;
          case false:
            num = 2;
            break;
        }

        expect(num).toBe(2);
      });
    `},
			{Code: `
      function getValue() {
        switch(process.env.FAIL) {
          case true:
            return 1;
          case false:
            return 2;
        }
      }

      it('foo', () => {
        expect(getValue()).toBe(2);
      });
    `},
			{Code: `
      it('foo', () => {
        let num = 2;

        if(process.env.FAIL) {
          num = 1;
        }

        expect(num).toBe(2);
      });
    `},
			{Code: `
      function getValue() {
        if(process.env.FAIL) {
          return 1;
        }

        return 2;
      }

      it('foo', () => {
        expect(getValue()).toBe(2);
      });
    `},
			{Code: `
      it('foo', () => {
        try {
          // do something
        } catch {
          // ignore errors
        } finally {
          expect(something).toHaveBeenCalled();
        }
      });
    `},
			{Code: `
      it('foo', () => {
        try {
          // do something
        } catch {
          // ignore errors
        }

        expect(something).toHaveBeenCalled();
      });
    `},
			{Code: `
      function getValue() {
        try {
          // do something
        } catch {
          // ignore errors
        } finally {
          expect(something).toHaveBeenCalled();
        }
      }

      it('foo', getValue);
    `},
			{Code: `
      function getValue() {
        try {
          process.env.FAIL.toString();

          return 1;
        } catch {
          return 2;
        }
      }

      it('foo', () => {
        expect(getValue()).toBe(2);
      });
    `},
			{Code: `
      it('works', async () => {
        try {
          await Promise.resolve().then(() => {
            throw new Error('oh noes!');
          });
        } catch {
          // ignore errors
        } finally {
          expect(something).toHaveBeenCalled();
        }
      });
    `},
			{Code: `
      it('works', async () => {
        await doSomething().catch(error => error);

        expect(error).toBeInstanceOf(Error);
      });
    `},
			{Code: `
      it('works', async () => {
        try {
          await Promise.resolve().then(() => {
            throw new Error('oh noes!');
          });
        } catch {
          // ignore errors
        }

        expect(something).toHaveBeenCalled();
      });
    `},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `
        it('foo', () => {
          something && expect(something).toHaveBeenCalled();
          otherThing && expect(otherThing).toHaveBeenCalled();
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('foo', () => {
          a || b && expect(something).toHaveBeenCalled();
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('foo', () => {
          (a || b) && expect(something).toHaveBeenCalled();
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('foo', () => {
          a || (b && expect(something).toHaveBeenCalled());
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('foo', () => {
          a && b && expect(something).toHaveBeenCalled();
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('foo', () => {
          a && b || expect(something).toHaveBeenCalled();
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('foo', () => {
          (a && b) || expect(something).toHaveBeenCalled();
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        function getValue() {
          something && expect(something).toHaveBeenCalled();
        }

        it('foo', getValue);
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        const getValue = function() {
          something && expect(something).toHaveBeenCalled();
        }

        it('foo', getValue);
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        const getValue = () => {
          something || expect(something).toHaveBeenCalled();
        }

        it('foo', getValue);
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('foo', () => {
          something || expect(something).toHaveBeenCalled();
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: "\n        it.each``('foo', () => {\n          something || expect(something).toHaveBeenCalled();\n        })\n      ",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it.each()('foo', () => {
          something || expect(something).toHaveBeenCalled();
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        function getValue() {
          something || expect(something).toHaveBeenCalled();
        }

        it('foo', getValue);
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('foo', () => {
          something ? expect(something).toHaveBeenCalled() : noop();
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        function getValue() {
          something ? expect(something).toHaveBeenCalled() : noop();
        }

        it('foo', getValue);
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('foo', () => {
          something ? noop() : expect(something).toHaveBeenCalled();
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: "\n        it.each``('foo', () => {\n          something ? noop() : expect(something).toHaveBeenCalled();\n        })\n      ",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it.each()('foo', () => {
          something ? noop() : expect(something).toHaveBeenCalled();
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        function getValue() {
          something ? noop() : expect(something).toHaveBeenCalled();
        }

        it('foo', getValue);
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('foo', () => {
          switch(something) {
            case 'value':
              break;
            default:
              expect(something).toHaveBeenCalled();
          }
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('foo', () => {
          switch(something) {
            case 'value':
              expect(something).toHaveBeenCalled();
            default:
              break;
          }
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: "\n        it.each``('foo', () => {\n          switch(something) {\n            case 'value':\n              expect(something).toHaveBeenCalled();\n            default:\n              break;\n          }\n        })\n      ",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it.each()('foo', () => {
          switch(something) {
            case 'value':
              expect(something).toHaveBeenCalled();
            default:
              break;
          }
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        function getValue() {
          switch(something) {
            case 'value':
              break;
            default:
              expect(something).toHaveBeenCalled();
          }
        }

        it('foo', getValue);
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('foo', () => {
          if(doSomething) {
            expect(something).toHaveBeenCalled();
          }
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('foo', () => {
          if(!doSomething) {
            // do nothing
          } else {
            expect(something).toHaveBeenCalled();
          }
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: "\n        it.each``('foo', () => {\n          if(!doSomething) {\n            // do nothing\n          } else {\n            expect(something).toHaveBeenCalled();\n          }\n        })\n      ",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it.each()('foo', () => {
          if(!doSomething) {
            // do nothing
          } else {
            expect(something).toHaveBeenCalled();
          }
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        function getValue() {
          if(doSomething) {
            expect(something).toHaveBeenCalled();
          }
        }

        it('foo', getValue);
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        function getValue() {
          if(!doSomething) {
            // do nothing
          } else {
            expect(something).toHaveBeenCalled();
          }
        }

        it('foo', getValue);
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('foo', () => {
          try {

          } catch (err) {
            expect(err).toMatch('Error');
          }
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: "\n        it.each``('foo', () => {\n          try {\n\n          } catch (err) {\n            expect(err).toMatch('Error');\n          }\n        })\n      ",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it.each()('foo', () => {
          try {

          } catch (err) {
            expect(err).toMatch('Error');
          }
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: "\n        it.skip.each``('foo', () => {\n          try {\n\n          } catch (err) {\n            expect(err).toMatch('Error');\n          }\n        })\n      ",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it.skip.each()('foo', () => {
          try {

          } catch (err) {
            expect(err).toMatch('Error');
          }
        })
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        function getValue() {
          try {
            // do something
          } catch {
            expect(something).toHaveBeenCalled();
          }
        }

        it('foo', getValue);
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('works', async () => {
          await Promise.resolve()
            .then(() => { throw new Error('oh noes!'); })
            .catch(error => expect(error).toBeInstanceOf(Error));
        });
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				// The receiver of `.catch` need not resolve to a name: upstream
				// `isCatchCall` only inspects the immediate property.
				Code: `
        it('works', async () => {
          await promises[key].catch(error => expect(error).toBeInstanceOf(Error));
        });
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				// Nested catches: leaving the inner one must not clear the outer.
				// Upstream misses the second assertion; we track catch depth.
				Code: `
        it('works', async () => {
          await a().catch(() => {
            b().catch(() => { expect(1).toBe(1); });
            expect(2).toBe(2);
          });
        });
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
					{MessageId: "conditionalExpect"},
				},
			},
			{
				// Chained catches nest in the AST, so upstream's bool is cleared
				// by every inner exit and it reports only one of the three. Each
				// callback is its own conditional assertion, so we report all
				// three. Deliberate divergence: see the package doc comment on
				// internal/utils/test_framework/rules/no_conditional_expect.
				Code: `
        it('works', async () => {
          await Promise.resolve()
            .then(() => { throw new Error('oh noes!'); })
            .catch(error => expect(error).toBeInstanceOf(Error))
            .then(() => { throw new Error('oh noes!'); })
            .catch(error => expect(error).toBeInstanceOf(Error))
            .then(() => { throw new Error('oh noes!'); })
            .catch(error => expect(error).toBeInstanceOf(Error));
        });
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
					{MessageId: "conditionalExpect"},
					{MessageId: "conditionalExpect"},
				},
			},
			{
				// Same divergence as above.
				Code: `
        it('works', async () => {
          await Promise.resolve()
            .catch(error => expect(error).toBeInstanceOf(Error))
            .catch(error => expect(error).toBeInstanceOf(Error))
            .catch(error => expect(error).toBeInstanceOf(Error));
        });
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
					{MessageId: "conditionalExpect"},
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('works', async () => {
          await Promise.resolve()
            .catch(error => expect(error).toBeInstanceOf(Error))
            .then(() => { throw new Error('oh noes!'); })
            .then(() => { throw new Error('oh noes!'); })
            .then(() => { throw new Error('oh noes!'); });
        });
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('works', async () => {
          await somePromise
            .then(() => { throw new Error('oh noes!'); })
            .catch(error => expect(error).toBeInstanceOf(Error));
        });
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('works', async () => {
          await Promise.resolve()
            .catch(error => {
              expect(error).toBeInstanceOf(Error);
              expect(error.message).toBe('oh noes!');
            });
        });
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('works', async () => {
          await Promise.resolve()
            .catch(error => {
              if (error) {
                expect(error).toBeInstanceOf(Error);
              }
            });
        });
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        Promise.resolve()
          .catch(error => expect(error).toBeInstanceOf(Error));
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `expect(value).catch(() => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: `
        it('works', async () => {
          await somePromise.catch(error => expect(error).toBeInstanceOf(Error));
        });
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
			{
				Code: "test('tag', () => {\n  if (ok) expect`hello`.toHaveLength(1);\n});",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditionalExpect"},
				},
			},
		},
	)
}

func TestJestNoConditionalExpectChainedPromiseLinear(t *testing.T) {
	run := func(n int, conditional bool) (int, float64) {
		step := `.then(() => expect(1).toBe(1))`
		if conditional {
			step = `.then(() => { if (ok) expect(1).toBe(1); })`
		}
		code := `test("batch", () => Promise.resolve()` + strings.Repeat(step, n) + `);`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/jest-chain.ts",
			PathKey:  "/jest-chain.ts",
		}, code, core.ScriptKindTS)

		diagCount := 0
		allocs := testing.AllocsPerRun(2, func() {
			diagCount = 0
			ctx := rule.RuleContext{SourceFile: sf}.WithFileCache(rule.NewFileCache()).WithReporter(
				no_conditional_expect.NoConditionalExpectRule.Name,
				rule.SeverityError,
				func(rule.RuleDiagnostic) { diagCount++ },
			)
			listeners := no_conditional_expect.NoConditionalExpectRule.Run(ctx, nil)
			var visit func(*ast.Node) bool
			visit = func(node *ast.Node) bool {
				if fn := listeners[node.Kind]; fn != nil {
					fn(node)
				}
				return node.ForEachChild(visit)
			}
			sf.AsNode().ForEachChild(visit)
		})
		return diagCount, allocs
	}

	for _, conditional := range []bool{false, true} {
		d128, a128 := run(128, conditional)
		d256, a256 := run(256, conditional)
		want128, want256 := 0, 0
		if conditional {
			want128, want256 = 128, 256
		}
		if d128 != want128 || d256 != want256 {
			t.Fatalf("conditional=%t diagnostics = (%d, %d), want (%d, %d)", conditional, d128, d256, want128, want256)
		}
		if a256 > a128*3 {
			t.Fatalf("conditional=%t non-linear allocations: n=128 -> %.0f, n=256 -> %.0f", conditional, a128, a256)
		}
	}
}
