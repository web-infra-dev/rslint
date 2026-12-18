package referencetracker

import (
	"maps"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/cfg"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

// Trace describes the reads, calls and constructors a rule needs.
// Read mirrors eslint-utils' READ event, including member assignment targets
// and destructuring elements. Callbacks own filtering and diagnostics.
type Trace struct {
	Properties            map[string]*Trace
	Read, Call, Construct func(*ast.Node)
	// IgnoreCall excludes calls before they become ordered events.
	IgnoreCall func(*ast.Node) bool
	// Write marks a possibly modified global or member. Unlike a diagnostic,
	// this is idempotent and does not need replay on converging paths.
	Write func()
}

// A read or a write to the binding itself is handled at the entry point.
func (value *Trace) followsValue() bool {
	return value != nil && (value.Call != nil || value.Construct != nil || len(value.Properties) != 0)
}

const maxSelectiveNameScans = 8

// globalNameIndex selectively collects reference-position identifiers for only
// the identifier names rules ask about, instead of indexing every identifier
// in a file. After maxSelectiveNameScans distinct passes it finishes indexing
// the remaining names in one sweep so long chains of distinct names stay linear.
type globalNameIndex struct {
	sourceFile      *ast.SourceFile
	refsByName      map[string][]*ast.Node
	blockNamespaces map[string][]*ast.Node
	allIndexed      bool
	hasModuleDecl   bool
	scannedDecls    bool
	scans           int
}

func newGlobalNameIndex(sourceFile *ast.SourceFile) *globalNameIndex {
	return &globalNameIndex{sourceFile: sourceFile}
}

func (idx *globalNameIndex) recordModuleDecl(n *ast.Node) {
	idx.hasModuleDecl = true
	if idx.scannedDecls || utils.IsQualifiedNamespaceSegment(n) {
		return
	}
	nameNode := n.Name()
	if nameNode == nil || nameNode.Kind != ast.KindIdentifier {
		return
	}
	block := utils.LexicalBlockOfNamespace(n)
	if block == nil {
		return
	}
	if idx.blockNamespaces == nil {
		idx.blockNamespaces = make(map[string][]*ast.Node)
	}
	name := nameNode.Text()
	if existing := idx.blockNamespaces[name]; len(existing) == 0 || existing[len(existing)-1] != block {
		idx.blockNamespaces[name] = append(existing, block)
	}
}

func (idx *globalNameIndex) ensureModuleDecls() {
	if idx == nil || idx.scannedDecls || idx.sourceFile == nil {
		return
	}
	var walk ast.Visitor
	walk = func(n *ast.Node) bool {
		if n.Kind == ast.KindModuleDeclaration {
			idx.recordModuleDecl(n)
		}
		n.ForEachChild(walk)
		return false
	}
	walk(idx.sourceFile.AsNode())
	idx.scannedDecls = true
}

func (idx *globalNameIndex) ensureNames(names []string) {
	if idx == nil || idx.sourceFile == nil || idx.allIndexed || len(names) == 0 {
		return
	}
	var firstMissing string
	var missingSet map[string]struct{}
	for _, name := range names {
		if name == "" {
			continue
		}
		if idx.refsByName != nil {
			if _, ok := idx.refsByName[name]; ok {
				continue
			}
		}
		if firstMissing == "" {
			firstMissing = name
		} else if name != firstMissing {
			if missingSet == nil {
				missingSet = map[string]struct{}{firstMissing: {}}
			}
			missingSet[name] = struct{}{}
		}
	}
	if firstMissing == "" {
		return
	}
	if idx.scans >= maxSelectiveNameScans {
		idx.indexAllRemaining()
		return
	}
	idx.scans++
	if idx.refsByName == nil {
		capHint := 1
		if missingSet != nil {
			capHint = len(missingSet)
		}
		idx.refsByName = make(map[string][]*ast.Node, capHint)
	}
	if missingSet == nil {
		var found []*ast.Node
		var walk ast.Visitor
		walk = func(n *ast.Node) bool {
			switch n.Kind {
			case ast.KindIdentifier:
				if n.Text() == firstMissing && !utils.IsNonReferenceIdentifier(n) {
					found = append(found, n)
				}
			case ast.KindModuleDeclaration:
				idx.recordModuleDecl(n)
			}
			n.ForEachChild(walk)
			return false
		}
		walk(idx.sourceFile.AsNode())
		idx.scannedDecls = true
		idx.refsByName[firstMissing] = found
		return
	}

	for name := range missingSet {
		idx.refsByName[name] = nil
	}
	var walk ast.Visitor
	walk = func(n *ast.Node) bool {
		switch n.Kind {
		case ast.KindIdentifier:
			text := n.Text()
			if _, want := missingSet[text]; want && !utils.IsNonReferenceIdentifier(n) {
				idx.refsByName[text] = append(idx.refsByName[text], n)
			}
		case ast.KindModuleDeclaration:
			idx.recordModuleDecl(n)
		}
		n.ForEachChild(walk)
		return false
	}
	walk(idx.sourceFile.AsNode())
	idx.scannedDecls = true
}

func (idx *globalNameIndex) indexAllRemaining() {
	if idx.allIndexed || idx.sourceFile == nil {
		return
	}
	alreadyScanned := idx.refsByName
	all := make(map[string][]*ast.Node, len(alreadyScanned)+64)
	for k, v := range alreadyScanned {
		all[k] = v
	}
	var walk ast.Visitor
	walk = func(n *ast.Node) bool {
		switch n.Kind {
		case ast.KindIdentifier:
			text := n.Text()
			if _, done := alreadyScanned[text]; !done && !utils.IsNonReferenceIdentifier(n) {
				all[text] = append(all[text], n)
			}
		case ast.KindModuleDeclaration:
			idx.recordModuleDecl(n)
		}
		n.ForEachChild(walk)
		return false
	}
	walk(idx.sourceFile.AsNode())
	idx.scannedDecls = true
	idx.refsByName = all
	idx.allIndexed = true
}

func (idx *globalNameIndex) refsForName(name string) []*ast.Node {
	if idx == nil || name == "" {
		return nil
	}
	if idx.refsByName != nil {
		if refs, ok := idx.refsByName[name]; ok {
			return refs
		}
	}
	if idx.allIndexed || !utils.SourceFileMayHaveIdentifier(idx.sourceFile, name) {
		return nil
	}
	idx.ensureNames([]string{name})
	return idx.refsByName[name]
}

const bindingResolutionMeaning = ast.SymbolFlagsValue | ast.SymbolFlagsAlias | ast.SymbolFlagsNamespace

// Most bindings have a unique symbol. Use the lexical owner for globals,
// block namespaces and implicit arguments.
type variableKey struct {
	symbol *ast.Symbol
	owner  *ast.Node
	name   string
}

type aliasTrace struct {
	variableKey
	trace *Trace
}

// An alias stays blocked after a walk with no remaining events. A path cut
// short by a cycle can become productive again when its successor unblocks.
type aliasWalk struct {
	trace         *Trace
	references    []*ast.Node
	blocked       bool
	waiting       []*aliasWalk
	receiverCycle bool
}

// Reopen callers that could not finish while this binding was active.
// A productive path releases all its dependents. If only the receiver
// changed, keep its own result and the dependencies on other active cycles.
func (walk *aliasWalk) releaseCallers() {
	var seen map[*aliasWalk]bool
	if walk.blocked {
		seen = map[*aliasWalk]bool{walk: true}
	}
	pending := walk.waiting
	walk.waiting = walk.waiting[:0]
	for len(pending) > 0 {
		caller := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if seen[caller] {
			continue
		}
		caller.blocked = false
		pending = append(pending, caller.waiting...)
		if seen != nil {
			seen[caller] = true
		} else {
			caller.waiting = caller.waiting[:0]
		}
	}
}

type aliasPolicy uint8

const (
	possibleAliases aliasPolicy = iota
	declaredAliases
	replacementAliases
)

// Tracker follows flow-insensitive aliases and static properties. Active
// bindings prevent cycles without suppressing reports from independent paths.
// Mutable traversal state is private to a single tracker.
type Tracker struct {
	ctx               rule.RuleContext
	names             *globalNameIndex
	propertyEvaluator *staticeval.StaticStringEvaluator
	variableStack     map[variableKey]*aliasWalk
	memo              map[aliasTrace]*aliasWalk
	current           *aliasWalk
	callLimit         int
	reports           map[callSite]int
	writes            *writeTracker
	aliases           aliasPolicy
	blockCopies       scopeanalysis.BlockFunctionCopies
	localUseRanges    map[*ast.Node]core.TextRange
}

// Preserve ordinary upstream duplicates without expanding exponentially many
// alias paths into identical diagnostics at a single call site.
const maxCallPaths = 64

type callSite struct {
	node  *ast.Node
	trace *Trace
}

func (tracker *Tracker) invoke(node *ast.Node, value *Trace) {
	callback := value.Construct
	if ast.IsCallExpression(node) {
		callback = value.Call
		if value.IgnoreCall != nil && value.IgnoreCall(node) {
			return
		}
	}
	if callback == nil {
		return
	}
	if tracker.callLimit != 0 {
		if tracker.reports == nil {
			tracker.reports = make(map[callSite]int)
		}
		site := callSite{node, value}
		if tracker.reports[site] == tracker.callLimit {
			return
		}
		tracker.reports[site]++
	}
	tracker.emit(callback, node)
}

func (tracker *Tracker) emit(callback func(*ast.Node), node *ast.Node) {
	if callback != nil {
		if tracker.current != nil {
			tracker.current.blocked = false
		}
		callback(node)
	}
}

type referenceNamesKey struct{}

// GlobalObjectNames are the conventional global-object identifiers followed by
// ESLint's ReferenceTracker in upstream order.
var GlobalObjectNames = [...]string{"global", "globalThis", "self", "window"}

// SourceMayUseGlobal checks the declared roots that can reach name, including
// global objects with computed properties that do not spell the name directly.
func SourceMayUseGlobal(ctx rule.RuleContext, name string) bool {
	var names [len(GlobalObjectNames) + 1]string
	n := 0
	if ctx.Globals.Access(name).IsDeclared() {
		names[n] = name
		n++
	}
	for _, root := range GlobalObjectNames {
		if ctx.Globals.Access(root).IsDeclared() {
			names[n] = root
			n++
		}
	}
	return utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, names[:n]...)
}

