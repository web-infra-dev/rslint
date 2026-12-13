package rule

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// EditDemand is a native diagnostic consumer's demand for optional edit
// artifacts. It controls materialization only: diagnostic detection, message,
// range, and severity must not depend on it.
type EditDemand uint8

const EditDemandNone EditDemand = 0

const (
	EditDemandAutofix EditDemand = 1 << iota
	EditDemandSuggestion

	EditDemandAll = EditDemandAutofix | EditDemandSuggestion
)

// IsValid reports whether the demand contains only supported edit kinds.
// Zero is valid and means diagnostics without optional edit artifacts.
func (d EditDemand) IsValid() bool {
	return d&^EditDemandAll == 0
}

// DiagnosticConsumer owns the reporting callback and the optional artifacts
// it consumes. The linter copies one immutable consumer into each native lint
// task; the demand is not a Program property.
type DiagnosticConsumer struct {
	Demand EditDemand
	Report func(RuleDiagnostic)
}

type RuleContext struct {
	SourceFile *ast.SourceFile
	Settings   map[string]interface{}
	// LanguageOptions is the normalized, effective per-file language config.
	// Rules should use its Effective methods when they need ESLint defaults.
	LanguageOptions LanguageOptions
	fileCache       *FileCache
	// Globals owns the file's complete global-variable view: the selected
	// ECMAScript edition, languageOptions.globals, inline /* global */ comments,
	// their effective access, and inline declaration metadata. Rules should use
	// its accessors instead of reimplementing global precedence or edition-global
	// selection.
	Globals Globals
	// Exported owns the file's `/* exported */` view: the names an inline
	// directive marks as intentionally global for other files to consume. Rules
	// should ask it instead of scanning comments themselves, through
	// IsExportedGlobalBinding where they hold the raw binder symbol — see
	// Exported.
	Exported Exported
	// Comments lazily provides every comment in SourceFile, in source order.
	// Rules should call Comments.All instead of walking the token tree with
	// utils.ForEachComment. The first consumer computes the list and every
	// later consumer for this file reuses it.
	Comments *CommentStore
	// Refs lazily provides the per-file identifier-reference index. Rules
	// should query Refs.Resolve (paired with utils.IsValueSymbolDeclaredInFile
	// for local value-shadowing checks, or Refs.ResolveInFile when excluding
	// ambient/lib globals) and Refs.References instead of walking the AST or
	// calling TypeChecker.GetSymbolAtLocation per identifier. Keys are binder
	// symbols (node.Symbol()); see RefStore. Manually assembled contexts may
	// leave it nil.
	Refs *RefStore
	// BOM lazily answers whether this file's source text began with a byte
	// order mark. Rules read it through [RuleContext.HasBOM]; nil answers
	// false, which is what a context with no Program can say.
	BOM *SourceBOM
	// program is the sole source authority for this context. Parser, filesystem,
	// package, module-resolution, syntax, and optional type services all derive
	// from this one immutable generation.
	program        *program.Program
	TypeChecker    *checker.Checker
	DisableManager *DisableManager
	// TypeServicesEnabled reports whether this file is bound to an enabled
	// TypeScript project (both config-level project admission and a checker-
	// capable Program). Native ESTree consumers use it to project typed JS/JSX
	// files under the TSESTree contract, matching ESLint plugins.
	TypeServicesEnabled bool
	reporter            ruleContextReporter
}

// Program returns the authoritative rslint source universe.
func (ctx *RuleContext) Program() *program.Program {
	if ctx == nil {
		return nil
	}
	ctx.program.ObserveRuleAccess()
	return ctx.program
}

// WithProgram binds the source authority. It is a one-time assembly hook for
// the linter and rule tests. Rebinding an assembled context to a different
// Program would leave its other source-derived state incoherent and therefore
// panics.
func (ctx RuleContext) WithProgram(sourceProgram *program.Program) RuleContext {
	if ctx.program != nil && ctx.program != sourceProgram {
		panic("rule: cannot rebind RuleContext to a different Program")
	}
	if sourceProgram != nil && !sourceProgram.IsValid() {
		panic("rule: cannot bind RuleContext to an invalid Program")
	}
	if sourceProgram != nil && ctx.SourceFile != nil && !sourceProgram.OwnsSourceFile(ctx.SourceFile) {
		panic("rule: RuleContext source file does not belong to Program")
	}
	ctx.program = sourceProgram
	return ctx
}

