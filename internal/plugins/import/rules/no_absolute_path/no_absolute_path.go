package no_absolute_path

import (
	_ "embed"
	"encoding/json"
	"path"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	import_utils "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
	"github.com/web-infra-dev/rslint/internal/plugins/node/nodeutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

//go:embed no_absolute_path.schema.json
var schemaJSON []byte

type visitorOptions struct {
	visit import_utils.VisitModulesOptions
}

var defaultVisitorOptions = visitorOptions{
	visit: import_utils.VisitModulesOptions{
		ESModule: true,
		Commonjs: true,
	},
}

func getVisitorOptions(ctx rule.RuleContext, options []any) import_utils.VisitModulesOptions {
	if len(options) == 0 {
		return defaultVisitorOptions.visit
	}
	return rule.CachedByOptions(ctx, options, func() visitorOptions {
		opts, _ := options[0].(map[string]any)
		return visitorOptions{
			visit: import_utils.VisitModulesOptions{
				ESModule:       opts["esmodule"] != false,
				Commonjs:       opts["commonjs"] != false,
				AMD:            opts["amd"] == true,
				CompiledIgnore: import_utils.CompileModuleIgnorePatterns(utils.ToStringSlice(opts["ignore"])),
			},
		}
	}).visit
}

// See: https://github.com/import-js/eslint-plugin-import/blob/v2.32.0/src/rules/no-absolute-path.js
var NoAbsolutePathRule = rule.Rule{
	Name:   "import/no-absolute-path",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		visitOpts := getVisitorOptions(ctx, options)
		visitOpts.SourceFile = ctx.SourceFile
		var fromParts []string
		var cwd string
		return import_utils.VisitModules(func(source modules.Source) {
			if !nodeutil.IsAbsolutePath(source.Specifier().Text()) {
				return
			}
			ctx.ReportNodeWithDeferredFixes(source.Specifier(), rule.RuleMessage{
				Description: "Do not import modules using an absolute path",
			}, func() []rule.RuleFix {
				if fromParts == nil {
					cwd = ctx.ProcessCurrentDirectory()
					if cwd == "" && program.FromContext(&ctx).IsValid() {
						cwd = program.FromContext(&ctx).CurrentDirectory()
					}
					// Node's path.posix resolves relative inputs against the cwd
					// without its Windows drive prefix.
					if runtime.GOOS == "windows" {
						cwd = strings.ReplaceAll(cwd, `\`, "/")
						if slash := strings.IndexByte(cwd, '/'); slash >= 0 {
							cwd = cwd[slash:]
						}
					}
					fromParts = posixPathComponents(tspath.GetDirectoryPath(ctx.SourceFile.FileName().AsString()), cwd)
				}
				relative := relativeImportPath(fromParts, source.Specifier().Text(), cwd)
				text, ok := quoteModulePath(relative)
				if !ok {
					return nil
				}
				return []rule.RuleFix{rule.RuleFixReplace(ctx.SourceFile, source.Specifier(), text)}
			})
		}, visitOpts)
	},
}

// The fix uses POSIX separators on every host. tspath also normalizes literal
// backslashes and drive letters, which would change these module specifiers.
func posixPathComponents(value, cwd string) []string {
	if !path.IsAbs(value) {
		value = path.Join(cwd, value)
	}
	return strings.FieldsFunc(path.Clean(value), func(r rune) bool { return r == '/' })
}

func relativeImportPath(fromParts []string, to, cwd string) string {
	toParts := posixPathComponents(to, cwd)
	common := 0
	for common < len(fromParts) && common < len(toParts) && fromParts[common] == toParts[common] {
		common++
	}
	relative := strings.TrimSuffix(strings.Repeat("../", len(fromParts)-common)+strings.Join(toParts[common:], "/"), "/")
	// Without a parent-directory segment, even a name like .hidden needs ./.
	if common == len(fromParts) {
		relative = "./" + relative
	}
	return relative
}

// JSON handles ordinary text; preserve lone surrogates as JS Unicode escapes
// instead of letting the encoder replace their compiler WTF-8 representation.
func quoteModulePath(value string) (string, bool) {
	if utf8.ValidString(value) {
		text, err := json.Marshal(value)
		return string(text), err == nil
	}
	var quoted strings.Builder
	quoted.WriteByte('"')
	start := 0
	for offset := 0; offset < len(value); {
		r, size := ecmascript.DecodeStringRune(value[offset:])
		if r == utf8.RuneError && size == 1 {
			return "", false
		}
		if utf16.IsSurrogate(r) {
			text, err := json.Marshal(value[start:offset])
			if err != nil {
				return "", false
			}
			quoted.Write(text[1 : len(text)-1])
			quoted.WriteString(`\u`)
			quoted.WriteString(strconv.FormatInt(int64(r), 16))
			start = offset + size
		}
		offset += size
	}
	text, err := json.Marshal(value[start:])
	if err != nil {
		return "", false
	}
	quoted.Write(text[1:])
	return quoted.String(), true
}
