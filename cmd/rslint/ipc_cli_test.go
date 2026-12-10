//go:build !js

package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/discovery"
	"github.com/web-infra-dev/rslint/internal/ipc"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
)

// newCLIChannelPair wires two ipc.Channels back-to-back over two io.Pipes so
// a test can play the Node peer (b) opposite the CLI side (a). Channels are
// returned unstarted; the caller installs handlers then Start()s.
func newCLIChannelPair(t *testing.T) (a, b *ipc.Channel) {
	t.Helper()
	abR, abW := io.Pipe() // a → b
	baR, baW := io.Pipe() // b → a
	a = ipc.NewChannel(baR, abW)
	b = ipc.NewChannel(abR, baW)
	t.Cleanup(func() {
		_ = a.Close()
		_ = b.Close()
		_ = abW.Close()
		_ = baW.Close()
	})
	return a, b
}

// TestClassifyPaths checks the (files, dirs) split: an existing directory is
// classified as a dir, an existing file and a nonexistent path both as files
// (stat failure → treated as a file, matching parseLintFlags). All paths are
// abs-resolved and normalized.
func TestClassifyPaths(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a.ts")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "nope.ts")

	files, dirs := classifyPaths([]string{dir, file, missing})

	wantDir := tspath.NormalizePath(dir)
	if len(dirs) != 1 || dirs[0] != wantDir {
		t.Errorf("dirs = %v, want [%s]", dirs, wantDir)
	}
	wantFiles := []string{tspath.NormalizePath(file), tspath.NormalizePath(missing)}
	if len(files) != 2 || files[0] != wantFiles[0] || files[1] != wantFiles[1] {
		t.Errorf("files = %v, want %v", files, wantFiles)
	}
}

