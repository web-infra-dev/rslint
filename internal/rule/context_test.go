package rule

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
)

type stubDisableManager struct {
	disabled func(ruleName string, pos int) bool
}

func (s stubDisableManager) IsRuleDisabled(ruleName string, pos int) bool {
	return s.disabled != nil && s.disabled(ruleName, pos)
}

type stubProgramBinding struct {
	valid    bool
	owned    *ast.SourceFile
	observed int
}

func (s *stubProgramBinding) IsValid() bool {
	return s.valid
}

func (s *stubProgramBinding) OwnsSourceFile(sf *ast.SourceFile) bool {
	return s.owned == nil || s.owned == sf
}

func (s *stubProgramBinding) ObserveRuleAccess() {
	s.observed++
}

func TestRuleContextReportWithoutReporterPanics(t *testing.T) {
	textRange := core.NewTextRange(0, 0)
	message := RuleMessage{Description: "must not be dropped silently"}
	tests := []struct {
		name   string
		report func(*RuleContext)
	}{
		{name: "range", report: func(ctx *RuleContext) { ctx.ReportRange(textRange, message) }},
		{name: "range fixes", report: func(ctx *RuleContext) { ctx.ReportRangeWithFixes(textRange, message) }},
		{name: "range suggestions", report: func(ctx *RuleContext) { ctx.ReportRangeWithSuggestions(textRange, message) }},
		{name: "range combined", report: func(ctx *RuleContext) { ctx.ReportRangeWithFixesAndSuggestions(textRange, message, nil, nil) }},
		{name: "range deferred fixes", report: func(ctx *RuleContext) {
			ctx.ReportRangeWithDeferredFixes(textRange, message, func() []RuleFix { return nil })
		}},
		{name: "range deferred suggestions", report: func(ctx *RuleContext) {
			ctx.ReportRangeWithDeferredSuggestions(textRange, message, func() []RuleSuggestion { return nil })
		}},
		{name: "range deferred combined", report: func(ctx *RuleContext) {
			ctx.ReportRangeWithDeferredFixesAndSuggestions(
				textRange,
				message,
				func() []RuleFix { return nil },
				func() []RuleSuggestion { return nil },
			)
		}},
		{name: "node", report: func(ctx *RuleContext) { ctx.ReportNode(nil, message) }},
		{name: "node fixes", report: func(ctx *RuleContext) { ctx.ReportNodeWithFixes(nil, message) }},
		{name: "node suggestions", report: func(ctx *RuleContext) { ctx.ReportNodeWithSuggestions(nil, message) }},
		{name: "node combined", report: func(ctx *RuleContext) { ctx.ReportNodeWithFixesAndSuggestions(nil, message, nil, nil) }},
		{name: "node deferred fixes", report: func(ctx *RuleContext) {
			ctx.ReportNodeWithDeferredFixes(nil, message, func() []RuleFix { return nil })
		}},
		{name: "node deferred suggestions", report: func(ctx *RuleContext) {
			ctx.ReportNodeWithDeferredSuggestions(nil, message, func() []RuleSuggestion { return nil })
		}},
		{name: "node deferred combined", report: func(ctx *RuleContext) {
			ctx.ReportNodeWithDeferredFixesAndSuggestions(
				nil,
				message,
				func() []RuleFix { return nil },
				func() []RuleSuggestion { return nil },
			)
		}},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			defer func() {
				got := recover()
				if got != "rule: uninitialized RuleContext reporter" {
					t.Fatalf("panic = %v, want uninitialized reporter failure", got)
				}
			}()

			var ctx RuleContext
			testCase.report(&ctx)
		})
	}
}

func TestEditDemandValidation(t *testing.T) {
	if !EditDemand(0).IsValid() {
		t.Fatal("zero demand should be valid")
	}
	if !EditDemandAll.IsValid() {
		t.Fatal("all supported edit kinds should be valid")
	}
	if EditDemand(1 << 7).IsValid() {
		t.Fatal("unknown edit kind should be invalid")
	}
}

func TestRuleContextRejectsInvalidDiagnosticConsumer(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, "const value = 1;", core.ScriptKindTS)

	tests := []struct {
		name     string
		consumer DiagnosticConsumer
	}{
		{name: "missing report callback"},
		{
			name: "unknown edit kind",
			consumer: DiagnosticConsumer{
				Demand: EditDemand(1 << 7),
				Report: func(RuleDiagnostic) {},
			},
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("expected invalid diagnostic consumer to panic")
				}
			}()
			RuleContext{SourceFile: sourceFile}.WithDiagnosticConsumer(
				"test",
				SeverityWarning,
				testCase.consumer,
			)
		})
	}
}

func TestDeferredReportsRejectNilBuilder(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, "const value = 1;", core.ScriptKindTS)
	ctx := RuleContext{SourceFile: sourceFile}.WithDiagnosticConsumer(
		"test",
		SeverityWarning,
		DiagnosticConsumer{Report: func(RuleDiagnostic) {}},
	)
	textRange := core.NewTextRange(0, 0)
	message := RuleMessage{Description: "report"}

	tests := []struct {
		name   string
		report func()
	}{
		{name: "range fixes", report: func() { ctx.ReportRangeWithDeferredFixes(textRange, message, nil) }},
		{name: "range suggestions", report: func() { ctx.ReportRangeWithDeferredSuggestions(textRange, message, nil) }},
		{name: "range combined fixes", report: func() {
			ctx.ReportRangeWithDeferredFixesAndSuggestions(textRange, message, nil, func() []RuleSuggestion { return nil })
		}},
		{name: "range combined suggestions", report: func() {
			ctx.ReportRangeWithDeferredFixesAndSuggestions(textRange, message, func() []RuleFix { return nil }, nil)
		}},
		{name: "node fixes", report: func() { ctx.ReportNodeWithDeferredFixes(nil, message, nil) }},
		{name: "node suggestions", report: func() { ctx.ReportNodeWithDeferredSuggestions(nil, message, nil) }},
		{name: "node combined fixes", report: func() {
			ctx.ReportNodeWithDeferredFixesAndSuggestions(nil, message, nil, func() []RuleSuggestion { return nil })
		}},
		{name: "node combined suggestions", report: func() {
			ctx.ReportNodeWithDeferredFixesAndSuggestions(nil, message, func() []RuleFix { return nil }, nil)
		}},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("expected nil deferred builder to panic")
				}
			}()
			testCase.report()
		})
	}
}

