package no_import_module_exports_test

import (
	"runtime"
	"strconv"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/import/rules/no_import_module_exports"
	"github.com/web-infra-dev/rslint/internal/rule"
	ruleschema "github.com/web-infra-dev/rslint/internal/rule/schema"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestNoImportModuleExportsExtras(t *testing.T) {
	rule_tester.RunRuleTester(upstreamRoot(t), "tsconfig.json", t, &no_import_module_exports.NoImportModuleExportsRule,
		[]rule_tester.ValidTestCase{
			{Code: `module.exports = 1;`},
			{Code: `import value from "value"; function f(module) { module.exports = value; }`},
			{Code: `import value from "value"; { const exports = {}; exports.value = value; }`},
			{Code: `import { exports } from "value"; exports.value = 1;`},
			{Code: `const module = {}; import value from "value"; module.value;`},
			{Code: `const exports = {}; import value from "value"; exports.value = value;`},
			{Code: `import value from "value"; module.exports = value;`, FileName: "entry-fallback/index.js"},
			{Code: `import value from "value"; (module as any).exports = value;`, FileName: "source.ts"},
			{Code: `import value from "value"; const element = <module.exports />;`, FileName: "source.tsx", Tsx: true},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:   `module.exports = 1; import value from "value";`,
				Errors: importError(1, 21, 1, 47),
			},
			{
				Code: "import a from \"a\";\nmodule.exports = a;\nimport b from \"b\";",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "", Message: errorMessage, Line: 1, Column: 1, EndLine: 1, EndColumn: 19},
					{MessageId: "", Message: errorMessage, Line: 3, Column: 1, EndLine: 3, EndColumn: 19},
				},
			},
			{
				Code: "import a from \"a\";\nimport b from \"b\";\nmodule.value;",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "", Message: errorMessage, Line: 1, Column: 1, EndLine: 1, EndColumn: 19},
					{MessageId: "", Message: errorMessage, Line: 2, Column: 1, EndLine: 2, EndColumn: 19},
				},
			},
			{Code: `import value from "value"; exports["value"];`, Errors: importError(1, 1, 1, 27)},
			{Code: `import value from "value"; module?.exports;`, Errors: importError(1, 1, 1, 27)},
			{
				Code:            `import value from "value"; module.exports = value;`,
				FileName:        "commonjs-source.js",
				LanguageOptions: rule.LanguageOptions{SourceType: "commonjs"},
				Errors:          importError(1, 1, 1, 27),
			},
			{
				Code:     `import value from "value"; module.exports = value;`,
				FileName: "missing-entrypoint/cli.js",
				Errors:   importError(1, 1, 1, 27),
			},
			{
				Code:   "import value from 'value';\nmodule.exports = value;\nfunction unrelated(module) {}",
				Errors: importError(1, 1, 1, 27),
			},
			{
				Code:     `import value from "value"; module.exports = value;`,
				FileName: "entry-fallback/other.js",
				Errors:   importError(1, 1, 1, 27),
			},
			{Code: `import type { Value } from "value"; module.exports = 1;`, FileName: "source.ts", Errors: importError(1, 1, 1, 36)},
		},
	)
}

func TestNoImportModuleExportsAbsolutePackageMain(t *testing.T) {
	root := upstreamRoot(t)
	packageFile := tspath.ResolvePath(root.Dir, "absolute-main/package.json")
	entryFile := tspath.ResolvePath(root.Dir, "absolute-main/entry.js")
	root.FS = hostfs.NewOverlayVFS(root.FS, map[string]string{
		packageFile: `{"main":` + strconv.Quote(entryFile) + `}`,
		entryFile:   `export {};`,
		tspath.ResolvePath(root.Dir, "absolute-main/index.js"): `export {};`,
	})

	rule_tester.RunRuleTester(root, "tsconfig.json", t, &no_import_module_exports.NoImportModuleExportsRule,
		[]rule_tester.ValidTestCase{{
			Code:     `import value from "value"; module.exports = value;`,
			FileName: "absolute-main/entry.js",
		}},
		[]rule_tester.InvalidTestCase{{
			Code:     `import value from "value"; module.exports = value;`,
			FileName: "absolute-main/index.js",
			Errors:   importError(1, 1, 1, 27),
		}},
	)
}

func TestNoImportModuleExportsNodeEntryResolution(t *testing.T) {
	const code = `import value from "value"; module.exports = value;`
	valid := []rule_tester.ValidTestCase{
		{Code: code, FileName: "extensionless-index/index.js"},
		{Code: code, FileName: "directory-index/dist/index.js"},
	}
	invalid := []rule_tester.InvalidTestCase{
		{Code: code, FileName: "extensionless-index/other.js", Errors: importError(1, 1, 1, 27)},
		{Code: code, FileName: "directory-index/other.js", Errors: importError(1, 1, 1, 27)},
	}
	if runtime.GOOS == "windows" {
		valid = append(valid, rule_tester.ValidTestCase{Code: code, FileName: "backslash-main/dist/entry.js"})
		invalid = append(invalid, rule_tester.InvalidTestCase{
			Code: code, FileName: "backslash-main/index.js", Errors: importError(1, 1, 1, 27),
		})
	} else {
		valid = append(valid, rule_tester.ValidTestCase{Code: code, FileName: "backslash-main/index.js"})
		invalid = append(invalid, rule_tester.InvalidTestCase{
			Code: code, FileName: "backslash-main/dist/entry.js", Errors: importError(1, 1, 1, 27),
		})
	}

	rule_tester.RunRuleTester(upstreamRoot(t), "tsconfig.json", t, &no_import_module_exports.NoImportModuleExportsRule, valid, invalid)
}

func TestNoImportModuleExportsSchema(t *testing.T) {
	valid := []any{map[string]any{"exceptions": []any{"**/*.js"}}}
	if err := ruleschema.Validate(no_import_module_exports.NoImportModuleExportsRule.Schema, valid); err != nil {
		t.Fatalf("rejected valid options: %v", err)
	}

	invalid := []any{map[string]any{"exceptions": []any{42}}}
	if err := ruleschema.Validate(no_import_module_exports.NoImportModuleExportsRule.Schema, invalid); err == nil {
		t.Fatalf("accepted non-string exception: %#v", invalid)
	}
}
