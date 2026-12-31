package typeservice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/api/encoder"
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func buildTestProgram(t *testing.T, files map[string]string, roots []string) (*program.Program, *compiler.Program, string) {
	t.Helper()
	const root = "/type-service-test"
	overlay := make(map[string]string, len(files))
	for name, content := range files {
		overlay[tspath.ResolvePath(root, name)] = content
	}
	resolvedRoots := make([]string, len(roots))
	for i, name := range roots {
		resolvedRoots[i] = tspath.ResolvePath(root, name)
	}
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
	raw, err := hostfs.CreateProgramFromOptions(
		false,
		&core.CompilerOptions{
			NoLib:   core.TSTrue,
			Strict:  core.TSTrue,
			Module:  core.ModuleKindESNext,
			AllowJs: core.TSTrue,
		},
		resolvedRoots,
		hostfs.CreateCompilerHost(root, fs),
	)
	if err != nil {
		t.Fatal(err)
	}
	return program.NewFromCompiler(raw), raw, root
}

// A native shard must remain available between JS queries. A session that
// retains an exclusive lease would deadlock this independently owned borrower.
func TestSessionReleasesCheckerLeaseAndPreservesEligibility(t *testing.T) {
	p, raw, root := buildTestProgram(t, map[string]string{"input.ts": "export const value = 1;"}, []string{"input.ts"})
	name := tspath.ResolvePath(root, "input.ts")
	file := p.GetSourceFile(name)
	if file == nil {
		t.Fatal("fixture source missing")
	}
	if _, err := New(t.Context(), p, nil); err == nil {
		t.Fatal("checker capability admitted a source without eligibility")
	}
	sourceOnly, err := program.NewFromBoundSources(raw, []*ast.SourceFile{file})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(t.Context(), sourceOnly, []*ast.SourceFile{file}); err == nil {
		t.Fatal("source-only Program admitted typed rules")
	}
	for _, owner := range []*program.Program{p, sourceOnly} {
		syntax, err := NewSyntaxOnly(t.Context(), owner, []*ast.SourceFile{file})
		if err != nil {
			t.Fatal(err)
		}
		binding, err := syntax.BindTarget(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := syntax.Query(t.Context(), Query{Scope: binding.Scope, Request: &NodeRequest{Op: "nodeRecord", Node: NodeRef{File: name, Index: 1}}}); err != nil {
			t.Fatal(err)
		}
		if _, err := syntax.Query(t.Context(), Query{Scope: binding.Scope, Request: &CheckerRequest{Op: "void"}}); err == nil {
			t.Fatal("syntax-only session acquired a checker")
		}
		syntax.Close()
	}
	session, err := New(t.Context(), p, []*ast.SourceFile{file})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	binding, err := session.BindTarget(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Query(t.Context(), Query{Scope: binding.Scope, Request: &CheckerRequest{Op: "void"}}); err != nil {
		t.Fatal(err)
	}
	acquired := make(chan struct{})
	go func() {
		_, release := p.TypeCheckerForFileExclusive(core.WithCheckerLifetime(t.Context(), core.CheckerLifetimeAPI), file)
		release()
		close(acquired)
	}()
	select {
	case <-acquired:
	case <-time.After(5 * time.Second):
		t.Fatal("type service retained the checker after the query")
	}
}

// Verify Session itself synchronizes concurrent QueryBatch, Descriptor, Source,
// and Close calls cleanly under the Go race detector without external locking.
func TestSessionConcurrentQueriesAndClose(t *testing.T) {
	p, _, root := buildTestProgram(t, map[string]string{
		"a.ts": "export const alpha: number = 1; export function add(x: number, y: number) { return x + y; }",
		"b.ts": "import { alpha } from './a'; export const beta = alpha + 2;",
	}, []string{"a.ts", "b.ts"})
	fileA := p.GetSourceFile(tspath.ResolvePath(root, "a.ts"))
	fileB := p.GetSourceFile(tspath.ResolvePath(root, "b.ts"))
	session, err := New(t.Context(), p, []*ast.SourceFile{fileA, fileB})
	if err != nil {
		t.Fatal(err)
	}
	binding, err := session.BindTarget(fileA)
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				_, qErr := session.QueryBatch(t.Context(), []Query{
					{Scope: binding.Scope, Request: &NodeRequest{Op: "nodeRecord", Node: NodeRef{File: binding.SourceFileName, Index: 1}}},
					{Scope: binding.Scope, Request: &CheckerRequest{Op: "stringType"}},
					{Scope: binding.Scope, Request: &ProgramRequest{Op: "rootFileNames"}},
				})
				if qErr != nil && !errors.Is(qErr, ErrClosed) {
					t.Errorf("unexpected query error: %v", qErr)
					return
				}
				_, sErr := session.Source(binding.Generation, binding.SourceFileName)
				if sErr != nil && !errors.Is(sErr, ErrClosed) {
					t.Errorf("unexpected source error: %v", sErr)
					return
				}
			}
		}()
	}

	// Close mid-flight while worker goroutines are querying concurrently.
	time.Sleep(5 * time.Millisecond)
	session.Close()
	wg.Wait()

	if _, err := session.Descriptor(); !errors.Is(err, ErrClosed) {
		t.Fatalf("expected ErrClosed after Close, got %v", err)
	}
	if _, err := session.BindTarget(fileA); !errors.Is(err, ErrClosed) {
		t.Fatalf("expected ErrClosed from BindTarget, got %v", err)
	}
	if _, err := session.Query(t.Context(), Query{Scope: binding.Scope, Request: &CheckerRequest{Op: "void"}}); !errors.Is(err, ErrClosed) {
		t.Fatalf("expected ErrClosed from Query, got %v", err)
	}
}

func TestSessionValidationAndProtocolErrors(t *testing.T) {
	p, _, root := buildTestProgram(t, map[string]string{"input.ts": "export const x = 1;"}, []string{"input.ts"})
	name := tspath.ResolvePath(root, "input.ts")
	file := p.GetSourceFile(name)
	session, err := New(t.Context(), p, []*ast.SourceFile{file})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	binding, err := session.BindTarget(file)
	if err != nil {
		t.Fatal(err)
	}

	// Oversized batch rejection.
	tooMany := make([]Query, 257)
	for i := range tooMany {
		tooMany[i] = Query{Scope: binding.Scope, Request: &CheckerRequest{Op: "void"}}
	}
	if _, err := session.QueryBatch(t.Context(), tooMany); err == nil {
		t.Fatal("expected error for >256 query batch")
	}

	// Foreign generation rejection.
	if _, err := session.Query(t.Context(), Query{Scope: Scope{Generation: binding.Generation + 99}, Request: &CheckerRequest{Op: "void"}}); err == nil {
		t.Fatal("expected error for foreign generation")
	}

	// Cancelled context rejection.
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := session.Query(cancelled, Query{Scope: binding.Scope, Request: &CheckerRequest{Op: "void"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Unknown JSON operation rejection (including removed dead ops like apparentProperties).
	var q Query
	if err := json.Unmarshal([]byte(`{"generation":1,"op":"apparentProperties","args":{"id":1}}`), &q); err == nil {
		t.Fatal("expected unsupported operation error for removed apparentProperties op")
	}
}

func TestSanitizeTruncatedUTF8(t *testing.T) {
	// Valid strings pass through unchanged.
	if got := sanitizeTruncatedUTF8("例例..."); got != "例例..." {
		t.Fatalf("unexpected change to valid string: %q", got)
	}
	// Truncation mid-rune trims incomplete trailing UTF-8 bytes before "...".
	broken := "例例"[:5] + "..."
	if utf8.ValidString(broken) {
		t.Fatal("test setup expected invalid UTF-8")
	}
	if got := sanitizeTruncatedUTF8(broken); got != "例..." || !utf8.ValidString(got) {
		t.Fatalf("expected valid trimmed string %q, got %q", "例...", got)
	}
}

func TestSyntaxOnlyDescriptorPreservesCompilerOptions(t *testing.T) {
	const root = "/type-service-test"
	fileName := tspath.ResolvePath(root, "input.ts")
	configName := tspath.ResolvePath(root, "tsconfig.json")
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		configName: `{"compilerOptions":{"noLib":true,"experimentalDecorators":true,"emitDecoratorMetadata":true,"isolatedDeclarations":true}}`,
		fileName:   "export class A {}",
	})
	raw, err := hostfs.CreateProgram(false, fs, root, configName, hostfs.CreateCompilerHost(root, fs))
	if err != nil {
		t.Fatal(err)
	}
	p := program.NewFromCompiler(raw)
	file := p.GetSourceFile(fileName)
	session, err := NewSyntaxOnly(t.Context(), p, []*ast.SourceFile{file})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	for _, desc := range []struct {
		name string
		get  func() (Descriptor, error)
	}{
		{"Descriptor", session.Descriptor},
		{"SyntaxDescriptor", func() (Descriptor, error) { return session.SyntaxDescriptor(file) }},
	} {
		d, err := desc.get()
		if err != nil {
			t.Fatalf("%s: %v", desc.name, err)
		}
		if !d.SyntaxOnly {
			t.Fatalf("%s: expected SyntaxOnly=true", desc.name)
		}
		var opts map[string]any
		if err := json.Unmarshal(d.CompilerOptions, &opts); err != nil {
			t.Fatalf("%s: invalid CompilerOptions JSON: %v", desc.name, err)
		}
		for _, key := range []string{"experimentalDecorators", "emitDecoratorMetadata", "isolatedDeclarations"} {
			if opts[key] != true {
				t.Fatalf("%s: expected %s=true in syntax-only descriptor, got %v", desc.name, key, opts[key])
			}
		}
	}
}

func TestConfigDiagnosticSourceAvailableWithoutLeakingIntoProgramSources(t *testing.T) {
	const root = "/type-service-config-diag"
	fileName := tspath.ResolvePath(root, "input.ts")
	configName := tspath.ResolvePath(root, "tsconfig.json")
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		configName: "{\n  \"compilerOptions\": {\n    \"noLib\": true,\n    \"inlineSources\": true\n  },\n  \"include\": [\"input.ts\"]\n}\n",
		fileName:   "export const x = 1;\n",
	})
	raw, err := hostfs.CreateProgram(false, fs, root, configName, hostfs.CreateCompilerHost(root, fs))
	if err != nil {
		t.Fatal(err)
	}
	p := program.NewFromCompiler(raw)
	file := p.GetSourceFile(fileName)
	session, err := New(t.Context(), p, []*ast.SourceFile{file})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	desc, err := session.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range desc.Sources {
		if src.FileName == configName {
			t.Fatalf("tsconfig %q should not be listed in Program Descriptor.Sources", configName)
		}
	}

	cfgSrc, err := session.Source(desc.Generation, configName)
	if err != nil {
		t.Fatalf("Source(tsconfig): %v", err)
	}
	if cfgSrc == nil || cfgSrc.FileName().AsString() != configName {
		t.Fatalf("expected tsconfig SourceFile %q, got %v", configName, cfgSrc)
	}
	if len(desc.DiagnosticSources) != 1 || desc.DiagnosticSources[0].FileName != configName || desc.DiagnosticSources[0].Path != string(cfgSrc.PathKey()) {
		t.Fatalf("expected DiagnosticSources to contain tsconfig with compiler path %q, got %+v", cfgSrc.PathKey(), desc.DiagnosticSources)
	}

	// Cold nodeRecord queries against a config diagnostic source must succeed.
	packet, err := session.Query(t.Context(), Query{
		Scope:   Scope{Generation: desc.Generation},
		Request: &NodeRequest{Op: "nodeRecord", Node: NodeRef{File: configName, Index: 1}},
	})
	if err != nil || len(packet) == 0 {
		t.Fatalf("cold nodeRecord query on tsconfig failed: len=%d err=%v", len(packet), err)
	}
}

type caseSensitiveFS struct {
	vfs.FS
}

func (caseSensitiveFS) CaseSensitivity() tspath.CaseSensitivity { return tspath.CaseSensitive }

func TestConfigDiagnosticSourcePreservesCaseSensitivePath(t *testing.T) {
	const root = "/type-service-case-sensitive"
	upperCfg := tspath.ResolvePath(root, "PKG/tsconfig.json")
	upperFile := tspath.ResolvePath(root, "PKG/input.ts")
	lowerCfg := tspath.ResolvePath(root, "pkg/tsconfig.json")
	lowerFile := tspath.ResolvePath(root, "pkg/input.ts")
	cfgBody := "{\n  \"compilerOptions\": {\n    \"noLib\": true,\n    \"inlineSources\": true\n  },\n  \"include\": [\"input.ts\"]\n}\n"
	fs := caseSensitiveFS{hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		upperCfg:  cfgBody,
		upperFile: "export const upper = 1;\n",
		lowerCfg:  cfgBody,
		lowerFile: "export const lower = 2;\n",
	})}

	openDiagPath := func(cfg, file string) string {
		raw, err := hostfs.CreateProgram(false, fs, root, cfg, hostfs.CreateCompilerHost(root, fs))
		if err != nil {
			t.Fatal(err)
		}
		p := program.NewFromCompiler(raw)
		session, err := New(t.Context(), p, []*ast.SourceFile{p.GetSourceFile(file)})
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		desc, err := session.Descriptor()
		if err != nil {
			t.Fatal(err)
		}
		if len(desc.DiagnosticSources) != 1 {
			t.Fatalf("expected 1 diagnostic source for %q, got %+v", cfg, desc.DiagnosticSources)
		}
		return desc.DiagnosticSources[0].Path
	}

	upperPath := openDiagPath(upperCfg, upperFile)
	lowerPath := openDiagPath(lowerCfg, lowerFile)
	if upperPath != upperCfg || lowerPath != lowerCfg || upperPath == lowerPath {
		t.Fatalf("expected distinct case-sensitive config paths %q and %q, got %q and %q", upperCfg, lowerCfg, upperPath, lowerPath)
	}
}

func TestResolveNodeTokenValidationDoesNotPolluteSourceFileCache(t *testing.T) {
	p, _, root := buildTestProgram(t, map[string]string{
		"input.ts": "export type Nested = Array<Array<number>>;\n",
	}, []string{"input.ts"})
	fileName := tspath.ResolvePath(root, "input.ts")
	f := p.GetSourceFile(fileName)
	table := encoder.GetNodeIndexTable(f)
	if len(table.Nodes) < 2 {
		t.Fatal("expected populated node index table")
	}

	// Find the outer TypeReference node (`Array<Array<number>>`) and its two `>` tokens.
	var outerTypeRef uint32
	for idx, n := range table.Nodes {
		if n != nil && n.Kind == ast.KindTypeReference && strings.Contains(f.Text()[n.Pos():n.End()], "Array<Array<number>>") {
			outerTypeRef = uint32(idx)
			break
		}
	}
	if outerTypeRef == 0 {
		t.Fatal("failed to locate outer TypeReference")
	}

	// Mismatched client-supplied token kind MUST be rejected and MUST NOT
	// write into SourceFile.tokenCache.
	if _, err := resolveNode(f, NodeRef{
		File:  fileName,
		Index: 1,
		Token: &SyntaxToken{Kind: ast.KindPlusToken, Pos: 0, End: 6},
	}); err == nil {
		t.Fatal("expected mismatched token kind to be rejected")
	}
	// Calling SourceFile.GetOrCreateToken with the real kind afterwards must not panic.
	if tok := f.GetOrCreateToken(ast.KindExportKeyword, 0, 6, table.Nodes[1], ast.TokenFlagsNone); tok == nil || tok.Kind != ast.KindExportKeyword {
		t.Fatalf("expected clean SourceFile token cache after rejected token, got %v", tok)
	}

	// Valid re-scanned token (`>` inside `>>`) must succeed as an ephemeral token.
	gtPos := strings.Index(f.Text(), ">>")
	if gtPos < 0 {
		t.Fatal("expected >> in fixture")
	}
	resolved, err := resolveNode(f, NodeRef{
		File:  fileName,
		Index: outerTypeRef,
		Token: &SyntaxToken{Kind: ast.KindGreaterThanToken, Pos: gtPos, End: gtPos + 1},
	})
	if err != nil || resolved.Kind != ast.KindGreaterThanToken {
		t.Fatalf("expected re-scanned > token, got %v err=%v", resolved, err)
	}
}

func TestInvalidHandlesAndNodeKindsReturnErrorsWithoutPoisoningSession(t *testing.T) {
	p, _, root := buildTestProgram(t, map[string]string{
		"input.ts": "export const value = 1;\n",
	}, []string{"input.ts"})
	fileName := tspath.ResolvePath(root, "input.ts")
	f := p.GetSourceFile(fileName)
	session, err := New(t.Context(), p, []*ast.SourceFile{f})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	desc, err := session.Descriptor()
	if err != nil {
		t.Fatal(err)
	}

	// Invalid handles must return regular errors without poisoning the session.
	for _, req := range []Request{
		&TypeRequest{Op: "typeRecord", ID: 999999},
		&SymbolRequest{Op: "symbolRecord", ID: 999999},
		&SignatureRequest{Op: "signatureRecord", ID: 999999},
	} {
		if _, err := session.Query(t.Context(), Query{
			Scope:   Scope{Generation: desc.Generation},
			Request: req,
		}); err == nil || errors.Is(err, ErrPoisoned) {
			t.Fatalf("expected non-poisoning handle error for %q, got %v", req.operation(), err)
		}
	}

	// Wrong node kinds for checker ops that otherwise panic must be handled safely.
	srcRef := NodeRef{File: fileName, Index: 1}
	for _, req := range []Request{
		&NodeRequest{Op: "signature", Node: srcRef},
		&NodeRequest{Op: "propertySymbolOfDestructuringAssignment", Node: srcRef},
	} {
		if _, err := session.Query(t.Context(), Query{
			Scope:   Scope{Generation: desc.Generation},
			Request: req,
		}); err != nil {
			t.Fatalf("expected nil-handle response for %q on SourceFile, got err=%v", req.operation(), err)
		}
	}
	for _, req := range []Request{
		&NodeRequest{Op: "exportSpecifierLocalTargetSymbol", Node: srcRef},
		&NamedNodeRequest{Op: "validPropertyAccess", Node: srcRef, Name: "x"},
	} {
		if _, err := session.Query(t.Context(), Query{
			Scope:   Scope{Generation: desc.Generation},
			Request: req,
		}); err == nil || errors.Is(err, ErrPoisoned) {
			t.Fatalf("expected non-poisoning validation error for %q on SourceFile, got %v", req.operation(), err)
		}
	}

	// Session must still serve valid queries after all rejected inputs.
	if _, err := session.Query(t.Context(), Query{
		Scope:   Scope{Generation: desc.Generation},
		Request: &CheckerRequest{Op: "stringType"},
	}); err != nil {
		t.Fatalf("session unexpectedly unusable after validation errors: %v", err)
	}

	// A recovered internal panic must poison the session against further use.
	session.poisoned.Store(true)
	if _, err := session.Query(t.Context(), Query{
		Scope:   Scope{Generation: desc.Generation},
		Request: &CheckerRequest{Op: "stringType"},
	}); !errors.Is(err, ErrPoisoned) {
		t.Fatalf("expected ErrPoisoned after panic, got %v", err)
	}
}

type hookContext struct {
	context.Context
	calls atomic.Int32
	onErr func(call int32) error
}

func (c *hookContext) Err() error {
	call := c.calls.Add(1)
	if c.onErr != nil {
		if err := c.onErr(call); err != nil {
			return err
		}
	}
	return c.Context.Err()
}

type gateRequest struct {
	op   Operation
	onOp func()
}

func (r *gateRequest) operation() Operation {
	if r.onOp != nil {
		r.onOp()
	}
	return r.op
}