// New follows API aliases using existing name and symbol indexes.
// The linter supplies ctx.Refs; the selective name index is shared across consumers per file.
func New(ctx rule.RuleContext) *Tracker {
	names := rule.CachedByFile(ctx, referenceNamesKey{}, func() *globalNameIndex {
		return newGlobalNameIndex(ctx.SourceFile)
	})
	return &Tracker{ctx: ctx, names: names}
}

// NewForReports follows ordered calls and constructors with bounded duplicates.
// General-purpose trackers can have callbacks that continue the traversal.
func NewForReports(ctx rule.RuleContext) *Tracker {
	tracker := New(ctx)
	tracker.callLimit = maxCallPaths
	return tracker
}

// NewForStableReads follows unwritten aliases with a direct initializer.
// A read can merit a diagnostic even when its execution order is unknown.
func NewForStableReads(ctx rule.RuleContext) *Tracker {
	tracker := New(ctx)
	tracker.aliases = declaredAliases
	return tracker
}

// NewForReplacement additionally requires that lookup and initialization
// cannot supply a different value, including along intermediate aliases.
func NewForReplacement(ctx rule.RuleContext) *Tracker {
	tracker := New(ctx)
	tracker.aliases = replacementAliases
	tracker.blockCopies = scopeanalysis.BlockFunctions(ctx)
	return tracker
}

