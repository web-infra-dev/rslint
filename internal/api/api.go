// Package api is the programmatic IPC service used by `--api` mode (consumed
// by packages/rslint-wasm and packages/rslint-api). Most requests flow from
// the host to Go; lint may also dispatch plugin work back to a capable host.
//
// Framing is shared with internal/ipc (the single source of the
// length-prefixed-JSON wire format); this package only owns the
// application-level request/response types and the inbound dispatch.
package api

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/api/encoder"
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/inspector"
	"github.com/web-infra-dev/rslint/internal/ipc"
)

// Re-export types from inspector package for backward compatibility
type (
	GetAstInfoRequest  = inspector.GetAstInfoRequest
	GetAstInfoResponse = inspector.GetAstInfoResponse
	NodeInfo           = inspector.NodeInfo
	NodeListMeta       = inspector.NodeListMeta
	TypeInfo           = inspector.TypeInfo
	IndexInfoType      = inspector.IndexInfoType
	SymbolInfo         = inspector.SymbolInfo
	SignatureInfo      = inspector.SignatureInfo
	TypePredicateInfo  = inspector.TypePredicateInfo
	FlowInfo           = inspector.FlowInfo
)

// AstInfoBuilder wraps inspector.Builder for backward compatibility
type AstInfoBuilder = inspector.Builder

// NewAstInfoBuilder creates a new AST info builder (backward compatible)
func NewAstInfoBuilder(c *checker.Checker, sf *ast.SourceFile) *AstInfoBuilder {
	return inspector.NewBuilder(c, sf)
}

// Application-level message kinds handled by this service. The transport-
// level kinds (response/error/handshake/exit) live in internal/ipc.
const (
	// KindLint is sent from JS to Go to request linting.
	KindLint ipc.MessageKind = "lint"
	// KindGetAstInfo is sent from JS to Go to request AST info at a position.
	KindGetAstInfo ipc.MessageKind = "getAstInfo"
	// KindPluginLint is sent from Go to JS to run community ESLint plugin rules.
	KindPluginLint ipc.MessageKind = "pluginLint"
	// KindTypeService answers semantic reads nested inside an active pluginLint.
	KindTypeService ipc.MessageKind = "typeService"
	// KindLoadConfigs asks a capable Node host to evaluate one Go-discovered
	// config frontier.
	KindLoadConfigs ipc.MessageKind = "loadConfigs"
	// KindActivateConfigs asks Node to validate and prepare the final effective
	// config/plugin generation before Go commits it.
	KindActivateConfigs ipc.MessageKind = "activateConfigs"
)

// Version is the IPC protocol version.
const Version = "6.0.0"

const CapabilityReversePluginLint = "reversePluginLint"
const CapabilityReverseConfigLoad = "reverseConfigLoadV1"
const CapabilityCompactPluginBatch = "compactPluginBatchV1"
const CapabilityBinaryTypeOrigins = "binaryTypeOriginsV1"

// HandshakeRequest represents a handshake request
type HandshakeRequest struct {
	Version      string   `json:"version"`
	Capabilities []string `json:"capabilities,omitempty"`
}

// HandshakeResponse represents a handshake response
type HandshakeResponse struct {
	Version      string   `json:"version"`
	OK           bool     `json:"ok"`
	Capabilities []string `json:"capabilities,omitempty"`
}

