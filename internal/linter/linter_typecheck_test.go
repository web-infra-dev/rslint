package linter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/diagnostics"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// --- Type-check basic functionality ---

func TestTypeCheck_ReportsSemanticErrors(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true, // typeCheck enabled
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	if len(diagnostics) == 0 {
		t.Fatal("Expected type-check diagnostics, got none")
	}

	found := false
	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			found = true
			if d.Origin != rule.DiagnosticOriginTypeScript {
				t.Errorf("TypeScript diagnostic has origin %v, want DiagnosticOriginTypeScript", d.Origin)
			}
			break
		}
	}
	if !found {
		t.Error("Expected at least one diagnostic with TS prefix")
	}
}

func TestTypeCheck_Disabled_NoSemanticErrors(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		false, // typeCheck disabled
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			t.Errorf("Expected no TS diagnostics when typeCheck=false, got %s", d.RuleName)
		}
	}
}

func TestTypeCheck_RuleNameFormat(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	for _, d := range diagnostics {
		if !strings.HasPrefix(d.RuleName, "TypeScript(") {
			continue
		}
		// TS diagnostics should have format TypeScript(TS{code}) where code is numeric
		if !strings.HasSuffix(d.RuleName, ")") {
			t.Errorf("TS diagnostic rule name missing closing paren: %s", d.RuleName)
		}
		inner := d.RuleName[len("TypeScript(") : len(d.RuleName)-1] // extract "TS1234"
		if !strings.HasPrefix(inner, "TS") {
			t.Errorf("TS diagnostic inner code missing TS prefix: %s", d.RuleName)
		}
		for _, c := range inner[2:] {
			if c < '0' || c > '9' {
				t.Errorf("TS diagnostic rule name has non-numeric code: %s", d.RuleName)
				break
			}
		}
	}
}

func TestTypeCheck_SeverityIsError(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") && d.Severity != rule.SeverityError {
			t.Errorf("Expected TS diagnostic severity=error, got %s for %s", d.Severity, d.RuleName)
		}
	}
}

// --- Type-check with valid code ---

func TestTypeCheck_NoErrorsOnValidCode(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 42;",
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			t.Errorf("Expected no TS diagnostics on valid code, got %s: %s", d.RuleName, d.Message.Description)
		}
	}
}

// --- Type-check coexists with lint rules ---

func TestTypeCheck_CoexistsWithLintRules(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		// Type error: string assigned to number
		"a.ts": "const x: number = 'hello';",
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return noopRule() },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	hasLint := false
	hasTypeCheck := false
	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			hasTypeCheck = true
		} else {
			hasLint = true
		}
	}

	if !hasLint {
		t.Error("Expected lint diagnostics alongside type-check diagnostics")
	}
	if !hasTypeCheck {
		t.Error("Expected type-check diagnostics alongside lint diagnostics")
	}
}

// --- Type-check respects file filtering ---

// Type-check is program-scoped (tsc-aligned) and is NOT constrained by
// allowFiles. allowFiles only narrows lint-rule visit; type errors continue
// to be reported for every file in the program.
func TestTypeCheck_NotConstrainedByAllowFiles(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
		"b.ts": "const y: string = 42;",
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, []string{paths["a.ts"]}, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	gotA, gotB := false, false
	for _, d := range diagnostics {
		if d.FilePath == paths["a.ts"] {
			gotA = true
		}
		if d.FilePath == paths["b.ts"] {
			gotB = true
		}
	}
	if !gotA {
		t.Error("expected type error from a.ts (in allowFiles)")
	}
	if !gotB {
		t.Error("expected type error from b.ts even though it is outside allowFiles (program-scoped tsc-aligned semantics)")
	}
}

// Same idea for allowDirs: program-level type-check is unaffected.
func TestTypeCheck_NotConstrainedByAllowDirs(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"src/a.ts": "const x: number = 'hello';",
		"lib/b.ts": "const y: string = 42;",
	})

	srcDir := tmpDirPath(t, paths, "src/a.ts")
	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, []string{srcDir}, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	gotSrc, gotLib := false, false
	for _, d := range diagnostics {
		if strings.Contains(d.FilePath, "/src/") {
			gotSrc = true
		}
		if strings.Contains(d.FilePath, "/lib/") {
			gotLib = true
		}
	}
	if !gotSrc {
		t.Error("expected type error from src/a.ts (in allowDirs)")
	}
	if !gotLib {
		t.Error("expected type error from lib/b.ts even though outside allowDirs (program-scoped tsc-aligned semantics)")
	}
}

// --- Type-check via RunLinter (top-level) ---

func TestTypeCheck_RunLinter_Integration(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
	})

	var diagnostics []rule.RuleDiagnostic
	_, err := runLinterPositional([]*compiler.Program{program}, true, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	if err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}

	found := false
	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected type-check diagnostics via RunLinter")
	}
}

func TestTypeCheck_RunLinter_DisabledIntegration(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
	})

	var diagnostics []rule.RuleDiagnostic
	_, err := runLinterPositional([]*compiler.Program{program}, true, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		false,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	if err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}

	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			t.Errorf("Expected no TS diagnostics when typeCheck=false, got %s", d.RuleName)
		}
	}
}

// --- Multiple error types ---

