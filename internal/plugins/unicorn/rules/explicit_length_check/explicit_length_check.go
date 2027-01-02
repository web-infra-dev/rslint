// Ported from eslint-plugin-unicorn v76.0.0; see LICENSE.
package explicit_length_check

import (
	_ "embed"
	"math"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/jsnum"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

//go:embed explicit_length_check.schema.json
var schemaJSON []byte

var ExplicitLengthCheckRule = rule.Rule{
	Name:   "unicorn/explicit-length-check",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveAnyIdentifierInContext(ctx, "length", "size") {
			return nil
		}
		nonZeroOperator := ast.KindGreaterThanToken
		if len(options) > 0 {
			if option, ok := options[0].(map[string]any); ok && option["non-zero"] == "not-equal" {
				nonZeroOperator = ast.KindExclamationEqualsEqualsToken
			}
		}
		var evaluator *staticeval.StaticStringEvaluator
		var initialEvaluator *staticeval.StaticStringEvaluator
		var unsafeObjects map[*ast.Node]bool
		evalInitial := func() *staticeval.StaticStringEvaluator {
			if initialEvaluator == nil {
				initialEvaluator = rulectx.For(ctx)
			}
			return initialEvaluator
		}
		return rule.RuleListeners{
			ast.KindPropertyAccessExpression: func(length *ast.Node) {
				pae := length.AsPropertyAccessExpression()
				name := pae.Name()
				if name == nil || name.Kind != ast.KindIdentifier {
					return
				}
				property := name.AsIdentifier().Text
				if property != "length" && property != "size" {
					return
				}
				if ast.IsOptionalChain(length) {
					return
				}
				receiver := pae.Expression
				if receiver.Kind == ast.KindThisKeyword {
					return
				}
				if receiver.Kind == ast.KindParenthesizedExpression || receiver.Kind == ast.KindAsExpression || receiver.Kind == ast.KindSatisfiesExpression {
					if utils.ESTreeRuntimeExpression(receiver).Kind == ast.KindThisKeyword {
						return
					}
				}
				parent := utils.ESTreeParent(length)
				if parent == nil {
					return
				}
				var node *ast.Node
				zero, autoFix := false, true
				switch parent.Kind {
				case ast.KindBinaryExpression:
					bin := parent.AsBinaryExpression()
					op := bin.OperatorToken.Kind
					switch op {
					case ast.KindEqualsEqualsEqualsToken, ast.KindEqualsEqualsToken, ast.KindLessThanEqualsToken,
						ast.KindExclamationEqualsEqualsToken, ast.KindExclamationEqualsToken,
						ast.KindGreaterThanToken, ast.KindLessThanToken, ast.KindGreaterThanEqualsToken:
						comparison, isZero := classifyLengthComparison(parent, bin)
						if comparison == nil {
							return
						}
						ancestor, negative := unicornutil.BooleanAncestor(ctx, comparison)
						node, zero = ancestor, isZero != negative
					case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken:
						if unicornutil.IsBooleanExpression(ctx, parent) || unicornutil.IsControlFlowTest(parent) {
							node = length
						} else if op == ast.KindAmpersandAmpersandToken {
							node, autoFix = length, false
						} else {
							return
						}
					default:
						return
					}
				case ast.KindPrefixUnaryExpression:
					if parent.AsPrefixUnaryExpression().Operator != ast.KindExclamationToken {
						return
					}
					ancestor, negative := unicornutil.BooleanAncestor(ctx, parent)
					node, zero = ancestor, !negative
				case ast.KindCallExpression:
					if !unicornutil.IsGlobalBooleanCall(ctx, parent) || utils.ESTreeRuntimeExpression(parent.Arguments()[0]) != length {
						return
					}
					ancestor, negative := unicornutil.BooleanAncestor(ctx, parent)
					node, zero = ancestor, negative
				case ast.KindIfStatement, ast.KindWhileStatement, ast.KindDoStatement:
					if utils.ESTreeRuntimeExpression(parent.Expression()) != length {
						return
					}
					node = length
				case ast.KindConditionalExpression:
					if utils.ESTreeRuntimeExpression(parent.AsConditionalExpression().Condition) != length {
						return
					}
					node = length
				case ast.KindForStatement:
					if utils.ESTreeRuntimeExpression(parent.AsForStatement().Condition) != length {
						return
					}
					node = length
				default:
					return
				}
				operator, code, id, description := nonZeroOperator, "> 0", "non-zero", "is not zero."
				if nonZeroOperator == ast.KindExclamationEqualsEqualsToken {
					code = "!== 0"
				}
				if zero {
					operator, code, id, description = ast.KindEqualsEqualsEqualsToken, "=== 0", "zero", "is zero."
				}
				if compareRight(node, operator, 0) {
					return
				}
				if isGuarded(ctx, node, length) {
					return
				}
				if evaluator == nil {
					evaluator = rulectx.ForWithCallEscapes(ctx)
					unsafeObjects = make(map[*ast.Node]bool)
				}
				if shouldSkipLengthCheck(ctx, evaluator, evalInitial, unsafeObjects, length) {
					return
				}
				message := rule.RuleMessage{
					Id: id, Description: "Use `." + property + " " + code + "` when checking " + property + " " + description,
					Data: map[string]string{"property": property, "code": code},
				}
				reportParent := utils.ESTreeParent(node)
				// Replacing the left operand of `!length > 0` would change the
				// meaning through precedence. Upstream offers no edit here.
				if unicornutil.IsLogicalNot(node) && isBinaryComparisonParent(reportParent, node) {
					ctx.ReportNode(node, message)
					return
				}
				fix := func() []rule.RuleFix {
					memberRange := utils.TrimNodeTextRange(ctx.SourceFile, length)
					if node != length {
						nodeRange := utils.TrimNodeTextRange(ctx.SourceFile, node)
						if ctx.Comments.HasInRange(nodeRange.Pos(), memberRange.Pos()) ||
							ctx.Comments.HasInRange(memberRange.End(), nodeRange.End()) {
							return nil
						}
					}
					fixed := ctx.SourceFile.Text()[memberRange.Pos():memberRange.End()] + " " + code
					if comparisonNeedsParentheses(node, operator) {
						fixed = "(" + fixed + ")"
					}
					if unicornutil.NeedsSemicolonBefore(ctx.SourceFile, node, fixed) {
						fixed = ";" + fixed
					}
					fixes := []rule.RuleFix{rule.RuleFixReplace(ctx.SourceFile, node, fixed)}
					return append(fixes, unicornutil.SpaceAroundKeywordFixes(ctx.SourceFile, node)...)
				}
				if autoFix {
					ctx.ReportNodeWithDeferredFixes(node, message, fix)
				} else {
					ctx.ReportNodeWithDeferredSuggestions(node, message, func() []rule.RuleSuggestion {
						fixes := fix()
						if len(fixes) == 0 {
							return nil
						}
						return []rule.RuleSuggestion{{
							Message:  rule.RuleMessage{Id: "suggestion", Description: "Replace `." + property + "` with `." + property + " " + code + "`.", Data: message.Data},
							FixesArr: fixes,
						}}
					})
				}
			},
		}
	},
}

