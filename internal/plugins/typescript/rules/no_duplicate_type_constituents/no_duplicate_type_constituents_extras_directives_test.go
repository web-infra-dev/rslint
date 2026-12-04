package no_duplicate_type_constituents

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/no_explicit_any"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/rules/no_undef"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func TestNoDuplicateTypeConstituentsTypeScriptDirectives(t *testing.T) {
	for _, directive := range []string{"@ts-expect-error", "@ts-ignore"} {
		for _, blank := range []string{"", "\n\n// intervening comment"} {
			for _, newline := range []string{"\n", "\r\n"} {
				for _, code := range []string{
					"export type T =\n  // {directive}\n  {x: Missing} | (|\n    // {directive}{blank}\n    {x: Missing});",
					"// {directive}{blank}\nexport type T = {x: Missing} | {x: Missing};",
				} {
					code = strings.ReplaceAll(code, "{directive}", directive)
					code = strings.ReplaceAll(code, "{blank}", blank)
					code = strings.ReplaceAll(code, "\n", newline)
					diagnostics := lintSafetyFixture(t, code, rule.EditDemandAll)
					if len(diagnostics) != 1 || diagnostics[0].Message.Id != "duplicate" {
						t.Fatalf("expected one duplicate diagnostic: %v", diagnostics)
					}
					if len(diagnostics[0].Fixes()) != 0 {
						t.Fatal("fix would detach the TypeScript directive from its target")
					}
					if _, _, changed := linter.ApplyRuleFixes(code, diagnostics); changed {
						t.Fatal("unsafe TypeScript directive fix applied")
					}
				}
			}
		}
	}
	// A suppression above an unrelated declaration does not disable later fixes.
	code := "// @ts-expect-error\ntype Error = Missing;\ntype T = string | string;"
	diagnostics := lintSafetyFixture(t, code, rule.EditDemandAll)
	if len(diagnostics) != 1 || len(diagnostics[0].Fixes()) == 0 {
		t.Fatalf("unrelated TypeScript directive prevented a safe fix: %v", diagnostics)
	}
	fixed, _, _ := linter.ApplyRuleFixes(code, diagnostics)
	lintSafetyFixture(t, fixed, rule.EditDemandNone)
}

func TestNoDuplicateTypeConstituentsNextLineTargets(t *testing.T) {
	for _, prefix := range []string{"eslint", "rslint"} {
		for _, newline := range []string{"\n", "\r\n", "\u2028", "\u2029"} {
			code := "export type T = {x: any} | (| /* " + prefix + "-disable-next-line @typescript-eslint/no-explicit-any */ {\n  x: any\n});\nexport type Outside = any;"
			code = strings.ReplaceAll(code, "\n", newline)
			diagnostics := lintDirectiveFixtureRules(t, code, []*rule.Rule{&NoDuplicateTypeConstituentsRule, &no_explicit_any.NoExplicitAnyRule})
			duplicate, outside := 0, 0
			for _, diagnostic := range diagnostics {
				if diagnostic.RuleName == NoDuplicateTypeConstituentsRule.Name {
					duplicate++
					if len(diagnostic.Fixes()) != 0 {
						t.Fatal("multiline removal would move the next-line target")
					}
				} else if diagnostic.Message.Id == "unexpectedAny" {
					outside++
				}
			}
			if duplicate != 1 || outside != 2 {
				t.Fatalf("expected the first and outside any to remain reported: %v", diagnostics)
			}
			if _, _, changed := linter.ApplyRuleFixes(code, diagnostics); changed {
				t.Fatal("unsafe next-line fix applied")
			}
		}
	}
	// A retained directive after the member can widen to cover the earlier
	// constituent when the multiline body is collapsed.
	trailing := "type T = {x: any} | {\n x: any\n}; // eslint-disable-line @typescript-eslint/no-explicit-any"
	found := false
	for _, diagnostic := range lintDirectiveFixtureRules(t, trailing, []*rule.Rule{&NoDuplicateTypeConstituentsRule, &no_explicit_any.NoExplicitAnyRule}) {
		if diagnostic.RuleName == NoDuplicateTypeConstituentsRule.Name {
			found = true
			if len(diagnostic.Fixes()) != 0 {
				t.Fatal("fix widened a trailing line directive")
			}
		}
	}
	if !found {
		t.Fatal("trailing-directive fixture did not exercise the duplicate rule")
	}

	// Inline line directives in the deleted body must also be retained.
	code := "type T = {x: any} | {x: any /* eslint-disable-line @typescript-eslint/no-explicit-any */};\ntype Outside = any;"
	diagnostics := lintDirectiveFixtureRules(t, code, []*rule.Rule{&NoDuplicateTypeConstituentsRule, &no_explicit_any.NoExplicitAnyRule})
	for _, diagnostic := range diagnostics {
		if diagnostic.RuleName == NoDuplicateTypeConstituentsRule.Name && len(diagnostic.Fixes()) != 0 {
			t.Fatal("deleted body would remove a line directive")
		}
	}
}

