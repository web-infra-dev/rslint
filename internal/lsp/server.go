// modified based on https://github.com/microsoft/typescript-go/blob/cedc0cbe6c188f9bfe6a51af00c79be48c9ab74d/internal/lsp/server.go#L1
package lsp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-json-experiment/json"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/jsonrpc"
	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/shim/project"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/rules"
	"golang.org/x/sync/errgroup"
)

type ServerOptions struct {
	In  Reader
	Out Writer
	Err io.Writer

	Cwd                string
	FS                 vfs.FS
	DefaultLibraryPath string
}

func NewServer(opts *ServerOptions) *Server {
	if opts.Cwd == "" {
		panic("Cwd is required")
	}
	return &Server{
		r:                      opts.In,
		w:                      opts.Out,
		stderr:                 opts.Err,
		requestQueue:           make(chan *lsproto.RequestMessage, 100),
		outgoingQueue:          make(chan *lsproto.Message, 100),
		pendingClientRequests:  make(map[jsonrpc.ID]pendingClientRequest),
		pendingServerRequests:  make(map[jsonrpc.ID]chan *lsproto.ResponseMessage),
		cwd:                    opts.Cwd,
		fs:                     opts.FS,
		defaultLibraryPath:     opts.DefaultLibraryPath,
		jsConfigs:              make(map[string]config.RslintConfig),
		jsUnavailableConfigs:   make(map[string]struct{}),
		ruleCatalog:            rules.All(),
		documents:              make(map[lsproto.DocumentUri]string),
		diagnostics:            make(map[lsproto.DocumentUri][]rule.RuleDiagnostic),
		refreshCh:              make(chan struct{}, 1),
		generationReleaseReady: make(chan struct{}, 1),
		pluginResultCh:         make(chan pluginLintResult, 16),
		docGeneration:          make(map[lsproto.DocumentUri]uint64),
		inflightPluginDispatch: make(map[lsproto.DocumentUri]*pluginDispatchHandle),
	}
}

type pendingClientRequest struct {
	req    *lsproto.RequestMessage
	ctx    context.Context
	cancel context.CancelFunc
}

type Reader interface {
	Read() (*lsproto.Message, error)
}

type Writer interface {
	Write(msg *lsproto.Message) error
}

type lspReader struct {
	r *lsproto.BaseReader
}

type lspWriter struct {
	w *lsproto.BaseWriter
}

func (r *lspReader) Read() (*lsproto.Message, error) {
	data, err := r.r.Read()
	if err != nil {
		return nil, err
	}

	req := &lsproto.Message{}
	if err := json.Unmarshal(data, req); err != nil {
		return nil, fmt.Errorf("%w: %w", lsproto.ErrorCodeInvalidRequest, err)
	}

	return req, nil
}

func ToReader(r io.Reader) Reader {
	return &lspReader{r: lsproto.NewBaseReader(r)}
}

func (w *lspWriter) Write(msg *lsproto.Message) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("failed to marshal message: %w", err)
	}
	return w.w.Write(data)
}

func ToWriter(w io.Writer) Writer {
	return &lspWriter{w: lsproto.NewBaseWriter(w)}
}

var (
	_ Reader = (*lspReader)(nil)
	_ Writer = (*lspWriter)(nil)
)

