package lsp

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"

	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
)

// documentProgressiveDiagnostics implements the presentation and asynchronous
// admission ports of a progressive lint request. It does not decide producer
// order or eligibility; RunPipeline calls these capabilities in that order.
type documentProgressiveDiagnostics struct {
	server           *Server
	uri              lsproto.DocumentUri
	generation       uint64
	pluginGeneration string
	diagnostics      []rule.RuleDiagnostic
	lspDiagnostics   []*lsproto.Diagnostic
	enrichment       linter.DeferredPluginRun
}

func (p *documentProgressiveDiagnostics) close() {
	if p != nil && p.enrichment != nil {
		p.enrichment.Close()
		p.enrichment = nil
	}
}

func (p *documentProgressiveDiagnostics) PublishBaseline(
	_ context.Context,
	diagnostics []rule.RuleDiagnostic,
) {
	if diagnostics == nil {
		diagnostics = []rule.RuleDiagnostic{}
	}
	p.diagnostics = diagnostics
}

// publish commits a completed observation on the dispatch loop. In between
// calculation and publication, queued notifications may have closed the document
// or invalidated its inputs. Enrichment starts only after a valid baseline.
func (p *documentProgressiveDiagnostics) publish() {
	defer p.close()
	s := p.server
	if !s.initialized {
		return
	}
	if _, open := s.documents[p.uri]; !open || s.docGeneration[p.uri] != p.generation {
		return
	}
	if p.diagnostics == nil {
		delete(s.diagnostics, p.uri)
	} else {
		s.diagnostics[p.uri] = p.diagnostics
	}
	lspDiagnostics := p.lspDiagnostics
	if lspDiagnostics == nil {
		editorHasBOM := strings.HasPrefix(s.documents[p.uri], utils.BOM)
		lspDiagnostics = convertRuleDiagnosticsToLSP(p.diagnostics, editorHasBOM)
	}
	if err := s.PublishDiagnostics(s.backgroundCtx, &lsproto.PublishDiagnosticsParams{
		Uri:         p.uri,
		Diagnostics: lspDiagnostics,
	}); err != nil {
		log.Printf("Error publishing diagnostics: %v", err)
	}
	s.startDiagnosticEnrichment(s.backgroundCtx, p.uri, p.generation, p.pluginGeneration, p.enrichment)
	p.enrichment = nil // ownership transferred to the asynchronous executor
}

func (s *Server) invalidateOpenDocumentDiagnostics() {
	for uri := range s.documents {
		s.invalidateDocumentDiagnostics(uri)
	}
}

func (s *Server) invalidateDocumentDiagnostics(uri lsproto.DocumentUri) {
	s.docGeneration[uri]++
	s.cancelInflightPluginDispatch(uri)
	delete(s.diagnostics, uri)
	delete(s.diagnosticInputs, uri)
	delete(s.codeActionSuppressed, uri)
	if result := s.pendingDiagnosticResult; result != nil && result.uri == uri {
		result.close()
		s.drainGenerationReleases()
		s.pendingDiagnosticResult = nil
	}
}

// An editor update can change another document's dependency view even when its
// own text is unchanged. Use the Program store's affected owners and source-only
// observations' filesystem lookups. Unknown inputs must conservatively observe
// the new overlay, but cannot postpone an already pending calculation.
// Invalidation is immediate; dependent observations share the typing debounce
// so opening and closing transient overlays does not repeatedly lint consumers.
func (s *Server) invalidateDocumentInputs(uri lsproto.DocumentUri, owners []lsproto.DocumentUri) {
	s.invalidateDocumentInputsWithMode(uri, owners, false)
}

func (s *Server) invalidateDocumentInputsImmediate(uri lsproto.DocumentUri, owners []lsproto.DocumentUri) {
	s.invalidateDocumentInputsWithMode(uri, owners, true)
}

