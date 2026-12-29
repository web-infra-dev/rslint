package rule

import (
	"fmt"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
)

// ProgramBinding is the minimal source-authority contract bound onto a
// RuleContext. Concrete program queries live in internal/program via
// program.FromContext so internal/rule stays decoupled from compiler and
// program internals.
type ProgramBinding interface {
	IsValid() bool
	OwnsSourceFile(file *ast.SourceFile) bool
	ObserveRuleAccess()
}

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
	program        ProgramBinding
	TypeChecker    *checker.Checker
	DisableManager *DisableManager
	// TypeServicesEnabled reports whether this file is bound to an enabled
	// TypeScript project (both config-level project admission and a checker-
	// capable Program). Native ESTree consumers use it to project typed JS/JSX
	// files under the TSESTree contract, matching ESLint plugins.
	TypeServicesEnabled bool
	reporter            ruleContextReporter
}

// HasBOM reports whether this file's source text began with a Unicode byte
// order mark, U+FEFF. It is ESLint's `SourceCode#hasBOM`: SourceFile.Text()
// never contains the mark, so a rule that cares about one asks here.
func (ctx RuleContext) HasBOM() bool {
	if ctx.BOM == nil {
		return false
	}
	return ctx.BOM.Value()
}

// ProgramBinding returns the authoritative source binding after recording a
// rule access observation. Callers that need the concrete *program.Program
// should call program.FromContext.
func (ctx *RuleContext) ProgramBinding() ProgramBinding {
	if ctx == nil {
		return nil
	}
	if ctx.program != nil {
		ctx.program.ObserveRuleAccess()
	}
	return ctx.program
}

