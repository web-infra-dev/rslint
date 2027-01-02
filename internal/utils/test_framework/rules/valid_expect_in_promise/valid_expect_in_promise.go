// Package valid_expect_in_promise holds the framework-neutral promise-chain
// collection and consumption analysis shared by Jest and Rstest. Each function
// body and promise-chain call is collected once; assertion reachability then
// flows over the finite graph between handler summaries and their owner chains.
// Framework adapters inject callback discovery, assertion provenance, and async
// assertion sinks through Runtime.
package valid_expect_in_promise

import (
	"cmp"
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	internalUtils "github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/cfg"
	"github.com/web-infra-dev/rslint/internal/utils/identifiersafety"
	"github.com/web-infra-dev/rslint/internal/utils/jsxruntime"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
	testFramework "github.com/web-infra-dev/rslint/internal/utils/test_framework"
)

type Runtime struct {
	TestCallbackFunctions    map[*ast.Node]bool
	IgnoredCallbackFunctions map[*ast.Node]bool
	IsAssertionCall          func(*ast.Node) bool
	IsAsyncAssertionSink     func(call, value *ast.Node) bool
}

type Config struct {
	Name               string
	MessageDescription string
	MayRun             func(rule.RuleContext) bool
	Prepare            func(rule.RuleContext) Runtime
}

type chainGroup struct {
	root         *ast.Node
	function     *functionSummary
	hasAssertion bool
	safe         bool
	reachable    bool
	binding      *chainBinding
	reportNode   *ast.Node
}

type functionSummary struct {
	function        *ast.Node
	owners          map[*chainGroup]struct{}
	directAssertion bool
	hasAssertion    bool
	collected       bool
}

type chainBinding struct {
	target  *ast.Node
	symbol  *ast.Symbol
	extends bool
	// aggregate marks a binding that holds the chain inside an array literal,
	// so only an element-wise consumption of the binding consumes the chain.
	aggregate bool
}

type flowEventKind uint8

const (
	flowBind flowEventKind = iota
	flowOverwrite
	flowConsume
	flowFailureExit
)

type flowEvent struct {
	kind      flowEventKind
	symbol    *ast.Symbol
	candidate *chainGroup
	extends   bool
	// aggregate marks a consumption that awaits the elements of an iterable
	// rather than the value itself, such as `Promise.all(list)` or
	// `for await (const value of list)`.
	aggregate bool
}

type analyzer struct {
	values            *staticeval.StaticStringEvaluator
	ctx               rule.RuleContext
	runtime           Runtime
	functions         map[*ast.Node]*functionSummary
	groups            map[*ast.Node]*chainGroup
	ordered           []*chainGroup
	resolvedFunctions map[*ast.Symbol]*ast.Node
	message           rule.RuleMessage
}

func buildFloatingPromiseMessage(description string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "expectInFloatingPromise",
		Description: description,
	}
}

// sourceMayContainPromiseChain reports whether the file contains a call
// accepted by testFramework.IsPromiseChainCall, which recognizes `then`,
// `catch`, and `finally` reached either as a property access or as a bracket
// access keyed by a string or no-substitution template literal (including
// parenthesized keys and escaped spellings).
//
// When a per-file SourceTextIndex is already built, hot-token bitmasks rule out
// files lacking all three names in O(1) and skip redundant full-text and escape
// scans for absent members. Verbatim occurrences of `catch` and `finally`
// immediately following `}` (past whitespace) are `try`/`catch`/`finally`
// keywords rather than member accesses and do not open the AST walk. Backslash
// escapes that cannot decode to any promise-chain member name (such as `\n`,
// `\t`, `/\d+/`) are likewise skipped without allocating SourceFile's
// identifier table or walking the AST.
func sourceMayContainPromiseChain(ctx rule.RuleContext) bool {
	sourceFile := ctx.SourceFile
	if sourceFile == nil || sourceFile.AsNode().Kind != ast.KindSourceFile {
		return true
	}
	if len(sourceFile.Diagnostics()) != 0 || len(sourceFile.JSDocDiagnostics()) != 0 {
		return nodeContainsPromiseChain(sourceFile.AsNode())
	}
	if idx := internalUtils.PeekSourceTextIndex(ctx); idx != nil {
		if idx.MayHaveIdentifier("then") {
			return nodeContainsPromiseChain(sourceFile.AsNode())
		}
		mayHaveCatch := idx.MayHaveIdentifier("catch")
		mayHaveFinally := idx.MayHaveIdentifier("finally")
		if !mayHaveCatch && !mayHaveFinally {
			return false
		}
		text := sourceFile.Text()
		if (mayHaveCatch && (hasPromiseMemberVerbatim(text, "catch", true) || idx.MayHaveEscapedIdentifier("catch"))) ||
			(mayHaveFinally && (hasPromiseMemberVerbatim(text, "finally", true) || idx.MayHaveEscapedIdentifier("finally"))) {
			return nodeContainsPromiseChain(sourceFile.AsNode())
		}
		return false
	}
	text := sourceFile.Text()
	if hasPromiseMemberVerbatim(text, "then", false) ||
		hasPromiseMemberVerbatim(text, "catch", true) ||
		hasPromiseMemberVerbatim(text, "finally", true) ||
		internalUtils.SourceTextMayContainEscapedIdentifier(text, promiseChainMemberNames[:]...) {
		return nodeContainsPromiseChain(sourceFile.AsNode())
	}
	return false
}

