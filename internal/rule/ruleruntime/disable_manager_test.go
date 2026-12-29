package ruleruntime

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func TestDisableManagerSameLineBoundaries(t *testing.T) {
	for _, prefix := range []string{"eslint", "rslint"} {
		for _, testCase := range []struct {
			name          string
			disable       string
			enable        string
			otherDisabled bool
		}{
			{"specific", " react/no-namespace", " react/no-namespace", false},
			{"wildcard then specific", "", " react/no-namespace", true},
			{"specific then wildcard", " react/no-namespace", "", false},
		} {
			t.Run(prefix+"/"+testCase.name, func(t *testing.T) {
				code := "/* 😀 */ before(); /* " + prefix + "-disable" + testCase.disable + " */ inside(); /* " + prefix + "-enable" + testCase.enable + " */ after();"
				sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/directives.js", PathKey: "/directives.js"}, code, core.ScriptKindJS)
				dm := NewDisableManager(sf, NewCommentStore(sf))
				for _, query := range []struct {
					marker string
					want   bool
				}{
					{"before()", false}, {"inside()", true}, {"after()", false},
				} {
					pos := strings.Index(code, query.marker)
					if pos < 0 {
						t.Fatalf("missing marker %q", query.marker)
					}
					if got := dm.IsRuleDisabled("react/no-namespace", pos); got != query.want {
						t.Errorf("%s: disabled = %v, want %v", query.marker, got, query.want)
					}
				}
				if got := dm.IsRuleDisabled("no-console", strings.Index(code, "after()")); got != testCase.otherDisabled {
					t.Errorf("unrelated rule disabled = %v, want %v", got, testCase.otherDisabled)
				}
			})
		}
	}
}

