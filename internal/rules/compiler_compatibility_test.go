// cspell:ignore txtarfs
package rules_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	tsparser "github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/rules"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// Rules with required options need an explicit fixture configuration so the
// full catalog can run through normal schema validation.
var compatibilityFixtureOptions = map[string]any{
	"import/enforce-node-protocol-usage": []any{"always"},
}

type ruleCatalogHarness struct {
	names      []string
	catalog    map[string]rule.Rule
	options    map[string][]any
	parseCache *hostfs.ParseCache
}

func newRuleCatalogHarness(t *testing.T) *ruleCatalogHarness {
	t.Helper()
	catalog := rules.All().AllRules()
	if len(catalog) == 0 {
		t.Fatal("rule catalog must not be empty")
	}
	names := slices.Sorted(maps.Keys(catalog))
	options := make(map[string][]any, len(names))
	for _, name := range names {
		impl := catalog[name]
		options[name] = rule_tester.ResolveTestCaseOptions(t, &impl, compatibilityFixtureOptions[name])
	}
	return &ruleCatalogHarness{
		names:      names,
		catalog:    catalog,
		options:    options,
		parseCache: hostfs.NewParseCache(),
	}
}

func (h *ruleCatalogHarness) configuredRules(initialized map[string]int, typeServices bool) []rule.ConfiguredRule {
	env := &rule.RuleEnvironment{TypeServicesEnabled: typeServices}
	configured := make([]rule.ConfiguredRule, 0, len(h.names))
	for _, name := range h.names {
		impl := h.catalog[name]
		opts := h.options[name]
		configured = append(configured, rule.ConfiguredRule{
			Name:                 name,
			Environment:          env,
			Severity:             rule.SeverityError,
			RequiresTypeInfo:     impl.RequiresTypeInfo,
			RequiresCrossFileAST: impl.RequiresCrossFileAST,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				if initialized != nil {
					initialized[name]++
				}
				return impl.Run(ctx, opts)
			},
		})
	}
	return configured
}

type fixSnapshot struct {
	Pos  int
	End  int
	Text string
}

type suggestionSnapshot struct {
	MessageID   string
	Description string
	Data        map[string]string
	Fixes       []fixSnapshot
}

type diagCoreSnapshot struct {
	FilePath    string
	RuleName    string
	Severity    rule.DiagnosticSeverity
	MessageID   string
	Description string
	Data        map[string]string
	Pos         int
	End         int
}

type diagFullSnapshot struct {
	Core        diagCoreSnapshot
	Fixes       []fixSnapshot
	Suggestions []suggestionSnapshot
}

func snapshotFixes(fixes []rule.RuleFix) []fixSnapshot {
	if len(fixes) == 0 {
		return nil
	}
	out := make([]fixSnapshot, len(fixes))
	for i, f := range fixes {
		out[i] = fixSnapshot{
			Pos:  f.Range.Pos(),
			End:  f.Range.End(),
			Text: f.Text,
		}
	}
	return out
}

func snapshotDiagnostic(d rule.RuleDiagnostic) diagFullSnapshot {
	snap := diagFullSnapshot{
		Core: diagCoreSnapshot{
			FilePath:    d.FilePath,
			RuleName:    d.RuleName,
			Severity:    d.Severity,
			MessageID:   d.Message.Id,
			Description: d.Message.Description,
			Data:        maps.Clone(d.Message.Data),
			Pos:         d.Range.Pos(),
			End:         d.Range.End(),
		},
		Fixes: snapshotFixes(d.Fixes()),
	}
	if d.Suggestions != nil && len(*d.Suggestions) > 0 {
		snap.Suggestions = make([]suggestionSnapshot, len(*d.Suggestions))
		for i, sug := range *d.Suggestions {
			snap.Suggestions[i] = suggestionSnapshot{
				MessageID:   sug.Message.Id,
				Description: sug.Message.Description,
				Data:        maps.Clone(sug.Message.Data),
				Fixes:       snapshotFixes(sug.FixesArr),
			}
		}
	}
	return snap
}

func coreSnapshotsEqual(a, b diagCoreSnapshot) bool {
	return a.FilePath == b.FilePath &&
		a.RuleName == b.RuleName &&
		a.Severity == b.Severity &&
		a.MessageID == b.MessageID &&
		a.Description == b.Description &&
		a.Pos == b.Pos &&
		a.End == b.End &&
		maps.Equal(a.Data, b.Data)
}

func snapshotsEqual(a, b diagFullSnapshot) bool {
	if !coreSnapshotsEqual(a.Core, b.Core) || !slices.Equal(a.Fixes, b.Fixes) || len(a.Suggestions) != len(b.Suggestions) {
		return false
	}
	for i := range a.Suggestions {
		if a.Suggestions[i].MessageID != b.Suggestions[i].MessageID ||
			a.Suggestions[i].Description != b.Suggestions[i].Description ||
			!maps.Equal(a.Suggestions[i].Data, b.Suggestions[i].Data) ||
			!slices.Equal(a.Suggestions[i].Fixes, b.Suggestions[i].Fixes) {
			return false
		}
	}
	return true
}

func splitsUTF8Rune(text string, offset int) bool {
	if offset <= 0 || offset >= len(text) || utf8.RuneStart(text[offset]) {
		return false
	}
	start := max(0, offset-3)
	for i := offset - 1; i >= start; i-- {
		if utf8.RuneStart(text[i]) {
			_, size := utf8.DecodeRuneInString(text[i:])
			return i+size > offset
		}
	}
	return false
}

