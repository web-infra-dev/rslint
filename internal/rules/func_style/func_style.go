package func_style

import (
	_ "embed"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed func_style.schema.json
var schemaJSON []byte

// https://eslint.org/docs/latest/rules/func-style
var FuncStyleRule = rule.Rule{
	Name:   "func-style",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)
		enforceDeclarations := opts.style == "declaration"
		needsDeclarationReport := enforceDeclarations || opts.namedExports == "declaration"
		needsExpressionReport := !enforceDeclarations || opts.namedExports == "expression"
		needsArrowCheck := !opts.allowArrowFunctions && needsDeclarationReport

		if ctx.SourceFile != nil {
			text := ctx.SourceFile.Text()
			if !needsArrowCheck {
				if !strings.Contains(text, "function") {
					return nil
				}
			} else if !strings.Contains(text, "=>") && !strings.Contains(text, "function") {
				return nil
			}
		}

		return buildListeners(ctx, opts, enforceDeclarations, needsDeclarationReport, needsExpressionReport, needsArrowCheck)
	},
}

func reportExpression(ctx *rule.RuleContext, node *ast.Node) {
	start := utils.FindFunctionKeywordPos(ctx.SourceFile, node)
	ctx.ReportRange(core.NewTextRange(start, node.End()), rule.RuleMessage{
		Id:          "expression",
		Description: "Expected a function expression.",
	})
}

func reportDeclaration(ctx *rule.RuleContext, declarator *ast.Node) {
	ctx.ReportNode(declarator, rule.RuleMessage{
		Id:          "declaration",
		Description: "Expected a function declaration.",
	})
}

func assignedDeclaratorToReport(opts funcStyleOptions, enforceDeclarations bool, node *ast.Node) (*ast.Node, bool) {
	// ESTree exposes neither source parentheses nor wrappers synthesized
	// from JSDoc `@type`/`@satisfies` casts. Authored TypeScript
	// assertions remain visible and intentionally stop this parent check.
	declarator := utils.ESTreeParent(node)
	if declarator == nil || declarator.Kind != ast.KindVariableDeclaration {
		return nil, false
	}
	if declType := declarator.AsVariableDeclaration().Type; opts.allowTypeAnnotation &&
		declType != nil && !utils.IsJSDocSyntaxNode(declType) {
		return nil, false
	}
	isNamed := isNamedExportedDeclarator(declarator)

	if (enforceDeclarations && (opts.namedExports == "" || !isNamed)) ||
		(isNamed && opts.namedExports == "declaration") {
		return declarator, true
	}
	return nil, false
}

func checkAssignedToVariable(ctx *rule.RuleContext, opts funcStyleOptions, enforceDeclarations bool, node *ast.Node) {
	if declarator, ok := assignedDeclaratorToReport(opts, enforceDeclarations, node); ok {
		reportDeclaration(ctx, declarator)
	}
}

func checkFunctionDeclaration(ctx *rule.RuleContext, opts funcStyleOptions, enforceDeclarations bool, overloads *overloadChecker, node *ast.Node) {
	if !enforceDeclarations && !isDefaultExport(node) &&
		(opts.namedExports == "" || !isNamedExport(node)) &&
		!overloads.isOverloaded(node) {
		reportExpression(ctx, node)
	}
	if isNamedExport(node) && opts.namedExports == "expression" && !overloads.isOverloaded(node) {
		reportExpression(ctx, node)
	}
}

