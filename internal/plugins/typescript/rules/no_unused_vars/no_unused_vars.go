package no_unused_vars

import (
	_ "embed"
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

//go:embed no_unused_vars.schema.json
var schemaJSON []byte

type EnableAutofixRemoval struct {
	Imports bool `json:"imports"`
}

type variableType uint8

const (
	variableTypeVariable variableType = iota
	variableTypeArrayDestructure
	variableTypeCatchClause
	variableTypeParameter
)

type Config struct {
	Vars                           string               `json:"vars"`
	VarsIgnorePattern              string               `json:"varsIgnorePattern"`
	Args                           string               `json:"args"`
	ArgsIgnorePattern              string               `json:"argsIgnorePattern"`
	CaughtErrors                   string               `json:"caughtErrors"`
	CaughtErrorsIgnorePattern      string               `json:"caughtErrorsIgnorePattern"`
	DestructuredArrayIgnorePattern string               `json:"destructuredArrayIgnorePattern"`
	IgnoreRestSiblings             bool                 `json:"ignoreRestSiblings"`
	IgnoreClassWithStaticInitBlock bool                 `json:"ignoreClassWithStaticInitBlock"`
	IgnoreUsingDeclarations        bool                 `json:"ignoreUsingDeclarations"`
	ReportUsedIgnorePattern        bool                 `json:"reportUsedIgnorePattern"`
	EnableAutofixRemoval           EnableAutofixRemoval `json:"enableAutofixRemoval"`

	varsIgnoreRe              *esregexp.RegExp
	argsIgnoreRe              *esregexp.RegExp
	caughtErrorsIgnoreRe      *esregexp.RegExp
	destructuredArrayIgnoreRe *esregexp.RegExp
}

// Config is rebuilt for every linted file. Reuse compiled patterns across
// files, but cap the cache for long-lived LSP processes and evict in FIFO
// order so a burst of one-off configurations cannot disable future caching.
const maxCachedPatterns = 64

var patternCache = struct {
	sync.RWMutex
	entries map[string]*esregexp.RegExp
	order   []string
}{
	entries: make(map[string]*esregexp.RegExp),
	order:   make([]string, 0, maxCachedPatterns),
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

	// The first option is either the broad `vars` setting as a bare string or a
	// full options object.
	switch first := options[0].(type) {
	case string:
		config.Vars = first
	case map[string]interface{}:
		parseOptionsFromMap(first, &config)
	}

	return compilePatterns(config)
}

func parseOptionsFromMap(optsMap map[string]interface{}, config *Config) {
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
	if val, ok := optsMap["enableAutofixRemoval"].(map[string]interface{}); ok {
		if imports, ok := val["imports"].(bool); ok {
			config.EnableAutofixRemoval.Imports = imports
		}
	}
}

func compilePatterns(config Config) Config {
	config.varsIgnoreRe = cachedPattern(config.VarsIgnorePattern)
	config.argsIgnoreRe = cachedPattern(config.ArgsIgnorePattern)
	config.caughtErrorsIgnoreRe = cachedPattern(config.CaughtErrorsIgnorePattern)
	config.destructuredArrayIgnoreRe = cachedPattern(config.DestructuredArrayIgnorePattern)
	return config
}

func cachedPattern(pattern string) *esregexp.RegExp {
	if pattern == "" {
		return nil
	}
	patternCache.RLock()
	cached, ok := patternCache.entries[pattern]
	patternCache.RUnlock()
	if ok {
		return cached
	}
	re, _ := esregexp.Compile(pattern, "u")
	patternCache.Lock()
	if cached, ok := patternCache.entries[pattern]; ok {
		patternCache.Unlock()
		return cached
	}
	if len(patternCache.order) == maxCachedPatterns {
		delete(patternCache.entries, patternCache.order[0])
		copy(patternCache.order, patternCache.order[1:])
		patternCache.order[len(patternCache.order)-1] = pattern
	} else {
		patternCache.order = append(patternCache.order, pattern)
	}
	patternCache.entries[pattern] = re
	patternCache.Unlock()
	return re
}

// isTypeOnlyReference mirrors typescript-eslint's narrow type-only reference
// semantics. A value binding is ignored only when its identifier chain is the
// operand of `typeof` in a type query or names a parameter in a type predicate.
// Other expressions embedded in type declarations (notably computed property
// names) are runtime value references.
func isTypeOnlyReference(node *ast.Node) bool {
	for node != nil && (node.Kind == ast.KindIdentifier || node.Kind == ast.KindQualifiedName) {
		node = node.Parent
	}
	return node != nil && (node.Kind == ast.KindTypeQuery || node.Kind == ast.KindTypePredicate)
}

type assignmentReferenceKind uint8

const (
	assignmentReferenceNone assignmentReferenceKind = iota
	assignmentReferenceWriteOnly
	assignmentReferenceReadWrite
)

// classifyAssignmentReference distinguishes write-only references from
// read/write updates, walking upward through transparent wrappers
// (parentheses, non-null, and type assertions) and destructuring containers
// until it reaches the enclosing assignment, update, or for-in/of target.
func classifyAssignmentReference(node *ast.Node) assignmentReferenceKind {
	if node == nil || node.Parent == nil {
		return assignmentReferenceNone
	}

	current := node
	sawSatisfies := false
	assertionLayers := 0
	for current.Parent != nil {
		parent := current.Parent
		switch parent.Kind {
		case ast.KindParenthesizedExpression:
			current = parent
			continue

		case ast.KindNonNullExpression:
			assertionLayers++
			current = parent
			continue

		case ast.KindAsExpression, ast.KindTypeAssertionExpression:
			if parent.Expression() != current {
				return assignmentReferenceNone
			}
			assertionLayers++
			current = parent
			continue

		case ast.KindSatisfiesExpression:
			if parent.Expression() != current {
				return assignmentReferenceNone
			}
			sawSatisfies = true
			assertionLayers++
			current = parent
			continue

		case ast.KindShorthandPropertyAssignment:
			// Only the shorthand binding name itself can be an assignment
			// target; an identifier in `ObjectAssignmentInitializer`
			// (`({ a = def } = obj)`) is a read of the default expression.
			if parent.Name() != current {
				return assignmentReferenceNone
			}
			sawSatisfies = false
			assertionLayers = 0
			current = parent
			continue

		case ast.KindPropertyAssignment:
			if parent.Initializer() != current {
				return assignmentReferenceNone
			}
			sawSatisfies = false
			assertionLayers = 0
			current = parent
			continue

		case ast.KindArrayLiteralExpression,
			ast.KindObjectLiteralExpression,
			ast.KindSpreadElement,
			ast.KindSpreadAssignment:
			sawSatisfies = false
			assertionLayers = 0
			current = parent
			continue

		case ast.KindBinaryExpression:
			bin := parent.AsBinaryExpression()
			if bin == nil || bin.Left != current || !ast.IsAssignmentOperator(bin.OperatorToken.Kind) {
				return assignmentReferenceNone
			}
			if bin.OperatorToken.Kind == ast.KindEqualsToken {
				if utils.IsDefaultValueInDestructuringAssignment(parent) {
					sawSatisfies = false
					assertionLayers = 0
					current = parent
					continue
				}
				if sawSatisfies || assertionLayers > 1 {
					return assignmentReferenceNone
				}
				return assignmentReferenceWriteOnly
			}
			if ast.IsCompoundAssignment(bin.OperatorToken.Kind) {
				return assignmentReferenceReadWrite
			}
			return assignmentReferenceNone

		case ast.KindPrefixUnaryExpression:
			op := parent.AsPrefixUnaryExpression().Operator
			if op == ast.KindPlusPlusToken || op == ast.KindMinusMinusToken {
				return assignmentReferenceReadWrite
			}
			return assignmentReferenceNone

		case ast.KindPostfixUnaryExpression:
			op := parent.AsPostfixUnaryExpression().Operator
			if op == ast.KindPlusPlusToken || op == ast.KindMinusMinusToken {
				return assignmentReferenceReadWrite
			}
			return assignmentReferenceNone

		case ast.KindForInStatement, ast.KindForOfStatement:
			if parent.Initializer() != current {
				return assignmentReferenceNone
			}
			return assignmentReferenceWriteOnly

		default:
			return assignmentReferenceNone
		}
	}
	return assignmentReferenceNone
}

// isInsideLoop checks whether node is lexically inside a loop construct (for,
// for-in, for-of, while, do-while) without crossing a function boundary first.
// Mirrors ESLint's astUtils.isInLoop.
func isInsideLoop(node *ast.Node) bool {
	for current := node; current != nil && !ast.IsFunctionLike(current); current = current.Parent {
		if ast.IsIterationStatement(current, false) {
			return true
		}
	}
	return false
}

// isUnusedExpression checks if an expression's result is not consumed.
// Walks up through parentheses and comma expressions to find the ultimate
// consumer. Returns true if the expression ends up in an ExpressionStatement
// (result discarded) or as the left operand of a comma (result discarded).
func isUnusedExpression(node *ast.Node) bool {
	current := node
	for current != nil && current.Parent != nil {
		parent := current.Parent
		if ast.IsExpressionStatement(parent) {
			return true
		}
		if parent.Kind == ast.KindParenthesizedExpression {
			current = parent
			continue
		}
		if parent.Kind == ast.KindBinaryExpression {
			bin := parent.AsBinaryExpression()
			if bin != nil && bin.OperatorToken.Kind == ast.KindCommaToken {
				if bin.Left == current {
					return true
				}
				current = parent
				continue
			}
		}
		return false
	}
	return false
}

// isForInOfDeclaration checks if a VariableDeclaration is the initializer of a
// for-in/for-of loop (e.g., `for (var name in obj)`).
func isForInOfDeclaration(node *ast.Node) *ast.Node {
	if node == nil || node.Parent == nil {
		return nil
	}
	declList := node.Parent
	if declList == nil || declList.Kind != ast.KindVariableDeclarationList {
		return nil
	}
	forStmt := declList.Parent
	if forStmt == nil {
		return nil
	}
	if ast.IsForInOrOfStatement(forStmt) {
		return forStmt
	}
	return nil
}

// isDirectArrayDestructuredDef recreates ESTree's `def.name.parent.type ===
// ArrayPattern` test for declaration bindings. tsgo stores defaults and rest
// markers on the BindingElement, so exclude those wrappers explicitly.
func isDirectArrayDestructuredDef(def *scope.Variable) bool {
	if def == nil || def.ID == nil || def.ID.Parent == nil {
		return false
	}
	elem := def.ID.Parent
	if elem.Kind != ast.KindBindingElement || elem.Parent == nil ||
		elem.Parent.Kind != ast.KindArrayBindingPattern {
		return false
	}
	be := elem.AsBindingElement()
	return be != nil && be.DotDotDotToken == nil && be.Initializer == nil &&
		be.Name() == def.ID
}

// hasDirectArrayDestructuredDef mirrors upstream's rule that
// destructuredArrayIgnorePattern applies to a variable's primary definition
// (`defs[0]`) and to any later declaration that emits a write reference (such
// as a redeclared destructuring with an initializer or for-in/of loop, but not
// an ambient `declare var [x]: [T]` redeclaration).
func hasDirectArrayDestructuredDef(lv *logicalVariable) bool {
	for i, def := range lv.defs {
		if isDirectArrayDestructuredDef(def) && (i == 0 || hasInitializerWrite(def)) {
			return true
		}
	}
	return false
}

// hasDirectArrayDestructuredRef checks ESTree's `ref.identifier.parent.type ===
// ArrayPattern` shape across references. Defaults and rest elements have an
// intermediate ESTree node and intentionally do not match.
func hasDirectArrayDestructuredRef(refs []classifiedReference) bool {
	for _, ref := range refs {
		id := ref.ref.Identifier
		if id.Parent != nil && id.Parent.Kind == ast.KindArrayLiteralExpression &&
			utils.IsInDestructuringAssignment(id.Parent) {
			return true
		}
	}
	return false
}

func hasRestSpreadSibling(lv *logicalVariable) bool {
	for _, def := range lv.defs {
		if hasObjectRestSiblingDef(def) {
			return true
		}
	}
	for _, ref := range lv.refs {
		if hasObjectRestSiblingRef(ref.ref.Identifier) {
			return true
		}
	}
	return false
}

func hasObjectRestSiblingDef(def *scope.Variable) bool {
	if def == nil || def.ID == nil || def.ID.Parent == nil {
		return false
	}
	elemNode := def.ID.Parent
	if elemNode.Kind != ast.KindBindingElement || elemNode.Parent == nil ||
		elemNode.Parent.Kind != ast.KindObjectBindingPattern {
		return false
	}
	be := elemNode.AsBindingElement()
	if be == nil || be.DotDotDotToken != nil || be.Initializer != nil || be.Name() != def.ID {
		return false
	}
	pattern := elemNode.Parent.AsBindingPattern()
	if pattern == nil || pattern.Elements == nil || len(pattern.Elements.Nodes) == 0 {
		return false
	}
	last := pattern.Elements.Nodes[len(pattern.Elements.Nodes)-1].AsBindingElement()
	return last != nil && last.DotDotDotToken != nil
}

func hasObjectRestSiblingRef(id *ast.Node) bool {
	if id == nil || id.Parent == nil {
		return false
	}
	prop := id.Parent
	switch prop.Kind {
	case ast.KindShorthandPropertyAssignment:
		spa := prop.AsShorthandPropertyAssignment()
		if spa == nil || spa.Name() != id || spa.ObjectAssignmentInitializer != nil {
			return false
		}
	case ast.KindPropertyAssignment:
		pa := prop.AsPropertyAssignment()
		if pa == nil || pa.Initializer != id {
			return false
		}
	default:
		return false
	}
	obj := prop.Parent
	if obj == nil || obj.Kind != ast.KindObjectLiteralExpression || !utils.IsInDestructuringAssignment(obj) {
		return false
	}
	lit := obj.AsObjectLiteralExpression()
	if lit == nil || lit.Properties == nil || len(lit.Properties.Nodes) == 0 {
		return false
	}
	last := lit.Properties.Nodes[len(lit.Properties.Nodes)-1]
	return last.Kind == ast.KindSpreadAssignment
}

func isUsingDeclaration(def *scope.Variable) bool {
	return def != nil && def.DefNode != nil &&
		(ast.IsVarUsing(def.DefNode) || ast.IsVarAwaitUsing(def.DefNode))
}

func hasStaticInitBlock(classNode *ast.Node) bool {
	if classNode == nil {
		return false
	}
	for _, member := range classNode.Members() {
		if member != nil && member.Kind == ast.KindClassStaticBlockDeclaration {
			return true
		}
	}
	return false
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
	return ignorePatternMessage(description, pattern, used)
}

// ignorePatternMessage appends the RegExp display form directly to the message
// so diagnostics allocate one string instead of separately allocating a
// prefix, `/pattern/u`, and the final additional message. The escaping mirrors
// RegExp.prototype.toString(): literal slashes and line terminators are escaped
// even when the original option was passed to the constructor as a string.
func ignorePatternMessage(description string, source string, used bool) string {
	if !strings.ContainsAny(source, "/\n\r\u2028\u2029") {
		if used {
			return ". Used " + description + " must not match /" + source + "/u"
		}
		return ". Allowed unused " + description + " must match /" + source + "/u"
	}

	var display strings.Builder
	display.Grow(len(description) + len(source) + 38)
	if used {
		display.WriteString(". Used ")
		display.WriteString(description)
		display.WriteString(" must not match ")
	} else {
		display.WriteString(". Allowed unused ")
		display.WriteString(description)
		display.WriteString(" must match ")
	}
	display.WriteByte('/')
	precedingBackslashes := 0
	for _, char := range source {
		switch char {
		case '\\':
			display.WriteByte('\\')
			precedingBackslashes++
			continue
		case '/':
			if precedingBackslashes%2 == 0 {
				display.WriteByte('\\')
			}
			display.WriteByte('/')
		case '\n':
			display.WriteString(`\n`)
		case '\r':
			display.WriteString(`\r`)
		case '\u2028':
			display.WriteString(`\u2028`)
		case '\u2029':
			display.WriteString(`\u2029`)
		default:
			display.WriteRune(char)
		}
		precedingBackslashes = 0
	}
	display.WriteString("/u")
	return display.String()
}

func defVariableType(def *scope.Variable, opts *Config) variableType {
	if opts.DestructuredArrayIgnorePattern != "" && isDirectArrayDestructuredDef(def) {
		return variableTypeArrayDestructure
	}
	switch def.Kind {
	case scope.DefCatch:
		return variableTypeCatchClause
	case scope.DefParameter:
		return variableTypeParameter
	default:
		return variableTypeVariable
	}
}

func buildUnusedVarMessage(varName string, hasAssignment bool, additional string) rule.RuleMessage {
	action := "defined"
	if hasAssignment {
		action = "assigned a value"
	}
	return rule.RuleMessage{
		Id:          "unusedVar",
		Description: "'" + varName + "' is " + action + " but never used" + additional + ".",
		Data: map[string]string{
			"varName":    varName,
			"action":     action,
			"additional": additional,
		},
	}
}

func buildUsedOnlyAsTypeMessage(varName string, hasAssignment bool, additional string) rule.RuleMessage {
	action := "defined"
	if hasAssignment {
		action = "assigned a value"
	}
	return rule.RuleMessage{
		Id:          "usedOnlyAsType",
		Description: "'" + varName + "' is " + action + " but only used as a type" + additional + ".",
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
		Description: "'" + varName + "' is marked as ignored but is used" + additional + ".",
		Data: map[string]string{
			"varName":    varName,
			"additional": additional,
		},
	}
}

func buildRemoveUnusedImportMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "removeUnusedImportDeclaration",
		Description: "Remove unused import declaration.",
	}
}