func TestSessionConcurrentBatchRejectedAfterPoison(t *testing.T) {
	t.Run("paused mixed batch", func(t *testing.T) {
		p, _, _ := buildTestProgram(t, map[string]string{
			"input.ts": "export const value = 1;",
		}, []string{"input.ts"})
		session, err := New(t.Context(), p, p.SourceFiles())
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		desc, err := session.Descriptor()
		if err != nil {
			t.Fatal(err)
		}

		paused := make(chan struct{})
		resume := make(chan struct{})
		var gateOnce sync.Once
		batchDone := make(chan error, 1)
		go func() {
			_, err := session.QueryBatch(t.Context(), []Query{
				{Scope: Scope{Generation: desc.Generation}, Request: &ProgramRequest{Op: "rootFileNames"}},
				{Scope: Scope{Generation: desc.Generation}, Request: &CheckerRequest{Op: "stringType"}},
				{Scope: Scope{Generation: desc.Generation}, Request: &gateRequest{
					op: "nodeRecord",
					onOp: func() {
						gateOnce.Do(func() {
							close(paused)
							<-resume
						})
					},
				}},
			})
			batchDone <- err
		}()

		<-paused

		// Trigger a controlled panic inside checkBatch while the mixed batch is
		// already past QueryBatch's initial poison check.
		panicCtx := &hookContext{
			Context: t.Context(),
			onErr: func(call int32) error {
				if call == 2 {
					panic("controlled internal failure")
				}
				return nil
			},
		}
		if _, err := session.Query(panicCtx, Query{
			Scope:   Scope{Generation: desc.Generation},
			Request: &CheckerRequest{Op: "stringType"},
		}); err == nil || !strings.Contains(err.Error(), "controlled internal failure") {
			t.Fatalf("expected recovered internal failure, got %v", err)
		}
		if _, err := session.Query(t.Context(), Query{
			Scope:   Scope{Generation: desc.Generation},
			Request: &CheckerRequest{Op: "stringType"},
		}); !errors.Is(err, ErrPoisoned) {
			t.Fatalf("expected ErrPoisoned on fresh query, got %v", err)
		}

		close(resume)
		if err := <-batchDone; !errors.Is(err, ErrPoisoned) {
			t.Fatalf("expected paused mixed batch to return ErrPoisoned, got %v", err)
		}
		if session.checker != nil {
			t.Fatal("resumed mixed batch unexpectedly acquired the semantic checker after poison")
		}
		if len(session.types) != 0 {
			t.Fatalf("resumed mixed batch created %d type handles after poison", len(session.types))
		}
	})

	t.Run("waiter queued on checkMu", func(t *testing.T) {
		p, _, _ := buildTestProgram(t, map[string]string{
			"input.ts": "export const value = 1;",
		}, []string{"input.ts"})
		session, err := New(t.Context(), p, p.SourceFiles())
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		desc, err := session.Descriptor()
		if err != nil {
			t.Fatal(err)
		}

		holdingCheckMu := make(chan struct{})
		triggerPanic := make(chan struct{})
		panicDone := make(chan error, 1)
		panicCtx := &hookContext{
			Context: t.Context(),
			onErr: func(call int32) error {
				// Call 4 is inside checkBatch's query loop right after the
				// checker lease is acquired and before execute() runs.
				if call == 4 {
					close(holdingCheckMu)
					<-triggerPanic
					panic("controlled checkMu panic")
				}
				return nil
			},
		}
		go func() {
			_, err := session.Query(panicCtx, Query{
				Scope:   Scope{Generation: desc.Generation},
				Request: &CheckerRequest{Op: "stringType"},
			})
			panicDone <- err
		}()

		<-holdingCheckMu

		waiterEntered := make(chan struct{})
		waiterDone := make(chan error, 1)
		waiterCtx := &hookContext{
			Context: t.Context(),
			onErr: func(call int32) error {
				if call == 1 {
					close(waiterEntered)
				}
				return nil
			},
		}
		go func() {
			_, err := session.Query(waiterCtx, Query{
				Scope:   Scope{Generation: desc.Generation},
				Request: &CheckerRequest{Op: "stringType"},
			})
			waiterDone <- err
		}()

		<-waiterEntered
		time.Sleep(10 * time.Millisecond)
		close(triggerPanic)

		if err := <-panicDone; err == nil || !strings.Contains(err.Error(), "controlled checkMu panic") {
			t.Fatalf("expected recovered checkMu panic, got %v", err)
		}
		if err := <-waiterDone; !errors.Is(err, ErrPoisoned) {
			t.Fatalf("expected waiter on checkMu to observe ErrPoisoned, got %v", err)
		}
		if len(session.types) != 0 {
			t.Fatalf("waiter on checkMu executed semantic query and created %d type handles after poison", len(session.types))
		}
	})
}

func TestProtocolOperationsMatchTypeScriptTables(t *testing.T) {
	protocolPath := filepath.Join("..", "..", "packages", "rslint", "src", "languages", "js", "type-service-protocol.ts")
	raw, err := os.ReadFile(protocolPath)
	if err != nil {
		t.Fatalf("read TS protocol file: %v", err)
	}
	const virtualPath = "/type-service-protocol.ts"
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: tspath.RootedFilePath(virtualPath),
		PathKey:  tspath.PathKey(virtualPath),
	}, string(raw), core.ScriptKindTS)

	var scalarInit, directInit *ast.Node
	var findDecls ast.Visitor
	findDecls = func(node *ast.Node) bool {
		if node.Kind == ast.KindVariableDeclaration {
			vd := node.AsVariableDeclaration()
			if vd.Name() != nil && vd.Name().Kind == ast.KindIdentifier && vd.Initializer != nil {
				switch vd.Name().Text() {
				case "SCALAR_KINDS":
					scalarInit = ast.SkipOuterExpressions(vd.Initializer, ast.OEKAll)
				case "DIRECT_RECORD_OPS":
					directInit = ast.SkipOuterExpressions(vd.Initializer, ast.OEKAll)
				}
			}
		}
		node.ForEachChild(findDecls)
		return false
	}
	sf.ForEachChild(findDecls)

	if scalarInit == nil || scalarInit.Kind != ast.KindObjectLiteralExpression {
		t.Fatal("SCALAR_KINDS object literal not found in TS AST")
	}
	tsOps := map[Operation]bool{
		"typeRecord":      true,
		"symbolRecord":    true,
		"signatureRecord": true,
		"nodeRecord":      true,
	}
	for _, prop := range scalarInit.AsObjectLiteralExpression().Properties.Nodes {
		if prop.Kind != ast.KindPropertyAssignment {
			continue
		}
		name := prop.AsPropertyAssignment().Name()
		if name == nil {
			continue
		}
		switch name.Kind {
		case ast.KindIdentifier, ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral:
			tsOps[Operation(name.Text())] = true
		}
	}
	if len(tsOps) < 50 {
		t.Fatalf("unexpectedly few TS operations parsed: %d", len(tsOps))
	}
	for op := range tsOps {
		var q Query
		payload, err := json.Marshal(struct {
			Generation uint32         `json:"generation"`
			Op         Operation      `json:"op"`
			Args       map[string]int `json:"args"`
		}{Generation: 1, Op: op, Args: map[string]int{}})
		if err != nil {
			t.Fatalf("marshal %q: %v", op, err)
		}
		if err := json.Unmarshal(payload, &q); err != nil {
			t.Errorf("TS operation %q failed to decode in Go Query.UnmarshalJSON: %v", op, err)
		}
	}

	if directInit == nil || directInit.Kind != ast.KindNewExpression {
		t.Fatal("DIRECT_RECORD_OPS new Set(...) expression not found in TS AST")
	}
	directArgs := directInit.AsNewExpression().Arguments
	if directArgs == nil || len(directArgs.Nodes) == 0 {
		t.Fatal("DIRECT_RECORD_OPS Set argument missing")
	}
	directArray := ast.SkipOuterExpressions(directArgs.Nodes[0], ast.OEKAll)
	if directArray == nil || directArray.Kind != ast.KindArrayLiteralExpression {
		t.Fatal("DIRECT_RECORD_OPS array literal argument not found in TS AST")
	}
	tsDirect := make(map[Operation]bool)
	for _, elem := range directArray.AsArrayLiteralExpression().Elements.Nodes {
		if elem.Kind == ast.KindStringLiteral || elem.Kind == ast.KindNoSubstitutionTemplateLiteral {
			tsDirect[Operation(elem.Text())] = true
		}
	}
	for op := range tsOps {
		inGo := directRecordKind(op) != ""
		inTS := tsDirect[op]
		if inGo != inTS {
			t.Errorf("direct-record mismatch for %q: Go=%v TS=%v", op, inGo, inTS)
		}
	}
	for op := range tsDirect {
		if !tsOps[op] {
			t.Errorf("DIRECT_RECORD_OPS contains unknown op %q", op)
		}
	}
}

func TestJSCheckFlagsBitAlignment(t *testing.T) {
	// Locks jsCheckFlags() against future typescript-go CheckFlags bit shifts.
	// Expected bit positions match TypeScript 6.0.3's ts.CheckFlags.
	cases := []struct {
		name string
		goF  ast.CheckFlags
		want uint32
	}{
		{"None", ast.CheckFlagsNone, 0},
		{"Instantiated", ast.CheckFlagsInstantiated, 1 << 0},
		{"SyntheticProperty", ast.CheckFlagsSyntheticProperty, 1 << 1},
		{"SyntheticMethod", ast.CheckFlagsSyntheticMethod, 1 << 2},
		{"Readonly", ast.CheckFlagsReadonly, 1 << 3},
		{"ReadPartial", ast.CheckFlagsReadPartial, 1 << 4},
		{"WritePartial", ast.CheckFlagsWritePartial, 1 << 5},
		{"HasNonUniformType", ast.CheckFlagsHasNonUniformType, 1 << 6},
		{"HasLiteralType", ast.CheckFlagsHasLiteralType, 1 << 7},
		{"ContainsPublic", ast.CheckFlagsContainsPublic, 1 << 8},
		{"ContainsProtected", ast.CheckFlagsContainsProtected, 1 << 9},
		{"ContainsPrivate", ast.CheckFlagsContainsPrivate, 1 << 10},
		{"ContainsStatic", ast.CheckFlagsContainsStatic, 1 << 11},
		{"Late", ast.CheckFlagsLate, 1 << 12},
		{"ReverseMapped", ast.CheckFlagsReverseMapped, 1 << 13},
		{"OptionalParameter", ast.CheckFlagsOptionalParameter, 1 << 14},
		{"RestParameter", ast.CheckFlagsRestParameter, 1 << 15},
		{"DeferredType", ast.CheckFlagsDeferredType, 1 << 16},
		{"HasNeverType", ast.CheckFlagsHasNeverType, 1 << 17},
		{"Mapped", ast.CheckFlagsMapped, 1 << 18},
		{"StripOptional", ast.CheckFlagsStripOptional, 1 << 19},
		{"Unresolved", ast.CheckFlagsUnresolved, 1 << 20},
		// Go-only private bits must be stripped cleanly.
		{"ContainsWritePublic", ast.CheckFlagsContainsWritePublic, 0},
		{"ContainsWriteProtected", ast.CheckFlagsContainsWriteProtected, 0},
		{"ContainsWritePrivate", ast.CheckFlagsContainsWritePrivate, 0},
		{"IsDiscriminant", ast.CheckFlagsIsDiscriminant, 0},
		{"IsDiscriminantComputed", ast.CheckFlagsIsDiscriminantComputed, 0},
		{"IndexSymbol", ast.CheckFlagsIndexSymbol, 0},
	}
	for _, tc := range cases {
		if got := jsCheckFlags(tc.goF); got != tc.want {
			t.Errorf("jsCheckFlags(%s = %#x) = %#x, want %#x", tc.name, uint32(tc.goF), got, tc.want)
		}
	}
}

func TestUnionWithIntersectionDoesNotLeakObjectOnlyFlags(t *testing.T) {
	source := strings.Join([]string{
		"declare const base: { a: 1 };",
		"export const spread = { ...base, b: 2 };",
		"export type U = ({ a: 1 } & { b: 2 }) | string;",
		"export declare const unionVal: U;",
	}, "\n") + "\n"
	p, _, root := buildTestProgram(t, map[string]string{"input.ts": source}, []string{"input.ts"})
	name := tspath.ResolvePath(root, "input.ts")
	file := p.GetSourceFile(name)
	if file == nil {
		t.Fatal("fixture source missing")
	}
	session, err := New(t.Context(), p, []*ast.SourceFile{file})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	binding, err := session.BindTarget(file)
	if err != nil {
		t.Fatal(err)
	}
	// Prime session handle tables via a public query before inspecting typeFact.
	if _, err := session.Query(t.Context(), Query{Scope: binding.Scope, Request: &CheckerRequest{Op: "void"}}); err != nil {
		t.Fatal(err)
	}

	var spreadInit, unionDecl *ast.Node
	var walk func(*ast.Node) bool
	walk = func(node *ast.Node) bool {
		if node.Kind == ast.KindVariableDeclaration {
			vd := node.AsVariableDeclaration()
			if vd.Name() != nil && vd.Name().Kind == ast.KindIdentifier {
				switch vd.Name().Text() {
				case "spread":
					spreadInit = vd.Initializer
				case "unionVal":
					unionDecl = vd.Name()
				}
			}
		}
		node.ForEachChild(walk)
		return false
	}
	file.AsNode().ForEachChild(walk)
	if spreadInit == nil || unionDecl == nil {
		t.Fatalf("missing test declarations: spread=%v unionVal=%v", spreadInit, unionDecl)
	}

	c, release := p.TypeCheckerForFileExclusive(core.WithCheckerLifetime(t.Context(), core.CheckerLifetimeAPI), file)
	defer release()

	unionType := c.GetTypeAtLocation(unionDecl)
	unionFact, err := session.typeFact(unionType)
	if err != nil {
		t.Fatalf("union typeFact: %v", err)
	}
	if unionFact.ObjectFlags == nil {
		t.Fatal("expected union TypeFact.ObjectFlags slice to be non-nil (objectFlags: 0)")
	}
	if len(unionFact.ObjectFlags) != 0 {
		t.Fatalf("union with intersection leaked object-only ObjectFlags: %v", unionFact.ObjectFlags)
	}

	spreadType := c.GetTypeAtLocation(spreadInit)
	spreadFact, err := session.typeFact(spreadType)
	if err != nil {
		t.Fatalf("spread typeFact: %v", err)
	}
	foundSpread := false
	for _, flag := range spreadFact.ObjectFlags {
		if flag == "ContainsSpread" {
			foundSpread = true
			break
		}
	}
	if !foundSpread {
		t.Fatalf("expected spread object literal to keep ContainsSpread, got %v", spreadFact.ObjectFlags)
	}
}

func TestSessionRecordCacheImmutabilityAndGuards(t *testing.T) {
	source := strings.Join([]string{
		"export interface Box { value: number }",
		"export function makeBox(x: number): Box { return { value: x }; }",
		"declare function apply(cb: (n: number) => number): number;",
		"export const arrowRes = apply((n) => n + 1);",
		"export type Inter = { a: number } & { a: number };",
		"export declare const interVal: Inter;",
		"export const prop = interVal.a;",
	}, "\n") + "\n"
	p, _, root := buildTestProgram(t, map[string]string{"input.ts": source}, []string{"input.ts"})
	fileName := tspath.ResolvePath(root, "input.ts")
	file := p.GetSourceFile(fileName)
	if file == nil {
		t.Fatal("fixture source missing")
	}
	session, err := New(t.Context(), p, []*ast.SourceFile{file})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	binding, err := session.BindTarget(file)
	if err != nil {
		t.Fatal(err)
	}

	table := encoder.GetNodeIndexTable(file)
	var makeBoxDeclIdx, arrowIdx, propAccessIdx uint32
	for idx, n := range table.Nodes {
		if n == nil {
			continue
		}
		switch n.Kind {
		case ast.KindFunctionDeclaration:
			if n.Name() != nil && n.Name().Text() == "makeBox" {
				makeBoxDeclIdx = uint32(idx)
			}
		case ast.KindArrowFunction:
			arrowIdx = uint32(idx)
		case ast.KindPropertyAccessExpression:
			propAccessIdx = uint32(idx)
		}
	}
	if makeBoxDeclIdx == 0 || arrowIdx == 0 || propAccessIdx == 0 {
		t.Fatalf("missing test nodes: makeBox=%d arrow=%d prop=%d", makeBoxDeclIdx, arrowIdx, propAccessIdx)
	}

	// Querying a regular function type populates immutable TypeFact + non-transient SymbolFact in recordCache.
	if _, err := session.QueryBatch(t.Context(), []Query{
		{Scope: binding.Scope, Request: &NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: makeBoxDeclIdx}}},
		{Scope: binding.Scope, Request: &NodeRequest{Op: "signature", Node: NodeRef{File: fileName, Index: makeBoxDeclIdx}}},
		{Scope: binding.Scope, Request: &NodeRequest{Op: "signature", Node: NodeRef{File: fileName, Index: arrowIdx}}},
		{Scope: binding.Scope, Request: &NodeRequest{Op: "symbol", Node: NodeRef{File: fileName, Index: propAccessIdx}}},
	}); err != nil {
		t.Fatalf("initial QueryBatch failed: %v", err)
	}

	// Verify immutable TypeFact, non-transient SymbolFact, and non-context-sensitive SignatureFact are cached,
	// while transient merged symbols and context-sensitive arrow signatures are NEVER cached.
	var cachedTypeID, cachedSymID, cachedSigID, transientSymID, arrowSigID uint32
	for id, sym := range session.symbols {
		if sym.Flags()&ast.SymbolFlagsTransient != 0 {
			transientSymID = id
		} else if sym.Name() == "makeBox" {
			cachedSymID = id
		}
	}
	for id := range session.types {
		cachedTypeID = id
		break
	}
	for id, sig := range session.signatures {
		if sig.Declaration() == nil {
			continue
		}
		switch sig.Declaration().Kind {
		case ast.KindFunctionDeclaration:
			cachedSigID = id
		case ast.KindArrowFunction:
			arrowSigID = id
		}
	}
	if cachedTypeID == 0 || cachedSymID == 0 || cachedSigID == 0 || arrowSigID == 0 || transientSymID == 0 {
		t.Fatalf("missing handles: type=%d sym=%d sig=%d arrowSig=%d transientSym=%d", cachedTypeID, cachedSymID, cachedSigID, arrowSigID, transientSymID)
	}

	// Direct signatureRecord / symbolRecord / typeRecord queries populate and hit recordCache
	// only for immutable records, and stamp packetNonCacheableBit on mutable ones.
	type cacheExpect struct {
		req       Request
		cacheable bool
	}
	for _, tc := range []cacheExpect{
		{&TypeRequest{Op: "typeRecord", ID: cachedTypeID}, true},
		{&SymbolRequest{Op: "symbolRecord", ID: cachedSymID}, true},
		{&SignatureRequest{Op: "signatureRecord", ID: cachedSigID}, true},
		{&SignatureRequest{Op: "signatureRecord", ID: arrowSigID}, false},
		{&SymbolRequest{Op: "symbolRecord", ID: transientSymID}, false},
	} {
		first, err := session.Query(t.Context(), Query{Scope: binding.Scope, Request: tc.req})
		if err != nil {
			t.Fatalf("first %s failed: %v", tc.req.operation(), err)
		}
		second, err := session.Query(t.Context(), Query{Scope: binding.Scope, Request: tc.req})
		if err != nil {
			t.Fatalf("second %s failed: %v", tc.req.operation(), err)
		}
		if string(first) != string(second) {
			t.Fatalf("%s mismatch between first and second reply", tc.req.operation())
		}
		hasNonCacheBit := readU32(first, 4)&packetNonCacheableBit != 0
		if tc.cacheable && hasNonCacheBit {
			t.Fatalf("cacheable %s unexpectedly marked non-cacheable", tc.req.operation())
		}
		if !tc.cacheable && !hasNonCacheBit {
			t.Fatalf("mutable %s missing packetNonCacheableBit", tc.req.operation())
		}
	}

	if _, ok := session.getCachedRecord(recordTagType, cachedTypeID); !ok {
		t.Fatalf("expected TypeFact id=%d to be cached", cachedTypeID)
	}
	if _, ok := session.getCachedRecord(recordTagSymbol, cachedSymID); !ok {
		t.Fatalf("expected non-transient SymbolFact id=%d to be cached", cachedSymID)
	}
	if _, ok := session.getCachedRecord(recordTagSignature, cachedSigID); !ok {
		t.Fatalf("expected FunctionDeclaration SignatureFact id=%d to be cached", cachedSigID)
	}
	if _, ok := session.getCachedRecord(recordTagSignature, arrowSigID); ok {
		t.Fatalf("context-sensitive ArrowFunction SignatureFact id=%d must NOT be cached", arrowSigID)
	}
	if _, ok := session.getCachedRecord(recordTagSymbol, transientSymID); ok {
		t.Fatalf("transient SymbolFact id=%d must NOT be cached", transientSymID)
	}

	// Concurrent reads/writes to recordCache alongside Close must be race-free.
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 15 {
				_, qErr := session.QueryBatch(t.Context(), []Query{
					{Scope: binding.Scope, Request: &TypeRequest{Op: "typeRecord", ID: cachedTypeID}},
					{Scope: binding.Scope, Request: &NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: makeBoxDeclIdx}}},
					{Scope: binding.Scope, Request: &SignatureRequest{Op: "signatureRecord", ID: arrowSigID}},
				})
				if qErr != nil && !errors.Is(qErr, ErrClosed) {
					t.Errorf("unexpected concurrent QueryBatch error: %v", qErr)
					return
				}
			}
		}()
	}
	time.Sleep(2 * time.Millisecond)
	session.Close()
	wg.Wait()

	session.recordMu.RLock()
	remaining := len(session.recordCache) + len(session.recordCachePrev)
	remainingBytes := session.recordCacheBytes
	session.recordMu.RUnlock()
	if remaining != 0 || remainingBytes != 0 {
		t.Fatalf("expected Session.Close to clear recordCache, got len=%d bytes=%d", remaining, remainingBytes)
	}
}