func hasPromiseMemberVerbatim(text string, name string, skipTryBlockKeyword bool) bool {
	offset := 0
	for {
		rel := strings.Index(text[offset:], name)
		if rel < 0 {
			return false
		}
		idx := offset + rel
		end := idx + len(name)
		if (end == len(text) || !isASCIIIdentPart(text[end])) &&
			(idx == 0 || !isASCIIIdentPart(text[idx-1])) {
			if !skipTryBlockKeyword || !precededByCloseBrace(text, idx) {
				return true
			}
		}
		offset = idx + 1
	}
}

func isASCIIIdentPart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
}

func precededByCloseBrace(text string, idx int) bool {
	crossedNewline := false
	for p := idx - 1; p >= 0; p-- {
		switch text[p] {
		case ' ', '\t':
		case '\n', '\r':
			crossedNewline = true
		case '}':
			if !crossedNewline {
				return true
			}
			return !lineHasSingleLineCommentBefore(text, p)
		default:
			return false
		}
	}
	return false
}

// lineHasSingleLineCommentBefore reports whether the line containing bracePos
// has any single-line comment opener (`//`, Annex-B `<!--` / `-->`, or a
// file-start `#!` shebang) before bracePos. When true, the `}` may belong to
// a comment rather than a `try`/`catch` block (e.g. `promise. // }\ncatch(fn)`).
func lineHasSingleLineCommentBefore(text string, bracePos int) bool {
	lineStart := bracePos
	for lineStart > 0 {
		b := text[lineStart-1]
		if b == '\n' || b == '\r' {
			break
		}
		// UTF-8 Line Separator (U+2028 = E2 80 A8) and Paragraph Separator (U+2029 = E2 80 A9).
		if (b == 0xA8 || b == 0xA9) && lineStart >= 3 && text[lineStart-2] == 0x80 && text[lineStart-3] == 0xE2 {
			break
		}
		lineStart--
	}
	line := text[lineStart:bracePos]
	if lineStart == 0 && strings.HasPrefix(line, "#!") {
		return true
	}
	return strings.Contains(line, "//") ||
		strings.Contains(line, "<!--") ||
		strings.Contains(line, "-->")
}

var promiseChainMemberNames = [...]string{"then", "catch", "finally"}

func nodeContainsPromiseChain(node *ast.Node) bool {
	if node == nil {
		return false
	}
	if testFramework.IsPromiseChainCall(node) {
		return true
	}
	// ForEachChild reports whether any visit returned true, so passing the
	// recursion itself keeps the walk free of a capturing closure.
	return node.ForEachChild(nodeContainsPromiseChain)
}

func NewRule(config Config) rule.Rule {
	return rule.Rule{
		Name:   config.Name,
		Schema: rule.EmptyArraySchema,
		Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
			if config.MayRun != nil && !config.MayRun(ctx) {
				return nil
			}
			if !sourceMayContainPromiseChain(ctx) {
				return nil
			}
			runtime := config.Prepare(ctx)
			if len(runtime.TestCallbackFunctions) == 0 {
				return nil
			}
			callbacks := make([]*ast.Node, 0, len(runtime.TestCallbackFunctions))
			for function, enabled := range runtime.TestCallbackFunctions {
				if !enabled || function == nil || runtime.IgnoredCallbackFunctions[function] {
					continue
				}
				callbacks = append(callbacks, function)
			}
			if len(callbacks) == 0 {
				return nil
			}
			analyzer := &analyzer{
				ctx:               ctx,
				runtime:           runtime,
				functions:         map[*ast.Node]*functionSummary{},
				groups:            map[*ast.Node]*chainGroup{},
				resolvedFunctions: map[*ast.Symbol]*ast.Node{},
				message:           buildFloatingPromiseMessage(config.MessageDescription),
			}
			slices.SortFunc(callbacks, compareNodesByPosition)
			for _, function := range callbacks {
				analyzer.collectFunction(function, nil)
			}
			analyzer.resolveConsumption()
			analyzer.propagateAndReport()
			return nil
		},
	}
}

func compareNodesByPosition(a, b *ast.Node) int {
	if a == b {
		return 0
	}
	if a == nil {
		return -1
	}
	if b == nil {
		return 1
	}
	if c := cmp.Compare(a.Pos(), b.Pos()); c != 0 {
		return c
	}
	return cmp.Compare(a.End(), b.End())
}

func (a *analyzer) collectFunction(function *ast.Node, owner *chainGroup) {
	if function == nil {
		return
	}

	summary := a.functions[function]
	if summary == nil {
		summary = &functionSummary{
			function: function,
			owners:   map[*chainGroup]struct{}{},
		}
		a.functions[function] = summary
	}
	if owner != nil {
		summary.owners[owner] = struct{}{}
	}
	if summary.collected {
		return
	}
	// Publish the summary before walking the body. Recursive and mutually
	// recursive handlers then add an owner edge to the existing summary instead
	// of re-entering the walk.
	summary.collected = true

	body := function.Body()
	if body == nil {
		return
	}
	a.walk(body, summary)
}

func (a *analyzer) walk(node *ast.Node, currentFunction *functionSummary) {
	if node == nil {
		return
	}
	if node != currentFunction.function && testFramework.IsFunction(node) {
		return
	}
	if node.Kind == ast.KindCallExpression {
		if testFramework.IsPromiseChainCall(node) {
			group := a.groupFor(node, currentFunction)
			call := node.AsCallExpression()
			a.walk(call.Expression, currentFunction)
			if call.Arguments != nil {
				for _, argument := range call.Arguments.Nodes {
					if function := a.resolveFunction(argument); function != nil {
						a.collectFunction(function, group)
						continue
					}
					a.walk(argument, currentFunction)
				}
			}
			return
		}
		if a.isAssertionCall(node) {
			currentFunction.directAssertion = true
		}
	}
	node.ForEachChild(func(child *ast.Node) bool {
		a.walk(child, currentFunction)
		return false
	})
}

