package program_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
	"github.com/web-infra-dev/rslint/internal/utils/sourcebom"
)

type countingReadFS struct {
	vfs.FS
	mu    sync.Mutex
	reads map[string]int
}

func (f *countingReadFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	f.mu.Lock()
	if f.reads == nil {
		f.reads = make(map[string]int)
	}
	f.reads[path.AsString()]++
	f.mu.Unlock()
	text, ok := f.FS.ReadFile(path)
	if !ok {
		return "", false
	}
	// Clone so the backing overlay map does not keep returned source buffers
	// alive; weak pointers can then prove RootUniverse never pins sf.Text().
	return strings.Clone(text), true
}

func (f *countingReadFS) readCount(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads[path]
}

type disappearingReadFS struct {
	vfs.FS
	mu        sync.Mutex
	missing   map[string]bool
	overrides map[string]string
}

func (f *disappearingReadFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	f.mu.Lock()
	gone := f.missing[path.AsString()]
	override, hasOverride := f.overrides[path.AsString()]
	f.mu.Unlock()
	if gone {
		return "", false
	}
	if hasOverride {
		return override, true
	}
	return f.FS.ReadFile(path)
}

func TestNewRootUniverseValidation(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"/u/a.ts": "export const a = 1;\n",
		"/u/b.ts": "export const b = 2;\n",
		"/u/c.ts": "export const c = 3;\n",
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost("/u", fsys)
	opts := lintprogram.SourceOnlyCompilerOptions()

	if _, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
		RootFileNames:   []string{"/u/a.ts"},
		CompilerOptions: opts,
	}); err == nil {
		t.Fatal("expected error for nil Host")
	}
	if _, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
		RootFileNames: []string{"/u/a.ts"},
		Host:          host,
	}); err == nil {
		t.Fatal("expected error for nil CompilerOptions")
	}

	universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
		RootFileNames:    []string{"/u/a.ts", "/u/b.ts"},
		Host:             host,
		CurrentDirectory: "/u",
		CompilerOptions:  opts,
	})
	if err != nil {
		t.Fatalf("NewRootUniverse: %v", err)
	}

	// Defaulting Host, CompilerOptions, and CurrentDirectory from Universe works.
	batch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:  []string{"/u/a.ts"},
		Universe:       universe,
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots with defaulted universe fields: %v", err)
	}
	if len(batch.SourceFiles()) != 1 || batch.SourceFiles()[0].FileName().AsString() != "/u/a.ts" {
		t.Fatalf("unexpected batch SourceFiles: %+v", batch.SourceFiles())
	}

	// Non-member root must be rejected.
	if _, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:  []string{"/u/c.ts"},
		Universe:       universe,
		SingleThreaded: true,
	}); err == nil {
		t.Fatal("expected error for non-member root /u/c.ts")
	}

	// Uninitialized RootUniverse must return an error instead of panicking.
	if _, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:  []string{"/u/a.ts"},
		Universe:       &lintprogram.RootUniverse{},
		SingleThreaded: true,
	}); err == nil {
		t.Fatal("expected error for uninitialized &RootUniverse{}")
	}

	// Conflicting non-nil Host must be rejected.
	otherHost := hostfs.CreateCompilerHost("/u", fsys)
	if _, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:    []string{"/u/a.ts"},
		Host:             otherHost,
		CurrentDirectory: "/u",
		CompilerOptions:  opts,
		Universe:         universe,
		SingleThreaded:   true,
	}); err == nil {
		t.Fatal("expected error for mismatched Host")
	}

	// Matching Host is accepted.
	if _, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:    []string{"/u/a.ts"},
		Host:             host,
		CurrentDirectory: "/u",
		CompilerOptions:  opts,
		Universe:         universe,
		SingleThreaded:   true,
	}); err != nil {
		t.Fatalf("NewFromRoots with matching Host failed: %v", err)
	}

	// Non-absolute CurrentDirectory (e.g. ".") resolves consistently through
	// rootUniverseSnapshotHost.GetCurrentDirectory() for both NewRootUniverse
	// and NewFromRoots.
	relUniverse, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
		RootFileNames:    []string{"a.ts", "b.ts"},
		Host:             host,
		CurrentDirectory: ".",
		CompilerOptions:  opts,
		SingleThreaded:   true,
	})
	if err != nil {
		t.Fatalf("NewRootUniverse with relative CurrentDirectory '.': %v", err)
	}
	relBatch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:    []string{"a.ts"},
		Host:             host,
		CurrentDirectory: ".",
		CompilerOptions:  opts,
		Universe:         relUniverse,
		SingleThreaded:   true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots with relative CurrentDirectory '.': %v", err)
	}
	if got := relBatch.CurrentDirectory(); got != "/u" {
		t.Fatalf("relBatch.CurrentDirectory() = %q, want %q", got, "/u")
	}

	// Mismatched current directory must be rejected.
	if _, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:    []string{"/u/a.ts"},
		Host:             host,
		CurrentDirectory: "/other",
		CompilerOptions:  opts,
		Universe:         universe,
		SingleThreaded:   true,
	}); err == nil {
		t.Fatal("expected error for mismatched CurrentDirectory")
	}

	// Mismatched compiler options must be rejected.
	otherOpts := lintprogram.SourceOnlyCompilerOptions()
	otherOpts.Module = core.ModuleKindCommonJS
	if _, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:    []string{"/u/a.ts"},
		Host:             host,
		CurrentDirectory: "/u",
		CompilerOptions:  otherOpts,
		Universe:         universe,
		SingleThreaded:   true,
	}); err == nil {
		t.Fatal("expected error for mismatched CompilerOptions")
	}
}

func TestRootUniverseCrossBatchQueriesAndParity(t *testing.T) {
	t.Parallel()

	const root = "/stream-parity"
	files := map[string]string{
		root + "/package.json":                      `{"type":"module"}`,
		root + "/cjs/package.json":                  `{"type":"commonjs"}`,
		root + "/node_modules/ext-pkg/package.json": `{"name":"ext-pkg","main":"index.d.ts"}`,
		root + "/node_modules/ext-pkg/index.d.ts":   `export declare const extVal: number;`,
		root + "/helper_unlisted.ts":                `export const helper = 42;`,
		root + "/a_entry.ts":                        "import { b } from './b_mid';\nimport { z } from './z_tail.mjs';\nimport { extVal } from 'ext-pkg';\nimport { helper } from './helper_unlisted';\nexport const a = [b, z, extVal, helper];\n",
		root + "/b_mid.ts":                          "import('./z_tail', { with: undefined });\nfunction f(undefined: number) { return import('./a_entry', { with: undefined }); }\nimport('./a_entry', { with: \\u0075ndefined });\nexport const b = f;\n",
		root + "/c_broken.ts":                       "export const broken = ;\n",
		root + "/cjs/d_cjs.js":                      "const x = require('../z_tail');\nclass C { method(@dec value) {} }\nmodule.exports = x;\n",
		root + "/z_tail.ts":                         "import { a } from './a_entry';\nimport { broken } from './c_broken';\nexport const z = [a, broken];\n",
	}
	roots := []string{
		root + "/a_entry.ts",
		root + "/b_mid.ts",
		root + "/c_broken.ts",
		root + "/cjs/d_cjs.js",
		root + "/z_tail.ts",
	}

	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	opts := &core.CompilerOptions{
		Target:           core.ScriptTargetESNext,
		Module:           core.ModuleKindNodeNext,
		ModuleResolution: core.ModuleResolutionKindNodeNext,
		AllowJs:          core.TSTrue,
		NoLib:            core.TSTrue,
		NoResolve:        core.TSTrue,
	}

	mono, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:    roots,
		Host:             host,
		CurrentDirectory: root,
		CompilerOptions:  opts,
		SingleThreaded:   true,
	})
	if err != nil {
		t.Fatalf("monolithic NewFromRoots: %v", err)
	}

	universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
		RootFileNames:    roots,
		Host:             host,
		CurrentDirectory: root,
		CompilerOptions:  opts,
	})
	if err != nil {
		t.Fatalf("NewRootUniverse: %v", err)
	}

	// Partition into 3 small batches: [a_entry, b_mid], [c_broken, d_cjs], [z_tail].
	batchSlices := [][]string{roots[0:2], roots[2:4], roots[4:5]}
	batches := make([]*lintprogram.Program, len(batchSlices))
	for i, slice := range batchSlices {
		p, batchErr := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:  slice,
			Universe:       universe,
			SingleThreaded: true,
		})
		if batchErr != nil {
			t.Fatalf("batch %d NewFromRoots: %v", i, batchErr)
		}
		batches[i] = p
	}

	// 1. UniverseFiles order and identity match monolithic exactly on every batch.
	wantUniverse := mono.ModuleGraph().UniverseFiles()
	for i, batch := range batches {
		gotUniverse := batch.ModuleGraph().UniverseFiles()
		if !slices.Equal(gotUniverse, wantUniverse) {
			t.Fatalf("batch %d UniverseFiles = %+v, want %+v", i, gotUniverse, wantUniverse)
		}
	}

	// 2. ModuleGraph.FileReferences matches bit-for-bit even when batch 0 queries
	// files owned by batch 1 and batch 2 (including dynamic import undefined binding
	// and Unicode escape \u0075ndefined, plus CJS package.json metadata).
	for _, id := range wantUniverse {
		wantEdges := mono.ModuleGraph().FileReferences(id.PathKey, lintprogram.AllModuleReferences)
		// Query every file from batch 2 (which owns only z_tail.ts) so a_entry, b_mid,
		// c_broken, and d_cjs are ALL transiently parsed out-of-batch!
		gotEdges := batches[2].ModuleGraph().FileReferences(id.PathKey, lintprogram.AllModuleReferences)
		if len(gotEdges) != len(wantEdges) {
			t.Fatalf("FileReferences(%s) len=%d, want %d\ngot=%+v\nwant=%+v", id.FileName, len(gotEdges), len(wantEdges), gotEdges, wantEdges)
		}
		for i := range wantEdges {
			if gotEdges[i].TargetPathKey != wantEdges[i].TargetPathKey ||
				gotEdges[i].ResolvedPath != wantEdges[i].ResolvedPath ||
				gotEdges[i].SpecifierText != wantEdges[i].SpecifierText ||
				gotEdges[i].Line != wantEdges[i].Line ||
				gotEdges[i].Kind != wantEdges[i].Kind ||
				gotEdges[i].TypeOnly != wantEdges[i].TypeOnly ||
				gotEdges[i].Attributes.State != wantEdges[i].Attributes.State ||
				gotEdges[i].Attributes.Key() != wantEdges[i].Attributes.Key() {
				t.Fatalf("FileReferences(%s)[%d] mismatch:\ngot =%+v\nwant=%+v", id.FileName, i, gotEdges[i], wantEdges[i])
			}
		}
	}
	// Specifically assert b_mid.ts's dynamic import attributes:
	// [0] unshadowed `with: undefined` -> AttributesNone
	// [1] shadowed `with: undefined` -> AttributesDynamic
	// [2] unshadowed `with: \u0075ndefined` -> AttributesNone
	bKey := mono.GetSourceFile(root + "/b_mid.ts").PathKey()
	bEdges := batches[2].ModuleGraph().FileReferences(bKey, lintprogram.AllModuleReferences)
	if len(bEdges) != 3 ||
		bEdges[0].Attributes.State != modules.AttributesNone ||
		bEdges[1].Attributes.State != modules.AttributesDynamic ||
		bEdges[2].Attributes.State != modules.AttributesNone {
		t.Fatalf("b_mid dynamic import attribute states unexpected: %+v", bEdges)
	}

	// 3. CachedUniverseFile reports exact Metadata, HasSyntacticDiagnostics
	// (including JS additional syntactic diagnostics), ResolutionMode, and
	// lazy EnsureBound() binding across batches (in-batch views start bound,
	// out-of-batch transient views start unbound and bind cleanly on EnsureBound).
	type fileSummary struct {
		pathKey      tspath.PathKey
		meta         ast.SourceFileMetaData
		hasSyntaxErr bool
		wasBound     bool
		boundAfter   bool
		firstMode    core.ResolutionMode
	}
	type summaryKind struct{}
	extractSummary := func(view lintprogram.UniverseFileView) fileSummary {
		wasBound := view.File.IsBound()
		view.EnsureBound()
		var mode core.ResolutionMode
		if refs := modules.Collect(view.File, lintprogram.AllModuleReferences); len(refs) > 0 && refs[0].Specifier() != nil {
			mode = view.ResolutionMode(refs[0].Specifier())
		}
		return fileSummary{
			pathKey:      view.PathKey,
			meta:         view.Metadata,
			hasSyntaxErr: view.HasSyntacticDiagnostics,
			wasBound:     wasBound,
			boundAfter:   view.File.IsBound(),
			firstMode:    mode,
		}
	}
	inBatch0 := make(map[tspath.PathKey]bool, len(batches[0].SourceFiles()))
	for _, sf := range batches[0].SourceFiles() {
		inBatch0[sf.PathKey()] = true
	}
	for _, id := range wantUniverse {
		want, wantOK := lintprogram.CachedUniverseFile(mono, summaryKind{}, id.PathKey, extractSummary)
		got, gotOK := lintprogram.CachedUniverseFile(batches[0], summaryKind{}, id.PathKey, extractSummary)
		wantWasBound := inBatch0[id.PathKey]
		if !wantOK || !gotOK ||
			got.pathKey != want.pathKey ||
			got.meta != want.meta ||
			got.hasSyntaxErr != want.hasSyntaxErr ||
			got.firstMode != want.firstMode ||
			!want.wasBound || !want.boundAfter ||
			got.wasBound != wantWasBound || !got.boundAfter {
			t.Fatalf("CachedUniverseFile(%s) = (%+v, %v), want (%+v, %v) with wasBound=%v boundAfter=true", id.FileName, got, gotOK, want, wantOK, wantWasBound)
		}
	}
	// Confirm both c_broken.ts and cjs/d_cjs.js (additional JS syntactic diagnostic)
	// reported HasSyntacticDiagnostics == true even when queried out-of-batch from batch 0.
	cKey := mono.GetSourceFile(root + "/c_broken.ts").PathKey()
	dKey := mono.GetSourceFile(root + "/cjs/d_cjs.js").PathKey()
	if got, _ := lintprogram.CachedUniverseFile(batches[0], summaryKind{}, cKey, extractSummary); !got.hasSyntaxErr {
		t.Fatal("c_broken.ts did not report HasSyntacticDiagnostics=true out-of-batch")
	}
	if got, _ := lintprogram.CachedUniverseFile(batches[0], summaryKind{}, dKey, extractSummary); !got.hasSyntaxErr || got.meta.PackageJsonType != "commonjs" || got.firstMode != core.ResolutionModeCommonJS {
		t.Fatalf("cjs/d_cjs.js out-of-batch summary mismatch: %+v", got)
	}

	// 4. ResolveModuleTarget and ResolveModuleFromPath match monolithic for in-universe
	// cross-batch targets (including .mjs -> .ts fallback), node_modules targets outside
	// universe, and non-target relative helpers outside universe.
	aMono := mono.GetSourceFile(root + "/a_entry.ts")
	aBatch := batches[0].GetSourceFile(root + "/a_entry.ts")
	monoRefs := modules.Collect(aMono, lintprogram.ESModuleReferences)
	batchRefs := modules.Collect(aBatch, lintprogram.ESModuleReferences)
	if len(monoRefs) != 4 || len(batchRefs) != 4 {
		t.Fatalf("unexpected a_entry ref counts: mono=%d batch=%d", len(monoRefs), len(batchRefs))
	}
	for i := range monoRefs {
		wantTarget := mono.ResolveModuleTarget(aMono, monoRefs[i])
		gotTarget := batches[0].ResolveModuleTarget(aBatch, batchRefs[i])
		if gotTarget != wantTarget {
			t.Fatalf("ResolveModuleTarget(a_entry ref %d %q) mismatch:\ngot =%+v\nwant=%+v", i, batchRefs[i].Specifier().Text(), gotTarget, wantTarget)
		}
		// Also query from batch 2 (which does NOT own a_entry.ts) via ResolveModuleFromPath.
		mode := mono.ResolutionMode(aMono, monoRefs[i].Specifier())
		gotFromPath := batches[2].ResolveModuleFromPath(aMono.PathKey(), "", monoRefs[i].Specifier().Text(), mode)
		if gotFromPath != wantTarget {
			t.Fatalf("ResolveModuleFromPath(a_entry ref %d %q) from batch 2 mismatch:\ngot =%+v\nwant=%+v", i, monoRefs[i].Specifier().Text(), gotFromPath, wantTarget)
		}
	}
}

