package lsp

import (
	"context"
	"log"

	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"

	"github.com/web-infra-dev/rslint/internal/config"
)

func (s *Server) handleDidOpen(ctx context.Context, params *lsproto.DidOpenTextDocumentParams) error {
	log.Printf("Handling didOpen: %s", params.TextDocument.Uri)

	uri := params.TextDocument.Uri
	content := params.TextDocument.Text

	s.documents[uri] = content
	var affected []lsproto.DocumentUri
	var resolvedIdentity *config.PathIdentity
	if s.lintPrograms != nil {
		existedOnDisk := false
		if s.fs != nil && isDiskDocumentURI(uri) {
			if rooted, ok := tspath.TryRootedFilePathFromAbsolute(uriToPath(uri)); ok {
				existedOnDisk = s.fs.FileExists(rooted)
			}
		}
		affected, resolvedIdentity = s.lintPrograms.didOpenWithIdentity(uri, content, existedOnDisk)
	}
	s.invalidateDocumentInputs(uri, affected)

	delete(s.coveredOpenURIs, uri)
	s.refreshUncoveredDocumentWithIdentity(ctx, uri, resolvedIdentity)
	if s.initialized {
		s.queueDiagnostics(uri)
	}
	return nil
}

func (s *Server) handleDidChange(ctx context.Context, params *lsproto.DidChangeTextDocumentParams) error {
	log.Printf("Handling didChange: %s (version %d)", params.TextDocument.Uri, params.TextDocument.Version)

	uri := params.TextDocument.Uri

	content, err := applyDocumentChanges(s.documents[uri], params.ContentChanges)
	if err != nil {
		// didChange is a notification, so the server cannot return an error to
		// request a retry. Keep the document on its previous content
		// instead of partially applying malformed input or sending an invalid
		// JSON-RPC response with a null request ID.
		log.Printf("Ignoring invalid didChange for %s: %v", uri, err)
		return nil
	}
	s.documents[uri] = content
	var affected []lsproto.DocumentUri
	var resolvedIdentity *config.PathIdentity
	if s.lintPrograms != nil {
		affected, resolvedIdentity = s.lintPrograms.didChangeWithIdentity(uri, s.documents[uri])
	}

	// A content version change supersedes plugin work immediately, not when the
	// debounce timer eventually starts the next lint. Otherwise an older worker
	// result can be published against the new buffer while the user is typing.
	s.invalidateDocumentInputs(uri, affected)

	if s.initialized {
		s.scheduleLint(uri)
	}
	s.refreshUncoveredDocumentWithIdentity(ctx, uri, resolvedIdentity)
	return nil
}

func (s *Server) handleDidSave(ctx context.Context, params *lsproto.DidSaveTextDocumentParams) error {
	log.Printf("Handling didSave: %s", params.TextDocument.Uri)
	uri := params.TextDocument.Uri

	// didChange is authoritative for the current content of an open document.
	// didSave may include the text that reached disk, but carries no document
	// version, so a save for an older buffer can arrive after a newer didChange.
	// Never replace the versioned document mirror with this unversioned snapshot.
	currentContent, open := s.documents[uri]
	forwardSave := shouldForwardDidSave(currentContent, open, params.Text)
	if !forwardSave {
		log.Printf("Ignoring stale didSave for open document %s", uri)
	}

	// The save refresh below includes this URI, so its pending debounce
	// would schedule redundant diagnostics.
	delete(s.lintSchedule.pending, uri)

	var update programStoreUpdate
	if s.lintPrograms != nil && forwardSave {
		update = s.lintPrograms.DidSave(uri, open)
	} else if forwardSave && isDiskDocumentURI(uri) && (!open || !isLintableScriptFile(uri)) {
		update.fullRefresh = true
	}

	delete(s.coveredOpenURIs, uri)
	delete(s.codeActionSuppressed, uri)
	s.refreshUncoveredDocument(ctx, uri)

	if s.initialized {
		if forwardSave {
			if update.fullRefresh {
				s.invalidateOpenDocumentDiagnostics()
				_ = s.RefreshDiagnostics(ctx)
			} else {
				// Saving a dependency can change open documents that share a
				// project or observed lookup without invalidating unrelated
				// projects.
				s.invalidateDocumentInputsImmediate(uri, update.affectedOwners)
				if open && isLintableScriptFile(uri) {
					s.queueDiagnostics(uri)
				}
			}
		} else {
			s.queueDiagnostics(uri)
		}
	}
	return nil
}

