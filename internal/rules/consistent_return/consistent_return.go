package consistent_return

import (
	_ "embed"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"

	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/cfg"
)

//go:embed consistent_return.schema.json
var schemaJSON []byte

func buildMissingReturnMessage(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "missingReturn",
		Description: "Expected to return a value at the end of " + name + ".",
		Data:        map[string]string{"name": name},
	}
}

func buildMissingReturnValueMessage(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "missingReturnValue",
		Description: name + " expected a return value.",
		Data:        map[string]string{"name": name},
	}
}

func buildUnexpectedReturnValueMessage(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unexpectedReturnValue",
		Description: name + " expected no return value.",
		Data:        map[string]string{"name": name},
	}
}

type options struct {
	treatUndefinedAsUnspecified bool
}

func parseOptions(rawOptions []any) options {
	opts := options{treatUndefinedAsUnspecified: false}
	if len(rawOptions) == 0 {
		return opts
	}
	m, _ := rawOptions[0].(map[string]any)
	if value, ok := m["treatUndefinedAsUnspecified"].(bool); ok {
		opts.treatUndefinedAsUnspecified = value
	}
	return opts
}

// https://eslint.org/docs/latest/rules/consistent-return
var ConsistentReturnRule = rule.Rule{
	Name:   "consistent-return",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, rawOptions []any) rule.RuleListeners {
		return NewListeners(ctx, rawOptions, ReturnChecks{})
	},
}

// ReturnChecks supplies the TypeScript extension's return classification while
// retaining the core rule's code paths, diagnostics, and implicit-return checks.
// Nil callbacks preserve the core rule's syntax-only behavior.
type ReturnChecks struct {
	SkipReturn  func(root, statement *ast.Node) bool
	IsUndefined func(expression *ast.Node) bool
}

// NewListeners creates the shared consistent-return traversal. Type-aware rules
// may ignore a bare return or classify a precisely undefined expression as an
// unspecified value without mutating the AST used by other rules.
func NewListeners(ctx rule.RuleContext, rawOptions []any, checks ReturnChecks) rule.RuleListeners {
	if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "return") {
		return nil
	}
	ruleCtx := ctx
	returnChecks := checks
	opts := parseOptions(rawOptions)

	// Every diagnostic depends on the code path a `return` belongs to, so
	// collect the returns first and judge them once the file is walked.
	var returns []*ast.Node
	return rule.RuleListeners{
		ast.KindReturnStatement: func(node *ast.Node) {
			returns = append(returns, node)
		},
		rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
			if len(returns) == 0 {
				return
			}
			report(&ruleCtx, returns, opts, returnChecks)
		},
	}
}

// diagnostic is one pending report. ESLint emits the per-`return` reports while
// it walks and the "missing return" reports at each function's exit, then sorts
// everything by position before handing it to the user; collecting and sorting
// here reproduces that order.
type diagnostic struct {
	textRange core.TextRange
	message   rule.RuleMessage
}

// codePathEntry mirrors ESLint's `funcInfo`: the first `return` reached in a
// code path decides whether every later one in it must also carry a value.
type codePathEntry struct {
	root           *ast.Node
	hasReturnValue bool
	name           string
}

