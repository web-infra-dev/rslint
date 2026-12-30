package rule_tester

import (
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestResolveTestCaseFileName(t *testing.T) {
	t.Parallel()

	first := resolveTestCaseFileName("", false)
	second := resolveTestCaseFileName("", false)
	tsx := resolveTestCaseFileName("", true)

	if first == second {
		t.Fatalf("default test filenames must be unique, got %q twice", first)
	}
	if !strings.HasPrefix(first, "filename-") || !strings.HasSuffix(first, ".ts") {
		t.Fatalf("default TypeScript filename = %q, want filename-<id>.ts", first)
	}
	if !strings.HasPrefix(tsx, "filename-") || !strings.HasSuffix(tsx, ".tsx") {
		t.Fatalf("default TSX filename = %q, want filename-<id>.tsx", tsx)
	}
	if explicit := resolveTestCaseFileName("explicit.jsx", false); explicit != "explicit.jsx" {
		t.Fatalf("explicit filename = %q, want explicit.jsx", explicit)
	}
}

func TestRunRuleTesterPropagatesLanguageOptions(t *testing.T) {
	probe := rule.Rule{
		Name: "language-options-probe",
		Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
			want, _ := options[0].(string)
			return rule.RuleListeners{
				ast.KindExpressionStatement: func(_ *ast.Node) {
					if ctx.LanguageOptions.EffectiveSourceType() != want {
						ctx.ReportRange(core.NewTextRange(0, 1), rule.RuleMessage{
							Id:          "unexpectedSourceType",
							Description: "unexpected source type",
						})
					}
				},
			}
		},
	}

	RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&probe,
		[]ValidTestCase{{
			Code:            `"script";`,
			Options:         []any{"script"},
			LanguageOptions: rule.LanguageOptions{SourceType: "script"},
		}},
		[]InvalidTestCase{{
			Code:            `"script";`,
			Options:         []any{"script"},
			LanguageOptions: rule.LanguageOptions{SourceType: "module"},
			Errors: []InvalidTestCaseError{{
				MessageId: "unexpectedSourceType",
				Line:      1,
				Column:    1,
				EndLine:   1,
				EndColumn: 2,
			}},
		}},
	)
}

