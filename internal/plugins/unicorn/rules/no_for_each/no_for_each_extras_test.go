package no_for_each_test

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_for_each"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

func TestNoForEachExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&no_for_each.NoForEachRule,
		[]rule_tester.ValidTestCase{
			valid(`foo['forEach'](element => bar(element))`, "file.js"),
			valid("foo[`forEach`](element => bar(element))", "file.js"),
			valid(`foo.#forEach(element => bar(element))`, "file.ts"),
			valid(`R.forEach(values, callback)`, "file.js"),
		},
		[]rule_tester.InvalidTestCase{
			invalid(`foo?.bar.forEach(element => bar(element));`, "file.js", ""),
			invalid(`(foo || bar).forEach(element => log(element));`, "file.js", ""),
			invalid(`React.NotChildren.forEach(callback)`, "file.js", ""),
			invalid(`NotReact.Children.forEach(callback)`, "file.js", ""),
			invalid(`const array = []; array?.forEach(element => bar(element));`, "file.js", `const array = []; if (array) for (const element of array) bar(element);`),
			{
				Code:     `[foo()]?.forEach(element => bar(element));`,
				FileName: "file.js",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: errorMessageID,
					Line:      1,
					Column:    10,
					EndLine:   1,
					EndColumn: 17,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: suggestionMessageID,
						Output:    `if ([foo()]) for (const element of [foo()]) bar(element);`,
					}},
				}},
			},
			{
				Code:     `const arrays = [[1]]; arrays.forEach(array => array.forEach(value => use(value)));`,
				FileName: "file.js",
				Output:   []string{`const arrays = [[1]]; for (const array of arrays) array.forEach(value => use(value));`},
				Errors: []rule_tester.InvalidTestCaseError{
					forEachError(`const arrays = [[1]]; arrays.forEach(array => array.forEach(value => use(value)));`, 0),
					forEachError(`const arrays = [[1]]; arrays.forEach(array => array.forEach(value => use(value)));`, 1),
				},
			},
			invalid(`const array = [1]; array.forEach(element => { element++; });`, "file.js", `const array = [1]; for (let element of array) { element++; }`),
			invalid(`const array = [1]; array.forEach(({value}) => use(value));`, "file.js", `const array = [1]; for (const {value} of array) use(value);`),
			invalid(`const array = [1]; array.forEach((element, {index}) => use(element, index));`, "file.js", ""),
			invalid(`const array = [1]; array.forEach(function (element) { use(element); });`, "file.js", `const array = [1]; for (const element of array) { use(element); }`),
			invalid(`const array = [1]; array.forEach(function (element) { use(this, element); });`, "file.js", ""),
			invalid(`const array = [1]; array.forEach(function (element) { use(arguments, element); });`, "file.js", ""),
			invalid(`const array = [1]; array.forEach(function (element) { const capture = () => this; use(capture, element); });`, "file.js", ""),
			invalid(`const array = [1]; array.forEach(function (element) { const capture = () => arguments; use(capture, element); });`, "file.js", ""),
			invalid(`const array = [1]; array.forEach(function (element) { function nested() { use(this, arguments); } use(nested, element); });`, "file.js", `const array = [1]; for (const element of array) { function nested() { use(this, arguments); } use(nested, element); }`),
			invalid(`const array = [1]; array.forEach(function named(element) { use(element); });`, "file.js", `const array = [1]; for (const element of array) { use(element); }`),
			invalid(`const array = [1]; array.forEach(function named(element) { use(named, element); });`, "file.js", ""),
			invalid(`const array = [1]; array.forEach(function named(element) { function nested(named) { use(named); } use(element); });`, "file.js", `const array = [1]; for (const element of array) { function nested(named) { use(named); } use(element); }`),
			invalid(`const array = [1]; array.forEach(element => { return; });`, "file.js", `const array = [1]; for (const element of array) { continue; }`),
			invalid(`const array = [1]; array.forEach(element => { const change = () => { element = 2; }; change(); });`, "file.js", `const array = [1]; for (let element of array) { const change = () => { element = 2; }; change(); }`),
			invalid(`const array = [1]; array.forEach(element => { function change(element) { element = 2; } change(element); });`, "file.js", `const array = [1]; for (const element of array) { function change(element) { element = 2; } change(element); }`),
			invalid(`if(0);else[0].forEach(x=>{})`, "file.js", `if(0);else for (const x of [0]) {}`),
			invalid(`do[0].forEach(x=>{});while(0)`, "file.js", `do for (const x of [0]) {} while(0)`),
			invalid(`if(0);else/* keep */[0].forEach(x=>{})`, "file.js", `if(0);else/* keep */for (const x of [0]) {}`),
			invalid(`[0].forEach(x => classifier(x));`, "file.js", `for (const x of [0]) classifier(x);`),
			invalid(`[0].forEach(x => functional(x));`, "file.js", `for (const x of [0]) functional(x);`),
			invalid(`[0].forEach(x => asyncFunction(x));`, "file.js", `for (const x of [0]) asyncFunction(x);`),
			{
				Code:            `[0].forEach(function(x){var x;use(x)})`,
				FileName:        "file.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors:          []rule_tester.InvalidTestCaseError{forEachError(`[0].forEach(function(x){var x;use(x)})`, 0)},
			},
			{
				Code:            `[0].forEach(function({x}){if (condition) { var x; } use(x)})`,
				FileName:        "file.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors:          []rule_tester.InvalidTestCaseError{forEachError(`[0].forEach(function({x}){if (condition) { var x; } use(x)})`, 0)},
			},
			invalid(`[0].forEach(function(x){var y;use(x,y)})`, "file.js", ""),
			invalid(`let y = 1; [0].forEach(function(x){var y;use(x,y)})`, "file.js", ""),
			invalid(`const y = 1; [undefined].forEach(function(x = y, i){var y;use(x,i)})`, "file.js", ""),
			invalid(`[0].forEach(x => { if (condition) { var y = 1; } use(x, y); })`, "file.js", ""),
			invalid(`[0].forEach(function(x){for (var y of values) use(y);use(x)})`, "file.js", ""),
			invalid(`[0].forEach(function(x){var {y} = value;use(x,y)})`, "file.js", ""),
			invalid(`[0].forEach(function(x){function nested(){var y;use(y)}nested();use(x)})`, "file.js", `for (const x of [0]) {function nested(){var y;use(y)}nested();use(x)}`),
			invalid(`[0].forEach(function(x){const nested = () => {var y;use(y)};nested();use(x)})`, "file.js", `for (const x of [0]) {const nested = () => {var y;use(y)};nested();use(x)}`),
			invalid(`[0].forEach(x => { { let x = 1; use(x); } use(x); })`, "file.js", `for (const x of [0]) { { let x = 1; use(x); } use(x); }`),
			invalid(`[0].forEach(function(x){const obj = {[arguments[0]](){}}; use(obj);});`, "file.js", ""),
			invalid(`[0].forEach(function(x){const obj = {[this](){}}; use(obj);});`, "file.js", ""),
			invalid(`[0].forEach(function(x){const obj = {get [arguments[0]](){return 1}}; use(obj);});`, "file.js", ""),
			invalid(`[0].forEach(function(x){const obj = {set [this](value){}}; use(obj);});`, "file.js", ""),
			invalid(`[0].forEach(function(x){class C { [arguments[0]]() {} } use(C);});`, "file.js", ""),
			invalid(`[0].forEach(function(x){const obj = {[x](){use(this, arguments)}}; use(obj);});`, "file.js", `for (const x of [0]) {const obj = {[x](){use(this, arguments)}}; use(obj);}`),
			invalid(`[0].forEach(x => {} /* keep */);`, "file.js", `for (const x of [0]) {} /* keep */`),
			invalid(`[0].forEach(x => use(x) /* keep */);`, "file.js", `for (const x of [0]) use(x) /* keep */;`),
			invalid(`const f = () => [0].forEach(x => {} /* keep */);`, "file.js", `const f = () => { for (const x of [0]) {} /* keep */ };`),
			invalid("const f = () => [0].forEach(x => {} // keep\n);", "file.js", "const f = () => { for (const x of [0]) {} // keep\n };"),
			invalid(`(([0].forEach((x => {}) /* keep */)));`, "file.js", `for (const x of [0]) {} /* keep */`),
			invalid(`[0].forEach(x => { return /* keep */; });`, "file.js", `for (const x of [0]) { continue /* keep */; }`),
			invalid(`[0].forEach(x => { return x /* keep */; });`, "file.js", `for (const x of [0]) {  x /* keep */; continue; }`),
			invalid(`[0].forEach(x => { if (x) return x /* keep */; });`, "file.js", `for (const x of [0]) { if (x)  { x /* keep */; continue; } }`),
			invalid("[0].forEach(x => { return // keep\n; });", "file.js", "for (const x of [0]) { continue // keep\n; }"),
			invalid("[0].forEach(x => { return x // keep\n; });", "file.js", "for (const x of [0]) {  x // keep\n; continue; }"),
			invalid("[0].forEach(x => {} // keep\n);", "file.js", "for (const x of [0]) {} // keep\n"),
			invalid(`[0].forEach(x => { /* keep */ use(x); });`, "file.js", `for (const x of [0]) { /* keep */ use(x); }`),
			invalid(`[0].forEach((x = 1, i) => use(x, i));`, "file.js", `for (const [i, x = 1] of [0].entries()) use(x, i);`),
			invalid(`[0].forEach((x = 1, i) => { x++; use(i); });`, "file.js", `for (let [i, x = 1] of [0].entries()) { x++; use(i); }`),
			invalid(`[0].forEach(({x} = {}, i) => use(x, i));`, "file.js", `for (const [i, {x} = {}] of [0].entries()) use(x, i);`),
			invalid(`[0].forEach((x = 1) => use(x));`, "file.js", ""),
			invalid(`[0].forEach((x, i = 1) => use(x, i));`, "file.js", ""),
			invalid(`[undefined].forEach((x = i, i) => use(x, i));`, "file.js", ""),
			invalid(`[undefined].forEach((x = () => i, i) => use(x, i));`, "file.js", ""),
			invalid(`[undefined].forEach(({x = i}, i) => use(x, i));`, "file.js", ""),
			invalid(`[undefined].forEach(function(x = arguments[1], i){use(x,i)});`, "file.js", ""),
			invalid(`[undefined].forEach(function(x = this, i){use(x,i)});`, "file.js", ""),
			invalid(`[undefined].forEach(function(x = new.target, i){use(x,i)});`, "file.js", ""),
			invalid(`[undefined].forEach(function(x = () => arguments, i){use(x,i)});`, "file.js", ""),
			invalid(`[undefined].forEach(function(x = function(){return arguments}, i){use(x,i)});`, "file.js", `for (const [i, x = function(){return arguments}] of [undefined].entries()) {use(x,i)}`),
			invalid(`[undefined].forEach((x = ((i) => i)(1), i) => use(x,i));`, "file.js", `for (const [i, x = ((i) => i)(1)] of [undefined].entries()) use(x,i);`),
		},
	)
}