func shouldSkipLengthCheck(
	ctx rule.RuleContext,
	evaluator *staticeval.StaticStringEvaluator,
	evalInitial func() *staticeval.StaticStringEvaluator,
	unsafeObjects map[*ast.Node]bool,
	member *ast.Node,
) bool {
	receiver := utils.SkipAssertionsAndParens(member.Expression())
	object := receiver
	if ast.IsIdentifier(object) {
		initializer, local, known := evaluator.ResolveInitializerAcrossFiles(object)
		if !known {
			return false
		}
		unwrapped := utils.SkipAssertionsAndParens(initializer)
		if local && unwrapped != nil && unwrapped.Kind == ast.KindObjectLiteralExpression && ctx.Refs != nil {
			if isLocalObjectUnsafe(ctx, unsafeObjects, object, initializer) {
				return true
			}
			object = unwrapped
		} else {
			// Follow alias chains across files without touching ctx.Refs on
			// foreign nodes. Once an object literal is reachable through an
			// alias or foreign binding, its writes and escapes cannot be ruled
			// out, so fail closed.
			crossedForeign := !local
			object = unwrapped
			var seen map[*ast.Node]bool
			for object != nil && ast.IsIdentifier(object) {
				if seen[object] {
					break
				}
				if seen == nil {
					seen = make(map[*ast.Node]bool, 4)
				}
				seen[object] = true
				next, nextLocal, ok := evaluator.ResolveInitializerAcrossFiles(object)
				if !ok {
					break
				}
				crossedForeign = crossedForeign || !nextLocal
				object = utils.SkipAssertionsAndParens(next)
			}
			if object != nil && object.Kind == ast.KindObjectLiteralExpression {
				return true
			}
			if value, known := evaluator.EvalValue(member); known {
				return !isCardinality(value)
			}
			if value, known := evalInitial().EvalValue(member); known && !isCardinality(value) {
				return true
			}
			return (crossedForeign || exprReferencesForeignInitializer(evaluator, object)) &&
				!isKnownCollectionForProperty(ctx, receiver, member.Name().Text())
		}
	}
	if ast.IsObjectLiteralExpression(object) {
		return shouldSkipObjectLiteral(ctx, evaluator, unsafeObjects, object, member)
	}
	if value, known := evaluator.EvalValue(member); known {
		return !isCardinality(value)
	}
	if value, known := evalInitial().EvalValue(member); known && !isCardinality(value) {
		return true
	}
	return exprReferencesForeignInitializer(evaluator, receiver) &&
		!isKnownCollectionForProperty(ctx, receiver, member.Name().Text())
}

