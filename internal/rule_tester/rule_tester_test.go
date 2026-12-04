package rule_tester

import (
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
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
		legacyModulePtrs    = map[*ast.SourceFile]struct{}{}
		overlaySaw          = map[string]string{}
		nonOverlayBaseLenOk = true
	)

	probe := rule.Rule{
		Name: "parse-cache-probe",
		Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
			mu.Lock()
			for _, sf := range ctx.Program().SourceFiles() {
				if ctx.Program().IsSourceFileDefaultLibrary(sf) {
					libPtrs[sf] = struct{}{}
					break
				}
			}
			overlaySaw[ctx.SourceFile.FileName()+"|"+ctx.SourceFile.Text()] = ctx.SourceFile.Text()
			if ctx.SourceFile.FileName() != "/file.ts" {
				if baseFile := ctx.Program().GetSourceFile("/file.ts"); baseFile != nil {
					if len(baseFile.Text()) != 0 {
						nonOverlayBaseLenOk = false
					}
					if ctx.SourceFile.Text() == "const legacy = 5;" {
						legacyModulePtrs[baseFile] = struct{}{}
					} else {
						staticFixturePtrs[baseFile] = struct{}{}
					}
				}
			}
			mu.Unlock()

			return rule.RuleListeners{
				ast.KindIdentifier: func(node *ast.Node) {
					switch node.AsIdentifier().Text {
					case "step1":
						ctx.ReportNodeWithFixes(node, rule.RuleMessage{
							Id:          "fixStep",
							Description: "replace step1",
						}, rule.RuleFixReplace(ctx.SourceFile, node, "step2"))
					case "step2":
						ctx.ReportNodeWithFixes(node, rule.RuleMessage{
							Id:          "fixStep",
							Description: "replace step2",
						}, rule.RuleFixReplace(ctx.SourceFile, node, "done"))
					}
				},
			}
		},
	}

	t.Run("shared-base-and-isolated-overlays", func(t *testing.T) {
		RunRuleTester(
			fixtures.GetRootDir(),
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
				// Different ExternalModuleIndicatorOptions (legacy moduleDetection) must not reuse forced-module ASTs.
				{Code: "const legacy = 5;", TSConfig: "tsconfig.allow-js-legacy-module-detection.json"},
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
		if len(legacyModulePtrs) != 1 {
			t.Errorf("expected legacy moduleDetection case to observe /file.ts, saw %d instances", len(legacyModulePtrs))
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
		sawLegacy := false
		for _, text := range overlaySaw {
			if text == "const delta = 4;" {
				sawDelta = true
			}
			if text == "const legacy = 5;" {
				sawLegacy = true
			}
		}
		if !sawDelta || !sawLegacy {
			t.Errorf("expected TSConfig override cases to execute (delta=%v, legacy=%v)", sawDelta, sawLegacy)
		}
	})
}