func (s *Server) invalidateDocumentInputsWithMode(
	uri lsproto.DocumentUri,
	owners []lsproto.DocumentUri,
	immediate bool,
) {
	s.invalidateDocumentDiagnostics(uri)
	if !s.initialized || !isDiskDocumentURI(uri) {
		return
	}
	invalidated := make(map[lsproto.DocumentUri]struct{}, len(owners)+1)
	invalidated[uri] = struct{}{}
	invalidateDependent := func(dependent lsproto.DocumentUri) {
		if _, done := invalidated[dependent]; done {
			return
		}
		if _, open := s.documents[dependent]; !open {
			return
		}
		invalidated[dependent] = struct{}{}
		s.invalidateDocumentDiagnostics(dependent)
		if immediate {
			s.queueDiagnostics(dependent)
		} else if _, pending := s.lintSchedule.pending[dependent]; !pending {
			s.scheduleLint(dependent)
		}
	}
	for _, owner := range owners {
		invalidateDependent(owner)
	}
	var identity config.PathIdentity
	identityResolved := false
	for document := range s.documents {
		if _, done := invalidated[document]; done || !isLintableScriptFile(document) {
			continue
		}
		if s.lintPrograms != nil && s.lintPrograms.hasTrackedProgram(document) {
			continue
		}
		if inputs, known := s.diagnosticInputs[document]; known {
			if !identityResolved {
				identity = config.FreezeFileIdentity(uriToPath(uri), s.fs)
				identityResolved = true
			}
			if !inputs.containsPath(identity.Path, s.fs) && !inputs.containsPath(identity.CanonicalPath, s.fs) {
				continue
			}
		}
		invalidateDependent(document)
	}
}

