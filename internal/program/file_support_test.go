package program

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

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

func HasInitializedReclaimableCheckersForTest(t *testing.T, raw *compiler.Program) bool {
	t.Helper()
	if raw == nil {
		t.Fatal("expected non-nil *compiler.Program")
	}
	pool, ok := raw.GetCheckerPool().(*reclaimableCheckerPool)
	if !ok || pool == nil {
		t.Fatalf("expected *reclaimableCheckerPool, got %T", raw.GetCheckerPool())
	}
	return pool.view.Load() != nil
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
	reclaimable := newReclaimableCheckerPool(defaultProgram, 1, nil)
	if isDefaultCompilerCheckerPool(reclaimable) {
		t.Fatal("isDefaultCompilerCheckerPool(reclaimableCheckerPool) = true, want false")
	}
	if isDefaultCompilerCheckerPool(nil) {
		t.Fatal("isDefaultCompilerCheckerPool(nil) = true, want false")
	}
}