func TestRootUniverseReclaimsBatchASTsWhileSharingSummaries(t *testing.T) {
	const (
		root     = "/gc-stream"
		bodySize = 64 * 1024
	)
	padding := strings.Repeat("a", bodySize)
	files := map[string]string{
		root + "/b1_a.ts": fmt.Sprintf("import { b2 } from './b2_a';\nexport const b1a = %q + b2;\n", padding),
		root + "/b1_b.ts": fmt.Sprintf("import { b1a } from './b1_a';\nexport const b1b = %q + b1a;\n", padding),
		root + "/b2_a.ts": fmt.Sprintf("import { b1a } from './b1_a';\nexport const b2 = %q + b1a;\n", padding),
		root + "/b2_b.ts": fmt.Sprintf("import { b1b } from './b1_b';\nexport const b2b = %q + b1b;\n", padding),
	}
	roots := []string{
		root + "/b1_a.ts",
		root + "/b1_b.ts",
		root + "/b2_a.ts",
		root + "/b2_b.ts",
	}

	countingFS := &countingReadFS{FS: hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)}
	host := hostfs.CreateCompilerHost(root, countingFS)
	opts := lintprogram.SourceOnlyCompilerOptions()

	type summaryKind struct{}
	type universeValKey struct{}
	type cachedBlob struct {
		tag string
	}

	var blobRef weak.Pointer[cachedBlob]
	var batch1Texts []weak.Pointer[byte]
	var extractCalls atomic.Int32

	func() {
		universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
			RootFileNames:    roots,
			Host:             host,
			CurrentDirectory: root,
			CompilerOptions:  opts,
		})
		if err != nil {
			t.Fatalf("NewRootUniverse: %v", err)
		}

		// Phase 1: load batch 1, populate CachedByUniverse, CachedUniverseFile,
		// and ModuleGraph.FileReferences for BOTH batch 1 files and batch 2's b2_a.ts,
		// then drop batch 1 completely.
		var batch1ASTs []weak.Pointer[ast.SourceFile]
		var b1aKey, b2aKey tspath.PathKey

		func() {
			batch1, batchErr := lintprogram.NewFromRoots(lintprogram.RootOptions{
				RootFileNames:  roots[0:2],
				Universe:       universe,
				SingleThreaded: true,
			})
			if batchErr != nil {
				t.Fatalf("batch 1 NewFromRoots: %v", batchErr)
			}
			for _, sf := range batch1.SourceFiles() {
				batch1ASTs = append(batch1ASTs, weak.Make(sf))
				batch1Texts = append(batch1Texts, weak.Make(unsafe.StringData(sf.Text())))
			}
			b1aKey = batch1.GetSourceFile(root + "/b1_a.ts").PathKey()
			b2aKey = batch1.ModuleGraph().UniverseFiles()[2].PathKey

			blob := lintprogram.CachedByUniverse(batch1, universeValKey{}, func() *cachedBlob {
				return &cachedBlob{tag: "shared-across-batches"}
			})
			blobRef = weak.Make(blob)

			if got, ok := lintprogram.CachedUniverseFile(batch1, summaryKind{}, b1aKey, func(view lintprogram.UniverseFileView) string {
				extractCalls.Add(1)
				return strings.Clone(view.File.FileName().AsString())
			}); !ok || got != root+"/b1_a.ts" {
				t.Fatalf("batch 1 CachedUniverseFile(b1_a) = (%q, %v)", got, ok)
			}
			if got, ok := lintprogram.CachedUniverseFile(batch1, summaryKind{}, b2aKey, func(view lintprogram.UniverseFileView) string {
				extractCalls.Add(1)
				return strings.Clone(view.File.FileName().AsString())
			}); !ok || got != root+"/b2_a.ts" {
				t.Fatalf("batch 1 CachedUniverseFile(b2_a) = (%q, %v)", got, ok)
			}
			if edges := batch1.ModuleGraph().FileReferences(b1aKey, lintprogram.ESModuleReferences); len(edges) != 1 || edges[0].TargetPathKey != b2aKey {
				t.Fatalf("batch 1 FileReferences(b1_a) = %+v", edges)
			}
			if edges := batch1.ModuleGraph().FileReferences(b2aKey, lintprogram.ESModuleReferences); len(edges) != 1 || edges[0].TargetPathKey != b1aKey {
				t.Fatalf("batch 1 FileReferences(b2_a) = %+v", edges)
			}
		}()

		// Batch 1 ASTs MUST be reclaimed while RootUniverse is still alive;
		// raw UTF-8 source text remains owned by RootUniverse until all batches finish.
		deadline := time.Now().Add(5 * time.Second)
		for {
			liveASTs := 0
			for _, ref := range batch1ASTs {
				if ref.Value() != nil {
					liveASTs++
				}
			}
			if liveASTs == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("RootUniverse pinned %d/%d batch 1 ASTs across GC", liveASTs, len(batch1ASTs))
			}
			runtime.GC()
			runtime.Gosched()
		}

		// Phase 2: load batch 2 and verify ZERO VFS re-reads (each root was read
		// exactly once upfront in NewRootUniverse) and ZERO re-extractions for
		// batch 1's cached summaries and FileReferences, plus CachedByUniverse hit.
		readsBefore := countingFS.readCount(root + "/b1_a.ts")
		if readsBefore != 1 {
			t.Fatalf("expected b1_a.ts to be read exactly once upfront, got %d", readsBefore)
		}
		batch2, batchErr := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:  roots[2:4],
			Universe:       universe,
			SingleThreaded: true,
		})
		if batchErr != nil {
			t.Fatalf("batch 2 NewFromRoots: %v", batchErr)
		}

		blob2 := lintprogram.CachedByUniverse(batch2, universeValKey{}, func() *cachedBlob {
			t.Error("CachedByUniverse rebuilt value on batch 2")
			return &cachedBlob{tag: "rebuilt"}
		})
		if blob2 == nil || blob2.tag != "shared-across-batches" {
			t.Fatalf("batch 2 CachedByUniverse = %+v", blob2)
		}

		if got, ok := lintprogram.CachedUniverseFile(batch2, summaryKind{}, b1aKey, func(lintprogram.UniverseFileView) string {
			t.Error("CachedUniverseFile rebuilt batch 1 summary on batch 2")
			return ""
		}); !ok || got != root+"/b1_a.ts" {
			t.Fatalf("batch 2 CachedUniverseFile(b1_a) = (%q, %v)", got, ok)
		}
		if edges := batch2.ModuleGraph().FileReferences(b1aKey, lintprogram.ESModuleReferences); len(edges) != 1 || edges[0].TargetPathKey != b2aKey {
			t.Fatalf("batch 2 FileReferences(b1_a) = %+v", edges)
		}
		if countingFS.readCount(root+"/b1_a.ts") != 1 || countingFS.readCount(root+"/b2_a.ts") != 1 {
			t.Fatalf("expected 1 total VFS read per root across all batches, got b1_a=%d b2_a=%d",
				countingFS.readCount(root+"/b1_a.ts"), countingFS.readCount(root+"/b2_a.ts"))
		}
		if extractCalls.Load() != 2 {
			t.Fatalf("extractCalls = %d, want 2", extractCalls.Load())
		}
		runtime.KeepAlive(batch2)
		runtime.KeepAlive(universe)
	}()

	// Phase 3: once all batches and RootUniverse are dropped, both the shared
	// universe cache and its 64 KiB raw source snapshot buffers must be reclaimed.
	deadline := time.Now().Add(5 * time.Second)
	for {
		liveTexts := 0
		for _, ref := range batch1Texts {
			if ref.Value() != nil {
				liveTexts++
			}
		}
		if blobRef.Value() == nil && liveTexts == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("RootUniverse leaked after drop (blobAlive=%v liveTexts=%d/%d)", blobRef.Value() != nil, liveTexts, len(batch1Texts))
		}
		runtime.GC()
		runtime.Gosched()
	}
}

func TestRootUniverseConcurrentBatchesRaceFree(t *testing.T) {
	t.Parallel()

	const (
		root      = "/concurrent-stream"
		fileCount = 16
	)
	files := make(map[string]string, fileCount)
	roots := make([]string, 0, fileCount)
	for i := range fileCount {
		next := (i + 1) % fileCount
		path := fmt.Sprintf("%s/f_%02d.ts", root, i)
		files[path] = fmt.Sprintf("import { v%d } from './f_%02d';\nexport const v%d = v%d + %d;\n", next, next, i, next, i)
		roots = append(roots, path)
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
		RootFileNames:    roots,
		Host:             host,
		CurrentDirectory: root,
		CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
	})
	if err != nil {
		t.Fatalf("NewRootUniverse: %v", err)
	}

	type sharedKey struct{}
	type fileKind struct{}
	var sharedBuilds atomic.Int32
	var fileBuilds [fileCount]atomic.Int32

	var wg sync.WaitGroup
	for b := range 4 {
		start := b * 4
		end := start + 4
		// Run 2 concurrent workers per batch to stress concurrent construction,
		// lock-free cache hits, and out-of-batch transient parses simultaneously.
		for range 2 {
			wg.Go(func() {
				prog, batchErr := lintprogram.NewFromRoots(lintprogram.RootOptions{
					RootFileNames: roots[start:end],
					Universe:      universe,
				})
				if batchErr != nil {
					t.Errorf("batch %d NewFromRoots: %v", b, batchErr)
					return
				}
				if got := lintprogram.CachedByUniverse(prog, sharedKey{}, func() int {
					return int(sharedBuilds.Add(1))
				}); got != 1 {
					t.Errorf("CachedByUniverse = %d, want 1", got)
				}
				ids := prog.ModuleGraph().UniverseFiles()
				if len(ids) != fileCount {
					t.Errorf("len(UniverseFiles) = %d, want %d", len(ids), fileCount)
					return
				}
				for idx, id := range ids {
					gotIdx, ok := lintprogram.CachedUniverseFile(prog, fileKind{}, id.PathKey, func(view lintprogram.UniverseFileView) int {
						fileBuilds[idx].Add(1)
						return idx
					})
					if !ok || gotIdx != idx {
						t.Errorf("CachedUniverseFile(%d) = (%d, %v)", idx, gotIdx, ok)
					}
					edges := prog.ModuleGraph().FileReferences(id.PathKey, lintprogram.ESModuleReferences)
					if len(edges) != 1 || edges[0].TargetPathKey != ids[(idx+1)%fileCount].PathKey {
						t.Errorf("FileReferences(%d) = %+v", idx, edges)
					}
				}
				for _, sf := range prog.SourceFiles() {
					spec := sf.Statements.Nodes[0].AsImportDeclaration().ModuleSpecifier
					target := prog.ResolveModuleTarget(sf, modules.SourceFromSpecifier(spec))
					if !target.Resolved || !target.InUniverse {
						t.Errorf("ResolveModuleTarget(%s) = %+v", sf.FileName(), target)
					}
				}
			})
		}
	}
	wg.Wait()

	if sharedBuilds.Load() != 1 {
		t.Fatalf("sharedBuilds = %d, want 1", sharedBuilds.Load())
	}
	for i := range fileCount {
		if got := fileBuilds[i].Load(); got != 1 {
			t.Fatalf("fileBuilds[%d] = %d, want 1", i, got)
		}
	}
}

