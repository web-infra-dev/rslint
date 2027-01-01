package lsp

import (
	"context"
	stdjson "encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"

	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// methodPluginLint is the server→client reverse request that asks the
// VS Code extension to run a batch of ESLint-plugin rules in its worker pool
// and return the diagnostics. It is the LSP equivalent of the CLI's
// `pluginLint` IPC request.
const methodPluginLint = lsproto.Method("rslint/pluginLint")
const methodTypeService = lsproto.Method("rslint/typeService")

// deriveLSPRuleCatalog preserves the LSP's established generation gate: an
// empty object-form plugin rule name is not resolvable in Go, even though the
// CLI and API historically accepted the same metadata.
func deriveLSPRuleCatalog(
	base *ruleruntime.Catalog,
	plugins []config.EslintPluginEntry,
) (*ruleruntime.Catalog, []string) {
	filtered := make([]config.EslintPluginEntry, 0, len(plugins))
	for _, plugin := range plugins {
		ruleNames := make([]string, 0, len(plugin.RuleNames))
		for _, ruleName := range plugin.RuleNames {
			if ruleName != "" {
				ruleNames = append(ruleNames, ruleName)
			}
		}
		filtered = append(filtered, config.EslintPluginEntry{
			Prefix:    plugin.Prefix,
			RuleNames: ruleNames,
		})
	}
	return base.ForESLintPlugins(filtered)
}

// installEslintPluginDispatch lazily builds the dispatcher closure once. It
// sends one plugin-lint batch over the reverse request and decodes the
// result. Reused across all files/keystrokes; only touches sendRequest
// (goroutine-safe), so the closure itself may run off the dispatch loop.
//
// Called from the main dispatch loop (pushDiagnostics) before spawning the
// plugin goroutine, so the lazy assignment never races.
func (s *Server) installEslintPluginDispatch() linter.EslintPluginDispatchFunc {
	if s.eslintPluginDispatch == nil {
		s.eslintPluginDispatch = func(ctx context.Context, req linter.EslintPluginLintRequest) (*linter.EslintPluginLintResult, error) {
			raw, err := s.sendRequest(ctx, methodPluginLint, req)
			if err != nil {
				return nil, err
			}
			// raw is already-decoded JSON (map/slice); re-marshal then decode
			// it into the typed result.
			data, err := stdjson.Marshal(raw)
			if err != nil {
				return nil, fmt.Errorf("marshal pluginLint result: %w", err)
			}
			var res linter.EslintPluginLintResult
			if err := stdjson.Unmarshal(data, &res); err != nil {
				return nil, fmt.Errorf("decode pluginLint result: %w", err)
			}
			return &res, nil
		}
	}
	return s.eslintPluginDispatch
}

func (p *documentProgressiveDiagnostics) Submit(
	_ context.Context,
	run linter.DeferredPluginRun,
) {
	p.enrichment = run
}

// startDiagnosticEnrichment implements the progressive request's asynchronous
// executor port after the baseline commits. RunPipeline decides eligibility;
// this adapter supplies transport, deadline, cancellation, and stale-result admission.
func (s *Server) startDiagnosticEnrichment(
	parentCtx context.Context,
	uri lsproto.DocumentUri,
	generation uint64,
	pluginGeneration string,
	run linter.DeferredPluginRun,
) {
	if run == nil {
		return
	}
	baseDispatch := s.pluginDispatchForGeneration(pluginGeneration)

	// Bound the reverse request as a backstop: even with supersede-cancel, a
	// client that neither answers nor is ever superseded (the user stops typing)
	// would otherwise leak this goroutine + its pendingServerRequests entry.
	timeout := s.pluginReverseTimeout
	if timeout <= 0 {
		timeout = defaultPluginReverseTimeout
	}
	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	dispatch := linter.EslintPluginDispatchFunc(func(callCtx context.Context, req linter.EslintPluginLintRequest) (*linter.EslintPluginLintResult, error) {
		if len(req.RetiredTypeServices) != 0 && len(req.Files) == 0 {
			return s.retirePluginTypeServices(parentCtx, ctx, callCtx, pluginGeneration, baseDispatch, req)
		}
		return baseDispatch(callCtx, req)
	})

	// Register so a later supersede or close can cancel the request. sendRequest
	// forwards that context cancellation to the client.
	handle := &pluginDispatchHandle{cancel: cancel, done: make(chan struct{})}
	s.inflightPluginDispatchMu.Lock()
	s.inflightPluginDispatch[uri] = handle
	s.inflightPluginDispatchMu.Unlock()

	go func() {
		defer close(handle.done)
		defer cancel()
		defer s.clearInflightPluginDispatch(uri, handle)
		outcome, runErr := run.Run(ctx, dispatch)
		reportLSPPluginProtocolNotices(outcome.Notices)
		err := errors.Join(runErr, outcome.DispatchError)
		// Categorize like the fixAll sibling: a superseded
		// batch (context.Canceled) is silent; a client that never answered within
		// pluginReverseTimeout (context.DeadlineExceeded) is benign and expected —
		// it gets an info-level note, not an error. Only a genuine failure is an
		// error. Generation already guards staleness, so a non-delivered result
		// just leaves the pass native-only.
		if err != nil {
			switch {
			case errors.Is(err, context.Canceled):
			case errors.Is(err, context.DeadlineExceeded):
				log.Printf("[rslint] eslint-plugin lint for %s timed out (client unresponsive); leaving it native-only", uri)
			default:
				log.Printf("[rslint] eslint-plugin lint error for %s: %v", uri, err)
			}
			return
		}
		// Deliver the freshly-computed result. Prefer the buffered send so a valid
		// result is never raced away by a deadline that expired in the gap between
		// the worker returning and this select; fall back to the ctx.Done() drop
		// only if the buffer is genuinely full (dispatch loop not draining).
		result := pluginLintResult{uri: uri, generation: generation, diags: outcome.Diagnostics}
		select {
		case s.pluginResultCh <- result:
		default:
			select {
			case s.pluginResultCh <- result:
			case <-ctx.Done():
			}
		}
	}()
}

func reportLSPPluginProtocolNotices(notices []linter.EslintPluginProtocolNotice) {
	writeLSPPluginProtocolNotices(os.Stderr, notices)
}

func writeLSPPluginProtocolNotices(w io.Writer, notices []linter.EslintPluginProtocolNotice) {
	for _, notice := range notices {
		switch notice.Kind {
		case linter.EslintPluginMissingFileResult:
			fmt.Fprintf(w, "rslint: plugin-lint returned no result for %q\n", notice.FilePath)
		case linter.EslintPluginUnconfiguredDiagnostic:
			fmt.Fprintf(w, "rslint: plugin diagnostic for unconfigured rule %q in %q\n", notice.RuleName, notice.FilePath)
		case linter.EslintPluginTypeServiceRetirementFailed:
			if !errors.Is(notice.Err, context.Canceled) {
				fmt.Fprintf(w, "rslint: retire plugin type services: %v\n", notice.Err)
			}
		}
	}
}

// cancelInflightPluginDispatch cancels and $/cancelRequests the in-flight
// background plugin dispatch for uri, if any. Called when a newer prepared
// document generation supersedes it or the document closes (handleDidClose).
func (s *Server) cancelInflightPluginDispatch(uri lsproto.DocumentUri) {
	defer s.drainGenerationReleases()
	s.inflightPluginDispatchMu.Lock()
	handle, ok := s.inflightPluginDispatch[uri]
	if ok {
		delete(s.inflightPluginDispatch, uri)
	}
	s.inflightPluginDispatchMu.Unlock()
	if !ok {
		return
	}
	handle.cancel()
	if handle.done != nil {
		<-handle.done
	}
}

// The dispatch loop owns resident Program finalization and watcher coverage.
// A completed typed borrow only queues that existing finalizer; cancel/join
// never waits for the loop it is currently running on.
func (s *Server) queueGenerationRelease(release linter.ReleaseFunc) {
	s.generationReleaseMu.Lock()
	s.generationReleases = append(s.generationReleases, release)
	s.generationReleaseMu.Unlock()
	select {
	case s.generationReleaseReady <- struct{}{}:
	default:
	}
}

func (s *Server) drainGenerationReleases() {
	for {
		s.generationReleaseMu.Lock()
		releases := s.generationReleases
		s.generationReleases = nil
		s.generationReleaseMu.Unlock()
		if len(releases) == 0 {
			return
		}
		for _, release := range releases {
			release()
		}
	}
}

func (s *Server) finishGenerationReleases() {
	s.shuttingDown.Store(true)
	s.pendingDiagnosticResult.close()
	s.pendingDiagnosticResult = nil
	s.inflightPluginDispatchMu.Lock()
	handles := make([]*pluginDispatchHandle, 0, len(s.inflightPluginDispatch))
	for _, handle := range s.inflightPluginDispatch {
		handles = append(handles, handle)
		handle.cancel()
	}
	s.inflightPluginDispatchMu.Unlock()
	for _, handle := range handles {
		if handle.done != nil {
			<-handle.done
		}
	}
	s.drainGenerationReleases()
}

// clearInflightPluginDispatch removes handle from the registry once its
// goroutine finishes, but only if a later dispatch has not already replaced it.
func (s *Server) clearInflightPluginDispatch(uri lsproto.DocumentUri, handle *pluginDispatchHandle) {
	s.inflightPluginDispatchMu.Lock()
	if s.inflightPluginDispatch[uri] == handle {
		delete(s.inflightPluginDispatch, uri)
	}
	s.inflightPluginDispatchMu.Unlock()
}

// mergePluginDiagnostics merges a plugin lint result into s.diagnostics and
// re-publishes. Runs ONLY on the main dispatch loop (it writes the lock-free
// s.diagnostics map). Stale results (a newer relint bumped the generation, or
// the document was closed) are dropped.
func (s *Server) mergePluginDiagnostics(r pluginLintResult) {
	// Drain any release finalizers queued before this worker delivered its
	// result so matched late dependency updates bump docGeneration first.
	s.drainGenerationReleases()
	if s.docGeneration[r.uri] != r.generation {
		return // superseded by a newer lint, or doc closed (generation cleared)
	}
	if _, open := s.documents[r.uri]; !open {
		return // document closed between dispatch and result
	}

	// Filesystem aliases can change without a document/config generation bump.
	// Recheck admission before committing asynchronous results to the editor.
	snapshot := s.documentLintSnapshot(r.uri)
	if snapshot.unavailable || snapshot.resolvedConfig.GloballyIgnored {
		delete(s.diagnostics, r.uri)
		if err := s.PublishDiagnostics(s.backgroundCtx, &lsproto.PublishDiagnosticsParams{
			Uri: r.uri, Diagnostics: []*lsproto.Diagnostic{},
		}); err != nil {
			log.Printf("[rslint] Error clearing plugin diagnostics for excluded target: %v", err)
		}
		return
	}

	// Append plugin diagnostics to the native ones already stored for this
	// generation. handleCodeAction reads s.diagnostics[uri], so plugin
	// quick fixes / suggestions become available too.
	merged := append(s.diagnostics[r.uri], r.diags...)
	s.diagnostics[r.uri] = merged

	editorHasBOM := strings.HasPrefix(s.documents[r.uri], utils.BOM)
	lspDiags := convertRuleDiagnosticsToLSP(merged, editorHasBOM)
	if err := s.PublishDiagnostics(s.backgroundCtx, &lsproto.PublishDiagnosticsParams{
		Uri:         r.uri,
		Diagnostics: lspDiags,
	}); err != nil {
		log.Printf("[rslint] Error publishing plugin diagnostics: %v", err)
	}
}

func (s *Server) pluginRetirementAllowed(parentCtx context.Context, generation string) bool {
	if s.shuttingDown.Load() {
		return false
	}
	if parentCtx != nil && parentCtx.Err() != nil {
		return false
	}
	if s.backgroundCtx != nil && s.backgroundCtx.Err() != nil {
		return false
	}
	if active := s.activePluginGeneration.Load(); active != nil && *active != generation {
		return false
	}
	return true
}

func (s *Server) retirePluginTypeServices(
	parentCtx context.Context,
	budgetCtx context.Context,
	runCtx context.Context,
	generation string,
	dispatch linter.EslintPluginDispatchFunc,
	req linter.EslintPluginLintRequest,
) (*linter.EslintPluginLintResult, error) {
	if !s.pluginRetirementAllowed(parentCtx, generation) {
		return &linter.EslintPluginLintResult{}, nil
	}
	retireParent := parentCtx
	if retireParent == nil {
		retireParent = context.Background()
	}
	retireTimeout := 2 * time.Second
	if runCtx != nil {
		if dl, ok := runCtx.Deadline(); ok {
			if rem := time.Until(dl); rem < retireTimeout {
				retireTimeout = max(rem, 0)
			}
		}
	}
	var budgetDone <-chan struct{}
	if budgetCtx != nil {
		budgetDone = budgetCtx.Done()
	}
	var runDone <-chan struct{}
	if runCtx != nil {
		runDone = runCtx.Done()
	}
	if budgetCtx != nil && budgetCtx.Err() == nil && runCtx != nil && runCtx.Err() != nil {
		return nil, runCtx.Err()
	}
	// Run the bounded retirement RPC off-thread so superseding or canceling
	// enrichment / budget expiration immediately unblocks the caller while
	// letting cleanup finish best-effort.
	done := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				if cause, ok := r.(error); ok {
					done <- fmt.Errorf("eslint-plugin dispatch panicked: %w", cause)
				} else {
					done <- fmt.Errorf("eslint-plugin dispatch panicked: %v", r)
				}
			}
		}()
		retireCtx, cancelRetire := context.WithTimeout(retireParent, retireTimeout)
		defer cancelRetire()
		_, err := dispatch(retireCtx, req)
		done <- err
	}()
	select {
	case <-budgetDone:
		return &linter.EslintPluginLintResult{}, nil
	default:
	}
	select {
	case err := <-done:
		if err != nil {
			return nil, err
		}
		return &linter.EslintPluginLintResult{}, nil
	case <-budgetDone:
		return &linter.EslintPluginLintResult{}, nil
	case <-runDone:
		return nil, runCtx.Err()
	}
}

