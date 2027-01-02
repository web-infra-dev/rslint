package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
)

// LintPlan is the immutable lint execution plan shared by native rule
// execution and host-side consumers such as third-party plugin dispatch. It
// preserves the selected files per Program, including syntax-error and
// zero-rule files needed for LintedFileCount, while resolving each eligible
// file's complete rule set exactly once.
type LintPlan struct {
	programs                  []ProgramPlan
	syntacticDiagnosticGroups []syntacticDiagnosticGroup
}

// NewLintPlan wraps pre-built ProgramPlans into a LintPlan with no recorded
// syntactic diagnostics. Unlike PrepareLintPlan, it does not validate Programs
// or clone programs; it is intended for synthetic plans in tests and callers
// that construct ProgramPlans directly.
func NewLintPlan(programs []ProgramPlan) *LintPlan {
	return &LintPlan{programs: programs}
}

// Programs returns the ordered ProgramPlan slice owned by this plan. Callers
// must treat the returned slice and its rule sets as read-only during execution.
func (p *LintPlan) Programs() []ProgramPlan {
	if p == nil {
		return nil
	}
	return p.programs
}

// ProgramPlan freezes one Program's selected lint targets and resolved rule sets.
type ProgramPlan struct {
	Program *program.Program
	Files   []FilePlan
	// RulesBeforeCheckerFilter is populated only when
	// PrepareLintPlanOptions.RetainRulesBeforeCheckerFilter is set, and its
	// entry at fileIndex is non-nil only when the checker gate dropped at least
	// one type-aware rule for that file.
	RulesBeforeCheckerFilter [][]rule.ConfiguredRule
}

// FilePlan freezes one AST generation, its shared prepared rule set, and
// checker policy as a coherent execution unit. Parallel slices would allow
// these decisions to drift by index across plan reuse.
type FilePlan struct {
	File           *ast.SourceFile
	Rules          *PreparedRuleSet
	HasTypeChecker bool
	SyntaxError    bool
}

type lintPlanFileRef struct {
	programIndex int
	fileIndex    int
}

// syntacticDiagnosticGroup freezes the diagnostics for one malformed target.
// Keeping this sparse plan-level fact out of FilePlan preserves the hot
// execution unit's file/rule locality without querying a Program twice.
type syntacticDiagnosticGroup struct {
	programIndex int
	diagnostics  []rule.RuleDiagnostic
}

type syntacticDiagnosticKey struct {
	path     string
	ruleName string
	pos      int
	end      int
}

// PrepareLintPlan collects target files and resolves their configured rules.
// Rule resolution uses at most GOMAXPROCS workers unless SingleThreaded is set;
// GetRulesForFile must therefore support concurrent calls whenever
// SingleThreaded is false. Every target must resolve in its corresponding
// Program; the complete binding is validated before rule resolution begins.
func PrepareLintPlan(opts PrepareLintPlanOptions) (*LintPlan, error) {
	return PrepareLintPlanContext(context.Background(), opts)
}

