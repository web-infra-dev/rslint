package unicode_bom

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/testutil"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
	"github.com/web-infra-dev/rslint/internal/utils/sourcebom"
	"gotest.tools/v3/assert"
)

// TestUnicodeBomOnDisk lints real files through the real file system. Every
// other test in this package hands the rule its source as caller-supplied
// content; a file read off disk reaches the rule by a different route, and the
// answer has to be the same one.
func TestUnicodeBomOnDisk(t *testing.T) {
	t.Parallel()

	const source = "var a = 123;\n"

	for _, tc := range []struct {
		name       string
		bytes      string
		wantText   string
		wantReport bool
	}{
		{name: "utf-8 mark", bytes: "\uFEFF" + source, wantReport: true},
		// A UTF-16 file is decoded to UTF-8 and loses its mark on the way, so
		// it counts as marked just like a UTF-8 one.
		{name: "utf-16 mark", bytes: "\xFF\xFE" + utf16LE(source), wantReport: true},
		{name: "utf-16 big-endian mark", bytes: "\xFE\xFF" + utf16BE(source), wantReport: true},
		// The raw UTF-16 byte count equals the decoded UTF-8 byte count here.
		// Non-ASCII text must therefore stay on the authoritative header path.
		{name: "equal-length utf-16 mark", bytes: "\xFF\xFE" + utf16LE("日本"), wantText: "日本", wantReport: true},
		{name: "no mark", bytes: source},
		{name: "no mark with non-ascii text", bytes: "const 日本 = 1;\n"},
		// Real-user: eslint#6580 / #4878 — files written by Windows editors
		// where the mark sits ahead of a shebang.
		{
			name:       "mark ahead of a shebang",
			bytes:      "\uFEFF#!/usr/bin/env node\n" + source,
			wantText:   "#!/usr/bin/env node\n" + source,
			wantReport: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			filePath := writeFixture(t, tc.bytes)
			diagnostics := lintOnDisk(t, filePath)

			if !tc.wantReport {
				assert.Equal(t, 0, len(diagnostics), "expected no diagnostic")
				return
			}

			assert.Equal(t, 1, len(diagnostics))
			assert.Equal(t, "Unexpected Unicode BOM (Byte Order Mark).", diagnostics[0].Message.Description)
			wantText := tc.wantText
			if wantText == "" {
				wantText = source
			}
			assert.Equal(t, wantText, diagnostics[0].SourceFile.Text(),
				"the mark never reaches the source text")
		})
	}
}

// TestUnicodeBomUnmarkedDiskFastPath proves that an unchanged, unmarked ASCII
// disk file on a plain (non-BOM-provider) VFS uses the metadata fast path
// cleanly, while an explicit sourcebom.BOMSource provider takes precedence over
// the disk size check.
func TestUnicodeBomUnmarkedDiskFastPath(t *testing.T) {
	t.Parallel()

	const source = "var a = 123;\n"
	filePath := writeFixture(t, source)

	t.Run("plain-disk-vfs", func(t *testing.T) {
		t.Parallel()
		fs := &statCountingPlainFS{FS: bundled.WrapFS(cachedvfs.From(osvfs.FS()))}
		assert.Equal(t, 0, len(lintFile(t, filePath, fs)))
		assert.Assert(t, fs.statCalls.Load() > 0, "plain VFS should use the metadata fast path")
	})

	t.Run("bom-source-overrides-disk-size-match", func(t *testing.T) {
		t.Parallel()
		fs := &bomOverrideFS{FS: bundled.WrapFS(cachedvfs.From(osvfs.FS())), hasBOM: true}
		diagnostics := lintFile(t, filePath, fs)
		assert.Equal(t, 1, len(diagnostics))
		assert.Equal(t, "unexpected", diagnostics[0].Message.Id)
		assert.Equal(t, int64(1), fs.calls.Load())
	})
}

// TestUnicodeBomFastPathDefersToOverlay ensures a virtual source remains
// authoritative even when it shadows a real disk file whose metadata would
// otherwise qualify for the shortcut.
func TestUnicodeBomFastPathDefersToOverlay(t *testing.T) {
	t.Parallel()

	const source = "var a = 123;\n"
	filePath := writeFixture(t, source)
	fs := hostfs.NewOverlayVFS(
		bundled.WrapFS(cachedvfs.From(osvfs.FS())),
		map[string]string{filePath: sourcebom.BOM + source},
	)

	diagnostics := lintFile(t, filePath, fs)
	assert.Equal(t, 1, len(diagnostics))
	assert.Equal(t, "unexpected", diagnostics[0].Message.Id)
}