func (s *Server) refreshWatchedDiagnostics(update watchedFilesUpdate) {
	if !s.initialized {
		return
	}
	invalidated := make(map[lsproto.DocumentUri]struct{}, len(update.affectedOwners))
	for _, owner := range update.affectedOwners {
		if _, done := invalidated[owner]; done {
			continue
		}
		if _, open := s.documents[owner]; !open {
			continue
		}
		invalidated[owner] = struct{}{}
		s.invalidateDocumentDiagnostics(owner)
		s.queueDiagnostics(owner)
	}
	if len(update.changedPaths) == 0 {
		return
	}
	var identities []config.PathIdentity
	for document := range s.documents {
		if _, done := invalidated[document]; done || !isLintableScriptFile(document) {
			continue
		}
		if s.lintPrograms != nil && s.lintPrograms.hasTrackedProgram(document) {
			continue
		}
		if inputs, known := s.diagnosticInputs[document]; known {
			if identities == nil {
				identities = make([]config.PathIdentity, 0, len(update.changedPaths))
				for _, changedURI := range update.changedPaths {
					identities = append(identities, config.FreezeFileIdentity(uriToPath(changedURI), s.fs))
				}
			}
			matched := false
			for _, identity := range identities {
				if inputs.containsPath(identity.Path, s.fs) || inputs.containsPath(identity.CanonicalPath, s.fs) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		invalidated[document] = struct{}{}
		s.invalidateDocumentDiagnostics(document)
		s.queueDiagnostics(document)
	}
}

func sourcePositionToLSPWithCursor(cursor *utils.LineColumnCursor, sourceFile ast.SourceFileLike, pos int, editorHasBOM bool) lsproto.Position {
	if pos == -1 {
		return lsproto.Position{}
	}
	line, character := cursor.LineAndUTF16Column(sourceFile, pos)
	if editorHasBOM && line == 0 {
		character++
	}
	return lsproto.Position{Line: uint32(line), Character: uint32(character)}
}

func convertRuleDiagnosticsToLSP(diagnostics []rule.RuleDiagnostic, editorHasBOM bool) []*lsproto.Diagnostic {
	lspDiagnostics := make([]*lsproto.Diagnostic, 0, len(diagnostics))
	var cursor utils.LineColumnCursor
	for _, diagnostic := range diagnostics {
		lspDiagnostics = append(lspDiagnostics, convertRuleDiagnosticToLSPWithRange(diagnostic, lsproto.Range{
			Start: sourcePositionToLSPWithCursor(&cursor, diagnostic.SourceFile, diagnostic.Range.Pos(), editorHasBOM),
			End:   sourcePositionToLSPWithCursor(&cursor, diagnostic.SourceFile, diagnostic.Range.End(), editorHasBOM),
		}))
	}
	return lspDiagnostics
}

func convertRuleDiagnosticToLSP(ruleDiag rule.RuleDiagnostic, editorHasBOM bool) *lsproto.Diagnostic {
	return convertRuleDiagnosticToLSPWithRange(ruleDiag, lsproto.Range{
		Start: sourcePositionToLSP(ruleDiag.SourceFile, ruleDiag.Range.Pos(), editorHasBOM),
		End:   sourcePositionToLSP(ruleDiag.SourceFile, ruleDiag.Range.End(), editorHasBOM),
	})
}

func convertRuleDiagnosticToLSPWithRange(ruleDiag rule.RuleDiagnostic, diagRange lsproto.Range) *lsproto.Diagnostic {
	return &lsproto.Diagnostic{
		Range:    diagRange,
		Severity: ptrTo(lsproto.DiagnosticSeverity(ruleDiag.Severity.Int())),
		Source:   ptrTo("rslint"),
		Message:  lsproto.StringOrMarkupContent{String: ptrTo(fmt.Sprintf("[%s] %s", ruleDiag.RuleName, ruleDiag.Message.Description))},
	}
}

// pushDiagnostics runs the linter for the given URI and pushes results to the client.
// Must be called synchronously from the LSP message loop (not from a goroutine)
// because document and Program state belongs to that loop.
func (s *Server) pushDiagnostics(ctx context.Context, uri lsproto.DocumentUri) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.consumeDiagnosticRefresh()
	result := s.prepareDiagnostics(ctx, uri)
	if err := ctx.Err(); err != nil {
		// A canceled quick fix must release its prepared enrichment borrow
		// while leaving the background demand in place.
		result.close()
		s.drainGenerationReleases()
		return err
	}
	delete(s.lintSchedule.pending, uri)
	if result != nil {
		result.publish()
	}
	return nil
}

func (s *Server) prepareDiagnostics(ctx context.Context, uri lsproto.DocumentUri) *documentProgressiveDiagnostics {
	s.drainGenerationReleases()
	if !s.initialized || ctx.Err() != nil {
		return nil
	}

	if !isLintableScriptFile(uri) {
		return nil
	}

	// Supersede the previous enrichment before linting. The request-scoped
	// presentation adapter is stamped so the main loop can reject an older
	// asynchronous result.
	s.docGeneration[uri]++
	generation := s.docGeneration[uri]
	s.cancelInflightPluginDispatch(uri)
	delete(s.diagnosticInputs, uri)
	snapshot := s.documentLintSnapshot(uri)
	presentation := &documentProgressiveDiagnostics{
		server:           s,
		uri:              uri,
		generation:       generation,
		pluginGeneration: snapshot.pluginGeneration,
	}
	if snapshot.unavailable {
		s.releaseDocumentProgram(uri)
		return presentation
	}
	provider := &documentGenerationProvider{server: s, uri: uri, snapshot: snapshot}
	_, err := linter.RunPipeline(ctx, linter.NewProgressiveLintRequest(
		provider,
		linter.ArtifactDemand{
			Native: rule.EditDemandAll,
			Plugin: rule.EditDemandAll,
		},
		presentation,
	))
	if ctx.Err() != nil {
		presentation.close()
		return nil
	}
	if err != nil {
		log.Printf("Error running lint for push diagnostics: %v", err)
		presentation.diagnostics = nil
		presentation.close()
		var projectErr *documentProjectConfigError
		if ctx.Err() == nil && errors.As(err, &projectErr) {
			presentation.lspDiagnostics = []*lsproto.Diagnostic{{
				Severity: ptrTo(lsproto.DiagnosticSeverityError),
				Source:   ptrTo("rslint"),
				Message:  lsproto.StringOrMarkupContent{String: ptrTo(fmt.Sprintf("Project configuration error: %v", projectErr))},
			}}
		}
		return presentation
	}
	if provider.sourceOnlyInputs != nil {
		lookups := provider.sourceOnlyInputs.drain()
		// Freeze dependency identities before returning to the message loop.
		// Missing files and parents can later be opened from either side of an
		// alias, and a moved alias must not reinterpret an earlier observation.
		identities := provider.sourceOnlyInputs.Inner
		if !hostfs.HasCachedMetadata(identities) {
			identities = projectfs.CachedFS(identities)
		}
		for _, path := range lookups.seenFiles {
			identity := config.FreezeFileIdentity(path, identities)
			physical := identity.CanonicalPath
			if tspath.GetBaseFileName(path) == lintProgramDirectoryWatchName {
				physical = lintProgramDirectoryWatchInput(identity.CanonicalParentPath)
			}
			if physical != identity.Path {
				lookups.seenFiles = append(lookups.seenFiles, physical)
			}
		}
		if s.diagnosticInputs == nil {
			s.diagnosticInputs = make(map[lsproto.DocumentUri]lintProgramLookups)
		}
		s.diagnosticInputs[uri] = lookups
	}
	return presentation
}
