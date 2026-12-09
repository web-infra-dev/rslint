//go:build !js

// ipc_cli.go — the IPC CLI entry. Every user-facing rslint CLI invocation
// reaches the Go binary here: the Node parent (packages/rslint cli.ts →
// engine.ts) spawns this binary, owns its stdin/stdout as a bidirectional
// IPC frame stream (internal/ipc.Channel), drives an `init` handshake,
// forwards lint output as `output` frames, and acks `shutdown`.
//
// Topology:
//
//	┌─ Node parent (cli.ts → engine.ts) ───────────────────────┐
//	│  spawn(binary, ...userArgs)                               │
//	│  stdin/stdout = bidirectional IPC frames (ipc.Channel)    │
//	│  stderr       = inherited                                 │
//	│  sends `init`; awaits `response{ok:true}`                 │
//	│  forwards `output` requests/notifications to real stdout  │
//	└───────────────────────────────────────────────────────────┘
//
// Pipeline: parseLintFlags → start ipc.Channel on the real stdin/stdout →
// wait `init` (or signal) → redirect stdout through `output` frames →
// dispatch on intent (--help / --init / lint) → run the shared
// handleLintCommand with a typed Go-discovered catalog → drain output, send
// `shutdown`, exit.
//
// Exit codes: 0 clean · 1 lint/config errors · 2 IPC failure (peer
// disconnect, init/transport error) · 128 + signal number on interruption.
//
// Excluded from the js/wasm build: signal handling needs syscall.SIGHUP,
// undefined there, and there is no Node IPC parent. ipc_cli_js.go provides a
// native fallback runCLI for that target.

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/api"
	"github.com/web-infra-dev/rslint/internal/api/plugin"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/discovery"
	"github.com/web-infra-dev/rslint/internal/ipc"
	"github.com/web-infra-dev/rslint/internal/output"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// Application-level IPC message kinds for the CLI ⇆ Node engine protocol.
// The transport (ipc.Channel) owns response/error, storage configuration and
// lifecycle kinds; application kinds travel through the same opaque envelope.
const (
	kindInit            ipc.MessageKind = "init"            // Node → Go: handshake payload
	kindShutdown        ipc.MessageKind = "shutdown"        // Go → Node: lint done
	kindOutput          ipc.MessageKind = "output"          // Go → Node: forwarded stdout text (request = acknowledged)
	kindPluginLint      ipc.MessageKind = "pluginLint"      // Go → Node: execute one logical plugin request
	kindPrewarmPlugins  ipc.MessageKind = "prewarmPlugins"  // Go → Node: prewarm plugin workers while Programs build
	kindLoadConfigs     ipc.MessageKind = "loadConfigs"     // Go → Node: evaluate one config frontier
	kindActivateConfigs ipc.MessageKind = "activateConfigs" // Go → Node: prepare the effective config/plugin set
	kindPrepareConfigs  ipc.MessageKind = "prepareConfigs"  // Go → Node: start activation, return planning metadata
)

type prewarmPluginsPayload struct {
	ExpectedFiles int `json:"expectedFiles"`
}

func sendPrewarmPlugins(ch *ipc.Channel, expectedFiles int) error {
	return ch.SendNotification(kindPrewarmPlugins, prewarmPluginsPayload{
		ExpectedFiles: expectedFiles,
	})
}

// initPayload mirrors the IPC `init` message sent by engine.ts. Field shape
// is the wire contract — keep in sync with packages/rslint/src/engine.ts.
type initPayload struct {
	// Runtime: out-of-band switches without a 1:1 user flag.
	Runtime runtimePayload `json:"runtime,omitempty"`

	// User-flag mirrors the Node parent authoritatively drives: the working
	// directory and the discovered positional file/dir set, plus a few
	// switches it prefers to control. User flags also arrive as Go args via
	// parseLintFlags; payload values supplement (never disable) them.
	Files            []string `json:"files,omitempty"`
	WorkingDirectory string   `json:"workingDirectory,omitempty"`
	Format           string   `json:"format,omitempty"`
	FixMode          bool     `json:"fixMode,omitempty"`

	// ConfigDiscovery asks Go to own config discovery. Every lint invocation
	// supplies it; help and init intentionally bypass discovery.
	ConfigDiscovery *configDiscoveryPayload `json:"configDiscovery,omitempty"`
}

