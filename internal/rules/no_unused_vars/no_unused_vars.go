package no_unused_vars

import (
	_ "embed"
	"fmt"
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

//go:embed no_unused_vars.schema.json
var schemaJSON []byte

type Config struct {
	Vars                           string `json:"vars"`
	VarsIgnorePattern              string `json:"varsIgnorePattern"`
	Args                           string `json:"args"`
	ArgsIgnorePattern              string `json:"argsIgnorePattern"`
	CaughtErrors                   string `json:"caughtErrors"`
	CaughtErrorsIgnorePattern      string `json:"caughtErrorsIgnorePattern"`
	DestructuredArrayIgnorePattern string `json:"destructuredArrayIgnorePattern"`
	IgnoreRestSiblings             bool   `json:"ignoreRestSiblings"`
	IgnoreClassWithStaticInitBlock bool   `json:"ignoreClassWithStaticInitBlock"`
	IgnoreUsingDeclarations        bool   `json:"ignoreUsingDeclarations"`
	ReportUsedIgnorePattern        bool   `json:"reportUsedIgnorePattern"`

	varsIgnoreRe              *esregexp.RegExp
	argsIgnoreRe              *esregexp.RegExp
	caughtErrorsIgnoreRe      *esregexp.RegExp
	destructuredArrayIgnoreRe *esregexp.RegExp
}

type variableType string

const (
	variableTypeArrayDestructure variableType = "array-destructure"
	variableTypeCatchClause      variableType = "catch-clause"
	variableTypeParameter        variableType = "parameter"
	variableTypeVariable         variableType = "variable"
)

type declRootNameKey struct {
	root *ast.Node
	name string
}

type analysisContext struct {
	allUsages               map[*ast.Symbol][]*ast.Node
	writeRefs               map[*ast.Symbol][]*ast.Node
	localExportTargets      map[*ast.Symbol]bool
	globalRefsByName        map[string][]*ast.Node
	usagesByDeclRootAndName map[declRootNameKey][][]*ast.Node
	seenMergedSymbols       map[*ast.Symbol]bool
	reporter                *diagnosticReporter
	tokens                  []utils.SourceToken
}

// buildUsagesByDeclRootAndName lazily indexes collected symbol usages by
// (declRoot, identifierName) in O(D + R) time and space: each symbol's
// identifier usages are grouped by name once, and every declaration root
// owned by that symbol shares the same backing slice instead of duplicating R
// references across D declarations.
func (ac *analysisContext) buildUsagesByDeclRootAndName() {
	ac.usagesByDeclRootAndName = make(map[declRootNameKey][][]*ast.Node, len(ac.allUsages))
	for usageSym, nodes := range ac.allUsages {
		decls := usageSym.Declarations()
		if len(decls) == 0 || len(nodes) == 0 {
			continue
		}

		// Fast path: all usages of usageSym are Identifiers sharing one name
		// (e.g. repeated `var i` declarations sharing 2N references to `i`).
		// Reuse `nodes` directly without allocating or copying references.
		var singleName string
		var byName map[string][]*ast.Node
		singleFast := true
		for i, ref := range nodes {
			if !ast.IsIdentifier(ref) {
				singleFast = false
				if i > 0 {
					byName = map[string][]*ast.Node{singleName: append([]*ast.Node(nil), nodes[:i]...)}
				}
				for _, rest := range nodes[i+1:] {
					if ast.IsIdentifier(rest) {
						if byName == nil {
							byName = make(map[string][]*ast.Node)
						}
						restName := rest.Text()
						byName[restName] = append(byName[restName], rest)
					}
				}
				break
			}
			refName := ref.Text()
			if i == 0 {
				singleName = refName
			} else if refName != singleName {
				singleFast = false
				byName = map[string][]*ast.Node{singleName: append([]*ast.Node(nil), nodes[:i]...)}
				byName[refName] = append(byName[refName], ref)
				for _, rest := range nodes[i+1:] {
					if ast.IsIdentifier(rest) {
						restName := rest.Text()
						byName[restName] = append(byName[restName], rest)
					}
				}
				break
			}
		}
		if !singleFast && len(byName) == 0 {
			continue
		}

		indexRoot := func(root *ast.Node) {
			if singleFast {
				key := declRootNameKey{root: root, name: singleName}
				ac.usagesByDeclRootAndName[key] = append(ac.usagesByDeclRootAndName[key], nodes)
				return
			}
			for refName, group := range byName {
				key := declRootNameKey{root: root, name: refName}
				ac.usagesByDeclRootAndName[key] = append(ac.usagesByDeclRootAndName[key], group)
			}
		}

		if len(decls) == 1 {
			if decl := decls[0]; decl != nil {
				indexRoot(ast.GetRootDeclaration(decl))
			}
			continue
		}
		seenRoots := make(map[*ast.Node]struct{}, len(decls))
		for _, decl := range decls {
			if decl == nil {
				continue
			}
			root := ast.GetRootDeclaration(decl)
			if _, dup := seenRoots[root]; dup {
				continue
			}
			seenRoots[root] = struct{}{}
			indexRoot(root)
		}
	}
}

func (ac *analysisContext) usagesForDefinition(definition *ast.Node, name string) []*ast.Node {
	if definition == nil {
		return nil
	}
	if ac.usagesByDeclRootAndName == nil {
		ac.buildUsagesByDeclRootAndName()
	}
	groups := ac.usagesByDeclRootAndName[declRootNameKey{
		root: ast.GetRootDeclaration(definition),
		name: name,
	}]
	switch len(groups) {
	case 0:
		return nil
	case 1:
		return groups[0]
	default:
		total := 0
		for _, group := range groups {
			total += len(group)
		}
		result := make([]*ast.Node, 0, total)
		for _, group := range groups {
			result = append(result, group...)
		}
		return result
	}
}

func (ac *analysisContext) ensureTokens(sourceFile *ast.SourceFile) {
	if ac.tokens != nil {
		return
	}
	ac.tokens = utils.TokensOfNode(sourceFile, sourceFile.AsNode())
}

// coreRemoveSuggestionCandidate is the immutable input needed to construct
// one optional removal suggestion. Pending diagnostics retain this data rather
// than a closure so deferring reports does not add per-diagnostic allocations.
type coreRemoveSuggestionCandidate struct {
	nameNode   *ast.Node
	definition *ast.Node
	symbol     *ast.Symbol
}

type pendingDiagnostic struct {
	node                 *ast.Node
	textRange            core.TextRange
	usesRange            bool
	message              rule.RuleMessage
	coreRemoveSuggestion coreRemoveSuggestionCandidate
}

type diagnosticReporter struct {
	ctx     rule.RuleContext
	pending []pendingDiagnostic
}

func (r *diagnosticReporter) reportNode(node *ast.Node, message rule.RuleMessage) {
	r.pending = append(r.pending, pendingDiagnostic{node: node, message: message})
}

func (r *diagnosticReporter) buildCoreRemoveSuggestions(
	candidate coreRemoveSuggestionCandidate,
	analysis *analysisContext,
) []rule.RuleSuggestion {
	suggestion, ok := getCoreRemoveSuggestion(
		r.ctx,
		candidate.nameNode,
		candidate.definition,
		candidate.symbol,
		analysis,
	)
	if !ok {
		return nil
	}
	return []rule.RuleSuggestion{suggestion}
}

func (r *diagnosticReporter) reportNodeWithDeferredCoreRemoveSuggestion(
	node *ast.Node,
	message rule.RuleMessage,
	candidate coreRemoveSuggestionCandidate,
) {
	r.pending = append(r.pending, pendingDiagnostic{
		node:                 node,
		message:              message,
		coreRemoveSuggestion: candidate,
	})
}

func (r *diagnosticReporter) reportRange(textRange core.TextRange, message rule.RuleMessage) {
	r.pending = append(r.pending, pendingDiagnostic{
		textRange: textRange,
		usesRange: true,
		message:   message,
	})
}

func (r *diagnosticReporter) reportRangeWithDeferredCoreRemoveSuggestion(
	textRange core.TextRange,
	message rule.RuleMessage,
	candidate coreRemoveSuggestionCandidate,
) {
	r.pending = append(r.pending, pendingDiagnostic{
		textRange:            textRange,
		usesRange:            true,
		message:              message,
		coreRemoveSuggestion: candidate,
	})
}

func (r *diagnosticReporter) flush(analysis *analysisContext) {
	sort.SliceStable(r.pending, func(i, j int) bool {
		return r.position(r.pending[i]) < r.position(r.pending[j])
	})
	for index := range r.pending {
		diagnostic := &r.pending[index]
		if diagnostic.usesRange {
			if diagnostic.coreRemoveSuggestion.nameNode != nil {
				candidate := diagnostic.coreRemoveSuggestion
				r.ctx.ReportRangeWithDeferredSuggestions(diagnostic.textRange, diagnostic.message, func() []rule.RuleSuggestion {
					return r.buildCoreRemoveSuggestions(candidate, analysis)
				})
			} else {
				r.ctx.ReportRange(diagnostic.textRange, diagnostic.message)
			}
		} else if diagnostic.coreRemoveSuggestion.nameNode != nil {
			candidate := diagnostic.coreRemoveSuggestion
			r.ctx.ReportNodeWithDeferredSuggestions(diagnostic.node, diagnostic.message, func() []rule.RuleSuggestion {
				return r.buildCoreRemoveSuggestions(candidate, analysis)
			})
		} else {
			r.ctx.ReportNode(diagnostic.node, diagnostic.message)
		}
	}
	r.pending = nil
}

func (r *diagnosticReporter) position(diagnostic pendingDiagnostic) int {
	if diagnostic.usesRange {
		return diagnostic.textRange.Pos()
	}
	return utils.TrimNodeTextRange(r.ctx.SourceFile, diagnostic.node).Pos()
}

// eslintCoreDefinitionNameRange reproduces the range carried by a definition
// identifier from @typescript-eslint/parser. For a non-rest parameter or a
// simple variable declaration, that range includes its optional/type suffix;
// binding-pattern names and rest parameters keep the bare identifier range.
func eslintCoreDefinitionNameRange(sourceFile *ast.SourceFile, nameNode *ast.Node, definition *ast.Node) (core.TextRange, bool) {
	if nameNode == nil {
		return core.TextRange{}, false
	}
	nameRange := utils.TrimNodeTextRange(sourceFile, nameNode)
	if definition == nil || definition.Name() != nameNode ||
		(!ast.IsIdentifier(nameNode) && nameNode.Kind != ast.KindThisKeyword) {
		return nameRange, false
	}

	end := nameRange.End()
	switch definition.Kind {
	case ast.KindParameter:
		parameter := definition.AsParameterDeclaration()
		if parameter == nil || parameter.DotDotDotToken != nil {
			return nameRange, false
		}
		if parameter.Type != nil {
			end = parameter.Type.End()
		} else if parameter.QuestionToken != nil {
			end = parameter.QuestionToken.End()
		}
	case ast.KindVariableDeclaration:
		declaration := definition.AsVariableDeclaration()
		if declaration == nil {
			return nameRange, false
		}
		if declaration.Type != nil {
			end = declaration.Type.End()
		} else if declaration.ExclamationToken != nil {
			end = declaration.ExclamationToken.End()
		}
	default:
		return nameRange, false
	}

	if end <= nameRange.End() {
		return nameRange, false
	}
	return core.NewTextRange(nameRange.Pos(), end), true
}

func reportVariableDiagnostic(
	ctx rule.RuleContext,
	reporter *diagnosticReporter,
	nameNode *ast.Node,
	reportNode *ast.Node,
	definition *ast.Node,
	message rule.RuleMessage,
	suggestionCandidate *coreRemoveSuggestionCandidate,
) {
	if reportNode == nameNode {
		if textRange, extended := eslintCoreDefinitionNameRange(ctx.SourceFile, nameNode, definition); extended {
			if suggestionCandidate != nil {
				reporter.reportRangeWithDeferredCoreRemoveSuggestion(textRange, message, *suggestionCandidate)
			} else {
				reporter.reportRange(textRange, message)
			}
			return
		}
	}
	if suggestionCandidate != nil {
		reporter.reportNodeWithDeferredCoreRemoveSuggestion(reportNode, message, *suggestionCandidate)
	} else {
		reporter.reportNode(reportNode, message)
	}
}

type VariableInfo struct {
	Variable       *ast.Node
	Used           bool
	OnlyUsedAsType bool
	References     []*ast.Node
	Definition     *ast.Node
}

var defaultConfig = parseOptions(nil)

func parseOptionsForContext(ctx rule.RuleContext, options []any) *Config {
	if len(options) == 0 {
		return &defaultConfig
	}
	return rule.CachedByOptions(ctx, options, func() *Config {
		parsed := parseOptions(options)
		return &parsed
	})
}

func parseOptions(options []any) Config {
	config := Config{
		Vars:         "all",
		Args:         "after-used",
		CaughtErrors: "all",
	}

	if len(options) == 0 {
		return compilePatterns(config)
	}

	// The first option is either the shorthand string form ("all" / "local",
	// which only sets `vars`) or the full option object.
	if vars, ok := options[0].(string); ok {
		config.Vars = vars
		return compilePatterns(config)
	}

	if optsMap, ok := options[0].(map[string]any); ok {
		parseOptionsFromMap(optsMap, &config)
	}

	return compilePatterns(config)
}

func parseOptionsFromMap(optsMap map[string]any, config *Config) {
	if val, ok := optsMap["vars"].(string); ok {
		config.Vars = val
	}
	if val, ok := optsMap["varsIgnorePattern"].(string); ok {
		config.VarsIgnorePattern = val
	}
	if val, ok := optsMap["args"].(string); ok {
		config.Args = val
	}
	if val, ok := optsMap["argsIgnorePattern"].(string); ok {
		config.ArgsIgnorePattern = val
	}
	if val, ok := optsMap["caughtErrors"].(string); ok {
		config.CaughtErrors = val
	}
	if val, ok := optsMap["caughtErrorsIgnorePattern"].(string); ok {
		config.CaughtErrorsIgnorePattern = val
	}
	if val, ok := optsMap["destructuredArrayIgnorePattern"].(string); ok {
		config.DestructuredArrayIgnorePattern = val
	}
	if val, ok := optsMap["ignoreRestSiblings"].(bool); ok {
		config.IgnoreRestSiblings = val
	}
	if val, ok := optsMap["ignoreClassWithStaticInitBlock"].(bool); ok {
		config.IgnoreClassWithStaticInitBlock = val
	}
	if val, ok := optsMap["ignoreUsingDeclarations"].(bool); ok {
		config.IgnoreUsingDeclarations = val
	}
	if val, ok := optsMap["reportUsedIgnorePattern"].(bool); ok {
		config.ReportUsedIgnorePattern = val
	}
}

func compilePatterns(config Config) Config {
	// Cross-configuration retention and size bounds (4 KiB source / 64 KiB
	// rewritten) are owned by internal/utils/ecmascript/regexp.
	if config.VarsIgnorePattern != "" {
		config.varsIgnoreRe, _ = esregexp.Compile(config.VarsIgnorePattern, "u")
	}
	if config.ArgsIgnorePattern != "" {
		config.argsIgnoreRe, _ = esregexp.Compile(config.ArgsIgnorePattern, "u")
	}
	if config.CaughtErrorsIgnorePattern != "" {
		config.caughtErrorsIgnoreRe, _ = esregexp.Compile(config.CaughtErrorsIgnorePattern, "u")
	}
	if config.DestructuredArrayIgnorePattern != "" {
		config.destructuredArrayIgnoreRe, _ = esregexp.Compile(config.DestructuredArrayIgnorePattern, "u")
	}
	return config
}

// isPartOfAssignment checks if an identifier is a write-only target in an
// assignment (simple =) or for-in/for-of initializer. Uses the TypeScript-go
// public API GetAssignmentTarget which handles all destructuring patterns,
// parenthesized expressions, and for-in/for-of loops.
func isPartOfAssignment(node *ast.Node) bool {
	target := ast.GetAssignmentTarget(node)
	if target == nil {
		return false
	}
	// For simple assignment (=), the target is the LHS identifier → write-only.
	// Compound assignments (+=, etc.) also read, so they are NOT write-only.
	if target.Kind == ast.KindBinaryExpression {
		bin := target.AsBinaryExpression()
		return bin != nil && bin.OperatorToken.Kind == ast.KindEqualsToken
	}
	// For-in/for-of initializers are write targets, UNLESS the first statement
	// in the loop body is a ReturnStatement (pattern for checking property existence).
	// This matches ESLint's isForInOfRef() logic (see #2342).
	if target.Kind == ast.KindForInStatement || target.Kind == ast.KindForOfStatement {
		forStmt := target.AsForInOrOfStatement()
		if forStmt != nil && forStmt.Statement != nil &&
			forInBodyStartsWithReturn(forStmt.Statement) && isDirectForInOfTarget(node, target) {
			return false // Not write-only — the variable is meaningfully used
		}
		return true
	}
	return false
}

// isDirectForInOfTarget mirrors the narrow shape recognized by ESLint's
// isForInOfRef: only `for (x in/of value)` and `for (let x in/of value)` get
// the return-first-body exception. A binding nested in `[x]` or `{x}` remains
// a write-only loop target even when the body starts with return.
func isDirectForInOfTarget(node *ast.Node, loop *ast.Node) bool {
	if node == nil || !ast.IsForInOrOfStatement(loop) {
		return false
	}
	statement := loop.AsForInOrOfStatement()
	if statement == nil || statement.Initializer == nil {
		return false
	}
	initializer := ast.SkipParentheses(statement.Initializer)
	if initializer == node {
		return true
	}
	if initializer == nil || initializer.Kind != ast.KindVariableDeclarationList {
		return false
	}
	declarations := initializer.AsVariableDeclarationList().Declarations
	if declarations == nil || len(declarations.Nodes) != 1 {
		return false
	}
	declaration := declarations.Nodes[0].AsVariableDeclaration()
	if declaration == nil {
		return false
	}
	name := declaration.Name()
	return name != nil && ast.SkipParentheses(name) == node
}

func updateExpressionForTarget(node *ast.Node) *ast.Node {
	target := ast.GetAssignmentTarget(node)
	if target == nil {
		return nil
	}
	if target.Kind == ast.KindPrefixUnaryExpression || target.Kind == ast.KindPostfixUnaryExpression {
		return target
	}
	return nil
}

func compoundAssignmentForTarget(node *ast.Node) *ast.Node {
	target := ast.GetAssignmentTarget(node)
	if target == nil || target.Kind != ast.KindBinaryExpression {
		return nil
	}
	bin := target.AsBinaryExpression()
	op := bin.OperatorToken.Kind
	if !ast.IsCompoundAssignment(op) || op == ast.KindEqualsToken {
		return nil
	}
	return target
}

// hasAssignment checks if a variable declaration has an initializer or any
// write references. Used to distinguish "assigned a value but never used"
// from "defined but never used" in error messages.
func hasAssignment(definition *ast.Node, sym *ast.Symbol, writeRefs map[*ast.Symbol][]*ast.Node) bool {
	if definition != nil {
		switch definition.Kind {
		case ast.KindVariableDeclaration:
			// Variable with initializer: `const x = 1`, `let x = 1`
			varDecl := definition.AsVariableDeclaration()
			if varDecl != nil && (varDecl.Initializer != nil || isForInOfDeclaration(definition) != nil) {
				return true
			}
		case ast.KindBindingElement:
			// ESLint core classifies variable-pattern bindings as assigned, but
			// parameter and catch-clause patterns as defined.
			if bindingElement := definition.AsBindingElement(); bindingElement != nil && bindingElement.Initializer != nil {
				return true
			}
		bindingAncestors:
			for current := definition.Parent; current != nil; current = current.Parent {
				switch current.Kind {
				case ast.KindBindingElement:
					if elem := current.AsBindingElement(); elem != nil && elem.Initializer != nil {
						return true
					}
				case ast.KindParameter:
					if param := current.AsParameterDeclaration(); param != nil && param.Initializer != nil {
						return true
					}
					break bindingAncestors
				case ast.KindCatchClause:
					break bindingAncestors
				case ast.KindVariableDeclaration:
					variable := current.AsVariableDeclaration()
					if variable != nil && (variable.Initializer != nil || isForInOfDeclaration(current) != nil) {
						return true
					}
					break bindingAncestors
				}
			}
		case ast.KindParameter:
			// Parameters with default values: `function f(x = 1)`
			paramDecl := definition.AsParameterDeclaration()
			if paramDecl != nil && paramDecl.Initializer != nil {
				return true
			}
		}
	}
	if sym != nil {
		if refs, exists := writeRefs[sym]; exists && len(refs) > 0 {
			return true
		}
	}
	return false
}

// isInsideLoop checks whether node is lexically inside a loop construct (for,
// for-in, for-of, while, do-while) without crossing a function boundary first.
// Mirrors ESLint's astUtils.isInLoop, used to decide whether a self-referencing
// accumulator assignment (`x = f(x)` inside a loop) can still be observed on a
// later iteration — and so counts as a real use rather than self-modification.
func isInsideLoop(node *ast.Node) bool {
	for current := node; current != nil && !ast.IsFunctionLike(current); current = current.Parent {
		if ast.IsIterationStatement(current, false) {
			return true
		}
	}
	return false
}

func lastWriteInDeclarationScope(definition *ast.Node, refs []*ast.Node) *ast.Node {
	declarationScope := utils.FindEnclosingScope(definition)
	for index := len(refs) - 1; index >= 0; index-- {
		if utils.FindEnclosingScope(refs[index]) == declarationScope {
			return refs[index]
		}
	}
	return nil
}

// isSelfModifyingReference checks if a read reference to a variable is ONLY
// used to modify the same variable, with the result not used elsewhere.
// Examples: `a = a + 1;`, `a++;`, `a += 1;` (as statements, not sub-expressions).
//
// declarationScope is the variable scope that owns the binding. A
// self-referencing assignment (`x = f(x)`) does NOT count as self-modification
// — i.e. it IS a real use — when the assignment happens in a different
// function scope than the declaration, or inside a loop: the written value can
// be observed later (a closure capturing it, or the next loop iteration), so
// it's a genuine read-modify-write accumulator rather than a discarded
// self-reference.
func isSelfModifyingReference(
	node *ast.Node,
	sym *ast.Symbol,
	name string,
	declarationScope *ast.Node,
	sourceFile *ast.SourceFile,
) bool {
	if node == nil || node.Parent == nil {
		return false
	}
	// Case 1: a++ or a-- (update expression as a statement)
	if update := updateExpressionForTarget(node); update != nil {
		return isUnusedExpression(update)
	}

	// Case 2: a += expr (compound assignment — the LHS identifier is both read and written).
	// Logical assignments (??=, &&=, ||=) are NOT self-modifying because they conditionally
	// assign and ESLint considers them as meaningful usage.
	if assignment := compoundAssignmentForTarget(node); assignment != nil {
		op := assignment.AsBinaryExpression().OperatorToken.Kind
		if op == ast.KindBarBarEqualsToken || op == ast.KindAmpersandAmpersandEqualsToken || op == ast.KindQuestionQuestionEqualsToken {
			return false // Logical assignment — not self-modifying
		}
		return isUnusedExpression(assignment)
	}

	// Case 3: a = <any expression tree containing a>. Walking assignment
	// ancestors instead of enumerating expression kinds covers element access,
	// calls/new, templates, conditionals, containers, and TypeScript wrappers.
	// The assignment must discard its result and execute in the declaration's
	// variable scope; loop-carried and cross-scope updates can be observed later.
	if declarationScope == nil {
		return false
	}
	for current := node.Parent; current != nil; current = current.Parent {
		if current.Kind != ast.KindBinaryExpression {
			continue
		}
		binary := current.AsBinaryExpression()
		if binary == nil || binary.OperatorToken == nil || !ast.IsAssignmentOperator(binary.OperatorToken.Kind) {
			continue
		}
		if !ast.IsNodeDescendantOf(node, binary.Right) ||
			!referenceMatchesVariable(binary.Left, sym, name, sourceFile) ||
			!isUnusedExpression(current) ||
			utils.FindEnclosingScope(current) != declarationScope ||
			isInsideLoop(current) {
			continue
		}
		return !isInsideOfStorableFunction(node, binary.Right)
	}

	return false
}

// referenceMatchesVariable compares a direct assignment target with either a
// binder symbol or an inline-global name. Inline globals intentionally reject
// symbols declared in this source file so shadowing never counts as global use.
func referenceMatchesVariable(node *ast.Node, sym *ast.Symbol, name string, sourceFile *ast.SourceFile) bool {
	// ESTree erases parentheses around an assignment target but retains
	// TypeScript assertion nodes. Unwrap only parentheses to keep that shape.
	node = ast.SkipParentheses(node)
	if node == nil || !ast.IsIdentifier(node) || node.Text() != name {
		return false
	}
	referenceSymbol := binderReferenceSymbol(node)
	if sym != nil {
		return referenceSymbol == sym
	}
	return referenceSymbol == nil || !utils.IsSymbolDeclaredInFile(referenceSymbol, sourceFile)
}

// isUnusedExpression checks if an expression's result is not consumed.
// Walks up through parentheses and comma expressions to find the ultimate
// consumer. Returns true if the expression ends up in an ExpressionStatement
// (result discarded) or as the left operand of a comma (result discarded).
func isUnusedExpression(node *ast.Node) bool {
	current := node
	for current != nil && current.Parent != nil {
		parent := current.Parent
		// Direct statement: result is discarded
		if ast.IsExpressionStatement(parent) {
			return true
		}
		// Parenthesized expression: keep walking up
		if parent.Kind == ast.KindParenthesizedExpression {
			current = parent
			continue
		}
		// Comma expression
		if parent.Kind == ast.KindBinaryExpression {
			bin := parent.AsBinaryExpression()
			if bin != nil && bin.OperatorToken.Kind == ast.KindCommaToken {
				if bin.Left == current {
					// Left operand of comma: result is discarded
					return true
				}
				// Right operand of comma: the comma's value IS this operand,
				// but check if the comma itself is unused
				current = parent
				continue
			}
		}
		return false
	}
	return false
}

// isInsideOwnDeclaration checks if a usage reference is inside the body of its
// own declaration. This covers:
//   - namespace self-reference: `namespace Foo { Foo.Bar }` — Foo used only inside itself
//   - recursive function: `function foo() { return foo(); }` — foo calls only itself
func isInsideOwnDeclaration(usage *ast.Node, definition *ast.Node) bool {
	return isInsideAnyOwnDeclaration(usage, []*ast.Node{definition})
}

// isInsideAnyOwnDeclaration checks if a usage reference is inside the body of
// any of the given declarations. Used for declaration merging (e.g., multiple
// interface declarations for the same symbol).
func isInsideAnyOwnDeclaration(usage *ast.Node, definitions []*ast.Node) bool {
	for _, definition := range definitions {
		if definition == nil {
			continue
		}
		var body *ast.Node
		switch definition.Kind {
		case ast.KindModuleDeclaration:
			body = definition.Body()
		case ast.KindFunctionDeclaration:
			// The function scope includes parameter initializers as well as the
			// body, so recursive defaults such as `function f(x = f) {}` are self-use.
			body = definition
		case ast.KindClassDeclaration,
			ast.KindInterfaceDeclaration,
			ast.KindTypeAliasDeclaration,
			ast.KindEnumDeclaration:
			// Class declarations have a class-local name binding, just like
			// ESLint's class scope. A reference from extends, a computed key,
			// a field, method, or static block therefore does not consume the
			// declaration in the enclosing scope.
			// Self-referencing types/enums: `interface Foo { baz: Foo['bar'] }`,
			// `type Foo = { bar: Foo }`, `enum Foo { B = Foo.A }`.
			body = definition
		case ast.KindVariableDeclaration:
			// For `var a = function() { a() }` or `const a = () => { a() }`,
			// the definition is the VariableDeclaration. The initializer is the
			// function expression whose body contains the self-reference.
			varDecl := definition.AsVariableDeclaration()
			if varDecl != nil && varDecl.Initializer != nil {
				// ESTree erases parentheses around an initializer; mirror that
				// behavior without erasing TS assertion wrappers, which are semantic
				// nodes in @typescript-eslint's AST.
				initializer := ast.SkipParentheses(varDecl.Initializer)
				if initializer != nil && ast.IsFunctionLike(initializer) {
					body = initializer
				}
			}
		default:
			continue
		}
		if body == nil {
			continue
		}
		if ast.IsNodeDescendantOf(usage, body) {
			return true
		}
	}
	return false
}

// isInsideOfStorableFunction reports whether the nearest function containing
// a RHS reference can escape through another value path. A function invoked as
// the RHS callee is not storable; one passed as an argument or assigned/yielded
// within the RHS can execute later and therefore makes the reference a real use.
func isInsideOfStorableFunction(node *ast.Node, rhs *ast.Node) bool {
	function := ast.FindAncestor(node.Parent, func(current *ast.Node) bool {
		return ast.IsFunctionLike(current)
	})
	return function != nil && ast.IsNodeDescendantOf(function, rhs) && isStorableFunction(function, rhs)
}

func isStorableFunction(function *ast.Node, rhs *ast.Node) bool {
	node := function
	for parent := function.Parent; parent != nil && ast.IsNodeDescendantOf(parent, rhs); parent = parent.Parent {
		switch parent.Kind {
		case ast.KindBinaryExpression:
			binary := parent.AsBinaryExpression()
			if binary != nil && binary.OperatorToken != nil {
				operator := binary.OperatorToken.Kind
				if operator == ast.KindCommaToken {
					if binary.Right != node {
						return false
					}
				} else if ast.IsAssignmentOperator(operator) {
					return true
				}
			}
		case ast.KindCallExpression:
			return parent.AsCallExpression().Expression != node
		case ast.KindNewExpression:
			return parent.AsNewExpression().Expression != node
		case ast.KindTaggedTemplateExpression, ast.KindYieldExpression:
			return true
		default:
			// IsStatement includes declaration statements. Include every Block
			// as ESTree's BlockStatement too; tsgo intentionally excludes function,
			// try, and catch bodies from IsStatement. Do not use ast.IsDeclaration,
			// which would also classify property assignments as declarations.
			if parent.Kind == ast.KindBlock || ast.IsStatement(parent) {
				return true
			}
		}
		node = parent
	}
	return false
}

// hasParamReference checks if a parameter name (Identifier or binding pattern)
// has any reference (read, write-only, or default initializer) in the function.
// Mirrors ESLint's `v.references.length > 0` check for `args: "after-used"`.
func hasParamReference(
	nameNode *ast.Node,
	hasEnclosingDefault bool,
	allUsages map[*ast.Symbol][]*ast.Node,
	writeRefs map[*ast.Symbol][]*ast.Node,
) bool {
	if nameNode == nil {
		return false
	}
	if ast.IsIdentifier(nameNode) {
		if hasEnclosingDefault {
			return true
		}
		sym := binderDeclarationSymbol(nameNode, nameNode.Parent)
		if sym == nil {
			return false
		}
		if len(writeRefs[sym]) > 0 {
			return true
		}
		if usageNodes, exists := allUsages[sym]; exists {
			for _, usage := range usageNodes {
				if usage.Pos() != nameNode.Pos() {
					return true
				}
			}
		}
		return false
	}
	// Binding pattern: recursively check each element, propagating default
	// initializers because eslint-scope records an init write reference for
	// every binding inside a default pattern (e.g. `{ b = 1 }`).
	if nameNode.Kind == ast.KindObjectBindingPattern || nameNode.Kind == ast.KindArrayBindingPattern {
		found := false
		nameNode.ForEachChild(func(child *ast.Node) bool {
			if child.Kind == ast.KindBindingElement {
				elem := child.AsBindingElement()
				if elem != nil && hasParamReference(elem.Name(), hasEnclosingDefault || elem.Initializer != nil, allUsages, writeRefs) {
					found = true
					return true
				}
			}
			return false
		})
		return found
	}
	return false
}

// forInBodyStartsWithReturn checks if the body of a for-in/for-of loop
// starts with a ReturnStatement. This matches ESLint's isForInOfRef() logic:
// a for-in/for-of variable is considered "used" only when the FIRST statement
// in the loop body is a return statement (pattern for checking property existence).
func forInBodyStartsWithReturn(body *ast.Node) bool {
	if body == nil {
		return false
	}
	// for (x in obj) return; — body IS the return statement
	if body.Kind == ast.KindReturnStatement {
		return true
	}
	// for (x in obj) { return; } — body is a Block, check first statement
	if body.Kind == ast.KindBlock {
		block := body.AsBlock()
		if block != nil && block.Statements != nil && len(block.Statements.Nodes) > 0 {
			return block.Statements.Nodes[0].Kind == ast.KindReturnStatement
		}
	}
	return false
}

// isForInOfDeclaration checks if a VariableDeclaration is the initializer of a
// for-in/for-of loop (e.g., `for (var name in obj)`).
func isForInOfDeclaration(node *ast.Node) *ast.Node {
	if node == nil || node.Parent == nil {
		return nil
	}
	// VariableDeclaration → VariableDeclarationList → ForInStatement/ForOfStatement
	declList := node.Parent
	if declList == nil || declList.Kind != ast.KindVariableDeclarationList {
		return nil
	}
	forStmt := declList.Parent
	if forStmt == nil {
		return nil
	}
	if forStmt.Kind == ast.KindForInStatement || forStmt.Kind == ast.KindForOfStatement {
		return forStmt
	}
	return nil
}

// hasDirectArrayDestructuringWrite checks if the variable has any direct write
// reference via array destructuring assignment (e.g., `[_x] = arr`).
func hasDirectArrayDestructuringWrite(writeRefs map[*ast.Symbol][]*ast.Node, sym *ast.Symbol) bool {
	refs, exists := writeRefs[sym]
	if !exists {
		return false
	}
	for _, ref := range refs {
		// ESTree checks `ref.identifier.parent.type === "ArrayPattern"`.
		// A rest element or default assignment adds an intermediate parent,
		// so those forms intentionally do not qualify.
		if ref.Parent != nil && ref.Parent.Kind == ast.KindArrayLiteralExpression &&
			utils.IsInDestructuringAssignment(ref.Parent) {
			return true
		}
	}
	return false
}

// isDirectArrayDestructuredIdentifier recreates ESTree's direct-parent test
// for a declaration binding. tsgo stores defaults and rest markers on the
// BindingElement itself, while ESTree wraps their identifiers in
// AssignmentPattern/RestElement nodes; exclude those wrappers explicitly.
func isDirectArrayDestructuredIdentifier(node *ast.Node) bool {
	if node == nil || node.Kind != ast.KindBindingElement || node.Parent == nil ||
		node.Parent.Kind != ast.KindArrayBindingPattern {
		return false
	}
	element := node.AsBindingElement()
	return element != nil && element.DotDotDotToken == nil && element.Initializer == nil &&
		element.Name() != nil && ast.IsIdentifier(element.Name())
}

// hasObjectRestSiblingDefinition matches ESLint's direct Property sibling
// shape. Nested bindings, defaults, and the rest binding itself do not qualify.
func hasObjectRestSiblingDefinition(definition *ast.Node) bool {
	if definition == nil || definition.Kind != ast.KindBindingElement || definition.Parent == nil ||
		definition.Parent.Kind != ast.KindObjectBindingPattern {
		return false
	}
	element := definition.AsBindingElement()
	if element == nil || element.DotDotDotToken != nil || element.Initializer != nil ||
		element.Name() == nil || !ast.IsIdentifier(element.Name()) {
		return false
	}
	pattern := definition.Parent.AsBindingPattern()
	if pattern == nil || pattern.Elements == nil || len(pattern.Elements.Nodes) == 0 {
		return false
	}
	last := pattern.Elements.Nodes[len(pattern.Elements.Nodes)-1]
	if last.Kind != ast.KindBindingElement {
		return false
	}
	lastElement := last.AsBindingElement()
	return lastElement != nil && lastElement.DotDotDotToken != nil
}

func hasObjectRestSiblingWrite(writeRefs map[*ast.Symbol][]*ast.Node, sym *ast.Symbol) bool {
	if sym == nil {
		return false
	}
	for _, ref := range writeRefs[sym] {
		property := ref.Parent
		for property != nil && property.Kind == ast.KindParenthesizedExpression {
			property = property.Parent
		}
		if property == nil ||
			(property.Kind != ast.KindPropertyAssignment && property.Kind != ast.KindShorthandPropertyAssignment) {
			continue
		}
		if property.Kind == ast.KindShorthandPropertyAssignment &&
			property.AsShorthandPropertyAssignment().ObjectAssignmentInitializer != nil {
			// In ESTree the identifier is wrapped by an AssignmentPattern,
			// so it is not the direct Property child checked by hasRestSibling.
			continue
		}
		objectNode := property.Parent
		if objectNode == nil || objectNode.Kind != ast.KindObjectLiteralExpression ||
			!utils.IsInDestructuringAssignment(objectNode) {
			continue
		}
		object := objectNode.AsObjectLiteralExpression()
		if object != nil && object.Properties != nil && len(object.Properties.Nodes) > 0 &&
			object.Properties.Nodes[len(object.Properties.Nodes)-1].Kind == ast.KindSpreadAssignment {
			return true
		}
	}
	return false
}

// isParameterInWithoutBodyDeclaration checks if a parameter is in a function-like
// declaration that has no body (overload signatures, abstract methods, and
// type-level constructs). ESLint core checks the parser-created variables in
// their signature scope.
func isParameterInWithoutBodyDeclaration(node *ast.Node) bool {
	if node == nil || node.Parent == nil {
		return false
	}
	parent := node.Parent
	switch parent.Kind {
	case ast.KindFunctionDeclaration,
		ast.KindMethodDeclaration,
		ast.KindMethodSignature,
		ast.KindConstructor:
		return parent.Body() == nil
	// Setter parameters are required by syntax and should never be reported.
	case ast.KindSetAccessor:
		return true
	// Type-level function-like constructs never have a body.
	// Parameters in these are part of type signatures.
	case ast.KindFunctionType,
		ast.KindConstructorType,
		ast.KindCallSignature,
		ast.KindConstructSignature,
		ast.KindIndexSignature:
		return true
	}
	return false
}

func isParameterNode(node *ast.Node) bool {
	return node != nil && ast.IsPartOfParameterDeclaration(node)
}

func isCaughtErrorNode(node *ast.Node) bool {
	return node != nil && ast.IsCatchClauseVariableDeclarationOrBindingElement(node)
}

func isUsingDeclaration(definition *ast.Node) bool {
	if definition != nil && definition.Kind == ast.KindBindingElement {
		definition = utils.EnclosingVariableDeclarationOfBindingElement(definition)
	}
	if definition == nil || definition.Kind != ast.KindVariableDeclaration {
		return false
	}
	return ast.IsVarUsing(definition) || ast.IsVarAwaitUsing(definition)
}

func hasStaticInitBlock(classNode *ast.Node) bool {
	found := false
	classNode.ForEachChild(func(child *ast.Node) bool {
		if child.Kind == ast.KindClassStaticBlockDeclaration {
			found = true
			return true
		}
		return false
	})
	return found
}

// matchesIgnorePattern checks if a variable name matches its category's
// ignore pattern, and whether the match should result in ignoring or
// reporting (when reportUsedIgnorePattern is true and the variable is used).
// Returns: (shouldIgnore bool, matchesPattern bool, matched variable type)
func matchesIgnorePattern(varName string, varInfo *VariableInfo, opts *Config, writeRefs map[*ast.Symbol][]*ast.Node, sym *ast.Symbol) (bool, bool, variableType) {
	var re *esregexp.RegExp
	kind := variableTypeVariable
	matched := false

	// ESLint evaluates destructuredArrayIgnorePattern before the variable's
	// ordinary category. This matters when both patterns match, and when
	// args/caughtErrors is "none" together with reportUsedIgnorePattern.
	if opts.destructuredArrayIgnoreRe != nil &&
		(isDirectArrayDestructuredIdentifier(varInfo.Definition) || hasDirectArrayDestructuringWrite(writeRefs, sym)) &&
		opts.destructuredArrayIgnoreRe.TestOrTimeout(varName) {
		kind = variableTypeArrayDestructure
		matched = true
	} else if isParameterNode(varInfo.Definition) {
		kind = variableTypeParameter
		if opts.Args == "none" {
			return true, false, kind
		}
		re = opts.argsIgnoreRe
	} else if isCaughtErrorNode(varInfo.Definition) {
		kind = variableTypeCatchClause
		if opts.CaughtErrors == "none" {
			return true, false, kind
		}
		re = opts.caughtErrorsIgnoreRe
	} else {
		re = opts.varsIgnoreRe
	}

	if !matched {
		matched = re != nil && re.TestOrTimeout(varName)
	}

	if !matched {
		return false, false, kind
	}

	// Pattern matches. If used + reportUsedIgnorePattern, don't ignore — report instead.
	if varInfo.Used && opts.ReportUsedIgnorePattern {
		return false, true, kind
	}

	return true, true, kind
}

func ignorePatternAdditional(kind variableType, opts *Config, used bool) string {
	var description, pattern string
	switch kind {
	case variableTypeArrayDestructure:
		description = "elements of array destructuring"
		pattern = opts.DestructuredArrayIgnorePattern
	case variableTypeCatchClause:
		description = "caught errors"
		pattern = opts.CaughtErrorsIgnorePattern
	case variableTypeParameter:
		description = "args"
		pattern = opts.ArgsIgnorePattern
	default:
		description = "vars"
		pattern = opts.VarsIgnorePattern
	}
	if pattern == "" {
		return ""
	}
	if used {
		return fmt.Sprintf(". Used %s must not match /%s/u", description, pattern)
	}
	return fmt.Sprintf(". Allowed unused %s must match /%s/u", description, pattern)
}

func definitionVariableType(definition *ast.Node, opts *Config) variableType {
	if opts.DestructuredArrayIgnorePattern != "" && isDirectArrayDestructuredIdentifier(definition) {
		return variableTypeArrayDestructure
	}
	if isCaughtErrorNode(definition) {
		return variableTypeCatchClause
	}
	if isParameterNode(definition) {
		return variableTypeParameter
	}
	return variableTypeVariable
}

// isBeforeLastUsedParam checks if an unused parameter appears before a later
// parameter that has any reference (read, write-only, or default initializer).
// Used for the "after-used" args option: unused parameters before the last
// referenced parameter are allowed because they serve as positional placeholders.
func isBeforeLastUsedParam(
	paramNode *ast.Node,
	allUsages map[*ast.Symbol][]*ast.Node,
	writeRefs map[*ast.Symbol][]*ast.Node,
) bool {
	if paramNode == nil || paramNode.Parent == nil {
		return false
	}

	funcLike := paramNode.Parent
	params := funcLike.Parameters()
	if len(params) == 0 {
		return false
	}

	paramIndex := -1
	for i, p := range params {
		if p.AsNode() == paramNode {
			paramIndex = i
			break
		}
	}
	if paramIndex < 0 {
		return false
	}

	for i := paramIndex + 1; i < len(params); i++ {
		sibling := params[i]
		if hasParamReference(sibling.Name(), sibling.AsNode().Initializer() != nil, allUsages, writeRefs) {
			return true
		}
	}

	return false
}

// hasExplicitExportModifier checks only source-written export modifiers. tsgo's
// combined flags also mark ambient namespace members and enum members as
// implicitly exported, but ESLint core does not treat those flags as uses.
func hasExplicitExportModifier(node *ast.Node) bool {
	if node == nil {
		return false
	}
	root := ast.GetRootDeclaration(node)
	if root != nil {
		node = root
	}
	if ast.HasSyntacticModifier(node, ast.ModifierFlagsExport) {
		return true
	}
	if node.Kind != ast.KindVariableDeclaration || node.Parent == nil ||
		node.Parent.Kind != ast.KindVariableDeclarationList || node.Parent.Parent == nil {
		return false
	}
	return node.Parent.Parent.Kind == ast.KindVariableStatement &&
		ast.HasSyntacticModifier(node.Parent.Parent, ast.ModifierFlagsExport)
}

// isExported checks if a variable is exported from the module. Exported variables
// are excluded from unused-var reporting. Checks: export modifier on the declaration,
// export modifier on any merged declaration (declaration merging), parent
// VariableStatement export, and re-export via `export { name }`.
func isExported(ctx rule.RuleContext, varInfo *VariableInfo, localExportTargets map[*ast.Symbol]bool) bool {
	if varInfo.Variable == nil {
		return false
	}
	if varInfo.Definition != nil && varInfo.Definition.Kind == ast.KindEnumMember {
		// Exporting the containing enum consumes the enum binding, not each
		// member variable created by @typescript-eslint/scope-manager.
		return false
	}

	if varInfo.Definition != nil {
		if hasExplicitExportModifier(varInfo.Definition) {
			return true
		}

		// Declaration merging: if ANY declaration of the symbol is exported,
		// the variable is considered exported (e.g., `interface Foo {} export const Foo = ...`)
		sym := binderDeclarationSymbol(varInfo.Variable, varInfo.Definition)
		if sym != nil && len(sym.Declarations()) > 1 {
			for _, decl := range sym.Declarations() {
				if ast.GetSourceFileOfNode(decl) != ctx.SourceFile {
					// Keep module augmentation declarations local to this file, as
					// ESLint's scope manager does.
					continue
				}
				if hasExplicitExportModifier(decl) {
					return true
				}
			}
		}
	}

	parent := varInfo.Variable.Parent
	for parent != nil {
		if parent.Kind == ast.KindExportDeclaration {
			return true
		}
		parent = parent.Parent
	}

	for _, ref := range varInfo.References {
		refParent := ref.Parent
		for refParent != nil {
			if refParent.Kind == ast.KindExportDeclaration {
				return true
			}
			refParent = refParent.Parent
		}
	}

	// Local export declarations may live inside nested namespaces. The source
	// walk records their binder-resolved targets once, so this lookup handles
	// arbitrary nesting without scanning the file again for every variable.
	if varInfo.Definition != nil {
		sym := binderDeclarationSymbol(varInfo.Variable, varInfo.Definition)
		if sym != nil && localExportTargets[sym] {
			return true
		}
	}

	return false
}

func buildUnusedVarMessage(varName string, hasAssignment bool, additional string) rule.RuleMessage {
	action := "defined"
	if hasAssignment {
		action = "assigned a value"
	}
	return rule.RuleMessage{
		Id:          "unusedVar",
		Description: fmt.Sprintf("'%s' is %s but never used%s.", varName, action, additional),
		Data: map[string]string{
			"varName":    varName,
			"action":     action,
			"additional": additional,
		},
	}
}

func buildUsedIgnoredVarMessage(varName string, additional string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "usedIgnoredVar",
		Description: fmt.Sprintf("'%s' is marked as ignored but is used%s.", varName, additional),
		Data: map[string]string{
			"varName":    varName,
			"additional": additional,
		},
	}
}