type Server struct {
	r Reader
	w Writer

	stderr io.Writer

	clientSeq               atomic.Int32
	requestQueue            chan *lsproto.RequestMessage
	outgoingQueue           chan *lsproto.Message
	pendingClientRequests   map[jsonrpc.ID]pendingClientRequest
	pendingClientRequestsMu sync.Mutex
	pendingServerRequests   map[jsonrpc.ID]chan *lsproto.ResponseMessage
	pendingServerRequestsMu sync.Mutex

	cwd                string
	fs                 vfs.FS
	defaultLibraryPath string

	backgroundCtx    context.Context
	dispatchCtx      context.Context
	initializeParams *lsproto.InitializeParams
	positionEncoding lsproto.PositionEncodingKind
	watchEnabled     bool
	watchers         collections.SyncSet[project.WatcherID]

	initialized  bool
	shuttingDown atomic.Bool
	lintPrograms *lintProgramStore

	// rslint config
	// jsConfigs is keyed by the catalog's absolute filesystem directory
	// byte-for-byte so Go ownership and Node plugin routing share one identity.
	jsConfigs map[string]config.RslintConfig
	// The index is rebuilt atomically with each config transaction. Its keys
	// are the same filesystem paths stored in jsConfigs.
	jsConfigOwnerIndex *target.OwnerIndex
	// jsFileConfigResolvers are built once from the same path-space and rule
	// generation. Document requests reuse them instead of repeatedly parsing selectors
	// and ignore patterns on every edit.
	jsFileConfigResolvers map[string]*config.FileConfigResolver
	// fallbackConfigOwnerIndex freezes the workspace fallback's authored path
	// space. Its empty authored config shares the committed Git policy with
	// every discovered config owner.
	fallbackConfigOwnerIndex   *target.OwnerIndex
	fallbackFileConfigResolver *config.FileConfigResolver
	// configDiscoveryActive becomes true after the first structurally valid
	// configRefresh request. It lets Go's supplemental strict-ancestor JS and
	// Git-policy watchers trigger a fresh transaction without
	// sending reverse requests before the client installs its handlers. The
	// extension remains the sole refresh owner for workspace/descendant config
	// changes.
	configDiscoveryActive bool
	// configRefreshInitialized records that the client has chosen this process's
	// invocation-wide config source. configRefreshConfigPath is empty for
	// automatic discovery and otherwise contains one immutable normalized
	// explicit JS/TS config path. Changing that choice requires a new process.
	configRefreshInitialized bool
	configRefreshConfigPath  string
	// configDiscoveryHasLastGood distinguishes a committed catalog with at
	// least one usable JS config from an empty catalog or the synthetic
	// unavailable boundaries used to keep LSP alive when every JS config is
	// broken. Refresh failures preserve only the usable JS catalog as last-good.
	configDiscoveryHasLastGood bool
	// gitPolicy is committed atomically with the configuration and resolvers.
	// A nil value means discovery has not committed yet; bootstrap operations
	// collect one exact target with a request-local reader.
	gitPolicy *config.GitPolicy
	// Failed uncovered-directory refreshes belong to the committed generation.
	failedGitPolicyDirectories map[string]struct{}
	// coveredOpenURIs maps open document URIs to the last physical Git
	// directory verified against the committed gitPolicy (or recorded in
	// failedGitPolicyDirectories), so matching didChange events skip redundant
	// Git policy lookups while moved directory symlinks still refresh.
	coveredOpenURIs         map[lsproto.DocumentUri]string
	coveredOpenURIsPolicy   *config.GitPolicy
	configGeneration        uint64
	codeActionSuppressed    map[lsproto.DocumentUri]cachedCodeActionSuppression
	codeActionSuppressedKey codeActionSuppressionKey
	gitPolicyWatcherID      project.WatcherID
	gitPolicyWatcherGeneration   uint64
	gitPolicyWatcherKey          string
	committedGitWatchDirectories []string
	// jsUnavailableConfigs contains absolute config-directory paths for failed
	// JS/TS config boundaries. They participate in ownership but suppress lint.
	jsUnavailableConfigs map[string]struct{}
	fallbackConfig       config.RslintConfig
	documents            map[lsproto.DocumentUri]string                // URI -> content
	diagnostics          map[lsproto.DocumentUri][]rule.RuleDiagnostic // URI -> diagnostics
	// ruleCatalog is the immutable Go-plus-object-plugin catalog committed with
	// the current configuration generation.
	ruleCatalog *ruleruntime.Catalog

	// refreshCh coalesces project and configuration changes on the dispatch
	// loop, which owns document and Program state.
	refreshCh              chan struct{}
	generationReleaseReady chan struct{}
	generationReleaseMu    sync.Mutex
	generationReleases     []linter.ReleaseFunc

	lintSchedule            diagnosticScheduler
	pendingDiagnosticResult *documentProgressiveDiagnostics
	// Source-only observations retain filesystem lookup paths, not Programs.
	// These distinguish independent documents from rules that resolve imports.
	diagnosticInputs map[lsproto.DocumentUri]lintProgramLookups

	// eslintPluginDispatch sends one plugin-lint batch to the Node host over
	// the `rslint/pluginLint` reverse request and decodes its result.
	// nil until the first committed config transaction installs it. Safe to call from a
	// goroutine (it only touches sendRequest, which is goroutine-safe).
	eslintPluginDispatch linter.EslintPluginDispatchFunc
	// eslintPluginConfigGeneration identifies the JS config and Node worker
	// generation that must serve reverse plugin-lint requests. It changes only
	// on a serialized config transaction and is captured before dispatching work
	// to a goroutine.
	eslintPluginConfigGeneration string
	activePluginGeneration       atomic.Pointer[string]
	// speculativeGeneration, when non-nil, overrides speculative generation
	// acquisition. Production leaves it nil and builds Programs from one captured
	// editor environment; tests may inject generations while execution remains in
	// the linter-owned pipeline.
	speculativeGeneration speculativeGenerationAcquire

	// pluginReverseTimeout bounds one background eslint-plugin reverse request
	// and the aggregate plugin budget for all source.fixAll observations. The
	// latter runs on the dispatch loop as a blocking method. A wedged or mid-rebuild
	// client that never answers would otherwise stall editor interaction or leak
	// the dispatch goroutine + its pending-request entry. On expiry fixAll folds
	// native-only fixes and the diagnostics dispatch is dropped. Zero means use
	// defaultPluginReverseTimeout; tests set a small value to exercise the
	// deadline without a real client.
	pluginReverseTimeout time.Duration

	// pluginResultCh delivers eslint-plugin diagnostics computed off the
	// dispatch loop (in a goroutine that calls eslintPluginDispatch) back to
	// the main dispatch loop, which is the ONLY goroutine allowed to write
	// the lock-free s.diagnostics map and publish.
	pluginResultCh chan pluginLintResult

	// inflightPluginDispatch tracks the in-flight background plugin dispatch per
	// URI so a superseding keystroke (or a document close) can cancel it — both
	// Go-side (free the goroutine + pending-request entry) and on the client (a
	// $/cancelRequest so the Node worker stops instead of running to completion).
	// Guarded by inflightPluginDispatchMu.
	inflightPluginDispatch   map[lsproto.DocumentUri]*pluginDispatchHandle
	inflightPluginDispatchMu sync.Mutex

	// docGeneration tracks a per-URI revision counter. Input invalidation and
	// each new observation advance it. Native and plugin results carry this
	// value and can commit only while it still matches the open document.
	// Cancellation alone cannot prevent a completed worker from returning.
	// Only accessed from the main dispatch loop goroutine.
	docGeneration map[lsproto.DocumentUri]uint64
}