type configDiscoveryPayload struct {
	ExplicitConfigPath string `json:"explicitConfigPath,omitempty"`
}

type ipcConfigModuleLoader struct {
	channel            *ipc.Channel
	completeActivation func() error
}

func (loader *ipcConfigModuleLoader) LoadConfigs(ctx context.Context, request discovery.ConfigLoadBatchRequest) (discovery.ConfigLoadBatchResponse, error) {
	msg, err := loader.channel.SendRequest(ctx, kindLoadConfigs, request)
	if err != nil {
		return discovery.ConfigLoadBatchResponse{}, err
	}
	var response discovery.ConfigLoadBatchResponse
	if err := msg.Decode(&response); err != nil {
		return discovery.ConfigLoadBatchResponse{}, fmt.Errorf("decode loadConfigs response: %w", err)
	}
	return response, nil
}

func (loader *ipcConfigModuleLoader) ActivateConfigs(ctx context.Context, request discovery.ConfigActivationRequest) (discovery.ConfigActivationResponse, error) {
	response, err := loader.requestActivation(ctx, kindPrepareConfigs, request)
	if err != nil {
		return discovery.ConfigActivationResponse{}, err
	}
	if len(response.EslintPluginEntries) > 0 {
		loader.completeActivation = func() error {
			activated, err := loader.requestActivation(ctx, kindActivateConfigs, request)
			if err != nil {
				return err
			}
			if activated.TransactionID != response.TransactionID || !slices.EqualFunc(
				activated.EslintPluginEntries, response.EslintPluginEntries,
				func(a, b rule.ESLintPluginMetadata) bool {
					return a.Prefix == b.Prefix && slices.Equal(a.RuleNames, b.RuleNames)
				},
			) {
				return errors.New("config activation does not match prepared metadata")
			}
			return nil
		}
	}
	return response, nil
}

func (loader *ipcConfigModuleLoader) requestActivation(ctx context.Context, kind ipc.MessageKind, request discovery.ConfigActivationRequest) (discovery.ConfigActivationResponse, error) {
	msg, err := loader.channel.SendRequest(ctx, kind, request)
	if err != nil {
		return discovery.ConfigActivationResponse{}, err
	}
	var response discovery.ConfigActivationResponse
	if err := msg.Decode(&response); err != nil {
		return discovery.ConfigActivationResponse{}, fmt.Errorf("decode %s response: %w", kind, err)
	}
	return response, nil
}

// runtimePayload is the IPC-bound subset of runtime knobs that don't have (or
// shouldn't duplicate) a 1:1 user flag. Adding a field is a wire change.
type runtimePayload struct {
	// StdoutIsTTY reports whether the peer's real stdout — the terminal the
	// forwarded lint output lands on — is a TTY. The Go process cannot
	// observe this itself (its own stdout is the IPC pipe). Absent (false)
	// when unavailable (for example in the wasm fallback), which degrades to
	// colorless output.
	StdoutIsTTY    bool  `json:"stdoutIsTTY,omitempty"`
	SingleThreaded bool  `json:"singleThreaded,omitempty"`
	StartTimeMs    int64 `json:"startTimeMs,omitempty"`
}

// initDelivery carries the request and its acknowledgement to the command.
type initDelivery struct {
	payload *initPayload
	reply   *ipc.ResponseReceipt
	session context.Context
}

// runCLI owns the native CLI process and the connection to its Node host.
func runCLI(args []string, explicitIPC bool) int {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)
	// Stdout is the IPC transport. A broken pipe must return EPIPE so the
	// channel can cancel the run and deferred cleanup can finish profiling.
	brokenPipe := make(chan os.Signal, 1)
	signal.Notify(brokenPipe, syscall.SIGPIPE)
	defer signal.Stop(brokenPipe)
	ch := ipc.NewChannel(os.Stdin, os.Stdout)
	defer ch.Close()

	finished := make(chan int, 1)
	go func() { finished <- runIPCCommand(ch, args, explicitIPC) }()

	var exitCode int
	select {
	case code := <-finished:
		return code
	case sig := <-signals:
		exitCode = 128 + int(sig.(syscall.Signal)) //nolint:forcetypeassert // Notify only subscribes to syscall.Signal values.
		_ = ch.Close()
	case <-ch.Done():
		exitCode = 2
	}
	// Give active fixes and profiles time to finish. A write to inherited
	// stderr can still block after the command context is canceled.
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
	}
	return exitCode
}

