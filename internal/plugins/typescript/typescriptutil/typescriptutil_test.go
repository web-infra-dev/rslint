package typescriptutil

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

func compileTSUtilProgram(
	t *testing.T,
	files map[string]string,
	entryFile string,
	compilerOpts map[string]any,
) (*ast.SourceFile, *checker.Checker, *program.Program, *core.CompilerOptions, func()) {
	t.Helper()
	rootDir := fixtures.GetRootDir()
	overlay := make(map[string]string, len(files)+1)
	fileNames := make([]string, 0, len(files))
	for name, content := range files {
		overlay[tspath.ResolvePath(rootDir.Dir, name)] = content
		fileNames = append(fileNames, name)
	}
	slices.Sort(fileNames)
	opts := map[string]any{
		"allowJs": true,
		"jsx":     "react",
		"target":  "esnext",
		"module":  "esnext",
		"strict":  true,
		"lib":     []string{"esnext"},
		"types":   []string{},
	}
	for k, v := range compilerOpts {
		opts[k] = v
	}
	tsconfigBytes, err := json.Marshal(map[string]any{
		"compilerOptions": opts,
		"files":           fileNames,
	})
	if err != nil {
		t.Fatalf("marshal tsconfig: %v", err)
	}
	overlay[tspath.ResolvePath(rootDir.Dir, "tsconfig.json")] = string(tsconfigBytes)
	fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), overlay)
	compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	entryPath := tspath.ResolvePath(rootDir.Dir, entryFile)
	sf := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(entryPath))
	if sf == nil {
		t.Fatalf("GetSourceFile(%q) returned nil", entryPath)
	}
	lintProgram := program.NewFromCompiler(compilerProgram)
	tc, release := compilerProgram.GetTypeCheckerForFile(t.Context(), sf)
	return sf, tc, lintProgram, compilerProgram.Options(), release
}

func TestMarkClassicJSXFactoryUses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		fileName         string
		code             string
		compilerOpts     map[string]any
		wantReactUsed    bool
		wantFragmentUsed bool
		hasFragment      bool
	}{
		{
			name:          "tsx file without JSX skips walk and leaves React unused",
			fileName:      "app.tsx",
			code:          `import React from 'react'; export const count: number = 1 + 2;`,
			wantReactUsed: false,
		},
		{
			name:          "jsx file without JSX skips walk and leaves React unused",
			fileName:      "app.jsx",
			code:          `import React from 'react'; export const count = 1 + 2;`,
			wantReactUsed: false,
		},
		{
			name:          "tsx file with element marks React used",
			fileName:      "app.tsx",
			code:          `import React from 'react'; export const el = <div />;`,
			wantReactUsed: true,
		},
		{
			name:             "tsx file with fragment marks React and Fragment used",
			fileName:         "app.tsx",
			code:             `import React, { Fragment } from 'react'; export const el = <></>;`,
			compilerOpts:     map[string]any{"jsx": "react", "jsxFactory": "React.createElement", "jsxFragmentFactory": "Fragment"},
			wantReactUsed:    true,
			wantFragmentUsed: true,
			hasFragment:      true,
		},
		{
			name:          "tsx file with JSX inside interface computed property still marks React used",
			fileName:      "app.tsx",
			code:          `import React from 'react'; declare function k(x: unknown): symbol; export interface I { [k(<div />)]: number; }`,
			wantReactUsed: true,
		},
		{
			name:             "tsx file with fragment inside JSX type argument marks both used",
			fileName:         "app.tsx",
			code:             `import React, { Fragment } from 'react'; declare function k(x: unknown): symbol; declare function Comp<T>(): null; export const el = <Comp<{ [k(<></>)]: number }> />;`,
			compilerOpts:     map[string]any{"jsx": "react", "jsxFactory": "React.createElement", "jsxFragmentFactory": "Fragment"},
			wantReactUsed:    true,
			wantFragmentUsed: true,
			hasFragment:      true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf, typeChecker, lintProgram, opts, release := compileTSUtilProgram(
				t,
				map[string]string{tc.fileName: tc.code},
				tc.fileName,
				tc.compilerOpts,
			)
			defer release()

			ctx := rule.RuleContext{
				SourceFile:  sf,
				TypeChecker: typeChecker,
				Refs:        ruleruntime.NewRefStore(sf, opts, typeChecker, ruleruntime.RefStoreInit{}),
			}.WithFileCache(rule.NewFileCache()).WithProgramBinding(lintProgram)

			manager := scopeanalysis.Get(ctx, scope.Options{CollectReferences: true})
			collected := CollectBaseUnusedVariables(manager, nil)
			jsx := scopeanalysis.JSXRuntimeFor(ctx)
			MarkClassicJSXFactoryUses(ctx, manager, collected, jsx, nil, nil)

			reactLV := collected.Lookup(manager.Global, "React")
			if reactLV == nil {
				t.Fatal("expected React binding in global scope")
			}
			if got := IsVariableUsed(reactLV); got != tc.wantReactUsed {
				t.Errorf("React IsVariableUsed = %v, want %v", got, tc.wantReactUsed)
			}
			if tc.hasFragment {
				fragLV := collected.Lookup(manager.Global, "Fragment")
				if fragLV == nil {
					t.Fatal("expected Fragment binding in global scope")
				}
				if got := IsVariableUsed(fragLV); got != tc.wantFragmentUsed {
					t.Errorf("Fragment IsVariableUsed = %v, want %v", got, tc.wantFragmentUsed)
				}
			}

			// Verify cached UnusedVariables index agrees.
			unusedIdx := UnusedVariables(ctx)
			if got := !unusedIdx.IsValueUnused("React", manager.Global); got != tc.wantReactUsed {
				t.Errorf("UnusedVariables React used = %v, want %v", got, tc.wantReactUsed)
			}
		})
	}

	t.Run("automatic JSX runtime skips classic factory marking in UnusedVariables", func(t *testing.T) {
		t.Parallel()
		sf, typeChecker, lintProgram, opts, release := compileTSUtilProgram(
			t,
			map[string]string{"app.tsx": `import React from 'react'; export const el = <div />;`},
			"app.tsx",
			map[string]any{"jsx": "react-jsx"},
		)
		defer release()

		ctx := rule.RuleContext{
			SourceFile:  sf,
			TypeChecker: typeChecker,
			Refs:        ruleruntime.NewRefStore(sf, opts, typeChecker, ruleruntime.RefStoreInit{}),
		}.WithFileCache(rule.NewFileCache()).WithProgramBinding(lintProgram)

		unusedIdx := UnusedVariables(ctx)
		if !unusedIdx.IsValueUnused("React", unusedIdx.Manager.Global) {
			t.Fatal("automatic JSX runtime must leave unused React import marked unused")
		}
	})
}