func buildRemoveVarMessage(varName string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "removeVar",
		Description: fmt.Sprintf("Remove unused variable '%s'.", varName),
		Data: map[string]string{
			"varName": varName,
		},
	}
}

func getImportDeclaration(node *ast.Node) *ast.Node {
	current := node
	for current != nil {
		if current.Kind == ast.KindImportDeclaration {
			return current
		}
		current = current.Parent
	}
	return nil
}

func tokenBefore(tokens []utils.SourceToken, pos int, skips int) (utils.SourceToken, bool) {
	index := sort.Search(len(tokens), func(index int) bool {
		return tokens[index].End > pos
	}) - 1 - skips
	if index < 0 {
		return utils.SourceToken{}, false
	}
	return tokens[index], true
}

func tokenAfter(tokens []utils.SourceToken, pos int, skips int) (utils.SourceToken, bool) {
	index := sort.Search(len(tokens), func(index int) bool {
		return tokens[index].Start >= pos
	}) + skips
	if index >= len(tokens) {
		return utils.SourceToken{}, false
	}
	return tokens[index], true
}

func removeNodeRange(sourceFile *ast.SourceFile, node *ast.Node) rule.RuleFix {
	return rule.RuleFixRemoveRange(utils.TrimNodeTextRange(sourceFile, node))
}