func (a *analyzer) groupFor(
	call *ast.Node,
	function *functionSummary,
) *chainGroup {
	root := topMostPromiseChainCall(call)
	if group := a.groups[root]; group != nil {
		return group
	}
	group := &chainGroup{
		root:       root,
		function:   function,
		reportNode: promiseReportNode(root, function.function),
	}
	a.groups[root] = group
	a.ordered = append(a.ordered, group)
	return group
}

func promiseChainCallForCallee(access *ast.Node) *ast.Node {
	outer := internalUtils.OutermostTransparentExpression(access)
	if outer == nil || outer.Parent == nil || outer.Parent.Kind != ast.KindCallExpression {
		return nil
	}
	call := outer.Parent
	if call.AsCallExpression().Expression != outer || !testFramework.IsPromiseChainCall(call) {
		return nil
	}
	return call
}

func topMostPromiseChainCall(node *ast.Node) *ast.Node {
	top := node
	current := node
	for current != nil {
		current = internalUtils.OutermostTransparentExpression(current)
		parent := current.Parent
		if parent == nil {
			break
		}
		if parent.Kind != ast.KindPropertyAccessExpression &&
			parent.Kind != ast.KindElementAccessExpression {
			break
		}
		var receiver *ast.Node
		if parent.Kind == ast.KindPropertyAccessExpression {
			receiver = parent.AsPropertyAccessExpression().Expression
		} else {
			receiver = parent.AsElementAccessExpression().Expression
		}
		if receiver != current {
			break
		}
		call := promiseChainCallForCallee(parent)
		if call == nil {
			break
		}
		top = call
		current = call
	}
	return top
}

func promiseReportNode(root, function *ast.Node) *ast.Node {
	current := root
	for current != nil {
		current = internalUtils.OutermostTransparentExpression(current)
		parent := current.Parent
		if parent == nil || parent == function {
			break
		}
		switch parent.Kind {
		case ast.KindExpressionStatement, ast.KindVariableDeclaration:
			return parent
		case ast.KindCallExpression,
			ast.KindPropertyAccessExpression,
			ast.KindElementAccessExpression:
			// A chain handed to another call belongs to the statement that call
			// sits in, so `list.push(chain);` is reported at the statement.
			current = parent
		default:
			if ast.IsAssignmentExpression(parent, false) {
				operator := parent.AsBinaryExpression().OperatorToken.Kind
				// A logical assignment stores the chain, so the assignment is
				// the place it floats from. A compound arithmetic assignment
				// stores something else and leaves the chain itself floating.
				if operator == ast.KindEqualsToken ||
					ast.IsLogicalOrCoalescingAssignmentOperator(operator) {
					return parent
				}
			}
			return current
		}
	}
	return current
}

func (a *analyzer) resolveFunction(node *ast.Node) *ast.Node {
	node = internalUtils.SkipAssertionsAndParens(node)
	if node == nil {
		return nil
	}
	if ast.IsFunctionExpressionOrArrowFunction(node) {
		return node
	}
	if node.Kind != ast.KindIdentifier {
		return nil
	}
	if a.ctx.Refs != nil {
		symbol := a.ctx.Refs.Resolve(node)
		if symbol == nil {
			return nil
		}
		if resolved, cached := a.resolvedFunctions[symbol]; cached {
			return resolved
		}
		resolved := testFramework.LocalFunctionImplementation(
			a.ctx.SourceFile,
			a.ctx.Refs,
			symbol,
		)
		a.resolvedFunctions[symbol] = resolved
		return resolved
	}
	declaration := internalUtils.GetDeclaration(a.ctx.TypeChecker, node)
	if declaration == nil ||
		(a.ctx.SourceFile != nil && ast.GetSourceFileOfNode(declaration) != a.ctx.SourceFile) {
		return nil
	}
	switch declaration.Kind {
	case ast.KindFunctionDeclaration:
		if declaration.Body() == nil {
			return nil
		}
		return declaration
	case ast.KindVariableDeclaration:
		initializer := internalUtils.SkipAssertionsAndParens(
			declaration.AsVariableDeclaration().Initializer,
		)
		if initializer != nil && ast.IsFunctionExpressionOrArrowFunction(initializer) {
			return initializer
		}
	}
	return nil
}

func (a *analyzer) isAssertionCall(node *ast.Node) bool {
	return a.runtime.IsAssertionCall != nil && a.runtime.IsAssertionCall(node)
}

func (a *analyzer) resolveConsumption() {
	groupsByFunction := map[*functionSummary][]*chainGroup{}
	orderedFunctions := make([]*functionSummary, 0, len(a.functions))
	for _, group := range a.ordered {
		if _, ok := groupsByFunction[group.function]; !ok {
			orderedFunctions = append(orderedFunctions, group.function)
		}
		groupsByFunction[group.function] = append(groupsByFunction[group.function], group)
	}
	for _, function := range orderedFunctions {
		a.resolveFunctionConsumption(function, groupsByFunction[function])
	}
}

