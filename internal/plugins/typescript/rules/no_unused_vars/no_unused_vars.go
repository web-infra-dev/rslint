package no_unused_vars

import (
	_ "embed"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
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

		case ast.KindAsExpression:
			if parent.Expression() != current {
				return assignmentReferenceNone
			}
			if !utils.IsJSDocTypeCastWrapper(parent) {
				assertionLayers++
			}
			current = parent
			continue

		case ast.KindTypeAssertionExpression:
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
			if !utils.IsJSDocTypeCastWrapper(parent) {
				sawSatisfies = true
				assertionLayers++
			}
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
		if parent.Kind == ast.KindParenthesizedExpression ||
			((parent.Kind == ast.KindAsExpression || parent.Kind == ast.KindSatisfiesExpression) &&
				utils.IsJSDocTypeCastWrapper(parent)) {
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
		if !ref.isWrite {
			continue
		}
		parent := utils.ESTreeParent(ref.ref.Identifier)
		if parent != nil && parent.Kind == ast.KindArrayLiteralExpression &&
			utils.IsInDestructuringAssignment(parent) {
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
		if ref.isWrite && hasObjectRestSiblingRef(ref.ref.Identifier) {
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
	if id == nil {
		return false
	}
	prop := utils.ESTreeParent(id)
	if prop == nil {
		return false
	}
	switch prop.Kind {
	case ast.KindShorthandPropertyAssignment:
		spa := prop.AsShorthandPropertyAssignment()
		if spa == nil || spa.Name() != id || spa.ObjectAssignmentInitializer != nil {
			return false
		}
	case ast.KindPropertyAssignment:
		pa := prop.AsPropertyAssignment()
		if pa == nil || utils.ESTreeRuntimeExpression(pa.Initializer) != id {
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

// importRemovals records the import bindings reported with a removal fix so
// far, mirroring typescript-eslint's reportedUnusedVariables. A binding whose
// removal is withheld stays out of it, so other bindings' fixes never expand
// to the declaration that still needs it. namedCounts tracks removed
// specifiers per `{ ... }` list, so each fix decides in constant time.
type importRemovals struct {
	bindings    map[*ast.Node]struct{}
	namedCounts map[*ast.Node]int
}

func (r *importRemovals) add(binding *ast.Node) {
	if r.bindings == nil {
		r.bindings = make(map[*ast.Node]struct{})
		r.namedCounts = make(map[*ast.Node]int)
	}
	if _, exists := r.bindings[binding]; exists {
		return
	}
	r.bindings[binding] = struct{}{}
	if binding.Kind == ast.KindImportSpecifier {
		r.namedCounts[binding.Parent]++
	}
}

func (r *importRemovals) remove(binding *ast.Node) {
	if _, exists := r.bindings[binding]; !exists {
		return
	}
	delete(r.bindings, binding)
	if binding.Kind == ast.KindImportSpecifier {
		r.namedCounts[binding.Parent]--
	}
}

func (r *importRemovals) removes(binding *ast.Node, self *ast.Node) bool {
	if binding == self {
		return true
	}
	_, ok := r.bindings[binding]
	return ok
}

// removesNamedBindings reports whether every binding after the default import
// (`* as ns` or each `{ ... }` specifier) is removed, counting self.
func (r *importRemovals) removesNamedBindings(namedBindings *ast.Node, self *ast.Node) bool {
	if namedBindings == nil {
		return true
	}
	if namedBindings.Kind == ast.KindNamespaceImport {
		return r.removes(namedBindings, self)
	}
	removed := r.namedCounts[namedBindings]
	if self.Parent == namedBindings {
		if _, counted := r.bindings[self]; !counted {
			removed++
		}
	}
	return removed == len(namedBindings.Elements())
}

// getImportRemoveFix mirrors typescript-eslint's import fixer for an unused
// binding: remove the whole declaration once all of its bindings are removed,
// otherwise only the binding and its separating comma.
func getImportRemoveFix(ctx rule.RuleContext, binding *ast.Node, removals *importRemovals) ([]rule.RuleFix, rule.RuleMessage) {
	file := ctx.SourceFile
	if binding.Kind == ast.KindImportEqualsDeclaration {
		return []rule.RuleFix{removeNodeWithTrailingNewline(file, binding)}, buildRemoveUnusedImportMessage()
	}
	importDecl := ast.FindAncestorKind(binding, ast.KindImportDeclaration)
	if importDecl == nil || importDecl.AsImportDeclaration().ImportClause == nil {
		return nil, rule.RuleMessage{}
	}
	clause := importDecl.AsImportDeclaration().ImportClause
	namedBindings := clause.AsImportClause().NamedBindings
	keepsDefault := clause.Name() != nil && !removals.removes(clause, binding)
	if !keepsDefault && removals.removesNamedBindings(namedBindings, binding) {
		return []rule.RuleFix{removeNodeWithTrailingNewline(file, importDecl)}, buildRemoveUnusedImportMessage()
	}

	// Each comma is located by scanning forward from the end of the node that
	// precedes it, so a fix never indexes tokens outside the declaration.
	var start, end int
	var ok bool
	switch {
	case binding.Kind == ast.KindImportClause:
		// `import Unused, { Used } from 'm'`: remove `Unused,`.
		start, end, ok = rangeWithComma(file, utils.TrimNodeTextRange(file, binding.Name()), binding.Name().End())
	case keepsDefault && removals.removesNamedBindings(namedBindings, binding):
		// `import Used, { Unused } from 'm'` or `import Used, * as Unused from 'm'`:
		// remove `, { Unused }`.
		start, end, ok = rangeWithComma(file, utils.TrimNodeTextRange(file, namedBindings), clause.Name().End())
	case binding.Kind == ast.KindImportSpecifier:
		// Prefer the leading comma (`{ Used, Unused }`), falling back to the
		// trailing one for the first specifier (`{ Unused, Used }`).
		specifierRange := utils.TrimNodeTextRange(file, binding)
		specifiers := namedBindings.Elements()
		if index := sort.Search(len(specifiers), func(i int) bool { return specifiers[i].Pos() >= binding.Pos() }); index > 0 {
			start, end, ok = rangeWithComma(file, specifierRange, specifiers[index-1].End())
		} else if start, end, ok = rangeWithComma(file, specifierRange, binding.End()); ok {
			// Also drop the whitespace before the next specifier, leaving
			// `{ Used }` rather than upstream's `{  Used }`.
			end = ecmascript.SkipLeadingWhitespace(file.Text(), end, len(file.Text()))
		}
	}
	if !ok {
		return nil, rule.RuleMessage{}
	}
	return []rule.RuleFix{rule.RuleFixRemoveRange(core.NewTextRange(start, end))},
		buildRemoveUnusedVarMessage(binding.Name().Text())
}

// rangeWithComma extends nodeRange over the comma token that starts the first
// token at or after commaSearch, reporting false when that token is not a comma.
func rangeWithComma(file *ast.SourceFile, nodeRange core.TextRange, commaSearch int) (int, int, bool) {
	comma, ok := utils.TokenAtOrAfter(file, commaSearch)
	if !ok || comma.Kind != ast.KindCommaToken {
		return 0, 0, false
	}
	return min(nodeRange.Pos(), comma.Start), max(nodeRange.End(), comma.End), true
}

// commentDirectiveIndex lazily indexes a file's `@ts-expect-error` and
// `@ts-ignore` directives so import autofix checks run in O(log D) per binding
// and do zero work when fixes are disabled or not requested.
type commentDirectiveIndex struct {
	initialized    bool
	lineStarts     []core.TextPos
	directives     []ast.CommentDirective // sorted by Loc.Pos()
	protectedLines []int                  // sorted unique target lines of @ts-expect-error / @ts-ignore
}

func (idx *commentDirectiveIndex) ensure(file *ast.SourceFile) {
	if idx.initialized {
		return
	}
	idx.initialized = true
	if file == nil || len(file.CommentDirectives) == 0 {
		return
	}
	idx.lineStarts = scanner.GetECMALineStarts(file)
	idx.directives = slices.Clone(file.CommentDirectives)
	slices.SortFunc(idx.directives, func(a, b ast.CommentDirective) int {
		return a.Loc.Pos() - b.Loc.Pos()
	})
	text := file.Text()
	// Mirror tsgo's getDiagnosticsWithPrecedingDirectives: a directive on line L
	// targets the first line after L that is neither blank nor a `//` comment.
	// Advancing `target` monotonically keeps initialization O(lines) even when
	// many directives sit in consecutive comment blocks.
	target := 0
	for _, directive := range idx.directives {
		if directive.Kind != ast.CommentDirectiveKindExpectError &&
			directive.Kind != ast.CommentDirectiveKindIgnore {
			continue
		}
		directiveLine := scanner.ComputeLineOfPosition(idx.lineStarts, directive.Loc.Pos())
		if target <= directiveLine {
			target = directiveLine + 1
			for target < len(idx.lineStarts) && isDirectiveSkippedLine(text, int(idx.lineStarts[target])) {
				target++
			}
		}
		if target < len(idx.lineStarts) &&
			(len(idx.protectedLines) == 0 || idx.protectedLines[len(idx.protectedLines)-1] != target) {
			idx.protectedLines = append(idx.protectedLines, target)
		}
	}
}

// isDirectiveSkippedLine mirrors tsgo's compiler/program.go isCommentOrBlankLine.
func isDirectiveSkippedLine(text string, pos int) bool {
	for pos < len(text) && (text[pos] == ' ' || text[pos] == '\t') {
		pos++
	}
	return pos == len(text) ||
		text[pos] == '\r' || text[pos] == '\n' ||
		(pos+1 < len(text) && text[pos] == '/' && text[pos+1] == '/')
}

// overlapsRange reports whether deleting textRange would delete a
// `@ts-expect-error` / `@ts-ignore` directive or alter a line protected by one
// (turning `@ts-expect-error` into TS2578, exposing a suppressed error, or
// shifting `@ts-ignore` onto the following statement).
func (idx *commentDirectiveIndex) overlapsRange(file *ast.SourceFile, textRange core.TextRange) bool {
	if file == nil || len(file.CommentDirectives) == 0 || textRange.End() <= textRange.Pos() {
		return false
	}
	idx.ensure(file)
	pos, end := textRange.Pos(), textRange.End()
	if i := sort.Search(len(idx.directives), func(i int) bool {
		return idx.directives[i].Loc.End() > pos
	}); i < len(idx.directives) && idx.directives[i].Loc.Pos() < end {
		return true
	}
	if len(idx.protectedLines) == 0 {
		return false
	}
	startLine := scanner.ComputeLineOfPosition(idx.lineStarts, pos)
	endLine := scanner.ComputeLineOfPosition(idx.lineStarts, end-1)
	i := sort.SearchInts(idx.protectedLines, startLine)
	return i < len(idx.protectedLines) && idx.protectedLines[i] <= endLine
}

// importHeaderProtectedByDirective reports whether a comment directive targets
// the `import` / `import type` / `import defer` header preceding a binding's
// import clause (for example `// @ts-expect-error` above a multiline
// `import type\n  Default, { Named }`).
func importHeaderProtectedByDirective(file *ast.SourceFile, binding *ast.Node, directives *commentDirectiveIndex) bool {
	if file == nil || len(file.CommentDirectives) == 0 {
		return false
	}
	importDecl := ast.FindAncestorKind(binding, ast.KindImportDeclaration)
	if importDecl == nil {
		return false
	}
	declStart := utils.TrimNodeTextRange(file, importDecl).Pos()
	headerEnd := declStart + 1
	if clause := importDecl.AsImportDeclaration().ImportClause; clause != nil {
		if clauseStart := utils.TrimNodeTextRange(file, clause).Pos(); clauseStart > headerEnd {
			headerEnd = clauseStart
		}
	}
	return directives.overlapsRange(file, core.NewTextRange(declStart, headerEnd))
}

// removeNodeWithTrailingNewline mirrors typescript-eslint's helper: remove the
// node's full line(s) when it is the only code on them, otherwise just the
// node. Both ranges start at the node's first token, so leading comments such
// as a `@jsx` pragma stay in place.
func removeNodeWithTrailingNewline(file *ast.SourceFile, node *ast.Node) rule.RuleFix {
	text := file.Text()
	nodeRange := utils.TrimNodeTextRange(file, node)
	lineStarts := scanner.GetECMALineStarts(file)
	lineStart := int(lineStarts[scanner.ComputeLineOfPosition(lineStarts, nodeRange.Pos())])
	lineEnd := len(text)
	if next := scanner.ComputeLineOfPosition(lineStarts, nodeRange.End()) + 1; next < len(lineStarts) {
		lineEnd = int(lineStarts[next])
	}
	if text[nodeRange.Pos():nodeRange.End()] == ecmascript.StringTrim(text[lineStart:lineEnd]) {
		return rule.RuleFixRemoveRange(core.NewTextRange(lineStart, lineEnd))
	}
	return rule.RuleFixRemoveRange(nodeRange)
}

// jsdocRefIndex lazily indexes top-level import names referenced inside JSDoc
// comments of a JavaScript file so import fixes and sibling suggestions do not
// delete imports still required by `checkJs`, while ignoring JSDoc references
// shadowed by local `@template` parameters, nested `@typedef`/`@callback` tags,
// or inner lexical bindings.
type jsdocRefIndex struct {
	manager     *scope.Manager
	initialized bool
	names       map[string]struct{}
}

func (idx *jsdocRefIndex) has(file *ast.SourceFile, name string) bool {
	if file == nil || idx.manager == nil || idx.manager.Global == nil ||
		name == "" || !ast.IsInJSFile(file.AsNode()) {
		return false
	}
	idx.ensure(file)
	_, ok := idx.names[name]
	return ok
}

func jsdocHasLocalTemplateScope(doc *ast.Node) bool {
	if doc == nil || doc.Kind != ast.KindJSDoc {
		return false
	}
	tags := doc.AsJSDoc().Tags
	if tags == nil {
		return false
	}
	for _, tag := range tags.Nodes {
		switch tag.Kind {
		case ast.KindJSDocTypedefTag, ast.KindJSDocCallbackTag, ast.KindJSDocOverloadTag:
			return true
		}
	}
	return false
}

func pushShadowedName(shadowed *map[string]int, pushed []string, name string) []string {
	if name == "" {
		return pushed
	}
	if *shadowed == nil {
		*shadowed = make(map[string]int)
	}
	(*shadowed)[name]++
	return append(pushed, name)
}

func popShadowedNames(shadowed map[string]int, pushed []string) {
	for _, name := range pushed {
		if shadowed[name] <= 1 {
			delete(shadowed, name)
		} else {
			shadowed[name]--
		}
	}
}

func pushTypeParameterNames(typeParams []*ast.Node, shadowed *map[string]int, pushed []string) []string {
	for _, tp := range typeParams {
		if tp == nil {
			continue
		}
		if name := tp.Name(); name != nil && name.Kind == ast.KindIdentifier {
			pushed = pushShadowedName(shadowed, pushed, name.Text())
		}
	}
	return pushed
}

func pushJSDocTemplateNames(doc *ast.Node, shadowed *map[string]int, pushed []string) []string {
	if doc == nil || doc.Kind != ast.KindJSDoc {
		return pushed
	}
	tags := doc.AsJSDoc().Tags
	if tags == nil {
		return pushed
	}
	for _, tag := range tags.Nodes {
		if tag.Kind != ast.KindJSDocTemplateTag {
			continue
		}
		pushed = pushTypeParameterNames(tag.TypeParameters(), shadowed, pushed)
	}
	return pushed
}

// jsdocHostedTypeParameters returns the reparsed type parameters that tsgo
// attached from `host`'s trailing JSDoc comment, mirroring tsgo's reparser
// (`getFunctionLikeHost` plus class declarations/expressions). Staying aligned
// with tsgo ensures `@template` on multi-declarator statements or non-generic
// hosts only shadows where `checkJs` actually binds the type parameter.
func jsdocHostedTypeParameters(host *ast.Node) []*ast.Node {
	if host == nil {
		return nil
	}
	if host.Kind == ast.KindClassDeclaration || host.Kind == ast.KindClassExpression {
		return host.TypeParameters()
	}
	target := host
	switch host.Kind {
	case ast.KindVariableStatement:
		list := host.AsVariableStatement().DeclarationList
		if list == nil || list.AsVariableDeclarationList().Declarations == nil ||
			len(list.AsVariableDeclarationList().Declarations.Nodes) == 0 {
			return nil
		}
		target = list.AsVariableDeclarationList().Declarations.Nodes[0].Initializer()
	case ast.KindPropertyAssignment, ast.KindPropertyDeclaration:
		target = host.Initializer()
	case ast.KindExportAssignment, ast.KindReturnStatement:
		target = host.Expression()
	case ast.KindExpressionStatement:
		target = ast.GetRightMostAssignedExpression(host.Expression())
	}
	for target != nil && target.Kind == ast.KindSatisfiesExpression {
		target = target.Expression()
	}
	if target != nil && ast.IsFunctionLike(target) {
		return target.TypeParameters()
	}
	return nil
}

func jsdocEvalScope(manager *scope.Manager, host *ast.Node) *scope.Scope {
	if host == nil {
		return manager.Global
	}
	// A JSDoc comment attached directly to a statement that opens a body scope
	// sits before that statement, so its lexical scope is the enclosing one.
	switch host.Kind {
	case ast.KindBlock, ast.KindSwitchStatement, ast.KindWithStatement,
		ast.KindForStatement, ast.KindForInStatement, ast.KindForOfStatement:
		if host.Parent != nil {
			return manager.EvaluationScope(host.Parent)
		}
		return manager.Global
	}
	return manager.EvaluationScope(host)
}

func pushBlockTypedefNames(container *ast.Node, file *ast.SourceFile, shadowed *map[string]int, pushed []string) []string {
	pushFromStatements := func(stmts []*ast.Node) {
		for _, stmt := range stmts {
			for _, doc := range stmt.JSDoc(file) {
				tags := doc.AsJSDoc().Tags
				if tags == nil {
					continue
				}
				for _, tag := range tags.Nodes {
					if tag.Kind != ast.KindJSDocTypedefTag && tag.Kind != ast.KindJSDocCallbackTag {
						continue
					}
					if name := tag.Name(); name != nil && name.Kind == ast.KindIdentifier {
						pushed = pushShadowedName(shadowed, pushed, name.Text())
					}
				}
			}
		}
	}
	switch container.Kind {
	case ast.KindBlock:
		if blk := container.AsBlock(); blk != nil && blk.Statements != nil {
			pushFromStatements(blk.Statements.Nodes)
		}
	case ast.KindCaseBlock:
		if cb := container.AsCaseBlock(); cb != nil && cb.Clauses != nil {
			for _, clause := range cb.Clauses.Nodes {
				if c := clause.AsCaseOrDefaultClause(); c != nil && c.Statements != nil {
					pushFromStatements(c.Statements.Nodes)
				}
			}
		}
	}
	return pushed
}

// pushConditionalInferNames collects every `infer T` parameter bound in a
// conditional type's `extends` clause without crossing nested conditional
// types (whose `infer` bindings belong to the inner conditional).
func pushConditionalInferNames(node *ast.Node, shadowed *map[string]int, pushed []string) []string {
	var visit func(*ast.Node) bool
	visit = func(n *ast.Node) bool {
		if n == nil || n.Kind == ast.KindConditionalType {
			return false
		}
		if n.Kind == ast.KindInferType {
			if tp := n.AsInferTypeNode().TypeParameter; tp != nil {
				if name := tp.Name(); name != nil && name.Kind == ast.KindIdentifier {
					pushed = pushShadowedName(shadowed, pushed, name.Text())
				}
			}
		}
		n.ForEachChild(visit)
		return false
	}
	visit(node)
	return pushed
}

func jsdocReferenceSpace(id *ast.Node) scope.ReferenceSpace {
	if ast.IsPartOfTypeQuery(id) || (id.Parent != nil && id.Parent.Kind == ast.KindTypePredicate) {
		return scope.ReferenceValue
	}
	if scope.InTypePosition(id) {
		return scope.ReferenceType
	}
	// Tags like @extends, @implements, @see, and {@link} can bind to either a
	// value or a type/class/namespace declaration.
	return scope.ReferenceDual
}

func (idx *jsdocRefIndex) ensure(file *ast.SourceFile) {
	if idx.initialized {
		return
	}
	idx.initialized = true

	manager := idx.manager
	globalByName := manager.Global.ByName
	if len(globalByName) == 0 {
		return
	}

	var (
		shadowedTypes  map[string]int
		shadowedValues map[string]int
	)

	var walk func(*ast.Node) bool
	walk = func(node *ast.Node) bool {
		if node == nil || utils.IsJSDocCommentSyntax(node) {
			return false
		}

		var blockPushed []string
		if node.Kind == ast.KindBlock || node.Kind == ast.KindCaseBlock {
			blockPushed = pushBlockTypedefNames(node, file, &shadowedTypes, blockPushed)
		}

		docs := node.JSDoc(file)
		if len(docs) > 0 {
			var evalScope *scope.Scope
			var collect func(*ast.Node) bool
			collect = func(n *ast.Node) bool {
				if n == nil || ast.IsTagName(n) {
					return false
				}
				switch n.Kind {
				case ast.KindJSDocImportTag:
					return false
				case ast.KindJSDocParameterTag, ast.KindJSDocPropertyTag,
					ast.KindJSDocTypedefTag, ast.KindJSDocCallbackTag:
					// Skip the tag's declared parameter/property/typedef name (which
					// may be a QualifiedName or dotted ModuleDeclaration) while still
					// inspecting its type expression and nested tags.
					declName := n.Name()
					n.ForEachChild(func(child *ast.Node) bool {
						if child != declName {
							collect(child)
						}
						return false
					})
					return false
				case ast.KindFunctionType, ast.KindConstructorType,
					ast.KindCallSignature, ast.KindConstructSignature,
					ast.KindMethodSignature, ast.KindJSDocSignature:
					// Inline function/signature types can introduce local generic
					// type parameters (`<T>(x: T) => T`) and value parameters
					// (`(x: number) => typeof x`). A method signature's computed
					// key is evaluated outside that signature's own parameters.
					var computedName *ast.Node
					if n.Kind == ast.KindMethodSignature {
						if name := n.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
							computedName = name
							collect(computedName)
						}
					}
					pushedTypes := pushTypeParameterNames(n.TypeParameters(), &shadowedTypes, nil)
					var pushedValues []string
					for _, param := range n.Parameters() {
						if param != nil {
							utils.CollectBindingNames(param.Name(), func(_ *ast.Node, name string) {
								pushedValues = pushShadowedName(&shadowedValues, pushedValues, name)
							})
						}
					}
					n.ForEachChild(func(child *ast.Node) bool {
						if child != computedName {
							collect(child)
						}
						return false
					})
					popShadowedNames(shadowedValues, pushedValues)
					popShadowedNames(shadowedTypes, pushedTypes)
					return false
				case ast.KindMappedType:
					// `{ [K in C]: V }` evaluates `C` outside `K`, then binds `K`
					// for `NameType` and `Type`.
					mapped := n.AsMappedTypeNode()
					if mapped == nil {
						return false
					}
					var pushedTypes []string
					if mapped.TypeParameter != nil {
						if tp := mapped.TypeParameter.AsTypeParameterDeclaration(); tp != nil {
							collect(tp.Constraint)
							if name := tp.Name(); name != nil && name.Kind == ast.KindIdentifier {
								pushedTypes = pushShadowedName(&shadowedTypes, pushedTypes, name.Text())
							}
						}
					}
					collect(mapped.NameType)
					collect(mapped.Type)
					popShadowedNames(shadowedTypes, pushedTypes)
					return false
				case ast.KindConditionalType:
					// `Check extends Extends ? True : False` binds `infer`
					// parameters from `Extends` for `Extends` and `True`, not
					// `Check` or `False`.
					cond := n.AsConditionalTypeNode()
					if cond == nil {
						return false
					}
					collect(cond.CheckType)
					pushedTypes := pushConditionalInferNames(cond.ExtendsType, &shadowedTypes, nil)
					collect(cond.ExtendsType)
					collect(cond.TrueType)
					popShadowedNames(shadowedTypes, pushedTypes)
					collect(cond.FalseType)
					return false
				case ast.KindIdentifier:
					if !scope.IsReferenceIdentifier(n) {
						return false
					}
					name := n.Text()
					if len(globalByName[name]) == 0 {
						return false
					}
					space := jsdocReferenceSpace(n)
					if (space == scope.ReferenceType && shadowedTypes[name] > 0) ||
						(space == scope.ReferenceValue && shadowedValues[name] > 0) {
						return false
					}
					if evalScope == nil {
						evalScope = jsdocEvalScope(manager, node)
					}
					decls := manager.ResolveFromScope(evalScope, n.Pos(), name, space)
					if len(decls) > 0 && decls[0].Scope == manager.Global && decls[0].Kind == scope.DefImport {
						if idx.names == nil {
							idx.names = make(map[string]struct{})
						}
						idx.names[name] = struct{}{}
					}
					return false
				}
				n.ForEachChild(collect)
				return false
			}
			lastDoc := docs[len(docs)-1]
			for _, doc := range docs {
				var docPushed []string
				switch {
				case jsdocHasLocalTemplateScope(doc):
					docPushed = pushJSDocTemplateNames(doc, &shadowedTypes, nil)
				case doc == lastDoc:
					docPushed = pushTypeParameterNames(jsdocHostedTypeParameters(node), &shadowedTypes, nil)
				}
				collect(doc)
				popShadowedNames(shadowedTypes, docPushed)
			}
		}

		var bodyPushed []string
		if node.Kind == ast.KindClassDeclaration || node.Kind == ast.KindClassExpression || ast.IsFunctionLike(node) {
			bodyPushed = pushTypeParameterNames(node.TypeParameters(), &shadowedTypes, nil)
		}
		node.ForEachChild(walk)
		popShadowedNames(shadowedTypes, bodyPushed)
		popShadowedNames(shadowedTypes, blockPushed)
		return false
	}
	walk(file.AsNode())
}

func reportUnusedImport(
	ctx rule.RuleContext,
	reportNode *ast.Node,
	binding *ast.Node,
	message rule.RuleMessage,
	enableAutofix bool,
	mayBeJSXFactory bool,
	removals *importRemovals,
	directives *commentDirectiveIndex,
	jsdocRefs *jsdocRefIndex,
) {
	// Deferred builders execute synchronously when their artifact category is
	// requested, so they observe the same incremental removals as the eager
	// path while skipping directive/fix work when only diagnostics are needed.
	if !enableAutofix {
		ctx.ReportNodeWithDeferredSuggestions(reportNode, message, func() []rule.RuleSuggestion {
			if !mayBeJSXFactory && !jsdocRefs.has(ctx.SourceFile, reportNode.Text()) {
				removals.add(binding)
			}
			fixes, suggestionMessage := getImportRemoveFix(ctx, binding, removals)
			if len(fixes) == 0 {
				return nil
			}
			return []rule.RuleSuggestion{{
				Message:  suggestionMessage,
				FixesArr: fixes,
			}}
		})
		return
	}

	var (
		computed   bool
		withheld   bool
		fixes      []rule.RuleFix
		suggestMsg rule.RuleMessage
	)
	compute := func() {
		if computed {
			return
		}
		computed = true
		file := ctx.SourceFile
		// Withhold the automatic removal, offering it as a suggestion, when an
		// unseen tsconfig may name this value import as the JSX factory, when a
		// JavaScript JSDoc comment references the imported name (so `--fix`
		// does not break `checkJs`), or when the declaration header
		// (`import` / `import type` / `import defer`), the binding itself, or
		// the proposed edit range conflicts with a TypeScript comment
		// directive. For a default import (`ImportClause`), checking the
		// declaration header and `binding.Name()` separately guards diagnostics
		// attached to `import type` / `import defer` without letting directives
		// inside `{ ... }` block an independent default fix.
		bindingNode := binding
		if binding.Kind == ast.KindImportClause && binding.Name() != nil {
			bindingNode = binding.Name()
		}
		withheld = mayBeJSXFactory ||
			jsdocRefs.has(file, reportNode.Text()) ||
			directives.overlapsRange(file, utils.TrimNodeTextRange(file, bindingNode)) ||
			importHeaderProtectedByDirective(file, binding, directives)
		if !withheld {
			removals.add(binding)
		}
		fixes, suggestMsg = getImportRemoveFix(ctx, binding, removals)
		if !withheld && len(fixes) > 0 && directives.overlapsRange(file, fixes[0].Range) {
			withheld = true
			removals.remove(binding)
		}
	}

	ctx.ReportNodeWithDeferredFixesAndSuggestions(
		reportNode,
		message,
		func() []rule.RuleFix {
			compute()
			if withheld {
				return nil
			}
			return fixes
		},
		func() []rule.RuleSuggestion {
			compute()
			if !withheld || len(fixes) == 0 {
				return nil
			}
			return []rule.RuleSuggestion{{
				Message:  suggestMsg,
				FixesArr: fixes,
			}}
		},
	)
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
	var (
		removals   importRemovals
		directives commentDirectiveIndex
		jsdocRefs  = jsdocRefIndex{manager: manager}
	)

	var (
		libGlobalsLoaded bool
		libGlobals       rule.DefaultLibraryTypeGlobals
	)
	isImplicitLibName := func(name string) bool {
		if name == "const" {
			return false
		}
		if !libGlobalsLoaded {
			libGlobals = rule.DefaultLibraryTypeGlobalsFor(ctx.Program(), ctx.TypeChecker)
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
				mayBeJSXFactory := collected.jsxFactoryUnknown &&
					!ast.IsPartOfTypeOnlyImportOrExportDeclaration(importNode)
				reportUnusedImport(
					ctx,
					reportNode,
					importNode,
					msg,
					opts.EnableAutofixRemoval.Imports,
					mayBeJSXFactory,
					&removals,
					&directives,
					&jsdocRefs,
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
				if param == nil || utils.IsJSDocCommentSyntax(param) {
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
