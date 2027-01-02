package program

import (
	"context"
	"fmt"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

type stubNonDefaultCheckerPool struct{}

func (stubNonDefaultCheckerPool) GetChecker(context.Context, *ast.SourceFile) (*checker.Checker, func()) {
	return nil, func() {}
}

func TestCompilerOptionsSupportFileName(t *testing.T) {
	tests := []struct {
		name     string
		options  *core.CompilerOptions
		fileName string
		want     bool
	}{
		{name: "nil options", fileName: "index.ts", want: false},
		{name: "TypeScript", options: &core.CompilerOptions{}, fileName: "index.ts", want: true},
		{name: "JavaScript disabled", options: &core.CompilerOptions{}, fileName: "index.js", want: false},
		{name: "JavaScript enabled", options: &core.CompilerOptions{AllowJs: core.TSTrue}, fileName: "index.js", want: true},
		{name: "JSON disabled", options: &core.CompilerOptions{ResolveJsonModule: core.TSFalse}, fileName: "data.json", want: false},
		{name: "JSON enabled", options: &core.CompilerOptions{ResolveJsonModule: core.TSTrue}, fileName: "data.json", want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := CompilerOptionsSupportFileName(test.options, test.fileName); got != test.want {
				t.Fatalf("CompilerOptionsSupportFileName(%q) = %t, want %t", test.fileName, got, test.want)
			}
		})
	}
}

func HasCachedResolvedModuleFileForTest(p *Program, fileName string) bool {
	if !p.IsValid() {
		return false
	}
	_, ok := p.cache.resolvedModuleFiles.Load(fileName)
	return ok
}

func TestIsDefaultCompilerCheckerPool(t *testing.T) {
	const root = "/default-checker-pool-fixture"
	entry := tspath.ResolvePath(root, "index.ts")
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		entry: "export const value: number = 1;\n",
	})
	defaultProgram, err := hostfs.CreateProgramFromOptions(
		false,
		&core.CompilerOptions{NoLib: core.TSTrue},
		[]string{entry},
		hostfs.CreateCompilerHost(root, fsys),
	)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}
	if !isDefaultCompilerCheckerPool(defaultProgram.GetCheckerPool()) {
		t.Fatalf("isDefaultCompilerCheckerPool(defaultProgram.GetCheckerPool()) = false (type %T), want true", defaultProgram.GetCheckerPool())
	}
	if isDefaultCompilerCheckerPool(&stubNonDefaultCheckerPool{}) {
		t.Fatal("isDefaultCompilerCheckerPool(&stubNonDefaultCheckerPool{}) = true, want false")
	}
	if isDefaultCompilerCheckerPool(nil) {
		t.Fatal("isDefaultCompilerCheckerPool(nil) = true, want false")
	}
}

func TestEstimatedCheckerMemoryBytes(t *testing.T) {
	// EstimatedCheckerMemoryBytes returns (0, 0) for nil/source-only Programs and
	// exact graph-unit per-checker estimates without instantiating checkers.
	if per, count := EstimatedCheckerMemoryBytes(nil); per != 0 || count != 0 {
		t.Fatalf("EstimatedCheckerMemoryBytes(nil) = (%d, %d), want (0, 0)", per, count)
	}
	const root = "/estimated-checker-memory-test"
	entries := make(map[string]string, 40)
	names := make([]string, 0, 40)
	for i := range 40 {
		p := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
		entries[p] = fmt.Sprintf("export const v%d = %d;\n", i, i)
		names = append(names, p)
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
	host := hostfs.CreateCompilerHost(root, fsys)
	raw, err := hostfs.CreateProgramFromOptionsLenient(false, &core.CompilerOptions{NoLib: core.TSTrue}, names, host)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	sourceOnly := NewSourceOnlyFromCompiler(raw)
	if per, count := EstimatedCheckerMemoryBytes(sourceOnly); per != 0 || count != 0 {
		t.Fatalf("EstimatedCheckerMemoryBytes(sourceOnly) = (%d, %d), want (0, 0)", per, count)
	}
	typed := NewFromCompiler(raw)
	wantPer := uint64(checkerBaseMemoryBytes) + uint64(40)*uint64(checkerMemoryBytesPerGraphUnit)
	if per, count := EstimatedCheckerMemoryBytes(typed); per != wantPer || count != DefaultMaxCheckers {
		t.Fatalf("EstimatedCheckerMemoryBytes(typed) = (%d, %d), want (%d, %d)", per, count, wantPer, DefaultMaxCheckers)
	}
}