// pluginLintResult carries one URI's eslint-plugin diagnostics from the
// dispatch goroutine back to the main loop, tagged with the generation that
// was current when the lint was kicked off.
type pluginLintResult struct {
	uri        lsproto.DocumentUri
	generation uint64
	diags      []rule.RuleDiagnostic
}

// WatchFiles registers compiler and configuration dependencies with the client.
func (s *Server) WatchFiles(ctx context.Context, id project.WatcherID, watchers []*lsproto.FileSystemWatcher) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Retrying an ID first settles the earlier registration. A failed or
	// canceled reply cannot prove that the client did not install it.
	if s.watchers.Has(id) {
		if err := s.UnwatchFiles(ctx, id); err != nil {
			return err
		}
	}
	// Ownership starts before the request, and ends only after acknowledged
	// removal. Callers can retry or replace registrations without losing IDs.
	s.watchers.Add(id)
	_, err := s.sendRequest(ctx, lsproto.MethodClientRegisterCapability, &lsproto.RegistrationParams{
		Registrations: []*lsproto.Registration{
			{
				Id: string(id),
				RegisterOptions: &lsproto.RegisterOptions{
					WorkspaceDidChangeWatchedFiles: &lsproto.DidChangeWatchedFilesRegistrationOptions{
						Watchers: watchers,
					},
				},
			},
		},
	})
	if err != nil {
		return fmt.Errorf("failed to register file watcher: %w", err)
	}

	return nil
}