// isClosingBraceOfBlock mirrors ESLint's distinction between a closing brace
// that ends a statement-level block (where ASI makes adjacency safe) and one
// that ends an expression (where removing the declaration between it and the
// next token could change the parse).
func isClosingBraceOfBlock(sourceFile *ast.SourceFile, token utils.SourceToken) bool {
	if sourceFile == nil || token.Kind != ast.KindCloseBraceToken {
		return false
	}

	// GetNodeAtPosition normally returns the innermost construct owning the
	// brace. Walk outward defensively, but consider only constructs ending at
	// this exact brace so an enclosing block cannot make an object/function
	// expression brace look safe.
	for node := ast.GetNodeAtPosition(sourceFile, token.Start, false); node != nil; node = node.Parent {
		if node.End() != token.End {
			continue
		}
		switch node.Kind {
		case ast.KindBlock:
			return node.Parent != nil &&
				node.Parent.Kind != ast.KindFunctionExpression && node.Parent.Kind != ast.KindArrowFunction
		case ast.KindClassDeclaration, ast.KindSwitchStatement:
			return true
		case ast.KindClassExpression, ast.KindObjectLiteralExpression:
			return false
		}
	}
	return false
}

func isDeclarationNotSafeToRemove(
	sourceFile *ast.SourceFile,
	next utils.SourceToken,
	previous utils.SourceToken,
	hasPrevious bool,
) bool {
	return next.Kind == ast.KindStringLiteral ||
		(hasPrevious && previous.Kind != ast.KindSemicolonToken && previous.Kind != ast.KindOpenBraceToken &&
			!isClosingBraceOfBlock(sourceFile, previous))
}

