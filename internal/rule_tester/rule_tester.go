package rule_tester

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/linter"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	ruleschema "github.com/web-infra-dev/rslint/internal/rule/schema"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/singleflight"
	"gotest.tools/v3/assert"
)

type ValidTestCase struct {
	Code     string                 `json:"code"`
	FileName string                 `json:"fileName"`
	Only     bool                   `json:"only"`
	Skip     bool                   `json:"skip"`
	Options  any                    `json:"options"`
	Settings map[string]interface{} `json:"settings"`
	// LanguageOptions is the normalized per-file language configuration exposed
	// through ctx.LanguageOptions and used to construct native rule globals. Its
	// zero value means latest.
	LanguageOptions rule.LanguageOptions `json:"languageOptions"`
	// Globals simulates a config-declared `languageOptions.globals` for rules
	// that read ctx.Globals (e.g. no-undef). Values are authored exactly as in
	// an ESLint config — "readonly", "writable", "off", or their aliases — and
	// an unrecognized one fails the test. Inline `/* global */` comments in
	// Code are picked up automatically by the linter and merged with this — no
	// separate field needed for those.
	Globals  map[string]any `json:"globals"`
	TSConfig string         `json:"tsConfig"`
	Tsx      bool           `json:"tsx"`
}

type InvalidTestCaseError struct {
	MessageId string `json:"messageId"`
	// Message, if non-empty, must match the diagnostic's formatted message
	// exactly. Leave empty to skip the text assertion.
	Message     string                      `json:"message,omitempty"`
	Line        int                         `json:"line"`
	Column      int                         `json:"column"`
	EndLine     int                         `json:"endLine"`
	EndColumn   int                         `json:"endColumn"`
	Suggestions []InvalidTestCaseSuggestion `json:"suggestions"`
}

type InvalidTestCaseSuggestion struct {
	MessageId string `json:"messageId"`
	Output    string `json:"output"`
}

type InvalidTestCase struct {
	Code     string                 `json:"code"`
	FileName string                 `json:"fileName"`
	Only     bool                   `json:"only"`
	Skip     bool                   `json:"skip"`
	Output   []string               `json:"output"`
	Errors   []InvalidTestCaseError `json:"errors"`
	Settings map[string]interface{} `json:"settings"`
	// LanguageOptions is the normalized per-file language configuration exposed
	// through ctx.LanguageOptions and used to construct native rule globals. Its
	// zero value means latest.
	LanguageOptions rule.LanguageOptions `json:"languageOptions"`
	// Globals simulates a config-declared `languageOptions.globals` for rules
	// that read ctx.Globals (e.g. no-undef). Values are authored exactly as in
	// an ESLint config — "readonly", "writable", "off", or their aliases — and
	// an unrecognized one fails the test. Inline `/* global */` comments in
	// Code are picked up automatically by the linter and merged with this — no
	// separate field needed for those.
	Globals  map[string]any `json:"globals"`
	TSConfig string         `json:"tsConfig"`
	Options  any            `json:"options"`
	Tsx      bool           `json:"tsx"`
}

// TestSuite represents a complete test suite that can be loaded from JSON
type TestSuite struct {
	Valid   []ValidTestCase   `json:"valid"`
	Invalid []InvalidTestCase `json:"invalid"`
}

var defaultTestFileID atomic.Uint64

func resolveTestCaseFileName(fileName string, tsx bool) string {
	if fileName != "" {
		return fileName
	}

	extension := ".ts"
	if tsx {
		extension = ".tsx"
	}
	return "filename-" + strconv.FormatUint(defaultTestFileID.Add(1), 10) + extension
}