func (a *analyzer) resolveFunctionConsumption(
	function *functionSummary,
	groups []*chainGroup,
) {
	groupsByRoot := map[*ast.Node][]*chainGroup{}
	groupsByTarget := map[*ast.Node][]*chainGroup{}
	for _, group := range groups {
		groupsByRoot[group.root] = append(groupsByRoot[group.root], group)
		group.binding = a.bindingFor(group)
		if group.binding != nil && group.binding.symbol != nil {
			groupsByTarget[group.binding.target] = append(
				groupsByTarget[group.binding.target],
				group,
			)
			group.safe = true
		} else {
			group.binding = nil
		}
	}

	if a.values == nil {
		a.values = rulectx.ForPrimitiveConstants(a.ctx)
	}
	safety := identifiersafety.NewIdentifierSafety(&a.ctx, function.function)
	var jsx jsxruntime.JSXRuntime
	if internalUtils.SourceFileMayHaveJSXInContext(a.ctx) && function.function.SubtreeFacts()&ast.SubtreeContainsJsx != 0 {
		jsx = jsxruntime.ClassicJSXRuntimeWithReactSettings(a.ctx)
	}
	var events cfg.BlockEvents[flowEvent]
	graph := cfg.BuildDataflow(function.function, cfg.Hooks{
		Expression: func(builder *cfg.Builder, node *ast.Node) {
			if builder.Current().Reachable {
				for _, group := range groupsByRoot[node] {
					group.reachable = true
				}
			}
		},
		Read: func(builder *cfg.Builder, node *ast.Node) {
			safe, aggregate := a.isSafeIdentifierUse(node, function.function)
			if !safe {
				return
			}
			if symbol := a.symbolOf(node); symbol != nil {
				events.Emit(builder.Current(), flowEvent{
					kind:      flowConsume,
					symbol:    symbol,
					aggregate: aggregate,
				})
			}
		},
		Write: func(builder *cfg.Builder, node *ast.Node) {
			symbol := a.symbolOf(node)
			if symbol == nil {
				return
			}
			if boundGroups := groupsByTarget[node]; len(boundGroups) > 0 {
				for index, group := range boundGroups {
					events.Emit(builder.Current(), flowEvent{
						kind:      flowBind,
						symbol:    symbol,
						candidate: group,
						// One write can bind several chains, as
						// `const pending = [a().then(...), b().then(...)]`
						// does. Only the first of them replaces what the
						// symbol held; the siblings join it.
						extends: group.binding.extends || index > 0,
					})
				}
				return
			}
			if a.writePreservesPreviousValue(node) {
				// The store may not happen, or may store what the symbol
				// already holds, so an earlier candidate can survive it.
				return
			}
			events.Emit(builder.Current(), flowEvent{kind: flowOverwrite, symbol: symbol})
		},
		Statement: func(builder *cfg.Builder, node *ast.Node) {
			if node.Kind == ast.KindThrowStatement &&
				testFramework.AbruptCompletionPropagatesFailure(node, function.function) {
				events.Emit(builder.Current(), flowEvent{kind: flowFailureExit})
			}
		},
	}, cfg.DataflowOptions{
		Emit:           safety.EmitOptions(jsx),
		SafeGlobalRead: safety.SafeGlobalRead,
		SafeCatchRead:  safety.SafeRead,
		SafeCatchWrite: safety.SafeWrite,
		Values:         a.values,
	})

	a.runDataflow(graph, &events)
	for _, group := range groups {
		if !group.reachable {
			group.safe = true
			continue
		}
		// A binding and a direct consumption are two independent ways of being
		// consumed: `await (pending ||= chain)` stores the chain and awaits the
		// value the assignment produced.
		if !group.safe {
			group.safe = a.isDirectlyConsumed(group.root, function.function)
		}
	}
}

func (a *analyzer) bindingFor(group *chainGroup) *chainBinding {
	if target := testFramework.StaticBindingForValue(group.root); target != nil {
		return &chainBinding{
			target: target,
			symbol: a.symbolOf(target),
		}
	}
	current := group.root
	aggregate := false
	for current != nil {
		current = internalUtils.OutermostTransparentExpression(current)
		parent := current.Parent
		if parent == nil {
			break
		}
		if parent.Kind == ast.KindVariableDeclaration {
			declaration := parent.AsVariableDeclaration()
			if declaration.Initializer != current {
				return nil
			}
			name := ast.SkipParentheses(declaration.Name())
			if name == nil || name.Kind != ast.KindIdentifier {
				return nil
			}
			return &chainBinding{
				target:    name,
				symbol:    a.symbolOf(name),
				aggregate: aggregate,
			}
		}
		if ast.IsAssignmentExpression(parent, false) {
			binary := parent.AsBinaryExpression()
			operator := binary.OperatorToken.Kind
			// A compound arithmetic assignment produces something that is no
			// longer this promise, so it binds nothing. A logical assignment
			// does store the chain, only conditionally.
			logical := ast.IsLogicalOrCoalescingAssignmentOperator(operator)
			preserving := operator == ast.KindBarBarEqualsToken ||
				operator == ast.KindQuestionQuestionEqualsToken
			if (operator != ast.KindEqualsToken && !logical) ||
				binary.Right != current {
				return nil
			}
			target := ast.SkipParentheses(binary.Left)
			if target == nil || target.Kind != ast.KindIdentifier {
				return nil
			}
			symbol := a.symbolOf(target)
			return &chainBinding{
				target: target,
				symbol: symbol,
				// `p ||= chain` and `p ??= chain` leave a promise already held
				// by p in place, so the bind must not kill it, the same way a
				// chain that continues off p does not. `p &&= chain` overwrites
				// that promise, so it kills like a plain assignment.
				extends: preserving ||
					promiseChainStartsWithSymbol(group.root, symbol, a) ||
					a.assignmentPreservesSymbol(binary.Right, symbol),
				aggregate: aggregate,
			}
		}
		if parent.Kind == ast.KindArrayLiteralExpression {
			// `const list = [chain]` stores the chain in list, so only an
			// element-wise consumption of list reaches it. A nested array
			// literal (`[[chain]]`) is not awaited by `Promise.all(list)`.
			if aggregate {
				return nil
			}
			aggregate = true
			current = parent
			continue
		}
		if parent.Kind == ast.KindConditionalExpression {
			conditional := parent.AsConditionalExpression()
			if conditional == nil ||
				(conditional.WhenTrue != current && conditional.WhenFalse != current) {
				return nil
			}
			current = parent
			continue
		}
		// `let p = fallback || chain` stores the chain in p on exactly the
		// paths where the chain is evaluated, so the value reaches the binding
		// the same way isDirectlyConsumed carries it up to an await. An
		// assignment parent is left to the branch above.
		if !ast.IsAssignmentExpression(parent, false) &&
			promiseValueFlowsThroughBinary(parent, current) {
			current = parent
			continue
		}
		return nil
	}
	return nil
}