// UnwatchFiles removes an existing client registration.
func (s *Server) UnwatchFiles(ctx context.Context, id project.WatcherID) error {
	if s.watchers.Has(id) {
		_, err := s.sendRequest(ctx, lsproto.MethodClientUnregisterCapability, &lsproto.UnregistrationParams{
			Unregisterations: []*lsproto.Unregistration{
				{
					Id:     string(id),
					Method: string(lsproto.MethodWorkspaceDidChangeWatchedFiles),
				},
			},
		})
		if err != nil {
			return fmt.Errorf("failed to unregister file watcher: %w", err)
		}

		s.watchers.Delete(id)
		return nil
	}

	return fmt.Errorf("no file watcher exists with ID %s", id)
}

// RefreshDiagnostics coalesces relint requests onto the serialized dispatch loop.
func (s *Server) RefreshDiagnostics(ctx context.Context) error {
	select {
	case s.refreshCh <- struct{}{}:
	default:
		// Already pending — no need to queue another signal
	}
	return nil
}

// PublishDiagnostics queues document diagnostics for the client.
func (s *Server) PublishDiagnostics(ctx context.Context, params *lsproto.PublishDiagnosticsParams) error {
	var done <-chan struct{}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		done = ctx.Done()
	}
	var bgDone <-chan struct{}
	bg := s.backgroundCtx
	if bg != nil {
		if err := bg.Err(); err != nil {
			return err
		}
		if ch := bg.Done(); ch != done {
			bgDone = ch
		}
	}
	msg := lsproto.TextDocumentPublishDiagnosticsInfo.NewNotificationMessage(params).Message()
	select {
	case s.outgoingQueue <- msg:
		return nil
	case <-done:
		return ctx.Err()
	case <-bgDone:
		return bg.Err()
	}
}

func (s *Server) Run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	g, ctx := errgroup.WithContext(ctx)
	s.backgroundCtx = ctx
	g.Go(func() error { return s.dispatchLoop(ctx) })
	g.Go(func() error { return s.writeLoop(ctx) })

	// Don't run readLoop in the group, as it blocks on stdin read and cannot be cancelled.
	readLoopErr := make(chan error, 1)
	g.Go(func() error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-readLoopErr:
			return err
		}
	})
	go func() { readLoopErr <- s.readLoop(ctx) }()

	if err := g.Wait(); err != nil && !errors.Is(err, io.EOF) && ctx.Err() != nil {
		return err
	}
	return nil
}

