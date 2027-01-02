package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/discovery"
	configLint "github.com/web-infra-dev/rslint/internal/config/lint"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/output"
	"github.com/web-infra-dev/rslint/internal/program/loader"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rules"
	"github.com/web-infra-dev/rslint/internal/suppressions"
	"github.com/web-infra-dev/rslint/internal/testutil/estree"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
)

type commandReadCountingFS struct {
	vfs.FS
	mu    sync.Mutex
	reads map[string]int
}

type commandRealpathCountingFS struct {
	vfs.FS
	mu    sync.Mutex
	calls map[string]int
}

func (fsys *commandRealpathCountingFS) Realpath(fileName tspath.RootedPath) tspath.RootedPath {
	normalized := tspath.NormalizePath(fileName.AsString())
	fsys.mu.Lock()
	fsys.calls[normalized]++
	fsys.mu.Unlock()
	return fsys.FS.Realpath(fileName)
}

func (fsys *commandRealpathCountingFS) callCount(fileName string) int {
	fsys.mu.Lock()
	defer fsys.mu.Unlock()
	return fsys.calls[tspath.NormalizePath(fileName)]
}

func (fsys *commandReadCountingFS) ReadFile(fileName tspath.RootedFilePath) (string, bool) {
	normalized := tspath.NormalizePath(fileName.AsString())
	fsys.mu.Lock()
	fsys.reads[normalized]++
	fsys.mu.Unlock()
	return fsys.FS.ReadFile(fileName)
}

func (fsys *commandReadCountingFS) readCount(fileName string) int {
	fsys.mu.Lock()
	defer fsys.mu.Unlock()
	return fsys.reads[tspath.NormalizePath(fileName)]
}

func runLintCommandForTest(t *testing.T, cwd string, args lintArgs) (int, string, string) {
	return runLintCommandWithDispatcherForTest(t, cwd, args, nil)
}

func runLintCommandWithDispatcherForTest(
	t *testing.T,
	cwd string,
	args lintArgs,
	dispatch linter.EslintPluginDispatcher,
) (int, string, string) {
	t.Helper()

	t.Chdir(cwd)
	prepareCommandCatalogForTest(cwd, &args)

	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}
	defer stdoutR.Close()
	defer stderrR.Close()

	originalStdout, originalStderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = stdoutW, stderrW

	code := handleLintCommand(args, context.Background(), dispatch)

	os.Stdout, os.Stderr = originalStdout, originalStderr
	if err := stdoutW.Close(); err != nil {
		t.Fatalf("close stdout writer: %v", err)
	}
	if err := stderrW.Close(); err != nil {
		t.Fatalf("close stderr writer: %v", err)
	}

	stdoutBytes, err := io.ReadAll(stdoutR)
	if err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	stderrBytes, err := io.ReadAll(stderrR)
	if err != nil {
		t.Fatalf("read stderr: %v", err)
	}
	return code, string(stdoutBytes), string(stderrBytes)
}

type directoryAccessSpyFS struct {
	vfs.FS
	accessedDirs   []string
	gitignoreReads []string
}

func (fs *directoryAccessSpyFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	if filepath.Base(path.AsString()) == ".gitignore" {
		fs.gitignoreReads = append(fs.gitignoreReads, tspath.NormalizePath(path.AsString()))
	}
	return fs.FS.ReadFile(path)
}

func (fs *directoryAccessSpyFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	fs.accessedDirs = append(fs.accessedDirs, tspath.NormalizePath(path.AsString()))
	return fs.FS.GetAccessibleEntries(path)
}

// TestPrintDiagnosticUTF8 tests that the default output renderer correctly
// handles UTF-8 characters (Chinese, Japanese, Korean, Emoji).
func TestPrintDiagnosticUTF8(t *testing.T) {
	testCases := []struct {
		name         string
		source       string
		expectedText string
	}{
		{
			name:         "Chinese comment",
			source:       "// 未使用的变量\nconst unused = 42;",
			expectedText: "未使用的变量",
		},
		{
			name:         "Japanese comment",
			source:       "// 使用されていない変数\nconst unused = 42;",
			expectedText: "使用されていない変数",
		},
		{
			name:         "Korean comment",
			source:       "// 사용되지 않는 변수\nconst unused = 42;",
			expectedText: "사용되지 않는 변수",
		},
		{
			name:         "Emoji in comment",
			source:       "// 🎉 Celebration\nconst x = 1;",
			expectedText: "🎉",
		},
		{
			name:         "Mixed UTF-8 content",
			source:       "// Hello 世界 🌍\nconst world = '世界';",
			expectedText: "Hello 世界 🌍",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			tsconfigPath := filepath.Join(tmpDir, "tsconfig.json")
			sourcePath := filepath.Join(tmpDir, "index.ts")

			// Write tsconfig.json
			if err := os.WriteFile(tsconfigPath, []byte(`{"include":["./index.ts"]}`), 0644); err != nil {
				t.Fatalf("Failed to write tsconfig: %v", err)
			}

			// Write source file with UTF-8 content
			if err := os.WriteFile(sourcePath, []byte(tc.source), 0644); err != nil {
				t.Fatalf("Failed to write source file: %v", err)
			}

			// Create program
			fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
			host := hostfs.CreateCompilerHost(tmpDir, fs)
			program, err := hostfs.CreateProgram(true, fs, tmpDir, "tsconfig.json", host)
			if err != nil {
				t.Fatalf("Failed to create program: %v", err)
			}

			// Find source file
			var sourceFile *ast.SourceFile
			for _, file := range program.GetSourceFiles() {
				if strings.HasSuffix(file.FileName().AsString(), "index.ts") {
					sourceFile = file
					break
				}
			}
			if sourceFile == nil {
				t.Fatal("Source file not found")
			}

			// Create diagnostic at position of variable name
			text := sourceFile.Text()
			var diagnosticStart int
			if idx := strings.Index(text, "unused"); idx != -1 {
				diagnosticStart = idx
			} else if idx := strings.Index(text, "x"); idx != -1 {
				diagnosticStart = idx
			} else if idx := strings.Index(text, "world"); idx != -1 {
				diagnosticStart = idx
			} else {
				diagnosticStart = 0
			}

			diagnostic := rule.RuleDiagnostic{
				RuleName:   "test-rule",
				SourceFile: sourceFile,
				Range:      core.NewTextRange(diagnosticStart, diagnosticStart+1),
				Message: rule.RuleMessage{
					Id:          "test",
					Description: "Test diagnostic for UTF-8 rendering",
				},
				Severity: rule.SeverityWarning,
			}

			output := renderDiagnostic(t, diagnostic, tspath.RootedDirectoryPathFromAbsolute(tmpDir))

			// Verify expected UTF-8 text is present in output
			if !strings.Contains(output, tc.expectedText) {
				t.Errorf("Output does not contain expected text %q.\nOutput:\n%s", tc.expectedText, output)
			}

			// Check for replacement character (indicates UTF-8 decoding error)
			// cspell:ignore FFFD
			if strings.Contains(output, "\uFFFD") {
				t.Errorf("Output contains replacement character (U+FFFD), indicating UTF-8 decoding error.\nOutput:\n%s", output)
			}

			// Verify all characters are valid UTF-8
			if !utf8.ValidString(output) {
				t.Errorf("Output is not valid UTF-8.\nOutput:\n%s", output)
			}
		})
	}
}

// createTestDiagnostic is a helper that creates a program from source, then builds a
// RuleDiagnostic spanning from startOffset to endOffset in the source text.
func createTestDiagnostic(t *testing.T, source string, startOffset, endOffset int) (rule.RuleDiagnostic, tspath.RootedDirectoryPath) {
	t.Helper()

	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, "tsconfig.json"), []byte(`{"include":["./index.ts"]}`), 0644); err != nil {
		t.Fatalf("Failed to write tsconfig: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "index.ts"), []byte(source), 0644); err != nil {
		t.Fatalf("Failed to write source file: %v", err)
	}

	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	host := hostfs.CreateCompilerHost(tmpDir, fs)
	program, err := hostfs.CreateProgram(true, fs, tmpDir, "tsconfig.json", host)
	if err != nil {
		t.Fatalf("Failed to create program: %v", err)
	}

	var sourceFile *ast.SourceFile
	for _, file := range program.GetSourceFiles() {
		if strings.HasSuffix(file.FileName().AsString(), "index.ts") {
			sourceFile = file
			break
		}
	}
	if sourceFile == nil {
		t.Fatal("Source file not found")
	}

	diagnostic := rule.RuleDiagnostic{
		RuleName:   "test-rule",
		SourceFile: sourceFile,
		FilePath:   sourceFile.FileName().AsString(),
		Range:      core.NewTextRange(startOffset, endOffset),
		Message:    rule.RuleMessage{Id: "test", Description: "Test diagnostic"},
		Severity:   rule.SeverityError,
	}
	return diagnostic, tspath.RootedDirectoryPathFromAbsolute(tmpDir)
}

// renderDiagnostic renders a diagnostic and returns the output string.
func renderDiagnostic(t *testing.T, d rule.RuleDiagnostic, currentDir tspath.RootedDirectoryPath) string {
	t.Helper()
	var buf bytes.Buffer
	report, err := assembleLintReport(lintReportInput{
		Mode:        output.ModeLint,
		Diagnostics: []rule.RuleDiagnostic{d},
		Summary: &output.Summary{
			Threads:   1,
			StartedAt: time.Now(),
		},
		MaxWarnings:   -1,
		IncludeSource: true,
	})
	if err != nil {
		t.Fatalf("assemble diagnostic report: %v", err)
	}
	if err := output.Render(&buf, report, output.Options{
		Format:           output.FormatDefault,
		CurrentDirectory: currentDir,
		CaseSensitivity:  tspath.CaseSensitive,
	}); err != nil {
		t.Fatalf("render diagnostic: %v", err)
	}
	return buf.String()
}

// TestPrintDiagnosticFold tests that long diagnostic ranges are folded (first 2 + ... + last 2)
// instead of showing "Error range is too big".
func TestPrintDiagnosticFold(t *testing.T) {
	// Generate a source file with many lines
	var sb strings.Builder
	sb.WriteString("const a = 1;\n") // line 1
	for i := 2; i <= 20; i++ {
		fmt.Fprintf(&sb, "const v%d = %d;\n", i, i) // lines 2-20
	}
	source := sb.String()

	t.Run("short span - no fold", func(t *testing.T) {
		// Diagnostic spanning 2 lines (lines 2-3) → codebox = lines 1-4 (4 lines, diff=3 < 4)
		start := strings.Index(source, "const v2")
		end := strings.Index(source, "const v3")
		d, opts := createTestDiagnostic(t, source, start, end)
		output := renderDiagnostic(t, d, opts)

		// Should show all lines in range without folding
		if !strings.Contains(output, "v2") || !strings.Contains(output, "v3") {
			t.Errorf("Short span should show all lines.\nOutput:\n%s", output)
		}
		// Context line (v4) should also be visible (no fold)
		if !strings.Contains(output, "v4") {
			t.Errorf("Short span should show context line v4.\nOutput:\n%s", output)
		}
	})

	t.Run("5-line codebox - folds", func(t *testing.T) {
		// Diagnostic spanning 3 lines (lines 3-5) → codebox = lines 2-6 (5 lines, >= 5)
		start := strings.Index(source, "const v3")
		end := strings.Index(source, "const v6")
		d, opts := createTestDiagnostic(t, source, start, end)
		output := renderDiagnostic(t, d, opts)

		// Middle lines should be skipped (v4 is in the folded region)
		if strings.Contains(output, "v4") {
			t.Errorf("Folded region should not show middle lines.\nOutput:\n%s", output)
		}
		// Should show first 2 and last 2 codebox lines
		if !strings.Contains(output, "v2") {
			t.Errorf("Should show first context line.\nOutput:\n%s", output)
		}
		if !strings.Contains(output, "v6") {
			t.Errorf("Should show last context line.\nOutput:\n%s", output)
		}
	})

	t.Run("large span - previously too big", func(t *testing.T) {
		// Diagnostic spanning 15 lines → was previously "too big" (> 13 lines)
		start := strings.Index(source, "const v2")
		end := strings.Index(source, "const v17")
		d, opts := createTestDiagnostic(t, source, start, end)
		output := renderDiagnostic(t, d, opts)

		// Must NOT contain the old "too big" message
		if strings.Contains(output, "too big") || strings.Contains(output, "Skipping") {
			t.Errorf("Should fold instead of showing 'too big'.\nOutput:\n%s", output)
		}
		// Middle lines should be folded
		if strings.Contains(output, "v10") {
			t.Errorf("Middle line v10 should be folded.\nOutput:\n%s", output)
		}
		// Should show first and last context lines
		if !strings.Contains(output, "const a") {
			t.Errorf("Should show first context line.\nOutput:\n%s", output)
		}
		if !strings.Contains(output, "v17") {
			t.Errorf("Should show last context line.\nOutput:\n%s", output)
		}
	})

	t.Run("fold preserves highlight on last lines", func(t *testing.T) {
		start := strings.Index(source, "const v2")
		end := strings.Index(source, "const v15")
		d, opts := createTestDiagnostic(t, source, start, end)
		output := renderDiagnostic(t, d, opts)

		if !utf8.ValidString(output) {
			t.Errorf("Output is not valid UTF-8.\nOutput:\n%s", output)
		}
		if !strings.Contains(output, "╰") {
			t.Errorf("Should contain closing border.\nOutput:\n%s", output)
		}
		// The last displayed lines should contain the code content
		if !strings.Contains(output, "v15") {
			t.Errorf("Should show v15 in last displayed lines.\nOutput:\n%s", output)
		}
		if !strings.Contains(output, "v16") {
			t.Errorf("Should show v16 (context after diagnostic end).\nOutput:\n%s", output)
		}
		// Middle lines should be folded away
		if strings.Contains(output, "v8") {
			t.Errorf("Middle line v8 should be folded.\nOutput:\n%s", output)
		}
	})
}

// TestPrintDiagnosticSingleLine tests rendering a diagnostic on a single line (no fold).
func TestPrintDiagnosticSingleLine(t *testing.T) {
	source := "const x = 1;\nconst y = 2;\nconst z = 3;\n"
	start := strings.Index(source, "y")
	d, opts := createTestDiagnostic(t, source, start, start+1)
	output := renderDiagnostic(t, d, opts)

	// All 3 lines should be visible (no folding for a single-line diagnostic)
	if !strings.Contains(output, "const x") || !strings.Contains(output, "const y") || !strings.Contains(output, "const z") {
		t.Errorf("Single-line diagnostic should show all context lines.\nOutput:\n%s", output)
	}
}

// TestPrintDiagnosticEdgeCases tests boundary conditions.
func TestPrintDiagnosticEdgeCases(t *testing.T) {
	t.Run("diagnostic at file start", func(t *testing.T) {
		source := "const x = 1;\nconst y = 2;\n"
		d, opts := createTestDiagnostic(t, source, 0, 5) // "const"
		output := renderDiagnostic(t, d, opts)

		if !strings.Contains(output, "const") {
			t.Errorf("Should show diagnostic at file start.\nOutput:\n%s", output)
		}
		if !strings.Contains(output, "╰") {
			t.Errorf("Should have closing border.\nOutput:\n%s", output)
		}
	})

	t.Run("diagnostic at file end", func(t *testing.T) {
		source := "const a = 1;\nconst b = 2;\nconst c = 3;"
		end := len(source)
		start := strings.LastIndex(source, "const c")
		d, opts := createTestDiagnostic(t, source, start, end)
		output := renderDiagnostic(t, d, opts)

		if !strings.Contains(output, "const c") {
			t.Errorf("Should show diagnostic at file end.\nOutput:\n%s", output)
		}
	})

	t.Run("exact fold threshold - 5 line codebox", func(t *testing.T) {
		// 5 lines in source, diagnostic spanning lines 2-4 → codebox = lines 1-5 (diff=4, folds)
		source := "line1\nline2\nline3\nline4\nline5\n"
		start := strings.Index(source, "line2")
		end := strings.Index(source, "line5")
		d, opts := createTestDiagnostic(t, source, start, end)
		output := renderDiagnostic(t, d, opts)

		// Middle lines should be folded (line3 is in the folded region)
		if strings.Contains(output, "line3") {
			t.Errorf("Should fold middle lines at 5-line codebox.\nOutput:\n%s", output)
		}
		// First and last lines should be visible
		if !strings.Contains(output, "line1") || !strings.Contains(output, "line5") {
			t.Errorf("Should show first and last codebox lines.\nOutput:\n%s", output)
		}
	})

	t.Run("single line file", func(t *testing.T) {
		source := "const x = 1;"
		d, opts := createTestDiagnostic(t, source, 0, len(source))
		output := renderDiagnostic(t, d, opts)

		if !strings.Contains(output, "const x") {
			t.Errorf("Should render single-line file.\nOutput:\n%s", output)
		}
		if !strings.Contains(output, "╰") {
			t.Errorf("Should have closing border.\nOutput:\n%s", output)
		}
	})

	t.Run("diagnostic spans entire file with fold", func(t *testing.T) {
		// 6-line file, diagnostic covers everything → codebox = entire file, no extra context
		source := "aaa\nbbb\nccc\nddd\neee\nfff\n" // cspell:disable-line
		d, opts := createTestDiagnostic(t, source, 0, len(source)-1)
		output := renderDiagnostic(t, d, opts)

		// Should fold (6 lines >= 5)
		if strings.Contains(output, "ccc") {
			t.Errorf("Middle line should be folded.\nOutput:\n%s", output)
		}
		// First and last lines visible
		if !strings.Contains(output, "aaa") {
			t.Errorf("Should show first line.\nOutput:\n%s", output)
		}
		if !strings.Contains(output, "fff") {
			t.Errorf("Should show last line.\nOutput:\n%s", output)
		}
		if !strings.Contains(output, "╰") {
			t.Errorf("Should have closing border.\nOutput:\n%s", output)
		}
	})

	t.Run("just under fold threshold - 4 line codebox", func(t *testing.T) {
		// Diagnostic spanning 2 lines → codebox = 4 lines (diff=3, no fold)
		source := "line1\nline2\nline3\nline4\nline5\n"
		start := strings.Index(source, "line2")
		end := strings.Index(source, "line3")
		d, opts := createTestDiagnostic(t, source, start, end)
		output := renderDiagnostic(t, d, opts)

		// All codebox lines should be visible (no folding)
		if !strings.Contains(output, "line1") || !strings.Contains(output, "line4") {
			t.Errorf("4-line codebox should show all lines.\nOutput:\n%s", output)
		}
	})

	t.Run("source contains invalid UTF-8 bytes", func(t *testing.T) {
		// Regression: the codebox renderer iterated `for _, char := range
		// codeboxText` and advanced a manual byte counter by
		// `utf8.RuneLen(char)`. Go's range yields utf8.RuneError (U+FFFD)
		// for each invalid UTF-8 byte but only advances 1 byte — yet
		// utf8.RuneLen(RuneError) is 3 (the encoded length of U+FFFD).
		// The manual counter fell out of sync and downstream sliced the
		// source text past its length, panicking with
		// `slice bounds out of range [:17] with length 7`.
		//
		// Source: `//` + 5 invalid UTF-8 first bytes (0xFF 0xFE 0xFD
		// 0xFC 0xFB) — mirrors a real swc-loader fixture in rspack that
		// triggered this in production.
		source := "//\xff\xfe\xfd\xfc\xfb"
		d, opts := createTestDiagnostic(t, source, len(source), len(source))
		output := renderDiagnostic(t, d, opts)

		// The render must complete without panic and produce a non-empty
		// codebox containing the leading `//`.
		if !strings.Contains(output, "//") {
			t.Errorf("Should render the `//` prefix without panicking.\nOutput:\n%s", output)
		}
		if !strings.Contains(output, "╰") {
			t.Errorf("Should have closing border.\nOutput:\n%s", output)
		}
	})

	t.Run("codebox contains only whitespace", func(t *testing.T) {
		// Regression: indentSize was initialized to math.MaxInt and only
		// updated inside `if !lineIndentCalculated && !unicode.IsSpace`.
		// When every codebox line was whitespace-only (e.g. a 1-byte
		// `"\n"` source), indentSize stayed MaxInt, and
		// `lineMap[line] + indentSize` overflowed int — wrapping to a
		// large negative number that then sliced out of bounds.
		//
		// Source: single LF — the simplest shape that produces a
		// whitespace-only codebox. The diagnostic covers the LF itself
		// (mirrors what eol-last 'never' emits on a 1-byte file).
		source := "\n"
		d, opts := createTestDiagnostic(t, source, 0, 1)
		output := renderDiagnostic(t, d, opts)

		if !strings.Contains(output, "╰") {
			t.Errorf("Should have closing border.\nOutput:\n%s", output)
		}
	})
}

// TestSyntaxErrorFormat tests that syntax errors produce clean, readable messages
// without dumping the entire file text.
func TestSyntaxErrorFormat(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, "tsconfig.json"), []byte(`{"include":["./index.ts"]}`), 0644); err != nil {
		t.Fatalf("Failed to write tsconfig: %v", err)
	}
	// Write a file with syntax error
	badSource := "const x = ;\nconst y = 2;\n"
	if err := os.WriteFile(filepath.Join(tmpDir, "index.ts"), []byte(badSource), 0644); err != nil {
		t.Fatalf("Failed to write source file: %v", err)
	}

	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	host := hostfs.CreateCompilerHost(tmpDir, fs)
	_, err := hostfs.CreateProgram(true, fs, tmpDir, "tsconfig.json", host)
	if err == nil {
		t.Fatal("Expected error for file with syntax errors")
	}

	errMsg := err.Error()

	// Should contain structured location info
	if !strings.Contains(errMsg, "(1,") {
		t.Errorf("Error should contain line number in tsc format.\nGot: %s", errMsg)
	}
	if !strings.Contains(errMsg, "error TS") {
		t.Errorf("Error should contain 'error TS' code.\nGot: %s", errMsg)
	}
	if !strings.Contains(errMsg, "syntactic error") {
		t.Errorf("Error should mention syntactic error count.\nGot: %s", errMsg)
	}

	// Must NOT contain the entire file source text
	if strings.Contains(errMsg, "const y = 2") {
		t.Errorf("Error message should not dump the entire file text.\nGot: %s", errMsg)
	}
}

// TestSyntaxErrorFormatMultiple tests that multiple syntax errors are each formatted on their own line.
func TestSyntaxErrorFormatMultiple(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, "tsconfig.json"), []byte(`{"include":["./index.ts"]}`), 0644); err != nil {
		t.Fatalf("Failed to write tsconfig: %v", err)
	}
	// Two syntax errors: missing expression on line 1, missing semicolon style on line 2
	badSource := "const x = ;\nconst y = ;\n"
	if err := os.WriteFile(filepath.Join(tmpDir, "index.ts"), []byte(badSource), 0644); err != nil {
		t.Fatalf("Failed to write source file: %v", err)
	}

	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	host := hostfs.CreateCompilerHost(tmpDir, fs)
	_, err := hostfs.CreateProgram(true, fs, tmpDir, "tsconfig.json", host)
	if err == nil {
		t.Fatal("Expected error for file with syntax errors")
	}

	errMsg := err.Error()

	// Should report the correct count
	if !strings.Contains(errMsg, "2 syntactic error") {
		t.Errorf("Should report 2 errors.\nGot: %s", errMsg)
	}

	// Both errors should have their own line with location info
	lines := strings.Split(errMsg, "\n")
	errorLines := 0
	for _, line := range lines {
		if strings.Contains(line, "error TS") {
			errorLines++
		}
	}
	if errorLines != 2 {
		t.Errorf("Expected 2 error lines with 'error TS', got %d.\nFull message:\n%s", errorLines, errMsg)
	}

	// Should reference both line 1 and line 2
	if !strings.Contains(errMsg, "(1,") {
		t.Errorf("Should contain line 1 reference.\nGot: %s", errMsg)
	}
	if !strings.Contains(errMsg, "(2,") {
		t.Errorf("Should contain line 2 reference.\nGot: %s", errMsg)
	}
}

