package strict

import (
	_ "embed"
	"fmt"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed strict.schema.json
var schemaJSON []byte

// https://eslint.org/docs/latest/rules/strict
//
// NOTE: rslint does not expose parserOptions ecmaFeatures.impliedStrict /
// ecmaFeatures.globalReturn, so those ESLint code paths are unreachable.
// See strict.md "Differences from ESLint" for the user-visible contract.

type strictMode int

const (
	modeNever strictMode = iota
	modeGlobal
	modeFunction
	modeModule
)

func (m strictMode) messageId() string {
	switch m {
	case modeNever:
		return "never"
	case modeGlobal:
		return "global"
	case modeFunction:
		return "function"
	case modeModule:
		return "module"
	}
	return ""
}

// shouldFix mirrors ESLint's shouldFix — true when the reported diagnostic
// corresponds to a redundant directive that should simply be removed.
func shouldFix(errorType string) bool {
	switch errorType {
	case "multiple", "unnecessary", "module", "unnecessaryInClasses":
		return true
	}
	return false
}

// messageDescriptionFor returns the static description text for a given
// messageId (matches ESLint's meta.messages entries verbatim so Go tests can
// assert on Message if desired).
func messageDescriptionFor(msgId string) string {
	switch msgId {
	case "function":
		return "Use the function form of 'use strict'."
	case "global":
		return "Use the global form of 'use strict'."
	case "multiple":
		return "Multiple 'use strict' directives."
	case "never":
		return "Strict mode is not permitted."
	case "unnecessary":
		return "Unnecessary 'use strict' directive."
	case "module":
		return "'use strict' is unnecessary inside of modules."
	case "unnecessaryInClasses":
		return "'use strict' is unnecessary inside of classes."
	case "nonSimpleParameterList":
		return "'use strict' directive inside a function with non-simple parameter list throws a syntax error since ES2016."
	}
	return ""
}

// getUseStrictDirectives collects all "use strict" directives at the start of
// a statement list, stopping at the first non-matching statement. This
// mirrors ESLint's helper of the same name exactly — any leading non-matching
// ExpressionStatement terminates the scan, even if it is itself a string
// literal prologue directive (e.g. "use asm").
func getUseStrictDirectives(statements []*ast.Node) []*ast.Node {
	var directives []*ast.Node
	for _, stmt := range statements {
		if !ast.IsPrologueDirective(stmt) {
			break
		}
		expr := stmt.Expression()
		if expr == nil || expr.Text() != "use strict" {
			break
		}
		directives = append(directives, stmt)
	}
	return directives
}

// getFunctionBodyStatements returns the statements of a function's block
// body, or nil for arrow functions with expression bodies (no directive
// prologue is possible).
func getFunctionBodyStatements(node *ast.Node) []*ast.Node {
	body := node.Body()
	if body == nil || body.Kind != ast.KindBlock {
		return nil
	}
	block := body.AsBlock()
	if block == nil || block.Statements == nil {
		return nil
	}
	return block.Statements.Nodes
}

func reportDirectives(ctx rule.RuleContext, directives []*ast.Node, msgId string, fix bool) {
	desc := messageDescriptionFor(msgId)
	for _, d := range directives {
		msg := rule.RuleMessage{Id: msgId, Description: desc}
		if fix {
			ctx.ReportNodeWithDeferredFixes(d, msg, func() []rule.RuleFix {
				return []rule.RuleFix{rule.RuleFixRemove(ctx.SourceFile, d)}
			})
		} else {
			ctx.ReportNode(d, msg)
		}
	}
}

// handleProgram processes the source-file level prologue once at rule setup.
// The linter does not fire a KindSourceFile listener, so this runs eagerly.
func handleProgram(ctx rule.RuleContext, m strictMode) {
	if ctx.SourceFile.Statements == nil {
		return
	}
	body := ctx.SourceFile.Statements.Nodes
	directives := getUseStrictDirectives(body)

	if m == modeGlobal {
		if len(body) > 0 && len(directives) == 0 {
			// ESLint v9 reports the range from the first body statement to
			// the last body statement.
			startRange := utils.TrimNodeTextRange(ctx.SourceFile, body[0])
			endRange := utils.TrimNodeTextRange(ctx.SourceFile, body[len(body)-1])
			rng := core.NewTextRange(startRange.Pos(), endRange.End())
			ctx.ReportRange(rng, rule.RuleMessage{
				Id:          "global",
				Description: messageDescriptionFor("global"),
			})
		}
		if len(directives) > 1 {
			reportDirectives(ctx, directives[1:], "multiple", true)
		}
		return
	}

	// never / function / module: report every directive with the mode's
	// messageId. "function" at global scope is unfixable (shouldFix=false).
	msgId := m.messageId()
	reportDirectives(ctx, directives, msgId, shouldFix(msgId))
}

// buildSimpleListeners is the listener set for every mode except "function".
// Each function body's directive prologue is reported as a whole; no scope
// tracking is needed because the mode is fixed across the file.
func buildSimpleListeners(ctx rule.RuleContext, m strictMode) rule.RuleListeners {
	handle := func(node *ast.Node) {
		directives := getUseStrictDirectives(getFunctionBodyStatements(node))
		if len(directives) == 0 {
			return
		}
		if utils.IsSimpleParameterList(node.Parameters()) {
			msgId := m.messageId()
			reportDirectives(ctx, directives, msgId, shouldFix(msgId))
			return
		}
		ctx.ReportNode(directives[0], rule.RuleMessage{
			Id:          "nonSimpleParameterList",
			Description: messageDescriptionFor("nonSimpleParameterList"),
		})
		if len(directives) > 1 {
			reportDirectives(ctx, directives[1:], "multiple", true)
		}
	}
	return rule.RuleListeners{
		ast.KindFunctionDeclaration: handle,
		ast.KindFunctionExpression:  handle,
		ast.KindArrowFunction:       handle,
		ast.KindMethodDeclaration:   handle,
		ast.KindConstructor:         handle,
		ast.KindGetAccessor:         handle,
		ast.KindSetAccessor:         handle,
	}
}

// isClassBodyMember returns true when the given node sits in a class body
// member slot (method / accessor / constructor / field / static block). Used
// to distinguish class-body descendants from decorators, heritage clauses,
// type parameters, and other ClassDeclaration children that are visited
// outside the `{ … }` body in ESLint's ClassBody scope.
func isClassBodyMember(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindPropertyDeclaration,
		ast.KindMethodDeclaration,
		ast.KindConstructor,
		ast.KindGetAccessor,
		ast.KindSetAccessor,
		ast.KindClassStaticBlockDeclaration,
		ast.KindSemicolonClassElement:
		return true
	}
	return false
}