func TestDeferredFixesAndSuggestionsDemand(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, "const value = 1;", core.ScriptKindTS)
	textRange := core.NewTextRange(0, 5)
	message := RuleMessage{Id: "combined", Description: "combined report"}
	fix := RuleFixReplaceRange(textRange, "let")
	suggestion := RuleSuggestion{
		Message:  RuleMessage{Id: "suggestion", Description: "use let"},
		FixesArr: []RuleFix{fix},
	}

	tests := []struct {
		name               string
		demand             EditDemand
		wantFixBuilder     int
		wantSuggestBuilder int
		wantFixes          bool
		wantSuggestions    bool
	}{
		{name: "diagnostics only", demand: EditDemandNone},
		{name: "autofix", demand: EditDemandAutofix, wantFixBuilder: 1, wantFixes: true},
		{name: "suggestions", demand: EditDemandSuggestion, wantSuggestBuilder: 1, wantSuggestions: true},
		{
			name:               "all edits",
			demand:             EditDemandAll,
			wantFixBuilder:     1,
			wantSuggestBuilder: 1,
			wantFixes:          true,
			wantSuggestions:    true,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			fixBuilderCalls := 0
			suggestionBuilderCalls := 0
			var got []RuleDiagnostic
			ctx := RuleContext{
				SourceFile: sourceFile,
			}.WithDiagnosticConsumer("test", SeverityWarning, DiagnosticConsumer{
				Demand: testCase.demand,
				Report: func(diagnostic RuleDiagnostic) {
					got = append(got, diagnostic)
				},
			})
			if ctx.WantsEdits() != (testCase.wantFixes || testCase.wantSuggestions) {
				t.Fatalf("unexpected edit demand for %s", testCase.name)
			}

			ctx.ReportRangeWithDeferredFixesAndSuggestions(
				textRange,
				message,
				func() []RuleFix {
					fixBuilderCalls++
					return []RuleFix{fix}
				},
				func() []RuleSuggestion {
					suggestionBuilderCalls++
					return []RuleSuggestion{suggestion}
				},
			)

			if fixBuilderCalls != testCase.wantFixBuilder {
				t.Errorf("fix builder calls = %d, want %d", fixBuilderCalls, testCase.wantFixBuilder)
			}
			if suggestionBuilderCalls != testCase.wantSuggestBuilder {
				t.Errorf("suggestion builder calls = %d, want %d", suggestionBuilderCalls, testCase.wantSuggestBuilder)
			}
			if len(got) != 1 {
				t.Fatalf("diagnostics = %d, want 1", len(got))
			}
			if got[0].Range != textRange || !reflect.DeepEqual(got[0].Message, message) {
				t.Errorf("diagnostic identity changed: %#v", got[0])
			}
			if (got[0].FixesPtr != nil) != testCase.wantFixes {
				t.Errorf("fix presence = %v, want %v", got[0].FixesPtr != nil, testCase.wantFixes)
			} else if testCase.wantFixes && !reflect.DeepEqual(*got[0].FixesPtr, []RuleFix{fix}) {
				t.Errorf("fixes = %#v, want %#v", *got[0].FixesPtr, []RuleFix{fix})
			}
			if (got[0].Suggestions != nil) != testCase.wantSuggestions {
				t.Errorf("suggestion presence = %v, want %v", got[0].Suggestions != nil, testCase.wantSuggestions)
			} else if testCase.wantSuggestions && !reflect.DeepEqual(*got[0].Suggestions, []RuleSuggestion{suggestion}) {
				t.Errorf("suggestions = %#v, want %#v", *got[0].Suggestions, []RuleSuggestion{suggestion})
			}
		})
	}
}

func TestDeferredFixesAndSuggestionsAttachOnlyNonEmptyCategories(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, "const value = 1;", core.ScriptKindTS)
	textRange := core.NewTextRange(0, 5)
	message := RuleMessage{Id: "combined", Description: "combined report"}
	fix := RuleFixReplaceRange(textRange, "let")
	suggestion := RuleSuggestion{
		Message:  RuleMessage{Id: "suggestion", Description: "use let"},
		FixesArr: []RuleFix{fix},
	}

	tests := []struct {
		name            string
		fixes           []RuleFix
		suggestions     []RuleSuggestion
		wantFixes       bool
		wantSuggestions bool
	}{
		{
			name:      "fixes only",
			fixes:     []RuleFix{fix},
			wantFixes: true,
		},
		{
			name:            "suggestions only",
			suggestions:     []RuleSuggestion{suggestion},
			wantSuggestions: true,
		},
		{name: "both empty"},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			var got []RuleDiagnostic
			ctx := RuleContext{
				SourceFile: sourceFile,
			}.WithDiagnosticConsumer("test", SeverityWarning, DiagnosticConsumer{
				Demand: EditDemandAll,
				Report: func(diagnostic RuleDiagnostic) {
					got = append(got, diagnostic)
				},
			})

			ctx.ReportRangeWithDeferredFixesAndSuggestions(
				textRange,
				message,
				func() []RuleFix { return testCase.fixes },
				func() []RuleSuggestion { return testCase.suggestions },
			)

			if len(got) != 1 {
				t.Fatalf("diagnostics = %d, want 1", len(got))
			}
			if got[0].Range != textRange || !reflect.DeepEqual(got[0].Message, message) {
				t.Errorf("diagnostic identity changed: %#v", got[0])
			}
			if (got[0].FixesPtr != nil) != testCase.wantFixes {
				t.Errorf("fix presence = %v, want %v", got[0].FixesPtr != nil, testCase.wantFixes)
			} else if testCase.wantFixes && !reflect.DeepEqual(*got[0].FixesPtr, testCase.fixes) {
				t.Errorf("fixes = %#v, want %#v", *got[0].FixesPtr, testCase.fixes)
			}
			if (got[0].Suggestions != nil) != testCase.wantSuggestions {
				t.Errorf("suggestion presence = %v, want %v", got[0].Suggestions != nil, testCase.wantSuggestions)
			} else if testCase.wantSuggestions &&
				!reflect.DeepEqual(*got[0].Suggestions, testCase.suggestions) {
				t.Errorf("suggestions = %#v, want %#v", *got[0].Suggestions, testCase.suggestions)
			}
		})
	}
}