func TestDisableManagerDirectiveDescriptions(t *testing.T) {
	tests := []struct {
		name         string
		code         string
		wantDisabled []bool
	}{
		{"empty", "/* eslint-disable no-console -- */\nlog();", []bool{true}},
		{"multiline", "/* eslint-disable no-console --\n * reason\n */\nlog();", []bool{true}},
		{"comma in description is not a rule separator", "/* eslint-disable no-alert --\n * for example, no-console\n */\nlog();", []bool{false}},
		{"ECMAScript whitespace and extra hyphens", "/* rslint-disable no-console\uFEFF---\u2028 reason */\nlog();", []bool{true}},
		{"missing trailing whitespace", "/* eslint-disable no-console --*/\nlog();", []bool{false}},
		{"re-enable with empty description", "/* rslint-disable no-console */\nlog();\n/* eslint-enable no-console -- */\nlog();", []bool{true, false}},
		{"block directives in line comments", "// eslint-disable no-console -- \nlog();\n/* eslint-disable no-console */\n// rslint-enable no-console -- \nlog();", []bool{false, true}},
		{"next line after CRLF comment", "/* eslint-disable-next-line no-console --\r\n */ log();\r\nlog();\r\nlog();", []bool{false, true, false}},
		{"disable-line spanning multiple lines", "log(); /* eslint-disable-line no-console --\n * reason\n */", []bool{false}},
		{"explicit star is not a wildcard", "// eslint-disable-next-line * -- \nlog();\n/* eslint-disable-next-line -- */\nlog();", []bool{false, true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/directives.js", PathKey: "/directives.js"}, tt.code, core.ScriptKindJS)
			dm := NewDisableManager(sf, NewCommentStore(sf))
			statements := sf.Statements.Nodes
			if len(statements) != len(tt.wantDisabled) {
				t.Fatalf("got %d statements, want %d", len(statements), len(tt.wantDisabled))
			}
			for i, node := range statements {
				pos := utils.TrimNodeTextRange(sf, node).Pos()
				if got := dm.IsRuleDisabled("no-console", pos); got != tt.wantDisabled[i] {
					t.Errorf("statement %d: disabled = %v, want %v", i+1, got, tt.wantDisabled[i])
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// parseRuleNames
// ---------------------------------------------------------------------------

func TestParseRuleNames(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected []string
	}{
		{"single rule", "no-unused-vars", []string{"no-unused-vars"}},
		{"multiple rules", "no-unused-vars, no-console, no-debugger", []string{"no-unused-vars", "no-console", "no-debugger"}},
		{"rules with extra spaces", " no-unused-vars , no-console ", []string{"no-unused-vars", "no-console"}},
		{"empty string", "", nil},
		{"whitespace only", "   ", nil},
		{"typescript-eslint scoped rule", "@typescript-eslint/no-unsafe-member-access", []string{"@typescript-eslint/no-unsafe-member-access"}},
		{"mixed rules", "no-console, @typescript-eslint/no-unsafe-member-access, no-unused-vars", []string{"no-console", "@typescript-eslint/no-unsafe-member-access", "no-unused-vars"}},
		{"single rule with -- description", "@typescript-eslint/consistent-type-assertions -- needed here", []string{"@typescript-eslint/consistent-type-assertions"}},
		{"multiple rules with -- description", "no-console, no-debugger -- reason for disabling", []string{"no-console", "no-debugger"}},
		{"rule with -- description and extra spaces", " no-console -- reason ", []string{"no-console"}},
		{"wildcard with -- description", " -- just a description", nil},
		{"empty description after --", "no-console -- ", []string{"no-console"}},
		{"multiple -- separators", "no-console, no-debugger -- reason1 -- reason2", []string{"no-console", "no-debugger"}},
		{"-- without space before is not separator", "no-console--not-stripped", []string{"no-console--not-stripped"}},
		{"quoted rules before a description", `"no-console", 'no-alert' -- reason`, []string{"no-console", "no-alert"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parseRuleNames(tt.input)
			if len(result) != len(tt.expected) {
				t.Fatalf("expected %d rules, got %d: %v", len(tt.expected), len(result), result)
			}
			for i, expected := range tt.expected {
				if result[i] != expected {
					t.Errorf("rule[%d]: expected %q, got %q", i, expected, result[i])
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// matchDirective
// ---------------------------------------------------------------------------

func TestMatchDirective(t *testing.T) {
	tests := []struct {
		name          string
		input         string
		expectedKind  directiveKind
		expectedRules []string
	}{
		// ---- rslint- prefix: block disable/enable -------------------------
		{"rslint-disable wildcard", "rslint-disable", directiveBlock, nil},
		{"rslint-disable single rule", "rslint-disable no-console", directiveBlock, []string{"no-console"}},
		{"rslint-disable multiple rules", "rslint-disable no-console, no-alert", directiveBlock, []string{"no-console", "no-alert"}},
		{"rslint-disable scoped rule", "rslint-disable @typescript-eslint/no-explicit-any", directiveBlock, []string{"@typescript-eslint/no-explicit-any"}},
		{"rslint-disable with -- description", "rslint-disable no-console -- reason", directiveBlock, []string{"no-console"}},
		{"rslint-disable wildcard with -- description", "rslint-disable -- reason", directiveBlock, nil},
		{"rslint-enable wildcard", "rslint-enable", directiveEnable, nil},
		{"rslint-enable single rule", "rslint-enable no-console", directiveEnable, []string{"no-console"}},
		{"rslint-enable multiple rules", "rslint-enable no-console, no-alert", directiveEnable, []string{"no-console", "no-alert"}},

		// ---- rslint- prefix: line directives ------------------------------
		{"rslint-disable-line wildcard", "rslint-disable-line", directiveLine, nil},
		{"rslint-disable-line single rule", "rslint-disable-line no-console", directiveLine, []string{"no-console"}},
		{"rslint-disable-line multiple rules", "rslint-disable-line no-console, no-alert", directiveLine, []string{"no-console", "no-alert"}},
		{"rslint-disable-line with -- description", "rslint-disable-line no-console -- reason", directiveLine, []string{"no-console"}},
		{"rslint-disable-next-line wildcard", "rslint-disable-next-line", directiveNextLine, nil},
		{"rslint-disable-next-line single rule", "rslint-disable-next-line no-console", directiveNextLine, []string{"no-console"}},
		{"rslint-disable-next-line multiple rules", "rslint-disable-next-line no-console, no-alert", directiveNextLine, []string{"no-console", "no-alert"}},
		{"rslint-disable-next-line with -- description", "rslint-disable-next-line no-console -- reason", directiveNextLine, []string{"no-console"}},
		{"rslint-disable-next-line scoped rule", "rslint-disable-next-line @typescript-eslint/no-explicit-any", directiveNextLine, []string{"@typescript-eslint/no-explicit-any"}},

		// ---- eslint- prefix: block disable/enable -------------------------
		{"eslint-disable wildcard", "eslint-disable", directiveBlock, nil},
		{"eslint-disable single rule", "eslint-disable no-console", directiveBlock, []string{"no-console"}},
		{"eslint-disable multiple rules", "eslint-disable no-console, no-alert", directiveBlock, []string{"no-console", "no-alert"}},
		{"eslint-disable scoped rule", "eslint-disable @typescript-eslint/no-explicit-any", directiveBlock, []string{"@typescript-eslint/no-explicit-any"}},
		{"eslint-disable with -- description", "eslint-disable no-console -- reason", directiveBlock, []string{"no-console"}},
		{"eslint-disable wildcard with -- description", "eslint-disable -- reason", directiveBlock, nil},
		{"eslint-enable wildcard", "eslint-enable", directiveEnable, nil},
		{"eslint-enable single rule", "eslint-enable no-console", directiveEnable, []string{"no-console"}},
		{"eslint-enable multiple rules", "eslint-enable no-console, no-alert", directiveEnable, []string{"no-console", "no-alert"}},

		// ---- eslint- prefix: line directives ------------------------------
		{"eslint-disable-line wildcard", "eslint-disable-line", directiveLine, nil},
		{"eslint-disable-line single rule", "eslint-disable-line no-console", directiveLine, []string{"no-console"}},
		{"eslint-disable-line multiple rules", "eslint-disable-line no-console, no-alert", directiveLine, []string{"no-console", "no-alert"}},
		{"eslint-disable-line with -- description", "eslint-disable-line no-console -- reason", directiveLine, []string{"no-console"}},
		{"eslint-disable-next-line wildcard", "eslint-disable-next-line", directiveNextLine, nil},
		{"eslint-disable-next-line single rule", "eslint-disable-next-line no-console", directiveNextLine, []string{"no-console"}},
		{"eslint-disable-next-line multiple rules", "eslint-disable-next-line no-console, no-alert", directiveNextLine, []string{"no-console", "no-alert"}},
		{"eslint-disable-next-line with -- description", "eslint-disable-next-line no-console -- reason", directiveNextLine, []string{"no-console"}},

		// ---- non-directive comments (should return directiveNone) ---------
		{"empty string", "", directiveNone, nil},
		{"random comment", "some random comment", directiveNone, nil},
		{"tslint prefix not recognized", "tslint-disable no-console", directiveNone, nil},
		{"partial prefix eslint", "eslint no-console", directiveNone, nil},
		{"partial prefix rslint", "rslint no-console", directiveNone, nil},
		{"eslint- without disable/enable", "eslint-check no-console", directiveNone, nil},
		{"rslint- without disable/enable", "rslint-check no-console", directiveNone, nil},

		// ---- edge cases ---------------------------------------------------
		{"rslint-enable with -- description", "rslint-enable no-console -- reason", directiveEnable, []string{"no-console"}},
		{"eslint-enable with -- description", "eslint-enable no-console -- reason", directiveEnable, []string{"no-console"}},
		{"multiple rules with extra spaces", "rslint-disable  no-console ,  no-alert ", directiveBlock, []string{"no-console", "no-alert"}},
		{"rule name with multiple -- separators", "rslint-disable no-console -- reason1 -- reason2", directiveBlock, []string{"no-console"}},
		{"-- without space is not separator", "rslint-disable no-console--not-stripped", directiveBlock, []string{"no-console--not-stripped"}},

		// ---- case sensitivity (directives are case-sensitive) -------------
		{"uppercase RSLINT-DISABLE not recognized", "RSLINT-DISABLE no-console", directiveNone, nil},
		{"uppercase ESLINT-DISABLE not recognized", "ESLINT-DISABLE no-console", directiveNone, nil},
		{"mixed case Rslint-Disable not recognized", "Rslint-Disable no-console", directiveNone, nil},
		{"mixed case Eslint-Enable not recognized", "Eslint-Enable no-console", directiveNone, nil},

		// ---- malformed labels --------------------------------------------
		{"rslint-disable no space before rule", "rslint-disable" + "no-console", directiveNone, nil},     // cspell:disable-line
		{"eslint-disable no space before rule", "eslint-disable" + "no-console -- ", directiveNone, nil}, // cspell:disable-line
		{"eslint-disable comma after label", "eslint-disable, --\n ", directiveNone, nil},
		{"rslint-disabled (extra d)", "rslint-disabled no-console", directiveNone, nil},
		{"eslint-disabled (extra d)", "eslint-disabled no-console", directiveNone, nil},
		{"rslint-enable-line", "rslint-enable-line", directiveNone, nil},
		{"rslint-enable-next-line", "rslint-enable-next-line", directiveNone, nil},
		{"eslint-enable-line", "eslint-enable-line", directiveNone, nil},

		// ---- whitespace variants ------------------------------------------
		{"tab between prefix and rule", "rslint-disable\tno-console", directiveBlock, []string{"no-console"}},
		{"only whitespace after prefix is wildcard", "rslint-disable   ", directiveBlock, nil},
		{"only tab after prefix is wildcard", "eslint-disable\t", directiveBlock, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			kind, rules := matchDirective(tt.input)
			if kind != tt.expectedKind {
				t.Errorf("kind: expected %d, got %d", tt.expectedKind, kind)
			}
			if len(rules) != len(tt.expectedRules) {
				t.Fatalf("expected %d rules, got %d: %v", len(tt.expectedRules), len(rules), rules)
			}
			for i, expected := range tt.expectedRules {
				if rules[i] != expected {
					t.Errorf("rule[%d]: expected %q, got %q", i, expected, rules[i])
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// isBlockDisabled — unit tests for the binary-search event model
// ---------------------------------------------------------------------------

type testBlockDirective struct {
	pos       int
	isDisable bool
	rules     []string
}

func makeTestBlockDisableManager(directives []testBlockDirective) *DisableManager {
	dm := &DisableManager{
		lineDisabledRules:     make(map[int][]string),
		nextLineDisabledRules: make(map[int][]string),
	}
	for _, d := range directives {
		dm.recordBlockDirective(d.pos, d.isDisable, d.rules)
	}
	return dm
}

func TestIsBlockDisabled(t *testing.T) {
	tests := []struct {
		name       string
		directives []testBlockDirective
		ruleName   string
		pos        int
		want       bool
	}{
		// ---- basic --------------------------------------------------------
		{
			name:       "no directives",
			directives: nil,
			ruleName:   "no-console",
			pos:        5,
			want:       false,
		},
		{
			name: "disable specific rule, no enable",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: []string{"no-console"}},
			},
			ruleName: "no-console",
			pos:      99,
			want:     true,
		},
		{
			name: "disable specific rule, other rule unaffected",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: []string{"no-console"}},
			},
			ruleName: "no-alert",
			pos:      99,
			want:     false,
		},
		{
			name: "wildcard disable, no enable",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: nil},
			},
			ruleName: "anything",
			pos:      99,
			want:     true,
		},
		{
			name: "before disable pos — not disabled",
			directives: []testBlockDirective{
				{pos: 5, isDisable: true, rules: []string{"no-console"}},
			},
			ruleName: "no-console",
			pos:      3,
			want:     false,
		},
		{
			name: "on disable pos — disabled",
			directives: []testBlockDirective{
				{pos: 5, isDisable: true, rules: []string{"no-console"}},
			},
			ruleName: "no-console",
			pos:      5,
			want:     true,
		},

		// ---- disable + enable range (core bug fix) ------------------------
		{
			name: "inside disable/enable range — disabled",
			directives: []testBlockDirective{
				{pos: 1, isDisable: true, rules: []string{"no-console"}},
				{pos: 10, isDisable: false, rules: []string{"no-console"}},
			},
			ruleName: "no-console",
			pos:      5,
			want:     true,
		},
		{
			name: "after enable — not disabled",
			directives: []testBlockDirective{
				{pos: 1, isDisable: true, rules: []string{"no-console"}},
				{pos: 10, isDisable: false, rules: []string{"no-console"}},
			},
			ruleName: "no-console",
			pos:      15,
			want:     false,
		},
		{
			name: "on enable pos — not disabled",
			directives: []testBlockDirective{
				{pos: 1, isDisable: true, rules: nil},
				{pos: 5, isDisable: false, rules: nil},
			},
			ruleName: "no-console",
			pos:      5,
			want:     false,
		},
		{
			name: "wildcard disable/enable — inside range",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: nil},
				{pos: 20, isDisable: false, rules: nil},
			},
			ruleName: "no-console",
			pos:      10,
			want:     true,
		},
		{
			name: "wildcard disable/enable — after range",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: nil},
				{pos: 20, isDisable: false, rules: nil},
			},
			ruleName: "no-console",
			pos:      25,
			want:     false,
		},

		// ---- multiple ranges ----------------------------------------------
		{
			name: "multiple disable/enable ranges — gap between",
			directives: []testBlockDirective{
				{pos: 1, isDisable: true, rules: []string{"no-console"}},
				{pos: 5, isDisable: false, rules: []string{"no-console"}},
				{pos: 10, isDisable: true, rules: []string{"no-console"}},
				{pos: 15, isDisable: false, rules: []string{"no-console"}},
			},
			ruleName: "no-console",
			pos:      7,
			want:     false, // between ranges
		},
		{
			name: "multiple disable/enable ranges — in second range",
			directives: []testBlockDirective{
				{pos: 1, isDisable: true, rules: []string{"no-console"}},
				{pos: 5, isDisable: false, rules: []string{"no-console"}},
				{pos: 10, isDisable: true, rules: []string{"no-console"}},
				{pos: 15, isDisable: false, rules: []string{"no-console"}},
			},
			ruleName: "no-console",
			pos:      12,
			want:     true,
		},

		// ---- wildcard + specific interaction ------------------------------
		{
			name: "wildcard disable + specific enable — enabled rule",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: nil},
				{pos: 5, isDisable: false, rules: []string{"no-console"}},
			},
			ruleName: "no-console",
			pos:      10,
			want:     false, // specifically re-enabled
		},
		{
			name: "wildcard disable + specific enable — other rules still disabled",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: nil},
				{pos: 5, isDisable: false, rules: []string{"no-console"}},
			},
			ruleName: "no-alert",
			pos:      10,
			want:     true, // not specifically enabled, wildcard still active
		},
		{
			name: "specific disable + wildcard enable — all re-enabled",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: []string{"no-console"}},
				{pos: 10, isDisable: false, rules: nil},
			},
			ruleName: "no-console",
			pos:      15,
			want:     false,
		},
		{
			name: "wildcard disable + specific enable + specific re-disable",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: nil},
				{pos: 5, isDisable: false, rules: []string{"no-console"}},
				{pos: 10, isDisable: true, rules: []string{"no-console"}},
			},
			ruleName: "no-console",
			pos:      7,
			want:     false, // enabled at pos 5
		},
		{
			name: "wildcard disable + specific enable + specific re-disable — after re-disable",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: nil},
				{pos: 5, isDisable: false, rules: []string{"no-console"}},
				{pos: 10, isDisable: true, rules: []string{"no-console"}},
			},
			ruleName: "no-console",
			pos:      15,
			want:     true, // re-disabled at pos 10
		},

		// ---- wildcard enable resets specific state -------------------------
		{
			name: "specific disable + wildcard enable resets specific state",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: []string{"no-console"}},
				{pos: 5, isDisable: false, rules: nil}, // enable all → resets
			},
			ruleName: "no-console",
			pos:      10,
			want:     false,
		},
		{
			name: "wildcard disable + wildcard enable + query before enable",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: nil},
				{pos: 20, isDisable: false, rules: nil},
			},
			ruleName: "no-console",
			pos:      0,
			want:     true, // disable takes effect at its own pos
		},

		// ---- multiple rules in one directive ------------------------------
		{
			name: "disable multiple rules — match first",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: []string{"no-console", "no-debugger"}},
			},
			ruleName: "no-console",
			pos:      5,
			want:     true,
		},
		{
			name: "disable multiple rules — match second",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: []string{"no-console", "no-debugger"}},
			},
			ruleName: "no-debugger",
			pos:      5,
			want:     true,
		},
		{
			name: "disable multiple rules — no match",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: []string{"no-console", "no-debugger"}},
			},
			ruleName: "no-alert",
			pos:      5,
			want:     false,
		},
		{
			name: "enable one of multiple disabled rules",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: []string{"no-console", "no-debugger"}},
				{pos: 5, isDisable: false, rules: []string{"no-console"}},
			},
			ruleName: "no-console",
			pos:      10,
			want:     false,
		},
		{
			name: "enable one of multiple disabled rules — other still disabled",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: []string{"no-console", "no-debugger"}},
				{pos: 5, isDisable: false, rules: []string{"no-console"}},
			},
			ruleName: "no-debugger",
			pos:      10,
			want:     true,
		},

		// ---- edge cases ---------------------------------------------------
		{
			name: "enable without preceding disable is no-op",
			directives: []testBlockDirective{
				{pos: 0, isDisable: false, rules: []string{"no-console"}},
			},
			ruleName: "no-console",
			pos:      5,
			want:     false,
		},
		{
			name: "wildcard enable without preceding disable is no-op",
			directives: []testBlockDirective{
				{pos: 0, isDisable: false, rules: nil},
			},
			ruleName: "no-console",
			pos:      5,
			want:     false,
		},
		{
			name: "disable and enable at same pos — enable wins (processed in order)",
			directives: []testBlockDirective{
				{pos: 5, isDisable: true, rules: []string{"no-console"}},
				{pos: 5, isDisable: false, rules: []string{"no-console"}},
			},
			ruleName: "no-console",
			pos:      5,
			want:     false,
		},
		{
			name: "wildcard disable and specific enable at same pos — specific enable wins",
			directives: []testBlockDirective{
				{pos: 5, isDisable: true, rules: nil},
				{pos: 5, isDisable: false, rules: []string{"no-console"}},
			},
			ruleName: "no-console",
			pos:      5,
			want:     false,
		},
		{
			name: "specific disable and wildcard enable at same pos — wildcard enable wins",
			directives: []testBlockDirective{
				{pos: 5, isDisable: true, rules: []string{"no-console"}},
				{pos: 5, isDisable: false, rules: nil},
			},
			ruleName: "no-console",
			pos:      5,
			want:     false,
		},
		{
			name:       "query pos 0 with no directives",
			directives: nil,
			ruleName:   "no-console",
			pos:        0,
			want:       false,
		},
		{
			name: "negative pos clamps to 0",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: []string{"no-console"}},
			},
			ruleName: "no-console",
			pos:      -1,
			want:     true,
		},

		// ---- duplicate disable (idempotent) --------------------------------
		{
			name: "duplicate disable is harmless",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: []string{"no-console"}},
				{pos: 3, isDisable: true, rules: []string{"no-console"}},
				{pos: 10, isDisable: false, rules: []string{"no-console"}},
			},
			ruleName: "no-console",
			pos:      5,
			want:     true,
		},
		{
			name: "duplicate disable — after enable",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: []string{"no-console"}},
				{pos: 3, isDisable: true, rules: []string{"no-console"}},
				{pos: 10, isDisable: false, rules: []string{"no-console"}},
			},
			ruleName: "no-console",
			pos:      15,
			want:     false,
		},
		{
			name: "duplicate rule name within same directive",
			directives: []testBlockDirective{
				{pos: 0, isDisable: true, rules: []string{"no-console", "no-console"}},
				{pos: 10, isDisable: false, rules: []string{"no-console"}},
			},
			ruleName: "no-console",
			pos:      5,
			want:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dm := makeTestBlockDisableManager(tt.directives)
			got := dm.isBlockDisabled(tt.ruleName, tt.pos)
			if got != tt.want {
				t.Errorf("isBlockDisabled(%q, %d) = %v, want %v", tt.ruleName, tt.pos, got, tt.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// DisableManager line-level directives (unchanged logic, keep coverage)
// ---------------------------------------------------------------------------

func TestDisableManagerLineLevelDirectives(t *testing.T) {
	dm := &DisableManager{
		lineDisabledRules: map[int][]string{
			5:  {"no-unused-vars"},
			10: {allLineRules},
		},
		nextLineDisabledRules: map[int][]string{
			8:  {"no-debugger"},
			12: {allLineRules},
		},
	}

	tests := []struct {
		name     string
		ruleName string
		line     int
		want     bool
	}{
		{"disable-line matches rule", "no-unused-vars", 5, true},
		{"disable-line does not match other rule", "no-console", 5, false},
		{"disable-line wildcard matches any rule", "anything", 10, true},
		{"disable-line does not affect other lines", "no-unused-vars", 6, false},
		{"disable-next-line matches rule", "no-debugger", 8, true},
		{"disable-next-line does not match other rule", "no-console", 8, false},
		{"disable-next-line wildcard matches any rule", "anything", 12, true},
		{"disable-next-line does not affect other lines", "no-debugger", 9, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := dm.isLineDisabled(tt.ruleName, tt.line)
			if got != tt.want {
				t.Errorf("line %d, rule %q: got %v, want %v", tt.line, tt.ruleName, got, tt.want)
			}
		})
	}
}

// isLineDisabled is a test helper that checks only line-level disables,
// bypassing the block directive check (which needs a sourceFile for pos→line).
func (dm *DisableManager) isLineDisabled(ruleName string, line int) bool {
	if lineRules, exists := dm.lineDisabledRules[line]; exists {
		for _, r := range lineRules {
			if r == ruleName || r == allLineRules {
				return true
			}
		}
	}
	if nextLineRules, exists := dm.nextLineDisabledRules[line]; exists {
		for _, r := range nextLineRules {
			if r == ruleName || r == allLineRules {
				return true
			}
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Integration: block + line directives together
// ---------------------------------------------------------------------------

func TestDisableManagerBlockAndLineCombined(t *testing.T) {
	dm := makeTestBlockDisableManager([]testBlockDirective{
		{pos: 0, isDisable: true, rules: []string{"no-console"}},
		{pos: 10, isDisable: false, rules: []string{"no-console"}},
	})
	dm.lineDisabledRules = map[int][]string{
		15: {"no-alert"},
	}
	dm.nextLineDisabledRules = map[int][]string{
		20: {"no-debugger"},
	}

	tests := []struct {
		name     string
		ruleName string
		line     int
		want     bool
	}{
		{"block disabled in range", "no-console", 5, true},
		{"block not disabled after enable", "no-console", 15, false},
		{"line disable on its line", "no-alert", 15, true},
		{"line disable not on other line", "no-alert", 16, false},
		{"next-line disable on target line", "no-debugger", 20, true},
		{"next-line disable not on other line", "no-debugger", 21, false},
		{"unrelated rule not affected", "no-eval", 5, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := dm.isBlockDisabled(tt.ruleName, tt.line)
			// For line-level checks we call the helper directly
			if !got {
				got = dm.isLineDisabled(tt.ruleName, tt.line)
			}
			if got != tt.want {
				t.Errorf("rule %q at line %d: got %v, want %v", tt.ruleName, tt.line, got, tt.want)
			}
		})
	}
}

func TestDisableManagerBytePosBinarySearchMatchesLinearReplayAndUnicodeCRLF(t *testing.T) {
	// Interleaved wildcard + specific block directives across CRLF lines,
	// surrogate-pair emoji (😀), accented characters (café), and descriptions.
	code := strings.Join([]string{
		"const s0 = '😀 café'; a0();",
		"/* eslint-disable -- wildcard open */",
		"const s1 = '😀'; a1(); /* eslint-enable no-console -- carve out */ a2(); /* rslint-disable no-console */ a3();",
		"/* eslint-enable -- wildcard close */",
		"a4();",
		"/* rslint-disable no-console, no-alert -- multi */",
		"a5();",
		"/* eslint-enable no-console */",
		"a6();",
		"/* eslint-disable no-console */ a7(); /* eslint-enable */ a8();",
		"/* eslint-disable-next-line no-eval -- line rule */",
		"a9();",
		"a10(); // rslint-disable-line no-eval",
	}, "\r\n")

	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/crlf_unicode.js",
		PathKey:  "/crlf_unicode.js",
	}, code, core.ScriptKindJS)
	dm := NewDisableManager(sf, NewCommentStore(sf))

	rules := []string{"no-console", "no-alert", "no-eval", "no-unused-vars"}
	expectations := []struct {
		marker string
		want   map[string]bool
	}{
		{"a0()", map[string]bool{"no-console": false, "no-alert": false, "no-eval": false, "no-unused-vars": false}},
		{"a1()", map[string]bool{"no-console": true, "no-alert": true, "no-eval": true, "no-unused-vars": true}},
		{"a2()", map[string]bool{"no-console": false, "no-alert": true, "no-eval": true, "no-unused-vars": true}},
		{"a3()", map[string]bool{"no-console": true, "no-alert": true, "no-eval": true, "no-unused-vars": true}},
		{"a4()", map[string]bool{"no-console": false, "no-alert": false, "no-eval": false, "no-unused-vars": false}},
		{"a5()", map[string]bool{"no-console": true, "no-alert": true, "no-eval": false, "no-unused-vars": false}},
		{"a6()", map[string]bool{"no-console": false, "no-alert": true, "no-eval": false, "no-unused-vars": false}},
		{"a7()", map[string]bool{"no-console": true, "no-alert": true, "no-eval": false, "no-unused-vars": false}},
		{"a8()", map[string]bool{"no-console": false, "no-alert": false, "no-eval": false, "no-unused-vars": false}},
		{"a9()", map[string]bool{"no-console": false, "no-alert": false, "no-eval": true, "no-unused-vars": false}},
		{"a10()", map[string]bool{"no-console": false, "no-alert": false, "no-eval": true, "no-unused-vars": false}},
	}

	for _, exp := range expectations {
		pos := strings.Index(code, exp.marker)
		if pos < 0 {
			t.Fatalf("missing marker %q", exp.marker)
		}
		for _, r := range rules {
			if got := dm.IsRuleDisabled(r, pos); got != exp.want[r] {
				t.Errorf("%s rule %q: got %v, want %v", exp.marker, r, got, exp.want[r])
			}
		}
	}

	// Exhaustive parity against a direct linear replay oracle across 60
	// overlapping directives and every position boundary.
	var directives []testBlockDirective
	for i := range 60 {
		pos := i * 17
		switch i % 5 {
		case 0:
			directives = append(directives, testBlockDirective{pos: pos, isDisable: true, rules: nil})
		case 1:
			directives = append(directives, testBlockDirective{pos: pos, isDisable: false, rules: []string{"r1"}})
		case 2:
			directives = append(directives, testBlockDirective{pos: pos, isDisable: true, rules: []string{"r1", "r2"}})
		case 3:
			directives = append(directives, testBlockDirective{pos: pos, isDisable: false, rules: nil})
		case 4:
			directives = append(directives, testBlockDirective{pos: pos, isDisable: true, rules: []string{"r2", "r3"}})
		}
	}
	linearOracle := func(ruleName string, pos int) bool {
		if pos < 0 {
			pos = 0
		}
		allDisabled := false
		ruleDisabled := false
		hasRule := false
		for _, d := range directives {
			if d.pos > pos {
				break
			}
			if len(d.rules) == 0 {
				allDisabled = d.isDisable
				hasRule = false
			} else {
				for _, r := range d.rules {
					if r == ruleName {
						ruleDisabled = d.isDisable
						hasRule = true
					}
				}
			}
		}
		if hasRule {
			return ruleDisabled
		}
		return allDisabled
	}

	dmOracle := makeTestBlockDisableManager(directives)
	for _, r := range []string{"r1", "r2", "r3", "r4"} {
		for pos := -2; pos <= 60*17+5; pos++ {
			got := dmOracle.isBlockDisabled(r, pos)
			want := linearOracle(r, pos)
			if got != want {
				t.Fatalf("parity mismatch for rule %q at pos %d: got %v, want %v", r, pos, got, want)
			}
		}
	}
}