func TestRunCLIQuotedGlobs(t *testing.T) {
	root := txtarfs.MustParseFile(t, "testdata/cli_globs.txtar").Materialize(t, "")
	if err := os.Mkdir(filepath.Join(root, "src/git-ignored/.git"), 0o755); err != nil {
		t.Fatal(err)
	}
	entries := config.RslintConfig{
		{Ignores: []string{"src/generated/**"}},
		{Files: []string{"**/*.{js,ts}"}, Rules: config.Rules{"no-debugger": "error"}},
	}
	recursive := []string{"src/.hidden.ts", "src/[ab].ts", "src/a.ts", "src/nested/b.ts"}
	for _, test := range []struct {
		name string
		argv []string
		want []string
	}{
		{"recursive", []string{"src/**/*.ts"}, recursive},
		{"question mark", []string{"src/?.ts"}, []string{"src/a.ts"}},
		{"extglob", []string{"src/@(a|missing).ts"}, []string{"src/a.ts"}},
		{"escaped directory", []string{`src/\nested/*.ts`}, []string{"src/nested/b.ts"}},
		{"dot segment", []string{"src/*/./*.ts"}, []string{"src/nested/b.ts"}},
		{"parent after wildcard", []string{"src/*/../*.ts"}, []string{"src/.hidden.ts", "src/[ab].ts", "src/a.ts"}},
		{"parent after globstar", []string{"src/**/../*.ts"}, []string{"src/.hidden.ts", "src/[ab].ts", "src/a.ts"}},
		{"absolute", []string{tspath.ResolvePath(root, "src/**/*.ts")}, recursive},
		{"literal priority", []string{"src/[ab].ts"}, []string{"src/[ab].ts"}},
		{"brace and shallow", []string{"src/*.{js,ts}"}, []string{"src/.hidden.ts", "src/[ab].ts", "src/a.ts", "src/bundle.min.js"}},
		{"same root globs and literal", []string{"src/**/*.ts", "src/*.{js,ts}", "src/*.ts", "src/a.ts"}, []string{"src/.hidden.ts", "src/[ab].ts", "src/a.ts", "src/bundle.min.js", "src/nested/b.ts"}},
		{"unmatched glob and directory", []string{"src/*.ts", "src/missing*.ts", "other"}, []string{"other/c.js", "other/deep/d.js", "src/.hidden.ts", "src/[ab].ts", "src/a.ts"}},
		{"mixed overlap", []string{"src/**/*.ts", "src/a.ts", "other"}, append([]string{"other/c.js", "other/deep/d.js"}, recursive...)},
		{"directory does not borrow glob scope", []string{".", "src/git-ignored/*.js"}, []string{"other/c.js", "other/deep/d.js", "src/.hidden.ts", "src/[ab].ts", "src/a.ts", "src/bundle.min.js", "src/git-ignored/entry.js", "src/nested/b.ts"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.Contains(test.argv[0], `\`) {
				t.Skip("backslash glob escapes are POSIX-only")
			}
			code, stdout := runCLIArgsForTest(t, map[string]any{
				"workingDirectory": root,
				"format":           "jsonline",
				"configDiscovery":  map[string]any{},
			}, entries, 0, true, test.argv)
			diagnostics := parseLintTargetContractDiagnostics(t, stdout)
			got := lintTargetContractPaths(t, root, diagnostics, func(rule string) bool { return rule == "no-debugger" })
			want := make([]string, len(test.want))
			for i, path := range test.want {
				want[i] = tspath.ResolvePath(root, path)
			}
			if code != 1 || !slices.Equal(got, want) {
				t.Fatalf("exit=%d targets=%v, want %v; output=%s", code, got, want, stdout)
			}
		})
	}
}

func TestDiscoverCLIExplicitConfigProjectsMixedTargetsOnly(t *testing.T) {
	root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
	t.Chdir(root)
	selectedDir := filepath.Join(root, "selected")
	unrelatedDir := tspath.NormalizePath(filepath.Join(root, "unrelated"))
	toolsDir := filepath.Join(root, "tools")
	for _, path := range []string{selectedDir, filepath.Join(selectedDir, "deep"), unrelatedDir, toolsDir} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
	}
	for path, content := range map[string]string{
		filepath.Join(root, ".gitignore"):             "root.generated.js\n",
		filepath.Join(selectedDir, ".gitignore"):      "selected.generated.js\n",
		filepath.Join(selectedDir, "deep/.gitignore"): "deep.generated.js\n",
		filepath.Join(unrelatedDir, ".gitignore"):     "unrelated.generated.js\n",
		filepath.Join(toolsDir, ".gitignore"):         "exact.js\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	configPath := filepath.Join(root, "custom.config.cjs")
	if err := os.WriteFile(configPath, []byte("export default [];\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	exactFile := filepath.Join(toolsDir, "exact.js")
	if err := os.WriteFile(exactFile, []byte("export {};\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name          string
		typeCheckOnly bool
		noTargets     bool
		noWalk        bool
		options       *config.ParserOptions
	}{
		{name: "mixed lint targets"},
		{name: "project-only", typeCheckOnly: true, noTargets: true, noWalk: true, options: &config.ParserOptions{Project: config.ProjectPaths{"./tsconfig.json"}}},
		{name: "project service", typeCheckOnly: true, noTargets: true, options: &config.ParserOptions{ProjectService: config.BoolPtr(true)}},
	} {
		t.Run(test.name, func(t *testing.T) {

			cli, peer := newCLIChannelPair(t)
			peer.SetInboundHandler(func(_ context.Context, msg *ipc.Message) (any, error) {
				switch msg.Kind {
				case kindLoadConfigs:
					var request discovery.ConfigLoadBatchRequest
					if err := msg.Decode(&request); err != nil {
						return nil, err
					}
					if len(request.Candidates) != 1 || request.Candidates[0].ConfigPath != tspath.NormalizePath(configPath) {
						return nil, fmt.Errorf("unexpected config candidates: %+v", request.Candidates)
					}
					return discovery.ConfigLoadBatchResponse{
						TransactionID: request.TransactionID,
						Results: []discovery.ConfigLoadResult{{
							ID:      request.Candidates[0].ID,
							Status:  "loaded",
							Entries: config.RslintConfig{{LanguageOptions: &config.LanguageOptions{ParserOptions: test.options}}},
						}},
					}, nil
				case kindPrepareConfigs:
					var request discovery.ConfigActivationRequest
					if err := msg.Decode(&request); err != nil {
						return nil, err
					}
					return discovery.ConfigActivationResponse{TransactionID: request.TransactionID}, nil
				default:
					return nil, fmt.Errorf("unexpected request kind %q", msg.Kind)
				}
			})
			cli.Start()
			peer.Start()
			spy := &directoryAccessSpyFS{FS: osvfs.FS()}
			args := lintArgs{
				FS:             spy,
				AllowFiles:     []string{tspath.NormalizePath(exactFile)},
				AllowDirs:      []string{tspath.NormalizePath(selectedDir)},
				SingleThreaded: true,
				TypeCheckOnly:  test.typeCheckOnly,
			}
			if test.noTargets {
				args.AllowFiles, args.AllowDirs = nil, nil
			}
			if err := discoverCLIConfigCatalog(context.Background(), &args, configPath, cli); err != nil {
				t.Fatalf("discoverCLIConfigCatalog: %v", err)
			}
			if args.ConfigCatalog == nil || !args.ConfigCatalog.Explicit {
				t.Fatal("explicit config catalog was not installed")
			}
			if test.noWalk {
				if len(spy.accessedDirs) != 0 || len(spy.gitignoreReads) != 0 {
					t.Fatalf("project-only config load scanned directories %v and Git sources %v", spy.accessedDirs, spy.gitignoreReads)
				}
			} else if test.noTargets {
				if len(spy.gitignoreReads) == 0 {
					t.Fatal("per-file project policy did not collect target Git sources")
				}
			} else {
				for _, accessed := range spy.accessedDirs {
					if accessed == unrelatedDir || tspath.StartsWithDirectory(accessed, unrelatedDir, tspath.CaseSensitive) {
						t.Fatalf("explicit CLI projection entered unrelated directory %q", accessed)
					}
				}
			}
		})
	}
}

func TestShutdownPeerWaitsForAcknowledgement(t *testing.T) {
	cli, peer := newCLIChannelPair(t)
	requestSeen := make(chan struct{})
	releaseResponse := make(chan struct{})
	peer.SetInboundHandler(func(_ context.Context, msg *ipc.Message) (any, error) {
		if msg.Kind != kindShutdown {
			return nil, fmt.Errorf("request kind = %q, want %q", msg.Kind, kindShutdown)
		}
		var payload struct{}
		if err := msg.Decode(&payload); err != nil {
			return nil, fmt.Errorf("decode shutdown payload: %w", err)
		}
		close(requestSeen)
		<-releaseResponse
		return map[string]any{"ok": true}, nil
	})
	cli.Start()
	peer.Start()

	shutdownDone := make(chan bool, 1)
	go func() {
		shutdownDone <- shutdownPeer(context.Background(), cli)
	}()

	select {
	case <-requestSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("peer did not receive shutdown request")
	}
	select {
	case <-shutdownDone:
		t.Fatal("shutdownPeer returned before the peer acknowledged")
	default:
	}
	close(releaseResponse)
	select {
	case acknowledged := <-shutdownDone:
		if !acknowledged {
			t.Fatal("shutdownPeer did not report the acknowledgement")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdownPeer did not return after the acknowledgement")
	}
}

func TestAcknowledgedOutputWriterWaitsForPeer(t *testing.T) {
	cli, peer := newCLIChannelPair(t)
	requestSeen := make(chan string, 1)
	releaseResponse := make(chan struct{})
	peer.SetInboundHandler(func(_ context.Context, msg *ipc.Message) (any, error) {
		if msg.Kind != kindOutput {
			return nil, fmt.Errorf("request kind = %q, want %q", msg.Kind, kindOutput)
		}
		var payload struct {
			Stream string `json:"stream"`
			Text   string `json:"text"`
		}
		if err := msg.Decode(&payload); err != nil {
			return nil, err
		}
		if payload.Stream != "stdout" {
			return nil, fmt.Errorf("stream = %q, want stdout", payload.Stream)
		}
		requestSeen <- payload.Text
		<-releaseResponse
		return map[string]any{"ok": true}, nil
	})
	cli.Start()
	peer.Start()

	text := "\x1b[36;1m" + "start" + "\x1b[0;22m   Linting...\n"
	writeDone := make(chan error, 1)
	go func() {
		written, err := (acknowledgedOutputWriter{
			ctx:     context.Background(),
			channel: cli,
		}).Write([]byte(text))
		if err == nil && written != len(text) {
			err = fmt.Errorf("written = %d, want %d", written, len(text))
		}
		writeDone <- err
	}()

	select {
	case got := <-requestSeen:
		if got != text {
			t.Fatalf("output text = %q, want %q", got, text)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("peer did not receive acknowledged output request")
	}
	select {
	case err := <-writeDone:
		t.Fatalf("Write returned before peer acknowledgement: %v", err)
	default:
	}
	close(releaseResponse)
	select {
	case err := <-writeDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Write did not return after peer acknowledgement")
	}
}

func TestAcknowledgedOutputWriterReturnsOnCancellation(t *testing.T) {
	cli, peer := newCLIChannelPair(t)
	requestSeen := make(chan struct{})
	releaseResponse := make(chan struct{})
	peer.SetInboundHandler(func(_ context.Context, msg *ipc.Message) (any, error) {
		if msg.Kind != kindOutput {
			return nil, fmt.Errorf("request kind = %q, want %q", msg.Kind, kindOutput)
		}
		close(requestSeen)
		<-releaseResponse
		return map[string]any{"ok": true}, nil
	})
	cli.Start()
	peer.Start()

	ctx, cancel := context.WithCancel(context.Background())
	writeDone := make(chan error, 1)
	go func() {
		written, err := (acknowledgedOutputWriter{ctx: ctx, channel: cli}).Write([]byte("start\n"))
		if written != 0 {
			err = fmt.Errorf("written = %d, want 0 after cancellation", written)
		}
		writeDone <- err
	}()

	select {
	case <-requestSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("peer did not receive acknowledged output request")
	}
	cancel()
	select {
	case err := <-writeDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Write error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Write did not return after cancellation")
	}
	close(releaseResponse)
}

// TestDrainStdoutToIPC_DiscardsOnClosedPeer pins #4: once the channel is
// closed (peer gone) the drain stops forwarding but keeps reading r — so the
// lint pipeline never blocks on a full stdout pipe — and exits cleanly on EOF.
func TestDrainStdoutToIPC_DiscardsOnClosedPeer(t *testing.T) {
	a, _ := newCLIChannelPair(t)
	a.Start()
	_ = a.Close() // peer gone → every SendNotification fails

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	done := make(chan struct{})
	go drainStdoutToIPC(pr, a, done)

	// Past the batch threshold so flush fires and hits the closed channel.
	if _, err := pw.Write(bytes.Repeat([]byte("x"), stdoutDrainMinFlushBytes+1)); err != nil {
		t.Fatal(err)
	}
	_ = pw.Close() // EOF → final flush + return

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("drain hung after the channel closed")
	}
}

type fixedChunkReader struct {
	data  []byte
	sizes []int
	step  int
}

func (r *fixedChunkReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	want := r.sizes[r.step%len(r.sizes)]
	r.step++
	if want > len(p) {
		want = len(p)
	}
	if want > len(r.data) {
		want = len(r.data)
	}
	n := copy(p, r.data[:want])
	r.data = r.data[n:]
	return n, nil
}

func TestDrainStdoutToIPC_TypedPayloadAndChunkedUTF8(t *testing.T) {
	var wireBuf bytes.Buffer
	ch := ipc.NewChannel(bytes.NewReader(nil), &wireBuf)
	t.Cleanup(func() {
		_ = ch.Close()
	})

	segment := "line: αβγ — 日本語テキスト — 🧪😀𝌆 end\n"
	wantText := strings.Repeat(segment, (stdoutDrainMinFlushBytes*2)/len(segment)+16)
	// Odd prime chunk sizes split multi-byte UTF-8 characters across read
	// boundaries while staying below stdoutDrainMinFlushBytes so batching
	// coalesces multiple reads per IPC notification frame.
	reader := &fixedChunkReader{
		data:  []byte(wantText),
		sizes: []int{1, 2, 3, 5, 7, 251, 4093},
	}

	done := make(chan struct{})
	drainStdoutToIPC(reader, ch, done)
	<-done

	frameReader := bufio.NewReader(&wireBuf)
	var reconstructed strings.Builder
	frameCount := 0
	for {
		msg, err := ipc.ReadFrame(frameReader)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("ReadFrame: %v", err)
		}
		if msg.ID != 0 || msg.Kind != kindOutput {
			t.Fatalf("frame = (id=%d, kind=%q), want (0, %q)", msg.ID, msg.Kind, kindOutput)
		}
		if !bytes.HasPrefix(msg.Data, []byte(`{"stream":"stdout","text":`)) {
			t.Fatalf("frame[%d] raw JSON = %q, want canonical {\"stream\":\"stdout\",\"text\":...}", frameCount, msg.Data)
		}
		var payload stdoutNotificationPayload
		if err := msg.Decode(&payload); err != nil {
			t.Fatalf("decode output notification: %v", err)
		}
		if payload.Stream != "stdout" {
			t.Fatalf("payload.Stream = %q, want stdout", payload.Stream)
		}
		if strings.ContainsRune(payload.Text, utf8.RuneError) {
			t.Fatalf("frame[%d] corrupted UTF-8 boundary with replacement rune", frameCount)
		}
		reconstructed.WriteString(payload.Text)
		frameCount++
	}

	if frameCount < 2 || frameCount > 4 {
		t.Fatalf("frameCount = %d for %d bytes, want coalesced frames in [2, 4]", frameCount, len(wantText))
	}
	if got := reconstructed.String(); got != wantText {
		t.Fatalf("reconstructed len=%d != want len=%d", len(got), len(wantText))
	}
}

// TestSplitAtUTF8Boundary covers the chunk-boundary cases drainStdoutToIPC
// depends on: ASCII and complete multibyte pass through whole; a chunk ending
// mid-character holds back the incomplete lead+continuation bytes; invalid
// lead bytes are passed through untouched (no recovery).
func TestSplitAtUTF8Boundary(t *testing.T) {
	cases := []struct {
		name           string
		in             string
		wantComplete   string
		wantIncomplete []byte
	}{
		{"ascii", "abc", "abc", nil},
		{"complete multibyte", "a世", "a世", nil},
		{"split 3-byte tail", "abc\xe4\xb8", "abc", []byte{0xe4, 0xb8}}, // 世 = e4 b8 96, last byte missing
		{"lead without continuation", "x\xc3", "x", []byte{0xc3}},       // 2-byte lead, continuation missing
		{"empty", "", "", nil},
		{"invalid lead byte", "ab\xff", "ab\xff", nil}, // 11111xxx → (buf, nil)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			complete, incomplete := splitAtUTF8Boundary([]byte(tc.in))
			if string(complete) != tc.wantComplete {
				t.Errorf("complete = %q, want %q", complete, tc.wantComplete)
			}
			if !bytes.Equal(incomplete, tc.wantIncomplete) {
				t.Errorf("incomplete = %v, want %v", incomplete, tc.wantIncomplete)
			}
		})
	}
}

// TestRunCLI_StdoutIsTTYWireToANSI pins the issue-#1080 seam end-to-end in
// process: the runtime.stdoutIsTTY fact of a real init frame must cross the
// wire (json tag), the payload→lintArgs merge, and the pipeline's color
// decision, putting ANSI escapes into the forwarded `output` frames — and
// only then. Every env tier above the TTY fact is neutralized so the result
// is identical on dev machines and CI.
func TestRunCLI_StdoutIsTTYWireToANSI(t *testing.T) {
	cases := []struct {
		name     string
		tty      bool
		wantANSI bool
	}{
		{"stdoutIsTTY=true colors output frames", true, true},
		{"stdoutIsTTY=false stays colorless", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runStdoutTTYCase(t, tc.tty, tc.wantANSI)
		})
	}
}

func TestRunCLIRejectsPayloadFormatBeforeConfigDiscovery(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(
		filepath.Join(dir, "rslint.config.mjs"),
		[]byte("export default [];\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	code, output := runCLIInitForTest(t, map[string]any{
		"workingDirectory": dir,
		"format":           "stylish",
		"configDiscovery":  map[string]any{},
	}, nil, 0, false)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2; output=%q", code, output)
	}
	if output != "" {
		t.Fatalf("invalid format unexpectedly produced stdout: %q", output)
	}
}

func TestRunCLIMachineFormatDoesNotRequestAcknowledgedStart(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(dir, "index.ts")
	if err := os.WriteFile(filePath, []byte("debugger;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(dir, "rslint.config.mjs"),
		[]byte("export default [];\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	code, output := runCLIInitForTest(t, map[string]any{
		"workingDirectory": dir,
		"files":            []string{filePath},
		"format":           "jsonline",
		"configDiscovery":  map[string]any{},
	}, config.RslintConfig{{
		Files: []string{"**/*.ts"},
		Rules: config.Rules{"no-debugger": "error"},
	}}, 0, true)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1; output=%q", code, output)
	}
	if !strings.Contains(output, `"ruleName":"no-debugger"`) {
		t.Fatalf("machine diagnostic missing: %q", output)
	}
	if strings.Contains(output, "Linting...") || strings.Contains(output, "Lint failed") {
		t.Fatalf("machine output contains default lifecycle text: %q", output)
	}
}

func runStdoutTTYCase(t *testing.T, tty, wantANSI bool) {
	// Truly unset NO_COLOR/FORCE_COLOR (set-but-empty would trip tiers 3/4);
	// t.Setenv first arranges restoration and marks the test non-parallel,
	// which the os.Stdin/os.Stdout/cwd swaps below require anyway.
	for _, key := range []string{"NO_COLOR", "FORCE_COLOR"} {
		if v, ok := os.LookupEnv(key); ok {
			t.Setenv(key, v)
			os.Unsetenv(key)
		}
	}
	t.Setenv("GITHUB_ACTIONS", "") // non-empty check → falls through to the TTY fact
	t.Setenv("TERM", "xterm-256color")

	// EvalSymlinks: macOS t.TempDir lives under the /var → /private/var
	// symlink; the pipeline matches normalized real paths, so anchor the
	// fixture at the physical path.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeFixture := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFixture("tsconfig.json", `{"compilerOptions":{"strict":true},"include":["**/*.ts"]}`)
	writeFixture("index.ts", "// @ts-ignore\nconst a = 1;\n")
	writeFixture("rslint.config.mjs", "export default [];\n")

	code, text := runCLIInitForTest(t, map[string]any{
		"workingDirectory": dir,
		"runtime":          map[string]any{"stdoutIsTTY": tty},
		"configDiscovery":  map[string]any{},
	}, config.RslintConfig{{
		Files:   []string{"**/*.ts"},
		Rules:   config.Rules{"@typescript-eslint/ban-ts-comment": "error"},
		Plugins: []string{"@typescript-eslint"},
	}}, 1, true)
	if code != 1 {
		t.Errorf("exit code = %d, want 1 (one lint error)", code)
	}
	if !strings.Contains(text, "ban-ts-comment") {
		t.Fatalf("no diagnostic in forwarded output — lint did not run; output: %q", text)
	}
	if gotANSI := strings.Contains(text, "\x1b["); gotANSI != wantANSI {
		t.Errorf("ANSI in output = %v, want %v (stdoutIsTTY=%v); output: %q", gotANSI, wantANSI, tty, text)
	}
}

// TestRunCLI_WorkingDirectoryAliases pins the real CLI seam that made released
// versions silently lint zero files when launched from a symlinked cwd. Shells
// preserve the lexical cwd in PWD, while Node reports the physical cwd in the
// init payload. The second case also drives the payload itself through the
// alias, covering Windows directory-junction invocation.
func TestRunCLI_WorkingDirectoryAliases(t *testing.T) {
	baseDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve physical temp directory: %v", err)
	}
	realDir := filepath.Join(baseDir, "real")
	aliasDir := filepath.Join(baseDir, "alias")
	if err := os.Mkdir(realDir, 0o755); err != nil {
		t.Fatalf("mkdir real working directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "index.ts"), []byte("debugger;\n"), 0o644); err != nil {
		t.Fatalf("write lint target: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(realDir, "rslint.config.mjs"),
		[]byte("export default [];\n"),
		0o644,
	); err != nil {
		t.Fatalf("write lint config: %v", err)
	}
	createWorkingDirectoryAlias(t, realDir, aliasDir)

	for _, test := range []struct {
		name             string
		workingDirectory string
	}{
		{name: "physical payload with lexical PWD", workingDirectory: realDir},
		{name: "lexical payload", workingDirectory: aliasDir},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Reproduce a logical shell cwd. On Unix os.Getwd may return this
			// spelling after runCLI changes to the physical payload directory.
			t.Setenv("PWD", aliasDir)
			t.Setenv("NO_COLOR", "1")
			code, text := runCLIInitForTest(t, map[string]any{
				"workingDirectory": test.workingDirectory,
				"files":            []string{filepath.Join(test.workingDirectory, "index.ts")},
				"configDiscovery":  map[string]any{},
			}, config.RslintConfig{{
				Files: []string{"**/*.ts"},
				Rules: config.Rules{"no-debugger": "error"},
			}}, 1, true)
			if code != 1 {
				t.Fatalf("exit code = %d, want 1; output: %q", code, text)
			}
			if !strings.Contains(text, "no-debugger") || !strings.Contains(text, "(1 file, 1 rule,") {
				t.Fatalf("symlinked working directory did not lint index.ts exactly once; output: %q", text)
			}
		})
	}
}

func createWorkingDirectoryAlias(t *testing.T, target, alias string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		// Directory symlinks can require Developer Mode or elevated privileges
		// on Windows, so use an ordinary-user directory junction instead.
		// cspell:ignore mklink
		if output, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", alias, target).CombinedOutput(); err != nil {
			t.Fatalf("create working-directory junction: %v\n%s", err, output)
		}
	} else if err := os.Symlink(target, alias); err != nil {
		t.Fatalf("create working-directory symlink: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Remove(alias); err != nil && !os.IsNotExist(err) {
			t.Errorf("remove working-directory alias: %v", err)
		}
	})
}

func TestRunCLI_PluginCwdPreservesPhysicalAndNativeSpelling(t *testing.T) {
	baseDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve physical temp directory: %v", err)
	}
	pluginEntries := []config.EslintPluginEntry{{
		Prefix:    "stub",
		RuleNames: []string{"probe"},
	}}
	loadedConfig := config.RslintConfig{{
		Files:   []string{"**/*.js"},
		Plugins: []string{"stub"},
		Rules:   config.Rules{"stub/probe": "error"},
	}}

	t.Run("symlink alias with logical PWD forwards physical payload cwd", func(t *testing.T) {
		realDir := filepath.Join(baseDir, "real", "project")
		aliasDir := filepath.Join(baseDir, "alias")
		if err := os.MkdirAll(realDir, 0o755); err != nil {
			t.Fatalf("mkdir real project: %v", err)
		}
		if err := os.WriteFile(filepath.Join(realDir, "index.js"), []byte("const x = 1;\n"), 0o644); err != nil {
			t.Fatalf("write target: %v", err)
		}
		if err := os.WriteFile(filepath.Join(realDir, "rslint.config.mjs"), []byte("export default [];\n"), 0o644); err != nil {
			t.Fatalf("write config: %v", err)
		}
		createWorkingDirectoryAlias(t, realDir, aliasDir)

		t.Setenv("PWD", aliasDir)
		t.Setenv("NO_COLOR", "1")
		code, peerResult := runCLIWithPluginsForTest(t, map[string]any{
			"workingDirectory": realDir,
			"files":            []string{filepath.Join(realDir, "index.js")},
			"configDiscovery":  map[string]any{},
		}, loadedConfig, pluginEntries, nil)
		if code != 0 {
			t.Fatalf("exit code = %d, want 0; output: %q", code, peerResult.output)
		}
		if !slices.Equal(peerResult.pluginLintDirs, []string{realDir}) {
			t.Fatalf("pluginLint working directories = %q, want [%q]", peerResult.pluginLintDirs, realDir)
		}
	})

	t.Run("relative dot payload with logical PWD forwards physical cwd", func(t *testing.T) {
		realDir := filepath.Join(baseDir, "real-dot", "project")
		aliasDir := filepath.Join(baseDir, "alias-dot")
		if err := os.MkdirAll(realDir, 0o755); err != nil {
			t.Fatalf("mkdir real project: %v", err)
		}
		if err := os.WriteFile(filepath.Join(realDir, "index.js"), []byte("const x = 1;\n"), 0o644); err != nil {
			t.Fatalf("write target: %v", err)
		}
		if err := os.WriteFile(filepath.Join(realDir, "rslint.config.mjs"), []byte("export default [];\n"), 0o644); err != nil {
			t.Fatalf("write config: %v", err)
		}
		createWorkingDirectoryAlias(t, realDir, aliasDir)

		t.Chdir(realDir)
		t.Setenv("PWD", aliasDir)
		t.Setenv("NO_COLOR", "1")
		code, peerResult := runCLIWithPluginsForTest(t, map[string]any{
			"workingDirectory": ".",
			"files":            []string{filepath.Join(realDir, "index.js")},
			"configDiscovery":  map[string]any{},
		}, loadedConfig, pluginEntries, nil)
		if code != 0 {
			t.Fatalf("exit code = %d, want 0; output: %q", code, peerResult.output)
		}
		if !slices.Equal(peerResult.pluginLintDirs, []string{realDir}) {
			t.Fatalf("pluginLint working directories = %q, want [%q]", peerResult.pluginLintDirs, realDir)
		}
	})

	if runtime.GOOS != "windows" {
		t.Run("literal backslash directory name is preserved verbatim", func(t *testing.T) {
			slashParent := filepath.Join(baseDir, "backslash-case")
			slashDir := filepath.Join(slashParent, `with\slash`)
			if err := os.MkdirAll(slashDir, 0o755); err != nil {
				t.Fatalf("mkdir backslash dir: %v", err)
			}
			// Keep config and target in the parent directory so tsgo's
			// normalized path space locates them while cwd itself contains `\`.
			targetFile := filepath.Join(slashParent, "index.js")
			if err := os.WriteFile(targetFile, []byte("const x = 1;\n"), 0o644); err != nil {
				t.Fatalf("write target: %v", err)
			}
			if err := os.WriteFile(filepath.Join(slashParent, "rslint.config.mjs"), []byte("export default [];\n"), 0o644); err != nil {
				t.Fatalf("write config: %v", err)
			}

			t.Setenv("PWD", slashDir)
			t.Setenv("NO_COLOR", "1")
			code, peerResult := runCLIWithPluginsForTest(t, map[string]any{
				"workingDirectory": slashDir,
				"files":            []string{targetFile},
				"configDiscovery":  map[string]any{},
			}, loadedConfig, pluginEntries, nil)
			if code != 0 {
				t.Fatalf("exit code = %d, want 0; output: %q", code, peerResult.output)
			}
			if !slices.Equal(peerResult.pluginLintDirs, []string{slashDir}) {
				t.Fatalf("pluginLint working directories = %q, want [%q]", peerResult.pluginLintDirs, slashDir)
			}
		})
	}
}

const cliTestInitRequestID = 1

type cliTestPeerResult struct {
	output                     string
	initReplies                int
	acknowledgedOutputRequests int
	prewarmCounts              []int
	pluginLintDirs             []string
	shutdownRequests           int
	err                        error
}

// serveCLITestPeer models the ordering that matters in the real Node peer:
// output requests and notifications are handled synchronously as frames are
// decoded, and only then can a later shutdown request be acknowledged. Using
// ipc.Channel here would be incorrect because its Go-side notification and
// request handlers intentionally run in independent goroutines and may
// overtake one another.
func serveCLITestPeer(
	fromCLI io.Reader,
	toCLI io.Writer,
	loadedConfig config.RslintConfig,
	eslintPlugins []config.EslintPluginEntry,
) cliTestPeerResult {
	reader := bufio.NewReader(fromCLI)
	var output bytes.Buffer
	result := cliTestPeerResult{}
	shutdownSeen := false
	recordError := func(err error) {
		if result.err == nil {
			result.err = err
		}
	}

	for {
		msg, err := ipc.ReadFrame(reader)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				recordError(fmt.Errorf("read CLI frame: %w", err))
			}
			result.output = output.String()
			return result
		}

		switch {
		case (msg.Kind == ipc.KindResponse || msg.Kind == ipc.KindError) && msg.ID == cliTestInitRequestID:
			result.initReplies++
			if msg.Kind == ipc.KindError {
				var response ipc.ErrorResponseData
				if err := msg.Decode(&response); err != nil {
					recordError(fmt.Errorf("decode init error response: %w", err))
				} else {
					recordError(fmt.Errorf("init rejected: %s", response.Message))
				}
				continue
			}
			var response struct {
				OK bool `json:"ok"`
			}
			if err := msg.Decode(&response); err != nil {
				recordError(fmt.Errorf("decode init response: %w", err))
			} else if !response.OK {
				recordError(errors.New("init response did not acknowledge the request"))
			}

		case msg.ID == 0 && msg.Kind == kindOutput:
			if shutdownSeen {
				recordError(errors.New("received output after shutdown"))
			}
			var notification struct {
				Stream string `json:"stream"`
				Text   string `json:"text"`
			}
			if err := msg.Decode(&notification); err != nil {
				recordError(fmt.Errorf("decode output notification: %w", err))
				continue
			}
			if notification.Stream != "stdout" {
				recordError(fmt.Errorf("output stream = %q, want stdout", notification.Stream))
			}
			output.WriteString(notification.Text)

		case msg.ID > 0 && msg.Kind == kindOutput:
			result.acknowledgedOutputRequests++
			if shutdownSeen {
				recordError(errors.New("received acknowledged output after shutdown"))
			}
			var request struct {
				Stream string `json:"stream"`
				Text   string `json:"text"`
			}
			if err := msg.Decode(&request); err != nil {
				recordError(fmt.Errorf("decode acknowledged output request: %w", err))
				continue
			}
			if request.Stream != "stdout" {
				recordError(fmt.Errorf("output stream = %q, want stdout", request.Stream))
			}
			output.WriteString(request.Text)
			response, err := ipc.NewMessage(ipc.KindResponse, msg.ID, map[string]any{"ok": true})
			if err != nil {
				recordError(fmt.Errorf("build acknowledged output response: %w", err))
				continue
			}
			if err := ipc.WriteFrame(toCLI, response); err != nil {
				recordError(fmt.Errorf("write acknowledged output response: %w", err))
			}

		case msg.ID > 0 && msg.Kind == kindLoadConfigs:
			var request discovery.ConfigLoadBatchRequest
			if err := msg.Decode(&request); err != nil {
				recordError(fmt.Errorf("decode loadConfigs request: %w", err))
				continue
			}
			results := make([]discovery.ConfigLoadResult, len(request.Candidates))
			for index, candidate := range request.Candidates {
				results[index] = discovery.ConfigLoadResult{
					ID:      candidate.ID,
					Status:  "loaded",
					Entries: loadedConfig,
				}
			}
			response, err := ipc.NewMessage(ipc.KindResponse, msg.ID, discovery.ConfigLoadBatchResponse{
				TransactionID: request.TransactionID,
				Results:       results,
			})
			if err != nil {
				recordError(fmt.Errorf("build loadConfigs response: %w", err))
				continue
			}
			if err := ipc.WriteFrame(toCLI, response); err != nil {
				recordError(fmt.Errorf("write loadConfigs response: %w", err))
			}

		case msg.ID > 0 && (msg.Kind == kindActivateConfigs || msg.Kind == kindPrepareConfigs):
			var request discovery.ConfigActivationRequest
			if err := msg.Decode(&request); err != nil {
				recordError(fmt.Errorf("decode activateConfigs request: %w", err))
				continue
			}
			response, err := ipc.NewMessage(ipc.KindResponse, msg.ID, discovery.ConfigActivationResponse{
				TransactionID:       request.TransactionID,
				EslintPluginEntries: eslintPlugins,
			})
			if err != nil {
				recordError(fmt.Errorf("build activateConfigs response: %w", err))
				continue
			}
			if err := ipc.WriteFrame(toCLI, response); err != nil {
				recordError(fmt.Errorf("write activateConfigs response: %w", err))
			}

		case msg.ID > 0 && msg.Kind == kindPluginLint:
			var request linter.EslintPluginLintRequest
			if err := msg.Decode(&request); err != nil {
				recordError(fmt.Errorf("decode pluginLint request: %w", err))
				continue
			}
			result.pluginLintDirs = append(result.pluginLintDirs, request.Cwd)
			fileResults := make([]linter.EslintPluginFileResult, len(request.Files))
			for i, file := range request.Files {
				fileResults[i] = linter.EslintPluginFileResult{FilePath: file.Path}
			}
			response, err := ipc.NewMessage(ipc.KindResponse, msg.ID, linter.EslintPluginLintResult{
				Results: fileResults,
			})
			if err != nil {
				recordError(fmt.Errorf("build pluginLint response: %w", err))
				continue
			}
			if err := ipc.WriteFrame(toCLI, response); err != nil {
				recordError(fmt.Errorf("write pluginLint response: %w", err))
			}

		case msg.ID == 0 && msg.Kind == kindPrewarmPlugins:
			var notification prewarmPluginsPayload
			if err := msg.Decode(&notification); err != nil {
				recordError(fmt.Errorf("decode prewarmPlugins notification: %w", err))
				continue
			}
			result.prewarmCounts = append(result.prewarmCounts, notification.ExpectedFiles)

		case msg.ID > 0 && msg.Kind == kindShutdown:
			result.shutdownRequests++
			if shutdownSeen {
				recordError(errors.New("received duplicate shutdown request"))
			}
			shutdownSeen = true
			var payload struct{}
			if err := msg.Decode(&payload); err != nil {
				recordError(fmt.Errorf("decode shutdown payload: %w", err))
			}
			response, err := ipc.NewMessage(ipc.KindResponse, msg.ID, map[string]any{"ok": true})
			if err != nil {
				recordError(fmt.Errorf("build shutdown response: %w", err))
				continue
			}
			if err := ipc.WriteFrame(toCLI, response); err != nil {
				recordError(fmt.Errorf("write shutdown response: %w", err))
			}

		default:
			recordError(fmt.Errorf("unexpected CLI frame kind=%q id=%d", msg.Kind, msg.ID))
			if msg.ID > 0 && msg.Kind != ipc.KindResponse && msg.Kind != ipc.KindError {
				response, responseErr := ipc.NewMessage(ipc.KindError, msg.ID, ipc.ErrorResponseData{
					Message: fmt.Sprintf("unexpected test-peer request kind %q", msg.Kind),
				})
				if responseErr != nil {
					recordError(fmt.Errorf("build unexpected-frame response: %w", responseErr))
					continue
				}
				if responseErr := ipc.WriteFrame(toCLI, response); responseErr != nil {
					recordError(fmt.Errorf("write unexpected-frame response: %w", responseErr))
				}
			}
		}
	}
}

func runCLIInitForTest(
	t *testing.T,
	payload any,
	loadedConfig config.RslintConfig,
	wantAcknowledgedOutputRequests int,
	wantShutdown bool,
) (int, string) {
	return runCLIArgsForTest(t, payload, loadedConfig, wantAcknowledgedOutputRequests, wantShutdown, nil)
}

func runCLIWithPluginsForTest(
	t *testing.T,
	payload any,
	loadedConfig config.RslintConfig,
	eslintPlugins []config.EslintPluginEntry,
	argv []string,
) (int, cliTestPeerResult) {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(wd)
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	origStdin, origStdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = stdinR, stdoutW
	t.Cleanup(func() {
		os.Stdin, os.Stdout = origStdin, origStdout
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
	})

	peerDone := make(chan cliTestPeerResult, 1)
	go func() {
		peerDone <- serveCLITestPeer(stdoutR, stdinW, loadedConfig, eslintPlugins)
	}()

	codeCh := make(chan int, 1)
	go func() { codeCh <- runCLI(argv, true) }()

	initRequest, err := ipc.NewMessage(kindInit, cliTestInitRequestID, payload)
	if err != nil {
		t.Fatalf("build init request: %v", err)
	}
	if err := ipc.WriteFrame(stdinW, initRequest); err != nil {
		t.Fatalf("write init request: %v", err)
	}

	var code int
	select {
	case code = <-codeCh:
	case <-time.After(60 * time.Second):
		t.Fatal("runCLI did not return within 60s")
	}

	os.Stdin, os.Stdout = origStdin, origStdout
	if err := stdoutW.Close(); err != nil {
		t.Fatalf("close CLI stdout: %v", err)
	}
	var peerResult cliTestPeerResult
	select {
	case peerResult = <-peerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("test peer did not finish after CLI stdout closed")
	}
	if err := stdinW.Close(); err != nil {
		t.Fatalf("close test peer output: %v", err)
	}
	if peerResult.err != nil {
		t.Fatalf("test peer protocol error: %v", peerResult.err)
	}
	return code, peerResult
}

func runCLIArgsForTest(
	t *testing.T,
	payload any,
	loadedConfig config.RslintConfig,
	wantAcknowledgedOutputRequests int,
	wantShutdown bool,
	argv []string,
) (int, string) {
	t.Helper()

	// runCLI binds its IPC channel to the os.Stdin/os.Stdout globals and
	// changes directory to the payload workingDirectory; swap in pipe ends
	// and restore everything afterwards. t.Chdir into the current directory
	// is a no-op move that registers automatic cwd restoration.
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(wd)
	stdinR, stdinW, err := os.Pipe() // test peer writes → CLI reads
	if err != nil {
		t.Fatal(err)
	}
	stdoutR, stdoutW, err := os.Pipe() // CLI writes → test peer reads
	if err != nil {
		t.Fatal(err)
	}
	origStdin, origStdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = stdinR, stdoutW
	t.Cleanup(func() {
		os.Stdin, os.Stdout = origStdin, origStdout
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
	})

	peerDone := make(chan cliTestPeerResult, 1)
	go func() {
		peerDone <- serveCLITestPeer(stdoutR, stdinW, loadedConfig, nil)
	}()

	codeCh := make(chan int, 1)
	go func() { codeCh <- runCLI(argv, true) }()

	initRequest, err := ipc.NewMessage(kindInit, cliTestInitRequestID, payload)
	if err != nil {
		t.Fatalf("build init request: %v", err)
	}
	if err := ipc.WriteFrame(stdinW, initRequest); err != nil {
		t.Fatalf("write init request: %v", err)
	}

	var code int
	select {
	case code = <-codeCh:
	case <-time.After(60 * time.Second):
		t.Fatal("runCLI did not return within 60s")
	}

	// runCLI has stopped writing frames. Closing its test stdout publishes EOF
	// to the ordered peer so we can join it before inspecting captured output.
	// The join, rather than a sleep or retry, is the happens-before edge that
	// makes the capture complete.
	os.Stdin, os.Stdout = origStdin, origStdout
	if err := stdoutW.Close(); err != nil {
		t.Fatalf("close CLI stdout: %v", err)
	}

	var peerResult cliTestPeerResult
	select {
	case peerResult = <-peerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("test peer did not finish after CLI stdout closed")
	}
	if err := stdinW.Close(); err != nil {
		t.Fatalf("close test peer output: %v", err)
	}
	if peerResult.err != nil {
		t.Fatalf("test peer protocol error: %v", peerResult.err)
	}
	if peerResult.initReplies != 1 {
		t.Fatalf("init replies = %d, want 1", peerResult.initReplies)
	}
	if peerResult.acknowledgedOutputRequests != wantAcknowledgedOutputRequests {
		t.Fatalf(
			"acknowledged output requests = %d, want %d",
			peerResult.acknowledgedOutputRequests,
			wantAcknowledgedOutputRequests,
		)
	}
	wantShutdownRequests := 0
	if wantShutdown {
		wantShutdownRequests = 1
	}
	if peerResult.shutdownRequests != wantShutdownRequests {
		t.Fatalf("shutdown requests = %d, want %d", peerResult.shutdownRequests, wantShutdownRequests)
	}
	return code, peerResult.output
}

func TestWriteConfigDiscoveryFailures(t *testing.T) {
	var output strings.Builder
	writeConfigDiscoveryFailures(&output, []discovery.ConfigFailure{
		{Path: "/repo/broken-a/rslint.config.mjs", Message: "unexpected token"},
		{Path: "/repo/broken-b/rslint.config.ts", Message: "module not found"},
	})

	want := "Warning: skipping config /repo/broken-a/rslint.config.mjs: unexpected token\n" +
		"Warning: skipping config /repo/broken-b/rslint.config.ts: module not found\n"
	if got := output.String(); got != want {
		t.Fatalf("config discovery warnings = %q, want %q", got, want)
	}
}

func TestCLIPrewarmPluginsOverlapsProgramConstructionAndGatesThreshold(t *testing.T) {
	dir := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
	pluginDir := filepath.Join(dir, "plugin")
	nativeDir := filepath.Join(dir, "native")
	for _, sub := range []string{pluginDir, nativeDir} {
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pluginFiles := make([]string, 64)
	for i := range pluginFiles {
		p := filepath.Join(pluginDir, fmt.Sprintf("f%02d.ts", i))
		if err := os.WriteFile(p, []byte("export const x = 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		pluginFiles[i] = tspath.NormalizePath(p)
	}
	nativeOnlyFile := tspath.NormalizePath(filepath.Join(nativeDir, "only.ts"))
	if err := os.WriteFile(nativeOnlyFile, []byte("export const y = 2;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	entries := config.RslintConfig{
		{
			Files: []string{"**/*.ts"},
			Rules: config.Rules{"no-debugger": "error"},
		},
		{
			Files:   []string{"plugin/**/*.ts"},
			Plugins: []string{"external"},
			Rules:   config.Rules{"external/check": "error"},
		},
	}

	for _, tc := range []struct {
		name           string
		files          []string
		singleThreaded bool
		wantPrewarms   []int
	}{
		{
			name:         "below threshold (63 plugin files)",
			files:        pluginFiles[:63],
			wantPrewarms: nil,
		},
		{
			name:         "64 total files but only 63 plugin targets",
			files:        append(slices.Clone(pluginFiles[:63]), nativeOnlyFile),
			wantPrewarms: nil,
		},
		{
			name:           "single-threaded suppresses prewarm at 64 plugin files",
			files:          pluginFiles,
			singleThreaded: true,
			wantPrewarms:   nil,
		},
		{
			name:         "64 plugin files prewarms once before Program reads",
			files:        pluginFiles,
			wantPrewarms: []int{64},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var outBuf bytes.Buffer
			cli := ipc.NewChannel(bytes.NewReader(nil), &outBuf)
			t.Cleanup(func() {
				_ = cli.Close()
			})

			catalog := explicitConfigCatalogForTest(dir, entries)
			catalog.EslintPlugins = []config.EslintPluginEntry{{Prefix: "external", RuleNames: []string{"check"}}}
			fsys := &commandReadCountingFS{FS: bundled.WrapFS(osvfs.FS()), reads: make(map[string]int)}
			var prewarms []int
			code, _, stderr := runLintCommandWithDispatcherForTest(t, dir, lintArgs{
				ConfigCatalog:  catalog,
				FS:             fsys,
				AllowFiles:     tc.files,
				Format:         "jsonline",
				NoColor:        true,
				SingleThreaded: tc.singleThreaded,
				PrewarmPlugins: func(expectedFiles int) {
					prewarms = append(prewarms, expectedFiles)
					if fsys.readCount(tc.files[0]) != 0 {
						t.Errorf("PrewarmPlugins called after Program already read %s", tc.files[0])
					}
					if err := sendPrewarmPlugins(cli, expectedFiles); err != nil {
						t.Errorf("sendPrewarmPlugins: %v", err)
					}
				},
			}, linter.EslintPluginDispatchFunc(func(_ context.Context, req linter.EslintPluginLintRequest) (*linter.EslintPluginLintResult, error) {
				results := make([]linter.EslintPluginFileResult, len(req.Files))
				for i, f := range req.Files {
					results[i] = linter.EslintPluginFileResult{FilePath: f.Path}
				}
				return &linter.EslintPluginLintResult{Results: results}, nil
			}))
			if code != 0 {
				t.Fatalf("exit code = %d, want 0; stderr=%s", code, stderr)
			}
			if !slices.Equal(prewarms, tc.wantPrewarms) {
				t.Fatalf("prewarm calls = %v, want %v", prewarms, tc.wantPrewarms)
			}

			reader := bufio.NewReader(&outBuf)
			var wireFrames []map[string]any
			for {
				msg, err := ipc.ReadFrame(reader)
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("ReadFrame: %v", err)
				}
				if msg.ID != 0 || msg.Kind != kindPrewarmPlugins {
					t.Fatalf("frame = (id=%d, kind=%q), want (0, %q)", msg.ID, msg.Kind, kindPrewarmPlugins)
				}
				var raw map[string]any
				if err := msg.Decode(&raw); err != nil {
					t.Fatalf("decode raw prewarmPlugins payload: %v", err)
				}
				wireFrames = append(wireFrames, raw)
			}
			if len(wireFrames) != len(tc.wantPrewarms) {
				t.Fatalf("received %d prewarmPlugins wire frames (%#v), want %d", len(wireFrames), wireFrames, len(tc.wantPrewarms))
			}
			for i, raw := range wireFrames {
				if got, ok := raw["expectedFiles"].(float64); !ok || int(got) != tc.wantPrewarms[i] || len(raw) != 1 {
					t.Fatalf("wire frame[%d] = %#v, want {\"expectedFiles\": %d}", i, raw, tc.wantPrewarms[i])
				}
			}
		})
	}
}

type maxChunkReader struct {
	r        io.Reader
	maxBytes int
}

func (m *maxChunkReader) Read(p []byte) (int, error) {
	if len(p) > m.maxBytes {
		p = p[:m.maxBytes]
	}
	return m.r.Read(p)
}

func BenchmarkDrainStdoutToIPC(b *testing.B) {
	line := []byte(`{"ruleName":"@typescript-eslint/no-unused-vars","message":"'unusedValue' is assigned a value but never used.","filePath":"packages/app/src/components/View.tsx","range":{"start":{"line":12,"column":7},"end":{"line":12,"column":18}},"severity":"warn"}` + "\n")
	payload := bytes.Repeat(line, 4096) // ~1 MiB of realistic jsonline stdout
	channel := ipc.NewChannel(bytes.NewReader(nil), io.Discard)
	b.Cleanup(func() {
		_ = channel.Close()
	})

	b.Run("32KiB_reads", func(b *testing.B) {
		var reader bytes.Reader
		b.SetBytes(int64(len(payload)))
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			reader.Reset(payload)
			done := make(chan struct{})
			drainStdoutToIPC(&reader, channel, done)
			<-done
		}
	})

	b.Run("4KiB_short_reads", func(b *testing.B) {
		var reader bytes.Reader
		shortReader := maxChunkReader{r: &reader, maxBytes: 4096}
		b.SetBytes(int64(len(payload)))
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			reader.Reset(payload)
			done := make(chan struct{})
			drainStdoutToIPC(&shortReader, channel, done)
			<-done
		}
	})
}