// ProcessCurrentDirectory returns the normalized working directory of the
// linting process, the counterpart of ESLint's process.cwd(). It differs from
// Program.CurrentDirectory when a Program is owned by another tsconfig.
func (ctx *RuleContext) ProcessCurrentDirectory() string {
	if ctx == nil || ctx.fileCache == nil {
		return ""
	}
	return ctx.fileCache.processCurrentDirectory
}

type (
	shadowCacheFileKey                      struct{}
	staticStringEvaluatorFileKey            struct{}
	staticStringEvaluatorCallEscapesFileKey struct{}
)

func (ctx RuleContext) staticReferenceResolver() utils.StaticReferenceResolver {
	if ctx.Refs == nil {
		return nil
	}
	return ctx.Refs
}

// ShadowCache returns the per-file scope-shadowing cache for SourceFile.
// Contexts without a FileCache construct a fresh cache.
func (ctx RuleContext) ShadowCache() *utils.ShadowCache {
	return CachedByFile(ctx, shadowCacheFileKey{}, func() *utils.ShadowCache {
		return utils.NewShadowCache(ctx.SourceFile)
	})
}

// StaticStringEvaluator returns the per-file static expression evaluator wired
// with TypeChecker, SourceFile, Refs, and Globals.Access. Contexts without a
// FileCache construct a fresh evaluator.
func (ctx RuleContext) StaticStringEvaluator() *utils.StaticStringEvaluator {
	return CachedByFile(ctx, staticStringEvaluatorFileKey{}, func() *utils.StaticStringEvaluator {
		evaluator := utils.NewStaticStringEvaluatorWithReferenceResolver(
			ctx.TypeChecker,
			ctx.SourceFile,
			ctx.staticReferenceResolver(),
		)
		evaluator.GlobalAccess = ctx.Globals.Access
		return evaluator
	})
}

// StaticStringEvaluatorWithCallEscapes returns the per-file static expression
// evaluator with conservative call-escape tracking enabled, wired with
// TypeChecker, SourceFile, Refs, and Globals.Access. Contexts without a
// FileCache construct a fresh evaluator.
func (ctx RuleContext) StaticStringEvaluatorWithCallEscapes() *utils.StaticStringEvaluator {
	return CachedByFile(ctx, staticStringEvaluatorCallEscapesFileKey{}, func() *utils.StaticStringEvaluator {
		evaluator := utils.NewStaticStringEvaluatorWithCallEscapes(
			ctx.TypeChecker,
			ctx.SourceFile,
			ctx.staticReferenceResolver(),
		)
		evaluator.GlobalAccess = ctx.Globals.Access
		return evaluator
	})
}

// Severity returns the configured severity of the rule bound to this context.
// Rules that arbitrate between several enabled rules over the same source
// position need it so a warning-level rule cannot displace an error-level one.
// It returns SeverityError on an unbound context, matching the default of
// ParseSeverity.
func (ctx *RuleContext) Severity() DiagnosticSeverity {
	if ctx == nil {
		return SeverityError
	}
	return ctx.reporter.severity
}

// ruleContextReporter is immutable after Rule.Run starts. Keeping only the
// rule-specific metadata here avoids allocating a family of bound reporting
// closures for every rule context.
type ruleContextReporter struct {
	ruleName string
	severity DiagnosticSeverity
	consumer DiagnosticConsumer
}

// WithReporter returns a context configured to report diagnostics for one
// rule with every edit artifact enabled. Direct rule tests and compatibility
// callers use this method; the native linter uses WithDiagnosticConsumer.
func (ctx RuleContext) WithReporter(
	ruleName string,
	severity DiagnosticSeverity,
	onDiagnostic func(RuleDiagnostic),
) RuleContext {
	return ctx.WithDiagnosticConsumer(ruleName, severity, DiagnosticConsumer{
		Demand: EditDemandAll,
		Report: onDiagnostic,
	})
}