func TestNoDuplicateTypeConstituentsGlobalWhitespace(t *testing.T) {
	for _, keyword := range []string{"global", "globals"} {
		for _, whitespace := range []string{" ", "\t", "\n", "\r\n", "\u00a0", "\u2028", "\u2029", "\ufeff"} {
			code := "export type T = {x: string} | { /* " + keyword + whitespace + "reviewProbeGlobal */ x: string };\nreviewProbeGlobal();"
			diagnostics := lintDirectiveFixtureRules(t, code, []*rule.Rule{&NoDuplicateTypeConstituentsRule, &no_undef.NoUndefRule})
			if len(diagnostics) != 1 || diagnostics[0].Message.Id != "duplicate" {
				t.Fatalf("global directive did not suppress no-undef: %v", diagnostics)
			}
			if len(diagnostics[0].Fixes()) != 0 {
				t.Fatal("global directive would be deleted by the fix")
			}
		}
	}
	for _, value := range []string{"globalSomething x", "globalsThing x", "exportedThing x", "ordinary global x"} {
		if fixDirectiveComment(ast.KindMultiLineCommentTrivia, value) {
			t.Fatalf("ordinary comment matched a directive: %q", value)
		}
	}
	for _, whitespace := range []string{"\t", "\n", "\u2028"} {
		if !fixDirectiveComment(ast.KindMultiLineCommentTrivia, "exported"+whitespace+"entry") {
			t.Fatal("exported directive whitespace was not recognized")
		}
	}
}

func TestNoDuplicateTypeConstituentsCommentFastPath(t *testing.T) {
	code := commentBenchmarkSource()
	source := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/file.ts", Path: "/file.ts"}, code, core.ScriptKindTS)
	last := source.Statements.Nodes[len(source.Statements.Nodes)-1].AsTypeAliasDeclaration().Type
	members := last.AsUnionTypeNode().Types.Nodes
	body := utils.TrimNodeTextRange(source, members[1])
	guard := fixDirectiveGuard{source: source, comments: func() []*ast.CommentRange {
		t.Fatal("a comment-free fix scanned comments from the whole file")
		return nil
	}}
	if !guard.safe(body, members[0].End(), []rule.RuleFix{rule.RuleFixRemoveRange(body)}) {
		t.Fatal("comment-free fix should remain available")
	}
	for _, directive := range []string{"@ts-expect-error", "@ts-ignore"} {
		t.Run(directive, func(t *testing.T) {
			code := "export const label = '" + directive + "';\nexport type T = string | string;\n// ordinary note\ntype Entry = number;"
			source := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/file.ts", Path: "/file.ts"}, code, core.ScriptKindTS)
			members := source.Statements.Nodes[1].AsTypeAliasDeclaration().Type.AsUnionTypeNode().Types.Nodes
			body := utils.TrimNodeTextRange(source, members[1])
			guard := fixDirectiveGuard{source: source, comments: func() []*ast.CommentRange {
				t.Fatal("a directive name in a string scanned comments from the whole file")
				return nil
			}}
			if !guard.safe(body, members[0].End(), []rule.RuleFix{rule.RuleFixRemoveRange(body)}) {
				t.Fatal("a directive name in a string prevented a safe fix")
			}
		})
	}
	// Markers in a string trigger inspection but are not themselves directives.
	code = "type T = {x: '/* global\\nmissing */'} | {x: '/* global\\nmissing */'};"
	source, members = parseSyntaxMembers(code)
	comments := rule.NewCommentStore(source)
	guard = fixDirectiveGuard{source: source, comments: comments.All}
	body = utils.TrimNodeTextRange(source, members[1])
	if !guard.safe(body, members[1].Pos(), []rule.RuleFix{rule.RuleFixRemoveRange(body)}) {
		t.Fatal("directive-like string prevented a safe fix")
	}
}