// PreloadGlobals indexes declared names in a single AST pass. Large batches
// such as builtins should not scan the source text once per name.
func (tracker *Tracker) PreloadGlobals(names ...string) {
	if tracker == nil || tracker.names == nil || tracker.names.allIndexed || len(names) == 0 {
		return
	}
	var active []string
	for _, name := range names {
		if name == "" || !tracker.ctx.Globals.Access(name).IsDeclared() {
			continue
		}
		if tracker.names.refsByName != nil {
			if _, ok := tracker.names.refsByName[name]; ok {
				continue
			}
		}
		active = append(active, name)
	}
	if len(active) > 0 {
		tracker.names.ensureNames(active)
	}
}

// HasGlobalReferenceCandidates reports whether the file contains any
// reference-position identifier for declared global name.
func (tracker *Tracker) HasGlobalReferenceCandidates(name string) bool {
	if tracker == nil || !tracker.ctx.Globals.Access(name).IsDeclared() {
		return false
	}
	return len(tracker.names.refsForName(name)) > 0
}

// HasGlobalObjectCandidate reports whether any reference-position identifier
// for declared global-object name could potentially reach one of the property
// names in watchedProperties (either via a matching static property access or
// via aliasing, destructuring, element access, etc.). Returns false when every
// occurrence is an unwatched static property access or type-only reference.
func (tracker *Tracker) HasGlobalObjectCandidate(name string, watchedProperties map[string]bool) bool {
	if tracker == nil || !tracker.ctx.Globals.Access(name).IsDeclared() {
		return false
	}
	for _, ref := range tracker.names.refsForName(name) {
		if !isUnwatchedStaticPropertyRead(ref, watchedProperties) {
			return true
		}
	}
	return false
}

func isUnwatchedStaticPropertyRead(ref *ast.Node, watchedProperties map[string]bool) bool {
	parent := ref.Parent
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindPropertyAccessExpression:
		pae := parent.AsPropertyAccessExpression()
		if pae != nil && pae.Expression == ref {
			name := pae.Name()
			return name == nil || name.Kind != ast.KindIdentifier || !watchedProperties[name.Text()]
		}
	case ast.KindTypeReference, ast.KindTypeQuery:
		return true
	case ast.KindQualifiedName:
		if !utils.IsHeritageQualifiedName(parent) {
			return true
		}
		qn := parent.AsQualifiedName()
		return qn != nil && qn.Left == ref && (qn.Right == nil || !watchedProperties[qn.Right.Text()])
	}
	return false
}

// GlobalCallCounts counts up to maxCallPaths per invocation. Both RegExp rules use
// the same read-only result and inspect each call once before reporting.
func GlobalCallCounts(ctx rule.RuleContext, name string) map[*ast.Node]int {
	type callsKey struct {
		name    string
		globals rule.Globals
	}
	return rule.CachedByFile(ctx, callsKey{name, ctx.Globals}, func() map[*ast.Node]int {
		var calls map[*ast.Node]int
		record := func(node *ast.Node) {
			if calls == nil {
				calls = make(map[*ast.Node]int)
			}
			calls[node]++
		}
		NewForReports(ctx).TrackGlobals(map[string]*Trace{name: {Call: record, Construct: record}})
		return calls
	})
}

// TrackGlobals follows unmodified configured globals and their global-object properties.
func (tracker *Tracker) TrackGlobals(globals map[string]*Trace) {
	tracker.trackGlobals(&Trace{Properties: globals})
}

func (tracker *Tracker) trackGlobals(globalObject *Trace) {
	globals := globalObject.Properties
	if len(globals) == 0 {
		return
	}
	sortedNames := slices.Sorted(maps.Keys(globals))
	preload := make([]string, 0, len(sortedNames)+len(GlobalObjectNames))
	preload = append(preload, sortedNames...)
	preload = append(preload, GlobalObjectNames[:]...)
	tracker.PreloadGlobals(preload...)

	for _, name := range sortedNames {
		tracker.TrackGlobal(name, globals[name])
	}
	for _, name := range GlobalObjectNames {
		tracker.TrackGlobal(name, globalObject)
	}
}