func isTrackedFunctionKind(kind ast.Kind) bool {
	switch kind {
	case ast.KindFunctionDeclaration,
		ast.KindFunctionExpression,
		ast.KindArrowFunction,
		ast.KindMethodDeclaration,
		ast.KindConstructor,
		ast.KindGetAccessor,
		ast.KindSetAccessor:
		return true
	}
	return false
}

// enclosingFunctionAndClass finds the nearest enclosing body-bearing function
// and whether `node` sits inside any enclosing class body member (excluding
// decorators, heritage clauses, and other non-body slots).
func enclosingFunctionAndClass(node *ast.Node) (enclosingFn *ast.Node, inClass bool) {
	child, parent := node, node.Parent
	for parent != nil {
		if enclosingFn == nil && isTrackedFunctionKind(parent.Kind) && parent.Body() != nil {
			enclosingFn = parent
			if inClass {
				return enclosingFn, true
			}
		}
		if !inClass && (parent.Kind == ast.KindClassDeclaration || parent.Kind == ast.KindClassExpression) {
			if isClassBodyMember(child) {
				inClass = true
				if enclosingFn != nil {
					return enclosingFn, true
				}
			}
		}
		child, parent = parent, parent.Parent
	}
	return enclosingFn, inClass
}

// buildFunctionModeListeners implements ESLint's "function" mode bookkeeping
// without exit listeners. `strictFuncs` records body-bearing functions that
// are in strict mode (self-declared or inherited from a strict parent);
// pre-order traversal guarantees enclosing functions are visited first.
func buildFunctionModeListeners(ctx rule.RuleContext) rule.RuleListeners {
	var strictFuncs map[*ast.Node]bool

	enterFunction := func(node *ast.Node) {
		// Skip ambient / bodyless declarations (TypeScript `declare function`,
		// abstract methods, overload signatures) — no runtime body where a
		// directive prologue applies.
		if node.Body() == nil {
			return
		}
		directives := getUseStrictDirectives(getFunctionBodyStatements(node))
		enclosingFn, isInClass := enclosingFunctionAndClass(node)
		isParentGlobal := enclosingFn == nil && !isInClass
		isParentStrict := enclosingFn != nil && strictFuncs[enclosingFn]
		isStrict := len(directives) > 0
		simpleParams := utils.IsSimpleParameterList(node.Parameters())

		if isStrict {
			first := directives[0]
			switch {
			case !simpleParams:
				ctx.ReportNode(first, rule.RuleMessage{
					Id:          "nonSimpleParameterList",
					Description: messageDescriptionFor("nonSimpleParameterList"),
				})
			case isParentStrict:
				ctx.ReportNodeWithDeferredFixes(first, rule.RuleMessage{
					Id:          "unnecessary",
					Description: messageDescriptionFor("unnecessary"),
				}, func() []rule.RuleFix {
					return []rule.RuleFix{rule.RuleFixRemove(ctx.SourceFile, first)}
				})
			case isInClass:
				ctx.ReportNodeWithDeferredFixes(first, rule.RuleMessage{
					Id:          "unnecessaryInClasses",
					Description: messageDescriptionFor("unnecessaryInClasses"),
				}, func() []rule.RuleFix {
					return []rule.RuleFix{rule.RuleFixRemove(ctx.SourceFile, first)}
				})
			}
			if len(directives) > 1 {
				reportDirectives(ctx, directives[1:], "multiple", true)
			}
		} else if isParentGlobal {
			if simpleParams {
				ctx.ReportNode(node, rule.RuleMessage{
					Id:          "function",
					Description: messageDescriptionFor("function"),
				})
			} else {
				ctx.ReportNode(node, rule.RuleMessage{
					Id:          "wrap",
					Description: fmt.Sprintf("Wrap %s in a function with 'use strict' directive.", utils.GetFunctionNameWithKind(node)),
				})
			}
		}

		if isParentStrict || isStrict {
			if strictFuncs == nil {
				strictFuncs = make(map[*ast.Node]bool, 4)
			}
			strictFuncs[node] = true
		}
	}

	return rule.RuleListeners{
		ast.KindFunctionDeclaration: enterFunction,
		ast.KindFunctionExpression:  enterFunction,
		ast.KindArrowFunction:       enterFunction,
		ast.KindMethodDeclaration:   enterFunction,
		ast.KindConstructor:         enterFunction,
		ast.KindGetAccessor:         enterFunction,
		ast.KindSetAccessor:         enterFunction,
	}
}