func commentBenchmarkSource() string {
	var source strings.Builder
	source.WriteString("// Generated declarations.\n")
	for i := range 4000 {
		fmt.Fprintf(&source, "type Entry%d = {id: number; label: string};\n", i)
	}
	source.WriteString("type Tail = string | string;")
	return source.String()
}

// Reuse the Program and plan: rebuilding them would obscure a per-pass scan.
func BenchmarkNoDuplicateTypeConstituentsCommentPass(b *testing.B) {
	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	program, source, err := helper.CreateTestProgram(commentBenchmarkSource(), "comment-benchmark.ts", "tsconfig.json")
	if err != nil {
		b.Fatal(err)
	}
	plan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{lintprogram.NewFromCompiler(program)},
		TargetsByProgram: [][]string{{source.FileName()}}, SingleThreaded: true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{Name: NoDuplicateTypeConstituentsRule.Name, Environment: &rule.RuleEnvironment{}, Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners { return NoDuplicateTypeConstituentsRule.Run(ctx, nil) }}}
		},
	})
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		count := 0
		_, err := linter.RunLinter(linter.RunLinterOptions{SingleThreaded: true, LintPlan: plan,
			Consumer: rule.DiagnosticConsumer{Demand: rule.EditDemandAll, Report: func(d rule.RuleDiagnostic) {
				count++
				if len(d.Fixes()) == 0 {
					b.Fatal("benchmark duplicate has no fix")
				}
			}}})
		if err != nil {
			b.Fatal(err)
		}
		if count != 1 {
			b.Fatalf("expected one diagnostic, got %d", count)
		}
	}
}

// Unicode suppression semantics are pinned to TypeScript 6.0.3. The native
// checker currently treats some of these blank lines differently, so this
// test uses the production lint dispatcher; the native API differential also
// checks the unchanged source with the pinned TypeScript compiler.
func TestNoDuplicateTypeConstituentsUnicodeDirectiveTargets(t *testing.T) {
	var cases []rule_tester.InvalidTestCase
	for _, whitespace := range []string{"\u00a0", "\ufeff", "\u2003", "\t", "\v", "\f"} {
		for _, intervening := range []string{whitespace, whitespace + "// comment", whitespace + "\n" + whitespace + "// comment"} {
			for _, newline := range []string{"\n", "\r\n"} {
				code := "type AsString<T extends string> = string;\n// @ts-expect-error\n" + intervening + "\nexport type T = string | AsString<123>;"
				code = strings.ReplaceAll(code, "\n", newline)
				column := len("export type T = string | ") + 1
				line := strings.Count(code, "\n") + 1
				cases = append(cases, rule_tester.InvalidTestCase{
					Code:   code,
					Errors: []rule_tester.InvalidTestCaseError{{MessageId: "duplicate", Message: "Union type constituent is duplicated with string.", Line: line, Column: column, EndLine: line, EndColumn: column + len("AsString<123>")}},
				})
			}
		}
	}
	// TypeScript 6.0.3 accepts any ECMAScript whitespace before the @, but
	// tsgo omits these spellings from CommentDirectives.
	for _, directive := range []string{"//\u00a0@ts-expect-error", "/// \ufeff@ts-ignore", "/*\u00a0@ts-expect-error */", "/*\n\u2003* \u00a0@ts-ignore */"} {
		code := "type AsString<T extends string> = string;\n" + directive + "\nexport type T = string | AsString<123>;"
		line := strings.Count(code, "\n") + 1
		column := len("export type T = string | ") + 1
		cases = append(cases, rule_tester.InvalidTestCase{
			Code:   code,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "duplicate", Message: "Union type constituent is duplicated with string.", Line: line, Column: column, EndLine: line, EndColumn: column + len("AsString<123>")}},
		})
	}
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoDuplicateTypeConstituentsRule, nil, cases)
}