func TestRootUniverseExternalReadTrackerAndMissingTransientFile(t *testing.T) {
	t.Parallel()

	const root = "/tracker-stream"
	files := map[string]string{
		root + "/a.ts": "import { b } from './b';\nexport const a = b;\n",
		root + "/b.ts": "export const b = 1;\n",
		root + "/c.ts": "export const c = 2;\n",
	}
	baseFS := &disappearingReadFS{
		FS:      hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files),
		missing: make(map[string]bool),
	}
	host := hostfs.CreateCompilerHost(root, baseFS)
	universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
		RootFileNames:    []string{root + "/a.ts", root + "/b.ts", root + "/c.ts"},
		Host:             host,
		CurrentDirectory: root,
		CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
	})
	if err != nil {
		t.Fatalf("NewRootUniverse: %v", err)
	}
	batch1, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:  []string{root + "/a.ts"},
		Universe:       universe,
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("batch1: %v", err)
	}
	batch2, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:  []string{root + "/b.ts"},
		Universe:       universe,
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("batch2: %v", err)
	}

	bKey := batch2.GetSourceFile(root + "/b.ts").PathKey()
	cKey := batch1.ModuleGraph().UniverseFiles()[2].PathKey

	// 1. Pure out-of-batch CachedUniverseFile does not mark ObservedExternalFS.
	type pureKind struct{}
	var pureT1, pureT2 lintprogram.ExternalReadTracker
	if _, ok := lintprogram.CachedUniverseFile(batch1.WithExternalReadTracker(&pureT1), pureKind{}, bKey, func(view lintprogram.UniverseFileView) tspath.PathKey {
		return view.PathKey
	}); !ok || pureT1.ObservedExternalFS() {
		t.Fatalf("pure out-of-batch CachedUniverseFile marked external FS: ok=%v ext=%v", ok, pureT1.ObservedExternalFS())
	}
	if _, ok := lintprogram.CachedUniverseFile(batch2.WithExternalReadTracker(&pureT2), pureKind{}, bKey, func(lintprogram.UniverseFileView) tspath.PathKey {
		t.Error("expected cache hit on batch2")
		return ""
	}); !ok || pureT2.ObservedExternalFS() {
		t.Fatalf("pure CachedUniverseFile hit on batch2 marked external FS: ok=%v ext=%v", ok, pureT2.ObservedExternalFS())
	}

	// 2. External-reading CachedUniverseFile on batch1 propagates ObservedExternalFS to batch2.
	type extKind struct{}
	var extT1, extT2 lintprogram.ExternalReadTracker
	tracked1 := batch1.WithExternalReadTracker(&extT1)
	if _, ok := lintprogram.CachedUniverseFile(tracked1, extKind{}, bKey, func(view lintprogram.UniverseFileView) bool {
		return tracked1.FileExists(view.File.FileName().AsString())
	}); !ok || !extT1.ObservedExternalFS() {
		t.Fatalf("external out-of-batch CachedUniverseFile failed to record external read")
	}
	if _, ok := lintprogram.CachedUniverseFile(batch2.WithExternalReadTracker(&extT2), extKind{}, bKey, func(lintprogram.UniverseFileView) bool {
		t.Error("expected cache hit on batch2")
		return false
	}); !ok || !extT2.ObservedExternalFS() {
		t.Fatalf("external CachedUniverseFile hit on batch2 failed to propagate external read")
	}

	// 3. CachedByUniverse propagates ObservedExternalFS across batches.
	type univExtKey struct{}
	var uT1, uT2 lintprogram.ExternalReadTracker
	uTracked1 := batch1.WithExternalReadTracker(&uT1)
	_ = lintprogram.CachedByUniverse(uTracked1, univExtKey{}, func() bool {
		return uTracked1.FileExists(root + "/b.ts")
	})
	if !uT1.ObservedExternalFS() {
		t.Fatal("CachedByUniverse miss did not record external FS read")
	}
	_ = lintprogram.CachedByUniverse(batch2.WithExternalReadTracker(&uT2), univExtKey{}, func() bool {
		t.Error("CachedByUniverse rebuilt on batch2")
		return false
	})
	if !uT2.ObservedExternalFS() {
		t.Fatal("CachedByUniverse hit on batch2 did not propagate external FS read")
	}

	// 3b. CachedByFS shares pure-FS entries across streamed RootUniverse batches
	// and preserves ExternalReadTracker propagation for both pure and external reads.
	type fsPureKey struct{}
	type fsExtKey struct{}
	var fsPureT1, fsPureT2 lintprogram.ExternalReadTracker
	if got := lintprogram.CachedByFS(batch1.WithExternalReadTracker(&fsPureT1), fsPureKey{}, func() int { return 42 }); got != 42 || fsPureT1.ObservedExternalFS() {
		t.Fatalf("pure CachedByFS on batch1: got=%d ext=%v", got, fsPureT1.ObservedExternalFS())
	}
	if got := lintprogram.CachedByFS(batch2.WithExternalReadTracker(&fsPureT2), fsPureKey{}, func() int {
		t.Error("pure CachedByFS rebuilt on batch2")
		return 0
	}); got != 42 || fsPureT2.ObservedExternalFS() {
		t.Fatalf("pure CachedByFS hit on batch2: got=%d ext=%v", got, fsPureT2.ObservedExternalFS())
	}
	var fsExtT1, fsExtT2 lintprogram.ExternalReadTracker
	fsTracked1 := batch1.WithExternalReadTracker(&fsExtT1)
	if !lintprogram.CachedByFS(fsTracked1, fsExtKey{}, func() bool {
		return fsTracked1.FileExists(root + "/b.ts")
	}) || !fsExtT1.ObservedExternalFS() {
		t.Fatal("external CachedByFS miss on batch1 did not record external FS read")
	}
	if !lintprogram.CachedByFS(batch2.WithExternalReadTracker(&fsExtT2), fsExtKey{}, func() bool {
		t.Error("external CachedByFS rebuilt on batch2")
		return false
	}) || !fsExtT2.ObservedExternalFS() {
		t.Fatal("external CachedByFS hit on batch2 did not propagate external FS read")
	}

	// 4. Mid-run VFS edits and deletions after NewRootUniverse do not skew
	// cross-batch queries or subsequent batch loads: every batch and transient
	// query parses from the coherent upfront raw-text snapshot.
	baseFS.mu.Lock()
	baseFS.missing[root+"/c.ts"] = true
	if baseFS.overrides == nil {
		baseFS.overrides = make(map[string]string)
	}
	baseFS.overrides[root+"/b.ts"] = "import { a } from './a';\nexport const b = a;\n"
	baseFS.mu.Unlock()

	type snapKind struct{}
	if got, ok := lintprogram.CachedUniverseFile(batch1, snapKind{}, cKey, func(view lintprogram.UniverseFileView) string {
		return strings.Clone(view.File.Text())
	}); !ok || got != "export const c = 2;\n" {
		t.Fatalf("CachedUniverseFile(c.ts after disk deletion) = (%q, %v), want coherent snapshot", got, ok)
	}
	batch2AfterEdit, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:  []string{root + "/b.ts"},
		Universe:       universe,
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("batch2AfterEdit: %v", err)
	}
	if got := batch2AfterEdit.GetSourceFile(root + "/b.ts").Text(); got != "export const b = 1;\n" {
		t.Fatalf("batch2AfterEdit observed mid-run edit %q, want coherent snapshot %q", got, "export const b = 1;\n")
	}

	// 5. NewRootUniverse fails upfront if any root file cannot be read,
	// matching monolithic NewFromRoots.
	if _, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
		RootFileNames:    []string{root + "/a.ts", root + "/b.ts", root + "/c.ts"},
		Host:             host,
		CurrentDirectory: root,
		CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
		SingleThreaded:   true,
	}); err == nil || !strings.Contains(err.Error(), "could not read root") {
		t.Fatalf("NewRootUniverse with unreadable c.ts error = %v, want 'could not read root'", err)
	}
}

type bomAndEmptyRealpathFS struct {
	vfs.FS
	mu           sync.Mutex
	bomPaths     map[string]bool
	bomCalls     atomic.Int32
	emptyRealFor map[string]bool
}

func (f *bomAndEmptyRealpathFS) ReadSourceBOM(path string) (bool, error) {
	f.bomCalls.Add(1)
	f.mu.Lock()
	has := f.bomPaths[tspath.NormalizePath(path)]
	f.mu.Unlock()
	return has, nil
}

func (f *bomAndEmptyRealpathFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	if f.emptyRealFor[tspath.NormalizePath(path.AsString())] {
		return ""
	}
	return f.FS.Realpath(path)
}

func TestRootUniverseSnapshotFSServesDeletedRootsAndDirectories(t *testing.T) {
	t.Parallel()

	dir := tspath.NormalizePath(t.TempDir())
	subDir := tspath.ResolvePath(dir, "sub")
	nestedDir := tspath.ResolvePath(subDir, "nested")
	leafFile := tspath.ResolvePath(nestedDir, "leaf.ts")
	rootFile := tspath.ResolvePath(dir, "a.ts")
	nonRootFile := tspath.ResolvePath(dir, "external.ts")
	leafText := "export const leaf = 1;\n"

	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(leafFile, []byte(leafText), 0o600); err != nil {
		t.Fatalf("WriteFile leaf: %v", err)
	}
	if err := os.WriteFile(rootFile, []byte("export const a = 1;\n"), 0o600); err != nil {
		t.Fatalf("WriteFile a: %v", err)
	}
	if err := os.WriteFile(nonRootFile, []byte("export const ext = 1;\n"), 0o600); err != nil {
		t.Fatalf("WriteFile ext: %v", err)
	}

	rawFS := &bomAndEmptyRealpathFS{
		FS: bundled.WrapFS(osvfs.FS()),
		bomPaths: map[string]bool{
			leafFile:    true,
			nonRootFile: true,
		},
		emptyRealFor: map[string]bool{
			leafFile:  true,
			nestedDir: true,
		},
	}
	host := hostfs.CreateCompilerHost(dir, rawFS)
	universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
		RootFileNames:    []string{rootFile, leafFile},
		Host:             host,
		CurrentDirectory: dir,
		CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
		SingleThreaded:   true,
	})
	if err != nil {
		t.Fatalf("NewRootUniverse: %v", err)
	}

	// Delete the captured root and its entire parent directory tree from disk,
	// and clear the underlying BOMSource so snapshotted BOM status is proven.
	if err := os.RemoveAll(subDir); err != nil {
		t.Fatalf("RemoveAll(%s): %v", subDir, err)
	}
	rawFS.mu.Lock()
	rawFS.bomPaths[leafFile] = false
	rawFS.mu.Unlock()
	bomCallsAfterCapture := rawFS.bomCalls.Load()

	batch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:  []string{rootFile},
		Universe:       universe,
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}
	snapFS := batch.FS()

	rootedLeaf := tspath.RootedFilePathFromAbsolute(leafFile)
	rootedSub := tspath.RootedDirectoryPathFromAbsolute(subDir)
	rootedNested := tspath.RootedDirectoryPathFromAbsolute(nestedDir)
	rootedDir := tspath.RootedDirectoryPathFromAbsolute(dir)

	if !snapFS.FileExists(rootedLeaf) {
		t.Fatal("snapshotFS.FileExists(deleted leaf.ts) = false, want true")
	}
	if got, ok := snapFS.ReadFile(rootedLeaf); !ok || got != leafText {
		t.Fatalf("snapshotFS.ReadFile(deleted leaf.ts) = (%q, %v), want (%q, true)", got, ok, leafText)
	}
	if !snapFS.DirectoryExists(rootedSub) || !snapFS.DirectoryExists(rootedNested) {
		t.Fatalf("snapshotFS.DirectoryExists(deleted dirs) = (%v, %v), want (true, true)",
			snapFS.DirectoryExists(rootedSub), snapFS.DirectoryExists(rootedNested))
	}

	leafInfo := snapFS.Stat(rootedLeaf.AsPath())
	if leafInfo == nil || leafInfo.IsDir() || leafInfo.Name() != "leaf.ts" || leafInfo.Size() != int64(len(leafText)) {
		t.Fatalf("snapshotFS.Stat(deleted leaf.ts) = %#v, want file leaf.ts size %d", leafInfo, len(leafText))
	}
	nestedInfo := snapFS.Stat(rootedNested.AsPath())
	if nestedInfo == nil || !nestedInfo.IsDir() || nestedInfo.Name() != "nested" {
		t.Fatalf("snapshotFS.Stat(deleted nested dir) = %#v, want dir 'nested'", nestedInfo)
	}

	rootEntries := snapFS.GetAccessibleEntries(rootedDir)
	if !slices.Contains(rootEntries.Directories, "sub") || !slices.Contains(rootEntries.Files, "a.ts") {
		t.Fatalf("snapshotFS.GetAccessibleEntries(dir) = %+v, want dir 'sub' and file 'a.ts'", rootEntries)
	}
	subEntries := snapFS.GetAccessibleEntries(rootedSub)
	if !slices.Contains(subEntries.Directories, "nested") {
		t.Fatalf("snapshotFS.GetAccessibleEntries(sub) = %+v, want dir 'nested'", subEntries)
	}
	nestedEntries := snapFS.GetAccessibleEntries(rootedNested)
	if !slices.Contains(nestedEntries.Files, "leaf.ts") {
		t.Fatalf("snapshotFS.GetAccessibleEntries(nested) = %+v, want file 'leaf.ts'", nestedEntries)
	}

	if got := snapFS.Realpath(rootedLeaf.AsPath()); got != rootedLeaf.AsPath() {
		t.Fatalf("snapshotFS.Realpath(deleted leaf.ts) = %q, want fallback %q", got, rootedLeaf.AsPath())
	}
	if got := snapFS.Realpath(rootedNested.AsPath()); got != rootedNested.AsPath() {
		t.Fatalf("snapshotFS.Realpath(deleted nested) = %q, want fallback %q", got, rootedNested.AsPath())
	}

	// Captured root serves its snapshotted BOM status (including via relative path)
	// without re-querying rawFS; non-root file forwards to rawFS.
	if hasBOM, bomErr := sourcebom.ReadSourceBOM(snapFS, leafFile); bomErr != nil || !hasBOM {
		t.Fatalf("sourcebom.ReadSourceBOM(captured leaf.ts) = (%v, %v), want (true, nil)", hasBOM, bomErr)
	}
	if hasBOM, bomErr := sourcebom.ReadSourceBOM(snapFS, "sub/nested/leaf.ts"); bomErr != nil || !hasBOM {
		t.Fatalf("sourcebom.ReadSourceBOM(relative sub/nested/leaf.ts) = (%v, %v), want (true, nil)", hasBOM, bomErr)
	}
	if rawFS.bomCalls.Load() != bomCallsAfterCapture {
		t.Fatalf("captured ReadSourceBOM re-queried underlying FS (%d -> %d)", bomCallsAfterCapture, rawFS.bomCalls.Load())
	}
	if hasBOM, bomErr := sourcebom.ReadSourceBOM(snapFS, nonRootFile); bomErr != nil || !hasBOM || rawFS.bomCalls.Load() != bomCallsAfterCapture+1 {
		t.Fatalf("non-root ReadSourceBOM = (%v, %v, calls=%d), want (true, nil, %d)", hasBOM, bomErr, rawFS.bomCalls.Load(), bomCallsAfterCapture+1)
	}
}

type staticEntriesCaseInsensitiveFS struct {
	vfs.FS
	dirPath   string
	entries   vfs.Entries
	dirSet    map[string]bool
	fileSet   map[string]string
	bomSet    map[string]bool
	caseSense tspath.CaseSensitivity
}

func (f *staticEntriesCaseInsensitiveFS) CaseSensitivity() tspath.CaseSensitivity { return f.caseSense }
func (f *staticEntriesCaseInsensitiveFS) FileExists(p tspath.RootedFilePath) bool {
	_, ok := f.fileSet[f.caseSense.Canonicalize(p.AsString())]
	return ok
}
func (f *staticEntriesCaseInsensitiveFS) ReadFile(p tspath.RootedFilePath) (string, bool) {
	text, ok := f.fileSet[f.caseSense.Canonicalize(p.AsString())]
	return text, ok
}
func (f *staticEntriesCaseInsensitiveFS) DirectoryExists(p tspath.RootedDirectoryPath) bool {
	return f.dirSet[f.caseSense.Canonicalize(p.AsString())]
}
func (f *staticEntriesCaseInsensitiveFS) GetAccessibleEntries(p tspath.RootedDirectoryPath) vfs.Entries {
	if f.caseSense.Canonicalize(p.AsString()) == f.caseSense.Canonicalize(f.dirPath) {
		return f.entries
	}
	return vfs.Entries{}
}
func (f *staticEntriesCaseInsensitiveFS) ReadSourceBOM(path string) (bool, error) {
	return f.bomSet[f.caseSense.Canonicalize(tspath.NormalizePath(path))], nil
}

