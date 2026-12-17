package new_for_builtins

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/referencetracker"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

const (
	// An unresolved property write on a global object may affect any builtin.
	allBuiltins                  = "*"
	messageIDEnforce             = "enforce"
	messageIDDisallow            = "disallow"
	messageIDDisallowCallOrNew   = "disallowCallOrNew"
	messageIDErrorDate           = "error-date"
	messageIDSuggestionDate      = "suggestion-date"
	messageDateDescription       = "Use `String(new Date())` instead of `Date()`."
	messageDateSuggestion        = "Switch to `String(new Date())`."
	replacementStringNewDateCall = "String(new Date())"
)

var NewForBuiltinsRule = rule.Rule{
	Name:   "unicorn/new-for-builtins",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !sourceMayUseBuiltin(ctx.SourceFile) {
			return nil
		}

		matches, writes := collectBuiltinCalls(ctx)
		if len(matches) == 0 {
			return nil
		}

		return rule.RuleListeners{
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				reporter := builtinReporter{ctx: ctx, writes: writes}
				for _, match := range matches {
					reporter.report(match)
				}
			},
		}
	},
}

var enforceNewBuiltins = []string{
	"Object",
	"Array",
	"ArrayBuffer",
	"DataView",
	"Date",
	"Function",
	"Map",
	"WeakMap",
	"Set",
	"WeakSet",
	"Promise",
	"RegExp",
	"SharedArrayBuffer",
	"Proxy",
	"WeakRef",
	"FinalizationRegistry",
	"DisposableStack",
	"AsyncDisposableStack",
	// builtin-errors.js order
	"Error",
	"EvalError",
	"RangeError",
	"ReferenceError",
	"SyntaxError",
	"TypeError",
	"URIError",
	"AggregateError",
	"SuppressedError",
	// Intl.*
	"Intl.Collator",
	"Intl.DateTimeFormat",
	"Intl.DisplayNames",
	"Intl.DurationFormat",
	"Intl.ListFormat",
	"Intl.Locale",
	"Intl.NumberFormat",
	"Intl.PluralRules",
	"Intl.RelativeTimeFormat",
	"Intl.Segmenter",
	// Temporal.*
	"Temporal.Duration",
	"Temporal.Instant",
	"Temporal.PlainDate",
	"Temporal.PlainDateTime",
	"Temporal.PlainMonthDay",
	"Temporal.PlainTime",
	"Temporal.PlainYearMonth",
	"Temporal.ZonedDateTime",
	// WebAssembly.*
	"WebAssembly.Module",
	"WebAssembly.Instance",
	"WebAssembly.Memory",
	"WebAssembly.Table",
	"WebAssembly.Global",
	"WebAssembly.Tag",
	"WebAssembly.Exception",
	"WebAssembly.CompileError",
	"WebAssembly.LinkError",
	"WebAssembly.RuntimeError",
	// typed-array.js order
	"Int8Array",
	"Uint8Array",
	"Uint8ClampedArray",
	"Int16Array",
	"Uint16Array",
	"Int32Array",
	"Uint32Array",
	"Float16Array",
	"Float32Array",
	"Float64Array",
	"BigInt64Array",
	"BigUint64Array",
}

var disallowNewBuiltins = []string{
	"BigInt",
	"Boolean",
	"Number",
	"String",
	"Symbol",
}

var disallowCallOrNewBuiltins = []string{
	"Temporal.Now",
	"WebAssembly",
	"WebAssembly.JSTag",
}

type builtinSpec struct {
	name      string
	parts     []string
	call      bool
	construct bool
	kind      builtinCallKind
	groupRank uint8
	specOrder uint16
}

type builtinCallKind uint8

const (
	builtinCallEnforceNew builtinCallKind = iota
	builtinCallDisallowNew
	builtinCallDisallowCallOrNew
)

type builtinCallMatch struct {
	node       *ast.Node
	name       string
	kind       builtinCallKind
	groupRank  uint8
	sourceRank uint8
	specOrder  uint16
}

func compareBuiltinCallMatch(a, b builtinCallMatch) int {
	if c := cmp.Compare(a.node.Pos(), b.node.Pos()); c != 0 {
		return c
	}
	if c := cmp.Compare(a.groupRank, b.groupRank); c != 0 {
		return c
	}
	if c := cmp.Compare(a.sourceRank, b.sourceRank); c != 0 {
		return c
	}
	return cmp.Compare(a.specOrder, b.specOrder)
}

