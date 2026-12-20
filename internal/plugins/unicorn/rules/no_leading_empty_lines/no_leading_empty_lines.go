package no_leading_empty_lines

import (
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
)

// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/no-leading-empty-lines.js
var NoLeadingEmptyLinesRule = rule.Rule{
	Name:   "unicorn/no-leading-empty-lines",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if ctx.SourceFile == nil {
			return nil
		}

		// The linter does not dispatch a KindSourceFile listener, so check the
		// file text eagerly in Run. ctx.SourceFile.Text() already excludes any
		// leading BOM, and removing from offset 0 preserves it on autofix.
		end := leadingEmptyLinesEnd(ctx.SourceFile.Text())
		if end == 0 {
			return nil
		}

		reportRange := core.NewTextRange(0, end)
		ctx.ReportRangeWithDeferredFixes(reportRange, rule.RuleMessage{
			Id:          "no-leading-empty-lines",
			Description: "Do not use empty lines at the beginning of a file.",
		}, func() []rule.RuleFix {
			return []rule.RuleFix{rule.RuleFixRemoveRange(reportRange)}
		})
		return nil
	},
}

// leadingEmptyLinesEnd returns the byte length of all complete leading empty
// lines in text, matching upstream's /^(?:[\t ]*[\n\r])+/v.
func leadingEmptyLinesEnd(text string) int {
	end := 0
	for i := range len(text) {
		switch text[i] {
		case ' ', '\t':
		case '\n', '\r':
			end = i + 1
		default:
			return end
		}
	}
	return end
}