// WithProgramBinding binds the source authority. It is a one-time assembly hook
// for the linter, internal/program, and rule tests. Rebinding an assembled
// context to a different Program would leave its other source-derived state
// incoherent and therefore panics.
func (ctx RuleContext) WithProgramBinding(sourceProgram ProgramBinding) RuleContext {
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

// WantsEdits reports whether the consumer requests fixes or suggestions.
// Use it only to skip preparation shared by deferred edit builders.
// Diagnostic detection and reporting must be independent of this value.
func (ctx *RuleContext) WantsEdits() bool {
	return ctx.reporter.consumer.Demand != EditDemandNone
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
	if ctx.SourceFile == nil {
		panic("rule: reporter requires a source file")
	}
}

const maxDirectParentDepth = 16

// nodeBelongsToSourceFile checks whether node's parent chain terminates at
// ctx.SourceFile. Shallow chains (<= maxDirectParentDepth) walk parent
// pointers directly with zero allocations and zero map lookups. Deeper chains
// lazily memoize verified ancestors in ctx.fileCache (keyed to ctx.SourceFile)
// so deeply nested expressions stay O(N) overall across repeated reports.
func (ctx *RuleContext) nodeBelongsToSourceFile(node *ast.Node) (foreignOwner *ast.SourceFile, ok bool) {
	cur := node
	for range maxDirectParentDepth {
		if cur.Kind == ast.KindSourceFile {
			if cur.AsSourceFile() == ctx.SourceFile {
				return nil, true
			}
			return cur.AsSourceFile(), false
		}
		cur = cur.Parent
		if cur == nil {
			return nil, false
		}
	}

	cache := ctx.fileCache
	if cache == nil {
		owner := ast.GetSourceFileOfNode(cur)
		if owner == ctx.SourceFile {
			return nil, true
		}
		return owner, false
	}

	var verified map[*ast.Node]struct{}
	if cache.verifiedOwnerFile == ctx.SourceFile {
		verified = cache.verifiedNodes
	}

	// Walk upward from depth maxDirectParentDepth until we hit an
	// already-verified ancestor or the SourceFile root.
	start := cur
	for cur != nil {
		if _, known := verified[cur]; known {
			break
		}
		if cur.Kind == ast.KindSourceFile {
			if cur.AsSourceFile() != ctx.SourceFile {
				return cur.AsSourceFile(), false
			}
			break
		}
		cur = cur.Parent
	}
	if cur == nil {
		return nil, false
	}
	if start == cur {
		return nil, true
	}

	// Populate the cache only after ownership by ctx.SourceFile is proven.
	if cache.verifiedOwnerFile != ctx.SourceFile || cache.verifiedNodes == nil {
		cache.verifiedOwnerFile = ctx.SourceFile
		cache.verifiedNodes = make(map[*ast.Node]struct{})
		verified = cache.verifiedNodes
	}
	for n := start; n != cur; n = n.Parent {
		verified[n] = struct{}{}
	}
	return nil, true
}

// reportNodeRange validates that node belongs to ctx.SourceFile and returns
// its trimmed text range. Assumes requireReporter has already run.
func (ctx *RuleContext) reportNodeRange(node *ast.Node) core.TextRange {
	if node == nil {
		panic(fmt.Sprintf("rule %q: cannot report nil node", ctx.reporter.ruleName))
	}
	if foreignOwner, ok := ctx.nodeBelongsToSourceFile(node); !ok {
		if foreignOwner == nil {
			panic(fmt.Sprintf(
				"rule %q: cannot report detached/synthetic node (kind=%s) not belonging to source file %q",
				ctx.reporter.ruleName,
				node.Kind,
				ctx.SourceFile.FileName().AsString(),
			))
		}
		panic(fmt.Sprintf(
			"rule %q: cannot report node from foreign source file %q while linting %q",
			ctx.reporter.ruleName,
			foreignOwner.FileName().AsString(),
			ctx.SourceFile.FileName().AsString(),
		))
	}
	ctx.validateReportRange(node.Loc)
	trimmed := trimNodeTextRange(ctx.SourceFile, node)
	if trimmed != node.Loc {
		// trimNodeTextRange preserves node.End() and advances pos along
		// token/rune boundaries within [node.Pos(), node.End()]. Re-validate
		// only if endpoints moved unexpectedly or pos lands on a continuation byte.
		pos, end := trimmed.Pos(), trimmed.End()
		if pos < node.Pos() || end != node.End() || pos > end ||
			(pos < end && !utf8.RuneStart(ctx.SourceFile.Text()[pos])) {
			ctx.validateReportRange(trimmed)
		}
	}
	return trimmed
}

// validateReportRange verifies that textRange is a valid, in-bounds,
// UTF-8-aligned byte span within ctx.SourceFile.Text(). Assumes
// requireReporter has already run.
func (ctx *RuleContext) validateReportRange(textRange core.TextRange) {
	text := ctx.SourceFile.Text()
	pos, end := textRange.Pos(), textRange.End()
	if pos < 0 || end < pos || end > len(text) {
		panic(fmt.Sprintf(
			"rule %q: invalid diagnostic range [%d, %d) for source file %q (len=%d)",
			ctx.reporter.ruleName,
			pos,
			end,
			ctx.SourceFile.FileName().AsString(),
			len(text),
		))
	}
	if splitsUTF8Rune(text, pos) || splitsUTF8Rune(text, end) {
		panic(fmt.Sprintf(
			"rule %q: diagnostic range [%d, %d) splits a UTF-8 rune in source file %q (len=%d)",
			ctx.reporter.ruleName,
			pos,
			end,
			ctx.SourceFile.FileName().AsString(),
			len(text),
		))
	}
}

// splitsUTF8Rune reports whether byte offset lands strictly inside a valid
// multi-byte UTF-8 sequence in text. Standalone non-UTF-8 continuation bytes
// (e.g. Latin-1 bytes in 0x80..0xBF) decode as 1-byte U+FFFD and do not split
// a multi-byte rune, so offsets pointing at them return false.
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

// shouldReportRange assumes requireReporter has already run.
func (ctx *RuleContext) shouldReportRange(textRange core.TextRange) bool {
	if ctx.DisableManager == nil {
		return true
	}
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
	ctx.validateReportRange(textRange)
	ctx.reportValidatedRange(textRange, msg, fixes, suggestions)
}

func (ctx *RuleContext) reportValidatedRange(textRange core.TextRange, msg RuleMessage, fixes *[]RuleFix, suggestions *[]RuleSuggestion) {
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
	ctx.validateReportRange(textRange)
	ctx.reportValidatedRangeWithDeferredFixes(textRange, msg, build)
}

func (ctx *RuleContext) reportValidatedRangeWithDeferredFixes(textRange core.TextRange, msg RuleMessage, build func() []RuleFix) {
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
	ctx.validateReportRange(textRange)
	ctx.reportValidatedRangeWithDeferredSuggestions(textRange, msg, build)
}

func (ctx *RuleContext) reportValidatedRangeWithDeferredSuggestions(textRange core.TextRange, msg RuleMessage, build func() []RuleSuggestion) {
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
	ctx.validateReportRange(textRange)
	ctx.reportValidatedRangeWithDeferredFixesAndSuggestions(textRange, msg, buildFixes, buildSuggestions)
}

func (ctx *RuleContext) reportValidatedRangeWithDeferredFixesAndSuggestions(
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
	ctx.reportValidatedRange(ctx.reportNodeRange(node), msg, nil, nil)
}

func (ctx *RuleContext) ReportNodeWithFixes(node *ast.Node, msg RuleMessage, fixes ...RuleFix) {
	ctx.requireReporter()
	ctx.reportValidatedRange(ctx.reportNodeRange(node), msg, &fixes, nil)
}

func (ctx *RuleContext) ReportNodeWithSuggestions(node *ast.Node, msg RuleMessage, suggestions ...RuleSuggestion) {
	ctx.requireReporter()
	ctx.reportValidatedRange(ctx.reportNodeRange(node), msg, nil, &suggestions)
}

// ReportNodeWithDeferredFixes is the node-keyed twin of
// ReportRangeWithDeferredFixes.
func (ctx *RuleContext) ReportNodeWithDeferredFixes(node *ast.Node, msg RuleMessage, build func() []RuleFix) {
	ctx.requireReporter()
	if build == nil {
		panic("rule: deferred fixes require a builder")
	}
	ctx.reportValidatedRangeWithDeferredFixes(ctx.reportNodeRange(node), msg, build)
}

// ReportNodeWithDeferredSuggestions is the node-keyed twin of
// ReportRangeWithDeferredSuggestions.
func (ctx *RuleContext) ReportNodeWithDeferredSuggestions(node *ast.Node, msg RuleMessage, build func() []RuleSuggestion) {
	ctx.requireReporter()
	if build == nil {
		panic("rule: deferred suggestions require a builder")
	}
	ctx.reportValidatedRangeWithDeferredSuggestions(ctx.reportNodeRange(node), msg, build)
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
	ctx.reportValidatedRangeWithDeferredFixesAndSuggestions(
		ctx.reportNodeRange(node),
		msg,
		buildFixes,
		buildSuggestions,
	)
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