func TestRootUniverseSnapshotFSKindReplacementBOMAndSortParity(t *testing.T) {
	t.Parallel()

	// 1. Mid-run file <-> directory replacement and real-disk UTF-8 BOM snapshot.
	dir := tspath.NormalizePath(t.TempDir())
	fileBecomesDir := tspath.ResolvePath(dir, "was_file.ts")
	dirBecomesFile := tspath.ResolvePath(dir, "was_dir")
	nestedLeaf := tspath.ResolvePath(dirBecomesFile, "leaf.ts")
	bomRoot := tspath.ResolvePath(dir, "bom_root.ts")
	fileText := "export const wasFile = 1;\n"
	leafText := "export const leaf = 2;\n"
	bomBody := "export const hadBOM = 3;\n"

	if err := os.MkdirAll(dirBecomesFile, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(fileBecomesDir, []byte(fileText), 0o600); err != nil {
		t.Fatalf("WriteFile was_file.ts: %v", err)
	}
	if err := os.WriteFile(nestedLeaf, []byte(leafText), 0o600); err != nil {
		t.Fatalf("WriteFile leaf.ts: %v", err)
	}
	if err := os.WriteFile(bomRoot, []byte(sourcebom.BOM+bomBody), 0o600); err != nil {
		t.Fatalf("WriteFile bom_root.ts: %v", err)
	}

	rawDisk := bundled.WrapFS(osvfs.FS())
	universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
		RootFileNames:    []string{fileBecomesDir, nestedLeaf, bomRoot},
		Host:             hostfs.CreateCompilerHost(dir, rawDisk),
		CurrentDirectory: dir,
		CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
		SingleThreaded:   true,
	})
	if err != nil {
		t.Fatalf("NewRootUniverse: %v", err)
	}

	// Replace captured file with a directory, replace captured ancestor dir
	// with a BOM file, and overwrite bom_root.ts on disk without BOM.
	if err := os.Remove(fileBecomesDir); err != nil {
		t.Fatalf("Remove was_file.ts: %v", err)
	}
	if err := os.MkdirAll(tspath.ResolvePath(fileBecomesDir, "child"), 0o755); err != nil {
		t.Fatalf("MkdirAll was_file.ts/child: %v", err)
	}
	if err := os.RemoveAll(dirBecomesFile); err != nil {
		t.Fatalf("RemoveAll was_dir: %v", err)
	}
	if err := os.WriteFile(dirBecomesFile, []byte(sourcebom.BOM+"now a file\n"), 0o600); err != nil {
		t.Fatalf("WriteFile was_dir as file: %v", err)
	}
	if err := os.WriteFile(bomRoot, []byte(bomBody), 0o600); err != nil {
		t.Fatalf("rewrite bom_root.ts without BOM: %v", err)
	}

	batch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:  []string{fileBecomesDir, bomRoot},
		Universe:       universe,
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}
	snapFS := batch.FS()

	// Captured file replaced by a directory on disk stays a file everywhere.
	if !snapFS.FileExists(tspath.RootedFilePathFromAbsolute(fileBecomesDir)) {
		t.Fatal("FileExists(was_file.ts replaced by dir) = false, want true")
	}
	if got, ok := snapFS.ReadFile(tspath.RootedFilePathFromAbsolute(fileBecomesDir)); !ok || got != fileText {
		t.Fatalf("ReadFile(was_file.ts replaced by dir) = (%q, %v), want (%q, true)", got, ok, fileText)
	}
	if snapFS.DirectoryExists(tspath.RootedDirectoryPathFromAbsolute(fileBecomesDir)) {
		t.Fatal("DirectoryExists(was_file.ts replaced by dir) = true, want false")
	}
	if entries := snapFS.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(fileBecomesDir)); len(entries.Files) != 0 || len(entries.Directories) != 0 {
		t.Fatalf("GetAccessibleEntries(was_file.ts replaced by dir) = %+v, want empty", entries)
	}
	if info := snapFS.Stat(tspath.RootedPathFromAbsolute(fileBecomesDir)); info == nil || info.IsDir() {
		t.Fatalf("Stat(was_file.ts replaced by dir) = %#v, want non-dir file", info)
	}

	// Captured ancestor directory replaced by a BOM file on disk stays a dir everywhere.
	if snapFS.FileExists(tspath.RootedFilePathFromAbsolute(dirBecomesFile)) {
		t.Fatal("FileExists(was_dir replaced by file) = true, want false")
	}
	if got, ok := snapFS.ReadFile(tspath.RootedFilePathFromAbsolute(dirBecomesFile)); ok || got != "" {
		t.Fatalf("ReadFile(was_dir replaced by file) = (%q, %v), want (\"\", false)", got, ok)
	}
	if !snapFS.DirectoryExists(tspath.RootedDirectoryPathFromAbsolute(dirBecomesFile)) {
		t.Fatal("DirectoryExists(was_dir replaced by file) = false, want true")
	}
	if info := snapFS.Stat(tspath.RootedPathFromAbsolute(dirBecomesFile)); info == nil || !info.IsDir() {
		t.Fatalf("Stat(was_dir replaced by file) = %#v, want dir", info)
	}
	if hasBOM, bomErr := sourcebom.ReadSourceBOM(snapFS, dirBecomesFile); bomErr != nil || hasBOM {
		t.Fatalf("ReadSourceBOM(was_dir replaced by BOM file) = (%v, %v), want (false, nil)", hasBOM, bomErr)
	}

	// Parent directory entries filter out conflicting opposite-kind disk entries.
	parentEntries := snapFS.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(dir))
	if !slices.Contains(parentEntries.Files, "was_file.ts") || slices.Contains(parentEntries.Directories, "was_file.ts") {
		t.Fatalf("parentEntries mishandled was_file.ts: %+v", parentEntries)
	}
	if !slices.Contains(parentEntries.Directories, "was_dir") || slices.Contains(parentEntries.Files, "was_dir") {
		t.Fatalf("parentEntries mishandled was_dir: %+v", parentEntries)
	}

	// Real-disk UTF-8 BOM status was snapshotted before bom_root.ts was overwritten
	// without BOM (and persists even after bom_root.ts is deleted from disk).
	if hasBOM, bomErr := sourcebom.ReadSourceBOM(snapFS, bomRoot); bomErr != nil || !hasBOM {
		t.Fatalf("ReadSourceBOM(bom_root.ts overwritten without BOM) = (%v, %v), want (true, nil)", hasBOM, bomErr)
	}
	if err := os.Remove(bomRoot); err != nil {
		t.Fatalf("Remove bom_root.ts: %v", err)
	}
	if hasBOM, bomErr := sourcebom.ReadSourceBOM(snapFS, bomRoot); bomErr != nil || !hasBOM {
		t.Fatalf("ReadSourceBOM(bom_root.ts deleted) = (%v, %v), want (true, nil)", hasBOM, bomErr)
	}

	// 2. Case-insensitive GetAccessibleEntries preserves exact lexicographical
	// order (["A.js", "a.d.ts"]) without mutating base slices or Symlinks map.
	baseFiles := []string{"A.js", "a.d.ts", "conflict_dir"}
	baseDirs := []string{"conflict_file"}
	baseSymlinks := map[string]struct{}{
		"conflict_dir":  {},
		"conflict_file": {},
		"A.js":          {},
	}
	baseFilesBefore := slices.Clone(baseFiles)
	baseDirsBefore := slices.Clone(baseDirs)
	ciFS := &staticEntriesCaseInsensitiveFS{
		FS:        bundled.WrapFS(osvfs.FS()),
		dirPath:   "/ci",
		caseSense: tspath.CaseInsensitive,
		entries: vfs.Entries{
			Files:       baseFiles,
			Directories: baseDirs,
			Symlinks:    baseSymlinks,
		},
		fileSet: map[string]string{
			"/ci/conflict_file":     "export const cf = 1;\n",
			"/ci/conflict_dir/x.ts": "export const x = 1;\n",
			"/ci/b.ts":              "export const b = 1;\n",
		},
		dirSet: map[string]bool{
			"/ci":              true,
			"/ci/conflict_dir": true,
		},
	}
	ciUniverse, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
		RootFileNames:    []string{"/ci/conflict_file", "/ci/conflict_dir/x.ts", "/ci/b.ts"},
		Host:             hostfs.CreateCompilerHost("/ci", ciFS),
		CurrentDirectory: "/ci",
		CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
		SingleThreaded:   true,
	})
	if err != nil {
		t.Fatalf("ci NewRootUniverse: %v", err)
	}
	ciBatch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:  []string{"/ci/b.ts"},
		Universe:       ciUniverse,
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("ci NewFromRoots: %v", err)
	}
	ciEntries := ciBatch.FS().GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute("/ci"))
	wantFiles := []string{"A.js", "a.d.ts", "b.ts", "conflict_file"}
	wantDirs := []string{"conflict_dir"}
	if !slices.Equal(ciEntries.Files, wantFiles) {
		t.Fatalf("case-insensitive merged Files = %v, want %v", ciEntries.Files, wantFiles)
	}
	if !slices.Equal(ciEntries.Directories, wantDirs) {
		t.Fatalf("case-insensitive merged Directories = %v, want %v", ciEntries.Directories, wantDirs)
	}
	if _, has := ciEntries.Symlinks["conflict_dir"]; has {
		t.Fatalf("filtered opposite-kind entry remained in returned Symlinks: %+v", ciEntries.Symlinks)
	}
	if _, has := ciEntries.Symlinks["conflict_file"]; has {
		t.Fatalf("filtered opposite-kind entry remained in returned Symlinks: %+v", ciEntries.Symlinks)
	}
	if _, has := ciEntries.Symlinks["A.js"]; !has {
		t.Fatalf("unaffected symlink entry dropped from returned Symlinks: %+v", ciEntries.Symlinks)
	}
	// Verify base slices and Symlinks map were not mutated in place.
	if !slices.Equal(baseFiles, baseFilesBefore) || !slices.Equal(baseDirs, baseDirsBefore) || len(baseSymlinks) != 3 {
		t.Fatalf("GetAccessibleEntries mutated base entries in place: files=%v dirs=%v symlinks=%+v", baseFiles, baseDirs, baseSymlinks)
	}
}

type emptyEntriesStubFS struct {
	vfs.FS
}

func (emptyEntriesStubFS) GetAccessibleEntries(tspath.RootedDirectoryPath) vfs.Entries {
	return vfs.Entries{}
}

func TestRootUniverseSnapshotFSHidesMidRunCreatedFilesAndPreservesPreExistingDeps(t *testing.T) {
	t.Parallel()

	dir := tspath.NormalizePath(t.TempDir())
	rootFile := tspath.ResolvePath(dir, "entry.ts")
	preExistingDep := tspath.ResolvePath(dir, "dep.js")
	preExistingReplaced := tspath.ResolvePath(dir, "pre_file.js")
	nodeModulesPkg := tspath.ResolvePath(dir, "node_modules/ext-pkg/index.js")

	if err := os.MkdirAll(tspath.GetDirectoryPath(nodeModulesPkg), 0o755); err != nil {
		t.Fatalf("MkdirAll node_modules: %v", err)
	}
	for path, body := range map[string]string{
		rootFile:            "export const entry = 1;\n",
		preExistingDep:      "export const dep = 2;\n",
		preExistingReplaced: "export const pre = 3;\n",
		nodeModulesPkg:      "export const pkg = 4;\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("WriteFile(%s): %v", path, err)
		}
	}

	rawDisk := bundled.WrapFS(osvfs.FS())
	universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
		RootFileNames:    []string{rootFile},
		Host:             hostfs.CreateCompilerHost(dir, rawDisk),
		CurrentDirectory: dir,
		CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
		SingleThreaded:   true,
	})
	if err != nil {
		t.Fatalf("NewRootUniverse: %v", err)
	}

	// Mutate disk after snapshot capture:
	// - create a new file in snapshotted dir (with BOM to verify ReadSourceBOM too)
	// - create a new subdirectory + file inside snapshotted dir
	// - replace a pre-existing non-root file with a directory
	createdFile := tspath.ResolvePath(dir, "created.js")
	createdDir := tspath.ResolvePath(dir, "newdir")
	createdSubFile := tspath.ResolvePath(createdDir, "inside.js")
	if err := os.WriteFile(createdFile, []byte(sourcebom.BOM+"export const created = 1;\n"), 0o600); err != nil {
		t.Fatalf("WriteFile created.js: %v", err)
	}
	if err := os.MkdirAll(createdDir, 0o755); err != nil {
		t.Fatalf("MkdirAll newdir: %v", err)
	}
	if err := os.WriteFile(createdSubFile, []byte("export const inside = 1;\n"), 0o600); err != nil {
		t.Fatalf("WriteFile newdir/inside.js: %v", err)
	}
	if err := os.Remove(preExistingReplaced); err != nil {
		t.Fatalf("Remove pre_file.js: %v", err)
	}
	if err := os.MkdirAll(preExistingReplaced, 0o755); err != nil {
		t.Fatalf("MkdirAll pre_file.js: %v", err)
	}

	batch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:  []string{rootFile},
		Universe:       universe,
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}
	snapFS := batch.FS()

	// 1. Newly created file in snapshotted dir is completely hidden.
	if snapFS.FileExists(tspath.RootedFilePathFromAbsolute(createdFile)) {
		t.Fatal("FileExists(mid-run created.js) = true, want false")
	}
	if got, ok := snapFS.ReadFile(tspath.RootedFilePathFromAbsolute(createdFile)); ok || got != "" {
		t.Fatalf("ReadFile(mid-run created.js) = (%q, %v), want (\"\", false)", got, ok)
	}
	if info := snapFS.Stat(tspath.RootedPathFromAbsolute(createdFile)); info != nil {
		t.Fatalf("Stat(mid-run created.js) = %#v, want nil", info)
	}
	if got := snapFS.Realpath(tspath.RootedPathFromAbsolute(createdFile)); got != tspath.RootedPathFromAbsolute(createdFile) {
		t.Fatalf("Realpath(mid-run created.js) = %q, want original path", got)
	}
	if hasBOM, bomErr := sourcebom.ReadSourceBOM(snapFS, createdFile); bomErr != nil || hasBOM {
		t.Fatalf("ReadSourceBOM(mid-run created.js) = (%v, %v), want (false, nil)", hasBOM, bomErr)
	}

	// 2. Newly created subdirectory + nested file are completely hidden.
	if snapFS.DirectoryExists(tspath.RootedDirectoryPathFromAbsolute(createdDir)) {
		t.Fatal("DirectoryExists(mid-run newdir) = true, want false")
	}
	if snapFS.FileExists(tspath.RootedFilePathFromAbsolute(createdSubFile)) {
		t.Fatal("FileExists(mid-run newdir/inside.js) = true, want false")
	}
	if got, ok := snapFS.ReadFile(tspath.RootedFilePathFromAbsolute(createdSubFile)); ok || got != "" {
		t.Fatalf("ReadFile(mid-run newdir/inside.js) = (%q, %v), want (\"\", false)", got, ok)
	}
	if info := snapFS.Stat(tspath.RootedPathFromAbsolute(createdDir)); info != nil {
		t.Fatalf("Stat(mid-run newdir) = %#v, want nil", info)
	}
	if info := snapFS.Stat(tspath.RootedPathFromAbsolute(createdSubFile)); info != nil {
		t.Fatalf("Stat(mid-run newdir/inside.js) = %#v, want nil", info)
	}
	if entries := snapFS.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(createdDir)); len(entries.Files) != 0 || len(entries.Directories) != 0 {
		t.Fatalf("GetAccessibleEntries(mid-run newdir) = %+v, want empty", entries)
	}
	dirEntries := snapFS.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(dir))
	if slices.Contains(dirEntries.Files, "created.js") || slices.Contains(dirEntries.Directories, "newdir") {
		t.Fatalf("GetAccessibleEntries(dir) leaked mid-run creations: %+v", dirEntries)
	}

	// 3. Pre-existing non-root file and pre-existing node_modules subdir stay visible and readable.
	if !snapFS.FileExists(tspath.RootedFilePathFromAbsolute(preExistingDep)) {
		t.Fatal("FileExists(pre-existing dep.js) = false, want true")
	}
	if got, ok := snapFS.ReadFile(tspath.RootedFilePathFromAbsolute(preExistingDep)); !ok || got != "export const dep = 2;\n" {
		t.Fatalf("ReadFile(pre-existing dep.js) = (%q, %v)", got, ok)
	}
	if !snapFS.DirectoryExists(tspath.RootedDirectoryPathFromAbsolute(tspath.ResolvePath(dir, "node_modules"))) {
		t.Fatal("DirectoryExists(pre-existing node_modules) = false, want true")
	}
	if !snapFS.FileExists(tspath.RootedFilePathFromAbsolute(nodeModulesPkg)) {
		t.Fatal("FileExists(pre-existing node_modules/ext-pkg/index.js) = false, want true")
	}
	if got, ok := snapFS.ReadFile(tspath.RootedFilePathFromAbsolute(nodeModulesPkg)); !ok || got != "export const pkg = 4;\n" {
		t.Fatalf("ReadFile(pre-existing node_modules/ext-pkg/index.js) = (%q, %v)", got, ok)
	}

	// 4. Pre-existing non-root file replaced by a directory mid-run stays a file, never a dir.
	if !snapFS.FileExists(tspath.RootedFilePathFromAbsolute(preExistingReplaced)) {
		t.Fatal("FileExists(pre_file.js replaced by dir) = false, want true")
	}
	if snapFS.DirectoryExists(tspath.RootedDirectoryPathFromAbsolute(preExistingReplaced)) {
		t.Fatal("DirectoryExists(pre_file.js replaced by dir) = true, want false")
	}
	if info := snapFS.Stat(tspath.RootedPathFromAbsolute(preExistingReplaced)); info != nil {
		t.Fatalf("Stat(pre_file.js replaced by dir) = %#v, want nil (suppressed conflicting dir)", info)
	}

	// 5. Stub/execute-only FS returning empty GetAccessibleEntries marks listing
	// non-authoritative and falls back safely without breaking non-root lookups.
	stubUniverse, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
		RootFileNames:    []string{rootFile},
		Host:             hostfs.CreateCompilerHost(dir, emptyEntriesStubFS{FS: rawDisk}),
		CurrentDirectory: dir,
		CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
		SingleThreaded:   true,
	})
	if err != nil {
		t.Fatalf("stub NewRootUniverse: %v", err)
	}
	stubBatch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:  []string{rootFile},
		Universe:       stubUniverse,
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("stub NewFromRoots: %v", err)
	}
	if !stubBatch.FS().FileExists(tspath.RootedFilePathFromAbsolute(preExistingDep)) {
		t.Fatal("non-authoritative snapshotFS hid pre-existing dep.js")
	}
}