func isSingleStatementBody(node *ast.Node) bool {
	if node == nil || node.Parent == nil {
		return false
	}
	switch node.Parent.Kind {
	case ast.KindIfStatement, ast.KindWithStatement:
		return true
	default:
		return ast.IsIterationStatement(node.Parent, false)
	}
}

func bindingElementCount(pattern *ast.Node) int {
	if pattern == nil || (pattern.Kind != ast.KindObjectBindingPattern && pattern.Kind != ast.KindArrayBindingPattern) {
		return 0
	}
	count := 0
	for _, element := range pattern.AsBindingPattern().Elements.Nodes {
		if element.Kind == ast.KindBindingElement {
			count++
		}
	}
	return count
}

func fixVariableDeclaration(ctx rule.RuleContext, declaration *ast.Node, ac *analysisContext) (rule.RuleFix, bool) {
	if declaration == nil || declaration.Kind != ast.KindVariableDeclaration || isCaughtErrorNode(declaration) {
		return rule.RuleFix{}, false
	}
	declarationList := declaration.Parent
	if declarationList == nil || declarationList.Kind != ast.KindVariableDeclarationList {
		return rule.RuleFix{}, false
	}
	list := declarationList.AsVariableDeclarationList()
	if list == nil || list.Declarations == nil {
		return rule.RuleFix{}, false
	}
	declarations := list.Declarations.Nodes
	if len(declarations) == 0 {
		return rule.RuleFix{}, false
	}

	listParent := declarationList.Parent
	inLoopInitializer := listParent != nil && ast.IsIterationStatement(listParent, false)
	name := declaration.AsVariableDeclaration().Name()
	if inLoopInitializer && (len(declarations) == 1 || (name != nil && ast.IsBindingPattern(name))) {
		return rule.RuleFix{}, false
	}

	declarationRange := utils.TrimNodeTextRange(ctx.SourceFile, declaration)
	if len(declarations) > 1 {
		if before, ok := tokenBefore(ac.tokens, declarationRange.Pos(), 0); ok && before.Text == "," {
			if declaration == declarations[len(declarations)-1] {
				after, hasAfter := tokenAfter(ac.tokens, declarationRange.End(), 0)
				if hasAfter && after.Kind != ast.KindSemicolonToken {
					lastRemaining, hasLastRemaining := tokenBefore(ac.tokens, declarationRange.Pos(), 1)
					if isDeclarationNotSafeToRemove(ctx.SourceFile, after, lastRemaining, hasLastRemaining) {
						return rule.RuleFix{}, false
					}
				}
			}
			return rule.RuleFixRemoveRange(core.NewTextRange(before.Start, declarationRange.End())), true
		}
		if after, ok := tokenAfter(ac.tokens, declarationRange.End(), 0); ok && after.Text == "," {
			return rule.RuleFixRemoveRange(core.NewTextRange(declarationRange.Pos(), after.End)), true
		}
		return rule.RuleFix{}, false
	}

	if listParent == nil || listParent.Kind != ast.KindVariableStatement {
		return rule.RuleFix{}, false
	}
	if isSingleStatementBody(listParent) {
		return rule.RuleFixReplaceRange(utils.TrimNodeTextRange(ctx.SourceFile, listParent), ";"), true
	}

	statementRange := utils.TrimNodeTextRange(ctx.SourceFile, listParent)
	next, hasNext := tokenAfter(ac.tokens, statementRange.End(), 0)
	if hasNext {
		previous, hasPrevious := tokenBefore(ac.tokens, statementRange.Pos(), 0)
		if isDeclarationNotSafeToRemove(ctx.SourceFile, next, previous, hasPrevious) {
			return rule.RuleFix{}, false
		}
	}
	return rule.RuleFixRemoveRange(statementRange), true
}

func fixFunctionOrClassDeclaration(ctx rule.RuleContext, declaration *ast.Node, ac *analysisContext) (rule.RuleFix, bool) {
	if declaration == nil {
		return rule.RuleFix{}, false
	}
	ac.ensureTokens(ctx.SourceFile)
	declarationRange := utils.TrimNodeTextRange(ctx.SourceFile, declaration)
	if next, hasNext := tokenAfter(ac.tokens, declarationRange.End(), 0); hasNext {
		previous, hasPrevious := tokenBefore(ac.tokens, declarationRange.Pos(), 0)
		if isDeclarationNotSafeToRemove(ctx.SourceFile, next, previous, hasPrevious) {
			return rule.RuleFix{}, false
		}
	}
	return rule.RuleFixRemoveRange(declarationRange), true
}

func removeParameterAndComma(ctx rule.RuleContext, parameterRange core.TextRange, comma utils.SourceToken) []rule.RuleFix {
	if utils.HasCommentInSpan(ctx.Comments.All(), parameterRange.End(), comma.Start) {
		return []rule.RuleFix{
			rule.RuleFixRemoveRange(parameterRange),
			rule.RuleFixRemoveRange(core.NewTextRange(comma.Start, comma.End)),
		}
	}
	return []rule.RuleFix{rule.RuleFixRemoveRange(core.NewTextRange(parameterRange.Pos(), comma.End))}
}

func fixFunctionParameter(ctx rule.RuleContext, parameter *ast.Node, ac *analysisContext) ([]rule.RuleFix, bool) {
	if parameter == nil || parameter.Kind != ast.KindParameter || parameter.Parent == nil || !ast.IsFunctionLike(parameter.Parent) {
		return nil, false
	}
	functionNode := parameter.Parent
	parameters := functionNode.Parameters()
	if len(parameters) == 0 {
		return nil, false
	}

	parameterRange := utils.TrimNodeTextRange(ctx.SourceFile, parameter)
	if len(parameters) == 1 {
		after, hasAfter := tokenAfter(ac.tokens, parameterRange.End(), 0)
		// An unparenthesized sole arrow parameter (including `async a => {}`)
		// is immediately followed by `=>` and must be replaced with `()`.
		if functionNode.Kind == ast.KindArrowFunction && hasAfter && after.Text == "=>" {
			return []rule.RuleFix{rule.RuleFixReplaceRange(parameterRange, "()")}, true
		}
		// Remove a trailing comma alongside the sole parameter so `(a,)` becomes `()`, not `(,)`.
		if hasAfter && after.Text == "," {
			return removeParameterAndComma(ctx, parameterRange, after), true
		}
		return []rule.RuleFix{rule.RuleFixRemoveRange(parameterRange)}, true
	}

	before, hasBefore := tokenBefore(ac.tokens, parameterRange.Pos(), 0)
	after, hasAfter := tokenAfter(ac.tokens, parameterRange.End(), 0)
	if hasBefore && before.Text == "(" && hasAfter && after.Text == "," {
		return removeParameterAndComma(ctx, parameterRange, after), true
	}
	if hasBefore && before.Text == "," {
		return []rule.RuleFix{rule.RuleFixRemoveRange(core.NewTextRange(before.Start, parameterRange.End()))}, true
	}
	return nil, false
}