func (s *Server) pluginDispatchForGeneration(generation string) linter.EslintPluginDispatchFunc {
	dispatch := s.installEslintPluginDispatch()
	return func(ctx context.Context, req linter.EslintPluginLintRequest) (*linter.EslintPluginLintResult, error) {
		req.Generation = generation
		return dispatch(ctx, req)
	}
}

// pluginDispatchWithinBudget adapts the LSP reverse transport to one
// operation-wide budget. Each call is also canceled when its individual lint
// observation ends. Expiration blocks later lint requests, while retirement of
// already-dispatched sessions runs best-effort on its own bounded cleanup
// context without stalling the caller once the budget has ended.
func (s *Server) pluginDispatchWithinBudget(
	parent context.Context,
	generation string,
) (linter.EslintPluginDispatchFunc, context.CancelFunc) {
	timeout := s.pluginReverseTimeout
	if timeout <= 0 {
		timeout = defaultPluginReverseTimeout
	}
	budgetCtx, cancelBudget := context.WithTimeout(parent, timeout)
	dispatch := s.pluginDispatchForGeneration(generation)
	var sentMu sync.Mutex
	sentSessions := make(map[string]struct{})
	return func(runCtx context.Context, request linter.EslintPluginLintRequest) (*linter.EslintPluginLintResult, error) {
		if len(request.RetiredTypeServices) != 0 && len(request.Files) == 0 {
			sentMu.Lock()
			var toRetire []string
			for _, id := range request.RetiredTypeServices {
				if _, ok := sentSessions[id]; ok {
					delete(sentSessions, id)
					toRetire = append(toRetire, id)
				}
			}
			sentMu.Unlock()
			if len(toRetire) == 0 {
				return &linter.EslintPluginLintResult{}, nil
			}
			retireReq := request
			retireReq.RetiredTypeServices = toRetire
			return s.retirePluginTypeServices(s.backgroundCtx, budgetCtx, runCtx, generation, dispatch, retireReq)
		}
		if err := budgetCtx.Err(); err != nil {
			return nil, err
		}
		if err := runCtx.Err(); err != nil {
			return nil, err
		}
		sentMu.Lock()
		for _, f := range request.Files {
			if f.TypeServices != nil && !f.TypeServices.SyntaxOnly && f.TypeServices.Session != "" {
				sentSessions[f.TypeServices.Session] = struct{}{}
			}
		}
		sentMu.Unlock()
		callCtx, cancelCall := context.WithCancel(budgetCtx)
		stop := context.AfterFunc(runCtx, cancelCall)
		defer func() {
			stop()
			cancelCall()
		}()
		return dispatch(callCtx, request)
	}, cancelBudget
}