var (
	builtinSpecsByRoot = func() map[string][]builtinSpec {
		byRoot := make(map[string][]builtinSpec)
		add := func(names []string, call bool, construct bool, kind builtinCallKind, groupRank uint8) {
			// Upstream ReferenceTracker iterates direct roots in Object.keys
			// order and each root's references in source order, so members
			// sharing a root (Intl.*, Temporal.*, WebAssembly.*) share one
			// rootOrder and keep source arrival order during the stable sort.
			firstRootOrder := make(map[string]uint16, len(names))
			for i, name := range names {
				parts := strings.Split(name, ".")
				rootOrder, ok := firstRootOrder[parts[0]]
				if !ok {
					rootOrder = uint16(i)
					firstRootOrder[parts[0]] = rootOrder
				}
				byRoot[parts[0]] = append(byRoot[parts[0]], builtinSpec{
					name:      name,
					parts:     parts,
					call:      call,
					construct: construct,
					kind:      kind,
					groupRank: groupRank,
					specOrder: rootOrder,
				})
			}
		}
		// Match upstream eslint-plugin-unicorn's four GlobalReferenceTracker passes:
		// 0: disallowNew (construct), 1: enforceNew (call), 2: disallowCallOrNew (call/construct).
		add(disallowNewBuiltins, false, true, builtinCallDisallowNew, 0)
		add(enforceNewBuiltins, true, false, builtinCallEnforceNew, 1)
		add(disallowCallOrNewBuiltins, true, true, builtinCallDisallowCallOrNew, 2)
		return byRoot
	}()

	sortedBuiltinRoots = func() []string {
		roots := make([]string, 0, len(builtinSpecsByRoot))
		for root := range builtinSpecsByRoot {
			roots = append(roots, root)
		}
		slices.Sort(roots)
		return roots
	}()

	builtinRootSet = func() map[string]bool {
		roots := make(map[string]bool, len(preloadBuiltinNames))
		for _, root := range preloadBuiltinNames {
			roots[root] = true
		}
		return roots
	}()

	preloadBuiltinNames = func() []string {
		names := make([]string, 0, len(sortedBuiltinRoots)+len(referencetracker.GlobalObjectNames))
		names = append(names, sortedBuiltinRoots...)
		names = append(names, referencetracker.GlobalObjectNames[:]...)
		return names
	}()

	// Descriptions are immutable and depend only on the builtin name. Keep the
	// per-diagnostic Data map independent, but avoid repeating fmt work for every
	// matching call in large/generated files.
	enforceMessageDescriptions = buildMessageDescriptions(enforceNewBuiltins, func(name string) string {
		return fmt.Sprintf("Use `new %s()` instead of `%s()`.", name, name)
	})
	disallowMessageDescriptions = buildMessageDescriptions(disallowNewBuiltins, func(name string) string {
		return fmt.Sprintf("Use `%s()` instead of `new %s()`.", name, name)
	})
	disallowCallOrNewMessageDescriptions = buildMessageDescriptions(disallowCallOrNewBuiltins, func(name string) string {
		return fmt.Sprintf("`%s` is not a function or constructor.", name)
	})
)

func sourceMayUseBuiltin(sourceFile *ast.SourceFile) bool {
	if sourceFile == nil || sourceFile.AsNode().Kind != ast.KindSourceFile {
		return true
	}
	// Only an identifier can be the root of a reference followed by this rule.
	// Walk the AST directly with early exit instead of scanning 50+ builtin
	// names against the raw source text or building SourceFile's identifier set.
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node.Kind == ast.KindIdentifier && builtinRootSet[node.Text()] {
			return true
		}
		return node.ForEachChild(visit)
	}
	return visit(sourceFile.AsNode())
}

func collectBuiltinCalls(ctx rule.RuleContext) ([]builtinCallMatch, map[string]bool) {
	var matches []builtinCallMatch
	walkBuiltinReferences(referencetracker.NewForReports(ctx), func(match builtinCallMatch) {
		matches = append(matches, match)
	})
	if !slices.IsSortedFunc(matches, compareBuiltinCallMatch) {
		slices.SortStableFunc(matches, compareBuiltinCallMatch)
	}
	if len(matches) == 0 || !ctx.WantsEdits() {
		return matches, nil
	}
	return matches, collectBuiltinWrites(ctx, matches)
}

