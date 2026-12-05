//go:build !js

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
			{"--format", "-c", "a.js"},
			{"--rule", "-quiet", "a.js"},
			{"--cpuprof", "-fix", "a.js"},
			{"a.js", "--config"},
			{"a.js", "-c"},
			{"--config="},
			{"--config", ""},
			{"a.js", "--rule"},
			{"--rule", "--fix", "a.js"},
			{"a.js", "--suppress-rule"},
			{"a.js", "--suppressions-location"},
			{"--format", "stylish", "a.js"},
			{"--init=maybe", "a.js"},
			{"--init=1", "a.js"},
		} {
			if _, _, code := parseLintFlags(argv); code != 2 {
				t.Errorf("parseLintFlags(%v) exit code = %d, want 2", argv, code)
			}
		}
	})

	t.Run("empty string values remain allowed for suppression flags", func(t *testing.T) {
		args, _, code := parseLintFlags([]string{
			"a.js", "--suppressions-location", "", "--suppress-rule", "",
		})
		if code != 0 || args.Suppressions.Mode != suppressions.Record || args.Suppressions.Location != "" {
			t.Fatalf("unexpected result: args=%+v code=%d", args, code)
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
}