// LintRequest represents a lint request from JS to Go
type LintRequest struct {
	// Patterns are raw file/directory/glob inputs, mutually exclusive with Files
	// and its expansion metadata. FileContents remains a read overlay.
	Patterns []string `json:"patterns"`
	// Keep an explicitly empty target array distinct from omitted/null targets.
	Files []string `json:"files"`
	// CanonicalFiles is parallel to Files when the host already resolved physical
	// identity. Go uses these paths for this request instead of repeating realpath
	// calls; omitted by lower-level clients that have no pre-resolved identity.
	CanonicalFiles []string `json:"canonicalFiles,omitempty"`
	// Parallel to Files. Nil entries are literal files; other entries list the
	// directory/glob inputs that actually expanded the candidate file.
	FileScanDirectories [][]string `json:"fileScanDirectories,omitempty"`
	// Config is the low-level, already-resolved RslintConfig path used by WASM
	// and custom service clients. High-level native callers normally leave it
	// empty and use ConfigDiscovery: Go then discovers candidates/ownership and
	// asks the bidirectional Node host only to evaluate and normalize exact
	// JS/TS modules. Empty/absent without ConfigDiscovery means "no config"
	// (zero rules). Rules and languageOptions live in the entries; there is no
	// separate ruleOptions/languageOptions override surface.
	Config json.RawMessage `json:"config,omitempty"`
	// ConfigDiscovery enables the high-level host-filesystem path. It is
	// mutually exclusive with Config and intentionally unsupported by WASM.
	ConfigDiscovery *ConfigDiscoveryRequest `json:"configDiscovery,omitempty"`
	// Owner and anchor directory for the low-level Config. In high-level
	// discovery, module entries without basePath use their owner; inline override
	// entries without basePath use WorkingDirectory. An authored basePath instead
	// inherits the selected ConfigArray base.
	ConfigDirectory string `json:"configDirectory,omitempty"`
	// PluginConfigDirectory is the opaque worker routing key for community
	// plugins. It is independent from the directory used to resolve config paths.
	PluginConfigDirectory string            `json:"pluginConfigDirectory,omitempty"`
	WorkingDirectory      string            `json:"workingDirectory,omitempty"`
	FileContents          map[string]string `json:"fileContents,omitempty"` // Map of file paths to their contents for VFS
	// EslintPlugins carries the names included as Node-dispatched placeholders
	// in this request's rule catalog. The live implementations remain in JS.
	EslintPlugins []EslintPluginEntry `json:"eslintPlugins,omitempty"`
	// Fix, when true, applies rule auto-fixes in-band and returns the final source
	// for each file to which a fix was applied in LintResponse.Output (ESLint's
	// `fix: true`). The fix is computed but NOT written to disk — the JS side
	// (Rslint.outputFixes) writes it. Diagnostics and encoded sources describe the
	// final post-fix generation.
	Fix                       bool `json:"fix,omitempty"`
	IncludeEncodedSourceFiles bool `json:"includeEncodedSourceFiles,omitempty"` // Whether to include encoded source files in response
}

// ConfigDiscoveryRequest is the API-facing scope for Go's shared staged
// discovery coordinator. Files themselves remain in LintRequest.Files.
type ConfigDiscoveryRequest struct {
	ExplicitConfigPath string `json:"explicitConfigPath,omitempty"`
	// Directories are static roots for the already-expanded Files set. Go limits
	// config discovery below them to branches that can govern those files.
	Directories   []string `json:"directories,omitempty"`
	ExplicitFiles []bool   `json:"explicitFiles,omitempty"`
	// OverrideConfig is appended to every selected config. Entries without
	// basePath retain LintRequest.WorkingDirectory as their authored relative-path
	// base; an authored basePath inherits the selected ConfigArray base.
	OverrideConfig json.RawMessage `json:"overrideConfig,omitempty"`
}

// EslintPluginEntry is the wire metadata for one object-form ESLint plugin.
// Prefix is the config mount name; RuleNames are names relative to the prefix.
type EslintPluginEntry struct {
	Prefix    string   `json:"prefix"`
	RuleNames []string `json:"ruleNames"`
}
type ByteArray []byte

// LintResponse represents a lint response from Go to JS
type LintResponse struct {
	Diagnostics []Diagnostic `json:"diagnostics"`
	// ErrorCount / WarningCount are split by severity (ESLint semantics):
	// ErrorCount counts only error-severity diagnostics, NOT the total.
	ErrorCount   int `json:"errorCount"`
	WarningCount int `json:"warningCount"`
	// FixableErrorCount / FixableWarningCount count diagnostics that carry an
	// auto-fix, split by severity (ESLint LintResult.fixable*Count).
	FixableErrorCount   int `json:"fixableErrorCount"`
	FixableWarningCount int `json:"fixableWarningCount"`
	FileCount           int `json:"fileCount"`
	RuleCount           int `json:"ruleCount"`
	// LintedFiles lists the files actually linted (config `ignores` excluded),
	// using each caller-visible target path. Low-level Config requests return
	// paths relative to ConfigDirectory; high-level ConfigDiscovery requests
	// return paths relative to WorkingDirectory. This is the same path space as
	// Diagnostic.FilePath and Output. The JS side seeds one LintResult per entry,
	// so ignored glob matches yield no phantom results. Present for lintFiles;
	// lintText seeds its own explicit path.
	//
	// MUST NOT be omitempty: an all-ignored lint produces an empty (non-nil)
	// slice that has to serialize as `[]`, distinct from an old binary that
	// omits the field entirely. The JS glob-fallback keys on the field's
	// ABSENCE, so collapsing empty→absent would re-seed phantom empty results.
	LintedFiles []string `json:"lintedFiles"`
	// Output holds the fixed source per file, present only when Fix was
	// requested and at least one fix applied (ESLint LintResult.output, but
	// keyed by file path since one lint covers many files). The JS side writes
	// these back via Rslint.outputFixes.
	Output             map[string]string    `json:"output,omitempty"`
	EncodedSourceFiles map[string]ByteArray `json:"encodedSourceFiles,omitempty"`
}