func runIPCCommand(ch *ipc.Channel, args []string, explicitIPC bool) int {
	// Format validation runs once below after merging `init.format` (before
	// config discovery) so both the default IPC entry and `--cli` honor host
	// format overrides over an invalid argv `--format`.
	baseArgs, help, parseFatal := parseLintFlags(args)
	if parseFatal != 0 && !explicitIPC {
		// Direct invocations without `--cli` may have no IPC peer sending
		// `init`; fail fast instead of blocking on the 60s init timeout.
		return parseFatal
	}

	initCh := make(chan initDelivery, 1)
	var initOnce sync.Once
	ch.SetInboundHandler(func(session context.Context, msg *ipc.Message) (any, error) {
		switch msg.Kind {
		case api.KindTypeService:
			return plugin.HandleTypeServices(session, msg)
		case kindInit:
			var p initPayload
			if err := msg.Decode(&p); err != nil {
				return nil, fmt.Errorf("decode init: %w", err)
			}
			response, receipt := ipc.TrackResponse(map[string]any{"ok": true})
			// Exactly-once: engine.ts sends one init; defensive vs a buggy peer.
			initOnce.Do(func() {
				initCh <- initDelivery{payload: &p, reply: receipt, session: session}
			})
			return response, nil
		default:
			return nil, fmt.Errorf("rslint: unsupported inbound kind %q", msg.Kind)
		}
	})

	ch.SetSyncHandler(plugin.HandleSyncTypeServices)
	ch.Start()

	const initTimeout = 60 * time.Second
	initTimer := time.NewTimer(initTimeout)
	defer initTimer.Stop()

	var delivery initDelivery
	select {
	case delivery = <-initCh:
	case <-ch.Done():
		if parseFatal != 0 {
			return parseFatal
		}
		return 2
	case <-initTimer.C:
		if parseFatal != 0 {
			return parseFatal
		}
		fmt.Fprintf(os.Stderr, "rslint: timed out waiting for init after %s\n", initTimeout)
		return 2
	}

	// Do not act on init until its complete response frame reached the host.
	ctx := delivery.session
	select {
	case <-delivery.reply.Done():
		if delivery.reply.Err() != nil {
			if parseFatal != 0 {
				return parseFatal
			}
			return 2
		}
	case <-ctx.Done():
		if parseFatal != 0 {
			return parseFatal
		}
		return 2
	case <-initTimer.C:
		if parseFatal != 0 {
			return parseFatal
		}
		fmt.Fprintf(os.Stderr, "rslint: timed out waiting for init after %s\n", initTimeout)
		return 2
	}
	if parseFatal != 0 {
		// Returning after the init acknowledgement lets engine.ts observe the
		// flag-parse exit code without printing a spurious "init failed" line.
		return parseFatal
	}
	payload := delivery.payload

	// Apply the payload. Working directory and the positional file set are
	// payload-authoritative; the rest supplement flag values.
	var workingDir string
	if payload.WorkingDirectory != "" {
		var err error
		workingDir, err = resolveIPCWorkingDirectory(payload.WorkingDirectory)
		if err != nil {
			fmt.Fprintf(os.Stderr, "rslint: resolve working directory %q failed: %v\n", payload.WorkingDirectory, err)
			return 2
		}
		// Hard-fail on chdir: every downstream path (config discovery, scope,
		// lint-target matching) anchors at process cwd; the wrong dir would
		// silently lint the wrong files.
		if err := os.Chdir(workingDir); err != nil {
			fmt.Fprintf(os.Stderr, "rslint: chdir to %q failed: %v\n", payload.WorkingDirectory, err)
			return 2
		}
		baseArgs.WorkingDirectory = workingDir
	}
	if len(payload.Files) > 0 {
		baseArgs.AllowFiles, baseArgs.AllowDirs = classifyPaths(payload.Files)
		baseArgs.Positional = nil
	}
	if payload.Format != "" {
		baseArgs.Format = payload.Format
	}
	if payload.FixMode {
		baseArgs.Fix = true
	}
	baseArgs.StdoutIsTTY = payload.Runtime.StdoutIsTTY
	if payload.Runtime.SingleThreaded {
		baseArgs.SingleThreaded = true
	}
	if payload.Runtime.StartTimeMs > 0 {
		baseArgs.StartTimeMs = payload.Runtime.StartTimeMs
	}
	baseArgs.FS = utils.NewCachedDiskFS()

	// Preserve help/init priority, reject an invalid payload-authoritative
	// format, validate any explicit --config path against the invocation cwd,
	// and run config discovery. --init is the only configuration operation that
	// bypasses discovery.
	if !help && !baseArgs.Init {
		if _, err := output.ParseFormat(baseArgs.Format); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 2
		}
		var explicitConfigPath string
		if payload.ConfigDiscovery != nil {
			explicitConfigPath = payload.ConfigDiscovery.ExplicitConfigPath
		}
		if baseArgs.ConfigPath != "" {
			// Prefer the explicit workingDirectory sent by Node (physical
			// `process.cwd()`): Go's `os.Getwd()` may still return a logical
			// `$PWD` symlink even after `os.Chdir(workingDir)`.
			configCwd := workingDir
			if configCwd == "" {
				var err error
				configCwd, err = os.Getwd()
				if err != nil {
					fmt.Fprintf(os.Stderr, "error: %v\n", err)
					shutdownPeer(ctx, ch)
					return 1
				}
			}
			resolvedConfigPath, err := validateExplicitConfigPath(baseArgs.ConfigPath, configCwd)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				shutdownPeer(ctx, ch)
				return 1
			}
			explicitConfigPath = resolvedConfigPath
		}
		prepareErr := prepareCLIInputs(ctx, &baseArgs)
		if prepareErr == nil {
			prepareErr = discoverCLIConfigCatalog(ctx, &baseArgs, explicitConfigPath, ch)
		}
		if err := prepareErr; err != nil {
			if ctx.Err() != nil {
				return 2
			}
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			shutdownPeer(ctx, ch)
			return 1
		}
	}

	// ── stdout redirect (mandatory for every intent) ──────────────────────
	// The peer holds the real stdout for IPC frames, so any plain-text write
	// (usage banner, "Created rslint.config.*", lint output) would corrupt the
	// frame stream if it shared the fd. Redirect through `output`
	// notifications, which the peer concatenates into its real stdout. The
	// default lifecycle start uses one acknowledged output request instead, so
	// post-start inherited stderr cannot overtake it. Deferred final stderr
	// waits for Node's shutdown acknowledgement as before.
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		fmt.Fprintf(os.Stderr, "rslint: stdout pipe: %v\n", err)
		return 2
	}
	stdoutDrainDone := make(chan struct{})
	go drainStdoutToIPC(stdoutR, ch, stdoutDrainDone)
	origStdout := os.Stdout
	os.Stdout = stdoutW
	// finalizeStdout flushes + restores stdout before the shutdown handshake.
	finalizeStdout := func() {
		os.Stdout = origStdout
		_ = stdoutW.Close()
		<-stdoutDrainDone
		_ = stdoutR.Close()
	}

	// ── Intent dispatch ────────────────────────────────────────────────────
	if help {
		// Usage prints to stderr (inherited); the redirect stays active for
		// uniformity.
		fmt.Fprint(os.Stderr, usage)
		finalizeStdout()
		shutdownPeer(ctx, ch)
		return 0
	}

	// Reverse dispatcher: send each plugin-lint batch back to the Node host
	// over the IPC channel and decode its result. Runs concurrently with the
	// native lint pass (handleLintCommand awaits it before output / --fix).
	dispatch := plugin.NewDispatcher(ch)

	// Hold the --timing table until Node confirms that its real stdout sink has
	// completed every forwarded write. Draining the Go pipe alone is not a
	// sufficient ordering edge because Node's Writable writes are asynchronous.
	var timingTable string
	baseArgs.DeferTimingTable = func(table string) { timingTable = table }
	baseArgs.StartWriter = acknowledgedOutputWriter{ctx: ctx, channel: ch}
	baseArgs.PrewarmPlugins = func(expectedFiles int) {
		_ = sendPrewarmPlugins(ch, expectedFiles)
	}

	exitCode := handleLintCommand(baseArgs, ctx, dispatch)

	finalizeStdout()
	stdoutFlushed := shutdownPeer(ctx, ch)
	if stdoutFlushed && ctx.Err() == nil && timingTable != "" {
		fmt.Fprint(os.Stderr, timingTable)
	}

	return exitCode
}