// TestSyntacticErrorType tests that CreateProgram returns a *SyntacticError
// that can be type-asserted to access raw diagnostics.
func TestSyntacticErrorType(t *testing.T) {
	tmpDir := t.TempDir()
	os.WriteFile(filepath.Join(tmpDir, "tsconfig.json"), []byte(`{"include":["./index.ts"]}`), 0644)
	os.WriteFile(filepath.Join(tmpDir, "index.ts"), []byte("const x = ;\n"), 0644)

	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	host := hostfs.CreateCompilerHost(tmpDir, fs)
	_, err := hostfs.CreateProgram(true, fs, tmpDir, "tsconfig.json", host)
	if err == nil {
		t.Fatal("Expected error")
	}

	var syntacticErr *hostfs.SyntacticError
	if !errors.As(err, &syntacticErr) {
		t.Fatalf("Error should be *utils.SyntacticError, got %T", err)
	}
	if len(syntacticErr.Diagnostics) == 0 {
		t.Fatal("SyntacticError should contain diagnostics")
	}
	if syntacticErr.Diagnostics[0].File() == nil {
		t.Fatal("Diagnostic should have a file")
	}
}

// ======== resolveStartTime tests ========

func TestResolveStartTime_Zero(t *testing.T) {
	before := time.Now()
	result := resolveStartTime(0)
	after := time.Now()

	if result.Before(before) || result.After(after) {
		t.Errorf("expected time.Now() when startTimeMs is 0, got %v", result)
	}
}

func TestResolveStartTime_Positive(t *testing.T) {
	ms := int64(1711800000000) // a fixed epoch millis
	result := resolveStartTime(ms)
	expected := time.UnixMilli(ms)

	if !result.Equal(expected) {
		t.Errorf("expected %v, got %v", expected, result)
	}
}

func TestResolveStartTime_Negative(t *testing.T) {
	before := time.Now()
	result := resolveStartTime(-1)
	after := time.Now()

	if result.Before(before) || result.After(after) {
		t.Errorf("expected time.Now() when startTimeMs is negative, got %v", result)
	}
}

// --- validateTypeCheckOnlyFlags ---
//
// These tests pin down the CLI compatibility policy for --type-check-only:
// it implies --type-check, but is rejected with exit code 2 when combined
// with --fix or --rule (both rely on the lint phase that this mode disables).

func TestValidateTypeCheckOnlyFlags_OffIsNoop(t *testing.T) {
	// typeCheckOnly=false → policy doesn't apply, every other combination ok.
	cases := []struct {
		fix       bool
		ruleFlags []string
	}{
		{false, nil},
		{true, nil},
		{false, []string{"no-console: error"}},
		{true, []string{"no-console: error"}},
	}
	for _, c := range cases {
		code, msg := validateTypeCheckOnlyFlags(false, c.fix, c.ruleFlags)
		if code != 0 || msg != "" {
			t.Errorf("typeCheckOnly=false should never reject (fix=%v rules=%v), got (%d, %q)", c.fix, c.ruleFlags, code, msg)
		}
	}
}

func TestValidateTypeCheckOnlyFlags_AloneIsOK(t *testing.T) {
	code, msg := validateTypeCheckOnlyFlags(true, false, nil)
	if code != 0 || msg != "" {
		t.Errorf("typeCheckOnly alone should be accepted, got (%d, %q)", code, msg)
	}
}

func TestValidateTypeCheckOnlyFlags_RejectsFix(t *testing.T) {
	code, msg := validateTypeCheckOnlyFlags(true, true, nil)
	if code != 2 {
		t.Errorf("expected exit code 2 for --type-check-only + --fix, got %d", code)
	}
	if !strings.Contains(msg, "--fix") || !strings.Contains(msg, "--type-check-only") {
		t.Errorf("expected message to mention both flags, got %q", msg)
	}
}

func TestValidateTypeCheckOnlyFlags_RejectsRule(t *testing.T) {
	code, msg := validateTypeCheckOnlyFlags(true, false, []string{"no-console: error"})
	if code != 2 {
		t.Errorf("expected exit code 2 for --type-check-only + --rule, got %d", code)
	}
	if !strings.Contains(msg, "--rule") || !strings.Contains(msg, "--type-check-only") {
		t.Errorf("expected message to mention both flags, got %q", msg)
	}
}

// TestValidateTypeCheckOnlyFlags_FixTakesPriority documents the diagnostic
// preference when both incompatible flags are present: the error message
// names --fix (not --rule) because --fix is checked first. This isn't a
// correctness property, just a stability guarantee for users with scripts
// scraping stderr.
func TestValidateTypeCheckOnlyFlags_FixTakesPriority(t *testing.T) {
	code, msg := validateTypeCheckOnlyFlags(true, true, []string{"no-console: error"})
	if code != 2 {
		t.Errorf("expected exit code 2, got %d", code)
	}
	if !strings.Contains(msg, "--fix") {
		t.Errorf("expected --fix to take priority in the error message, got %q", msg)
	}
}

func TestTypeCheckOnlySkipsLintConfigResolution(t *testing.T) {
	directory := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
	write := func(name string, content string) string {
		t.Helper()
		filePath := filepath.Join(directory, name)
		if err := os.WriteFile(filePath, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return filePath
	}
	write("index.ts", "export const value: number = 1;\n")
	write("tsconfig.json", `{"files":["index.ts"]}`)
	scanOnlyDirectory := tspath.NormalizePath(filepath.Join(directory, "scan-only"))
	if err := os.MkdirAll(scanOnlyDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	write("scan-only/unowned.ts", "debugger;\n")
	configEntries := rslintconfig.RslintConfig{{
		LanguageOptions: &rslintconfig.LanguageOptions{
			ParserOptions: &rslintconfig.ParserOptions{
				Project: rslintconfig.ProjectPaths{"./tsconfig.json"},
			},
		},
	}}

	args := lintArgs{
		ConfigCatalog:  explicitConfigCatalogForTest(directory, configEntries),
		FS:             bundled.WrapFS(cachedvfs.From(osvfs.FS())),
		TypeCheck:      true,
		TypeCheckOnly:  true,
		Format:         "jsonline",
		NoColor:        true,
		SingleThreaded: true,
	}
	// Catalog preparation belongs to discovery; monitor only command execution.
	prepareCommandCatalogForTest(directory, &args)
	fsys := &directoryAccessSpyFS{FS: args.FS}
	args.FS = fsys
	code, stdout, stderr := runLintCommandForTest(t, directory, args)
	if code != 0 {
		t.Fatalf("type-check-only exit = %d, stdout=%q stderr=%q", code, stdout, stderr)
	}
	if slices.Contains(fsys.accessedDirs, scanOnlyDirectory) {
		t.Fatalf("explicit-project type-check-only scanned lint targets: %v", fsys.accessedDirs)
	}
}

func TestHandleLintCommandTypeCheckProjectConstructionOrder(t *testing.T) {
	directory := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
	targetPath := tspath.ResolvePath(directory, "target.ts")
	if err := os.WriteFile(targetPath, []byte("export const value = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, selection := range []struct {
		name    string
		options *rslintconfig.ParserOptions
	}{
		{name: "ordinary project"},
		{name: "service disabled", options: &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(false)}},
		{name: "root override", options: &rslintconfig.ParserOptions{TsconfigRootDir: &directory}},
		{name: "project reset", options: &rslintconfig.ParserOptions{ProjectDisabled: true}},
	} {
		configEntries := rslintconfig.RslintConfig{{
			LanguageOptions: &rslintconfig.LanguageOptions{
				ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"./missing.json"}},
			},
		}}
		if selection.options != nil {
			configEntries = append(configEntries, rslintconfig.ConfigEntry{
				LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: selection.options},
			})
		}
		for _, typeCheckOnly := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/type-check-only=%t", selection.name, typeCheckOnly), func(t *testing.T) {
				fsys := &commandRealpathCountingFS{
					FS:    bundled.WrapFS(cachedvfs.From(osvfs.FS())),
					calls: make(map[string]int),
				}
				code, stdout, stderr := runLintCommandForTest(t, directory, lintArgs{
					ConfigCatalog:  explicitConfigCatalogForTest(directory, configEntries),
					AllowFiles:     []string{targetPath},
					FS:             fsys,
					TypeCheck:      true,
					TypeCheckOnly:  typeCheckOnly,
					Format:         "jsonline",
					NoColor:        true,
					SingleThreaded: true,
				})
				if code != 1 || !strings.Contains(stderr, "missing.json") {
					t.Fatalf("declared project error: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
				}
				// A declared-project failure must not bypass input identity capture.
				if fsys.callCount(targetPath) == 0 {
					t.Fatal("requested target identity was not frozen before the project error")
				}
			})
		}
	}
}

func TestHandleLintCommandProjectSelectionTypeCheckScope(t *testing.T) {
	directory := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, ""))
	for _, selection := range []string{"service", "explicit", "scoped explicit"} {
		options := &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(true)}
		if selection != "service" {
			options = &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"./tsconfig.json", "./pkg/tsconfig.json"}}
		}
		config := rslintconfig.RslintConfig{{
			Files:           []string{"**/*.ts"},
			LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: options},
			Rules:           rslintconfig.Rules{"no-debugger": "error"},
		}}
		if selection == "scoped explicit" {
			config = append(config, rslintconfig.ConfigEntry{
				Files:           []string{"unused/**"},
				LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"./missing.json"}}},
			})
		}
		for _, mode := range []string{"lint", "type-check", "type-check-only"} {
			t.Run(selection+"/"+mode, func(t *testing.T) {
				code, stdout, stderr := runLintCommandForTest(t, directory, lintArgs{
					ConfigCatalog: explicitConfigCatalogForTest(directory, config),
					AllowFiles:    []string{tspath.ResolvePath(directory, "pkg/file.ts")},
					TypeCheck:     mode != "lint", TypeCheckOnly: mode == "type-check-only",
					Format: "jsonline", NoColor: true, SingleThreaded: true,
				})
				if selection == "scoped explicit" && mode != "lint" {
					if code != 1 || !strings.Contains(stderr, "missing.json") {
						t.Fatalf("raw project declarations must retain validation: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
					}
					return
				}
				wantUnrelated := selection == "explicit" && mode != "lint"
				if code != 1 || strings.Contains(stdout, "unrelated.ts") != wantUnrelated {
					t.Fatalf("wrong project scope: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
				}
				if strings.Contains(stdout, "sibling.ts") != (mode != "lint") {
					t.Fatalf("type checking must use complete selected project roots: %q", stdout)
				}
				if strings.Contains(stdout, "no-debugger") != (mode != "type-check-only") {
					t.Fatalf("wrong rule execution for %s: %q", mode, stdout)
				}
			})
		}
	}
}

func TestHandleLintCommandProjectServiceGapScope(t *testing.T) {
	directory := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, "gaps"))
	config := rslintconfig.RslintConfig{{
		Plugins:         []string{"@typescript-eslint"},
		LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(true)}},
		Rules:           rslintconfig.Rules{"no-debugger": "error", "@typescript-eslint/no-for-in-array": "error"},
	}}
	for _, mode := range []string{"lint", "type-check", "type-check-only"} {
		for _, scope := range []string{"file", "directory", "default"} {
			t.Run(mode+"/"+scope, func(t *testing.T) {
				args := lintArgs{
					ConfigCatalog: explicitConfigCatalogForTest(directory, config),
					TypeCheck:     mode != "lint", TypeCheckOnly: mode == "type-check-only",
					Format: "jsonline", NoColor: true, SingleThreaded: true,
				}
				wantSyntax := 3
				wantTyped := 1
				switch scope {
				case "file":
					args.AllowFiles = []string{tspath.ResolvePath(directory, "loose.ts"), tspath.ResolvePath(directory, "loose.js")}
					wantSyntax, wantTyped = 2, 0
				case "directory":
					args.AllowDirs = []string{directory}
				}
				wantExit := 1
				if mode == "type-check-only" {
					wantExit, wantSyntax, wantTyped = 0, 0, 0
				}
				code, stdout, stderr := runLintCommandForTest(t, directory, args)
				if code != wantExit || strings.Count(stdout, "no-debugger") != wantSyntax || strings.Count(stdout, "no-for-in-array") != wantTyped {
					t.Fatalf("gap scope: exit=%d stdout=%q stderr=%q; want exit=%d syntax=%d typed=%d", code, stdout, stderr, wantExit, wantSyntax, wantTyped)
				}
			})
		}
	}
}