type countingAccessibleEntriesFS struct {
	vfs.FS
	mu    sync.Mutex
	calls map[string]int
}

func (f *countingAccessibleEntriesFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	f.mu.Lock()
	if f.calls == nil {
		f.calls = make(map[string]int)
	}
	f.calls[tspath.NormalizePath(path.AsString())]++
	f.mu.Unlock()
	return f.FS.GetAccessibleEntries(path)
}

func (f *countingAccessibleEntriesFS) callCount(dir string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[tspath.NormalizePath(dir)]
}

func TestRootUniverseSnapshotFSGetAccessibleEntriesCachesRepeatedLookups(t *testing.T) {
	// Not t.Parallel(): testing.AllocsPerRun requires no concurrent test allocations.
	const (
		root      = "/flat-cache/workspace/src"
		ancestor  = "/flat-cache"
		fileCount = 1024
	)
	files := make(map[string]string, fileCount)
	roots := make([]string, 0, fileCount)
	for i := range fileCount {
		p := fmt.Sprintf("%s/f_%04d.ts", root, i)
		files[p] = fmt.Sprintf("export const v%d = %d;\n", i, i)
		roots = append(roots, p)
	}
	countingFS := &countingAccessibleEntriesFS{
		FS: hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files),
	}
	universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
		RootFileNames:    roots,
		Host:             hostfs.CreateCompilerHost("/flat-cache/workspace", countingFS),
		CurrentDirectory: "/flat-cache/workspace",
		CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
		SingleThreaded:   true,
	})
	if err != nil {
		t.Fatalf("NewRootUniverse: %v", err)
	}
	batch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:  roots[:4],
		Universe:       universe,
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}
	snapFS := batch.FS()
	rootedFlat := tspath.RootedDirectoryPathFromAbsolute(root)
	rootedAncestor := tspath.RootedDirectoryPathFromAbsolute(ancestor)

	// Warm the higher ancestor cache once (above snapshotCeiling /flat-cache/workspace).
	if got := snapFS.GetAccessibleEntries(rootedFlat); len(got.Files) != fileCount {
		t.Fatalf("GetAccessibleEntries(flat) len=%d, want %d", len(got.Files), fileCount)
	}
	if got := snapFS.GetAccessibleEntries(rootedAncestor); !slices.Contains(got.Directories, "workspace") {
		t.Fatalf("GetAccessibleEntries(ancestor) = %+v, want dir 'workspace'", got)
	}

	if allocs := testing.AllocsPerRun(1000, func() {
		entries := snapFS.GetAccessibleEntries(rootedFlat)
		if len(entries.Files) != fileCount {
			t.Fatalf("unexpected flat entry count: %d", len(entries.Files))
		}
	}); allocs != 0 {
		t.Fatalf("repeated GetAccessibleEntries(flat) allocated %.1f allocs/op, want 0", allocs)
	}
	if allocs := testing.AllocsPerRun(1000, func() {
		entries := snapFS.GetAccessibleEntries(rootedAncestor)
		if len(entries.Directories) == 0 {
			t.Fatal("unexpected empty ancestor entries")
		}
	}); allocs != 0 {
		t.Fatalf("repeated GetAccessibleEntries(ancestor) allocated %.1f allocs/op, want 0", allocs)
	}

	if got := countingFS.callCount(root); got != 1 {
		t.Fatalf("underlying GetAccessibleEntries(%s) called %d times, want 1", root, got)
	}
	if got := countingFS.callCount(ancestor); got != 1 {
		t.Fatalf("underlying GetAccessibleEntries(%s) called %d times, want 1", ancestor, got)
	}
}

type syntheticAliasFileInfo struct {
	name string
	size int64
	mode fs.FileMode
}

func (fi *syntheticAliasFileInfo) Name() string       { return fi.name }
func (fi *syntheticAliasFileInfo) Size() int64        { return fi.size }
func (fi *syntheticAliasFileInfo) Mode() fs.FileMode  { return fi.mode }
func (fi *syntheticAliasFileInfo) ModTime() time.Time { return time.Time{} }
func (fi *syntheticAliasFileInfo) IsDir() bool        { return fi.mode.IsDir() }
func (fi *syntheticAliasFileInfo) Sys() any           { return nil }

type syntheticAliasEntry struct {
	content string
	hasBOM  bool
	info    *syntheticAliasFileInfo
}

type syntheticAliasFS struct {
	vfs.FS
	mu       sync.RWMutex
	files    map[string]*syntheticAliasEntry
	dirs     map[string]*syntheticAliasFileInfo
	aliases  map[string]string
	symlinks map[string]string
}

var (
	_ vfs.FS              = (*syntheticAliasFS)(nil)
	_ sourcebom.BOMSource = (*syntheticAliasFS)(nil)
)

func newSyntheticAliasFS() *syntheticAliasFS {
	return &syntheticAliasFS{
		FS:       bundled.WrapFS(osvfs.FS()),
		files:    make(map[string]*syntheticAliasEntry),
		dirs:     make(map[string]*syntheticAliasFileInfo),
		aliases:  make(map[string]string),
		symlinks: make(map[string]string),
	}
}

func (f *syntheticAliasFS) CaseSensitivity() tspath.CaseSensitivity {
	return tspath.CaseSensitive
}

func (f *syntheticAliasFS) ensureDirLocked(dir string) {
	cur := tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(dir))
	for cur != "" {
		if _, ok := f.dirs[cur]; !ok {
			name := tspath.GetBaseFileName(cur)
			if name == "" {
				name = cur
			}
			f.dirs[cur] = &syntheticAliasFileInfo{name: name, mode: fs.ModeDir}
		}
		parent := tspath.GetDirectoryPath(cur)
		if parent == "" || parent == cur {
			break
		}
		cur = parent
	}
}

func (f *syntheticAliasFS) setFile(path, content string, hasBOM bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	norm := tspath.NormalizePath(path)
	f.ensureDirLocked(tspath.GetDirectoryPath(norm))
	if existing, ok := f.files[norm]; ok {
		existing.content = content
		existing.hasBOM = hasBOM
		existing.info.size = int64(len(content))
		return
	}
	f.files[norm] = &syntheticAliasEntry{
		content: content,
		hasBOM:  hasBOM,
		info: &syntheticAliasFileInfo{
			name: tspath.GetBaseFileName(norm),
			size: int64(len(content)),
		},
	}
}

func (f *syntheticAliasFS) addAlias(aliasPath, canonicalPath string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.aliases[tspath.NormalizePath(aliasPath)] = tspath.NormalizePath(canonicalPath)
}

func (f *syntheticAliasFS) addSymlink(linkPath, targetPath string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	norm := tspath.NormalizePath(linkPath)
	f.ensureDirLocked(tspath.GetDirectoryPath(norm))
	f.symlinks[norm] = tspath.NormalizePath(targetPath)
}

func (f *syntheticAliasFS) resolveTargetLocked(raw string) (string, bool) {
	norm := tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(raw))
	if norm == "" {
		norm = "/"
	}
	if canonical, ok := f.aliases[norm]; ok {
		norm = canonical
	}
	if target, ok := f.symlinks[norm]; ok {
		return target, true
	}
	return norm, false
}

func (f *syntheticAliasFS) FileExists(path tspath.RootedFilePath) bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	target, _ := f.resolveTargetLocked(path.AsString())
	_, ok := f.files[target]
	return ok
}

func (f *syntheticAliasFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	target, _ := f.resolveTargetLocked(path.AsString())
	entry, ok := f.files[target]
	if !ok {
		return "", false
	}
	return entry.content, true
}

func (f *syntheticAliasFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	target, _ := f.resolveTargetLocked(path.AsString())
	_, ok := f.dirs[target]
	return ok
}

func (f *syntheticAliasFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	f.mu.RLock()
	defer f.mu.RUnlock()
	target, _ := f.resolveTargetLocked(path.AsString())
	if entry, ok := f.files[target]; ok {
		return entry.info
	}
	if dirInfo, ok := f.dirs[target]; ok {
		return dirInfo
	}
	return nil
}

func (f *syntheticAliasFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	f.mu.RLock()
	defer f.mu.RUnlock()
	target, _ := f.resolveTargetLocked(path.AsString())
	entries := vfs.Entries{Symlinks: map[string]struct{}{}}
	for filePath := range f.files {
		if tspath.GetDirectoryPath(filePath) == target {
			entries.Files = append(entries.Files, tspath.GetBaseFileName(filePath))
		}
	}
	for linkPath, linkTarget := range f.symlinks {
		if tspath.GetDirectoryPath(linkPath) != target {
			continue
		}
		name := tspath.GetBaseFileName(linkPath)
		if _, ok := f.files[linkTarget]; ok {
			entries.Files = append(entries.Files, name)
			entries.Symlinks[name] = struct{}{}
		} else if _, ok := f.dirs[linkTarget]; ok {
			entries.Directories = append(entries.Directories, name)
			entries.Symlinks[name] = struct{}{}
		}
	}
	for dirPath := range f.dirs {
		if dirPath != target && tspath.GetDirectoryPath(dirPath) == target {
			entries.Directories = append(entries.Directories, tspath.GetBaseFileName(dirPath))
		}
	}
	slices.Sort(entries.Files)
	slices.Sort(entries.Directories)
	return entries
}

func (f *syntheticAliasFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	f.mu.RLock()
	defer f.mu.RUnlock()
	norm := tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(path.AsString()))
	if canonical, ok := f.aliases[norm]; ok {
		if target, isSym := f.symlinks[canonical]; isSym {
			return tspath.RootedPathFromNormalized(target)
		}
	}
	if target, ok := f.symlinks[norm]; ok {
		return tspath.RootedPathFromNormalized(target)
	}
	return path
}

func (f *syntheticAliasFS) ReadSourceBOM(path string) (bool, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	target, _ := f.resolveTargetLocked(path)
	entry, ok := f.files[target]
	if !ok {
		return false, nil
	}
	return entry.hasBOM, nil
}

