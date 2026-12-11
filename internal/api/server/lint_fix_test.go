package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/api"
	"github.com/web-infra-dev/rslint/internal/ipc"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/testutil/estree"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func TestAPIGenerationProviderTransfersInitialOwnership(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	initial := linter.Generation{Native: linter.NativeGeneration{Cwd: root}}
	provider := &apiGenerationProvider{initial: func(context.Context) (linter.Generation, error) { return initial, nil }}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := provider.AcquireGeneration(ctx, linter.SourceSnapshot{}); !errors.Is(err, context.Canceled) || provider.initial == nil {
		t.Fatalf("canceled acquisition changed initial ownership: %v", err)
	}
	generation, release, err := provider.AcquireGeneration(context.Background(), linter.SourceSnapshot{})
	if err != nil || release != nil || provider.initial != nil {
		t.Fatalf("initial acquisition = release:%v error:%v", release != nil, err)
	}
	if provider.initial != nil || generation.Native.Cwd != root || initial.Native.Cwd != root {
		t.Fatal("ownership transfer changed published data")
	}
	var rebuilds int
	wantErr := errors.New("rebuild failure")
	provider.rebuild = func(_ context.Context, snapshot linter.SourceSnapshot) (linter.Generation, error) {
		if !snapshot.Empty() {
			t.Fatal("unexpected rebuild snapshot")
		}
		rebuilds++
		return initial, wantErr
	}
	if _, _, err := provider.AcquireGeneration(context.Background(), linter.SourceSnapshot{}); !errors.Is(err, wantErr) {
		t.Fatalf("rebuild error = %v", err)
	}
	wantErr = nil
	if _, _, err := provider.AcquireGeneration(context.Background(), linter.SourceSnapshot{}); err != nil || rebuilds != 2 || provider.initial != nil {
		t.Fatalf("released initial generation was reused: rebuilds=%d error=%v", rebuilds, err)
	}
}

func TestHandleLint_FixReturnsFinalGeneration(t *testing.T) {
	fixturesDir, err := filepath.Abs(filepath.Join("..", "..", "..", "packages", "rslint", "fixtures"))
	if err != nil {
		t.Fatalf("resolve fixtures dir: %v", err)
	}
	config := json.RawMessage(`[{
		"files": ["**/*.ts"],
		"languageOptions": { "parserOptions": { "project": ["./tsconfig.json"] } },
		"rules": { "@typescript-eslint/array-type": "error" },
		"plugins": ["@typescript-eslint"]
	}]`)
	target := filepath.Join(fixturesDir, "gap-fix.ts")

	response, err := (&Handler{}).HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  fixturesDir,
		WorkingDirectory: fixturesDir,
		Files:            []string{target},
		FileContents:     map[string]string{target: "let a: Array<string> = [];\n"},
		Fix:              true,
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	if response.ErrorCount != 0 || response.FixableErrorCount != 0 || response.FixableWarningCount != 0 {
		t.Fatalf(
			"final counts = errors:%d fixable:%d/%d, want zero",
			response.ErrorCount,
			response.FixableErrorCount,
			response.FixableWarningCount,
		)
	}
	if len(response.Diagnostics) != 0 {
		t.Fatalf("final diagnostics = %+v, want none", response.Diagnostics)
	}
	if got := response.Output["gap-fix.ts"]; got != "let a: string[] = [];\n" {
		t.Fatalf("fixed output = %q", got)
	}
}

func TestHandleLint_FixOutputPreservesOverlayBOM(t *testing.T) {
	fixturesDir, err := filepath.Abs(filepath.Join("..", "..", "..", "packages", "rslint", "fixtures"))
	if err != nil {
		t.Fatalf("resolve fixtures dir: %v", err)
	}
	config := json.RawMessage(`[{
		"files": ["**/*.ts"],
		"languageOptions": { "parserOptions": { "project": ["./tsconfig.json"] } },
		"rules": { "@typescript-eslint/array-type": "error" },
		"plugins": ["@typescript-eslint"]
	}]`)
	target := filepath.Join(fixturesDir, "gap-fix-bom.ts")
	response, err := (&Handler{}).HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  fixturesDir,
		WorkingDirectory: fixturesDir,
		Files:            []string{target},
		FileContents:     map[string]string{target: utils.BOM + "let a: Array<string> = [];\n"},
		Fix:              true,
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	want := utils.BOM + "let a: string[] = [];\n"
	if got := response.Output["gap-fix-bom.ts"]; got != want {
		t.Fatalf("fixed BOM output = %q, want %q", got, want)
	}
}