func buildRemoveUnusedVarMessage(varName string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "removeUnusedVar",
		Description: "Remove unused variable \"" + varName + "\".",
	}
}

func importBindingNode(def *scope.Variable) *ast.Node {
	if def == nil || def.Kind != scope.DefImport || def.ID == nil {
		return nil
	}
	return def.ID.Parent
}

// getImportRemoveFix generates a fix that removes an unused import binding.
// It handles four import kinds: ImportSpecifier, ImportClause (default import),
// NamespaceImport, and ImportEqualsDeclaration.
func getImportRemoveFix(ctx rule.RuleContext, definition *ast.Node, unusedCountByClause map[*ast.ImportClause]int) (fixes []rule.RuleFix, suggestionMsg rule.RuleMessage) {
	if definition == nil {
		return nil, rule.RuleMessage{}
	}
	file := ctx.SourceFile
	switch definition.Kind {
	case ast.KindImportEqualsDeclaration:
		return []rule.RuleFix{removeImportLine(file, definition)}, buildRemoveUnusedImportMessage()

	case ast.KindNamespaceImport:
		importDecl := ast.FindAncestorKind(definition, ast.KindImportDeclaration)
		if importDecl != nil {
			return []rule.RuleFix{removeImportLine(file, importDecl)}, buildRemoveUnusedImportMessage()
		}

	case ast.KindImportClause:
		importDecl := ast.FindAncestorKind(definition, ast.KindImportDeclaration)
		if importDecl == nil {
			break
		}
		clause := definition.AsImportClause()
		if clause == nil {
			break
		}
		if clause.NamedBindings == nil || allImportSpecifiersUnused(clause, unusedCountByClause) {
			return []rule.RuleFix{removeImportLine(file, importDecl)}, buildRemoveUnusedImportMessage()
		}
		nameNode := clause.Name()
		if nameNode == nil {
			break
		}
		commaEnd := findCommaAfter(file, nameNode.End())
		if commaEnd > 0 {
			return []rule.RuleFix{rule.RuleFixRemoveRange(nameNode.Loc.WithEnd(commaEnd))}, buildRemoveUnusedVarMessage(nameNode.AsIdentifier().Text)
		}

	case ast.KindImportSpecifier:
		importDecl := ast.FindAncestorKind(definition, ast.KindImportDeclaration)
		if importDecl == nil {
			break
		}
		clause := importDecl.AsImportDeclaration().ImportClause
		if clause == nil {
			break
		}
		importClause := clause.AsImportClause()
		if importClause == nil {
			break
		}
		if allImportSpecifiersUnused(importClause, unusedCountByClause) {
			return []rule.RuleFix{removeImportLine(file, importDecl)}, buildRemoveUnusedImportMessage()
		}
		return []rule.RuleFix{removeSpecifierWithComma(file, definition)}, buildRemoveUnusedVarMessage(definition.AsImportSpecifier().Name().AsIdentifier().Text)
	}
	return nil, rule.RuleMessage{}
}