// Position represents a position in a file
type Position struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

// Range represents a position range in a file
type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

// Diagnostic represents a single lint diagnostic
type Diagnostic struct {
	RuleName  string `json:"ruleName"`
	Message   string `json:"message"`
	FilePath  string `json:"filePath"`
	Range     Range  `json:"range"`
	Severity  string `json:"severity,omitempty"`
	MessageId string `json:"messageId"`
	// Fixes carries at most one ESLint-merged fix in flat UTF-16 coordinates
	// (relative to BOM-free source text, with -1 addressing a leading BOM).
	Fixes       []Fix        `json:"fixes,omitempty"`
	Suggestions []Suggestion `json:"suggestions,omitempty"`
}

// Fix represents a single fix that can be applied
type Fix struct {
	Text     string `json:"text"`
	StartPos int    `json:"startPos"` // Character position in the file content
	EndPos   int    `json:"endPos"`   // Character position in the file content
}

// Suggestion is an optional, user-selected fix (ESLint's "suggestions"):
// unlike Fixes, which `fix: true` applies automatically, a suggestion is
// surfaced for the editor/user to choose. Data exposes the messageId's
// placeholder values (ESLint v10 suggestion.data).
type Suggestion struct {
	MessageId string            `json:"messageId"`
	Message   string            `json:"message"`
	Data      map[string]string `json:"data,omitempty"`
	// Fixes carries at most one ESLint-merged fix in flat UTF-16 coordinates.
	Fixes []Fix `json:"fixes,omitempty"`
}

// Handler defines the interface for handling IPC messages
type Handler interface {
	HandleLint(req LintRequest) (*LintResponse, error)
	HandleGetAstInfo(req GetAstInfoRequest) (*GetAstInfoResponse, error)
}

// Requester is the reverse-RPC capability exposed to a bidirectional lint
// handler. ipc.Channel implements it directly.
type Requester interface {
	NewRequestOutput(ctx context.Context) (*ipc.RequestOutput, error)
	SendRequest(ctx context.Context, kind ipc.MessageKind, payload any, attachments ...ipc.Attachment) (*ipc.Message, error)
}

// PeerCapabilityRequester augments Requester with the capabilities declared by
// the remote peer during the API handshake. Direct/embedded callers may keep
// implementing Requester alone; the API Service always supplies this richer
// view so a handler can validate capabilities learned only after a reverse
// operation (for example object-form plugins discovered from a config module).
type PeerCapabilityRequester interface {
	Requester
	PeerSupportsCapability(capability string) bool
}

type serviceRequester struct {
	Requester
	peerCapabilities map[string]struct{}
}

func (requester serviceRequester) PeerSupportsCapability(capability string) bool {
	_, ok := requester.peerCapabilities[capability]
	return ok
}

type peerCapabilitiesContextKey struct{}

// WithPeerCapabilities returns a context carrying a snapshot of the peer's
// negotiated capabilities for concurrent handlers such as HandlePluginTypeServices.
func WithPeerCapabilities(ctx context.Context, capabilities map[string]struct{}) context.Context {
	if len(capabilities) == 0 {
		return ctx
	}
	copied := make(map[string]struct{}, len(capabilities))
	for capability := range capabilities {
		copied[capability] = struct{}{}
	}
	return context.WithValue(ctx, peerCapabilitiesContextKey{}, copied)
}

// PeerSupportsCapabilityFromContext reports whether the peer capability set
// attached to ctx includes capability.
func PeerSupportsCapabilityFromContext(ctx context.Context, capability string) bool {
	if ctx == nil {
		return false
	}
	caps, _ := ctx.Value(peerCapabilitiesContextKey{}).(map[string]struct{})
	_, ok := caps[capability]
	return ok
}

