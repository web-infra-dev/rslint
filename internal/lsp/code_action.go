package lsp

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"

	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

type codeActionSuppressionKey struct {
	configGeneration      uint64
	pluginGeneration      string
	gitPolicy             *config.GitPolicy
	jsOwnerIndex          *target.OwnerIndex
	fallbackOwnerIndex    *target.OwnerIndex
	configDiscoveryActive bool
	unavailableCount      int
}

type cachedCodeActionSuppression struct {
	canonicalPath       string
	canonicalParentPath string
	suppressed          bool
}

const codeActionKindSourceFixAllRslint = lsproto.CodeActionKind("source.fixAll.rslint")

func ruleFixToTextEdit(sourceFile ast.SourceFileLike, fix rule.RuleFix, editorHasBOM bool) *lsproto.TextEdit {
	return &lsproto.TextEdit{
		Range: lsproto.Range{
			Start: sourcePositionToLSP(sourceFile, fix.Range.Pos(), editorHasBOM),
			End:   sourcePositionToLSP(sourceFile, fix.Range.End(), editorHasBOM),
		},
		NewText: fix.Text,
	}
}
func (s *Server) handleCodeAction(ctx context.Context, params *lsproto.CodeActionParams) (lsproto.CodeActionResponse, error) {
	uri := params.TextDocument.Uri

	// Handle source.fixAll requests (triggered by editor.codeActionsOnSave)
	if isFixAllRequest(params.Context) {
		return s.handleFixAllCodeAction(ctx, uri)
	}
	if err := s.flushDocumentDiagnostics(ctx, uri); err != nil {
		return lsproto.CodeActionResponse{}, err
	}

	// Fast path: cursor moves on clean files have no quick-fix diagnostics, so
	// skip config/filesystem snapshot work completely.
	ruleDiagnostics := s.diagnostics[uri]
	if len(ruleDiagnostics) == 0 {
		return lsproto.CodeActionResponse{
			CommandOrCodeActionArray: &[]lsproto.CommandOrCodeAction{},
		}, nil
	}

	if s.isDocumentCodeActionSuppressed(uri) {
		return lsproto.CodeActionResponse{CommandOrCodeActionArray: &[]lsproto.CommandOrCodeAction{}}, nil
	}

	var codeActions []lsproto.CommandOrCodeAction
	docText, docOpen := s.documents[uri]
	editorHasBOM := strings.HasPrefix(docText, utils.BOM)
	strippedDocText := docText
	bomBytes := 0
	if editorHasBOM {
		bomBytes = len(utils.BOM)
		strippedDocText = docText[bomBytes:]
	}
	// Convert the requested LSP range to byte offsets once so non-overlapping
	// diagnostics are skipped via integer comparisons instead of binary
	// searches and UTF-16 scans per diagnostic.
	var reqStart, reqEnd int
	useByteOffsets := docOpen &&
		lsproto.ComparePositions(params.Range.Start, params.Range.End) <= 0 &&
		!hasECMAOnlyLineBreak(docText)
	if useByteOffsets {
		reqStart, reqEnd = singleEditOffsets(docText, params.Range.Start, params.Range.End)
	}

	var checkedTextData *byte
	var checkedTextMatched bool
	// Find diagnostics that overlap with the requested range
	for _, ruleDiag := range ruleDiagnostics {
		if useByteOffsets && ruleDiag.SourceFile != nil {
			sfText := ruleDiag.SourceFile.Text()
			textMatches := false
			if len(sfText) == len(strippedDocText) {
				if len(sfText) == 0 || unsafe.StringData(sfText) == unsafe.StringData(strippedDocText) {
					textMatches = true
				} else if data := unsafe.StringData(sfText); data == checkedTextData {
					textMatches = checkedTextMatched
				} else {
					textMatches = sfText == strippedDocText
					checkedTextData = data
					checkedTextMatched = textMatches
				}
			}
			if textMatches {
				pos := ruleDiag.Range.Pos()
				end := ruleDiag.Range.End()
				if pos >= -1 && end >= pos && end <= len(strippedDocText) {
					var diagStart, diagEnd int
					if pos >= 0 {
						diagStart = pos + bomBytes
					}
					if end >= 0 {
						diagEnd = end + bomBytes
					}
					if diagEnd < reqStart || reqEnd < diagStart {
						continue
					}
				}
			}
		}
		// Check if diagnostic range overlaps with requested range
		diagRange := lsproto.Range{
			Start: sourcePositionToLSP(ruleDiag.SourceFile, ruleDiag.Range.Pos(), editorHasBOM),
			End:   sourcePositionToLSP(ruleDiag.SourceFile, ruleDiag.Range.End(), editorHasBOM),
		}

		if rangesOverlap(diagRange, params.Range) {
			lspDiagnostic := convertRuleDiagnosticToLSPWithRange(ruleDiag, diagRange)

			// Add code action for fixes
			codeAction := createCodeActionFromRuleDiagnostic(ruleDiag, uri, editorHasBOM, lspDiagnostic)
			if codeAction != nil {
				codeActions = append(codeActions, lsproto.CommandOrCodeAction{
					Command:    nil,
					CodeAction: codeAction,
				})
			}
			// add extract disable rule actions
			disableActions := createDisableRuleActions(ruleDiag, uri, lspDiagnostic)
			codeActions = append(codeActions, disableActions...)

			// Add code actions for suggestions
			if ruleDiag.Suggestions != nil {
				for _, suggestion := range *ruleDiag.Suggestions {
					suggestionAction := createCodeActionFromSuggestion(ruleDiag, suggestion, uri, editorHasBOM, lspDiagnostic)
					if suggestionAction != nil {
						codeActions = append(codeActions, lsproto.CommandOrCodeAction{
							Command:    nil,
							CodeAction: suggestionAction,
						})
					}
				}
			}
		}
	}

	return lsproto.CodeActionResponse{
		CommandOrCodeActionArray: &codeActions,
	}, nil
}