func TestHandleLint_FixDiskBOMAcrossRoundsAndRequests(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "marked.ts")
	if err := os.WriteFile(target, []byte(utils.BOM+"let a: Array<string> = [];\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tsconfig.json"), []byte(`{"files":["marked.ts"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	config := json.RawMessage(`[{
		"files": ["**/*.ts"],
		"languageOptions": { "parserOptions": { "project": ["./tsconfig.json"] } },
		"plugins": ["@typescript-eslint"],
		"rules": {
			"unicode-bom": ["error", "never"],
			"@typescript-eslint/array-type": "error"
		}
	}]`)

	handler := &Handler{}
	first, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{target},
		Fix:              true,
	})
	if err != nil {
		t.Fatalf("first HandleLint error: %v", err)
	}
	if first.ErrorCount != 0 || len(first.Diagnostics) != 0 {
		t.Fatalf("first HandleLint left diagnostics: %+v", first.Diagnostics)
	}
	const wantFixed = "let a: string[] = [];\n"
	if got := first.Output["marked.ts"]; got != wantFixed {
		t.Fatalf("first fixed output = %q, want %q", got, wantFixed)
	}

	// Write the fixed unmarked source to disk and run a second request on the
	// same long-lived Handler to verify BOM tracking is strictly request-scoped.
	if err := os.WriteFile(target, []byte(wantFixed), 0o644); err != nil {
		t.Fatal(err)
	}
	second, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{target},
	})
	if err != nil {
		t.Fatalf("second HandleLint error: %v", err)
	}
	if second.ErrorCount != 0 || len(second.Diagnostics) != 0 {
		t.Fatalf("second HandleLint reported stale BOM/diagnostics: %+v", second.Diagnostics)
	}
}

func TestHandleLint_FixRunsNativeCascadesWithoutWritingDisk(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "input.ts")
	const source = "const value: Number = 1;\n"
	if err := os.WriteFile(target, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tsconfig.json"), []byte(`{"files":["input.ts"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	config := json.RawMessage(`[{
		"files": ["**/*.ts"],
		"languageOptions": { "parserOptions": { "project": ["./tsconfig.json"] } },
		"plugins": ["@typescript-eslint"],
		"rules": {
			"@typescript-eslint/no-wrapper-object-types": "error",
			"@typescript-eslint/no-inferrable-types": "error"
		}
	}]`)

	response, err := (&Handler{}).HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{target},
		Fix:              true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := response.Output["input.ts"]; got != "const value = 1;\n" {
		t.Fatalf("cascade output = %q, want the second-round fix", got)
	}
	if len(response.Diagnostics) != 0 || response.ErrorCount != 0 || response.FixableErrorCount != 0 {
		t.Fatalf(
			"final diagnostics/counts are stale: %+v, errors=%d fixable=%d",
			response.Diagnostics,
			response.ErrorCount,
			response.FixableErrorCount,
		)
	}
	diskContent, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(diskContent) != source {
		t.Fatalf("API wrote fixes to disk: got %q, want %q", diskContent, source)
	}
}

func TestHandleLint_FixKeepsFilesIsolatedAcrossRounds(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "first.js")
	second := filepath.Join(dir, "second.js")
	clean := filepath.Join(dir, "clean.js")
	response, err := (&Handler{}).HandleLint(api.LintRequest{
		Config:           json.RawMessage(`[{"rules":{"no-var":"error"}}]`),
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{first, second, clean},
		FileContents: map[string]string{
			first:  "var first = 1;\n",
			second: "var second = 2;\n",
			clean:  "const clean = 3;\n",
		},
		Fix: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Output) != 2 {
		t.Fatalf("output files = %+v, want only the two changed files", response.Output)
	}
	if got := response.Output["first.js"]; strings.Contains(got, "var") || !strings.Contains(got, "first") {
		t.Fatalf("first output was lost or contaminated: %q", got)
	}
	if got := response.Output["second.js"]; strings.Contains(got, "var") || !strings.Contains(got, "second") {
		t.Fatalf("second output was lost or contaminated: %q", got)
	}
	if _, exists := response.Output["clean.js"]; exists {
		t.Fatalf("unchanged file unexpectedly has output: %+v", response.Output)
	}
	if len(response.Diagnostics) != 0 {
		t.Fatalf("final diagnostics = %+v, want none", response.Diagnostics)
	}
}

func TestHandleLint_FixVerifiesAfterTenRounds(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "input.js")
	config := json.RawMessage(`[{"plugins":["community"],"rules":{"community/increment":"error"}}]`)

	var calls atomic.Int32
	requester := apiAttachmentRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any, attachments ...ipc.Attachment) (*ipc.Message, error) {
		if kind != api.KindPluginLint {
			return nil, fmt.Errorf("unexpected reverse request kind %q", kind)
		}
		request := payload.(linter.EslintPluginLintRequest)
		call := int(calls.Add(1))
		if len(request.Files) != 1 || request.Files[0].FrameAttachment == nil {
			t.Fatalf("missing plugin source on call %d", call)
		}
		text := attachmentFrameText(t, attachments)
		value, err := strconv.Atoi(strings.TrimSpace(text))
		if err != nil {
			t.Fatalf("parse generation %q: %v", text, err)
		}
		if value != call-1 {
			t.Fatalf("plugin call %d saw generation %d", call, value)
		}
		return ipc.NewMessage(ipc.KindResponse, 1, linter.EslintPluginLintResult{
			Results: []linter.EslintPluginFileResult{{
				FilePath: request.Files[0].Path,
				Diagnostics: []linter.EslintPluginDiagnostic{{
					RuleName: "community/increment",
					Message:  "increment",
					StartPos: 0,
					EndPos:   len(strings.TrimSpace(text)),
					Fixes: []linter.EslintPluginFix{{
						Range: [2]int{0, len(strings.TrimSpace(text))},
						Text:  strconv.Itoa(value + 1),
					}},
				}},
			}},
		})
	})

	response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Config:           config,
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{target},
		FileContents:     map[string]string{target: "0\n"},
		EslintPlugins: []api.EslintPluginEntry{{
			Prefix:    "community",
			RuleNames: []string{"increment"},
		}},
		Fix: true,
	}, requester)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 11 {
		t.Fatalf("plugin calls = %d, want ten writable rounds plus final verification", calls.Load())
	}
	if got := response.Output["input.js"]; got != "10\n" {
		t.Fatalf("output = %q, want tenth write", got)
	}
	if len(response.Diagnostics) != 1 || response.ErrorCount != 1 || response.FixableErrorCount != 1 {
		t.Fatalf(
			"final verification was not projected: diagnostics=%+v errors=%d fixable=%d",
			response.Diagnostics,
			response.ErrorCount,
			response.FixableErrorCount,
		)
	}
	fixes := response.Diagnostics[0].Fixes
	if len(fixes) != 1 || fixes[0].StartPos != 0 || fixes[0].EndPos != 2 || fixes[0].Text != "11" {
		t.Fatalf("final diagnostic fix = %+v, want range [0,2] replacement 11", fixes)
	}
}