func TestSessionDoesNotServeStaleSignatureForJSFullSignatureJSDoc(t *testing.T) {
	source := strings.Join([]string{
		"/** @typedef {(x: any) => any} PlainFn */",
		"/** @type {PlainFn} */",
		"export let ref;",
		"/** @param {<T>(this: { a: number }, x: T) => T} cb */",
		"function take(cb) {}",
		"export const res = take(",
		"  /** @type {PlainFn} */",
		"  function (x) { return x; }",
		");",
	}, "\n") + "\n"
	p, _, root := buildTestProgram(t, map[string]string{"input.js": source}, []string{"input.js"})
	fileName := tspath.ResolvePath(root, "input.js")
	file := p.GetSourceFile(fileName)
	if file == nil {
		t.Fatal("fixture source missing")
	}
	session, err := New(t.Context(), p, []*ast.SourceFile{file})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	binding, err := session.BindTarget(file)
	if err != nil {
		t.Fatal(err)
	}

	table := encoder.GetNodeIndexTable(file)
	var refNameIdx, fnExprIdx uint32
	for idx, n := range table.Nodes {
		if n == nil {
			continue
		}
		if n.Kind == ast.KindFunctionExpression {
			fnExprIdx = uint32(idx)
		}
		if n.Kind == ast.KindVariableDeclaration && n.Name() != nil && n.Name().Kind == ast.KindIdentifier && n.Name().Text() == "ref" {
			for nameIdx, candidate := range table.Nodes {
				if candidate == n.Name() {
					refNameIdx = uint32(nameIdx)
					break
				}
			}
		}
	}
	if refNameIdx == 0 || fnExprIdx == 0 {
		t.Fatalf("missing test nodes: ref=%d fnExpr=%d", refNameIdx, fnExprIdx)
	}

	// Step 1: Query ref's type and its call signature BEFORE checking res/take(...).
	if _, err := session.Query(t.Context(), Query{
		Scope:   binding.Scope,
		Request: &NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: refNameIdx}},
	}); err != nil {
		t.Fatalf("query ref type: %v", err)
	}
	var refTypeID uint32
	for id := range session.types {
		refTypeID = id
		break
	}
	if _, err := session.Query(t.Context(), Query{
		Scope:   binding.Scope,
		Request: &SignaturesRequest{ID: refTypeID, Kind: 0},
	}); err != nil {
		t.Fatalf("query ref call signatures: %v", err)
	}
	var sigID uint32
	for id := range session.signatures {
		sigID = id
		break
	}
	if sigID == 0 {
		t.Fatal("expected PlainFn call signature handle")
	}
	beforePkt, err := session.Query(t.Context(), Query{
		Scope:   binding.Scope,
		Request: &SignatureRequest{Op: "signatureRecord", ID: sigID},
	})
	if err != nil {
		t.Fatalf("query signatureRecord before contextual check: %v", err)
	}
	if readU32(beforePkt, 4)&packetNonCacheableBit == 0 {
		t.Fatal("expected JS-program call signature without typeParameters/thisParameter to carry packetNonCacheableBit")
	}
	if _, ok := session.getCachedRecord(recordTagSignature, sigID); ok {
		t.Fatal("JS-program mutable call signature must not be cached in recordCache")
	}

	// Step 2: Check the function expression argument, triggering
	// assignContextualParameterTypes on PlainFn's shared signature.
	if _, err := session.Query(t.Context(), Query{
		Scope:   binding.Scope,
		Request: &NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: fnExprIdx}},
	}); err != nil {
		t.Fatalf("query function expression type: %v", err)
	}

	// Step 3: Re-query signatureRecord — must reflect the mutated typeParameters / thisParameter, NOT stale bytes.
	afterPkt, err := session.Query(t.Context(), Query{
		Scope:   binding.Scope,
		Request: &SignatureRequest{Op: "signatureRecord", ID: sigID},
	})
	if err != nil {
		t.Fatalf("query signatureRecord after contextual check: %v", err)
	}
	// Byte 16 is TypeParameters offset; byte 20 is ThisParameter symbol ID.
	if readU32(afterPkt, 16) == 0 && readU32(afterPkt, 20) == 0 {
		t.Fatal("expected contextual check to populate signature typeParameters/thisParameter without stale cache hit")
	}
	if string(beforePkt) == string(afterPkt) {
		t.Fatal("signatureRecord returned stale pre-contextual bytes after JS @type mutation")
	}
}

func TestSetOnSyntaxParseConcurrentWithClose(t *testing.T) {
	p, _, root := buildTestProgram(t, map[string]string{"input.ts": "export const x = 1;\n"}, []string{"input.ts"})
	file := p.GetSourceFile(tspath.ResolvePath(root, "input.ts"))
	if file == nil {
		t.Fatal("fixture source missing")
	}
	for range 32 {
		session, err := NewSyntaxOnly(t.Context(), p, []*ast.SourceFile{file})
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			session.SetOnSyntaxParse(func() {})
		}()
		go func() {
			defer wg.Done()
			session.Close()
		}()
		wg.Wait()
	}
}

func buildTestProgramWithOptions(t *testing.T, opts *core.CompilerOptions, files map[string]string, roots []string) (*program.Program, *compiler.Program, string) {
	t.Helper()
	const root = "/type-service-test"
	overlay := make(map[string]string, len(files))
	for name, content := range files {
		overlay[tspath.ResolvePath(root, name)] = content
	}
	resolvedRoots := make([]string, len(roots))
	for i, name := range roots {
		resolvedRoots[i] = tspath.ResolvePath(root, name)
	}
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
	raw, err := hostfs.CreateProgramFromOptions(
		false,
		opts,
		resolvedRoots,
		hostfs.CreateCompilerHost(root, fs),
	)
	if err != nil {
		t.Fatal(err)
	}
	return program.NewFromCompiler(raw), raw, root
}

func findFirstNodeIndex(t *testing.T, sf *ast.SourceFile, match func(*ast.Node) bool) uint32 {
	t.Helper()
	table := encoder.GetNodeIndexTable(sf)
	for i, n := range table.Nodes {
		if n != nil && match(n) {
			return uint32(i)
		}
	}
	t.Fatalf("matching node not found in %s", sf.FileName())
	return 0
}

func decodeHandlePacket(t *testing.T, pkt []byte) uint32 {
	t.Helper()
	if len(pkt) >= 12 && string(pkt[:4]) == "RTB1" {
		primaryLen := readU32(pkt, 4)
		numRecords := readU32(pkt, 8)
		primaryStart := 12 + numRecords*16
		pkt = pkt[primaryStart : primaryStart+primaryLen]
	}
	if len(pkt) < 12 || string(pkt[:4]) != "RTS6" {
		t.Fatalf("unexpected packet header %q (len=%d)", pkt[:min(4, len(pkt))], len(pkt))
	}
	return readU32(pkt, 8)
}

func decodeHandlesPacket(t *testing.T, pkt []byte) []uint32 {
	t.Helper()
	if len(pkt) >= 12 && string(pkt[:4]) == "RTB1" {
		primaryLen := readU32(pkt, 4)
		numRecords := readU32(pkt, 8)
		primaryStart := 12 + numRecords*16
		pkt = pkt[primaryStart : primaryStart+primaryLen]
	}
	if len(pkt) < 12 || string(pkt[:4]) != "RTS6" {
		t.Fatalf("unexpected packet header %q (len=%d)", pkt[:min(4, len(pkt))], len(pkt))
	}
	offset := readU32(pkt, 8)
	if offset == 0 || int(offset+4) > len(pkt) {
		return nil
	}
	count := readU32(pkt, offset)
	out := make([]uint32, count)
	for i := range count {
		out[i] = readU32(pkt, offset+4+i*4)
	}
	return out
}

func decodeBoolPacket(t *testing.T, pkt []byte) bool {
	t.Helper()
	if len(pkt) < 12 || string(pkt[:4]) != "RTS6" {
		t.Fatalf("unexpected bool packet header")
	}
	return readU32(pkt, 8) != 0
}

func TestOffContractQueriesDoNotPanicOrPoisonSession(t *testing.T) {
	source := `
interface IPlain { a: number; b?: string; }
interface IBase { base: boolean; }
interface ISub extends IBase { sub: number; }
interface IGen<T> { value: T; }
declare const plainVal: IPlain;
declare const subVal: ISub;
declare const genVal: IGen<number>;
declare const tupVal: [number, string];
declare const emptyTupVal: [];
export const emptyTupLit: [] = [];
declare const unionVal: string | number;
declare const zeroBig: 0n;
declare const zeroNum: 0;

const enum ConstEnum { Answer = 42 }
const enumRef = ConstEnum.Answer;

class ParamPropClass {
  constructor(public prop: number) {}
}

function overload<T>(a: number): T;
function overload<T>(a: string, b: number): T;
function overload(a: any, b?: any) { return a; }
const callResult = overload(true as boolean);

const a = 1;
export const shorthandObj = { a };

namespace OnlyConstEnum {
  export const enum E { A = 1 }
}

function dec(target: any, ctx?: any): any { return target; }
@dec
class Decorated {}

class BoundThisClass {
  /** @type {(x: number) => typeof this} */
  method() {}
}

/** @typedef {number} Ns.Leaf */
/**
 * @callback Cb
 * @param {number} x
 * @returns {string}
 */
/** @template T */
export function withTemplate<T>(x: T) { return x; }
/** @type {function(number): string} */
export const jsdocSigVar = 1;
/** @type {() => { [K in "a"]: number }} */
export const jsdocZeroParamFn = 1;
/** @type {(x = 1) => void} */
export const jsdocOptParam = 1;
/** @type {{ [K in "a"]: number }} */
export const jsdocMapped = 1;
/** @type {<T>(x: T extends string ? 1 : 2) => void} */
export const jsdocCondInGeneric = 1;
/** @type {{ m(x: number): typeof this }} */
export const jsdocMethodTypeofThis = 1;
/** @type {(x = function(p: number) { return this.foo; }) => void} */
export const jsdocDefaultFnThis = 1;
/** @type {(x = class Inner { m() { return a; } }) => void} */
export const jsdocDefaultClass = 1;
/** @type {(x: { [K in "a"]: number } = { a: 1 }) => void} */
export const jsdocDefaultMappedCtx = 1;
/** @type {{ set x(v: number) }} */
export const jsdocSetter = 1;
/** @import { foo as bar } from "./missing" */
export const afterImport = 1;

const deferred = import.defer("./missing");
const sourcePhase = import.source("./missing");
switch (a) {
  default:
    break;
}
let mul = 2;
mul *= 3;
declare global {
  namespace JSX {
    interface ElementChildrenAttribute {
      children: {};
    }
  }
}
declare function Box<T>(props: T): T;
const jsxOpen = <div>child</div>;
const jsxComp = <Box>child</Box>;
const jsxNs = <svg:path d="M0 0" />;
`
	p, _, root := buildTestProgramWithOptions(t, &core.CompilerOptions{
		NoLib:  core.TSTrue,
		Strict: core.TSTrue,
		Module: core.ModuleKindESNext,
		Jsx:    core.JsxEmitReact,
	}, map[string]string{
		"input.tsx": source,
	}, []string{"input.tsx"})
	fileName := tspath.ResolvePath(root, "input.tsx")
	sf := p.GetSourceFile(fileName)
	session, err := New(t.Context(), p, []*ast.SourceFile{sf})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	desc, err := session.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{Generation: desc.Generation}

	mustQuery := func(req Request) []byte {
		t.Helper()
		pkt, err := session.Query(t.Context(), Query{Scope: scope, Request: req})
		if err != nil {
			t.Fatalf("unexpected error for %q: %v", req.operation(), err)
		}
		return pkt
	}
	mustFailNonPoison := func(req Request) {
		t.Helper()
		_, err := session.Query(t.Context(), Query{Scope: scope, Request: req})
		if err == nil {
			t.Fatalf("expected error for %q, got nil", req.operation())
		}
		if errors.Is(err, ErrPoisoned) {
			t.Fatalf("query %q unexpectedly poisoned session: %v", req.operation(), err)
		}
	}

	// #2708: typeArguments & baseTypes assert actual handle counts.
	plainIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return ast.IsIdentifier(n) && n.Text() == "plainVal"
	})
	subIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return ast.IsIdentifier(n) && n.Text() == "subVal"
	})
	genIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return ast.IsIdentifier(n) && n.Text() == "genVal"
	})
	tupIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return ast.IsIdentifier(n) && n.Text() == "tupVal"
	})
	emptyTupIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return ast.IsIdentifier(n) && n.Text() == "emptyTupVal"
	})
	emptyTupLitIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return n.Kind == ast.KindArrayLiteralExpression && n.Parent != nil &&
			ast.IsVariableDeclaration(n.Parent) && n.Parent.Name() != nil &&
			ast.IsIdentifier(n.Parent.Name()) && n.Parent.Name().Text() == "emptyTupLit"
	})
	unionIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return ast.IsIdentifier(n) && n.Text() == "unionVal"
	})
	plainTypeID := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: plainIdx}}))
	subTypeID := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: subIdx}}))
	genTypeID := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: genIdx}}))
	tupTypeID := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: tupIdx}}))
	emptyTupTypeID := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: emptyTupIdx}}))
	emptyTupLitTypeID := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: emptyTupLitIdx}}))
	unionTypeID := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: unionIdx}}))
	strTypeID := decodeHandlePacket(t, mustQuery(&CheckerRequest{Op: "stringType"}))

	for _, id := range []uint32{plainTypeID, unionTypeID, strTypeID} {
		if args := decodeHandlesPacket(t, mustQuery(&TypeRequest{Op: "typeArguments", ID: id})); len(args) != 0 {
			t.Fatalf("expected 0 typeArguments for non-reference type %d, got %v", id, args)
		}
		if bases := decodeHandlesPacket(t, mustQuery(&TypeRequest{Op: "baseTypes", ID: id})); len(bases) != 0 {
			t.Fatalf("expected 0 baseTypes for type %d, got %v", id, bases)
		}
		if fields := decodeHandlesPacket(t, mustQuery(&TypeRequest{Op: "mappedFields", ID: id})); len(fields) != 0 {
			t.Fatalf("expected 0 mappedFields for type %d, got %v", id, fields)
		}
	}
	// Instantiated tuple reference baseTypes must return empty; tuple targets return [arrayBase];
	// ISub baseTypes returns [IBase]; IGen<number> returns [number].
	if bases := decodeHandlesPacket(t, mustQuery(&TypeRequest{Op: "baseTypes", ID: tupTypeID})); len(bases) != 0 {
		t.Fatalf("expected 0 baseTypes for instantiated tuple reference, got %v", bases)
	}
	tupTargetID := readU32(mustQuery(&TypeRequest{Op: "typeRecord", ID: tupTypeID}), 44)
	if tupTargetID == 0 || tupTargetID == tupTypeID {
		t.Fatalf("expected distinct tuple target ID for tupVal, got %d", tupTargetID)
	}
	if bases := decodeHandlesPacket(t, mustQuery(&TypeRequest{Op: "baseTypes", ID: tupTargetID})); len(bases) != 1 {
		t.Fatalf("expected 1 baseType for tuple target, got %v", bases)
	}
	if bases := decodeHandlesPacket(t, mustQuery(&TypeRequest{Op: "baseTypes", ID: emptyTupTypeID})); len(bases) != 1 {
		t.Fatalf("expected 1 baseType for empty tuple target [], got %v", bases)
	}
	if bases := decodeHandlesPacket(t, mustQuery(&TypeRequest{Op: "baseTypes", ID: emptyTupLitTypeID})); len(bases) != 1 {
		t.Fatalf("expected 1 baseType for empty tuple literal initializer [], got %v", bases)
	}
	if bases := decodeHandlesPacket(t, mustQuery(&TypeRequest{Op: "baseTypes", ID: subTypeID})); len(bases) != 1 {
		t.Fatalf("expected 1 baseType for ISub, got %v", bases)
	}
	if args := decodeHandlesPacket(t, mustQuery(&TypeRequest{Op: "typeArguments", ID: genTypeID})); len(args) != 1 {
		t.Fatalf("expected 1 typeArgument for IGen<number>, got %v", args)
	}

	// Non-alias symbol on aliasedSymbol / immediateAliasedSymbol -> non-poisoning error.
	plainSymID := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "symbol", Node: NodeRef{File: fileName, Index: plainIdx}}))
	mustFailNonPoison(&SymbolRequest{Op: "aliasedSymbol", ID: plainSymID})
	mustFailNonPoison(&SymbolRequest{Op: "immediateAliasedSymbol", ID: plainSymID})

	// Negative index on contextualArgument and parameterType -> non-poisoning error.
	callIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return ast.IsCallExpression(n) && ast.IsIdentifier(n.Expression()) && n.Expression().Text() == "overload"
	})
	mustFailNonPoison(&ContextualArgumentRequest{Node: NodeRef{File: fileName, Index: callIdx}, Index: -1})
	overloadFnIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return ast.IsFunctionDeclaration(n) && n.Name() != nil && n.Name().Text() == "overload"
	})
	sigID := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "signature", Node: NodeRef{File: fileName, Index: overloadFnIdx}}))
	mustFailNonPoison(&ParameterTypeRequest{ID: sigID, Position: -1})

	// fromTypeNode on SourceFile and EndOfFileToken -> non-poisoning error.
	srcRef := NodeRef{File: fileName, Index: 1}
	mustFailNonPoison(&NodeRequest{Op: "fromTypeNode", Node: srcRef})
	eofIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool { return n.Kind == ast.KindEndOfFile })
	mustFailNonPoison(&NodeRequest{Op: "fromTypeNode", Node: NodeRef{File: fileName, Index: eofIdx}})

	// constantValue: KindJsxOpeningElement -> non-poisoning error; SourceFile -> empty literal (kind 0); ConstEnum.Answer -> number literal (kind 2).
	jsxOpenIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return n.Kind == ast.KindJsxOpeningElement
	})
	mustFailNonPoison(&NodeRequest{Op: "constantValue", Node: NodeRef{File: fileName, Index: jsxOpenIdx}})
	if emptyLitPkt := mustQuery(&NodeRequest{Op: "constantValue", Node: srcRef}); readU32(emptyLitPkt, 8) != 0 {
		t.Fatalf("expected empty literal kind 0 for SourceFile, got %d", readU32(emptyLitPkt, 8))
	}
	enumRefIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return ast.IsPropertyAccessExpression(n) && n.Name().Text() == "Answer"
	})
	if enumLitPkt := mustQuery(&NodeRequest{Op: "constantValue", Node: NodeRef{File: fileName, Index: enumRefIdx}}); readU32(enumLitPkt, 8) != 2 {
		t.Fatalf("expected numeric constant literal kind 2 for ConstEnum.Answer, got %d", readU32(enumLitPkt, 8))
	}

	// parameterPropertySymbols with missing parameter name -> non-poisoning error.
	paramPropIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return ast.IsParameterDeclaration(n) && n.Name() != nil && n.Name().Text() == "prop"
	})
	mustFailNonPoison(&NamedNodeRequest{Op: "parameterPropertySymbols", Node: NodeRef{File: fileName, Index: paramPropIdx}, Name: "doesNotExist"})

	// ShorthandPropertyAssignment { a } documentation & JSDoc tags must not panic.
	shorthandIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return n.Kind == ast.KindShorthandPropertyAssignment
	})
	shorthandSymID := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: fileName, Index: shorthandIdx}}))
	if shorthandSymID == 0 {
		t.Fatal("expected declarationSymbol handle for ShorthandPropertyAssignment")
	}
	mustQuery(&SymbolDocsRequest{Op: "symbolDocumentation", ID: shorthandSymID, WithChecker: true})
	mustQuery(&SymbolDocsRequest{Op: "symbolJSDocTags", ID: shorthandSymID, WithChecker: true})

	// SymbolFlags must preserve public flags while stripping tsgo-internal bits >= 1<<28 (e.g. ConstEnumOnlyModule).
	constEnumNsIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return ast.IsModuleDeclaration(n) && n.Name() != nil && n.Name().Text() == "OnlyConstEnum"
	})
	constEnumNsSymID := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: fileName, Index: constEnumNsIdx}}))
	if constEnumNsSymID == 0 {
		t.Fatal("expected declarationSymbol handle for OnlyConstEnum namespace")
	}
	symRecPkt := mustQuery(&SymbolRequest{Op: "symbolRecord", ID: constEnumNsSymID})
	if string(symRecPkt[:4]) != "RTS6" {
		t.Fatalf("unexpected symbolRecord header %q", symRecPkt[:4])
	}
	flags := readU32(symRecPkt, 16)
	if flags&^uint32(publicSymbolFlagsMask) != 0 {
		t.Fatalf("symbolRecord leaked tsgo-internal SymbolFlags bits: 0x%x", flags)
	}
	if flags&uint32(ast.SymbolFlagsValueModule) == 0 {
		t.Fatalf("expected public SymbolFlagsValueModule bit in symbolRecord flags, got 0x%x", flags)
	}

	// JSDoc @typedef Ns.Leaf symbolsInScope must not panic on unbound KindModuleDeclaration.
	jsdocModIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return n.Kind == ast.KindModuleDeclaration && n.Flags&ast.NodeFlagsJSDoc != 0
	})
	mustQuery(&ScopeSymbolsRequest{Node: NodeRef{File: fileName, Index: jsdocModIdx}, Meaning: -1})

	// Unbound JSDoc signatures (including 0-param), optional params, TypeParameter, MappedType,
	// ConditionalType inside unbound generic, typeof this in JSDoc MethodSignature, default fn this.foo,
	// default ClassExpression, default mapped contextual type, SetAccessor, @import.
	jsdocSigIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool { return n.Kind == ast.KindJSDocSignature })
	mustFailNonPoison(&NodeRequest{Op: "signature", Node: NodeRef{File: fileName, Index: jsdocSigIdx}})
	jsdocFnTypeIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return n.Kind == ast.KindFunctionType && n.Flags&ast.NodeFlagsJSDoc != 0 && len(n.Parameters()) > 0
	})
	mustFailNonPoison(&NodeRequest{Op: "signature", Node: NodeRef{File: fileName, Index: jsdocFnTypeIdx}})
	jsdocZeroParamFnIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return n.Kind == ast.KindFunctionType && n.Flags&ast.NodeFlagsJSDoc != 0 && len(n.Parameters()) == 0
	})
	mustFailNonPoison(&NodeRequest{Op: "signature", Node: NodeRef{File: fileName, Index: jsdocZeroParamFnIdx}})

	jsdocParamWithInitIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return n.Kind == ast.KindParameter && n.Flags&ast.NodeFlagsJSDoc != 0 && n.Initializer() != nil
	})
	if decodeBoolPacket(t, mustQuery(&NodeRequest{Op: "isOptionalParameter", Node: NodeRef{File: fileName, Index: jsdocParamWithInitIdx}})) {
		t.Fatal("expected false for unbound JSDoc optional parameter")
	}
	if decodeBoolPacket(t, mustQuery(&NodeRequest{Op: "isOptionalParameter", Node: srcRef})) {
		t.Fatal("expected false for isOptionalParameter on SourceFile")
	}
	optParamIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return ast.IsParameterDeclaration(n) && n.Flags&ast.NodeFlagsJSDoc == 0 && n.Name() != nil && n.Name().Text() == "b" && n.QuestionToken() != nil
	})
	if !decodeBoolPacket(t, mustQuery(&NodeRequest{Op: "isOptionalParameter", Node: NodeRef{File: fileName, Index: optParamIdx}})) {
		t.Fatal("expected true for real optional parameter b?: any")
	}

	jsdocTPIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return n.Kind == ast.KindTypeParameter && n.Flags&ast.NodeFlagsJSDoc != 0
	})
	if id := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: jsdocTPIdx}})); id == 0 {
		t.Fatal("expected errorType handle for unbound JSDoc TypeParameter")
	}

	jsdocMappedIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return n.Kind == ast.KindMappedType && n.Flags&ast.NodeFlagsJSDoc != 0
	})
	mappedTypeID := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "fromTypeNode", Node: NodeRef{File: fileName, Index: jsdocMappedIdx}}))
	if mappedTypeID == 0 {
		t.Fatal("expected non-zero errorType handle for unbound JSDoc MappedType")
	}
	mustQuery(&PrintRequest{Op: "typeString", ID: mappedTypeID})

	// ConditionalType inside unbound JSDoc generic FunctionType must not pollute declaredTypeLinks[nil].
	jsdocCondIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return n.Kind == ast.KindConditionalType && n.Flags&ast.NodeFlagsJSDoc != 0
	})
	condTypeID := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "fromTypeNode", Node: NodeRef{File: fileName, Index: jsdocCondIdx}}))
	mustQuery(&PrintRequest{Op: "typeString", ID: condTypeID})

	// typeof this inside unbound JSDoc MethodSignature must not panic.
	jsdocTypeQueryIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return n.Kind == ast.KindTypeQuery && n.Flags&ast.NodeFlagsJSDoc != 0 &&
			n.Parent != nil && n.Parent.Kind == ast.KindMethodSignature
	})
	mustQuery(&NodeRequest{Op: "fromTypeNode", Node: NodeRef{File: fileName, Index: jsdocTypeQueryIdx}})
	mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: jsdocTypeQueryIdx}})

	// Positive regression: `typeof this` inside FunctionType JSDoc attached to a real class method STILL resolves `this`.
	boundMethodThisIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return (n.Kind == ast.KindThisKeyword || ast.IsThisInTypeQuery(n)) &&
			n.Flags&ast.NodeFlagsJSDoc != 0 &&
			n.Parent != nil && n.Parent.Kind == ast.KindTypeQuery &&
			n.Parent.Parent != nil && n.Parent.Parent.Kind == ast.KindFunctionType
	})
	if symID := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "symbol", Node: NodeRef{File: fileName, Index: boundMethodThisIdx}})); symID == 0 {
		t.Fatal("expected valid symbol for `this` inside FunctionType JSDoc on BoundThisClass.method")
	}

	// `this.foo` inside unbound JSDoc default FunctionExpression must not panic on any op.
	jsdocThisFooIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return ast.IsPropertyAccessExpression(n) && n.Flags&ast.NodeFlagsJSDoc != 0 && n.Name().Text() == "foo"
	})
	mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: jsdocThisFooIdx}})
	mustQuery(&NodeRequest{Op: "symbol", Node: NodeRef{File: fileName, Index: jsdocThisFooIdx}})
	mustQuery(&NodeRequest{Op: "constantValue", Node: NodeRef{File: fileName, Index: jsdocThisFooIdx}})
	mustQuery(&NamedNodeRequest{Op: "validPropertyAccess", Node: NodeRef{File: fileName, Index: jsdocThisFooIdx}, Name: "foo"})

	// Unbound JSDoc default ClassExpression & inner identifier lookup must not panic.
	jsdocClassExprIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return n.Kind == ast.KindClassExpression && n.Flags&ast.NodeFlagsJSDoc != 0
	})
	mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: jsdocClassExprIdx}})
	jsdocClassInnerAIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return ast.IsIdentifier(n) && n.Text() == "a" && n.Flags&ast.NodeFlagsJSDoc != 0 &&
			n.Parent != nil && n.Parent.Kind == ast.KindReturnStatement
	})
	mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: jsdocClassInnerAIdx}})
	mustQuery(&NodeRequest{Op: "symbol", Node: NodeRef{File: fileName, Index: jsdocClassInnerAIdx}})
	mustQuery(&NodeRequest{Op: "exportSpecifierLocalTargetSymbol", Node: NodeRef{File: fileName, Index: jsdocClassInnerAIdx}})
	mustQuery(&ResolveNameRequest{Name: "a", Node: &NodeRef{File: fileName, Index: jsdocClassInnerAIdx}, Kind: -1})

	// Contextual type on unbound JSDoc default initializer `{ a: 1 }` must not pollute declaredTypeLinks[nil].
	jsdocDefaultObjIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return n.Kind == ast.KindObjectLiteralExpression && n.Flags&ast.NodeFlagsJSDoc != 0
	})
	if h := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "context", Node: NodeRef{File: fileName, Index: jsdocDefaultObjIdx}})); h != 0 {
		t.Fatalf("expected 0 handle for context on unbound JSDoc default initializer, got %d", h)
	}

	jsdocSetNameIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return ast.IsIdentifier(n) && n.Parent != nil && n.Parent.Kind == ast.KindSetAccessor && n.Flags&ast.NodeFlagsJSDoc != 0
	})
	mustQuery(&SymbolTypeRequest{ID: plainSymID, Node: NodeRef{File: fileName, Index: jsdocSetNameIdx}})

	jsdocImportPropIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return ast.IsIdentifier(n) && n.Text() == "foo" && n.Parent != nil && ast.IsImportOrExportSpecifier(n.Parent)
	})
	mustQuery(&NodeRequest{Op: "symbol", Node: NodeRef{File: fileName, Index: jsdocImportPropIdx}})
	mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: jsdocImportPropIdx}})

	// import.defer and import.source MetaProperty symbols/types must not hit debug.Assert.
	for _, phase := range []string{"defer", "source"} {
		phaseIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
			return n.Kind == ast.KindMetaProperty && n.AsMetaProperty().Name().Text() == phase
		})
		if h := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "symbol", Node: NodeRef{File: fileName, Index: phaseIdx}})); h != 0 {
			t.Fatalf("expected 0 symbol handle for import.%s, got %d", phase, h)
		}
		if h := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: phaseIdx}})); h == 0 {
			t.Fatalf("expected error type handle for import.%s, got 0", phase)
		}
	}

	// context on SourceFile returns 0; context on JsxNamespacedName (<svg:path />) returns non-zero type.
	if h := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "context", Node: srcRef})); h != 0 {
		t.Fatalf("expected 0 handle for context(SourceFile), got %d", h)
	}
	jsxNsIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return n.Kind == ast.KindJsxNamespacedName
	})
	if h := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "context", Node: NodeRef{File: fileName, Index: jsxNsIdx}})); h == 0 {
		t.Fatal("expected non-zero contextual type for JsxNamespacedName (<svg:path />)")
	}

	// Decorator contextual synthetic call signature (Parent == nil) must materialize with nil Declaration (no panic).
	decExprIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return ast.IsIdentifier(n) && n.Text() == "dec" && n.Parent != nil && n.Parent.Kind == ast.KindDecorator
	})
	decCtxTypeID := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "context", Node: NodeRef{File: fileName, Index: decExprIdx}}))
	if decCtxTypeID == 0 {
		t.Fatal("expected contextual type handle for decorator expression")
	}
	decSigs := decodeHandlesPacket(t, mustQuery(&SignaturesRequest{ID: decCtxTypeID, Kind: 0}))
	if len(decSigs) == 0 {
		t.Fatal("expected synthetic call signature on decorator contextual type")
	}
	decSigRec := mustQuery(&SignatureRequest{Op: "signatureRecord", ID: decSigs[0]})
	if readU32(decSigRec, 12) != 0 {
		t.Fatalf("expected synthetic decorator signature declaration offset 0, got %d", readU32(decSigRec, 12))
	}

	// JSX `children` prop synthetic declaration (in Program file, not indexed in table.Nodes) must materialize cleanly.
	jsxBoxOpenIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return n.Kind == ast.KindJsxOpeningElement &&
			ast.IsIdentifier(n.AsJsxOpeningElement().TagName) && n.AsJsxOpeningElement().TagName.Text() == "Box"
	})
	boxSigs := decodeHandlesPacket(t, mustQuery(&ResolvedSignatureRequest{Node: NodeRef{File: fileName, Index: jsxBoxOpenIdx}}))
	if len(boxSigs) == 0 || boxSigs[0] == 0 {
		t.Fatal("expected resolved signature for <Box>child</Box>")
	}
	boxReturnTypeID := decodeHandlePacket(t, mustQuery(&SignatureRequest{Op: "returnType", ID: boxSigs[0]}))
	childrenSymID := decodeHandlePacket(t, mustQuery(&PropertyRequest{Op: "property", ID: boxReturnTypeID, Name: "children"}))
	if childrenSymID == 0 {
		t.Fatal("expected synthetic children property symbol on <Box>child</Box> inferred return type")
	}
	childrenSymRec := mustQuery(&SymbolRequest{Op: "symbolRecord", ID: childrenSymID})
	// Synthetic PropertySignature is not indexed in table.Nodes, so ValueDeclaration must encode as nil (offset 0) without panicking.
	if readU32(childrenSymRec, 24) != 0 {
		t.Fatalf("expected nil valueDeclaration offset 0 for synthetic JSX children symbol, got %d", readU32(childrenSymRec, 24))
	}

	// Ephemeral token edge cases: nodeRecord with Token != nil, DefaultClause identifier token, re-scan guards.
	defaultIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool { return n.Kind == ast.KindDefaultClause })
	defaultNode := encoder.GetNodeIndexTable(sf).Nodes[defaultIdx]
	positions := sf.GetPositionMap()
	defPos := positions.UTF8ToUTF16(defaultNode.Pos())
	defEnd := positions.UTF8ToUTF16(defaultNode.End())
	mustFailNonPoison(&NodeRequest{
		Op: "nodeRecord",
		Node: NodeRef{
			File:  fileName,
			Index: defaultIdx,
			Token: &SyntaxToken{Kind: ast.KindSyntaxList, Pos: defPos, End: defEnd},
		},
	})
	// Ephemeral KindIdentifier matching keyword `default` attached to DefaultClause must not panic in IsInExpressionContext.
	defaultKwStart := strings.Index(sf.Text()[defaultNode.Pos():defaultNode.End()], "default")
	if defaultKwStart < 0 {
		t.Fatal("missing default keyword in DefaultClause")
	}
	defKwPos := positions.UTF8ToUTF16(defaultNode.Pos() + defaultKwStart)
	defKwEnd := positions.UTF8ToUTF16(defaultNode.Pos() + defaultKwStart + len("default"))
	defaultKwRef := NodeRef{
		File:  fileName,
		Index: defaultIdx,
		Token: &SyntaxToken{Kind: ast.KindIdentifier, Pos: defKwPos, End: defKwEnd},
	}
	mustQuery(&NodeRequest{Op: "type", Node: defaultKwRef})
	mustQuery(&NodeRequest{Op: "symbol", Node: defaultKwRef})
	mustQuery(&SymbolTypeRequest{ID: plainSymID, Node: defaultKwRef})

	// scanValidatedToken must reject mismatched QuestionToken, TemplateTail at EOF, and EqualsToken on non-*=.
	eofPos := positions.UTF8ToUTF16(len(sf.Text()))
	mustFailNonPoison(&NodeRequest{
		Op:   "type",
		Node: NodeRef{File: fileName, Index: 1, Token: &SyntaxToken{Kind: ast.KindTemplateTail, Pos: eofPos, End: eofPos}},
	})
	mustFailNonPoison(&NodeRequest{
		Op:   "type",
		Node: NodeRef{File: fileName, Index: 1, Token: &SyntaxToken{Kind: ast.KindQuestionToken, Pos: 0, End: 1}},
	})
	mustFailNonPoison(&NodeRequest{
		Op:   "type",
		Node: NodeRef{File: fileName, Index: 1, Token: &SyntaxToken{Kind: ast.KindEqualsToken, Pos: 0, End: 1}},
	})
	// Valid *= -> = re-scan via scanValidatedToken.
	mulAssignOffset := strings.Index(sf.Text(), "*=")
	if mulAssignOffset < 0 {
		t.Fatal("missing *= token in fixture")
	}
	if _, _, _, ok := scanValidatedToken(sf, ast.KindEqualsToken, mulAssignOffset, mulAssignOffset+2); ok {
		t.Fatal("expected *= re-scanned to = to have 1-byte token end, not 2")
	}
	if _, _, _, ok := scanValidatedToken(sf, ast.KindEqualsToken, mulAssignOffset, mulAssignOffset+1); !ok {
		t.Fatal("expected valid *= -> = re-scan to succeed")
	}

	// Canonical BigInt 0n matches source-code 0n literal; -0 number literal matches 0 literal.
	zeroBigIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return ast.IsIdentifier(n) && n.Text() == "zeroBig"
	})
	zeroNumIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
		return ast.IsIdentifier(n) && n.Text() == "zeroNum"
	})
	sourceZeroBigID := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: zeroBigIdx}}))
	apiZeroBigID := decodeHandlePacket(t, mustQuery(&BigIntLiteralRequest{Negative: true, Base10Value: "00"}))
	if sourceZeroBigID != apiZeroBigID {
		t.Fatalf("expected canonical 0n handle %d, got %d", sourceZeroBigID, apiZeroBigID)
	}
	mustFailNonPoison(&BigIntLiteralRequest{Base10Value: "abc"})

	sourceZeroNumID := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: fileName, Index: zeroNumIdx}}))
	negZero := 0.0
	negZero = -negZero
	apiZeroNumID := decodeHandlePacket(t, mustQuery(&NumberLiteralRequest{Value: negZero}))
	if sourceZeroNumID != apiZeroNumID {
		t.Fatalf("expected normalized 0 handle %d, got %d", sourceZeroNumID, apiZeroNumID)
	}

	// JSON "args": null must be rejected cleanly.
	var badQuery Query
	if err := json.Unmarshal([]byte(`{"generation":1,"op":"stringLiteralType","args":null}`), &badQuery); err == nil {
		t.Fatal("expected error unmarshaling Query with null args")
	}

	// Session must remain completely healthy after every off-contract query above.
	if session.poisoned.Load() {
		t.Fatal("session was unexpectedly poisoned")
	}
	mustQuery(&CheckerRequest{Op: "stringType"})
}