func assertValidDiagnosticRanges(t *testing.T, rawFiles map[string]string, diagnostics []rule.RuleDiagnostic) {
	t.Helper()
	for idx, d := range diagnostics {
		raw, ok := rawFiles[d.FilePath]
		if !ok {
			t.Errorf("diagnostic[%d] (%s): unexpected file path %q", idx, d.RuleName, d.FilePath)
			continue
		}
		hasBOM := strings.HasPrefix(raw, utils.BOM)
		text := strings.TrimPrefix(raw, utils.BOM)

		pos, end := d.Range.Pos(), d.Range.End()
		if pos < 0 || end < pos || end > len(text) {
			t.Errorf("diagnostic[%d] (%s @ %s): invalid diagnostic range [%d, %d] for len=%d (msg=%q)",
				idx, d.RuleName, d.FilePath, pos, end, len(text), d.Message.Id)
		} else if splitsUTF8Rune(text, pos) || splitsUTF8Rune(text, end) {
			t.Errorf("diagnostic[%d] (%s @ %s): diagnostic range [%d, %d] splits a UTF-8 rune",
				idx, d.RuleName, d.FilePath, pos, end)
		}

		validateFixes := func(kind string, fixes []rule.RuleFix) {
			if len(fixes) == 0 {
				return
			}
			for fixIdx, fix := range fixes {
				fPos, fEnd := fix.Range.Pos(), fix.Range.End()
				isBOMRemoval := hasBOM && d.RuleName == "unicode-bom" && kind == "fix" && fix.Text == "" && fPos == -1 && fEnd == 0
				if !isBOMRemoval && (fPos < 0 || fEnd < fPos || fEnd > len(text)) {
					t.Errorf("diagnostic[%d] (%s @ %s) %s[%d]: invalid range [%d, %d] for len=%d (text=%q)",
						idx, d.RuleName, d.FilePath, kind, fixIdx, fPos, fEnd, len(text), fix.Text)
					continue
				}
				if !isBOMRemoval && (splitsUTF8Rune(text, fPos) || splitsUTF8Rune(text, fEnd)) {
					t.Errorf("diagnostic[%d] (%s @ %s) %s[%d]: range [%d, %d] splits a UTF-8 rune",
						idx, d.RuleName, d.FilePath, kind, fixIdx, fPos, fEnd)
				}
			}
			if _, ok := linter.NormalizeRuleFixes(text, fixes); !ok {
				t.Errorf("diagnostic[%d] (%s @ %s) %s: rejected by linter.NormalizeRuleFixes (%+v)",
					idx, d.RuleName, d.FilePath, kind, fixes)
			}
		}

		if d.FixesPtr != nil {
			if len(*d.FixesPtr) == 0 {
				t.Errorf("diagnostic[%d] (%s @ %s): FixesPtr is non-nil but empty", idx, d.RuleName, d.FilePath)
			} else {
				validateFixes("fix", *d.FixesPtr)
			}
		}
		if d.Suggestions != nil {
			for sugIdx, sug := range *d.Suggestions {
				if len(sug.FixesArr) == 0 {
					t.Errorf("diagnostic[%d] (%s @ %s) suggestion[%d] (%q): empty FixesArr",
						idx, d.RuleName, d.FilePath, sugIdx, sug.Message.Id)
					continue
				}
				validateFixes(fmt.Sprintf("suggestion[%d].fix", sugIdx), sug.FixesArr)
			}
		}
	}
}

func collectReparseSyntacticDiagnostics(reparsed *ast.SourceFile, compilerOpts *core.CompilerOptions) []*ast.Diagnostic {
	diagnostics := append([]*ast.Diagnostic(nil), reparsed.Diagnostics()...)
	diagnostics = append(diagnostics, reparsed.JSDiagnostics()...)
	if ast.IsSourceFileJS(reparsed) && !ast.IsCheckJSEnabledForFile(reparsed, compilerOpts) {
		diagnostics = append(diagnostics, compiler.GetAdditionalJSSyntacticDiagnostics(reparsed, compilerOpts)...)
	}
	return compiler.SortAndDeduplicateDiagnostics(diagnostics)
}

func reparseSyntacticDiagnostics(filePath string, compilerOpts *core.CompilerOptions, fixedCode string) []*ast.Diagnostic {
	rooted := tspath.RootedFilePathFromAbsolute(filePath)
	reparsed := tsparser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: rooted,
		PathKey:  tspath.PathKey(tspath.NormalizePath(filePath)),
	}, strings.TrimPrefix(fixedCode, utils.BOM), core.GetScriptKindFromFileName(rooted))
	return collectReparseSyntacticDiagnostics(reparsed, compilerOpts)
}

func formatSyntacticDiagnostics(diags []*ast.Diagnostic) string {
	msgs := make([]string, 0, len(diags))
	for _, sd := range diags {
		msgs = append(msgs, fmt.Sprintf("TS%d@[%d,%d]: %s", sd.Code(), sd.Pos(), sd.End(), sd.String()))
	}
	return strings.Join(msgs, "; ")
}

func assertReparseClean(t *testing.T, filePath string, compilerOpts *core.CompilerOptions, ruleName, label, fixedCode string) {
	t.Helper()
	if diags := reparseSyntacticDiagnostics(filePath, compilerOpts, fixedCode); len(diags) > 0 {
		t.Errorf("rule %q (%s) on %s produced syntax errors after edit:\n  diagnostics: %s\n  edited code:\n%s",
			ruleName, label, filePath, formatSyntacticDiagnostics(diags), fixedCode)
	}
}