func TestNodeDeferredFixesAndSuggestionsSkipsSuppressedBuilders(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, "const visible = 1;\n// rslint-disable-next-line test\nconst blocked = 2;\n", core.ScriptKindTS)
	if sourceFile.Statements == nil || len(sourceFile.Statements.Nodes) != 2 {
		t.Fatal("suppression fixture did not parse into two statements")
	}

	fixBuilderCalls := 0
	suggestionBuilderCalls := 0
	var got []RuleDiagnostic
	blockedNode := sourceFile.Statements.Nodes[1]
	blockedPos := trimNodeTextRange(sourceFile, blockedNode).Pos()
	ctx := RuleContext{
		SourceFile: sourceFile,
		DisableManager: WrapDisableManager(stubDisableManager{
			disabled: func(ruleName string, pos int) bool {
				return ruleName == "test" && pos == blockedPos
			},
		}),
	}.WithDiagnosticConsumer("test", SeverityWarning, DiagnosticConsumer{
		Demand: EditDemandAll,
		Report: func(diagnostic RuleDiagnostic) {
			got = append(got, diagnostic)
		},
	})
	report := func(node *ast.Node) {
		ctx.ReportNodeWithDeferredFixesAndSuggestions(
			node,
			RuleMessage{Description: "report"},
			func() []RuleFix {
				fixBuilderCalls++
				return nil
			},
			func() []RuleSuggestion {
				suggestionBuilderCalls++
				return nil
			},
		)
	}

	report(sourceFile.Statements.Nodes[0])
	report(sourceFile.Statements.Nodes[1])

	if len(got) != 1 {
		t.Fatalf("diagnostics = %d, want only the unsuppressed diagnostic", len(got))
	}
	visibleNode := sourceFile.Statements.Nodes[0]
	wantRange := core.NewTextRange(visibleNode.Pos(), visibleNode.End())
	if got[0].Range != wantRange {
		t.Fatalf("reported range = %v, want visible node range %v", got[0].Range, wantRange)
	}
	if fixBuilderCalls != 1 || suggestionBuilderCalls != 1 {
		t.Fatalf(
			"builder calls = fixes %d, suggestions %d; want one call each for only the unsuppressed diagnostic",
			fixBuilderCalls,
			suggestionBuilderCalls,
		)
	}
	if got[0].FixesPtr != nil || got[0].Suggestions != nil {
		t.Fatalf("empty builders should attach no artifacts: %#v", got[0])
	}
}

func TestWithReporterPreservesAllEditArtifacts(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, "const value = 1;", core.ScriptKindTS)
	textRange := core.NewTextRange(0, 5)
	fix := RuleFixReplaceRange(textRange, "let")
	builderCalls := 0
	var got []RuleDiagnostic

	ctx := RuleContext{
		SourceFile: sourceFile,
	}.WithReporter("test", SeverityWarning, func(d RuleDiagnostic) {
		got = append(got, d)
	})
	ctx.ReportRangeWithDeferredFixes(textRange, RuleMessage{Description: "report"}, func() []RuleFix {
		builderCalls++
		return []RuleFix{fix}
	})

	if builderCalls != 1 {
		t.Fatalf("builder calls = %d, want 1", builderCalls)
	}
	if len(got) != 1 || got[0].FixesPtr == nil || !reflect.DeepEqual(*got[0].FixesPtr, []RuleFix{fix}) {
		t.Fatalf("WithReporter should preserve all edit artifacts, got %#v", got)
	}
}

func TestProgramBindingInvariants(t *testing.T) {
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/a.ts",
		PathKey:  "/a.ts",
	}, "const x = 1;", core.ScriptKindTS)
	otherSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/b.ts",
		PathKey:  "/b.ts",
	}, "const y = 2;", core.ScriptKindTS)

	var nilCtx *RuleContext
	if nilCtx.ProgramBinding() != nil {
		t.Fatal("nil RuleContext.ProgramBinding() must return nil")
	}

	empty := RuleContext{SourceFile: sf}
	if empty.ProgramBinding() != nil {
		t.Fatal("unbound RuleContext.ProgramBinding() must return nil")
	}
	if empty.HasBOM() {
		t.Fatal("nil BOM must return false")
	}

	binding1 := &stubProgramBinding{valid: true, owned: sf}
	binding2 := &stubProgramBinding{valid: true, owned: sf}
	bound := empty.WithProgramBinding(binding1)
	if binding1.observed != 0 {
		t.Fatal("WithProgramBinding must not record a rule access")
	}
	// Rebinding to the exact same binding is allowed.
	_ = bound.WithProgramBinding(binding1)
	if got := bound.ProgramBinding(); got != binding1 || binding1.observed != 1 {
		t.Fatalf("ProgramBinding() = %v (observed=%d), want binding1 (observed=1)", got, binding1.observed)
	}

	assertPanics := func(name string, want string, fn func()) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			defer func() {
				if got := recover(); got != want {
					t.Fatalf("panic = %v, want %q", got, want)
				}
			}()
			fn()
		})
	}
	assertPanics("rebind to different program", "rule: cannot rebind RuleContext to a different Program", func() {
		_ = bound.WithProgramBinding(binding2)
	})
	assertPanics("rebind to nil", "rule: cannot rebind RuleContext to a different Program", func() {
		_ = bound.WithProgramBinding(nil)
	})
	assertPanics("bind invalid program", "rule: cannot bind RuleContext to an invalid Program", func() {
		_ = empty.WithProgramBinding(&stubProgramBinding{valid: false})
	})
	assertPanics("bind foreign source file", "rule: RuleContext source file does not belong to Program", func() {
		_ = (RuleContext{SourceFile: otherSF}).WithProgramBinding(binding1)
	})
}

func TestNilStoreHandlesReturnZeroValues(t *testing.T) {
	t.Parallel()

	ctx := RuleContext{}
	if ctx.Comments != nil || ctx.Refs != nil || ctx.DisableManager != nil || ctx.BOM != nil {
		t.Fatal("zero RuleContext store handles must compare equal to nil")
	}
	if WrapCommentStore(nil) != nil || WrapRefStore(nil) != nil || WrapDisableManager(nil) != nil || WrapSourceBOM(nil) != nil {
		t.Fatal("Wrap*(nil) must return nil handles")
	}

	// Verify both nil handles and zero-value handles with nil backends return
	// zero values for every method without panicking.
	for _, tc := range []struct {
		name     string
		comments *CommentStore
		disable  *DisableManager
		bom      *SourceBOM
		refs     *RefStore
	}{
		{name: "nil handles"},
		{name: "zero-value handles", comments: &CommentStore{}, disable: &DisableManager{}, bom: &SourceBOM{}, refs: &RefStore{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.comments.All(); got != nil {
				t.Fatalf("Comments.All() = %v, want nil", got)
			}
			if tc.disable.IsRuleDisabled("no-console", 0) {
				t.Fatal("DisableManager.IsRuleDisabled() = true, want false")
			}
			if tc.bom.Observed() || tc.bom.Value() {
				t.Fatal("SourceBOM Observed/Value = true, want false")
			}
			if tc.refs.References(nil) != nil ||
				tc.refs.Resolve(nil) != nil ||
				tc.refs.ResolveTypeOrNamespace(nil) != nil ||
				tc.refs.ResolveInFile(nil) != nil ||
				tc.refs.ResolveInFileWithMeaning(nil, 0) != nil ||
				tc.refs.ResolveNameInFile(nil, "x") != nil ||
				tc.refs.ResolveNameInFileWithMeaning(nil, "x", 0) != nil ||
				tc.refs.HasImplicitWrapperBinding("require") ||
				tc.refs.IsDefinedInFile(nil) ||
				tc.refs.IsNameDefinedInFile(nil, "x") ||
				tc.refs.IsNameDefinedInFileWithMeaning(nil, "x", 0) ||
				tc.refs.IsGlobalNameReference(nil, "x", 0) ||
				tc.refs.IsGlobalReference(nil) ||
				tc.refs.HasNonGlobalProgramScope() {
				t.Fatal("nil/zero RefStore returned non-zero value")
			}
		})
	}
}