// validateExplicitConfigPath resolves a CLI -c/--config path against cwd and
// verifies that it points to an existing JS/TS config module before discovery.
func validateExplicitConfigPath(rawPath string, cwd string) (string, error) {
	resolved, err := resolvePathFromCwd(rawPath, cwd)
	if err != nil {
		return "", fmt.Errorf("cannot resolve config file %s: %w", rawPath, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("config file not found: %s", resolved)
		}
		return "", fmt.Errorf("cannot access config file %s: %w", resolved, err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("config path is a directory: %s", resolved)
	}
	if !discovery.IsSupportedConfigModulePath(resolved) {
		migrationHint := ""
		ext := filepath.Ext(resolved)
		if strings.EqualFold(ext, ".json") || strings.EqualFold(ext, ".jsonc") {
			migrationHint = " Run `rslint --init` to migrate a legacy JSON config."
		}
		return "", fmt.Errorf(
			"unsupported config file: %s\nRslint configs must be JavaScript or TypeScript modules.%s",
			resolved,
			migrationHint,
		)
	}
	return resolved, nil
}

func resolvePathFromCwd(rawPath string, cwd string) (string, error) {
	if filepath.IsAbs(rawPath) {
		return filepath.Clean(rawPath), nil
	}
	if vol := filepath.VolumeName(rawPath); vol != "" {
		// Windows drive-relative path such as `C:foo.mjs`. Anchor against cwd
		// when targeting the same drive; otherwise fall back to OS per-drive cwd.
		if strings.EqualFold(vol, filepath.VolumeName(cwd)) {
			return filepath.Join(cwd, rawPath[len(vol):]), nil
		}
		return filepath.Abs(rawPath)
	}
	if len(rawPath) > 0 && os.IsPathSeparator(rawPath[0]) {
		// Windows root-relative path such as `\foo.mjs` or `/foo.mjs`.
		return filepath.Join(filepath.VolumeName(cwd)+string(os.PathSeparator), rawPath), nil
	}
	return filepath.Join(cwd, rawPath), nil
}

// shutdownPeer waits for the host's stdout flush before deferred stderr.
func shutdownPeer(ctx context.Context, ch *ipc.Channel) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := ch.SendRequest(ctx, kindShutdown, struct{}{})
	return err == nil
}