func TestTypeNodeNodeNextNilEnclosingAndSymbolStringInternalFlags(t *testing.T) {
	p, _, root := buildTestProgramWithOptions(t, &core.CompilerOptions{
		NoLib:            core.TSTrue,
		Strict:           core.TSTrue,
		Module:           core.ModuleKindNodeNext,
		ModuleResolution: core.ModuleResolutionKindNodeNext,
	}, map[string]string{
		"node_modules/pkg/package.json": `{"name":"pkg","type":"module","types":"index.d.ts"}`,
		"node_modules/pkg/index.d.ts":   "export interface PkgType { id: number; }\n",
		"a.ts":                          "export const key = 'k' as const;\nexport const obj = { [key]: 1 };\n",
		"b.ts":                          "import type { PkgType } from 'pkg';\nimport { obj } from './a.js';\nexport declare const p: PkgType;\nexport const ref = obj;\n",
	}, []string{"a.ts", "b.ts"})

	fileB := tspath.ResolvePath(root, "b.ts")
	sfB := p.GetSourceFile(fileB)
	session, err := New(t.Context(), p, p.SourceFiles())
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	desc, err := session.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{Generation: desc.Generation}

	// typeNode with native == nil under NodeNext for a node_modules symbol must not nil-deref contextFile.
	pIdx := findFirstNodeIndex(t, sfB, func(n *ast.Node) bool {
		return ast.IsIdentifier(n) && n.Text() == "p"
	})
	pkt, err := session.Query(t.Context(), Query{
		Scope:   scope,
		Request: &NodeRequest{Op: "type", Node: NodeRef{File: fileB, Index: pIdx}},
	})
	if err != nil {
		t.Fatalf("query p type: %v", err)
	}
	pkgTypeID := decodeHandlePacket(t, pkt)
	if _, err := session.Query(t.Context(), Query{
		Scope:   scope,
		Request: &PrintRequest{Op: "typeNode", ID: pkgTypeID},
	}); err != nil {
		t.Fatalf("typeNode with nil enclosing under NodeNext failed: %v", err)
	}

	// symbolString with @internal SymbolFormatFlagsWriteComputedProps (0x14) across files must not hit printer assert.
	refIdx := findFirstNodeIndex(t, sfB, func(n *ast.Node) bool {
		return ast.IsIdentifier(n) && n.Text() == "ref"
	})
	refTypePkt, err := session.Query(t.Context(), Query{
		Scope:   scope,
		Request: &NodeRequest{Op: "type", Node: NodeRef{File: fileB, Index: refIdx}},
	})
	if err != nil {
		t.Fatalf("query ref type: %v", err)
	}
	propPkt, err := session.Query(t.Context(), Query{
		Scope:   scope,
		Request: &PropertyRequest{Op: "property", ID: decodeHandlePacket(t, refTypePkt), Name: "k"},
	})
	if err != nil {
		t.Fatalf("query computed property symbol: %v", err)
	}
	propSymID := decodeHandlePacket(t, propPkt)
	internalFlags := uint32(0x14)
	if _, err := session.Query(t.Context(), Query{
		Scope: scope,
		Request: &PrintRequest{
			Op:    "symbolString",
			ID:    propSymID,
			Node:  &NodeRef{File: fileB, Index: 1},
			Flags: &internalFlags,
		},
	}); err != nil {
		t.Fatalf("symbolString with internal flags failed: %v", err)
	}
	if session.poisoned.Load() {
		t.Fatal("session was unexpectedly poisoned")
	}
}

func TestSessionCanceledCheckerReturnsErrClosed(t *testing.T) {
	p, _, root := buildTestProgram(t, map[string]string{
		"input.ts": "export const value = 1;\n",
	}, []string{"input.ts"})
	fileName := tspath.ResolvePath(root, "input.ts")
	sf := p.GetSourceFile(fileName)
	session, err := New(t.Context(), p, []*ast.SourceFile{sf})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	desc, err := session.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{Generation: desc.Generation}

	// Bind s.checker with a normal query.
	if _, err := session.Query(t.Context(), Query{
		Scope:   scope,
		Request: &CheckerRequest{Op: "stringType"},
	}); err != nil {
		t.Fatalf("initial query failed: %v", err)
	}

	// Cancel the underlying checker via a canceled diagnostics call.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	c, release := p.TypeCheckerForFileExclusive(t.Context(), sf)
	_ = c.GetSuggestionDiagnostics(canceledCtx, sf)
	release()

	// Next QueryBatch must observe c.WasCanceled() and return ErrClosed (not panic).
	_, err = session.Query(t.Context(), Query{
		Scope:   scope,
		Request: &NodeRequest{Op: "suggestionDiagnostics", Node: NodeRef{File: fileName, Index: 1}},
	})
	if !errors.Is(err, ErrClosed) {
		t.Fatalf("expected ErrClosed on canceled checker, got %v", err)
	}
}

func TestDescriptorCompilerOptionsPathsAndDeclarationModuleFormats(t *testing.T) {
	var paths collections.OrderedMap[string, []string]
	paths.Set("@z/*", []string{"src/z/*"})
	paths.Set("@a/*", []string{"src/a/*", "fallback/a/*"})
	p, _, root := buildTestProgramWithOptions(t, &core.CompilerOptions{
		NoLib:            core.TSTrue,
		Strict:           core.TSTrue,
		Module:           core.ModuleKindESNext,
		ModuleResolution: core.ModuleResolutionKindBundler,
		Paths:            &paths,
	}, map[string]string{
		"entry.ts":                 "export const x = 1;\n",
		"types.d.mts":              "export declare const m: number;\n",
		"types.d.cts":              "export declare const c: number;\n",
		"NODE_MODULES/file.ts":     "export const upper = 1;\n",
		"node_modules/pkg/file.ts": "export const lower = 1;\n",
	}, []string{"entry.ts", "types.d.mts", "types.d.cts", "NODE_MODULES/file.ts", "node_modules/pkg/file.ts"})

	session, err := New(t.Context(), p, p.SourceFiles())
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	desc, err := session.Descriptor()
	if err != nil {
		t.Fatal(err)
	}

	// Verify paths is serialized with entries AND preserves insertion key order (@z/* before @a/*).
	rawOpts := string(desc.CompilerOptions)
	zPos := strings.Index(rawOpts, `"@z/*"`)
	aPos := strings.Index(rawOpts, `"@a/*"`)
	if zPos < 0 || aPos < 0 || zPos > aPos {
		t.Fatalf("expected ordered paths in CompilerOptions JSON, got: %s", rawOpts)
	}
	var parsed struct {
		Paths map[string][]string `json:"paths"`
	}
	if err := json.Unmarshal(desc.CompilerOptions, &parsed); err != nil {
		t.Fatalf("unmarshal CompilerOptions: %v", err)
	}
	if len(parsed.Paths["@a/*"]) != 2 || parsed.Paths["@a/*"][0] != "src/a/*" {
		t.Fatalf("unexpected decoded paths: %#v", parsed.Paths)
	}

	// Verify .d.mts and .d.cts receive ImpliedNodeFormat under bundler resolution,
	// and /node_modules/ matching is case-sensitive (matching TypeScript).
	dmtsFile := tspath.ResolvePath(root, "types.d.mts")
	dctsFile := tspath.ResolvePath(root, "types.d.cts")
	upperNMFile := tspath.ResolvePath(root, "NODE_MODULES/file.ts")
	lowerNMFile := tspath.ResolvePath(root, "node_modules/pkg/file.ts")
	formats := map[string]core.ResolutionMode{}
	for _, src := range desc.Sources {
		formats[src.FileName] = src.ImpliedNodeFormat
	}
	if formats[dmtsFile] != core.ModuleKindESNext {
		t.Fatalf("expected .d.mts ImpliedNodeFormat=%v, got %v", core.ModuleKindESNext, formats[dmtsFile])
	}
	if formats[dctsFile] != core.ModuleKindCommonJS {
		t.Fatalf("expected .d.cts ImpliedNodeFormat=%v, got %v", core.ModuleKindCommonJS, formats[dctsFile])
	}
	if formats[upperNMFile] != core.ResolutionModeNone {
		t.Fatalf("expected NODE_MODULES/file.ts ImpliedNodeFormat=None, got %v", formats[upperNMFile])
	}
	if formats[lowerNMFile] != core.ModuleKindCommonJS {
		t.Fatalf("expected node_modules/pkg/file.ts ImpliedNodeFormat=%v, got %v", core.ModuleKindCommonJS, formats[lowerNMFile])
	}
}

