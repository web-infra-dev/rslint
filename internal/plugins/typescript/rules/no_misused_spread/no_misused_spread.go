package no_misused_spread

import (
	_ "embed"
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/typescriptutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

//go:embed no_misused_spread.schema.json
var schemaJSON []byte

func buildAddAwaitMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "addAwait",
		Description: "Add await operator.",
	}
}
func buildNoArraySpreadInObjectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noArraySpreadInObject",
		Description: "Using the spread operator on an array in an object will result in a list of indices.",
	}
}
func buildNoClassDeclarationSpreadInObjectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noClassDeclarationSpreadInObject",
		Description: "Using the spread operator on class declarations will spread only their static properties, and will lose their class prototype.",
	}
}
func buildNoClassInstanceSpreadInObjectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noClassInstanceSpreadInObject",
		Description: "Using the spread operator on class instances will lose their class prototype.",
	}
}
func buildNoFunctionSpreadInObjectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noFunctionSpreadInObject",
		Description: "Using the spread operator on a function without additional properties can cause unexpected behavior. Did you forget to call the function?",
	}
}
func buildNoIterableSpreadInObjectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noIterableSpreadInObject",
		Description: "Using the spread operator on an Iterable in an object can cause unexpected behavior.",
	}
}
func buildNoMapSpreadInObjectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noMapSpreadInObject",
		Description: "Using the spread operator on a Map in an object will result in an empty object. Did you mean to use `Object.fromEntries(map)` instead?",
	}
}
func buildNoPromiseSpreadInObjectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noPromiseSpreadInObject",
		Description: "Using the spread operator on Promise in an object can cause unexpected behavior. Did you forget to await the promise?",
	}
}
func buildNoStringSpreadMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id: "noStringSpread",
		Description: "Using the spread operator on a string can mishandle special characters, as can `.split(\"\")`.\n" +
			"- `...` produces Unicode code points, which will decompose complex emojis into individual emojis\n" +
			"- .split(\"\") produces UTF-16 code units, which breaks rich characters in many languages\n" +
			"Consider using `Intl.Segmenter` for locale-aware string decomposition.\n" +
			"Otherwise, if you don't need to preserve emojis or other non-Ascii characters, disable this lint rule on this line or configure the 'allow' rule option.",
	}
}
func buildReplaceMapSpreadInObjectMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "replaceMapSpreadInObject",
		Description: "Replace map spread in object with `Object.fromEntries()`",
	}
}

type NoMisusedSpreadOptions struct {
	Allow []typeutil.TypeOrValueSpecifier
}

func resolveOptions(ctx rule.RuleContext, options []any) NoMisusedSpreadOptions {
	if len(options) == 0 {
		return NoMisusedSpreadOptions{}
	}
	return rule.CachedByOptions(ctx, options, func() NoMisusedSpreadOptions {
		return parseOptions(options)
	})
}

func parseOptions(options []any) NoMisusedSpreadOptions {
	opts := NoMisusedSpreadOptions{}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if specifiers := typeutil.ParseTypeOrValueSpecifiers(optsMap["allow"]); specifiers != nil {
		opts.Allow = specifiers
	}
	return opts
}

func isString(t *checker.Type) bool {
	return utils.TypeRecurser(t, func(t *checker.Type) bool {
		return utils.IsTypeFlagSet(t, checker.TypeFlagsStringLike)
	})
}

type builtinSpreadKind uint8

const (
	builtinSpreadPromise builtinSpreadKind = 1 << iota
	builtinSpreadMap
)

func isClassConstructorType(t *checker.Type) bool {
	symbol := checker.Type_symbol(t)
	return symbol != nil && checker.Type_flags(t)&checker.TypeFlagsObject != 0 &&
		checker.Type_objectFlags(t)&checker.ObjectFlagsAnonymous != 0 &&
		symbol.Flags()&ast.SymbolFlagsClass != 0
}

