package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/jsonrpc"
	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/shim/project"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/config"
)

// mockFS is a mock implementation of vfs.FS for testing. Only FileExists is properly implemented;
// other methods are stubbed with default implementations.
type mockFS struct {
	files map[string]bool // path -> exists
}

func (m *mockFS) FileExists(path tspath.RootedFilePath) bool {
	exists, found := m.files[path.AsString()]
	if !found {
		return false
	}
	return exists
}

// Stubbed implementations of other vfs.FS interface methods for testing purposes
func (m *mockFS) CaseSensitivity() tspath.CaseSensitivity                  { return tspath.CaseSensitive }
func (m *mockFS) ReadFile(path tspath.RootedFilePath) (string, bool)       { return "", false }
func (m *mockFS) WriteFile(path tspath.RootedFilePath, data string) error  { return nil }
func (m *mockFS) AppendFile(path tspath.RootedFilePath, data string) error { return nil }
func (m *mockFS) Remove(path tspath.RootedPath) error                      { return nil }
func (m *mockFS) Chtimes(path tspath.RootedPath, aTime time.Time, mTime time.Time) error {
	return nil
}
func (m *mockFS) DirectoryExists(path tspath.RootedDirectoryPath) bool { return false }
func (m *mockFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	return vfs.Entries{}
}
func (m *mockFS) Stat(path tspath.RootedPath) vfs.FileInfo          { return nil }
func (m *mockFS) Realpath(path tspath.RootedPath) tspath.RootedPath { return path }