// acknowledgedOutputWriter sends the default lifecycle start as an output
// request rather than a notification. The Node host responds only after its
// real stdout write callback completes, making Write the boundary between
// preflight and post-start work even though ordinary child stderr is inherited.
// Later report output keeps using the batched notification path below.
type acknowledgedOutputWriter struct {
	ctx     context.Context
	channel *ipc.Channel
}

type stdoutNotificationPayload struct {
	Stream string `json:"stream"`
	Text   string `json:"text"`
}

func (w acknowledgedOutputWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	payload := stdoutNotificationPayload{
		Stream: "stdout",
		Text:   string(p),
	}
	_, err := w.channel.SendRequest(w.ctx, kindOutput, &payload)
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

// classifyPaths splits exact IPC targets into files and directories using
// lexical absolute paths. An Abs failure is skipped with a stderr warning
// rather than silently dropping the path.
func classifyPaths(paths []string) (files []string, dirs []string) {
	for _, p := range paths {
		absPath, err := filepath.Abs(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "rslint: filepath.Abs(%q) failed: %v\n", p, err)
			continue
		}
		normalized := tspath.NormalizePath(absPath)
		info, statErr := os.Stat(absPath)
		if statErr == nil && info.IsDir() {
			dirs = append(dirs, normalized)
		} else {
			files = append(files, normalized)
		}
	}
	return files, dirs
}

