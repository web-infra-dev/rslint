package linter

import (
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
)

// RuleHandler aliases [engine.RuleHandler].
type RuleHandler = engine.RuleHandler

// DiagnosticHandler receives reported rule diagnostics.
type DiagnosticHandler = func(diagnostic rule.RuleDiagnostic)

// LintResult aliases [engine.LintResult].
type LintResult = engine.LintResult

// PrepareLintPlanOptions aliases [engine.PrepareLintPlanOptions].
type PrepareLintPlanOptions = engine.PrepareLintPlanOptions

// LintPlan aliases [engine.LintPlan].
type LintPlan = engine.LintPlan

// LintSingleFileOptions aliases [engine.LintSingleFileOptions].
type LintSingleFileOptions = engine.LintSingleFileOptions

// LintMessage aliases [engine.LintMessage].
type LintMessage = engine.LintMessage

// PrepareLintPlan delegates to [engine.PrepareLintPlan].
func PrepareLintPlan(opts PrepareLintPlanOptions) (*LintPlan, error) {
	return engine.PrepareLintPlan(opts)
}

// LintSingleFile delegates to [engine.LintSingleFile].
func LintSingleFile(opts LintSingleFileOptions) {
	engine.LintSingleFile(opts)
}

// NormalizeRuleFixes delegates to [engine.NormalizeRuleFixes].
func NormalizeRuleFixes(text string, fixes []rule.RuleFix) ([]rule.RuleFix, bool) {
	return engine.NormalizeRuleFixes(text, fixes)
}

// ApplyRuleFixes delegates to [engine.ApplyRuleFixes].
func ApplyRuleFixes[M LintMessage](code string, diagnostics []M) (string, []M, bool) {
	return engine.ApplyRuleFixes(code, diagnostics)
}

// StableSortDiagnosticsByFileAndStart delegates to [engine.StableSortDiagnosticsByFileAndStart].
func StableSortDiagnosticsByFileAndStart(diagnostics []rule.RuleDiagnostic) {
	engine.StableSortDiagnosticsByFileAndStart(diagnostics)
}

// RunLinterOptions configures execution of a prepared lint plan and an optional
// program-wide type-check pass.
//
// Zero-value semantics:
//   - SingleThreaded=false     → use the default parallel work group
//   - LintPlan=nil             → skip the lint-rule phase
//   - TypeCheckOnlyPrograms    → used only when LintPlan is nil and
//     TypeCheck is true; entries must be non-nil Programs created by
//     internal/program
//   - Syntax/type capabilities → derived from each Program when preparing
//     LintPlan (syntax errors suppress rules for that file; source-only
//     Programs filter rules requiring type information and never participate
//     in type-check). Callers own LintPlan.SyntacticDiagnostics.
//   - TypeCheck=false          → skip the type-check phase
//   - Consumer=zero            → diagnostics are dropped and no
//     optional native edit artifacts are materialized
//   - Timing=nil               → per-rule timing collection is off
//     and the lint hot path pays no instrumentation cost. When non-nil, every
//     rule Run call and listener invocation is timed and accumulated into the
//     collector, keyed by rule name. Callers may share one collector across
//     multiple RunLinter invocations (e.g. --fix re-lint passes) to aggregate.
//
// Thread-safety: Consumer.Report is invoked from multiple goroutines
// concurrently during native lint — linting fans out per program AND per file
// shard within each program (one worker per pool checker). Type-check
// diagnostics are collected concurrently and published serially after native
// reports. Callers MUST make their handler safe for concurrent calls (channel
// send, mutex-guarded slice append, sync.Map, etc.).
type RunLinterOptions struct {
	SingleThreaded bool
	// Cwd is the working directory of the linting run, forwarded verbatim to
	// every RuleContext. See RuleContext.ProcessCurrentDirectory for what rules
	// may assume of it.
	Cwd string

	// LintPlan owns the ordered Program sequence and its complete immutable
	// file/rule projection for native execution and optional third-party plugin
	// dispatch.
	LintPlan *LintPlan
	// TypeCheckOnlyPrograms supplies the complete Program sequence only for a
	// planless type-check-only pass. A non-nil LintPlan already owns the Program
	// sequence used by both lint and optional type-check phases, so providing
	// TypeCheckOnlyPrograms with a plan is invalid.
	TypeCheckOnlyPrograms []*program.Program
	// Consumer owns diagnostic delivery and the optional edit artifacts needed
	// by native Go consumers. It does not alter the separate eslint-plugin
	// reverse-dispatch request.
	Consumer rule.DiagnosticConsumer

	TypeCheck bool

	Timing *TimingCollector
}
