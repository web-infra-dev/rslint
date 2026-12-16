package no_obj_calls

import (
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

var nonCallableGlobalNames = [...]string{
	"Atomics",
	"JSON",
	"Math",
	"Reflect",
	"Intl",
	"Temporal",
}

var nonCallableGlobals = func() map[string]bool {
	result := make(map[string]bool, len(nonCallableGlobalNames))
	for _, name := range nonCallableGlobalNames {
		result[name] = true
	}
	return result
}()

var globalObjectNames = [...]string{
	"global",
	"globalThis",
	"self",
	"window",
}

var globalObjects = func() map[string]bool {
	result := make(map[string]bool, len(globalObjectNames))
	for _, name := range globalObjectNames {
		result[name] = true
	}
	return result
}()

// nonCallableCandidateNames orders the most frequent built-in and global
// object roots first so matching files short-circuit in the fewest scans.
var nonCallableCandidateNames = [...]string{
	"Math",
	"JSON",
	"window",
	"globalThis",
	"self",
	"global",
	"Reflect",
	"Intl",
	"Atomics",
	"Temporal",
}

func sourceMayUseNonCallableGlobal(sourceFile *ast.SourceFile) bool {
	// Keep references through configured global objects as well, including
	// computed access whose property name is not a literal.
	return utils.SourceFileMayHaveAnyIdentifier(sourceFile, nonCallableCandidateNames[:]...)
}

func sourceMayUseDeclaredNonCallableGlobal(ctx rule.RuleContext) bool {
	var names [len(nonCallableCandidateNames)]string
	n := 0
	for _, name := range nonCallableCandidateNames {
		if ctx.Globals.Access(name).IsDeclared() {
			names[n] = name
			n++
		}
	}
	return utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, names[:n]...)
}

type traceKind uint8

const (
	traceNonCallable traceKind = iota
	traceGlobalObject
)

// trackedValue is the small trace map this rule needs. A global-object value
// accepts one of nonCallableGlobalNames as its next static property; a
// non-callable value accepts only call and construct operations.
type trackedValue struct {
	kind       traceKind
	globalName string
}

type trackedCall struct {
	node       *ast.Node
	globalName string
}

type traceWalk struct {
	variables map[*ast.Symbol]bool
	globals   map[string]bool
}

type ruleState struct {
	ctx rule.RuleContext

	// Only watched/global-object identifiers are indexed eagerly. Other names
	// are collected on demand solely for the rare `/* global alias */ alias =
	// JSON` propagation path.
	identifiersByName map[string][]*ast.Node
	allNamesIndexed   bool

	// Only same-named local bindings for watched roots are needed to classify
	// global references. Assignment aliases resolve directly through ctx.Refs.
	localRootSymbols map[string][]*ast.Symbol

	propertyEvaluator *staticeval.StaticStringEvaluator
	calls             []trackedCall
	callsNeedSort     bool

	lastReferenceName    string
	lastReferenceGlobal  string
	lastReferenceMessage rule.RuleMessage
}

var lexicalShadowSentinel = &ast.Symbol{}

func newRuleState(ctx rule.RuleContext) *ruleState {
	state := &ruleState{
		ctx: ctx,
	}
	state.collectFileIndex()
	if len(state.identifiersByName) == 0 {
		return state
	}
	state.collectCalls()
	if state.callsNeedSort {
		sort.SliceStable(state.calls, func(i, j int) bool {
			return state.calls[i].node.Pos() < state.calls[j].node.Pos()
		})
	}
	return state
}

func (state *ruleState) collectFileIndex() {
	if state.ctx.SourceFile == nil {
		return
	}
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node.Kind == ast.KindIdentifier {
			name := node.AsIdentifier().Text
			if nonCallableGlobals[name] || globalObjects[name] {
				if utils.IsNonReferenceIdentifier(node) {
					if symbol := bindingSymbol(node); symbol != nil {
						state.addLocalRootSymbol(name, symbol)
					}
				} else {
					if state.identifiersByName == nil {
						state.identifiersByName = make(map[string][]*ast.Node)
					}
					state.identifiersByName[name] = append(state.identifiersByName[name], node)
				}
			}
		}
		node.ForEachChild(visit)
		return false
	}
	visit(state.ctx.SourceFile.AsNode())
}

func (state *ruleState) addLocalRootSymbol(name string, symbol *ast.Symbol) {
	if state.localRootSymbols == nil {
		state.localRootSymbols = make(map[string][]*ast.Symbol)
	}
	for _, existing := range state.localRootSymbols[name] {
		if existing == symbol {
			return
		}
	}
	state.localRootSymbols[name] = append(state.localRootSymbols[name], symbol)
}