func TestRootUniverseSnapshotFSResolvesEquivalentSpellingsAndPreservesDistinctNames(t *testing.T) {
	t.Parallel()

	const (
		nfdFileName = "cafe\u0301.js"
		nfcFileName = "caf\u00e9.js"
		nfdDirName  = "cafe\u0301-dir"
		nfcDirName  = "caf\u00e9-dir"
	)

	t.Run("synthetic equivalent spellings", func(t *testing.T) {
		t.Parallel()

		const rootDir = "/alias-proj"
		nfdFile := rootDir + "/" + nfdFileName
		nfcFile := rootDir + "/" + nfcFileName
		nfdDir := rootDir + "/" + nfdDirName
		nfcDir := rootDir + "/" + nfcDirName
		nfdNested := nfdDir + "/nested.js"
		nfcNested := nfcDir + "/nested.js"
		yFile := rootDir + "/y.js"

		baseFS := newSyntheticAliasFS()
		baseFS.setFile(nfdFile, "export const present = 1;\n", true)
		baseFS.setFile(nfdNested, "export const nested = 2;\n", false)
		baseFS.setFile(yFile, "export const y = 3;\n", false)
		// Pre-existing symlink sorting ahead of cafe\u0301.js (verifies non-symlink
		// aliases skip pre-existing symlinks) and a pre-existing NFD symlink
		// queried through an NFC alias alongside a mid-run symlink to y.js.
		baseFS.addSymlink(rootDir+"/a-link.js", nfdFile)
		baseFS.addSymlink(rootDir+"/pre-"+nfdFileName, yFile)
		baseFS.addAlias(nfcFile, nfdFile)
		baseFS.addAlias(nfcDir, nfdDir)
		baseFS.addAlias(nfcNested, nfdNested)
		baseFS.addAlias(rootDir+"/pre-"+nfcFileName, rootDir+"/pre-"+nfdFileName)

		universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
			RootFileNames:    []string{nfdFile, nfdNested, yFile},
			Host:             hostfs.CreateCompilerHost(rootDir, baseFS),
			CurrentDirectory: rootDir,
			CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
			SingleThreaded:   true,
		})
		if err != nil {
			t.Fatalf("NewRootUniverse: %v", err)
		}
		batch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:  []string{yFile},
			Universe:       universe,
			SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}
		snapFS := batch.FS()

		// Mutate backing FS after capture: edit captured file in-place, drop BOM,
		// create a brand-new sibling file, and create a mid-run symlink to y.js
		// (even though pre-cafe\u0301.js -> y.js already existed at capture time).
		baseFS.setFile(nfdFile, "export const mutated = 999;\n", false)
		baseFS.setFile(rootDir+"/z.js", "export const created = 4;\n", false)
		baseFS.addSymlink(rootDir+"/new-link.js", yFile)

		if !snapFS.FileExists(tspath.RootedFilePathFromAbsolute(nfcFile)) {
			t.Fatalf("FileExists(%q) = false, want true via equivalent spelling", nfcFile)
		}
		if got, ok := snapFS.ReadFile(tspath.RootedFilePathFromAbsolute(nfcFile)); !ok || got != "export const present = 1;\n" {
			t.Fatalf("ReadFile(%q) = (%q, %v), want frozen snapshot content", nfcFile, got, ok)
		}
		if info := snapFS.Stat(tspath.RootedPathFromAbsolute(nfcFile)); info == nil || info.IsDir() || info.Size() != int64(len("export const present = 1;\n")) {
			t.Fatalf("Stat(%q) = %+v, want frozen file size", nfcFile, info)
		}
		if hasBOM, bomErr := sourcebom.ReadSourceBOM(snapFS, nfcFile); bomErr != nil || !hasBOM {
			t.Fatalf("ReadSourceBOM(%q) = (%v, %v), want (true, nil)", nfcFile, hasBOM, bomErr)
		}
		if !snapFS.FileExists(tspath.RootedFilePathFromAbsolute(rootDir + "/pre-" + nfcFileName)) {
			t.Fatal("FileExists(pre-existing symlink alias) = false, want true")
		}
		if !snapFS.DirectoryExists(tspath.RootedDirectoryPathFromAbsolute(nfcDir)) {
			t.Fatalf("DirectoryExists(%q) = false, want true via equivalent spelling", nfcDir)
		}
		if info := snapFS.Stat(tspath.RootedPathFromAbsolute(nfcDir)); info == nil || !info.IsDir() {
			t.Fatalf("Stat(%q) = %+v, want directory FileInfo", nfcDir, info)
		}
		if entries := snapFS.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(nfcDir)); !slices.Contains(entries.Files, "nested.js") {
			t.Fatalf("GetAccessibleEntries(%q) = %+v, want nested.js", nfcDir, entries)
		}
		if !snapFS.FileExists(tspath.RootedFilePathFromAbsolute(nfcNested)) {
			t.Fatalf("FileExists(%q) = false, want true through aliased dir", nfcNested)
		}
		if got, ok := snapFS.ReadFile(tspath.RootedFilePathFromAbsolute(nfcNested)); !ok || got != "export const nested = 2;\n" {
			t.Fatalf("ReadFile(%q) = (%q, %v), want frozen nested content", nfcNested, got, ok)
		}
		if snapFS.FileExists(tspath.RootedFilePathFromAbsolute(rootDir + "/z.js")) {
			t.Fatal("FileExists(newly created z.js) = true, want false")
		}
		if snapFS.FileExists(tspath.RootedFilePathFromAbsolute(rootDir + "/new-link.js")) {
			t.Fatal("FileExists(mid-run symlink new-link.js) = true, want false")
		}
	})

	t.Run("synthetic distinct spellings", func(t *testing.T) {
		t.Parallel()

		const rootDir = "/distinct-proj"
		nfdFile := rootDir + "/" + nfdFileName
		nfcFile := rootDir + "/" + nfcFileName

		// Case A: only NFD existed at capture; NFC created mid-run must stay absent.
		baseFS := newSyntheticAliasFS()
		baseFS.setFile(nfdFile, "export const nfd = 1;\n", false)
		universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
			RootFileNames:    []string{nfdFile},
			Host:             hostfs.CreateCompilerHost(rootDir, baseFS),
			CurrentDirectory: rootDir,
			CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
			SingleThreaded:   true,
		})
		if err != nil {
			t.Fatalf("NewRootUniverse: %v", err)
		}
		batch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:  []string{nfdFile},
			Universe:       universe,
			SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}
		baseFS.setFile(nfcFile, "export const created = 2;\n", false)
		if batch.FS().FileExists(tspath.RootedFilePathFromAbsolute(nfcFile)) {
			t.Fatalf("FileExists(%q) = true on distinct-name FS after mid-run create, want false", nfcFile)
		}
		if _, ok := batch.FS().ReadFile(tspath.RootedFilePathFromAbsolute(nfcFile)); ok {
			t.Fatalf("ReadFile(%q) succeeded on distinct-name FS after mid-run create, want false", nfcFile)
		}

		// Case B: both distinct spellings existed at capture; each keeps its own text.
		bothFS := newSyntheticAliasFS()
		bothFS.setFile(nfdFile, "export const nfd = 1;\n", false)
		bothFS.setFile(nfcFile, "export const nfc = 2;\n", false)
		bothUniverse, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
			RootFileNames:    []string{nfdFile, nfcFile},
			Host:             hostfs.CreateCompilerHost(rootDir, bothFS),
			CurrentDirectory: rootDir,
			CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
			SingleThreaded:   true,
		})
		if err != nil {
			t.Fatalf("NewRootUniverse(both): %v", err)
		}
		bothBatch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:  []string{nfdFile},
			Universe:       bothUniverse,
			SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots(both): %v", err)
		}
		if got, ok := bothBatch.FS().ReadFile(tspath.RootedFilePathFromAbsolute(nfdFile)); !ok || got != "export const nfd = 1;\n" {
			t.Fatalf("ReadFile(NFD) = (%q, %v), want NFD text", got, ok)
		}
		if got, ok := bothBatch.FS().ReadFile(tspath.RootedFilePathFromAbsolute(nfcFile)); !ok || got != "export const nfc = 2;\n" {
			t.Fatalf("ReadFile(NFC) = (%q, %v), want NFC text", got, ok)
		}
	})

	t.Run("real disk unicode equivalent spellings and symlink guard", func(t *testing.T) {
		t.Parallel()

		tmpDir := t.TempDir()
		probeNFD := filepath.Join(tmpDir, "probe_"+nfdFileName)
		probeNFC := filepath.Join(tmpDir, "probe_"+nfcFileName)
		if err := os.WriteFile(probeNFD, []byte("probe"), 0o600); err != nil {
			t.Fatalf("write probe: %v", err)
		}
		nfdInfo, err1 := os.Stat(probeNFD)
		nfcInfo, err2 := os.Stat(probeNFC)
		if err1 != nil || err2 != nil || !os.SameFile(nfdInfo, nfcInfo) {
			t.Skip("host filesystem treats Unicode NFC and NFD filenames as distinct")
		}

		workDir := filepath.Join(tmpDir, "proj")
		if err := os.MkdirAll(filepath.Join(workDir, nfdDirName), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(workDir, nfdFileName), []byte(sourcebom.BOM+"export const present = 1;\n"), 0o600); err != nil {
			t.Fatalf("write nfd file: %v", err)
		}
		if err := os.WriteFile(filepath.Join(workDir, nfdDirName, "nested.js"), []byte("export const nested = 2;\n"), 0o600); err != nil {
			t.Fatalf("write nested: %v", err)
		}
		if err := os.WriteFile(filepath.Join(workDir, "y.js"), []byte("export const y = 3;\n"), 0o600); err != nil {
			t.Fatalf("write y.js: %v", err)
		}
		if err := os.Symlink(filepath.Join(workDir, "y.js"), filepath.Join(workDir, "sym-"+nfdFileName)); err != nil {
			t.Fatalf("symlink pre-existing: %v", err)
		}

		normDir := tspath.NormalizePath(workDir)
		nfdPath := tspath.ResolvePath(normDir, nfdFileName)
		nfcPath := tspath.ResolvePath(normDir, nfcFileName)
		nfdNestedPath := tspath.ResolvePath(normDir, nfdDirName+"/nested.js")
		nfcDirPath := tspath.ResolvePath(normDir, nfcDirName)
		nfcNestedPath := tspath.ResolvePath(normDir, nfcDirName+"/nested.js")
		yPath := tspath.ResolvePath(normDir, "y.js")
		nfcSymPath := tspath.ResolvePath(normDir, "sym-"+nfcFileName)

		diskFS := projectfs.NewCachedDiskFS()
		universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
			RootFileNames:    []string{nfdPath, nfdNestedPath, yPath},
			Host:             hostfs.CreateCompilerHost(normDir, diskFS),
			CurrentDirectory: normDir,
			CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
			SingleThreaded:   true,
		})
		if err != nil {
			t.Fatalf("NewRootUniverse: %v", err)
		}
		batch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:  []string{yPath},
			Universe:       universe,
			SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}
		snapFS := batch.FS()

		// Mid-run in-place edit (keeps inode), create a new regular file,
		// create a hard link to y.js, and create a new symlink pointing to y.js.
		if err := os.WriteFile(filepath.Join(workDir, nfdFileName), []byte("export const mutated = 999;\n"), 0o600); err != nil {
			t.Fatalf("edit nfd file: %v", err)
		}
		if err := os.WriteFile(filepath.Join(workDir, "z.js"), []byte("export const created = 4;\n"), 0o600); err != nil {
			t.Fatalf("create z.js: %v", err)
		}
		if err := os.Link(filepath.Join(workDir, "y.js"), filepath.Join(workDir, "hard-link.js")); err != nil {
			t.Fatalf("hard link hard-link.js: %v", err)
		}
		if err := os.Symlink(filepath.Join(workDir, "y.js"), filepath.Join(workDir, "new-link.js")); err != nil {
			t.Fatalf("symlink new-link.js: %v", err)
		}

		if !snapFS.FileExists(tspath.RootedFilePathFromAbsolute(nfcPath)) {
			t.Fatalf("FileExists(%q) = false, want true", nfcPath)
		}
		if got, ok := snapFS.ReadFile(tspath.RootedFilePathFromAbsolute(nfcPath)); !ok || got != "export const present = 1;\n" {
			t.Fatalf("ReadFile(%q) = (%q, %v), want frozen text", nfcPath, got, ok)
		}
		if hasBOM, bomErr := sourcebom.ReadSourceBOM(snapFS, nfcPath); bomErr != nil || !hasBOM {
			t.Fatalf("ReadSourceBOM(%q) = (%v, %v), want (true, nil)", nfcPath, hasBOM, bomErr)
		}
		if !snapFS.DirectoryExists(tspath.RootedDirectoryPathFromAbsolute(nfcDirPath)) {
			t.Fatalf("DirectoryExists(%q) = false, want true", nfcDirPath)
		}
		if entries := snapFS.GetAccessibleEntries(tspath.RootedDirectoryPathFromAbsolute(nfcDirPath)); !slices.Contains(entries.Files, "nested.js") {
			t.Fatalf("GetAccessibleEntries(%q) = %+v, want nested.js", nfcDirPath, entries)
		}
		if !snapFS.FileExists(tspath.RootedFilePathFromAbsolute(nfcNestedPath)) {
			t.Fatalf("FileExists(%q) = false, want true", nfcNestedPath)
		}
		if got, ok := snapFS.ReadFile(tspath.RootedFilePathFromAbsolute(nfcNestedPath)); !ok || got != "export const nested = 2;\n" {
			t.Fatalf("ReadFile(%q) = (%q, %v), want frozen nested text", nfcNestedPath, got, ok)
		}
		if !snapFS.FileExists(tspath.RootedFilePathFromAbsolute(nfcSymPath)) {
			t.Fatalf("FileExists(pre-existing symlink alias %q) = false, want true", nfcSymPath)
		}
		if snapFS.FileExists(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(normDir, "z.js"))) {
			t.Fatal("FileExists(mid-run created z.js) = true, want false")
		}
		hardLinkPath := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(normDir, "hard-link.js"))
		if snapFS.FileExists(hardLinkPath) {
			t.Fatal("FileExists(mid-run hard link hard-link.js) = true, want false")
		}
		if _, ok := snapFS.ReadFile(hardLinkPath); ok {
			t.Fatal("ReadFile(mid-run hard link hard-link.js) succeeded, want false")
		}
		if snapFS.FileExists(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(normDir, "new-link.js"))) {
			t.Fatal("FileExists(mid-run created symlink new-link.js) = true, want false")
		}

		// Verify Unicode full case-folding equivalences (long-s <-> ASCII s in
		// both directions, Greek final sigma <-> sigma, and Turkish dotted I)
		// whenever the host filesystem treats the pair as the same file.
		for _, pair := range []struct {
			label    string
			stored   string
			queried  string
			contents string
		}{
			{label: "long-s to ascii s", stored: "\u017f.js", queried: "s.js", contents: "export const longS = 1;\n"},
			{label: "ascii s to long-s", stored: "s.js", queried: "\u017f.js", contents: "export const asciiS = 2;\n"},
			{label: "final sigma to sigma", stored: "\u03c2.js", queried: "\u03c3.js", contents: "export const sigma = 3;\n"},
			{label: "turkish dotted I", stored: "\u0130.js", queried: "i\u0307.js", contents: "export const dottedI = 4;\n"},
		} {
			pairDir := filepath.Join(tmpDir, "fold_"+strings.ReplaceAll(pair.label, " ", "_"))
			if err := os.MkdirAll(pairDir, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", pair.label, err)
			}
			storedHost := filepath.Join(pairDir, pair.stored)
			queriedHost := filepath.Join(pairDir, pair.queried)
			if err := os.WriteFile(storedHost, []byte(pair.contents), 0o600); err != nil {
				t.Fatalf("write %s: %v", pair.label, err)
			}
			storedStat, err1 := os.Stat(storedHost)
			queriedStat, err2 := os.Stat(queriedHost)
			if err1 != nil || err2 != nil || !os.SameFile(storedStat, queriedStat) {
				continue
			}

			normPairDir := tspath.NormalizePath(pairDir)
			storedPath := tspath.ResolvePath(normPairDir, pair.stored)
			queriedPath := tspath.ResolvePath(normPairDir, pair.queried)
			pairUniverse, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
				RootFileNames:    []string{storedPath},
				Host:             hostfs.CreateCompilerHost(normPairDir, projectfs.NewCachedDiskFS()),
				CurrentDirectory: normPairDir,
				CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
				SingleThreaded:   true,
			})
			if err != nil {
				t.Fatalf("NewRootUniverse(%s): %v", pair.label, err)
			}
			pairBatch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
				RootFileNames:  []string{storedPath},
				Universe:       pairUniverse,
				SingleThreaded: true,
			})
			if err != nil {
				t.Fatalf("NewFromRoots(%s): %v", pair.label, err)
			}
			if err := os.WriteFile(storedHost, []byte("export const mutated = 999;\n"), 0o600); err != nil {
				t.Fatalf("edit %s: %v", pair.label, err)
			}
			pairFS := pairBatch.FS()
			if !pairFS.FileExists(tspath.RootedFilePathFromAbsolute(queriedPath)) {
				t.Fatalf("FileExists(%s: %q) = false, want true", pair.label, queriedPath)
			}
			if got, ok := pairFS.ReadFile(tspath.RootedFilePathFromAbsolute(queriedPath)); !ok || got != pair.contents {
				t.Fatalf("ReadFile(%s: %q) = (%q, %v), want %q", pair.label, queriedPath, got, ok, pair.contents)
			}
		}
	})

	t.Run("real disk rejects mid-run hard link", func(t *testing.T) {
		t.Parallel()

		workDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workDir, "y.js"), []byte("export const y = 1;\n"), 0o600); err != nil {
			t.Fatalf("write y.js: %v", err)
		}
		normDir := tspath.NormalizePath(workDir)
		yPath := tspath.ResolvePath(normDir, "y.js")
		zPath := tspath.ResolvePath(normDir, "z.js")

		diskFS := projectfs.NewCachedDiskFS()
		universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
			RootFileNames:    []string{yPath},
			Host:             hostfs.CreateCompilerHost(normDir, diskFS),
			CurrentDirectory: normDir,
			CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
			SingleThreaded:   true,
		})
		if err != nil {
			t.Fatalf("NewRootUniverse: %v", err)
		}
		batch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:  []string{yPath},
			Universe:       universe,
			SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}

		if err := os.Link(filepath.Join(workDir, "y.js"), filepath.Join(workDir, "z.js")); err != nil {
			t.Fatalf("os.Link: %v", err)
		}
		snapFS := batch.FS()
		if snapFS.FileExists(tspath.RootedFilePathFromAbsolute(zPath)) {
			t.Fatal("FileExists(mid-run hard link z.js) = true, want false")
		}
		if _, ok := snapFS.ReadFile(tspath.RootedFilePathFromAbsolute(zPath)); ok {
			t.Fatal("ReadFile(mid-run hard link z.js) succeeded, want false")
		}

		// On distinct-name Unix filesystems (e.g. Linux ext4), also verify a
		// mid-run hard link sharing the same folded candidate key (NFD -> NFC)
		// is rejected via the multi-link live distinct-entry check.
		nfdHost := filepath.Join(workDir, nfdFileName)
		nfcHost := filepath.Join(workDir, nfcFileName)
		if err := os.WriteFile(nfdHost, []byte("export const nfd = 1;\n"), 0o600); err != nil {
			t.Fatalf("write nfd: %v", err)
		}
		nfdPath := tspath.ResolvePath(normDir, nfdFileName)
		nfcPath := tspath.ResolvePath(normDir, nfcFileName)
		u2, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
			RootFileNames:    []string{nfdPath},
			Host:             hostfs.CreateCompilerHost(normDir, projectfs.NewCachedDiskFS()),
			CurrentDirectory: normDir,
			CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
			SingleThreaded:   true,
		})
		if err != nil {
			t.Fatalf("NewRootUniverse(nfd): %v", err)
		}
		b2, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:  []string{nfdPath},
			Universe:       u2,
			SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots(nfd): %v", err)
		}
		if linkErr := os.Link(nfdHost, nfcHost); linkErr == nil {
			if b2.FS().FileExists(tspath.RootedFilePathFromAbsolute(nfcPath)) {
				t.Fatal("FileExists(same-fold mid-run hard link) = true, want false")
			}
			if _, ok := b2.FS().ReadFile(tspath.RootedFilePathFromAbsolute(nfcPath)); ok {
				t.Fatal("ReadFile(same-fold mid-run hard link) succeeded, want false")
			}
		}
	})

	t.Run("remapped OS-backed VFS ignores unrelated host file at logical path", func(t *testing.T) {
		t.Parallel()

		tmpDir := t.TempDir()
		logicalDir := filepath.Join(tmpDir, "logical")
		physicalDir := filepath.Join(tmpDir, "physical")
		if err := os.MkdirAll(logicalDir, 0o755); err != nil {
			t.Fatalf("mkdir logical: %v", err)
		}
		if err := os.MkdirAll(physicalDir, 0o755); err != nil {
			t.Fatalf("mkdir physical: %v", err)
		}
		// Physical backing directory holds the real file; logical directory
		// holds an unrelated colliding host symlink at the alias path so raw
		// os.Lstat(logicalAlias) would return a mismatched host symlink.
		if err := os.WriteFile(filepath.Join(physicalDir, nfdFileName), []byte("export const physical = 1;\n"), 0o600); err != nil {
			t.Fatalf("write physical nfd: %v", err)
		}
		hostOther := filepath.Join(tmpDir, "unrelated.js")
		if err := os.WriteFile(hostOther, []byte("export const unrelated = 9;\n"), 0o600); err != nil {
			t.Fatalf("write unrelated: %v", err)
		}
		if err := os.Symlink(hostOther, filepath.Join(logicalDir, nfcFileName)); err != nil {
			t.Fatalf("symlink colliding host path: %v", err)
		}

		normLogical := tspath.NormalizePath(logicalDir)
		normPhysical := tspath.NormalizePath(physicalDir)
		remappedFS := &remappedOSAliasFS{
			FS:           bundled.WrapFS(osvfs.FS()),
			logicalRoot:  normLogical,
			physicalRoot: normPhysical,
			aliases: map[string]string{
				tspath.ResolvePath(normLogical, nfcFileName): tspath.ResolvePath(normLogical, nfdFileName),
			},
		}

		logicalNFD := tspath.ResolvePath(normLogical, nfdFileName)
		logicalNFC := tspath.ResolvePath(normLogical, nfcFileName)
		universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
			RootFileNames:    []string{logicalNFD},
			Host:             hostfs.CreateCompilerHost(normLogical, remappedFS),
			CurrentDirectory: normLogical,
			CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
			SingleThreaded:   true,
		})
		if err != nil {
			t.Fatalf("NewRootUniverse: %v", err)
		}
		batch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:  []string{logicalNFD},
			Universe:       universe,
			SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}

		// Edit physical file mid-run and confirm logical NFC alias still
		// resolves cleanly to the frozen physical root without using the
		// unrelated host symlink at logicalNFC.
		if err := os.WriteFile(filepath.Join(physicalDir, nfdFileName), []byte("export const mutated = 2;\n"), 0o600); err != nil {
			t.Fatalf("edit physical nfd: %v", err)
		}
		snapFS := batch.FS()
		if !snapFS.FileExists(tspath.RootedFilePathFromAbsolute(logicalNFC)) {
			t.Fatalf("FileExists(%q) = false on remapped VFS, want true", logicalNFC)
		}
		if got, ok := snapFS.ReadFile(tspath.RootedFilePathFromAbsolute(logicalNFC)); !ok || got != "export const physical = 1;\n" {
			t.Fatalf("ReadFile(%q) = (%q, %v), want frozen physical content", logicalNFC, got, ok)
		}
	})
}