func TestSyntheticDefaultAliasResolution(t *testing.T) {
	p, _, root := buildTestProgramWithOptions(t, &core.CompilerOptions{
		NoLib:             core.TSTrue,
		Strict:            core.TSTrue,
		Target:            core.ScriptTargetES2022,
		Module:            core.ModuleKindESNext,
		ModuleResolution:  core.ModuleResolutionKindBundler,
		ResolveJsonModule: core.TSTrue,
	}, map[string]string{
		"common.cts": "function marker() {}\nexport = marker;\n",
		"data.json":  `{"ok": true}` + "\n",
		"entry.ts": `declare global {
	interface PromiseLike<T> { then<R = T>(onfulfilled?: ((v: T) => R | PromiseLike<R>) | null): PromiseLike<R>; }
	interface Promise<T> extends PromiseLike<T> {}
}
export async function load() {
	const cjsMod = await import('./common.cjs');
	const jsonMod = await import('./data.json');
	return [cjsMod, jsonMod];
}
`,
	}, []string{"entry.ts", "common.cts"})
	entryFile := tspath.ResolvePath(root, "entry.ts")
	sf := p.GetSourceFile(entryFile)
	session, err := New(t.Context(), p, []*ast.SourceFile{sf})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	desc, err := session.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{Generation: desc.Generation}
	mustQuery := func(req Request) []byte {
		t.Helper()
		pkt, err := session.Query(t.Context(), Query{Scope: scope, Request: req})
		if err != nil {
			t.Fatalf("query %q failed: %v", req.operation(), err)
		}
		return pkt
	}
	for _, tc := range []struct {
		varName  string
		wantName string
	}{
		{"cjsMod", "marker"},
		{"jsonMod", "export="},
	} {
		declIdx := findFirstNodeIndex(t, sf, func(n *ast.Node) bool {
			return ast.IsVariableDeclaration(n) && n.Name() != nil && ast.IsIdentifier(n.Name()) && n.Name().Text() == tc.varName
		})
		modTypeID := decodeHandlePacket(t, mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: entryFile, Index: declIdx}}))
		defSymID := decodeHandlePacket(t, mustQuery(&PropertyRequest{Op: "property", ID: modTypeID, Name: "default"}))
		if defSymID == 0 {
			t.Fatalf("%s: expected default property symbol", tc.varName)
		}
		aliasedID := decodeHandlePacket(t, mustQuery(&SymbolRequest{Op: "aliasedSymbol", ID: defSymID}))
		if aliasedID == 0 {
			t.Fatalf("%s: expected non-zero aliasedSymbol for synthetic default alias", tc.varName)
		}
		rec := mustQuery(&SymbolRequest{Op: "symbolRecord", ID: aliasedID})
		if got := readUTF16(t, rec, readU32(rec, 8)); got != tc.wantName {
			t.Fatalf("%s: got aliased symbol name %q, want %q", tc.varName, got, tc.wantName)
		}
		if _, err := session.Query(t.Context(), Query{Scope: scope, Request: &SymbolRequest{Op: "immediateAliasedSymbol", ID: defSymID}}); err == nil || errors.Is(err, ErrPoisoned) {
			t.Fatalf("%s: expected non-poisoning error from immediateAliasedSymbol on synthetic default alias, got %v", tc.varName, err)
		}
	}
}

func TestExtraSourceRejectedForSemanticQueries(t *testing.T) {
	p, _, root := buildTestProgram(t, map[string]string{
		"input.ts": "export const x = 1;\n",
	}, []string{"input.ts"})
	fileName := tspath.ResolvePath(root, "input.ts")
	sf := p.GetSourceFile(fileName)
	session, err := New(t.Context(), p, []*ast.SourceFile{sf})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	desc, err := session.Descriptor()
	if err != nil {
		t.Fatal(err)
	}

	// Register a synthetic extraSource (like tsconfig.json) outside Program.
	tsconfigPath := tspath.ResolvePath(root, "tsconfig.json")
	tsconfigSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: tspath.RootedFilePathFromAbsolute(tsconfigPath),
		PathKey:  tspath.PathKey(strings.ToLower(tsconfigPath)),
	}, `{"compilerOptions":{}}`, core.ScriptKindJSON)
	session.recordExtraSource(tsconfigSF)

	// Semantic queries against extraSource must fail cleanly without poisoning.
	for _, op := range []Operation{"type", "suggestionDiagnostics"} {
		_, err := session.Query(t.Context(), Query{
			Scope:   Scope{Generation: desc.Generation},
			Request: &NodeRequest{Op: op, Node: NodeRef{File: tsconfigPath, Index: 1}},
		})
		if err == nil || errors.Is(err, ErrPoisoned) {
			t.Fatalf("expected non-poisoning error for %q on extraSource, got %v", op, err)
		}
	}
	// Session remains healthy.
	if _, err := session.Query(t.Context(), Query{
		Scope:   Scope{Generation: desc.Generation},
		Request: &CheckerRequest{Op: "stringType"},
	}); err != nil {
		t.Fatalf("session unhealthy after extraSource rejection: %v", err)
	}
}

func TestDescriptorAndSourceLanguageVersion(t *testing.T) {
	t.Run("typed session projects GetEmitScriptTarget and JSON source override", func(t *testing.T) {
		const root = "/type-service-language-version"
		overlay := map[string]string{
			tspath.ResolvePath(root, "input.ts"):  "import data from './data.json';\nexport const x = data;\n",
			tspath.ResolvePath(root, "data.json"): `{"ok":true}`,
		}
		fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
		raw, err := hostfs.CreateProgramFromOptions(
			false,
			&core.CompilerOptions{
				NoLib:             core.TSTrue,
				Target:            core.ScriptTargetES2022,
				Module:            core.ModuleKindESNext,
				ResolveJsonModule: core.TSTrue,
			},
			[]string{tspath.ResolvePath(root, "input.ts")},
			hostfs.CreateCompilerHost(root, fs),
		)
		if err != nil {
			t.Fatal(err)
		}
		p := program.NewFromCompiler(raw)
		tsFile := p.GetSourceFile(tspath.ResolvePath(root, "input.ts"))
		if tsFile == nil {
			t.Fatal("input.ts missing")
		}
		session, err := New(t.Context(), p, []*ast.SourceFile{tsFile})
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		desc, err := session.Descriptor()
		if err != nil {
			t.Fatal(err)
		}
		if desc.LanguageVersion != core.ScriptTargetES2022 {
			t.Fatalf("Descriptor.LanguageVersion = %d, want %d", desc.LanguageVersion, core.ScriptTargetES2022)
		}
		var sawTS, sawJSON bool
		for _, src := range desc.Sources {
			switch {
			case strings.HasSuffix(src.FileName, "/input.ts"):
				sawTS = true
				if src.LanguageVersion != core.ScriptTargetNone {
					t.Fatalf("TS source LanguageVersion = %d, want 0 (inherit descriptor)", src.LanguageVersion)
				}
			case strings.HasSuffix(src.FileName, "/data.json"):
				sawJSON = true
				if src.LanguageVersion != core.ScriptTargetES2015 {
					t.Fatalf("JSON source LanguageVersion = %d, want %d", src.LanguageVersion, core.ScriptTargetES2015)
				}
			}
		}
		if !sawTS || !sawJSON {
			t.Fatalf("expected both TS and JSON sources (sawTS=%v sawJSON=%v)", sawTS, sawJSON)
		}
	})

	t.Run("omitted target defaults to LatestStandard for typed and Latest for syntax-only", func(t *testing.T) {
		p, _, root := buildTestProgram(t, map[string]string{
			"input.ts": "export const x = 1;\n",
		}, []string{"input.ts"})
		tsFile := p.GetSourceFile(tspath.ResolvePath(root, "input.ts"))
		typed, err := New(t.Context(), p, []*ast.SourceFile{tsFile})
		if err != nil {
			t.Fatal(err)
		}
		defer typed.Close()
		typedDesc, err := typed.Descriptor()
		if err != nil {
			t.Fatal(err)
		}
		if typedDesc.LanguageVersion != core.ScriptTargetLatestStandard {
			t.Fatalf("typed Descriptor.LanguageVersion = %d, want %d", typedDesc.LanguageVersion, core.ScriptTargetLatestStandard)
		}

		syntax, err := NewSyntaxOnly(t.Context(), p, []*ast.SourceFile{tsFile})
		if err != nil {
			t.Fatal(err)
		}
		defer syntax.Close()
		syntaxDesc, err := syntax.Descriptor()
		if err != nil {
			t.Fatal(err)
		}
		if syntaxDesc.LanguageVersion != core.ScriptTargetLatest {
			t.Fatalf("syntax-only Descriptor.LanguageVersion = %d, want %d", syntaxDesc.LanguageVersion, core.ScriptTargetLatest)
		}
	})
}

func unwrapPrimaryPacket(t *testing.T, pkt []byte) []byte {
	t.Helper()
	if len(pkt) >= 12 && string(pkt[:4]) == "RTB1" {
		primaryLen := readU32(pkt, 4)
		numRecords := readU32(pkt, 8)
		primaryStart := 12 + numRecords*16
		return pkt[primaryStart : primaryStart+primaryLen]
	}
	return pkt
}

