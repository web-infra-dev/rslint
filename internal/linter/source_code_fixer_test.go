package linter

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
)

// mockDiagnostic implements LintMessage interface for testing
type mockDiagnostic struct {
	fixes []rule.RuleFix
}

func (m mockDiagnostic) Fixes() []rule.RuleFix {
	return m.fixes
}

func newMockDiagnostic(fixes ...rule.RuleFix) mockDiagnostic {
	return mockDiagnostic{fixes: fixes}
}

func newInsertFix(pos int, text string) rule.RuleFix {
	return rule.RuleFix{
		Text:  text,
		Range: core.NewTextRange(pos, pos),
	}
}

func newReplaceFix(start, end int, text string) rule.RuleFix {
	return rule.RuleFix{
		Text:  text,
		Range: core.NewTextRange(start, end),
	}
}

func TestApplyRuleFixes(t *testing.T) {
	tests := []struct {
		name                string
		code                string
		diagnostics         []mockDiagnostic
		expectedCode        string
		expectedUnapplied   int
		expectedFixedStatus bool
	}{
		{
			name: "single insertion fix",
			code: "function foo() {}",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newInsertFix(0, "async ")),
			},
			expectedCode:        "async function foo() {}",
			expectedUnapplied:   0,
			expectedFixedStatus: true,
		},
		{
			name: "multiple non-overlapping insertion fixes",
			code: "function foo() { return bar(); }",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newInsertFix(0, "async ")),
				newMockDiagnostic(newInsertFix(24, "await ")),
			},
			expectedCode:        "async function foo() { return await bar(); }",
			expectedUnapplied:   0,
			expectedFixedStatus: true,
		},
		{
			name: "duplicate insertion fixes at same position - should skip duplicates",
			code: "function foo() {}",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newInsertFix(0, "async ")),
				newMockDiagnostic(newInsertFix(0, "async ")),
				newMockDiagnostic(newInsertFix(0, "async ")),
			},
			expectedCode:        "async function foo() {}",
			expectedUnapplied:   2,
			expectedFixedStatus: true,
		},
		{
			name: "overlapping replacement fixes - should skip overlapping",
			code: "const foo = 'bar';",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newReplaceFix(6, 9, "baz")),
				newMockDiagnostic(newReplaceFix(8, 11, "qux")),
			},
			expectedCode:        "const baz = 'bar';",
			expectedUnapplied:   1,
			expectedFixedStatus: true,
		},
		{
			name: "consecutive replacement fixes - should apply both",
			code: "const foo = bar;",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newReplaceFix(6, 9, "baz")),
				newMockDiagnostic(newReplaceFix(12, 15, "qux")),
			},
			expectedCode:        "const baz = qux;",
			expectedUnapplied:   0,
			expectedFixedStatus: true,
		},
		{
			name: "adjacent replacement fixes (end == start) - should apply both",
			code: "abcdef",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newReplaceFix(0, 3, "XXX")),
				newMockDiagnostic(newReplaceFix(3, 6, "YYY")),
			},
			expectedCode:        "XXXYYY",
			expectedUnapplied:   0,
			expectedFixedStatus: true,
		},
		{
			name:                "no fixes",
			code:                "const foo = 'bar';",
			diagnostics:         []mockDiagnostic{},
			expectedCode:        "const foo = 'bar';",
			expectedUnapplied:   0,
			expectedFixedStatus: false,
		},
		{
			name: "diagnostic without fixes",
			code: "const foo = 'bar';",
			diagnostics: []mockDiagnostic{
				{fixes: []rule.RuleFix{}},
			},
			expectedCode:        "const foo = 'bar';",
			expectedUnapplied:   1,
			expectedFixedStatus: false,
		},
		{
			name: "mixed: insertion at position 0 followed by another at same position",
			code: "foo()",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newInsertFix(0, "await ")),
				newMockDiagnostic(newInsertFix(0, "await ")),
			},
			expectedCode:        "await foo()",
			expectedUnapplied:   1,
			expectedFixedStatus: true,
		},
		{
			name: "insertion followed by replacement at different positions",
			code: "function foo() { return bar; }",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newInsertFix(0, "async ")),
				newMockDiagnostic(newReplaceFix(24, 27, "baz")),
			},
			expectedCode:        "async function foo() { return baz; }",
			expectedUnapplied:   0,
			expectedFixedStatus: true,
		},
		// Tests for diagnostics with multiple fixes
		{
			name: "single diagnostic with multiple fixes at different positions",
			code: "function foo() { return bar(); }",
			diagnostics: []mockDiagnostic{
				// One diagnostic with two fixes: add async and add await
				newMockDiagnostic(newInsertFix(0, "async "), newInsertFix(24, "await ")),
			},
			expectedCode:        "async function foo() { return await bar(); }",
			expectedUnapplied:   0,
			expectedFixedStatus: true,
		},
		{
			name: "two diagnostics with multiple fixes - second conflicts with first",
			code: "function foo() { return bar(); }",
			diagnostics: []mockDiagnostic{
				// First diagnostic: add async at 0, add await at 24
				newMockDiagnostic(newInsertFix(0, "async "), newInsertFix(24, "await ")),
				// Second diagnostic: tries to insert at position 10 (between first diagnostic's fixes)
				newMockDiagnostic(newInsertFix(10, "CONFLICT")),
			},
			expectedCode:        "async function foo() { return await bar(); }",
			expectedUnapplied:   1,
			expectedFixedStatus: true,
		},
		{
			name: "duplicate diagnostic with multiple fixes - should skip entire duplicate",
			code: "function foo() { return bar(); }",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newInsertFix(0, "async "), newInsertFix(24, "await ")),
				// Duplicate: same first fix position
				newMockDiagnostic(newInsertFix(0, "async "), newInsertFix(24, "await ")),
			},
			expectedCode:        "async function foo() { return await bar(); }",
			expectedUnapplied:   1,
			expectedFixedStatus: true,
		},
		// Edge cases
		{
			name: "delete operation (empty replacement text)",
			code: "var foo = 1;",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newReplaceFix(0, 4, "")), // delete "var "
			},
			expectedCode:        "foo = 1;",
			expectedUnapplied:   0,
			expectedFixedStatus: true,
		},
		{
			name: "insertion at end of code",
			code: "const x = 1",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newInsertFix(11, ";")),
			},
			expectedCode:        "const x = 1;",
			expectedUnapplied:   0,
			expectedFixedStatus: true,
		},
		{
			name: "replacement at end of code",
			code: "const x = 1",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newReplaceFix(10, 11, "2;")),
			},
			expectedCode:        "const x = 2;",
			expectedUnapplied:   0,
			expectedFixedStatus: true,
		},
		{
			name: "empty code with insertion",
			code: "",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newInsertFix(0, "hello")),
			},
			expectedCode:        "hello",
			expectedUnapplied:   0,
			expectedFixedStatus: true,
		},
		{
			name: "different insertions at same position - should skip second",
			code: "function foo() {}",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newInsertFix(0, "async ")),
				newMockDiagnostic(newInsertFix(0, "export ")), // different content, same position
			},
			expectedCode:        "async function foo() {}",
			expectedUnapplied:   1,
			expectedFixedStatus: true,
		},
		{
			name: "replacement followed by insertion at same end position - should skip insertion",
			code: "ABCDEFGHIJ",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newReplaceFix(0, 5, "XXX")), // Replace ABCDE with XXX
				newMockDiagnostic(newInsertFix(5, "YYY")),     // Insert at position 5
			},
			expectedCode:        "XXXFGHIJ",
			expectedUnapplied:   1,
			expectedFixedStatus: true,
		},
		{
			name: "insertion followed by replacement starting at same position - should skip replacement",
			code: "ABCDEFGHIJ",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newInsertFix(0, "XXX")),      // Insert at 0
				newMockDiagnostic(newReplaceFix(0, 3, "YYY")),  // Replace ABC with YYY
			},
			expectedCode:        "XXXABCDEFGHIJ",
			expectedUnapplied:   1,
			expectedFixedStatus: true,
		},
		{
			// ESLint's unicode-bom fix: a range starting one position ahead of
			// the text, where the mark lives.
			name: "fix reaching before the text removes the byte order mark",
			code: "\uFEFFvar a = 123;",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newReplaceFix(-1, 0, "")),
			},
			expectedCode:        "var a = 123;",
			expectedUnapplied:   0,
			expectedFixedStatus: true,
		},
		{
			name: "a fix elsewhere leaves the byte order mark in place",
			code: "\uFEFFconst x = 1",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newInsertFix(11, ";")),
			},
			expectedCode:        "\uFEFFconst x = 1;",
			expectedUnapplied:   0,
			expectedFixedStatus: true,
		},
		{
			name: "the mark is dropped once and the other fixes still land",
			code: "\uFEFFconst foo = bar",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newReplaceFix(-1, 0, "")),
				newMockDiagnostic(newReplaceFix(6, 9, "baz")),
				newMockDiagnostic(newInsertFix(15, ";")),
			},
			expectedCode:        "const baz = bar;",
			expectedUnapplied:   0,
			expectedFixedStatus: true,
		},
		{
			name: "removing an absent mark changes nothing",
			code: "var a = 123;",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newReplaceFix(-1, 0, "")),
			},
			expectedCode:        "var a = 123;",
			expectedUnapplied:   0,
			expectedFixedStatus: true,
		},
		{
			name: "inverted range is left for a later pass",
			code: "var a = 123;",
			diagnostics: []mockDiagnostic{
				newMockDiagnostic(newReplaceFix(9, 4, "x")),
			},
			expectedCode:        "var a = 123;",
			expectedUnapplied:   1,
			expectedFixedStatus: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, unapplied, fixed := ApplyRuleFixes(tt.code, tt.diagnostics)

			if result != tt.expectedCode {
				t.Errorf("ApplyRuleFixes() code = %q, want %q", result, tt.expectedCode)
			}

			if len(unapplied) != tt.expectedUnapplied {
				t.Errorf("ApplyRuleFixes() unapplied count = %d, want %d", len(unapplied), tt.expectedUnapplied)
			}

			if fixed != tt.expectedFixedStatus {
				t.Errorf("ApplyRuleFixes() fixed = %v, want %v", fixed, tt.expectedFixedStatus)
			}
		})
	}
}