func TestHandleLint_FixReportsOutputAfterNetRestoration(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "input.js")
	var calls atomic.Int32
	requester := apiAttachmentRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any, attachments ...ipc.Attachment) (*ipc.Message, error) {
		if kind != api.KindPluginLint {
			return nil, fmt.Errorf("unexpected reverse request kind %q", kind)
		}
		request := payload.(linter.EslintPluginLintRequest)
		call := calls.Add(1)
		if len(request.Files) != 1 || request.Files[0].FrameAttachment == nil {
			t.Fatalf("plugin call %d has no source", call)
		}
		text := attachmentFrameText(t, attachments)
		replacement := "b"
		if text == "b" {
			replacement = "a"
		}
		return ipc.NewMessage(ipc.KindResponse, 1, linter.EslintPluginLintResult{
			Results: []linter.EslintPluginFileResult{{
				FilePath: request.Files[0].Path,
				Diagnostics: []linter.EslintPluginDiagnostic{{
					RuleName: "community/toggle",
					Message:  "toggle",
					StartPos: 0,
					EndPos:   1,
					Fixes:    []linter.EslintPluginFix{{Range: [2]int{0, 1}, Text: replacement}},
				}},
			}},
		})
	})

	response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Config:           json.RawMessage(`[{"plugins":["community"],"rules":{"community/toggle":"error"}}]`),
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{target},
		FileContents:     map[string]string{target: "a"},
		EslintPlugins: []api.EslintPluginEntry{{
			Prefix:    "community",
			RuleNames: []string{"toggle"},
		}},
		Fix: true,
	}, requester)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("plugin calls = %d, want two rounds ending at the initial source", calls.Load())
	}
	output, present := response.Output["input.js"]
	if !present || output != "a" {
		t.Fatalf("restored output = %q (present=%t), want original text reported", output, present)
	}
	if len(response.Diagnostics) != 1 || response.FixableErrorCount != 1 {
		t.Fatalf("restored final diagnostics = %+v", response.Diagnostics)
	}
}