// classifyBuiltinPromiseOrMap checks any requested subset of Promise-like
// (matching typeutil.IsPromiseLike, which excludes class constructors) and
// Map-like (matching typeutil.IsBuiltinSymbolLike for Map/ReadonlyMap/WeakMap)
// in a single base-type hierarchy walk per leaf.
func classifyBuiltinPromiseOrMap(
	prog *program.Program,
	typeChecker *checker.Checker,
	t *checker.Type,
	wanted builtinSpreadKind,
) builtinSpreadKind {
	if t == nil || wanted == 0 {
		return 0
	}

	classifyBases := func(root *checker.Type, memoWanted builtinSpreadKind) builtinSpreadKind {
		const singleBranchMemoThreshold = 16
		var memo map[*checker.Type]builtinSpreadKind
		var visit func(*checker.Type, builtinSpreadKind, int) builtinSpreadKind

		visitMemo := func(part *checker.Type, depth int) builtinSpreadKind {
			if memo == nil {
				memo = make(map[*checker.Type]builtinSpreadKind)
			}
			if partKind, ok := memo[part]; ok {
				return partKind
			}
			// Guard against cyclic types before recursing, and always query
			// with the full entry wanted mask (`memoWanted`), never a narrowed
			// `remaining` mask, so shared bases/intersections are never cached
			// with partial bits.
			memo[part] = 0
			partKind := visit(part, memoWanted, depth)
			memo[part] = partKind
			return partKind
		}

		visit = func(cur *checker.Type, curWanted builtinSpreadKind, depth int) builtinSpreadKind {
			if cur == nil || curWanted == 0 {
				return 0
			}
			flags := checker.Type_flags(cur)
			switch {
			case flags&checker.TypeFlagsUnion != 0:
				parts := cur.Types()
				if len(parts) == 1 && memo == nil && depth < singleBranchMemoThreshold {
					return visit(parts[0], curWanted, depth+1)
				}
				res := curWanted
				for _, part := range parts {
					res &= visitMemo(part, depth+1)
					if res == 0 {
						return 0
					}
				}
				return res
			case flags&checker.TypeFlagsIntersection != 0:
				parts := cur.Types()
				if len(parts) == 1 && memo == nil && depth < singleBranchMemoThreshold {
					return visit(parts[0], curWanted, depth+1)
				}
				var res builtinSpreadKind
				remaining := curWanted
				for _, part := range parts {
					res |= visitMemo(part, depth+1) & remaining
					remaining = curWanted &^ res
					if remaining == 0 {
						return res
					}
				}
				return res
			case flags&checker.TypeFlagsTypeParameter != 0:
				// Always memoize base-constraint hops so single-branch cycles
				// through generic heritage clauses (`interface A<T extends B> extends Id<T>`)
				// terminate cleanly.
				constraint := checker.Checker_getBaseConstraintOfType(typeChecker, cur)
				if constraint == nil {
					return 0
				}
				return visitMemo(constraint, depth+1) & curWanted
			}

			symbol := checker.Type_symbol(cur)
			if symbol == nil {
				return 0
			}
			var matched builtinSpreadKind
			switch symbol.Name() {
			case "Promise":
				if curWanted&builtinSpreadPromise != 0 && typeutil.IsSymbolFromDefaultLibrary(prog, symbol) {
					matched |= builtinSpreadPromise
				}
			case "Map", "ReadonlyMap", "WeakMap":
				if curWanted&builtinSpreadMap != 0 && typeutil.IsSymbolFromDefaultLibrary(prog, symbol) {
					matched |= builtinSpreadMap
				}
			}
			remaining := curWanted &^ matched
			if remaining == 0 || !typeutil.SymbolMayHaveBaseTypes(symbol) {
				return matched
			}
			declared := checker.Checker_getDeclaredTypeOfSymbol(typeChecker, symbol)
			candidates := checker.Checker_getBaseTypes(typeChecker, declared)
			if len(candidates) == 0 {
				return matched
			}
			if len(candidates) == 1 && memo == nil && depth < singleBranchMemoThreshold {
				return matched | visit(candidates[0], remaining, depth+1)
			}
			for _, part := range candidates {
				matched |= visitMemo(part, depth+1) & remaining
				remaining = curWanted &^ matched
				if remaining == 0 {
					return matched
				}
			}
			return matched
		}

		return visit(root, memoWanted, 0)
	}

	var visited map[*checker.Type]struct{}
	var visitType func(*checker.Type, builtinSpreadKind) builtinSpreadKind
	visitType = func(cur *checker.Type, curWanted builtinSpreadKind) builtinSpreadKind {
		if cur == nil || curWanted == 0 {
			return 0
		}
		flags := checker.Type_flags(cur)
		switch {
		case flags&checker.TypeFlagsUnion != 0:
			res := curWanted
			for _, part := range cur.Types() {
				res &= visitType(part, res)
				if res == 0 {
					return 0
				}
			}
			return res
		case flags&checker.TypeFlagsIntersection != 0:
			var res builtinSpreadKind
			for _, part := range cur.Types() {
				res |= visitType(part, curWanted&^res)
				if res == curWanted {
					return res
				}
			}
			return res
		case flags&checker.TypeFlagsTypeParameter != 0:
			if visited != nil {
				if _, seen := visited[cur]; seen {
					return 0
				}
			} else {
				visited = make(map[*checker.Type]struct{}, 4)
			}
			visited[cur] = struct{}{}
			res := visitType(checker.Checker_getBaseConstraintOfType(typeChecker, cur), curWanted)
			delete(visited, cur)
			return res
		}
		if curWanted&builtinSpreadPromise != 0 && isClassConstructorType(cur) {
			curWanted &^= builtinSpreadPromise
			if curWanted == 0 {
				return 0
			}
		}
		return classifyBases(cur, curWanted)
	}

	return visitType(t, wanted)
}

