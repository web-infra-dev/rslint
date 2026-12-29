package linter

import (
	"context"
	"sync"

	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// nativeObservationUnit keeps diagnostic groups private until every load has
// joined. It owns no Programs; fix planning may retain source identity until
// the unit freezes its diagnostic sources.
type nativeObservationUnit struct {
	syntacticDiagnostics  []rule.RuleDiagnostic
	diagnostics           []rule.RuleDiagnostic
	typeDiagnostics       [][]collectedTypeCheckDiagnostic
	lint                  *LintResult
	files                 []LintedFile
	hasTargetSyntaxErrors bool
}

// nativeObservationWork contains only consumable execution tasks and the
// requested output metadata. It never retains the producer Generation or plan.
type nativeObservationWork struct {
	execution              *lintExecution
	diagnostics            []rule.RuleDiagnostic
	files                  []LintedFile
	targetPath             func(string) string
	typeCheckPaths         map[string]string
	demand                 rule.EditDemand
	preserveSourceIdentity bool
	hasTargetSyntaxErrors  bool
}

func (work *nativeObservationWork) close() {
	if work == nil {
		return
	}
	if work.execution != nil {
		work.execution.close()
	}
	work.diagnostics = nil
	work.files = nil
	work.targetPath = nil
	work.typeCheckPaths = nil
}

func prepareNativeObservation(
	generation Generation,
	plan *LintPlan,
	demand rule.EditDemand,
	lintedFiles []LintedFile,
	preserveSourceIdentity bool,
	programExecution ProgramExecution,
	autofixCache *autofixNativeCache,
) (*nativeObservationWork, error) {
	native := generation.Native
	options := RunLinterOptions{
		LintPlan:       plan,
		SingleThreaded: native.SingleThreaded,
		Cwd:            native.Cwd,
		TypeCheck:      native.TypeCheck,
		Timing:         native.Timing,
		Consumer:       rule.DiagnosticConsumer{Demand: demand},
	}
	if plan == nil {
		options.TypeCheckOnlyPrograms = native.Programs
	}
	execution, err := prepareLintExecutionWithAutofix(
		options,
		programExecution,
		!preserveSourceIdentity,
		autofixCache,
		generation.Target.Path,
	)
	if err != nil {
		return nil, err
	}
	work := &nativeObservationWork{
		execution:              execution,
		files:                  lintedFiles,
		targetPath:             generation.Target.Path,
		typeCheckPaths:         generation.Target.TypeCheckPaths,
		demand:                 demand,
		preserveSourceIdentity: preserveSourceIdentity,
		hasTargetSyntaxErrors:  plan.HasSyntacticDiagnostics(),
	}
	if plan != nil {
		work.diagnostics = plan.SyntacticDiagnostics(native.TypeCheck)
	}
	if !preserveSourceIdentity {
		var detacher diagnosticSourceDetacher
		for index := range work.diagnostics {
			work.diagnostics[index].SourceFile = detacher.detach(work.diagnostics[index].SourceFile)
		}
	}
	return work, nil
}

// diagnosticCollector gathers diagnostics from concurrent lint shards with
// zero per-diagnostic synchronization. Each shard accumulates into a private
// shardDiagnosticBuffer and hands its slice off once under a brief mutex lock
// on exit.
type diagnosticCollector struct {
	mu           sync.Mutex
	batches      [][]rule.RuleDiagnostic
	total        int
	detachSource bool
}

func (c *diagnosticCollector) appendBatch(batch []rule.RuleDiagnostic) {
	if len(batch) == 0 {
		return
	}
	c.mu.Lock()
	c.batches = append(c.batches, batch)
	c.total += len(batch)
	c.mu.Unlock()
}

func (c *diagnosticCollector) reportSingle(diagnostic rule.RuleDiagnostic) {
	if c.detachSource {
		diagnostic.SourceFile = diagnosticTextSource(diagnostic.SourceFile)
	}
	c.appendBatch([]rule.RuleDiagnostic{diagnostic})
}

func (c *diagnosticCollector) take() []rule.RuleDiagnostic {
	batches := c.batches
	total := c.total
	c.batches = nil
	c.total = 0
	switch len(batches) {
	case 0:
		return nil
	case 1:
		return batches[0]
	default:
		merged := make([]rule.RuleDiagnostic, 0, total)
		for _, batch := range batches {
			merged = append(merged, batch...)
		}
		return merged
	}
}

// shardDiagnosticBuffer is owned exclusively by one serial shard or replay
// loop and flushes its accumulated diagnostics to collector once on exit.
type shardDiagnosticBuffer struct {
	collector *diagnosticCollector
	batch     []rule.RuleDiagnostic
	detacher  diagnosticSourceDetacher
}

func (b *shardDiagnosticBuffer) add(diagnostic rule.RuleDiagnostic) {
	if b.collector.detachSource {
		diagnostic.SourceFile = b.detacher.detach(diagnostic.SourceFile)
	}
	b.batch = append(b.batch, diagnostic)
}

func (b *shardDiagnosticBuffer) report(diagnostic rule.RuleDiagnostic) {
	b.batch = append(b.batch, diagnostic)
}

func (b *shardDiagnosticBuffer) reportDetached(diagnostic rule.RuleDiagnostic) {
	diagnostic.SourceFile = b.detacher.detach(diagnostic.SourceFile)
	b.batch = append(b.batch, diagnostic)
}

func (b *shardDiagnosticBuffer) consumer(demand rule.EditDemand) rule.DiagnosticConsumer {
	report := b.report
	if b.collector.detachSource {
		report = b.reportDetached
	}
	return rule.DiagnosticConsumer{
		Demand: demand,
		Report: report,
	}
}

func (b *shardDiagnosticBuffer) flush() {
	b.detacher.reset()
	if b.collector == nil || len(b.batch) == 0 {
		return
	}
	b.collector.appendBatch(b.batch)
	b.batch = nil
}

// runNativeObservation projects sources at report time inside each shard so
// completed Programs never stay reachable through buffered diagnostics. Fix
// planning keeps exact source identity until text freezing.
func runNativeObservation(ctx context.Context, work *nativeObservationWork) (nativeObservationUnit, error) {
	if err := ctx.Err(); err != nil {
		return nativeObservationUnit{}, err
	}
	syntacticDiagnostics := work.diagnostics
	work.diagnostics = nil
	var diagnostics []rule.RuleDiagnostic
	var collector *diagnosticCollector
	var singleThreadDetacher diagnosticSourceDetacher
	consumer := rule.DiagnosticConsumer{Demand: work.demand}
	if work.execution.options.SingleThreaded {
		if work.preserveSourceIdentity {
			consumer.Report = func(diagnostic rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, diagnostic)
			}
		} else {
			consumer.Report = func(diagnostic rule.RuleDiagnostic) {
				diagnostic.SourceFile = singleThreadDetacher.detach(diagnostic.SourceFile)
				diagnostics = append(diagnostics, diagnostic)
			}
		}
	} else {
		collector = &diagnosticCollector{detachSource: !work.preserveSourceIdentity}
		work.execution.options.diagnosticCollector = collector
		consumer.Report = collector.reportSingle
	}
	lintResult, typeDiagnostics := work.execution.run(consumer)
	singleThreadDetacher.reset()
	if collector != nil {
		diagnostics = collector.take()
	}

	for _, group := range [][]rule.RuleDiagnostic{syntacticDiagnostics, diagnostics} {
		for index := range group {
			group[index].FilePath = projectTargetPath(work.targetPath, group[index].FilePath)
		}
	}
	for _, collected := range typeDiagnostics {
		for index := range collected {
			entry := &collected[index]
			path := work.typeCheckPaths[hostfs.NormalizeAbsoluteDrive(entry.key.path)]
			if path == "" {
				path = projectTargetPath(work.targetPath, entry.ruleDiagnostic.FilePath)
			}
			entry.ruleDiagnostic.FilePath = path
		}
	}
	result := nativeObservationUnit{
		syntacticDiagnostics:  syntacticDiagnostics,
		diagnostics:           diagnostics,
		typeDiagnostics:       typeDiagnostics,
		lint:                  lintResult,
		files:                 work.files,
		hasTargetSyntaxErrors: work.hasTargetSyntaxErrors,
	}
	return result, ctx.Err()
}