// WithDiagnosticConsumer binds a native diagnostic consumer to one rule
// context. A zero demand is valid and requests diagnostics without edits.
func (ctx RuleContext) WithDiagnosticConsumer(
	ruleName string,
	severity DiagnosticSeverity,
	consumer DiagnosticConsumer,
) RuleContext {
	if ctx.SourceFile == nil {
		panic("rule: reporter requires a source file")
	}
	if consumer.Report == nil {
		panic("rule: reporter requires a diagnostic handler")
	}
	if !consumer.Demand.IsValid() {
		panic("rule: invalid edit demand")
	}
	ctx.reporter = ruleContextReporter{
		ruleName: ruleName,
		severity: severity,
		consumer: consumer,
	}
	return ctx
}

func (ctx *RuleContext) requireReporter() {
	if ctx.reporter.consumer.Report == nil {
		panic("rule: uninitialized RuleContext reporter")
	}
}

// shouldReportRange assumes requireReporter has already run.
func (ctx *RuleContext) shouldReportRange(textRange core.TextRange) bool {
	reporter := &ctx.reporter
	return !ctx.DisableManager.IsRuleDisabled(reporter.ruleName, textRange.Pos())
}

func (ctx *RuleContext) emitRange(textRange core.TextRange, msg RuleMessage, fixes *[]RuleFix, suggestions *[]RuleSuggestion) {
	reporter := &ctx.reporter
	reporter.consumer.Report(RuleDiagnostic{
		RuleName:    reporter.ruleName,
		Range:       textRange,
		Message:     msg,
		FixesPtr:    fixes,
		Suggestions: suggestions,
		SourceFile:  ctx.SourceFile,
		FilePath:    ctx.SourceFile.FileName().AsString(),
		Severity:    reporter.severity,
	})
}

// These category-specific emitters take slices by value so their slice-header
// pointers escape only when a non-empty artifact is actually attached.
// Keeping the address-taking out of the deferred builders' empty-result path
// avoids one allocation for every requested-but-unavailable artifact.
func (ctx *RuleContext) emitRangeWithFixes(textRange core.TextRange, msg RuleMessage, fixes []RuleFix) {
	ctx.emitRange(textRange, msg, &fixes, nil)
}

func (ctx *RuleContext) emitRangeWithSuggestions(textRange core.TextRange, msg RuleMessage, suggestions []RuleSuggestion) {
	ctx.emitRange(textRange, msg, nil, &suggestions)
}

func (ctx *RuleContext) emitRangeWithFixesAndSuggestions(
	textRange core.TextRange,
	msg RuleMessage,
	fixes []RuleFix,
	suggestions []RuleSuggestion,
) {
	ctx.emitRange(textRange, msg, &fixes, &suggestions)
}

// reportRange assumes requireReporter has already run. Keeping validation in
// the public methods makes node reports fail consistently before touching a
// nil SourceFile while paying only one reporter check per diagnostic.
func (ctx *RuleContext) reportRange(textRange core.TextRange, msg RuleMessage, fixes *[]RuleFix, suggestions *[]RuleSuggestion) {
	if !ctx.shouldReportRange(textRange) {
		return
	}
	if ctx.reporter.consumer.Demand&EditDemandAutofix == 0 {
		fixes = nil
	}
	if ctx.reporter.consumer.Demand&EditDemandSuggestion == 0 {
		suggestions = nil
	}
	ctx.emitRange(textRange, msg, fixes, suggestions)
}

func (ctx *RuleContext) reportRangeWithDeferredFixes(textRange core.TextRange, msg RuleMessage, build func() []RuleFix) {
	if !ctx.shouldReportRange(textRange) {
		return
	}

	if ctx.reporter.consumer.Demand&EditDemandAutofix != 0 {
		built := build()
		if len(built) > 0 {
			ctx.emitRangeWithFixes(textRange, msg, built)
			return
		}
	}
	ctx.emitRange(textRange, msg, nil, nil)
}