func TestTypeCheck_MultipleErrorTypes(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": `
const x: number = 'hello';
const y: string = 42;
const z: boolean = 'true';
`,
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	tsCount := 0
	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			tsCount++
		}
	}
	if tsCount < 3 {
		t.Errorf("Expected at least 3 type errors, got %d", tsCount)
	}
}

// --- Message content ---

func TestTypeCheck_MessageNotEmpty(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			if d.Message.Description == "" {
				t.Errorf("Expected non-empty message for %s", d.RuleName)
			}
		}
	}
}

func TestTypeCheck_MessageContainsAssignability(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	found := false
	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") && strings.Contains(d.Message.Description, "not assignable") {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected type error message to contain 'not assignable'")
	}
}

// --- Range correctness ---

func TestTypeCheck_RangeIsValid(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			if d.Range.Pos() < 0 {
				t.Errorf("Expected non-negative start position, got %d", d.Range.Pos())
			}
			if d.Range.End() <= d.Range.Pos() {
				t.Errorf("Expected end > start, got start=%d end=%d", d.Range.Pos(), d.Range.End())
			}
			if d.SourceFile == nil {
				t.Error("Expected non-nil SourceFile")
			}
		}
	}
}

// --- Edge cases ---

func TestTypeCheck_EmptyFile(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "",
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			t.Errorf("Expected no TS diagnostics on empty file, got %s", d.RuleName)
		}
	}
}

func TestTypeCheck_OnlyComments(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "// just a comment\n/* block comment */",
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			t.Errorf("Expected no TS diagnostics on comments-only file, got %s", d.RuleName)
		}
	}
}

func TestTypeCheck_UndefinedVariable(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "console.log(nonExistentVar);",
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	found := false
	for _, d := range diagnostics {
		// TS2304: Cannot find name 'nonExistentVar'
		if d.RuleName == "TypeScript(TS2304)" {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected TS2304 for undefined variable")
	}
}

func TestTypeCheck_PropertyAccessOnWrongType(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": `
const x: number = 42;
x.foo;
`,
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	found := false
	for _, d := range diagnostics {
		// TS2339: Property 'foo' does not exist on type 'number'
		if d.RuleName == "TypeScript(TS2339)" {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected TS2339 for property access on wrong type")
	}
}

func TestTypeCheck_MultipleFiles(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
		"b.ts": "const y: string = 42;",
		"c.ts": "const z: number = 1;", // valid
	})

	filesWithErrors := make(map[string]bool)
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) {
			if strings.HasPrefix(d.RuleName, "TypeScript(") {
				filesWithErrors[d.FilePath] = true
			}
		}, nil,
		nil,
	)

	if len(filesWithErrors) != 2 {
		t.Errorf("Expected type errors in 2 files, got %d", len(filesWithErrors))
	}
}

// --- flattenDiagnosticMessage ---

func TestTypeCheck_MessageChainIncluded(t *testing.T) {
	// Object type mismatch produces message chains
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": `
interface Foo { a: number; }
const x: Foo = { a: 'hello' };
`,
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	found := false
	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			// Message chain produces multi-line output with indentation
			if strings.Contains(d.Message.Description, "\n") {
				found = true
				break
			}
		}
	}
	if !found {
		// Print actual messages for debugging
		for _, d := range diagnostics {
			if strings.HasPrefix(d.RuleName, "TypeScript(") {
				t.Logf("Diagnostic %s: %q", d.RuleName, d.Message.Description)
			}
		}
		t.Error("Expected multi-line message (message chain) for object type mismatch")
	}
}

func TestTypeCheckDedupeKeyIncludesMessageChainAndRelatedInformation(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{"a.ts": "export const value = 1;"})
	sourceProgram := lintprogram.NewFromCompiler(program)
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["a.ts"]))
	if sourceFile == nil {
		t.Fatal("expected a.ts source file")
	}
	newBase := func() *ast.Diagnostic {
		return ast.NewDiagnostic(
			sourceFile,
			core.NewTextRange(0, 5),
			diagnostics.Type_0_is_not_assignable_to_type_1,
			"Source",
			"Target",
		)
	}
	withChainA := newBase().AddMessageChain(ast.NewCompilerDiagnostic(
		diagnostics.Property_0_is_missing_in_type_1_but_required_in_type_2,
		"first",
		"Source",
		"Target",
	))
	withChainB := newBase().AddMessageChain(ast.NewCompilerDiagnostic(
		diagnostics.Property_0_is_missing_in_type_1_but_required_in_type_2,
		"second",
		"Source",
		"Target",
	))
	if typeCheckDedupeKeyForDiagnostic(sourceProgram, withChainA) == typeCheckDedupeKeyForDiagnostic(sourceProgram, withChainB) {
		t.Fatal("message-chain differences must remain distinct in the dedupe key")
	}

	withRelatedA := newBase().AddRelatedInfo(ast.NewDiagnostic(
		sourceFile,
		core.NewTextRange(7, 12),
		diagnostics.The_expected_type_comes_from_property_0_which_is_declared_here_on_type_1,
		"first",
		"Target",
	))
	withRelatedB := newBase().AddRelatedInfo(ast.NewDiagnostic(
		sourceFile,
		core.NewTextRange(7, 12),
		diagnostics.The_expected_type_comes_from_property_0_which_is_declared_here_on_type_1,
		"second",
		"Target",
	))
	if typeCheckDedupeKeyForDiagnostic(sourceProgram, withRelatedA) == typeCheckDedupeKeyForDiagnostic(sourceProgram, withRelatedB) {
		t.Fatal("related-information differences must remain distinct in the dedupe key")
	}
}

func TestTypeCheckDedupeSurvivorUsesProgramOrder(t *testing.T) {
	key := typeCheckDedupeKey{path: "/repo/shared.ts", code: 2322, pos: 1, end: 2, message: "same"}
	collected := [][]collectedTypeCheckDiagnostic{
		{{key: key, ruleDiagnostic: rule.RuleDiagnostic{FilePath: "/first/shared.ts"}}},
		{{key: key, ruleDiagnostic: rule.RuleDiagnostic{FilePath: "/second/shared.ts"}}},
	}
	var got []rule.RuleDiagnostic
	emitDeduplicatedTypeCheckDiagnostics(collected, func(d rule.RuleDiagnostic) {
		got = append(got, d)
	})
	if len(got) != 1 || got[0].FilePath != "/first/shared.ts" {
		t.Fatalf("expected stable first-Program survivor, got %+v", got)
	}
}

func TestCompleteProgramsPreservesDuplicateInputsAndReusablePlan(t *testing.T) {
	raw, paths := createTestProgramWithFilesAndCompilerOptions(t,
		map[string]string{"source.ts": `export const value: number = "wrong";`}, `{}`)
	first := lintprogram.NewFromCompiler(raw)
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{first, first, lintprogram.NewFromCompiler(raw)},
		TargetsByProgram: [][]string{{paths["source.ts"]}, nil, {paths["source.ts"]}},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{Name: "type-query", RequiresTypeInfo: true, Run: func(ctx rule.RuleContext) rule.RuleListeners {
				return rule.RuleListeners{ast.KindIdentifier: func(node *ast.Node) { ctx.TypeChecker.GetTypeAtLocation(node) }}
			}}}
		},
	})
	for _, mode := range []ProgramExecution{ProgramComplete, ProgramPhases, ProgramComplete} {
		var diagnostics []rule.RuleDiagnostic
		consumer := rule.DiagnosticConsumer{Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }}
		execution, err := prepareLintExecution(RunLinterOptions{
			LintPlan: plan, TypeCheck: true,
			Consumer: consumer,
		}, mode, false)
		if err != nil {
			t.Fatal(err)
		}
		_, typeDiagnostics := execution.run(consumer)
		emitDeduplicatedTypeCheckDiagnostics(typeDiagnostics, consumer.Report)
		if len(diagnostics) != 1 || diagnostics[0].SourceFile != raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["source.ts"])) || len(plan.Programs()) != 3 {
			t.Fatalf("mode %d changed dedupe, source identity, or the reusable input plan: %+v", mode, diagnostics)
		}
	}
}

func TestTypeCheckFilesystemPathIDIsStableAcrossSymlinkAliases(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{"a.ts": "export const value = 1;"})
	sourceProgram := lintprogram.NewFromCompiler(program)
	realPath := paths["a.ts"]
	aliasPath := filepath.Join(filepath.Dir(realPath), "alias.ts")
	if err := os.Symlink(realPath, aliasPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	pathCache := newTypeCheckPathCache(sourceProgram)
	if pathCache.pathID(realPath) != pathCache.pathID(aliasPath) {
		t.Fatalf("expected real and alias paths to share a typecheck identity: real=%q alias=%q", realPath, aliasPath)
	}
}

type caseInsensitiveTypeCheckFS struct {
	vfs.FS
	realPaths map[string]string
}

func (fs *caseInsensitiveTypeCheckFS) CaseSensitivity() tspath.CaseSensitivity {
	return tspath.CaseInsensitive
}
func (fs *caseInsensitiveTypeCheckFS) Realpath(filePath tspath.RootedPath) tspath.RootedPath {
	if realPath := fs.realPaths[tspath.NormalizePath(filePath.AsString())]; realPath != "" {
		return tspath.RootedPathFromAbsolute(realPath)
	}
	return fs.FS.Realpath(filePath)
}

func TestTypeCheckFilesystemPathIDPreservesDistinctCanonicalCase(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	upper := tspath.ResolvePath(dir, "Source.ts")
	lower := tspath.ResolvePath(dir, "source.ts")
	fsys := &caseInsensitiveTypeCheckFS{
		FS: bundled.WrapFS(cachedvfs.From(osvfs.FS())),
		realPaths: map[string]string{
			upper: upper,
			lower: lower,
		},
	}
	host := hostfs.CreateCompilerHost(dir, fsys)
	program, err := hostfs.CreateProgramFromOptionsLenient(true, &core.CompilerOptions{}, nil, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptionsLenient: %v", err)
	}
	pathCache := newTypeCheckPathCache(lintprogram.NewFromCompiler(program))
	if pathCache.pathID(upper) == pathCache.pathID(lower) {
		t.Fatalf("distinct canonical paths must retain exact identity: upper=%q lower=%q", upper, lower)
	}
}

// --- skipFiles filtering ---

// node_modules participation in type-check is governed by typescript-go's
// SkipTypeChecking (skipLibCheck etc.), not by rslint's lint-scope skipFiles.
// When a node_modules file is part of the program and skipLibCheck is off,
// errors there are reported.
func TestTypeCheck_NodeModulesIncludedWhenInProgram(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts":              "const x: number = 'hello';",
		"node_modules/b.ts": "const y: string = 42;",
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, []string{"node_modules"},
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	var aDiags, bDiags int
	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			if strings.Contains(d.FilePath, "node_modules") {
				bDiags++
			} else {
				aDiags++
			}
		}
	}
	if aDiags == 0 {
		t.Error("expected type errors from a.ts")
	}
	if bDiags == 0 {
		t.Error("expected node_modules/b.ts type errors to also be reported (program-scoped tsc-aligned semantics; target exclusions affect lint only)")
	}
}

// --- @ts-expect-error / @ts-ignore ---

func TestTypeCheck_TsExpectErrorSuppresses(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": `
// @ts-expect-error
const x: number = 'hello';
`,
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") && strings.Contains(d.Message.Description, "not assignable") {
			t.Errorf("Expected @ts-expect-error to suppress type error, got: %s", d.Message.Description)
		}
	}
}

func TestTypeCheck_TsIgnoreSuppresses(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": `
// @ts-ignore
const x: number = 'hello';
`,
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") && strings.Contains(d.Message.Description, "not assignable") {
			t.Errorf("Expected @ts-ignore to suppress type error, got: %s", d.Message.Description)
		}
	}
}

func TestTypeCheck_TsExpectErrorUnused(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": `
// @ts-expect-error
const x: number = 42;
`,
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	// TS2578: Unused '@ts-expect-error' directive
	found := false
	for _, d := range diagnostics {
		if d.RuleName == "TypeScript(TS2578)" {
			found = true
			break
		}
	}
	if !found {
		// Print for debugging
		for _, d := range diagnostics {
			t.Logf("Diagnostic: %s: %s", d.RuleName, d.Message.Description)
		}
		t.Error("Expected TS2578 for unused @ts-expect-error directive")
	}
}

// --- No fixes/suggestions on type-check diagnostics ---

func TestTypeCheck_NoFixesOrSuggestions(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			if d.FixesPtr != nil {
				t.Errorf("Expected no fixes on TS diagnostic %s, got %v", d.RuleName, d.FixesPtr)
			}
			if d.Suggestions != nil {
				t.Errorf("Expected no suggestions on TS diagnostic %s, got %v", d.RuleName, d.Suggestions)
			}
		}
	}
}

// --- lintedFileCount correctness ---

func TestTypeCheck_LintedFileCount(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
		"b.ts": "const y: string = 42;",
		"c.ts": "const z = 1;",
	})

	count := runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) {}, nil,
		nil,
	)

	if count != 3 {
		t.Errorf("Expected lintedFileCount=3, got %d", count)
	}
}

func TestTypeCheck_LintedFileCountWithAllowFiles(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
		"b.ts": "const y: string = 42;",
	})

	count := runLinterInCompilerProgram(program, []string{paths["a.ts"]}, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) {}, nil,
		nil,
	)

	if count != 1 {
		t.Errorf("Expected lintedFileCount=1 with allowFiles, got %d", count)
	}
}

// --- SourceFile pointer matches correct file ---

func TestTypeCheck_SourceFileMatchesDiagnosticOrigin(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
		"b.ts": "const y: number = 1;", // valid
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			if d.FilePath != paths["a.ts"] {
				t.Errorf("Expected TS diagnostic from a.ts, got from %s", d.FilePath)
			}
		}
	}
}

// --- Cross-file type errors ---

func TestTypeCheck_CrossFileTypeError(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"lib.ts": "export const value: number = 42;",
		"main.ts": `
import { value } from './lib';
const x: string = value;
`,
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	found := false
	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") && strings.Contains(d.FilePath, "main.ts") {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected cross-file type error in main.ts")
	}
}

// --- Function argument type mismatch (TS2345) ---

func TestTypeCheck_ArgumentTypeMismatch(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": `
function greet(name: string): void {}
greet(123);
`,
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	found := false
	for _, d := range diagnostics {
		// TS2345: Argument of type 'number' is not assignable to parameter of type 'string'
		if d.RuleName == "TypeScript(TS2345)" {
			found = true
			break
		}
	}
	if !found {
		for _, d := range diagnostics {
			t.Logf("Diagnostic: %s: %s", d.RuleName, d.Message.Description)
		}
		t.Error("Expected TS2345 for argument type mismatch")
	}
}

// --- Function return type error ---

func TestTypeCheck_ReturnTypeMismatch(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": `
function getNum(): number {
  return 'hello';
}
`,
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	found := false
	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") && strings.Contains(d.Message.Description, "not assignable") {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected type error for return type mismatch")
	}
}

// --- typeCheck=true with type-safe code: only lint diagnostics ---

func TestTypeCheck_TypeSafeCodeOnlyLintDiagnostics(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 42;",
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return noopRule() },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	hasLint := false
	hasTypeCheck := false
	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			hasTypeCheck = true
		} else {
			hasLint = true
		}
	}

	if !hasLint {
		t.Error("Expected lint diagnostics on type-safe code with noopRule")
	}
	if hasTypeCheck {
		t.Error("Expected no type-check diagnostics on type-safe code")
	}
}

// --- Multiple programs with type-check ---

func TestTypeCheck_MultiplePrograms(t *testing.T) {
	program1, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
	})
	program2, _ := createTestProgramWithFiles(t, map[string]string{
		"b.ts": "const y: string = 42;",
	})

	var mu sync.Mutex
	var diagnostics []rule.RuleDiagnostic
	result, err := runLinterPositional(
		[]*compiler.Program{program1, program2},
		true,
		nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) {
			mu.Lock()
			diagnostics = append(diagnostics, d)
			mu.Unlock()
		}, nil,
		nil,
	)

	if err != nil {
		t.Fatalf("RunLinter error: %v", err)
	}
	if result.LintedFileCount < 2 {
		t.Errorf("Expected lintedFileCount >= 2, got %d", result.LintedFileCount)
	}

	tsCount := 0
	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			tsCount++
		}
	}
	if tsCount < 2 {
		t.Errorf("Expected at least 2 type errors across programs, got %d", tsCount)
	}
}

// --- Range points to correct token ---

func TestTypeCheck_RangePointsToCorrectToken(t *testing.T) {
	code := "const x: number = 'hello';"
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": code,
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			start := d.Range.Pos()
			end := d.Range.End()
			fileText := d.SourceFile.Text()
			if end > len(fileText) {
				t.Errorf("Range end %d exceeds file length %d", end, len(fileText))
				continue
			}
			snippet := fileText[start:end]
			// TS2322 points to the assignment target (variable name), not the value
			if d.RuleName == "TypeScript(TS2322)" {
				if snippet != "x" {
					t.Errorf("Expected TS2322 range to point to 'x', got %q", snippet)
				}
			}
		}
	}
}

// --- No duplicate diagnostics ---

func TestTypeCheck_NoDuplicateDiagnostics(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	type diagKey struct {
		ruleName string
		pos      int
		end      int
		file     string
	}
	seen := make(map[diagKey]bool)
	for _, d := range diagnostics {
		if !strings.HasPrefix(d.RuleName, "TypeScript(") {
			continue
		}
		key := diagKey{
			ruleName: d.RuleName,
			pos:      d.Range.Pos(),
			end:      d.Range.End(),
			file:     d.FilePath,
		}
		if seen[key] {
			t.Errorf("Duplicate diagnostic: %s at %d-%d in %s", d.RuleName, d.Range.Pos(), d.Range.End(), d.FilePath)
		}
		seen[key] = true
	}
}

// --- allowFiles empty slice (non-nil) blocks type-check ---

// Empty allowFiles blocks all lint-rule visits (LintedFileCount=0) but does
// NOT suppress the program-level type-check phase. Type errors are still
// reported, mirroring tsc.
func TestTypeCheck_AllowFilesEmptySliceBlocksLintOnly(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
	})

	var diagnostics []rule.RuleDiagnostic
	count := runLinterInCompilerProgram(program, []string{}, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	if count != 0 {
		t.Errorf("Expected lintedFileCount=0 (lint-rule visits), got %d", count)
	}
	tsCount := 0
	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			tsCount++
		}
	}
	if tsCount == 0 {
		t.Error("expected at least one type-check diagnostic; type-check is program-level and must not be silenced by an empty allowFiles slice")
	}
}

// --- Specific TS2322 error code ---

func TestTypeCheck_TS2322_TypeAssignment(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	found := false
	for _, d := range diagnostics {
		if d.RuleName == "TypeScript(TS2322)" {
			found = true
			break
		}
	}
	if !found {
		for _, d := range diagnostics {
			t.Logf("Diagnostic: %s: %s", d.RuleName, d.Message.Description)
		}
		t.Error("Expected TS2322 for type assignment error")
	}
}

// --- Interface missing required property ---

func TestTypeCheck_MissingProperty(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": `
interface Foo { a: number; b: string; }
const x: Foo = { a: 1 };
`,
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	found := false
	for _, d := range diagnostics {
		// TS2741: Property 'b' is missing in type '{ a: number; }' but required in type 'Foo'
		if strings.HasPrefix(d.RuleName, "TypeScript(") && strings.Contains(d.Message.Description, "missing") {
			found = true
			break
		}
	}
	if !found {
		for _, d := range diagnostics {
			t.Logf("Diagnostic: %s: %s", d.RuleName, d.Message.Description)
		}
		t.Error("Expected type error for missing property")
	}
}

// --- Generic type error ---

func TestTypeCheck_GenericTypeError(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": `
function identity<T>(x: T): T { return x; }
const result: string = identity<number>(42);
`,
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	found := false
	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") && strings.Contains(d.Message.Description, "not assignable") {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected type error for generic type mismatch")
	}
}

// --- Enum type error ---

func TestTypeCheck_EnumTypeMismatch(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": `
enum Color { Red, Green, Blue }
const c: Color = 'red';
`,
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	found := false
	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected type error for enum type mismatch")
	}
}

// --- Tuple type error ---

func TestTypeCheck_TupleTypeMismatch(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": `
const x: [number, string] = [1, 2];
`,
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	found := false
	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected type error for tuple type mismatch")
	}
}

// --- Union type narrowing error ---

func TestTypeCheck_ExcessPropertyCheck(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": `
interface Foo { a: number; }
const x: Foo = { a: 1, b: 2 };
`,
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	found := false
	for _, d := range diagnostics {
		// TS2353 or TS2322: excess property
		if strings.HasPrefix(d.RuleName, "TypeScript(") && (strings.Contains(d.Message.Description, "not assignable") || strings.Contains(d.Message.Description, "does not exist")) {
			found = true
			break
		}
	}
	if !found {
		for _, d := range diagnostics {
			t.Logf("Diagnostic: %s: %s", d.RuleName, d.Message.Description)
		}
		t.Error("Expected type error for excess property")
	}
}

// --- Type-check with JSX ---

func TestTypeCheck_JSXTypeError(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.tsx": `
const x: number = 'hello';
`,
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	found := false
	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected type-check to work on .tsx files")
	}
}

// --- Message.Id should be empty for type-check diagnostics ---

func TestTypeCheck_MessageIdEmpty(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
	})

	var diagnostics []rule.RuleDiagnostic
	runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		nil,
	)

	for _, d := range diagnostics {
		if strings.HasPrefix(d.RuleName, "TypeScript(") && d.Message.Id != "" {
			t.Errorf("Expected empty Message.Id for TS diagnostic, got %q", d.Message.Id)
		}
	}
}

// fileFilter rejecting a file suppresses lint-rule diagnostics and excludes
// the file from LintedFileCount, but does NOT silence type-check
// diagnostics. Type-check is program-scoped and aligned with tsc; the
// per-program filter is a lint-rule concept (config `ignores`,
// multi-config ownership) and must not be re-applied to type errors.
func TestTypeCheck_FileFilterSuppressesLintRulesOnly(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"kept.ts":    "const x: number = 'hello';",
		"ignored.ts": "const y: number = 'world';",
	})

	ignoredPath := paths["ignored.ts"]
	keptPath := paths["kept.ts"]

	var diagnostics []rule.RuleDiagnostic
	count := runLinterInCompilerProgram(program, nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }, nil,
		func(fileName string) bool { return fileName != ignoredPath },
	)

	// Lint-rule visit count excludes the filtered file.
	if count != 1 {
		t.Errorf("LintedFileCount = %d, want 1 (filter applies to lint phase)", count)
	}

	// Both files contribute type errors — the filter is lint-only.
	var keptDiags, ignoredDiags int
	for _, d := range diagnostics {
		if !strings.HasPrefix(d.RuleName, "TypeScript(") {
			continue
		}
		switch d.FilePath {
		case keptPath:
			keptDiags++
		case ignoredPath:
			ignoredDiags++
		}
	}
	if keptDiags == 0 {
		t.Error("expected kept.ts to produce TS diagnostics")
	}
	if ignoredDiags == 0 {
		t.Error("expected ignored.ts to STILL produce TS diagnostics — type-check is not gated by per-program filter")
	}
}

// Parallel scenario: even when every program has a reject-all filter, the
// type-check phase runs on each program. Lint-rule visits collapse to zero,
// but type errors are still surfaced.
func TestTypeCheck_FileFilterDoesNotMaskTypeChecksAcrossPrograms(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const x: number = 'hello';",
		"b.ts": "const y: number = 'world';",
	})

	rejectAll := func(string) bool { return false }

	var diagCount int
	var mu sync.Mutex
	result, err := runLinterPositional(
		[]*compiler.Program{program},
		true,
		nil, nil, legacyDefaultExcludedPathSubstrings,
		func(sf *ast.SourceFile) []rule.ConfiguredRule { return nil },
		true,
		func(d rule.RuleDiagnostic) {
			mu.Lock()
			defer mu.Unlock()
			if strings.HasPrefix(d.RuleName, "TypeScript(") {
				diagCount++
			}
		},
		nil,
		[]func(string) bool{rejectAll},
	)
	if err != nil {
		t.Fatalf("RunLinter: %v", err)
	}
	if result.LintedFileCount != 0 {
		t.Errorf("LintedFileCount = %d, want 0 (filter rejects all → no lint visits)", result.LintedFileCount)
	}
	if diagCount < 2 {
		t.Errorf("expected at least 2 type-check diagnostics (a.ts + b.ts), got %d", diagCount)
	}
	_ = paths["a.ts"]
	_ = paths["b.ts"]
}

func TestTypeCheckRunsBeforeNativeLintRules(t *testing.T) {
	type diagEntry struct {
		rule string
		line int
	}
	collect := func(t *testing.T, code string, mode ProgramExecution, singleThreaded bool, nativeRule *rule.ConfiguredRule) ([]diagEntry, []string) {
		t.Helper()
		raw, paths := createTestProgramWithFilesAndCompilerOptions(
			t,
			map[string]string{"review.ts": code},
			`{"target":"ES2022","module":"ESNext","strict":true,"noEmit":true,"skipLibCheck":true}`,
		)
		prog := lintprogram.NewFromCompiler(raw)
		var mu sync.Mutex
		var diags []rule.RuleDiagnostic
		consumer := rule.DiagnosticConsumer{
			Report: func(d rule.RuleDiagnostic) {
				mu.Lock()
				diags = append(diags, d)
				mu.Unlock()
			},
		}
		opts := RunLinterOptions{
			SingleThreaded: singleThreaded,
			TypeCheck:      true,
			Consumer:       consumer,
		}
		if nativeRule == nil {
			opts.TypeCheckOnlyPrograms = []*lintprogram.Program{prog}
		} else {
			opts.LintPlan = mustPrepareLintPlan(t, PrepareLintPlanOptions{
				Programs:         []*lintprogram.Program{prog},
				TargetsByProgram: [][]string{{paths["review.ts"]}},
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{*nativeRule}
				},
			})
		}
		execution, err := prepareLintExecution(opts, mode, false)
		if err != nil {
			t.Fatalf("prepareLintExecution: %v", err)
		}
		_, typeDiagnostics := execution.run(consumer)
		emitDeduplicatedTypeCheckDiagnostics(typeDiagnostics, consumer.Report)

		var tsEntries []diagEntry
		var order []string
		for _, d := range diags {
			order = append(order, d.RuleName)
			if !strings.HasPrefix(d.RuleName, "TypeScript(") {
				continue
			}
			line, _ := scanner.GetECMALineAndUTF16CharacterOfPosition(d.SourceFile, d.Range.Pos())
			tsEntries = append(tsEntries, diagEntry{rule: d.RuleName, line: line + 1})
		}
		return tsEntries, order
	}

	// Rule that queries only later calls / callees, mimicking selective rule
	// optimizations (e.g. skipping literal calls like handle("ready") and
	// querying only later send(...) or chained getCallback()(...) calls).
	selectiveCallRule := rule.ConfiguredRule{
		Name:             "test/selective-call-query",
		RequiresTypeInfo: true,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			return rule.RuleListeners{
				ast.KindCallExpression: func(node *ast.Node) {
					call := node.AsCallExpression()
					if call.Expression != nil && call.Expression.Kind == ast.KindIdentifier && call.Expression.AsIdentifier().Text == "send" {
						_ = ctx.TypeChecker.GetResolvedSignature(node)
						_ = ctx.TypeChecker.GetTypeAtLocation(node)
						ctx.ReportNode(node, rule.RuleMessage{Id: "call", Description: "send call"})
						return
					}
					if call.Expression != nil && call.Expression.Kind == ast.KindCallExpression {
						_ = ctx.TypeChecker.GetTypeAtLocation(call.Expression)
						ctx.ReportNode(node, rule.RuleMessage{Id: "call", Description: "chained call"})
					}
				},
			}
		},
	}

	fixtures := []struct {
		name           string
		code           string
		wantTS         []diagEntry
		wantNativeRule string
	}{
		{
			name: "later @ts-expect-error does not hide earlier recursive default TS2589",
			code: `export {};
interface Link { value: Link }
type Value<T> = T extends { value: infer V } ? Value<V> : T;
declare function make<T>(): T;
function handle(payload = make<Value<Link>>()) { void payload; }
handle("ready");
declare function send<T>(event: "ready"): void;
// @ts-expect-error
send<Value<Link>>("typo");
`,
			wantTS:         []diagEntry{{rule: "TypeScript(TS2589)", line: 5}},
			wantNativeRule: "test/selective-call-query",
		},
		{
			name: "directive on recursive default itself stays clean without shifting TS2589",
			code: `export {};
interface Link { value: Link }
type Value<T> = T extends { value: infer V } ? Value<V> : T;
declare function make<T>(): T;
// @ts-expect-error
function handle(payload = make<Value<Link>>()) { void payload; }
handle("ready");
declare function send<T>(event: "ready"): void;
send<Value<Link>>("ready");
`,
			wantTS:         nil,
			wantNativeRule: "test/selective-call-query",
		},
		{
			name: "chained callback callee lookup preserves TS2589 and unrelated TS2322",
			code: `export {};
interface Link { value: Link }
type Value<T> = T extends { value: infer V } ? Value<V> : T;
declare function make<T>(): T;
function withDefault(a = make<Value<Link>>()) { void a; }
withDefault.call(null, "ready");
declare function getCallback(): Value<Link>;
declare const eventName: string;
getCallback()(eventName);
const count: number = "bad";
export { count };
`,
			wantTS: []diagEntry{
				{rule: "TypeScript(TS2589)", line: 5},
				{rule: "TypeScript(TS2322)", line: 10},
			},
			wantNativeRule: "test/selective-call-query",
		},
	}

	for _, tc := range fixtures {
		t.Run(tc.name, func(t *testing.T) {
			baselineTS, _ := collect(t, tc.code, ProgramPhases, true, nil)
			if len(baselineTS) != len(tc.wantTS) {
				t.Fatalf("type-check-only baseline = %+v, want %+v", baselineTS, tc.wantTS)
			}
			for i := range tc.wantTS {
				if baselineTS[i] != tc.wantTS[i] {
					t.Fatalf("type-check-only baseline[%d] = %+v, want %+v", i, baselineTS[i], tc.wantTS[i])
				}
			}

			// Verify planless TypeCheckOnlyPrograms works identically in ProgramComplete too.
			for _, singleThreaded := range []bool{true, false} {
				completeOnlyTS, _ := collect(t, tc.code, ProgramComplete, singleThreaded, nil)
				if len(completeOnlyTS) != len(baselineTS) {
					t.Fatalf("type-check-only ProgramComplete singleThreaded=%t: TS diagnostics = %+v, want %+v", singleThreaded, completeOnlyTS, baselineTS)
				}
				for i := range baselineTS {
					if completeOnlyTS[i] != baselineTS[i] {
						t.Fatalf("type-check-only ProgramComplete singleThreaded=%t: TS diagnostics[%d] = %+v, want %+v", singleThreaded, i, completeOnlyTS[i], baselineTS[i])
					}
				}
			}

			for _, mode := range []ProgramExecution{ProgramPhases, ProgramComplete} {
				for _, singleThreaded := range []bool{true, false} {
					gotTS, order := collect(t, tc.code, mode, singleThreaded, &selectiveCallRule)
					if len(gotTS) != len(baselineTS) {
						t.Fatalf("mode=%d singleThreaded=%t: TS diagnostics = %+v, want %+v", mode, singleThreaded, gotTS, baselineTS)
					}
					for i := range baselineTS {
						if gotTS[i] != baselineTS[i] {
							t.Fatalf("mode=%d singleThreaded=%t: TS diagnostics[%d] = %+v, want %+v", mode, singleThreaded, i, gotTS[i], baselineTS[i])
						}
					}
					// Native reports must still be published before TypeScript diagnostics.
					seenTS := false
					seenNative := false
					for _, name := range order {
						if strings.HasPrefix(name, "TypeScript(") {
							seenTS = true
						} else {
							if seenTS {
								t.Fatalf("mode=%d singleThreaded=%t: native diagnostic %q published after TypeScript diagnostics: %v", mode, singleThreaded, name, order)
							}
							if name == tc.wantNativeRule {
								seenNative = true
							}
						}
					}
					if !seenNative {
						t.Fatalf("mode=%d singleThreaded=%t: expected native rule %q to run, order=%v", mode, singleThreaded, tc.wantNativeRule, order)
					}
				}
			}
		})
	}
}

func TestTypeCheckReusedLintPlanPreservesDiagnosticsAfterNoCheckRuleQueries(t *testing.T) {
	const (
		errorCode   = "export const count: number = \"bad\";\n"
		queriesCode = `// @ts-nocheck
export {};
interface Link { value: Link }
type Value<T> = T extends { value: infer V } ? Value<V> : T;
declare function getCallback(): Value<Link>;
declare const eventName: string;
getCallback()(eventName);
`
	)

	// Rule mimicking @typescript-eslint/no-unsafe-argument querying the callee
	// return type on a @ts-nocheck file, which leaves a file-less TS2589 in the
	// shared checker's GlobalDiagnostics during the first RunLinter pass.
	calleeQueryRule := rule.ConfiguredRule{
		Name:             "test/no-check-callee-query",
		RequiresTypeInfo: true,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			return rule.RuleListeners{
				ast.KindCallExpression: func(node *ast.Node) {
					call := node.AsCallExpression()
					if call.Expression != nil && call.Expression.Kind == ast.KindCallExpression {
						_ = ctx.TypeChecker.GetTypeAtLocation(call.Expression)
					}
				},
			}
		},
	}

	for _, singleThreaded := range []bool{true, false} {
		t.Run(func() string {
			if singleThreaded {
				return "single-threaded"
			}
			return "parallel"
		}(), func(t *testing.T) {
			raw, paths := createTestProgramWithFilesAndCompilerOptions(
				t,
				map[string]string{
					"error.ts":   errorCode,
					"queries.ts": queriesCode,
				},
				`{"target":"ES2022","module":"ESNext","strict":true,"noEmit":true,"skipLibCheck":true}`,
			)
			prog := lintprogram.NewFromCompiler(raw)
			plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
				Programs:         []*lintprogram.Program{prog},
				TargetsByProgram: [][]string{{paths["error.ts"], paths["queries.ts"]}},
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{calleeQueryRule}
				},
			})

			runOnce := func() []rule.RuleDiagnostic {
				var mu sync.Mutex
				var diags []rule.RuleDiagnostic
				_, err := RunLinter(RunLinterOptions{
					LintPlan:       plan,
					SingleThreaded: singleThreaded,
					TypeCheck:      true,
					Consumer: rule.DiagnosticConsumer{
						Report: func(d rule.RuleDiagnostic) {
							mu.Lock()
							diags = append(diags, d)
							mu.Unlock()
						},
					},
				})
				if err != nil {
					t.Fatalf("RunLinter: %v", err)
				}
				return diags
			}
			hasErrorTS2322 := func(diags []rule.RuleDiagnostic) bool {
				for _, d := range diags {
					if d.RuleName == "TypeScript(TS2322)" && d.FilePath == paths["error.ts"] {
						return true
					}
				}
				return false
			}

			first := runOnce()
			if !hasErrorTS2322(first) {
				t.Fatalf("first RunLinter call missing TypeScript(TS2322) in error.ts; got %+v", first)
			}

			// Verify precondition: the first run's lint query on @ts-nocheck
			// queries.ts left a file-less TS2589 in GlobalDiagnostics.
			var hasFilelessTS2589 bool
			for _, d := range prog.CompilerQueries().Diagnostics(context.Background(), lintprogram.GlobalDiagnostics, nil) {
				if d.File() == nil && d.Code() == 2589 {
					hasFilelessTS2589 = true
					break
				}
			}
			if !hasFilelessTS2589 {
				t.Fatal("precondition failed: expected file-less TS2589 in GlobalDiagnostics after first RunLinter pass")
			}

			second := runOnce()
			if !hasErrorTS2322(second) {
				t.Fatalf("second RunLinter call reusing LintPlan dropped TypeScript(TS2322) in error.ts; got %+v", second)
			}
		})
	}
}

type typeCheckCountingRealpathFS struct {
	vfs.FS
	realpathCalls atomic.Int32
}

func (fs *typeCheckCountingRealpathFS) Realpath(filePath tspath.RootedPath) tspath.RootedPath {
	fs.realpathCalls.Add(1)
	return fs.FS.Realpath(filePath)
}

func TestFlattenDiagnosticMessagesParity(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "export const value = 1;\nexport const other = 2;\n",
	})
	sourceProgram := lintprogram.NewFromCompiler(program)
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["a.ts"]))
	if sourceFile == nil {
		t.Fatal("expected a.ts source file")
	}

	newBase := func() *ast.Diagnostic {
		return ast.NewDiagnostic(
			sourceFile,
			core.NewTextRange(0, 6),
			diagnostics.Type_0_is_not_assignable_to_type_1,
			"Source",
			"Target",
		)
	}

	plain := newBase()
	withChain := newBase().AddMessageChain(ast.NewCompilerDiagnostic(
		diagnostics.Property_0_is_missing_in_type_1_but_required_in_type_2,
		"prop",
		"Source",
		"Target",
	))
	withFilelessRelated := newBase().AddRelatedInfo(ast.NewCompilerDiagnostic(
		diagnostics.Property_0_is_missing_in_type_1_but_required_in_type_2,
		"prop",
		"Source",
		"Target",
	))
	withRelated := newBase().AddRelatedInfo(ast.NewDiagnostic(
		sourceFile,
		core.NewTextRange(24, 30),
		diagnostics.The_expected_type_comes_from_property_0_which_is_declared_here_on_type_1,
		"prop",
		"Target",
	))

	for _, tc := range []struct {
		name           string
		diag           *ast.Diagnostic
		overrideIDPath string
	}{
		{name: "plain", diag: plain},
		{name: "chain only", diag: withChain},
		{name: "fileless related", diag: withFilelessRelated},
		{name: "same-path related", diag: withRelated},
		{name: "diverging-path related", diag: withRelated, overrideIDPath: "/canonical/alias/a.ts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pathCache := newTypeCheckPathCache(sourceProgram)
			idPathFn := func(file *ast.SourceFile) string {
				if tc.overrideIDPath != "" {
					return tc.overrideIDPath
				}
				return pathCache.pathID(file.FileName().AsString())
			}
			referenceFlatten := func(d *ast.Diagnostic, relatedPath func(*ast.SourceFile) string) string {
				base := flattenDiagnosticBase(d)
				var b strings.Builder
				hasFileRelated := false
				for _, related := range d.RelatedInformation() {
					if related.File() != nil {
						if !hasFileRelated {
							hasFileRelated = true
							b.WriteString(base)
						}
						line, _ := scanner.GetECMALineAndUTF16CharacterOfPosition(related.File(), related.Pos())
						fmt.Fprintf(&b, "\n  %s:%d: %s", relatedPath(related.File()), line+1, related.String())
					}
				}
				if !hasFileRelated {
					return base
				}
				return b.String()
			}
			gotDisplay, gotIdentity := flattenDiagnosticMessages(tc.diag, idPathFn)
			wantDisplay := referenceFlatten(tc.diag, func(file *ast.SourceFile) string {
				return file.FileName().AsString()
			})
			wantIdentity := referenceFlatten(tc.diag, idPathFn)
			if gotDisplay != wantDisplay {
				t.Errorf("display mismatch:\ngot:  %q\nwant: %q", gotDisplay, wantDisplay)
			}
			if gotIdentity != wantIdentity {
				t.Errorf("identity mismatch:\ngot:  %q\nwant: %q", gotIdentity, wantIdentity)
			}
		})
	}
}

func TestTypeCheckPathCacheDeduplicatesRealpathCalls(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	filePath := tspath.ResolvePath(dir, "errors.ts")
	var src strings.Builder
	for i := range 20 {
		src.WriteString("export const v")
		src.WriteByte('a' + byte(i))
		src.WriteString(": number = 'bad';\n")
	}
	if err := os.WriteFile(filePath, []byte(src.String()), 0o644); err != nil {
		t.Fatalf("write errors.ts: %v", err)
	}

	countingFS := &typeCheckCountingRealpathFS{FS: bundled.WrapFS(cachedvfs.From(osvfs.FS()))}
	host := hostfs.CreateCompilerHost(dir, countingFS)
	prog, err := hostfs.CreateProgramFromOptionsLenient(true, &core.CompilerOptions{SkipLibCheck: core.TSTrue}, []string{filePath}, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptionsLenient: %v", err)
	}
	sourceProg := lintprogram.NewFromCompiler(prog)

	// Reset counter after program creation so we count only typecheck path lookups.
	countingFS.realpathCalls.Store(0)
	collected := runTypeCheckForProgramWithWorkers(context.Background(), sourceProg, true, 0)
	if len(collected) < 20 {
		t.Fatalf("collected %d diagnostics, want >= 20", len(collected))
	}
	if calls := countingFS.realpathCalls.Load(); calls != 1 {
		t.Fatalf("VFS.Realpath called %d times across %d diagnostics in one file, want 1", calls, len(collected))
	}
}

func TestRunTypeCheckAcrossPrograms_RespectsContextCancellationAndNilCtx(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	filePath := tspath.ResolvePath(dir, "err.ts")
	if err := os.WriteFile(filePath, []byte("export const x: number = 'bad';\n"), 0o644); err != nil {
		t.Fatalf("write err.ts: %v", err)
	}

	makeProgram := func() *lintprogram.Program {
		t.Helper()
		fs := bundled.WrapFS(osvfs.FS())
		host := hostfs.CreateCompilerHost(dir, fs)
		raw, err := hostfs.CreateProgramFromOptionsLenient(true, &core.CompilerOptions{SkipLibCheck: core.TSTrue}, []string{filePath}, host)
		if err != nil {
			t.Fatalf("CreateProgramFromOptionsLenient: %v", err)
		}
		return lintprogram.NewFromCompiler(raw)
	}

	// Pre-canceled context skips type checking in both single-threaded and parallel modes.
	for _, singleThreaded := range []bool{true, false} {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		collected := runTypeCheckAcrossPrograms(typeCheckRequest{
			Ctx:            ctx,
			Programs:       []*lintprogram.Program{makeProgram(), makeProgram()},
			SingleThreaded: singleThreaded,
			ProjectSources: true,
		})
		for i, diags := range collected {
			if len(diags) != 0 {
				t.Fatalf("singleThreaded=%v program[%d] returned %d diagnostics under canceled ctx, want 0", singleThreaded, i, len(diags))
			}
		}
	}

	// Nil context defaults cleanly to context.Background() and reports the type error.
	collected := runTypeCheckAcrossPrograms(typeCheckRequest{
		Ctx:            nil,
		Programs:       []*lintprogram.Program{makeProgram()},
		SingleThreaded: true,
		ProjectSources: true,
	})
	if len(collected) != 1 || len(collected[0]) == 0 {
		t.Fatalf("nil ctx runTypeCheckAcrossPrograms returned %v, want type error diagnostics", collected)
	}
}

func typeCheckDedupeKeyForDiagnostic(prog *lintprogram.Program, d *ast.Diagnostic) typeCheckDedupeKey {
	pathCache := newTypeCheckPathCache(prog)
	_, identityMessage := flattenDiagnosticMessages(d, func(file *ast.SourceFile) string {
		return pathCache.pathID(file.FileName().AsString())
	})
	loc := d.Loc()
	return typeCheckDedupeKey{
		path:    pathCache.pathID(d.File().FileName().AsString()),
		code:    d.Code(),
		pos:     loc.Pos(),
		end:     loc.End(),
		message: identityMessage,
	}
}