func (s *Server) readLoop(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		msg, err := s.read()
		if err != nil {
			if errors.Is(err, lsproto.ErrorCodeInvalidRequest) {
				s.sendError(nil, err)
				continue
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		if s.initializeParams == nil && msg.Kind == jsonrpc.MessageKindRequest {
			req := msg.AsRequest()
			if req.Method == lsproto.MethodInitialize {
				initParams, err := decodeParams[*lsproto.InitializeParams](req)
				if err != nil {
					s.sendError(req.ID, err)
					continue
				}
				resp, err := s.handleInitialize(ctx, initParams)
				if err != nil {
					return err
				}
				s.sendResult(req.ID, resp)
			} else {
				s.sendError(req.ID, lsproto.ErrorCodeServerNotInitialized)
			}
			continue
		}

		if msg.Kind == jsonrpc.MessageKindResponse {
			resp := msg.AsResponse()
			s.pendingServerRequestsMu.Lock()
			if respChan, ok := s.pendingServerRequests[*resp.ID]; ok {
				respChan <- resp
				close(respChan)
				delete(s.pendingServerRequests, *resp.ID)
			}
			s.pendingServerRequestsMu.Unlock()
		} else {
			req := msg.AsRequest()
			if req.Method == lsproto.MethodCancelRequest {
				if cancelParams, err := decodeParams[*lsproto.CancelParams](req); err == nil {
					s.cancelRequest(cancelParams.Id)
				}
			} else {
				if req.ID != nil {
					s.registerClientRequest(ctx, req)
				}
				if req.Method == methodTypeService {
					// A serialized fix-all may be waiting for this nested read.
					// It owns only a leased semantic session and touches no document
					// or configuration maps, so use the existing async dispatcher.
					s.dispatchRequest(ctx, req, func() {})
					continue
				}
				select {
				case s.requestQueue <- req:
				case <-ctx.Done():
					if req.ID != nil {
						s.finishClientRequest(req.ID)
					}
					return ctx.Err()
				}
			}
		}
	}
}

func (s *Server) cancelRequest(rawID lsproto.IntegerOrString) {
	id := lsproto.NewID(rawID)
	s.pendingClientRequestsMu.Lock()
	if pendingReq, ok := s.pendingClientRequests[*id]; ok {
		s.pendingClientRequestsMu.Unlock()
		pendingReq.cancel()
		return
	}
	s.pendingClientRequestsMu.Unlock()
}

func (s *Server) registerClientRequest(ctx context.Context, req *lsproto.RequestMessage) context.Context {
	requestCtx, cancel := context.WithCancel(core.WithRequestID(ctx, req.ID.String()))
	s.pendingClientRequestsMu.Lock()
	if s.pendingClientRequests == nil {
		s.pendingClientRequests = make(map[jsonrpc.ID]pendingClientRequest)
	}
	if previous, exists := s.pendingClientRequests[*req.ID]; exists {
		previous.cancel()
	}
	s.pendingClientRequests[*req.ID] = pendingClientRequest{req: req, ctx: requestCtx, cancel: cancel}
	s.pendingClientRequestsMu.Unlock()
	return requestCtx
}

func (s *Server) clientRequestContext(ctx context.Context, req *lsproto.RequestMessage) context.Context {
	s.pendingClientRequestsMu.Lock()
	pending, ok := s.pendingClientRequests[*req.ID]
	s.pendingClientRequestsMu.Unlock()
	if ok {
		return pending.ctx
	}
	// Tests and embedded callers may inject directly into requestQueue.
	// Production requests are registered by readLoop before dispatch.
	return s.registerClientRequest(ctx, req)
}

func (s *Server) finishClientRequest(id *jsonrpc.ID) {
	s.pendingClientRequestsMu.Lock()
	pending, ok := s.pendingClientRequests[*id]
	delete(s.pendingClientRequests, *id)
	s.pendingClientRequestsMu.Unlock()
	if ok {
		pending.cancel()
	}
}

func (s *Server) read() (*lsproto.Message, error) {
	return s.r.Read()
}

func (s *Server) dispatchLoop(ctx context.Context) (err error) {
	ctx, lspExit := context.WithCancel(ctx)
	s.dispatchCtx = ctx
	// Cancel ctx before draining releases so teardown callbacks do not issue
	// fresh watcher registrations while the dispatch loop is shutting down.
	defer s.finishGenerationReleases()
	defer lspExit()
	// Scheduled native work runs outside a request handler, but must retain
	// the same fatal-panic boundary as blocking document notifications.
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("panic in LSP dispatch: %v", recovered)
			s.Log(err, string(debug.Stack()))
		}
	}()
	timer := time.NewTimer(0)
	defer timer.Stop()
	var pluginResult *pluginLintResult
	for {
		s.drainGenerationReleases()
		if err := ctx.Err(); err != nil {
			return err
		}
		// Process a bounded FIFO prefix before starting another diagnostic. The
		// channel capacity bounds this batch even under continuous input. Request
		// handlers run in place, so a quick fix cannot observe a later edit/close.
		for range len(s.requestQueue) {
			s.dispatchRequest(ctx, <-s.requestQueue, lspExit)
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		s.consumeDiagnosticRefresh()
		if result := s.pendingDiagnosticResult; result != nil {
			s.pendingDiagnosticResult = nil
			result.publish()
		}
		if pluginResult != nil {
			s.mergePluginDiagnostics(*pluginResult)
			pluginResult = nil
		}
		// Give completed enrichment a turn even when native work stays ready.
		select {
		case result := <-s.pluginResultCh:
			s.mergePluginDiagnostics(result)
		default:
		}
		uri, delay, pending := s.lintSchedule.next(time.Now())
		if pending && delay == 0 {
			delete(s.lintSchedule.pending, uri)
			if _, open := s.documents[uri]; open {
				s.pendingDiagnosticResult = s.prepareDiagnostics(ctx, uri)
			}
			continue
		}
		var timerCh <-chan time.Time
		if pending {
			timer.Reset(delay)
			timerCh = timer.C
		} else {
			timer.Stop()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case req := <-s.requestQueue:
			s.dispatchRequest(ctx, req, lspExit)
		case <-s.refreshCh:
			s.queueOpenDocumentDiagnostics()
		case <-s.generationReleaseReady:
		case result := <-s.pluginResultCh:
			pluginResult = &result
		case <-timerCh:
		}
	}
}