// hasECMAOnlyLineBreak reports whether text contains ECMAScript U+2028 or
// U+2029 line terminators, which scanner.GetECMALineAndUTF16CharacterOfPosition
// treats as line breaks while LSP's CR/LF/CRLF line map does not.
func hasECMAOnlyLineBreak(text string) bool {
	return strings.Contains(text, "\u2028") || strings.Contains(text, "\u2029")
}

func (s *Server) currentCodeActionSuppressionKey() codeActionSuppressionKey {
	return codeActionSuppressionKey{
		configGeneration:      s.configGeneration,
		pluginGeneration:      s.eslintPluginConfigGeneration,
		gitPolicy:             s.gitPolicy,
		jsOwnerIndex:          s.jsConfigOwnerIndex,
		fallbackOwnerIndex:    s.fallbackConfigOwnerIndex,
		configDiscoveryActive: s.configDiscoveryActive,
		unavailableCount:      len(s.jsUnavailableConfigs),
	}
}

// isDocumentCodeActionSuppressed reports whether quick-fix code actions for
// uri must be suppressed because the document's owning configuration is
// unavailable (such as a broken config or uncovered moved alias) or
// globally ignored. Unlike documentLintSnapshot, it skips workspace-boundary
// discovery and tsconfig glob resolution because quick-fix dispatch consumes
// cached diagnostics and never constructs a Program. Results are cached per
// (uri, configGeneration, resolved physical identity) so moved symlinks
// into ignored or uncovered directories immediately bypass stale cache hits.
func (s *Server) isDocumentCodeActionSuppressed(uri lsproto.DocumentUri) bool {
	key := s.currentCodeActionSuppressionKey()
	if s.codeActionSuppressedKey != key {
		clear(s.codeActionSuppressed)
		s.codeActionSuppressedKey = key
	}
	target := lspTargetIdentity(uriToPath(uri), s.fs)
	if entry, cached := s.codeActionSuppressed[uri]; cached &&
		entry.canonicalPath == target.CanonicalPath &&
		entry.canonicalParentPath == target.CanonicalParentPath {
		return entry.suppressed
	}
	selection := s.selectDocumentConfig(target)
	suppressed := selection.unavailable || selection.resolved.GloballyIgnored
	if !suppressed && selection.configKey != "" {
		_, suppressed = s.jsUnavailableConfigs[selection.configKey]
	}
	if s.codeActionSuppressed == nil {
		s.codeActionSuppressed = make(map[lsproto.DocumentUri]cachedCodeActionSuppression)
	}
	s.codeActionSuppressed[uri] = cachedCodeActionSuppression{
		canonicalPath:       target.CanonicalPath,
		canonicalParentPath: target.CanonicalParentPath,
		suppressed:          suppressed,
	}
	return suppressed
}