func promiseChainStartsWithSymbol(
	root *ast.Node,
	symbol *ast.Symbol,
	a *analyzer,
) bool {
	if root == nil || symbol == nil {
		return false
	}
	current := internalUtils.SkipAssertionsAndParens(root)
	sawChainCall := false
	for current != nil {
		if current.Kind == ast.KindIdentifier {
			return sawChainCall && a.symbolOf(current) == symbol
		}
		if current.Kind == ast.KindBinaryExpression &&
			current.AsBinaryExpression().OperatorToken.Kind == ast.KindCommaToken {
			current = internalUtils.SkipAssertionsAndParens(current.AsBinaryExpression().Right)
			continue
		}
		if current.Kind != ast.KindCallExpression ||
			!testFramework.IsPromiseChainMethodCall(current) {
			return false
		}
		callee := internalUtils.SkipAssertionsAndParens(current.AsCallExpression().Expression)
		if callee == nil {
			return false
		}
		var receiver *ast.Node
		switch callee.Kind {
		case ast.KindPropertyAccessExpression:
			receiver = callee.AsPropertyAccessExpression().Expression
		case ast.KindElementAccessExpression:
			receiver = callee.AsElementAccessExpression().Expression
		default:
			return false
		}
		sawChainCall = true
		current = internalUtils.SkipAssertionsAndParens(receiver)
	}
	return false
}

func (a *analyzer) symbolOf(node *ast.Node) *ast.Symbol {
	if node == nil {
		return nil
	}
	if symbol := node.Symbol(); symbol != nil {
		return symbol
	}
	if a.ctx.Refs != nil {
		if symbol := a.ctx.Refs.Resolve(node); symbol != nil {
			return symbol
		}
	}
	if a.ctx.TypeChecker != nil {
		return a.ctx.TypeChecker.GetSymbolAtLocation(node)
	}
	return nil
}

func (a *analyzer) isDirectlyConsumed(root, function *ast.Node) bool {
	current := root
	for current != nil {
		current = internalUtils.OutermostTransparentExpression(current)
		parent := current.Parent
		if parent == nil || parent == function {
			break
		}
		switch parent.Kind {
		case ast.KindAwaitExpression:
			return testFramework.AbruptCompletionPropagatesFailure(parent, function)
		case ast.KindReturnStatement:
			return testFramework.AbruptCompletionPropagatesFailure(parent, function)
		case ast.KindArrowFunction:
			return parent.AsArrowFunction().Body == current
		case ast.KindArrayLiteralExpression:
			if safePromiseAggregatorForExpression(parent, current, function) ||
				forAwaitConsumesExpression(parent, function) {
				return true
			}
			return false
		case ast.KindCallExpression:
			if a.isAsyncAssertionSink(parent, current) ||
				safePromiseWrapperForExpression(parent, current, function) {
				return true
			}
			return false
		case ast.KindConditionalExpression:
			conditional := parent.AsConditionalExpression()
			if conditional == nil ||
				(conditional.WhenTrue != current && conditional.WhenFalse != current) {
				return false
			}
			current = parent
		case ast.KindBinaryExpression:
			if !promiseValueFlowsThroughBinary(parent, current) {
				return false
			}
			current = parent
		default:
			return false
		}
	}
	return function != nil && function.Kind == ast.KindArrowFunction &&
		function.AsArrowFunction().Body == current
}

