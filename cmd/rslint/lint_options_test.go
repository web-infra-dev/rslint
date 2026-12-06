//go:build !js

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/web-infra-dev/rslint/internal/suppressions"
)

func TestParseLintFlagsOrderIndependentAndTerminator(t *testing.T) {
	t.Run("interspersed flags and positionals", func(t *testing.T) {
		args, help, code := parseLintFlags([]string{
			"src/a.ts",
			"--format", "jsonline",
			"--rule", "no-console: error",
			"src/b.ts",
			"--rule=no-debugger: off",
			"--quiet",
			"-c", "custom.mjs",
			"--max-warnings", "-1",
			"--cpuprof", "-cpu.pprof",
			"--suppressions-location=-custom.json",
			"--singleThreaded",
		})
		if code != 0 || help {
			t.Fatalf("code=%d help=%t, want 0/false", code, help)
		}
		if args.Format != "jsonline" || !args.Quiet || !args.SingleThreaded || args.MaxWarnings != -1 {
			t.Fatalf("unexpected parsed flags: %+v", args)
		}
		if args.ConfigPath != "custom.mjs" || args.CpuprofOut != "-cpu.pprof" || args.Suppressions.Location != "-custom.json" {
			t.Fatalf("unexpected string flags: %+v", args)
		}
		if !slices.Equal(args.RuleFlags, []string{"no-console: error", "no-debugger: off"}) {
			t.Fatalf("ruleFlags = %v", args.RuleFlags)
		}
		if !slices.Equal(args.Positional, []string{"src/a.ts", "src/b.ts"}) {
			t.Fatalf("positional = %v, want [src/a.ts src/b.ts]", args.Positional)
		}
	})

	t.Run("option terminator preserves flag-like args and second terminator", func(t *testing.T) {
		args, _, code := parseLintFlags([]string{
			"src/a.ts",
			"--rule", "no-console: error",
			"--",
			"--not-a-flag",
			"--",
			"src/b.ts",
		})
		if code != 0 {
			t.Fatalf("code = %d, want 0", code)
		}
		if !slices.Equal(args.RuleFlags, []string{"no-console: error"}) {
			t.Fatalf("ruleFlags = %v", args.RuleFlags)
		}
		wantPos := []string{"src/a.ts", "--not-a-flag", "--", "src/b.ts"}
		if !slices.Equal(args.Positional, wantPos) {
			t.Fatalf("positional = %v, want %v", args.Positional, wantPos)
		}

		// `--` before `--help` / `--init` treats them as positional filenames.
		for _, argv := range [][]string{
			{"--", "--help"},
			{"--", "--init"},
		} {
			gotArgs, gotHelp, gotCode := parseLintFlags(argv)
			if gotCode != 0 || gotHelp || gotArgs.Init || !slices.Equal(gotArgs.Positional, argv[1:]) {
				t.Fatalf("parseLintFlags(%v) = help:%t init:%t pos:%v code:%d", argv, gotHelp, gotArgs.Init, gotArgs.Positional, gotCode)
			}
		}

		// Trailing `--` with no positionals and negated suppression flags after positionals.
		gotArgs, _, gotCode := parseLintFlags([]string{
			"a.js", "--no-suppress-all", "--no-prune-suppressions=false", "--",
		})
		if gotCode != 0 || !slices.Equal(gotArgs.Positional, []string{"a.js"}) || gotArgs.Suppressions.Mode != suppressions.Prune {
			t.Fatalf("unexpected trailing/negated result: args=%+v code=%d", gotArgs, gotCode)
		}

		// Repeated --config uses last value, and attached `-cPATH` (including `=`) works.
		repArgs, _, repCode := parseLintFlags([]string{"--config", "a.mjs", "-c", "b.mjs"})
		if repCode != 0 || repArgs.ConfigPath != "b.mjs" {
			t.Fatalf("repeated --config = %q code=%d, want b.mjs/0", repArgs.ConfigPath, repCode)
		}
		repEmptyThenValid, _, repEmptyCode := parseLintFlags([]string{"--config=", "--config", "b.mjs"})
		if repEmptyCode != 0 || repEmptyThenValid.ConfigPath != "b.mjs" {
			t.Fatalf("--config= then --config b.mjs = %q code=%d, want b.mjs/0", repEmptyThenValid.ConfigPath, repEmptyCode)
		}
		for _, tc := range []struct {
			arg  string
			want string
		}{
			{"-c./custom.mjs", "./custom.mjs"},
			{"-c./a=b.mjs", "./a=b.mjs"},
			{"-c-foo.mjs", "-foo.mjs"},
		} {
			gotAttached, _, attachedCode := parseLintFlags([]string{tc.arg, "input.js"})
			if attachedCode != 0 || gotAttached.ConfigPath != tc.want || !slices.Equal(gotAttached.Positional, []string{"input.js"}) {
				t.Fatalf("parseLintFlags(%q) = config:%q pos:%v code:%d, want %q/[input.js]/0",
					tc.arg, gotAttached.ConfigPath, gotAttached.Positional, attachedCode, tc.want)
			}
		}
	})

	t.Run("optional --timing value respects positionals and terminator", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			argv      []string
			wantLimit int
			wantPos   []string
		}{
			{"bare before file", []string{"--timing", "src/a.ts"}, 0, []string{"src/a.ts"}},
			{"bare at end", []string{"src/a.ts", "--timing"}, 0, []string{"src/a.ts"}},
			{"count after file", []string{"src/a.ts", "--timing", "20"}, 20, []string{"src/a.ts"}},
			{"all before file", []string{"--timing", "all", "src/a.ts"}, 0, []string{"src/a.ts"}},
			{"does not look past --", []string{"--timing", "--", "10"}, 0, []string{"10"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				args, _, code := parseLintFlags(tc.argv)
				if code != 0 || !args.Timing || args.TimingLimit != tc.wantLimit || !slices.Equal(args.Positional, tc.wantPos) {
					t.Fatalf("parseLintFlags(%v) = timing:%t limit:%d pos:%v code:%d",
						tc.argv, args.Timing, args.TimingLimit, args.Positional, code)
				}
			})
		}
	})

	t.Run("missing values and invalid inline booleans fail uniformly", func(t *testing.T) {
		for _, argv := range [][]string{
			{"a.js", "--format"},
			{"--format", "--fix", "a.js"},
			{"--format", "--unknown"},
			{"--unknown", "--format"},
			{"--format", "-c", "a.js"},
			{"--rule", "-quiet", "a.js"},
			{"--cpuprof", "-fix", "a.js"},
			{"a.js", "--max-warnings"},
			{"--max-warnings", "--fix"},
			{"a.js", "--trace"},
			{"a.js", "--cpuprof"},
			{"a.js", "--config"},
			{"--config", "--", "a.js"},
			{"a.js", "-c"},
			{"a.js", "--rule"},
			{"--rule", "--fix", "a.js"},
			{"a.js", "--suppress-rule"},
			{"a.js", "--suppressions-location"},
			{"--format", "stylish", "a.js"},
			{"--init=maybe", "a.js"},
			{"--init=1", "a.js"},
			{"--init", "--init=maybe"},
			{"--help", "--help=false", "--format", "--unknown"},
			{"--c./custom.mjs", "a.js"},
			{"--start-time", "123"},
		} {
			if _, _, code := parseLintFlags(argv); code != 2 {
				t.Errorf("parseLintFlags(%v) exit code = %d, want 2", argv, code)
			}
		}
	})

	t.Run("empty string values remain allowed for suppression, config, and timing flags", func(t *testing.T) {
		args, _, code := parseLintFlags([]string{
			"a.js", "--suppressions-location", "", "--suppress-rule", "",
		})
		if code != 0 || args.Suppressions.Mode != suppressions.Record || args.Suppressions.Location != "" {
			t.Fatalf("unexpected result: args=%+v code=%d", args, code)
		}

		for _, argv := range [][]string{
			{"--config=", "a.js"},
			{"--config", "", "a.js"},
			{"--config", "a.mjs", "--config=", "a.js"},
			{"-c=", "a.js"},
		} {
			cfgArgs, _, cfgCode := parseLintFlags(argv)
			if cfgCode != 0 || cfgArgs.ConfigPath != "" || !slices.Equal(cfgArgs.Positional, []string{"a.js"}) {
				t.Fatalf("parseLintFlags(%v) = config:%q pos:%v code:%d, want empty/[a.js]/0",
					argv, cfgArgs.ConfigPath, cfgArgs.Positional, cfgCode)
			}
		}

		timingArgs, _, timingCode := parseLintFlags([]string{"--timing=", "a.js"})
		if timingCode != 0 || timingArgs.Timing || timingArgs.TimingLimit != 0 || !slices.Equal(timingArgs.Positional, []string{"a.js"}) {
			t.Fatalf("parseLintFlags(--timing= a.js) = timing:%t limit:%d pos:%v code:%d",
				timingArgs.Timing, timingArgs.TimingLimit, timingArgs.Positional, timingCode)
		}

		// Deferred format validation allows an explicit IPC host to override an
		// invalid argv format via init.format before validation runs.
		deferredArgs, _, deferredCode := parseLintFlagsWithOptions([]string{"--format=stylish", "a.js"}, false)
		if deferredCode != 0 || deferredArgs.Format != "stylish" || !slices.Equal(deferredArgs.Positional, []string{"a.js"}) {
			t.Fatalf("parseLintFlagsWithOptions(deferred) = format:%q pos:%v code:%d",
				deferredArgs.Format, deferredArgs.Positional, deferredCode)
		}
	})

	t.Run("disabled booleans and help/init priority", func(t *testing.T) {
		args, help, code := parseLintFlags([]string{
			"--singleThreaded=false", "--help=false", "--init=false", "a.js",
		})
		if code != 0 || help || args.Init || args.SingleThreaded || !slices.Equal(args.Positional, []string{"a.js"}) {
			t.Fatalf("unexpected disabled booleans: args=%+v help=%t code=%d", args, help, code)
		}

		for _, argv := range [][]string{
			{"--help", "--format", "stylish"},
			{"-h", "--format", "stylish"},
			{"--help", "--config"},
			{"--format", "--help"},
			{"--format", "-h", "a.js"},
			{"--format", "-help", "a.js"},
			{"--config", "-help"},
			{"--help", "--init=maybe"},
			{"--help", "--init"},
			{"--init", "--help"},
		} {
			_, gotHelp, gotCode := parseLintFlags(argv)
			if gotCode != 0 || !gotHelp {
				t.Errorf("parseLintFlags(%v) = help:%t code:%d, want true/0", argv, gotHelp, gotCode)
			}
		}

		for _, argv := range [][]string{
			{"--init", "--format", "stylish"},
			{"--init", "--type-check-only", "--fix"},
			{"--init", "--config"},
			{"--config", "-init"},
			{"--init", "--max-warnings=oops"},
			{"--init", "--unknown"},
		} {
			gotArgs, _, gotCode := parseLintFlags(argv)
			if gotCode != 0 || !gotArgs.Init {
				t.Errorf("parseLintFlags(%v) = init:%t code:%d, want true/0", argv, gotArgs.Init, gotCode)
			}
		}
	})
}

