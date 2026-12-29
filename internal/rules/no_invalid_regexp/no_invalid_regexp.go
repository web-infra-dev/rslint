package no_invalid_regexp

import (
	_ "embed"
	"errors"
	"fmt"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
)

//go:embed no_invalid_regexp.schema.json
var schemaJSON []byte

// validFlags is the set of standard RegExp flags.
var validFlags = map[byte]bool{
	'd': true,
	'g': true,
	'i': true,
	'm': true,
	's': true,
	'u': true,
	'v': true,
	'y': true,
}

// https://eslint.org/docs/latest/rules/no-invalid-regexp
var NoInvalidRegexpRule = rule.Rule{
	Name:   "no-invalid-regexp",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		// Check source text before Globals.Access so files without RegExp
		// do not trigger lazy inline global directive parsing.
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "RegExp") ||
			!ctx.Globals.Access("RegExp").IsDeclared() {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		opts := parseOptions(ruleCtx, options)

		report := func(node *ast.Node, msg string) {
			ruleCtx.ReportNode(node, rule.RuleMessage{
				Id:          "regexMessage",
				Description: msg + ".",
			})
		}

		check := func(node *ast.Node, callee *ast.Node, args *ast.NodeList) {
			callee = ast.SkipParentheses(callee)
			if callee == nil || callee.Kind != ast.KindIdentifier {
				return
			}
			if callee.AsIdentifier().Text != "RegExp" {
				return
			}
			if ruleCtx.Refs != nil {
				if !ruleCtx.Refs.IsGlobalReference(callee) {
					return
				}
			} else if utils.IsShadowed(callee, "RegExp") {
				return
			}

			// No arguments means RegExp() which is valid (produces /(?:)/)
			if args == nil || len(args.Nodes) == 0 {
				return
			}

			// Get flags (second argument)
			var flags *string // nil means unknown (non-literal)
			if len(args.Nodes) >= 2 {
				flagsNode := args.Nodes[1]
				if flagsNode.Kind == ast.KindStringLiteral {
					f := flagsNode.AsStringLiteral().Text
					flags = &f
				}
			} else {
				empty := ""
				flags = &empty
			}

			// Validate flags if known
			if flags != nil {
				if msg := validateFlags(*flags, opts.allowConstructorFlags); msg != "" {
					report(node, msg)
					return
				}
			}

			// Validate pattern only if first argument is a string literal
			patternNode := args.Nodes[0]
			if patternNode.Kind != ast.KindStringLiteral {
				return
			}
			pattern := patternNode.AsStringLiteral().Text

			if flags != nil {
				// Known flags: validate pattern with those flags
				if msg := validatePattern(pattern, *flags); msg != "" {
					report(node, msg)
				}
			} else {
				// Unknown flags: only report if pattern is invalid in ALL
				// flag combinations (unicode, unicodeSets, neither)
				if msg := validatePatternUnknownFlags(pattern); msg != "" {
					report(node, msg)
				}
			}
		}

		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				callExpr := node.AsCallExpression()
				check(node, callExpr.Expression, callExpr.Arguments)
			},
			ast.KindNewExpression: func(node *ast.Node) {
				newExpr := node.AsNewExpression()
				check(node, newExpr.Expression, newExpr.Arguments)
			},
		}
	},
}

// validateFlags checks for invalid or duplicate flags, and mutually exclusive u/v.
// Returns an error message or empty string if valid.
// Follows ESLint's validation order: strip valid flags → check u+v → check duplicates → check invalid.
func validateFlags(flags string, allowConstructorFlags map[byte]bool) string {
	allFlags := make(map[byte]bool)
	for k, v := range validFlags {
		allFlags[k] = v
	}
	for k, v := range allowConstructorFlags {
		allFlags[k] = v
	}

	// Strip all valid/allowed flags (one occurrence each) to get flagsToCheck
	remaining := flags
	for ch := range allFlags {
		remaining = strings.Replace(remaining, string(ch), "", 1)
	}

	// Collect duplicate flags (remaining chars that are in allFlags)
	var duplicates []byte
	for i := range len(remaining) {
		if allFlags[remaining[i]] {
			duplicates = append(duplicates, remaining[i])
		}
	}

	// Check mutually exclusive u and v first
	if strings.Contains(flags, "u") && strings.Contains(flags, "v") {
		return "Regex 'u' and 'v' flags cannot be used together"
	}

	// Then check duplicates
	if len(duplicates) > 0 {
		return fmt.Sprintf("Duplicate flags ('%s') supplied to RegExp constructor", string(duplicates))
	}

	// Then check invalid flags
	if remaining != "" {
		return fmt.Sprintf("Invalid flags supplied to RegExp constructor '%s'", remaining)
	}

	return ""
}