func isTrackableLocalSymbol(symbol *ast.Symbol) bool {
	if symbol == nil {
		return false
	}
	const flags = ast.SymbolFlagsVariable |
		ast.SymbolFlagsFunction |
		ast.SymbolFlagsClass |
		ast.SymbolFlagsEnum |
		ast.SymbolFlagsModule |
		ast.SymbolFlagsAlias
	return symbol.Flags()&flags != 0
}

func (state *ruleState) collectCalls() {
	for _, name := range nonCallableGlobalNames {
		state.collectRootCalls(name, trackedValue{kind: traceNonCallable, globalName: name})
	}

	for _, name := range globalObjectNames {
		state.collectRootCalls(name, trackedValue{kind: traceGlobalObject})
	}
}

func (state *ruleState) collectRootCalls(name string, value trackedValue) {
	// ReferenceTracker only starts from variables present in the effective
	// global scope. This gates both direct roots (for example Temporal) and
	// global-object aliases (for example globalThis) by ecmaVersion and authored
	// globals instead of treating every watched spelling as implicitly defined.
	if !state.isKnownGlobal(name) {
		return
	}
	references := state.globalRootReferences(name)
	for _, identifier := range references {
		if utils.IsWriteReference(identifier) {
			return
		}
	}
	for _, identifier := range references {
		walk := traceWalk{}
		state.trackExpression(identifier, value, &walk)
	}
}

func (state *ruleState) globalRootReferences(name string) []*ast.Node {
	identifiers := state.identifiersByName[name]
	if len(state.localRootSymbols[name]) == 0 && state.ctx.Refs != nil {
		return identifiers
	}
	var references []*ast.Node
	for _, identifier := range identifiers {
		if state.isGlobalReference(identifier, name) {
			references = append(references, identifier)
		}
	}
	return references
}

func (state *ruleState) isGlobalReference(identifier *ast.Node, name string) bool {
	if identifier == nil || identifier.Kind != ast.KindIdentifier ||
		utils.IsNonReferenceIdentifier(identifier) {
		return false
	}
	if nonCallableGlobals[name] || globalObjects[name] {
		return state.localRootReferenceSymbol(identifier, name) == nil
	}
	return state.resolveLocalReferenceSymbol(identifier) == nil
}

func (state *ruleState) localRootReferenceSymbol(identifier *ast.Node, name string) *ast.Symbol {
	if identifier == nil || identifier.Kind != ast.KindIdentifier {
		return nil
	}
	symbols := state.localRootSymbols[name]
	if len(symbols) == 0 {
		if state.ctx.Refs == nil && utils.IsShadowed(identifier, name) {
			return lexicalShadowSentinel
		}
		return nil
	}
	if state.ctx.Refs != nil {
		symbol := state.ctx.Refs.Resolve(identifier)
		if utils.IsValueSymbolDeclaredInFile(symbol, state.ctx.SourceFile) {
			return symbol
		}
		if symbol != nil {
			return nil
		}
	}

	// NamespaceModule symbols do not resolve in RefStore's value lookup even
	// though ESLint scope analysis treats namespace declarations as bindings.
	// The same fallback also protects direct/unit callers without a Program.
	if utils.IsShadowed(identifier, name) {
		return lexicalShadowSentinel
	}
	return nil
}

func (state *ruleState) resolveLocalReferenceSymbol(identifier *ast.Node) *ast.Symbol {
	if identifier == nil || identifier.Kind != ast.KindIdentifier {
		return nil
	}
	if state.ctx.Refs != nil {
		symbol := state.ctx.Refs.Resolve(identifier)
		if utils.IsValueSymbolDeclaredInFile(symbol, state.ctx.SourceFile) {
			return symbol
		}
		if symbol != nil {
			return nil
		}
	}
	if utils.IsShadowed(identifier, identifier.AsIdentifier().Text) {
		return lexicalShadowSentinel
	}
	return nil
}