// BidirectionalHandler is an optional extension to Handler. Existing handlers
// continue to receive HandleLint; handlers that implement this interface also
// receive the request context and reverse-RPC transport.
type BidirectionalHandler interface {
	HandleLintWithContext(ctx context.Context, req LintRequest, requester Requester) (*LintResponse, error)
}

// PluginTypeServiceHandler is independent from the serialized top-level API
// requests: an active lint must keep serving its worker's nested reads.
type PluginTypeServiceHandler interface {
	HandlePluginTypeServices(ctx context.Context, msg *ipc.Message) (any, error)
}

// SyncPluginTypeServiceHandler enables the optional direct shared-memory RPC
// fast path for plugin type queries in `--api` mode.
type SyncPluginTypeServiceHandler interface {
	HandleSyncPluginTypeServices(ctx context.Context, reqs []ipc.SyncRequest, reply ipc.SyncReplyFunc)
}

// Service manages bidirectional IPC communication for `--api` mode. Framing,
// request multiplexing, and the continuously running read loop are delegated
// to internal/ipc.Channel.
type Service struct {
	handler Handler
	channel *ipc.Channel
	reader  *observedReader

	// Preserve the old service's one-at-a-time inbound handling. Channel keeps
	// reading while this lock is held, so reverse responses are still routed and
	// a lint handler can synchronously await pluginLint without deadlocking.
	handlerMu              sync.Mutex
	handshakeOK            bool
	peerCapabilities       map[string]struct{}
	peerCapabilitiesAtomic atomic.Pointer[map[string]struct{}]

	exitRequested bool
	exitReply     chan *ipc.ResponseReceipt
}

// NewService creates a new IPC service
func NewService(reader io.Reader, writer io.Writer, handler Handler) *Service {
	s := &Service{
		handler:   handler,
		reader:    &observedReader{reader: reader},
		exitReply: make(chan *ipc.ResponseReceipt, 1),
	}
	s.channel = ipc.NewChannel(s.reader, writer)
	s.channel.SetInboundHandler(s.handleInbound)
	if syncHandler, ok := handler.(SyncPluginTypeServiceHandler); ok {
		s.channel.SetSyncHandler(syncHandler.HandleSyncPluginTypeServices)
	}
	return s
}

// Start starts the IPC service
func (s *Service) Start() error {
	s.channel.Start()
	select {
	case receipt := <-s.exitReply:
		select {
		case <-receipt.Done():
			if err := receipt.Err(); err != nil {
				_ = s.channel.Close()
				return fmt.Errorf("api: write exit acknowledgement: %w", err)
			}
		case <-s.channel.Done():
			return s.channelResult()
		}
		// A terminal response seals later writes before completing its receipt;
		// Close now publishes channel shutdown without racing a queued writer.
		_ = s.channel.Close()
		return nil
	case <-s.channel.Done():
		return s.channelResult()
	}
}

func (s *Service) channelResult() error {
	err := s.reader.Err()
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("api: IPC transport closed unexpectedly")
}