func fixCollapsedBindingPattern(ctx rule.RuleContext, pattern *ast.Node, ac *analysisContext) ([]rule.RuleFix, bool) {
	if pattern == nil || pattern.Parent == nil {
		return nil, false
	}
	switch pattern.Parent.Kind {
	case ast.KindBindingElement:
		return fixBindingElement(ctx, pattern.Parent, ac)
	case ast.KindVariableDeclaration:
		fix, ok := fixVariableDeclaration(ctx, pattern.Parent, ac)
		if !ok {
			return nil, false
		}
		return []rule.RuleFix{fix}, true
	case ast.KindParameter:
		return fixFunctionParameter(ctx, pattern.Parent, ac)
	default:
		return nil, false
	}
}

func fixBindingElement(ctx rule.RuleContext, element *ast.Node, ac *analysisContext) ([]rule.RuleFix, bool) {
	if element == nil || element.Kind != ast.KindBindingElement || element.Parent == nil {
		return nil, false
	}
	pattern := element.Parent
	if pattern.Kind != ast.KindObjectBindingPattern && pattern.Kind != ast.KindArrayBindingPattern {
		return nil, false
	}
	if bindingElementCount(pattern) == 1 {
		return fixCollapsedBindingPattern(ctx, pattern, ac)
	}

	elementRange := utils.TrimNodeTextRange(ctx.SourceFile, element)
	before, hasBefore := tokenBefore(ac.tokens, elementRange.Pos(), 0)
	after, hasAfter := tokenAfter(ac.tokens, elementRange.End(), 0)

	if pattern.Kind == ast.KindArrayBindingPattern {
		if hasBefore && before.Text == "," && hasAfter && after.Text == "]" {
			return []rule.RuleFix{rule.RuleFixRemoveRange(core.NewTextRange(before.Start, elementRange.End()))}, true
		}
		return []rule.RuleFix{rule.RuleFixRemoveRange(elementRange)}, true
	}

	if hasBefore && before.Text == "{" && hasAfter && after.Text == "," {
		return []rule.RuleFix{rule.RuleFixRemoveRange(core.NewTextRange(elementRange.Pos(), after.End))}, true
	}
	if hasBefore && before.Text == "," {
		return []rule.RuleFix{rule.RuleFixRemoveRange(core.NewTextRange(before.Start, elementRange.End()))}, true
	}
	return nil, false
}

func fixImportBinding(ctx rule.RuleContext, definition *ast.Node, ac *analysisContext) (rule.RuleFix, bool) {
	importDeclaration := getImportDeclaration(definition)
	if importDeclaration == nil {
		return rule.RuleFix{}, false
	}
	importData := importDeclaration.AsImportDeclaration()
	if importData == nil || importData.ImportClause == nil || importData.ModuleSpecifier == nil {
		return rule.RuleFix{}, false
	}
	clause := importData.ImportClause.AsImportClause()
	if clause == nil {
		return rule.RuleFix{}, false
	}
	moduleRange := utils.TrimNodeTextRange(ctx.SourceFile, importData.ModuleSpecifier)

	switch definition.Kind {
	case ast.KindImportClause:
		name := clause.Name()
		if name == nil {
			return rule.RuleFix{}, false
		}
		nameRange := utils.TrimNodeTextRange(ctx.SourceFile, name)
		if clause.NamedBindings == nil {
			return rule.RuleFixRemoveRange(core.NewTextRange(nameRange.Pos(), moduleRange.Pos())), true
		}
		if comma, ok := tokenAfter(ac.tokens, nameRange.End(), 0); ok && comma.Text == "," {
			return rule.RuleFixRemoveRange(core.NewTextRange(nameRange.Pos(), comma.End)), true
		}

	case ast.KindNamespaceImport:
		namespaceRange := utils.TrimNodeTextRange(ctx.SourceFile, definition)
		if clause.Name() != nil {
			if comma, ok := tokenBefore(ac.tokens, namespaceRange.Pos(), 0); ok && comma.Text == "," {
				return rule.RuleFixRemoveRange(core.NewTextRange(comma.Start, namespaceRange.End())), true
			}
			return rule.RuleFix{}, false
		}
		return rule.RuleFixRemoveRange(core.NewTextRange(namespaceRange.Pos(), moduleRange.Pos())), true

	case ast.KindImportSpecifier:
		if clause.NamedBindings == nil || clause.NamedBindings.Kind != ast.KindNamedImports {
			return rule.RuleFix{}, false
		}
		namedImports := clause.NamedBindings.AsNamedImports()
		if namedImports == nil || namedImports.Elements == nil {
			return rule.RuleFix{}, false
		}
		specifiers := namedImports.Elements.Nodes
		if len(specifiers) == 1 {
			if clause.Name() == nil {
				return removeNodeRange(ctx.SourceFile, importDeclaration), true
			}
			namedRange := utils.TrimNodeTextRange(ctx.SourceFile, clause.NamedBindings)
			if comma, ok := tokenBefore(ac.tokens, namedRange.Pos(), 0); ok && comma.Text == "," {
				return rule.RuleFixRemoveRange(core.NewTextRange(comma.Start, namedRange.End())), true
			}
			return rule.RuleFix{}, false
		}

		specifierRange := utils.TrimNodeTextRange(ctx.SourceFile, definition)
		before, hasBefore := tokenBefore(ac.tokens, specifierRange.Pos(), 0)
		after, hasAfter := tokenAfter(ac.tokens, specifierRange.End(), 0)
		if hasBefore && before.Text == "{" && hasAfter && after.Text == "," {
			return rule.RuleFixRemoveRange(core.NewTextRange(specifierRange.Pos(), after.End)), true
		}
		if hasBefore && before.Text == "," {
			return rule.RuleFixRemoveRange(core.NewTextRange(before.Start, specifierRange.End())), true
		}
	}

	return rule.RuleFix{}, false
}

// fixCommaSeparatedName removes an identifier together with an adjacent comma
// when present in a comma-separated list (used for plain multi-parameter
// TypeParameter and uninitialized EnumMember suggestions matching ESLint core).
func fixCommaSeparatedName(ctx rule.RuleContext, nameNode *ast.Node, ac *analysisContext) rule.RuleFix {
	nameRange := utils.TrimNodeTextRange(ctx.SourceFile, nameNode)
	if before, ok := tokenBefore(ac.tokens, nameRange.Pos(), 0); ok && before.Text == "," {
		return rule.RuleFixRemoveRange(core.NewTextRange(before.Start, nameRange.End()))
	}
	if after, ok := tokenAfter(ac.tokens, nameRange.End(), 0); ok && after.Text == "," {
		return rule.RuleFixRemoveRange(core.NewTextRange(nameRange.Pos(), after.End))
	}
	return rule.RuleFixRemoveRange(nameRange)
}

// canRemoveTypeParameter reports whether definition is a plain TypeParameter
// inside a declaration's type-parameter list of at least two parameters (not a
// sole `<T>`, mapped-type `[T in ...]`, `infer T`, or modified/constrained/
// defaulted parameter whose name-only removal would produce invalid syntax).
func canRemoveTypeParameter(sourceFile *ast.SourceFile, definition *ast.Node) bool {
	typeParam := definition.AsTypeParameterDeclaration()
	if typeParam == nil || definition.Parent == nil {
		return false
	}
	if typeParam.Constraint != nil || typeParam.DefaultType != nil || typeParam.Expression != nil {
		return false
	}
	if mods := typeParam.Modifiers(); mods != nil && len(mods.Nodes) > 0 {
		return false
	}
	parent := definition.Parent
	if parent.Kind == ast.KindMappedType || parent.Kind == ast.KindInferType || parent.Kind == ast.KindJSDocTemplateTag {
		return false
	}
	switch parent.Kind {
	case ast.KindClassDeclaration, ast.KindClassExpression, ast.KindInterfaceDeclaration,
		ast.KindTypeAliasDeclaration, ast.KindJSTypeAliasDeclaration:
	default:
		if parent.FunctionLikeData() == nil {
			return false
		}
	}
	typeParams := parent.TypeParameterList()
	if typeParams == nil || len(typeParams.Nodes) < 2 {
		return false
	}
	// In TSX, reducing a 2-parameter arrow function `<T, U>(...) => ...` to a
	// single bare `<T>(...) => ...` is parsed as an unclosed JSX tag (TS17008)
	// unless a trailing comma or remaining constraint/default disambiguates it.
	// In .mts/.cts files, TypeScript reserves single-parameter generic arrows
	// without a trailing comma or explicit constraint (TS7060; a default type
	// alone does not satisfy TS7060).
	if sourceFile != nil && parent.Kind == ast.KindArrowFunction &&
		len(typeParams.Nodes) == 2 && !typeParams.HasTrailingComma() {
		isTSX := sourceFile.ScriptKind == core.ScriptKindTSX
		isMtsOrCts := sourceFile.FileName().ExtensionIsOneOf([]string{tspath.ExtensionMts, tspath.ExtensionCts})
		if isTSX || isMtsOrCts {
			other := typeParams.Nodes[0]
			if definition == typeParams.Nodes[0] {
				other = typeParams.Nodes[1]
			}
			otherParam := other.AsTypeParameterDeclaration()
			if otherParam == nil {
				return false
			}
			if isTSX && otherParam.Constraint == nil && otherParam.DefaultType == nil {
				return false
			}
			if isMtsOrCts && otherParam.Constraint == nil {
				return false
			}
		}
	}
	return true
}

func getCoreRemoveSuggestion(ctx rule.RuleContext, nameNode *ast.Node, definition *ast.Node, sym *ast.Symbol, ac *analysisContext) (rule.RuleSuggestion, bool) {
	if sym != nil && len(ac.writeRefs[sym]) > 0 {
		return rule.RuleSuggestion{}, false
	}
	if definition == nil {
		return rule.RuleSuggestion{}, false
	}

	var (
		fixes []rule.RuleFix
		ok    bool
	)
	switch definition.Kind {
	case ast.KindVariableDeclaration:
		ac.ensureTokens(ctx.SourceFile)
		if fix, fixOK := fixVariableDeclaration(ctx, definition, ac); fixOK {
			fixes, ok = []rule.RuleFix{fix}, true
		}
	case ast.KindBindingElement:
		ac.ensureTokens(ctx.SourceFile)
		fixes, ok = fixBindingElement(ctx, definition, ac)
	case ast.KindParameter:
		if ast.HasSyntacticModifier(definition, ast.ModifierFlagsParameterPropertyModifier) {
			return rule.RuleSuggestion{}, false
		}
		ac.ensureTokens(ctx.SourceFile)
		fixes, ok = fixFunctionParameter(ctx, definition, ac)
	case ast.KindFunctionDeclaration:
		if definition.Body() == nil {
			return rule.RuleSuggestion{}, false
		}
		if fix, fixOK := fixFunctionOrClassDeclaration(ctx, definition, ac); fixOK {
			fixes, ok = []rule.RuleFix{fix}, true
		}
	case ast.KindClassDeclaration:
		if fix, fixOK := fixFunctionOrClassDeclaration(ctx, definition, ac); fixOK {
			fixes, ok = []rule.RuleFix{fix}, true
		}
	case ast.KindTypeParameter:
		if !canRemoveTypeParameter(ctx.SourceFile, definition) {
			return rule.RuleSuggestion{}, false
		}
		ac.ensureTokens(ctx.SourceFile)
		fixes, ok = []rule.RuleFix{fixCommaSeparatedName(ctx, nameNode, ac)}, true
	case ast.KindEnumMember:
		member := definition.AsEnumMember()
		if member == nil || member.Initializer != nil {
			return rule.RuleSuggestion{}, false
		}
		ac.ensureTokens(ctx.SourceFile)
		fixes, ok = []rule.RuleFix{fixCommaSeparatedName(ctx, nameNode, ac)}, true
	case ast.KindInterfaceDeclaration, ast.KindTypeAliasDeclaration,
		ast.KindModuleDeclaration, ast.KindEnumDeclaration:
		return rule.RuleSuggestion{}, false
	case ast.KindImportClause, ast.KindImportSpecifier, ast.KindNamespaceImport:
		ac.ensureTokens(ctx.SourceFile)
		if fix, fixOK := fixImportBinding(ctx, definition, ac); fixOK {
			fixes, ok = []rule.RuleFix{fix}, true
		}
	}
	if !ok {
		return rule.RuleSuggestion{}, false
	}

	name := ""
	if nameNode != nil && ast.IsIdentifier(nameNode) {
		name = nameNode.AsIdentifier().Text
	}
	return rule.RuleSuggestion{
		Message:  buildRemoveVarMessage(name),
		FixesArr: fixes,
	}, true
}

func isNonReferenceIdentifier(node *ast.Node) bool {
	if node == nil || node.Parent == nil || utils.IsNonReferenceIdentifier(node) {
		return true
	}
	parent := node.Parent
	qualifier := node
	for qualifier.Parent != nil && qualifier.Parent.Kind == ast.KindQualifiedName {
		qualifier = qualifier.Parent
	}
	if qualifier.Parent != nil && qualifier.Parent.Kind == ast.KindImportType {
		importType := qualifier.Parent.AsImportTypeNode()
		if importType != nil && importType.Qualifier == qualifier {
			return true
		}
	}
	if ast.IsJsxTagName(node) && scanner.IsIntrinsicJsxName(node.Text()) {
		return true
	}
	if parent.Kind == ast.KindJsxAttribute || parent.Kind == ast.KindJsxNamespacedName {
		return true
	}
	return parent.Kind == ast.KindImportAttribute && parent.Name() == node
}