func TestApplyRuleFixes_UnsortedDiagnostics(t *testing.T) {
	// Diagnostics provided in reverse position order — should be sorted internally
	code := "aaa bbb ccc"
	diagnostics := []mockDiagnostic{
		newMockDiagnostic(newReplaceFix(8, 11, "CCC")), // last
		newMockDiagnostic(newReplaceFix(0, 3, "AAA")),  // first
		newMockDiagnostic(newReplaceFix(4, 7, "BBB")),  // middle
	}
	result, unapplied, fixed := ApplyRuleFixes(code, diagnostics)
	if result != "AAA BBB CCC" {
		t.Errorf("got %q, want %q", result, "AAA BBB CCC")
	}
	if len(unapplied) != 0 {
		t.Errorf("unapplied = %d, want 0", len(unapplied))
	}
	if !fixed {
		t.Error("expected fixed = true")
	}
}

func TestApplyRuleFixes_UnsortedFixesWithinDiagnostic(t *testing.T) {
	// Single diagnostic with multiple fixes in reverse order
	code := "function foo() { return bar(); }"
	diagnostics := []mockDiagnostic{
		// Fixes given in reverse order: await at 24, async at 0
		newMockDiagnostic(newInsertFix(24, "await "), newInsertFix(0, "async ")),
	}
	result, _, fixed := ApplyRuleFixes(code, diagnostics)
	expected := "async function foo() { return await bar(); }"
	if result != expected {
		t.Errorf("got %q, want %q", result, expected)
	}
	if !fixed {
		t.Error("expected fixed = true")
	}
}