func reportUnusedImport(
	ctx rule.RuleContext,
	reportNode *ast.Node,
	definition *ast.Node,
	message rule.RuleMessage,
	autofix bool,
	unusedCountByClause map[*ast.ImportClause]int,
) {
	// Deferred builders execute synchronously when their artifact category is
	// requested, so they observe the same incremental unusedCountByClause state
	// as the eager path.
	if autofix {
		ctx.ReportNodeWithDeferredFixes(reportNode, message, func() []rule.RuleFix {
			fixes, _ := getImportRemoveFix(ctx, definition, unusedCountByClause)
			return fixes
		})
		return
	}

	ctx.ReportNodeWithDeferredSuggestions(reportNode, message, func() []rule.RuleSuggestion {
		fixes, suggestionMessage := getImportRemoveFix(ctx, definition, unusedCountByClause)
		if len(fixes) == 0 {
			return nil
		}
		return []rule.RuleSuggestion{{
			Message:  suggestionMessage,
			FixesArr: fixes,
		}}
	})
}

func importClauseOfBinding(definition *ast.Node) *ast.ImportClause {
	if definition == nil {
		return nil
	}
	switch definition.Kind {
	case ast.KindImportClause:
		return definition.AsImportClause()
	case ast.KindNamespaceImport:
		if definition.Parent != nil && definition.Parent.Kind == ast.KindImportClause {
			return definition.Parent.AsImportClause()
		}
	case ast.KindImportSpecifier:
		if definition.Parent != nil && definition.Parent.Parent != nil &&
			definition.Parent.Parent.Kind == ast.KindImportClause {
			return definition.Parent.Parent.AsImportClause()
		}
	}
	return nil
}