// parseOptions maps the configured mode name onto a strictMode. ESLint's
// "safe" mode selects the global form for CommonJS and the function form for
// scripts; module mode is applied afterwards for every configured option.
func parseOptions(options []any, sourceType string) strictMode {
	mode := "safe"
	if len(options) > 0 {
		if s, ok := options[0].(string); ok {
			mode = s
		}
	}

	switch mode {
	case "never":
		return modeNever
	case "global":
		return modeGlobal
	case "function":
		return modeFunction
	default:
		if sourceType == "commonjs" {
			return modeGlobal
		}
		return modeFunction
	}
}

func sourceFileMayHaveUseStrictDirective(sourceFile *ast.SourceFile) bool {
	if sourceFile == nil {
		return true
	}
	text := sourceFile.Text()
	return strings.Contains(text, "use strict") || strings.ContainsRune(text, '\\')
}

var StrictRule = rule.Rule{
	Name:   "strict",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		sourceType := ctx.LanguageOptions.EffectiveSourceType()
		m := parseOptions(options, sourceType)

		if sourceType == "module" {
			m = modeModule
		}

		if (m == modeModule || m == modeNever) && !sourceFileMayHaveUseStrictDirective(ctx.SourceFile) {
			return nil
		}

		handleProgram(ctx, m)

		if m == modeFunction {
			return buildFunctionModeListeners(ctx)
		}
		if m == modeGlobal && !sourceFileMayHaveUseStrictDirective(ctx.SourceFile) {
			return nil
		}
		return buildSimpleListeners(ctx, m)
	},
}