func TestHandleLint_FixReportsEmptyOutput(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "input.js")
	var calls atomic.Int32
	requester := apiAttachmentRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any, attachments ...ipc.Attachment) (*ipc.Message, error) {
		if kind != api.KindPluginLint {
			return nil, fmt.Errorf("unexpected reverse request kind %q", kind)
		}
		request := payload.(linter.EslintPluginLintRequest)
		call := calls.Add(1)
		if len(request.Files) != 1 || request.Files[0].FrameAttachment == nil {
			t.Fatalf("plugin call %d has no source", call)
		}
		text := attachmentFrameText(t, attachments)
		result := linter.EslintPluginFileResult{FilePath: request.Files[0].Path}
		if text != "" {
			result.Diagnostics = []linter.EslintPluginDiagnostic{{
				RuleName: "community/empty",
				Message:  "empty",
				StartPos: 0,
				EndPos:   len(text),
				Fixes:    []linter.EslintPluginFix{{Range: [2]int{0, len(text)}, Text: ""}},
			}}
		}
		return ipc.NewMessage(ipc.KindResponse, 1, linter.EslintPluginLintResult{
			Results: []linter.EslintPluginFileResult{result},
		})
	})

	response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Config:           json.RawMessage(`[{"plugins":["community"],"rules":{"community/empty":"error"}}]`),
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{target},
		FileContents:     map[string]string{target: "removeMe();"},
		EslintPlugins: []api.EslintPluginEntry{{
			Prefix:    "community",
			RuleNames: []string{"empty"},
		}},
		Fix: true,
	}, requester)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("plugin calls = %d, want fix plus final verification", calls.Load())
	}
	output, present := response.Output["input.js"]
	if !present || output != "" {
		t.Fatalf("empty output = %q (present=%t), want an explicit empty string", output, present)
	}
	if len(response.Diagnostics) != 0 {
		t.Fatalf("final diagnostics = %+v, want none", response.Diagnostics)
	}
}