// TrackGlobal follows one unmodified configured global. Callers may select
// their own global-object roots and traversal order.
func (tracker *Tracker) TrackGlobal(name string, value *Trace) {
	if value == nil || !tracker.ctx.Globals.Access(name).IsDeclared() {
		return
	}
	var first *ast.Node
	var rest []*ast.Node
	for _, reference := range tracker.names.refsForName(name) {
		// Deleting a global name can remove the corresponding property.
		// Keep the reference visible to diagnostic-only walks.
		if utils.IsWriteReference(reference) || value.Write != nil && isDeleteTarget(reference) {
			if tracker.isGlobalReference(reference) {
				if value.Write != nil {
					value.Write()
				}
				return
			}
			continue
		}
		// A with object or a legacy block function can supply a different value.
		if tracker.aliases == replacementAliases &&
			(reference.Flags&ast.NodeFlagsInWithStatement != 0 || tracker.blockCopies.Affects(reference, name)) {
			continue
		}
		if traceCanIgnoreReference(reference, value) {
			continue
		}
		if !tracker.isGlobalReference(reference) {
			continue
		}
		if first == nil {
			first = reference
		} else {
			rest = append(rest, reference)
		}
	}
	if first == nil {
		return
	}
	tracker.emit(value.Read, first)
	tracker.TrackExpression(first, value)
	for _, reference := range rest {
		tracker.emit(value.Read, reference)
		tracker.TrackExpression(reference, value)
	}
}

// traceCanIgnoreReference reports whether a non-write reference cannot produce
// any callback or alias flow under value, allowing TrackGlobal to skip scope
// resolution for common non-matching shapes such as `Math.max(...)`,
// `window.setTimeout(...)`, `new Error(...)`, `String(x)`, or `x: Array<T>`.
func traceCanIgnoreReference(ref *ast.Node, value *Trace) bool {
	// An unlisted property can hold a method installed on this receiver.
	if value.Read != nil || value.Write != nil && len(value.Properties) != 0 {
		return false
	}
	parent := ref.Parent
	if parent == nil {
		return true
	}
	switch parent.Kind {
	case ast.KindPropertyAccessExpression:
		pae := parent.AsPropertyAccessExpression()
		if pae != nil && pae.Expression == ref {
			if len(value.Properties) == 0 {
				return true
			}
			name := pae.Name()
			return name == nil || name.Kind != ast.KindIdentifier || value.Properties[name.Text()] == nil
		}
	case ast.KindElementAccessExpression:
		eae := parent.AsElementAccessExpression()
		if eae != nil && eae.Expression == ref && len(value.Properties) == 0 {
			return true
		}
	case ast.KindCallExpression:
		if parent.AsCallExpression().Expression == ref && value.Call == nil {
			return true
		}
	case ast.KindNewExpression:
		if parent.AsNewExpression().Expression == ref && value.Construct == nil {
			return true
		}
	case ast.KindTypeReference, ast.KindTypeQuery:
		return true
	case ast.KindQualifiedName:
		return len(value.Properties) == 0 || !utils.IsHeritageQualifiedName(parent)
	}
	return false
}

// TrackExpression follows a known value from an expression. It does not emit
// a Read for the seed itself; module adapters own those import/load events.
func (tracker *Tracker) TrackExpression(node *ast.Node, value *Trace) {
	if node == nil || !value.followsValue() {
		return
	}
	for node.Parent != nil && referenceValuePassesThrough(node, node.Parent) {
		if tracker.aliases != possibleAliases && !ast.IsOuterExpression(node.Parent, ast.OEKParentheses|ast.OEKAssertions|ast.OEKExpressionsWithTypeArguments) {
			return
		}
		node = node.Parent
	}
	parent := node.Parent
	if parent == nil {
		return
	}

	if tracker.writes != nil && value.Write != nil {
		if tracker.escapesReceiver(node, value) {
			value.Write()
			return
		}
		if coercesReceiver(node, parent) {
			tracker.recordConversion(value)
		}
	}

	if object, property := utils.MemberExpressionParts(parent); object == node {
		if utils.IsInJsxTagName(parent) {
			return
		}
		var name string
		var ok bool
		if parent.Kind == ast.KindElementAccessExpression {
			name, ok = tracker.propertyNames().EvalAccessExpressionName(parent)
		} else if property != nil {
			name, ok = utils.GetStaticPropertyName(property)
		}
		if value.Write != nil {
			switch {
			case utils.IsWriteReference(parent) || isDeleteTarget(parent):
				tracker.recordMember(value, name, ok, memberWritten)
			case tracker.writes != nil && isMethodCall(parent):
				tracker.recordMethodCall(value, name, ok, parent)
			}
		}
		// Recording a possible call on the receiver does not account for
		// its result. An unknown key can also read any tracked member.
		if !ok && value.Write != nil {
			for _, child := range value.Properties {
				tracker.trackProjection(parent, child)
			}
		}
		if next := tracker.memberTrace(value, name, ok); next != nil {
			tracker.emit(next.Read, parent)
			tracker.TrackExpression(parent, next)
		}
		return
	}

	// Collect function values before dispatching indirect calls.
	if writes := tracker.writes; writes != nil {
		if fn := writes.functions[value]; fn != nil {
			writes.callees[node] = append(writes.callees[node], fn)
		}
	}

	switch parent.Kind {
	case ast.KindCallExpression, ast.KindNewExpression:
		if parent.Expression() == node {
			tracker.invoke(parent, value)
		} else if tracker.writes != nil {
			tracker.checkUse(node, value, receiverUse)
		}
	case ast.KindArrayLiteralExpression, ast.KindPropertyAssignment, ast.KindSpreadElement, ast.KindSpreadAssignment:
		if tracker.writes != nil {
			tracker.checkUse(node, value, receiverUse)
		}
	case ast.KindBinaryExpression:
		if tracker.aliases != possibleAliases {
			return
		}
		binary := parent.AsBinaryExpression()
		if binary != nil && binary.Right == node && binary.OperatorToken != nil && ast.IsAssignmentOperator(binary.OperatorToken.Kind) {
			tracker.TrackBinding(binary.Left, value)
			if !utils.IsDefaultValueInDestructuringAssignment(parent) {
				tracker.TrackExpression(parent, value)
			}
		}
	case ast.KindVariableDeclaration, ast.KindParameter, ast.KindBindingElement:
		if tracker.aliases != possibleAliases && parent.Kind != ast.KindVariableDeclaration {
			return
		}
		if parent.Initializer() == node {
			tracker.TrackBinding(parent.Name(), value)
		}
	case ast.KindShorthandPropertyAssignment:
		if tracker.aliases != possibleAliases {
			return
		}
		property := parent.AsShorthandPropertyAssignment()
		if tracker.writes != nil && property.Name() == node {
			tracker.checkUse(node, value, receiverUse)
		} else if property.ObjectAssignmentInitializer == node {
			tracker.TrackBinding(property.Name(), value)
		}
	}
}