func report(ctx *rule.RuleContext, returns []*ast.Node, opts options, checks ReturnChecks) {
	if len(returns) == 0 {
		return
	}
	var entryByRoot map[*ast.Node]int
	var entries []codePathEntry
	var diagnostics []diagnostic

	// The returns arrive in source order, which is the order ESLint's traversal
	// reaches them in. Consistency is decided by that order alone — a `return`
	// no code path can reach still counts.
	for _, node := range returns {
		root := cfg.RootOf(node)
		if root == nil || !isCheckedRoot(root) {
			continue
		}
		if checks.SkipReturn != nil && checks.SkipReturn(root, node) {
			continue
		}

		hasReturnValue := returnsValue(node, opts, checks)
		idx, exists := entryByRoot[root]
		if !exists {
			if entryByRoot == nil {
				entryByRoot = make(map[*ast.Node]int)
			}
			entryByRoot[root] = len(entries)
			entries = append(entries, codePathEntry{
				root:           root,
				hasReturnValue: hasReturnValue,
			})
			continue
		}
		entry := &entries[idx]
		if entry.hasReturnValue != hasReturnValue {
			if entry.name == "" {
				entry.name = inconsistentReturnName(root)
			}
			var msg rule.RuleMessage
			if entry.hasReturnValue {
				msg = buildMissingReturnValueMessage(entry.name)
			} else {
				msg = buildUnexpectedReturnValueMessage(entry.name)
			}
			diagnostics = append(diagnostics, diagnostic{
				textRange: utils.TrimNodeTextRange(ctx.SourceFile, node),
				message:   msg,
			})
		}
	}

	for i := range entries {
		entry := &entries[i]
		if !entry.hasReturnValue || allowsImplicitReturn(entry.root) {
			continue
		}
		if !cfg.Build(entry.root, cfg.Hooks[struct{}]{}).EndReachable {
			continue
		}
		diagnostics = append(diagnostics, diagnostic{
			textRange: implicitReturnRange(ctx.SourceFile, entry.root),
			message:   buildMissingReturnMessage(implicitReturnName(entry.root)),
		})
	}

	if len(diagnostics) > 1 {
		slices.SortStableFunc(diagnostics, func(a, b diagnostic) int {
			return a.textRange.Pos() - b.textRange.Pos()
		})
	}
	for _, d := range diagnostics {
		ctx.ReportRange(d.textRange, d.message)
	}
}

// isCheckedRoot reports whether a code path root is one ESLint judges. Upstream
// listens on `Program:exit` plus the three ESTree function types, which between
// them cover the source file and every tsgo function-like kind. A class static
// block and a class field initializer are left out, and neither may hold a
// `return`.
func isCheckedRoot(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindSourceFile,
		ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction,
		ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
		return true
	}
	return false
}

// returnsValue reports whether a `return` statement hands back a value. Under
// `treatUndefinedAsUnspecified` the identifier `undefined` and any `void`
// expression are read as handing back nothing.
func returnsValue(node *ast.Node, opts options, checks ReturnChecks) bool {
	expression := node.AsReturnStatement().Expression
	if expression == nil {
		return false
	}
	if !opts.treatUndefinedAsUnspecified {
		return true
	}
	if checks.IsUndefined != nil && checks.IsUndefined(expression) {
		return false
	}
	// ESTree has no parenthesis node, so `return (undefined)` reads the same as
	// `return undefined` upstream.
	expression = ast.SkipParentheses(expression)
	if expression.Kind == ast.KindVoidExpression {
		return false
	}
	return expression.Kind != ast.KindIdentifier || expression.AsIdentifier().Text != "undefined"
}

// allowsImplicitReturn reports whether a code path may end without a value even
// though it returns one elsewhere: a class constructor, and a function whose own
// name starts with an uppercase letter, which ESLint reads as an ES5-style
// constructor.
func allowsImplicitReturn(node *ast.Node) bool {
	return isClassConstructor(node) || utils.IsES5Constructor(node)
}

// isClassConstructor reports whether node is the class's own constructor. tsgo
// parses a `static` member named `constructor` as a ConstructorDeclaration
// too, and that one is an ordinary static method.
func isClassConstructor(node *ast.Node) bool {
	return node.Kind == ast.KindConstructor &&
		!ast.HasSyntacticModifier(node, ast.ModifierFlagsStatic)
}

func implicitReturnName(node *ast.Node) string {
	if node.Kind == ast.KindSourceFile {
		return "program"
	}
	return utils.GetFunctionNameWithKindCore(node)
}