// TypeScript classifies skipped lines textually, so a //-prefixed line of
// template text still lies between a directive and the line it targets, and
// a diagnostic on that line is suppressed too. tsgo additionally accepts
// extra slashes, which TypeScript 6.0.3 does not; both must stay valid.
func TestNoDuplicateTypeConstituentsSkippedLineTargets(t *testing.T) {
	for _, code := range []string{
		"type AsString<T extends string> = string;\nexport type T = `path${/* @ts-expect-error */ string}\n// ${string | AsString<123>}`;",
		"type AsString<T extends string> = string;\nexport type T = `path${/* @ts-expect-error */ string}\n\n// first\n// ${string | AsString<123>}`;",
		"type AsString<T extends string> = string;\n//// @ts-expect-error\nexport type T = string | AsString<123>;",
	} {
		diagnostics := lintSafetyFixture(t, code, rule.EditDemandAll)
		if len(diagnostics) != 1 || diagnostics[0].Message.Id != "duplicate" {
			t.Fatalf("expected one duplicate diagnostic: %v", diagnostics)
		}
		if len(diagnostics[0].Fixes()) != 0 {
			t.Fatalf("fix edits a line the directive reaches:\n%s", code)
		}
	}
	// A //-prefixed line past the directive's target is not reached.
	code := "// @ts-expect-error\nconst bad: number = 'x';\nexport type T = `${string}\n// ${string | string}`;"
	diagnostics := lintSafetyFixture(t, code, rule.EditDemandAll)
	if len(diagnostics) != 1 || len(diagnostics[0].Fixes()) == 0 {
		t.Fatalf("unreached template line lost its quick fix: %v", diagnostics)
	}
	fixed, _, _ := linter.ApplyRuleFixes(code, diagnostics)
	lintSafetyFixture(t, fixed, rule.EditDemandNone)
}

// Directives after every edit, or separated from it by a code line, are
// never inspected: the search walks back from the edit.
func TestNoDuplicateTypeConstituentsDirectiveSearchIsLocal(t *testing.T) {
	var code strings.Builder
	code.WriteString("type Tail = string | string;\n")
	for i := range 4000 {
		fmt.Fprintf(&code, "// @ts-expect-error\nconst bad%d: number = 'x';\n", i)
	}
	code.WriteString("type Last = number | number;")
	source := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/file.ts", Path: "/file.ts"}, code.String(), core.ScriptKindTS)
	statements := source.Statements.Nodes
	for _, statement := range []*ast.Node{statements[0], statements[len(statements)-1]} {
		members := statement.AsTypeAliasDeclaration().Type.AsUnionTypeNode().Types.Nodes
		body := utils.TrimNodeTextRange(source, members[1])
		guard := fixDirectiveGuard{source: source, comments: func() []*ast.CommentRange {
			t.Fatal("an unrelated fix scanned comments from the whole file")
			return nil
		}}
		if !guard.safe(body, members[0].End(), []rule.RuleFix{rule.RuleFixRemoveRange(body)}) {
			t.Fatal("unrelated directives prevented a safe fix")
		}
	}
}