func TestNoForEachEditDemand(t *testing.T) {
	tests := []struct {
		name           string
		code           string
		wantFix        bool
		wantSuggestion bool
	}{
		{name: "autofix", code: `const array = []; array.forEach(value => use(value));`, wantFix: true},
		{name: "suggestion", code: `[getValue()]?.forEach(value => use(value));`, wantSuggestion: true},
		{name: "diagnostic only", code: `value.forEach(callback);`},
	}

	for index, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			program, sourceFile := createNoForEachProgram(t, string(rune('a'+index))+".js", test.code)
			diagnostics := map[rule.EditDemand]rule.RuleDiagnostic{}
			for _, demand := range []rule.EditDemand{
				rule.EditDemandNone,
				rule.EditDemandAutofix,
				rule.EditDemandSuggestion,
				rule.EditDemandAll,
			} {
				got := lintNoForEachWithDemand(program, sourceFile, demand)
				if len(got) != 1 {
					t.Fatalf("demand %d: diagnostics = %d, want 1", demand, len(got))
				}
				diagnostics[demand] = got[0]
			}

			base := diagnostics[rule.EditDemandNone]
			if base.FixesPtr != nil || base.Suggestions != nil {
				t.Fatal("EditDemandNone materialized edits")
			}
			for demand, diagnostic := range diagnostics {
				if diagnostic.Range != base.Range ||
					diagnostic.Message.Id != base.Message.Id ||
					diagnostic.Message.Description != base.Message.Description {
					t.Errorf("demand %d changed diagnostic identity", demand)
				}
			}

			if diagnostics[rule.EditDemandSuggestion].FixesPtr != nil {
				t.Error("suggestion-only demand materialized an autofix")
			}
			autofixOnly := diagnostics[rule.EditDemandAutofix].FixesPtr
			allFixes := diagnostics[rule.EditDemandAll].FixesPtr
			if test.wantFix {
				if autofixOnly == nil || allFixes == nil || !reflect.DeepEqual(*autofixOnly, *allFixes) {
					t.Fatal("autofix artifacts differ between autofix-only and all demand")
				}
			} else if autofixOnly != nil {
				t.Errorf("unexpected autofix: %#v", *autofixOnly)
			}

			if diagnostics[rule.EditDemandAutofix].Suggestions != nil {
				t.Error("autofix-only demand materialized a suggestion")
			}
			suggestionOnly := diagnostics[rule.EditDemandSuggestion].Suggestions
			allSuggestions := diagnostics[rule.EditDemandAll].Suggestions
			if test.wantSuggestion {
				if suggestionOnly == nil || allSuggestions == nil || !reflect.DeepEqual(*suggestionOnly, *allSuggestions) {
					t.Fatal("suggestion artifacts differ between suggestion-only and all demand")
				}
			} else if suggestionOnly != nil {
				t.Errorf("unexpected suggestion: %#v", *suggestionOnly)
			}
		})
	}
}