func assertAutofixesReparseCleanly(t *testing.T, rawFiles map[string]string, compilerOpts *core.CompilerOptions, diagnostics []rule.RuleDiagnostic) int {
	t.Helper()
	type fileRuleKey struct {
		filePath string
		ruleName string
	}
	byFileRule := make(map[fileRuleKey][]rule.RuleDiagnostic)
	var keys []fileRuleKey
	for _, d := range diagnostics {
		if len(d.Fixes()) == 0 {
			continue
		}
		key := fileRuleKey{filePath: d.FilePath, ruleName: d.RuleName}
		if _, seen := byFileRule[key]; !seen {
			keys = append(keys, key)
		}
		byFileRule[key] = append(byFileRule[key], d)
	}
	slices.SortFunc(keys, func(a, b fileRuleKey) int {
		if c := strings.Compare(a.filePath, b.filePath); c != 0 {
			return c
		}
		return strings.Compare(a.ruleName, b.ruleName)
	})

	type reparseKey struct {
		filePath string
		code     string
	}
	checked := make(map[reparseKey]struct{})
	checkOutput := func(filePath, ruleName, label, fixedCode string) {
		rk := reparseKey{filePath: filePath, code: fixedCode}
		if _, seen := checked[rk]; seen {
			return
		}
		checked[rk] = struct{}{}
		assertReparseClean(t, filePath, compilerOpts, ruleName, label, fixedCode)
	}

	for _, key := range keys {
		rawCode, ok := rawFiles[key.filePath]
		if !ok {
			t.Errorf("missing raw source for %q", key.filePath)
			continue
		}
		ruleDiags := byFileRule[key]
		fixedCode, _, applied := linter.ApplyRuleFixes(rawCode, ruleDiags)
		if !applied {
			t.Errorf("rule %q on %s emitted %d fixable diagnostic(s) but ApplyRuleFixes applied none",
				key.ruleName, key.filePath, len(ruleDiags))
			continue
		}
		checkOutput(key.filePath, key.ruleName, "autofix/combined-rule-pass", fixedCode)

		// Also apply every individual diagnostic's fixes directly against the
		// original source (matching LSP per-diagnostic code actions) so paired
		// diagnostics cannot mask each other's syntax errors.
		for i, diag := range ruleDiags {
			singleFixed, _, singleApplied := linter.ApplyRuleFixes(rawCode, []rule.RuleDiagnostic{diag})
			if !singleApplied {
				t.Errorf("rule %q on %s diagnostic[%d] (%q) failed to apply individually",
					key.ruleName, key.filePath, i, diag.Message.Id)
				continue
			}
			checkOutput(key.filePath, key.ruleName, fmt.Sprintf("autofix/single[%d]:%s", i, diag.Message.Id), singleFixed)
		}
	}
	return len(keys)
}

type knownBrokenSuggestionKey struct {
	file        string
	ruleName    string
	messageID   string
	description string
	pos         int
	end         int
	fixText     string
}

func assertSuggestionsReparseCleanly(
	t *testing.T,
	rawFiles map[string]string,
	compilerOpts *core.CompilerOptions,
	diagnostics []rule.RuleDiagnostic,
	knownBroken []knownBrokenSuggestionKey,
) int {
	t.Helper()
	allowed := make(map[knownBrokenSuggestionKey]bool, len(knownBroken))
	for _, entry := range knownBroken {
		allowed[entry] = false
	}

	verified := 0
	for idx, d := range diagnostics {
		if d.Suggestions == nil || len(*d.Suggestions) == 0 {
			continue
		}
		rawCode, ok := rawFiles[d.FilePath]
		if !ok {
			t.Errorf("missing raw source for %q", d.FilePath)
			continue
		}
		baseFile := tspath.GetBaseFileName(d.FilePath)
		for sugIdx, sug := range *d.Suggestions {
			editedCode, _, applied := linter.ApplyRuleFixes(rawCode, []rule.RuleSuggestion{sug})
			if !applied {
				t.Errorf("diagnostic[%d] (%s @ %s) suggestion[%d] (%q) failed to apply",
					idx, d.RuleName, d.FilePath, sugIdx, sug.Message.Id)
				continue
			}
			var key knownBrokenSuggestionKey
			canMatchKnown := len(sug.FixesArr) == 1
			if canMatchKnown {
				key = knownBrokenSuggestionKey{
					file:        baseFile,
					ruleName:    d.RuleName,
					messageID:   sug.Message.Id,
					description: sug.Message.Description,
					pos:         sug.FixesArr[0].Range.Pos(),
					end:         sug.FixesArr[0].Range.End(),
					fixText:     sug.FixesArr[0].Text,
				}
			}
			_, isKnown := allowed[key]
			diags := reparseSyntacticDiagnostics(d.FilePath, compilerOpts, editedCode)
			if len(diags) == 0 {
				if canMatchKnown && isKnown {
					t.Errorf("known broken suggestion %+v now re-parses cleanly; remove it from the allowlist", key)
				}
				verified++
				continue
			}
			if canMatchKnown && isKnown {
				allowed[key] = true
				continue
			}
			t.Errorf("rule %q (suggestion[%d]:%s desc=%q fixes=%+v) on %s produced syntax errors after edit:\n  diagnostics: %s\n  edited code:\n%s",
				d.RuleName, sugIdx, sug.Message.Id, sug.Message.Description, sug.FixesArr, d.FilePath, formatSyntacticDiagnostics(diags), editedCode)
		}
	}
	for entry, hit := range allowed {
		if !hit {
			t.Errorf("stale knownBrokenSuggestionKey was never hit: %+v", entry)
		}
	}
	return verified
}

func assertDeterministicDiagnostics(t *testing.T, label string, run1, run2 []rule.RuleDiagnostic) {
	t.Helper()
	if len(run1) != len(run2) {
		t.Fatalf("%s: non-deterministic diagnostic count: run1=%d, run2=%d", label, len(run1), len(run2))
	}
	for i := range run1 {
		s1 := snapshotDiagnostic(run1[i])
		s2 := snapshotDiagnostic(run2[i])
		if !snapshotsEqual(s1, s2) {
			t.Fatalf("%s: non-deterministic diagnostic at index %d:\n  run1=%+v\n  run2=%+v", label, i, s1, s2)
		}
	}
}

func assertEditDemandInvariance(t *testing.T, label string, demandAll, demandNone []rule.RuleDiagnostic) {
	t.Helper()
	if len(demandAll) != len(demandNone) {
		t.Fatalf("%s: EditDemand changed diagnostic count: EditDemandAll=%d, EditDemandNone=%d",
			label, len(demandAll), len(demandNone))
	}
	for i := range demandAll {
		cAll := snapshotDiagnostic(demandAll[i]).Core
		cNone := snapshotDiagnostic(demandNone[i]).Core
		if !coreSnapshotsEqual(cAll, cNone) {
			t.Fatalf("%s: EditDemand changed diagnostic at index %d:\n  EditDemandAll =%+v\n  EditDemandNone=%+v",
				label, i, cAll, cNone)
		}
		dNone := demandNone[i]
		if len(dNone.Fixes()) != 0 || (dNone.Suggestions != nil && len(*dNone.Suggestions) != 0) {
			t.Errorf("%s: EditDemandNone diagnostic[%d] (%s @ %s) retained edits (fixes=%d, suggestions=%v)",
				label, i, dNone.RuleName, dNone.FilePath, len(dNone.Fixes()), dNone.Suggestions != nil)
		}
	}
}