func importClauseBindingCount(clause *ast.ImportClause) int {
	total := 0
	if clause.Name() != nil {
		total++
	}
	if clause.NamedBindings != nil {
		nb := clause.NamedBindings
		switch nb.Kind {
		case ast.KindNamespaceImport:
			total++
		case ast.KindNamedImports:
			if namedImports := nb.AsNamedImports(); namedImports != nil && namedImports.Elements != nil {
				total += len(namedImports.Elements.Nodes)
			}
		}
	}
	return total
}

func allImportSpecifiersUnused(clause *ast.ImportClause, unusedCountByClause map[*ast.ImportClause]int) bool {
	return unusedCountByClause[clause] >= importClauseBindingCount(clause)
}

func removeImportLine(file *ast.SourceFile, node *ast.Node) rule.RuleFix {
	text := file.Text()
	start := node.Pos()
	end := node.End()
	if end < len(text) && text[end] == '\n' {
		end++
	} else if end+1 < len(text) && text[end] == '\r' && text[end+1] == '\n' {
		end += 2
	}
	return rule.RuleFixRemoveRange(node.Loc.WithPos(start).WithEnd(end))
}

func findCommaAfter(file *ast.SourceFile, pos int) int {
	text := file.Text()
	for i := pos; i < len(text); i++ {
		ch := text[i]
		if ch == ',' {
			return i + 1
		}
		if ch != ' ' && ch != '\t' {
			break
		}
	}
	return -1
}