func isIdentifierInTypeReference(node *ast.Node) bool {
	if node == nil || node.Parent == nil {
		return false
	}
	if ast.IsPartOfTypeNode(node) || ast.IsPartOfTypeQuery(node) || node.Parent.Kind == ast.KindQualifiedName {
		return true
	}
	current := node.Parent
	for current != nil && current.Kind == ast.KindPropertyAccessExpression {
		current = current.Parent
	}
	return current != nil && ast.IsExpressionWithTypeArguments(current) &&
		!ast.IsExpressionWithTypeArgumentsInClassExtendsClause(current)
}

// binderDeclarationSymbol returns the binder-owned symbol for a declaration.
// Exported declarations may expose a separate export symbol on the node, so
// prefer the matching symbol from the nearest Locals table.
func binderDeclarationSymbol(nameNode *ast.Node, definition *ast.Node) *ast.Symbol {
	if nameNode == nil || definition == nil {
		return nil
	}
	name := nameNode.Text()
	for current := definition; current != nil; current = current.Parent {
		locals := current.Locals()
		if locals == nil {
			continue
		}
		if symbol := locals.Get(name); symbolOwnsDefinition(symbol, definition) {
			return symbol
		}
	}
	return definition.Symbol()
}

func symbolOwnsDefinition(symbol *ast.Symbol, definition *ast.Node) bool {
	if symbol == nil || definition == nil {
		return false
	}
	root := ast.GetRootDeclaration(definition)
	for _, declaration := range symbol.Declarations() {
		if declaration == definition || declaration == root ||
			ast.GetRootDeclaration(declaration) == root {
			return true
		}
	}
	return false
}

// Computed names and decorators execute outside the method's parameter/body
// environment. child is the ancestor immediately below function, so nested
// functions inside those expressions still participate in the scope walk.
func referenceIsOutsideFunctionScope(node, child, function *ast.Node) bool {
	if child == function.Name() || child.Kind == ast.KindDecorator {
		return true
	}
	if child.Kind == ast.KindParameter {
		if modifiers := child.Modifiers(); modifiers != nil {
			for _, modifier := range modifiers.Nodes {
				if modifier.Kind == ast.KindDecorator && ast.IsNodeDescendantOf(node, modifier) {
					return true
				}
			}
		}
	}
	return false
}

func symbolIsVisibleInFunctionSignature(symbol *ast.Symbol, function *ast.Node) bool {
	if symbol == nil {
		return false
	}
	for _, declaration := range symbol.Declarations() {
		if declaration == nil {
			continue
		}
		root := ast.GetRootDeclaration(declaration)
		if root != nil && root.Parent == function &&
			(root.Kind == ast.KindParameter || root.Kind == ast.KindTypeParameter) {
			return true
		}
	}
	return false
}

func namedExpressionSymbol(node *ast.Node, name string) *ast.Symbol {
	if node == nil || (node.Kind != ast.KindFunctionExpression && node.Kind != ast.KindClassExpression) {
		return nil
	}
	nameNode := node.Name()
	if nameNode == nil || nameNode.Text() != name {
		return nil
	}
	return node.Symbol()
}

func typeParameterSymbol(node *ast.Node, name string) *ast.Symbol {
	if node == nil {
		return nil
	}
	switch node.Kind {
	case ast.KindClassDeclaration,
		ast.KindClassExpression,
		ast.KindInterfaceDeclaration,
		ast.KindTypeAliasDeclaration,
		ast.KindJSTypeAliasDeclaration,
		ast.KindJSDocTemplateTag:
	default:
		if !ast.IsFunctionLike(node) {
			return nil
		}
	}
	for _, parameter := range node.TypeParameters() {
		if parameter != nil && parameter.Name() != nil && parameter.Name().Text() == name {
			return parameter.Symbol()
		}
	}
	return nil
}

// enumMemberName extracts the static member name bound by TypeScript's binder
// (matching binder.getDeclarationName: property-name literals or unparenthesized
// string/numeric-literal-like computed property names).
func enumMemberName(nameNode *ast.Node) (string, bool) {
	if nameNode == nil {
		return "", false
	}
	if ast.IsPropertyNameLiteral(nameNode) {
		return nameNode.Text(), true
	}
	if nameNode.Kind == ast.KindComputedPropertyName {
		cpn := nameNode.AsComputedPropertyName()
		if cpn == nil || cpn.Expression == nil {
			return "", false
		}
		if ast.IsStringOrNumericLiteralLike(cpn.Expression) {
			return cpn.Expression.Text(), true
		}
	}
	return "", false
}

func enumMemberSymbol(node *ast.Node, name string) *ast.Symbol {
	if node == nil || node.Kind != ast.KindEnumDeclaration {
		return nil
	}
	memberList := node.MemberList()
	if memberList == nil {
		return nil
	}
	for _, member := range memberList.Nodes {
		if member == nil {
			continue
		}
		if memberName, ok := enumMemberName(member.Name()); ok && memberName == name {
			return member.Symbol()
		}
	}
	return nil
}

// referenceMeaning returns the declaration-space flags that node can resolve
// against, keeping runtime value references (and `typeof` type queries) from
// resolving to type-only bindings such as `<T>`, `interface`, or `type`, and
// keeping type references from resolving to value-only bindings.
func referenceMeaning(node *ast.Node) ast.SymbolFlags {
	if ast.IsPartOfTypeQuery(node) {
		return ast.SymbolFlagsValue | ast.SymbolFlagsNamespace | ast.SymbolFlagsAlias
	}
	return scope.ESLintReferenceSpace(node).DeclarationMeaning()
}

// binderReferenceSymbol resolves an identifier from binder-owned Locals tables.
// Core no-unused-vars uses this lexical path for both project and gap files.
func binderReferenceSymbol(node *ast.Node) *ast.Symbol {
	if node == nil || !ast.IsIdentifier(node) {
		return nil
	}
	return binderSymbolByName(node, node.Text(), referenceMeaning(node))
}

// binderReferenceSymbolWithMeaning is the declaration-space-aware fallback
// used only when a RuleContext has no RefStore.
func binderReferenceSymbolWithMeaning(node *ast.Node, meaning ast.SymbolFlags) *ast.Symbol {
	if node == nil || !ast.IsIdentifier(node) {
		return nil
	}
	if meaning == ast.SymbolFlagsNone {
		return binderSymbolByName(node, node.Text(), ast.SymbolFlagsAll)
	}
	return binderSymbolByName(node, node.Text(), meaning)
}

// binderSymbolByName also resolves implicit references at authored JSX nodes,
// without inserting synthetic identifiers into the source AST.
func binderSymbolByName(node *ast.Node, name string, meaning ast.SymbolFlags) *ast.Symbol {
	checkTypeParams := meaning&ast.SymbolFlagsTypeParameter != 0
	for child, current := node, node.Parent; current != nil; child, current = current, current.Parent {
		switch current.Kind {
		case ast.KindBlock, ast.KindSourceFile, ast.KindModuleDeclaration,
			ast.KindCaseBlock, ast.KindForStatement, ast.KindForInStatement,
			ast.KindForOfStatement, ast.KindCatchClause, ast.KindClassStaticBlockDeclaration,
			ast.KindConditionalType, ast.KindMappedType:
			if locals := current.Locals(); locals != nil {
				if symbol := locals.Get(name); symbol != nil && symbol.CombinedLocalAndExportSymbolFlags()&meaning != 0 {
					return symbol
				}
			}

		case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction,
			ast.KindMethodDeclaration, ast.KindMethodSignature, ast.KindConstructor,
			ast.KindGetAccessor, ast.KindSetAccessor, ast.KindCallSignature,
			ast.KindConstructSignature, ast.KindFunctionType, ast.KindConstructorType,
			ast.KindIndexSignature:
			if referenceIsOutsideFunctionScope(node, child, current) {
				continue
			}
			if checkTypeParams {
				if symbol := typeParameterSymbol(current, name); symbol != nil && symbol.CombinedLocalAndExportSymbolFlags()&meaning != 0 {
					return symbol
				}
			}
			if locals := current.Locals(); locals != nil {
				if symbol := locals.Get(name); symbol != nil && symbol.CombinedLocalAndExportSymbolFlags()&meaning != 0 {
					// Body declarations are outside the function signature's
					// parameter/type environment. Keep searching outward when
					// child is not the function body and the symbol is not
					// declared in the signature.
					body := current.Body()
					if (body != nil && child == body) || symbolIsVisibleInFunctionSignature(symbol, current) {
						return symbol
					}
				}
			}
			if current.Kind == ast.KindFunctionExpression {
				if symbol := namedExpressionSymbol(current, name); symbol != nil && symbol.CombinedLocalAndExportSymbolFlags()&meaning != 0 {
					return symbol
				}
			}

		case ast.KindClassDeclaration, ast.KindClassExpression:
			if checkTypeParams {
				if symbol := typeParameterSymbol(current, name); symbol != nil && symbol.CombinedLocalAndExportSymbolFlags()&meaning != 0 {
					return symbol
				}
			}
			if locals := current.Locals(); locals != nil {
				if symbol := locals.Get(name); symbol != nil && symbol.CombinedLocalAndExportSymbolFlags()&meaning != 0 {
					return symbol
				}
			}
			if current.Kind == ast.KindClassExpression {
				if symbol := namedExpressionSymbol(current, name); symbol != nil && symbol.CombinedLocalAndExportSymbolFlags()&meaning != 0 {
					return symbol
				}
			}

		case ast.KindTypeAliasDeclaration:
			if checkTypeParams {
				if symbol := typeParameterSymbol(current, name); symbol != nil && symbol.CombinedLocalAndExportSymbolFlags()&meaning != 0 {
					return symbol
				}
			}
			if locals := current.Locals(); locals != nil {
				if symbol := locals.Get(name); symbol != nil && symbol.CombinedLocalAndExportSymbolFlags()&meaning != 0 {
					return symbol
				}
			}

		case ast.KindInterfaceDeclaration, ast.KindJSTypeAliasDeclaration, ast.KindJSDocTemplateTag:
			if checkTypeParams {
				if symbol := typeParameterSymbol(current, name); symbol != nil && symbol.CombinedLocalAndExportSymbolFlags()&meaning != 0 {
					return symbol
				}
			}

		case ast.KindEnumDeclaration:
			if symbol := enumMemberSymbol(current, name); symbol != nil && symbol.CombinedLocalAndExportSymbolFlags()&meaning != 0 {
				return symbol
			}
		}
	}
	return nil
}

// collectLocalExportTargets adds the exact local symbols consumed by one named
// export declaration. It deliberately ignores source-bearing re-exports: in
// `export { A } from "mod"`, A does not refer to an in-scope declaration.
func collectLocalExportTargets(refs *rule.RefStore, node *ast.Node, targets map[*ast.Symbol]bool) {
	if node == nil || node.Kind != ast.KindExportDeclaration {
		return
	}
	exportDecl := node.AsExportDeclaration()
	if exportDecl == nil || exportDecl.ExportClause == nil || !ast.IsNamedExports(exportDecl.ExportClause) {
		return
	}
	namedExports := exportDecl.ExportClause.AsNamedExports()
	if namedExports == nil || namedExports.Elements == nil {
		return
	}
	for _, spec := range namedExports.Elements.Nodes {
		if spec.AsExportSpecifier() == nil || utils.IsReExportSpecifier(spec) {
			continue
		}
		exportSpecifier := spec.AsExportSpecifier()
		localName := exportSpecifier.Name()
		if exportSpecifier.PropertyName != nil {
			localName = exportSpecifier.PropertyName
		}
		var target *ast.Symbol
		if refs != nil {
			// RefStore applies the export specifier's declaration-space
			// meaning, so a type-only export cannot consume a value-only
			// binding with the same name.
			target = refs.Resolve(localName)
		} else {
			// RuleContext normally provides RefStore whenever a source file is
			// linted. Preserve direct-use robustness without falling back to
			// the old all-space behavior.
			meaning := ast.SymbolFlagsNone
			if ast.IsTypeOnlyImportOrExportDeclaration(spec) {
				meaning = ast.SymbolFlagsType | ast.SymbolFlagsNamespace | ast.SymbolFlagsAlias
			}
			target = binderReferenceSymbolWithMeaning(localName, meaning)
		}
		if target != nil {
			targets[target] = true
		}
	}
}