func isLocalObjectUnsafe(ctx rule.RuleContext, unsafeObjects map[*ast.Node]bool, object, initializer *ast.Node) bool {
	if skip, checked := unsafeObjects[initializer]; checked {
		return skip
	}
	// A local object can use these names for non-collection properties.
	// Check once whether references could change or expose it; do not
	// reconstruct values after writes or calls.
	unsafeObjects[initializer] = true
	sym := ctx.Refs.ResolveInFile(object)
	if sym == nil {
		return true
	}
	for _, reference := range ctx.Refs.References(sym) {
		if !utils.IsReadReference(reference) {
			continue
		}
		access := ast.FindAncestor(reference.Parent, func(parent *ast.Node) bool {
			return !ast.IsOuterExpression(parent, ast.OEKAll)
		})
		if access != nil && (access.Kind == ast.KindTypeOfExpression || access.Kind == ast.KindVoidExpression ||
			access.Kind == ast.KindExpressionStatement || unicornutil.IsBooleanExpression(ctx, reference) ||
			unicornutil.IsControlFlowTest(reference)) {
			continue
		}
		if access == nil || !ast.IsAccessExpression(access) || utils.SkipAssertionsAndParens(access.Expression()) != reference {
			return true
		}
		parent := ast.FindAncestor(access.Parent, func(parent *ast.Node) bool {
			return !ast.IsOuterExpression(parent, ast.OEKAll)
		})
		if utils.IsWriteReference(access) || utils.IsCallee(access) || ast.IsTaggedTemplateTag(access, false, true) ||
			(parent != nil && (parent.Kind == ast.KindDeleteExpression || ast.IsAccessExpression(parent))) {
			return true
		}
	}
	unsafeObjects[initializer] = false
	return false
}