func (s *Server) dispatchRequest(ctx context.Context, req *lsproto.RequestMessage, lspExit context.CancelFunc) {
	requestCtx := ctx
	if req.ID != nil {
		requestCtx = s.clientRequestContext(requestCtx, req)
	}

	handle := func() {
		if req.ID != nil {
			defer s.finishClientRequest(req.ID)
		}
		defer func() {
			if r := recover(); r != nil {
				stack := debug.Stack()
				s.Log("panic handling request", req.Method, r, string(stack))
				if isBlockingMethod(req.Method) {
					lspExit()
				} else {
					if req.ID != nil {
						s.sendError(req.ID, fmt.Errorf("%w: panic handling request %s: %v", lsproto.ErrorCodeInternalError, req.Method, r))
					} else {
						s.Log("unhandled panic in notification", req.Method, r)
					}
				}
			}
		}()
		if err := s.handleRequestOrNotification(requestCtx, req); err != nil {
			if errors.Is(err, context.Canceled) {
				s.sendError(req.ID, lsproto.ErrorCodeRequestCancelled)
			} else if errors.Is(err, io.EOF) {
				lspExit()
			} else {
				s.sendError(req.ID, err)
			}
		}
	}

	if isBlockingMethod(req.Method) {
		handle()
	} else {
		go handle()
	}
}

func (s *Server) writeLoop(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case msg := <-s.outgoingQueue:
			if err := s.w.Write(msg); err != nil {
				return fmt.Errorf("failed to write message: %w", err)
			}
		}
	}
}

func (s *Server) sendRequest(ctx context.Context, method lsproto.Method, params any) (any, error) {
	id := jsonrpc.NewIDString(fmt.Sprintf("ts%d", s.clientSeq.Add(1)))
	req := &lsproto.RequestMessage{
		ID:     id,
		Method: method,
		Params: params,
	}

	responseChan := make(chan *lsproto.ResponseMessage, 1)
	s.pendingServerRequestsMu.Lock()
	s.pendingServerRequests[*id] = responseChan
	s.pendingServerRequestsMu.Unlock()

	select {
	case s.outgoingQueue <- req.Message():
	case <-ctx.Done():
		s.pendingServerRequestsMu.Lock()
		delete(s.pendingServerRequests, *id)
		s.pendingServerRequestsMu.Unlock()
		return nil, ctx.Err()
	}

	select {
	case <-ctx.Done():
		s.pendingServerRequestsMu.Lock()
		_, pending := s.pendingServerRequests[*id]
		if pending {
			delete(s.pendingServerRequests, *id)
		}
		s.pendingServerRequestsMu.Unlock()
		if pending {
			s.sendCancelRequest(id)
		}
		return nil, ctx.Err()
	case resp := <-responseChan:
		if resp.Error != nil {
			return nil, fmt.Errorf("request failed: %s", resp.Error.String())
		}
		return resp.Result, nil
	}
}

// pluginDispatchHandle is the cancel handle for an in-flight background plugin
// dispatch. sendRequest forwards context cancellation to the client after the
// reverse request has been queued.
type pluginDispatchHandle struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// sendCancelRequest asks the client to cancel a reverse request so its worker
// can stop instead of running to completion. It is best-effort: cancellation
// must never block the caller when the outgoing queue is saturated.
func (s *Server) sendCancelRequest(id *jsonrpc.ID) {
	var raw lsproto.IntegerOrString
	if n, ok := id.TryInt(); ok {
		raw.Integer = &n
	} else {
		str := id.String()
		raw.String = &str
	}
	select {
	case s.outgoingQueue <- lsproto.CancelRequestInfo.NewNotificationMessage(&lsproto.CancelParams{Id: raw}).Message():
	default:
	}
}