func assertPanicContains(t *testing.T, fn func(), wantSubstrings ...string) {
	t.Helper()
	var recovered any
	func() {
		defer func() {
			recovered = recover()
		}()
		fn()
	}()
	if recovered == nil {
		t.Fatalf("expected panic containing %q, got none", wantSubstrings)
	}
	msg := fmt.Sprint(recovered)
	for _, sub := range wantSubstrings {
		if !strings.Contains(msg, sub) {
			t.Fatalf("panic = %q, want substring %q", msg, sub)
		}
	}
}

func TestRuleContextReportNodeValidation(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/a.ts",
		PathKey:  "/a.ts",
	}, "const a = '😀';", core.ScriptKindTS)
	foreignFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/b.ts",
		PathKey:  "/b.ts",
	}, "const b = 2;", core.ScriptKindTS)
	reparsedSamePath := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/a.ts",
		PathKey:  "/a.ts",
	}, "const a = '😀';", core.ScriptKindTS)

	foreignNode := foreignFile.Statements.Nodes[0]
	reparsedNode := reparsedSamePath.Statements.Nodes[0]
	detachedNode := ast.NewNodeFactory(ast.NodeFactoryHooks{}).NewIdentifier("x")
	detachedNode.Loc = core.NewTextRange(0, 1)

	badLocUndefined := &ast.Node{Kind: ast.KindIdentifier, Parent: sourceFile.AsNode(), Loc: core.UndefinedTextRange()}
	badLocInverted := &ast.Node{Kind: ast.KindIdentifier, Parent: sourceFile.AsNode(), Loc: core.NewTextRange(5, 2)}
	badLocPastEOF := &ast.Node{Kind: ast.KindIdentifier, Parent: sourceFile.AsNode(), Loc: core.NewTextRange(0, len(sourceFile.Text())+1)}
	// Emoji "😀" occupies bytes [11, 15) in "const a = '😀';".
	badLocMidUTF8 := &ast.Node{Kind: ast.KindIdentifier, Parent: sourceFile.AsNode(), Loc: core.NewTextRange(12, 15)}

	message := RuleMessage{Id: "test", Description: "test"}
	builderCalls := 0
	newCtx := func() RuleContext {
		return RuleContext{
			SourceFile: sourceFile,
			// Even when DisableManager would suppress every diagnostic,
			// contract violations must fail fast before suppression.
			DisableManager: WrapDisableManager(stubDisableManager{
				disabled: func(string, int) bool { return true },
			}),
		}.WithDiagnosticConsumer("my-rule", SeverityError, DiagnosticConsumer{
			Demand: EditDemandAll,
			Report: func(RuleDiagnostic) {
				t.Fatal("invalid report must not reach consumer")
			},
		})
	}

	reportMethods := []struct {
		name string
		call func(ctx *RuleContext, node *ast.Node)
	}{
		{name: "ReportNode", call: func(ctx *RuleContext, n *ast.Node) { ctx.ReportNode(n, message) }},
		{name: "ReportNodeWithFixes", call: func(ctx *RuleContext, n *ast.Node) { ctx.ReportNodeWithFixes(n, message) }},
		{name: "ReportNodeWithSuggestions", call: func(ctx *RuleContext, n *ast.Node) { ctx.ReportNodeWithSuggestions(n, message) }},
		{name: "ReportNodeWithFixesAndSuggestions", call: func(ctx *RuleContext, n *ast.Node) {
			ctx.ReportNodeWithFixesAndSuggestions(n, message, nil, nil)
		}},
		{name: "ReportNodeWithDeferredFixes", call: func(ctx *RuleContext, n *ast.Node) {
			ctx.ReportNodeWithDeferredFixes(n, message, func() []RuleFix {
				builderCalls++
				return nil
			})
		}},
		{name: "ReportNodeWithDeferredSuggestions", call: func(ctx *RuleContext, n *ast.Node) {
			ctx.ReportNodeWithDeferredSuggestions(n, message, func() []RuleSuggestion {
				builderCalls++
				return nil
			})
		}},
		{name: "ReportNodeWithDeferredFixesAndSuggestions", call: func(ctx *RuleContext, n *ast.Node) {
			ctx.ReportNodeWithDeferredFixesAndSuggestions(
				n,
				message,
				func() []RuleFix {
					builderCalls++
					return nil
				},
				func() []RuleSuggestion {
					builderCalls++
					return nil
				},
			)
		}},
		{name: "ReportNodeWithFixesOrSuggestions(fix)", call: func(ctx *RuleContext, n *ast.Node) {
			ReportNodeWithFixesOrSuggestions(*ctx, n, true, message, message)
		}},
		{name: "ReportNodeWithFixesOrSuggestions(suggestion)", call: func(ctx *RuleContext, n *ast.Node) {
			ReportNodeWithFixesOrSuggestions(*ctx, n, false, message, message)
		}},
	}

	invalidNodes := []struct {
		name           string
		node           *ast.Node
		wantSubstrings []string
	}{
		{name: "nil node", node: nil, wantSubstrings: []string{`"my-rule"`, "cannot report nil node"}},
		{name: "foreign source file", node: foreignNode, wantSubstrings: []string{`"my-rule"`, "foreign source file", `"/b.ts"`, `"/a.ts"`}},
		{name: "different parse of same path", node: reparsedNode, wantSubstrings: []string{`"my-rule"`, "foreign source file", `"/a.ts"`}},
		{name: "detached synthetic node", node: detachedNode, wantSubstrings: []string{`"my-rule"`, "detached/synthetic node", `"/a.ts"`}},
		{name: "undefined loc", node: badLocUndefined, wantSubstrings: []string{`"my-rule"`, "invalid diagnostic range [-1, -1)", "len=17"}},
		{name: "inverted loc", node: badLocInverted, wantSubstrings: []string{`"my-rule"`, "invalid diagnostic range [5, 2)", "len=17"}},
		{name: "past EOF loc", node: badLocPastEOF, wantSubstrings: []string{`"my-rule"`, "invalid diagnostic range [0, 18)", "len=17"}},
		{name: "mid UTF-8 loc", node: badLocMidUTF8, wantSubstrings: []string{`"my-rule"`, "splits a UTF-8 rune", "[12, 15)", "len=17"}},
	}

	for _, tc := range invalidNodes {
		t.Run(tc.name, func(t *testing.T) {
			for _, method := range reportMethods {
				t.Run(method.name, func(t *testing.T) {
					ctx := newCtx()
					assertPanicContains(t, func() {
						method.call(&ctx, tc.node)
					}, tc.wantSubstrings...)
				})
			}
		})
	}
	if builderCalls != 0 {
		t.Fatalf("deferred builders ran %d times on invalid node reports, want 0", builderCalls)
	}

	t.Run("cleared SourceFile after WithReporter panics clearly", func(t *testing.T) {
		ctx := newCtx()
		ctx.SourceFile = nil
		assertPanicContains(t, func() {
			ctx.ReportRange(core.NewTextRange(0, 0), message)
		}, "rule: reporter requires a source file")
	})
}