func TestHandleLint_FixProjectsOutputToRequestedAlias(t *testing.T) {
	dir := t.TempDir()
	realPath := filepath.Join(dir, "real.ts")
	aliasPath := filepath.Join(dir, "alias.ts")
	const source = "const bad = 1;\n"
	if err := os.WriteFile(realPath, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(dir, "tsconfig.json"),
		[]byte(`{"compilerOptions":{"noLib":true},"files":["real.ts"]}`),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realPath, aliasPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	var calls atomic.Int32
	dispatch := linter.EslintPluginDispatchFunc(func(_ context.Context, request linter.EslintPluginLintRequest) (*linter.EslintPluginLintResult, error) {
		if len(request.Files) == 0 {
			return &linter.EslintPluginLintResult{}, nil
		}
		call := calls.Add(1)
		if len(request.Files) != 1 || len(request.Files[0].Frame) < 40 {
			t.Fatalf("plugin call %d has no source", call)
		}
		text := estree.SourceText(t, request.Files[0].Frame)
		result := linter.EslintPluginFileResult{FilePath: request.Files[0].Path}
		if strings.Contains(text, "bad") {
			result.Diagnostics = []linter.EslintPluginDiagnostic{{
				RuleName: "community/rename",
				Message:  "rename",
				StartPos: 6,
				EndPos:   9,
				Fixes:    []linter.EslintPluginFix{{Range: [2]int{6, 9}, Text: "good"}},
			}}
		}
		return &linter.EslintPluginLintResult{
			Results: []linter.EslintPluginFileResult{result},
		}, nil
	})

	response, err := (&Handler{}).handleLint(context.Background(), api.LintRequest{
		Files:          []string{aliasPath},
		CanonicalFiles: []string{realPath},
		Config: json.RawMessage(`[{
			"files":["**/*.ts"],
			"plugins":["community"],
			"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
			"rules":{"community/rename":"error"}
		}]`),
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		EslintPlugins: []api.EslintPluginEntry{{
			Prefix:    "community",
			RuleNames: []string{"rename"},
		}},
		Fix: true,
	}, dispatch, nil)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("plugin calls = %d, want fix plus final verification", calls.Load())
	}
	if got := response.Output["alias.ts"]; got != "const good = 1;\n" {
		t.Fatalf("alias output = %q", got)
	}
	if _, present := response.Output["real.ts"]; present {
		t.Fatalf("output leaked the Program identity: %+v", response.Output)
	}
	if len(response.LintedFiles) != 1 || response.LintedFiles[0] != "alias.ts" {
		t.Fatalf("linted files = %+v, want requested alias", response.LintedFiles)
	}
	if len(response.Diagnostics) != 0 {
		t.Fatalf("final diagnostics = %+v, want none", response.Diagnostics)
	}
	disk, err := os.ReadFile(realPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(disk) != source {
		t.Fatalf("API wrote alias output to disk: %q", disk)
	}
}

func TestHandleLint_FixCancellationDuringFinalVerificationReturnsNoResponse(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "input.js")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	requester := apiAttachmentRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any, attachments ...ipc.Attachment) (*ipc.Message, error) {
		if kind != api.KindPluginLint {
			return nil, fmt.Errorf("unexpected reverse request kind %q", kind)
		}
		request := payload.(linter.EslintPluginLintRequest)
		call := calls.Add(1)
		if len(request.Files) != 1 || request.Files[0].FrameAttachment == nil {
			t.Fatalf("plugin call %d has no source", call)
		}
		if call == 2 {
			cancel()
			return nil, context.Canceled
		}
		return ipc.NewMessage(ipc.KindResponse, 1, linter.EslintPluginLintResult{
			Results: []linter.EslintPluginFileResult{{
				FilePath: request.Files[0].Path,
				Diagnostics: []linter.EslintPluginDiagnostic{{
					RuleName: "community/rename",
					Message:  "rename",
					StartPos: 6,
					EndPos:   9,
					Fixes:    []linter.EslintPluginFix{{Range: [2]int{6, 9}, Text: "good"}},
				}},
			}},
		})
	})

	response, err := (&Handler{}).HandleLintWithContext(ctx, api.LintRequest{
		Config:           json.RawMessage(`[{"plugins":["community"],"rules":{"community/rename":"error"}}]`),
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{target},
		FileContents:     map[string]string{target: "const bad = 1;\n"},
		EslintPlugins: []api.EslintPluginEntry{{
			Prefix:    "community",
			RuleNames: []string{"rename"},
		}},
		Fix: true,
	}, requester)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if response != nil {
		t.Fatalf("canceled final verification exposed a partial response: %+v", response)
	}
	if calls.Load() != 2 {
		t.Fatalf("plugin calls = %d, want cancellation during final verification", calls.Load())
	}
}

// Exercise the generic inline transport to inspect attachments in API mocks.
// No production API or private transport fields are exposed for these tests.
func attachmentFrameText(t *testing.T, attachments []ipc.Attachment) string {
	t.Helper()
	ar, aw := io.Pipe()
	br, bw := io.Pipe()
	defer ar.Close()
	defer aw.Close()
	defer br.Close()
	defer bw.Close()
	sender := ipc.NewChannel(bufio.NewReader(ar), bw)
	receiver := ipc.NewChannel(bufio.NewReader(br), aw)
	receiver.SetInboundHandler(func(_ context.Context, msg *ipc.Message) (any, error) { return msg.Attachments, nil })
	sender.Start()
	receiver.Start()
	defer sender.Close()
	defer receiver.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	reply, err := sender.SendRequest(ctx, "inspect", nil, attachments...)
	if err != nil {
		t.Fatal(err)
	}
	var values []ipc.AttachmentData
	if err := reply.Decode(&values); err != nil {
		t.Fatal(err)
	}
	if len(values) != 1 || values[0].Bytes == nil || len(*values[0].Bytes) < 40 {
		t.Fatal("missing ESTree attachment")
	}
	data := *values[0].Bytes
	return estree.SourceText(t, data)
}