// TrackBinding follows a known value assigned to an identifier or pattern.
// Import adapters may seed a declaration name through this same entry point.
func (tracker *Tracker) TrackBinding(node *ast.Node, value *Trace) {
	tracker.trackBinding(node, value, receiverUse)
}

func (tracker *Tracker) trackBinding(node *ast.Node, value *Trace, kind valueUse) {
	if tracker.writes != nil {
		node = utils.SkipAssertionsAndParens(node)
	} else {
		node = ast.SkipParentheses(node)
	}
	if node == nil || !value.followsValue() {
		return
	}
	switch node.Kind {
	case ast.KindIdentifier:
		tracker.trackIdentifier(node, value, kind)
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		if tracker.writes != nil && value.Write != nil {
			tracker.trackStore(utils.AccessExpressionObject(node), value, containerUse)
		}
	case ast.KindObjectBindingPattern, ast.KindObjectLiteralExpression:
		for _, element := range ast.GetElementsOfBindingOrAssignmentPattern(node) {
			target := ast.GetTargetOfBindingOrAssignmentElement(element)
			if ast.GetRestIndicatorOfBindingOrAssignmentElement(element) != nil {
				if tracker.writes != nil && value.Write != nil {
					tracker.trackBinding(target, value, copiedUse)
				}
				continue
			}
			propertyName := ast.TryGetPropertyNameOfBindingOrAssignmentElement(element)
			if propertyName == nil {
				continue
			}
			name, ok := tracker.staticPropertyName(propertyName)
			if !ok && value.Write != nil {
				for _, child := range value.Properties {
					tracker.TrackBinding(target, child)
				}
			}
			if next := tracker.memberTrace(value, name, ok); next != nil {
				tracker.emit(next.Read, element)
				tracker.TrackBinding(target, next)
			}
		}
	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		if binary != nil && binary.OperatorToken != nil && binary.OperatorToken.Kind == ast.KindEqualsToken {
			tracker.trackBinding(binary.Left, value, kind)
		}
	}
}

func (tracker *Tracker) trackIdentifier(identifier *ast.Node, value *Trace, kind valueUse) {
	var key variableKey
	if utils.IsDeclarationIdentifier(identifier) {
		key.symbol = utils.BindingNameSymbol(identifier)
	} else {
		if tracker.aliases != possibleAliases {
			return
		}
		// Upstream looks up the nearest lexical variable for an assignment
		// target, including a type parameter. Reads use value resolution.
		key = tracker.resolveVariableKey(identifier, bindingResolutionMeaning|ast.SymbolFlagsType)
	}
	if tracker.writes != nil && tracker.aliases == possibleAliases {
		tracker.followBinding(key, identifier, value, kind)
	} else if key != (variableKey{}) {
		tracker.trackVariable(key, identifier, value)
	}
}