func removeSpecifierWithComma(file *ast.SourceFile, specNode *ast.Node) rule.RuleFix {
	text := file.Text()
	start := specNode.Pos()
	end := specNode.End()

	textStart := start
	for textStart < end && (text[textStart] == ' ' || text[textStart] == '\t' || text[textStart] == '\n' || text[textStart] == '\r') {
		textStart++
	}

	leadingComma := -1
	for i := start - 1; i >= 0; i-- {
		ch := text[i]
		if ch == ',' {
			leadingComma = i
			break
		}
		if ch != ' ' && ch != '\t' && ch != '\n' && ch != '\r' {
			break
		}
	}
	if leadingComma >= 0 {
		return rule.RuleFixRemoveRange(specNode.Loc.WithPos(leadingComma).WithEnd(end))
	}
	trailingEnd := findCommaAfter(file, end)
	if trailingEnd > 0 {
		for trailingEnd < len(text) && (text[trailingEnd] == ' ' || text[trailingEnd] == '\t') {
			trailingEnd++
		}
		return rule.RuleFixRemoveRange(specNode.Loc.WithPos(textStart).WithEnd(trailingEnd))
	}
	return rule.RuleFixRemoveRange(specNode.Loc.WithPos(textStart).WithEnd(end))
}

func hasNonGlobalProgramScope(ctx rule.RuleContext) bool {
	if ctx.Refs != nil {
		return ctx.Refs.HasNonGlobalProgramScope()
	}
	sourceType := ctx.LanguageOptions.EffectiveSourceType()
	if sourceType == "module" {
		return true
	}
	if sourceType == "commonjs" && ctx.SourceFile != nil && ast.IsInJSFile(ctx.SourceFile.AsNode()) {
		return true
	}
	return sourceType != "script" && ctx.SourceFile != nil && ast.IsExternalModule(ctx.SourceFile)
}