// ResolveTestCaseOptions puts a test case's options through the same step a
// real config goes through before the rule ever runs: the normalized options
// array is validated against the rule's declared schema, and schema-declared
// `default`s are filled in. Options a real config would reject fail the test
// here, so a test case can't lock in a configuration no user can reach; and a
// rule whose defaults live in its schema sees them in tests too, exactly as it
// would at runtime.
//
// Ad-hoc rules constructed directly in tests may declare no schema; they run
// whatever the test case passes, unvalidated.
//
// It is exported so test harnesses that call a rule's Run directly instead of
// going through [RunRuleTester] (e.g. to inspect diagnostics across multiple
// files, or under different [rule.EditDemand]s) can still exercise the same
// schema validation an ordinary config would apply.
//
// The options are deep-copied before validation because [ruleschema.Validate]
// fills defaults in place, the way ajv's `useDefaults` does. Test cases are
// package level values shared by every case [RunRuleTester] runs, and those
// run in parallel, so mutating the caller's own maps would be a data race.
func ResolveTestCaseOptions(t *testing.T, r *rule.Rule, rawOptions any) []any {
	if r.Schema == nil {
		return rule.NormalizeOptions(rawOptions)
	}
	options := rule.NormalizeOptions(ruleschema.DeepCopyJSON(rawOptions))
	if err := ruleschema.Validate(r.Schema, options); err != nil {
		t.Fatalf("test case options %#v are rejected by %s's schema: %v", rawOptions, r.Name, err)
	}
	return options
}

// resolveTestCaseGlobals normalizes a test case's ESLint-authored globals the
// way the config loader normalizes `languageOptions.globals`.
func resolveTestCaseGlobals(t *testing.T, rawGlobals map[string]any) map[string]utils.GlobalAccess {
	if len(rawGlobals) == 0 {
		return nil
	}
	globals := make(map[string]utils.GlobalAccess, len(rawGlobals))
	for name, value := range rawGlobals {
		access, ok := utils.NormalizeGlobalAccess(value)
		if !ok {
			t.Fatalf("test case global %q has invalid access %#v; expected \"readonly\", \"writable\", or \"off\"", name, value)
		}
		globals[name] = access
	}
	return globals
}

func resolveTestCaseLanguageOptions(t *testing.T, languageOptions rule.LanguageOptions) rule.LanguageOptions {
	if languageOptions.SourceType != "" && !rule.IsValidSourceType(languageOptions.SourceType) {
		t.Fatalf("test case sourceType %q is invalid; expected module, script, or commonjs", languageOptions.SourceType)
	}
	return languageOptions
}

// ruleTesterBaseCache shares parsed, bound base files (bundled lib.*.d.ts and
// static fixture files) across parallel cases of one RunRuleTester invocation
// without pulling in the full production ParseCache/projectfs stack.
type ruleTesterBaseCache struct {
	fs    vfs.FS
	files singleflight.Map[ast.SourceFileParseOptions, *ast.SourceFile]
}

func (c *ruleTesterBaseCache) GetSourceFile(opts ast.SourceFileParseOptions) *ast.SourceFile {
	if cached, ok := c.files.Load(opts); ok {
		return cached
	}
	file, _ := c.files.GetIf(opts, func() (*ast.SourceFile, bool) {
		text, ok := c.fs.ReadFile(opts.FileName)
		if !ok {
			return nil, false
		}
		parsed := parser.ParseSourceFile(opts, text, core.EnsureScriptKindFromFileName(opts.FileName))
		if parsed != nil {
			binder.BindSourceFile(parsed)
		}
		return parsed, parsed != nil
	})
	return file
}

// ruleTesterHost shares parsed base files (bundled lib.*.d.ts and static
// fixture files) across parallel cases of one RunRuleTester invocation while
// always parsing the case's overlaid virtual file directly from overlay.
type ruleTesterHost struct {
	compiler.CompilerHost
	overlay *hostfs.OverlayVFS
	base    *ruleTesterBaseCache
}

func (h *ruleTesterHost) GetCurrentDirectory() tspath.RootedDirectoryPath {
	return hostfs.HostCurrentDirectory(h.CompilerHost)
}