func (ctx *RuleContext) reportRangeWithDeferredSuggestions(textRange core.TextRange, msg RuleMessage, build func() []RuleSuggestion) {
	if !ctx.shouldReportRange(textRange) {
		return
	}

	if ctx.reporter.consumer.Demand&EditDemandSuggestion != 0 {
		built := build()
		if len(built) > 0 {
			ctx.emitRangeWithSuggestions(textRange, msg, built)
			return
		}
	}
	ctx.emitRange(textRange, msg, nil, nil)
}

func (ctx *RuleContext) reportRangeWithDeferredFixesAndSuggestions(
	textRange core.TextRange,
	msg RuleMessage,
	buildFixes func() []RuleFix,
	buildSuggestions func() []RuleSuggestion,
) {
	if !ctx.shouldReportRange(textRange) {
		return
	}

	var fixes []RuleFix
	if ctx.reporter.consumer.Demand&EditDemandAutofix != 0 {
		fixes = buildFixes()
	}

	var suggestions []RuleSuggestion
	if ctx.reporter.consumer.Demand&EditDemandSuggestion != 0 {
		suggestions = buildSuggestions()
	}

	switch {
	case len(fixes) > 0 && len(suggestions) > 0:
		ctx.emitRangeWithFixesAndSuggestions(textRange, msg, fixes, suggestions)
	case len(fixes) > 0:
		ctx.emitRangeWithFixes(textRange, msg, fixes)
	case len(suggestions) > 0:
		ctx.emitRangeWithSuggestions(textRange, msg, suggestions)
	default:
		ctx.emitRange(textRange, msg, nil, nil)
	}
}

func (ctx *RuleContext) ReportRange(textRange core.TextRange, msg RuleMessage) {
	ctx.requireReporter()
	ctx.reportRange(textRange, msg, nil, nil)
}

func (ctx *RuleContext) ReportRangeWithFixes(textRange core.TextRange, msg RuleMessage, fixes ...RuleFix) {
	ctx.requireReporter()
	ctx.reportRange(textRange, msg, &fixes, nil)
}

func (ctx *RuleContext) ReportRangeWithSuggestions(textRange core.TextRange, msg RuleMessage, suggestions ...RuleSuggestion) {
	ctx.requireReporter()
	ctx.reportRange(textRange, msg, nil, &suggestions)
}

// ReportRangeWithDeferredFixes reports a diagnostic and constructs its
// autofixes only when the consumer requests them and the diagnostic is not
// suppressed. build runs synchronously and is never retained; an empty result
// means the diagnostic is not autofixable.
func (ctx *RuleContext) ReportRangeWithDeferredFixes(textRange core.TextRange, msg RuleMessage, build func() []RuleFix) {
	ctx.requireReporter()
	if build == nil {
		panic("rule: deferred fixes require a builder")
	}
	ctx.reportRangeWithDeferredFixes(textRange, msg, build)
}

// ReportRangeWithDeferredSuggestions is the suggestion counterpart of
// ReportRangeWithDeferredFixes. An empty result attaches no suggestions.
func (ctx *RuleContext) ReportRangeWithDeferredSuggestions(textRange core.TextRange, msg RuleMessage, build func() []RuleSuggestion) {
	ctx.requireReporter()
	if build == nil {
		panic("rule: deferred suggestions require a builder")
	}
	ctx.reportRangeWithDeferredSuggestions(textRange, msg, build)
}

// ReportRangeWithDeferredFixesAndSuggestions reports one diagnostic whose
// autofixes and suggestions are constructed independently when their matching
// artifact categories are requested. Each requested builder runs synchronously
// after suppression and is never retained; empty results attach no artifact.
func (ctx *RuleContext) ReportRangeWithDeferredFixesAndSuggestions(
	textRange core.TextRange,
	msg RuleMessage,
	buildFixes func() []RuleFix,
	buildSuggestions func() []RuleSuggestion,
) {
	ctx.requireReporter()
	if buildFixes == nil {
		panic("rule: deferred fixes require a builder")
	}
	if buildSuggestions == nil {
		panic("rule: deferred suggestions require a builder")
	}
	ctx.reportRangeWithDeferredFixesAndSuggestions(textRange, msg, buildFixes, buildSuggestions)
}