// PrepareLintPlanContext is PrepareLintPlan with caller-owned cancellation.
// The returned plan is either a complete immutable generation or an error;
// partially resolved plans are never published. A parallel worker's abnormal
// exit is re-raised after every worker joins (using ErrPlanWorkerAborted if it
// exited without a panic value, e.g. runtime.Goexit) and takes precedence over
// caller cancellation.
func PrepareLintPlanContext(ctx context.Context, opts PrepareLintPlanOptions) (*LintPlan, error) {
	if ctx == nil {
		return nil, errors.New("linter: context must not be nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(opts.TargetsByProgram) != len(opts.Programs) {
		return nil, ErrTargetsByProgramLength
	}
	// Validate the complete ordered input before rule resolution can produce
	// side effects for an earlier Program.
	if err := validatePrograms(opts.Programs); err != nil {
		return nil, err
	}
	if opts.GetRulesForFile == nil {
		return nil, ErrNilRuleHandler
	}
	plan := &LintPlan{programs: make([]ProgramPlan, len(opts.Programs))}
	totalFiles := 0
	for programIndex := range opts.Programs {
		files, err := resolveExactProgramFiles(opts.Programs[programIndex], opts.TargetsByProgram[programIndex])
		if err != nil {
			return nil, fmt.Errorf("linter: Program index %d: %w", programIndex, err)
		}
		plan.programs[programIndex] = programPlanFromFiles(opts.Programs[programIndex], files)
		if opts.RetainRulesBeforeCheckerFilter {
			plan.programs[programIndex].RulesBeforeCheckerFilter = make([][]rule.ConfiguredRule, len(files))
		}
		totalFiles += len(plan.programs[programIndex].Files)
	}

	refs := make([]lintPlanFileRef, 0, totalFiles)
	for programIndex, programPlan := range plan.programs {
		for fileIndex := range programPlan.Files {
			refs = append(refs, lintPlanFileRef{
				programIndex: programIndex,
				fileIndex:    fileIndex,
			})
		}
	}

	var ruleSets ruleSetBuilder
	resolve := func(resolveCtx context.Context, ref lintPlanFileRef) []rule.RuleDiagnostic {
		if resolveCtx.Err() != nil {
			return nil
		}
		programPlan := &plan.programs[ref.programIndex]
		return resolveProgramPlanFile(
			programPlan.Program,
			opts.GetRulesForFile,
			programPlan,
			ref.fileIndex,
			resolveCtx,
			&ruleSets,
		)
	}

	workerCount := min(runtime.GOMAXPROCS(0), len(refs))
	if opts.SingleThreaded || workerCount < 2 {
		for _, ref := range refs {
			if diagnostics := resolve(ctx, ref); len(diagnostics) > 0 {
				plan.syntacticDiagnosticGroups = append(
					plan.syntacticDiagnosticGroups,
					syntacticDiagnosticGroup{
						programIndex: ref.programIndex,
						diagnostics:  diagnostics,
					},
				)
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return plan, nil
	}

	type indexedSyntaxGroup struct {
		refIndex int
		group    syntacticDiagnosticGroup
	}
	workerCtx, cancelWorkers := context.WithCancel(ctx)
	defer cancelWorkers()
	groupsByWorker := make([][]indexedSyntaxGroup, workerCount)
	var (
		nextRef    atomic.Int64
		panicOnce  sync.Once
		panicked   bool
		panicValue any
	)
	work := core.NewWorkGroup(0)
	for worker := range workerCount {
		workerIndex := worker
		work.Queue(func() {
			completed := false
			defer func() {
				if completed {
					return
				}
				recovered := recover()
				if recovered == nil {
					recovered = ErrPlanWorkerAborted
				}
				panicOnce.Do(func() {
					panicked = true
					panicValue = recovered
					cancelWorkers()
				})
			}()
			var groups []indexedSyntaxGroup
			for workerCtx.Err() == nil {
				refIndex := int(nextRef.Add(1) - 1)
				if refIndex >= len(refs) {
					break
				}
				ref := refs[refIndex]
				diagnostics := resolve(workerCtx, ref)
				if len(diagnostics) > 0 {
					groups = append(groups, indexedSyntaxGroup{
						refIndex: refIndex,
						group: syntacticDiagnosticGroup{
							programIndex: ref.programIndex,
							diagnostics:  diagnostics,
						},
					})
				}
			}
			groupsByWorker[workerIndex] = groups
			completed = true
		})
	}
	work.RunAndWait()
	if panicked {
		panic(panicValue)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	groupCount := 0
	for _, groups := range groupsByWorker {
		groupCount += len(groups)
	}
	if groupCount > 0 {
		ordered := make([]indexedSyntaxGroup, 0, groupCount)
		for _, groups := range groupsByWorker {
			ordered = append(ordered, groups...)
		}
		slices.SortFunc(ordered, func(a, b indexedSyntaxGroup) int {
			return cmp.Compare(a.refIndex, b.refIndex)
		})
		plan.syntacticDiagnosticGroups = make([]syntacticDiagnosticGroup, groupCount)
		for i, item := range ordered {
			plan.syntacticDiagnosticGroups[i] = item.group
		}
	}
	return plan, nil
}

func programPlanFromFiles(sourceProgram *program.Program, files []*ast.SourceFile) ProgramPlan {
	filePlans := make([]FilePlan, len(files))
	for index, file := range files {
		filePlans[index].File = file
	}
	return ProgramPlan{
		Program: sourceProgram,
		Files:   filePlans,
	}
}

func resolveProgramPlanFile(
	sourceProgram *program.Program,
	getRulesForFile RuleHandler,
	plan *ProgramPlan,
	fileIndex int,
	ctx context.Context,
	ruleSets *ruleSetBuilder,
) []rule.RuleDiagnostic {
	filePlan := &plan.Files[fileIndex]
	file := filePlan.File
	diagnostics := collectFileSyntacticDiagnostics(ctx, sourceProgram, file)
	if len(diagnostics) > 0 {
		filePlan.SyntaxError = true
		return diagnostics
	}
	if ctx.Err() != nil {
		return nil
	}
	rules := getRulesForFile(file)
	// Program capability is the only checker gate at this boundary. Callers with
	// a narrower request policy, such as LSP HasTypeInfo=false, filter the
	// configured rule set before planning without inspecting Program adapters.
	filePlan.HasTypeChecker = sourceProgram.CanProvideTypeChecker(file)
	filePlan.Rules = ruleSets.prepare(rules, filePlan.HasTypeChecker)
	if plan.RulesBeforeCheckerFilter != nil && !filePlan.HasTypeChecker && len(rules) > 0 &&
		(filePlan.Rules == nil || len(filePlan.Rules.All) != len(rules)) {
		plan.RulesBeforeCheckerFilter[fileIndex] = rules
	}
	return nil
}

// SyntacticDiagnostics returns diagnostics frozen by this plan. Project-backed
// Programs may be omitted when the caller's program-diagnostics phase reports
// the same syntax failures.
func (p *LintPlan) SyntacticDiagnostics(programDiagnosticsIncluded bool) []rule.RuleDiagnostic {
	if p == nil || len(p.syntacticDiagnosticGroups) == 0 {
		return nil
	}
	seen := make(map[syntacticDiagnosticKey]struct{})
	var diagnostics []rule.RuleDiagnostic
	for _, group := range p.syntacticDiagnosticGroups {
		programPlan := p.programs[group.programIndex]
		if programDiagnosticsIncluded && programPlan.Program.CanProvideProgramDiagnostics() {
			continue
		}
		for _, diagnostic := range group.diagnostics {
			key := syntacticDiagnosticKey{
				path:     diagnostic.FilePath,
				ruleName: diagnostic.RuleName,
				pos:      diagnostic.Range.Pos(),
				end:      diagnostic.Range.End(),
			}
			if _, duplicate := seen[key]; duplicate {
				continue
			}
			seen[key] = struct{}{}
			diagnostics = append(diagnostics, diagnostic)
		}
	}
	return diagnostics
}

// HasSyntacticDiagnostics reports whether any exact target has a syntax error,
// independently of which diagnostic producer will present it.
func (p *LintPlan) HasSyntacticDiagnostics() bool {
	return p != nil && len(p.syntacticDiagnosticGroups) > 0
}

// FileCount returns the total number of planned target files across all Programs.
func (p *LintPlan) FileCount() int {
	if p == nil {
		return 0
	}
	fileCount := 0
	for _, programPlan := range p.programs {
		fileCount += len(programPlan.Files)
	}
	return fileCount
}

func resolveExactProgramFiles(sourceProgram *program.Program, targets []string) ([]*ast.SourceFile, error) {
	// Exact target plans commonly select a Program's complete universe in the
	// same stable order. Preserve the Program-owned slice when selection makes
	// no change, avoiding a map and pointer-slice allocation without inspecting
	// how the Program was constructed.
	files := sourceProgram.SourceFiles()
	if len(targets) == len(files) {
		exact := true
		for fileIndex, target := range targets {
			file := sourceProgram.GetSourceFile(target)
			if file == nil {
				return nil, fmt.Errorf("%w: %q", ErrTargetNotInProgram, target)
			}
			if file != files[fileIndex] {
				exact = false
				break
			}
		}
		if exact {
			return files, nil
		}
	}

	var filesToLint []*ast.SourceFile
	seen := make(map[string]struct{}, len(targets))
	for _, target := range targets {
		file := sourceProgram.GetSourceFile(target)
		if file == nil {
			return nil, fmt.Errorf("%w: %q", ErrTargetNotInProgram, target)
		}
		fileName := file.FileName().AsString()
		if _, ok := seen[fileName]; ok {
			continue
		}
		seen[fileName] = struct{}{}
		filesToLint = append(filesToLint, file)
	}
	return filesToLint, nil
}