// TestUnicodeBomFastPathRejectsStaleStat covers the BOM-only rewrite used by
// multi-pass fixing. cachedvfs can still hold the marked file's old size; that
// metadata must not make the newly unmarked source look marked again.
func TestUnicodeBomFastPathRejectsStaleStat(t *testing.T) {
	t.Parallel()

	const source = "var a = 123;\n"
	filePath := writeFixture(t, sourcebom.BOM+source)
	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	assert.Assert(t, fs.Stat(tspath.RootedPathFromAbsolute(filePath)) != nil, "failed to prime the VFS stat cache")
	assert.NilError(t, os.WriteFile(filePath, []byte(source), 0o644))

	assert.Equal(t, 0, len(lintFile(t, filePath, fs)),
		"stale marked-file metadata must fall back to the current header")
}

// TestUnicodeBomFixRewritesFile walks a marked file through a full lint, fix
// and write cycle the way the CLI does — putting the mark back in front of the
// parsed text before fixing, because that is what the file holds — then lints
// the written bytes again.
func TestUnicodeBomFixRewritesFile(t *testing.T) {
	t.Parallel()

	const source = "var a = 123;\n"
	filePath := writeFixture(t, sourcebom.BOM+source)

	diagnostics := lintOnDisk(t, filePath)
	assert.Equal(t, 1, len(diagnostics))

	original := sourcebom.BOM + diagnostics[0].SourceFile.Text()
	fixed, _, wasFixed := engine.ApplyRuleFixes(original, diagnostics)
	assert.Assert(t, wasFixed, "the diagnostic must carry an applicable fix")
	assert.NilError(t, os.WriteFile(filePath, []byte(fixed), 0o644))

	written, err := os.ReadFile(filePath)
	assert.NilError(t, err)
	assert.Equal(t, source, string(written), "the written bytes must have lost the mark")

	assert.Equal(t, 0, len(lintOnDisk(t, filePath)),
		"the file must be clean once its own fix has been written back")
}

// TestUnicodeBomDoesNotObserveProgramOrExternalFS locks in framework layering:
// unicode-bom must read BOM state exclusively through ctx.HasBOM so it never
// poisons autofix caching with ObservedProgram/ObservedExternalFS and always
// records sourceBOM.Observed() for BOM-only invalidation.
func TestUnicodeBomDoesNotObserveProgramOrExternalFS(t *testing.T) {
	t.Parallel()

	const source = "var a = 123;\n"
	cases := []struct {
		name    string
		content string
		makeFS  func(filePath string) vfs.FS
		wantBOM bool
	}{
		{
			name:    "bom-source-disk-clean",
			content: source,
			makeFS:  func(string) vfs.FS { return projectfs.NewCachedDiskFS() },
			wantBOM: false,
		},
		{
			name:    "bom-source-disk-marked",
			content: sourcebom.BOM + source,
			makeFS:  func(string) vfs.FS { return projectfs.NewCachedDiskFS() },
			wantBOM: true,
		},
		{
			name:    "non-bom-source-disk-ascii-fast-path",
			content: source,
			makeFS:  func(string) vfs.FS { return bundled.WrapFS(cachedvfs.From(osvfs.FS())) },
			wantBOM: false,
		},
		{
			name:    "overlay-marked",
			content: source,
			makeFS: func(filePath string) vfs.FS {
				return hostfs.NewOverlayVFS(
					bundled.WrapFS(cachedvfs.From(osvfs.FS())),
					map[string]string{filePath: sourcebom.BOM + source},
				)
			},
			wantBOM: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			filePath := writeFixture(t, tc.content)
			fs := tc.makeFS(filePath)
			host := hostfs.CreateCompilerHost(tspath.GetDirectoryPath(filePath), fs)
			rawProg, err := hostfs.CreateProgramFromOptionsLenient(true, &core.CompilerOptions{
				Module:       core.ModuleKindESNext,
				SkipLibCheck: core.TSTrue,
				Target:       core.ScriptTargetESNext,
			}, []string{filePath}, host)
			assert.NilError(t, err)

			prog := lintprogram.NewFromCompiler(rawProg)
			sf := prog.GetSourceFile(filePath)
			assert.Assert(t, sf != nil)

			tracker := &lintprogram.ExternalReadTracker{}
			sourceBOM := ruleruntime.NewSourceBOMForFile(prog.FS(), sf)
			var diagnostics []rule.RuleDiagnostic
			ctx := lintprogram.BindContext(rule.RuleContext{
				SourceFile: sf,
				BOM:        sourceBOM,
			}, prog.WithExternalReadTracker(tracker)).WithDiagnosticConsumer(
				UnicodeBomRule.Name,
				rule.SeverityError,
				rule.DiagnosticConsumer{
					Demand: rule.EditDemandAll,
					Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
				},
			)

			UnicodeBomRule.Run(ctx, []any{"never"})

			assert.Assert(t, !tracker.ObservedProgram(), "unicode-bom must not call program.FromContext")
			assert.Assert(t, !tracker.ObservedExternalFS(), "unicode-bom must not perform external FS reads via Program")
			assert.Assert(t, sourceBOM.Observed(), "unicode-bom must observe sourceBOM via ctx.HasBOM")
			if tc.wantBOM {
				assert.Equal(t, 1, len(diagnostics))
			} else {
				assert.Equal(t, 0, len(diagnostics))
			}
		})
	}
}