func TestRuleContextReportNodeValidEdgeCases(t *testing.T) {
	t.Run("SourceFile and EndOfFileToken on normal, empty, and whitespace-only files", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			code string
		}{
			{name: "normal", code: "const x = 1;  "},
			{name: "empty", code: ""},
			{name: "whitespace only", code: "   \n\t"},
			{name: "comment only", code: "// trailing comment"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
					FileName: "/edge.ts",
					PathKey:  "/edge.ts",
				}, tc.code, core.ScriptKindTS)
				var got []RuleDiagnostic
				ctx := RuleContext{SourceFile: sf}.WithReporter("edge-rule", SeverityError, func(d RuleDiagnostic) {
					got = append(got, d)
				})
				ctx.ReportNode(sf.AsNode(), RuleMessage{Description: "sf"})
				ctx.ReportNode(sf.EndOfFileToken, RuleMessage{Description: "eof"})
				if len(got) != 2 {
					t.Fatalf("diagnostics = %d, want 2", len(got))
				}
				for i, d := range got {
					if d.Range.Pos() < 0 || d.Range.End() < d.Range.Pos() || d.Range.End() > len(tc.code) {
						t.Fatalf("diagnostic %d range = %v out of bounds for len %d", i, d.Range, len(tc.code))
					}
				}
			})
		}
	})

	t.Run("JSDoc comment, tag, lazy TS JSDoc, and conflict-marker JSDocText stay non-inverted", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			opts       ast.SourceFileParseOptions
			code       string
			scriptKind core.ScriptKind
		}{
			{
				name:       "JS eager JSDoc",
				opts:       ast.SourceFileParseOptions{FileName: "/jsdoc.js", PathKey: "/jsdoc.js"},
				code:       "/** @param {number} x */\nfunction f(x) {}",
				scriptKind: core.ScriptKindJS,
			},
			{
				name:       "TS lazy JSDoc",
				opts:       ast.SourceFileParseOptions{FileName: "/jsdoc.ts", PathKey: "/jsdoc.ts"},
				code:       "/** @param {number} x */\nfunction f(x: number) {}",
				scriptKind: core.ScriptKindTS,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sf := parser.ParseSourceFile(tc.opts, tc.code, tc.scriptKind)
				fn := sf.Statements.Nodes[0]
				jsdocNodes := fn.JSDoc(sf)
				if len(jsdocNodes) == 0 {
					t.Fatal("expected JSDoc node on function declaration")
				}
				jsdocNode := jsdocNodes[0]
				tags := jsdocNode.AsJSDoc().Tags
				if tags == nil || len(tags.Nodes) == 0 {
					t.Fatal("expected JSDoc tag node")
				}
				paramTag := tags.Nodes[0]

				var got []RuleDiagnostic
				ctx := RuleContext{SourceFile: sf}.WithReporter("jsdoc-rule", SeverityError, func(d RuleDiagnostic) {
					got = append(got, d)
				})
				ctx.ReportNode(jsdocNode, RuleMessage{Description: "jsdoc"})
				ctx.ReportNode(paramTag, RuleMessage{Description: "tag"})
				if len(got) != 2 {
					t.Fatalf("diagnostics = %d, want 2", len(got))
				}
				if got[0].Range != core.NewTextRange(0, len("/** @param {number} x */")) {
					t.Fatalf("jsdoc range = %v, want [0, %d)", got[0].Range, len("/** @param {number} x */"))
				}
				if got[1].Range.Pos() >= got[1].Range.End() {
					t.Fatalf("tag range = %v, want non-empty non-inverted range", got[1].Range)
				}
			})
		}

		t.Run("JSDocText containing merge-conflict marker stays bounded", func(t *testing.T) {
			const code = "/**\n * {@link a}\n=======\n */\nfunction f() {}"
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/jsdoc-conflict.js",
				PathKey:  "/jsdoc-conflict.js",
			}, code, core.ScriptKindJS)
			fn := sf.Statements.Nodes[0]
			jsdocNodes := fn.JSDoc(sf)
			if len(jsdocNodes) == 0 {
				t.Fatal("expected JSDoc node")
			}
			var jsdocText *ast.Node
			var find func(*ast.Node) bool
			find = func(n *ast.Node) bool {
				if n.Kind == ast.KindJSDocText && strings.Contains(code[n.Pos():n.End()], "=======") {
					jsdocText = n
					return true
				}
				return n.ForEachChild(find)
			}
			jsdocNodes[0].ForEachChild(find)
			if jsdocText == nil {
				t.Fatal("expected JSDocText node containing conflict marker")
			}
			var got []RuleDiagnostic
			ctx := RuleContext{SourceFile: sf}.WithReporter("jsdoc-conflict-rule", SeverityError, func(d RuleDiagnostic) {
				got = append(got, d)
			})
			ctx.ReportNode(jsdocText, RuleMessage{Description: "jsdoc-text"})
			wantStart := strings.Index(code, "=======")
			wantRange := core.NewTextRange(wantStart, jsdocText.End())
			if len(got) != 1 || got[0].Range != wantRange {
				t.Fatalf("got = %+v, want range %v", got, wantRange)
			}
			insertFix := RuleFixInsertBefore(sf, jsdocText, "X")
			if insertFix.Range != core.NewTextRange(wantStart, wantStart) {
				t.Fatalf("RuleFixInsertBefore range = %v, want [%d, %d)", insertFix.Range, wantStart, wantStart)
			}
		})
	})

	t.Run("missing and omitted zero-width nodes stay non-inverted", func(t *testing.T) {
		const code = "const a = [ , 1];"
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/omitted.ts",
			PathKey:  "/omitted.ts",
		}, code, core.ScriptKindTS)
		decl := sf.Statements.Nodes[0].AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes[0]
		omitted := decl.AsVariableDeclaration().Initializer.AsArrayLiteralExpression().Elements.Nodes[0]
		if omitted.Kind != ast.KindOmittedExpression {
			t.Fatalf("kind = %s, want OmittedExpression", omitted.Kind)
		}

		var got []RuleDiagnostic
		ctx := RuleContext{SourceFile: sf}.WithReporter("omitted-rule", SeverityError, func(d RuleDiagnostic) {
			got = append(got, d)
		})
		ctx.ReportNode(omitted, RuleMessage{Description: "omitted"})
		if len(got) != 1 || got[0].Range.Pos() != got[0].Range.End() {
			t.Fatalf("omitted diagnostic = %+v, want single zero-width diagnostic", got)
		}

		const broken = "const x =  ;"
		brokenSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/missing.ts",
			PathKey:  "/missing.ts",
		}, broken, core.ScriptKindTS)
		brokenDecl := brokenSF.Statements.Nodes[0].AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes[0]
		missingInit := brokenDecl.AsVariableDeclaration().Initializer
		if !ast.NodeIsMissing(missingInit) {
			t.Fatalf("expected missing initializer node, got %s %v", missingInit.Kind, missingInit.Loc)
		}
		got = nil
		brokenCtx := RuleContext{SourceFile: brokenSF}.WithReporter("missing-rule", SeverityError, func(d RuleDiagnostic) {
			got = append(got, d)
		})
		brokenCtx.ReportNode(missingInit, RuleMessage{Description: "missing"})
		if len(got) != 1 || got[0].Range.Pos() != got[0].Range.End() {
			t.Fatalf("missing diagnostic = %+v, want single zero-width diagnostic", got)
		}
	})

	t.Run("JsxText starting with comment-like or merge-conflict tokens stays non-inverted", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			code   string
			marker string
		}{
			{name: "unterminated block comment", code: "const el = <div>/*</div>;", marker: "/*"},
			{name: "conflict marker =======", code: "const el = <div>\n=======\n</div>;", marker: "======="},
			{name: "conflict marker ||||||| foo", code: "const el = <div>\n||||||| foo\n</div>;", marker: "||||||| foo"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
					FileName: "/jsx.tsx",
					PathKey:  "/jsx.tsx",
				}, tc.code, core.ScriptKindTSX)
				var jsxText *ast.Node
				var find func(*ast.Node) bool
				find = func(n *ast.Node) bool {
					if n.Kind == ast.KindJsxText {
						jsxText = n
						return true
					}
					return n.ForEachChild(find)
				}
				sf.AsNode().ForEachChild(find)
				if jsxText == nil {
					t.Fatal("expected JsxText node")
				}
				var got []RuleDiagnostic
				ctx := RuleContext{SourceFile: sf}.WithReporter("jsx-rule", SeverityError, func(d RuleDiagnostic) {
					got = append(got, d)
				})
				ctx.ReportNode(jsxText, RuleMessage{Description: "jsx"})
				wantStart := strings.Index(tc.code, tc.marker)
				wantEnd := strings.Index(tc.code, "</div>")
				want := core.NewTextRange(wantStart, wantEnd)
				if len(got) != 1 || got[0].Range != want {
					t.Fatalf("got = %+v, want range %v", got, want)
				}
				insertFix := RuleFixInsertBefore(sf, jsxText, "X")
				if insertFix.Range != core.NewTextRange(wantStart, wantStart) {
					t.Fatalf("RuleFixInsertBefore range = %v, want [%d, %d)", insertFix.Range, wantStart, wantStart)
				}
			})
		}
	})

	t.Run("standalone Latin-1 bytes in 0x80..0xBF are not rejected as mid-UTF-8 splits", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			code         string
			validRanges  []core.TextRange
			invalidRange core.TextRange
			hasInvalid   bool
		}{
			{
				name: "leading space + Latin-1 copyright byte before const",
				code: " \xA9const x = 1;",
				validRanges: []core.TextRange{
					core.NewTextRange(0, 1),
					core.NewTextRange(1, 2),
					core.NewTextRange(1, 7),
					core.NewTextRange(2, 7),
				},
			},
			{
				name: "Latin-1 byte between ASCII bytes",
				code: "a\xA9b",
				validRanges: []core.TextRange{
					core.NewTextRange(0, 1),
					core.NewTextRange(1, 2),
					core.NewTextRange(1, 1),
					core.NewTextRange(2, 3),
				},
			},
			{
				name: "valid 3-byte CJK immediately followed by Latin-1 byte",
				code: "中\xA9",
				validRanges: []core.TextRange{
					core.NewTextRange(0, 3),
					core.NewTextRange(3, 4),
				},
				invalidRange: core.NewTextRange(1, 3),
				hasInvalid:   true,
			},
			{
				name: "valid 4-byte emoji immediately followed by Latin-1 byte",
				code: "😀\xA9",
				validRanges: []core.TextRange{
					core.NewTextRange(0, 4),
					core.NewTextRange(4, 5),
				},
				invalidRange: core.NewTextRange(2, 4),
				hasInvalid:   true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
					FileName: "/latin1.js",
					PathKey:  "/latin1.js",
				}, tc.code, core.ScriptKindJS)
				var got []RuleDiagnostic
				ctx := RuleContext{SourceFile: sf}.WithReporter("latin1-rule", SeverityError, func(d RuleDiagnostic) {
					got = append(got, d)
				})
				for _, r := range tc.validRanges {
					ctx.ReportRange(r, RuleMessage{Description: "ok"})
				}
				if len(got) != len(tc.validRanges) {
					t.Fatalf("diagnostics = %d, want %d", len(got), len(tc.validRanges))
				}
				if tc.hasInvalid {
					assertPanicContains(t, func() {
						ctx.ReportRange(tc.invalidRange, RuleMessage{Description: "bad"})
					}, `"latin1-rule"`, "splits a UTF-8 rune")
				}
			})
		}
	})
}