func (tracker *Tracker) resolveVariableKey(identifier *ast.Node, meaning ast.SymbolFlags) variableKey {
	// Writes affect the runtime binding. Type parameters and erased
	// namespaces can shadow an ESLint variable without intercepting a write.
	var symbol *ast.Symbol
	if tracker.writes != nil {
		symbol = tracker.ctx.Refs.ResolveInFile(identifier)
	} else {
		symbol = tracker.ctx.Refs.ResolveInFileWithMeaning(identifier, meaning)
	}
	name := identifier.AsIdentifier().Text
	// A type-only namespace can merge with the local proxy for an
	// exported variable. Its reads are indexed under the exported value.
	if symbol != nil && symbol.Flags()&ast.SymbolFlagsValue == 0 {
		if exported := symbol.ExportSymbol(); exported != nil && exported.Flags()&ast.SymbolFlagsValue != 0 {
			symbol = exported
		}
	}
	if name == "arguments" && symbol != nil && len(symbol.Declarations()) == 0 {
		// Only non-arrow functions introduce arguments. Computed method
		// names are evaluated outside the method's parameter and body scopes.
		for n := identifier; n.Parent != nil; n = n.Parent {
			fn := n.Parent
			if ast.IsFunctionLikeDeclaration(fn) && !ast.IsArrowFunction(fn) &&
				(n == fn.Body() || n.Kind == ast.KindParameter) {
				return variableKey{owner: fn, name: name}
			}
		}
	}
	// A write without a local binding can escape through a global property.
	if tracker.writes != nil {
		return variableKey{symbol: symbol}
	}
	if tracker.names != nil {
		tracker.names.ensureModuleDecls()
		if blocks := tracker.names.blockNamespaces[name]; len(blocks) > 0 {
			if nsBlock := innermostEnclosingBlock(blocks, identifier); nsBlock != nil {
				bindingScope := symbolBindingScope(symbol, name)
				if bindingScope == nil || ast.IsNodeDescendantOf(nsBlock.Parent, bindingScope) {
					return variableKey{owner: nsBlock, name: name}
				}
			}
		}
	}
	if symbol == nil && tracker.ctx.Globals.Access(name).IsDeclared() && tracker.isGlobalReference(identifier) {
		return variableKey{owner: tracker.ctx.SourceFile.AsNode(), name: name}
	}
	return variableKey{symbol: symbol}
}

// replacementScope returns the region where the alias initializer is definite.
// The caller has already verified that identifier is a declaration name.
func (tracker *Tracker) replacementScope(identifier *ast.Node, key variableKey, value *Trace, refs []*ast.Node) *ast.Node {
	// A script var can be reassigned through a property of the global
	// object without a single write reference to its identifier.
	if tracker.aliases == replacementAliases && tracker.isScriptProperty(key.symbol) {
		return nil
	}
	declaration := identifier.Parent
	for _, other := range key.symbol.Declarations() {
		if other != declaration && utils.LexicalBlockOfNamespace(other) == nil &&
			ast.GetMeaningFromDeclaration(other)&ast.SemanticMeaningValue != 0 {
			return nil
		}
	}
	for declaration.Kind == ast.KindBindingElement {
		if declaration.Initializer() != nil {
			return nil
		}
		declaration = declaration.Parent.Parent
	}
	if declaration.Kind != ast.KindVariableDeclaration || declaration.Initializer() == nil {
		return nil
	}
	for _, ref := range refs {
		if !utils.IsWriteReference(ref) {
			continue
		}
		if tracker.resolveVariableKey(ref, bindingResolutionMeaning) != key {
			continue
		}
		if ref.Pos() < declaration.End() || !tracker.trackBoundSources(ref, value) {
			return nil
		}
	}
	return initializerScope(declaration)
}

func initializerScope(declaration *ast.Node) *ast.Node {
	stmt := declaration.Parent.Parent
	if declaration.Parent.Flags&ast.NodeFlagsBlockScoped != 0 {
		// A switch can enter another clause without running this initializer.
		if ast.IsVariableStatement(stmt) {
			return stmt.Parent
		}
		return stmt
	}
	// A plain block runs unconditionally within its enclosing list. A var
	// initializer inside a branch, loop body or switch clause may be skipped.
	for ast.IsBlock(stmt.Parent) {
		stmt = stmt.Parent
	}
	switch stmt.Parent.Kind {
	case ast.KindSourceFile, ast.KindModuleBlock, ast.KindCaseClause, ast.KindDefaultClause:
		return stmt.Parent
	}
	return stmt
}

// CanReplaceRead checks the global names introduced by an edit and the keys
// and binding it removes. A known key can still run code, as in (i++, "NaN").
func (tracker *Tracker) CanReplaceRead(expr *ast.Node, globals ...string) bool {
	for _, name := range globals {
		if tracker.blockCopies.Affects(expr, name) ||
			!tracker.ctx.Refs.IsGlobalNameReference(expr, name, ast.SymbolFlagsValue|ast.SymbolFlagsAlias) {
			return false
		}
	}
	const wrappers = ast.OEKParentheses | ast.OEKAssertions | ast.OEKExpressionsWithTypeArguments
	ref := ast.SkipOuterExpressions(expr, wrappers)
	for ast.IsAccessExpression(ref) {
		if ast.IsElementAccessExpression(ref) && !isLiteralStringKey(ref.AsElementAccessExpression().ArgumentExpression) {
			return false
		}
		ref = ast.SkipOuterExpressions(ref.Expression(), wrappers)
	}
	if !ast.IsIdentifier(ref) {
		return false
	}
	symbol := tracker.resolveVariableKey(ref, bindingResolutionMeaning).symbol
	return symbol == nil || symbol.ValueDeclaration() != nil &&
		tracker.initializedAt(ast.GetRootDeclaration(symbol.ValueDeclaration()), ref)
}