func discoverCLIConfigCatalog(
	ctx context.Context,
	args *lintArgs,
	explicitConfigPath string,
	channel *ipc.Channel,
) error {
	if args == nil {
		return nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get working directory for config discovery: %w", err)
	}
	cwd = tspath.NormalizePath(cwd)
	request := discovery.ConfigDiscoveryRequest{
		CWD:            cwd,
		Directories:    rslintconfig.ResolveDirectoryIdentities(args.AllowDirs, args.FS),
		ImplicitCWD:    len(args.AllowFiles) == 0 && len(args.AllowDirs) == 0,
		SingleThreaded: args.SingleThreaded,
	}
	if len(args.GlobRoots) > 0 {
		request.RecursiveDirectories = request.Directories
		request.Directories = append(request.Directories, args.GlobRoots...)
		request.LimitDirectoryWalkToFiles = true
	}
	for _, filePath := range args.AllowFiles {
		roots, scanned := args.ScanDirectories[filePath]
		request.Files = append(request.Files, discovery.DiscoveryFile{
			PathIdentity:    rslintconfig.FreezeFileIdentity(filePath, args.FS),
			Explicit:        !scanned,
			ScanDirectories: roots,
		})
	}
	loader := &ipcConfigModuleLoader{channel: channel}
	var catalog *discovery.ConfigCatalog
	if explicitConfigPath != "" {
		targetFiles := append([]discovery.DiscoveryFile(nil), request.Files...)
		targetDirectories := append([]rslintconfig.DirectoryIdentity(nil), request.Directories...)
		catalog, err = discovery.LoadExplicitConfig(
			ctx,
			args.FS,
			loader,
			discovery.ExplicitConfigRequest{
				CWD:                       cwd,
				ConfigPath:                explicitConfigPath,
				ProjectOnly:               args.TypeCheckOnly,
				TargetFiles:               targetFiles,
				TargetDirectories:         targetDirectories,
				RecursiveDirectories:      request.RecursiveDirectories,
				LimitDirectoryWalkToFiles: request.LimitDirectoryWalkToFiles,
				SingleThreaded:            args.SingleThreaded,
			},
		)
	} else {
		catalog, err = discovery.DiscoverAutomatic(ctx, args.FS, loader, request)
	}
	if err != nil {
		var allFailed *discovery.AllConfigsFailedError
		if errors.As(err, &allFailed) {
			printConfigDiscoveryFailures(allFailed.Failures)
		}
		return err
	}
	printConfigDiscoveryFailures(catalog.Failures)
	if failure := catalog.AllConfigsFailedError(); failure != nil {
		return failure
	}
	if !catalog.Explicit && len(catalog.Configs) == 0 {
		return errors.New("no rslint config found; run `rslint --init` to create one")
	}
	args.ConfigCatalog = catalog
	args.CompleteConfigActivation = loader.completeActivation
	return nil
}

// stdoutDrainMinFlushBytes is the soft floor for batching IPC `output` frames,
// paired with stdoutDrainReadBufferBytes. Reads below this are buffered and
// combined with later reads; pending bytes at or above it flush immediately.
// Sized to amortize a JSON frame's fixed overhead over large output.Render
// flushes without stalling interactive runs.
const (
	stdoutDrainReadBufferBytes = 32 * 1024
	stdoutDrainMinFlushBytes   = 32 * 1024
)

// drainStdoutToIPC consumes the stdout-redirect pipe and forwards bytes to the
// IPC peer as `output` notifications. Two correctness concerns drive it:
//
//  1. UTF-8 boundary safety. os.Pipe.Read may return chunks ending mid-
//     character; string(buf[:n]) would then emit replacement bytes and the
//     peer would see corrupted non-ASCII. We hold back any incomplete trailing
//     sequence (1-3 bytes) and prepend it to the next read.
//  2. Frame-count overhead. Each SendNotification is one JSON frame; for 100K+
//     diagnostic lines that's 100K frames of CPU + syscall overhead. We
//     coalesce up to stdoutDrainMinFlushBytes per frame; the close path always
//     flushes the remainder. The lifecycle start bypasses this drain through
//     acknowledgedOutputWriter.
//
// On the first SendNotification failure (peer closed its end) we flip into
// discard mode: keep draining r so the lint pipeline's writes don't block on a
// full pipe, but drop the bytes silently.
func drainStdoutToIPC(r io.Reader, ch *ipc.Channel, done chan<- struct{}) {
	defer close(done)
	// Reserve 4 leading bytes so an incomplete trailing UTF-8 sequence from the
	// previous read can be prepended in-place without allocating a combined slice.
	buf := make([]byte, stdoutDrainReadBufferBytes+4)
	var leftover [4]byte
	leftoverLen := 0
	var pending []byte // bytes ready to send when reads are below batch threshold
	payload := stdoutNotificationPayload{Stream: "stdout"}
	discard := false

	flushChunk := func(chunk []byte) {
		if len(chunk) == 0 || discard {
			return
		}
		payload.Text = string(chunk)
		err := ch.SendNotification(kindOutput, &payload)
		payload.Text = ""
		if err != nil {
			// The host is gone. Its stderr can be the same paused destination;
			// keep draining our producer without writing to that device again.
			discard = true
			pending = nil
			leftoverLen = 0
		}
	}

	flushPending := func() {
		if len(pending) == 0 {
			return
		}
		flushChunk(pending)
		if !discard {
			pending = pending[:0]
		}
	}

	for {
		if leftoverLen > 0 {
			copy(buf[:leftoverLen], leftover[:leftoverLen])
		}
		n, readErr := r.Read(buf[leftoverLen : leftoverLen+stdoutDrainReadBufferBytes])
		if discard {
			if readErr != nil {
				return
			}
			continue
		}
		total := leftoverLen + n
		leftoverLen = 0
		if total > 0 || readErr != nil {
			combined := buf[:total]
			if readErr != nil {
				// Final read: flush everything, including any genuinely invalid
				// tail bytes — better to send them and let the peer render
				// U+FFFD than to silently drop them.
				if len(pending) == 0 {
					flushChunk(combined)
				} else {
					pending = append(pending, combined...)
					flushPending()
				}
			} else if len(combined) > 0 {
				good, tail := splitAtUTF8Boundary(combined)
				leftoverLen = copy(leftover[:], tail)
				if len(pending) == 0 && len(good) >= stdoutDrainMinFlushBytes {
					flushChunk(good)
				} else {
					pending = append(pending, good...)
					if len(pending) >= stdoutDrainMinFlushBytes {
						flushPending()
					}
				}
			}
		}
		if readErr != nil {
			return
		}
	}
}