func TestValidateExplicitConfigPath(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{
		"a.js", "b.mjs", "c.cjs", "d.ts", "e.mts", "f.cts",
		"legacy.json", "legacy.jsonc", "notes.yaml",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(""), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	subDir := filepath.Join(root, "dir-as-config")
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"a.js", "b.mjs", "c.cjs", "d.ts", "e.mts", "f.cts"} {
		resolved, err := validateExplicitConfigPath(name, root)
		if err != nil {
			t.Fatalf("validateExplicitConfigPath(%q): unexpected error %v", name, err)
		}
		want := filepath.Join(root, name)
		if resolved != want {
			t.Fatalf("validateExplicitConfigPath(%q) = %q, want %q", name, resolved, want)
		}
	}

	if _, err := validateExplicitConfigPath("missing.mjs", root); err == nil || !strings.Contains(err.Error(), "config file not found") {
		t.Fatalf("missing config error = %v, want config file not found", err)
	}
	if _, err := validateExplicitConfigPath("dir-as-config", root); err == nil || !strings.Contains(err.Error(), "is a directory") {
		t.Fatalf("directory config error = %v, want directory error", err)
	}
	for _, legacy := range []string{"legacy.json", "legacy.jsonc"} {
		_, err := validateExplicitConfigPath(legacy, root)
		if err == nil || !strings.Contains(err.Error(), "unsupported config file") || !strings.Contains(err.Error(), "rslint --init") {
			t.Fatalf("%s error = %v, want unsupported config file with rslint --init hint", legacy, err)
		}
	}
	if _, err := validateExplicitConfigPath("notes.yaml", root); err == nil || !strings.Contains(err.Error(), "unsupported config file") || strings.Contains(err.Error(), "rslint --init") {
		t.Fatalf("notes.yaml error = %v, want unsupported config file without JSON migration hint", err)
	}
	if err := os.WriteFile(filepath.Join(root, "rslint"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := validateExplicitConfigPath("rslint", root); err == nil || !strings.Contains(err.Error(), "unsupported config file") {
		t.Fatalf("extensionless config error = %v, want unsupported config file", err)
	}
}

func TestMissingValueErrorNotMaskedByLaterUnknownFlag(t *testing.T) {
	// Capture stderr directly to ensure `--format --unknown` reports the
	// missing value for `--format` rather than an unknown-flag + usage dump.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	origStderr := os.Stderr
	os.Stderr = w
	_, _, code := parseLintFlags([]string{"--format", "--unknown"})
	os.Stderr = origStderr
	_ = w.Close()
	buf := new(strings.Builder)
	tmp := make([]byte, 4096)
	for {
		n, readErr := r.Read(tmp)
		if n > 0 {
			buf.Write(tmp[:n])
		}
		if readErr != nil {
			break
		}
	}
	_ = r.Close()
	if code != 2 {
		t.Fatalf("code = %d, want 2", code)
	}
	got := buf.String()
	if !strings.Contains(got, "expected a value for --format") {
		t.Fatalf("stderr = %q, want missing value error for --format", got)
	}
	if strings.Contains(got, "flag provided but not defined") {
		t.Fatalf("stderr = %q, later unknown flag masked missing-value error", got)
	}
}

func TestRunIPCCommandDirectBadFlagFailsFastWithoutInit(t *testing.T) {
	cli, _ := newCLIChannelPair(t)
	done := make(chan int, 1)
	go func() {
		done <- runIPCCommand(cli, []string{"--not-a-real-flag"}, false)
	}()
	select {
	case code := <-done:
		if code != 2 {
			t.Fatalf("code = %d, want 2", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("direct bad-flag runIPCCommand blocked waiting for init")
	}
}

func TestInitSkipsProfilingSetup(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	code := handleLintCommand(lintArgs{
		Init:       true,
		TraceOut:   filepath.Join(dir, "nonexistent", "trace.out"),
		CpuprofOut: filepath.Join(dir, "nonexistent", "cpu.prof"),
	}, t.Context(), nil)
	if code != 0 {
		t.Fatalf("handleLintCommand(--init --trace ...) = %d, want 0", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "rslint.config.mjs")); err != nil {
		t.Fatalf("expected rslint.config.mjs to be created: %v", err)
	}
}