func isMap(prog *program.Program, typeChecker *checker.Checker, t *checker.Type) bool {
	return utils.TypeRecurser(t, func(leaf *checker.Type) bool {
		return classifyBuiltinPromiseOrMap(prog, typeChecker, leaf, builtinSpreadMap) != 0
	})
}

func isFunctionWithoutPropsLeaf(typeChecker *checker.Checker, t *checker.Type) bool {
	return len(utils.GetCallSignatures(typeChecker, t)) != 0 && len(checker.Checker_getPropertiesOfType(typeChecker, t)) == 0
}

func isClassInstanceLeaf(typeChecker *checker.Checker, t *checker.Type) bool {
	symbol := checker.Type_symbol(t)
	if symbol == nil {
		return false
	}
	decls := symbol.Declarations()
	if len(decls) == 0 {
		return false
	}
	// Pure anonymous object/type literals never merge with value declarations
	// and never yield construct signatures from GetTypeOfSymbolAtLocation.
	if symbol.CheckFlags() == 0 && (symbol.Flags() == ast.SymbolFlagsTypeLiteral || symbol.Flags() == ast.SymbolFlagsObjectLiteral) {
		return false
	}

	// If the type itself has a construct signature, it's a class(-like)
	if len(utils.GetConstructSignatures(typeChecker, t)) != 0 {
		return false
	}

	// If the type's symbol has a construct signature, the type is an instance.
	// Non-identifier declarations all resolve to the same symbol type in
	// GetTypeOfSymbolAtLocation, so avoid repeating the lookup across merged
	// interface declarations.
	checkedPlainDecl := false
	for _, decl := range decls {
		isPlainDecl := !ast.IsIdentifier(decl) && !ast.IsPrivateIdentifier(decl)
		if isPlainDecl {
			if checkedPlainDecl {
				continue
			}
			checkedPlainDecl = true
		}
		if len(utils.GetConstructSignatures(typeChecker, typeChecker.GetTypeOfSymbolAtLocation(symbol, decl))) != 0 {
			return true
		}
	}
	return false
}

func isClassDeclarationLeaf(t *checker.Type) bool {
	if utils.IsObjectType(t) && checker.Type_objectFlags(t)&checker.ObjectFlagsInstantiationExpressionType != 0 {
		return true
	}

	symbol := checker.Type_symbol(t)
	return symbol != nil && symbol.ValueDeclaration() != nil && (ast.IsClassExpression(symbol.ValueDeclaration()) || ast.IsClassDeclaration(symbol.ValueDeclaration()))
}

type objectSpreadViolation uint8

const (
	objectSpreadPromise objectSpreadViolation = iota + 1
	objectSpreadFunction
	objectSpreadMap
	objectSpreadArray
	objectSpreadIterable
	objectSpreadClassInstance
	objectSpreadClassDeclaration
	objectSpreadNone objectSpreadViolation = 255
)