func containsOwnThisOrSuper(arrow *ast.Node, isJSFile bool) bool {
	found := false
	var visit ast.Visitor
	visit = func(node *ast.Node) bool {
		if found || node == nil || utils.IsJSDocSyntaxNode(node) {
			return found
		}
		if isJSFile {
			switch node.Kind {
			case ast.KindParenthesizedExpression, ast.KindAsExpression, ast.KindSatisfiesExpression:
				if expr := utils.JSDocTypeCastExpression(node); expr != nil {
					return visit(expr)
				}
			}
		}
		switch node.Kind {
		case ast.KindThisKeyword, ast.KindSuperKeyword:
			found = true
			return true
		case ast.KindTypeQuery:
			// typescript-eslint exposes `this` in `typeof this` as a
			// ThisExpression. tsgo instead uses an Identifier or ThisType
			// under TypeQuery, optionally inside a qualified-name or
			// property-access chain.
			if utils.TypeQueryThisRoot(node) != nil {
				found = true
				return true
			}
		case ast.KindArrowFunction:
			// ESLint's func-style opens a separate frame for each arrow
			// function, so `this`/`super` in a nested arrow does not exempt
			// an enclosing arrow.
			return false
		case ast.KindFunctionDeclaration, ast.KindFunctionExpression:
			if node.Body() != nil {
				return false
			}
		case ast.KindMethodDeclaration, ast.KindGetAccessor,
			ast.KindSetAccessor, ast.KindConstructor:
			if node.Body() != nil {
				// tsgo keeps a member's decorators and computed name inside
				// the member node, while ESTree hangs both off
				// MethodDefinition/Property outside the FunctionExpression.
				if mods := node.Modifiers(); mods != nil {
					for _, m := range mods.Nodes {
						if m != nil && m.Kind == ast.KindDecorator && visit(m) {
							return true
						}
					}
				}
				if name := node.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
					return visit(name)
				}
				return false
			}
		}
		return node.ForEachChild(visit)
	}
	arrow.ForEachChild(visit)
	return found
}

func buildListeners(
	ctx rule.RuleContext,
	opts funcStyleOptions,
	enforceDeclarations bool,
	needsDeclarationReport bool,
	needsExpressionReport bool,
	needsArrowCheck bool,
) rule.RuleListeners {
	var overloads overloadChecker
	listeners := make(rule.RuleListeners, 3)

	if needsExpressionReport {
		listeners[ast.KindFunctionDeclaration] = func(node *ast.Node) {
			if node.AsFunctionDeclaration().Body == nil {
				// Overload signature or ambient `declare function`: ESLint
				// parses these as TSDeclareFunction, a node kind with no
				// listener attached, so upstream never visits them.
				return
			}
			checkFunctionDeclaration(&ctx, opts, enforceDeclarations, &overloads, node)
		}
	}
	if needsDeclarationReport {
		listeners[ast.KindFunctionExpression] = func(node *ast.Node) {
			if node.Body() != nil {
				checkAssignedToVariable(&ctx, opts, enforceDeclarations, node)
			}
		}
	}
	if needsArrowCheck {
		isJSFile := ast.IsSourceFileJS(ctx.SourceFile)
		listeners[ast.KindArrowFunction] = func(node *ast.Node) {
			declarator, ok := assignedDeclaratorToReport(opts, enforceDeclarations, node)
			if !ok {
				return
			}
			if containsOwnThisOrSuper(node, isJSFile) {
				return
			}
			reportDeclaration(&ctx, declarator)
		}
	}

	return listeners
}

type funcStyleOptions struct {
	style               string
	allowArrowFunctions bool
	allowTypeAnnotation bool
	namedExports        string
}

func parseOptions(options []any) funcStyleOptions {
	opts := funcStyleOptions{style: "expression"}
	if len(options) > 0 {
		if s, ok := options[0].(string); ok {
			opts.style = s
		}
	}
	if len(options) > 1 {
		if m, ok := options[1].(map[string]any); ok {
			if v, ok := m["allowArrowFunctions"].(bool); ok {
				opts.allowArrowFunctions = v
			}
			if v, ok := m["allowTypeAnnotation"].(bool); ok {
				opts.allowTypeAnnotation = v
			}
			if overrides, ok := m["overrides"].(map[string]any); ok {
				if v, ok := overrides["namedExports"].(string); ok {
					opts.namedExports = v
				}
			}
		}
	}
	return opts
}

// isDefaultExport reports whether node itself carries both the `export` and
// `default` modifiers (`export default function foo() {}`).
func isDefaultExport(node *ast.Node) bool {
	flags := node.ModifierFlags()
	return flags&ast.ModifierFlagsExport != 0 && flags&ast.ModifierFlagsDefault != 0
}