// shouldSkipObjectLiteral applies a fail-closed whitelist to plain object
// literals: it reports only when the selected property is statically proven to
// be a non-negative integer cardinality without reading any escaped local
// object. Getters, methods, unresolved spreads, prototypes, and dynamic values
// on plain object literals are left unchanged.
func shouldSkipObjectLiteral(
	ctx rule.RuleContext,
	evaluator *staticeval.StaticStringEvaluator,
	unsafeObjects map[*ast.Node]bool,
	object *ast.Node,
	member *ast.Node,
) bool {
	if object.AsObjectLiteralExpression().Properties == nil {
		return true
	}
	targetName := member.Name().Text()
	properties := object.AsObjectLiteralExpression().Properties.Nodes
	for _, property := range properties {
		if property.Kind == ast.KindGetAccessor {
			return true
		}
	}
	for i := len(properties) - 1; i >= 0; i-- {
		property := properties[i]
		if property.Kind == ast.KindSpreadAssignment {
			// A trailing spread can shadow earlier properties. Allow EvalValue
			// only when no expression in the literal references an escaped
			// local object (handles e.g. `{ size: -1, ...Object.freeze({ size: 2 }) }`
			// while failing closed on non-call escapes like `globalThis.ref = escaped`).
			if objectLiteralHasUnsafeLocalObject(ctx, evaluator, unsafeObjects, properties) {
				return true
			}
			value, known := evaluator.EvalValue(member)
			return !known || !isCardinality(value)
		}
		if property.Kind == ast.KindPropertyAssignment && ast.IsProtoSetter(property.Name()) {
			continue
		}
		if property.Name() != nil && exprHasUnsafeLocalObject(ctx, evaluator, unsafeObjects, property.Name()) {
			return true
		}
		name, known := evaluator.EvalPropertyName(property.Name())
		if !known {
			return true
		}
		if name != targetName {
			continue
		}
		if _, value, ok := unicornutil.ObjectDataProperty(property); ok {
			if exprHasUnsafeLocalObject(ctx, evaluator, unsafeObjects, value) {
				return true
			}
			if evaluated, known := evaluator.EvalValue(value); known {
				return !isCardinality(evaluated)
			}
		}
		return true
	}
	// No own matching property found (e.g. `{ __proto__: ... }` or `{ other: unknown }`).
	if objectLiteralHasUnsafeLocalObject(ctx, evaluator, unsafeObjects, properties) {
		return true
	}
	value, known := evaluator.EvalValue(member)
	return !known || !isCardinality(value)
}

func objectLiteralHasUnsafeLocalObject(
	ctx rule.RuleContext,
	evaluator *staticeval.StaticStringEvaluator,
	unsafeObjects map[*ast.Node]bool,
	properties []*ast.Node,
) bool {
	for _, property := range properties {
		if exprHasUnsafeLocalObject(ctx, evaluator, unsafeObjects, property) {
			return true
		}
	}
	return false
}

// exprHasUnsafeLocalObject reports whether expr directly references a local
// object-literal binding (or local alias chain) that fails isLocalObjectUnsafe,
// guarding against non-call escapes (e.g. `globalThis.ref = escaped` or
// `return escaped`) that call-escape analysis does not track.
func exprHasUnsafeLocalObject(
	ctx rule.RuleContext,
	evaluator *staticeval.StaticStringEvaluator,
	unsafeObjects map[*ast.Node]bool,
	expr *ast.Node,
) bool {
	if expr == nil || ctx.Refs == nil {
		return false
	}
	var seen map[*ast.Node]bool
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node == nil || ast.IsTypeNode(node) {
			return false
		}
		switch node.Kind {
		case ast.KindFunctionExpression, ast.KindArrowFunction, ast.KindClassExpression, ast.KindTypeQuery:
			return false
		}
		if ast.IsIdentifier(node) {
			if !scope.IsReferenceIdentifier(node) {
				return false
			}
			cur := node
			for cur != nil && ast.IsIdentifier(cur) {
				if seen[cur] {
					return false
				}
				if seen == nil {
					seen = make(map[*ast.Node]bool, 4)
				}
				seen[cur] = true
				next, local, ok := evaluator.ResolveInitializerAcrossFiles(cur)
				if !ok || !local {
					return false
				}
				unwrapped := utils.SkipAssertionsAndParens(next)
				if unwrapped != nil && unwrapped.Kind == ast.KindObjectLiteralExpression {
					return isLocalObjectUnsafe(ctx, unsafeObjects, cur, next) || visit(unwrapped)
				}
				cur = unwrapped
			}
			if cur != nil && cur != node {
				return visit(cur)
			}
			return false
		}
		return node.ForEachChild(visit)
	}
	return visit(expr)
}

func isDefaultLibCollectionOwner(owner *ast.Symbol) bool {
	if owner == nil {
		return false
	}
	if owner.Flags()&ast.SymbolFlagsValue != 0 {
		return true
	}
	switch owner.Name() {
	case "ReadonlyArray", "ReadonlyMap", "ReadonlySet", "HTMLCollectionBase", "IArguments":
		return true
	}
	return false
}