func (state *ruleState) trackExpression(node *ast.Node, value trackedValue, walk *traceWalk) {
	if node == nil {
		return
	}

	// ESTree discards parentheses and represents the remaining constructs
	// below as transparent value-preserving wrappers. tsgo keeps several of
	// them as nodes, so walk upward through the equivalent shape first.
	for node.Parent != nil && isPassThrough(node, node.Parent) {
		node = node.Parent
	}

	parent := node.Parent
	if parent == nil {
		return
	}

	if ast.IsAccessExpression(parent) && utils.AccessExpressionObject(parent) == node {
		if value.kind != traceGlobalObject {
			return
		}
		name, ok := state.accessExpressionStaticName(parent)
		if !ok || !nonCallableGlobals[name] {
			return
		}
		state.trackExpression(parent, trackedValue{
			kind:       traceNonCallable,
			globalName: name,
		}, walk)
		return
	}

	switch parent.Kind {
	case ast.KindCallExpression:
		if parent.AsCallExpression().Expression == node && value.kind == traceNonCallable {
			state.addCall(parent, value.globalName)
		}

	case ast.KindNewExpression:
		if parent.AsNewExpression().Expression == node && value.kind == traceNonCallable {
			state.addCall(parent, value.globalName)
		}

	case ast.KindBinaryExpression:
		binary := parent.AsBinaryExpression()
		if binary != nil && binary.Right == node &&
			binary.OperatorToken != nil && ast.IsAssignmentOperator(binary.OperatorToken.Kind) {
			state.trackAssignmentTarget(binary.Left, value, walk)
			// Assignment expressions themselves evaluate to a value and can be
			// nested in another assignment/declaration.
			state.trackExpression(parent, value, walk)
		}

	case ast.KindVariableDeclaration:
		declaration := parent.AsVariableDeclaration()
		if declaration != nil && declaration.Initializer == node {
			state.trackAssignmentTarget(declaration.Name(), value, walk)
		}

	case ast.KindParameter:
		parameter := parent.AsParameterDeclaration()
		if parameter != nil && parameter.Initializer == node {
			state.trackAssignmentTarget(parameter.Name(), value, walk)
		}

	case ast.KindBindingElement:
		element := parent.AsBindingElement()
		if element != nil && element.Initializer == node {
			state.trackAssignmentTarget(element.Name(), value, walk)
		}

	case ast.KindShorthandPropertyAssignment:
		property := parent.AsShorthandPropertyAssignment()
		if property != nil && property.ObjectAssignmentInitializer == node {
			state.trackAssignmentTarget(property.Name(), value, walk)
		}
	}
}

func (state *ruleState) addCall(node *ast.Node, globalName string) {
	if len(state.calls) > 0 && state.calls[len(state.calls)-1].node.Pos() > node.Pos() {
		state.callsNeedSort = true
	}
	state.calls = append(state.calls, trackedCall{node: node, globalName: globalName})
}

func (state *ruleState) accessExpressionStaticName(node *ast.Node) (string, bool) {
	if node == nil {
		return "", false
	}
	if node.Kind == ast.KindElementAccessExpression {
		access := node.AsElementAccessExpression()
		if access == nil || access.ArgumentExpression == nil {
			return "", false
		}
		if state.propertyEvaluator == nil {
			// ReferenceTracker evaluates computed keys without a scope
			// argument: literal expressions can fold, but identifiers cannot.
			// A nil-checker evaluator has exactly that property.
			state.propertyEvaluator = staticeval.NewStaticStringEvaluatorWithSourceFile(nil, state.ctx.SourceFile)
		}
		return state.propertyEvaluator.Eval(access.ArgumentExpression)
	}
	return utils.AccessExpressionStaticName(node)
}

func (state *ruleState) staticPropertyName(node *ast.Node) (string, bool) {
	if node == nil {
		return "", false
	}
	if node.Kind == ast.KindComputedPropertyName {
		computed := node.AsComputedPropertyName()
		if computed == nil || computed.Expression == nil {
			return "", false
		}
		if state.propertyEvaluator == nil {
			state.propertyEvaluator = staticeval.NewStaticStringEvaluatorWithSourceFile(nil, state.ctx.SourceFile)
		}
		return state.propertyEvaluator.Eval(computed.Expression)
	}
	return utils.GetStaticPropertyName(node)
}

func isPassThrough(node *ast.Node, parent *ast.Node) bool {
	switch parent.Kind {
	case ast.KindParenthesizedExpression:
		return parent.AsParenthesizedExpression().Expression == node
	case ast.KindAsExpression:
		return parent.AsAsExpression().Expression == node
	case ast.KindSatisfiesExpression:
		return parent.AsSatisfiesExpression().Expression == node
	case ast.KindTypeAssertionExpression:
		return parent.AsTypeAssertion().Expression == node
	case ast.KindNonNullExpression:
		return parent.AsNonNullExpression().Expression == node
	case ast.KindPartiallyEmittedExpression:
		return parent.Expression() == node
	case ast.KindExpressionWithTypeArguments:
		return parent.AsExpressionWithTypeArguments().Expression == node
	case ast.KindConditionalExpression:
		conditional := parent.AsConditionalExpression()
		return conditional.WhenTrue == node || conditional.WhenFalse == node
	case ast.KindBinaryExpression:
		binary := parent.AsBinaryExpression()
		if binary == nil || binary.OperatorToken == nil {
			return false
		}
		switch binary.OperatorToken.Kind {
		case ast.KindBarBarToken, ast.KindAmpersandAmpersandToken, ast.KindQuestionQuestionToken:
			return binary.Left == node || binary.Right == node
		case ast.KindCommaToken:
			return binary.Right == node
		}
	}
	return false
}