func TestRuleContextReportRangeValidation(t *testing.T) {
	// Byte layout:
	//   0: 'a' (1 byte)
	//   1..3: 'é' (2 bytes: 0xC3 0xA9)
	//   3..6: '中' (3 bytes: 0xE4 0xB8 0xAD)
	//   6..10: '😀' (4 bytes: 0xF0 0x9F 0x98 0x80)
	//   10: 'b' (1 byte)
	// Total length: 11 bytes.
	const code = "aé中😀b"
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/utf8.ts",
		PathKey:  "/utf8.ts",
	}, code, core.ScriptKindTS)
	message := RuleMessage{Id: "msg", Description: "msg"}

	t.Run("accepts valid boundaries including empty and multi-byte rune edges", func(t *testing.T) {
		validRanges := []core.TextRange{
			core.NewTextRange(0, 0),
			core.NewTextRange(0, 1),
			core.NewTextRange(1, 3),
			core.NewTextRange(3, 6),
			core.NewTextRange(6, 10),
			core.NewTextRange(10, 11),
			core.NewTextRange(0, 11),
			core.NewTextRange(11, 11),
			core.NewTextRange(6, 6),
		}
		var got []RuleDiagnostic
		ctx := RuleContext{SourceFile: sf}.WithReporter("utf8-rule", SeverityWarning, func(d RuleDiagnostic) {
			got = append(got, d)
		})
		for _, r := range validRanges {
			ctx.ReportRange(r, message)
		}
		if len(got) != len(validRanges) {
			t.Fatalf("diagnostics = %d, want %d", len(got), len(validRanges))
		}
		for i, r := range validRanges {
			if got[i].Range != r {
				t.Fatalf("diagnostic %d range = %v, want %v", i, got[i].Range, r)
			}
		}

		emptySF := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/empty.ts",
			PathKey:  "/empty.ts",
		}, "", core.ScriptKindTS)
		got = nil
		emptyCtx := RuleContext{SourceFile: emptySF}.WithReporter("empty-rule", SeverityWarning, func(d RuleDiagnostic) {
			got = append(got, d)
		})
		emptyCtx.ReportRange(core.NewTextRange(0, 0), message)
		if len(got) != 1 || got[0].Range != core.NewTextRange(0, 0) {
			t.Fatalf("empty file report = %+v, want [0, 0)", got)
		}
	})

	t.Run("rejects out-of-bounds, negative, inverted, and mid-UTF-8 ranges across all ReportRange variants", func(t *testing.T) {
		builderCalls := 0
		newCtx := func() RuleContext {
			return RuleContext{
				SourceFile: sf,
				DisableManager: WrapDisableManager(stubDisableManager{
					disabled: func(string, int) bool { return true },
				}),
			}.WithDiagnosticConsumer("range-rule", SeverityError, DiagnosticConsumer{
				Demand: EditDemandAll,
				Report: func(RuleDiagnostic) {
					t.Fatal("invalid range report must not reach consumer")
				},
			})
		}

		reportMethods := []struct {
			name string
			call func(ctx *RuleContext, r core.TextRange)
		}{
			{name: "ReportRange", call: func(ctx *RuleContext, r core.TextRange) { ctx.ReportRange(r, message) }},
			{name: "ReportRangeWithFixes", call: func(ctx *RuleContext, r core.TextRange) { ctx.ReportRangeWithFixes(r, message) }},
			{name: "ReportRangeWithSuggestions", call: func(ctx *RuleContext, r core.TextRange) { ctx.ReportRangeWithSuggestions(r, message) }},
			{name: "ReportRangeWithFixesAndSuggestions", call: func(ctx *RuleContext, r core.TextRange) {
				ctx.ReportRangeWithFixesAndSuggestions(r, message, nil, nil)
			}},
			{name: "ReportRangeWithDeferredFixes", call: func(ctx *RuleContext, r core.TextRange) {
				ctx.ReportRangeWithDeferredFixes(r, message, func() []RuleFix {
					builderCalls++
					return nil
				})
			}},
			{name: "ReportRangeWithDeferredSuggestions", call: func(ctx *RuleContext, r core.TextRange) {
				ctx.ReportRangeWithDeferredSuggestions(r, message, func() []RuleSuggestion {
					builderCalls++
					return nil
				})
			}},
			{name: "ReportRangeWithDeferredFixesAndSuggestions", call: func(ctx *RuleContext, r core.TextRange) {
				ctx.ReportRangeWithDeferredFixesAndSuggestions(
					r,
					message,
					func() []RuleFix {
						builderCalls++
						return nil
					},
					func() []RuleSuggestion {
						builderCalls++
						return nil
					},
				)
			}},
		}

		invalidRanges := []struct {
			name           string
			r              core.TextRange
			wantSubstrings []string
		}{
			{name: "BOM sentinel -1 is invalid for diagnostic range", r: core.NewTextRange(-1, 0), wantSubstrings: []string{`"range-rule"`, "invalid diagnostic range [-1, 0)", `"/utf8.ts"`, "len=11"}},
			{name: "UndefinedTextRange", r: core.UndefinedTextRange(), wantSubstrings: []string{`"range-rule"`, "invalid diagnostic range [-1, -1)", "len=11"}},
			{name: "negative pos below -1", r: core.NewTextRange(-2, 1), wantSubstrings: []string{`"range-rule"`, "invalid diagnostic range [-2, 1)", "len=11"}},
			{name: "inverted range", r: core.NewTextRange(6, 3), wantSubstrings: []string{`"range-rule"`, "invalid diagnostic range [6, 3)", "len=11"}},
			{name: "end past EOF", r: core.NewTextRange(0, 12), wantSubstrings: []string{`"range-rule"`, "invalid diagnostic range [0, 12)", "len=11"}},
			{name: "pos and end past EOF", r: core.NewTextRange(12, 12), wantSubstrings: []string{`"range-rule"`, "invalid diagnostic range [12, 12)", "len=11"}},
			{name: "split 2-byte rune at pos", r: core.NewTextRange(2, 3), wantSubstrings: []string{`"range-rule"`, "splits a UTF-8 rune", "[2, 3)", "len=11"}},
			{name: "split 2-byte rune at end", r: core.NewTextRange(1, 2), wantSubstrings: []string{`"range-rule"`, "splits a UTF-8 rune", "[1, 2)", "len=11"}},
			{name: "split 3-byte CJK at pos", r: core.NewTextRange(4, 6), wantSubstrings: []string{`"range-rule"`, "splits a UTF-8 rune", "[4, 6)", "len=11"}},
			{name: "split 3-byte CJK at end", r: core.NewTextRange(3, 5), wantSubstrings: []string{`"range-rule"`, "splits a UTF-8 rune", "[3, 5)", "len=11"}},
			{name: "split 4-byte emoji at pos", r: core.NewTextRange(7, 10), wantSubstrings: []string{`"range-rule"`, "splits a UTF-8 rune", "[7, 10)", "len=11"}},
			{name: "split 4-byte emoji at end", r: core.NewTextRange(6, 9), wantSubstrings: []string{`"range-rule"`, "splits a UTF-8 rune", "[6, 9)", "len=11"}},
			{name: "zero-width inside emoji", r: core.NewTextRange(8, 8), wantSubstrings: []string{`"range-rule"`, "splits a UTF-8 rune", "[8, 8)", "len=11"}},
		}

		for _, tc := range invalidRanges {
			t.Run(tc.name, func(t *testing.T) {
				for _, method := range reportMethods {
					t.Run(method.name, func(t *testing.T) {
						ctx := newCtx()
						assertPanicContains(t, func() {
							method.call(&ctx, tc.r)
						}, tc.wantSubstrings...)
					})
				}
			})
		}
		if builderCalls != 0 {
			t.Fatalf("deferred builders ran %d times on invalid range reports, want 0", builderCalls)
		}
	})
}