// TestUnicodeBomAllowsAutofixCacheReplay verifies end-to-end that running the
// real unicode-bom rule on an unmodified sibling file replays from the autofix
// cache across subsequent fix rounds instead of poisoning the cache.
func TestUnicodeBomAllowsAutofixCacheReplay(t *testing.T) {
	t.Parallel()

	root := tspath.NormalizePath(t.TempDir())
	cleanPath := tspath.ResolvePath(root, "clean.js")
	fixPath := tspath.ResolvePath(root, "fix.js")
	assert.NilError(t, os.WriteFile(cleanPath, []byte("export const clean = 1;\n"), 0o644))
	assert.NilError(t, os.WriteFile(fixPath, []byte("step0"), 0o644))

	parseCache := projectfs.NewParseCache()
	var cleanRuns atomic.Int32
	rules := []rule.ConfiguredRule{
		{
			Name:     UnicodeBomRule.Name,
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				if tspath.NormalizePath(ctx.SourceFile.FileName().AsString()) == cleanPath {
					cleanRuns.Add(1)
				}
				return UnicodeBomRule.Run(ctx, []any{"never"})
			},
		},
		{
			Name:     "test/two-rounds",
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				if tspath.NormalizePath(ctx.SourceFile.FileName().AsString()) != fixPath {
					return nil
				}
				next := map[string]string{"step0": "step1", "step1": "export const done = 1;\n"}
				if repl, ok := next[ctx.SourceFile.Text()]; ok {
					r := core.NewTextRange(0, len(ctx.SourceFile.Text()))
					ctx.ReportRangeWithDeferredFixes(r, rule.RuleMessage{Id: "step", Description: "step"}, func() []rule.RuleFix {
						return []rule.RuleFix{{Range: r, Text: repl}}
					})
				}
				return nil
			},
		},
	}

	paths := []string{cleanPath, fixPath}
	provider := linter.GenerationProviderFunc(func(_ context.Context, snapshot linter.SourceSnapshot) (linter.Generation, linter.ReleaseFunc, error) {
		baseFS := projectfs.NewCachedDiskFS()
		fsys := baseFS
		snapshotFiles := snapshot.Files()
		overrides := make(map[string]string, len(snapshotFiles))
		for _, f := range snapshotFiles {
			overrides[tspath.NormalizePath(f.Path)] = f.Text
		}
		baseHost := hostfs.CreateCompilerHost(root, fsys)
		host := projectfs.WithParseCache(baseHost, parseCache)
		if len(overrides) > 0 {
			ov := hostfs.NewTypedOverlayVFS(baseFS, overrides)
			fsys = ov
			baseHost = hostfs.CreateCompilerHost(root, fsys)
			host = projectfs.WithCompilerCaches(baseHost, parseCache, parseCache.OverlaySources(ov))
		}
		prog, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:   paths,
			Host:            host,
			CompilerOptions: &core.CompilerOptions{},
			SingleThreaded:  true,
		})
		if err != nil {
			return linter.Generation{}, nil, err
		}
		parseCache.RetainOnlyFileGroups([][]*ast.SourceFile{prog.SourceFiles()})
		return linter.Generation{
			Native: linter.NativeGeneration{
				Programs:         []*lintprogram.Program{prog},
				TargetsByProgram: [][]string{paths},
				SingleThreaded:   true,
				Cwd:              root,
				RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return rules },
			},
			Target: linter.TargetProjection{
				ReadText: func(path string, source ast.SourceFileLike) (string, error) {
					return sourcebom.RestoreSourceBOM(fsys, path, source.Text())
				},
			},
		}, nil, nil
	})

	_, err := linter.RunPipeline(context.Background(), linter.NewAutofixRequest(
		provider,
		linter.ObservationPolicy{Demand: linter.ArtifactDemand{Native: rule.EditDemandAutofix}},
		linter.AutofixPolicy{StableRuleSets: true, VerifyAfterLastRound: true},
		nil,
	))
	assert.NilError(t, err)
	assert.Equal(t, int32(1), cleanRuns.Load(),
		"clean sibling with unicode-bom must run once and replay from autofix cache on later rounds")
}