// Even unary + or template interpolation can invoke user-defined conversions.
func isLiteralStringKey(key *ast.Node) bool {
	key = utils.SkipAssertionsAndParens(key)
	if utils.IsPlusBinaryExpression(key) {
		binary := key.AsBinaryExpression()
		return isLiteralStringKey(binary.Left) && isLiteralStringKey(binary.Right)
	}
	return ast.IsStringLiteralLike(key)
}

// Passing a local function as a callback is safe if every use follows
// initialization. A later switch clause can skip the initializer entirely.
func (tracker *Tracker) initializedAt(decl, ref *ast.Node) bool {
	root := cfg.RootOf(decl)
	for fn := cfg.RootOf(ref); fn != nil && fn != root; fn = cfg.RootOf(fn) {
		hoisted := ast.IsFunctionDeclaration(fn) && ast.IsNodeDescendantOf(decl, fn.Parent)
		if hoisted || fn.End() <= decl.Pos() && cfg.RootOf(fn) == root {
			afterInit := initializerScope(decl).Loc.WithPos(decl.End())
			return tracker.localUseRange(fn).ContainedBy(afterInit)
		}
	}
	return ref.Pos() >= decl.End()
}

// Scan references once even when a function reads many captured aliases.
func (tracker *Tracker) localUseRange(fn *ast.Node) core.TextRange {
	if uses, ok := tracker.localUseRanges[fn]; ok {
		return uses
	}
	root := cfg.RootOf(fn)
	uses := core.UndefinedTextRange()
	for _, ref := range tracker.localFunctionReferences(fn) {
		if ast.IsExportSpecifier(ref.Parent) || !cfg.RunsSynchronouslyIn(ref, root) {
			uses = core.UndefinedTextRange()
			break
		}
		if !uses.IsValid() {
			uses = ref.Loc
		} else {
			uses = core.NewTextRange(min(uses.Pos(), ref.Pos()), max(uses.End(), ref.End()))
		}
	}
	if tracker.localUseRanges == nil {
		tracker.localUseRanges = make(map[*ast.Node]core.TextRange)
	}
	tracker.localUseRanges[fn] = uses
	return uses
}

// Global and exported bindings can also be reached as properties. A
// non-strict function can use arguments to call itself or change parameters.
func (tracker *Tracker) localFunctionReferences(fn *ast.Node) []*ast.Node {
	decl := fn
	if ast.IsFunctionExpression(fn) || ast.IsArrowFunction(fn) {
		decl = utils.OutermostTransparentExpression(fn).Parent
		if !ast.IsVariableDeclaration(decl) || !ast.IsIdentifier(decl.Name()) {
			return nil
		}
	} else if !ast.IsFunctionDeclaration(fn) {
		return nil
	}
	ctx := tracker.ctx
	if decl.Name() == nil || ast.GetCombinedModifierFlags(decl)&ast.ModifierFlagsExport != 0 ||
		!ctx.Refs.HasNonGlobalProgramScope() && ctx.SourceFile.Locals.Get(decl.Name().Text()) == decl.Symbol() {
		return nil
	}
	if fn.Body() == nil || !ast.IsArrowFunction(fn) && !utils.IsInStrictModeWithSourceType(fn.Body(), ctx.SourceFile, ctx.LanguageOptions.EffectiveSourceType()) {
		return nil
	}
	refs := ctx.Refs.References(decl.Symbol())
	// A named expression can call itself through a separate inner binding.
	if ast.IsFunctionExpression(fn) && fn.Name() != nil {
		refs = slices.Concat(refs, ctx.Refs.References(fn.Symbol()))
	}
	return refs
}

func (tracker *Tracker) trackVariable(key variableKey, identifier *ast.Node, value *Trace) {
	parent := tracker.current
	if active := tracker.variableStack[key]; active != nil {
		if active != parent {
			active.waiting = append(active.waiting, parent)
			// A property can lead back to its receiver (e.g. g.RegExp).
			// This blocks the other trace only until the receiver returns.
			if active.trace != value {
				active.receiverCycle = true
			}
		}
		return
	}
	if tracker.variableStack == nil {
		tracker.variableStack = make(map[variableKey]*aliasWalk)
		tracker.memo = make(map[aliasTrace]*aliasWalk)
	}
	pair := aliasTrace{key, value}
	walk := tracker.memo[pair]
	if walk == nil {
		walk = &aliasWalk{trace: value, references: tracker.references(key, identifier, value)}
		tracker.memo[pair] = walk
	}
	if !walk.blocked {
		walk.blocked = true
		tracker.variableStack[key] = walk
		tracker.current = walk
		for _, reference := range walk.references {
			tracker.TrackExpression(reference, value)
		}
		tracker.current = parent
		delete(tracker.variableStack, key)
		if !walk.blocked || walk.receiverCycle {
			walk.releaseCallers()
			walk.receiverCycle = false
		}
	}
	if parent != nil && parent.blocked {
		if walk.blocked {
			walk.waiting = append(walk.waiting, parent)
		} else {
			parent.blocked = false
		}
	}
}