func (s *Server) sendResult(id *jsonrpc.ID, result any) {
	s.sendResponse(&lsproto.ResponseMessage{
		ID:     id,
		Result: result,
	})
}

func (s *Server) sendError(id *jsonrpc.ID, err error) {
	code := int32(lsproto.ErrorCodeInternalError)
	var errCode lsproto.ErrorCode
	if errors.As(err, &errCode) {
		code = int32(errCode)
	}
	// TODO(jakebailey): error data
	s.sendResponse(&lsproto.ResponseMessage{
		ID: id,
		Error: &jsonrpc.ResponseError{
			Code:    code,
			Message: err.Error(),
		},
	})
}

func (s *Server) sendResponse(resp *lsproto.ResponseMessage) {
	msg := resp.Message()
	bg := s.backgroundCtx
	if bg == nil {
		s.outgoingQueue <- msg
		return
	}
	if bg.Err() != nil {
		return
	}
	select {
	case s.outgoingQueue <- msg:
	case <-bg.Done():
	}
}

func (s *Server) handleRequestOrNotification(ctx context.Context, req *lsproto.RequestMessage) error {
	if handler := handlers()[req.Method]; handler != nil {
		return handler(s, ctx, req)
	}
	s.Log("unknown method", req.Method)
	if req.ID != nil {
		s.sendError(req.ID, lsproto.ErrorCodeInvalidRequest)
	}
	return nil
}

type handlerMap map[lsproto.Method]func(*Server, context.Context, *lsproto.RequestMessage) error

var handlers = sync.OnceValue(func() handlerMap {
	handlers := make(handlerMap)

	registerRequestHandler(handlers, lsproto.InitializeInfo, (*Server).handleInitialize)
	registerNotificationHandler(handlers, lsproto.InitializedInfo, (*Server).handleInitialized)
	registerRequestHandler(handlers, lsproto.ShutdownInfo, (*Server).handleShutdown)
	registerNotificationHandler(handlers, lsproto.ExitInfo, (*Server).handleExit)

	registerNotificationHandler(handlers, lsproto.TextDocumentDidOpenInfo, (*Server).handleDidOpen)
	registerNotificationHandler(handlers, lsproto.TextDocumentDidChangeInfo, (*Server).handleDidChange)
	registerNotificationHandler(handlers, lsproto.TextDocumentDidSaveInfo, (*Server).handleDidSave)
	registerNotificationHandler(handlers, lsproto.TextDocumentDidCloseInfo, (*Server).handleDidClose)
	registerNotificationHandler(handlers, lsproto.WorkspaceDidChangeWatchedFilesInfo, (*Server).handleDidChangeWatchedFiles)
	registerNotificationHandler(handlers, lsproto.SetTraceInfo, (*Server).handleSetTrace)
	registerRequestHandler(handlers, lsproto.TextDocumentCodeActionInfo, (*Server).handleCodeAction)
	handlers[methodTypeService] = func(s *Server, ctx context.Context, req *lsproto.RequestMessage) error {
		if req.ID == nil {
			return fmt.Errorf("%w: rslint/typeService must be a request", lsproto.ErrorCodeInvalidRequest)
		}
		params, err := decodeParams[linter.EslintPluginTypeRequest](req)
		if err != nil {
			return err
		}
		result, err := linter.QueryEslintPluginTypes(ctx, params)
		if err != nil {
			if status := linter.PluginTypeFailure(err); status != nil {
				s.sendResult(req.ID, status)
				return nil
			}
			return err
		}
		s.sendResult(req.ID, result)
		return nil
	}

	handlers[methodConfigRefresh] = func(s *Server, ctx context.Context, req *lsproto.RequestMessage) error {
		if req.ID == nil {
			return fmt.Errorf("%w: rslint/configRefresh must be a request", lsproto.ErrorCodeInvalidRequest)
		}
		params, err := decodeParams[configRefreshRequest](req)
		if err != nil {
			return err
		}
		response, err := s.handleConfigRefresh(ctx, params)
		if err != nil {
			return err
		}
		s.sendResult(req.ID, response)
		return nil
	}

	return handlers
})