// isFixAllRequest returns true if the code action context requests source.fixAll actions.
func isFixAllRequest(ctx *lsproto.CodeActionContext) bool {
	if ctx == nil || ctx.Only == nil {
		return false
	}
	for _, kind := range *ctx.Only {
		if kind == lsproto.CodeActionKindSourceFixAll || kind == codeActionKindSourceFixAllRslint {
			return true
		}
	}
	return false
}

// handleFixAllCodeAction computes all auto-fixes for the given URI using
// bounded rounds: each observation lints an isolated overlay and each non-empty
// planned change set advances it by one round, until stable or the linter-owned
// product limit.
// This handles cascading fixes (e.g. no-wrapper-object-types fix triggers no-inferrable-types).
// It does NOT push diagnostics or update s.diagnostics — that is left to the
// subsequent didSave handler in the normal save flow.
func (s *Server) handleFixAllCodeAction(ctx context.Context, uri lsproto.DocumentUri) (lsproto.CodeActionResponse, error) {
	empty := lsproto.CodeActionResponse{CommandOrCodeActionArray: &[]lsproto.CommandOrCodeAction{}}

	// Fix-all computes speculative edits and does not publish diagnostics. Keep
	// pending diagnostics even when no edits are produced or applied by the client.

	if !s.initialized {
		return empty, nil
	}
	if !isLintableScriptFile(uri) {
		return empty, nil
	}
	snapshot := s.documentLintSnapshot(uri)
	if snapshot.unavailable {
		return empty, nil
	}
	originalContent := s.documents[uri]
	provider := s.newSpeculativeGenerationProvider(uri, originalContent, snapshot)

	// Bound eslint-plugin reverse requests across the whole fix-all operation.
	// Native work remains on the caller context because it is in-process; once
	// this plugin budget expires, later observations continue native-only.
	budgetedDispatch, cancelPlugin := s.pluginDispatchWithinBudget(ctx, snapshot.pluginGeneration)
	defer cancelPlugin()
	pipelineResult, err := linter.RunPipeline(ctx, linter.NewAutofixRequest(
		provider,
		linter.ObservationPolicy{
			Demand: linter.ArtifactDemand{
				Native: rule.EditDemandAutofix,
				Plugin: rule.EditDemandAutofix,
			},
			Plugin:        linter.PluginAfterNativeJoined,
			PluginFailure: linter.PluginDiscardOnFailure,
		},
		linter.AutofixPolicy{
			StopOnTargetSyntaxErrors: true,
		},
		budgetedDispatch,
	))
	reportFixAllPluginOutcomes(uri, pipelineResult.PluginOutcomes())
	if err != nil {
		// Preserve the established LSP policy: a later observation failure still
		// returns the pipeline's earlier, valid request-local memory result.
		log.Printf("Error running lint for fixAll: %v", err)
	}
	currentContent, contentErr := speculativeContentFromResult(
		pipelineResult,
		snapshot.target.Path,
		originalContent,
	)
	if contentErr != nil {
		return empty, contentErr
	}

	if currentContent == originalContent {
		return empty, nil
	}

	// Produce a single TextEdit that replaces the entire document content.
	// Individual per-fix TextEdits cannot be composed across rounds (offsets shift),
	// so we replace the whole document with the final result.
	lastLine, lastChar := computeEndPosition(originalContent)

	codeAction := &lsproto.CodeAction{
		Title: "Fix all rslint auto-fixable problems",
		Kind:  ptrTo(codeActionKindSourceFixAllRslint),
		Edit: &lsproto.WorkspaceEdit{
			Changes: &map[lsproto.DocumentUri][]*lsproto.TextEdit{
				uri: {
					{
						Range: lsproto.Range{
							Start: lsproto.Position{Line: 0, Character: 0},
							End:   lsproto.Position{Line: uint32(lastLine), Character: uint32(lastChar)},
						},
						NewText: currentContent,
					},
				},
			},
		},
	}

	return lsproto.CodeActionResponse{
		CommandOrCodeActionArray: &[]lsproto.CommandOrCodeAction{
			{CodeAction: codeAction},
		},
	}, nil
}