type remappedOSAliasFS struct {
	vfs.FS
	logicalRoot  string
	physicalRoot string
	aliases      map[string]string
}

func (f *remappedOSAliasFS) CaseSensitivity() tspath.CaseSensitivity {
	return tspath.CaseSensitive
}

func (f *remappedOSAliasFS) toPhysical(raw string) string {
	norm := tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(raw))
	if target, ok := f.aliases[norm]; ok {
		norm = target
	}
	if norm == f.logicalRoot {
		return f.physicalRoot
	}
	if strings.HasPrefix(norm, f.logicalRoot+"/") {
		return f.physicalRoot + norm[len(f.logicalRoot):]
	}
	return norm
}

func (f *remappedOSAliasFS) FileExists(path tspath.RootedFilePath) bool {
	return f.FS.FileExists(tspath.RootedFilePathFromNormalized(f.toPhysical(path.AsString())))
}

func (f *remappedOSAliasFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	return f.FS.ReadFile(tspath.RootedFilePathFromNormalized(f.toPhysical(path.AsString())))
}

func (f *remappedOSAliasFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	return f.FS.DirectoryExists(tspath.RootedDirectoryPathFromNormalized(f.toPhysical(path.AsString())))
}

func (f *remappedOSAliasFS) Stat(path tspath.RootedPath) vfs.FileInfo {
	return f.FS.Stat(tspath.RootedPathFromNormalized(f.toPhysical(path.AsString())))
}

func (f *remappedOSAliasFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	return f.FS.GetAccessibleEntries(tspath.RootedDirectoryPathFromNormalized(f.toPhysical(path.AsString())))
}

func (f *remappedOSAliasFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	return path
}

func TestRootUniverseSnapshotFSFoldCandidatesBuildOnceConcurrently(t *testing.T) {
	t.Parallel()

	const (
		nfdFileSuffix = "-cafe\u0301.js"
		nfcFileSuffix = "-caf\u00e9.js"
		nfdDirSuffix  = "-cafe\u0301"
		nfcDirSuffix  = "-caf\u00e9"
		workers       = 64
	)

	t.Run("synthetic VFS", func(t *testing.T) {
		t.Parallel()

		const (
			rootDir   = "/concurrent-alias-proj"
			fileCount = 512
			dirCount  = 128
		)
		baseFS := newSyntheticAliasFS()
		roots := make([]string, 0, fileCount+dirCount)
		nfcFiles := make([]tspath.RootedFilePath, fileCount)
		nfcDirs := make([]tspath.RootedDirectoryPath, dirCount)
		for i := range fileCount {
			nfdPath := fmt.Sprintf("%s/f%04d%s", rootDir, i, nfdFileSuffix)
			nfcPath := fmt.Sprintf("%s/f%04d%s", rootDir, i, nfcFileSuffix)
			baseFS.setFile(nfdPath, "export const v = 1;\n", false)
			baseFS.addAlias(nfcPath, nfdPath)
			roots = append(roots, nfdPath)
			nfcFiles[i] = tspath.RootedFilePathFromAbsolute(nfcPath)
		}
		for i := range dirCount {
			nfdDir := fmt.Sprintf("%s/d%04d%s", rootDir, i, nfdDirSuffix)
			nfcDir := fmt.Sprintf("%s/d%04d%s", rootDir, i, nfcDirSuffix)
			nfdNested := nfdDir + "/index.js"
			baseFS.setFile(nfdNested, "export const d = 1;\n", false)
			baseFS.addAlias(nfcDir, nfdDir)
			roots = append(roots, nfdNested)
			nfcDirs[i] = tspath.RootedDirectoryPathFromAbsolute(nfcDir)
		}

		universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
			RootFileNames:    roots,
			Host:             hostfs.CreateCompilerHost(rootDir, baseFS),
			CurrentDirectory: rootDir,
			CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
			SingleThreaded:   true,
		})
		if err != nil {
			t.Fatalf("NewRootUniverse: %v", err)
		}
		batch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:  roots[:1],
			Universe:       universe,
			SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}
		snapFS := batch.FS()

		start := make(chan struct{})
		var failures atomic.Int32
		var wg sync.WaitGroup
		for w := range workers {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				<-start
				for i := worker; i < len(nfcFiles); i += workers {
					if !snapFS.FileExists(nfcFiles[i]) {
						failures.Add(1)
					}
				}
				for i := worker; i < len(nfcDirs); i += workers {
					if !snapFS.DirectoryExists(nfcDirs[i]) {
						failures.Add(1)
					}
				}
			}(w)
		}
		close(start)
		wg.Wait()

		if n := failures.Load(); n != 0 {
			t.Fatalf("%d concurrent alias lookups failed", n)
		}
		stats, ok := lintprogram.LookupSnapshotDirStatsForTest(snapFS, rootDir)
		if !ok {
			t.Fatalf("missing snapshot dir stats for %s", rootDir)
		}
		if stats.FileCandidatesBuilds != 1 {
			t.Fatalf("FileCandidatesBuilds = %d, want 1", stats.FileCandidatesBuilds)
		}
		if stats.DirCandidatesBuilds != 1 {
			t.Fatalf("DirCandidatesBuilds = %d, want 1", stats.DirCandidatesBuilds)
		}
	})

	t.Run("real disk", func(t *testing.T) {
		t.Parallel()

		probeDir := t.TempDir()
		probeNFD := filepath.Join(probeDir, "probe"+nfdFileSuffix)
		probeNFC := filepath.Join(probeDir, "probe"+nfcFileSuffix)
		if err := os.WriteFile(probeNFD, []byte("probe"), 0o600); err != nil {
			t.Fatalf("write probe: %v", err)
		}
		nfdInfo, err1 := os.Stat(probeNFD)
		nfcInfo, err2 := os.Stat(probeNFC)
		if err1 != nil || err2 != nil || !os.SameFile(nfdInfo, nfcInfo) {
			t.Skip("host filesystem treats Unicode NFC and NFD filenames as distinct")
		}

		const (
			fileCount = 1024
			dirCount  = 64
		)
		workDir := t.TempDir()
		normDir := tspath.NormalizePath(workDir)
		roots := make([]string, 0, fileCount+dirCount)
		nfcFiles := make([]tspath.RootedFilePath, fileCount)
		nfcDirs := make([]tspath.RootedDirectoryPath, dirCount)
		for i := range fileCount {
			nfdName := fmt.Sprintf("f%04d%s", i, nfdFileSuffix)
			nfcName := fmt.Sprintf("f%04d%s", i, nfcFileSuffix)
			if err := os.WriteFile(filepath.Join(workDir, nfdName), []byte("export const v = 1;\n"), 0o600); err != nil {
				t.Fatalf("write %s: %v", nfdName, err)
			}
			roots = append(roots, tspath.ResolvePath(normDir, nfdName))
			nfcFiles[i] = tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(normDir, nfcName))
		}
		for i := range dirCount {
			nfdDirName := fmt.Sprintf("d%04d%s", i, nfdDirSuffix)
			nfcDirName := fmt.Sprintf("d%04d%s", i, nfcDirSuffix)
			if err := os.MkdirAll(filepath.Join(workDir, nfdDirName), 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", nfdDirName, err)
			}
			if err := os.WriteFile(filepath.Join(workDir, nfdDirName, "index.js"), []byte("export const d = 1;\n"), 0o600); err != nil {
				t.Fatalf("write %s/index.js: %v", nfdDirName, err)
			}
			roots = append(roots, tspath.ResolvePath(normDir, nfdDirName+"/index.js"))
			nfcDirs[i] = tspath.RootedDirectoryPathFromAbsolute(tspath.ResolvePath(normDir, nfcDirName))
		}

		universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
			RootFileNames:    roots,
			Host:             hostfs.CreateCompilerHost(normDir, projectfs.NewCachedDiskFS()),
			CurrentDirectory: normDir,
			CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
		})
		if err != nil {
			t.Fatalf("NewRootUniverse: %v", err)
		}
		batch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames: roots[:1],
			Universe:      universe,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}
		snapFS := batch.FS()

		start := make(chan struct{})
		var failures atomic.Int32
		var wg sync.WaitGroup
		for w := range workers {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				<-start
				for i := worker; i < len(nfcFiles); i += workers {
					if !snapFS.FileExists(nfcFiles[i]) {
						failures.Add(1)
					}
				}
				for i := worker; i < len(nfcDirs); i += workers {
					if !snapFS.DirectoryExists(nfcDirs[i]) {
						failures.Add(1)
					}
				}
			}(w)
		}
		close(start)
		wg.Wait()

		if n := failures.Load(); n != 0 {
			t.Fatalf("%d concurrent real-disk alias lookups failed", n)
		}
		stats, ok := lintprogram.LookupSnapshotDirStatsForTest(snapFS, normDir)
		if !ok {
			t.Fatalf("missing snapshot dir stats for %s", normDir)
		}
		if stats.FileCandidatesBuilds != 1 {
			t.Fatalf("FileCandidatesBuilds = %d, want 1", stats.FileCandidatesBuilds)
		}
		if stats.DirCandidatesBuilds != 1 {
			t.Fatalf("DirCandidatesBuilds = %d, want 1", stats.DirCandidatesBuilds)
		}
		if stats.LiveDirReads != 0 {
			t.Fatalf("LiveDirReads = %d, want 0 for single-link files", stats.LiveDirReads)
		}
	})
}