func (h *ruleTesterHost) GetSourceFile(opts ast.SourceFileParseOptions) *ast.SourceFile {
	if h.base != nil && h.overlay != nil && !h.overlay.HasVirtualFile(opts.FileName.AsString()) {
		return h.base.GetSourceFile(opts)
	}
	return h.CompilerHost.GetSourceFile(opts)
}

func RunRuleTester(root Root, tsconfigPath string, t *testing.T, r *rule.Rule, validTestCases []ValidTestCase, invalidTestCases []InvalidTestCase) {
	t.Parallel()

	onlyMode := slices.ContainsFunc(validTestCases, func(c ValidTestCase) bool { return c.Only }) ||
		slices.ContainsFunc(invalidTestCases, func(c InvalidTestCase) bool { return c.Only })
	if onlyMode {
		t.Fatal("focused rule test cases (Only) are not allowed; use go test -run to select tests")
	}
	if len(validTestCases)+len(invalidTestCases) == 0 {
		t.Fatal("rule test suite must not be empty")
	}

	var baseCache *ruleTesterBaseCache
	if !hostfs.IsNilFS(root.FS) && os.Getenv("RSLINT_DISABLE_PARSE_CACHE") == "" {
		baseCache = &ruleTesterBaseCache{fs: root.FS}
	}

	type preparedLintRun struct {
		sourceFile      *ast.SourceFile
		compilerOptions *core.CompilerOptions
		lintPlan        *linter.LintPlan
	}

	prepareLintRun := func(t *testing.T, code string, rawOptions any, settings map[string]interface{}, languageOptions rule.LanguageOptions, rawGlobals map[string]any, tsconfigPathOverride string, fileName string) preparedLintRun {
		options := ResolveTestCaseOptions(t, r, rawOptions)
		globals := resolveTestCaseGlobals(t, rawGlobals)
		languageOptions = resolveTestCaseLanguageOptions(t, languageOptions)

		fs := hostfs.NewOverlayVFS(root.FS, map[string]string{tspath.ResolvePath(root.Dir, fileName): code})
		host := hostfs.CreateCompilerHost(root.Dir, fs)
		if overlayFS, ok := fs.(*hostfs.OverlayVFS); ok && baseCache != nil {
			host = &ruleTesterHost{
				CompilerHost: host,
				overlay:      overlayFS,
				base:         baseCache,
			}
		}

		tsconfigPath := tsconfigPath
		if tsconfigPathOverride != "" {
			tsconfigPath = tsconfigPathOverride
		}

		program, err := hostfs.CreateProgram(true, fs, root.Dir, tsconfigPath, host)
		assert.NilError(t, err, "couldn't create program. code: "+code)

		resolvedFileName, _ := tspath.TryRootedFilePathFromAbsolute(tspath.ResolvePath(root.Dir, fileName))
		sourceFile := program.GetSourceFile(resolvedFileName)
		allowedFiles := []string{sourceFile.FileName().AsString()}
		programs := []*lintprogram.Program{lintprogram.NewFromCompiler(program)}
		lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
			Programs:         programs,
			TargetsByProgram: [][]string{allowedFiles},
			SingleThreaded:   true,
			GetRulesForFile: func(sourceFile *ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{
					{
						Name: "test",
						Environment: &rule.RuleEnvironment{
							Settings:        settings,
							LanguageOptions: languageOptions,
							Globals:         globals,
						},
						Severity: rule.SeverityError,
						Run: func(ctx rule.RuleContext) rule.RuleListeners {
							return r.Run(ctx, options)
						},
					},
				}
			},
		})
		assert.NilError(t, err, "error preparing lint plan. code:\n", code)

		return preparedLintRun{
			sourceFile:      sourceFile,
			compilerOptions: program.Options(),
			lintPlan:        lintPlan,
		}
	}

	executeLintPlan := func(t *testing.T, lintPlan *linter.LintPlan, code string, demand rule.EditDemand) []rule.RuleDiagnostic {
		var diagnosticsMu sync.Mutex
		diagnostics := make([]rule.RuleDiagnostic, 0, 3)

		_, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer: rule.DiagnosticConsumer{
				Demand: demand,
				Report: func(diagnostic rule.RuleDiagnostic) {
					diagnosticsMu.Lock()
					defer diagnosticsMu.Unlock()

					diagnostics = append(diagnostics, diagnostic)
				},
			},
		})
		assert.NilError(t, err, "error running linter. code:\n", code)

		return diagnostics
	}

	for i, testCase := range validTestCases {
		t.Run("valid-"+strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			if testCase.Skip {
				t.SkipNow()
			}

			fileName := resolveTestCaseFileName(testCase.FileName, testCase.Tsx)

			run := prepareLintRun(t, testCase.Code, testCase.Options, testCase.Settings, testCase.LanguageOptions, testCase.Globals, testCase.TSConfig, fileName)
			diagnostics := cloneRuleDiagnostics(executeLintPlan(t, run.lintPlan, testCase.Code, rule.EditDemandAll))
			reportInvariantViolations(t, validateDiagnosticRanges(testCase.Code, diagnostics))

			diagnosticsNone := executeLintPlan(t, run.lintPlan, testCase.Code, rule.EditDemandNone)
			reportInvariantViolations(t, validateEditDemandInvariance(diagnostics, diagnosticsNone))

			diagnosticsRepeat := executeLintPlan(t, run.lintPlan, testCase.Code, rule.EditDemandAll)
			reportInvariantViolations(t, validateDeterminism(diagnostics, diagnosticsRepeat))

			if len(diagnostics) != 0 {
				// TODO: pretty errors
				t.Errorf("Expected valid test case not to contain errors. Code:\n%v", testCase.Code)
				for i, d := range diagnostics {
					t.Errorf("error %v - (%v-%v) %v", i+1, d.Range.Pos(), d.Range.End(), d.Message.Description)
				}
				t.FailNow()
			}
		})
	}

	for i, testCase := range invalidTestCases {
		t.Run("invalid-"+strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()

			if testCase.Skip {
				t.SkipNow()
			}

			var initialDiagnostics []rule.RuleDiagnostic
			outputs := make([]string, 0, 1)
			code := testCase.Code

			fileName := resolveTestCaseFileName(testCase.FileName, testCase.Tsx)

			for pass := range 10 {
				run := prepareLintRun(t, code, testCase.Options, testCase.Settings, testCase.LanguageOptions, testCase.Globals, testCase.TSConfig, fileName)
				// Deep-snapshot before repeating on the same LintPlan so a rule
				// reusing a shared backing slice/map cannot mutate run 1's view.
				diagnostics := cloneRuleDiagnostics(executeLintPlan(t, run.lintPlan, code, rule.EditDemandAll))
				reportInvariantViolations(t, validateDiagnosticRanges(code, diagnostics))

				diagnosticsNone := executeLintPlan(t, run.lintPlan, code, rule.EditDemandNone)
				reportInvariantViolations(t, validateEditDemandInvariance(diagnostics, diagnosticsNone))

				diagnosticsRepeat := executeLintPlan(t, run.lintPlan, code, rule.EditDemandAll)
				reportInvariantViolations(t, validateDeterminism(diagnostics, diagnosticsRepeat))

				if pass == 0 {
					initialDiagnostics = diagnostics
				}

				// Validate every emitted suggestion on this pass (including pass 2+)
				// against this pass's source text before stopping or advancing.
				verifiedSuggestionOutputs := make(map[string]struct{})
				for dIdx, diagnostic := range diagnostics {
					if diagnostic.Suggestions == nil {
						continue
					}
					for sIdx, suggestion := range *diagnostic.Suggestions {
						output, _, _ := linter.ApplyRuleFixes(code, []rule.RuleSuggestion{suggestion})
						if _, checked := verifiedSuggestionOutputs[output]; checked {
							continue
						}
						label := fmt.Sprintf("Suggestion %d (%s) of diagnostic %d (%s) output", sIdx, suggestion.Message.Id, dIdx, diagnostic.Message.Id)
						if pass > 0 {
							label = fmt.Sprintf("Pass %d suggestion %d (%s) of diagnostic %d (%s) output", pass+1, sIdx, suggestion.Message.Id, dIdx, diagnostic.Message.Id)
						}
						if msg := validateReparseOutput(label, output, run.sourceFile, run.compilerOptions); msg != "" {
							t.Error(msg)
						}
						verifiedSuggestionOutputs[output] = struct{}{}
					}
				}

				fixedCode, _, fixed := linter.ApplyRuleFixes(code, diagnostics)

				if !fixed {
					break
				}
				code = fixedCode
				outputs = append(outputs, fixedCode)

				if msg := validateReparseOutput(fmt.Sprintf("Autofix pass %d output", pass+1), fixedCode, run.sourceFile, run.compilerOptions); msg != "" {
					t.Error(msg)
					break
				}
			}

			if len(testCase.Output) == len(outputs) {
				for i, expected := range testCase.Output {
					assert.Equal(t, expected, outputs[i], "Expected code after fix")
				}
			} else {
				t.Errorf("Expected to have %v outputs but had %v: %v", len(testCase.Output), len(outputs), outputs)
			}

			if len(initialDiagnostics) != len(testCase.Errors) {
				t.Fatalf("Expected invalid test case to contain exactly %v errors (reported %v errors - %v). Code:\n%v", len(testCase.Errors), len(initialDiagnostics), initialDiagnostics, testCase.Code)
			}

			for i, expected := range testCase.Errors {
				diagnostic := initialDiagnostics[i]

				if expected.MessageId != diagnostic.Message.Id {
					t.Errorf("Invalid message id %v. Expected %v", diagnostic.Message.Id, expected.MessageId)
				}

				if expected.Message != "" && expected.Message != diagnostic.Message.Description {
					t.Errorf("Invalid message text %q. Expected %q", diagnostic.Message.Description, expected.Message)
				}
				lineIndex, columnIndex := scanner.GetECMALineAndUTF16CharacterOfPosition(diagnostic.SourceFile, diagnostic.Range.Pos())
				line, column := lineIndex+1, int(columnIndex)+1
				endLineIndex, endColumnIndex := scanner.GetECMALineAndUTF16CharacterOfPosition(diagnostic.SourceFile, diagnostic.Range.End())
				endLine, endColumn := endLineIndex+1, int(endColumnIndex)+1

				if expected.Line != 0 && expected.Line != line {
					t.Errorf("Error line should be %v. Got %v", expected.Line, line)
				}
				if expected.Column != 0 && expected.Column != column {
					t.Errorf("Error column should be %v. Got %v", expected.Column, column)
				}
				if expected.EndLine != 0 && expected.EndLine != endLine {
					t.Errorf("Error end line should be %v. Got %v", expected.EndLine, endLine)
				}
				if expected.EndColumn != 0 && expected.EndColumn != endColumn {
					t.Errorf("Error end column should be %v. Got %v", expected.EndColumn, endColumn)
				}

				suggestionsCount := 0
				if diagnostic.Suggestions != nil {
					suggestionsCount = len(*diagnostic.Suggestions)
				}
				if len(expected.Suggestions) != suggestionsCount {
					t.Errorf("Expected to have %v suggestions but had %v", len(expected.Suggestions), suggestionsCount)
				} else {
					for i, expectedSuggestion := range expected.Suggestions {
						suggestion := (*diagnostic.Suggestions)[i]
						if expectedSuggestion.MessageId != suggestion.Message.Id {
							t.Errorf("Invalid suggestion message id %v. Expected %v", suggestion.Message.Id, expectedSuggestion.MessageId)
						} else {
							output, _, _ := linter.ApplyRuleFixes(testCase.Code, []rule.RuleSuggestion{suggestion})

							assert.Equal(t, expectedSuggestion.Output, output, "Expected code after suggestion fix")
						}
					}
				}
			}
		})
	}
}