func (s *Service) handleInbound(ctx context.Context, msg *ipc.Message) (any, error) {
	if msg.Kind == KindTypeService {
		if handler, ok := s.handler.(PluginTypeServiceHandler); ok {
			if caps := s.peerCapabilitiesAtomic.Load(); caps != nil {
				ctx = WithPeerCapabilities(ctx, *caps)
			}
			return handler.HandlePluginTypeServices(ctx, msg)
		}
		return nil, errors.New("API handler does not support plugin type services")
	}
	s.handlerMu.Lock()
	defer s.handlerMu.Unlock()

	switch msg.Kind {
	case ipc.KindHandshake:
		var req HandshakeRequest
		if err := msg.Decode(&req); err != nil {
			return nil, fmt.Errorf("failed to parse handshake request: %w", err)
		}
		s.handshakeOK = req.Version == Version
		caps := make(map[string]struct{}, len(req.Capabilities))
		for _, capability := range req.Capabilities {
			caps[capability] = struct{}{}
		}
		s.peerCapabilities = caps
		s.peerCapabilitiesAtomic.Store(&caps)
		var capabilities []string
		if _, ok := s.handler.(BidirectionalHandler); ok {
			capabilities = append(capabilities,
				CapabilityReversePluginLint,
				CapabilityReverseConfigLoad,
				CapabilityCompactPluginBatch,
			)
		}
		if _, ok := s.handler.(PluginTypeServiceHandler); ok {
			capabilities = append(capabilities, CapabilityBinaryTypeOrigins)
		}
		return HandshakeResponse{
			Version:      Version,
			OK:           s.handshakeOK,
			Capabilities: capabilities,
		}, nil

	case KindLint:
		if !s.handshakeOK {
			return nil, fmt.Errorf("API protocol handshake required (expected version %s)", Version)
		}
		var req LintRequest
		if err := msg.Decode(&req); err != nil {
			return nil, fmt.Errorf("failed to parse lint request: %w", err)
		}
		handler, bidirectional := s.handler.(BidirectionalHandler)
		if len(req.EslintPlugins) > 0 {
			if !bidirectional {
				return nil, errors.New("API handler does not support reversePluginLint requests")
			}
			if _, ok := s.peerCapabilities[CapabilityReversePluginLint]; !ok {
				return nil, errors.New("API peer does not advertise reversePluginLint capability")
			}
		}
		if req.ConfigDiscovery != nil {
			if !bidirectional {
				return nil, errors.New("API handler does not support reverseConfigLoad requests")
			}
			if _, ok := s.peerCapabilities[CapabilityReverseConfigLoad]; !ok {
				return nil, errors.New("API peer does not advertise reverseConfigLoadV1 capability")
			}
		}
		if bidirectional {
			return handler.HandleLintWithContext(ctx, req, serviceRequester{
				Requester:        s.channel,
				peerCapabilities: s.peerCapabilities,
			})
		}
		return s.handler.HandleLint(req)

	case KindGetAstInfo:
		if !s.handshakeOK {
			return nil, fmt.Errorf("API protocol handshake required (expected version %s)", Version)
		}
		var req GetAstInfoRequest
		if err := msg.Decode(&req); err != nil {
			return nil, fmt.Errorf("failed to parse get ast info request: %w", err)
		}
		return s.handler.HandleGetAstInfo(req)

	case ipc.KindExit:
		if s.exitRequested {
			return struct{}{}, nil
		}
		s.exitRequested = true
		response, receipt := ipc.TrackTerminalResponse(struct{}{})
		s.exitReply <- receipt
		return response, nil

	default:
		return nil, fmt.Errorf("unknown message kind: %s", msg.Kind)
	}
}

// observedReader records the terminal read error so Service.Start can retain
// the legacy clean-EOF behavior while Channel owns frame decoding. It tracks
// only frame byte counts (never payload copies), allowing it to distinguish a
// clean frame-boundary EOF from a truncated frame.
type observedReader struct {
	reader    io.Reader
	mu        sync.Mutex
	err       error
	header    [4]byte
	headerLen int
	remaining uint32
	inBody    bool
}

func (r *observedReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.mu.Lock()
	r.observe(p[:n])
	if err != nil {
		if errors.Is(err, io.EOF) && (r.headerLen != 0 || r.inBody) {
			r.err = io.ErrUnexpectedEOF
		} else {
			r.err = err
		}
	}
	r.mu.Unlock()
	return n, err
}

func (r *observedReader) observe(data []byte) {
	for len(data) > 0 {
		if !r.inBody {
			n := min(4-r.headerLen, len(data))
			copy(r.header[r.headerLen:], data[:n])
			r.headerLen += n
			data = data[n:]
			if r.headerLen < 4 {
				continue
			}
			r.remaining = binary.LittleEndian.Uint32(r.header[:])
			r.headerLen = 0
			if r.remaining == 0 {
				continue
			}
			r.inBody = true
		}

		n := len(data)
		if uint64(n) > uint64(r.remaining) {
			n = int(r.remaining)
		}
		r.remaining -= uint32(n)
		data = data[n:]
		if r.remaining == 0 {
			r.inBody = false
		}
	}
}

func (r *observedReader) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

// IsIPCMode returns true if the process is in IPC mode
func IsIPCMode() bool {
	return os.Getenv("RSLINT_IPC") == "1"
}

func EncodeAST(sourceFile *ast.SourceFile, id string) ([]byte, error) {
	data, _, err := encoder.EncodeSourceFile(sourceFile)
	return data, err
}