func TestRunRuleTesterParseCacheIsolation(t *testing.T) {
	t.Parallel()

	var (
		mu                  sync.Mutex
		libPtrs             = map[*ast.SourceFile]struct{}{}
		staticFixturePtrs   = map[*ast.SourceFile]struct{}{}
		forcedModulePtrs    = map[*ast.SourceFile]struct{}{}
		staticModuleFlags   = map[bool]struct{}{}
		forcedModuleFlags   = map[bool]struct{}{}
		overlaySaw          = map[string]string{}
		nonOverlayBaseLenOk = true
	)

	probe := rule.Rule{
		Name: "parse-cache-probe",
		Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
			mu.Lock()
			for _, sf := range lintprogram.FromContext(&ctx).SourceFiles() {
				if lintprogram.FromContext(&ctx).IsSourceFileDefaultLibrary(sf) {
					libPtrs[sf] = struct{}{}
					break
				}
			}
			overlaySaw[ctx.SourceFile.FileName().AsString()+"|"+ctx.SourceFile.Text()] = ctx.SourceFile.Text()
			if ctx.SourceFile.FileName() != "/file.ts" {
				if baseFile := lintprogram.FromContext(&ctx).GetSourceFile("/file.ts"); baseFile != nil {
					if len(baseFile.Text()) != 0 {
						nonOverlayBaseLenOk = false
					}
					isExternal := ast.IsExternalModule(baseFile)
					if ctx.SourceFile.Text() == "const forced = 5;" {
						forcedModulePtrs[baseFile] = struct{}{}
						forcedModuleFlags[isExternal] = struct{}{}
					} else {
						staticFixturePtrs[baseFile] = struct{}{}
						staticModuleFlags[isExternal] = struct{}{}
					}
				}
			}
			mu.Unlock()

			return rule.RuleListeners{
				ast.KindIdentifier: func(node *ast.Node) {
					switch node.AsIdentifier().Text {
					case "step1":
						ctx.ReportNodeWithDeferredFixes(node, rule.RuleMessage{
							Id:          "fixStep",
							Description: "replace step1",
						}, func() []rule.RuleFix {
							return []rule.RuleFix{rule.RuleFixReplace(ctx.SourceFile, node, "step2")}
						})
					case "step2":
						ctx.ReportNodeWithDeferredFixes(node, rule.RuleMessage{
							Id:          "fixStep",
							Description: "replace step2",
						}, func() []rule.RuleFix {
							return []rule.RuleFix{rule.RuleFixReplace(ctx.SourceFile, node, "done")}
						})
					}
				},
			}
		},
	}

	baseRoot := fixtures.GetRootDir()
	root := Root{
		Dir: baseRoot.Dir,
		FS: hostfs.NewOverlayVFS(baseRoot.FS, map[string]string{
			tspath.ResolvePath(baseRoot.Dir, "tsconfig.force-module.json"): `{"extends":"./tsconfig.json","compilerOptions":{"moduleDetection":"force"}}`,
		}),
	}

	t.Run("shared-base-and-isolated-overlays", func(t *testing.T) {
		RunRuleTester(
			root,
			"tsconfig.json",
			t,
			&probe,
			[]ValidTestCase{
				// Overlay an existing fixture filename with different contents in parallel.
				{FileName: "file.ts", Code: "const alpha = 1;"},
				{FileName: "file.ts", Code: "const beta = 2;"},
				// Non-overlaid cases running alongside file.ts overlays share /file.ts.
				{Code: "const gamma = 3;"},
				// Different TSConfig override sharing the same ExternalModuleIndicatorOptions.
				{Code: "const delta = 4;", TSConfig: "tsconfig.unstrict.json"},
				// Different ExternalModuleIndicatorOptions (moduleDetection: force) must not reuse auto-mode ASTs.
				{Code: "const forced = 5;", TSConfig: "tsconfig.force-module.json"},
			},
			[]InvalidTestCase{
				// Multi-pass autofix on the same explicit filename must re-parse each fixed revision.
				{
					FileName: "file.ts",
					Code:     "const x = step1;",
					Output:   []string{"const x = step2;", "const x = done;"},
					Errors: []InvalidTestCaseError{{
						MessageId: "fixStep",
						Line:      1,
						Column:    11,
						EndLine:   1,
						EndColumn: 16,
					}},
				},
			},
		)
	})

	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		if os.Getenv("RSLINT_DISABLE_PARSE_CACHE") == "" {
			if len(libPtrs) != 1 {
				t.Errorf("expected default library SourceFile to be shared across cases, saw %d distinct instances", len(libPtrs))
			}
			if len(staticFixturePtrs) != 1 {
				t.Errorf("expected static fixture /file.ts to be shared across non-overlaid cases, saw %d distinct instances", len(staticFixturePtrs))
			}
		}
		if len(forcedModulePtrs) != 1 {
			t.Errorf("expected forced moduleDetection case to observe /file.ts, saw %d instances", len(forcedModulePtrs))
		}
		for ptr := range forcedModulePtrs {
			if _, reused := staticFixturePtrs[ptr]; reused {
				t.Error("forced moduleDetection case reused /file.ts AST parsed under default moduleDetection")
			}
		}
		if _, hasFalse := staticModuleFlags[false]; !hasFalse || len(staticModuleFlags) != 1 {
			t.Errorf("expected default/unstrict /file.ts to have IsExternalModule=false, got %v", staticModuleFlags)
		}
		if _, hasTrue := forcedModuleFlags[true]; !hasTrue || len(forcedModuleFlags) != 1 {
			t.Errorf("expected forced-module /file.ts to have IsExternalModule=true, got %v", forcedModuleFlags)
		}
		if !nonOverlayBaseLenOk {
			t.Error("non-overlaid case observed modified /file.ts content from another case's overlay")
		}
		for _, want := range []string{
			"/file.ts|const alpha = 1;",
			"/file.ts|const beta = 2;",
			"/file.ts|const x = step1;",
			"/file.ts|const x = step2;",
			"/file.ts|const x = done;",
		} {
			if _, ok := overlaySaw[want]; !ok {
				t.Errorf("expected overlaid source %q to be observed without stale cache reuse", want)
			}
		}
		sawDelta := false
		sawForced := false
		for _, text := range overlaySaw {
			if text == "const delta = 4;" {
				sawDelta = true
			}
			if text == "const forced = 5;" {
				sawForced = true
			}
		}
		if !sawDelta || !sawForced {
			t.Errorf("expected TSConfig override cases to execute (delta=%v, forced=%v)", sawDelta, sawForced)
		}
	})
}