func TestRootUniverseSnapshotFSUnicodeAliasesScaleLinearly(t *testing.T) {
	// Not t.Parallel(): measures MemStats.TotalAlloc cleanly without sibling noise.
	const (
		nfdSuffix = "-cafe\u0301.js"
		nfcSuffix = "-caf\u00e9.js"
	)

	probeDir := t.TempDir()
	probeNFD := filepath.Join(probeDir, "probe"+nfdSuffix)
	probeNFC := filepath.Join(probeDir, "probe"+nfcSuffix)
	if err := os.WriteFile(probeNFD, []byte("probe"), 0o600); err != nil {
		t.Fatalf("write probe: %v", err)
	}
	nfdInfo, err1 := os.Stat(probeNFD)
	nfcInfo, err2 := os.Stat(probeNFC)
	if err1 != nil || err2 != nil || !os.SameFile(nfdInfo, nfcInfo) {
		t.Skip("host filesystem treats Unicode NFC and NFD filenames as distinct")
	}

	for _, tc := range []struct {
		name             string
		fileCount        int
		importerCount    int
		twoLinks         bool
		singleThreaded   bool
		maxAllocBytes    uint64
		wantLiveDirReads int32
	}{
		{
			name:             "512_files_1link_single",
			fileCount:        512,
			importerCount:    1,
			twoLinks:         false,
			singleThreaded:   true,
			maxAllocBytes:    12 << 20,
			wantLiveDirReads: 0,
		},
		{
			name:             "1024_files_1link_single",
			fileCount:        1024,
			importerCount:    1,
			twoLinks:         false,
			singleThreaded:   true,
			maxAllocBytes:    24 << 20,
			wantLiveDirReads: 0,
		},
		{
			name:             "512_files_2link_single",
			fileCount:        512,
			importerCount:    1,
			twoLinks:         true,
			singleThreaded:   true,
			maxAllocBytes:    15 << 20,
			wantLiveDirReads: 1,
		},
		{
			name:             "1024_files_2link_single",
			fileCount:        1024,
			importerCount:    1,
			twoLinks:         true,
			singleThreaded:   true,
			maxAllocBytes:    25 << 20,
			wantLiveDirReads: 1,
		},
		{
			name:             "1024_files_2link_parallel_192_importers",
			fileCount:        1024,
			importerCount:    192,
			twoLinks:         true,
			singleThreaded:   false,
			maxAllocBytes:    40 << 20,
			wantLiveDirReads: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workDir := t.TempDir()
			var externalLinkDir string
			if tc.twoLinks {
				externalLinkDir = t.TempDir()
			}
			normDir := tspath.NormalizePath(workDir)
			roots := make([]string, 0, tc.fileCount+tc.importerCount)
			importerSpecs := make([]strings.Builder, tc.importerCount)
			for i := range tc.fileCount {
				nfdName := fmt.Sprintf("f%04d%s", i, nfdSuffix)
				nfcName := fmt.Sprintf("f%04d%s", i, nfcSuffix)
				hostFile := filepath.Join(workDir, nfdName)
				if err := os.WriteFile(hostFile, []byte("export const v = 1;\n"), 0o600); err != nil {
					t.Fatalf("write %s: %v", nfdName, err)
				}
				if tc.twoLinks {
					if err := os.Link(hostFile, filepath.Join(externalLinkDir, nfdName)); err != nil {
						t.Fatalf("external hard link %s: %v", nfdName, err)
					}
				}
				roots = append(roots, tspath.ResolvePath(normDir, nfdName))
				fmt.Fprintf(&importerSpecs[i%tc.importerCount], "import './%s';\n", nfcName)
			}
			batchRoots := make([]string, tc.importerCount)
			for i := range tc.importerCount {
				name := fmt.Sprintf("entry_%03d.js", i)
				if err := os.WriteFile(filepath.Join(workDir, name), []byte(importerSpecs[i].String()), 0o600); err != nil {
					t.Fatalf("write %s: %v", name, err)
				}
				entryPath := tspath.ResolvePath(normDir, name)
				roots = append(roots, entryPath)
				batchRoots[i] = entryPath
			}

			diskFS := projectfs.NewCachedDiskFS()
			universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
				RootFileNames:    roots,
				Host:             hostfs.CreateCompilerHost(normDir, diskFS),
				CurrentDirectory: normDir,
				CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
				SingleThreaded:   tc.singleThreaded,
			})
			if err != nil {
				t.Fatalf("NewRootUniverse: %v", err)
			}

			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)

			batch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
				RootFileNames:        batchRoots,
				Universe:             universe,
				SingleThreaded:       tc.singleThreaded,
				LazyModuleResolution: true,
			})
			if err != nil {
				t.Fatalf("NewFromRoots: %v", err)
			}

			// NewFromRoots must not eagerly trigger import resolution probes.
			statsBefore, ok := lintprogram.LookupSnapshotDirStatsForTest(batch.FS(), normDir)
			if !ok {
				t.Fatalf("missing snapshot dir stats for %s", normDir)
			}
			if statsBefore.FileCandidatesBuilds != 0 || statsBefore.LiveDirReads != 0 {
				t.Fatalf("NewFromRoots eagerly triggered alias resolution: FileCandidatesBuilds=%d, LiveDirReads=%d",
					statsBefore.FileCandidatesBuilds, statsBefore.LiveDirReads)
			}

			resolveEntry := func(entryPath string) error {
				entrySF := batch.GetSourceFile(entryPath)
				if entrySF == nil {
					return fmt.Errorf("missing %s source file", entryPath)
				}
				for i, imp := range entrySF.Imports() {
					spec := imp.Text()
					mode := batch.GetModeForUsageLocation(entrySF, imp)
					res := batch.GetResolvedModule(entrySF, spec, mode)
					if res == nil || !res.IsResolved() {
						return fmt.Errorf("%s import %d (%q) failed to resolve", entryPath, i, spec)
					}
				}
				return nil
			}
			if tc.singleThreaded {
				for _, entryPath := range batchRoots {
					if err := resolveEntry(entryPath); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				var wg sync.WaitGroup
				errCh := make(chan error, len(batchRoots))
				for _, entryPath := range batchRoots {
					wg.Add(1)
					go func(path string) {
						defer wg.Done()
						if err := resolveEntry(path); err != nil {
							errCh <- err
						}
					}(entryPath)
				}
				wg.Wait()
				close(errCh)
				for err := range errCh {
					t.Fatal(err)
				}
			}

			runtime.ReadMemStats(&after)
			delta := after.TotalAlloc - before.TotalAlloc
			stats, ok := lintprogram.LookupSnapshotDirStatsForTest(batch.FS(), normDir)
			if !ok {
				t.Fatalf("missing snapshot dir stats for %s", normDir)
			}
			t.Logf("%s: TotalAlloc=%.2f MiB, FileCandidatesBuilds=%d, LiveDirReads=%d",
				tc.name, float64(delta)/(1024*1024), stats.FileCandidatesBuilds, stats.LiveDirReads)

			if stats.FileCandidatesBuilds != 1 {
				t.Fatalf("FileCandidatesBuilds = %d, want 1", stats.FileCandidatesBuilds)
			}
			if stats.LiveDirReads != tc.wantLiveDirReads {
				t.Fatalf("LiveDirReads = %d, want %d", stats.LiveDirReads, tc.wantLiveDirReads)
			}
			if delta > tc.maxAllocBytes {
				t.Fatalf("TotalAlloc for %s = %.2f MiB, exceeds linear budget %.2f MiB",
					tc.name, float64(delta)/(1024*1024), float64(tc.maxAllocBytes)/(1024*1024))
			}
		})
	}

	t.Run("2link_liveDir_invalidation_on_dir_mutation", func(t *testing.T) {
		workDir := t.TempDir()
		externalLinkDir := t.TempDir()
		normDir := tspath.NormalizePath(workDir)

		var roots []string
		nfcPaths := make([]string, 3)
		for i := range 3 {
			nfdName := fmt.Sprintf("f%d%s", i, nfdSuffix)
			nfcName := fmt.Sprintf("f%d%s", i, nfcSuffix)
			nfdHost := filepath.Join(workDir, nfdName)
			if err := os.WriteFile(nfdHost, []byte(fmt.Sprintf("export const f%d = %d;\n", i, i)), 0o600); err != nil {
				t.Fatalf("write %s: %v", nfdName, err)
			}
			if err := os.Link(nfdHost, filepath.Join(externalLinkDir, nfdName)); err != nil {
				t.Fatalf("external link %s: %v", nfdName, err)
			}
			roots = append(roots, tspath.ResolvePath(normDir, nfdName))
			nfcPaths[i] = tspath.ResolvePath(normDir, nfcName)
		}

		universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
			RootFileNames:    roots,
			Host:             hostfs.CreateCompilerHost(normDir, projectfs.NewCachedDiskFS()),
			CurrentDirectory: normDir,
			CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
			SingleThreaded:   true,
		})
		if err != nil {
			t.Fatalf("NewRootUniverse: %v", err)
		}
		batch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:  roots[:1],
			Universe:       universe,
			SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}
		snapFS := batch.FS()

		// First 2-link NFC alias warms liveDir; second hits the cached snapshot.
		if !snapFS.FileExists(tspath.RootedFilePathFromAbsolute(nfcPaths[0])) {
			t.Fatalf("FileExists(%q) = false, want true", nfcPaths[0])
		}
		if !snapFS.FileExists(tspath.RootedFilePathFromAbsolute(nfcPaths[1])) {
			t.Fatalf("FileExists(%q) = false, want true", nfcPaths[1])
		}
		stats, ok := lintprogram.LookupSnapshotDirStatsForTest(snapFS, normDir)
		if !ok || stats.LiveDirReads != 1 {
			t.Fatalf("expected LiveDirReads == 1 across two cached 2-link aliases, got %+v (ok=%v)", stats, ok)
		}

		// Mutate the directory mid-run so its stat metadata changes; the next
		// 2-link alias lookup must refresh liveDir instead of reusing stale entries.
		if err := os.WriteFile(filepath.Join(workDir, "mid.js"), []byte("export const mid = 1;\n"), 0o600); err != nil {
			t.Fatalf("write mid.js: %v", err)
		}
		if !snapFS.FileExists(tspath.RootedFilePathFromAbsolute(nfcPaths[2])) {
			t.Fatalf("FileExists(%q) = false after dir mutation, want true", nfcPaths[2])
		}
		if snapFS.FileExists(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(normDir, "mid.js"))) {
			t.Fatal("FileExists(mid.js) = true after dir mutation, want false")
		}
		stats, ok = lintprogram.LookupSnapshotDirStatsForTest(snapFS, normDir)
		if !ok || stats.LiveDirReads != 2 {
			t.Fatalf("expected LiveDirReads == 2 after directory mutation invalidation, got %+v (ok=%v)", stats, ok)
		}
	})
}

type unreadableDirStubFS struct {
	vfs.FS
	unreadableDir string
	files         map[string]string
}

func (f *unreadableDirStubFS) CaseSensitivity() tspath.CaseSensitivity { return tspath.CaseSensitive }

func (f *unreadableDirStubFS) DirectoryExists(dir tspath.RootedDirectoryPath) bool {
	norm := tspath.NormalizePath(dir.AsString())
	return norm == "/" || norm == tspath.GetDirectoryPath(f.unreadableDir) || norm == f.unreadableDir
}

func (f *unreadableDirStubFS) GetAccessibleEntries(dir tspath.RootedDirectoryPath) vfs.Entries {
	if tspath.NormalizePath(dir.AsString()) == f.unreadableDir {
		// Simulate an execute-only (0111) directory whose ReadDir fails with EACCES.
		return vfs.Entries{}
	}
	return vfs.Entries{}
}

func (f *unreadableDirStubFS) FileExists(path tspath.RootedFilePath) bool {
	_, ok := f.files[tspath.NormalizePath(path.AsString())]
	return ok
}

func (f *unreadableDirStubFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	src, ok := f.files[tspath.NormalizePath(path.AsString())]
	return src, ok
}

func (f *unreadableDirStubFS) Realpath(p tspath.RootedPath) tspath.RootedPath { return p }

func TestRootUniverseSnapshotFSIncompleteOverlayDir(t *testing.T) {
	t.Parallel()

	t.Run("partial overlay listing over unreadable directory stays non-authoritative", func(t *testing.T) {
		t.Parallel()
		const dir = "/repo/restricted"
		rootFile := dir + "/root.ts"
		hiddenFile := dir + "/hidden.ts"

		diskBase := &unreadableDirStubFS{
			FS:            osvfs.FS(),
			unreadableDir: dir,
			files: map[string]string{
				hiddenFile: "export const hidden = 1;\n",
			},
		}
		overlay := hostfs.NewTypedOverlayVFS(diskBase, map[string]string{
			rootFile: "export const root = 1;\n",
		})

		universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
			RootFileNames:    []string{rootFile},
			Host:             hostfs.CreateCompilerHost("/repo", overlay),
			CurrentDirectory: "/repo",
			CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
			SingleThreaded:   true,
			GetAccessibleEntriesWithCompleteness: func(fsys vfs.FS, d tspath.RootedDirectoryPath) (vfs.Entries, bool) {
				res := hostfs.GetAccessibleEntriesWithCompleteness(fsys, d)
				return res.Entries, res.Complete
			},
		})
		if err != nil {
			t.Fatalf("NewRootUniverse: %v", err)
		}
		batch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:  []string{rootFile},
			Universe:       universe,
			SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}
		snapFS := batch.FS()

		// Because overlay's listing over the existing unreadable directory is
		// incomplete, rootUniverseSnapshotFS must NOT treat it as authoritative
		// proof that hidden.ts is absent.
		if !snapFS.FileExists(tspath.RootedFilePathFromAbsolute(hiddenFile)) {
			t.Fatal("FileExists(hidden.ts) = false, want true (incomplete overlay listing must fall back to base)")
		}
		if text, ok := snapFS.ReadFile(tspath.RootedFilePathFromAbsolute(hiddenFile)); !ok || text != "export const hidden = 1;\n" {
			t.Fatalf("ReadFile(hidden.ts) = (%q, %v), want disk content", text, ok)
		}
	})

	t.Run("real 0111 directory with overlay preserves unlisted sibling access", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("chmod 0111 readability check requires non-root Unix")
		}
		rawRoot := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(rawRoot); err == nil {
			rawRoot = resolved
		}
		normRoot := tspath.NormalizePath(rawRoot)
		restrictedDir := filepath.Join(rawRoot, "restricted")
		if err := os.MkdirAll(restrictedDir, 0o755); err != nil {
			t.Fatal(err)
		}
		hiddenHost := filepath.Join(restrictedDir, "hidden.ts")
		if err := os.WriteFile(hiddenHost, []byte("export const hidden = 42;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(restrictedDir, 0o111); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(restrictedDir, 0o755) })

		rootFile := tspath.ResolvePath(normRoot, "restricted/virtual.ts")
		hiddenFile := tspath.ResolvePath(normRoot, "restricted/hidden.ts")
		overlay := hostfs.NewTypedOverlayVFS(osvfs.FS(), map[string]string{
			rootFile: "export const virtual = 1;\n",
		})
		universe, err := lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
			RootFileNames:    []string{rootFile},
			Host:             hostfs.CreateCompilerHost(normRoot, overlay),
			CurrentDirectory: normRoot,
			CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
			SingleThreaded:   true,
			GetAccessibleEntriesWithCompleteness: func(fsys vfs.FS, d tspath.RootedDirectoryPath) (vfs.Entries, bool) {
				res := hostfs.GetAccessibleEntriesWithCompleteness(fsys, d)
				return res.Entries, res.Complete
			},
		})
		if err != nil {
			t.Fatalf("NewRootUniverse: %v", err)
		}
		batch, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			RootFileNames:  []string{rootFile},
			Universe:       universe,
			SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}
		if !batch.FS().FileExists(tspath.RootedFilePathFromAbsolute(hiddenFile)) {
			t.Fatal("FileExists(hidden.ts) in 0111 dir = false, want true")
		}
	})
}