func inconsistentReturnName(node *ast.Node) string {
	if node.Kind == ast.KindSourceFile {
		return "Program"
	}
	return utils.UpperCaseFirstASCII(utils.GetFunctionNameWithKindCore(node))
}

// implicitReturnRange is where ESLint points the "missing return" report: the
// `=>` of an arrow function, the key of a class member or of an object-literal
// shorthand method, and otherwise the function's own name or the keyword that
// opens it.
func implicitReturnRange(sourceFile *ast.SourceFile, node *ast.Node) core.TextRange {
	switch node.Kind {
	case ast.KindSourceFile:
		// The head of the program. ESLint reports a bare line/column there,
		// with no end position of its own.
		return core.NewTextRange(0, 0)

	case ast.KindArrowFunction:
		return scanner.GetRangeOfTokenAtPosition(sourceFile, node.AsArrowFunction().EqualsGreaterThanToken.Pos())

	case ast.KindMethodDeclaration:
		// A class method and an object-literal shorthand method are both a
		// keyed member upstream, reported on that key.
		return memberKeyRange(sourceFile, node)

	case ast.KindConstructor:
		// A ConstructorDeclaration carries no name node, so its key is the
		// token the modifiers end at: the `constructor` keyword, or the
		// string that spells it.
		return constructorKeyRange(sourceFile, node)

	case ast.KindGetAccessor, ast.KindSetAccessor:
		if node.Parent != nil && ast.IsClassLike(node.Parent) {
			return memberKeyRange(sourceFile, node)
		}
		// An object-literal accessor is an ordinary property upstream, and the
		// function it holds starts at the `(` of the parameter list.
		if name := node.Name(); name != nil {
			return scanner.GetRangeOfTokenAtPosition(sourceFile, name.End())
		}
	}

	if name := ownFunctionName(node); name != nil {
		return utils.TrimNodeTextRange(sourceFile, name)
	}
	return openingKeywordRange(sourceFile, node)
}

func constructorKeyRange(sourceFile *ast.SourceFile, node *ast.Node) core.TextRange {
	pos := node.Pos()
	if modifiers := node.Modifiers(); modifiers != nil && len(modifiers.Nodes) > 0 {
		pos = modifiers.Nodes[len(modifiers.Nodes)-1].End()
	}
	return scanner.GetRangeOfTokenAtPosition(sourceFile, pos)
}

func memberKeyRange(sourceFile *ast.SourceFile, node *ast.Node) core.TextRange {
	name := node.Name()
	if name == nil {
		return utils.TrimNodeTextRange(sourceFile, node)
	}
	if name.Kind == ast.KindComputedPropertyName {
		// Upstream reports the key expression itself, not the brackets.
		name = ast.SkipParentheses(name.AsComputedPropertyName().Expression)
	}
	return utils.TrimNodeTextRange(sourceFile, name)
}

// ownFunctionName returns the name a function carries itself, which is the only
// name upstream's `node.id` holds — a method's key and a variable the function
// is assigned to are not it.
func ownFunctionName(node *ast.Node) *ast.Node {
	switch node.Kind {
	case ast.KindFunctionDeclaration:
		return node.AsFunctionDeclaration().Name()
	case ast.KindFunctionExpression:
		return node.AsFunctionExpression().Name()
	}
	return nil
}

// openingKeywordRange returns the token an anonymous function opens with:
// `async` when it is async, `function` otherwise. `export` and `default` belong
// to the surrounding declaration upstream, so they are stepped over.
func openingKeywordRange(sourceFile *ast.SourceFile, node *ast.Node) core.TextRange {
	pos := node.Pos()
	if modifiers := node.Modifiers(); modifiers != nil {
		for _, modifier := range modifiers.Nodes {
			if modifier.Kind == ast.KindExportKeyword || modifier.Kind == ast.KindDefaultKeyword {
				pos = modifier.End()
			}
		}
	}
	return scanner.GetRangeOfTokenAtPosition(sourceFile, pos)
}