func TestHandleLint_FixMultiProjectPreservesUntouchedDiagnosticsAndEncodedASTs(t *testing.T) {
	dir := t.TempDir()
	for rel, content := range map[string]string{
		"pkg-a/tsconfig.json": `{"files":["a.ts","helper.ts"]}`,
		"pkg-a/a.ts":          "import { helper } from './helper';\nexport let items: Array<string> = [helper];\n",
		"pkg-a/helper.ts":     "export const helper = 'ok';\n",
		"pkg-b/tsconfig.json": `{"files":["b.ts"]}`,
		"pkg-b/b.ts":          "export const untouched: any = 1;\n",
	} {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	config := json.RawMessage(`[{
		"files": ["pkg-a/**/*.ts", "pkg-b/**/*.ts"],
		"languageOptions": { "parserOptions": { "project": ["./pkg-a/tsconfig.json", "./pkg-b/tsconfig.json"] } },
		"plugins": ["@typescript-eslint"],
		"rules": {
			"prefer-const": "error",
			"@typescript-eslint/array-type": "error",
			"@typescript-eslint/no-explicit-any": "error"
		}
	}]`)

	response, err := (&Handler{}).HandleLint(api.LintRequest{
		Config:                    config,
		ConfigDirectory:           dir,
		WorkingDirectory:          dir,
		Fix:                       true,
		IncludeEncodedSourceFiles: true,
	})
	if err != nil {
		t.Fatalf("HandleLint: %v", err)
	}
	wantFixed := "import { helper } from './helper';\nexport const items: string[] = [helper];\n"
	if got := response.Output["pkg-a/a.ts"]; got != wantFixed {
		t.Fatalf("pkg-a/a.ts fixed output = %q, want %q", got, wantFixed)
	}
	if len(response.Diagnostics) != 1 || response.Diagnostics[0].FilePath != "pkg-b/b.ts" ||
		response.Diagnostics[0].RuleName != "@typescript-eslint/no-explicit-any" {
		t.Fatalf("final diagnostics = %+v, want single pkg-b/b.ts no-explicit-any error", response.Diagnostics)
	}
	for _, rel := range []string{"pkg-a/a.ts", "pkg-a/helper.ts", "pkg-b/b.ts"} {
		if len(response.EncodedSourceFiles[rel]) == 0 {
			t.Fatalf("missing encoded AST for %s after multi-round fix", rel)
		}
	}
}

func TestHandleLint_FixSymlinkedNpmignoreReevaluatesUnpublishedBin(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for rel, content := range map[string]string{
		"package.json":   `{"name":"fixture-pkg","version":"1.0.0","bin":"./globalThis.js"}`,
		"ignore-list.js": "global.js\n",
		"globalThis.js":  "#!/usr/bin/env node\nexport const cli = 1;\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(dir, "ignore-list.js"), filepath.Join(dir, ".npmignore")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	config := json.RawMessage(`[{
		"files": ["**/*.js"],
		"plugins": ["unicorn", "node"],
		"rules": {
			"unicorn/prefer-global-this": "error",
			"node/no-unpublished-bin": "error"
		}
	}]`)

	fixResp, err := (&Handler{}).HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Fix:              true,
	})
	if err != nil {
		t.Fatalf("HandleLint(Fix: true): %v", err)
	}
	if got := fixResp.Output["ignore-list.js"]; got != "globalThis.js\n" {
		t.Fatalf("fixed ignore-list.js = %q, want %q", got, "globalThis.js\n")
	}

	// Compare autofix final diagnostics against a fresh lint of the fixed state.
	freshResp, err := (&Handler{}).HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files: []string{
			filepath.Join(dir, "ignore-list.js"),
			filepath.Join(dir, "globalThis.js"),
		},
		FileContents: map[string]string{
			filepath.Join(dir, "ignore-list.js"): "globalThis.js\n",
		},
		Fix: false,
	})
	if err != nil {
		t.Fatalf("HandleLint(Fix: false): %v", err)
	}
	if len(freshResp.Diagnostics) != 1 || freshResp.Diagnostics[0].RuleName != "node/no-unpublished-bin" {
		t.Fatalf("fresh lint diagnostics = %+v, want 1 node/no-unpublished-bin diagnostic", freshResp.Diagnostics)
	}
	if len(fixResp.Diagnostics) != len(freshResp.Diagnostics) ||
		fixResp.Diagnostics[0].RuleName != freshResp.Diagnostics[0].RuleName ||
		fixResp.Diagnostics[0].FilePath != freshResp.Diagnostics[0].FilePath {
		t.Fatalf("autofix diagnostics = %+v, want parity with fresh lint = %+v", fixResp.Diagnostics, freshResp.Diagnostics)
	}
}