func TestNoDuplicateTypeConstituentsDirectiveSearchCache(t *testing.T) {
	for _, test := range []struct {
		name, code string
		covered    bool
	}{
		{"string", "const label = '// @ts-expect-error';\ntype T = string | string;", false},
		{"line directive", "//\u00a0@ts-expect-error\ntype T = string | string;", true},
		{"block directive", "/*\n *\u00a0@ts-ignore */\ntype T = string | string;", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/file.ts", Path: "/file.ts"}, test.code, core.ScriptKindTS)
			comments := rule.NewCommentStore(source)
			reads := 0
			guard := fixDirectiveGuard{source: source, lineStarts: scanner.GetECMALineStarts(source), comments: func() []*ast.CommentRange {
				reads++
				return comments.All()
			}}
			for range 100 {
				if got := guard.typeScriptCovers(len(guard.lineStarts) - 1); got != test.covered {
					t.Fatalf("directive coverage = %t, want %t", got, test.covered)
				}
			}
			if reads != 1 {
				t.Fatalf("repeated queries read comments %d times, want once", reads)
			}
		})
	}
	t.Run("long comment run", func(t *testing.T) {
		code := "const start = 42;\n" + strings.Repeat("// documentation\n", 2000) + "type T = string | string;"
		source := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/file.ts", Path: "/file.ts"}, code, core.ScriptKindTS)
		lineStarts := scanner.GetECMALineStarts(source)
		allocations := testing.AllocsPerRun(10, func() {
			guard := fixDirectiveGuard{source: source, lineStarts: lineStarts, comments: func() []*ast.CommentRange {
				t.Fatal("ordinary comments triggered a directive scan")
				return nil
			}}
			if guard.typeScriptCovers(len(lineStarts) - 1) {
				t.Fatal("ordinary comments covered the duplicate")
			}
		})
		if allocations != 0 {
			t.Fatalf("caching a comment run allocated %g times, want zero", allocations)
		}
	})
}

func TestNoDuplicateTypeConstituentsDirectiveSearchOrder(t *testing.T) {
	lines := []string{
		"// ordinary", "", "// @ts-expect-error", "", "// skipped",
		"const bad: number = 'x';", "", "// ordinary", "type T = string | string;",
		"/*", " *\u00a0@ts-ignore */", "", "// skipped", "type Next = string | string;",
		"//// @ts-expect-error", "//\ufeff@ts-ignore", "type Last = string | string;", "",
	}
	// A directive covers the blank/comment run and the first code line after
	// it, but neither its own line nor any line after that code line.
	covered := map[int]bool{3: true, 4: true, 5: true, 11: true, 12: true, 13: true, 15: true, 16: true}
	for _, newline := range []string{"\n", "\r\n", "\u2028", "\u2029"} {
		source := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/file.ts", Path: "/file.ts"}, strings.Join(lines, newline), core.ScriptKindTS)
		comments := rule.NewCommentStore(source)
		guard := fixDirectiveGuard{source: source, comments: comments.All, lineStarts: scanner.GetECMALineStarts(source)}
		if len(guard.lineStarts) != len(lines) {
			t.Fatalf("expected %d lines, got %d", len(lines), len(guard.lineStarts))
		}
		for first := range lines {
			for second := range lines {
				// Exercise repeated, increasing, decreasing and disjoint queries.
				for _, line := range []int{first, second, first, len(lines) - 1, 0, second} {
					if got := guard.typeScriptCovers(line); got != covered[line] {
						t.Fatalf("newline %q, queries %d/%d, line %d: coverage = %t, want %t", newline, first, second, line, got, covered[line])
					}
				}
			}
		}
	}
}

func TestNoDuplicateTypeConstituentsInlineDirectiveQuickFix(t *testing.T) {
	for _, directive := range []string{"@ts-expect-error", "@ts-ignore"} {
		for _, newline := range []string{"\n", "\r\n"} {
			code := "export type T = string | /* " + directive + " */ string;" + newline + "const bad: number = 'x';"
			diagnostics := lintSafetyFixture(t, code, rule.EditDemandAll)
			if len(diagnostics) != 1 || diagnostics[0].Message.Id != "duplicate" {
				t.Fatalf("expected a duplicate with a quick fix: %v", diagnostics)
			}
			fixed, _, changed := linter.ApplyRuleFixes(code, diagnostics)
			want := "export type T = string  /* " + directive + " */ ;" + newline + "const bad: number = 'x';"
			if !changed || fixed != want {
				t.Fatalf("safe inline fix = %q, want %q", fixed, want)
			}
			if after := lintSafetyFixture(t, fixed, rule.EditDemandAll); len(after) != 0 {
				t.Fatalf("inline fix did not converge: %v", after)
			}
		}
	}
	// Earlier and later directives cannot hide one that actually intersects
	// an edit. Protect the directive inside the body, with an unaffected target.
	code := "// @ts-expect-error\nconst first: number = 'x';\nexport type T = {x: string} | { /* @ts-ignore */ x: string };\nconst second: number = 'x';"
	diagnostics := lintSafetyFixture(t, code, rule.EditDemandAll)
	if len(diagnostics) != 1 || len(diagnostics[0].Fixes()) != 0 {
		t.Fatalf("deleting an internal directive should not have a fix: %v", diagnostics)
	}
}