func speculativeContentFromResult(
	result linter.PipelineResult,
	targetPath string,
	originalContent string,
) (string, error) {
	applied, ok := result.AppliedFixes()
	if !ok || len(applied.FinalChanges) == 0 {
		return originalContent, nil
	}
	if len(applied.FinalChanges) != 1 || applied.FinalChanges[0].Path != targetPath {
		return "", fmt.Errorf("invalid LSP fix result for %q", targetPath)
	}
	return applied.FinalChanges[0].After, nil
}

func reportFixAllPluginOutcomes(uri lsproto.DocumentUri, records []linter.PluginDispatchRecord) {
	// A failed observation must not hide protocol notices produced by later
	// observations. Consume every structured notice before coalescing repeated
	// whole-operation transport failures to one log entry.
	for _, record := range records {
		reportLSPPluginProtocolNotices(record.Notices)
	}
	for _, record := range records {
		err := record.DispatchError
		if err == nil {
			continue
		}
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			log.Printf("[rslint] eslint-plugin fixAll for %s timed out (client unresponsive); applying native-only fixes", uri)
		case errors.Is(err, context.Canceled):
		default:
			log.Printf("[rslint] eslint-plugin fixAll lint error for %s: %v", uri, err)
		}
		// One whole-operation budget can make every later observation report the
		// same terminal error; one log entry is sufficient.
		return
	}
}

// computeEndPosition returns the line and UTF-16 character offset of the end
// of a text string, suitable for constructing an LSP Range that covers the
// entire document. Uses core.UTF16Len for correct UTF-16 code unit counting.
func computeEndPosition(text string) (int, int) {
	line := 0
	lastLineStart := 0
	for i := range len(text) {
		if text[i] == '\n' {
			line++
			lastLineStart = i + 1
		}
	}
	return line, int(core.UTF16Len(text[lastLineStart:]))
}

// Helper function to check if two ranges overlap
func rangesOverlap(a, b lsproto.Range) bool {
	// Ranges overlap if a starts before or at b's end AND b starts before or at a's end
	aStartsBefore := a.Start.Line < b.End.Line ||
		(a.Start.Line == b.End.Line && a.Start.Character <= b.End.Character)
	bStartsBefore := b.Start.Line < a.End.Line ||
		(b.Start.Line == a.End.Line && b.Start.Character <= a.End.Character)

	return aStartsBefore && bStartsBefore
}

// Helper function to create a code action from a rule diagnostic
func createCodeActionFromRuleDiagnostic(ruleDiag rule.RuleDiagnostic, uri lsproto.DocumentUri, editorHasBOM bool, lspDiagnostic *lsproto.Diagnostic) *lsproto.CodeAction {
	fixes := ruleDiag.Fixes()
	if len(fixes) == 0 {
		return nil
	}

	// Convert rule fixes to LSP text edits
	var textEdits []*lsproto.TextEdit
	for _, fix := range fixes {
		textEdits = append(textEdits, ruleFixToTextEdit(ruleDiag.SourceFile, fix, editorHasBOM))
	}

	// Create workspace edit
	workspaceEdit := &lsproto.WorkspaceEdit{
		Changes: &map[lsproto.DocumentUri][]*lsproto.TextEdit{
			uri: textEdits,
		},
	}

	return &lsproto.CodeAction{
		Title:       "Fix: " + ruleDiag.Message.Description,
		Kind:        ptrTo(lsproto.CodeActionKind("quickfix")),
		Edit:        workspaceEdit,
		Diagnostics: &[]*lsproto.Diagnostic{lspDiagnostic},
		IsPreferred: ptrTo(true), // Mark auto-fixes as preferred
	}
}

// Helper function to create a code action from a rule suggestion
func createCodeActionFromSuggestion(ruleDiag rule.RuleDiagnostic, suggestion rule.RuleSuggestion, uri lsproto.DocumentUri, editorHasBOM bool, lspDiagnostic *lsproto.Diagnostic) *lsproto.CodeAction {
	fixes := suggestion.Fixes()
	if len(fixes) == 0 {
		return nil
	}

	// Convert rule fixes to LSP text edits
	var textEdits []*lsproto.TextEdit
	for _, fix := range fixes {
		textEdits = append(textEdits, ruleFixToTextEdit(ruleDiag.SourceFile, fix, editorHasBOM))
	}

	// Create workspace edit
	workspaceEdit := &lsproto.WorkspaceEdit{
		Changes: &map[lsproto.DocumentUri][]*lsproto.TextEdit{
			uri: textEdits,
		},
	}

	return &lsproto.CodeAction{
		Title:       "Suggestion: " + suggestion.Message.Description,
		Kind:        ptrTo(lsproto.CodeActionKind("quickfix")),
		Edit:        workspaceEdit,
		Diagnostics: &[]*lsproto.Diagnostic{lspDiagnostic},
		IsPreferred: ptrTo(false), // Mark suggestions as not preferred
	}
}