const nonObjectIntrinsicFlags = checker.TypeFlagsAny |
	checker.TypeFlagsUnknown |
	checker.TypeFlagsNever |
	checker.TypeFlagsNull |
	checker.TypeFlagsUndefined |
	checker.TypeFlagsVoid

// classifyObjectSpread evaluates all object-spread checks in a single traversal
// over t's union/intersection leaves while preserving exact diagnostic
// precedence:
// Promise > FunctionWithoutProps > Map > Array > (Iterable && !String) > ClassInstance > ClassDeclaration.
func classifyObjectSpread(
	prog *program.Program,
	typeChecker *checker.Checker,
	t *checker.Type,
	getIteratorPropName func() string,
) objectSpreadViolation {
	if !utils.IsTypeFlagSet(t, checker.TypeFlagsUnionOrIntersection) {
		if utils.IsTypeFlagSet(t, nonObjectIntrinsicFlags|checker.TypeFlagsStringLike) {
			return objectSpreadNone
		}
		builtin := classifyBuiltinPromiseOrMap(prog, typeChecker, t, builtinSpreadPromise|builtinSpreadMap)
		if builtin&builtinSpreadPromise != 0 {
			return objectSpreadPromise
		}
		if isFunctionWithoutPropsLeaf(typeChecker, t) {
			return objectSpreadFunction
		}
		if builtin&builtinSpreadMap != 0 {
			return objectSpreadMap
		}
		if checker.Checker_isArrayOrTupleType(typeChecker, t) {
			return objectSpreadArray
		}
		if checker.Checker_getPropertyOfType(typeChecker, t, getIteratorPropName()) != nil {
			return objectSpreadIterable
		}
		if isClassInstanceLeaf(typeChecker, t) {
			return objectSpreadClassInstance
		}
		if isClassDeclarationLeaf(t) {
			return objectSpreadClassDeclaration
		}
		return objectSpreadNone
	}

	best := objectSpreadNone
	hasString := false
	hasIterable := false

	var visit func(*checker.Type)
	visit = func(cur *checker.Type) {
		if best == objectSpreadPromise {
			return
		}
		if utils.IsTypeFlagSet(cur, checker.TypeFlagsUnionOrIntersection) {
			for _, sub := range cur.Types() {
				visit(sub)
				if best == objectSpreadPromise {
					return
				}
			}
			return
		}
		if utils.IsTypeFlagSet(cur, nonObjectIntrinsicFlags) {
			return
		}
		if utils.IsTypeFlagSet(cur, checker.TypeFlagsStringLike) {
			hasString = true
			return
		}
		// Only Promise (priority 1) can beat Function (priority 2).
		if best == objectSpreadFunction {
			if classifyBuiltinPromiseOrMap(prog, typeChecker, cur, builtinSpreadPromise) != 0 {
				best = objectSpreadPromise
			}
			return
		}
		// Only Promise (priority 1) or Function (priority 2) can beat Map (priority 3).
		if best == objectSpreadMap {
			if classifyBuiltinPromiseOrMap(prog, typeChecker, cur, builtinSpreadPromise) != 0 {
				best = objectSpreadPromise
				return
			}
			if isFunctionWithoutPropsLeaf(typeChecker, cur) {
				best = objectSpreadFunction
			}
			return
		}
		builtin := classifyBuiltinPromiseOrMap(prog, typeChecker, cur, builtinSpreadPromise|builtinSpreadMap)
		if builtin&builtinSpreadPromise != 0 {
			best = objectSpreadPromise
			return
		}
		if isFunctionWithoutPropsLeaf(typeChecker, cur) {
			best = objectSpreadFunction
			return
		}
		if builtin&builtinSpreadMap != 0 {
			best = objectSpreadMap
			return
		}
		if best == objectSpreadArray {
			return
		}
		if checker.Checker_isArrayOrTupleType(typeChecker, cur) {
			best = objectSpreadArray
			return
		}
		if !hasIterable && !hasString && checker.Checker_getPropertyOfType(typeChecker, cur, getIteratorPropName()) != nil {
			hasIterable = true
		}
		// Keep checking class instance/declaration even when hasIterable is true,
		// because a later string leaf in the union/intersection cancels Iterable.
		if best > objectSpreadClassInstance && isClassInstanceLeaf(typeChecker, cur) {
			best = objectSpreadClassInstance
			return
		}
		if best > objectSpreadClassDeclaration && isClassDeclarationLeaf(cur) {
			best = objectSpreadClassDeclaration
		}
	}

	visit(t)
	if hasIterable && !hasString && objectSpreadIterable < best {
		return objectSpreadIterable
	}
	return best
}