// isKnownCollectionForProperty reports whether receiver's TypeScript type
// proves that property ("length" or "size") comes strictly from a non-optional,
// numeric default-library runtime collection declaration (covering built-in
// arrays, tuples, strings, typed arrays, Map, Set, DOM collections such as
// NodeList/HTMLCollection, subclasses inheriting those properties, and unions
// thereof) while rejecting user-defined interfaces/classes (Game.Map,
// Model.Array), overridden getters, structural/WebIDL dictionary interfaces
// without runtime constructors (ArrayLike, ReadonlySetLike, CSSNumericType),
// mapped/anonymous types (Pick<Set<number>, "size">), and any/unknown.
func isKnownCollectionForProperty(ctx rule.RuleContext, receiver *ast.Node, property string) bool {
	if ctx.TypeChecker == nil || receiver == nil {
		return false
	}
	prog := lintprogram.FromContext(&ctx)
	if prog == nil {
		return false
	}
	t := ctx.TypeChecker.GetTypeAtLocation(receiver)
	if t == nil {
		return false
	}
	count := 0
	ok := true
	var seen map[*checker.Type]bool
	var check func(*checker.Type)
	check = func(cur *checker.Type) {
		if !ok || cur == nil {
			ok = false
			return
		}
		if utils.IsTypeFlagSet(cur, checker.TypeFlagsNull|checker.TypeFlagsUndefined) {
			return
		}
		if utils.IsTypeFlagSet(cur, checker.TypeFlagsAny|checker.TypeFlagsUnknown|checker.TypeFlagsNever) || utils.IsIntrinsicErrorType(cur) {
			ok = false
			return
		}
		if utils.IsUnionType(cur) {
			for _, part := range utils.UnionTypeParts(cur) {
				check(part)
				if !ok {
					return
				}
			}
			return
		}
		if property == "length" && (utils.IsTypeFlagSet(cur, checker.TypeFlagsStringLike) || checker.IsTupleType(cur)) {
			count++
			return
		}
		if constraint := checker.Checker_getBaseConstraintOfType(ctx.TypeChecker, cur); constraint != nil && constraint != cur {
			if seen[cur] {
				ok = false
				return
			}
			if seen == nil {
				seen = make(map[*checker.Type]bool, 4)
			}
			seen[cur] = true
			defer delete(seen, cur)
			check(constraint)
			return
		}
		if utils.IsTypeParameter(cur) {
			ok = false
			return
		}
		count++
		if checker.Type_objectFlags(cur)&(checker.ObjectFlagsMapped|checker.ObjectFlagsAnonymous) != 0 {
			ok = false
			return
		}
		propSym := ctx.TypeChecker.GetPropertyOfType(cur, property)
		if propSym == nil || len(propSym.Declarations()) == 0 ||
			propSym.Flags()&ast.SymbolFlagsOptional != 0 ||
			propSym.CheckFlags()&ast.CheckFlagsMapped != 0 {
			ok = false
			return
		}
		for _, decl := range propSym.Declarations() {
			sf := ast.GetSourceFileOfNode(decl)
			if sf == nil || !prog.IsSourceFileDefaultLibrary(sf) {
				ok = false
				return
			}
			var owner *ast.Symbol
			if decl.Parent != nil {
				owner = decl.Parent.Symbol()
			}
			if owner == nil {
				owner = propSym.Parent()
			}
			if !isDefaultLibCollectionOwner(owner) {
				ok = false
				return
			}
		}
		if !isStrictlyNumericType(ctx.TypeChecker.GetTypeOfPropertyOfType(cur, property)) {
			ok = false
			return
		}
	}
	check(t)
	return ok && count > 0
}

func isStrictlyNumericType(t *checker.Type) bool {
	if t == nil {
		return false
	}
	parts := utils.UnionTypeParts(t)
	if len(parts) == 0 {
		return false
	}
	for _, part := range parts {
		if !utils.IsTypeFlagSet(part, checker.TypeFlagsNumberLike) {
			return false
		}
		if utils.IsTypeFlagSet(part, checker.TypeFlagsNumberLiteral) {
			literal := part.AsLiteralType()
			if literal == nil || !isCardinality(literal.Value()) {
				return false
			}
		}
	}
	return true
}