// isSafeIdentifierUse reports whether this use of an identifier consumes the
// value it holds, and whether it does so element-wise. An element-wise
// consumption reaches the promises inside an array the identifier holds rather
// than the array itself, so it consumes exactly the bindings a plain await does
// not.
func (a *analyzer) isSafeIdentifierUse(identifier, function *ast.Node) (bool, bool) {
	if identifier == nil || identifier.Kind != ast.KindIdentifier {
		return false, false
	}
	current := identifier
	// viaElement records that an element access stood between the identifier
	// and the consumption, so the consumption reaches one element of what the
	// identifier holds rather than the value itself.
	viaElement := false
	for current != nil {
		current = internalUtils.OutermostTransparentExpression(current)
		parent := current.Parent
		if parent == nil {
			break
		}
		switch parent.Kind {
		case ast.KindAwaitExpression:
			return testFramework.AbruptCompletionPropagatesFailure(parent, function), viaElement
		case ast.KindReturnStatement:
			return testFramework.AbruptCompletionPropagatesFailure(parent, function), viaElement
		case ast.KindArrowFunction:
			return parent == function && parent.AsArrowFunction().Body == current, viaElement
		case ast.KindForOfStatement:
			if viaElement {
				return false, false
			}
			return forAwaitConsumesExpression(current, function), true
		case ast.KindArrayLiteralExpression:
			if viaElement {
				return false, false
			}
			if safePromiseAggregatorForExpression(parent, current, function) ||
				forAwaitConsumesExpression(parent, function) {
				return true, false
			}
			return false, false
		case ast.KindSpreadElement:
			// `[...list]` spreads every element into the literal, so a literal
			// that is consumed element-wise consumes what list holds.
			if viaElement {
				return false, false
			}
			array := parent.Parent
			if array == nil || array.Kind != ast.KindArrayLiteralExpression {
				return false, false
			}
			if safePromiseAggregatorForExpression(array, array, function) ||
				forAwaitConsumesExpression(array, function) {
				return true, true
			}
			return false, false
		case ast.KindCallExpression:
			if viaElement {
				return false, false
			}
			if a.isAsyncAssertionSink(parent, current) ||
				safePromiseWrapperForExpression(parent, current, function) {
				return true, false
			}
			if safePromiseAggregatorForValue(parent, current, function) {
				return true, true
			}
			return false, false
		case ast.KindConditionalExpression:
			conditional := parent.AsConditionalExpression()
			if conditional == nil ||
				(conditional.WhenTrue != current && conditional.WhenFalse != current) {
				return false, false
			}
			current = parent
		case ast.KindBinaryExpression:
			if !promiseValueFlowsThroughBinary(parent, current) {
				return false, false
			}
			current = parent
		case ast.KindElementAccessExpression:
			// A computed key cannot supply the returned promise.
			if parent.AsElementAccessExpression().Expression != current || viaElement {
				return false, false
			}
			viaElement = true
			current = parent
		default:
			return false, false
		}
	}
	return false, false
}

// writePreservesPreviousValue reports whether an assignment to node can leave
// the value node already holds in place. A promise a candidate left there is
// truthy and non-nullish, so `p ||= chain` and `p ??= chain` never replace it,
// and neither does the longhand `p = p || chain`. `p &&= chain` and
// `p = p && chain` always do, and are not included.
func (a *analyzer) writePreservesPreviousValue(node *ast.Node) bool {
	current := internalUtils.OutermostTransparentExpression(node)
	if current == nil || current.Parent == nil || !ast.IsAssignmentExpression(current.Parent, false) {
		return false
	}
	binary := current.Parent.AsBinaryExpression()
	if binary == nil || binary.Left != current {
		return false
	}
	switch binary.OperatorToken.Kind {
	case ast.KindBarBarEqualsToken, ast.KindQuestionQuestionEqualsToken:
		return true
	case ast.KindEqualsToken:
		return a.assignmentPreservesSymbol(binary.Right, a.symbolOf(node))
	}
	return false
}

// assignmentPreservesSymbol reports whether value, assigned to symbol, can
// evaluate to the value symbol already holds. `p = p || chain` keeps a promise
// p holds, because a promise is truthy, so the write must not kill an earlier
// candidate for p.
func (a *analyzer) assignmentPreservesSymbol(value *ast.Node, symbol *ast.Symbol) bool {
	value = internalUtils.SkipAssertionsAndParens(value)
	if value == nil || symbol == nil {
		return false
	}
	switch value.Kind {
	case ast.KindIdentifier:
		return a.symbolOf(value) == symbol
	case ast.KindConditionalExpression:
		// Both branches must be able to be the old value. `p = c ? p : other`
		// drops it whenever c is falsy.
		conditional := value.AsConditionalExpression()
		return conditional != nil &&
			a.assignmentPreservesSymbol(conditional.WhenTrue, symbol) &&
			a.assignmentPreservesSymbol(conditional.WhenFalse, symbol)
	case ast.KindBinaryExpression:
		binary := value.AsBinaryExpression()
		if binary == nil {
			return false
		}
		switch binary.OperatorToken.Kind {
		case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
			// Only the left operand survives: a promise is truthy and
			// non-nullish, so `p = p || other` keeps p, while `p = other || p`
			// drops it for any truthy other. `&&` is absent because neither
			// operand survives it.
			return a.assignmentPreservesSymbol(binary.Left, symbol)
		case ast.KindCommaToken:
			return a.assignmentPreservesSymbol(binary.Right, symbol)
		}
	}
	return false
}

// forAwaitConsumesExpression reports whether node is the iterable of a
// `for await` loop, which awaits every element and lets a rejection leave the
// loop the way an await does.
func forAwaitConsumesExpression(node, function *ast.Node) bool {
	current := internalUtils.OutermostTransparentExpression(node)
	if current == nil || current.Parent == nil || current.Parent.Kind != ast.KindForOfStatement {
		return false
	}
	statement := current.Parent.AsForInOrOfStatement()
	return statement != nil && statement.AwaitModifier != nil &&
		statement.Expression == current &&
		testFramework.AbruptCompletionPropagatesFailure(current.Parent, function)
}