// normalizeCompileFlags filters flags to the subset that affects pattern
// compilation. Flags are validated separately by validateFlags, which also
// honors allowConstructorFlags. `v` extends `u` rather than replacing it, and
// the set syntax it adds is not supported, so it is read as the `u` it builds
// on.
func normalizeCompileFlags(flags string) string {
	var buf [4]byte
	n := 0
	hasU := false
	for _, flag := range "imsu" { // cspell:ignore imsu
		if strings.ContainsRune(flags, flag) {
			buf[n] = byte(flag)
			n++
			if flag == 'u' {
				hasU = true
			}
		}
	}
	if !hasU && strings.ContainsRune(flags, 'v') {
		buf[n] = 'u'
		n++
	}
	if n == 0 {
		return ""
	}
	if n == 1 && buf[0] == 'u' {
		return "u"
	}
	return string(buf[:n])
}

// validatePattern reports whether the pattern compiles as a JavaScript
// RegExp, returning an error message or the empty string when it does.
// See no_invalid_regexp.md "Known Limitations" for the misalignments that
// remain against ESLint.
func validatePattern(pattern string, flags string) string {
	return validateWithCompileFlags(pattern, normalizeCompileFlags(flags))
}

func validatePatternUnknownFlags(pattern string) string {
	return validatePatternUnknownFlagsWith(pattern, validateWithCompileFlags)
}

func validatePatternUnknownFlagsWith(pattern string, validate func(pattern, compileFlags string) string) string {
	// Check non-unicode first: most patterns pass on the first check, and when
	// all modes fail ESLint reports the non-unicode diagnostic.
	nonUnicodeMsg := validate(pattern, normalizeCompileFlags(""))
	if nonUnicodeMsg == "" {
		return ""
	}
	uCompileFlags := normalizeCompileFlags("u")
	if validate(pattern, uCompileFlags) == "" {
		return ""
	}
	vCompileFlags := normalizeCompileFlags("v")
	if vCompileFlags != uCompileFlags && validate(pattern, vCompileFlags) == "" {
		return ""
	}
	return nonUnicodeMsg
}

func validateWithCompileFlags(pattern string, compileFlags string) string {
	err := esregexp.Validate(pattern, compileFlags)
	if err != nil {
		errMsg := err.Error()
		// A regexp2 message opens with "error parsing regexp: ", which says
		// nothing the diagnostic has not already said. Trimming up to the
		// first ": " drops it — but the package's own errors name what they
		// refused after that same separator, so trimming there would keep the
		// refused text and throw the explanation away.
		if !errors.Is(err, esregexp.ErrUnsupportedSyntax) && !errors.Is(err, esregexp.ErrUnsupportedFlag) {
			if idx := strings.Index(errMsg, ": "); idx != -1 {
				errMsg = errMsg[idx+2:]
			}
		}
		return fmt.Sprintf("Invalid regular expression: /%s/: %s", pattern, errMsg)
	}
	return ""
}

type noInvalidRegexpOptions struct {
	allowConstructorFlags map[byte]bool
}

func parseOptions(ctx rule.RuleContext, options []any) noInvalidRegexpOptions {
	if len(options) == 0 {
		return noInvalidRegexpOptions{}
	}
	return rule.CachedByOptions(ctx, options, func() noInvalidRegexpOptions {
		var opts noInvalidRegexpOptions
		m, _ := options[0].(map[string]any)
		if allowArr, ok := m["allowConstructorFlags"].([]interface{}); ok {
			for _, item := range allowArr {
				if str, ok := item.(string); ok {
					for i := range len(str) {
						if opts.allowConstructorFlags == nil {
							opts.allowConstructorFlags = make(map[byte]bool)
						}
						opts.allowConstructorFlags[str[i]] = true
					}
				}
			}
		}
		return opts
	})
}