// exprReferencesForeignInitializer reports whether evaluating value depends on
// a non-ambient variable declared in another source file (directly or through
// local aliases). When EvalValue cannot fold a non-collection expression
// across files, failing closed prevents unsafe autofixes.
func exprReferencesForeignInitializer(evaluator *staticeval.StaticStringEvaluator, value *ast.Node) bool {
	if value == nil {
		return false
	}
	var seen map[*ast.Node]bool
	var visit func(node *ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node == nil || ast.IsTypeNode(node) {
			return false
		}
		// Do not descend into deferred bodies or type-only nodes that do not
		// execute while computing the property value.
		switch node.Kind {
		case ast.KindFunctionExpression, ast.KindArrowFunction, ast.KindClassExpression,
			ast.KindTypeQuery:
			return false
		}
		if ast.IsIdentifier(node) {
			if !scope.IsReferenceIdentifier(node) {
				return false
			}
			cur := node
			for cur != nil && ast.IsIdentifier(cur) {
				if seen[cur] {
					return false
				}
				if seen == nil {
					seen = make(map[*ast.Node]bool, 4)
				}
				seen[cur] = true
				next, local, ok := evaluator.ResolveInitializerAcrossFiles(cur)
				if !ok {
					return false
				}
				if !local {
					return true
				}
				cur = utils.SkipAssertionsAndParens(next)
			}
			if cur != nil && cur != node {
				return visit(cur)
			}
			return false
		}
		return node.ForEachChild(visit)
	}
	return visit(value)
}

func isCardinality(value any) bool {
	number, numeric := value.(jsnum.Number)
	return numeric && number >= 0 && number <= jsnum.MaxSafeInteger && math.Trunc(float64(number)) == float64(number)
}

func isLengthOrSize(node *ast.Node) bool {
	if node == nil || node.Kind != ast.KindPropertyAccessExpression {
		return false
	}
	name := node.AsPropertyAccessExpression().Name()
	if name == nil || name.Kind != ast.KindIdentifier {
		return false
	}
	text := name.AsIdentifier().Text
	return (text == "length" || text == "size") && !ast.IsOptionalChain(node)
}

func isAnd(node *ast.Node) bool {
	return node != nil && node.Kind == ast.KindBinaryExpression && node.AsBinaryExpression().OperatorToken.Kind == ast.KindAmpersandAmpersandToken
}

func smallNumericLiteral(node *ast.Node) (int, bool) {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil || node.Kind != ast.KindNumericLiteral {
		return 0, false
	}
	text := node.Text()
	switch text {
	case "0":
		return 0, true
	case "1":
		return 1, true
	}
	switch jsnum.FromString(text) {
	case 0:
		return 0, true
	case 1:
		return 1, true
	}
	return 0, false
}

func compareRight(node *ast.Node, operator ast.Kind, value int) bool {
	if node == nil || node.Kind != ast.KindBinaryExpression || node.AsBinaryExpression().OperatorToken.Kind != operator {
		return false
	}
	literal, ok := smallNumericLiteral(node.AsBinaryExpression().Right)
	return ok && literal == value
}

func classifyLengthComparison(parent *ast.Node, comparison *ast.BinaryExpression) (*ast.Node, bool) {
	op := comparison.OperatorToken.Kind
	// Normalize Yoda comparisons so only the right-hand literal is classified.
	value, ok := smallNumericLiteral(comparison.Left)
	if ok {
		switch op {
		case ast.KindGreaterThanToken:
			op = ast.KindLessThanToken
		case ast.KindGreaterThanEqualsToken:
			op = ast.KindLessThanEqualsToken
		case ast.KindLessThanToken:
			op = ast.KindGreaterThanToken
		case ast.KindLessThanEqualsToken:
			op = ast.KindGreaterThanEqualsToken
		}
	} else {
		value, ok = smallNumericLiteral(comparison.Right)
		if !ok {
			return nil, false
		}
	}
	if value == 0 {
		switch op {
		case ast.KindEqualsEqualsEqualsToken, ast.KindEqualsEqualsToken, ast.KindLessThanEqualsToken:
			return parent, true
		case ast.KindExclamationEqualsEqualsToken, ast.KindExclamationEqualsToken, ast.KindGreaterThanToken:
			return parent, false
		}
	} else {
		switch op {
		case ast.KindLessThanToken:
			return parent, true
		case ast.KindGreaterThanEqualsToken:
			return parent, false
		}
	}
	return nil, false
}