func (state *ruleState) trackAssignmentTarget(node *ast.Node, value trackedValue, walk *traceWalk) {
	node = ast.SkipParentheses(node)
	if node == nil {
		return
	}

	switch node.Kind {
	case ast.KindIdentifier:
		state.trackIdentifierVariable(node, value, walk)

	case ast.KindObjectBindingPattern:
		pattern := node.AsBindingPattern()
		if pattern == nil || pattern.Elements == nil || value.kind != traceGlobalObject {
			return
		}
		for _, elementNode := range pattern.Elements.Nodes {
			element := elementNode.AsBindingElement()
			if element == nil || element.DotDotDotToken != nil || element.Name() == nil {
				continue
			}
			propertyName := element.PropertyName
			if propertyName == nil {
				propertyName = element.Name()
			}
			name, ok := state.staticPropertyName(propertyName)
			if !ok || !nonCallableGlobals[name] {
				continue
			}
			state.trackAssignmentTarget(element.Name(), trackedValue{
				kind:       traceNonCallable,
				globalName: name,
			}, walk)
		}

	case ast.KindObjectLiteralExpression:
		if value.kind != traceGlobalObject {
			return
		}
		for _, propertyNode := range node.AsObjectLiteralExpression().Properties.Nodes {
			switch propertyNode.Kind {
			case ast.KindPropertyAssignment:
				property := propertyNode.AsPropertyAssignment()
				name, ok := state.staticPropertyName(property.Name())
				if !ok || !nonCallableGlobals[name] {
					continue
				}
				state.trackAssignmentTarget(property.Initializer, trackedValue{
					kind:       traceNonCallable,
					globalName: name,
				}, walk)
			case ast.KindShorthandPropertyAssignment:
				property := propertyNode.AsShorthandPropertyAssignment()
				name, ok := state.staticPropertyName(property.Name())
				if !ok || !nonCallableGlobals[name] {
					continue
				}
				state.trackAssignmentTarget(property.Name(), trackedValue{
					kind:       traceNonCallable,
					globalName: name,
				}, walk)
			}
		}

	case ast.KindBinaryExpression:
		// Default-value assignment patterns (`x = fallback`) retain the
		// tracked value on their left-hand binding.
		binary := node.AsBinaryExpression()
		if binary != nil && binary.OperatorToken != nil &&
			binary.OperatorToken.Kind == ast.KindEqualsToken {
			state.trackAssignmentTarget(binary.Left, value, walk)
		}
	}
}

func (state *ruleState) trackIdentifierVariable(identifier *ast.Node, value trackedValue, walk *traceWalk) {
	if symbol := bindingSymbol(identifier); symbol != nil {
		state.trackVariable(symbol, value, walk)
		return
	}
	if symbol := state.resolveLocalReferenceSymbol(identifier); symbol != nil {
		state.trackVariable(symbol, value, walk)
		return
	}

	name := identifier.AsIdentifier().Text
	if state.isKnownGlobal(name) && state.isGlobalReference(identifier, name) {
		state.trackGlobalVariable(name, value, walk)
	}
}

func bindingSymbol(identifier *ast.Node) *ast.Symbol {
	if identifier == nil || identifier.Kind != ast.KindIdentifier || identifier.Parent == nil {
		return nil
	}
	declaration := identifier.Parent
	if declaration.Name() != identifier {
		return nil
	}
	symbol := declaration.Symbol()
	if !isTrackableLocalSymbol(symbol) {
		return nil
	}
	return symbol
}

func (state *ruleState) trackVariable(symbol *ast.Symbol, value trackedValue, walk *traceWalk) {
	if state.ctx.Refs == nil || symbol == nil ||
		(walk.variables != nil && walk.variables[symbol]) {
		return
	}
	if walk.variables == nil {
		walk.variables = make(map[*ast.Symbol]bool)
	}
	walk.variables[symbol] = true
	defer delete(walk.variables, symbol)

	for _, reference := range state.ctx.Refs.References(symbol) {
		if ast.IsWriteOnlyAccess(reference) {
			continue
		}
		state.trackExpression(reference, value, walk)
	}
}

func (state *ruleState) isKnownGlobal(name string) bool {
	return state.ctx.Globals.Access(name).IsDeclared()
}