func (tracker *Tracker) references(key variableKey, identifier *ast.Node, value *Trace) []*ast.Node {
	// Non-instantiated namespaces lack SymbolFlagsValue (so RefStore.References
	// does not index expression reads for them), and block-nested namespaces
	// hoisted or detached by tsgo's binder are not cleanly indexed under one
	// RefStore symbol. Fall back to the selective name index in both cases.
	useRefStore := key.owner == nil &&
		key.symbol.Flags()&(ast.SymbolFlagsValue|ast.SymbolFlagsAlias) != 0
	var references []*ast.Node
	if useRefStore {
		references = tracker.ctx.Refs.References(key.symbol)
	} else {
		references = tracker.names.refsForName(identifier.Text())
	}
	// Check the original references before filtering out writes for traversal.
	var scope, decl *ast.Node
	if tracker.aliases != possibleAliases {
		scope = tracker.replacementScope(identifier, key, value, references)
		if scope == nil {
			return nil
		}
		decl = ast.GetRootDeclaration(identifier.Parent)
	}
	if tracker.names != nil {
		tracker.names.ensureModuleDecls()
	}
	checkKey := !useRefStore ||
		key.symbol.Flags()&ast.SymbolFlagsModule != 0 ||
		tracker.names == nil ||
		tracker.names.hasModuleDecl

	var reads []*ast.Node
	for _, reference := range references {
		if ast.IsWriteOnlyAccess(reference) || scope != nil && !ast.IsNodeDescendantOf(reference, scope) {
			continue
		}
		if checkKey && tracker.resolveVariableKey(reference, bindingResolutionMeaning) != key {
			continue
		}
		switch tracker.aliases {
		case declaredAliases:
			// An earlier callback body may run later. A synchronous read
			// before the initializer cannot see this value.
			if reference.Pos() < decl.End() && cfg.RunsSynchronouslyIn(reference, cfg.RootOf(decl)) {
				continue
			}
		case replacementAliases:
			// An early var read can silently pass undefined to another alias.
			if utils.CrossesWithScope(reference, key.symbol) || tracker.blockCopies.Affects(reference, reference.Text()) ||
				(decl.Parent.Flags&ast.NodeFlagsBlockScoped == 0 || reference.Pos() < decl.End()) && !tracker.initializedAt(decl, reference) {
				continue
			}
		}
		reads = append(reads, reference)
	}
	return reads
}

func innermostEnclosingBlock(blocks []*ast.Node, location *ast.Node) *ast.Node {
	var best *ast.Node
	for _, block := range blocks {
		if !ast.IsNodeDescendantOf(location, block) {
			continue
		}
		if best == nil || block.Pos() > best.Pos() || (block.Pos() == best.Pos() && block.End() < best.End()) {
			best = block
		}
	}
	return best
}

func symbolBindingScope(symbol *ast.Symbol, name string) *ast.Node {
	if symbol == nil || len(symbol.Declarations()) == 0 {
		return nil
	}
	decl := symbol.Declarations()[0]
	if (decl.Kind == ast.KindFunctionExpression || decl.Kind == ast.KindClassExpression) &&
		decl.Symbol() == symbol {
		return decl
	}
	for cur := decl.Parent; cur != nil; cur = cur.Parent {
		if locals := cur.Locals(); locals != nil && locals.Get(name) == symbol {
			return cur
		}
		if owner := cur.Symbol(); owner != nil && owner.Exports() != nil {
			if owner.Exports().Get(name) == symbol || owner.Exports().Get(ast.InternalSymbolNameDefault) == symbol {
				return cur
			}
		}
	}
	return nil
}

func (tracker *Tracker) staticPropertyName(node *ast.Node) (string, bool) {
	if node != nil && (node.Kind == ast.KindComputedPropertyName || node.Kind == ast.KindNoSubstitutionTemplateLiteral) {
		return tracker.propertyNames().EvalPropertyName(node)
	}
	return utils.GetStaticPropertyName(node)
}

func (tracker *Tracker) propertyNames() *staticeval.StaticStringEvaluator {
	if tracker.propertyEvaluator == nil {
		if tracker.aliases != possibleAliases {
			tracker.propertyEvaluator = staticeval.NewStaticStringEvaluatorForLiteralKeys()
		} else {
			tracker.propertyEvaluator = staticeval.NewStaticStringEvaluatorWithoutScope()
		}
	}
	return tracker.propertyEvaluator
}

func (tracker *Tracker) isGlobalReference(identifier *ast.Node) bool {
	if tracker.ctx.Refs != nil {
		return tracker.ctx.Refs.IsGlobalReference(identifier)
	}
	return !utils.IsShadowed(identifier, identifier.Text())
}

func referenceValuePassesThrough(node *ast.Node, parent *ast.Node) bool {
	if ast.IsOuterExpression(parent, ast.OEKParentheses|ast.OEKAssertions|ast.OEKExpressionsWithTypeArguments) {
		return parent.Expression() == node
	}
	if parent.Kind == ast.KindConditionalExpression {
		conditional := parent.AsConditionalExpression()
		return conditional.WhenTrue == node || conditional.WhenFalse == node
	}
	if parent.Kind == ast.KindBinaryExpression {
		binary := parent.AsBinaryExpression()
		if binary == nil || binary.OperatorToken == nil {
			return false
		}
		if ast.IsLogicalOrCoalescingBinaryOperator(binary.OperatorToken.Kind) {
			return binary.Left == node || binary.Right == node
		}
		return binary.OperatorToken.Kind == ast.KindCommaToken && binary.Right == node
	}
	return false
}