func TestTS6CompilerAPIsNullableNonOptionalSymbolParentAndDeclarationSymbol(t *testing.T) {
	tsSource := `
export type TStr = string;
export type TNull = null;
export type TUndef = undefined;
export type TVoid = void;
export type TNever = never;
export type TAny = any;
export type TUnknown = unknown;
export type TStrNull = string | null;
export type TStrUndef = string | undefined;
export interface Box {
  req: { leaf: number };
  nullableReq: { leaf: number } | null;
  nested?: { leaf: number };
}
export function chain<T, U extends string | null>(b: Box | undefined, t: T, u: U) {
  const reqLeaf = b?.req.leaf;
  const nullableReqLeaf = b?.nullableReq.leaf;
  const localVal = b?.nested?.leaf;
  return { reqLeaf, nullableReqLeaf, localVal, t, u };
}
/** @typedef {{ tsOnly: number }} UnboundTsTypedef */
export const afterTsJsDoc = 1;
export class Widget {
  prop = 1;
  method() {}
}
export enum Color {
  Red = 1,
}
export namespace Outer {
  export interface Inner {
    flag: boolean;
  }
}
`
	jsSource := `
/** @typedef {{ a: number }} JsObj */
/**
 * @typedef {Object} ObjTypedef
 * @property {string} label
 */
/**
 * @typedef {Object[]} ArrTypedef
 * @property {number} x
 */
/**
 * @callback JsCb
 * @param {string} p
 * @returns {void}
 */
/** @overload @param {number} x @returns {number} */
/** @overload @param {string} x @returns {string} */
export function overloaded(x) {
  return x;
}
/**
 * @returns {{ ok: boolean }}
 */
export function retDoc(/** doc */ a) {
  return { ok: Boolean(a) };
}
`
	p, _, root := buildTestProgram(t, map[string]string{
		"input.ts":  tsSource,
		"script.ts": "const scriptLocal = 1;\n",
		"doc.js":    jsSource,
	}, []string{"input.ts", "script.ts", "doc.js"})

	tsFile := tspath.ResolvePath(root, "input.ts")
	scriptFile := tspath.ResolvePath(root, "script.ts")
	jsFile := tspath.ResolvePath(root, "doc.js")
	tsSF := p.GetSourceFile(tsFile)
	scriptSF := p.GetSourceFile(scriptFile)
	jsSF := p.GetSourceFile(jsFile)

	session, err := New(t.Context(), p, []*ast.SourceFile{tsSF, scriptSF, jsSF})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	desc, err := session.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{Generation: desc.Generation}

	mustQuery := func(req Request) []byte {
		t.Helper()
		pkt, err := session.Query(t.Context(), Query{Scope: scope, Request: req})
		if err != nil {
			t.Fatalf("query %q failed: %v", req.operation(), err)
		}
		return pkt
	}
	findNode := func(sf *ast.SourceFile, pred func(*ast.Node) bool) uint32 {
		t.Helper()
		table := encoder.GetNodeIndexTable(sf)
		for i, n := range table.Nodes {
			if n != nil && pred(n) {
				return uint32(i)
			}
		}
		t.Fatalf("node not found in %s", sf.FileName())
		return 0
	}
	readHandle := func(pkt []byte) uint32 {
		t.Helper()
		p := unwrapPrimaryPacket(t, pkt)
		if readU32(p, 4)&0x7fffffff != packetHandle {
			t.Fatalf("expected packetHandle, got %d", readU32(p, 4))
		}
		return readU32(p, 8)
	}
	readBool := func(pkt []byte) bool {
		t.Helper()
		p := unwrapPrimaryPacket(t, pkt)
		if readU32(p, 4)&0x7fffffff != packetBoolean {
			t.Fatalf("expected packetBoolean, got %d", readU32(p, 4))
		}
		return readU32(p, 8) != 0
	}

	// 1. isNullable across primitives, unions, special types, and constrained/unconstrained generics.
	aliasNullable := map[string]bool{
		"TStr":      false,
		"TNull":     true,
		"TUndef":    true,
		"TVoid":     false,
		"TNever":    false,
		"TAny":      false,
		"TUnknown":  false,
		"TStrNull":  true,
		"TStrUndef": true,
	}
	for name, want := range aliasNullable {
		idx := findNode(tsSF, func(n *ast.Node) bool {
			return n.Kind == ast.KindTypeAliasDeclaration && n.Name() != nil && n.Name().Text() == name
		})
		typeID := readHandle(mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: tsFile, Index: idx}}))
		got := readBool(mustQuery(&TypeRequest{Op: "isNullable", ID: typeID}))
		if got != want {
			t.Fatalf("isNullable(%s) = %v, want %v", name, got, want)
		}
	}
	tParamIdx := findNode(tsSF, func(n *ast.Node) bool {
		return n.Kind == ast.KindParameter && n.Name() != nil && n.Name().Text() == "t"
	})
	uParamIdx := findNode(tsSF, func(n *ast.Node) bool {
		return n.Kind == ast.KindParameter && n.Name() != nil && n.Name().Text() == "u"
	})
	tTypeID := readHandle(mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: tsFile, Index: tParamIdx}}))
	uTypeID := readHandle(mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: tsFile, Index: uParamIdx}}))
	if readBool(mustQuery(&TypeRequest{Op: "isNullable", ID: tTypeID})) {
		t.Fatal("unconstrained type parameter T must not be nullable")
	}
	if !readBool(mustQuery(&TypeRequest{Op: "isNullable", ID: uTypeID})) {
		t.Fatal("type parameter U extends string | null must be nullable")
	}

	// 2. nonOptional strips optional marker from intermediate optional chain `b?.req` inside `b?.req.leaf`
	// (where `req` itself is non-optional) and leaves outermost `b?.req.leaf` unchanged, bundling typeRecord.
	innerChainIdx := findNode(tsSF, func(n *ast.Node) bool {
		return n.Kind == ast.KindPropertyAccessExpression &&
			n.Name() != nil && n.Name().Text() == "req" &&
			n.Parent != nil && n.Parent.Kind == ast.KindPropertyAccessExpression
	})
	outerChainIdx := findNode(tsSF, func(n *ast.Node) bool {
		return n.Kind == ast.KindPropertyAccessExpression &&
			n.Name() != nil && n.Name().Text() == "leaf" &&
			n.Expression() != nil && n.Expression().Kind == ast.KindPropertyAccessExpression &&
			n.Expression().Name() != nil && n.Expression().Name().Text() == "req"
	})
	innerChainTypeID := readHandle(mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: tsFile, Index: innerChainIdx}}))
	outerChainTypeID := readHandle(mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: tsFile, Index: outerChainIdx}}))
	if !readBool(mustQuery(&TypeRequest{Op: "isNullable", ID: innerChainTypeID})) {
		t.Fatal("expected intermediate optional chain b?.req to be nullable")
	}
	nonOptPkt := mustQuery(&TypeRequest{Op: "nonOptional", ID: innerChainTypeID})
	nonOptTypeID := readHandle(nonOptPkt)
	if nonOptTypeID == 0 || nonOptTypeID == innerChainTypeID {
		t.Fatalf("expected nonOptional to strip optional marker from intermediate optional chain: before=%d after=%d", innerChainTypeID, nonOptTypeID)
	}
	if readBool(mustQuery(&TypeRequest{Op: "isNullable", ID: nonOptTypeID})) {
		t.Fatal("expected nonOptional(b?.req) to no longer be nullable")
	}
	// Verify directRecords bundled the returned typeRecord (RTB1 header with >= 1 record).
	if string(nonOptPkt[:4]) != "RTB1" || readU32(nonOptPkt, 8) < 1 {
		t.Fatalf("expected nonOptional reply to bundle direct typeRecord")
	}
	if got := readHandle(mustQuery(&TypeRequest{Op: "nonOptional", ID: outerChainTypeID})); got != outerChainTypeID {
		t.Fatalf("expected nonOptional on outermost optional chain to stay unchanged: before=%d after=%d", outerChainTypeID, got)
	}
	// Distinguish nonOptional from nonNullable: b?.nullableReq (where nullableReq: { leaf: number } | null)
	// strips optionalType marker (nonOpt != before) while remaining nullable (null stays).
	nullableReqIdx := findNode(tsSF, func(n *ast.Node) bool {
		return n.Kind == ast.KindPropertyAccessExpression &&
			n.Name() != nil && n.Name().Text() == "nullableReq" &&
			n.Parent != nil && n.Parent.Kind == ast.KindPropertyAccessExpression
	})
	nullableReqTypeID := readHandle(mustQuery(&NodeRequest{Op: "type", Node: NodeRef{File: tsFile, Index: nullableReqIdx}}))
	nullableReqNonOptID := readHandle(mustQuery(&TypeRequest{Op: "nonOptional", ID: nullableReqTypeID}))
	nullableReqNonNullID := readHandle(mustQuery(&TypeRequest{Op: "nonNullable", ID: nullableReqTypeID}))
	if nullableReqNonOptID == nullableReqTypeID {
		t.Fatal("expected nonOptional to strip optional marker from b?.nullableReq")
	}
	if !readBool(mustQuery(&TypeRequest{Op: "isNullable", ID: nullableReqNonOptID})) {
		t.Fatal("expected nonOptional(b?.nullableReq) to remain nullable due to | null")
	}
	if readBool(mustQuery(&TypeRequest{Op: "isNullable", ID: nullableReqNonNullID})) {
		t.Fatal("expected nonNullable(b?.nullableReq) to no longer be nullable")
	}

	// 3. SymbolFact.Parent across class/interface/enum/namespace/module members and locals.
	widgetClsIdx := findNode(tsSF, func(n *ast.Node) bool { return n.Kind == ast.KindClassDeclaration })
	widgetMethodIdx := findNode(tsSF, func(n *ast.Node) bool { return n.Kind == ast.KindMethodDeclaration })
	enumDeclIdx := findNode(tsSF, func(n *ast.Node) bool { return n.Kind == ast.KindEnumDeclaration })
	enumMemberIdx := findNode(tsSF, func(n *ast.Node) bool { return n.Kind == ast.KindEnumMember })
	nsDeclIdx := findNode(tsSF, func(n *ast.Node) bool { return n.Kind == ast.KindModuleDeclaration })
	innerIfaceIdx := findNode(tsSF, func(n *ast.Node) bool {
		return n.Kind == ast.KindInterfaceDeclaration && n.Name() != nil && n.Name().Text() == "Inner"
	})
	localVarIdx := findNode(tsSF, func(n *ast.Node) bool {
		return n.Kind == ast.KindVariableDeclaration && n.Name() != nil && n.Name().Text() == "localVal"
	})

	modSymID := readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: tsFile, Index: 1}}))
	scriptModSymID := readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: scriptFile, Index: 1}}))
	if modSymID == 0 {
		t.Fatal("expected non-zero declarationSymbol for module SourceFile")
	}
	if scriptModSymID != 0 {
		t.Fatalf("expected 0 declarationSymbol for non-module script SourceFile, got %d", scriptModSymID)
	}

	parentOf := func(symID uint32) uint32 {
		t.Helper()
		rec := unwrapPrimaryPacket(t, mustQuery(&SymbolRequest{Op: "symbolRecord", ID: symID}))
		return readU32(rec, 32)
	}

	// Resolve parent handle via symbolRecord WITHOUT pre-querying declarationSymbol on parent.
	flagPropIdx := findNode(tsSF, func(n *ast.Node) bool {
		return n.Kind == ast.KindPropertySignature && n.Name() != nil && n.Name().Text() == "flag"
	})
	flagPropSymID := readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: tsFile, Index: flagPropIdx}}))
	flagParentID := parentOf(flagPropSymID)
	if flagParentID == 0 {
		t.Fatal("expected non-zero parent ID for Outer.Inner.flag")
	}
	flagParentRec := unwrapPrimaryPacket(t, mustQuery(&SymbolRequest{Op: "symbolRecord", ID: flagParentID}))
	if got := readUTF16(t, flagParentRec, readU32(flagParentRec, 8)); got != "Inner" {
		t.Fatalf("Outer.Inner.flag parent name=%q, want Inner", got)
	}

	clsSymID := readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: tsFile, Index: widgetClsIdx}}))
	methodSymID := readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: tsFile, Index: widgetMethodIdx}}))
	enumSymID := readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: tsFile, Index: enumDeclIdx}}))
	enumMemberSymID := readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: tsFile, Index: enumMemberIdx}}))
	nsSymID := readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: tsFile, Index: nsDeclIdx}}))
	innerIfaceSymID := readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: tsFile, Index: innerIfaceIdx}}))
	localVarSymID := readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: tsFile, Index: localVarIdx}}))

	if got := parentOf(methodSymID); got != clsSymID {
		t.Fatalf("Widget.method parent=%d, want Widget=%d", got, clsSymID)
	}
	if got := parentOf(clsSymID); got != modSymID {
		t.Fatalf("export class Widget parent=%d, want module=%d", got, modSymID)
	}
	if got := parentOf(enumMemberSymID); got != enumSymID {
		t.Fatalf("Color.Red parent=%d, want Color=%d", got, enumSymID)
	}
	if got := parentOf(innerIfaceSymID); got != nsSymID {
		t.Fatalf("Outer.Inner parent=%d, want Outer=%d", got, nsSymID)
	}
	if got := parentOf(localVarSymID); got != 0 {
		t.Fatalf("local variable parent=%d, want 0", got)
	}

	// 4. declarationSymbol for JSDoc @typedef (plain, Object, Object[]), @property, @callback, @param,
	// @overload JSDocSignature, DeepCloneReparse after JSDoc, unbound TS JSDoc, and ephemeral tokens.
	typedefIdx := findNode(jsSF, func(n *ast.Node) bool {
		return n.Kind == ast.KindJSDocTypedefTag && n.Name() != nil && n.Name().Text() == "JsObj"
	})
	objTypeLitIdx := findNode(jsSF, func(n *ast.Node) bool {
		return n.Kind == ast.KindJSDocTypeLiteral && !n.AsJSDocTypeLiteral().IsArrayType
	})
	arrTypeLitIdx := findNode(jsSF, func(n *ast.Node) bool {
		return n.Kind == ast.KindJSDocTypeLiteral && n.AsJSDocTypeLiteral().IsArrayType
	})
	propTagIdx := findNode(jsSF, func(n *ast.Node) bool {
		return n.Kind == ast.KindJSDocPropertyTag && n.Name() != nil && n.Name().Text() == "label"
	})
	callbackIdx := findNode(jsSF, func(n *ast.Node) bool { return n.Kind == ast.KindJSDocCallbackTag })
	cbParamTagIdx := findNode(jsSF, func(n *ast.Node) bool {
		return n.Kind == ast.KindJSDocParameterTag && n.Name() != nil && n.Name().Text() == "p"
	})
	overloadSigIdx := findNode(jsSF, func(n *ast.Node) bool {
		return n.Kind == ast.KindJSDocSignature && n.Parent != nil && n.Parent.Kind == ast.KindJSDocOverloadTag
	})
	if readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: jsFile, Index: typedefIdx}})) == 0 {
		t.Fatal("expected non-zero declarationSymbol for JSDoc @typedef")
	}
	if readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: jsFile, Index: objTypeLitIdx}})) == 0 {
		t.Fatal("expected non-zero declarationSymbol for JSDocTypeLiteral (Object)")
	}
	arrLitSymID := readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: jsFile, Index: arrTypeLitIdx}}))
	if arrLitSymID == 0 {
		t.Fatal("expected non-zero declarationSymbol for array JSDocTypeLiteral (@typedef {Object[]})")
	}
	arrLitRec := unwrapPrimaryPacket(t, mustQuery(&SymbolRequest{Op: "symbolRecord", ID: arrLitSymID}))
	if got := readUTF16(t, arrLitRec, readU32(arrLitRec, 8)); got != "__type" {
		t.Fatalf("array JSDocTypeLiteral symbol name=%q, want __type", got)
	}
	if readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: jsFile, Index: propTagIdx}})) == 0 {
		t.Fatal("expected non-zero declarationSymbol for JSDocPropertyTag")
	}
	if readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: jsFile, Index: callbackIdx}})) == 0 {
		t.Fatal("expected non-zero declarationSymbol for JSDoc @callback")
	}
	if readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: jsFile, Index: cbParamTagIdx}})) == 0 {
		t.Fatal("expected non-zero declarationSymbol for JSDocParameterTag inside @callback")
	}
	if overloadSigSymID := readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: jsFile, Index: overloadSigIdx}})); overloadSigSymID != 0 {
		t.Fatalf("expected 0 declarationSymbol for @overload JSDocSignature, got %d", overloadSigSymID)
	}

	// DeepCloneReparse after parameter JSDoc (`@returns {{ ok: boolean }}` + `/** doc */ a`):
	// symbolRecord.Declarations must map back to the authored JSDoc PropertySignature, not the hidden reparsed clone.
	authoredOkIdx := findNode(jsSF, func(n *ast.Node) bool {
		return n.Kind == ast.KindPropertySignature && n.Flags&ast.NodeFlagsReparsed == 0 &&
			n.Name() != nil && n.Name().Text() == "ok" && n.Parent != nil && n.Parent.Flags&ast.NodeFlagsReparsed == 0
	})
	okSymID := readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: jsFile, Index: authoredOkIdx}}))
	if okSymID == 0 {
		t.Fatal("expected non-zero declarationSymbol for authored @returns property `ok`")
	}
	okSymRec := unwrapPrimaryPacket(t, mustQuery(&SymbolRequest{Op: "symbolRecord", ID: okSymID}))
	declListAt := readU32(okSymRec, 20)
	if declListAt == 0 || readU32(okSymRec, declListAt) != 1 {
		t.Fatalf("expected 1 declaration for ok symbol, offset=%d", declListAt)
	}
	if gotIdx := readU32(okSymRec, declListAt+4+4); gotIdx != authoredOkIdx {
		t.Fatalf("expected ok symbol declaration index %d (authored JSDoc), got %d (reparsed clone)", authoredOkIdx, gotIdx)
	}

	// Unbound JSDoc in .ts file and ephemeral Token != nil must return 0 without error.
	tsTypedefIdx := findNode(tsSF, func(n *ast.Node) bool { return n.Kind == ast.KindJSDocTypedefTag })
	if got := readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: tsFile, Index: tsTypedefIdx}})); got != 0 {
		t.Fatalf("expected 0 declarationSymbol for unbound JSDoc in .ts file, got %d", got)
	}
	positions := tsSF.GetPositionMap()
	clsNode := encoder.GetNodeIndexTable(tsSF).Nodes[widgetClsIdx]
	tokRef := NodeRef{
		File:  tsFile,
		Index: widgetClsIdx,
		Token: &SyntaxToken{
			Kind: ast.KindClassKeyword,
			Pos:  positions.UTF8ToUTF16(clsNode.Pos()),
			End:  positions.UTF8ToUTF16(clsNode.Pos() + len("class")),
		},
	}
	// Resolve a valid keyword range from source text for ephemeral token test.
	if kwOffset := strings.Index(tsSF.Text()[clsNode.Pos():clsNode.End()], "class"); kwOffset >= 0 {
		tokRef.Token.Pos = positions.UTF8ToUTF16(clsNode.Pos() + kwOffset)
		tokRef.Token.End = positions.UTF8ToUTF16(clsNode.Pos() + kwOffset + len("class"))
		if got := readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: tokRef})); got != 0 {
			t.Fatalf("expected 0 declarationSymbol for ephemeral token, got %d", got)
		}
	}

	// 5. strictNullChecks: false and exactOptionalPropertyTypes: true modes for isNullable & nonOptional.
	const optRoot = "/type-service-opt-modes"
	optFile := tspath.ResolvePath(optRoot, "opt.ts")
	optSource := `
export type TStrNull = string | null;
export type TNull = null;
export interface ExactBox { req: { leaf: number }; opt?: { leaf: number }; }
export function check(b: ExactBox | undefined) {
  const a = b?.req.leaf;
  const c = b?.opt?.leaf;
  return [a, c];
}
`
	for _, tc := range []struct {
		name                      string
		strictNullChecks          core.Tristate
		exactOptionalPropertyType core.Tristate
		wantStrNullNullable       bool
		wantChainChanges          bool
	}{
		{"strictNullChecks=false", core.TSFalse, core.TSFalse, false, false},
		{"exactOptionalPropertyTypes=true", core.TSTrue, core.TSTrue, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{optFile: optSource})
			raw, err := hostfs.CreateProgramFromOptions(
				false,
				&core.CompilerOptions{
					NoLib:                      core.TSTrue,
					StrictNullChecks:           tc.strictNullChecks,
					ExactOptionalPropertyTypes: tc.exactOptionalPropertyType,
					Module:                     core.ModuleKindESNext,
				},
				[]string{optFile},
				hostfs.CreateCompilerHost(optRoot, fs),
			)
			if err != nil {
				t.Fatal(err)
			}
			modeProg := program.NewFromCompiler(raw)
			modeSF := modeProg.GetSourceFile(optFile)
			modeSession, err := New(t.Context(), modeProg, []*ast.SourceFile{modeSF})
			if err != nil {
				t.Fatal(err)
			}
			defer modeSession.Close()
			modeDesc, err := modeSession.Descriptor()
			if err != nil {
				t.Fatal(err)
			}
			modeScope := Scope{Generation: modeDesc.Generation}
			q := func(req Request) []byte {
				t.Helper()
				pkt, err := modeSession.Query(t.Context(), Query{Scope: modeScope, Request: req})
				if err != nil {
					t.Fatalf("query %q failed: %v", req.operation(), err)
				}
				return pkt
			}
			strNullIdx := findNode(modeSF, func(n *ast.Node) bool {
				return n.Kind == ast.KindTypeAliasDeclaration && n.Name() != nil && n.Name().Text() == "TStrNull"
			})
			strNullID := readHandle(q(&NodeRequest{Op: "type", Node: NodeRef{File: optFile, Index: strNullIdx}}))
			if got := readBool(q(&TypeRequest{Op: "isNullable", ID: strNullID})); got != tc.wantStrNullNullable {
				t.Fatalf("isNullable(string|null) = %v, want %v", got, tc.wantStrNullNullable)
			}
			reqChainIdx := findNode(modeSF, func(n *ast.Node) bool {
				return n.Kind == ast.KindPropertyAccessExpression && n.Name() != nil && n.Name().Text() == "req" &&
					n.Parent != nil && n.Parent.Kind == ast.KindPropertyAccessExpression
			})
			reqChainID := readHandle(q(&NodeRequest{Op: "type", Node: NodeRef{File: optFile, Index: reqChainIdx}}))
			nonOptID := readHandle(q(&TypeRequest{Op: "nonOptional", ID: reqChainID}))
			if changed := nonOptID != reqChainID; changed != tc.wantChainChanges {
				t.Fatalf("nonOptional(b?.req) changed=%v, want %v", changed, tc.wantChainChanges)
			}
		})
	}
}

func TestAssignmentDeclarationSymbolsAndNestedPackageNames(t *testing.T) {
	const root = "/type-service-assign-pkg"
	entryFile := tspath.ResolvePath(root, "entry.ts")
	defineFile := tspath.ResolvePath(root, "define.js")
	files := map[string]string{
		entryFile: `import { a } from "pkg-a";
import { c } from "pkg-c";
export function fn() {}
fn.tag = 1;
fn["extra"] = 2;
export const vals = [a, c];
`,
		defineFile: `function Factory() {}
Object.defineProperty(Factory, "answer", { value: 42 });
class Box {
  constructor() {
    this.inst = 1;
  }
}
exports.foo = 1;
`,
		tspath.ResolvePath(root, "node_modules/pkg-a/package.json"):                         `{"name":"pkg-a","version":"1.0.0","types":"index.d.ts"}`,
		tspath.ResolvePath(root, "node_modules/pkg-a/index.d.ts"):                           `import { b } from "pkg-b"; import { s } from "pkg-shared"; export declare const a: [typeof b, typeof s];`,
		tspath.ResolvePath(root, "node_modules/pkg-b/package.json"):                         `{"name":"pkg-b","version":"1.0.0","types":"index.d.ts"}`,
		tspath.ResolvePath(root, "node_modules/pkg-b/index.d.ts"):                           `export declare const b: number;`,
		tspath.ResolvePath(root, "node_modules/pkg-a/node_modules/pkg-shared/package.json"): `{"name":"pkg-shared","version":"1.0.0","types":"index.d.ts"}`,
		tspath.ResolvePath(root, "node_modules/pkg-a/node_modules/pkg-shared/index.d.ts"):   `export declare const s: string;`,
		tspath.ResolvePath(root, "node_modules/pkg-c/package.json"):                         `{"name":"pkg-c","version":"1.0.0","types":"index.d.ts"}`,
		tspath.ResolvePath(root, "node_modules/pkg-c/index.d.ts"):                           `import { s } from "pkg-shared"; export declare const c: typeof s;`,
		tspath.ResolvePath(root, "node_modules/pkg-c/node_modules/pkg-shared/package.json"): `{"name":"pkg-shared","version":"1.0.0","types":"index.d.ts"}`,
		tspath.ResolvePath(root, "node_modules/pkg-c/node_modules/pkg-shared/index.d.ts"):   `export declare const s: string;`,
	}
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	raw, err := hostfs.CreateProgramFromOptions(
		false,
		&core.CompilerOptions{
			NoLib:            core.TSTrue,
			Strict:           core.TSTrue,
			AllowJs:          core.TSTrue,
			CheckJs:          core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
		},
		[]string{entryFile, defineFile},
		hostfs.CreateCompilerHost(root, fs),
	)
	if err != nil {
		t.Fatal(err)
	}
	p := program.NewFromCompiler(raw)
	entrySF := p.GetSourceFile(entryFile)
	defineSF := p.GetSourceFile(defineFile)
	session, err := New(t.Context(), p, []*ast.SourceFile{entrySF, defineSF})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	desc, err := session.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{Generation: desc.Generation}

	findNode := func(sf *ast.SourceFile, match func(*ast.Node) bool) uint32 {
		t.Helper()
		table := encoder.GetNodeIndexTable(sf)
		for i, n := range table.Nodes {
			if n != nil && match(n) {
				return uint32(i)
			}
		}
		t.Fatalf("node not found in %s", sf.FileName())
		return 0
	}
	mustQuery := func(req Request) []byte {
		t.Helper()
		pkt, err := session.Query(t.Context(), Query{Scope: scope, Request: req})
		if err != nil {
			t.Fatalf("query %q failed: %v", req.operation(), err)
		}
		return pkt
	}
	readHandle := func(pkt []byte) uint32 {
		return readU32(unwrapPrimaryPacket(t, pkt), 8)
	}

	// 1. Static property & element assignments expose symbol on bin.Left, not BinaryExpression.
	for _, tc := range []struct {
		name     string
		file     string
		sf       *ast.SourceFile
		leftKind ast.Kind
		wantSym  string
	}{
		{"fn.tag", entryFile, entrySF, ast.KindPropertyAccessExpression, "tag"},
		{"fn['extra']", entryFile, entrySF, ast.KindElementAccessExpression, "extra"},
		{"exports.foo", defineFile, defineSF, ast.KindPropertyAccessExpression, "foo"},
	} {
		binIdx := findNode(tc.sf, func(n *ast.Node) bool {
			return n.Kind == ast.KindBinaryExpression && n.AsBinaryExpression().Left.Kind == tc.leftKind &&
				(tc.file != defineFile || n.AsBinaryExpression().Left.Expression().Kind != ast.KindThisKeyword)
		})
		binNode := encoder.GetNodeIndexTable(tc.sf).Nodes[binIdx]
		leftIdx := findNode(tc.sf, func(n *ast.Node) bool { return n == binNode.AsBinaryExpression().Left })
		if got := readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: tc.file, Index: binIdx}})); got != 0 {
			t.Fatalf("%s: expected 0 declarationSymbol on BinaryExpression, got %d", tc.name, got)
		}
		symID := readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: tc.file, Index: leftIdx}}))
		if symID == 0 {
			t.Fatalf("%s: expected non-zero declarationSymbol on bin.Left", tc.name)
		}
		rec := unwrapPrimaryPacket(t, mustQuery(&SymbolRequest{Op: "symbolRecord", ID: symID}))
		if got := readUTF16(t, rec, readU32(rec, 8)); got != tc.wantSym {
			t.Fatalf("%s: symbol name=%q, want %q", tc.name, got, tc.wantSym)
		}
		declListAt := readU32(rec, 20)
		if declListAt == 0 || readU32(rec, declListAt) < 1 || readU32(rec, declListAt+4+4) != leftIdx {
			t.Fatalf("%s: expected first declaration index %d (bin.Left), got %d", tc.name, leftIdx, readU32(rec, declListAt+4+4))
		}
		valDeclAt := readU32(rec, 24)
		if valDeclAt == 0 || readU32(rec, valDeclAt+4) != leftIdx {
			t.Fatalf("%s: expected valueDeclaration index %d (bin.Left), got %d", tc.name, leftIdx, readU32(rec, valDeclAt+4))
		}
	}

	// 2. this.inst = 1 and Object.defineProperty(Factory, "answer", ...) stay on BinaryExpression / CallExpression.
	thisBinIdx := findNode(defineSF, func(n *ast.Node) bool {
		return n.Kind == ast.KindBinaryExpression && n.AsBinaryExpression().Left.Kind == ast.KindPropertyAccessExpression &&
			n.AsBinaryExpression().Left.Expression().Kind == ast.KindThisKeyword
	})
	if symID := readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: defineFile, Index: thisBinIdx}})); symID == 0 {
		t.Fatal("expected non-zero declarationSymbol on this.inst = 1 BinaryExpression")
	}
	defineCallIdx := findNode(defineSF, func(n *ast.Node) bool {
		return n.Kind == ast.KindCallExpression
	})
	defineSymID := readHandle(mustQuery(&NodeRequest{Op: "declarationSymbol", Node: NodeRef{File: defineFile, Index: defineCallIdx}}))
	if defineSymID == 0 {
		t.Fatal("expected non-zero declarationSymbol on Object.defineProperty CallExpression")
	}
	defineRec := unwrapPrimaryPacket(t, mustQuery(&SymbolRequest{Op: "symbolRecord", ID: defineSymID}))
	if got := readUTF16(t, defineRec, readU32(defineRec, 8)); got != "answer" {
		t.Fatalf("Object.defineProperty symbol name=%q, want answer", got)
	}

	// 3. Descriptor.PackageNames preserves nested duplicate installs and discovery pre-order.
	wantOrder := []string{
		"pkg-a/index.d.ts",
		"pkg-b/index.d.ts",
		"pkg-shared/index.d.ts",
		"pkg-c/index.d.ts",
		"pkg-shared/index.d.ts",
	}
	if len(desc.PackageNames) != len(wantOrder) {
		t.Fatalf("PackageNames len=%d (%+v), want %d (%v)", len(desc.PackageNames), desc.PackageNames, len(wantOrder), wantOrder)
	}
	nestedSharedPath := fs.CaseSensitivity().PathKey(tspath.RootedPath(tspath.ResolvePath(root, "node_modules/pkg-c/node_modules/pkg-shared/index.d.ts"))).AsString()
	hasNested := false
	for i, entry := range desc.PackageNames {
		if entry.Name != wantOrder[i] {
			t.Fatalf("PackageNames[%d].Name=%q, want %q (all=%+v)", i, entry.Name, wantOrder[i], desc.PackageNames)
		}
		if entry.Path == nestedSharedPath {
			hasNested = true
		}
	}
	if !hasNested {
		t.Fatalf("expected PackageNames to contain nested install path %q, got %+v", nestedSharedPath, desc.PackageNames)
	}
}