// Rebuilding a sole-spread object from only its inner expression would drop
// comments in the braces, spread trivia, or parentheses stripped from the argument.
func mapSpreadNeedsCommentPreservation(ctx *rule.RuleContext, object, inner *ast.Node) bool {
	objectRange := utils.TrimNodeTextRange(ctx.SourceFile, object)
	innerRange := utils.TrimNodeTextRange(ctx.SourceFile, inner)
	comments := ctx.Comments.All()
	start := sort.Search(len(comments), func(i int) bool { return comments[i].End() > objectRange.Pos() })
	for _, comment := range comments[start:] {
		if comment.Pos() >= objectRange.End() {
			break
		}
		if comment.Pos() < innerRange.Pos() || comment.End() > innerRange.End() {
			return true
		}
	}
	return false
}

func mapSpreadFixesPreservingComments(ctx *rule.RuleContext, spread, argument *ast.Node) []rule.RuleFix {
	object := spread.Parent
	// Keep every comment and newline in place. Parentheses replace the braces
	// so a leading line comment cannot introduce ASI after return/throw/yield.
	fixes := []rule.RuleFix{
		rule.RuleFixReplaceRange(scanner.GetRangeOfTokenAtPosition(ctx.SourceFile, object.Pos()), "("),
		rule.RuleFixReplaceRange(scanner.GetRangeOfTokenAtPosition(ctx.SourceFile, spread.Pos()), "Object.fromEntries("),
		rule.RuleFixInsertAfter(argument, ")"),
		rule.RuleFixReplaceRange(object.Loc.WithPos(object.End()-1), ")"),
	}
	if token, ok := utils.TokenAtOrAfter(ctx.SourceFile, argument.End()); ok && token.Kind == ast.KindCommaToken {
		// A trailing object comma must not become a comma expression inside ().
		fixes = append(fixes, rule.RuleFixRemoveRange(token.Range()))
	}
	return fixes
}