func (state *ruleState) trackGlobalVariable(name string, value trackedValue, walk *traceWalk) {
	if walk.globals != nil && walk.globals[name] {
		return
	}
	if walk.globals == nil {
		walk.globals = make(map[string]bool)
	}
	walk.globals[name] = true
	defer delete(walk.globals, name)

	for _, reference := range state.identifiersForName(name) {
		if ast.IsWriteOnlyAccess(reference) || !state.isGlobalReference(reference, name) {
			continue
		}
		state.trackExpression(reference, value, walk)
	}
}

func (state *ruleState) identifiersForName(name string) []*ast.Node {
	if nonCallableGlobals[name] || globalObjects[name] || state.allNamesIndexed || state.ctx.SourceFile == nil {
		return state.identifiersByName[name]
	}

	// Reaching an otherwise unknown name means a configured global is being
	// used as an assignment alias. Collect every not-already-indexed name in
	// this rare fallback walk so a chain of configured globals stays linear.
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node.Kind == ast.KindIdentifier {
			identifierName := node.AsIdentifier().Text
			if !nonCallableGlobals[identifierName] && !globalObjects[identifierName] &&
				!utils.IsNonReferenceIdentifier(node) {
				if state.identifiersByName == nil {
					state.identifiersByName = make(map[string][]*ast.Node)
				}
				state.identifiersByName[identifierName] = append(state.identifiersByName[identifierName], node)
			}
		}
		node.ForEachChild(visit)
		return false
	}
	visit(state.ctx.SourceFile.AsNode())
	state.allNamesIndexed = true
	return state.identifiersByName[name]
}

func getCalleeName(node *ast.Node) string {
	node = ast.SkipParentheses(node)
	if node == nil {
		return "undefined"
	}
	switch node.Kind {
	case ast.KindPropertyAccessExpression:
		if name := node.AsPropertyAccessExpression().Name(); name != nil {
			return name.Text()
		}
		return "null"
	case ast.KindElementAccessExpression:
		argument := ast.SkipParentheses(node.AsElementAccessExpression().ArgumentExpression)
		if name, ok := utils.GetStaticExpressionValue(argument); ok {
			return name
		}
		// ESLint's reporting helper is deliberately narrower than
		// ReferenceTracker's computed-key evaluator and returns null for
		// folded/TS-wrapped keys.
		return "null"
	case ast.KindIdentifier:
		return node.AsIdentifier().Text
	}
	return "undefined"
}

func (state *ruleState) report(node *ast.Node, globalName string) {
	var callee *ast.Node
	switch node.Kind {
	case ast.KindCallExpression:
		callee = node.AsCallExpression().Expression
	case ast.KindNewExpression:
		callee = node.AsNewExpression().Expression
	default:
		return
	}

	name := getCalleeName(callee)
	textRange := node.Loc.WithPos(scanner.SkipTrivia(state.ctx.SourceFile.Text(), node.Pos()))
	if name == globalName {
		state.ctx.ReportRange(textRange, directCallMessages[globalName])
		return
	}
	if name != state.lastReferenceName || globalName != state.lastReferenceGlobal {
		state.lastReferenceName = name
		state.lastReferenceGlobal = globalName
		state.lastReferenceMessage = rule.RuleMessage{
			Id:          "unexpectedRefCall",
			Description: "'" + name + "' is reference to '" + globalName + "', which is not a function.",
		}
	}
	state.ctx.ReportRange(textRange, state.lastReferenceMessage)
}

var directCallMessages = func() map[string]rule.RuleMessage {
	messages := make(map[string]rule.RuleMessage, len(nonCallableGlobalNames))
	for _, name := range nonCallableGlobalNames {
		messages[name] = rule.RuleMessage{
			Id:          "unexpectedCall",
			Description: "'" + name + "' is not a function.",
		}
	}
	return messages
}()

// https://eslint.org/docs/latest/rules/no-obj-calls
var NoObjCallsRule = rule.Rule{
	Name:   "no-obj-calls",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !sourceMayUseDeclaredNonCallableGlobal(ctx) {
			return rule.RuleListeners{}
		}

		state := newRuleState(ctx)
		if len(state.calls) == 0 {
			return rule.RuleListeners{}
		}
		nextCall := 0
		report := func(node *ast.Node) {
			for nextCall < len(state.calls) && state.calls[nextCall].node == node {
				state.report(node, state.calls[nextCall].globalName)
				nextCall++
			}
		}
		return rule.RuleListeners{
			ast.KindCallExpression: report,
			ast.KindNewExpression:  report,
		}
	},
}