// Edits depend on the builtins they use, including implicit conversions.
func collectBuiltinWrites(ctx rule.RuleContext, matches []builtinCallMatch) map[string]bool {
	writes := make(map[string]bool)
	global := &referencetracker.Trace{Write: func() { writes[allBuiltins] = true }}
	watch := func(root string) {
		if global.Properties[root] == nil {
			for _, spec := range builtinSpecsByRoot[root] {
				spec.trace(global, writes)
			}
		}
	}
	for _, match := range matches {
		root, _, _ := strings.Cut(match.name, ".")
		watch(root)
	}
	if date := global.Properties["Date"]; date != nil {
		// String(new Date()) invokes Date.prototype[Symbol.toPrimitive]
		// and its ordinary string conversion. Symbol keys, like other
		// unknown keys, invalidate the whole prototype.
		watch("String")
		method := &referencetracker.Trace{Write: date.Write}
		date.Properties = map[string]*referencetracker.Trace{
			"prototype": {Write: date.Write, Properties: map[string]*referencetracker.Trace{
				"toString": method, "valueOf": method,
			}},
		}
	}
	referencetracker.New(ctx).TrackGlobalWrites(global)
	return writes
}

// Direct references, global properties and aliases share one trace per path.
func (spec builtinSpec) trace(current *referencetracker.Trace, writes map[string]bool) *referencetracker.Trace {
	for i, part := range spec.parts {
		if current.Properties == nil {
			current.Properties = make(map[string]*referencetracker.Trace)
		}
		next := current.Properties[part]
		if next == nil {
			next = &referencetracker.Trace{}
			current.Properties[part] = next
			if writes != nil {
				name := strings.Join(spec.parts[:i+1], ".")
				next.Write = func() { writes[name] = true }
			}
		}
		current = next
	}
	return current
}

func walkBuiltinReferences(tracker *referencetracker.Tracker, visit func(builtinCallMatch)) {
	tracker.PreloadGlobals(preloadBuiltinNames...)

	var activeGlobalObjects [len(referencetracker.GlobalObjectNames)]bool
	hasGlobalObject := false
	for i, name := range referencetracker.GlobalObjectNames {
		if tracker.HasGlobalObjectCandidate(name, builtinRootSet) {
			activeGlobalObjects[i] = true
			hasGlobalObject = true
		}
	}

	var currentSourceRank uint8
	recordMatch := func(spec builtinSpec) func(*ast.Node) {
		return func(node *ast.Node) {
			order := spec.specOrder
			if currentSourceRank > 0 {
				// Global-object references keep source arrival order within each
				// global object, matching upstream GlobalReferenceTracker.
				order = 0
			}
			visit(builtinCallMatch{
				node:       node,
				name:       spec.name,
				kind:       spec.kind,
				groupRank:  spec.groupRank,
				sourceRank: currentSourceRank,
				specOrder:  order,
			})
		}
	}

	globalObject := &referencetracker.Trace{}
	addRoot := func(root string) {
		for _, spec := range builtinSpecsByRoot[root] {
			current := spec.trace(globalObject, nil)
			record := recordMatch(spec)
			if spec.call {
				current.Call = record
				if spec.kind == builtinCallEnforceNew {
					current.IgnoreCall = ignoreEnforceNewCall
					if spec.name == "Object" {
						current.IgnoreCall = func(node *ast.Node) bool {
							return ignoreEnforceNewCall(node) || isStrictObjectComparison(node)
						}
					}
				}
			}
			if spec.construct {
				current.Construct = record
			}
		}
	}

	var activeDirectRoots []string
	for _, root := range sortedBuiltinRoots {
		hasDirect := tracker.HasGlobalReferenceCandidates(root)
		if hasDirect {
			activeDirectRoots = append(activeDirectRoots, root)
		}
		if hasGlobalObject || hasDirect {
			addRoot(root)
		}
	}
	for _, root := range activeDirectRoots {
		tracker.TrackGlobal(root, globalObject.Properties[root])
	}
	if hasGlobalObject {
		for i, name := range referencetracker.GlobalObjectNames {
			if activeGlobalObjects[i] {
				currentSourceRank = uint8(i + 1)
				tracker.TrackGlobal(name, globalObject)
			}
		}
	}
}

type builtinReporter struct {
	ctx          rule.RuleContext
	stable       map[*ast.Node]string
	writes       map[string]bool
	regExpValues *staticeval.StaticStringEvaluator
}