// splitAtUTF8Boundary returns the longest prefix of buf ending at a complete
// UTF-8 character boundary, plus the trailing 1-3 bytes (if any) of an
// unfinished multi-byte character the caller prepends to the next read.
//
// On genuinely invalid UTF-8 at the tail (no lead byte in the last 4 bytes, or
// an invalid 5+-byte lead), returns (buf, nil): we don't recover from real
// corruption; the peer renders U+FFFD at the boundary, same as without the fix.
func splitAtUTF8Boundary(buf []byte) (complete, incomplete []byte) {
	n := len(buf)
	maxLookback := 4
	if n < maxLookback {
		maxLookback = n
	}
	for i := n - 1; i >= n-maxLookback; i-- {
		b := buf[i]
		// Continuation byte (10xxxxxx) — keep scanning back for a lead.
		if b&0xC0 == 0x80 {
			continue
		}
		// Lead byte (or ASCII). Determine the character's expected width.
		var width int
		switch {
		case b&0x80 == 0:
			width = 1 // 0xxxxxxx — ASCII
		case b&0xE0 == 0xC0:
			width = 2 // 110xxxxx
		case b&0xF0 == 0xE0:
			width = 3 // 1110xxxx
		case b&0xF8 == 0xF0:
			width = 4 // 11110xxx
		default:
			return buf, nil // 11111xxx — invalid lead byte; don't recover
		}
		if avail := n - i; avail >= width {
			return buf, nil // last character is complete
		}
		return buf[:i], buf[i:n]
	}
	// Entire 4-byte tail is continuation bytes (corrupt) or buf is empty.
	return buf, nil
}

// resolveIPCWorkingDirectory resolves payload.WorkingDirectory in native OS
// path space: explicit absolute paths are cleaned verbatim (preserving explicit
// symlinks and POSIX literal backslashes), while relative paths anchor at the
// kernel's physical cwd (`syscall.Getwd()` on non-Windows) so relative inputs
// like "." match Node's `process.cwd()` instead of the shell's logical `$PWD`.
func resolveIPCWorkingDirectory(raw string) (string, error) {
	if filepath.IsAbs(raw) {
		return filepath.Clean(raw), nil
	}
	var base string
	if runtime.GOOS != "windows" {
		if wd, err := syscall.Getwd(); err == nil && wd != "" {
			base = wd
		}
	}
	if base == "" {
		var err error
		base, err = os.Getwd()
		if err != nil {
			return "", err
		}
	}
	if runtime.GOOS == "windows" {
		if vol := filepath.VolumeName(raw); vol != "" {
			if strings.EqualFold(vol, filepath.VolumeName(base)) {
				return filepath.Join(base, raw[len(vol):]), nil
			}
			return filepath.Abs(raw)
		}
		if len(raw) > 0 && os.IsPathSeparator(raw[0]) {
			if vol := filepath.VolumeName(base); vol != "" {
				return filepath.Clean(vol + raw), nil
			}
		}
	}
	return filepath.Join(base, raw), nil
}