func TestApplyRuleFixes_ReplaceEntireContent(t *testing.T) {
	code := "old content here"
	diagnostics := []mockDiagnostic{
		newMockDiagnostic(newReplaceFix(0, len(code), "new content")),
	}
	result, unapplied, fixed := ApplyRuleFixes(code, diagnostics)
	if result != "new content" {
		t.Errorf("got %q, want %q", result, "new content")
	}
	if len(unapplied) != 0 {
		t.Errorf("unapplied = %d, want 0", len(unapplied))
	}
	if !fixed {
		t.Error("expected fixed = true")
	}
}

func TestApplyRuleFixes_MixedWithAndWithoutFixes(t *testing.T) {
	code := "var x = 1;"
	diagnostics := []mockDiagnostic{
		{fixes: []rule.RuleFix{}},                       // no fix → unapplied
		newMockDiagnostic(newReplaceFix(0, 3, "const")), // has fix → applied
		{fixes: []rule.RuleFix{}},                       // no fix → unapplied
	}
	result, unapplied, fixed := ApplyRuleFixes(code, diagnostics)
	if result != "const x = 1;" {
		t.Errorf("got %q, want %q", result, "const x = 1;")
	}
	if len(unapplied) != 2 {
		t.Errorf("unapplied = %d, want 2", len(unapplied))
	}
	if !fixed {
		t.Error("expected fixed = true")
	}
}