// Diagnostics follow possible aliases. Only look for definite callees when
// the consumer requests an edit, sharing one replacement walk per file.
func (r *builtinReporter) canReplace(node *ast.Node, name string) bool {
	root, _, _ := strings.Cut(name, ".")
	if r.writes[allBuiltins] || r.writes[root] || r.writes[name] {
		return false
	}
	if r.stable == nil {
		r.stable = make(map[*ast.Node]string)
		tracker := referencetracker.NewForReplacement(r.ctx)
		walkBuiltinReferences(tracker, func(match builtinCallMatch) {
			if match.name == "Date" && !tracker.CanRemoveRead(match.node.Expression()) {
				return
			}
			r.stable[match.node] = match.name
		})
	}
	if r.stable[node] != name {
		return false
	}
	if name == "RegExp" {
		return r.canConstructRegExp(node.Arguments())
	}
	if name != "Date" {
		return true
	}
	// The Date edit replaces the whole callee with String(new Date()).
	// A computed key can evaluate to "Date" and still have side effects.
	callee := ast.SkipOuterExpressions(node.Expression(), ast.OEKParentheses|ast.OEKAssertions|ast.OEKExpressionsWithTypeArguments)
	if ast.IsElementAccessExpression(callee) && !isLiteralStringKey(callee.AsElementAccessExpression().ArgumentExpression) {
		return false
	}
	const value = ast.SymbolFlagsValue | ast.SymbolFlagsAlias
	return !r.writes["String"] && r.ctx.Refs.IsGlobalNameReference(node, "Date", value) &&
		r.ctx.Refs.IsGlobalNameReference(node, "String", value)
}

// RegExp(pattern, undefined) can return pattern itself, preserving lastIndex.
// Construction always creates a new object. A primitive pattern or defined
// flags rule out the identity-preserving path.
func (r *builtinReporter) canConstructRegExp(args []*ast.Node) bool {
	if len(args) == 0 {
		return true
	}
	if ast.IsSpreadElement(args[0]) {
		return false
	}
	// These expressions produce defined primitives even with dynamic inputs.
	definedPrimitive := func(arg *ast.Node) bool {
		arg = utils.SkipAssertionsAndParens(arg)
		return utils.IsStringLiteralOrTemplate(arg) || utils.IsPlusBinaryExpression(arg) || arg.Kind == ast.KindTypeOfExpression
	}
	if definedPrimitive(args[0]) || len(args) > 1 && definedPrimitive(args[1]) {
		return true
	}
	if r.regExpValues == nil {
		r.regExpValues = staticeval.NewStaticStringEvaluatorWithPrimitiveConstants(r.ctx.SourceFile, r.ctx.Refs)
		r.regExpValues.GlobalAccess = r.ctx.Globals.Access
	}
	if len(args) > 1 && !ast.IsSpreadElement(args[1]) {
		if flags, known := r.regExpValues.EvalValue(args[1]); known && flags != staticeval.StaticUndefinedValue() {
			return true
		}
	}
	pattern, known := r.regExpValues.EvalValue(args[0])
	return known && staticeval.IsPrimitiveStaticValue(pattern)
}

// A folded value alone does not prove that evaluating a key is harmless.
// Even unary + or template interpolation may invoke user-defined conversions.
func isLiteralStringKey(key *ast.Node) bool {
	key = utils.SkipAssertionsAndParens(key)
	if ast.IsBinaryExpression(key) {
		binary := key.AsBinaryExpression()
		return binary.OperatorToken.Kind == ast.KindPlusToken &&
			isLiteralStringKey(binary.Left) && isLiteralStringKey(binary.Right)
	}
	return ast.IsStringLiteralLike(key)
}

func (r *builtinReporter) report(match builtinCallMatch) {
	switch match.kind {
	case builtinCallEnforceNew:
		r.reportEnforceNew(match.node, match.name)
	case builtinCallDisallowNew:
		r.reportDisallowNew(match.node, match.name)
	case builtinCallDisallowCallOrNew:
		r.ctx.ReportRange(trimmedNodeRange(r.ctx.SourceFile, match.node), messageDisallowCallOrNew(match.name))
	}
}

// A new expression cannot be optional. Exclude these calls before collecting
// matches so aliases leading only to ignored calls can share a walk.
func ignoreEnforceNewCall(node *ast.Node) bool {
	call := node.AsCallExpression()
	return call.QuestionDotToken != nil || unicornutil.HasOptionalChainElement(call.Expression)
}

func (r *builtinReporter) reportEnforceNew(node *ast.Node, name string) {
	if name == "Date" {
		r.reportDateCall(node, node.AsCallExpression())
		return
	}

	nodeRange := trimmedNodeRange(r.ctx.SourceFile, node)
	r.ctx.ReportRangeWithDeferredFixes(nodeRange, messageEnforce(name), func() []rule.RuleFix {
		if !r.canReplace(node, name) {
			return nil
		}
		return []rule.RuleFix{enforceNewFix(r.ctx.SourceFile, nodeRange)}
	})
}