func TestRuleContextReportNodeDeepTreeVerificationCache(t *testing.T) {
	// Build a deeply nested left-associative binary chain (depth > 10,000) to
	// guard against quadratic parent-pointer walks in ReportNode*.
	const chainOps = 10000
	deepCode := "0" + strings.Repeat("|1", chainOps) + ";"
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/deep.ts",
		PathKey:  "/deep.ts",
	}, deepCode, core.ScriptKindTS)

	// Collect all BinaryExpression nodes iteratively (outermost -> innermost).
	binaries := make([]*ast.Node, 0, chainOps)
	for cur := sf.Statements.Nodes[0].AsExpressionStatement().Expression; cur != nil && cur.Kind == ast.KindBinaryExpression; cur = cur.AsBinaryExpression().Left {
		binaries = append(binaries, cur)
	}
	if len(binaries) != chainOps {
		t.Fatalf("collected %d binary expressions, want %d", len(binaries), chainOps)
	}

	t.Run("shallow nodes do not allocate FileCache verification map", func(t *testing.T) {
		cache := NewFileCache()
		reported := 0
		ctx := RuleContext{SourceFile: sf}.WithFileCache(cache).WithReporter("shallow-rule", SeverityError, func(RuleDiagnostic) {
			reported++
		})
		// Outermost expression is at depth 2 (SourceFile -> ExpressionStatement -> BinaryExpression).
		ctx.ReportNode(binaries[0], RuleMessage{Description: "shallow"})
		if reported != 1 {
			t.Fatalf("reported = %d, want 1", reported)
		}
		if cache.verifiedNodes != nil {
			t.Fatalf("shallow report unexpectedly allocated verifiedNodes (len=%d)", len(cache.verifiedNodes))
		}
	})

	t.Run("deep chain caches ancestors for O(N) top-down and bottom-up reports and rejects foreign nodes", func(t *testing.T) {
		cache := NewFileCache()
		disableCalls := 0
		reported := 0
		ctx := RuleContext{
			SourceFile: sf,
			DisableManager: WrapDisableManager(stubDisableManager{
				disabled: func(ruleName string, _ int) bool {
					disableCalls++
					return ruleName == "no-bitwise"
				},
			}),
		}.WithFileCache(cache).WithReporter("no-bitwise", SeverityError, func(RuleDiagnostic) {
			reported++
		})

		// Top-down pass over all 10,000 nodes (suppressed by DisableManager after validation).
		for _, node := range binaries {
			ctx.ReportNode(node, RuleMessage{Description: "bitwise"})
		}
		if reported != 0 || disableCalls != chainOps {
			t.Fatalf("top-down: reported=%d disableCalls=%d, want 0 and %d", reported, disableCalls, chainOps)
		}
		if cache.verifiedOwnerFile != sf || len(cache.verifiedNodes) == 0 {
			t.Fatalf("expected FileCache verification map populated for sf, got owner=%v len=%d", cache.verifiedOwnerFile, len(cache.verifiedNodes))
		}

		// Bottom-up pass over all 10,000 nodes into a fresh FileCache.
		bottomUpCache := NewFileCache()
		bottomUpReported := 0
		bottomUpCtx := RuleContext{SourceFile: sf}.WithFileCache(bottomUpCache).WithReporter("no-bitwise", SeverityError, func(RuleDiagnostic) {
			bottomUpReported++
		})
		for i := len(binaries) - 1; i >= 0; i-- {
			bottomUpCtx.ReportNode(binaries[i], RuleMessage{Description: "bitwise"})
		}
		if bottomUpReported != chainOps {
			t.Fatalf("bottom-up reported = %d, want %d", bottomUpReported, chainOps)
		}

		// A deep foreign-file node must still panic even after deep local nodes are cached,
		// and before DisableManager is consulted.
		foreignSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/foreign-deep.ts",
			PathKey:  "/foreign-deep.ts",
		}, "0"+strings.Repeat("|1", 40)+";", core.ScriptKindTS)
		deepForeign := foreignSF.Statements.Nodes[0].AsExpressionStatement().Expression
		for range 35 {
			deepForeign = deepForeign.AsBinaryExpression().Left
		}
		prevDisableCalls := disableCalls
		assertPanicContains(t, func() {
			ctx.ReportNode(deepForeign, RuleMessage{Description: "foreign"})
		}, `"no-bitwise"`, "foreign source file", `"/foreign-deep.ts"`, `"/deep.ts"`)
		if disableCalls != prevDisableCalls {
			t.Fatalf("DisableManager was called on invalid foreign deep node")
		}

		// A deep detached chain must still panic as detached/synthetic.
		detachedRoot := &ast.Node{Kind: ast.KindIdentifier, Loc: core.NewTextRange(0, 1)}
		detachedLeaf := detachedRoot
		for range 30 {
			detachedLeaf = &ast.Node{Kind: ast.KindBinaryExpression, Parent: detachedLeaf, Loc: core.NewTextRange(0, 1)}
		}
		assertPanicContains(t, func() {
			ctx.ReportNode(detachedLeaf, RuleMessage{Description: "detached"})
		}, `"no-bitwise"`, "detached/synthetic node")

		// Reusing the same FileCache on a different SourceFile must NEVER accept a
		// node that was cached for the earlier SourceFile.
		otherCtx := RuleContext{SourceFile: foreignSF}.WithFileCache(cache).WithReporter("other-rule", SeverityError, func(RuleDiagnostic) {
			t.Fatal("cached node from another SourceFile must not be accepted")
		})
		assertPanicContains(t, func() {
			otherCtx.ReportNode(binaries[len(binaries)-1], RuleMessage{Description: "stale cache"})
		}, `"other-rule"`, "foreign source file", `"/deep.ts"`, `"/foreign-deep.ts"`)
	})

	t.Run("deep node without FileCache still validates local and rejects foreign", func(t *testing.T) {
		reported := 0
		ctx := RuleContext{SourceFile: sf}.WithReporter("no-cache-rule", SeverityError, func(RuleDiagnostic) {
			reported++
		})
		ctx.ReportNode(binaries[50], RuleMessage{Description: "local deep"})
		if reported != 1 {
			t.Fatalf("reported = %d, want 1", reported)
		}

		foreignSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/foreign-no-cache.ts",
			PathKey:  "/foreign-no-cache.ts",
		}, "0"+strings.Repeat("|1", 40)+";", core.ScriptKindTS)
		deepForeign := foreignSF.Statements.Nodes[0].AsExpressionStatement().Expression
		for range 35 {
			deepForeign = deepForeign.AsBinaryExpression().Left
		}
		assertPanicContains(t, func() {
			ctx.ReportNode(deepForeign, RuleMessage{Description: "foreign deep"})
		}, `"no-cache-rule"`, "foreign source file", `"/foreign-no-cache.ts"`)
	})
}