// TestApplyRuleFixes_DuplicateInsertionRegression is a regression test for issue #451
// where multiple diagnostics at the same position caused "async async async" to be inserted
func TestApplyRuleFixes_DuplicateInsertionRegression(t *testing.T) {
	// Simulate what happens when the same file is linted by multiple tsconfig projects
	// Each project reports the same diagnostic, resulting in duplicate fixes
	code := "function fetchData(): Promise<string> { return Promise.resolve('data'); }"

	// Three diagnostics from three different tsconfig projects, all pointing to the same fix
	diagnostics := []mockDiagnostic{
		newMockDiagnostic(newInsertFix(0, " async ")),
		newMockDiagnostic(newInsertFix(0, " async ")),
		newMockDiagnostic(newInsertFix(0, " async ")),
	}

	result, unapplied, fixed := ApplyRuleFixes(code, diagnostics)

	expectedCode := " async function fetchData(): Promise<string> { return Promise.resolve('data'); }"

	if result != expectedCode {
		t.Errorf("Regression test failed: got %q, want %q", result, expectedCode)
	}

	if len(unapplied) != 2 {
		t.Errorf("Expected 2 unapplied diagnostics (duplicates), got %d", len(unapplied))
	}

	if !fixed {
		t.Error("Expected fixed to be true")
	}

	// Verify we don't have "async async async"
	if result == " async  async  async function fetchData(): Promise<string> { return Promise.resolve('data'); }" {
		t.Error("Regression: duplicate insertions were not prevented!")
	}
}