func TestDecodeParamsAcceptsRawJSONValue(t *testing.T) {
	data := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"processId":null,"rootUri":"file:///tmp","capabilities":{}}}`)
	var msg lsproto.Message
	if err := json.Unmarshal(data, &msg); err != nil {
		t.Fatalf("unmarshal message: %v", err)
	}
	if msg.Kind != jsonrpc.MessageKindRequest {
		t.Fatalf("message kind = %v, want request", msg.Kind)
	}

	params, err := decodeParams[*lsproto.InitializeParams](msg.AsRequest())
	if err != nil {
		t.Fatalf("decode initialize params: %v", err)
	}
	if params == nil || params.Capabilities == nil {
		t.Fatalf("decoded params missing capabilities: %+v", params)
	}
}

func TestSetTraceNotificationIsAccepted(t *testing.T) {
	s := &Server{}
	for _, payload := range []string{
		`{"jsonrpc":"2.0","method":"$/setTrace","params":{"value":"off"}}`,
		`{"jsonrpc":"2.0","method":"$/setTrace","params":{"value":"messages"}}`,
		`{"jsonrpc":"2.0","method":"$/setTrace","params":{"value":"verbose"}}`,
	} {
		var msg lsproto.Message
		if err := json.Unmarshal([]byte(payload), &msg); err != nil {
			t.Fatalf("unmarshal $/setTrace notification: %v", err)
		}
		if err := s.handleRequestOrNotification(context.Background(), msg.AsRequest()); err != nil {
			t.Fatalf("handle $/setTrace payload %s: %v", payload, err)
		}
	}
}

func stringRequestID(value string) (*jsonrpc.ID, lsproto.IntegerOrString) {
	return jsonrpc.NewIDString(value), lsproto.IntegerOrString{String: &value}
}

func TestClientRequestCancelBeforeDispatch(t *testing.T) {
	s := &Server{}
	id, rawID := stringRequestID("client-1")
	req := &lsproto.RequestMessage{ID: id, Method: lsproto.Method("test/request")}
	requestCtx := s.registerClientRequest(context.Background(), req)
	s.cancelRequest(rawID)
	if !errors.Is(requestCtx.Err(), context.Canceled) {
		t.Fatalf("registered request context error = %v, want context.Canceled", requestCtx.Err())
	}

	s.pendingClientRequestsMu.Lock()
	_, pending := s.pendingClientRequests[*id]
	s.pendingClientRequestsMu.Unlock()
	if !pending {
		t.Fatal("canceled request was not registered for normal completion cleanup")
	}

	s.finishClientRequest(id)
	s.pendingClientRequestsMu.Lock()
	pendingCount := len(s.pendingClientRequests)
	s.pendingClientRequestsMu.Unlock()
	if pendingCount != 0 {
		t.Fatalf("finished request retained %d pending entries", pendingCount)
	}
}

func TestDispatchLoopHonorsCancelBeforeRequestRegistration(t *testing.T) {
	s, uri, outgoing := newPushDiagnosticsPluginFixture(t, "var value = 1;\n",
		config.RslintConfig{{Rules: config.Rules{"no-var": "error"}}})
	s.requestQueue = make(chan *lsproto.RequestMessage, 3)
	s.requestQueue <- lsproto.TextDocumentDidOpenInfo.NewNotificationMessage(&lsproto.DidOpenTextDocumentParams{
		TextDocument: &lsproto.TextDocumentItem{Uri: uri, Text: "var value = 1;\n", Version: 1},
	})
	id, rawID := stringRequestID("queued-client-1")
	req := &lsproto.RequestMessage{
		ID:     id,
		Method: lsproto.MethodTextDocumentCodeAction,
		Params: &lsproto.CodeActionParams{
			TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
		},
	}
	s.registerClientRequest(context.Background(), req)
	s.requestQueue <- req
	// readLoop registers before enqueueing, so cancellation cannot race ahead of
	// the request context even when dispatch has not started.
	s.cancelRequest(rawID)
	s.requestQueue <- lsproto.TextDocumentDidCloseInfo.NewNotificationMessage(&lsproto.DidCloseTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.dispatchLoop(ctx) }()

	select {
	case msg := <-outgoing:
		if msg.Kind != jsonrpc.MessageKindResponse {
			t.Fatal("canceled quick fix published diagnostics before the later close")
		}
		resp := msg.AsResponse()
		if resp.ID == nil || *resp.ID != *id {
			t.Fatalf("response id = %v, want %s", resp.ID, id.String())
		}
		if resp.Error == nil || resp.Error.Code != int32(lsproto.ErrorCodeRequestCancelled) {
			t.Fatalf("response error = %+v, want request cancelled", resp.Error)
		}
	case <-time.After(time.Second):
		t.Fatal("dispatch loop did not cancel the request queued before registration")
	}
	closed := nextTestLSPMessage(t, outgoing).AsRequest().Params.(*lsproto.PublishDiagnosticsParams)
	if closed.Uri != uri || len(closed.Diagnostics) != 0 {
		t.Fatal("close did not follow the canceled quick fix")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("dispatch loop did not stop")
	}

	s.pendingClientRequestsMu.Lock()
	pendingCount := len(s.pendingClientRequests)
	s.pendingClientRequestsMu.Unlock()
	if pendingCount != 0 {
		t.Fatalf("request state leaked after dispatch: pending=%d", pendingCount)
	}
}

func TestSendRequestCancellationDoesNotBlockOnFullOutgoingQueue(t *testing.T) {
	queue := make(chan *lsproto.Message, 1)
	s := &Server{
		outgoingQueue:         queue,
		pendingServerRequests: make(map[jsonrpc.ID]chan *lsproto.ResponseMessage),
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := s.sendRequest(ctx, lsproto.Method("test/reverseRequest"), nil)
		result <- err
	}()

	var request *lsproto.Message
	select {
	case request = <-queue:
	case <-time.After(time.Second):
		t.Fatal("sendRequest did not queue the reverse request")
	}
	queue <- request
	cancel()

	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("sendRequest error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("sendRequest blocked while dropping cancellation on a full outgoing queue")
	}

	s.pendingServerRequestsMu.Lock()
	pendingCount := len(s.pendingServerRequests)
	s.pendingServerRequestsMu.Unlock()
	if pendingCount != 0 {
		t.Fatalf("canceled reverse request retained %d pending entries", pendingCount)
	}
	select {
	case got := <-queue:
		if got != request {
			t.Fatal("full outgoing queue was modified instead of dropping cancellation")
		}
	case <-time.After(time.Second):
		t.Fatal("full outgoing queue unexpectedly became empty")
	}
}

func TestFileWatchRegistrationCancellationRetainsAndCleansOwnership(t *testing.T) {
	directory := tspath.NormalizePath(t.TempDir())
	s := NewServer(&ServerOptions{Cwd: directory, FS: osvfs.FS()})
	s.lintPrograms = newLintProgramStore(s)

	// A separate acknowledged registration must survive all retries below.
	registered := make(chan error, 1)
	go func() { registered <- s.WatchFiles(context.Background(), "active", nil) }()
	request := nextConfigReverseRequest(t, s.outgoingQueue, lsproto.MethodClientRegisterCapability)
	respondToConfigReverseRequest(t, s, request, nil, nil)
	if err := awaitConfigWatchEvent(t, registered); err != nil {
		t.Fatal(err)
	}
	input := []string{tspath.ResolvePath(directory, "source.ts")}
	start := func(ctx context.Context) <-chan bool {
		done := make(chan bool, 1)
		go func() {
			_, safe := s.lintPrograms.ensureCoverage(ctx, input, directory)
			done <- safe
		}()
		return done
	}
	finish := func(done <-chan bool, wantSafe bool) {
		t.Helper()
		select {
		case safe := <-done:
			if safe != wantSafe || !s.lintPrograms.Usable() {
				t.Fatal("registration recovery changed cache capability or trusted unconfirmed coverage")
			}
		case <-time.After(time.Second):
			t.Fatal("watch registration did not complete")
		}
	}
	var attempted project.WatcherID
	for _, phase := range []string{"register", "unregister", "register"} {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		done := start(ctx)
		if attempted != "" {
			removal := nextConfigReverseRequest(t, s.outgoingQueue, lsproto.MethodClientUnregisterCapability)
			if removal.Params.(*lsproto.UnregistrationParams).Unregisterations[0].Id != string(attempted) {
				t.Fatal("retry did not remove the unconfirmed registration")
			}
			if phase == "register" {
				respondToConfigReverseRequest(t, s, removal, nil, nil)
			}
		}
		if phase == "register" {
			request := nextConfigReverseRequest(t, s.outgoingQueue, lsproto.MethodClientRegisterCapability)
			id := project.WatcherID(request.Params.(*lsproto.RegistrationParams).Registrations[0].Id)
			if attempted != "" && attempted != id {
				t.Fatal("retry allocated another ID before settling the previous attempt")
			}
			attempted = id
		}
		// The client has applied the operation, but its response has not arrived.
		cancel()
		finish(done, false)
		if message := nextTestLSPMessage(t, s.outgoingQueue); message.AsRequest().Method != lsproto.MethodCancelRequest {
			t.Fatal("registration cancellation was not forwarded")
		}
		if !s.watchers.Has(attempted) || !s.watchers.Has("active") {
			t.Fatal("cancellation lost an uncertain or acknowledged registration")
		}
	}

	done := start(context.Background())
	removal := nextConfigReverseRequest(t, s.outgoingQueue, lsproto.MethodClientUnregisterCapability)
	respondToConfigReverseRequest(t, s, removal, nil, nil)
	if !s.watchers.Has("active") {
		t.Fatal("cleanup removed unrelated acknowledged coverage")
	}
	request = nextConfigReverseRequest(t, s.outgoingQueue, lsproto.MethodClientRegisterCapability)
	respondToConfigReverseRequest(t, s, request, nil, nil)
	finish(done, true)
	if len(s.watchers.ToSlice()) != 2 {
		t.Fatal("canceled attempts accumulated client registrations")
	}
	if added, safe := s.lintPrograms.ensureCoverage(context.Background(), input, directory); added || !safe {
		t.Fatal("confirmed coverage was not reusable")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.WatchFiles(ctx, "not-sent", nil); !errors.Is(err, context.Canceled) || s.watchers.Has("not-sent") {
		t.Fatal("an already canceled registration acquired ownership")
	}
	select {
	case message := <-s.outgoingQueue:
		t.Fatalf("confirmed coverage produced a redundant request: %+v", message)
	default:
	}
}

func startTestDispatchLoop(t *testing.T, s *Server) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := s.dispatchLoop(ctx); err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("dispatchLoop: %v", err)
		}
	}()
	stop := func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("dispatch loop did not stop")
		}
	}
	t.Cleanup(stop)
	return stop
}

func nextTestLSPMessage(t *testing.T, queue <-chan *lsproto.Message) *lsproto.Message {
	t.Helper()
	select {
	case message := <-queue:
		return message
	case <-time.After(5 * time.Second):
		t.Fatal("no LSP message")
		return nil
	}
}

func TestDispatchLoopCoalescesDocumentNotifications(t *testing.T) {
	for _, scenario := range []string{"closed-preview", "incremental-changes", "reopen"} {
		t.Run(scenario, func(t *testing.T) {
			const original = "var value = 1;\n"
			const current = "const value = 1;\nvar latest = 2;\n"
			s, uri, outgoing := newPushDiagnosticsPluginFixture(t, original,
				config.RslintConfig{{Rules: config.Rules{"no-var": "error"}}})
			s.requestQueue = make(chan *lsproto.RequestMessage, 8)
			open := func(uri lsproto.DocumentUri, text string) {
				s.requestQueue <- lsproto.TextDocumentDidOpenInfo.NewNotificationMessage(&lsproto.DidOpenTextDocumentParams{
					TextDocument: &lsproto.TextDocumentItem{Uri: uri, LanguageId: "typescript", Version: 1, Text: text},
				})
			}
			closeDocument := func(uri lsproto.DocumentUri) {
				s.requestQueue <- lsproto.TextDocumentDidCloseInfo.NewNotificationMessage(&lsproto.DidCloseTextDocumentParams{
					TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
				})
			}
			switch scenario {
			case "closed-preview":
				preview := documentURIFromPath(tspath.ResolvePath(s.cwd, "src/preview.ts"))
				open(preview, original)
				closeDocument(preview)
				open(uri, current)
			case "incremental-changes":
				open(uri, original)
				s.requestQueue <- lsproto.TextDocumentDidChangeInfo.NewNotificationMessage(
					makePartialDidChangeParams(uri, 2, 0, 0, 0, 3, "const"))
				s.requestQueue <- lsproto.TextDocumentDidChangeInfo.NewNotificationMessage(
					makePartialDidChangeParams(uri, 3, 1, 0, 1, 0, "var latest = 2;\n"))
			case "reopen":
				open(uri, original)
				closeDocument(uri)
				open(uri, current)
			}
			stop := startTestDispatchLoop(t, s)
			for {
				message := nextTestLSPMessage(t, outgoing)
				params := message.AsRequest().Params.(*lsproto.PublishDiagnosticsParams)
				if len(params.Diagnostics) == 0 {
					continue // The close notification still clears the editor immediately.
				}
				if params.Uri != uri || len(params.Diagnostics) != 1 || params.Diagnostics[0].Range.Start.Line != 1 {
					t.Fatalf("published obsolete preview or intermediate content: %+v", params)
				}
				break
			}
			stop()
			if s.documents[uri] != current || len(s.documents) != 1 {
				t.Fatalf("document notifications were skipped or reordered: %v", s.documents)
			}
			if len(s.lintSchedule.pending) != 0 || len(outgoing) != 0 {
				t.Fatal("completed diagnostics retained duplicate work or publications")
			}
		})
	}
}

func TestDispatchLoopQuickFixPrecedesLaterClose(t *testing.T) {
	s, uri, outgoing := newPushDiagnosticsPluginFixture(t, "var value = 1;\n",
		config.RslintConfig{{Rules: config.Rules{"no-var": "error"}}})
	s.requestQueue = make(chan *lsproto.RequestMessage, 4)
	s.requestQueue <- lsproto.TextDocumentDidOpenInfo.NewNotificationMessage(&lsproto.DidOpenTextDocumentParams{
		TextDocument: &lsproto.TextDocumentItem{Uri: uri, Text: "var value = 1;\n", Version: 1},
	})
	id := jsonrpc.NewIDString("quick-fix")
	s.requestQueue <- &lsproto.RequestMessage{ID: id, Method: lsproto.MethodTextDocumentCodeAction,
		Params: &lsproto.CodeActionParams{
			TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
			Range:        lsproto.Range{End: lsproto.Position{Line: 1}},
			Context:      &lsproto.CodeActionContext{},
		},
	}
	s.requestQueue <- lsproto.TextDocumentDidCloseInfo.NewNotificationMessage(&lsproto.DidCloseTextDocumentParams{
		TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
	})
	stop := startTestDispatchLoop(t, s)
	baseline := nextTestLSPMessage(t, outgoing).AsRequest().Params.(*lsproto.PublishDiagnosticsParams)
	if len(baseline.Diagnostics) != 1 {
		t.Fatal("quick fix did not flush current diagnostics")
	}
	response := nextTestLSPMessage(t, outgoing).AsResponse()
	if response.Error != nil || response.ID == nil || *response.ID != *id {
		t.Fatalf("quick fix response = %+v", response)
	}
	result := response.Result.(lsproto.CodeActionResponse)
	if result.CommandOrCodeActionArray == nil || len(*result.CommandOrCodeActionArray) == 0 {
		t.Fatal("later close suppressed the requested quick fix")
	}
	closed := nextTestLSPMessage(t, outgoing).AsRequest().Params.(*lsproto.PublishDiagnosticsParams)
	if closed.Uri != uri || len(closed.Diagnostics) != 0 {
		t.Fatal("close did not follow the quick fix")
	}
	stop()
}

func TestDispatchLoopFixAllDoesNotCancelInitialDiagnostics(t *testing.T) {
	s, uri, outgoing := newPushDiagnosticsPluginFixture(t, "const value = 1;\n",
		config.RslintConfig{{Rules: config.Rules{"no-var": "error"}}})
	s.requestQueue = make(chan *lsproto.RequestMessage, 4)
	s.requestQueue <- lsproto.TextDocumentDidOpenInfo.NewNotificationMessage(&lsproto.DidOpenTextDocumentParams{
		TextDocument: &lsproto.TextDocumentItem{Uri: uri, Text: "const value = 1;\n", Version: 1},
	})
	s.requestQueue <- &lsproto.RequestMessage{ID: jsonrpc.NewIDString("fix-all"), Method: lsproto.MethodTextDocumentCodeAction,
		Params: &lsproto.CodeActionParams{
			TextDocument: lsproto.TextDocumentIdentifier{Uri: uri},
			Context:      &lsproto.CodeActionContext{Only: &[]lsproto.CodeActionKind{codeActionKindSourceFixAllRslint}},
		},
	}
	stop := startTestDispatchLoop(t, s)
	response := nextTestLSPMessage(t, outgoing).AsResponse()
	if response.Error != nil {
		t.Fatalf("fix-all failed: %+v", response.Error)
	}
	result := response.Result.(lsproto.CodeActionResponse)
	if result.CommandOrCodeActionArray == nil || len(*result.CommandOrCodeActionArray) != 0 {
		t.Fatal("clean document unexpectedly needed edits")
	}
	baseline := nextTestLSPMessage(t, outgoing).AsRequest().Params.(*lsproto.PublishDiagnosticsParams)
	if baseline.Uri != uri || len(baseline.Diagnostics) != 0 {
		t.Fatalf("initial diagnostics = %+v", baseline)
	}
	stop()
}

type channelReader struct {
	ch chan *lsproto.Message
}

func (r *channelReader) Read() (*lsproto.Message, error) {
	msg, ok := <-r.ch
	if !ok {
		return nil, context.Canceled
	}
	return msg, nil
}

// nonComparableContext is a custom context.Context whose dynamic type contains a
// slice field so interface equality (`bg != ctx`) would panic at runtime.
type nonComparableContext struct {
	context.Context
	extra []int
}

type blockingReader struct {
	ready chan struct{}
	msg   *lsproto.Message
}

func (r *blockingReader) Read() (*lsproto.Message, error) {
	<-r.ready
	return r.msg, nil
}

func TestShutdownCancellationUnblocksFullQueues(t *testing.T) {
	t.Run("PublishDiagnostics accepts non-comparable custom contexts without panicking", func(t *testing.T) {
		queue := make(chan *lsproto.Message, 2)
		ctx := nonComparableContext{Context: context.Background(), extra: []int{1}}
		bgCtx, bgCancel := context.WithCancel(context.Background())
		defer bgCancel()
		bg := nonComparableContext{Context: bgCtx, extra: []int{2}}

		s := &Server{
			outgoingQueue: queue,
			backgroundCtx: bg,
		}
		if err := s.PublishDiagnostics(ctx, &lsproto.PublishDiagnosticsParams{
			Uri:         "file:///custom-ctx.ts",
			Diagnostics: []*lsproto.Diagnostic{},
		}); err != nil {
			t.Fatalf("PublishDiagnostics with non-comparable context failed: %v", err)
		}
		if len(queue) != 1 {
			t.Fatalf("outgoingQueue len = %d, want 1", len(queue))
		}

		// When backgroundCtx cancels while outgoingQueue is full, PublishDiagnostics
		// still returns backgroundCtx.Err() cleanly without comparing ctx values.
		queue <- <-queue
		queue <- lsproto.TextDocumentPublishDiagnosticsInfo.NewNotificationMessage(&lsproto.PublishDiagnosticsParams{
			Uri:         "file:///fill.ts",
			Diagnostics: []*lsproto.Diagnostic{},
		}).Message()
		done := make(chan error, 1)
		go func() {
			done <- s.PublishDiagnostics(ctx, &lsproto.PublishDiagnosticsParams{
				Uri:         "file:///blocked-custom.ts",
				Diagnostics: []*lsproto.Diagnostic{},
			})
		}()
		bgCancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("PublishDiagnostics(non-comparable) error = %v, want context.Canceled", err)
			}
		case <-time.After(time.Second):
			t.Fatal("PublishDiagnostics deadlocked on full outgoingQueue with non-comparable context")
		}
	})

	t.Run("PublishDiagnostics honors canceled ctx and backgroundCtx on full outgoingQueue", func(t *testing.T) {
		sentinel := lsproto.TextDocumentPublishDiagnosticsInfo.NewNotificationMessage(&lsproto.PublishDiagnosticsParams{
			Uri:         "file:///sentinel.ts",
			Diagnostics: []*lsproto.Diagnostic{},
		}).Message()
		queue := make(chan *lsproto.Message, 1)
		queue <- sentinel

		ctx, cancel := context.WithCancel(context.Background())
		s := &Server{
			outgoingQueue: queue,
			backgroundCtx: context.Background(),
		}

		done := make(chan error, 1)
		go func() {
			done <- s.PublishDiagnostics(ctx, &lsproto.PublishDiagnosticsParams{
				Uri:         "file:///blocked.ts",
				Diagnostics: []*lsproto.Diagnostic{},
			})
		}()

		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("PublishDiagnostics error = %v, want context.Canceled", err)
			}
		case <-time.After(time.Second):
			t.Fatal("PublishDiagnostics deadlocked on full outgoingQueue after ctx cancellation")
		}

		bgCtx, bgCancel := context.WithCancel(context.Background())
		s.backgroundCtx = bgCtx
		bgDone := make(chan error, 1)
		go func() {
			bgDone <- s.PublishDiagnostics(context.Background(), &lsproto.PublishDiagnosticsParams{
				Uri:         "file:///blocked-bg.ts",
				Diagnostics: []*lsproto.Diagnostic{},
			})
		}()

		bgCancel()
		select {
		case err := <-bgDone:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("PublishDiagnostics(bg) error = %v, want context.Canceled", err)
			}
		case <-time.After(time.Second):
			t.Fatal("PublishDiagnostics deadlocked on full outgoingQueue after backgroundCtx cancellation")
		}

		if got := <-queue; got != sentinel {
			t.Fatal("full outgoingQueue was modified while dropping canceled diagnostics")
		}
	})

	t.Run("sendResponse unblocks on full outgoingQueue when backgroundCtx is canceled", func(t *testing.T) {
		sentinel := (&lsproto.ResponseMessage{ID: jsonrpc.NewIDString("sentinel")}).Message()
		queue := make(chan *lsproto.Message, 1)
		queue <- sentinel

		bgCtx, bgCancel := context.WithCancel(context.Background())
		s := &Server{
			outgoingQueue: queue,
			backgroundCtx: bgCtx,
		}

		done := make(chan struct{})
		go func() {
			s.sendResult(jsonrpc.NewIDString("blocked-resp"), struct{}{})
			close(done)
		}()

		bgCancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("sendResponse deadlocked on full outgoingQueue after backgroundCtx cancellation")
		}

		if got := <-queue; got != sentinel {
			t.Fatal("full outgoingQueue was modified while dropping canceled response")
		}
	})

	t.Run("readLoop unblocks on full requestQueue when ctx is canceled and cleans pending request", func(t *testing.T) {
		reqQueue := make(chan *lsproto.RequestMessage, 1)
		reqQueue <- &lsproto.RequestMessage{Method: lsproto.MethodSetTrace}

		readerCh := make(chan *lsproto.Message, 1)
		id := jsonrpc.NewIDString("blocked-client-req")
		readerCh <- (&lsproto.RequestMessage{
			ID:     id,
			Method: lsproto.MethodTextDocumentCodeAction,
		}).Message()

		ctx, cancel := context.WithCancel(context.Background())
		s := &Server{
			r:                     &channelReader{ch: readerCh},
			requestQueue:          reqQueue,
			outgoingQueue:         make(chan *lsproto.Message, 1),
			backgroundCtx:         ctx,
			initializeParams:      &lsproto.InitializeParams{},
			pendingClientRequests: make(map[jsonrpc.ID]pendingClientRequest),
		}

		done := make(chan error, 1)
		go func() {
			done <- s.readLoop(ctx)
		}()

		// Wait until readLoop has registered the client request before blocking on requestQueue.
		deadline := time.Now().Add(time.Second)
		for {
			s.pendingClientRequestsMu.Lock()
			_, registered := s.pendingClientRequests[*id]
			s.pendingClientRequestsMu.Unlock()
			if registered {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("readLoop did not read and register the request before blocking")
			}
			time.Sleep(time.Millisecond)
		}

		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("readLoop error = %v, want context.Canceled", err)
			}
		case <-time.After(time.Second):
			t.Fatal("readLoop deadlocked on full requestQueue after ctx cancellation")
		}

		s.pendingClientRequestsMu.Lock()
		pendingCount := len(s.pendingClientRequests)
		s.pendingClientRequestsMu.Unlock()
		if pendingCount != 0 {
			t.Fatalf("canceled queued request leaked %d pending client entries", pendingCount)
		}
	})

	t.Run("readLoop exits immediately when ctx is canceled before read returns", func(t *testing.T) {
		ready := make(chan struct{})
		id := jsonrpc.NewIDString("post-cancel-req")
		reader := &blockingReader{
			ready: ready,
			msg: (&lsproto.RequestMessage{
				ID:     id,
				Method: lsproto.MethodTextDocumentCodeAction,
			}).Message(),
		}

		ctx, cancel := context.WithCancel(context.Background())
		reqQueue := make(chan *lsproto.RequestMessage, 4)
		s := &Server{
			r:                     reader,
			requestQueue:          reqQueue,
			outgoingQueue:         make(chan *lsproto.Message, 4),
			backgroundCtx:         ctx,
			initializeParams:      &lsproto.InitializeParams{},
			pendingClientRequests: make(map[jsonrpc.ID]pendingClientRequest),
		}

		done := make(chan error, 1)
		go func() {
			done <- s.readLoop(ctx)
		}()

		// Cancel ctx while readLoop is blocked inside s.read(), then unblock s.read().
		cancel()
		close(ready)

		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("readLoop error = %v, want context.Canceled", err)
			}
		case <-time.After(time.Second):
			t.Fatal("readLoop did not exit after cancellation")
		}

		if len(reqQueue) != 0 {
			t.Fatalf("canceled readLoop enqueued %d requests", len(reqQueue))
		}
		s.pendingClientRequestsMu.Lock()
		pendingCount := len(s.pendingClientRequests)
		s.pendingClientRequestsMu.Unlock()
		if pendingCount != 0 {
			t.Fatalf("canceled readLoop leaked %d pending client entries", pendingCount)
		}
	})
}