func (r *builtinReporter) reportDisallowNew(node *ast.Node, name string) {
	newExpression := node.AsNewExpression()
	if newExpression == nil {
		return
	}

	message := messageDisallow(name)
	nodeRange := trimmedNodeRange(r.ctx.SourceFile, node)
	if name == "String" || name == "Boolean" || name == "Number" {
		r.ctx.ReportRange(nodeRange, message)
		return
	}

	r.ctx.ReportRangeWithDeferredFixes(nodeRange, message, func() []rule.RuleFix {
		if !r.canReplace(node, name) {
			return nil
		}
		return unicornutil.NewExpressionToCallFixes(
			r.ctx.SourceFile,
			node,
			nodeRange,
			newExpression,
			newExpression.Expression,
			"",
		)
	})
}

func (r *builtinReporter) reportDateCall(node *ast.Node, call *ast.CallExpression) {
	message := rule.RuleMessage{Id: messageIDErrorDate, Description: messageDateDescription}
	nodeRange := trimmedNodeRange(r.ctx.SourceFile, node)

	hasArguments := call.Arguments != nil && len(call.Arguments.Nodes) > 0
	if !hasArguments && !utils.HasCommentInsideNode(r.ctx.SourceFile, node) {
		r.ctx.ReportRangeWithDeferredFixes(nodeRange, message, func() []rule.RuleFix {
			if !r.canReplace(node, "Date") {
				return nil
			}
			return []rule.RuleFix{dateFix(r.ctx.SourceFile, nodeRange)}
		})
		return
	}

	r.ctx.ReportRangeWithDeferredSuggestions(nodeRange, message, func() []rule.RuleSuggestion {
		if !r.canReplace(node, "Date") {
			return nil
		}
		return []rule.RuleSuggestion{{
			Message:  rule.RuleMessage{Id: messageIDSuggestionDate, Description: messageDateSuggestion},
			FixesArr: []rule.RuleFix{dateFix(r.ctx.SourceFile, nodeRange)},
		}}
	})
}

func dateFix(sourceFile *ast.SourceFile, nodeRange core.TextRange) rule.RuleFix {
	replacement := replacementStringNewDateCall
	if utils.NeedsLeadingSpaceForReplacement(sourceFile.Text(), nodeRange.Pos(), replacement) {
		replacement = " " + replacement
	}
	return rule.RuleFixReplaceRange(nodeRange, replacement)
}

func enforceNewFix(sourceFile *ast.SourceFile, nodeRange core.TextRange) rule.RuleFix {
	text := "new "
	if utils.NeedsLeadingSpaceForReplacement(sourceFile.Text(), nodeRange.Pos(), text) {
		text = " " + text
	}
	return rule.RuleFixReplaceRange(core.NewTextRange(nodeRange.Pos(), nodeRange.Pos()), text)
}

func isStrictObjectComparison(node *ast.Node) bool {
	current := node
	for current.Parent != nil && current.Parent.Kind == ast.KindParenthesizedExpression {
		current = current.Parent
	}

	parent := current.Parent
	if parent == nil || parent.Kind != ast.KindBinaryExpression {
		return false
	}
	binary := parent.AsBinaryExpression()
	if binary == nil || binary.OperatorToken == nil {
		return false
	}
	if binary.OperatorToken.Kind != ast.KindEqualsEqualsEqualsToken && binary.OperatorToken.Kind != ast.KindExclamationEqualsEqualsToken {
		return false
	}
	return binary.Left == current || binary.Right == current
}

func messageEnforce(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          messageIDEnforce,
		Description: enforceMessageDescriptions[name],
		Data:        map[string]string{"name": name},
	}
}

func messageDisallow(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          messageIDDisallow,
		Description: disallowMessageDescriptions[name],
		Data:        map[string]string{"name": name},
	}
}

func messageDisallowCallOrNew(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          messageIDDisallowCallOrNew,
		Description: disallowCallOrNewMessageDescriptions[name],
		Data:        map[string]string{"name": name},
	}
}

func buildMessageDescriptions(names []string, build func(string) string) map[string]string {
	descriptions := make(map[string]string, len(names))
	for _, name := range names {
		descriptions[name] = build(name)
	}
	return descriptions
}

func trimmedNodeRange(sourceFile *ast.SourceFile, node *ast.Node) core.TextRange {
	return core.NewTextRange(scanner.SkipTrivia(sourceFile.Text(), node.Pos()), node.End())
}