// New documents and moved directory aliases need their physical source
// chains in the committed generation. This uses the existing serialized full
// refresh once per uncovered physical directory. Config/watch refreshes can
// retry failures; content-only edits retain the last-good generation.
func (s *Server) refreshUncoveredDocument(ctx context.Context, uri lsproto.DocumentUri) {
	s.refreshUncoveredDocumentWithIdentity(ctx, uri, nil)
}

func (s *Server) refreshUncoveredDocumentWithIdentity(
	ctx context.Context,
	uri lsproto.DocumentUri,
	resolvedIdentity *config.PathIdentity,
) {
	if !s.configDiscoveryActive || !isDiskDocumentURI(uri) || !isLintableScriptFile(uri) {
		return
	}
	var identity config.PathIdentity
	if resolvedIdentity != nil {
		identity = *resolvedIdentity
	} else {
		identity = config.FreezeFileIdentity(uriToPath(uri), s.fs)
	}
	directory := lspGitDirectory(identity)
	if s.isDocumentGitDirectoryChecked(uri, directory) {
		return
	}
	if s.gitPolicy.CoversDirectory(directory) {
		s.markDocumentGitDirectoryChecked(uri, directory)
		return
	}
	if _, failed := s.failedGitPolicyDirectories[directory]; failed {
		s.markDocumentGitDirectoryChecked(uri, directory)
		return
	}
	if _, err := s.refreshConfig(ctx); err != nil {
		if s.failedGitPolicyDirectories == nil {
			s.failedGitPolicyDirectories = make(map[string]struct{})
		}
		s.failedGitPolicyDirectories[directory] = struct{}{}
		s.markDocumentGitDirectoryChecked(uri, directory)
		log.Printf("[rslint] Failed to collect Git policy for %s: %v", uri, err)
		return
	}
	if s.gitPolicy.CoversDirectory(directory) {
		s.markDocumentGitDirectoryChecked(uri, directory)
	}
}

func (s *Server) isDocumentGitDirectoryChecked(uri lsproto.DocumentUri, directory string) bool {
	if s.coveredOpenURIsPolicy != s.gitPolicy {
		clear(s.coveredOpenURIs)
		s.coveredOpenURIsPolicy = s.gitPolicy
		return false
	}
	checkedDir, checked := s.coveredOpenURIs[uri]
	return checked && checkedDir == directory
}

func (s *Server) markDocumentGitDirectoryChecked(uri lsproto.DocumentUri, directory string) {
	if s.coveredOpenURIsPolicy != s.gitPolicy {
		clear(s.coveredOpenURIs)
		s.coveredOpenURIsPolicy = s.gitPolicy
	}
	if s.coveredOpenURIs == nil {
		s.coveredOpenURIs = make(map[lsproto.DocumentUri]string)
	}
	s.coveredOpenURIs[uri] = directory
}

// shouldForwardDidSave suppresses only saves that are known to describe an
// older version of an open document. Saves without text and saves for documents
// not tracked as open still invalidate resident Programs to observe disk changes.
func shouldForwardDidSave(currentContent string, open bool, savedText *string) bool {
	return savedText == nil || !open || currentContent == *savedText
}

func (s *Server) handleDidClose(ctx context.Context, params *lsproto.DidCloseTextDocumentParams) error {
	log.Printf("Handling didClose: %s", params.TextDocument.Uri)
	uri := params.TextDocument.Uri
	delete(s.documents, uri)
	delete(s.coveredOpenURIs, uri)
	delete(s.codeActionSuppressed, uri)
	delete(s.lintSchedule.pending, uri)
	if len(s.documents) == 0 {
		s.clearFileConfigResolverTargetCaches()
	}
	// Bump (do NOT delete) the generation on close so any in-flight plugin
	// result for this URI is stale. Keeping the counter monotonic — rather
	// than resetting it to 0 on a later reopen — prevents a generation collision
	// where a pre-close worker result could match a freshly reopened document.
	var affected []lsproto.DocumentUri
	if s.lintPrograms != nil {
		affected = s.lintPrograms.DidClose(uri)
	}
	s.invalidateDocumentInputs(uri, affected)

	if s.initialized {
		// Push empty diagnostics to clear the client's display before closing
		if err := s.PublishDiagnostics(ctx, &lsproto.PublishDiagnosticsParams{
			Uri:         uri,
			Diagnostics: []*lsproto.Diagnostic{},
		}); err != nil {
			log.Printf("Error clearing diagnostics on close: %v", err)
		}
	}
	return nil
}