// Helper function to create disable rule actions for diagnostics without fixes
func createDisableRuleActions(ruleDiag rule.RuleDiagnostic, uri lsproto.DocumentUri, lspDiagnostic *lsproto.Diagnostic) []lsproto.CommandOrCodeAction {
	if ruleDiag.Origin == rule.DiagnosticOriginTypeScript {
		return nil
	}
	var actions []lsproto.CommandOrCodeAction

	// Action 1: Disable rule for this line
	disableLineAction := createDisableRuleForLineAction(ruleDiag, uri, lspDiagnostic)
	if disableLineAction != nil {
		actions = append(actions, lsproto.CommandOrCodeAction{
			Command:    nil,
			CodeAction: disableLineAction,
		})
	}

	// Action 2: Disable rule for entire file
	disableFileAction := createDisableRuleForFileAction(ruleDiag, uri, lspDiagnostic)
	if disableFileAction != nil {
		actions = append(actions, lsproto.CommandOrCodeAction{
			Command:    nil,
			CodeAction: disableFileAction,
		})
	}

	return actions
}

// Helper function to create a "disable rule for this line" action
func createDisableRuleForLineAction(ruleDiag rule.RuleDiagnostic, uri lsproto.DocumentUri, lspDiagnostic *lsproto.Diagnostic) *lsproto.CodeAction {
	// Get the line where the diagnostic occurs
	lineStart := lspDiagnostic.Range.Start.Line

	// Create text edit to add rslint-disable-next-line comment
	disableComment := fmt.Sprintf("// rslint-disable-next-line %s\n", ruleDiag.RuleName)

	// Find the start of the line to insert the comment
	lineStartPos := lsproto.Position{Line: lineStart, Character: 0}

	textEdit := &lsproto.TextEdit{
		Range: lsproto.Range{
			Start: lineStartPos,
			End:   lineStartPos,
		},
		NewText: disableComment,
	}

	workspaceEdit := &lsproto.WorkspaceEdit{
		Changes: &map[lsproto.DocumentUri][]*lsproto.TextEdit{
			uri: {textEdit},
		},
	}

	return &lsproto.CodeAction{
		Title:       fmt.Sprintf("Disable %s for this line", ruleDiag.RuleName),
		Kind:        ptrTo(lsproto.CodeActionKind("quickfix")),
		Edit:        workspaceEdit,
		Diagnostics: &[]*lsproto.Diagnostic{lspDiagnostic},
		IsPreferred: ptrTo(false),
	}
}

// Helper function to create a "disable rule for entire file" action
func createDisableRuleForFileAction(ruleDiag rule.RuleDiagnostic, uri lsproto.DocumentUri, lspDiagnostic *lsproto.Diagnostic) *lsproto.CodeAction {
	// Create text edit to add rslint-disable comment at the top of the file
	disableComment := fmt.Sprintf("/* rslint-disable %s */\n", ruleDiag.RuleName)

	// Insert at the very beginning of the file
	fileStartPos := lsproto.Position{Line: 0, Character: 0}

	textEdit := &lsproto.TextEdit{
		Range: lsproto.Range{
			Start: fileStartPos,
			End:   fileStartPos,
		},
		NewText: disableComment,
	}

	workspaceEdit := &lsproto.WorkspaceEdit{
		Changes: &map[lsproto.DocumentUri][]*lsproto.TextEdit{
			uri: {textEdit},
		},
	}

	return &lsproto.CodeAction{
		Title:       fmt.Sprintf("Disable %s for entire file", ruleDiag.RuleName),
		Kind:        ptrTo(lsproto.CodeActionKind("quickfix")),
		Edit:        workspaceEdit,
		Diagnostics: &[]*lsproto.Diagnostic{lspDiagnostic},
		IsPreferred: ptrTo(false),
	}
}