func (ctx *RuleContext) ReportNode(node *ast.Node, msg RuleMessage) {
	ctx.requireReporter()
	ctx.reportRange(utils.TrimNodeTextRange(ctx.SourceFile, node), msg, nil, nil)
}

func (ctx *RuleContext) ReportNodeWithFixes(node *ast.Node, msg RuleMessage, fixes ...RuleFix) {
	ctx.requireReporter()
	ctx.reportRange(utils.TrimNodeTextRange(ctx.SourceFile, node), msg, &fixes, nil)
}

func (ctx *RuleContext) ReportNodeWithSuggestions(node *ast.Node, msg RuleMessage, suggestions ...RuleSuggestion) {
	ctx.requireReporter()
	ctx.reportRange(utils.TrimNodeTextRange(ctx.SourceFile, node), msg, nil, &suggestions)
}

// ReportNodeWithDeferredFixes is the node-keyed twin of
// ReportRangeWithDeferredFixes.
func (ctx *RuleContext) ReportNodeWithDeferredFixes(node *ast.Node, msg RuleMessage, build func() []RuleFix) {
	ctx.requireReporter()
	if build == nil {
		panic("rule: deferred fixes require a builder")
	}
	ctx.reportRangeWithDeferredFixes(utils.TrimNodeTextRange(ctx.SourceFile, node), msg, build)
}

// ReportNodeWithDeferredSuggestions is the node-keyed twin of
// ReportRangeWithDeferredSuggestions.
func (ctx *RuleContext) ReportNodeWithDeferredSuggestions(node *ast.Node, msg RuleMessage, build func() []RuleSuggestion) {
	ctx.requireReporter()
	if build == nil {
		panic("rule: deferred suggestions require a builder")
	}
	ctx.reportRangeWithDeferredSuggestions(utils.TrimNodeTextRange(ctx.SourceFile, node), msg, build)
}

// ReportNodeWithDeferredFixesAndSuggestions is the node-keyed twin of
// ReportRangeWithDeferredFixesAndSuggestions.
func (ctx *RuleContext) ReportNodeWithDeferredFixesAndSuggestions(
	node *ast.Node,
	msg RuleMessage,
	buildFixes func() []RuleFix,
	buildSuggestions func() []RuleSuggestion,
) {
	ctx.requireReporter()
	if buildFixes == nil {
		panic("rule: deferred fixes require a builder")
	}
	if buildSuggestions == nil {
		panic("rule: deferred suggestions require a builder")
	}
	ctx.reportRangeWithDeferredFixesAndSuggestions(
		utils.TrimNodeTextRange(ctx.SourceFile, node),
		msg,
		buildFixes,
		buildSuggestions,
	)
}

// ReportNodeWithFixesAndSuggestions emits a single diagnostic carrying both
// an autofix and one or more suggestions. It is used by rules that promote a
// suggestion to an autofix while keeping the suggestion available.
func (ctx *RuleContext) ReportNodeWithFixesAndSuggestions(node *ast.Node, msg RuleMessage, fixes []RuleFix, suggestions []RuleSuggestion) {
	ctx.requireReporter()
	ctx.reportRange(utils.TrimNodeTextRange(ctx.SourceFile, node), msg, &fixes, &suggestions)
}

// ReportRangeWithFixesAndSuggestions is the range-keyed twin of
// ReportNodeWithFixesAndSuggestions.
func (ctx *RuleContext) ReportRangeWithFixesAndSuggestions(textRange core.TextRange, msg RuleMessage, fixes []RuleFix, suggestions []RuleSuggestion) {
	ctx.requireReporter()
	ctx.reportRange(textRange, msg, &fixes, &suggestions)
}

func ReportNodeWithFixesOrSuggestions(ctx RuleContext, node *ast.Node, fix bool, msg RuleMessage, suggestionMsg RuleMessage, fixes ...RuleFix) {
	if fix {
		ctx.ReportNodeWithFixes(node, msg, fixes...)
	} else {
		ctx.ReportNodeWithSuggestions(node, msg, RuleSuggestion{
			Message:  suggestionMsg,
			FixesArr: fixes,
		})
	}
}