func TestSourceFilePackageNamesFilteringAndImplicitOrder(t *testing.T) {
	const root = "/type-service-pkg-edge"
	run := func(t *testing.T, opts *core.CompilerOptions, files map[string]string, roots []string) []PackageNameEntry {
		t.Helper()
		resolvedFiles := make(map[string]string, len(files))
		for k, v := range files {
			resolvedFiles[tspath.ResolvePath(root, k)] = v
		}
		resolvedRoots := make([]string, len(roots))
		for i, r := range roots {
			resolvedRoots[i] = tspath.ResolvePath(root, r)
		}
		fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), resolvedFiles)
		raw, err := hostfs.CreateProgramFromOptions(false, opts, resolvedRoots, hostfs.CreateCompilerHost(root, fs))
		if err != nil {
			t.Fatal(err)
		}
		p := program.NewFromCompiler(raw)
		session, err := New(t.Context(), p, p.SourceFiles())
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		desc, err := session.Descriptor()
		if err != nil {
			t.Fatal(err)
		}
		return desc.PackageNames
	}

	t.Run("excludes js-only package when allowJs is false", func(t *testing.T) {
		got := run(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
		}, map[string]string{
			"main.ts":                           `import "js-only"; export const x = 1;`,
			"node_modules/js-only/package.json": `{"name":"js-only","version":"1.0.0","main":"index.js"}`,
			"node_modules/js-only/index.js":     `export const y = 1;`,
		}, []string{"main.ts"})
		if len(got) != 0 {
			t.Fatalf("expected 0 PackageNames for unloaded JS-only package, got %+v", got)
		}
	})

	t.Run("excludes packages under noResolve", func(t *testing.T) {
		got := run(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			NoResolve:        core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
		}, map[string]string{
			"main.ts":                         `import { y } from "typed"; export const x = y;`,
			"node_modules/typed/package.json": `{"name":"typed","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/typed/index.d.ts":   `export declare const y: number;`,
		}, []string{"main.ts"})
		if len(got) != 0 {
			t.Fatalf("expected 0 PackageNames under noResolve, got %+v", got)
		}
	})

	t.Run("excludes pre-listed root file imported later by package name", func(t *testing.T) {
		got := run(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
		}, map[string]string{
			"main.ts":                         `import { y } from "typed"; export const x = y;`,
			"node_modules/typed/package.json": `{"name":"typed","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/typed/index.d.ts":   `export declare const y: number;`,
		}, []string{"node_modules/typed/index.d.ts", "main.ts"})
		if len(got) != 0 {
			t.Fatalf("expected 0 PackageNames when root file precedes import, got %+v", got)
		}
	})

	t.Run("orders jsx-runtime before explicit imports", func(t *testing.T) {
		got := run(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Jsx:              core.JsxEmitReactJSX,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
		}, map[string]string{
			"main.tsx":                            `import { y } from "foo"; export const el = <div />; export const x = y;`,
			"node_modules/foo/package.json":       `{"name":"foo","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/foo/index.d.ts":         `export declare const y: number;`,
			"node_modules/react/package.json":     `{"name":"react","version":"1.0.0"}`,
			"node_modules/react/jsx-runtime.d.ts": `export namespace JSX { interface IntrinsicElements { div: {}; } } export function jsx(type: any, props: any): any;`,
		}, []string{"main.tsx"})
		want := []string{"react/jsx-runtime.d.ts", "foo/index.d.ts"}
		if len(got) != len(want) || got[0].Name != want[0] || got[1].Name != want[1] {
			t.Fatalf("jsx-runtime PackageNames=%+v, want %v", got, want)
		}
	})

	t.Run("orders tslib importHelpers before explicit imports", func(t *testing.T) {
		got := run(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			ImportHelpers:    core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
		}, map[string]string{
			"main.ts":                         `import { y } from "foo"; export const x = y;`,
			"node_modules/foo/package.json":   `{"name":"foo","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/foo/index.d.ts":     `export declare const y: number;`,
			"node_modules/tslib/package.json": `{"name":"tslib","version":"2.0.0","types":"index.d.ts"}`,
			"node_modules/tslib/index.d.ts":   `export declare function __assign(t: any, ...sources: any[]): any;`,
		}, []string{"main.ts"})
		want := []string{"tslib/index.d.ts", "foo/index.d.ts"}
		if len(got) != len(want) || got[0].Name != want[0] || got[1].Name != want[1] {
			t.Fatalf("importHelpers PackageNames=%+v, want %v", got, want)
		}
	})

	t.Run("revisits module at lower node_modules depth to admit depth-limited JS package", func(t *testing.T) {
		depth := 2
		got := run(t, &core.CompilerOptions{
			NoLib:                core.TSTrue,
			AllowJs:              core.TSTrue,
			MaxNodeModuleJsDepth: &depth,
			Module:               core.ModuleKindESNext,
			ModuleResolution:     core.ModuleResolutionKindBundler,
		}, map[string]string{
			"main.ts":                          `import { outerVal } from "outer"; import { run } from "middle"; export const out = [outerVal, run];`,
			"node_modules/outer/package.json":  `{"name":"outer","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/outer/index.d.ts":    `import { run } from "middle"; export declare const outerVal: typeof run;`,
			"node_modules/middle/package.json": `{"name":"middle","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/middle/index.d.ts":   `import { run } from "leaf"; export { run };`,
			"node_modules/leaf/package.json":   `{"name":"leaf","version":"1.0.0","main":"index.js"}`,
			"node_modules/leaf/index.js":       `export function run() { return 1; }`,
		}, []string{"main.ts"})
		want := []string{"outer/index.d.ts", "middle/index.d.ts", "leaf/index.js"}
		if len(got) != len(want) || got[0].Name != want[0] || got[1].Name != want[1] || got[2].Name != want[2] {
			t.Fatalf("lower-depth revisit PackageNames=%+v, want %v", got, want)
		}
	})

	t.Run("resolves PackageId for custom typeRoots with manifest and excludes missing-manifest or direct-file entries", func(t *testing.T) {
		withManifest := run(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
			TypeRoots:        []tspath.RootedDirectoryPath{tspath.RootedDirectoryPath(tspath.ResolvePath(root, "types"))},
			Types:            []string{"ambient"},
		}, map[string]string{
			"package.json":               `{"name":"root-app","version":"1.0.0"}`,
			"types/ambient/package.json": `{"name":"ambient","version":"1.0.0","types":"index.d.ts"}`,
			"types/ambient/index.d.ts":   `declare const AMBIENT: number;`,
			"main.ts":                    `export const x = AMBIENT;`,
		}, []string{"main.ts"})
		if len(withManifest) != 1 || withManifest[0].Name != "ambient/index.d.ts" {
			t.Fatalf("custom typeRoots with manifest PackageNames=%+v, want [ambient/index.d.ts]", withManifest)
		}

		withoutManifest := run(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
			TypeRoots:        []tspath.RootedDirectoryPath{tspath.RootedDirectoryPath(tspath.ResolvePath(root, "types"))},
			Types:            []string{"ambient"},
		}, map[string]string{
			"package.json":             `{"name":"root-app","version":"1.0.0"}`,
			"types/ambient/index.d.ts": `declare const AMBIENT: number;`,
			"main.ts":                  `export const x = AMBIENT;`,
		}, []string{"main.ts"})
		if len(withoutManifest) != 0 {
			t.Fatalf("custom typeRoots without manifest PackageNames=%+v, want []", withoutManifest)
		}

		directFile := run(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
			TypeRoots:        []tspath.RootedDirectoryPath{tspath.RootedDirectoryPath(tspath.ResolvePath(root, "types"))},
			Types:            []string{"ambient"},
		}, map[string]string{
			"package.json":       `{"name":"root-app","version":"1.0.0"}`,
			"types/ambient.d.ts": `declare const AMBIENT: number;`,
			"main.ts":            `export const x = AMBIENT;`,
		}, []string{"main.ts"})
		if len(directFile) != 0 {
			t.Fatalf("custom typeRoots direct file PackageNames=%+v, want []", directFile)
		}
	})

	t.Run("recovers PackageId for relative directory imports and custom typeRoots module imports", func(t *testing.T) {
		relDir := run(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
			Types:            []string{},
		}, map[string]string{
			"package.json":               `{"name":"root-app","version":"1.0.0"}`,
			"vendor/pkg/package.json":    `{"name":"vendored-pkg","version":"1.0.0","types":"dist/index.d.ts"}`,
			"vendor/pkg/dist/index.d.ts": `export declare const x: number;`,
			"local-types/package.json":   `{"name":"local-types","version":"1.0.0","types":"index.d.ts"}`,
			"local-types/index.d.ts":     `declare const LOCAL: number;`,
			"main.ts":                    "/// <reference types=\"./local-types\" />\nimport { x } from \"./vendor/pkg\";\nexport const y = x + LOCAL;\n",
		}, []string{"main.ts"})
		wantRel := []string{"local-types/index.d.ts", "vendored-pkg/dist/index.d.ts"}
		if len(relDir) != len(wantRel) || relDir[0].Name != wantRel[0] || relDir[1].Name != wantRel[1] {
			t.Fatalf("relative directory PackageNames=%+v, want %v", relDir, wantRel)
		}

		typeRootMod := run(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindCommonJS,
			ModuleResolution: core.ModuleResolutionKindNode10,
			TypeRoots:        []tspath.RootedDirectoryPath{tspath.RootedDirectoryPath(tspath.ResolvePath(root, "types"))},
			Types:            []string{},
		}, map[string]string{
			"package.json":               `{"name":"root-app","version":"1.0.0"}`,
			"types/ambient/package.json": `{"name":"ambient","version":"1.0.0","types":"index.d.ts"}`,
			"types/ambient/index.d.ts":   `export interface Foo { x: number; }`,
			"main.ts":                    `import type { Foo } from "ambient"; export type Bar = Foo;`,
		}, []string{"main.ts"})
		if len(typeRootMod) != 1 || typeRootMod[0].Name != "ambient/index.d.ts" {
			t.Fatalf("custom typeRoots module import PackageNames=%+v, want [ambient/index.d.ts]", typeRootMod)
		}
	})

	t.Run("ignores unused paths fallback after direct file resolves", func(t *testing.T) {
		paths := &collections.OrderedMap[string, []string]{}
		paths.Set("alias", []string{"./vendor/pkg/src/direct.d.ts", "./vendor/pkg"})
		got := run(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
			Paths:            paths,
			PathsBasePath:    tspath.RootedDirectoryPath(root),
			Types:            []string{},
		}, map[string]string{
			"main.ts":                          `import { run } from "facade"; export const out = run;`,
			"node_modules/facade/package.json": `{"name":"facade","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/facade/index.d.ts":   `export { run } from "alias";`,
			"vendor/pkg/package.json":          `{"name":"vendored","version":"1.0.0","types":"src/direct.d.ts"}`,
			"vendor/pkg/src/direct.d.ts":       `export declare function run(): void;`,
		}, []string{"main.ts"})
		if len(got) != 1 || got[0].Name != "facade/index.d.ts" {
			t.Fatalf("unused paths fallback PackageNames=%+v, want [facade/index.d.ts]", got)
		}
	})

	t.Run("recovers PackageId for @types manifest pointing outside its directory", func(t *testing.T) {
		got := run(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
			Types:            []string{"ambient"},
		}, map[string]string{
			"node_modules/@types/ambient/package.json": `{"name":"@types/ambient","version":"1.0.0","types":"../emitted/index.d.ts"}`,
			"node_modules/@types/emitted/index.d.ts":   `declare const AMBIENT: number;`,
			"main.ts":                                  `export const x = AMBIENT;`,
		}, []string{"main.ts"})
		if len(got) != 1 || got[0].Name != "@types/ambient" {
			t.Fatalf("out-of-dir types PackageNames=%+v, want [@types/ambient]", got)
		}
	})

	t.Run("orders replacement library dependencies after automatic types or at triple-slash lib position", func(t *testing.T) {
		baseFiles := map[string]string{
			"node_modules/@types/ambient/package.json":      `{"name":"@types/ambient","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/@types/ambient/index.d.ts":        `declare const AMBIENT: number;`,
			"node_modules/normal/package.json":              `{"name":"normal","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/normal/index.d.ts":                `export declare const normal: number;`,
			"node_modules/lib-helper/package.json":          `{"name":"lib-helper","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/lib-helper/index.d.ts":            `export declare const helper: number;`,
			"node_modules/@typescript/lib-dom/package.json": `{"name":"@typescript/lib-dom","version":"1.0.0","types":"index.d.ts"}`,
			"node_modules/@typescript/lib-dom/index.d.ts":   `import { helper } from "lib-helper"; declare const DOM_VAL: typeof helper;`,
		}

		fromLibOptFiles := make(map[string]string, len(baseFiles)+1)
		for k, v := range baseFiles {
			fromLibOptFiles[k] = v
		}
		fromLibOptFiles["main.ts"] = `import { normal } from "normal"; export const x = normal;`
		gotOpt := run(t, &core.CompilerOptions{
			LibReplacement:   core.TSTrue,
			Lib:              []string{"dom"},
			Types:            []string{"ambient"},
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
		}, fromLibOptFiles, []string{"main.ts"})
		wantOpt := []string{"normal/index.d.ts", "@types/ambient/index.d.ts", "lib-helper/index.d.ts"}
		if len(gotOpt) != len(wantOpt) || gotOpt[0].Name != wantOpt[0] || gotOpt[1].Name != wantOpt[1] || gotOpt[2].Name != wantOpt[2] {
			t.Fatalf("lib option order PackageNames=%+v, want %v", gotOpt, wantOpt)
		}

		fromRefFiles := make(map[string]string, len(baseFiles)+1)
		for k, v := range baseFiles {
			fromRefFiles[k] = v
		}
		fromRefFiles["main.ts"] = "/// <reference lib=\"dom\" />\nimport { normal } from \"normal\";\nexport const x = normal;\n"
		gotRef := run(t, &core.CompilerOptions{
			LibReplacement:   core.TSTrue,
			Lib:              []string{},
			Types:            []string{"ambient"},
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
		}, fromRefFiles, []string{"main.ts"})
		wantRef := []string{"lib-helper/index.d.ts", "normal/index.d.ts", "@types/ambient/index.d.ts"}
		if len(gotRef) != len(wantRef) || gotRef[0].Name != wantRef[0] || gotRef[1].Name != wantRef[1] || gotRef[2].Name != wantRef[2] {
			t.Fatalf("triple-slash lib order PackageNames=%+v, want %v", gotRef, wantRef)
		}
	})

	t.Run("does not bleed failed typeRoot manifest into a later standalone typeRoot declaration", func(t *testing.T) {
		got := run(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
			TypeRoots: []tspath.RootedDirectoryPath{
				tspath.RootedDirectoryPath(tspath.ResolvePath(root, "node_modules/first")),
				tspath.RootedDirectoryPath(tspath.ResolvePath(root, "node_modules/second")),
			},
			Types: []string{"ambient"},
		}, map[string]string{
			"node_modules/first/ambient/package.json": `{"name":"ghost","version":"1.0.0","main":"../../second/ambient.mjs"}`,
			"node_modules/second/ambient.mjs":         `export const x = 1;`,
			"node_modules/second/ambient.d.ts":        `declare const AMBIENT: number;`,
			"main.ts":                                 `export const x = AMBIENT;`,
		}, []string{"main.ts"})
		if len(got) != 0 {
			t.Fatalf("failed typeRoot bleed PackageNames=%+v, want []", got)
		}
	})

	t.Run("recovers PackageId for arbitrary-extension declaration with moduleSuffixes", func(t *testing.T) {
		got := run(t, &core.CompilerOptions{
			NoLib:                    core.TSTrue,
			Module:                   core.ModuleKindESNext,
			ModuleResolution:         core.ModuleResolutionKindBundler,
			Types:                    []string{"ambient"},
			ModuleSuffixes:           []string{".native"},
			AllowArbitraryExtensions: core.TSTrue,
		}, map[string]string{
			"node_modules/@types/ambient/package.json":          `{"name":"@types/ambient","version":"1.0.0","main":"./theme.css"}`,
			"node_modules/@types/ambient/theme.css":             `.root {}`,
			"node_modules/@types/ambient/theme.d.css.native.ts": `declare const THEME: number;`,
			"main.ts": `export const x = THEME;`,
		}, []string{"main.ts"})
		if len(got) != 1 || got[0].Name != "@types/ambient/theme.d.css.native.ts" {
			t.Fatalf("arbitrary-extension moduleSuffixes PackageNames=%+v, want [@types/ambient/theme.d.css.native.ts]", got)
		}
	})

	t.Run("preserves per-typeRoot and wildcard expansion order for types wildcard", func(t *testing.T) {
		gotTwoRoots := run(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
			TypeRoots: []tspath.RootedDirectoryPath{
				tspath.RootedDirectoryPath(tspath.ResolvePath(root, "node_modules/one")),
				tspath.RootedDirectoryPath(tspath.ResolvePath(root, "node_modules/two")),
			},
			Types: []string{"*"},
		}, map[string]string{
			"node_modules/one/zeta/package.json": `{"name":"@types/zeta","version":"1.0.0","types":"../../lib/safe/index.d.ts"}`,
			"node_modules/two/alfa/package.json": `{"name":"@types/alfa","version":"1.0.0","types":"../../lib/safe/index.d.ts"}`,
			"node_modules/lib/safe/index.d.ts":   `declare const SAFE: number;`,
			"main.ts":                            `export const x = SAFE;`,
		}, []string{"main.ts"})
		if len(gotTwoRoots) != 1 || gotTwoRoots[0].Name != "@types/zeta" {
			t.Fatalf("two-root wildcard PackageNames=%+v, want [@types/zeta]", gotTwoRoots)
		}

		gotWildcardThenExplicit := run(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
			TypeRoots:        []tspath.RootedDirectoryPath{tspath.RootedDirectoryPath(tspath.ResolvePath(root, "node_modules/one"))},
			Types:            []string{"*", "alfa"},
		}, map[string]string{
			"node_modules/one/alfa/package.json": `{"name":"@types/alfa","version":"1.0.0","types":"../../lib/safe/index.d.ts"}`,
			"node_modules/one/zeta/package.json": `{"name":"@types/zeta","version":"1.0.0","types":"../../lib/safe/index.d.ts"}`,
			"node_modules/lib/safe/index.d.ts":   `declare const SAFE: number;`,
			"main.ts":                            `export const x = SAFE;`,
		}, []string{"main.ts"})
		if len(gotWildcardThenExplicit) != 1 || gotWildcardThenExplicit[0].Name != "@types/alfa" {
			t.Fatalf("wildcard-then-explicit PackageNames=%+v, want [@types/alfa]", gotWildcardThenExplicit)
		}

		gotTypingsNull := run(t, &core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
			TypeRoots:        []tspath.RootedDirectoryPath{tspath.RootedDirectoryPath(tspath.ResolvePath(root, "node_modules/one"))},
			Types:            []string{"*", "alfa"},
		}, map[string]string{
			"node_modules/one/alfa/package.json": `{"name":"@types/alfa","version":"1.0.0","typings":null,"types":"../../lib/safe/index.d.ts"}`,
			"node_modules/one/zeta/package.json": `{"name":"@types/zeta","version":"1.0.0","types":"../../lib/safe/index.d.ts"}`,
			"node_modules/lib/safe/index.d.ts":   `declare const SAFE: number;`,
			"main.ts":                            `export const x = SAFE;`,
		}, []string{"main.ts"})
		if len(gotTypingsNull) != 1 || gotTypingsNull[0].Name != "@types/zeta" {
			t.Fatalf("typings:null skipped during wildcard expansion PackageNames=%+v, want [@types/zeta]", gotTypingsNull)
		}
	})
}

func TestSessionRecordCacheRespectsCapacityBudgetForLargeUnicodeLiterals(t *testing.T) {
	const count = 128
	var ts strings.Builder
	ts.WriteString("export const messages = [")
	for i := range count {
		ts.WriteString("'" + strings.Repeat("界", 30000) + string(rune('一'+i)) + "',")
	}
	ts.WriteString("] as const;")

	p, _, root := buildTestProgram(t, map[string]string{"input.ts": ts.String()}, []string{"input.ts"})
	name := tspath.ResolvePath(root, "input.ts")
	file := p.GetSourceFile(name)
	session, err := New(t.Context(), p, []*ast.SourceFile{file})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	binding, err := session.BindTarget(file)
	if err != nil {
		t.Fatal(err)
	}
	var queries []Query
	for idx, n := range encoder.GetNodeIndexTable(file).Nodes {
		if n != nil && n.Kind == ast.KindStringLiteral {
			queries = append(queries, Query{
				Scope:   binding.Scope,
				Request: &NodeRequest{Op: "type", Node: NodeRef{File: name, Index: uint32(idx)}},
			})
		}
	}
	if len(queries) != count {
		t.Fatalf("string literal count = %d, want %d", len(queries), count)
	}
	if _, err := session.QueryBatch(t.Context(), queries); err != nil {
		t.Fatal(err)
	}

	session.recordMu.RLock()
	var activeLen, activeCap, prevCap int
	for _, r := range session.recordCache {
		activeLen += len(r.packet)
		activeCap += cap(r.packet)
	}
	for _, r := range session.recordCachePrev {
		prevCap += cap(r.packet)
	}
	charged := session.recordCacheBytes
	session.recordMu.RUnlock()

	if activeCap > charged {
		t.Fatalf("active retained backing capacity %d exceeds cache charge %d (len=%d)", activeCap, charged, activeLen)
	}
	if charged > maxRecordCacheGenBytes {
		t.Fatalf("active cache charge %d exceeds generation budget %d", charged, maxRecordCacheGenBytes)
	}
	if prevCap > maxRecordCacheGenBytes {
		t.Fatalf("previous generation backing capacity %d exceeds generation budget %d", prevCap, maxRecordCacheGenBytes)
	}
	if totalCap := activeCap + prevCap; totalCap > 10<<20 {
		t.Fatalf("total retained backing capacity %d is oversized (expected ~8 MiB, not 3x over-allocated)", totalCap)
	}

	// Verify putCachedRecord shrinks an artificially over-capacitated packet and
	// charges backing capacity rather than length alone.
	oversized := make([]byte, 4096, 20480)
	copy(oversized, "RTS6")
	session.recordMu.Lock()
	session.recordCache = nil
	session.recordCachePrev = nil
	session.recordCacheBytes = 0
	session.recordMu.Unlock()

	session.putCachedRecord(recordTagType, 999999, oversized, nil)
	stored, ok := session.getCachedRecord(recordTagType, 999999)
	if !ok {
		t.Fatal("expected oversized packet to be cached after shrinking")
	}
	if cap(stored.packet) >= cap(oversized) || cap(stored.packet) > len(oversized)+1024 {
		t.Fatalf("cached packet was not shrunk: len=%d cap=%d (input cap=%d)", len(stored.packet), cap(stored.packet), cap(oversized))
	}
	session.recordMu.RLock()
	gotCharge := session.recordCacheBytes
	session.recordMu.RUnlock()
	if gotCharge != cap(stored.packet)+64 {
		t.Fatalf("recordCacheBytes = %d, want %d (cap + overhead)", gotCharge, cap(stored.packet)+64)
	}
}