func TestHandleLintCommandTypeCheckOnlySkipsUnownedSources(t *testing.T) {
	root := txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, "deferred")
	dir := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(root)).AsString())
	gap := tspath.ResolvePath(dir, "loose.ts")
	fsys := &commandReadCountingFS{
		FS:    bundled.WrapFS(cachedvfs.From(osvfs.FS())),
		reads: make(map[string]int),
	}
	config := rslintconfig.RslintConfig{{
		LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{
			ProjectService: rslintconfig.BoolPtr(true),
		}},
	}}
	code, stdout, stderr := runLintCommandForTest(t, dir, lintArgs{
		ConfigCatalog: explicitConfigCatalogForTest(dir, config),
		AllowFiles: []string{
			tspath.ResolvePath(dir, "a/file.ts"), tspath.ResolvePath(dir, "b/file.ts"), gap,
		},
		FS: fsys, TypeCheck: true, TypeCheckOnly: true,
		Format: "jsonline", NoColor: true, SingleThreaded: true,
	})
	if reads := fsys.readCount(gap); reads != 0 {
		t.Errorf("type-check-only read the unowned source %d times", reads)
	}
	if code != 1 || stderr != "" || strings.Count(stdout, "TypeScript(TS2322)") != 1 ||
		!strings.Contains(stdout, `"filePath":"a/real.ts"`) {
		t.Fatalf("expected a type diagnostic from the configured import graph: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestCLIProgramLoadsProjectTypeDiagnosticToCallerAlias(t *testing.T) {
	root := txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, "deferred")
	dir := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(root)).AsString())
	realPath := tspath.ResolvePath(dir, "a/real.ts")
	aliasPath := tspath.ResolvePath(dir, "b/alias.ts")
	if err := os.Symlink(realPath, aliasPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	declaration := &rslintconfig.ProjectDeclaration{
		Patterns: rslintconfig.ProjectPaths{"a/tsconfig.json", "b/alias.json"}, BaseDirectory: dir,
	}
	config := rslintconfig.RslintConfig{{
		LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{Project: declaration.Patterns}},
	}}
	plan, err := target.Resolve(withGitPolicyForTest(target.Request{
		Config: config, ConfigDirectory: dir, FS: baseFS,
		Files: rslintconfig.ResolveFileIdentities([]string{tspath.ResolvePath(dir, "a/file.ts"), aliasPath}, baseFS),
	}))
	if err != nil || len(plan.Files) != 2 {
		t.Fatalf("target plan: files=%v error=%v", plan.Files, err)
	}
	fsys, err := loader.WithFrozenIO(baseFS, plan.PathSpaces(), plan.Files)
	if err != nil {
		t.Fatal(err)
	}
	loads, err := loader.NewSession(fsys).PlanLoads(loader.ProjectBuildRequest{
		Configs: map[string]rslintconfig.RslintConfig{dir: config},
		Targets: plan, Scope: loader.AllDeclared, SingleThreaded: true,
		Policies: map[target.File]rslintconfig.ProjectPolicy{
			plan.Files[0]: {ExplicitProject: declaration}, plan.Files[1]: {ExplicitProject: declaration},
		},
	}, dir, false)
	if err != nil || len(loads) != 2 {
		t.Fatalf("expected two independent project loads: loads=%d error=%v", len(loads), err)
	}
	provider := &cliGenerationProvider{
		initial: func(context.Context) (loader.LoadResult, vfs.FS, error) {
			return loader.LoadResult{}, nil, errors.New("unexpected whole-binding acquisition")
		},
		loads: func(context.Context) ([]loader.ProgramLoad, vfs.FS, error) { return loads, fsys, nil },
		generation: func(binding loader.LoadResult, fsys vfs.FS) linter.Generation {
			return linter.Generation{
				Native: linter.NativeGeneration{
					Programs: binding.Programs, TargetsByProgram: binding.TargetsByProgram,
					TypeCheck: true, SingleThreaded: true, Cwd: dir,
					RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule { return nil },
				},
				Target: linter.TargetProjection{Path: func(path string) string {
					if file, ok := target.LookupSourceTarget(binding.LintTargetBySourcePath, path, fsys); ok {
						return file.Path
					}
					return path
				}},
			}
		},
		singleThreaded: true,
		typeCheckPaths: plan.PreferredCallerPaths(),
	}
	result, err := linter.RunPipeline(context.Background(), linter.NewLintRequest(
		provider, linter.ObservationPolicy{ProgramExecution: linter.ProgramComplete}, nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	// The first Program diagnoses its import under the real path. The core
	// must publish that survivor once using the second load's selected alias.
	diagnostics := result.Observation.Native.Diagnostics
	if len(diagnostics) != 1 || diagnostics[0].RuleName != "TypeScript(TS2322)" || diagnostics[0].FilePath != aliasPath {
		t.Fatalf("expected one TS2322 at %q, got %+v", aliasPath, diagnostics)
	}
}

func TestMachineTypeCheckSkipsReportRootIdentityProjection(t *testing.T) {
	directory := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
	rootPath := filepath.Join(directory, "sibling.ts")
	for _, name := range []string{"index.ts", "sibling.ts", "other.ts"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte("export const value: number = 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(directory, "tsconfig.json"), []byte(`{"files":["index.ts","sibling.ts"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "other.json"), []byte(`{"files":["other.ts"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	configEntries := rslintconfig.RslintConfig{{
		Files: []string{"**/*.ts"},
		LanguageOptions: &rslintconfig.LanguageOptions{
			ParserOptions: &rslintconfig.ParserOptions{
				Project: rslintconfig.ProjectPaths{"./tsconfig.json", "./other.json"},
			},
		},
	}}

	run := func(t *testing.T, projects rslintconfig.ProjectPaths, format string, typeCheckOnly bool) int {
		t.Helper()
		configEntries[0].LanguageOptions.ParserOptions.Project = projects
		fsys := &commandRealpathCountingFS{
			FS:    bundled.WrapFS(cachedvfs.From(osvfs.FS())),
			calls: make(map[string]int),
		}
		code, stdout, stderr := runLintCommandForTest(t, directory, lintArgs{
			ConfigCatalog:  explicitConfigCatalogForTest(directory, configEntries),
			AllowFiles:     []string{tspath.NormalizePath(filepath.Join(directory, "index.ts"))},
			FS:             fsys,
			TypeCheck:      true,
			TypeCheckOnly:  typeCheckOnly,
			Format:         format,
			NoColor:        true,
			SingleThreaded: true,
		})
		if code != 0 {
			t.Fatalf("%s type-check exit = %d, stdout=%q stderr=%q", format, code, stdout, stderr)
		}
		if format == "default" && !strings.Contains(stdout, fmt.Sprintf("(%d files,", len(projects)+1)) {
			t.Fatalf("admitted Programs lost the complete summary root union: stdout=%q stderr=%q", stdout, stderr)
		}
		return fsys.callCount(rootPath)
	}

	for _, projects := range []rslintconfig.ProjectPaths{
		{"./tsconfig.json"},
		{"./tsconfig.json", "./other.json"},
	} {
		t.Run(strings.Join(projects, ","), func(t *testing.T) {
			for _, typeCheckOnly := range []bool{false, true} {
				machineCalls := run(t, projects, "jsonline", typeCheckOnly)
				defaultCalls := run(t, projects, "default", typeCheckOnly)
				if defaultCalls != machineCalls+1 {
					t.Fatalf(
						"root Realpath calls: machine=%d default=%d, want exactly one default-only report identity lookup",
						machineCalls,
						defaultCalls,
					)
				}
			}
		})
	}
}

func TestIsBroadProjectLoadScope(t *testing.T) {
	const cwd = "/repo"
	tests := []struct {
		name       string
		allowFiles []string
		allowDirs  []string
		want       bool
	}{
		{name: "implicit cwd", want: true},
		{name: "explicit cwd", allowDirs: []string{"/repo"}, want: true},
		{name: "cwd plus file", allowFiles: []string{"/repo/a.ts"}, allowDirs: []string{"/repo"}, want: true},
		{name: "ancestor", allowDirs: []string{"/"}, want: true},
		{name: "focused directory", allowDirs: []string{"/repo/packages/a"}},
		{name: "focused file", allowFiles: []string{"/repo/packages/a/index.ts"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := isBroadProjectLoadScope(test.allowFiles, test.allowDirs, cwd, tspath.CaseSensitive); got != test.want {
				t.Fatalf("isBroadProjectLoadScope() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestHandleLintCommandRejectsInvalidFormatBeforeWork(t *testing.T) {
	code, stdout, stderr := runLintCommandForTest(t, t.TempDir(), lintArgs{
		Format:         "stylish",
		NoColor:        true,
		SingleThreaded: true,
	})
	if code != 2 {
		t.Fatalf("exit code = %d, want 2; stdout=%q stderr=%q", code, stdout, stderr)
	}
	if stdout != "" {
		t.Fatalf("invalid format wrote stdout: %q", stdout)
	}
	if !strings.Contains(stderr, `invalid output format "stylish"`) {
		t.Fatalf("unexpected stderr: %q", stderr)
	}
}

func TestHandleLintCommandInitIgnoresLintFormat(t *testing.T) {
	dir := t.TempDir()
	code, stdout, stderr := runLintCommandForTest(t, dir, lintArgs{
		Init:           true,
		Format:         "stylish",
		NoColor:        true,
		SingleThreaded: true,
	})
	if code != 0 || strings.Contains(stderr, "invalid output format") {
		t.Fatalf("init did not retain priority: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestHandleLintCommandConfigCatalogSelection(t *testing.T) {
	dir := t.TempDir()
	target := tspath.NormalizePath(filepath.Join(dir, "index.js"))
	if err := os.WriteFile(target, []byte("debugger;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	configDir := tspath.NormalizePath(dir)

	t.Run("explicit empty export remains a JS config", func(t *testing.T) {
		code, stdout, stderr := runLintCommandForTest(t, dir, lintArgs{
			ConfigCatalog: &discovery.ConfigCatalog{
				Configs:  map[string]rslintconfig.RslintConfig{configDir: {}},
				Explicit: true,
			},
			AllowFiles:     []string{target},
			Format:         "default",
			NoColor:        true,
			SingleThreaded: true,
		})
		if code != 0 || strings.Contains(stdout, "no-debugger") {
			t.Fatalf("explicit empty config did not remain authoritative: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("empty automatic catalog reports missing config", func(t *testing.T) {
		code, stdout, stderr := runLintCommandForTest(t, dir, lintArgs{
			ConfigCatalog:  &discovery.ConfigCatalog{Configs: map[string]rslintconfig.RslintConfig{}},
			AllowFiles:     []string{target},
			Format:         "jsonline",
			NoColor:        true,
			SingleThreaded: true,
		})
		if code != 1 || stdout != "" || !strings.Contains(stderr, "no rslint config found") {
			t.Fatalf("empty automatic catalog did not report missing config: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("malformed explicit catalog fails its invariant", func(t *testing.T) {
		code, stdout, stderr := runLintCommandForTest(t, dir, lintArgs{
			ConfigCatalog:  &discovery.ConfigCatalog{Explicit: true},
			AllowFiles:     []string{target},
			Format:         "jsonline",
			NoColor:        true,
			SingleThreaded: true,
		})
		if code != 1 || stdout != "" || !strings.Contains(stderr, "explicit config catalog contains 0 configs") {
			t.Fatalf("malformed explicit catalog escaped its invariant: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})
}

func TestHandleLintCommandBuildsOnlySelectedProjects(t *testing.T) {
	parent := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
	dir := tspath.ResolvePath(parent, "pkg")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"target.ts":            "debugger;\nexport const target = 1;\n",
		"import-main.ts":       `import "./target";`,
		"unrelated.ts":         `export const unrelated = 1;`,
		"tsconfig-import.json": `{"files":["import-main.ts"]}`,
		"tsconfig-direct.json": `{"files":["target.ts"]}`,
		"tsconfig-later.json":  `{"files":["unrelated.ts"]}`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	targetPath := tspath.ResolvePath(dir, "target.ts")
	config := rslintconfig.RslintConfig{{Ignores: []string{"import-main.ts", "unrelated.ts"}}, {
		Files: []string{"**/*.ts"},
		LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{
			Project: rslintconfig.ProjectPaths{
				"./tsconfig-import.json",
				"./tsconfig-direct.json",
				"./tsconfig-later.json",
			},
		}},
		Rules: rslintconfig.Rules{"no-debugger": "error"},
	}}
	for _, test := range []struct {
		name            string
		cwd             string
		allowFiles      []string
		allowDirs       []string
		wantLaterConfig bool
	}{
		{name: "implicit cwd", cwd: dir, wantLaterConfig: true},
		{name: "explicit cwd", cwd: dir, allowDirs: []string{dir}, wantLaterConfig: true},
		{name: "file", cwd: dir, allowFiles: []string{targetPath}},
		{name: "directory from parent", cwd: parent, allowDirs: []string{dir}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fsys := &commandReadCountingFS{
				FS:    bundled.WrapFS(cachedvfs.From(osvfs.FS())),
				reads: make(map[string]int),
			}
			args := lintArgs{
				ConfigCatalog:  explicitConfigCatalogForTest(dir, config),
				AllowFiles:     test.allowFiles,
				AllowDirs:      test.allowDirs,
				Format:         "jsonline",
				NoColor:        true,
				SingleThreaded: true,
				FS:             fsys,
			}
			code, stdout, stderr := runLintCommandForTest(t, test.cwd, args)
			if code != 1 || stderr != "" {
				t.Fatalf("lint result: code=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
			relativeTarget, err := filepath.Rel(test.cwd, targetPath)
			if err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf(`{"ruleName":"no-debugger","message":"Unexpected 'debugger' statement.","filePath":%q,"range":{"start":{"line":1,"column":1},"end":{"line":1,"column":10}},"severity":"error"}`+"\n", tspath.NormalizePath(relativeTarget))
			if stdout != want {
				t.Fatalf("selected target diagnostics = %q, want %q", stdout, want)
			}
			// All invocations lint target.ts through its directly owning project,
			// without building projects whose sources are outside the lint scope.
			for _, name := range []string{"target.ts", "tsconfig-direct.json"} {
				if got := fsys.readCount(tspath.ResolvePath(dir, name)); got == 0 {
					t.Fatalf("%s was not read", name)
				}
			}
			for _, name := range []string{"import-main.ts", "unrelated.ts"} {
				if got := fsys.readCount(tspath.ResolvePath(dir, name)); got != 0 {
					t.Fatalf("unselected source %s reads=%d, want 0", name, got)
				}
			}
			// Broad invocations still validate all declared project metadata;
			// focused invocations stop once the target has a direct owner.
			if got := fsys.readCount(tspath.ResolvePath(dir, "tsconfig-later.json")); (got > 0) != test.wantLaterConfig {
				t.Fatalf("later project config reads=%d, want read=%t", got, test.wantLaterConfig)
			}
		})
	}
}

func TestHandleLintCommandDirectoryTargetSkipsUnrelatedGitignoreSubtree(t *testing.T) {
	dir := t.TempDir()
	selectedDir := filepath.Join(dir, "selected")
	unrelatedDir := filepath.Join(dir, "unrelated")
	for _, path := range []string{selectedDir, filepath.Join(selectedDir, "deep"), unrelatedDir} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
	}
	for path, content := range map[string]string{
		filepath.Join(dir, ".gitignore"):              "root.generated.js\n",
		filepath.Join(selectedDir, ".gitignore"):      "local.generated.js\n",
		filepath.Join(selectedDir, "index.js"):        "debugger;\n",
		filepath.Join(selectedDir, "deep/.gitignore"): "deep.generated.js\n",
		filepath.Join(unrelatedDir, ".gitignore"):     "index.js\n",
		filepath.Join(unrelatedDir, "index.js"):       "debugger;\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	spy := &directoryAccessSpyFS{FS: bundled.WrapFS(cachedvfs.From(osvfs.FS()))}
	entries := rslintconfig.RslintConfig{{Rules: rslintconfig.Rules{"no-debugger": "error"}}}

	code, stdout, stderr := runLintCommandForTest(t, dir, lintArgs{
		ConfigCatalog:  explicitConfigCatalogForTest(dir, entries),
		FS:             spy,
		AllowDirs:      []string{tspath.NormalizePath(selectedDir)},
		Format:         "jsonline",
		NoColor:        true,
		SingleThreaded: true,
	})
	if code != 1 || !strings.Contains(stdout, "no-debugger") {
		t.Fatalf("selected directory was not linted: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	unrelatedDir = tspath.NormalizePath(unrelatedDir)
	for _, accessed := range spy.accessedDirs {
		if accessed == unrelatedDir || tspath.StartsWithDirectory(accessed, unrelatedDir, tspath.CaseSensitive) {
			t.Fatalf("directory target entered unrelated directory %q", accessed)
		}
	}
}

func TestHandleLintCommandExplicitConfigDirectoryTargetInheritsAncestorGitignore(t *testing.T) {
	repositoryRoot := t.TempDir()
	cwd := filepath.Join(repositoryRoot, "packages", "app")
	selectedDir := filepath.Join(cwd, "selected")
	unrelatedDir := filepath.Join(cwd, "unrelated")
	for _, path := range []string{selectedDir, unrelatedDir} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
	}
	for path, content := range map[string]string{
		filepath.Join(repositoryRoot, ".gitignore"): "packages/app/selected/index.js\n",
		filepath.Join(cwd, ".gitignore"):            "cwd.generated.js\n",
		filepath.Join(selectedDir, ".gitignore"):    "local.generated.js\n",
		filepath.Join(selectedDir, "index.js"):      "debugger;\n",
		filepath.Join(unrelatedDir, ".gitignore"):   "index.js\n",
		filepath.Join(unrelatedDir, "index.js"):     "debugger;\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	if err := os.Mkdir(filepath.Join(repositoryRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	spy := &directoryAccessSpyFS{FS: bundled.WrapFS(cachedvfs.From(osvfs.FS()))}
	entries := rslintconfig.RslintConfig{{Rules: rslintconfig.Rules{"no-debugger": "error"}}}

	code, stdout, stderr := runLintCommandForTest(t, cwd, lintArgs{
		ConfigCatalog:  explicitConfigCatalogForTest(repositoryRoot, entries),
		FS:             spy,
		AllowDirs:      []string{tspath.NormalizePath(selectedDir)},
		Format:         "jsonline",
		NoColor:        true,
		SingleThreaded: true,
	})
	if code != 0 || strings.Contains(stdout, "no-debugger") {
		t.Fatalf("ancestor Git rule failed to suppress selected file: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	for _, source := range []string{filepath.Join(repositoryRoot, ".gitignore"), filepath.Join(cwd, ".gitignore"), filepath.Join(selectedDir, ".gitignore")} {
		physical := tspath.CombinePaths(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(filepath.Dir(source))).AsString(), ".gitignore")
		if !slices.Contains(spy.gitignoreReads, physical) {
			t.Fatalf("ancestor/target source %s not observed: %v", physical, spy.gitignoreReads)
		}
	}
	unrelatedDir = tspath.NormalizePath(unrelatedDir)
	for _, accessed := range spy.accessedDirs {
		if accessed == unrelatedDir || tspath.StartsWithDirectory(accessed, unrelatedDir, tspath.CaseSensitive) {
			t.Fatalf("explicit config target entered unrelated directory %q", accessed)
		}
	}
}

func TestHandleLintCommandExplicitConfigKeepsDirectoryGitScopesIndependent(t *testing.T) {
	root := t.TempDir()
	invocationDir := filepath.Join(root, "invocation")
	configDir := filepath.Join(root, "config")
	firstDir := filepath.Join(root, "first")
	secondDir := filepath.Join(root, "second")
	for _, directory := range []string{invocationDir, configDir, firstDir, secondDir} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", directory, err)
		}
	}
	paths := map[string]string{
		filepath.Join(firstDir, ".gitignore"):  "ignored.js\n",
		filepath.Join(firstDir, "ignored.js"):  "debugger;\n",
		filepath.Join(firstDir, "visible.js"):  "debugger;\n",
		filepath.Join(secondDir, ".gitignore"): "hidden.js\n",
		filepath.Join(secondDir, "ignored.js"): "debugger;\n",
		filepath.Join(secondDir, "hidden.js"):  "debugger;\n",
	}
	for path, content := range paths {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	entries := rslintconfig.RslintConfig{{Rules: rslintconfig.Rules{"no-debugger": "error"}}}
	code, stdout, stderr := runLintCommandForTest(t, invocationDir, lintArgs{
		ConfigCatalog:  explicitConfigCatalogForTest(configDir, entries),
		FS:             fsys,
		AllowDirs:      []string{tspath.NormalizePath(firstDir), tspath.NormalizePath(secondDir)},
		Format:         "jsonline",
		NoColor:        true,
		SingleThreaded: true,
	})
	if code != 1 {
		t.Fatalf("multi-directory lint failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	outputPath := func(path string) string {
		relative, err := filepath.Rel(invocationDir, path)
		if err != nil {
			t.Fatal(err)
		}
		return tspath.NormalizePath(relative)
	}
	firstIgnored := outputPath(filepath.Join(firstDir, "ignored.js"))
	firstVisible := outputPath(filepath.Join(firstDir, "visible.js"))
	secondIgnored := outputPath(filepath.Join(secondDir, "ignored.js"))
	secondHidden := outputPath(filepath.Join(secondDir, "hidden.js"))
	for _, visible := range []string{firstVisible, secondIgnored} {
		if !strings.Contains(stdout, visible) {
			t.Errorf("expected lint result for %q: %s", visible, stdout)
		}
	}
	for _, ignored := range []string{firstIgnored, secondHidden} {
		if strings.Contains(stdout, ignored) {
			t.Errorf("unexpected lint result for Git-ignored path %q: %s", ignored, stdout)
		}
	}
}

func TestHandleLintCommandTypedCatalogEnforcesPluginDeclarations(t *testing.T) {
	dir := t.TempDir()
	target := tspath.NormalizePath(filepath.Join(dir, "index.ts"))
	if err := os.WriteFile(target, []byte("let value: any;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	configDir := tspath.NormalizePath(dir)
	for _, test := range []struct {
		name        string
		plugins     []string
		wantFailure bool
	}{
		{name: "undeclared plugin rule is gated"},
		{name: "declared plugin rule runs", plugins: []string{"@typescript-eslint"}, wantFailure: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			code, stdout, stderr := runLintCommandForTest(t, dir, lintArgs{
				ConfigCatalog: &discovery.ConfigCatalog{
					Configs: map[string]rslintconfig.RslintConfig{
						configDir: {{
							Files:   []string{"**/*.ts"},
							Plugins: test.plugins,
							Rules:   rslintconfig.Rules{"@typescript-eslint/no-explicit-any": "error"},
						}},
					},
					Explicit: true,
				},
				AllowFiles:     []string{target},
				Format:         "jsonline",
				NoColor:        true,
				SingleThreaded: true,
			})
			gotFailure := code != 0 && strings.Contains(stdout, "@typescript-eslint/no-explicit-any")
			if gotFailure != test.wantFailure {
				t.Fatalf("plugin enforcement = %v, want %v: code=%d stdout=%q stderr=%q", gotFailure, test.wantFailure, code, stdout, stderr)
			}
		})
	}
}

func TestCLIPluginInitialTextMatchesSourceMedium(t *testing.T) {
	dir := t.TempDir()
	targetPath := tspath.NormalizePath(filepath.Join(dir, "index.ts"))
	content := "const value = 1;\n"
	if err := os.WriteFile(targetPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	configDirectory := tspath.NormalizePath(dir)
	baseArgs := lintArgs{
		ConfigCatalog: &discovery.ConfigCatalog{
			Configs: map[string]rslintconfig.RslintConfig{
				configDirectory: {{
					Files:   []string{"**/*.ts"},
					Plugins: []string{"external"},
					Rules:   rslintconfig.Rules{"external/check": "error"},
				}},
			},
			EslintPlugins: []rslintconfig.EslintPluginEntry{{
				Prefix:    "external",
				RuleNames: []string{"check"},
			}},
			Explicit: true,
		},
		AllowFiles:     []string{targetPath},
		Format:         "jsonline",
		NoColor:        true,
		SingleThreaded: true,
	}
	for _, test := range []struct {
		name string
		fs   vfs.FS
	}{
		{name: "production disk host"},
		{
			name: "injected filesystem",
			fs:   bundled.WrapFS(cachedvfs.From(osvfs.FS())),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			args := baseArgs
			args.FS = test.fs
			var request linter.EslintPluginLintRequest
			code, stdout, stderr := runLintCommandWithDispatcherForTest(
				t,
				dir,
				args,
				linter.EslintPluginDispatchFunc(func(_ context.Context, got linter.EslintPluginLintRequest) (*linter.EslintPluginLintResult, error) {
					request = got
					results := make([]linter.EslintPluginFileResult, len(got.Files))
					for index, file := range got.Files {
						results[index].FilePath = file.Path
					}
					return &linter.EslintPluginLintResult{Results: results}, nil
				}),
			)
			if code != 0 || len(request.Files) != 1 {
				t.Fatalf("CLI plugin request failed: code=%d request=%+v stdout=%q stderr=%q", code, request, stdout, stderr)
			}
			frame := request.Files[0].Frame
			if estree.SourceText(t, frame) != strings.TrimPrefix(content, "\ufeff") {
				t.Fatal("CLI frame did not freeze its filesystem generation")
			}
		})
	}
}

// --- shouldShortCircuitMachineOutput ---
//
// Locks two regressions:
//   1. `--type-check-only <dir>` returning exit 0 with no diagnostics
//      because Phase 1's LintedFileCount was always 0, tripping a
//      short-circuit meant for "user pointed at a nonexistent file"
//      (lint mode).
//   2. `--type-check <non-program-file.ts>` silently dropping Phase 2
//      diagnostics: lintedFileCount==0 (scope filtered out everything in
//      Phase 1) but Phase 2 ran program-wide and produced TS errors that
//      the short-circuit would have swallowed.
//
// Either type-check mode must never take the short-circuit.

func TestShouldShortCircuitMachineOutput_NotInTypeCheckOnly(t *testing.T) {
	// All combinations of scope/lintedFileCount must NOT short-circuit
	// when type-check-only is on, because Phase 2 may have output.
	cases := []struct {
		scopeRestricted bool
		lintedFileCount int32
	}{
		{false, 0},
		{false, 5},
		{true, 0},
		{true, 5},
	}
	for _, c := range cases {
		// typeCheckOnly=true with typeCheck=false is non-canonical (main()
		// sets typeCheck=true when typeCheckOnly is on), but the guard must
		// still hold on its own to avoid coupling.
		if shouldShortCircuitMachineOutput(true, false, c.scopeRestricted, c.lintedFileCount) {
			t.Errorf("type-check-only mode must never short-circuit (scope=%v lintedFiles=%d)", c.scopeRestricted, c.lintedFileCount)
		}
	}
}

func TestShouldShortCircuitMachineOutput_NotInTypeCheckMode(t *testing.T) {
	// --type-check (without --type-check-only): Phase 2 runs program-wide
	// regardless of Scope, so even lintedFileCount==0 + scopeRestricted is
	// not enough to drop diagnostics. Locks review-111 Issue 1.
	cases := []struct {
		scopeRestricted bool
		lintedFileCount int32
	}{
		{false, 0},
		{false, 5},
		{true, 0}, // <-- the previously-buggy case
		{true, 5},
	}
	for _, c := range cases {
		if shouldShortCircuitMachineOutput(false, true, c.scopeRestricted, c.lintedFileCount) {
			t.Errorf("--type-check mode must never short-circuit (scope=%v lintedFiles=%d)", c.scopeRestricted, c.lintedFileCount)
		}
	}
}

func TestShouldShortCircuitMachineOutput_LintModeShortCircuitsWhenEmpty(t *testing.T) {
	if !shouldShortCircuitMachineOutput(false, false, true, 0) {
		t.Error("lint mode with scope restriction and zero linted files should short-circuit")
	}
}

func TestShouldShortCircuitMachineOutput_LintModeKeepsRunningOtherwise(t *testing.T) {
	cases := []struct {
		name            string
		scopeRestricted bool
		lintedFileCount int32
	}{
		{"no scope, no files", false, 0},
		{"no scope, files present", false, 5},
		{"scope, files present", true, 5},
	}
	for _, c := range cases {
		if shouldShortCircuitMachineOutput(false, false, c.scopeRestricted, c.lintedFileCount) {
			t.Errorf("%s: lint mode must not short-circuit", c.name)
		}
	}
}

// --- allowFileWarning ---
//
// These tests check skip reasons and message formatting separately.
// CLI tests cover when the notices appear on stderr.

func TestFormatAllowFileWarning_NotFound(t *testing.T) {
	msg := formatAllowFileWarning(
		allowFileWarning{Path: "/work/missing.ts", Kind: allowFileNotFound},
		tspath.RootedDirectoryPathFromAbsolute("/work"),
		tspath.CaseSensitive,
	)
	if !strings.Contains(msg, "missing.ts") {
		t.Errorf("message should contain file name, got %q", msg)
	}
	if !strings.Contains(msg, "was not found") {
		t.Errorf("message should explain missing file, got %q", msg)
	}
	if !strings.Contains(msg, "skipping") {
		t.Errorf("message should say 'skipping' (lint-side semantics), got %q", msg)
	}
	if strings.HasSuffix(msg, "\n") {
		t.Errorf("message should NOT include trailing newline (caller adds it via Fprintln), got %q", msg)
	}
}

func TestFormatAllowFileWarning_Ignored(t *testing.T) {
	msg := formatAllowFileWarning(
		allowFileWarning{Path: "/work/src/x.ts", Kind: allowFileIgnored},
		tspath.RootedDirectoryPathFromAbsolute("/work"),
		tspath.CaseSensitive,
	)
	if !strings.Contains(msg, "src/x.ts") {
		t.Errorf("message should contain relative path, got %q", msg)
	}
	if !strings.Contains(msg, "ignored because of a matching ignore pattern") {
		t.Errorf("message should reference the ignore pattern, got %q", msg)
	}
}

func TestFormatAllowFileWarning_Unsupported(t *testing.T) {
	msg := formatAllowFileWarning(
		allowFileWarning{Path: "/work/docs/Project Notes.md", Kind: allowFileUnsupported},
		tspath.RootedDirectoryPathFromAbsolute("/work"),
		tspath.CaseSensitive,
	)
	if want := "warning: docs/Project Notes.md is an unsupported file type, skipping"; msg != want {
		t.Fatalf("got %q, want %q", msg, want)
	}
}

func TestFormatAllowFileWarning_EscapesControlCharacters(t *testing.T) {
	msg := formatAllowFileWarning(
		allowFileWarning{Path: "/work/docs/line\n\x1b[31m.md", Kind: allowFileUnsupported},
		tspath.RootedDirectoryPathFromAbsolute("/work"),
		tspath.CaseSensitive,
	)
	if want := `warning: "docs/line\n\x1b[31m.md" is an unsupported file type, skipping`; msg != want {
		t.Fatalf("got %q, want %q", msg, want)
	}
}

func TestFormatAllowFileWarning_UnknownKindIsEmpty(t *testing.T) {
	// Defensive: future Kind enum additions shouldn't crash callers if
	// formatter isn't updated. Empty string is the agreed sentinel.
	msg := formatAllowFileWarning(allowFileWarning{Path: "/x.ts", Kind: allowFileWarningKind(99)}, "", tspath.CaseInsensitive)
	if msg != "" {
		t.Errorf("unknown kind should produce empty message, got %q", msg)
	}
}

func TestCollectAllowFileWarnings_EmptyReturnsNil(t *testing.T) {
	// No outcomes → no work, no warnings. Important so callers can rely
	// on a non-nil result implying actual user-specified files.
	got := collectAllowFileWarnings(nil)
	if got != nil {
		t.Errorf("nil outcomes should produce nil, got %+v", got)
	}
	got = collectAllowFileWarnings([]target.ExplicitFileOutcome{})
	if got != nil {
		t.Errorf("empty outcomes should still produce nil, got %+v", got)
	}
}

func explicitFileWarningsForTest(
	t *testing.T,
	request target.Request,
) []allowFileWarning {
	t.Helper()
	request.SingleThreaded = true
	plan, err := target.Resolve(withGitPolicyForTest(request))
	if err != nil {
		t.Fatalf("target.Resolve: %v", err)
	}
	return collectAllowFileWarnings(plan.ExplicitFileOutcomes)
}

func TestCollectAllowFileWarnings_NoWarningForFilesScopeMiss(t *testing.T) {
	program := createTestProgram(t, map[string]string{
		"src/app.ts": "const value = 1;",
	})
	targetPath := findProgramFileForTest(t, program, "src/app.ts")
	configDir := tspath.GetDirectoryPath(tspath.GetDirectoryPath(targetPath))

	warnings := explicitFileWarningsForTest(t, target.Request{
		Files: rslintconfig.ResolveFileIdentities([]string{targetPath}, osvfs.FS()), Config: rslintconfig.RslintConfig{
			{Files: []string{"**/*.js"}, Rules: rslintconfig.Rules{"no-console": "error"}},
		},
		ConfigDirectory: configDir,
		ScanRoot:        configDir,
		FS:              osvfs.FS(),
	})
	if len(warnings) != 0 {
		t.Fatalf("files scope miss should not emit warning, got %+v", warnings)
	}
}

func TestCollectAllowFileWarnings_NoWarningForExistingFile(t *testing.T) {
	targetPath := filepath.Join(t.TempDir(), "outside.ts")
	if err := os.WriteFile(targetPath, []byte("const outside = 1;\n"), 0o644); err != nil {
		t.Fatalf("write outside target: %v", err)
	}
	targetPath = tspath.NormalizePath(targetPath)

	warnings := explicitFileWarningsForTest(t, target.Request{
		Files: rslintconfig.ResolveFileIdentities([]string{targetPath}, osvfs.FS()), Config: rslintconfig.RslintConfig{
			{Rules: rslintconfig.Rules{"no-console": "error"}},
		},
		ConfigDirectory: tspath.GetDirectoryPath(targetPath),
		ScanRoot:        tspath.GetDirectoryPath(targetPath),
		FS:              osvfs.FS(),
	})
	if len(warnings) != 0 {
		t.Fatalf("existing files should not produce warnings, got %+v", warnings)
	}
}

func TestCollectAllowFileWarnings_MissingFileWarns(t *testing.T) {
	targetPath := tspath.NormalizePath(filepath.Join(t.TempDir(), "missing.ts"))
	warnings := explicitFileWarningsForTest(t, target.Request{
		Files: rslintconfig.ResolveFileIdentities([]string{targetPath}, osvfs.FS()), Config: rslintconfig.RslintConfig{
			{Rules: rslintconfig.Rules{"no-console": "error"}},
		},
		ConfigDirectory: tspath.GetDirectoryPath(targetPath),
		ScanRoot:        tspath.GetDirectoryPath(targetPath),
		FS:              osvfs.FS(),
	})
	if len(warnings) != 1 {
		t.Fatalf("expected one missing-file warning, got %+v", warnings)
	}
	if warnings[0].Kind != allowFileNotFound {
		t.Fatalf("expected allowFileNotFound, got %+v", warnings[0])
	}
}

func TestCollectAllowFileWarnings_GlobalIgnoreStillWarns(t *testing.T) {
	program := createTestProgram(t, map[string]string{
		"src/app.ts": "const value = 1;",
	})
	targetPath := findProgramFileForTest(t, program, "src/app.ts")
	configDir := tspath.GetDirectoryPath(tspath.GetDirectoryPath(targetPath))

	warnings := explicitFileWarningsForTest(t, target.Request{
		Files: rslintconfig.ResolveFileIdentities([]string{targetPath}, osvfs.FS()), Config: rslintconfig.RslintConfig{
			{Ignores: []string{"src/**"}},
			{Rules: rslintconfig.Rules{"no-console": "error"}},
		},
		ConfigDirectory: configDir,
		ScanRoot:        configDir,
		FS:              osvfs.FS(),
	})
	if len(warnings) != 1 {
		t.Fatalf("expected one warning, got %+v", warnings)
	}
	if warnings[0].Kind != allowFileIgnored {
		t.Fatalf("expected allowFileIgnored, got %+v", warnings[0])
	}
}

func TestCollectAllowFileWarnings_DefaultExcludedFileWarns(t *testing.T) {
	dir := t.TempDir()
	targetPath := tspath.NormalizePath(filepath.Join(dir, "node_modules/pkg/a.ts"))
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		t.Fatalf("mkdir target dir: %v", err)
	}
	if err := os.WriteFile(targetPath, []byte("const value = 1;\n"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}

	warnings := explicitFileWarningsForTest(t, target.Request{
		Files: rslintconfig.ResolveFileIdentities([]string{targetPath}, osvfs.FS()), Config: rslintconfig.RslintConfig{
			{Rules: rslintconfig.Rules{"no-console": "error"}},
		},
		ConfigDirectory: tspath.NormalizePath(dir),
		ScanRoot:        tspath.NormalizePath(dir),
		FS:              osvfs.FS(),
	})
	if len(warnings) != 1 {
		t.Fatalf("expected one warning, got %+v", warnings)
	}
	if warnings[0].Kind != allowFileIgnored {
		t.Fatalf("expected allowFileIgnored, got %+v", warnings[0])
	}
}

func TestCollectAllowFileWarningsUsesScanRootBeforeConfigProjection(t *testing.T) {
	root := t.TempDir()
	scanRoot := tspath.NormalizePath(filepath.Join(root, "workspace"))
	configDir := tspath.NormalizePath(filepath.Join(root, "physical", "package"))
	aliasDir := tspath.CombinePaths(scanRoot, "node_modules", "package")
	for _, directory := range []string{scanRoot, configDir, tspath.GetDirectoryPath(aliasDir)} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	physicalTarget := tspath.CombinePaths(configDir, "index.ts")
	if err := os.WriteFile(physicalTarget, []byte("export {};\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(configDir, aliasDir); err != nil {
		t.Skipf("directory symlink unavailable: %v", err)
	}
	aliasTarget := tspath.CombinePaths(aliasDir, "index.ts")

	warnings := explicitFileWarningsForTest(t, target.Request{
		Files: rslintconfig.ResolveFileIdentities([]string{aliasTarget}, osvfs.FS()), Config: rslintconfig.RslintConfig{{Rules: rslintconfig.Rules{"no-console": "error"}}},
		ConfigDirectory: configDir,
		ScanRoot:        scanRoot,
		FS:              osvfs.FS(),
	})
	if len(warnings) != 1 || warnings[0].Kind != allowFileIgnored {
		t.Fatalf("scan-root default exclusion was lost in warning recomputation: %+v", warnings)
	}
}

func TestCollectAllowFileWarningsPreservesGitignoreTargetIdentity(t *testing.T) {
	root := t.TempDir()
	scanRoot := tspath.NormalizePath(filepath.Join(root, "workspace"))
	configDir := tspath.NormalizePath(filepath.Join(root, "physical", "package"))
	physicalSourceDir := tspath.CombinePaths(configDir, "src")
	aliasSourceDir := tspath.CombinePaths(scanRoot, "linked-src")
	for _, directory := range []string{scanRoot, physicalSourceDir} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(physicalSourceDir, aliasSourceDir); err != nil {
		t.Skipf("directory symlink unavailable: %v", err)
	}
	aliasTarget := tspath.CombinePaths(aliasSourceDir, "ignored.ts")
	if err := os.WriteFile(aliasTarget, []byte("export {};\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(scanRoot, ".gitignore"),
		[]byte("linked-src/ignored.ts\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	effective := rslintconfig.RslintConfig{{Rules: rslintconfig.Rules{"no-console": "error"}}}
	if err := os.WriteFile(filepath.Join(physicalSourceDir, ".gitignore"), []byte("ignored.ts\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	warnings := explicitFileWarningsForTest(t, target.Request{
		Files: rslintconfig.ResolveFileIdentities([]string{aliasTarget}, osvfs.FS()), Config: effective,
		ConfigDirectory: configDir,
		ScanRoot:        scanRoot,
		FS:              osvfs.FS(),
	})
	if len(warnings) != 1 || warnings[0].Kind != allowFileIgnored {
		t.Fatalf("Git-ignore target identity was lost in warning recomputation: %+v", warnings)
	}
}

func TestCollectAllowFileWarnings_KeepsLexicalConfigOwnersSeparate(t *testing.T) {
	root := t.TempDir()
	sharedDir := filepath.Join(root, "shared")
	ownerA := filepath.Join(root, "a")
	ownerB := filepath.Join(root, "b")
	for _, dir := range []string{sharedDir, ownerA, ownerB} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	if err := os.WriteFile(filepath.Join(sharedDir, "index.ts"), []byte("export {};\n"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	for _, owner := range []string{ownerA, ownerB} {
		if err := os.Symlink(sharedDir, filepath.Join(owner, "link")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
	}

	ownerA = tspath.NormalizePath(ownerA)
	ownerB = tspath.NormalizePath(ownerB)
	targetA := tspath.ResolvePath(ownerA, "link/index.ts")
	targetB := tspath.ResolvePath(ownerB, "link/index.ts")
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	warnings := explicitFileWarningsForTest(t, target.Request{
		Files: rslintconfig.ResolveFileIdentities([]string{targetA, targetB}, fsys), ConfigMap: map[string]rslintconfig.RslintConfig{
			ownerA: {{Ignores: []string{"link/**"}}},
			ownerB: {{}},
		},
		ConfigDirectory: root,
		ScanRoot:        root,
		FS:              fsys,
	})
	if len(warnings) != 1 || warnings[0].Path != targetA || warnings[0].Kind != allowFileIgnored {
		t.Fatalf("expected only the target owned by config A to be ignored, got %+v", warnings)
	}
}

func TestCollectAllowFileWarnings_UnsupportedPriority(t *testing.T) {
	warnings := collectAllowFileWarnings([]target.ExplicitFileOutcome{
		{Path: "/ignored.md", Ignored: true, Exists: true},
		{Path: "/ignored-missing.md", Ignored: true},
		{Path: "/missing.md"},
		{Path: "/README.md", Exists: true},
		{Path: "/Makefile", Exists: true},
		{Path: "/APP.TS", Exists: true, Supported: true},
	})
	want := []allowFileWarning{
		{Path: "/ignored.md", Kind: allowFileIgnored},
		{Path: "/ignored-missing.md", Kind: allowFileIgnored},
		{Path: "/missing.md", Kind: allowFileNotFound},
		{Path: "/README.md", Kind: allowFileUnsupported},
		{Path: "/Makefile", Kind: allowFileUnsupported},
	}
	if !slices.Equal(warnings, want) {
		t.Fatalf("warnings = %+v, want %+v", warnings, want)
	}
}

func TestCLIRuleOverlayDoesNotAlterTargetDiscovery(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	write("a.ts", "debugger;\n")
	write("b.js", "debugger;\n")

	baseConfig := rslintconfig.RslintConfig{{
		Files: []string{"**/*.ts"},
		Rules: rslintconfig.Rules{"no-debugger": "off"},
	}}
	targetConfig := append(rslintconfig.RslintConfig(nil), baseConfig...)
	cliEntry, err := rslintconfig.BuildCLIRuleEntry([]string{"no-debugger: error"})
	if err != nil {
		t.Fatalf("BuildCLIRuleEntry: %v", err)
	}
	activeConfig := append(append(rslintconfig.RslintConfig(nil), baseConfig...), *cliEntry)

	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	programSession := loader.NewSession(fs)
	programSet, err := programSession.BuildProjects(loader.ProjectBuildRequest{
		Configs:        map[string]rslintconfig.RslintConfig{dir: activeConfig},
		Scope:          loader.AllDeclared,
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("BuildProject: %v", err)
	}
	targetPlan, err := target.Resolve(withGitPolicyForTest(target.Request{
		Config:          targetConfig,
		ConfigDirectory: dir,
		ScanRoot:        dir,
		FS:              fs,
		Directories:     rslintconfig.ResolveDirectoryIdentities([]string{tspath.NormalizePath(dir)}, fs),
		SingleThreaded:  true,
	}))
	if err != nil {
		t.Fatalf("target.Resolve: %v", err)
	}
	binding, err := programSession.LoadAPI(programSet, targetPlan, dir, true)
	if err != nil {
		t.Fatalf("LoadAPI: %v", err)
	}
	targetsByProgram := binding.TargetsByProgram
	targetFiles := make([]string, 0, len(targetPlan.Files))
	for _, target := range targetPlan.Files {
		targetFiles = append(targetFiles, target.Path)
	}
	if len(targetFiles) != 2 || !strings.HasSuffix(targetFiles[0], "/a.ts") || !strings.HasSuffix(targetFiles[1], "/b.js") {
		t.Fatalf("target discovery should retain the default baseline despite --rule overlay, got %v", targetFiles)
	}

	fileConfigResolver := configLint.NewResolver(configLint.ResolverOptions{
		Config:                              activeConfig,
		ConfigDirectory:                     dir,
		Catalog:                             rules.All(),
		TargetsBySourcePath:                 binding.LintTargetBySourcePath,
		SourceMappingsIncludeCanonicalPaths: true,
		PathSpaces:                          targetPlan.PathSpaces(),
		GitPolicy:                           targetPlan.GitPolicy(),
		FS:                                  fs,
	})
	var diagnostics []rule.RuleDiagnostic
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         binding.Programs,
		TargetsByProgram: targetsByProgram,
		SingleThreaded:   true,
		GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
			return fileConfigResolver.EnabledRulesForSourcePath(sf.FileName().AsString())
		},
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan: %v", err)
	}
	_, err = linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAll,
			Report: func(d rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, d)
			},
		},
	})
	if err != nil {
		t.Fatalf("RunLinter: %v", err)
	}
	if len(diagnostics) != 2 {
		t.Fatalf("expected no-debugger diagnostics on both baseline targets, got %+v", diagnostics)
	}
	diagnosticFiles := []string{diagnostics[0].FilePath, diagnostics[1].FilePath}
	sort.Strings(diagnosticFiles)
	if !strings.HasSuffix(diagnosticFiles[0], "/a.ts") || !strings.HasSuffix(diagnosticFiles[1], "/b.js") {
		t.Fatalf("expected diagnostics on a.ts and b.js, got %+v", diagnostics)
	}
}

func TestLintModesKeepDeclaredTypeCheckWhenAllTargetsAreIgnored(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "ignored.ts")
	entries := rslintconfig.RslintConfig{
		{Ignores: []string{"ignored.ts"}},
		{
			LanguageOptions: &rslintconfig.LanguageOptions{
				ParserOptions: &rslintconfig.ParserOptions{
					Project: rslintconfig.ProjectPaths{"./missing.json"},
				},
			},
			Rules: rslintconfig.Rules{"no-debugger": "error"},
		},
	}
	// Deliberately malformed fixture: a global ignore removes it before Program
	// creation and syntax diagnostics, rather than treating parse failure as an
	// implicit ignore.
	if err := os.WriteFile(target, []byte("const = ;\n"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}

	for _, mode := range []string{"lint", "type-check", "type-check-only"} {
		t.Run(mode, func(t *testing.T) {
			code, stdout, stderr := runLintCommandForTest(t, dir, lintArgs{
				ConfigCatalog:  explicitConfigCatalogForTest(dir, entries),
				Format:         "default",
				AllowFiles:     []string{tspath.NormalizePath(target)},
				SingleThreaded: true,
				TypeCheck:      mode != "lint",
				TypeCheckOnly:  mode == "type-check-only",
			})
			if mode == "lint" {
				if code != 0 || strings.Contains(stdout+stderr, "missing.json") {
					t.Fatalf("lint resolved an inactive project: code=%d stdout=%s stderr=%s", code, stdout, stderr)
				}
			} else if code != 1 || !strings.Contains(stdout+stderr, "missing.json") {
				t.Fatalf("%s skipped a declared project: code=%d stdout=%s stderr=%s", mode, code, stdout, stderr)
			}
		})
	}
}

func TestCLIExplicitConfigNoArgsScopesToInvocationCWD(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	workspaceDir := filepath.Join(root, "workspace")
	for _, directory := range []string{configDir, workspaceDir} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", directory, err)
		}
	}
	write := func(base, name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(base, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	write(configDir, "config-only.js", "debugger;\n")
	write(workspaceDir, "workspace.js", "debugger;\n")

	code, stdout, stderr := runLintCommandForTest(t, workspaceDir, lintArgs{
		ConfigCatalog: explicitConfigCatalogForTest(configDir, rslintconfig.RslintConfig{{
			Files: []string{"../workspace/*.js"},
			Rules: rslintconfig.Rules{"no-debugger": "error"},
		}}),
		Format:         "jsonline",
		NoColor:        true,
		SingleThreaded: true,
	})
	if code != 1 {
		t.Fatalf("expected no-debugger to fail on workspace.js, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, `"filePath":"workspace.js"`) {
		t.Fatalf("expected workspace.js diagnostic relative to invocation cwd, stdout=%q stderr=%q", stdout, stderr)
	}
	if strings.Contains(stdout, "config-only.js") {
		t.Fatalf("explicit --config must not widen no-args scope to config dir, stdout=%q", stdout)
	}
}

func TestCLIExplicitExternalConfigSkipsDefaultExcludedWorkingDirectory(t *testing.T) {
	root := t.TempDir()
	workingDirectory := filepath.Join(root, "node_modules", "pkg")
	if err := os.MkdirAll(workingDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workingDirectory, "index.js"), []byte("debugger;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name      string
		allowDirs []string
	}{
		{name: "implicit cwd"},
		{name: "explicit cwd", allowDirs: []string{tspath.NormalizePath(workingDirectory)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			code, stdout, stderr := runLintCommandForTest(t, workingDirectory, lintArgs{
				ConfigCatalog: explicitConfigCatalogForTest(root, rslintconfig.RslintConfig{{
					Rules: rslintconfig.Rules{"no-debugger": "error"},
				}}),
				AllowDirs:      test.allowDirs,
				Format:         "jsonline",
				NoColor:        true,
				SingleThreaded: true,
			})
			if code != 0 || stdout != "" {
				t.Fatalf("default-excluded cwd was linted: code=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
		})
	}
}

func TestCLIExplicitFileOutsideFilesCountsWithNoRules(t *testing.T) {
	dir := t.TempDir()
	explicit := tspath.NormalizePath(filepath.Join(dir, "explicit.js"))
	if err := os.WriteFile(explicit, []byte("debugger;\n"), 0o644); err != nil {
		t.Fatalf("write explicit file: %v", err)
	}

	code, stdout, stderr := runLintCommandForTest(t, dir, lintArgs{
		ConfigCatalog: explicitConfigCatalogForTest(dir, rslintconfig.RslintConfig{{
			Files: []string{"**/*.ts"},
			Rules: rslintconfig.Rules{"no-debugger": "error"},
		}}),
		Format:         "default",
		NoColor:        true,
		SingleThreaded: true,
		AllowFiles:     []string{explicit},
	})
	if code != 0 {
		t.Fatalf("expected explicit files-scope miss to exit cleanly, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "(1 file, 0 rules, 1 thread)") {
		t.Fatalf("expected the explicit file to be counted with zero matching rules, stdout=%q stderr=%q", stdout, stderr)
	}
	if strings.Contains(stdout, "no-debugger") {
		t.Fatalf("files-scope miss must not run no-debugger, stdout=%q", stdout)
	}
	if strings.Contains(stderr, "explicit.js") {
		t.Fatalf("files-scope miss must not be reported as skipped, stderr=%q", stderr)
	}
}

func TestCLIExplicitMalformedFileOutsideFilesReportsSyntaxDiagnostic(t *testing.T) {
	dir := t.TempDir()
	explicit := tspath.NormalizePath(filepath.Join(dir, "explicit.js"))
	if err := os.WriteFile(explicit, []byte("debugger;\nconst = ;\n"), 0o644); err != nil {
		t.Fatalf("write explicit file: %v", err)
	}

	code, stdout, stderr := runLintCommandForTest(t, dir, lintArgs{
		ConfigCatalog: explicitConfigCatalogForTest(dir, rslintconfig.RslintConfig{{
			Files: []string{"**/*.ts"},
			Rules: rslintconfig.Rules{"no-debugger": "error"},
		}}),
		Format:         "default",
		NoColor:        true,
		SingleThreaded: true,
		AllowFiles:     []string{explicit},
	})
	if code != 1 {
		t.Fatalf("expected malformed explicit target to exit 1, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "(1 file, 0 rules, 1 thread)") {
		t.Fatalf("expected the explicit file to be counted with zero matching rules, stdout=%q stderr=%q", stdout, stderr)
	}
	if !strings.Contains(stdout, "TypeScript(TS1134)") {
		t.Fatalf("selected zero-rule target must surface syntax diagnostics, stdout=%q stderr=%q", stdout, stderr)
	}
	if strings.Contains(stdout, "no-debugger") {
		t.Fatalf("files-scope miss must not run no-debugger, stdout=%q", stdout)
	}
	if strings.Contains(stderr, "explicit.js") {
		t.Fatalf("files-scope miss must not be reported as skipped, stderr=%q", stderr)
	}
}

func TestCLIExplicitMalformedFileWithRuleOverlayReportsSyntaxDiagnostic(t *testing.T) {
	dir := t.TempDir()
	explicit := tspath.NormalizePath(filepath.Join(dir, "explicit.js"))
	if err := os.WriteFile(explicit, []byte("const = ;\n"), 0o644); err != nil {
		t.Fatalf("write explicit file: %v", err)
	}

	code, stdout, stderr := runLintCommandForTest(t, dir, lintArgs{
		ConfigCatalog: explicitConfigCatalogForTest(dir, rslintconfig.RslintConfig{{
			Files: []string{"**/*.ts"},
			Rules: rslintconfig.Rules{},
		}}),
		Format:         "default",
		NoColor:        true,
		SingleThreaded: true,
		AllowFiles:     []string{explicit},
		RuleFlags:      []string{"no-debugger:error"},
	})
	if code != 1 {
		t.Fatalf("expected syntax diagnostic to fail, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "TypeScript(TS") || !strings.Contains(stdout, "explicit.js") {
		t.Fatalf("expected syntax diagnostic for explicit.js, stdout=%q stderr=%q", stdout, stderr)
	}
	if strings.Contains(stdout, "no-debugger") {
		t.Fatalf("rules must not run when parsing fails, stdout=%q stderr=%q", stdout, stderr)
	}
}

func findProgramFileForTest(t *testing.T, program *compiler.Program, suffix string) string {
	t.Helper()
	normalizedSuffix := strings.ReplaceAll(suffix, "\\", "/")
	for _, sf := range program.GetSourceFiles() {
		name := sf.FileName().AsString()
		if strings.HasSuffix(name, normalizedSuffix) {
			return name
		}
	}
	t.Fatalf("program file with suffix %q not found", suffix)
	return ""
}

// TestGitlabReportState_EmptyProducesEmptyArray verifies a run with no
// diagnostics still produces a valid (empty) JSON array, not an empty file.
func TestGitlabReportState_EmptyProducesEmptyArray(t *testing.T) {
	var buf bytes.Buffer
	report, err := assembleLintReport(lintReportInput{Mode: output.ModeLint, MaxWarnings: -1})
	if err != nil {
		t.Fatalf("assemble empty GitLab report: %v", err)
	}
	if err := output.Render(&buf, report, output.Options{Format: output.FormatGitLab}); err != nil {
		t.Fatalf("render empty GitLab report: %v", err)
	}

	if got := buf.String(); got != "[]\n" {
		t.Errorf("expected %q, got %q", "[]\n", got)
	}
}

// TestPrintDiagnosticGitLab verifies the gitlab format emits a single valid
// JSON array with the fields GitLab's Code Quality report requires:
// https://docs.gitlab.com/ci/testing/code_quality/
func TestPrintDiagnosticGitLab(t *testing.T) {
	source := "const unused = 42;\n"
	startOffset := strings.Index(source, "unused")
	diagWarning, currentDir := createTestDiagnostic(t, source, startOffset, startOffset+len("unused"))
	diagWarning.Severity = rule.SeverityWarning
	diagWarning.RuleName = "no-unused-vars"
	diagWarning.Message = rule.RuleMessage{Id: "test", Description: "'unused' is never read."}

	diagError, _ := createTestDiagnostic(t, source, 0, len("const"))
	diagError.Severity = rule.SeverityError
	diagError.RuleName = "prefer-const"
	diagError.Message = rule.RuleMessage{Id: "test", Description: "Use const."}

	var buf bytes.Buffer
	report, err := assembleLintReport(lintReportInput{
		Mode:        output.ModeLint,
		Diagnostics: []rule.RuleDiagnostic{diagWarning, diagError},
		MaxWarnings: -1,
	})
	if err != nil {
		t.Fatalf("assemble GitLab report: %v", err)
	}
	if err := output.Render(&buf, report, output.Options{
		Format:           output.FormatGitLab,
		CurrentDirectory: currentDir,
		CaseSensitivity:  tspath.CaseSensitive,
	}); err != nil {
		t.Fatalf("render GitLab report: %v", err)
	}

	var issues []struct {
		Description string `json:"description"`
		CheckName   string `json:"check_name"`
		Fingerprint string `json:"fingerprint"`
		Severity    string `json:"severity"`
		Location    struct {
			Path  string `json:"path"`
			Lines struct {
				Begin int `json:"begin"`
				End   int `json:"end"`
			} `json:"lines"`
			Positions struct {
				Begin struct {
					Line   int `json:"line"`
					Column int `json:"column"`
				} `json:"begin"`
				End struct {
					Line   int `json:"line"`
					Column int `json:"column"`
				} `json:"end"`
			} `json:"positions"`
		} `json:"location"`
	}
	if err := json.Unmarshal(buf.Bytes(), &issues); err != nil {
		t.Fatalf("output is not a valid JSON array: %v\noutput: %s", err, buf.String())
	}
	if len(issues) != 2 {
		t.Fatalf("expected 2 issues, got %d", len(issues))
	}

	if issues[0].Severity != "minor" {
		t.Errorf("warning should map to severity 'minor', got %q", issues[0].Severity)
	}
	if issues[1].Severity != "major" {
		t.Errorf("error should map to severity 'major', got %q", issues[1].Severity)
	}
	if issues[0].CheckName != "no-unused-vars" {
		t.Errorf("unexpected check_name: %q", issues[0].CheckName)
	}
	if issues[0].Location.Path != "index.ts" {
		t.Errorf("expected relative path 'index.ts', got %q", issues[0].Location.Path)
	}
	if issues[0].Fingerprint == "" || issues[0].Fingerprint == issues[1].Fingerprint {
		t.Errorf("each issue should have a distinct, non-empty fingerprint, got %q and %q", issues[0].Fingerprint, issues[1].Fingerprint)
	}
	if issues[0].Location.Positions.Begin.Line != 1 {
		t.Errorf("expected 1-based line number, got %d", issues[0].Location.Positions.Begin.Line)
	}
}

func TestDeduplicateTypeScriptDiagnosticsAcrossPathAliases(t *testing.T) {
	dir := t.TempDir()
	realPath := filepath.Join(dir, "real.ts")
	aliasPath := filepath.Join(dir, "alias.ts")
	if err := os.WriteFile(realPath, []byte("let value: = 1;\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realPath, aliasPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	base := rule.RuleDiagnostic{
		RuleName: "TypeScript(TS1110)",
		Origin:   rule.DiagnosticOriginTypeScript,
		Range:    core.NewTextRange(11, 11),
		Message:  rule.RuleMessage{Description: "Type expected."},
	}
	realDiagnostic := base
	realDiagnostic.FilePath = realPath
	aliasDiagnostic := base
	aliasDiagnostic.FilePath = aliasPath
	nonTypeScriptA := base
	nonTypeScriptA.RuleName = "some-rule"
	nonTypeScriptA.Origin = rule.DiagnosticOriginLint
	nonTypeScriptA.FilePath = realPath
	nonTypeScriptB := nonTypeScriptA
	nonTypeScriptB.FilePath = aliasPath

	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	for name, diagnostics := range map[string][]rule.RuleDiagnostic{
		"real-first":  {realDiagnostic, aliasDiagnostic, nonTypeScriptA, nonTypeScriptB},
		"alias-first": {aliasDiagnostic, realDiagnostic, nonTypeScriptA, nonTypeScriptB},
	} {
		t.Run(name, func(t *testing.T) {
			got := deduplicateTypeScriptDiagnostics(diagnostics, fsys)
			if len(got) != 3 {
				t.Fatalf("expected one TypeScript diagnostic and both rule diagnostics, got %d: %+v", len(got), got)
			}
			if got[0].FilePath != aliasPath {
				t.Fatalf("expected deterministic lexical alias survivor %q, got %q", aliasPath, got[0].FilePath)
			}
		})
	}
}

func TestDeduplicateTypeScriptDiagnosticsPrefersCallerTarget(t *testing.T) {
	dir := t.TempDir()
	realPath := filepath.Join(dir, "z-real.ts")
	aliasPath := filepath.Join(dir, "a-alias.ts")
	if err := os.WriteFile(realPath, []byte("let value: = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realPath, aliasPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	base := rule.RuleDiagnostic{
		RuleName: "TypeScript(TS1110)",
		Origin:   rule.DiagnosticOriginTypeScript,
		Range:    core.NewTextRange(11, 11),
		Message:  rule.RuleMessage{Description: "Type expected."},
	}
	realDiagnostic := base
	realDiagnostic.FilePath = realPath
	aliasDiagnostic := base
	aliasDiagnostic.FilePath = aliasPath
	fsys := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	preferred := map[string]string{canonicalFilesystemPathID(realPath, fsys): realPath}

	got := deduplicateTypeScriptDiagnostics([]rule.RuleDiagnostic{aliasDiagnostic, realDiagnostic}, fsys, preferred)
	if len(got) != 1 || got[0].FilePath != realPath {
		t.Fatalf("expected caller-selected target %q to win over lexical alias, got %+v", realPath, got)
	}
	single := deduplicateTypeScriptDiagnostics([]rule.RuleDiagnostic{aliasDiagnostic}, fsys, preferred)
	if single[0].FilePath != realPath {
		t.Fatalf("expected a single aliased diagnostic to use caller target %q, got %+v", realPath, single)
	}
}

type countingRealpathFS struct {
	vfs.FS
	calls int
}

func (fs *countingRealpathFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	fs.calls++
	return fs.FS.Realpath(path)
}

func TestDeduplicateTypeScriptDiagnosticsZeroTSFastPathAndCache(t *testing.T) {
	dir := t.TempDir()
	realPath := filepath.Join(dir, "z-real.ts")
	aliasPath := filepath.Join(dir, "a-alias.ts")
	if err := os.WriteFile(realPath, []byte("const x: number = 'a';\nconst y: number = 'b';\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realPath, aliasPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	t.Run("zero TS diagnostics fast path", func(t *testing.T) {
		lintDiags := []rule.RuleDiagnostic{
			{RuleName: "no-console", Origin: rule.DiagnosticOriginLint, FilePath: realPath},
			{RuleName: "plugin-err", Origin: rule.DiagnosticOriginPluginFailure, FilePath: aliasPath},
		}
		if hasTypeScriptDiagnostics(lintDiags) {
			t.Fatal("hasTypeScriptDiagnostics = true for lint-only diagnostics")
		}
		countingFS := &countingRealpathFS{FS: osvfs.FS()}
		allocs := testing.AllocsPerRun(50, func() {
			got := deduplicateTypeScriptDiagnostics(lintDiags, countingFS)
			if len(got) != 2 || got[0].RuleName != "no-console" || got[1].RuleName != "plugin-err" {
				t.Fatalf("unexpected lint-only result: %+v", got)
			}
		})
		if allocs != 0 {
			t.Fatalf("zero-TS fast path allocated %v times, want 0", allocs)
		}
		if countingFS.calls != 0 {
			t.Fatalf("zero-TS fast path called Realpath %d times, want 0", countingFS.calls)
		}
	})

	t.Run("single TS diagnostic among lint diagnostics", func(t *testing.T) {
		countingFS := &countingRealpathFS{FS: osvfs.FS()}
		preferred := map[string]string{canonicalFilesystemPathID(realPath, osvfs.FS()): realPath}
		diags := []rule.RuleDiagnostic{
			{RuleName: "lint-before", Origin: rule.DiagnosticOriginLint, FilePath: aliasPath},
			{RuleName: "TypeScript(TS2322)", Origin: rule.DiagnosticOriginTypeScript, FilePath: aliasPath, Range: core.NewTextRange(6, 7), Message: rule.RuleMessage{Description: "err"}},
			{RuleName: "lint-after", Origin: rule.DiagnosticOriginLint, FilePath: realPath},
		}
		if !hasTypeScriptDiagnostics(diags) {
			t.Fatal("hasTypeScriptDiagnostics = false when TS diagnostic is present")
		}
		got := deduplicateTypeScriptDiagnostics(diags, countingFS, preferred)
		if len(got) != 3 || got[0].RuleName != "lint-before" || got[1].FilePath != realPath || got[2].RuleName != "lint-after" {
			t.Fatalf("single-TS result = %+v", got)
		}
		if countingFS.calls != 1 {
			t.Fatalf("single-TS path called Realpath %d times, want 1", countingFS.calls)
		}
	})

	t.Run("multiple TS diagnostics cache Realpath per unique path and preserve lint order", func(t *testing.T) {
		countingFS := &countingRealpathFS{FS: osvfs.FS()}
		preferred := map[string]string{canonicalFilesystemPathID(realPath, osvfs.FS()): realPath}
		diags := []rule.RuleDiagnostic{
			{RuleName: "lint-0", Origin: rule.DiagnosticOriginLint, FilePath: realPath},
			{RuleName: "TypeScript(TS2322)", Origin: rule.DiagnosticOriginTypeScript, FilePath: aliasPath, Range: core.NewTextRange(6, 7), Message: rule.RuleMessage{Description: "err1"}},
			{RuleName: "TypeScript(TS2322)", Origin: rule.DiagnosticOriginTypeScript, FilePath: realPath, Range: core.NewTextRange(6, 7), Message: rule.RuleMessage{Description: "err1"}},
			{RuleName: "lint-1", Origin: rule.DiagnosticOriginLint, FilePath: aliasPath},
			{RuleName: "TypeScript(TS2322)", Origin: rule.DiagnosticOriginTypeScript, FilePath: aliasPath, Range: core.NewTextRange(29, 30), Message: rule.RuleMessage{Description: "err2"}},
			{RuleName: "TypeScript(TS2322)", Origin: rule.DiagnosticOriginTypeScript, FilePath: realPath, Range: core.NewTextRange(29, 30), Message: rule.RuleMessage{Description: "err2"}},
			{RuleName: "lint-2", Origin: rule.DiagnosticOriginLint, FilePath: realPath},
		}
		got := deduplicateTypeScriptDiagnostics(diags, countingFS, preferred)
		if len(got) != 5 {
			t.Fatalf("expected 5 diagnostics (3 lint + 2 unique TS), got %d: %+v", len(got), got)
		}
		if got[0].RuleName != "lint-0" ||
			got[1].Origin != rule.DiagnosticOriginTypeScript || got[1].FilePath != realPath || got[1].Message.Description != "err1" ||
			got[2].RuleName != "lint-1" ||
			got[3].Origin != rule.DiagnosticOriginTypeScript || got[3].FilePath != realPath || got[3].Message.Description != "err2" ||
			got[4].RuleName != "lint-2" {
			t.Fatalf("unexpected deduped order/targets: %+v", got)
		}
		// 4 TS diagnostics across 2 unique paths -> at most 2 Realpath lookups.
		if countingFS.calls != 2 {
			t.Fatalf("Realpath calls = %d, want 2 (cached per unique FilePath)", countingFS.calls)
		}
	})
}

func TestCLIFinalChangeCommitterValidatesCompleteDeltaBeforeWriting(t *testing.T) {
	directoryPath := t.TempDir()
	filePath := filepath.Join(directoryPath, "untouched.ts")
	if err := os.WriteFile(filePath, []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	committer := newCLIFinalChangeCommitter([]target.File{
		{PathIdentity: rslintconfig.FreezeFileIdentity(directoryPath, osvfs.FS())},
		{PathIdentity: rslintconfig.FreezeFileIdentity(filePath, osvfs.FS())},
	})

	result, err := committer.CommitFinalChanges(context.Background(), []linter.FileChange{
		{Path: directoryPath, Before: "a", After: "b", AppliedDiagnostics: 1},
		{Path: filePath, Before: "a", After: "b", AppliedDiagnostics: 1},
	})
	if err == nil {
		t.Fatal("expected a write error")
	}
	if len(result.ConfirmedPaths) != 0 {
		t.Fatalf("preflight failure confirmed writes: %+v", result)
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("%q", directoryPath)) {
		t.Fatalf("write error must identify the target path, got %v", err)
	}
	if content, readErr := os.ReadFile(filePath); readErr != nil || string(content) != "a" {
		t.Fatalf("preflight failure mutated another file: content=%q error=%v", content, readErr)
	}
}

func TestCLIFinalChangeCommitterCommitsCompleteFinalDelta(t *testing.T) {
	directoryPath := t.TempDir()
	paths := []string{filepath.Join(directoryPath, "first.ts"), filepath.Join(directoryPath, "second.ts")}
	for _, path := range paths {
		if err := os.WriteFile(path, []byte("before"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Low-level targets without a realpath retain their lexical disk paths.
	files := make([]target.File, len(paths))
	for index, path := range paths {
		files[index] = target.File{PathIdentity: rslintconfig.FreezeFileIdentity(path, nil)}
	}
	committer := newCLIFinalChangeCommitter(files)
	changes := make([]linter.FileChange, len(paths))
	for index, path := range paths {
		changes[index] = linter.FileChange{Path: path, Before: "before", After: fmt.Sprintf("after-%d", index)}
	}
	result, err := committer.CommitFinalChanges(context.Background(), changes)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(result.ConfirmedPaths, paths) {
		t.Fatalf("confirmed paths = %+v, want %+v", result.ConfirmedPaths, paths)
	}
	for index, path := range paths {
		content, readErr := os.ReadFile(path)
		if readErr != nil || string(content) != fmt.Sprintf("after-%d", index) {
			t.Fatalf("committed file %q: content=%q error=%v", path, content, readErr)
		}
	}
}

func TestCLIFinalChangeCommitterKeepsFrozenAliasTarget(t *testing.T) {
	const before = utils.BOM + "var value = 1;\n"
	const after = utils.BOM + "let value = 1;\n"
	for _, leaf := range []bool{false, true} {
		for _, sameContent := range []bool{false, true} {
			t.Run(fmt.Sprintf("leaf=%t/same-content=%t", leaf, sameContent), func(t *testing.T) {
				root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
				first, second := tspath.ResolvePath(root, "first"), tspath.ResolvePath(root, "second")
				for _, directory := range []string{first, second} {
					if err := os.Mkdir(directory, 0o755); err != nil {
						t.Fatal(err)
					}
				}
				firstFile, secondFile := tspath.ResolvePath(first, "entry.js"), tspath.ResolvePath(second, "entry.js")
				secondText := "const untouched = true;\n"
				if sameContent {
					secondText = before
				}
				if err := os.WriteFile(firstFile, []byte(before), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(secondFile, []byte(secondText), 0o644); err != nil {
					t.Fatal(err)
				}
				originalInfo, err := os.Stat(firstFile)
				if err != nil {
					t.Fatal(err)
				}
				alias := tspath.ResolvePath(root, "alias")
				firstDestination, secondDestination := first, second
				filePath := tspath.ResolvePath(alias, "entry.js")
				if leaf {
					alias = tspath.ResolvePath(root, "entry.ts")
					firstDestination, secondDestination = firstFile, secondFile
					filePath = alias
				}
				if err := os.Symlink(firstDestination, alias); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
				identity := rslintconfig.FreezeFileIdentity(filePath, osvfs.FS())
				committer := newCLIFinalChangeCommitter([]target.File{{PathIdentity: identity}})
				if err := os.Remove(alias); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(secondDestination, alias); err != nil {
					t.Fatal(err)
				}
				callerPath := filepath.FromSlash(filePath)
				result, err := committer.CommitFinalChanges(context.Background(), []linter.FileChange{{Path: callerPath, Before: before, After: after}})
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(result.ConfirmedPaths, []string{callerPath}) {
					t.Fatalf("commit changed caller identity: %+v", result)
				}
				for path, want := range map[string]string{firstFile: after, secondFile: secondText} {
					if content, err := os.ReadFile(path); err != nil || string(content) != want {
						t.Fatalf("commit wrote the wrong frozen file %s: text=%q err=%v", path, content, err)
					}
				}
				if info, err := os.Stat(firstFile); err != nil || info.Mode().Perm() != originalInfo.Mode().Perm() {
					t.Fatalf("fix changed existing file mode: info=%v err=%v", info, err)
				}
				if info, err := os.Lstat(alias); err != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Fatalf("fix replaced the caller's alias: info=%v err=%v", info, err)
				}
			})
		}
	}
}

func TestCLIFinalChangeCommitterRejectsStaleCanonicalTarget(t *testing.T) {
	root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
	first, second, alias := tspath.ResolvePath(root, "first.ts"), tspath.ResolvePath(root, "second.ts"), tspath.ResolvePath(root, "alias.ts")
	for _, file := range []string{first, second} {
		if err := os.WriteFile(file, []byte("before"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(first, alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	committer := newCLIFinalChangeCommitter([]target.File{{PathIdentity: rslintconfig.FreezeFileIdentity(alias, osvfs.FS())}})
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(second, alias); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(first, []byte("externally changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := committer.CommitFinalChanges(context.Background(), []linter.FileChange{{Path: alias, Before: "before", After: "fixed"}})
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", alias)) || !strings.Contains(err.Error(), "changed after lint generation") || len(result.ConfirmedPaths) != 0 {
		t.Fatalf("stale canonical target admitted a commit: result=%+v err=%v", result, err)
	}
	for path, want := range map[string]string{first: "externally changed", second: "before"} {
		if content, err := os.ReadFile(path); err != nil || string(content) != want {
			t.Fatalf("stale preflight mutated %s: text=%q err=%v", path, content, err)
		}
	}
}

func TestCLIFinalChangeCommitterRejectsUnselectedPathBeforeAnyWrite(t *testing.T) {
	root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
	first, second, alias := tspath.ResolvePath(root, "first.ts"), tspath.ResolvePath(root, "second.ts"), tspath.ResolvePath(root, "unselected.ts")
	for _, file := range []string{first, second} {
		if err := os.WriteFile(file, []byte("before"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(second, alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	committer := newCLIFinalChangeCommitter([]target.File{{PathIdentity: rslintconfig.FreezeFileIdentity(first, osvfs.FS())}})
	result, err := committer.CommitFinalChanges(context.Background(), []linter.FileChange{
		{Path: first, Before: "before", After: "fixed"},
		{Path: alias, Before: "before", After: "fixed"},
	})
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", alias)) || !strings.Contains(err.Error(), "not a selected lint target") || len(result.ConfirmedPaths) != 0 {
		t.Fatalf("unselected target admitted a commit: result=%+v err=%v", result, err)
	}
	for _, file := range []string{first, second} {
		if content, err := os.ReadFile(file); err != nil || string(content) != "before" {
			t.Fatalf("unselected target caused partial write at %s: text=%q err=%v", file, content, err)
		}
	}
}

func TestCLIFinalChangeCommitterRejectsStaleDiskGeneration(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "stale.ts")
	if err := os.WriteFile(filePath, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	committer := newCLIFinalChangeCommitter([]target.File{{PathIdentity: rslintconfig.FreezeFileIdentity(filePath, osvfs.FS())}})

	result, err := committer.CommitFinalChanges(context.Background(), []linter.FileChange{{
		Path:               filePath,
		Before:             "old",
		After:              "fixed",
		AppliedDiagnostics: 1,
	}})
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", filePath)) || !strings.Contains(err.Error(), "changed after lint generation") {
		t.Fatalf("stale write error = %v", err)
	}
	if len(result.ConfirmedPaths) != 0 {
		t.Fatalf("stale write result = %+v", result)
	}
	if content, readErr := os.ReadFile(filePath); readErr != nil || string(content) != "new" {
		t.Fatalf("stale target was overwritten: content=%q error=%v", content, readErr)
	}
}

func TestReadPhysicalFileTextPreservesEncodingAndSourceBOM(t *testing.T) {
	directoryPath := t.TempDir()
	tests := []struct {
		name string
		raw  []byte
		want string
	}{
		{
			name: "UTF-8 encoding mark plus source mark",
			raw:  []byte(utils.BOM + utils.BOM + "const value = 1;"),
			want: utils.BOM + utils.BOM + "const value = 1;",
		},
		{
			name: "UTF-16 little endian",
			raw:  []byte{0xFF, 0xFE, 'a', 0x00},
			want: utils.BOM + "a",
		},
		{
			name: "UTF-16 big endian",
			raw:  []byte{0xFE, 0xFF, 0x00, 'a'},
			want: utils.BOM + "a",
		},
	}
	for index, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			filePath := filepath.Join(directoryPath, fmt.Sprintf("encoded-%d.ts", index))
			if err := os.WriteFile(filePath, test.raw, 0o644); err != nil {
				t.Fatal(err)
			}
			got, ok := readPhysicalFileText(filePath)
			if !ok {
				t.Fatal("physical fix source could not be read")
			}
			if got != test.want {
				t.Fatalf("physical fix source = %q, want %q", got, test.want)
			}
		})
	}
}

func TestParseLintFlagsSuppressRuleList(t *testing.T) {
	args, _, code := parseLintFlags([]string{
		"--suppress-rule=[]",
		`--suppress-rule=['p/one,two', "no-\u0076ar",]`,
		"--suppress-rule=p/second,p/third",
		"--suppress-rule=[no-console,]",
		"--suppress-rule=no-debugger,",
		"--suppress-rule", "@typescript-eslint/no-explicit-any",
	})
	want := []string{"p/one,two", "no-var", "p/second", "p/third", "no-console", "no-debugger", "@typescript-eslint/no-explicit-any"}
	if code != 0 || !slices.Equal(args.Suppressions.Rules, want) {
		t.Fatalf("rule selection = %q, want %q, exit code %d", args.Suppressions.Rules, want, code)
	}
	for _, raw := range []string{"[]", ""} {
		empty, _, code := parseLintFlags([]string{"--suppress-rule=" + raw})
		if code != 0 || empty.Suppressions.Mode != suppressions.Record || empty.Suppressions.Rules == nil || len(empty.Suppressions.Rules) != 0 {
			t.Fatalf("explicit empty selection %q = %+v, exit code %d", raw, empty.Suppressions, code)
		}
	}
	for _, invalid := range []string{"[p/first", "p/first]", "[,]", "a,,b", "[a,,]", ",a", "'unterminated", `"a"extra`, "[a,[b]]"} {
		if _, _, code := parseLintFlags([]string{"--suppress-rule=" + invalid}); code != 2 {
			t.Errorf("invalid --suppress-rule=%q returned exit code %d, want 2", invalid, code)
		}
	}
	if _, help, code := parseLintFlags([]string{"--help", "--suppress-all", "--suppress-rule=[unclosed"}); !help || code != 0 {
		t.Fatalf("help with invalid/conflicting suppression flags: help=%t, exit code %d", help, code)
	}
}

func TestParseLintFlagsNegatedSuppressions(t *testing.T) {
	args, _, code := parseLintFlags([]string{
		"--suppress-all", "--no-suppress-all", "--no-prune-suppressions=false",
		"--pass-on-unpruned-suppressions", "--no-pass-on-unpruned-suppressions=true", "file.ts",
	})
	if code != 0 || args.Suppressions.Mode != suppressions.Prune || args.PassOnUnpruned || !slices.Equal(args.Positional, []string{"file.ts"}) {
		t.Fatalf("expected only prune to be enabled for file.ts, got %+v and exit code %d", args, code)
	}
	if _, _, code := parseLintFlags([]string{"--help", "--no-suppress-all=1"}); code != 2 {
		t.Errorf("help with an invalid negated boolean returned %d, want exit code 2", code)
	}
}

func TestParseLintFlagsTiming(t *testing.T) {
	cases := []struct {
		name         string
		argv         []string
		wantExitCode int
		wantEnabled  bool
		wantLimit    int
	}{
		{name: "absent", argv: []string{}},
		{name: "bare --timing defaults to all", argv: []string{"--timing"}, wantEnabled: true},
		{name: "--timing all", argv: []string{"--timing", "all"}, wantEnabled: true},
		{name: "--timing ALL", argv: []string{"--timing", "ALL"}, wantEnabled: true},
		{name: "--timing N", argv: []string{"--timing", "10"}, wantEnabled: true, wantLimit: 10},
		{name: "--timing=N", argv: []string{"--timing=10"}, wantEnabled: true, wantLimit: 10},
		{name: "zero is rejected", argv: []string{"--timing", "0"}, wantExitCode: 2},
		{name: "negative is rejected", argv: []string{"--timing", "-3"}, wantExitCode: 2},
		{name: "inline non-numeric is rejected", argv: []string{"--timing=ten"}, wantExitCode: 2},
		{name: "inline empty disables timing", argv: []string{"--timing="}, wantExitCode: 0, wantEnabled: false},
		{name: "inline empty after count disables timing", argv: []string{"--timing=10", "--timing="}, wantExitCode: 0, wantEnabled: false},
	}
	for _, c := range cases {
		args, _, exitCode := parseLintFlags(c.argv)
		if exitCode != c.wantExitCode {
			t.Errorf("%s: parseLintFlags(%v) exit code = %d, want %d", c.name, c.argv, exitCode, c.wantExitCode)
			continue
		}
		if exitCode == 0 && (args.Timing != c.wantEnabled || args.TimingLimit != c.wantLimit) {
			t.Errorf("%s: parseLintFlags(%v) = timing %v limit %d, want timing %v limit %d",
				c.name, c.argv, args.Timing, args.TimingLimit, c.wantEnabled, c.wantLimit)
		}
	}
}

func TestCLIFixReusesDiskReadsAcrossMultiRoundMultiProjectFix(t *testing.T) {
	root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
	files := map[string]string{
		"pkg-a/tsconfig.json": `{"compilerOptions":{"strict":true},"files":["exporter.ts","importer.ts","types.d.ts"]}`,
		"pkg-a/types.d.ts":    "export interface SharedRecord { readonly id: string; }\n",
		"pkg-a/exporter.ts":   "import type { SharedRecord } from './types';\n/** @deprecated use replacement */\nexport let legacyList: Array<SharedRecord> = [];\n",
		"pkg-a/importer.ts":   "import { legacyList } from './exporter';\nexport const count = legacyList.length;\n",
		"pkg-b/tsconfig.json": `{"compilerOptions":{"strict":true},"files":["stay1.ts","stay2.ts"]}`,
		"pkg-b/stay1.ts":      "export const stay1 = 'unchanged';\n",
		"pkg-b/stay2.ts":      "import { stay1 } from './stay1';\nexport const stay2 = stay1;\n",
	}
	for rel, content := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	configEntries := rslintconfig.RslintConfig{{
		Files: []string{"pkg-a/**/*.ts", "pkg-b/**/*.ts"},
		LanguageOptions: &rslintconfig.LanguageOptions{
			ParserOptions: &rslintconfig.ParserOptions{
				Project: rslintconfig.ProjectPaths{"./pkg-a/tsconfig.json", "./pkg-b/tsconfig.json"},
			},
		},
		Plugins: []string{"@typescript-eslint"},
		Rules: rslintconfig.Rules{
			"prefer-const":                     "error",
			"@typescript-eslint/array-type":    "error",
			"@typescript-eslint/no-deprecated": "error",
		},
	}}

	countingFS := &commandReadCountingFS{
		FS:    projectfs.NewCachedDiskFS(),
		reads: make(map[string]int),
	}
	code, stdout, stderr := runLintCommandForTest(t, root, lintArgs{
		ConfigCatalog: explicitConfigCatalogForTest(root, configEntries),
		Fix:           true,
		Format:        "jsonline",
		FS:            countingFS,
	})
	// importer.ts still reports unfixable @typescript-eslint/no-deprecated -> exit code 1.
	if code != 1 {
		t.Fatalf("exit code = %d, want 1; stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout+stderr, "@typescript-eslint/no-deprecated") {
		t.Fatalf("expected cross-file @typescript-eslint/no-deprecated diagnostic on importer.ts, got stdout=%q stderr=%q", stdout, stderr)
	}
	fixedExporter, err := os.ReadFile(filepath.Join(root, "pkg-a", "exporter.ts"))
	if err != nil {
		t.Fatal(err)
	}
	wantExporter := "import type { SharedRecord } from './types';\n/** @deprecated use replacement */\nexport const legacyList: SharedRecord[] = [];\n"
	if string(fixedExporter) != wantExporter {
		t.Fatalf("fixed exporter.ts = %q, want %q", string(fixedExporter), wantExporter)
	}

	// Unchanged .ts and .d.ts files must be read through the VFS only once
	// across the multi-round autofix rebuilds.
	for _, rel := range []string{
		"pkg-a/types.d.ts",
		"pkg-a/importer.ts",
		"pkg-b/stay1.ts",
		"pkg-b/stay2.ts",
	} {
		full := tspath.ResolvePath(root, rel)
		if got := countingFS.readCount(full); got != 1 {
			t.Fatalf("VFS read count for unchanged %s = %d, want 1", rel, got)
		}
	}
}

func setupAutofixBenchmarkWorkspace(b *testing.B) (root string, catalog *discovery.ConfigCatalog, dirtyFileA string, dirtyContentA string) {
	b.Helper()
	root = tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(b.TempDir())).AsString())
	write := func(rel, content string) string {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			b.Fatal(err)
		}
		return full
	}

	configEntries := rslintconfig.RslintConfig{{
		Files: []string{"pkg-a/**/*.ts", "pkg-b/**/*.ts"},
		LanguageOptions: &rslintconfig.LanguageOptions{
			ParserOptions: &rslintconfig.ParserOptions{
				Project: rslintconfig.ProjectPaths{"./pkg-a/tsconfig.json", "./pkg-b/tsconfig.json"},
			},
		},
		Plugins: []string{"@typescript-eslint"},
		Rules: rslintconfig.Rules{
			"prefer-const":                       "error",
			"no-var":                             "error",
			"@typescript-eslint/array-type":      "error",
			"@typescript-eslint/no-explicit-any": "warn",
		},
	}}
	catalog = explicitConfigCatalogForTest(root, configEntries)

	var pkgAFiles, pkgBFiles []string
	var dtsBuilder strings.Builder
	for i := range 80 {
		fmt.Fprintf(&dtsBuilder, "export interface BenchModel%d { readonly id: number; readonly tags: readonly string[]; readonly next?: BenchModel%d; }\n", i, (i+1)%80)
	}
	write("pkg-a/types.d.ts", dtsBuilder.String())
	write("pkg-b/types.d.ts", dtsBuilder.String())
	pkgAFiles = append(pkgAFiles, `"types.d.ts"`, `"dirty.ts"`)
	pkgBFiles = append(pkgBFiles, `"types.d.ts"`)

	dirtyContentA = "import type { BenchModel0 } from './types';\nexport let activeItems: Array<Array<BenchModel0>> = [];\n"
	dirtyFileA = write("pkg-a/dirty.ts", dirtyContentA)

	makeCleanModule := func(idx int) string {
		var sb strings.Builder
		fmt.Fprintf(&sb, "import type { BenchModel%d } from './types';\n", idx%80)
		for fn := range 12 {
			fmt.Fprintf(&sb, "export function compute_%d_%d(items: readonly BenchModel%d[]): number {\n", idx, fn, idx%80)
			sb.WriteString("  let total = 0;\n  for (const item of items) {\n    total += item.id + item.tags.length;\n  }\n  return total;\n}\n")
		}
		return sb.String()
	}
	for i := range 15 {
		name := fmt.Sprintf("mod_%02d.ts", i)
		write("pkg-a/"+name, makeCleanModule(i))
		pkgAFiles = append(pkgAFiles, fmt.Sprintf("%q", name))
	}
	for i := range 15 {
		name := fmt.Sprintf("mod_%02d.ts", i)
		write("pkg-b/"+name, makeCleanModule(i+20))
		pkgBFiles = append(pkgBFiles, fmt.Sprintf("%q", name))
	}
	write("pkg-a/tsconfig.json", fmt.Sprintf(`{"compilerOptions":{"strict":true},"files":[%s]}`, strings.Join(pkgAFiles, ",")))
	write("pkg-b/tsconfig.json", fmt.Sprintf(`{"compilerOptions":{"strict":true},"files":[%s]}`, strings.Join(pkgBFiles, ",")))
	return root, catalog, dirtyFileA, dirtyContentA
}

func BenchmarkCLIMultiRoundAutofix(b *testing.B) {
	root, catalog, dirtyFileA, dirtyContentA := setupAutofixBenchmarkWorkspace(b)
	b.Chdir(root)
	baseArgs := lintArgs{
		ConfigCatalog: catalog,
		Fix:           true,
		Format:        "jsonline",
	}
	prepareCommandCatalogForTest(root, &baseArgs)

	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		b.Fatal(err)
	}
	defer devNull.Close()
	origStdout, origStderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = devNull, devNull
	defer func() {
		os.Stdout, os.Stderr = origStdout, origStderr
	}()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		b.StopTimer()
		if err := os.WriteFile(dirtyFileA, []byte(dirtyContentA), 0o644); err != nil {
			b.Fatal(err)
		}
		args := baseArgs
		args.FS = projectfs.NewCachedDiskFS()
		b.StartTimer()

		if code := handleLintCommand(args, context.Background(), nil); code != 0 {
			b.Fatalf("handleLintCommand(--fix) exit code = %d, want 0", code)
		}
	}
	// b.Loop has stopped the timer. Reject a zero-exit no-op or an
	// incomplete cascade so the benchmark always measures real edits.
	final, err := os.ReadFile(dirtyFileA)
	if err != nil || !strings.Contains(string(final), "export const activeItems: BenchModel0[][] = [];") {
		b.Fatalf("unexpected final source %q (read error %v)", final, err)
	}
}

func BenchmarkCLISinglePassNoFix(b *testing.B) {
	root, catalog, dirtyFileA, _ := setupAutofixBenchmarkWorkspace(b)
	if err := os.WriteFile(dirtyFileA, []byte("import type { BenchModel0 } from './types';\nexport const activeItems: BenchModel0[] = [];\n"), 0o644); err != nil {
		b.Fatal(err)
	}
	b.Chdir(root)
	baseArgs := lintArgs{
		ConfigCatalog: catalog,
		Fix:           false,
		Format:        "jsonline",
	}
	prepareCommandCatalogForTest(root, &baseArgs)

	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		b.Fatal(err)
	}
	defer devNull.Close()
	origStdout, origStderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = devNull, devNull
	defer func() {
		os.Stdout, os.Stderr = origStdout, origStderr
	}()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		args := baseArgs
		args.FS = projectfs.NewCachedDiskFS()
		if code := handleLintCommand(args, context.Background(), nil); code != 0 {
			b.Fatalf("handleLintCommand exit code = %d, want 0", code)
		}
	}
}

func autofixFixture(t *testing.T, name string) string {
	t.Helper()
	dir := txtarfs.MustParseFile(t, "testdata/autofix.txtar").Materialize(t, name)
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return tspath.NormalizePath(root)
}

func TestCLIFixTypeCheckReportsTS2322AfterSymlinkedPackageImportsRemap(t *testing.T) {
	runScenario := func(t *testing.T, disableParseCache bool) (int, string, int, string) {
		t.Helper()
		if disableParseCache {
			t.Setenv("RSLINT_DISABLE_PARSE_CACHE", "1")
		}
		root := autofixFixture(t, "remap")
		manifestPath := tspath.ResolvePath(root, "manifest.js")
		pkgPath := tspath.ResolvePath(root, "package.json")

		fixedManifest := "{\"name\":\"cli-subpath-remap\",\"imports\":{\"#value\":\"./num.ts\"}}\n"
		if err := os.Symlink(pkgPath, manifestPath); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}

		catalog := func() *discovery.ConfigCatalog {
			return &discovery.ConfigCatalog{
				Configs: map[string]rslintconfig.RslintConfig{
					root: {
						{
							Files: []string{"**/*.ts"},
							LanguageOptions: &rslintconfig.LanguageOptions{
								ParserOptions: &rslintconfig.ParserOptions{
									Project: rslintconfig.ProjectPaths{"./tsconfig.json"},
								},
							},
							Rules: rslintconfig.Rules{"no-debugger": "error"},
						},
						{
							Files: []string{"manifest.js"},
							LanguageOptions: &rslintconfig.LanguageOptions{
								ParserOptions: &rslintconfig.ParserOptions{
									Project: rslintconfig.ProjectPaths{"./tsconfig.manifest.json"},
								},
							},
							Plugins: []string{"manifest-fixer"},
							Rules:   rslintconfig.Rules{"manifest-fixer/remap": "error"},
						},
					},
				},
				EslintPlugins: []rslintconfig.EslintPluginEntry{{
					Prefix:    "manifest-fixer",
					RuleNames: []string{"remap"},
				}},
				Explicit: true,
			}
		}
		dispatcher := linter.EslintPluginDispatchFunc(func(_ context.Context, req linter.EslintPluginLintRequest) (*linter.EslintPluginLintResult, error) {
			results := make([]linter.EslintPluginFileResult, len(req.Files))
			for i, f := range req.Files {
				results[i].FilePath = f.Path
				text := estree.SourceText(t, f.Frame)
				normPath := tspath.NormalizePath(f.Path)
				if (normPath == manifestPath || normPath == pkgPath) && strings.Contains(text, "./str.ts") {
					idx := strings.Index(text, "./str.ts")
					end := idx + len("./str.ts")
					results[i].Diagnostics = []linter.EslintPluginDiagnostic{{
						RuleName: "manifest-fixer/remap",
						Message:  "remap #value to ./num.ts",
						StartPos: idx,
						EndPos:   end,
						Fixes: []linter.EslintPluginFix{{
							Range: [2]int{idx, end},
							Text:  "./num.ts",
						}},
					}}
				}
			}
			return &linter.EslintPluginLintResult{Results: results}, nil
		})

		fixCode, fixStdout, fixStderr := runLintCommandWithDispatcherForTest(t, root, lintArgs{
			ConfigCatalog: catalog(),
			Fix:           true,
			TypeCheck:     true,
			Format:        "jsonline",
			NoColor:       true,
		}, dispatcher)
		writtenManifest, err := os.ReadFile(pkgPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(writtenManifest) != fixedManifest {
			t.Fatalf("package.json after --fix = %q, want %q (code=%d out=%q)", string(writtenManifest), fixedManifest, fixCode, fixStdout+fixStderr)
		}

		freshCode, freshStdout, freshStderr := runLintCommandWithDispatcherForTest(t, root, lintArgs{
			ConfigCatalog: catalog(),
			Fix:           false,
			TypeCheck:     true,
			Format:        "jsonline",
			NoColor:       true,
		}, dispatcher)
		return fixCode, fixStdout + fixStderr, freshCode, freshStdout + freshStderr
	}

	for _, disabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("disableParseCache=%t", disabled), func(t *testing.T) {
			fixCode, fixOut, freshCode, freshOut := runScenario(t, disabled)
			if fixCode != 1 || !strings.Contains(fixOut, "TS2322") {
				t.Fatalf("rslint --fix --type-check missed TS2322: code=%d out=%q", fixCode, fixOut)
			}
			if freshCode != 1 || !strings.Contains(freshOut, "TS2322") {
				t.Fatalf("fresh rslint --type-check missed TS2322: code=%d out=%q", freshCode, freshOut)
			}
		})
	}
}

func TestCLIFixPreservesNoUnusedVarsDiagnosticFromUntouchedScriptProject(t *testing.T) {
	root := autofixFixture(t, "script")
	editPath := tspath.ResolvePath(root, "pkg-edit/edit.ts")
	scriptPath := tspath.ResolvePath(root, "pkg-script/script.ts")

	code, stdout, stderr := runLintCommandForTest(t, root, lintArgs{
		ConfigCatalog: explicitConfigCatalogForTest(root, rslintconfig.RslintConfig{{
			Files: []string{"pkg-edit/**/*.ts", "pkg-script/**/*.ts"},
			LanguageOptions: &rslintconfig.LanguageOptions{
				ParserOptions: &rslintconfig.ParserOptions{
					Project: rslintconfig.ProjectPaths{"./pkg-edit/tsconfig.json", "./pkg-script/tsconfig.json"},
				},
			},
			Plugins: []string{"@typescript-eslint"},
			Rules: rslintconfig.Rules{
				"prefer-const":                      "error",
				"@typescript-eslint/no-unused-vars": "error",
			},
		}}),
		Fix:     true,
		Format:  "jsonline",
		NoColor: true,
	})
	out := stdout + stderr
	if code != 1 || !strings.Contains(out, "@typescript-eslint/no-unused-vars") {
		t.Fatalf("expected unused-vars diagnostic on script.ts after fixing edit.ts: code=%d out=%q", code, out)
	}
	gotEdit, err := os.ReadFile(editPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gotEdit), "export const value = 1;") {
		t.Fatalf("edit.ts was not autofixed: %q (script=%s)", string(gotEdit), scriptPath)
	}
}

type failFirstMetadataFS struct {
	existence bool
	vfs.FS
	path  string
	reads atomic.Int32
}

func (f *failFirstMetadataFS) FileExists(path tspath.RootedFilePath) bool {
	if f.existence && path.AsString() == f.path && f.reads.Add(1) == 1 {
		return false
	}
	return f.FS.FileExists(path)
}

func (f *failFirstMetadataFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	if !f.existence && path.AsString() == f.path && f.reads.Add(1) == 1 {
		return "", false
	}
	return f.FS.ReadFile(path)
}

func TestCLIFixTypeCheckRetriesFailedMetadata(t *testing.T) {
	for _, tc := range []struct {
		project, path, operation string
		wantCode                 int
	}{
		{"module", "package.json", "ReadFile", 0},
		{"module", "package.json", "FileExists", 0},
		{"strict", "base.json", "ReadFile", 1},
		{"strict", "base.json", "FileExists", 1},
	} {
		t.Run(tc.path+"/"+tc.operation, func(t *testing.T) {
			root := autofixFixture(t, "recovery")
			fs := &failFirstMetadataFS{FS: projectfs.NewCachedDiskFS(), path: tspath.ResolvePath(root, tc.path), existence: tc.operation == "FileExists"}
			run := func(fix bool) (int, string) {
				code, stdout, stderr := runLintCommandForTest(t, root, lintArgs{
					ConfigCatalog: explicitConfigCatalogForTest(root, rslintconfig.RslintConfig{{
						Files: []string{"edit.ts", tc.project + ".ts"},
						LanguageOptions: &rslintconfig.LanguageOptions{
							ParserOptions: &rslintconfig.ParserOptions{
								Project: rslintconfig.ProjectPaths{"./edit.json", "./" + tc.project + ".json"},
							},
						},
						Rules: rslintconfig.Rules{"prefer-const": "error"},
					}}),
					FS: fs, Fix: fix, TypeCheck: true, Format: "jsonline", NoColor: true,
				})
				return code, stdout + stderr
			}
			code, out := run(true)
			reads := fs.reads.Load()
			freshCode, fresh := run(false)
			if freshCode != tc.wantCode || (tc.wantCode == 1 && !strings.Contains(fresh, "TS2322")) {
				t.Fatalf("unexpected fresh check: code=%d out=%q", freshCode, fresh)
			}
			if reads < 2 || code != freshCode || out != fresh {
				t.Fatalf("after %d reads, fix got (%d, %q), fresh got (%d, %q)", reads, code, out, freshCode, fresh)
			}
		})
	}
}

// The import rule reads external state, so the untouched project must run
// its native rules again. Without a preceding type check, circular inference
// changes and both remaining unsafe calls disappear from the final report.
func TestCLIFixTypeCheckPreservesCheckerOrder(t *testing.T) {
	root := autofixFixture(t, "checker-order")
	run := func(fix bool) string {
		t.Helper()
		code, stdout, stderr := runLintCommandForTest(t, root, lintArgs{
			ConfigCatalog: explicitConfigCatalogForTest(root, rslintconfig.RslintConfig{{
				Files: []string{"edit.ts", "stay.ts"},
				LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{
					Project: rslintconfig.ProjectPaths{"./edit.json", "./stay.json"},
				}},
				Plugins: []string{"@typescript-eslint", "import"},
				Rules: rslintconfig.Rules{
					"prefer-const":                            "error",
					"import/no-unresolved":                    "error",
					"@typescript-eslint/no-unsafe-assignment": "error",
					"@typescript-eslint/no-unsafe-call":       "error",
				},
			}}),
			Format: "jsonline", NoColor: true, SingleThreaded: true, TypeCheck: true, Fix: fix,
		})
		if code != 1 || strings.Count(stdout, "@typescript-eslint/no-unsafe-call") != 2 {
			t.Fatalf("fix=%t: exit %d, stdout %q, stderr %q", fix, code, stdout, stderr)
		}
		return stdout
	}
	fixed := run(true)
	if text, err := os.ReadFile(tspath.ResolvePath(root, "edit.ts")); err != nil || string(text) != "export const x = 1;\n" {
		t.Fatalf("edit.ts = %q, err = %v", text, err)
	}
	if fresh := run(false); fresh != fixed {
		t.Fatalf("after fix %s, fresh %s", fixed, fresh)
	}
}

func TestCLIFixTypeCheckLateDiscoveredSymlinkedPackageManifestDoesNotLeakAcrossRounds(t *testing.T) {
	for _, mode := range []struct {
		name string
		env  string
	}{
		{name: "default"},
		{name: "disable_parse_cache", env: "RSLINT_DISABLE_PARSE_CACHE"},
		{name: "disable_metadata_cache", env: "RSLINT_DISABLE_PROGRAM_METADATA_CACHE"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			if mode.env != "" {
				t.Setenv(mode.env, "1")
			}
			root := autofixFixture(t, "late")
			manifestDataPath := tspath.ResolvePath(root, "manifest-data.json")
			manifestLinkPath := tspath.ResolvePath(root, "manifest.js")
			latePkgLinkPath := tspath.ResolvePath(root, "node_modules/late/package.json")
			appPath := tspath.ResolvePath(root, "app.ts")

			initialManifest := "{\"name\":\"late\",\"types\":\"./num.d.ts\"}\n"
			round1Manifest := "{\"name\":\"late\",\"types\":\"./str.d.ts\",\"stage\":\"round1\"}\n"
			fixedApp := "import { lateValue } from 'late';\nexport const assigned: string = lateValue;\n"

			if err := os.Symlink(manifestDataPath, manifestLinkPath); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			if err := os.Symlink(manifestDataPath, latePkgLinkPath); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}

			catalog := func() *discovery.ConfigCatalog {
				return &discovery.ConfigCatalog{
					Configs: map[string]rslintconfig.RslintConfig{
						root: {
							{
								Files: []string{"**/*.ts"},
								LanguageOptions: &rslintconfig.LanguageOptions{
									ParserOptions: &rslintconfig.ParserOptions{
										Project: rslintconfig.ProjectPaths{"./tsconfig.json"},
									},
								},
								Plugins: []string{"late-fixer"},
								Rules:   rslintconfig.Rules{"late-fixer/import-late": "error"},
							},
							{
								Files: []string{"manifest.js"},
								LanguageOptions: &rslintconfig.LanguageOptions{
									ParserOptions: &rslintconfig.ParserOptions{
										Project: rslintconfig.ProjectPaths{"./tsconfig.manifest.json"},
									},
								},
								Plugins: []string{"late-fixer"},
								Rules:   rslintconfig.Rules{"late-fixer/toggle-manifest": "error"},
							},
						},
					},
					EslintPlugins: []rslintconfig.EslintPluginEntry{{
						Prefix:    "late-fixer",
						RuleNames: []string{"import-late", "toggle-manifest"},
					}},
					Explicit: true,
				}
			}

			var manifestEditStep atomic.Int32
			dispatcher := linter.EslintPluginDispatchFunc(func(_ context.Context, req linter.EslintPluginLintRequest) (*linter.EslintPluginLintResult, error) {
				results := make([]linter.EslintPluginFileResult, len(req.Files))
				for i, f := range req.Files {
					results[i].FilePath = f.Path
					norm := tspath.NormalizePath(f.Path)
					text := estree.SourceText(t, f.Frame)
					if norm == appPath && strings.Contains(text, "// round0-seed") {
						results[i].Diagnostics = []linter.EslintPluginDiagnostic{{
							RuleName: "late-fixer/import-late",
							Message:  "import lateValue",
							StartPos: 0,
							EndPos:   len(text),
							Fixes: []linter.EslintPluginFix{{
								Range: [2]int{0, len(text)},
								Text:  fixedApp,
							}},
						}}
					}
					if norm == manifestLinkPath || norm == manifestDataPath {
						switch {
						case text == initialManifest && manifestEditStep.CompareAndSwap(0, 1):
							results[i].Diagnostics = []linter.EslintPluginDiagnostic{{
								RuleName: "late-fixer/toggle-manifest",
								Message:  "switch to str.d.ts",
								StartPos: 0,
								EndPos:   len(text),
								Fixes: []linter.EslintPluginFix{{
									Range: [2]int{0, len(text)},
									Text:  round1Manifest,
								}},
							}}
						case text == round1Manifest && manifestEditStep.CompareAndSwap(1, 2):
							results[i].Diagnostics = []linter.EslintPluginDiagnostic{{
								RuleName: "late-fixer/toggle-manifest",
								Message:  "restore num.d.ts",
								StartPos: 0,
								EndPos:   len(text),
								Fixes: []linter.EslintPluginFix{{
									Range: [2]int{0, len(text)},
									Text:  initialManifest,
								}},
							}}
						}
					}
				}
				return &linter.EslintPluginLintResult{Results: results}, nil
			})

			fixCode, fixStdout, fixStderr := runLintCommandWithDispatcherForTest(t, root, lintArgs{
				ConfigCatalog: catalog(),
				Fix:           true,
				TypeCheck:     true,
				Format:        "jsonline",
				NoColor:       true,
			}, dispatcher)
			if steps := manifestEditStep.Load(); steps != 2 {
				t.Fatalf("manifest edits = %d, want both the remap and the restore", steps)
			}
			fixOut := fixStdout + fixStderr
			if fixCode != 1 || !strings.Contains(fixOut, "TS2322") {
				t.Fatalf("rslint --fix --type-check (%s) missed TS2322: code=%d out=%q", mode.name, fixCode, fixOut)
			}

			freshCode, freshStdout, freshStderr := runLintCommandWithDispatcherForTest(t, root, lintArgs{
				ConfigCatalog: catalog(),
				Fix:           false,
				TypeCheck:     true,
				Format:        "jsonline",
				NoColor:       true,
			}, dispatcher)
			freshOut := freshStdout + freshStderr
			if freshCode != 1 || !strings.Contains(freshOut, "TS2322") {
				t.Fatalf("fresh rslint --type-check (%s) missed TS2322: code=%d out=%q", mode.name, freshCode, freshOut)
			}
		})
	}
}

func TestCLIFixTypeCheckSymlinkedPackageExtendsManifestInvalidatesPlan(t *testing.T) {
	for _, mode := range []struct {
		name string
		env  string
	}{
		{name: "default"},
		{name: "disable_parse_cache", env: "RSLINT_DISABLE_PARSE_CACHE"},
		{name: "disable_metadata_cache", env: "RSLINT_DISABLE_PROGRAM_METADATA_CACHE"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			if mode.env != "" {
				t.Setenv(mode.env, "1")
			}
			root := autofixFixture(t, "policy")
			manifestDataPath := tspath.ResolvePath(root, "policy-data.json")
			manifestEditLinkPath := tspath.ResolvePath(root, "policy-edit.js")
			policyPkgLinkPath := tspath.ResolvePath(root, "node_modules/policy/package.json")

			initialManifest := "{\"name\":\"policy\",\"tsconfig\":\"./loose.json\"}\n"
			fixedManifest := "{\"name\":\"policy\",\"tsconfig\":\"./tight.json\"}\n"

			if err := os.Symlink(manifestDataPath, policyPkgLinkPath); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			if err := os.Symlink(manifestDataPath, manifestEditLinkPath); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}

			catalog := func() *discovery.ConfigCatalog {
				return &discovery.ConfigCatalog{
					Configs: map[string]rslintconfig.RslintConfig{
						root: {
							{
								Files: []string{"**/*.ts"},
								LanguageOptions: &rslintconfig.LanguageOptions{
									ParserOptions: &rslintconfig.ParserOptions{
										Project: rslintconfig.ProjectPaths{"./tsconfig.json"},
									},
								},
							},
							{
								Files: []string{"policy-edit.js"},
								LanguageOptions: &rslintconfig.LanguageOptions{
									ParserOptions: &rslintconfig.ParserOptions{
										Project: rslintconfig.ProjectPaths{"./tsconfig.manifest.json"},
									},
								},
								Plugins: []string{"policy-fixer"},
								Rules:   rslintconfig.Rules{"policy-fixer/tighten": "error"},
							},
						},
					},
					EslintPlugins: []rslintconfig.EslintPluginEntry{{
						Prefix:    "policy-fixer",
						RuleNames: []string{"tighten"},
					}},
					Explicit: true,
				}
			}

			dispatcher := linter.EslintPluginDispatchFunc(func(_ context.Context, req linter.EslintPluginLintRequest) (*linter.EslintPluginLintResult, error) {
				results := make([]linter.EslintPluginFileResult, len(req.Files))
				for i, f := range req.Files {
					results[i].FilePath = f.Path
					norm := tspath.NormalizePath(f.Path)
					text := estree.SourceText(t, f.Frame)
					if (norm == manifestEditLinkPath || norm == manifestDataPath) && text == initialManifest {
						results[i].Diagnostics = []linter.EslintPluginDiagnostic{{
							RuleName: "policy-fixer/tighten",
							Message:  "switch to tight.json",
							StartPos: 0,
							EndPos:   len(text),
							Fixes: []linter.EslintPluginFix{{
								Range: [2]int{0, len(text)},
								Text:  fixedManifest,
							}},
						}}
					}
				}
				return &linter.EslintPluginLintResult{Results: results}, nil
			})

			fixCode, fixStdout, fixStderr := runLintCommandWithDispatcherForTest(t, root, lintArgs{
				ConfigCatalog: catalog(),
				Fix:           true,
				TypeCheck:     true,
				Format:        "jsonline",
				NoColor:       true,
			}, dispatcher)
			fixOut := fixStdout + fixStderr
			if fixCode != 1 || !strings.Contains(fixOut, "TS2322") {
				t.Fatalf("rslint --fix --type-check (%s) missed TS2322: code=%d out=%q", mode.name, fixCode, fixOut)
			}

			freshCode, freshStdout, freshStderr := runLintCommandWithDispatcherForTest(t, root, lintArgs{
				ConfigCatalog: catalog(),
				Fix:           false,
				TypeCheck:     true,
				Format:        "jsonline",
				NoColor:       true,
			}, dispatcher)
			freshOut := freshStdout + freshStderr
			if freshCode != 1 || !strings.Contains(freshOut, "TS2322") {
				t.Fatalf("fresh rslint --type-check (%s) missed TS2322: code=%d out=%q", mode.name, freshCode, freshOut)
			}
		})
	}
}

func TestCLIFixTypeCheckDiamondNestedExtendsPropagatesLeafDependency(t *testing.T) {
	for _, mode := range []struct {
		name string
		env  string
	}{
		{name: "default"},
		{name: "disable_parse_cache", env: "RSLINT_DISABLE_PARSE_CACHE"},
		{name: "disable_metadata_cache", env: "RSLINT_DISABLE_PROGRAM_METADATA_CACHE"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			if mode.env != "" {
				t.Setenv(mode.env, "1")
			}
			root := autofixFixture(t, "diamond")

			leafPath := tspath.ResolvePath(root, "leaf.json")
			leafEditLinkPath := tspath.ResolvePath(root, "leaf-edit.js")

			initialLeaf := "{\"compilerOptions\":{\"strictNullChecks\":false}}\n"
			fixedLeaf := "{\"compilerOptions\":{\"strictNullChecks\":true}}\n"

			if err := os.Symlink(leafPath, leafEditLinkPath); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}

			catalog := func() *discovery.ConfigCatalog {
				return &discovery.ConfigCatalog{
					Configs: map[string]rslintconfig.RslintConfig{
						root: {
							{
								Files: []string{"**/*.ts"},
								LanguageOptions: &rslintconfig.LanguageOptions{
									ParserOptions: &rslintconfig.ParserOptions{
										Project: rslintconfig.ProjectPaths{"./tsconfig.json"},
									},
								},
							},
							{
								Files: []string{"leaf-edit.js"},
								LanguageOptions: &rslintconfig.LanguageOptions{
									ParserOptions: &rslintconfig.ParserOptions{
										Project: rslintconfig.ProjectPaths{"./tsconfig.leaf.json"},
									},
								},
								Plugins: []string{"leaf-fixer"},
								Rules:   rslintconfig.Rules{"leaf-fixer/enable-strict-null": "error"},
							},
						},
					},
					EslintPlugins: []rslintconfig.EslintPluginEntry{{
						Prefix:    "leaf-fixer",
						RuleNames: []string{"enable-strict-null"},
					}},
					Explicit: true,
				}
			}

			dispatcher := linter.EslintPluginDispatchFunc(func(_ context.Context, req linter.EslintPluginLintRequest) (*linter.EslintPluginLintResult, error) {
				results := make([]linter.EslintPluginFileResult, len(req.Files))
				for i, f := range req.Files {
					results[i].FilePath = f.Path
					norm := tspath.NormalizePath(f.Path)
					text := estree.SourceText(t, f.Frame)
					if (norm == leafEditLinkPath || norm == leafPath) && text == initialLeaf {
						results[i].Diagnostics = []linter.EslintPluginDiagnostic{{
							RuleName: "leaf-fixer/enable-strict-null",
							Message:  "enable strictNullChecks",
							StartPos: 0,
							EndPos:   len(text),
							Fixes: []linter.EslintPluginFix{{
								Range: [2]int{0, len(text)},
								Text:  fixedLeaf,
							}},
						}}
					}
				}
				return &linter.EslintPluginLintResult{Results: results}, nil
			})

			fixCode, fixStdout, fixStderr := runLintCommandWithDispatcherForTest(t, root, lintArgs{
				ConfigCatalog: catalog(),
				Fix:           true,
				TypeCheck:     true,
				Format:        "jsonline",
				NoColor:       true,
			}, dispatcher)
			fixOut := fixStdout + fixStderr
			if fixCode != 1 || !strings.Contains(fixOut, "TS2322") {
				t.Fatalf("rslint --fix --type-check (%s) missed TS2322: code=%d out=%q", mode.name, fixCode, fixOut)
			}

			freshCode, freshStdout, freshStderr := runLintCommandWithDispatcherForTest(t, root, lintArgs{
				ConfigCatalog: catalog(),
				Fix:           false,
				TypeCheck:     true,
				Format:        "jsonline",
				NoColor:       true,
			}, dispatcher)
			freshOut := freshStdout + freshStderr
			if freshCode != 1 || !strings.Contains(freshOut, "TS2322") {
				t.Fatalf("fresh rslint --type-check (%s) missed TS2322: code=%d out=%q", mode.name, freshCode, freshOut)
			}
		})
	}
}

func TestCLITypeCheckContentMapperUnavailable(t *testing.T) {
	writeProject := func(t *testing.T, files map[string]string) string {
		t.Helper()
		root := tspath.NormalizePath(t.TempDir())
		for rel, content := range files {
			full := filepath.Join(root, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	catalog := func(root string) *discovery.ConfigCatalog {
		return &discovery.ConfigCatalog{
			Configs: map[string]rslintconfig.RslintConfig{
				root: {
					{
						Files: []string{"**/*.ts"},
						LanguageOptions: &rslintconfig.LanguageOptions{
							ParserOptions: &rslintconfig.ParserOptions{
								Project: rslintconfig.ProjectPaths{"./tsconfig.json"},
							},
						},
					},
				},
			},
			Explicit: true,
		}
	}

	parseJSONLines := func(t *testing.T, stdout string) []struct {
		RuleName string `json:"ruleName"`
		Message  string `json:"message"`
		FilePath string `json:"filePath"`
		Range    struct {
			Start struct {
				Line   int `json:"line"`
				Column int `json:"column"`
			} `json:"start"`
			End struct {
				Line   int `json:"line"`
				Column int `json:"column"`
			} `json:"end"`
		} `json:"range"`
	} {
		t.Helper()
		type row struct {
			RuleName string `json:"ruleName"`
			Message  string `json:"message"`
			FilePath string `json:"filePath"`
			Range    struct {
				Start struct {
					Line   int `json:"line"`
					Column int `json:"column"`
				} `json:"start"`
				End struct {
					Line   int `json:"line"`
					Column int `json:"column"`
				} `json:"end"`
			} `json:"range"`
		}
		var rows []row
		for _, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
			if line == "" {
				continue
			}
			var r row
			if err := json.Unmarshal([]byte(line), &r); err != nil {
				t.Fatalf("invalid jsonline %q: %v", line, err)
			}
			rows = append(rows, r)
		}
		out := make([]struct {
			RuleName string `json:"ruleName"`
			Message  string `json:"message"`
			FilePath string `json:"filePath"`
			Range    struct {
				Start struct {
					Line   int `json:"line"`
					Column int `json:"column"`
				} `json:"start"`
				End struct {
					Line   int `json:"line"`
					Column int `json:"column"`
				} `json:"end"`
			} `json:"range"`
		}, len(rows))
		for i, r := range rows {
			out[i] = r
		}
		return out
	}

	t.Run("side-effect import fails type-check-only and type-check with TS18068", func(t *testing.T) {
		root := writeProject(t, map[string]string{
			"node_modules/mapper/package.json": `{"name":"mapper","typescript":{"contentMapper":{"exec":["mapper"]}}}`,
			"tsconfig.json":                    `{"compilerOptions":{"module":"esnext","moduleResolution":"bundler","noUncheckedSideEffectImports":true,"skipLibCheck":true},"contentMappers":[{"package":"mapper","extensions":[".toml"]}],"include":["app.ts"]}`,
			"app.ts":                           "import './settings.toml';\n",
			"settings.toml":                    "name = 'demo'\n",
		})
		for _, typeCheckOnly := range []bool{true, false} {
			for _, format := range []string{"default", "jsonline"} {
				code, stdout, stderr := runLintCommandForTest(t, root, lintArgs{
					ConfigCatalog: catalog(root),
					TypeCheck:     true,
					TypeCheckOnly: typeCheckOnly,
					Format:        format,
					NoColor:       true,
					Positional:    []string{"app.ts"},
				})
				if stderr != "" {
					t.Fatalf("typeCheckOnly=%v format=%s: unexpected stderr=%q", typeCheckOnly, format, stderr)
				}
				if code != 1 {
					t.Fatalf("typeCheckOnly=%v format=%s: expected exit 1, got %d stdout=%q", typeCheckOnly, format, code, stdout)
				}
				if format == "jsonline" {
					rows := parseJSONLines(t, stdout)
					if len(rows) != 1 || rows[0].RuleName != "TypeScript(TS18068)" || rows[0].FilePath != "tsconfig.json" || rows[0].Range.End.Column <= rows[0].Range.Start.Column {
						t.Fatalf("typeCheckOnly=%v: unexpected jsonline rows: %+v", typeCheckOnly, rows)
					}
				} else if !strings.Contains(stdout, "TS18068") || !strings.Contains(stdout, "tsconfig.json") {
					t.Fatalf("typeCheckOnly=%v format=default: missing TS18068 on tsconfig.json: %q", typeCheckOnly, stdout)
				}
			}
		}
	})

	t.Run("extends-inherited contentMappers fails type-check-only with anchored TS18068", func(t *testing.T) {
		root := writeProject(t, map[string]string{
			"node_modules/mapper/package.json": `{"name":"mapper","typescript":{"contentMapper":{"exec":["mapper"]}}}`,
			"tsconfig.base.json":               `{"contentMappers":[{"package":"mapper","extensions":[".toml"]}]}`,
			"tsconfig.json":                    `{"extends":"./tsconfig.base.json","compilerOptions":{"module":"esnext","moduleResolution":"bundler","noUncheckedSideEffectImports":true,"skipLibCheck":true},"include":["app.ts"]}`,
			"app.ts":                           "import './settings.toml';\n",
			"settings.toml":                    "name = 'demo'\n",
		})
		for _, format := range []string{"default", "jsonline"} {
			code, stdout, stderr := runLintCommandForTest(t, root, lintArgs{
				ConfigCatalog: catalog(root),
				TypeCheck:     true,
				TypeCheckOnly: true,
				Format:        format,
				NoColor:       true,
				Positional:    []string{"app.ts"},
			})
			if stderr != "" {
				t.Fatalf("format=%s: unexpected stderr=%q", format, stderr)
			}
			if code != 1 {
				t.Fatalf("format=%s: expected exit 1, got %d stdout=%q", format, code, stdout)
			}
			if format == "jsonline" {
				rows := parseJSONLines(t, stdout)
				if len(rows) != 1 || rows[0].RuleName != "TypeScript(TS18068)" || rows[0].FilePath != "tsconfig.json" ||
					rows[0].Range.Start.Line != 1 || rows[0].Range.Start.Column != 1 || rows[0].Range.End.Line != 1 || rows[0].Range.End.Column != 1 {
					t.Fatalf("unexpected extends jsonline rows: %+v", rows)
				}
			} else if !strings.Contains(stdout, "TS18068") || !strings.Contains(stdout, "tsconfig.json") {
				t.Fatalf("format=default: missing anchored TS18068 on tsconfig.json: %q", stdout)
			}
		}
	})

	t.Run("declared contentMappers with no loaded mapped file succeeds", func(t *testing.T) {
		root := writeProject(t, map[string]string{
			"node_modules/mapper/package.json": `{"name":"mapper","typescript":{"contentMapper":{"exec":["mapper"]}}}`,
			"tsconfig.json":                    `{"compilerOptions":{"module":"esnext","moduleResolution":"bundler","noUncheckedSideEffectImports":true,"skipLibCheck":true},"contentMappers":[{"package":"mapper","extensions":[".toml"]}],"include":["app.ts"]}`,
			"app.ts":                           "export const ok = 1;\n",
		})
		code, stdout, stderr := runLintCommandForTest(t, root, lintArgs{
			ConfigCatalog: catalog(root),
			TypeCheck:     true,
			TypeCheckOnly: true,
			Format:        "jsonline",
			NoColor:       true,
			Positional:    []string{"app.ts"},
		})
		if code != 0 || stdout != "" || stderr != "" {
			t.Fatalf("expected exit 0 with empty stdout/stderr, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})
}

func TestCLIScopedContentMapperNoUnresolved(t *testing.T) {
	writeProject := func(t *testing.T, appSource string) string {
		t.Helper()
		root := tspath.NormalizePath(t.TempDir())
		files := map[string]string{
			"node_modules/mapper/package.json": `{"name":"mapper","typescript":{"contentMapper":{"exec":["mapper"]}}}`,
			"tsconfig.json": `{
				"compilerOptions": {
					"noLib": true,
					"module": "esnext",
					"moduleResolution": "bundler",
					"moduleSuffixes": [".native", ""],
					"paths": {
						"#config/*": ["./config/*"],
						"#assets/*": ["./assets/*"]
					}
				},
				"contentMappers": [{
					"package": "mapper",
					"extensions": [".toml"],
					"include": ["config/**/*.toml"]
				}],
				"include": ["app.ts"]
			}`,
			"app.ts":                  appSource,
			"config/site.native.toml": "title = 'allowed'\n",
			"assets/site.native.toml": "title = 'excluded'\n",
		}
		for rel, content := range files {
			full := filepath.Join(root, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	catalog := func(root string) *discovery.ConfigCatalog {
		return &discovery.ConfigCatalog{
			Configs: map[string]rslintconfig.RslintConfig{
				root: {
					{
						Files:   []string{"**/*.ts"},
						Plugins: []string{"import"},
						Rules:   rslintconfig.Rules{"import/no-unresolved": "error"},
						LanguageOptions: &rslintconfig.LanguageOptions{
							ParserOptions: &rslintconfig.ParserOptions{
								Project: rslintconfig.ProjectPaths{"./tsconfig.json"},
							},
						},
					},
				},
			},
			Explicit: true,
		}
	}

	allowedRoot := writeProject(t, "import '#config/site.toml';\n")
	code, stdout, stderr := runLintCommandForTest(t, allowedRoot, lintArgs{
		ConfigCatalog: catalog(allowedRoot),
		Format:        "jsonline",
		NoColor:       true,
		Positional:    []string{"app.ts"},
	})
	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("allowed scoped import failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	excludedRoot := writeProject(t, "import '#assets/site.toml';\n")
	code, stdout, stderr = runLintCommandForTest(t, excludedRoot, lintArgs{
		ConfigCatalog: catalog(excludedRoot),
		Format:        "jsonline",
		NoColor:       true,
		Positional:    []string{"app.ts"},
	})
	if code != 1 || stderr != "" {
		t.Fatalf("excluded scoped import: code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
	var diag struct {
		RuleName string `json:"ruleName"`
		Message  string `json:"message"`
		FilePath string `json:"filePath"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &diag); err != nil {
		t.Fatalf("invalid jsonline %q: %v", stdout, err)
	}
	if diag.RuleName != "import/no-unresolved" || diag.FilePath != "app.ts" || !strings.Contains(diag.Message, "#assets/site.toml") {
		t.Fatalf("unexpected diagnostic: %+v", diag)
	}

	t.Run("conditional #imports through symlink do not bypass include scope", func(t *testing.T) {
		rawRoot := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(rawRoot); err == nil {
			rawRoot = resolved
		}
		condRoot := tspath.NormalizePath(rawRoot)
		condFiles := map[string]string{
			"node_modules/mapper/package.json": `{"name":"mapper","typescript":{"contentMapper":{"exec":["mapper"]}}}`,
			"tsconfig.json": `{
				"compilerOptions": {
					"noLib": true,
					"module": "esnext",
					"moduleResolution": "bundler",
					"moduleSuffixes": [".native", ""],
					"customConditions": ["dev"]
				},
				"contentMappers": [{
					"package": "mapper",
					"extensions": [".toml"],
					"include": ["packages/**/*.toml"]
				}],
				"files": ["src/linked/app.ts"]
			}`,
			"packages/pkg/package.json": `{
				"name": "pkg",
				"imports": {
					"#plain": "./assets/site.toml",
					"#cond": { "dev": "./assets/site.toml" },
					"#ver": { "types@>=5": "./assets/site.toml" }
				}
			}`,
			"packages/pkg/assets/site.native.toml": "title = 'excluded-via-symlink'\n",
			"packages/pkg/app.ts":                  "import '#plain';\nimport '#cond';\nimport '#ver';\n",
		}
		for rel, content := range condFiles {
			full := filepath.Join(condRoot, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		srcDir := filepath.Join(condRoot, "src")
		if err := os.MkdirAll(srcDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(condRoot, "packages", "pkg"), filepath.Join(srcDir, "linked")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		code, stdout, stderr := runLintCommandForTest(t, condRoot, lintArgs{
			ConfigCatalog: catalog(condRoot),
			Format:        "jsonline",
			NoColor:       true,
			AllowFiles:    []string{tspath.ResolvePath(condRoot, "src/linked/app.ts")},
		})
		if code != 1 || stderr != "" {
			t.Fatalf("conditional symlink imports: code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		lines := strings.Split(strings.TrimSpace(stdout), "\n")
		if len(lines) != 3 {
			t.Fatalf("expected 3 unresolved diagnostics (#plain, #cond, #ver), got %d: %q", len(lines), stdout)
		}
		for i, wantSpec := range []string{"#plain", "#cond", "#ver"} {
			var row struct {
				RuleName string `json:"ruleName"`
				Message  string `json:"message"`
				FilePath string `json:"filePath"`
			}
			if err := json.Unmarshal([]byte(lines[i]), &row); err != nil {
				t.Fatalf("invalid jsonline[%d] %q: %v", i, lines[i], err)
			}
			if row.RuleName != "import/no-unresolved" || row.FilePath != "src/linked/app.ts" || !strings.Contains(row.Message, wantSpec) {
				t.Fatalf("unexpected diagnostic[%d]: %+v (want %q)", i, row, wantSpec)
			}
		}
	})
}

type commandProbeCountingFS struct {
	vfs.FS
	mu     sync.Mutex
	probed []string
}

func (f *commandProbeCountingFS) record(path string) {
	f.mu.Lock()
	f.probed = append(f.probed, tspath.NormalizePath(path))
	f.mu.Unlock()
}

func (f *commandProbeCountingFS) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.probed)
}

func (f *commandProbeCountingFS) FileExists(path tspath.RootedFilePath) bool {
	f.record(path.AsString())
	return f.FS.FileExists(path)
}

func (f *commandProbeCountingFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	f.record(path.AsString())
	return f.FS.DirectoryExists(path)
}

func (f *commandProbeCountingFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	f.record(path.AsString())
	return f.FS.Stat(path)
}

func (f *commandProbeCountingFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	f.record(path.AsString())
	return f.FS.ReadFile(path)
}

func TestCLILazyModuleResolutionZeroProbesAndImportParity(t *testing.T) {
	setupRepo := func(t *testing.T, fileCount int) (string, []string) {
		t.Helper()
		rawRoot := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(rawRoot); err == nil {
			rawRoot = resolved
		}
		root := tspath.NormalizePath(rawRoot)
		files := map[string]string{
			"package.json":                       `{"name":"cli-lazy-mod","version":"1.0.0","type":"module"}`,
			"node_modules/lazy-pkg/package.json": `{"name":"lazy-pkg","version":"1.0.0","main":"./index.js"}`,
			"node_modules/lazy-pkg/index.js":     "export const v = 1;\n",
			"src/dep.ts":                         "export const dep = 1;\n",
		}
		paths := make([]string, 0, fileCount)
		for i := range fileCount {
			rel := fmt.Sprintf("src/f_%03d.ts", i)
			if i == 0 {
				files[rel] = "import { v } from 'lazy-pkg';\nimport { dep } from './dep';\nimport { missing } from './never_exists';\nexport const out0 = [v, dep, missing];\n"
			} else {
				files[rel] = fmt.Sprintf("import { v } from 'lazy-pkg';\nimport { dep } from './dep';\nexport const out%d = [v, dep];\n", i)
			}
			paths = append(paths, tspath.ResolvePath(root, rel))
		}
		writeProgramTestFiles(t, rawRoot, files)
		return root, paths
	}

	// Single-batch (<= 192 files) and multi-batch streamed (> 192 files) runs
	// without module-resolving rules—including non-resolving import/* rules
	// such as import/first—must not probe node_modules/lazy-pkg or ./never_exists.
	for _, tc := range []struct {
		name      string
		fileCount int
		fix       bool
		typeCheck bool
		plugins   []string
		rules     rslintconfig.Rules
	}{
		{name: "single_batch_one_shot", fileCount: 3, fix: false, rules: rslintconfig.Rules{"no-debugger": "error"}},
		{name: "single_batch_fix", fileCount: 3, fix: true, rules: rslintconfig.Rules{"no-debugger": "error"}},
		{name: "single_batch_type_check", fileCount: 3, fix: false, typeCheck: true, rules: rslintconfig.Rules{"no-debugger": "error"}},
		{name: "single_batch_non_resolving_import_rule", fileCount: 3, fix: false, plugins: []string{"import"}, rules: rslintconfig.Rules{"import/first": "error"}},
		{name: "streamed_multi_batch_one_shot", fileCount: 200, fix: false, rules: rslintconfig.Rules{"no-debugger": "error"}},
	} {
		t.Run("zero_probes/"+tc.name, func(t *testing.T) {
			root, paths := setupRepo(t, tc.fileCount)
			probeFS := &commandProbeCountingFS{FS: projectfs.NewCachedDiskFS()}
			entries := rslintconfig.RslintConfig{{
				Files:   []string{"src/**/*.ts"},
				Plugins: tc.plugins,
				Rules:   tc.rules,
			}}
			code, stdout, stderr := runLintCommandForTest(t, root, lintArgs{
				ConfigCatalog: explicitConfigCatalogForTest(root, entries),
				AllowFiles:    paths,
				Format:        "jsonline",
				NoColor:       true,
				Fix:           tc.fix,
				TypeCheck:     tc.typeCheck,
				FS:            probeFS,
			})
			if code != 0 || stderr != "" || strings.TrimSpace(stdout) != "" {
				t.Fatalf("unexpected CLI output: code=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
			for _, probed := range probeFS.snapshot() {
				if strings.Contains(probed, "node_modules/lazy-pkg") || strings.Contains(probed, "never_exists") {
					t.Fatalf("CLI without module-resolving rules eagerly probed %q", probed)
				}
			}
		})
	}

	// Regression: on disk-backed CLI runs where a batch enables a rule with
	// RequiresModuleResolution: true (such as import/no-self-import), direct
	// imports stay eager during LoadCLI so files created on disk after loading
	// (for example in CompleteConfigActivation) cannot alter the Program's
	// point-in-time module resolution snapshot.
	for _, tc := range []struct {
		name      string
		entries   rslintconfig.RslintConfig
		ruleFlags []string
	}{
		{
			name: "configured_import_no_self_import",
			entries: rslintconfig.RslintConfig{{
				Files:   []string{"pkg/**/*.js"},
				Plugins: []string{"import"},
				Rules:   rslintconfig.Rules{"import/no-self-import": "error"},
			}},
		},
		{
			name: "cli_rule_flag_override",
			entries: rslintconfig.RslintConfig{{
				Files:   []string{"pkg/**/*.js"},
				Plugins: []string{"import"},
				Rules:   rslintconfig.Rules{"import/first": "error"},
			}},
			ruleFlags: []string{"import/no-self-import:error"},
		},
	} {
		t.Run("post_load_candidate_creation_preserves_snapshot/"+tc.name, func(t *testing.T) {
			rawRoot := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(rawRoot); err == nil {
				rawRoot = resolved
			}
			root := tspath.NormalizePath(rawRoot)
			writeProgramTestFiles(t, rawRoot, map[string]string{
				"package.json": `{"name":"cli-self-import-snapshot","version":"1.0.0","type":"module"}`,
				"pkg/index.js": "import '../pkg';\n",
			})
			pkgIndexPath := tspath.ResolvePath(root, "pkg/index.js")
			pkgSiblingPath := filepath.Join(rawRoot, "pkg.js")

			activated := false
			code, stdout, stderr := runLintCommandForTest(t, root, lintArgs{
				ConfigCatalog: explicitConfigCatalogForTest(root, tc.entries),
				AllowFiles:    []string{pkgIndexPath},
				RuleFlags:     tc.ruleFlags,
				Format:        "jsonline",
				NoColor:       true,
				CompleteConfigActivation: func() error {
					activated = true
					return os.WriteFile(pkgSiblingPath, []byte("export const createdAfterLoad = true;\n"), 0o644)
				},
			})
			if !activated {
				t.Fatal("expected CompleteConfigActivation to run")
			}
			if code != 1 || stderr != "" {
				t.Fatalf("expected exit code 1 with 1 self-import diagnostic after post-load pkg.js creation: code=%d stderr=%q stdout=%q", code, stderr, stdout)
			}
			lines := strings.Split(strings.TrimSpace(stdout), "\n")
			if len(lines) != 1 {
				t.Fatalf("expected exactly 1 diagnostic, got %d: %q", len(lines), stdout)
			}
			var row struct {
				RuleName string `json:"ruleName"`
				FilePath string `json:"filePath"`
			}
			if err := json.Unmarshal([]byte(lines[0]), &row); err != nil {
				t.Fatalf("invalid jsonline %q: %v", lines[0], err)
			}
			if row.RuleName != "import/no-self-import" || row.FilePath != "pkg/index.js" {
				t.Fatalf("unexpected diagnostic: %+v", row)
			}
		})
	}

	t.Run("lazy_module_resolution_predicate", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		entries := rslintconfig.RslintConfig{
			{
				Files: []string{"src/none.ts"},
				Rules: rslintconfig.Rules{},
			},
			{
				Files: []string{"src/syntax.ts"},
				Rules: rslintconfig.Rules{"no-debugger": "error"},
			},
			{
				Files:   []string{"src/import-non-resolving.ts"},
				Plugins: []string{"import"},
				Rules:   rslintconfig.Rules{"import/first": "error"},
			},
			{
				Files:   []string{"src/import-resolving.ts"},
				Plugins: []string{"import"},
				Rules:   rslintconfig.Rules{"import/no-self-import": "error"},
			},
			{
				Files:   []string{"src/import-disabled.ts"},
				Plugins: []string{"import"},
				Rules:   rslintconfig.Rules{"import/no-self-import": "error"},
			},
			{
				Files: []string{"src/import-disabled.ts"},
				Rules: rslintconfig.Rules{"import/no-self-import": "off"},
			},
			{
				Files:   []string{"src/plugin-only.ts"},
				Plugins: []string{"custom"},
				Rules:   rslintconfig.Rules{"custom/resolve-like": "error"},
			},
			{
				Files:   []string{"src/plugin-shadowed-native.ts"},
				Plugins: []string{"import"},
				Rules:   rslintconfig.Rules{"import/no-self-import": "error"},
			},
		}
		catalog, _ := rules.All().ForESLintPlugins([]rslintconfig.EslintPluginEntry{
			{Prefix: "custom", RuleNames: []string{"resolve-like"}},
			{Prefix: "import", RuleNames: []string{"no-self-import"}},
		})
		configMap := map[string]rslintconfig.RslintConfig{root: entries}
		resolver := configLint.NewResolver(configLint.ResolverOptions{
			ConfigsByOwner:       configMap,
			Config:               entries,
			ConfigDirectory:      root,
			DefaultRootDirectory: root,
			Catalog:              catalog,
			PathSpaces:           rslintconfig.NewPathSpaceSnapshot(configMap, nil),
		})
		predicate := resolver.LazyModuleResolutionPredicate()
		for _, tc := range []struct {
			rel   string
			owner string
			want  bool
		}{
			{rel: "src/none.ts", owner: root, want: true},
			{rel: "src/syntax.ts", owner: root, want: true},
			{rel: "src/import-non-resolving.ts", owner: root, want: true},
			{rel: "src/import-resolving.ts", owner: root, want: false},
			{rel: "src/import-disabled.ts", owner: root, want: true},
			{rel: "src/plugin-only.ts", owner: root, want: true},
			{rel: "src/plugin-shadowed-native.ts", owner: root, want: false},
			{rel: "src/unmatched.ts", owner: root, want: true},
			{rel: "src/unknown-owner.ts", owner: root + "/other", want: false},
		} {
			file := pluginTargetForTest(tspath.ResolvePath(root, tc.rel), tc.owner)
			if got := predicate(file); got != tc.want {
				t.Errorf("LazyModuleResolutionPredicate(%s) = %v, want %v", tc.rel, got, tc.want)
			}
		}
	})

	// With import/* rules enabled, single-batch, streamed multi-batch (exercising
	// ReleaseSnapshotsWhenComplete), and --fix must resolve lazily with exact parity.
	for _, tc := range []struct {
		name      string
		fileCount int
	}{
		{name: "single_batch", fileCount: 3},
		{name: "streamed_multi_batch", fileCount: 200},
	} {
		t.Run("import_rules_parity/"+tc.name, func(t *testing.T) {
			root, paths := setupRepo(t, tc.fileCount)
			entries := rslintconfig.RslintConfig{{
				Files:   []string{"src/**/*.ts"},
				Plugins: []string{"import"},
				Rules:   rslintconfig.Rules{"import/no-unresolved": "error"},
			}}
			code, stdout, stderr := runLintCommandForTest(t, root, lintArgs{
				ConfigCatalog: explicitConfigCatalogForTest(root, entries),
				AllowFiles:    paths,
				Format:        "jsonline",
				NoColor:       true,
			})
			if code != 1 || stderr != "" {
				t.Fatalf("CLI import/no-unresolved: code=%d stderr=%q stdout=%q", code, stderr, stdout)
			}
			lines := strings.Split(strings.TrimSpace(stdout), "\n")
			if len(lines) != 1 {
				t.Fatalf("expected exactly 1 unresolved diagnostic (for ./never_exists), got %d: %q", len(lines), stdout)
			}
			var row struct {
				RuleName string `json:"ruleName"`
				FilePath string `json:"filePath"`
				Message  string `json:"message"`
			}
			if err := json.Unmarshal([]byte(lines[0]), &row); err != nil {
				t.Fatalf("invalid jsonline %q: %v", lines[0], err)
			}
			if row.RuleName != "import/no-unresolved" || row.FilePath != "src/f_000.ts" || !strings.Contains(row.Message, "./never_exists") {
				t.Fatalf("unexpected diagnostic: %+v", row)
			}
		})
	}

	t.Run("import_no_duplicates_autofix", func(t *testing.T) {
		rawRoot := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(rawRoot); err == nil {
			rawRoot = resolved
		}
		root := tspath.NormalizePath(rawRoot)
		writeProgramTestFiles(t, rawRoot, map[string]string{
			"package.json": `{"name":"cli-lazy-fix","version":"1.0.0","type":"module"}`,
			"src/dep.ts":   "export const a = 1;\nexport const b = 2;\n",
			"src/entry.ts": "import { a } from './dep';\nimport { b } from './dep';\nexport const sum = a + b;\n",
		})
		entryPath := tspath.ResolvePath(root, "src/entry.ts")
		entries := rslintconfig.RslintConfig{{
			Files:   []string{"src/**/*.ts"},
			Plugins: []string{"import"},
			Rules:   rslintconfig.Rules{"import/no-duplicates": "error"},
		}}
		code, stdout, stderr := runLintCommandForTest(t, root, lintArgs{
			ConfigCatalog: explicitConfigCatalogForTest(root, entries),
			AllowFiles:    []string{entryPath},
			Format:        "jsonline",
			NoColor:       true,
			Fix:           true,
		})
		if code != 0 || stderr != "" || strings.TrimSpace(stdout) != "" {
			t.Fatalf("CLI --fix import/no-duplicates: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		fixed, err := os.ReadFile(filepath.FromSlash(entryPath))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(fixed), "from './dep'") != 1 {
			t.Fatalf("expected merged duplicate import, got:\n%s", fixed)
		}
	})

	// Regression: when a streamed multi-batch CLI run enables a cross-file rule
	// (such as import/no-cycle) only in a later batch, earlier batches sharing
	// the same RootUniverse must still resolve direct imports eagerly so a
	// package.json entry-point change after batch 0 loads cannot hide a
	// load-time cycle.
	t.Run("cross_batch_cycle_preserves_snapshot_after_package_json_redirect", func(t *testing.T) {
		const fillerCount = 191 // a.js + 191 fillers + pkg/src/z.js = 193 -> 2 streamed batches (97 + 96)
		rawRoot := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(rawRoot); err == nil {
			rawRoot = resolved
		}
		root := tspath.NormalizePath(rawRoot)
		files := map[string]string{
			"package.json":         `{"name":"cli-cross-batch-cycle","version":"1.0.0","type":"module"}`,
			"a.js":                 "import './pkg';\n",
			"pkg/package.json":     `{"main":"./src/z.js"}`,
			"pkg/src/package.json": `{"type":"module"}`,
			"pkg/src/z.js":         "import '../../a.js';\n",
			"pkg/src/leaf.js":      "export const leaf = 1;\n",
		}
		paths := make([]string, 0, fillerCount+2)
		aPath := tspath.ResolvePath(root, "a.js")
		zPath := tspath.ResolvePath(root, "pkg/src/z.js")
		paths = append(paths, aPath)
		for i := range fillerCount {
			rel := fmt.Sprintf("f_%03d.js", i)
			files[rel] = fmt.Sprintf("export const v%d = %d;\n", i, i)
			paths = append(paths, tspath.ResolvePath(root, rel))
		}
		paths = append(paths, zPath)
		writeProgramTestFiles(t, rawRoot, files)

		entries := rslintconfig.RslintConfig{
			{
				Files:   []string{"a.js"},
				Plugins: []string{"mock"},
				Rules:   rslintconfig.Rules{"mock/on-a": "error"},
			},
			{
				Files: []string{"f_*.js"},
				Rules: rslintconfig.Rules{"no-debugger": "error"},
			},
			{
				Files:   []string{"pkg/src/z.js"},
				Plugins: []string{"import"},
				Rules:   rslintconfig.Rules{"import/no-cycle": "error"},
			},
		}
		catalog := explicitConfigCatalogForTest(root, entries)
		catalog.EslintPlugins = []rslintconfig.EslintPluginEntry{{
			Prefix:    "mock",
			RuleNames: []string{"on-a"},
		}}

		pkgJSONDiskPath := filepath.Join(rawRoot, "pkg", "package.json")
		var redirected atomic.Bool
		dispatch := linter.EslintPluginDispatchFunc(func(_ context.Context, req linter.EslintPluginLintRequest) (*linter.EslintPluginLintResult, error) {
			results := make([]linter.EslintPluginFileResult, len(req.Files))
			for i, f := range req.Files {
				results[i] = linter.EslintPluginFileResult{FilePath: f.Path}
				if tspath.NormalizePath(f.Path) == aPath {
					if err := os.WriteFile(pkgJSONDiskPath, []byte(`{"main":"./src/leaf.js"}`), 0o644); err != nil {
						return nil, fmt.Errorf("redirect pkg/package.json: %w", err)
					}
					redirected.Store(true)
				}
			}
			return &linter.EslintPluginLintResult{Results: results}, nil
		})

		code, stdout, stderr := runLintCommandWithDispatcherForTest(t, root, lintArgs{
			ConfigCatalog:  catalog,
			AllowFiles:     paths,
			Format:         "jsonline",
			NoColor:        true,
			SingleThreaded: true,
		}, dispatch)
		if !redirected.Load() {
			t.Fatal("expected mock plugin on a.js to redirect pkg/package.json after batch 0 loaded")
		}
		if code != 1 || stderr != "" {
			t.Fatalf("expected exit code 1 with 1 import/no-cycle diagnostic after post-load manifest redirect: code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		lines := strings.Split(strings.TrimSpace(stdout), "\n")
		if len(lines) != 1 {
			t.Fatalf("expected exactly 1 diagnostic, got %d: %q", len(lines), stdout)
		}
		var row struct {
			RuleName string `json:"ruleName"`
			FilePath string `json:"filePath"`
		}
		if err := json.Unmarshal([]byte(lines[0]), &row); err != nil {
			t.Fatalf("invalid jsonline %q: %v", lines[0], err)
		}
		if row.RuleName != "import/no-cycle" || row.FilePath != "pkg/src/z.js" {
			t.Fatalf("unexpected diagnostic: %+v", row)
		}
	})
}

func TestRunDirectWasmCLI(t *testing.T) {
	t.Run("explicit --cli returns exit code 2", func(t *testing.T) {
		var stderr bytes.Buffer
		if code := runDirectWasmCLI(nil, true, &stderr); code != 2 {
			t.Fatalf("exit code = %d, want 2", code)
		}
		if got := strings.TrimSpace(stderr.String()); got != "--cli is not supported on js/wasm" {
			t.Fatalf("stderr = %q, want %q", got, "--cli is not supported on js/wasm")
		}
	})

	t.Run("explicit --cli rejects even with --help", func(t *testing.T) {
		var stderr bytes.Buffer
		if code := runDirectWasmCLI([]string{"--help"}, true, &stderr); code != 2 {
			t.Fatalf("exit code = %d, want 2", code)
		}
		if got := strings.TrimSpace(stderr.String()); got != "--cli is not supported on js/wasm" {
			t.Fatalf("stderr = %q, want %q", got, "--cli is not supported on js/wasm")
		}
	})

	t.Run("direct --help prints usage and returns exit code 0", func(t *testing.T) {
		var stderr bytes.Buffer
		if code := runDirectWasmCLI([]string{"--help"}, false, &stderr); code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if got := stderr.String(); got != usage {
			t.Fatalf("stderr did not match usage banner: got %q", got)
		}
	})
}