// isNamedExport reports whether node carries `export` without `default`.
func isNamedExport(node *ast.Node) bool {
	flags := node.ModifierFlags()
	return flags&ast.ModifierFlagsExport != 0 && flags&ast.ModifierFlagsDefault == 0
}

// isNamedExportedDeclarator reports whether declarator (a VariableDeclaration
// node, i.e. an ESTree VariableDeclarator) sits inside a named-exported
// `export var/let/const ...` statement. tsgo attaches the `export` modifier to
// the enclosing VariableStatement, not to the declarator itself.
func isNamedExportedDeclarator(declarator *ast.Node) bool {
	list := declarator.Parent
	if list == nil || list.Kind != ast.KindVariableDeclarationList {
		return false
	}
	stmt := list.Parent
	if stmt == nil || stmt.Kind != ast.KindVariableStatement {
		return false
	}
	return isNamedExport(stmt)
}

type overloadKey struct {
	name    string
	wrapper functionExportWrapper
}

// overloadChecker caches per-block/per-switch overload signature sets lazily so
// checking N function declarations in the same container stays O(N) instead of O(N^2).
type overloadChecker struct {
	cache map[*ast.Node]map[overloadKey]struct{}
}

// isOverloaded reports whether node (a FunctionDeclaration with a body) is the
// implementation of a set of overload signatures: one or more same-named,
// body-less FunctionDeclarations declared alongside it with matching export
// wrappers.
func (c *overloadChecker) isOverloaded(node *ast.Node) bool {
	nameNode := node.Name()
	if nameNode == nil {
		return false
	}
	parent := node.Parent
	if parent == nil {
		return false
	}

	var container *ast.Node
	var isCaseBlock bool
	// A `switch` case's overload signatures may be spread across sibling
	// cases (falling through to a shared implementation), so the search
	// covers every clause of the enclosing switch, not just the current one.
	if parent.Kind == ast.KindCaseClause || parent.Kind == ast.KindDefaultClause {
		caseBlock := parent.Parent
		if caseBlock == nil || caseBlock.Kind != ast.KindCaseBlock {
			return false
		}
		container = caseBlock
		isCaseBlock = true
	} else if parent.CanHaveStatements() {
		container = parent
	} else {
		return false
	}

	if c.cache == nil {
		c.cache = make(map[*ast.Node]map[overloadKey]struct{}, 4)
	}
	set, ok := c.cache[container]
	if !ok {
		if isCaseBlock {
			for _, clause := range container.AsCaseBlock().Clauses.Nodes {
				set = collectOverloadSignatures(set, clause.Statements())
			}
		} else {
			set = collectOverloadSignatures(set, container.Statements())
		}
		c.cache[container] = set
	}
	if len(set) == 0 {
		return false
	}
	_, overloaded := set[overloadKey{name: nameNode.Text(), wrapper: exportWrapperForFunction(node)}]
	return overloaded
}

type functionExportWrapper uint8

const (
	bareFunction functionExportWrapper = iota
	namedExportedFunction
	defaultExportedFunction
)

func exportWrapperForFunction(node *ast.Node) functionExportWrapper {
	if isDefaultExport(node) {
		return defaultExportedFunction
	}
	if isNamedExport(node) {
		return namedExportedFunction
	}
	return bareFunction
}

func collectOverloadSignatures(set map[overloadKey]struct{}, statements []*ast.Node) map[overloadKey]struct{} {
	for _, stmt := range statements {
		if stmt.Kind != ast.KindFunctionDeclaration {
			continue
		}
		if stmt.AsFunctionDeclaration().Body != nil {
			continue
		}
		nameNode := stmt.Name()
		if nameNode == nil {
			continue
		}
		if set == nil {
			set = make(map[overloadKey]struct{}, 4)
		}
		set[overloadKey{name: nameNode.Text(), wrapper: exportWrapperForFunction(stmt)}] = struct{}{}
	}
	return set
}