func typeScriptBlankBenchmarkSource(blankLines, duplicateTypes int) string {
	var code strings.Builder
	code.WriteString("// @ts-expect-error\n")
	code.WriteString(strings.Repeat("\n", blankLines))
	code.WriteString("const bad: number = 'x';\n")
	for i := range duplicateTypes {
		fmt.Fprintf(&code, "type T%d = string | string;\n", i)
	}
	return code.String()
}

func BenchmarkNoDuplicateTypeConstituentsDirectiveTargets(b *testing.B) {
	for _, blankLines := range []int{0, 2000} {
		for _, duplicateTypes := range []int{1, 1000} {
			b.Run(fmt.Sprintf("blank_%d/types_%d", blankLines, duplicateTypes), func(b *testing.B) {
				benchmarkDirectivePass(b, typeScriptBlankBenchmarkSource(blankLines, duplicateTypes), duplicateTypes)
			})
		}
	}
	// The only edit precedes every directive.
	b.Run("directives_after_edit", func(b *testing.B) {
		var code strings.Builder
		code.WriteString("type Tail = string | string;\n")
		for i := range 4000 {
			fmt.Fprintf(&code, "// @ts-expect-error\nconst bad%d: number = 'x';\n", i)
		}
		benchmarkDirectivePass(b, code.String(), 1)
	})
	b.Run("directive_name_in_string", func(b *testing.B) {
		var code strings.Builder
		code.WriteString("export const label = '@ts-expect-error';\nexport type T = string | string;\n")
		for i := range 4000 {
			fmt.Fprintf(&code, "// ordinary note\ntype Entry%d = {id: number; label: string};\n", i)
		}
		benchmarkDirectivePass(b, code.String(), 1)
	})
	b.Run("documentation_run", func(b *testing.B) {
		code := "const start = 42;\n" + strings.Repeat("// documentation\n", 2000) + "type T = string | string;\n// @ts-expect-error\nconst bad: number = 'x';"
		benchmarkDirectivePass(b, code, 1)
	})
	b.Run("long_previous_line", func(b *testing.B) {
		var code strings.Builder
		code.WriteString("const label = '")
		code.WriteString(strings.Repeat("x", 64*1024))
		code.WriteString("';\n")
		for i := range 1000 {
			fmt.Fprintf(&code, "type T%d = string | string; ", i)
		}
		code.WriteString("\n// @ts-expect-error\nconst bad: number = 'x';")
		benchmarkDirectivePass(b, code.String(), 1000)
	})
}

// Reuse the Program and plan: rebuilding them would obscure per-pass work.
func benchmarkDirectivePass(b *testing.B, code string, duplicateTypes int) {
	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	program, source, err := helper.CreateTestProgram(code, "ts-directive-benchmark.ts", "tsconfig.json")
	if err != nil {
		b.Fatal(err)
	}
	plan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{lintprogram.NewFromCompiler(program)},
		TargetsByProgram: [][]string{{source.FileName()}}, SingleThreaded: true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{Name: NoDuplicateTypeConstituentsRule.Name, Environment: &rule.RuleEnvironment{}, Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners { return NoDuplicateTypeConstituentsRule.Run(ctx, nil) }}}
		},
	})
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		count := 0
		_, err := linter.RunLinter(linter.RunLinterOptions{SingleThreaded: true, LintPlan: plan,
			Consumer: rule.DiagnosticConsumer{Demand: rule.EditDemandAll, Report: func(d rule.RuleDiagnostic) {
				count++
				if len(d.Fixes()) == 0 {
					b.Fatal("unrelated directive prevented a quick fix")
				}
			}}})
		if err != nil {
			b.Fatal(err)
		}
		if count != duplicateTypes {
			b.Fatalf("expected %d duplicates, got %d", duplicateTypes, count)
		}
	}
}