// writeFixture puts bytes on disk verbatim, byte order mark included, and
// returns the normalized path a Program will know the file by.
func writeFixture(t *testing.T, bytes string) string {
	t.Helper()

	filePath := tspath.NormalizePath(filepath.Join(t.TempDir(), "file.ts"))
	assert.NilError(t, os.WriteFile(filePath, []byte(bytes), 0o644))
	return filePath
}

// lintOnDisk runs the rule over a real file with no overlay in the way.
func lintOnDisk(t *testing.T, filePath string) []rule.RuleDiagnostic {
	t.Helper()

	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	return lintFile(t, filePath, fs)
}

func lintFile(t *testing.T, filePath string, fs vfs.FS) []rule.RuleDiagnostic {
	t.Helper()

	host := hostfs.CreateCompilerHost(filepath.Dir(filePath), fs)
	program, err := hostfs.CreateProgramFromOptionsLenient(true, &core.CompilerOptions{
		Module:       core.ModuleKindESNext,
		SkipLibCheck: core.TSTrue,
		Target:       core.ScriptTargetESNext,
	}, []string{filePath}, host)
	assert.NilError(t, err)

	ruleRan := false
	var diagnostics []rule.RuleDiagnostic
	testutil.LintProgram(t, testutil.LintProgramOptions{
		Program:                lintprogram.NewFromCompiler(program),
		ExcludedPathSubstrings: testutil.DefaultExcludedPathSubstrings,
		GetRulesForFile: func(sourceFile *ast.SourceFile) []rule.ConfiguredRule {
			if sourceFile.FileName().AsString() != filePath {
				return nil
			}
			return []rule.ConfiguredRule{{
				Name:     UnicodeBomRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					ruleRan = true
					return UnicodeBomRule.Run(ctx, []any{"never"})
				},
			}}
		},
		OnDiagnostic: func(diagnostic rule.RuleDiagnostic) {
			diagnostics = append(diagnostics, diagnostic)
		},
	})
	assert.Assert(t, ruleRan, "the rule did not run for %s", filePath)

	return diagnostics
}

type statCountingPlainFS struct {
	vfs.FS
	statCalls atomic.Int64
}

func (fs *statCountingPlainFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	fs.statCalls.Add(1)
	return fs.FS.Stat(path)
}

type bomOverrideFS struct {
	vfs.FS
	hasBOM bool
	calls  atomic.Int64
}

var _ sourcebom.BOMSource = (*bomOverrideFS)(nil)

func (fs *bomOverrideFS) ReadSourceBOM(string) (bool, error) {
	fs.calls.Add(1)
	return fs.hasBOM, nil
}

// utf16LE encodes BMP source as little-endian UTF-16, without a mark — the
// caller prepends one.
func utf16LE(source string) string {
	encoded := make([]byte, 0, len(source)*2)
	for _, r := range source {
		encoded = append(encoded, byte(r), byte(r>>8))
	}
	return string(encoded)
}

func utf16BE(source string) string {
	encoded := make([]byte, 0, len(source)*2)
	for _, r := range source {
		encoded = append(encoded, byte(r>>8), byte(r))
	}
	return string(encoded)
}