func reportNodeForVariable(lv *logicalVariable) *ast.Node {
	varScope := lv.scope.VariableScope()
	var lastWrite *ast.Node

	for _, def := range lv.defs {
		if def.ID != nil && hasInitializerWrite(def) {
			if lastWrite == nil || def.ID.Pos() >= lastWrite.Pos() {
				lastWrite = def.ID
			}
		}
	}
	for _, ref := range lv.refs {
		if ref.isWrite && ref.ref.From.VariableScope() == varScope {
			if lastWrite == nil || ref.ref.Identifier.Pos() >= lastWrite.Pos() {
				lastWrite = ref.ref.Identifier
			}
		}
	}
	if lastWrite != nil {
		return lastWrite
	}
	for _, def := range lv.defs {
		if def.ID != nil {
			return def.ID
		}
	}
	return nil
}

func hasTypeOnlyReference(lv *logicalVariable) bool {
	for _, ref := range lv.refs {
		if isTypeOnlyReference(ref.ref.Identifier) {
			return true
		}
	}
	return false
}

func hasImportDefinition(lv *logicalVariable) bool {
	for _, def := range lv.defs {
		if def.Kind == scope.DefImport {
			return true
		}
	}
	return false
}

func analyzeSourceFile(ctx rule.RuleContext, opts *Config) {
	if ctx.SourceFile == nil {
		return
	}

	manager := scopeanalysis.Get(ctx, scope.Options{CollectReferences: true})
	hasNonGlobalScope := hasNonGlobalProgramScope(ctx)
	inlineGlobals := ctx.Globals.InlineDeclarations()
	trackInlineGlobals := len(inlineGlobals) > 0

	collected := collectFileVariables(ctx, manager, hasNonGlobalScope, inlineGlobals, trackInlineGlobals)
	var unusedCountByClause map[*ast.ImportClause]int

	var (
		libGlobalsLoaded bool
		libGlobals       rule.DefaultLibraryTypeGlobals
	)
	isImplicitLibName := func(name string) bool {
		if name == "const" {
			return false
		}
		if !libGlobalsLoaded {
			libGlobals = rule.DefaultLibraryTypeGlobalsFor(ctx.Program())
			libGlobalsLoaded = true
		}
		return libGlobals.Has(name)
	}

	for i := range collected.allVars {
		lv := &collected.allVars[i]
		if len(lv.defs) == 0 {
			continue
		}
		if !opts.ReportUsedIgnorePattern && lv.eslintUsed {
			continue
		}
		if !hasNonGlobalScope && lv.scope == manager.Global && isImplicitLibName(lv.name) {
			continue
		}

		// Mirror upstream: skip global-scope variables under vars: "local"
		// before pattern checks and reportUsedIgnorePattern.
		if lv.scope == manager.Global && !hasNonGlobalScope && opts.Vars == "local" {
			continue
		}

		used := isVariableUsed(lv)
		if used && !opts.ReportUsedIgnorePattern {
			continue
		}

		def := lv.defs[0]

		// destructuredArrayIgnorePattern is evaluated before category-specific
		// ignore patterns, matching upstream's priority and message wording.
		if opts.destructuredArrayIgnoreRe != nil &&
			opts.destructuredArrayIgnoreRe.TestOrTimeout(lv.name) &&
			(hasDirectArrayDestructuredDef(lv) || hasDirectArrayDestructuredRef(lv.refs)) {
			if opts.ReportUsedIgnorePattern && used {
				reportNode := reportNodeForVariable(lv)
				if reportNode != nil {
					additional := ignorePatternAdditional(variableTypeArrayDestructure, opts, true)
					ctx.ReportNode(reportNode, buildUsedIgnoredVarMessage(lv.name, additional))
				}
			}
			continue
		}

		if (def.Kind == scope.DefClassName || def.Kind == scope.DefClassInnerName) &&
			opts.IgnoreClassWithStaticInitBlock &&
			hasStaticInitBlock(def.DefNode) {
			continue
		}

		switch def.Kind {
		case scope.DefCatch:
			if opts.CaughtErrors == "none" {
				continue
			}
			if opts.caughtErrorsIgnoreRe != nil && opts.caughtErrorsIgnoreRe.TestOrTimeout(lv.name) {
				if opts.ReportUsedIgnorePattern && used {
					reportNode := reportNodeForVariable(lv)
					if reportNode != nil {
						additional := ignorePatternAdditional(variableTypeCatchClause, opts, true)
						ctx.ReportNode(reportNode, buildUsedIgnoredVarMessage(lv.name, additional))
					}
				}
				continue
			}

		case scope.DefParameter:
			if opts.Args == "none" {
				continue
			}
			if opts.argsIgnoreRe != nil && opts.argsIgnoreRe.TestOrTimeout(lv.name) {
				if opts.ReportUsedIgnorePattern && used {
					reportNode := reportNodeForVariable(lv)
					if reportNode != nil {
						additional := ignorePatternAdditional(variableTypeParameter, opts, true)
						ctx.ReportNode(reportNode, buildUsedIgnoredVarMessage(lv.name, additional))
					}
				}
				continue
			}
			if !used && opts.Args == "after-used" &&
				isDirectFunctionParameter(def) &&
				!isAfterLastUsedArg(lv, collected) {
				continue
			}

		default:
			if opts.varsIgnoreRe != nil && opts.varsIgnoreRe.TestOrTimeout(lv.name) {
				if opts.ReportUsedIgnorePattern && used && def.Kind != scope.DefEnumMember {
					reportNode := reportNodeForVariable(lv)
					if reportNode != nil {
						additional := ignorePatternAdditional(variableTypeVariable, opts, true)
						ctx.ReportNode(reportNode, buildUsedIgnoredVarMessage(lv.name, additional))
					}
				}
				continue
			}
		}

		if def.Kind == scope.DefVariable && opts.IgnoreUsingDeclarations && isUsingDeclaration(def) {
			continue
		}
		if opts.IgnoreRestSiblings && hasRestSpreadSibling(lv) {
			continue
		}
		if used {
			continue
		}

		usedOnlyAsType := hasTypeOnlyReference(lv)
		if usedOnlyAsType && hasImportDefinition(lv) {
			continue
		}

		reportNode := reportNodeForVariable(lv)
		if reportNode == nil {
			continue
		}
		assigned := hasAnyWrite(lv)
		additional := ignorePatternAdditional(defVariableType(def, opts), opts, false)

		if usedOnlyAsType {
			ctx.ReportNode(reportNode, buildUsedOnlyAsTypeMessage(lv.name, assigned, additional))
			continue
		}

		msg := buildUnusedVarMessage(lv.name, assigned, additional)
		if len(lv.defs) == 1 && def.Kind == scope.DefImport {
			if importNode := importBindingNode(def); importNode != nil {
				if clause := importClauseOfBinding(importNode); clause != nil {
					if unusedCountByClause == nil {
						unusedCountByClause = make(map[*ast.ImportClause]int)
					}
					unusedCountByClause[clause]++
				}
				// When an unseen tsconfig may name the JSX factory, offer the
				// removal as a suggestion rather than an autofix; type-only
				// imports can never provide that runtime value.
				autofix := opts.EnableAutofixRemoval.Imports &&
					(!collected.jsxFactoryUnknown || ast.IsPartOfTypeOnlyImportOrExportDeclaration(importNode))
				reportUnusedImport(
					ctx,
					reportNode,
					importNode,
					msg,
					autofix,
					unusedCountByClause,
				)
				continue
			}
		}
		ctx.ReportNode(reportNode, msg)
	}

	// TypeScript `this` pseudo-parameters are excluded from scope.Manager so
	// other rules never treat them as bindings. Only report them when the user
	// explicitly asks for reportUsedIgnorePattern matching `"this"`.
	if opts.ReportUsedIgnorePattern && opts.Args != "none" &&
		opts.argsIgnoreRe != nil && opts.argsIgnoreRe.TestOrTimeout("this") {
		additional := ignorePatternAdditional(variableTypeParameter, opts, true)
		msg := buildUsedIgnoredVarMessage("this", additional)
		for _, s := range manager.Scopes {
			if (s.Kind != scope.KindFunction && s.Kind != scope.KindFunctionType) || s.Block == nil {
				continue
			}
			for _, param := range s.Block.Parameters() {
				if param == nil {
					continue
				}
				name := param.Name()
				if name != nil && (name.Kind == ast.KindThisKeyword || (ast.IsIdentifier(name) && name.Text() == "this")) {
					ctx.ReportNode(name, msg)
				}
			}
		}
	}

	// Report unused explicit `/* global name */` directive declarations.
	// Upstream checks `defs.length === 0` before `vars: "local"` and pattern
	// filters, while `/* exported name */` and implicit TypeScript lib globals
	// still skip global-scope entries. In script mode, a top-level declaration
	// in the file shares the global scope with the comment so it is already
	// handled above.
	if trackInlineGlobals {
		var globalVarScope *scope.Scope
		if !hasNonGlobalScope {
			globalVarScope = manager.Global
		}
		for _, inlineGlobal := range inlineGlobals {
			if !inlineGlobal.Access.IsDeclared() || len(inlineGlobal.NameRanges) == 0 {
				continue
			}
			if ctx.Exported.Has(inlineGlobal.Name) ||
				collected.usedInlineGlobals[inlineGlobal.Name] ||
				isImplicitLibName(inlineGlobal.Name) {
				continue
			}
			if !hasNonGlobalScope && manager.Global.ByName[inlineGlobal.Name] != nil {
				continue
			}
			if hasInlineGlobalReadUse(collected.unresolvedByName[inlineGlobal.Name], globalVarScope) {
				continue
			}
			ctx.ReportRange(inlineGlobal.NameRanges[0], buildUnusedVarMessage(inlineGlobal.Name, false, ""))
		}
	}
}

var NoUnusedVarsRule = rule.CreateRule(rule.Rule{
	Name:   "no-unused-vars",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)
		analyzeSourceFile(ctx, &opts)
		return rule.RuleListeners{}
	},
})