// collectSymbolUsages walks the entire source file AST and collects:
//   - usages: maps each symbol to its usage reference nodes (read references)
//   - writeRefs: maps each symbol to its write-only reference nodes (assignments)
//   - localExportTargets: local symbols consumed by named export declarations
//   - globalRefsByName: references to tracked inline-global names that are not
//     shadowed by a local declaration
func collectSymbolUsages(refs *rule.RefStore, sourceFile *ast.Node, usages map[*ast.Symbol][]*ast.Node, writeRefs map[*ast.Symbol][]*ast.Node, localExportTargets map[*ast.Symbol]bool, globalRefsByName map[string][]*ast.Node, jsxFactories scopeanalysis.JSXRuntime) {
	sf := sourceFile.AsSourceFile()
	addUsage := func(sym *ast.Symbol, node *ast.Node) {
		if sym == nil {
			return
		}
		usages[sym] = append(usages[sym], node)
	}
	markJsxFactoryUsed := func(node *ast.Node, name string) {
		if name == "" {
			return
		}
		sym := binderSymbolByName(node, name, ast.SymbolFlagsValue|ast.SymbolFlagsAlias)
		addUsage(sym, node)
		if _, tracked := globalRefsByName[name]; tracked && (sym == nil || !utils.IsSymbolDeclaredInFile(sym, sf)) {
			globalRefsByName[name] = append(globalRefsByName[name], node)
		}
	}

	var walk func(*ast.Node) bool
	walk = func(node *ast.Node) bool {
		if node == nil {
			return false
		}
		switch node.Kind {
		case ast.KindIdentifier:
			if !isNonReferenceIdentifier(node) {
				sym := binderReferenceSymbol(node)
				if globalRefsByName != nil {
					name := node.Text()
					if _, tracked := globalRefsByName[name]; tracked {
						// For `module.exports = value`, tsgo synthesizes a file-local
						// ModuleExports symbol whose only declaration is the SourceFile. ESLint's
						// scope manager still resolves `module` to an authored global, so this
						// synthetic symbol must not make an inline `/* global module */` look
						// shadowed.
						if sym == nil ||
							sym.Flags()&ast.SymbolFlagsModuleExports != 0 ||
							!utils.IsSymbolDeclaredInFile(sym, sf) {
							globalRefsByName[name] = append(globalRefsByName[name], node)
						}
					}
				}

				// Classify simple assignments (write-only), compound assignments
				// (read+write), and update targets (read+write) with one
				// GetAssignmentTarget call per reference identifier.
				if target := ast.GetAssignmentTarget(node); target != nil {
					switch target.Kind {
					case ast.KindBinaryExpression:
						if bin := target.AsBinaryExpression(); bin != nil && bin.OperatorToken != nil {
							op := bin.OperatorToken.Kind
							if op == ast.KindEqualsToken {
								if sym != nil {
									writeRefs[sym] = append(writeRefs[sym], node)
								}
								return false
							}
							if ast.IsCompoundAssignment(op) && sym != nil {
								writeRefs[sym] = append(writeRefs[sym], node)
							}
						}
					case ast.KindForInStatement, ast.KindForOfStatement:
						forStmt := target.AsForInOrOfStatement()
						if forStmt == nil || forStmt.Statement == nil ||
							!forInBodyStartsWithReturn(forStmt.Statement) || !isDirectForInOfTarget(node, target) {
							if sym != nil {
								writeRefs[sym] = append(writeRefs[sym], node)
							}
							return false
						}
					case ast.KindPrefixUnaryExpression, ast.KindPostfixUnaryExpression:
						if sym != nil {
							writeRefs[sym] = append(writeRefs[sym], node)
						}
					}
				}
				addUsage(sym, node)
			}
			return false

		case ast.KindNumericLiteral,
			ast.KindBigIntLiteral,
			ast.KindStringLiteral,
			ast.KindNoSubstitutionTemplateLiteral,
			ast.KindRegularExpressionLiteral,
			ast.KindPrivateIdentifier,
			ast.KindTrueKeyword,
			ast.KindFalseKeyword,
			ast.KindNullKeyword,
			ast.KindThisKeyword,
			ast.KindSuperKeyword,
			ast.KindJsxText,
			ast.KindJsxTextAllWhiteSpaces,
			ast.KindEmptyStatement,
			ast.KindDebuggerStatement,
			ast.KindEndOfFile,
			ast.KindJSDoc:
			return false

		case ast.KindPropertyAccessExpression:
			if pa := node.AsPropertyAccessExpression(); pa != nil {
				walk(pa.Expression)
			}
			return false

		case ast.KindPropertyAssignment:
			if pa := node.AsPropertyAssignment(); pa != nil {
				if mods := pa.Modifiers(); mods != nil {
					for _, mod := range mods.Nodes {
						walk(mod)
					}
				}
				if name := pa.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
					walk(name)
				}
				walk(pa.Type)
				walk(pa.Initializer)
			}
			return false

		case ast.KindQualifiedName:
			if qn := node.AsQualifiedName(); qn != nil {
				walk(qn.Left)
			}
			return false

		case ast.KindJsxAttribute:
			if attr := node.AsJsxAttribute(); attr != nil {
				walk(attr.Initializer)
			}
			return false

		case ast.KindExportDeclaration:
			collectLocalExportTargets(refs, node, localExportTargets)

		case ast.KindJsxOpeningElement, ast.KindJsxSelfClosingElement:
			markJsxFactoryUsed(node, jsxFactories.Factory)

		case ast.KindJsxOpeningFragment:
			markJsxFactoryUsed(node, jsxFactories.Factory)
			if jsxFactories.Fragment != jsxFactories.Factory {
				markJsxFactoryUsed(node, jsxFactories.Fragment)
			}
		}

		node.ForEachChild(walk)
		return false
	}
	walk(sourceFile)
}

// hasInlineGlobalUse applies the same read semantics as declared variables to
// `/* global name */` entries, which have no declaration node or binder symbol.
// Local shadows were removed while collecting globalRefsByName.
func hasInlineGlobalUse(sourceFile *ast.SourceFile, refs *rule.RefStore, name string, references []*ast.Node) bool {
	// An explicit global belongs to ESLint's outer global scope. Modules and
	// CommonJS files execute in a distinct top-level scope, so an
	// `x = x + 1` there can be observed outside the file and its RHS is a real
	// use. A plain script shares the SourceFile scope with the global instead.
	var declarationScope *ast.Node
	if sourceFile != nil && (refs == nil || !refs.HasNonGlobalProgramScope()) {
		declarationScope = sourceFile.AsNode()
	}
	for _, reference := range references {
		if isPartOfAssignment(reference) {
			continue
		}
		if isSelfModifyingReference(reference, nil, name, declarationScope, sourceFile) {
			continue
		}
		return true
	}
	return false
}

// coreAmbientModuleBoundary returns the lexical module/namespace scope used by
// ESLint core when @typescript-eslint/parser supplies the scopes. References
// outside that lexical boundary belong to a different binding.
func coreAmbientModuleBoundary(definition *ast.Node) *ast.Node {
	if definition == nil || !utils.IsInAmbientContext(definition) {
		return nil
	}
	return ast.FindAncestorKind(definition, ast.KindModuleBlock)
}

func isCoreTypeOnlyParameter(definition *ast.Node) bool {
	return definition != nil && definition.Kind == ast.KindParameter &&
		isParameterInWithoutBodyDeclaration(definition)
}

func coreTypeDeclarationSelfReferenceCounts(definition *ast.Node) bool {
	return definition != nil &&
		(definition.Kind == ast.KindInterfaceDeclaration || definition.Kind == ast.KindTypeAliasDeclaration)
}

// processVariable determines whether a single declared variable/parameter/import
// is unused and, if so, reports it. The decision pipeline:
//  1. Resolve the symbol and look up usages (original sym → SkipAlias → shared reference index)
//  2. Filter out self-references (same position, self-modifying, inside own declaration body)
//  3. Classify remaining usages as value or type-only
//  4. Apply global/directive and value-vs-type semantics
//  5. Apply ignore patterns (varsIgnorePattern, argsIgnorePattern, etc.)
//  6. Skip exports, "after-used" parameters, and option-specific suppressions
//  7. Report at the last write-reference position (or declaration name as fallback)
func processVariable(ctx rule.RuleContext, nameNode *ast.Node, name string, definition *ast.Node, opts *Config, ac *analysisContext) {
	varInfo := &VariableInfo{
		Variable:       nameNode,
		Used:           false,
		OnlyUsedAsType: false,
		References:     []*ast.Node{},
		Definition:     definition,
	}

	sym := binderDeclarationSymbol(nameNode, definition)
	// For declaration merging (interface + const, etc.), only process once.
	if sym != nil && len(sym.Declarations()) > 1 {
		if ac.seenMergedSymbols[sym] {
			return
		}
		ac.seenMergedSymbols[sym] = true
	}
	coreTypeOnlyParameter := isCoreTypeOnlyParameter(definition)
	coreTypeSelfReference := coreTypeDeclarationSelfReferenceCounts(definition)
	var coreTypeOnlyBoundary *ast.Node
	if coreTypeOnlyParameter {
		// A signature parameter can be referenced by a type predicate in the
		// same signature, but an identically named value outside that signature
		// belongs to another ESLint scope.
		coreTypeOnlyBoundary = definition.Parent
	}
	coreModuleBoundary := coreAmbientModuleBoundary(definition)
	if sym != nil {
		// Binder symbols preserve each lexical import binding instead of collapsing
		// multiple specifiers to a shared target symbol.
		usageNodes, exists := ac.allUsages[sym]
		isImportDef := definition != nil && (definition.Kind == ast.KindImportSpecifier ||
			definition.Kind == ast.KindImportClause ||
			definition.Kind == ast.KindNamespaceImport ||
			definition.Kind == ast.KindImportEqualsDeclaration)
		// Binder edge cases (notably empty namespaces) can lose symbol identity.
		// Fall back to usages already collected in the single file walk that
		// resolve to a symbol owning this declaration, avoiding a duplicate
		// whole-file AST traversal while preserving parameter-initializer scopes.
		if !exists && !isImportDef && !coreTypeOnlyParameter {
			for _, ref := range ac.usagesForDefinition(definition, name) {
				if coreModuleBoundary != nil && !ast.IsNodeDescendantOf(ref, coreModuleBoundary) {
					continue
				}
				if ref.Pos() != nameNode.Pos() && !isInsideOwnDeclaration(ref, definition) {
					usageNodes = append(usageNodes, ref)
					exists = true
				}
			}
		}
		// For declaration merging (e.g., multiple interfaces with same name),
		// collect all declarations so self-references in ANY declaration body
		// are correctly filtered out.
		allDecls := []*ast.Node{definition}
		if len(sym.Declarations()) > 1 {
			allDecls = sym.Declarations()
		}
		if exists {
			varInfo.References = usageNodes

			declarationScope := utils.FindEnclosingScope(nameNode)
			filteredUsages := []*ast.Node{}
			for _, usage := range usageNodes {
				if (coreModuleBoundary == nil || ast.IsNodeDescendantOf(usage, coreModuleBoundary)) &&
					(coreTypeOnlyBoundary == nil || ast.IsNodeDescendantOf(usage, coreTypeOnlyBoundary)) &&
					usage.Pos() != varInfo.Variable.Pos() &&
					!isSelfModifyingReference(usage, sym, name, declarationScope, ctx.SourceFile) &&
					(coreTypeSelfReference || !isInsideAnyOwnDeclaration(usage, allDecls)) {
					filteredUsages = append(filteredUsages, usage)
				}
			}

			if len(filteredUsages) > 0 {
				onlyUsedAsType := true
				for _, usage := range filteredUsages {
					if !isIdentifierInTypeReference(usage) {
						onlyUsedAsType = false
						break
					}
				}
				varInfo.Used = !onlyUsedAsType
				varInfo.OnlyUsedAsType = onlyUsedAsType
			}
		}
	}

	if varInfo.OnlyUsedAsType {
		// TypeScript's scope manager presents type references to ESLint's core
		// rule as uses. Preserve that base-rule behavior.
		varInfo.Used = true
		varInfo.OnlyUsedAsType = false
	}
	// An `/* exported */` global is consumed by a separately loaded file, so
	// upstream counts the directive itself as a use. reportUsedIgnorePattern
	// still sees it as used, which is what turns a directive on an ignored name
	// into a usedIgnoredVar report.
	if !varInfo.Used && ctx.IsExportedGlobalBinding(sym, name) {
		varInfo.Used = true
	}
	// A used binding cannot produce a diagnostic unless the caller asks to
	// report names that match an ignore pattern. Avoid category, export, and
	// assignment analysis on the common path.
	if varInfo.Used && !opts.ReportUsedIgnorePattern {
		return
	}

	scriptGlobal := ctx.IsGlobalScopeBinding(sym, name)
	// vars: "local" skips only the script global scope. ES module top-level
	// bindings live in a module scope and must still be checked.
	if opts.Vars == "local" && scriptGlobal {
		return
	}
	// Check ignore patterns (varsIgnorePattern / argsIgnorePattern / caughtErrorsIgnorePattern).
	// If the variable matches its category's pattern and is unused → ignore silently.
	// If it matches but IS used and reportUsedIgnorePattern is true → report as usedIgnoredVar.
	shouldIgnore, matchedPattern, matchedType := matchesIgnorePattern(name, varInfo, opts, ac.writeRefs, sym)
	if shouldIgnore {
		return
	}
	if varInfo.Used && !matchedPattern {
		return
	}

	if isExported(ctx, varInfo, ac.localExportTargets) {
		// Even exported variables should be reported if they match an ignore pattern
		// and reportUsedIgnorePattern is true (e.g., `export const x = _Foo`).
		if matchedPattern && varInfo.Used && opts.ReportUsedIgnorePattern {
			reportNode := varInfo.Variable
			if sym != nil {
				if refs, exists := ac.writeRefs[sym]; exists && len(refs) > 0 {
					if lastWrite := lastWriteInDeclarationScope(definition, refs); lastWrite != nil {
						reportNode = lastWrite
					}
				}
			}
			additional := ignorePatternAdditional(matchedType, opts, true)
			reportVariableDiagnostic(ctx, ac.reporter, nameNode, reportNode, definition, buildUsedIgnoredVarMessage(name, additional), nil)
		}
		return
	}

	// "after-used" for parameters: skip unused params before the last used param.
	// Only applies to direct Parameter nodes, not destructured elements within them.
	coreParameterProperty := definition != nil && definition.Kind == ast.KindParameter &&
		ast.HasSyntacticModifier(definition, ast.ModifierFlagsParameterPropertyModifier)
	if !varInfo.Used && !coreTypeOnlyParameter && !coreParameterProperty &&
		definition != nil && definition.Kind == ast.KindParameter && opts.Args == "after-used" {
		param := definition.AsParameterDeclaration()
		if param != nil && param.Initializer == nil && isBeforeLastUsedParam(definition, ac.allUsages, ac.writeRefs) {
			return
		}
	}

	// These options suppress only otherwise-unused bindings. Keep them after
	// ignore-pattern handling so reportUsedIgnorePattern can still report a
	// used `using` binding or a used object-rest sibling.
	if !varInfo.Used {
		if opts.IgnoreUsingDeclarations && isUsingDeclaration(definition) {
			return
		}
		if opts.IgnoreRestSiblings &&
			(hasObjectRestSiblingDefinition(definition) || hasObjectRestSiblingWrite(ac.writeRefs, sym)) {
			return
		}
	}

	// ESLint reports at the last write reference position (e.g., `a = a + 1` reports
	// at the LHS `a`). Fall back to the declaration name node if no write refs found.
	reportNode := varInfo.Variable
	if sym != nil {
		if refs, exists := ac.writeRefs[sym]; exists && len(refs) > 0 {
			if lastWrite := lastWriteInDeclarationScope(definition, refs); lastWrite != nil {
				reportNode = lastWrite
			}
		}
	}

	assigned := hasAssignment(definition, sym, ac.writeRefs)
	unusedAdditional := ignorePatternAdditional(definitionVariableType(definition, opts), opts, false)
	usedIgnoredAdditional := ignorePatternAdditional(matchedType, opts, true)

	if matchedPattern && varInfo.Used && opts.ReportUsedIgnorePattern {
		reportVariableDiagnostic(ctx, ac.reporter, nameNode, varInfo.Variable, definition, buildUsedIgnoredVarMessage(name, usedIgnoredAdditional), nil)
	} else if !varInfo.Used {
		message := buildUnusedVarMessage(name, assigned, unusedAdditional)
		suggestionCandidate := coreRemoveSuggestionCandidate{
			nameNode:   nameNode,
			definition: definition,
			symbol:     sym,
		}
		reportVariableDiagnostic(
			ctx,
			ac.reporter,
			nameNode,
			reportNode,
			definition,
			message,
			&suggestionCandidate,
		)
	}
}