func newNilCheckerProbe(targets []string) (rule.ConfiguredRule, func(t *testing.T)) {
	nilCheckerFiles := make(map[string]bool, len(targets))
	sawNonNilChecker := false
	probe := rule.ConfiguredRule{
		Name:     "__adversarial-nil-checker-probe",
		Severity: rule.SeverityError,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			if ctx.TypeChecker != nil {
				sawNonNilChecker = true
			} else {
				nilCheckerFiles[ctx.SourceFile.FileName().AsString()] = true
			}
			return rule.RuleListeners{}
		},
	}
	verify := func(t *testing.T) {
		t.Helper()
		if sawNonNilChecker || len(nilCheckerFiles) != len(targets) {
			t.Fatalf("expected nil TypeChecker on all %d files (sawNonNil=%v, nilFiles=%d)",
				len(targets), sawNonNilChecker, len(nilCheckerFiles))
		}
	}
	return probe, verify
}

func readArchiveSubtree(t *testing.T, archive *txtarfs.Archive, prefixes ...string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	for _, prefix := range prefixes {
		names, err := archive.FileNames(prefix)
		if err != nil {
			t.Fatalf("list archive subtree %q: %v", prefix, err)
		}
		for _, relName := range names {
			fullName := relName
			if prefix != "" {
				fullName = prefix + "/" + relName
			}
			data, err := archive.ReadFile(fullName)
			if err != nil {
				t.Fatalf("read archive file %q: %v", fullName, err)
			}
			files[relName] = string(data)
		}
	}
	return files
}

func toCRLF(s string) string {
	normalized := strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(normalized, "\n", "\r\n")
}

func buildVirtualProgram(
	t *testing.T,
	parseCache *hostfs.ParseCache,
	dirRel string,
	files map[string]string,
	lenient bool,
) (*compiler.Program, string, map[string]string, []string) {
	t.Helper()
	if _, hasTSConfig := files["tsconfig.json"]; !hasTSConfig {
		t.Fatalf("virtual program (%s) requires tsconfig.json", dirRel)
	}
	root := fixtures.GetRootDir()
	projectDir := tspath.ResolvePath(root.Dir, dirRel)
	virtualFiles := make(map[string]string, len(files))
	rawFiles := make(map[string]string, len(files))
	targetNames := make([]string, 0, len(files))

	for _, relName := range slices.Sorted(maps.Keys(files)) {
		absPath := tspath.ResolvePath(projectDir, relName)
		virtualFiles[absPath] = files[relName]
		rawFiles[absPath] = files[relName]
		if !strings.HasSuffix(relName, ".d.ts") && !strings.HasSuffix(relName, ".json") {
			targetNames = append(targetNames, absPath)
		}
	}

	fs := hostfs.NewOverlayVFS(root.FS, virtualFiles)
	host := hostfs.CreateCompilerHost(projectDir, fs)
	if parseCache != nil {
		host = hostfs.WithASTCache(host, parseCache)
	}

	var (
		compilerProgram *compiler.Program
		err             error
	)
	if lenient {
		compilerProgram, err = hostfs.CreateProgramLenient(true, fs, projectDir, "tsconfig.json", host)
	} else {
		compilerProgram, err = hostfs.CreateProgram(true, fs, projectDir, "tsconfig.json", host)
	}
	if err != nil {
		t.Fatalf("create program (%s): %v", dirRel, err)
	}

	for _, target := range targetNames {
		sf := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(target))
		if sf == nil {
			t.Fatalf("corpus fixture %q was not included in program (%s)", target, dirRel)
		}
		if lenient {
			if len(sf.Diagnostics()) == 0 {
				t.Fatalf("LSP syntax-recovery fixture %q unexpectedly parsed with 0 diagnostics", target)
			}
		} else {
			if diags := collectReparseSyntacticDiagnostics(sf, compilerProgram.Options()); len(diags) != 0 {
				t.Fatalf("valid-syntax fixture %q has %d syntactic diagnostics and would bypass rule execution: %s",
					target, len(diags), formatSyntacticDiagnostics(diags))
			}
		}
	}
	return compilerProgram, projectDir, rawFiles, targetNames
}

func runPlanWithDemand(
	t *testing.T,
	lintProgram *program.Program,
	cwd string,
	targets []string,
	configured []rule.ConfiguredRule,
	demand rule.EditDemand,
) ([]rule.RuleDiagnostic, *linter.LintResult) {
	t.Helper()
	plan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*program.Program{lintProgram},
		TargetsByProgram: [][]string{targets},
		SingleThreaded:   true,
		GetRulesForFile:  func(*ast.SourceFile) []rule.ConfiguredRule { return configured },
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan: %v", err)
	}
	if plan.HasSyntacticDiagnostics() {
		t.Fatalf("PrepareLintPlan unexpectedly saw syntactic diagnostics: %+v", plan.SyntacticDiagnostics(false))
	}
	var diagnostics []rule.RuleDiagnostic
	result, err := linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		Cwd:            cwd,
		LintPlan:       plan,
		Consumer: rule.DiagnosticConsumer{
			Demand: demand,
			Report: func(d rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, d)
			},
		},
	})
	if err != nil {
		t.Fatalf("RunLinter: %v", err)
	}
	return diagnostics, result
}

func runSingleFilesWithDemand(
	lintProgram *program.Program,
	cwd string,
	targets []string,
	hasTypeInfo bool,
	configured []rule.ConfiguredRule,
	demand rule.EditDemand,
) []rule.RuleDiagnostic {
	var diagnostics []rule.RuleDiagnostic
	for _, target := range targets {
		linter.LintSingleFile(linter.LintSingleFileOptions{
			Program:         lintProgram,
			File:            target,
			HasTypeInfo:     hasTypeInfo,
			Cwd:             cwd,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule { return configured },
			Consumer: rule.DiagnosticConsumer{
				Demand: demand,
				Report: func(d rule.RuleDiagnostic) {
					diagnostics = append(diagnostics, d)
				},
			},
		})
	}
	return diagnostics
}