func createNoForEachProgram(t testing.TB, fileName, code string) (*compiler.Program, *ast.SourceFile) {
	t.Helper()
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, fileName)
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
		filePath: code,
	})
	host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
	program, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
	if err != nil {
		t.Fatalf("failed to create program: %v", err)
	}
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	if sourceFile == nil {
		t.Fatalf("source file %q not found", fileName)
	}
	return program, sourceFile
}

func TestNoForEachSharesScopeGraphAcrossMultipleAutofixes(t *testing.T) {
	t.Parallel()

	code := "[1].forEach(x => use(x));\n[2].forEach(y => use(y));\n[3].forEach(z => use(z));\n"
	program, sourceFile := createNoForEachProgram(t, "multi.js", code)

	var capturedCtx rule.RuleContext
	var diagnostics []rule.RuleDiagnostic
	engine.LintSingleFile(engine.LintSingleFileOptions{
		Program:     lintprogram.NewFromCompiler(program),
		File:        sourceFile.FileName().AsString(),
		HasTypeInfo: true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     no_for_each.NoForEachRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					capturedCtx = ctx
					return no_for_each.NoForEachRule.Run(ctx, nil)
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(diagnostic rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, diagnostic)
			},
		},
	})

	if len(diagnostics) != 3 {
		t.Fatalf("diagnostics = %d, want 3", len(diagnostics))
	}
	for i, d := range diagnostics {
		if d.FixesPtr == nil || len(*d.FixesPtr) == 0 {
			t.Fatalf("diagnostic %d missing autofix", i)
		}
	}
	// Three distinct callback parameter sets must share one combined selective
	// scope build rather than triggering three builds and promoting to complete.
	if scopeanalysis.CachedCompleteReferences(capturedCtx) != nil {
		t.Fatal("multiple forEach autofixes unexpectedly promoted to a complete scope graph")
	}
}

func lintNoForEachWithDemand(program *compiler.Program, sourceFile *ast.SourceFile, demand rule.EditDemand) []rule.RuleDiagnostic {
	var diagnostics []rule.RuleDiagnostic
	engine.LintSingleFile(engine.LintSingleFileOptions{
		Program:     lintprogram.NewFromCompiler(program),
		File:        sourceFile.FileName().AsString(),
		HasTypeInfo: true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     no_for_each.NoForEachRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return no_for_each.NoForEachRule.Run(ctx, nil)
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: demand,
			Report: func(diagnostic rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, diagnostic)
			},
		},
	})
	return diagnostics
}