// NOTE: Unlike ESLint, `/* exported name */` comments do not mark bindings as
// used. This legacy script-only directive is intentionally outside the initial
// port scope.
func newRule() rule.Rule {
	return rule.Rule{
		Name:   "no-unused-vars",
		Schema: rule.NewSchema(schemaJSON),
		Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
			if ctx.SourceFile == nil {
				return nil
			}
			ruleCtx := ctx
			opts := parseOptionsForContext(ruleCtx, options)
			reporter := &diagnosticReporter{ctx: ruleCtx}
			var inlineGlobals []rule.InlineGlobal
			var globalRefsByName map[string][]*ast.Node
			if opts.Vars != "local" {
				inlineGlobals = ruleCtx.Globals.InlineDeclarations()
				for _, inlineGlobal := range inlineGlobals {
					if !inlineGlobal.Access.IsDeclared() || len(inlineGlobal.NameRanges) == 0 {
						continue
					}
					if globalRefsByName == nil {
						globalRefsByName = make(map[string][]*ast.Node, len(inlineGlobals))
					}
					globalRefsByName[inlineGlobal.Name] = nil
				}
			}

			ac := &analysisContext{
				allUsages:          make(map[*ast.Symbol][]*ast.Node),
				writeRefs:          make(map[*ast.Symbol][]*ast.Node),
				localExportTargets: make(map[*ast.Symbol]bool),
				globalRefsByName:   globalRefsByName,
				seenMergedSymbols:  make(map[*ast.Symbol]bool),
				reporter:           reporter,
			}
			collected := false
			jsxFactories := scopeanalysis.ClassicJSXRuntimeWithReactSettings(ruleCtx)

			seenWithoutBodyFuncSymbols := make(map[*ast.Symbol]bool)

			ensureCollected := func(node *ast.Node) {
				if !collected {
					sourceFile := ast.GetSourceFileOfNode(node)
					collectSymbolUsages(ruleCtx.Refs, sourceFile.AsNode(), ac.allUsages, ac.writeRefs, ac.localExportTargets, ac.globalRefsByName, jsxFactories)
					collected = true
				}
			}

			// processBindingName handles both simple identifiers and destructuring patterns.
			var processBindingName func(nameNode *ast.Node, definition *ast.Node)
			processBindingName = func(nameNode *ast.Node, definition *ast.Node) {
				if nameNode == nil {
					return
				}
				if ast.IsIdentifier(nameNode) {
					identifier := nameNode.AsIdentifier()
					if identifier == nil {
						return
					}
					ensureCollected(definition)
					processVariable(ruleCtx, nameNode, identifier.Text, definition, opts, ac)
				} else if nameNode.Kind == ast.KindObjectBindingPattern || nameNode.Kind == ast.KindArrayBindingPattern {
					nameNode.ForEachChild(func(child *ast.Node) bool {
						if child.Kind == ast.KindBindingElement {
							elem := child.AsBindingElement()
							if elem != nil && elem.Name() != nil {
								processBindingName(elem.Name(), child)
							}
						}
						return false
					})
				}
			}

			listeners := rule.RuleListeners{
				ast.KindVariableDeclaration: func(node *ast.Node) {
					varDecl := node.AsVariableDeclaration()
					if varDecl == nil {
						return
					}
					// Skip for-in/for-of declarations whose body starts with return.
					// E.g., `for (var name in obj) { return true; }` — the variable
					// is considered "used" (checking property existence).
					if forStmt := isForInOfDeclaration(node); forStmt != nil {
						body := forStmt.AsForInOrOfStatement().Statement
						if ast.IsIdentifier(varDecl.Name()) && forInBodyStartsWithReturn(body) {
							return
						}
					}
					processBindingName(varDecl.Name(), node)
				},

				ast.KindFunctionDeclaration: func(node *ast.Node) {
					funcDecl := node.AsFunctionDeclaration()
					if funcDecl == nil {
						return
					}
					if funcDecl.Name() == nil || !ast.IsIdentifier(funcDecl.Name()) {
						return
					}

					nameNode := funcDecl.Name()
					identifier := nameNode.AsIdentifier()
					if identifier == nil {
						return
					}

					ensureCollected(node)

					if node.Body() == nil {
						sym := binderDeclarationSymbol(nameNode, node)
						if sym != nil {
							if seenWithoutBodyFuncSymbols[sym] {
								return
							}
							seenWithoutBodyFuncSymbols[sym] = true
						}
					}

					processVariable(ruleCtx, nameNode, identifier.Text, node, opts, ac)
				},

				ast.KindModuleDeclaration: func(node *ast.Node) {
					moduleDecl := node.AsModuleDeclaration()
					if moduleDecl == nil {
						return
					}

					// Skip global scope augmentations: `declare global { ... }`
					// Also skip any namespace inside `declare global` — they're global type augmentations.
					// `global` in `declare global { ... }` names the augmentation
					// construct; it is not a variable in either ESLint scope model.
					if ast.IsGlobalScopeAugmentation(node) {
						return
					}
					nameNode := moduleDecl.Name()
					if nameNode == nil {
						return
					}
					// Skip module augmentations: `declare module 'foo' { ... }`
					if nameNode.Kind == ast.KindStringLiteral {
						return
					}
					if !ast.IsIdentifier(nameNode) {
						return
					}
					identifier := nameNode.AsIdentifier()
					if identifier == nil {
						return
					}

					// Skip dotted namespace declarations like `namespace foo.bar` —
					// the outer `foo` is just a container, not a standalone declaration.
					if node.Body() != nil && node.Body().Kind == ast.KindModuleDeclaration {
						return
					}

					ensureCollected(node)
					processVariable(ruleCtx, nameNode, identifier.Text, node, opts, ac)
				},

				ast.KindClassDeclaration: func(node *ast.Node) {
					classDecl := node.AsClassDeclaration()
					if classDecl == nil || classDecl.Name() == nil || !ast.IsIdentifier(classDecl.Name()) {
						return
					}
					if opts.IgnoreClassWithStaticInitBlock && hasStaticInitBlock(node) {
						return
					}
					nameNode := classDecl.Name()
					identifier := nameNode.AsIdentifier()
					if identifier == nil {
						return
					}
					ensureCollected(node)
					processVariable(ruleCtx, nameNode, identifier.Text, node, opts, ac)
				},

				ast.KindInterfaceDeclaration: func(node *ast.Node) {
					interfaceDecl := node.AsInterfaceDeclaration()
					if interfaceDecl == nil || interfaceDecl.Name() == nil || !ast.IsIdentifier(interfaceDecl.Name()) {
						return
					}
					nameNode := interfaceDecl.Name()
					identifier := nameNode.AsIdentifier()
					if identifier == nil {
						return
					}
					ensureCollected(node)
					processVariable(ruleCtx, nameNode, identifier.Text, node, opts, ac)
				},

				ast.KindTypeAliasDeclaration: func(node *ast.Node) {
					typeAlias := node.AsTypeAliasDeclaration()
					if typeAlias == nil || typeAlias.Name() == nil || !ast.IsIdentifier(typeAlias.Name()) {
						return
					}
					nameNode := typeAlias.Name()
					identifier := nameNode.AsIdentifier()
					if identifier == nil {
						return
					}
					ensureCollected(node)
					processVariable(ruleCtx, nameNode, identifier.Text, node, opts, ac)
				},

				ast.KindEnumDeclaration: func(node *ast.Node) {
					enumDecl := node.AsEnumDeclaration()
					if enumDecl == nil || enumDecl.Name() == nil || !ast.IsIdentifier(enumDecl.Name()) {
						return
					}
					nameNode := enumDecl.Name()
					identifier := nameNode.AsIdentifier()
					if identifier == nil {
						return
					}
					ensureCollected(node)
					processVariable(ruleCtx, nameNode, identifier.Text, node, opts, ac)
				},

				ast.KindParameter: func(node *ast.Node) {
					paramDecl := node.AsParameterDeclaration()
					if paramDecl == nil {
						return
					}
					// JSDoc function-type names live in comments and are not variables
					// exposed by @typescript-eslint/parser's ESTree scope graph.
					if node.Flags&ast.NodeFlagsJSDoc != 0 {
						return
					}
					// Index-signature keys are property placeholders, not variables in
					// either ESLint scope model.
					if node.Parent != nil && node.Parent.Kind == ast.KindIndexSignature {
						return
					}

					// ESLint skips setter arguments because setters require exactly one
					// parameter even when the body does not read it.
					if node.Parent != nil && node.Parent.Kind == ast.KindSetAccessor {
						return
					}

					if nameNode := paramDecl.Name(); nameNode != nil {
						if nameNode.Kind == ast.KindThisKeyword {
							ensureCollected(node)
							processVariable(ruleCtx, nameNode, "this", node, opts, ac)
							return
						}
						processBindingName(nameNode, node)
					}
				},

				// Note: catch clause variables are processed by KindVariableDeclaration above,
				// since CatchClause.VariableDeclaration is a VariableDeclaration node.
				// isCaughtErrorNode() detects them by checking for a CatchClause ancestor.
				ast.KindImportSpecifier: func(node *ast.Node) {
					importSpec := node.AsImportSpecifier()
					if importSpec == nil {
						return
					}
					nameNode := importSpec.Name()
					if nameNode == nil || !ast.IsIdentifier(nameNode) {
						return
					}
					identifier := nameNode.AsIdentifier()
					if identifier == nil {
						return
					}
					ensureCollected(node)
					processVariable(ruleCtx, nameNode, identifier.Text, node, opts, ac)
				},

				ast.KindImportClause: func(node *ast.Node) {
					// Default import: `import Foo from './foo'`
					importClause := node.AsImportClause()
					if importClause == nil {
						return
					}
					nameNode := importClause.Name()
					if nameNode == nil || !ast.IsIdentifier(nameNode) {
						return
					}
					identifier := nameNode.AsIdentifier()
					if identifier == nil {
						return
					}
					ensureCollected(node)
					processVariable(ruleCtx, nameNode, identifier.Text, node, opts, ac)
				},

				ast.KindNamespaceImport: func(node *ast.Node) {
					// Namespace import: `import * as ns from './foo'`
					nsImport := node.AsNamespaceImport()
					if nsImport == nil {
						return
					}
					nameNode := nsImport.Name()
					if nameNode == nil || !ast.IsIdentifier(nameNode) {
						return
					}
					identifier := nameNode.AsIdentifier()
					if identifier == nil {
						return
					}
					ensureCollected(node)
					processVariable(ruleCtx, nameNode, identifier.Text, node, opts, ac)
				},

				ast.KindImportEqualsDeclaration: func(node *ast.Node) {
					// `import X = require('foo')` or `import X = Namespace.Y`
					importEquals := node.AsImportEqualsDeclaration()
					if importEquals == nil {
						return
					}
					nameNode := importEquals.Name()
					if nameNode == nil || !ast.IsIdentifier(nameNode) {
						return
					}
					identifier := nameNode.AsIdentifier()
					if identifier == nil {
						return
					}
					ensureCollected(node)
					processVariable(ruleCtx, nameNode, identifier.Text, node, opts, ac)
				},

				ast.KindTypeParameter: func(node *ast.Node) {
					// JSDoc @template names are comment metadata, not ESTree variables.
					if node.Flags&ast.NodeFlagsJSDoc != 0 {
						return
					}
					// tsgo also uses KindTypeParameter for `infer T` and mapped-type
					// `[P in K]` bindings; ESLint core checks those parser-created variables.
					typeParam := node.AsTypeParameterDeclaration()
					if typeParam == nil {
						return
					}
					nameNode := typeParam.Name()
					if nameNode == nil || !ast.IsIdentifier(nameNode) {
						return
					}
					identifier := nameNode.AsIdentifier()
					if identifier == nil {
						return
					}
					ensureCollected(node)
					processVariable(ruleCtx, nameNode, identifier.Text, node, opts, ac)
				},

				ast.KindEnumMember: func(node *ast.Node) {
					member := node.AsEnumMember()
					if member == nil || member.Name() == nil || !ast.IsIdentifier(member.Name()) {
						return
					}
					nameNode := member.Name()
					ensureCollected(node)
					processVariable(ruleCtx, nameNode, nameNode.Text(), node, opts, ac)
				},
			}

			if len(globalRefsByName) > 0 {
				ensureCollected(ruleCtx.SourceFile.AsNode())
				for _, inlineGlobal := range inlineGlobals {
					if !inlineGlobal.Access.IsDeclared() || len(inlineGlobal.NameRanges) == 0 {
						continue
					}
					if hasInlineGlobalUse(ruleCtx.SourceFile, ruleCtx.Refs, inlineGlobal.Name, ac.globalRefsByName[inlineGlobal.Name]) {
						continue
					}
					reporter.reportRange(
						inlineGlobal.NameRanges[0],
						buildUnusedVarMessage(inlineGlobal.Name, false, ""),
					)
				}
			}

			if ruleCtx.SourceFile.EndOfFileToken == nil {
				reporter.flush(ac)
			} else {
				listeners[rule.ListenerOnExit(ast.KindEndOfFile)] = func(*ast.Node) {
					reporter.flush(ac)
				}
			}

			return listeners
		},
	}
}

// NoUnusedVarsRule implements ESLint core's no-unused-vars rule.
var NoUnusedVarsRule = newRule()
