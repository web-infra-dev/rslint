// Package engine provides the low-level Go lint engine beneath
// internal/linter: single-file AST traversal, immutable lint-plan preparation,
// serial native plan execution, source-code autofix application, syntactic
// TypeScript diagnostic projection, and deterministic diagnostic ordering.
//
// Multi-project scheduling, checker memory budgets, program-wide type-checking,
// autofix rounds, and third-party JS plugin dispatch remain in internal/linter.
package engine

import (
	"errors"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
)

var (
	// ErrNilProgram is returned or panicked when a caller supplies a nil Program.
	ErrNilProgram = errors.New("linter: Program must not be nil")
	// ErrInvalidProgram is returned or panicked when a Program was not constructed by internal/program.
	ErrInvalidProgram = errors.New("linter: Program must be created by internal/program")
	// ErrNilRuleHandler is returned when PrepareLintPlan is called without GetRulesForFile.
	ErrNilRuleHandler = errors.New("linter: GetRulesForFile must not be nil")
	// ErrTargetNotInProgram is returned or panicked when a selected target file is absent from its owning Program.
	ErrTargetNotInProgram = errors.New("linter: target is not present in its bound Program")
	// ErrTargetsByProgramLength is returned when TargetsByProgram length does not match Programs length.
	ErrTargetsByProgramLength = errors.New("linter: TargetsByProgram must have one entry per Program")
	// ErrPlanWorkerAborted is re-raised if a parallel plan worker exits abnormally without a panic value.
	ErrPlanWorkerAborted = errors.New("linter: parallel plan worker aborted without a panic value")
	// ErrInvalidEditDemand is returned by RunPlan (and panicked by LintFile and
	// LintSingleFile) when a consumer supplies an invalid rule.EditDemand mask.
	ErrInvalidEditDemand = errors.New("linter: invalid native edit demand")
)

// RuleHandler returns immutable configured rules. The returned slice and its
// entries must remain read-only while a prepared plan can still be consumed;
// planning may share derived rule views across files with the same input slice.
type RuleHandler = func(sourceFile *ast.SourceFile) []rule.ConfiguredRule

// LintResult holds the outcome of executing a lint plan.
type LintResult struct {
	LintedFileCount int32
	ExecutedRules   map[string]struct{}
}

// PrepareLintPlanOptions configures exact lint-plan construction for an ordered
// Program sequence. TargetsByProgram must have one entry per Program; an empty
// entry means that Program has no lint targets. Planning never scans a Program
// to infer targets.
//
// GetRulesForFile is called once for every selected file without syntax errors.
// It may be called concurrently unless SingleThreaded is set.
type PrepareLintPlanOptions struct {
	Programs         []*program.Program
	TargetsByProgram [][]string
	SingleThreaded   bool
	GetRulesForFile  RuleHandler
	// RetainRulesBeforeCheckerFilter preserves the original pre-filter rule
	// slice in ProgramPlan.RulesBeforeCheckerFilter for targets where the
	// checker gate dropped at least one type-aware rule.
	RetainRulesBeforeCheckerFilter bool
}

// LintSingleFileOptions configures a single-file, single-program rule pass.
// The caller must handle syntactic diagnostics before invoking it.
type LintSingleFileOptions struct {
	// Program is the exact rslint source generation containing File.
	Program *program.Program
	// File is the exact source-file name exposed by Program.
	File string
	// HasTypeInfo controls whether rules marked RequiresTypeInfo are eligible.
	// Non-type-aware rules may still use the Program's checker for local analysis.
	HasTypeInfo bool
	// GetRulesForFile resolves the selected file's configured rules. nil keeps
	// the historical no-op behavior and does not validate Program or File.
	GetRulesForFile RuleHandler
	// Cwd is the working directory forwarded to every RuleContext.
	Cwd string
	// Consumer owns diagnostic delivery and optional edit demand.
	Consumer rule.DiagnosticConsumer
}

// RunPlanOptions configures serial native execution of a prepared LintPlan.
type RunPlanOptions struct {
	// Cwd is the working directory forwarded to every RuleContext.
	Cwd string
	// Consumer owns diagnostic delivery and optional edit demand.
	Consumer rule.DiagnosticConsumer
}

// LintFileOptions configures one single-file AST traversal on a FileRunner.
type LintFileOptions struct {
	// Program is the owning source generation. Its FS() and Options() feed
	// per-file runtime stores without triggering external-read tracking.
	Program *program.Program
	// ExternalReadTracker, when non-nil, wraps Program via
	// Program.WithExternalReadTracker before binding it onto RuleContext so
	// callers can observe rule-initiated external reads without counting
	// per-file runtime store setup.
	ExternalReadTracker *program.ExternalReadTracker
	// SourceFile is the file to traverse.
	SourceFile *ast.SourceFile
	// Rules is the prepared rule set for SourceFile.
	Rules *PreparedRuleSet
	// HasTypeChecker controls TypeServicesEnabled on RuleContext alongside the
	// rule environment setting. Kept explicit because a file may carry checker
	// authorization independently of a nil TypeChecker in tests.
	HasTypeChecker bool
	// TypeChecker is the exclusive checker for this shard, or nil for untyped runs.
	TypeChecker *checker.Checker
	// CheckerCache is the shard-owned checker memoization table, or nil when untyped.
	CheckerCache *rule.CheckerCache
	// Cwd is the working directory forwarded to RuleContext.
	Cwd string
	// Consumer owns diagnostic delivery and optional edit demand.
	Consumer rule.DiagnosticConsumer
	// RuleDurations, when non-nil, must have length equal to len(Rules.Native)
	// and accumulates each native rule's Run + listener wall time for this file.
	RuleDurations []time.Duration
}

// ValidateProgram verifies that sourceProgram is non-nil and constructed by
// internal/program.
func ValidateProgram(sourceProgram *program.Program) error {
	if sourceProgram == nil {
		return ErrNilProgram
	}
	if !sourceProgram.IsValid() {
		return ErrInvalidProgram
	}
	return nil
}

func validatePrograms(sourcePrograms []*program.Program) error {
	for _, sourceProgram := range sourcePrograms {
		if err := ValidateProgram(sourceProgram); err != nil {
			return err
		}
	}
	return nil
}

func normalizeDiagnosticConsumer(consumer rule.DiagnosticConsumer) rule.DiagnosticConsumer {
	if consumer.Report == nil {
		consumer.Demand = rule.EditDemandNone
		consumer.Report = discardDiagnostic
	}
	return consumer
}

func discardDiagnostic(rule.RuleDiagnostic) {}