func (s *Server) handleSetTrace(_ context.Context, _ *lsproto.SetTraceParams) error {
	// vscode-languageclient generates Rslint's protocol trace on the client.
	// Accept this standard notification without coupling server logging to it.
	return nil
}

func registerNotificationHandler[Req any](handlers handlerMap, info lsproto.NotificationInfo[Req], fn func(*Server, context.Context, Req) error) {
	handlers[info.Method] = func(s *Server, ctx context.Context, req *lsproto.RequestMessage) error {
		params, err := decodeParams[Req](req)
		if err != nil {
			return err
		}
		if err := fn(s, ctx, params); err != nil {
			return err
		}
		return ctx.Err()
	}
}

func registerRequestHandler[Req, Resp any](handlers handlerMap, info lsproto.RequestInfo[Req, Resp], fn func(*Server, context.Context, Req) (Resp, error)) {
	handlers[info.Method] = func(s *Server, ctx context.Context, req *lsproto.RequestMessage) error {
		params, err := decodeParams[Req](req)
		if err != nil {
			return err
		}
		resp, err := fn(s, ctx, params)
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.sendResult(req.ID, resp)
		return nil
	}
}

// decodeParams accepts both raw params produced by the LSP reader and typed
// params used by embedded callers and tests.
func decodeParams[Req any](req *lsproto.RequestMessage) (Req, error) {
	if req.Params != nil {
		if params, ok := req.Params.(Req); ok {
			return params, nil
		}
	}
	return req.UnmarshalParams[Req]()
}

func (s *Server) handleShutdown(ctx context.Context, params lsproto.NoParams) (lsproto.ShutdownResponse, error) {
	s.shuttingDown.Store(true)
	s.initialized = false
	clear(s.coveredOpenURIs)
	clear(s.codeActionSuppressed)
	s.invalidateOpenDocumentDiagnostics()
	s.finishGenerationReleases()
	s.invalidateLintProjectCaches()
	return lsproto.ShutdownResponse{}, nil
}

func (s *Server) handleExit(ctx context.Context, params lsproto.NoParams) error {
	return io.EOF
}

func (s *Server) Log(msg ...any) {
	fmt.Fprintln(s.stderr, msg...)
}

// defaultPluginReverseTimeout caps the aggregate source.fixAll plugin budget and
// each background diagnostics request. It is a generous BACKSTOP, not a precise
// budget: a superseded
// diagnostics dispatch is already discarded by the generation stamp, so this
// only has to bound a client that is genuinely wedged (never answers and is
// never superseded). 30s sits well above any legitimate single-file plugin lint
// — so a slow-but-valid lint is never cut off — while still freeing a dead
// client's goroutine and unblocking the fixAll dispatch loop in bounded time.
// Superseding prepared document generations normally cancel earlier through
// $/cancelRequest; this deadline remains the no-supersede backstop.
const defaultPluginReverseTimeout = 30 * time.Second

func isBlockingMethod(method lsproto.Method) bool {
	switch method {
	case lsproto.MethodInitialize,
		lsproto.MethodInitialized,
		lsproto.MethodShutdown,
		lsproto.MethodTextDocumentDidOpen,
		lsproto.MethodTextDocumentDidChange,
		lsproto.MethodTextDocumentDidSave,
		lsproto.MethodTextDocumentDidClose,
		lsproto.MethodWorkspaceDidChangeWatchedFiles,
		lsproto.MethodTextDocumentCodeAction,
		// Config commits write maps that document handlers read lock-free, so
		// refresh transactions run on the same serialized dispatch loop.
		methodConfigRefresh:
		return true
	}
	return false
}

func ptrTo[T any](v T) *T {
	return &v
}

func ptrIsTrue(v *bool) bool {
	if v == nil {
		return false
	}
	return *v
}