func TestDescriptorSharedPackageNamesParityAndConcurrency(t *testing.T) {
	const root = "/typeservice-descriptor-pkg-parity"
	opts := &core.CompilerOptions{
		NoLib:            core.TSTrue,
		Module:           core.ModuleKindESNext,
		ModuleResolution: core.ModuleResolutionKindBundler,
		Types:            []string{"ambient"},
	}
	overlay := map[string]string{
		tspath.ResolvePath(root, "node_modules/@types/ambient/package.json"): `{"name":"@types/ambient","version":"1.0.0","types":"index.d.ts"}`,
		tspath.ResolvePath(root, "node_modules/@types/ambient/index.d.ts"):   "declare const AMBIENT: number;\n",
		tspath.ResolvePath(root, "node_modules/pkg-a/package.json"):          `{"name":"pkg-a","version":"1.0.0","types":"index.d.ts"}`,
		tspath.ResolvePath(root, "node_modules/pkg-a/index.d.ts"):            "export declare const a: number;\n",
		tspath.ResolvePath(root, "local-pkg/package.json"):                   `{"name":"local-pkg","version":"1.0.0","types":"index.d.ts"}`,
		tspath.ResolvePath(root, "local-pkg/index.d.ts"):                     "export declare const localVal: string;\n",
		tspath.ResolvePath(root, "main.ts"):                                  "import { a } from 'pkg-a';\nimport { localVal } from './local-pkg';\nexport const out = [a, localVal, AMBIENT];\n",
	}
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
	entry := tspath.ResolvePath(root, "main.ts")
	raw, err := hostfs.CreateProgramFromOptions(false, opts, []string{entry}, hostfs.CreateCompilerHost(root, fs))
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}

	// Build two fresh facades over the same compiler.Program: one calls Descriptor()
	// cold (shared PackageNames path), the other calls PackageNamesForSourceFile +
	// SourceFilePackageNames individually.
	coldProg := program.NewOwnedFromCompilers([]*compiler.Program{raw})[0]
	refProg := program.NewOwnedFromCompilers([]*compiler.Program{raw})[0]

	sf := coldProg.GetSourceFile(entry)
	session, err := New(t.Context(), coldProg, []*ast.SourceFile{sf})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer session.Close()

	desc, err := session.Descriptor()
	if err != nil {
		t.Fatalf("Descriptor: %v", err)
	}
	wantOrdered := refProg.SourceFilePackageNames()
	if len(desc.PackageNames) != len(wantOrdered) || len(wantOrdered) != 3 {
		t.Fatalf("Descriptor.PackageNames = %+v, want %+v (len 3)", desc.PackageNames, wantOrdered)
	}
	for i, w := range wantOrdered {
		if desc.PackageNames[i].Path != string(w.Path) || desc.PackageNames[i].Name != w.Name {
			t.Fatalf("PackageNames[%d] = %+v, want %+v", i, desc.PackageNames[i], w)
		}
	}
	for _, src := range desc.Sources {
		refSF := refProg.GetSourceFile(src.FileName)
		if refSF == nil {
			t.Fatalf("missing ref source %q", src.FileName)
		}
		wantPackages := refProg.PackageNamesForSourceFile(refSF)
		if !slices.Equal(src.Packages, wantPackages) {
			t.Fatalf("source %q Packages = %v, want %v", src.FileName, src.Packages, wantPackages)
		}
	}

	// Concurrent cold Descriptor + PackageNamesForSourceFile + SourceFilePackageNames under -race.
	raceProg := program.NewOwnedFromCompilers([]*compiler.Program{raw})[0]
	raceSession, err := New(t.Context(), raceProg, []*ast.SourceFile{raceProg.GetSourceFile(entry)})
	if err != nil {
		t.Fatalf("race New: %v", err)
	}
	defer raceSession.Close()

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			d, descErr := raceSession.Descriptor()
			if descErr != nil || len(d.PackageNames) != len(wantOrdered) {
				t.Errorf("concurrent Descriptor: len=%d err=%v", len(d.PackageNames), descErr)
			}
		})
		wg.Go(func() {
			if got := raceProg.SourceFilePackageNames(); len(got) != len(wantOrdered) {
				t.Errorf("concurrent SourceFilePackageNames: len=%d", len(got))
			}
		})
		wg.Go(func() {
			for _, f := range raceProg.SourceFiles() {
				_ = raceProg.PackageNamesForSourceFile(f)
			}
		})
	}
	wg.Wait()
}

func TestNewSyntaxOnlyWeakASTReuseAndGCReclamation(t *testing.T) {
	const root = "/typeservice-syntax-weak-gc"
	entry := tspath.ResolvePath(root, "input.ts")
	src := "export const greeting: string = 'hello';\nexport function twice(n: number) { return n * 2; }\n"

	var (
		session   *Session
		weakRaw   weak.Pointer[compiler.Program]
		weakFile  weak.Pointer[ast.SourceFile]
		parseHits atomic.Int32
	)
	func() {
		fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{entry: src})
		raw, err := hostfs.CreateProgramFromOptions(false, &core.CompilerOptions{NoLib: core.TSTrue}, []string{entry}, hostfs.CreateCompilerHost(root, fs))
		if err != nil {
			t.Fatalf("CreateProgramFromOptions: %v", err)
		}
		prog := program.NewOwnedFromCompilers([]*compiler.Program{raw})[0]
		file := prog.GetSourceFile(entry)
		if file == nil {
			t.Fatal("missing fixture source file")
		}
		weakRaw = weak.Make(raw)
		weakFile = weak.Make(file)

		session, err = NewSyntaxOnly(t.Context(), prog, []*ast.SourceFile{file})
		if err != nil {
			t.Fatalf("NewSyntaxOnly: %v", err)
		}
		session.SetOnSyntaxParse(func() { parseHits.Add(1) })

		desc, err := session.Descriptor()
		if err != nil {
			t.Fatalf("Descriptor: %v", err)
		}

		// While the original Program AST is alive, Source() reuses it directly
		// without invoking parser.ParseSourceFile or onParse.
		got, err := session.Source(desc.Generation, entry)
		if err != nil {
			t.Fatalf("Source while live: %v", err)
		}
		if got != file {
			t.Fatal("expected Source() to reuse live Program *ast.SourceFile via weak pointer")
		}
		if hits := parseHits.Load(); hits != 0 {
			t.Fatalf("onParse fired %d times while original AST was alive, want 0", hits)
		}
		// Force GC while prog is still held via runtime.KeepAlive(prog) below so
		// the weak AST reference must survive normal collection during queries.
		runtime.GC()
		if _, err := session.Query(t.Context(), Query{
			Scope:   Scope{Generation: desc.Generation},
			Request: &NodeRequest{Op: "nodeRecord", Node: NodeRef{File: entry, Index: 1}},
		}); err != nil {
			t.Fatalf("nodeRecord while live: %v", err)
		}
		if hits := parseHits.Load(); hits != 0 {
			t.Fatalf("onParse fired %d times after nodeRecord while original AST was alive, want 0", hits)
		}
		runtime.KeepAlive(prog)
	}()
	defer session.Close()

	// Dropping Program and SourceFile references must allow full GC reclamation
	// even while the syntax-only Session remains open.
	deadline := time.Now().Add(5 * time.Second)
	for weakRaw.Value() != nil || weakFile.Value() != nil {
		if time.Now().After(deadline) {
			t.Fatalf("Program/SourceFile remained reachable while syntax-only session was open (raw=%v file=%v)",
				weakRaw.Value() != nil, weakFile.Value() != nil)
		}
		runtime.GC()
		runtime.Gosched()
	}

	desc, err := session.Descriptor()
	if err != nil {
		t.Fatalf("Descriptor after GC: %v", err)
	}

	// Concurrent post-GC queries must transparently fall back to parsing and
	// caching one detached AST and invoke onParse exactly once.
	var wg sync.WaitGroup
	var parsedPtr atomic.Pointer[ast.SourceFile]
	for range 8 {
		wg.Go(func() {
			sf, srcErr := session.Source(desc.Generation, entry)
			if srcErr != nil || sf == nil {
				t.Errorf("post-GC Source: sf=%v err=%v", sf, srcErr)
				return
			}
			if prev := parsedPtr.Swap(sf); prev != nil && prev != sf {
				t.Errorf("post-GC Source returned distinct detached *ast.SourceFile instances")
			}
			if _, queryErr := session.Query(t.Context(), Query{
				Scope:   Scope{Generation: desc.Generation},
				Request: &NodeRequest{Op: "nodeRecord", Node: NodeRef{File: entry, Index: 1}},
			}); queryErr != nil {
				t.Errorf("post-GC nodeRecord: %v", queryErr)
			}
		})
	}
	wg.Wait()

	if hits := parseHits.Load(); hits != 1 {
		t.Fatalf("post-GC onParse fired %d times, want 1", hits)
	}
}

func TestNewSyntaxOnlyWeakASTAndPostGCByteParity(t *testing.T) {
	const root = "/typeservice-syntax-gc-parity"
	tsPath := tspath.ResolvePath(root, "rich.ts")
	dtsPath := tspath.ResolvePath(root, "ambient.d.ts")
	tsSource := `export function compute(flag: boolean): number {
  const self = this;
  if (flag) {
    return 1;
    const dead = 2;
  }
  return self ? 3 : 4;
}
export class Box {
  value() {
    return this;
  }
}
`
	dtsSource := `declare namespace Ambient {
  export const version: number;
  export function ping(): void;
}
export declare const token: string;
`

	var (
		session       *Session
		weakRaw       weak.Pointer[compiler.Program]
		weakTS        weak.Pointer[ast.SourceFile]
		weakDTS       weak.Pointer[ast.SourceFile]
		parseHits     atomic.Int32
		beforeTrees   map[string][]byte
		beforeRecords map[string][][]byte
		nodeIndices   map[string][]uint32
	)
	func() {
		fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
			tsPath:  tsSource,
			dtsPath: dtsSource,
		})
		raw, err := hostfs.CreateProgramFromOptions(false, &core.CompilerOptions{NoLib: core.TSTrue}, []string{tsPath, dtsPath}, hostfs.CreateCompilerHost(root, fs))
		if err != nil {
			t.Fatalf("CreateProgramFromOptions: %v", err)
		}
		prog := program.NewOwnedFromCompilers([]*compiler.Program{raw})[0]
		tsFile := prog.GetSourceFile(tsPath)
		dtsFile := prog.GetSourceFile(dtsPath)
		if tsFile == nil || dtsFile == nil {
			t.Fatal("missing fixture source files")
		}
		weakRaw = weak.Make(raw)
		weakTS = weak.Make(tsFile)
		weakDTS = weak.Make(dtsFile)

		session, err = NewSyntaxOnly(t.Context(), prog, []*ast.SourceFile{tsFile, dtsFile})
		if err != nil {
			t.Fatalf("NewSyntaxOnly: %v", err)
		}
		session.SetOnSyntaxParse(func() { parseHits.Add(1) })

		desc, err := session.Descriptor()
		if err != nil {
			t.Fatalf("Descriptor: %v", err)
		}

		// Force GC before pre-GC queries while prog is kept live below to verify
		// weak AST references stay alive as long as prog is reachable.
		runtime.GC()
		beforeTrees = make(map[string][]byte, 2)
		beforeRecords = make(map[string][][]byte, 2)
		nodeIndices = make(map[string][]uint32, 2)
		for _, path := range []string{tsPath, dtsPath} {
			sf, srcErr := session.Source(desc.Generation, path)
			if srcErr != nil || sf == nil {
				t.Fatalf("pre-GC Source(%q): sf=%v err=%v", path, sf, srcErr)
			}
			tree, table, encErr := encoder.EncodeSourceFile(sf)
			if encErr != nil {
				t.Fatalf("pre-GC EncodeSourceFile(%q): %v", path, encErr)
			}
			beforeTrees[path] = bytes.Clone(tree)

			var queries []Query
			for idx := uint32(1); idx < uint32(len(table.Nodes)); idx++ {
				if table.Nodes[idx] == nil {
					continue
				}
				nodeIndices[path] = append(nodeIndices[path], idx)
				queries = append(queries, Query{
					Scope:   Scope{Generation: desc.Generation},
					Request: &NodeRequest{Op: "nodeRecord", Node: NodeRef{File: path, Index: idx}},
				})
			}
			packets, queryErr := session.QueryBatch(t.Context(), queries)
			if queryErr != nil {
				t.Fatalf("pre-GC QueryBatch(%q): %v", path, queryErr)
			}
			beforeRecords[path] = packets
		}
		if hits := parseHits.Load(); hits != 0 {
			t.Fatalf("pre-GC onParse fired %d times, want 0", hits)
		}
		runtime.KeepAlive(prog)
	}()
	defer session.Close()

	deadline := time.Now().Add(5 * time.Second)
	for weakRaw.Value() != nil || weakTS.Value() != nil || weakDTS.Value() != nil {
		if time.Now().After(deadline) {
			t.Fatalf("Program/SourceFiles remained live before post-GC parity check (raw=%v ts=%v dts=%v)",
				weakRaw.Value() != nil, weakTS.Value() != nil, weakDTS.Value() != nil)
		}
		runtime.GC()
		runtime.Gosched()
	}

	desc, err := session.Descriptor()
	if err != nil {
		t.Fatalf("post-GC Descriptor: %v", err)
	}
	for _, path := range []string{tsPath, dtsPath} {
		sf, srcErr := session.Source(desc.Generation, path)
		if srcErr != nil || sf == nil {
			t.Fatalf("post-GC Source(%q): sf=%v err=%v", path, sf, srcErr)
		}
		afterTree, _, encErr := encoder.EncodeSourceFile(sf)
		if encErr != nil {
			t.Fatalf("post-GC EncodeSourceFile(%q): %v", path, encErr)
		}
		if !bytes.Equal(afterTree, beforeTrees[path]) {
			t.Fatalf("EncodeSourceFile(%q) diverged after GC reclamation (before len=%d, after len=%d)",
				path, len(beforeTrees[path]), len(afterTree))
		}
		var queries []Query
		for _, idx := range nodeIndices[path] {
			queries = append(queries, Query{
				Scope:   Scope{Generation: desc.Generation},
				Request: &NodeRequest{Op: "nodeRecord", Node: NodeRef{File: path, Index: idx}},
			})
		}
		afterRecords, queryErr := session.QueryBatch(t.Context(), queries)
		if queryErr != nil {
			t.Fatalf("post-GC QueryBatch(%q): %v", path, queryErr)
		}
		if len(afterRecords) != len(beforeRecords[path]) {
			t.Fatalf("nodeRecord batch len(%q) = %d, want %d", path, len(afterRecords), len(beforeRecords[path]))
		}
		for i := range afterRecords {
			if !bytes.Equal(afterRecords[i], beforeRecords[path][i]) {
				t.Fatalf("nodeRecord(%q, index=%d) diverged after GC reclamation", path, nodeIndices[path][i])
			}
		}
	}
	if hits := parseHits.Load(); hits != 2 {
		t.Fatalf("post-GC onParse fired %d times, want 2", hits)
	}

	// Verify content-mapped SourceFiles bypass weakSource reuse.
	mappedFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		tsPath: "export const mapped = 1;\n",
	})
	mappedRaw, err := hostfs.CreateProgramFromOptions(false, &core.CompilerOptions{NoLib: core.TSTrue}, []string{tsPath}, hostfs.CreateCompilerHost(root, mappedFS))
	if err != nil {
		t.Fatalf("CreateProgramFromOptions(mapped): %v", err)
	}
	mappedProg := program.NewOwnedFromCompilers([]*compiler.Program{mappedRaw})[0]
	mappedFile := mappedProg.GetSourceFile(tsPath)
	mappedFile.SetContentMapperInfo(ast.ContentMapperSourceFileInfo{
		ContentMapper: "test-mapper",
		OriginalText:  "raw content",
	})
	if canReuseSyntaxSource(mappedFile) {
		t.Fatal("canReuseSyntaxSource(mappedFile) = true, want false for content-mapped SourceFile")
	}
	mappedSession, err := NewSyntaxOnly(t.Context(), mappedProg, []*ast.SourceFile{mappedFile})
	if err != nil {
		t.Fatalf("NewSyntaxOnly(mapped): %v", err)
	}
	defer mappedSession.Close()
	var mappedParses atomic.Int32
	mappedSession.SetOnSyntaxParse(func() { mappedParses.Add(1) })
	mappedDesc, err := mappedSession.Descriptor()
	if err != nil {
		t.Fatalf("Descriptor(mapped): %v", err)
	}
	detached, err := mappedSession.Source(mappedDesc.Generation, tsPath)
	if err != nil || detached == nil {
		t.Fatalf("Source(mapped): sf=%v err=%v", detached, err)
	}
	if detached == mappedFile {
		t.Fatal("expected content-mapped SourceFile to bypass weakSource reuse")
	}
	if mappedParses.Load() != 1 {
		t.Fatalf("content-mapped onParse count = %d, want 1", mappedParses.Load())
	}
}

func TestNewSyntaxOnlyLazyIndexingAndConcurrentLookup(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	pathB := tspath.ResolvePath(root, "b.ts")
	pathA := tspath.ResolvePath(root, "a.ts")
	pathSub := tspath.ResolvePath(root, "sub/c.ts")
	vfs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		pathB:   "export const b = 1;\n",
		pathA:   "export const a = 2;\n",
		pathSub: "export const c = 3;\n",
	})
	rawProg, err := hostfs.CreateProgramFromOptions(
		false,
		&core.CompilerOptions{NoLib: core.TSTrue},
		[]string{pathB, pathA, pathSub},
		hostfs.CreateCompilerHost(root, vfs),
	)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}
	prog := program.NewOwnedFromCompilers([]*compiler.Program{rawProg})[0]
	eligible := []*ast.SourceFile{
		prog.GetSourceFile(pathB),
		prog.GetSourceFile(pathA),
		prog.GetSourceFile(pathSub),
	}
	session, err := NewSyntaxOnly(t.Context(), prog, eligible)
	if err != nil {
		t.Fatalf("NewSyntaxOnly: %v", err)
	}
	defer session.Close()

	// Lazy indexing: neither sorted order nor secondary path index is built
	// eagerly when no Descriptor() or non-canonical lookup has occurred.
	if session.syntax.order != nil {
		t.Fatalf("expected lazy syntax.order to be nil before Descriptor(), got %v", session.syntax.order)
	}
	if session.syntax.byKey != nil {
		t.Fatalf("expected lazy syntax.byKey to be nil before non-canonical lookup, got %v", session.syntax.byKey)
	}

	// Exact canonical lookup hits d.files directly without building byKey or order.
	sfExact, err := session.Source(session.generation, pathA)
	if err != nil || sfExact == nil || sfExact.FileName().AsString() != pathA {
		t.Fatalf("exact Source(%q) = (%v, %v)", pathA, sfExact, err)
	}
	if session.syntax.order != nil || session.syntax.byKey != nil {
		t.Fatalf("exact lookup unexpectedly triggered lazy index: order=%v byKey=%v", session.syntax.order, session.syntax.byKey)
	}

	// Concurrent Descriptor() + non-canonical Source() lookups must populate
	// order and byKey thread-safely (-race clean) with deterministic sorted output.
	nonCanonicalSub := root + "/sub/./c.ts"
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			desc, descErr := session.Descriptor()
			if descErr != nil {
				errs <- fmt.Errorf("Descriptor: %w", descErr)
				return
			}
			got := make([]string, len(desc.Sources))
			for i, src := range desc.Sources {
				got[i] = src.FileName
			}
			want := []string{pathA, pathB, pathSub}
			slices.Sort(want)
			if !slices.Equal(got, want) {
				errs <- fmt.Errorf("Descriptor.Sources = %v, want %v", got, want)
			}
		}()
		go func() {
			defer wg.Done()
			sf, srcErr := session.Source(session.generation, nonCanonicalSub)
			if srcErr != nil || sf == nil {
				errs <- fmt.Errorf("Source(%q) = (%v, %w)", nonCanonicalSub, sf, srcErr)
				return
			}
			if sf.FileName().AsString() != pathSub {
				errs <- fmt.Errorf("Source(%q) resolved to %q, want %q", nonCanonicalSub, sf.FileName().AsString(), pathSub)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	if len(session.syntax.order) != 3 || len(session.syntax.byKey) == 0 {
		t.Fatalf("expected populated lazy indices, got order=%d byKey=%d", len(session.syntax.order), len(session.syntax.byKey))
	}
	if _, err := session.Source(session.generation, tspath.ResolvePath(root, "missing.ts")); err == nil {
		t.Fatal("expected foreign syntax service source error for unknown path")
	}
}