func lengthComparison(length *ast.Node, allowTypeScript bool) (*ast.Node, bool) {
	parent := utils.ESTreeParent(length)
	if allowTypeScript {
		for {
			if _, ok := utils.TransparentExpression(parent); !ok {
				break
			}
			parent = utils.ESTreeParent(parent)
		}
	}
	if parent == nil || parent.Kind != ast.KindBinaryExpression {
		return nil, false
	}
	return classifyLengthComparison(parent, parent.AsBinaryExpression())
}

// Only && siblings can establish these guards. Flatten without allocating an
// operand list, and retain explicit coercions as distinct operands.
func someAndOperand(node *ast.Node, predicate func(*ast.Node) bool) bool {
	node = utils.ESTreeRuntimeExpression(node)
	if isAnd(node) {
		binary := node.AsBinaryExpression()
		return someAndOperand(binary.Left, predicate) || someAndOperand(binary.Right, predicate)
	}
	return predicate(node)
}

func isGuarded(ctx rule.RuleContext, node, length *ast.Node) bool {
	root := node
	for isAnd(utils.ESTreeParent(root)) {
		root = utils.ESTreeParent(root)
	}
	if !isAnd(root) {
		return false
	}
	return someAndOperand(root, func(operand *ast.Node) bool {
		if operand == node {
			return false
		}
		if operand.Kind == ast.KindPropertyAccessExpression && !ast.IsOptionalChain(operand) && ast.IsIdentifier(operand.Name()) {
			switch operand.Name().Text() {
			case "depth", "height", "width":
				return unicornutil.IsSameReferenceWithContext(ctx, operand.Expression(), length.Expression())
			}
		}
		if node != length {
			return false
		}
		comparison := operand
		for unicornutil.IsLogicalNot(comparison) || unicornutil.IsGlobalBooleanCall(ctx, comparison) {
			if unicornutil.IsLogicalNot(comparison) {
				comparison = utils.ESTreeRuntimeExpression(comparison.AsPrefixUnaryExpression().Operand)
			} else {
				comparison = utils.ESTreeRuntimeExpression(comparison.Arguments()[0])
			}
		}
		if comparison.Kind != ast.KindBinaryExpression {
			return false
		}
		binary := comparison.AsBinaryExpression()
		member := utils.SkipAssertionsAndParens(binary.Left)
		if !isLengthOrSize(member) {
			member = utils.SkipAssertionsAndParens(binary.Right)
		}
		if !isLengthOrSize(member) || !unicornutil.IsSameReferenceWithContext(ctx, member, length) {
			return false
		}
		check, zero := lengthComparison(member, true)
		if check == nil {
			return false
		}
		ancestor, negative := unicornutil.BooleanAncestor(ctx, check)
		return ancestor == operand && zero == negative
	})
}

// The replacement is a comparison, even when the original node was a call
// or a negation. Preserve its grouping in the surrounding expression.
func comparisonNeedsParentheses(node *ast.Node, operator ast.Kind) bool {
	parent := node.Parent
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindBinaryExpression:
		precedence := ast.GetOperatorPrecedence(ast.KindBinaryExpression, operator, ast.OperatorPrecedenceFlagsNone)
		parentPrecedence := ast.GetExpressionPrecedence(parent)
		return precedence < parentPrecedence || (precedence == parentPrecedence && parent.AsBinaryExpression().Right == node)
	case ast.KindPrefixUnaryExpression, ast.KindDeleteExpression, ast.KindTypeOfExpression, ast.KindVoidExpression, ast.KindAwaitExpression,
		ast.KindTypeAssertionExpression, ast.KindNonNullExpression:
		return true
	case ast.KindTaggedTemplateExpression:
		return parent.AsTaggedTemplateExpression().Tag == node
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression, ast.KindCallExpression, ast.KindNewExpression,
		ast.KindExpressionWithTypeArguments:
		return parent.Expression() == node
	}
	return false
}

func isBinaryComparisonParent(parent, node *ast.Node) bool {
	if parent == nil || parent.Kind != ast.KindBinaryExpression || utils.ESTreeRuntimeExpression(parent.AsBinaryExpression().Left) != node {
		return false
	}
	op := parent.AsBinaryExpression().OperatorToken.Kind
	return !unicornutil.IsLogicalExpression(parent) && op != ast.KindQuestionQuestionToken && op != ast.KindCommaToken && !ast.IsAssignmentOperator(op)
}
