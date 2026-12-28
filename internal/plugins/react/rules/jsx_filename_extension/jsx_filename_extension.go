package jsx_filename_extension

import (
	_ "embed"
	"fmt"
	"path"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
)

//go:embed jsx_filename_extension.schema.json
var schemaJSON []byte

type ruleOptions struct {
	extensions             []string
	allow                  string
	ignoreFilesWithoutCode bool
}

var defaultOptions = ruleOptions{
	extensions: []string{".jsx"},
	allow:      "always",
}

func (o ruleOptions) isExtensionAllowed(ext string) bool {
	for _, e := range o.extensions {
		if e == ext {
			return true
		}
	}
	return false
}

func parseOptions(ctx rule.RuleContext, options []any) ruleOptions {
	if len(options) == 0 {
		return defaultOptions
	}
	return rule.CachedByOptions(ctx, options, func() ruleOptions {
		opts := defaultOptions
		optsMap, _ := options[0].(map[string]interface{})
		if extArr, ok := optsMap["extensions"].([]interface{}); ok {
			exts := make([]string, 0, len(extArr))
			for _, e := range extArr {
				if s, ok := e.(string); ok {
					exts = append(exts, s)
				}
			}
			opts.extensions = exts
		}
		if a, ok := optsMap["allow"].(string); ok {
			opts.allow = a
		}
		opts.ignoreFilesWithoutCode, _ = optsMap["ignoreFilesWithoutCode"].(bool)
		return opts
	})
}

// JsxFilenameExtensionRule restricts file extensions that may contain JSX.
var JsxFilenameExtensionRule = rule.Rule{
	Name:   "react/jsx-filename-extension",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(ctx, options)

		fileName := ctx.SourceFile.FileName().AsString()

		// Skip virtual files like <text>
		if strings.HasPrefix(fileName, "<") {
			return nil
		}

		ext := path.Ext(fileName)

		if opts.allow == "as-needed" && opts.isExtensionAllowed(ext) {
			if opts.ignoreFilesWithoutCode && (ctx.SourceFile.Statements == nil || len(ctx.SourceFile.Statements.Nodes) == 0) {
				return nil
			}
			hasJSX := ctx.SourceFile.LanguageVariant == core.LanguageVariantJSX &&
				ctx.SourceFile.SubtreeFacts()&ast.SubtreeContainsJsx != 0
			if !hasJSX {
				ctx.ReportRange(core.NewTextRange(0, 0), rule.RuleMessage{
					Id:          "extensionOnlyForJSX",
					Description: fmt.Sprintf("Only files containing JSX may use the extension '%s'", ext),
				})
			}
			return nil
		}

		if !opts.isExtensionAllowed(ext) {
			if ctx.SourceFile.LanguageVariant != core.LanguageVariantJSX ||
				ctx.SourceFile.SubtreeFacts()&ast.SubtreeContainsJsx == 0 {
				return nil
			}
			return makeNoJSXListeners(ctx, ext)
		}

		return nil
	},
}

type noJSXReporter struct {
	ctx      rule.RuleContext
	ext      string
	reported bool
}

func (r *noJSXReporter) report(node *ast.Node) {
	if !r.reported {
		r.reported = true
		r.ctx.ReportNode(node, rule.RuleMessage{
			Id:          "noJSXWithExtension",
			Description: fmt.Sprintf("JSX not allowed in files with extension '%s'", r.ext),
		})
	}
}

func makeNoJSXListeners(ctx rule.RuleContext, ext string) rule.RuleListeners {
	r := &noJSXReporter{ctx: ctx, ext: ext}
	return rule.RuleListeners{
		ast.KindJsxElement:            r.report,
		ast.KindJsxSelfClosingElement: r.report,
		ast.KindJsxFragment:           r.report,
	}
}