// Exercise every catalog rule, including deferred edits, on compiler recovery
// trees and recently introduced syntax. Rule-specific tests assert diagnostic
// and fix semantics; this test guards against panics and silently skipped input.
func TestAllRulesCompilerCompatibility(t *testing.T) {
	const code = `
export {};
interface Base<T> { value: T }
interface Normal extends Base<Array<string>> {}
class Implemented implements Base<string> { value = ''; }
interface Called extends Base() { (): void; }
interface Parenthesized extends (Base) { (): void; }
interface Indexed extends Base['Type'] { (): void; }
interface Props extends Base() { readonly value: string }
function Component(props: Props) { return <div>{props.value}</div>; }
class Private { #value = 1; method(value: typeof this.#value) { return value; } }
function unreachableFor() { for ((() => { throw 1; })();;) { console.log('unreachable'); } }
function unreachableForOf() { for (const value of (() => { throw 1; })()) { console.log(value); } }
`
	root := fixtures.GetRootDir()
	fileName := tspath.ResolvePath(root.Dir, "compiler-compatibility.tsx")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{fileName: code})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	compilerProgram, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", host)
	if err != nil {
		t.Fatal(err)
	}
	file := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(fileName))
	if file == nil {
		t.Fatal("compiler compatibility fixture was not included")
		return
	}
	if len(file.Diagnostics()) != 0 {
		t.Fatal("fixture has parse diagnostics and would bypass rule execution")
	}
	heritageKinds := map[ast.Kind]int{}
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node.Parent != nil && node.Parent.Kind == ast.KindHeritageClause {
			heritageKinds[node.Kind]++
		}
		return node.ForEachChild(visit)
	}
	file.AsNode().ForEachChild(visit)
	if heritageKinds[ast.KindTypeReference] != 2 || heritageKinds[ast.KindExpressionWithTypeArguments] != 4 {
		t.Fatalf("fixture must exercise normal and recovery heritage nodes: %v", heritageKinds)
	}

	harness := newRuleCatalogHarness(t)
	initialized := make(map[string]int, len(harness.names))
	configured := harness.configuredRules(initialized, true)
	lintProgram := program.NewFromCompiler(compilerProgram)
	rawFiles := map[string]string{fileName: code}

	diagsAll, result := runPlanWithDemand(t, lintProgram, root.Dir, []string{fileName}, configured, rule.EditDemandAll)
	if result.LintedFileCount != 1 || len(result.ExecutedRules) != len(harness.names) || len(diagsAll) == 0 {
		t.Fatalf("incomplete rule execution: files=%d, rules=%d/%d, diagnostics=%d",
			result.LintedFileCount, len(result.ExecutedRules), len(harness.names), len(diagsAll))
	}
	for _, name := range harness.names {
		if initialized[name] != 1 {
			t.Errorf("rule %q initialized %d times, want once", name, initialized[name])
		}
	}

	assertValidDiagnosticRanges(t, rawFiles, diagsAll)
	if fixedPairs := assertAutofixesReparseCleanly(t, rawFiles, compilerProgram.Options(), diagsAll); fixedPairs == 0 {
		t.Fatal("compiler_compatibility fixture unexpectedly produced 0 autofixes")
	}
	// Exact pre-existing JS-core no-unused-vars removeVar edits on TS-only
	// InterfaceDeclaration names (tracked for removal once no-unused-vars is fixed).
	compatKnownBrokenSuggestions := []knownBrokenSuggestionKey{
		{file: "compiler-compatibility.tsx", ruleName: "no-unused-vars", messageID: "removeVar", description: "Remove unused variable 'Normal'.", pos: 53, end: 59, fixText: ""},
		{file: "compiler-compatibility.tsx", ruleName: "no-unused-vars", messageID: "removeVar", description: "Remove unused variable 'Called'.", pos: 159, end: 165, fixText: ""},
		{file: "compiler-compatibility.tsx", ruleName: "no-unused-vars", messageID: "removeVar", description: "Remove unused variable 'Parenthesized'.", pos: 205, end: 218, fixText: ""},
		{file: "compiler-compatibility.tsx", ruleName: "no-unused-vars", messageID: "removeVar", description: "Remove unused variable 'Indexed'.", pos: 258, end: 265, fixText: ""},
	}
	if verifiedSuggestions := assertSuggestionsReparseCleanly(t, rawFiles, compilerProgram.Options(), diagsAll, compatKnownBrokenSuggestions); verifiedSuggestions == 0 {
		t.Fatal("compiler_compatibility fixture unexpectedly produced 0 verifiable suggestions")
	}

	diagsAllRepeat, _ := runPlanWithDemand(t, lintProgram, root.Dir, []string{fileName}, harness.configuredRules(nil, true), rule.EditDemandAll)
	assertDeterministicDiagnostics(t, "compiler_compatibility", diagsAll, diagsAllRepeat)

	diagsNone, _ := runPlanWithDemand(t, lintProgram, root.Dir, []string{fileName}, harness.configuredRules(nil, true), rule.EditDemandNone)
	assertEditDemandInvariance(t, "compiler_compatibility", diagsAll, diagsNone)
}