func promiseValueFlowsThroughBinary(parent, current *ast.Node) bool {
	if parent == nil || parent.Kind != ast.KindBinaryExpression {
		return false
	}
	binary := parent.AsBinaryExpression()
	if binary == nil {
		return false
	}
	switch binary.OperatorToken.Kind {
	case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
		return binary.Left == current || binary.Right == current
	case ast.KindAmpersandAmpersandToken:
		return binary.Right == current
	case ast.KindCommaToken:
		return binary.Right == current
	default:
		// `await (p ||= chain)` consumes the chain the assignment stored, so
		// the value carries on through the right-hand side of a logical
		// assignment too.
		return ast.IsLogicalOrCoalescingAssignmentOperator(binary.OperatorToken.Kind) &&
			binary.Right == current
	}
}

func safePromiseWrapperForExpression(callNode, value, function *ast.Node) bool {
	if callNode == nil || callNode.Kind != ast.KindCallExpression {
		return false
	}
	call := callNode.AsCallExpression()
	if call.Arguments == nil || len(call.Arguments.Nodes) != 1 ||
		internalUtils.SkipAssertionsAndParens(call.Arguments.Nodes[0]) != internalUtils.SkipAssertionsAndParens(value) ||
		testFramework.CalleeChainName(call.Expression) != "Promise.resolve" {
		return false
	}
	return expressionIsAwaitedOrReturned(callNode, function)
}

func safePromiseAggregatorForExpression(arrayNode, value, function *ast.Node) bool {
	if arrayNode == nil || arrayNode.Kind != ast.KindArrayLiteralExpression {
		return false
	}
	outerArray := internalUtils.OutermostTransparentExpression(arrayNode)
	if outerArray == nil || outerArray.Parent == nil || outerArray.Parent.Kind != ast.KindCallExpression {
		return false
	}
	callNode := outerArray.Parent
	call := callNode.AsCallExpression()
	if call.Arguments == nil || len(call.Arguments.Nodes) != 1 ||
		internalUtils.SkipAssertionsAndParens(call.Arguments.Nodes[0]) != internalUtils.SkipAssertionsAndParens(arrayNode) {
		return false
	}
	name := testFramework.CalleeChainName(call.Expression)
	if name != "Promise.all" {
		return false
	}
	return expressionIsAwaitedOrReturned(callNode, function)
}

// safePromiseAggregatorForValue reports whether callNode is an awaited or
// returned `Promise.all(value)`. Unlike safePromiseAggregatorForExpression the
// argument is not an array literal, so this only reaches promises held inside
// whatever value holds.
func safePromiseAggregatorForValue(callNode, value, function *ast.Node) bool {
	if callNode == nil || callNode.Kind != ast.KindCallExpression {
		return false
	}
	call := callNode.AsCallExpression()
	if call.Arguments == nil || len(call.Arguments.Nodes) != 1 ||
		internalUtils.SkipAssertionsAndParens(call.Arguments.Nodes[0]) != internalUtils.SkipAssertionsAndParens(value) ||
		testFramework.CalleeChainName(call.Expression) != "Promise.all" {
		return false
	}
	return expressionIsAwaitedOrReturned(callNode, function)
}

func expressionIsAwaitedOrReturned(node, function *ast.Node) bool {
	current := internalUtils.OutermostTransparentExpression(node)
	if current == nil || current.Parent == nil {
		return false
	}
	parent := current.Parent
	return (parent.Kind == ast.KindAwaitExpression &&
		testFramework.AbruptCompletionPropagatesFailure(parent, function)) ||
		(parent.Kind == ast.KindReturnStatement &&
			testFramework.AbruptCompletionPropagatesFailure(parent, function)) ||
		(parent.Kind == ast.KindArrowFunction &&
			parent.AsArrowFunction().Body == current)
}

func (a *analyzer) isAsyncAssertionSink(callNode, value *ast.Node) bool {
	return a.runtime.IsAsyncAssertionSink != nil &&
		a.runtime.IsAsyncAssertionSink(callNode, value)
}

func TopMostCallExpressionOnCallee(node *ast.Node) *ast.Node {
	top := node
	current := node
	for current != nil && current.Parent != nil {
		parent := current.Parent
		switch parent.Kind {
		case ast.KindParenthesizedExpression:
			current = parent
		case ast.KindPropertyAccessExpression:
			if parent.AsPropertyAccessExpression().Expression != current {
				return top
			}
			current = parent
		case ast.KindElementAccessExpression:
			if parent.AsElementAccessExpression().Expression != current {
				return top
			}
			current = parent
		case ast.KindCallExpression:
			if parent.AsCallExpression().Expression != current {
				return top
			}
			top = parent
			current = parent
		default:
			return top
		}
	}
	return top
}

func LeftMostCallExpression(node *ast.Node) *ast.Node {
	var leftMost *ast.Node
	current := node
	for current != nil {
		current = ast.SkipParentheses(current)
		if current == nil {
			break
		}
		switch current.Kind {
		case ast.KindCallExpression:
			leftMost = current
			current = current.AsCallExpression().Expression
		case ast.KindPropertyAccessExpression:
			current = current.AsPropertyAccessExpression().Expression
		case ast.KindElementAccessExpression:
			current = current.AsElementAccessExpression().Expression
		default:
			return leftMost
		}
	}
	return leftMost
}