var NoMisusedSpreadRule = rule.CreateRule(rule.Rule{
	Name:             "no-misused-spread",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := resolveOptions(ctx, options)
		prog := program.FromContext(&ctx)
		var iteratorPropName string
		hasIteratorPropName := false
		getIteratorPropName := func() string {
			if !hasIteratorPropName {
				iteratorPropName = checker.Checker_getPropertyNameForKnownSymbolName(ctx.TypeChecker, "iterator")
				hasIteratorPropName = true
			}
			return iteratorPropName
		}

		checkArrayOrCallSpread := func(node *ast.Node) {
			t := utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, node.AsSpreadElement().Expression)
			if isString(t) && (len(opts.Allow) == 0 || !typeutil.TypeMatchesSomeSpecifier(t, opts.Allow, nil, prog)) {
				ctx.ReportNode(node, buildNoStringSpreadMessage())
			}
		}

		insertAwaitFix := func(node *ast.Node) []rule.RuleFix {
			if utils.IsHigherPrecedenceThanAwait(node) {
				return []rule.RuleFix{
					rule.RuleFixInsertBefore(ctx.SourceFile, node, "await "),
				}
			}
			return []rule.RuleFix{
				rule.RuleFixInsertBefore(ctx.SourceFile, node, "await ("),
				rule.RuleFixInsertAfter(node, ")"),
			}
		}

		getMapSpreadSuggestions := func(node *ast.Node, argument *ast.Node, t *checker.Type) []rule.RuleSuggestion {
			// TODO(port): do we need this loop?
			for _, part := range utils.UnionTypeParts(t) {
				if !isMap(prog, ctx.TypeChecker, part) {
					return nil
				}
			}

			// ESTree omits parentheses. Replace the complete target instead of
			// inserting around tsgo nodes, whose ranges include leading trivia.
			inner := ast.SkipParentheses(argument)
			text := utils.TrimNodeTextRange(ctx.SourceFile, inner)
			code := ctx.SourceFile.Text()[text.Pos():text.End()]
			if !utils.IsStrongPrecedenceNode(inner) {
				code = "(" + code + ")"
			}
			target := inner
			if ast.IsObjectLiteralExpression(node.Parent) && len(node.Parent.AsObjectLiteralExpression().Properties.Nodes) == 1 {
				target = node.Parent
				if mapSpreadNeedsCommentPreservation(&ctx, target, inner) {
					return []rule.RuleSuggestion{{
						Message:  buildReplaceMapSpreadInObjectMessage(),
						FixesArr: mapSpreadFixesPreservingComments(&ctx, node, argument),
					}}
				}
			}
			code = "Object.fromEntries(" + code + ")"
			if typescriptutil.IsWeakPrecedenceParent(target) {
				code = "(" + code + ")"
			}
			if target == node.Parent {
				// The replacement starts with an identifier where the object used
				// to start with `{`, as in `return{ ...map }`.
				code = utils.SafeReplacementText(ctx.SourceFile, target, code)
			}
			return []rule.RuleSuggestion{{
				Message:  buildReplaceMapSpreadInObjectMessage(),
				FixesArr: []rule.RuleFix{rule.RuleFixReplace(ctx.SourceFile, target, code)},
			}}
		}

		checkObjectSpread := func(node *ast.Node, argument *ast.Node) {
			t := utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, argument)

			if len(opts.Allow) > 0 && typeutil.TypeMatchesSomeSpecifier(t, opts.Allow, nil, prog) {
				return
			}

			violation := classifyObjectSpread(prog, ctx.TypeChecker, t, getIteratorPropName)
			if violation == objectSpreadNone {
				return
			}

			switch violation {
			case objectSpreadPromise:
				ctx.ReportNodeWithDeferredSuggestions(node, buildNoPromiseSpreadInObjectMessage(), func() []rule.RuleSuggestion {
					return []rule.RuleSuggestion{{
						Message:  buildAddAwaitMessage(),
						FixesArr: insertAwaitFix(ast.SkipParentheses(argument)),
					}}
				})
			case objectSpreadFunction:
				ctx.ReportNode(node, buildNoFunctionSpreadInObjectMessage())
			case objectSpreadMap:
				ctx.ReportNodeWithDeferredSuggestions(node, buildNoMapSpreadInObjectMessage(), func() []rule.RuleSuggestion {
					return getMapSpreadSuggestions(node, argument, t)
				})
			case objectSpreadArray:
				ctx.ReportNode(node, buildNoArraySpreadInObjectMessage())
			case objectSpreadIterable:
				ctx.ReportNode(node, buildNoIterableSpreadInObjectMessage())
			case objectSpreadClassInstance:
				ctx.ReportNode(node, buildNoClassInstanceSpreadInObjectMessage())
			case objectSpreadClassDeclaration:
				ctx.ReportNode(node, buildNoClassDeclarationSpreadInObjectMessage())
			}
		}

		return rule.RuleListeners{
			ast.KindSpreadElement: func(node *ast.Node) {
				parent := node.Parent
				if parent == nil {
					return
				}
				switch parent.Kind {
				case ast.KindArrayLiteralExpression:
					if !utils.IsInAssignmentPattern(node) {
						checkArrayOrCallSpread(node)
					}
				case ast.KindCallExpression:
					if node != parent.Expression() {
						checkArrayOrCallSpread(node)
					}
				}
			},
			ast.KindSpreadAssignment: func(node *ast.Node) {
				parent := node.Parent
				if parent != nil && parent.Kind == ast.KindObjectLiteralExpression && !utils.IsInAssignmentPattern(node) {
					checkObjectSpread(node, node.AsSpreadAssignment().Expression)
				}
			},
			ast.KindJsxSpreadAttribute: func(node *ast.Node) {
				checkObjectSpread(node, node.AsJsxSpreadAttribute().Expression)
			},
		}
	},
})