// TestAllRulesAdversarialCorpus runs every catalog rule against a multi-file
// virtual corpus covering strict typed TS/TSX, strictNullChecks=false,
// source-only (nil TypeChecker), LSP syntax-recovery trees, and non-ASCII
// UTF-8 + CRLF + comments/parens inputs, asserting zero panics, valid ranges,
// clean autofix and suggestion re-parses, deterministic output, and EditDemand
// invariance.
func TestAllRulesAdversarialCorpus(t *testing.T) {
	harness := newRuleCatalogHarness(t)
	archive := txtarfs.MustParseFile(t, "testdata/adversarial_corpus.txtar")

	strictFiles := readArchiveSubtree(t, archive, "shared", "strict")
	strictTSConfig := strictFiles["tsconfig.json"]
	strictCompilerProg, strictDir, strictRawFiles, strictTargets := buildVirtualProgram(
		t,
		harness.parseCache,
		"adversarial-strict",
		strictFiles,
		false,
	)

	// Exact pre-existing JS-core no-unused-vars removeVar edits on TS-only
	// TypeParameter / EnumMember names (remove once no-unused-vars is fixed).
	strictKnownBrokenRemoveVar := []knownBrokenSuggestionKey{
		{file: "core.ts", ruleName: "no-unused-vars", messageID: "removeVar", description: "Remove unused variable 'T'.", pos: 585, end: 586, fixText: ""},
		{file: "types.ts", ruleName: "no-unused-vars", messageID: "removeVar", description: "Remove unused variable 'Idle'.", pos: 243, end: 247, fixText: ""},
		{file: "types.ts", ruleName: "no-unused-vars", messageID: "removeVar", description: "Remove unused variable 'None'.", pos: 333, end: 337, fixText: ""},
		{file: "types.ts", ruleName: "no-unused-vars", messageID: "removeVar", description: "Remove unused variable 'Write'.", pos: 358, end: 367, fixText: ""},
	}
	// Upstream @typescript-eslint/no-unnecessary-type-conversion unconditionally
	// offers a TS-only `satisfies` suggestion even when run on an allowJs .js file.
	strictTypedKnownBrokenSuggestions := append(
		slices.Clone(strictKnownBrokenRemoveVar),
		knownBrokenSuggestionKey{
			file:        "script.js",
			ruleName:    "@typescript-eslint/no-unnecessary-type-conversion",
			messageID:   "suggestSatisfies",
			description: "Instead, assert that the value satisfies the boolean type.",
			pos:         409,
			end:         415,
			fixText:     "flag satisfies boolean",
		},
	)

	t.Run("typed_strict_multifile", func(t *testing.T) {
		if strictCompilerProg.Options().Strict != core.TSTrue ||
			strictCompilerProg.Options().StrictNullChecks != core.TSTrue ||
			strictCompilerProg.Options().AllowJs != core.TSTrue {
			t.Fatalf("expected strict=true, strictNullChecks=true, allowJs=true, got strict=%v strictNullChecks=%v allowJs=%v",
				strictCompilerProg.Options().Strict, strictCompilerProg.Options().StrictNullChecks, strictCompilerProg.Options().AllowJs)
		}
		if !slices.ContainsFunc(strictTargets, func(target string) bool { return strings.HasSuffix(target, ".js") }) {
			t.Fatalf("expected at least one .js target file in strict corpus, got %v", strictTargets)
		}
		initialized := make(map[string]int, len(harness.names))
		lintProg := program.NewFromCompiler(strictCompilerProg)
		configured := harness.configuredRules(initialized, true)

		diagsAll, result := runPlanWithDemand(t, lintProg, strictDir, strictTargets, configured, rule.EditDemandAll)
		if int(result.LintedFileCount) != len(strictTargets) || len(result.ExecutedRules) != len(harness.names) || len(diagsAll) == 0 {
			t.Fatalf("incomplete strict execution: files=%d/%d, rules=%d/%d, diagnostics=%d",
				result.LintedFileCount, len(strictTargets), len(result.ExecutedRules), len(harness.names), len(diagsAll))
		}
		for _, name := range harness.names {
			if initialized[name] != len(strictTargets) {
				t.Errorf("rule %q initialized %d times, want %d", name, initialized[name], len(strictTargets))
			}
		}
		if !slices.ContainsFunc(diagsAll, func(d rule.RuleDiagnostic) bool {
			return strings.HasSuffix(d.FilePath, ".js") && len(d.Fixes()) > 0
		}) {
			t.Fatal("expected at least one autofixable diagnostic on a .js target in typed_strict_multifile")
		}

		assertValidDiagnosticRanges(t, strictRawFiles, diagsAll)
		if fixedPairs := assertAutofixesReparseCleanly(t, strictRawFiles, strictCompilerProg.Options(), diagsAll); fixedPairs == 0 {
			t.Fatal("typed_strict_multifile fixture unexpectedly produced 0 autofixes")
		}
		if verifiedSuggestions := assertSuggestionsReparseCleanly(t, strictRawFiles, strictCompilerProg.Options(), diagsAll, strictTypedKnownBrokenSuggestions); verifiedSuggestions == 0 {
			t.Fatal("typed_strict_multifile fixture unexpectedly produced 0 verifiable suggestions")
		}

		diagsRepeat, _ := runPlanWithDemand(t, lintProg, strictDir, strictTargets, harness.configuredRules(nil, true), rule.EditDemandAll)
		assertDeterministicDiagnostics(t, "typed_strict_multifile", diagsAll, diagsRepeat)

		diagsNone, _ := runPlanWithDemand(t, lintProg, strictDir, strictTargets, harness.configuredRules(nil, true), rule.EditDemandNone)
		assertEditDemandInvariance(t, "typed_strict_multifile", diagsAll, diagsNone)
	})

	t.Run("strict_null_checks_off", func(t *testing.T) {
		nonStrictFiles := readArchiveSubtree(t, archive, "shared", "non-strict-null")
		nonStrictProg, nonStrictDir, nonStrictRawFiles, nonStrictTargets := buildVirtualProgram(
			t,
			harness.parseCache,
			"adversarial-non-strict-null",
			nonStrictFiles,
			false,
		)
		if nonStrictProg.Options().StrictNullChecks != core.TSFalse {
			t.Fatalf("expected strictNullChecks=false in compiler options, got %v", nonStrictProg.Options().StrictNullChecks)
		}
		initialized := make(map[string]int, len(harness.names))
		lintProg := program.NewFromCompiler(nonStrictProg)
		configured := harness.configuredRules(initialized, true)

		diagsAll, result := runPlanWithDemand(t, lintProg, nonStrictDir, nonStrictTargets, configured, rule.EditDemandAll)
		if int(result.LintedFileCount) != len(nonStrictTargets) || len(result.ExecutedRules) != len(harness.names) || len(diagsAll) == 0 {
			t.Fatalf("incomplete strictNullChecks=false execution: files=%d/%d, rules=%d/%d, diagnostics=%d",
				result.LintedFileCount, len(nonStrictTargets), len(result.ExecutedRules), len(harness.names), len(diagsAll))
		}
		for _, name := range harness.names {
			if initialized[name] != len(nonStrictTargets) {
				t.Errorf("rule %q initialized %d times, want %d", name, initialized[name], len(nonStrictTargets))
			}
		}

		assertValidDiagnosticRanges(t, nonStrictRawFiles, diagsAll)
		if fixedPairs := assertAutofixesReparseCleanly(t, nonStrictRawFiles, nonStrictProg.Options(), diagsAll); fixedPairs == 0 {
			t.Fatal("strict_null_checks_off fixture unexpectedly produced 0 autofixes")
		}
		if verifiedSuggestions := assertSuggestionsReparseCleanly(t, nonStrictRawFiles, nonStrictProg.Options(), diagsAll, nil); verifiedSuggestions == 0 {
			t.Fatal("strict_null_checks_off fixture unexpectedly produced 0 verifiable suggestions")
		}

		diagsRepeat, _ := runPlanWithDemand(t, lintProg, nonStrictDir, nonStrictTargets, harness.configuredRules(nil, true), rule.EditDemandAll)
		assertDeterministicDiagnostics(t, "strict_null_checks_off", diagsAll, diagsRepeat)

		diagsNone, _ := runPlanWithDemand(t, lintProg, nonStrictDir, nonStrictTargets, harness.configuredRules(nil, true), rule.EditDemandNone)
		assertEditDemandInvariance(t, "strict_null_checks_off", diagsAll, diagsNone)
	})

	t.Run("source_only_nil_checker", func(t *testing.T) {
		if !slices.ContainsFunc(strictTargets, func(target string) bool { return strings.HasSuffix(target, ".js") }) {
			t.Fatalf("expected at least one .js target file in source-only corpus, got %v", strictTargets)
		}
		sourceOnlyProg := program.NewSourceOnlyFromCompiler(strictCompilerProg)
		initialized := make(map[string]int, len(harness.names))
		probe, verifyProbe := newNilCheckerProbe(strictTargets)
		configuredWithProbe := append(harness.configuredRules(initialized, true), probe)

		diagsAll, result := runPlanWithDemand(t, sourceOnlyProg, strictDir, strictTargets, configuredWithProbe, rule.EditDemandAll)
		verifyProbe(t)
		if int(result.LintedFileCount) != len(strictTargets) || len(diagsAll) == 0 {
			t.Fatalf("incomplete source-only execution: files=%d/%d, diagnostics=%d",
				result.LintedFileCount, len(strictTargets), len(diagsAll))
		}
		for _, name := range harness.names {
			impl := harness.catalog[name]
			if impl.RequiresTypeInfo {
				if initialized[name] != 0 {
					t.Errorf("type-aware rule %q initialized %d times in source-only mode, want 0", name, initialized[name])
				}
			} else if initialized[name] != len(strictTargets) {
				t.Errorf("non-type-aware rule %q initialized %d times in source-only mode, want %d", name, initialized[name], len(strictTargets))
			}
		}
		if !slices.ContainsFunc(diagsAll, func(d rule.RuleDiagnostic) bool {
			return strings.HasSuffix(d.FilePath, ".js") && len(d.Fixes()) > 0
		}) {
			t.Fatal("expected at least one autofixable diagnostic on a .js target in source_only_nil_checker")
		}

		assertValidDiagnosticRanges(t, strictRawFiles, diagsAll)
		if fixedPairs := assertAutofixesReparseCleanly(t, strictRawFiles, strictCompilerProg.Options(), diagsAll); fixedPairs == 0 {
			t.Fatal("source_only_nil_checker fixture unexpectedly produced 0 autofixes")
		}
		if verifiedSuggestions := assertSuggestionsReparseCleanly(t, strictRawFiles, strictCompilerProg.Options(), diagsAll, strictKnownBrokenRemoveVar); verifiedSuggestions == 0 {
			t.Fatal("source_only_nil_checker fixture unexpectedly produced 0 verifiable suggestions")
		}

		diagsRepeat, _ := runPlanWithDemand(t, sourceOnlyProg, strictDir, strictTargets, harness.configuredRules(nil, true), rule.EditDemandAll)
		assertDeterministicDiagnostics(t, "source_only_nil_checker", diagsAll, diagsRepeat)

		diagsNone, _ := runPlanWithDemand(t, sourceOnlyProg, strictDir, strictTargets, harness.configuredRules(nil, true), rule.EditDemandNone)
		assertEditDemandInvariance(t, "source_only_nil_checker", diagsAll, diagsNone)
	})

	t.Run("lsp_syntax_recovery", func(t *testing.T) {
		recoveryFiles := readArchiveSubtree(t, archive, "shared", "recovery")
		recoveryFiles["tsconfig.json"] = strictTSConfig
		recoveryProg, recoveryDir, recoveryRawFiles, recoveryTargets := buildVirtualProgram(
			t,
			harness.parseCache,
			"adversarial-recovery",
			recoveryFiles,
			true,
		)

		t.Run("typed", func(t *testing.T) {
			initialized := make(map[string]int, len(harness.names))
			lintProg := program.NewFromCompiler(recoveryProg)
			configured := harness.configuredRules(initialized, true)

			diagsAll := runSingleFilesWithDemand(lintProg, recoveryDir, recoveryTargets, true, configured, rule.EditDemandAll)
			if len(diagsAll) == 0 {
				t.Fatal("lsp_syntax_recovery/typed unexpectedly produced 0 diagnostics")
			}
			for _, name := range harness.names {
				if initialized[name] != len(recoveryTargets) {
					t.Errorf("rule %q initialized %d times on recovery files, want %d", name, initialized[name], len(recoveryTargets))
				}
			}

			assertValidDiagnosticRanges(t, recoveryRawFiles, diagsAll)

			diagsRepeat := runSingleFilesWithDemand(lintProg, recoveryDir, recoveryTargets, true, harness.configuredRules(nil, true), rule.EditDemandAll)
			assertDeterministicDiagnostics(t, "lsp_syntax_recovery/typed", diagsAll, diagsRepeat)

			diagsNone := runSingleFilesWithDemand(lintProg, recoveryDir, recoveryTargets, true, harness.configuredRules(nil, true), rule.EditDemandNone)
			assertEditDemandInvariance(t, "lsp_syntax_recovery/typed", diagsAll, diagsNone)
		})

		t.Run("source_only", func(t *testing.T) {
			initialized := make(map[string]int, len(harness.names))
			sourceOnlyProg := program.NewSourceOnlyFromCompiler(recoveryProg)
			probe, verifyProbe := newNilCheckerProbe(recoveryTargets)
			configuredWithProbe := append(harness.configuredRules(initialized, true), probe)

			diagsAll := runSingleFilesWithDemand(sourceOnlyProg, recoveryDir, recoveryTargets, false, configuredWithProbe, rule.EditDemandAll)
			verifyProbe(t)
			if len(diagsAll) == 0 {
				t.Fatal("lsp_syntax_recovery/source_only unexpectedly produced 0 diagnostics")
			}
			for _, name := range harness.names {
				impl := harness.catalog[name]
				if impl.RequiresTypeInfo {
					if initialized[name] != 0 {
						t.Errorf("type-aware rule %q initialized %d times on source-only recovery files, want 0", name, initialized[name])
					}
				} else if initialized[name] != len(recoveryTargets) {
					t.Errorf("non-type-aware rule %q initialized %d times on source-only recovery files, want %d", name, initialized[name], len(recoveryTargets))
				}
			}

			assertValidDiagnosticRanges(t, recoveryRawFiles, diagsAll)

			diagsRepeat := runSingleFilesWithDemand(sourceOnlyProg, recoveryDir, recoveryTargets, false, harness.configuredRules(nil, true), rule.EditDemandAll)
			assertDeterministicDiagnostics(t, "lsp_syntax_recovery/source_only", diagsAll, diagsRepeat)

			diagsNone := runSingleFilesWithDemand(sourceOnlyProg, recoveryDir, recoveryTargets, false, harness.configuredRules(nil, true), rule.EditDemandNone)
			assertEditDemandInvariance(t, "lsp_syntax_recovery/source_only", diagsAll, diagsNone)
		})
	})

	t.Run("non_ascii_crlf_comments_parens", func(t *testing.T) {
		utf8Files := readArchiveSubtree(t, archive, "shared", "utf8-crlf")
		if _, ok := utf8Files["utf8_bom_crlf.ts"]; !ok {
			t.Fatal("UTF-8/CRLF fixture archive must include utf8_bom_crlf.ts")
		}
		utf8Files["tsconfig.json"] = strictTSConfig
		for name, content := range utf8Files {
			if strings.HasSuffix(name, ".d.ts") || strings.HasSuffix(name, ".json") {
				continue
			}
			crlf := toCRLF(content)
			if name == "utf8_bom_crlf.ts" {
				crlf = utils.BOM + crlf
			}
			utf8Files[name] = crlf
			if !strings.Contains(crlf, "\r\n") {
				t.Fatalf("UTF-8/CRLF fixture %q does not contain CRLF line endings", name)
			}
			if strings.Contains(strings.ReplaceAll(crlf, "\r\n", ""), "\n") {
				t.Fatalf("UTF-8/CRLF fixture %q contains bare LF line endings", name)
			}
			body := strings.TrimPrefix(crlf, utils.BOM)
			if len(body) == utf8.RuneCountInString(body) {
				t.Fatalf("UTF-8/CRLF fixture %q body contains only ASCII characters", name)
			}
		}

		utf8Prog, utf8Dir, utf8RawFiles, utf8Targets := buildVirtualProgram(
			t,
			harness.parseCache,
			"adversarial-utf8-crlf",
			utf8Files,
			false,
		)
		initialized := make(map[string]int, len(harness.names))
		lintProg := program.NewFromCompiler(utf8Prog)
		configured := harness.configuredRules(initialized, true)

		diagsAll, result := runPlanWithDemand(t, lintProg, utf8Dir, utf8Targets, configured, rule.EditDemandAll)
		if int(result.LintedFileCount) != len(utf8Targets) || len(result.ExecutedRules) != len(harness.names) || len(diagsAll) == 0 {
			t.Fatalf("incomplete UTF-8/CRLF execution: files=%d/%d, rules=%d/%d, diagnostics=%d",
				result.LintedFileCount, len(utf8Targets), len(result.ExecutedRules), len(harness.names), len(diagsAll))
		}
		for _, name := range harness.names {
			if initialized[name] != len(utf8Targets) {
				t.Errorf("rule %q initialized %d times, want %d", name, initialized[name], len(utf8Targets))
			}
		}
		bomFilePath := tspath.ResolvePath(utf8Dir, "utf8_bom_crlf.ts")
		sawBOMDiagnostic := slices.ContainsFunc(diagsAll, func(d rule.RuleDiagnostic) bool {
			return d.RuleName == "unicode-bom" && d.FilePath == bomFilePath
		})
		if !sawBOMDiagnostic {
			t.Fatalf("expected unicode-bom diagnostic on %s", bomFilePath)
		}

		assertValidDiagnosticRanges(t, utf8RawFiles, diagsAll)
		if fixedPairs := assertAutofixesReparseCleanly(t, utf8RawFiles, utf8Prog.Options(), diagsAll); fixedPairs == 0 {
			t.Fatal("non_ascii_crlf_comments_parens fixture unexpectedly produced 0 autofixes")
		}
		if verifiedSuggestions := assertSuggestionsReparseCleanly(t, utf8RawFiles, utf8Prog.Options(), diagsAll, nil); verifiedSuggestions == 0 {
			t.Fatal("non_ascii_crlf_comments_parens fixture unexpectedly produced 0 verifiable suggestions")
		}

		diagsRepeat, _ := runPlanWithDemand(t, lintProg, utf8Dir, utf8Targets, harness.configuredRules(nil, true), rule.EditDemandAll)
		assertDeterministicDiagnostics(t, "non_ascii_crlf_comments_parens", diagsAll, diagsRepeat)

		diagsNone, _ := runPlanWithDemand(t, lintProg, utf8Dir, utf8Targets, harness.configuredRules(nil, true), rule.EditDemandNone)
		assertEditDemandInvariance(t, "non_ascii_crlf_comments_parens", diagsAll, diagsNone)
	})
}