func TestNormalizeRuleFixes_ValidationAndStability(t *testing.T) {
	t.Run("preserves relative order of 13 alternating same-position insertions without mutating input", func(t *testing.T) {
		input := []rule.RuleFix{
			newInsertFix(0, "0,"), newInsertFix(2, "1,"),
			newInsertFix(0, "2,"), newInsertFix(2, "3,"),
			newInsertFix(0, "4,"), newInsertFix(2, "5,"),
			newInsertFix(0, "6,"), newInsertFix(2, "7,"),
			newInsertFix(0, "8,"), newInsertFix(2, "9,"),
			newInsertFix(0, "10,"), newInsertFix(2, "11,"),
			newInsertFix(0, "12,"),
		}
		origSnapshot := append([]rule.RuleFix(nil), input...)

		normalized, ok := NormalizeRuleFixes("ab", input)
		if !ok {
			t.Fatal("NormalizeRuleFixes() returned ok=false, want true")
		}
		for i := range input {
			if input[i] != origSnapshot[i] {
				t.Fatalf("input slice mutated at index %d: got %+v, want %+v", i, input[i], origSnapshot[i])
			}
		}
		if len(normalized) != len(input) {
			t.Fatalf("len(normalized) = %d, want %d", len(normalized), len(input))
		}

		result, unapplied, fixed := ApplyRuleFixes("ab", []mockDiagnostic{newMockDiagnostic(input...)})
		want := "0,2,4,6,8,10,12,ab1,3,5,7,9,11,"
		if result != want || len(unapplied) != 0 || !fixed {
			t.Fatalf("ApplyRuleFixes() = (%q, unapplied=%d, fixed=%v), want (%q, 0, true)",
				result, len(unapplied), fixed, want)
		}
	})

	t.Run("rejects past-EOF, undefined, inverted, and intra-overlapping ranges cleanly", func(t *testing.T) {
		cases := []struct {
			name  string
			code  string
			fixes []rule.RuleFix
		}{
			{
				name:  "single past-EOF replacement",
				code:  "abc",
				fixes: []rule.RuleFix{newReplaceFix(1, 10, "X")},
			},
			{
				name:  "multi-edit with second past-EOF",
				code:  "abc",
				fixes: []rule.RuleFix{newReplaceFix(1, 2, "A"), newReplaceFix(100, 120, "B")},
			},
			{
				name:  "single UndefinedTextRange",
				code:  "abc",
				fixes: []rule.RuleFix{{Range: core.UndefinedTextRange(), Text: "bad"}},
			},
			{
				name: "multi-edit with UndefinedTextRange",
				code: "abc",
				fixes: []rule.RuleFix{
					{Range: core.UndefinedTextRange(), Text: "bad"},
					newReplaceFix(0, 1, "x"),
				},
			},
			{
				name:  "intra-diagnostic overlapping edits",
				code:  "abcdef",
				fixes: []rule.RuleFix{newReplaceFix(0, 4, "A"), newReplaceFix(2, 5, "B")},
			},
			{
				name:  "below BOM sentinel",
				code:  "abc",
				fixes: []rule.RuleFix{newReplaceFix(-2, 0, "")},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if normalized, ok := NormalizeRuleFixes(tc.code, tc.fixes); ok || normalized != nil {
					t.Fatalf("NormalizeRuleFixes() = (%+v, %v), want (nil, false)", normalized, ok)
				}
				result, unapplied, fixed := ApplyRuleFixes(tc.code, []mockDiagnostic{newMockDiagnostic(tc.fixes...)})
				if result != tc.code || len(unapplied) != 1 || fixed {
					t.Fatalf("ApplyRuleFixes() = (%q, unapplied=%d, fixed=%v), want (%q, 1, false)",
						result, len(unapplied), fixed, tc.code)
				}
			})
		}
	})

	t.Run("UTF-8 rune boundary validation", func(t *testing.T) {
		// Byte layout of "aé中😀b":
		//   0: 'a' (1 byte)
		//   1..3: 'é' (2 bytes)
		//   3..6: '中' (3 bytes)
		//   6..10: '😀' (4 bytes)
		//   10: 'b' (1 byte)
		// Total length: 11 bytes.
		const multiByte = "aé中😀b"

		t.Run("accepts valid multi-byte rune boundaries and BOM sentinel", func(t *testing.T) {
			validCases := []struct {
				name       string
				code       string
				normText   string
				fixes      []rule.RuleFix
				wantOutput string
			}{
				{
					name:       "replace 2-byte rune",
					code:       multiByte,
					normText:   multiByte,
					fixes:      []rule.RuleFix{newReplaceFix(1, 3, "e")},
					wantOutput: "ae中😀b",
				},
				{
					name:       "replace 3-byte CJK rune",
					code:       multiByte,
					normText:   multiByte,
					fixes:      []rule.RuleFix{newReplaceFix(3, 6, "文")},
					wantOutput: "aé文😀b",
				},
				{
					name:       "replace 4-byte emoji rune",
					code:       multiByte,
					normText:   multiByte,
					fixes:      []rule.RuleFix{newReplaceFix(6, 10, "!")},
					wantOutput: "aé中!b",
				},
				{
					name:       "insert at start, rune boundary, and EOF",
					code:       multiByte,
					normText:   multiByte,
					fixes:      []rule.RuleFix{newInsertFix(0, "["), newInsertFix(6, "|"), newInsertFix(11, "]")},
					wantOutput: "[aé中|😀b]",
				},
				{
					name:       "BOM removal sentinel [-1, 0] before emoji",
					code:       "\uFEFF😀x",
					normText:   "😀x",
					fixes:      []rule.RuleFix{newReplaceFix(-1, 0, "")},
					wantOutput: "😀x",
				},
				{
					name:       "BOM sentinel paired with rune-aligned non-zero end [-1, 4]",
					code:       "\uFEFF😀x",
					normText:   "😀x",
					fixes:      []rule.RuleFix{newReplaceFix(-1, 4, "y")},
					wantOutput: "yx",
				},
				{
					name:       "BOM removal on empty file",
					code:       "\uFEFF",
					normText:   "",
					fixes:      []rule.RuleFix{newReplaceFix(-1, 0, "")},
					wantOutput: "",
				},
				{
					name:       "offset 0 allowed even when raw byte 0 is a continuation byte",
					code:       "\x80a",
					normText:   "\x80a",
					fixes:      []rule.RuleFix{newInsertFix(0, "x")},
					wantOutput: "x\x80a",
				},
				{
					name:       "BOM removal allowed even when raw byte 0 is a continuation byte",
					code:       "\uFEFF\x80a",
					normText:   "\x80a",
					fixes:      []rule.RuleFix{newReplaceFix(-1, 0, "")},
					wantOutput: "\x80a",
				},
				{
					name:       "standalone Latin-1 byte in 0x80..0xBF before const",
					code:       " \xA9const x = 1;",
					normText:   " \xA9const x = 1;",
					fixes:      []rule.RuleFix{newReplaceFix(1, 2, "(c) ")},
					wantOutput: " (c) const x = 1;",
				},
				{
					name:       "standalone Latin-1 byte between ASCII bytes",
					code:       "a\xA9b",
					normText:   "a\xA9b",
					fixes:      []rule.RuleFix{newReplaceFix(1, 2, "X")},
					wantOutput: "aXb",
				},
				{
					name:       "valid 3-byte CJK immediately followed by Latin-1 byte",
					code:       "中\xA9",
					normText:   "中\xA9",
					fixes:      []rule.RuleFix{newReplaceFix(0, 3, "X")},
					wantOutput: "X\xA9",
				},
				{
					name:       "valid 4-byte emoji immediately followed by Latin-1 byte",
					code:       "😀\xA9",
					normText:   "😀\xA9",
					fixes:      []rule.RuleFix{newReplaceFix(0, 4, "X")},
					wantOutput: "X\xA9",
				},
			}

			for _, tc := range validCases {
				t.Run(tc.name, func(t *testing.T) {
					if normalized, ok := NormalizeRuleFixes(tc.normText, tc.fixes); !ok || len(normalized) != len(tc.fixes) {
						t.Fatalf("NormalizeRuleFixes() = (%+v, %v), want valid slice of len %d", normalized, ok, len(tc.fixes))
					}
					result, unapplied, fixed := ApplyRuleFixes(tc.code, []mockDiagnostic{newMockDiagnostic(tc.fixes...)})
					if result != tc.wantOutput || len(unapplied) != 0 || !fixed {
						t.Fatalf("ApplyRuleFixes() = (%q, unapplied=%d, fixed=%v), want (%q, 0, true)",
							result, len(unapplied), fixed, tc.wantOutput)
					}
				})
			}
		})

		t.Run("rejects mid-rune splits in 2/3/4-byte UTF-8 characters", func(t *testing.T) {
			invalidCases := []struct {
				name     string
				code     string
				normText string
				fixes    []rule.RuleFix
			}{
				{
					name:     "split 2-byte rune at end",
					code:     multiByte,
					normText: multiByte,
					fixes:    []rule.RuleFix{newReplaceFix(1, 2, "x")},
				},
				{
					name:     "split 2-byte rune at pos",
					code:     multiByte,
					normText: multiByte,
					fixes:    []rule.RuleFix{newReplaceFix(2, 3, "x")},
				},
				{
					name:     "insert mid 2-byte rune",
					code:     multiByte,
					normText: multiByte,
					fixes:    []rule.RuleFix{newInsertFix(2, "x")},
				},
				{
					name:     "split 3-byte CJK at end (offset +1)",
					code:     multiByte,
					normText: multiByte,
					fixes:    []rule.RuleFix{newReplaceFix(3, 4, "x")},
				},
				{
					name:     "split 3-byte CJK at end (offset +2)",
					code:     multiByte,
					normText: multiByte,
					fixes:    []rule.RuleFix{newReplaceFix(3, 5, "x")},
				},
				{
					name:     "split 3-byte CJK at pos (offset +1)",
					code:     multiByte,
					normText: multiByte,
					fixes:    []rule.RuleFix{newReplaceFix(4, 6, "x")},
				},
				{
					name:     "split 3-byte CJK at pos (offset +2)",
					code:     multiByte,
					normText: multiByte,
					fixes:    []rule.RuleFix{newReplaceFix(5, 6, "x")},
				},
				{
					name:     "split 4-byte emoji at end (offset +1)",
					code:     multiByte,
					normText: multiByte,
					fixes:    []rule.RuleFix{newReplaceFix(6, 7, "x")},
				},
				{
					name:     "split 4-byte emoji at end (offset +2)",
					code:     multiByte,
					normText: multiByte,
					fixes:    []rule.RuleFix{newReplaceFix(6, 8, "x")},
				},
				{
					name:     "split 4-byte emoji at end (offset +3)",
					code:     multiByte,
					normText: multiByte,
					fixes:    []rule.RuleFix{newReplaceFix(6, 9, "x")},
				},
				{
					name:     "split 4-byte emoji at pos (offset +1)",
					code:     multiByte,
					normText: multiByte,
					fixes:    []rule.RuleFix{newReplaceFix(7, 10, "x")},
				},
				{
					name:     "split 4-byte emoji at pos (offset +3)",
					code:     multiByte,
					normText: multiByte,
					fixes:    []rule.RuleFix{newReplaceFix(9, 10, "x")},
				},
				{
					name:     "insert mid 4-byte emoji",
					code:     multiByte,
					normText: multiByte,
					fixes:    []rule.RuleFix{newInsertFix(8, "x")},
				},
				{
					name:     "BOM sentinel paired with mid-emoji end [-1, 2]",
					code:     "\uFEFF😀x",
					normText: "😀x",
					fixes:    []rule.RuleFix{newReplaceFix(-1, 2, "y")},
				},
				{
					name:     "multi-edit with second edit splitting emoji",
					code:     multiByte,
					normText: multiByte,
					fixes:    []rule.RuleFix{newReplaceFix(0, 1, "A"), newReplaceFix(7, 10, "B")},
				},
				{
					name:     "split 3-byte CJK followed by Latin-1 byte",
					code:     "中\xA9",
					normText: "中\xA9",
					fixes:    []rule.RuleFix{newReplaceFix(1, 3, "X")},
				},
				{
					name:     "split 4-byte emoji followed by Latin-1 byte",
					code:     "😀\xA9",
					normText: "😀\xA9",
					fixes:    []rule.RuleFix{newReplaceFix(2, 4, "X")},
				},
			}

			for _, tc := range invalidCases {
				t.Run(tc.name, func(t *testing.T) {
					origSnapshot := append([]rule.RuleFix(nil), tc.fixes...)
					if normalized, ok := NormalizeRuleFixes(tc.normText, tc.fixes); ok || normalized != nil {
						t.Fatalf("NormalizeRuleFixes() = (%+v, %v), want (nil, false)", normalized, ok)
					}
					for i := range tc.fixes {
						if tc.fixes[i] != origSnapshot[i] {
							t.Fatalf("input slice mutated at index %d: got %+v, want %+v", i, tc.fixes[i], origSnapshot[i])
						}
					}
					result, unapplied, fixed := ApplyRuleFixes(tc.code, []mockDiagnostic{newMockDiagnostic(tc.fixes...)})
					if result != tc.code || len(unapplied) != 1 || fixed {
						t.Fatalf("ApplyRuleFixes() = (%q, unapplied=%d, fixed=%v), want (%q, 1, false)",
							result, len(unapplied), fixed, tc.code)
					}
				})
			}
		})
	})
}
