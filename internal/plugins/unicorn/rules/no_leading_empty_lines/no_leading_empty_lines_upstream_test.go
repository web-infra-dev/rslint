// Ported from eslint-plugin-unicorn v81.0.2 (MIT).
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/no-leading-empty-lines.js
package no_leading_empty_lines_test

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_leading_empty_lines"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func leadingEmptyLinesError(endLine, endColumn int) []rule_tester.InvalidTestCaseError {
	return []rule_tester.InvalidTestCaseError{{
		MessageId: "no-leading-empty-lines",
		Message:   "Do not use empty lines at the beginning of a file.",
		Line:      1,
		Column:    1,
		EndLine:   endLine,
		EndColumn: endColumn,
	}}
}

// Complete upstream snapshot group, retaining unsupported cases as explained skips.
func TestNoLeadingEmptyLinesUpstreamSnapshot(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &no_leading_empty_lines.NoLeadingEmptyLinesRule,
		[]rule_tester.ValidTestCase{
			{Code: "const value = 1;", FileName: "example.js"},
			{Code: "  const value = 1;", FileName: "example.js"},
			{Code: "\tconst value = 1;", FileName: "example.js"},
			{Code: " \t ", FileName: "example.js"},
			{Code: "const value = 1;\n\n\n", FileName: "example.js"},
			{Code: "// Comment\n\nconst value = 1;", FileName: "example.js"},
			{Code: "/*\n\nComment\n*/", FileName: "example.js"},
			{Code: "`\n\nvalue`;", FileName: "example.js"},
			{Code: "#!/usr/bin/env node\n\nconsole.log(\"value\");", FileName: "example.js"},
			{Code: "\u00A0\nconst value = 1;", FileName: "example.js"},
			{Code: "\u2028const value = 1;", FileName: "example.js"},
			{Code: "\uFEFFconst value = 1;", FileName: "example.js"},
			// Skipped: rslint does not support inline `/* eslint <rule>: off */` rule-configuration comments.
			{Code: "\n/* eslint unicorn/no-leading-empty-lines: off */\nconst value = 1;", FileName: "example.js", Skip: true},
			// Skipped: rslint does not support the css language.
			{Code: "  a { color: red; }\n\n", FileName: "example.css", Skip: true},
			// Skipped: rslint does not support the json language.
			{Code: "  {\"value\": 1}\n\n", FileName: "example.json", Skip: true},
			// Skipped: rslint does not support the jsonc language.
			{Code: "// Comment\n\n{\"value\": 1}", FileName: "example.jsonc", Skip: true},
			// Skipped: rslint does not support the json5 language.
			{Code: "{value: \"first\\\n\\\nlast\"}\n\n", FileName: "example.json5", Skip: true},
			// Skipped: rslint does not support the html language.
			{Code: "  <!-- Comment -->\n<pre>\n\nText\n</pre>\n\n", FileName: "example.html", Skip: true},
			// Skipped: rslint does not support the markdown language.
			{Code: "    indented code\n\n\nParagraph\n\n", FileName: "example.md", Skip: true},
			// Skipped: rslint does not support the markdown/gfm language.
			{Code: "# Title\n\n- [x] Task\n\n", FileName: "example.md", Skip: true},
			// Skipped: rslint does not support the toml language.
			{Code: "# Comment\nvalue = \"\"\"\n\nText\n\"\"\"\n\n", FileName: "example.toml", Skip: true},
			// Skipped: rslint does not support the yaml language.
			{Code: "# Comment\n---\nvalue: |+\n\n  Text\n\n\n", FileName: "example.yaml", Skip: true},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:     "\nconst value = 1;",
				FileName: "example.js",
				Output:   []string{"const value = 1;"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			{
				Code:     "\n\n\nconst value = 1;",
				FileName: "example.js",
				Output:   []string{"const value = 1;"},
				Errors:   leadingEmptyLinesError(4, 1),
			},
			{
				Code:     " \t\n\t \n  const value = 1;",
				FileName: "example.js",
				Output:   []string{"  const value = 1;"},
				Errors:   leadingEmptyLinesError(3, 1),
			},
			{
				Code:     "\r\n\r\n\tconst value = 1;\r\n",
				FileName: "example.js",
				Output:   []string{"\tconst value = 1;\r\n"},
				Errors:   leadingEmptyLinesError(3, 1),
			},
			{
				Code:     " \r\rconst value = 1;\r",
				FileName: "example.js",
				Output:   []string{"const value = 1;\r"},
				Errors:   leadingEmptyLinesError(3, 1),
			},
			{
				Code:     "\n\r\n\rconst value = 1;\n",
				FileName: "example.js",
				Output:   []string{"const value = 1;\n"},
				Errors:   leadingEmptyLinesError(4, 1),
			},
			{
				Code:     "\n\n",
				FileName: "example.js",
				Output:   []string{""},
				Errors:   leadingEmptyLinesError(3, 1),
			},
			{
				Code:     " \n\t \n  ",
				FileName: "example.js",
				Output:   []string{"  "},
				Errors:   leadingEmptyLinesError(3, 1),
			},
			{
				Code:     "\n// Comment\n\nconst value = 1;",
				FileName: "example.js",
				Output:   []string{"// Comment\n\nconst value = 1;"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			{
				Code:     "\n/*\n\nComment\n*/",
				FileName: "example.js",
				Output:   []string{"/*\n\nComment\n*/"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			{
				Code:     "\n`\n\nvalue`;",
				FileName: "example.js",
				Output:   []string{"`\n\nvalue`;"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			{
				Code:     "\n\u00A0\nconst value = 1;",
				FileName: "example.js",
				Output:   []string{"\u00A0\nconst value = 1;"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			{
				Code:     "\nconst value = \"value\" as string;",
				FileName: "example.ts",
				Output:   []string{"const value = \"value\" as string;"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			{
				Code:     "\n<div />;",
				FileName: "example.jsx",
				Output:   []string{"<div />;"},
				Errors:   leadingEmptyLinesError(2, 1),
			},
			// Skipped: rslint does not support the vue parser.
			{Code: "\n<template><div /></template>\n<script>\n\n</script>", FileName: "example.vue", Skip: true},
			// Skipped: rslint does not support the svelte parser.
			{Code: "\n\n<script>\nconst value = `\n\ntext`;\n</script>\n<pre>\n\n{value}\n</pre>", FileName: "example.svelte", Skip: true},
			// Skipped: rslint does not support the html parser.
			{Code: "\n<!-- Comment -->\n<div>\n\nText\n</div>", FileName: "example.html", Skip: true},
			// Skipped: rslint does not support the css language.
			{Code: "\n  a { color: red; }\n\n", FileName: "example.css", Skip: true},
			// Skipped: rslint does not support the css language.
			{Code: " \t\r\n\r\n  a { color: red; }\n\n", FileName: "example.css", Skip: true},
			// Skipped: rslint does not support the json language.
			{Code: "\n  {\"value\": 1}\n\n", FileName: "example.json", Skip: true},
			// Skipped: rslint does not support the json language.
			{Code: " \t\r\n\r\n  {\"value\": 1}\n\n", FileName: "example.json", Skip: true},
			// Skipped: rslint does not support the jsonc language.
			{Code: "\n// Comment\n\n{\"value\": 1}", FileName: "example.jsonc", Skip: true},
			// Skipped: rslint does not support the jsonc language.
			{Code: " \t\r\n\r\n// Comment\n\n{\"value\": 1}", FileName: "example.jsonc", Skip: true},
			// Skipped: rslint does not support the json5 language.
			{Code: "\n{value: \"first\\\n\\\nlast\"}\n\n", FileName: "example.json5", Skip: true},
			// Skipped: rslint does not support the json5 language.
			{Code: " \t\r\n\r\n{value: \"first\\\n\\\nlast\"}\n\n", FileName: "example.json5", Skip: true},
			// Skipped: rslint does not support the html language.
			{Code: "\n  <!-- Comment -->\n<pre>\n\nText\n</pre>\n\n", FileName: "example.html", Skip: true},
			// Skipped: rslint does not support the html language.
			{Code: " \t\r\n\r\n  <!-- Comment -->\n<pre>\n\nText\n</pre>\n\n", FileName: "example.html", Skip: true},
			// Skipped: rslint does not support the markdown language.
			{Code: "\n    indented code\n\n\nParagraph\n\n", FileName: "example.md", Skip: true},
			// Skipped: rslint does not support the markdown language.
			{Code: " \t\r\n\r\n    indented code\n\n\nParagraph\n\n", FileName: "example.md", Skip: true},
			// Skipped: rslint does not support the markdown/gfm language.
			{Code: "\n# Title\n\n- [x] Task\n\n", FileName: "example.md", Skip: true},
			// Skipped: rslint does not support the markdown/gfm language.
			{Code: " \t\r\n\r\n# Title\n\n- [x] Task\n\n", FileName: "example.md", Skip: true},
			// Skipped: rslint does not support the toml language.
			{Code: "\n# Comment\nvalue = \"\"\"\n\nText\n\"\"\"\n\n", FileName: "example.toml", Skip: true},
			// Skipped: rslint does not support the toml language.
			{Code: " \t\r\n\r\n# Comment\nvalue = \"\"\"\n\nText\n\"\"\"\n\n", FileName: "example.toml", Skip: true},
			// Skipped: rslint does not support the yaml language.
			{Code: "\n# Comment\n---\nvalue: |+\n\n  Text\n\n\n", FileName: "example.yaml", Skip: true},
			// Skipped: rslint does not support the yaml language.
			{Code: " \t\r\n\r\n# Comment\n---\nvalue: |+\n\n  Text\n\n\n", FileName: "example.yaml", Skip: true},
		},
	)
}

func TestNoLeadingEmptyLinesUpstreamBOM(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &no_leading_empty_lines.NoLeadingEmptyLinesRule,
		[]rule_tester.ValidTestCase{},
		[]rule_tester.InvalidTestCase{
			{
				Code:     "\uFEFF\n\n  const value = 2;",
				FileName: "example.js",
				Output:   []string{"\uFEFF  const value = 2;"},
				Errors:   leadingEmptyLinesError(3, 1),
			},
		},
	)
}

func TestNoLeadingEmptyLinesUpstreamUnsupportedIntegrations(t *testing.T) {
	t.Run("non-JS/TS languages BOM and whitespace-only", func(t *testing.T) {
		// Upstream tests BOM preservation and whitespace-only autofix across
		// CSS, JSON, JSONC, JSON5, HTML, Markdown, TOML, and YAML.
		t.Skip("unsupported upstream language cases: non-JS/TS ESLint languages")
	})
	t.Run("ignores virtual files from processors", func(t *testing.T) {
		// Upstream preprocesses "Physical file" in document.txt into block.js with "\n\ndebugger;".
		// rslint does not implement ESLint processors or physical/virtual filename pairs.
		t.Skip("unsupported upstream processor case: virtual block.js extracted from document.txt")
	})
	t.Run("checks processor output that retains the physical filename", func(t *testing.T) {
		// Upstream runs a passthrough processor preserving the physical filename.
		// rslint does not implement ESLint processors.
		t.Skip("unsupported upstream processor case: passthrough processor")
	})
}