func (a *analyzer) runDataflow(graph cfg.DataflowGraph, events *cfg.BlockEvents[flowEvent]) {
	// Tag a live chain with the innermost invocation in which it was
	// generated. Call sites precede the blocks of the body, so a tag
	// inside a body at its end means that some path bound the chain
	// during this invocation. Loop-carried bindings enter as inputs.
	type origins map[*chainGroup]*cfg.Block
	type state map[*ast.Symbol]origins
	in := make([]state, len(graph.Blocks))
	queued := make([]bool, len(graph.Blocks))
	queue := []*cfg.Block{graph.Blocks[0]}
	in[0] = state{}
	queued[0] = true

	merge := func(target state, source state) bool {
		changed := false
		for symbol, candidates := range source {
			if target[symbol] == nil {
				target[symbol] = origins{}
			}
			for candidate, origin := range candidates {
				if prev := target[symbol][candidate]; prev == nil || prev.Index() < origin.Index() {
					target[symbol][candidate] = origin
					changed = true
				}
			}
		}
		return changed
	}
	clone := func(input state) state {
		result := state{}
		merge(result, input)
		return result
	}

	enqueue := func(block *cfg.Block) {
		if !queued[block.Index()] {
			queue = append(queue, block)
			queued[block.Index()] = true
		}
	}
	send := func(to *cfg.Block, current state) {
		input := in[to.Index()]
		if input == nil {
			in[to.Index()] = clone(current)
			enqueue(to)
		} else if merge(input, current) {
			enqueue(to)
		}
	}
	// Every event operates independently on each pending chain. The body
	// can therefore process the union of its inputs. At its exit, each
	// caller gets its own surviving chains plus those bound in the body.
	type cleanup struct {
		cfg.Finalizer
		out state
	}
	var cleanups map[*cfg.Block]*cleanup
	if len(graph.Finalizers) != 0 {
		cleanups = make(map[*cfg.Block]*cleanup, 3*len(graph.Finalizers))
		for _, f := range graph.Finalizers {
			c := &cleanup{Finalizer: f}
			cleanups[f.End] = c
			for caller := range f.Callers() {
				cleanups[caller] = c
			}
		}
	}

	for len(queue) > 0 {
		block := queue[0]
		queue = queue[1:]
		queued[block.Index()] = false
		if !block.Reachable {
			continue
		}
		current := clone(in[block.Index()])
		for _, event := range events.At(block) {
			switch event.kind {
			case flowFailureExit:
				current = state{}
			case flowConsume:
				// An element-wise consumption reaches a chain held in an array
				// and nothing else; every other consumption is the reverse.
				candidates := current[event.symbol]
				for candidate := range candidates {
					if candidate.binding != nil &&
						candidate.binding.aggregate != event.aggregate {
						continue
					}
					delete(candidates, candidate)
				}
				if len(candidates) == 0 {
					delete(current, event.symbol)
				}
			case flowOverwrite:
				for candidate := range current[event.symbol] {
					candidate.safe = false
				}
				delete(current, event.symbol)
			case flowBind:
				if !event.extends {
					for candidate := range current[event.symbol] {
						candidate.safe = false
					}
					delete(current, event.symbol)
				}
				if current[event.symbol] == nil {
					current[event.symbol] = origins{}
				}
				current[event.symbol][event.candidate] = block
			}
		}

		if c := cleanups[block]; c != nil {
			if block == c.End {
				c.out = current
				for caller := range c.Callers() {
					if in[caller.Index()] != nil {
						enqueue(caller)
					}
				}
				continue
			}
			// Even a binding made at this exact site on a previous
			// iteration is an input of the current call.
			for _, candidates := range current {
				for candidate, origin := range candidates {
					if origin.Index() > block.Index() {
						candidates[candidate] = block
					}
				}
			}
			send(c.Entry, current)
			if c.out == nil {
				continue
			}
			current = clone(c.out)
			for symbol, candidates := range current {
				for candidate, origin := range candidates {
					if c.Contains(origin) {
						candidates[candidate] = block
					} else if input := in[block.Index()][symbol][candidate]; input != nil {
						candidates[candidate] = input
					} else {
						delete(candidates, candidate)
					}
				}
			}
		}
		reachableSuccessor := false
		for _, successor := range block.Successors {
			if successor.Reachable {
				reachableSuccessor = true
				send(successor, current)
			}
		}
		if !reachableSuccessor {
			for _, candidates := range current {
				for candidate := range candidates {
					candidate.safe = false
				}
			}
		}
	}
}

func (a *analyzer) propagateAndReport() {
	functionQueue := make([]*functionSummary, 0, len(a.functions))
	groupQueue := make([]*chainGroup, 0, len(a.ordered))
	for _, function := range a.functions {
		if !function.directAssertion {
			continue
		}
		function.hasAssertion = true
		functionQueue = append(functionQueue, function)
	}

	for len(functionQueue) > 0 || len(groupQueue) > 0 {
		if len(functionQueue) > 0 {
			function := functionQueue[0]
			functionQueue = functionQueue[1:]
			for owner := range function.owners {
				if owner.hasAssertion {
					continue
				}
				owner.hasAssertion = true
				groupQueue = append(groupQueue, owner)
			}
			continue
		}

		group := groupQueue[0]
		groupQueue = groupQueue[1:]
		if !group.safe || group.function.hasAssertion {
			continue
		}
		group.function.hasAssertion = true
		functionQueue = append(functionQueue, group.function)
	}

	// Every floating chain is reported once in source order. Two chains handed
	// to the same call share a report node and are two separate floating promises.
	reportable := make([]*chainGroup, 0, len(a.ordered))
	for _, group := range a.ordered {
		if !group.hasAssertion || group.safe {
			continue
		}
		reportable = append(reportable, group)
	}
	slices.SortFunc(reportable, func(a, b *chainGroup) int {
		if c := compareNodesByPosition(a.reportNode, b.reportNode); c != 0 {
			return c
		}
		return compareNodesByPosition(a.root, b.root)
	})
	for _, group := range reportable {
		a.ctx.ReportNode(group.reportNode, a.message)
	}
}
