package no_unnecessary_parameter_property_assignment

import (
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// NoUnnecessaryParameterPropertyAssignmentRule mirrors
// @typescript-eslint/no-unnecessary-parameter-property-assignment.
//
// It flags `this.X = X` (and the `||= && ??= && &&=` variants) inside a
// constructor body whenever the constructor itself declares a parameter
// property named X — the parameter-property syntax already performs the
// assignment, so the explicit one is redundant.
//
// https://typescript-eslint.io/rules/no-unnecessary-parameter-property-assignment
// Upstream source: packages/eslint-plugin/src/rules/no-unnecessary-parameter-property-assignment.ts
var NoUnnecessaryParameterPropertyAssignmentRule = rule.CreateRule(rule.Rule{
	Name:             "no-unnecessary-parameter-property-assignment",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run:              run,
})

// reportInfo mirrors upstream's per-ClassBody stack frame.
//
//   - assignedBeforeConstructor: property names that are assigned in a class
//     field initializer (directly, or via an arrow IIFE whose CallExpression
//     is the PropertyDeclaration.Initializer). If a name shows up here, any
//     `this.X = X` candidate that already landed in unnecessaryAssignments is
//     suppressed on ClassBody:exit.
//   - assignedBeforeUnnecessary: property names that received a non-unnecessary
//     assignment operator (`+=`, `-=`, …) earlier in the SAME constructor —
//     a later `this.X = X` is then treated as a re-assignment, not a redundant
//     one, and won't be pushed.
//   - unnecessaryAssignments: candidate `this.X = X` (or `||= && ??= && &&=`)
//     assignments that survived the assignedBeforeUnnecessary gate; reported on
//     ClassBody:exit unless suppressed by assignedBeforeConstructor.
type reportInfo struct {
	assignedBeforeConstructor map[string]bool
	assignedBeforeUnnecessary map[string]bool
	unnecessaryAssignments    []unnecessaryAssignment
}

type unnecessaryAssignment struct {
	name string
	node *ast.Node
}

func constructorHasAnyParameterProperty(constructorNode *ast.Node) bool {
	for _, param := range constructorNode.Parameters() {
		if !ast.IsParameterPropertyDeclaration(param, constructorNode) {
			continue
		}
		if nameNode := param.Name(); nameNode != nil && ast.IsIdentifier(nameNode) {
			return true
		}
	}
	return false
}

func visitDecoratorsAndComputedName(node *ast.Node, visit ast.Visitor) {
	if mods := node.Modifiers(); mods != nil {
		for _, m := range mods.Nodes {
			if m != nil && m.Kind == ast.KindDecorator {
				visit(m)
			}
		}
	}
	if name := node.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
		visit(name)
	}
}

func visitNestedClassOuterExpressions(classNode *ast.Node, includeMemberOuter bool, visit ast.Visitor) {
	if mods := classNode.Modifiers(); mods != nil {
		for _, m := range mods.Nodes {
			if m != nil && m.Kind == ast.KindDecorator {
				visit(m)
			}
		}
	}
	if clauses := utils.GetHeritageClauses(classNode); clauses != nil {
		for _, clause := range clauses.Nodes {
			visit(clause)
		}
	}
	if !includeMemberOuter {
		return
	}
	for _, member := range classNode.Members() {
		visitDecoratorsAndComputedName(member, visit)
	}
}

func scanConstructorAssignments(ctx rule.RuleContext, ctor *ast.Node, info *reportInfo, isJSFile bool) {
	inArrowIIFE := false
	var visit ast.Visitor
	visit = func(node *ast.Node) bool {
		if node == nil || utils.IsJSDocSyntaxNode(node) {
			return false
		}
		if isJSFile {
			switch node.Kind {
			case ast.KindParenthesizedExpression, ast.KindAsExpression, ast.KindSatisfiesExpression:
				if expr := utils.JSDocTypeCastExpression(node); expr != nil {
					visit(expr)
					return false
				}
			}
		}
		switch node.Kind {
		case ast.KindClassDeclaration, ast.KindClassExpression:
			// Class decorators, heritage clauses (`extends`), and member
			// decorators/computed names execute in the enclosing constructor
			// while member bodies/initializers belong to the nested class.
			visitNestedClassOuterExpressions(node, true, visit)
			return false
		case ast.KindFunctionDeclaration, ast.KindFunctionExpression:
			return false
		case ast.KindMethodDeclaration, ast.KindGetAccessor,
			ast.KindSetAccessor, ast.KindConstructor:
			visitDecoratorsAndComputedName(node, visit)
			return false
		case ast.KindArrowFunction:
			if inArrowIIFE || iifeCallOfArrow(node) == nil {
				return false
			}
			inArrowIIFE = true
			node.ForEachChild(visit)
			inArrowIIFE = false
			return false
		case ast.KindBinaryExpression:
			bin := node.AsBinaryExpression()
			op := bin.OperatorToken.Kind
			if ast.IsAssignmentOperator(op) {
				if leftName, ok := getPropertyName(bin.Left); ok {
					handleConstructor(ctx, info, bin, leftName, op, ctor)
				}
			}
		}
		node.ForEachChild(visit)
		return false
	}

	if params := ctor.ParameterList(); params != nil {
		for _, param := range params.Nodes {
			visit(param)
		}
	}
	if body := ctor.Body(); body != nil {
		visit(body)
	}
}

func scanPropertyDeclarationAssignments(prop *ast.Node, info *reportInfo, isJSFile bool) {
	propDecl := prop.AsPropertyDeclaration()
	if propDecl == nil {
		return
	}
	var topInit *ast.Node
	if propDecl.Initializer != nil {
		topInit = ast.SkipParentheses(propDecl.Initializer)
	}
	inArrowIIFE := false
	var visit ast.Visitor
	visit = func(node *ast.Node) bool {
		if node == nil || utils.IsJSDocSyntaxNode(node) {
			return false
		}
		if isJSFile {
			switch node.Kind {
			case ast.KindParenthesizedExpression, ast.KindAsExpression, ast.KindSatisfiesExpression:
				if expr := utils.JSDocTypeCastExpression(node); expr != nil {
					visit(expr)
					return false
				}
			}
		}
		switch node.Kind {
		case ast.KindClassDeclaration, ast.KindClassExpression:
			visitNestedClassOuterExpressions(node, false, visit)
			return false
		case ast.KindFunctionDeclaration, ast.KindFunctionExpression:
			return false
		case ast.KindMethodDeclaration, ast.KindGetAccessor,
			ast.KindSetAccessor, ast.KindConstructor:
			visitDecoratorsAndComputedName(node, visit)
			return false
		case ast.KindArrowFunction:
			if inArrowIIFE || topInit == nil || iifeCallOfArrow(node) != topInit {
				return false
			}
			inArrowIIFE = true
			node.ForEachChild(visit)
			inArrowIIFE = false
			return false
		case ast.KindBinaryExpression:
			bin := node.AsBinaryExpression()
			if ast.IsAssignmentOperator(bin.OperatorToken.Kind) {
				if leftName, ok := getPropertyName(bin.Left); ok {
					handlePropertyDef(info, findParentFunction(node), node, leftName)
				}
			}
		}
		node.ForEachChild(visit)
		return false
	}
	// Upstream's `PropertyDefinition AssignmentExpression` listener covers
	// decorators, computed property names, and initializers on the field.
	visitDecoratorsAndComputedName(prop, visit)
	if propDecl.Initializer != nil {
		visit(propDecl.Initializer)
	}
}

func run(ctx rule.RuleContext, options []any) rule.RuleListeners {
	if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "constructor") {
		return nil
	}
	// Copy after early exit so ctx does not escape on the fast path.
	ruleCtx := ctx
	isJSFile := ast.IsSourceFileJS(ruleCtx.SourceFile)

	// fileBuffer accumulates unsuppressed unnecessary assignments across all
	// classes in the file, flushed in source-position order at EndOfFile so
	// nested classes emit diagnostics in deterministic document order.
	var fileBuffer []unnecessaryAssignment

	msg := rule.RuleMessage{
		Id:          "unnecessaryAssign",
		Description: "This assignment is unnecessary since it is already assigned by a parameter property.",
	}

	checkClass := func(classNode *ast.Node) {
		members := classNode.Members()
		if len(members) == 0 {
			return
		}

		var info reportInfo
		for _, member := range members {
			if member.Kind != ast.KindConstructor || member.Body() == nil {
				continue
			}
			if !constructorHasAnyParameterProperty(member) {
				continue
			}
			scanConstructorAssignments(ruleCtx, member, &info, isJSFile)
		}
		if len(info.unnecessaryAssignments) == 0 {
			return
		}

		for _, member := range members {
			if member.Kind == ast.KindPropertyDeclaration {
				scanPropertyDeclarationAssignments(member, &info, isJSFile)
			}
		}

		for _, ua := range info.unnecessaryAssignments {
			if info.assignedBeforeConstructor[ua.name] {
				continue
			}
			fileBuffer = append(fileBuffer, ua)
		}
	}

	return rule.RuleListeners{
		ast.KindClassDeclaration: checkClass,
		ast.KindClassExpression:  checkClass,
		rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
			if len(fileBuffer) == 0 {
				return
			}
			if len(fileBuffer) > 1 {
				sort.SliceStable(fileBuffer, func(i, j int) bool {
					return fileBuffer[i].node.Pos() < fileBuffer[j].node.Pos()
				})
			}
			for _, ua := range fileBuffer {
				ruleCtx.ReportNode(ua.node, msg)
			}
			fileBuffer = nil
		},
	}
}

// handlePropertyDef mirrors upstream's
// `PropertyDefinition AssignmentExpression` listener: marks `leftName` as
// assigned before constructor runs IF the assignment is either (a) directly
// inside a PropertyDeclaration's initializer with no intermediate function,
// or (b) inside an arrow IIFE whose CallExpression sits as the
// PropertyDeclaration's initializer (modulo wrapping parens).
//
// Any other function ancestor (non-arrow function, non-IIFE arrow, method,
// nested class's constructor) breaks the chain and we return.
func handlePropertyDef(info *reportInfo, funcNode, node *ast.Node, leftName string) {
	if info == nil {
		return
	}
	if funcNode != nil {
		if !ast.IsArrowFunction(funcNode) {
			return
		}
		call := iifeCallOfArrow(funcNode)
		if call == nil {
			return
		}
		propDef := ast.FindAncestorKind(node, ast.KindPropertyDeclaration)
		if propDef == nil {
			return
		}
		if ast.SkipParentheses(propDef.AsPropertyDeclaration().Initializer) != call {
			return
		}
	} else {
		if ast.FindAncestorKind(node, ast.KindPropertyDeclaration) == nil {
			return
		}
	}
	if info.assignedBeforeConstructor == nil {
		info.assignedBeforeConstructor = map[string]bool{}
	}
	info.assignedBeforeConstructor[leftName] = true
}

// handleConstructor mirrors the `MethodDefinition[kind='constructor'] >
// FunctionExpression AssignmentExpression` listener: track `this.X`
// assignments inside the constructor body and either suppress later
// candidates (compound-op writes seed assignedBeforeUnnecessary) or push the
// candidate onto unnecessaryAssignments.
func handleConstructor(
	ctx rule.RuleContext,
	info *reportInfo,
	bin *ast.BinaryExpression,
	leftName string,
	op ast.Kind,
	funcNode *ast.Node,
) {
	if info == nil {
		return
	}

	if !isUnnecessaryOperator(op) {
		if info.assignedBeforeUnnecessary == nil {
			info.assignedBeforeUnnecessary = map[string]bool{}
		}
		info.assignedBeforeUnnecessary[leftName] = true
		return
	}

	rightID := getIdentifier(bin.Right)
	if rightID == nil {
		return
	}
	rightName := rightID.AsIdentifier().Text
	if leftName != rightName {
		return
	}
	if !constructorHasParameterPropertyNamed(funcNode, rightName) {
		return
	}
	if info.assignedBeforeUnnecessary[leftName] {
		return
	}
	if !isReferenceFromParameter(ctx, rightID) {
		return
	}

	info.unnecessaryAssignments = append(info.unnecessaryAssignments, unnecessaryAssignment{
		name: leftName,
		node: bin.AsNode(),
	})
}

// isUnnecessaryOperator mirrors upstream's UNNECESSARY_OPERATORS set:
// the bare assignment plus the logical-assignment family that produces an
// identical effect to the parameter-property assignment when the receiver
// has just been initialized.
func isUnnecessaryOperator(op ast.Kind) bool {
	switch op {
	case ast.KindEqualsToken,
		ast.KindBarBarEqualsToken,
		ast.KindAmpersandAmpersandEqualsToken,
		ast.KindQuestionQuestionEqualsToken:
		return true
	}
	return false
}

// getPropertyName extracts the property name from a `this.X` / `this[X]`
// access on the assignment's left-hand side. Returns ("", false) if `left`
// is not a `this`-rooted member access or the property is not a statically
// known name.
//
// Upstream's logic (verbatim):
//
//	if (node.property.type === Identifier) return node.property.name
//	if (node.computed) return getStaticStringValue(node.property)
//	return null
//
// Note the first branch fires for BOTH `this.foo` (non-computed Identifier)
// AND `this[foo]` (computed Identifier) — the same name string is returned
// in both cases. We mirror that, including the case where a `this[ident]`
// is treated as if it directly named `ident`; the downstream leftName ==
// rightId.name + isReferenceFromParameter checks act as the safety net.
func getPropertyName(left *ast.Node) (string, bool) {
	left = ast.SkipParentheses(left)
	if left == nil {
		return "", false
	}
	switch left.Kind {
	case ast.KindPropertyAccessExpression:
		pa := left.AsPropertyAccessExpression()
		// Mirror ESTree's paren-elision: `(this).foo` is identical to
		// `this.foo` in upstream's AST, so we strip the receiver's parens
		// before the ThisKeyword check.
		receiver := ast.SkipParentheses(pa.Expression)
		if receiver == nil || receiver.Kind != ast.KindThisKeyword {
			return "", false
		}
		name := pa.Name()
		if name == nil || !ast.IsIdentifier(name) {
			return "", false
		}
		return name.AsIdentifier().Text, true
	case ast.KindElementAccessExpression:
		ea := left.AsElementAccessExpression()
		receiver := ast.SkipParentheses(ea.Expression)
		if receiver == nil || receiver.Kind != ast.KindThisKeyword {
			return "", false
		}
		// Index argument is also paren-elided in ESTree, so unwrap before
		// kind dispatch (`this[(foo)]` should behave like `this[foo]`).
		arg := ast.SkipParentheses(ea.ArgumentExpression)
		if arg == nil {
			return "", false
		}
		if arg.Kind == ast.KindIdentifier {
			return arg.AsIdentifier().Text, true
		}
		if v := utils.GetStaticStringValue(arg); v != "" {
			return v, true
		}
		return "", false
	}
	return "", false
}

// findParentFunction walks up the parent chain to the nearest function-like
// declaration — `ast.IsFunctionLikeDeclaration` matches the same set upstream
// stops at, once the ESTree → tsgo collapse is accounted for:
// FunctionDeclaration / FunctionExpression / ArrowFunction (upstream stops
// here) PLUS Constructor / MethodDeclaration / Get/SetAccessor (tsgo's
// counterpart of ESTree's MethodDefinition-wrapping-FunctionExpression form).
//
// Signature kinds (CallSignature, FunctionType, …) are intentionally
// excluded — they have no executable body and so cannot contain a
// BinaryExpression.
//
// ClassStaticBlockDeclaration is also NOT a stop point: upstream's walker
// doesn't list StaticBlock either, so an assignment in a static block walks
// past it to find any enclosing function. (None of the upstream tests
// exercise this combination; we mirror the behavior for parity.)
func findParentFunction(node *ast.Node) *ast.Node {
	return ast.FindAncestor(node.Parent, ast.IsFunctionLikeDeclaration)
}

// iifeCallOfArrow returns the CallExpression that immediately invokes
// `arrow` if it does, walking through any wrapping ParenthesizedExpressions
// that tsgo preserves (ESTree elides them, which is why upstream can match
// `arrow.parent.type === CallExpression` directly). Returns nil when the
// arrow is not the (possibly parenthesized) operand of a CallExpression.
func iifeCallOfArrow(arrow *ast.Node) *ast.Node {
	parent := ast.WalkUpParenthesizedExpressions(arrow.Parent)
	if parent == nil || parent.Kind != ast.KindCallExpression {
		return nil
	}
	return parent
}

// getIdentifier unwraps the right-hand side through `as` / `!` (TSAsExpression
// / TSNonNullExpression in upstream) to find a bare Identifier. Parens ARE
// stripped via ast.SkipParentheses so the function tracks upstream's behavior
// on the ESTree AST (which elides ParenthesizedExpression entirely) — e.g.
// `this.foo = (foo)` is reported by upstream because in ESTree the right-hand
// side IS the Identifier; tsgo preserves the wrapping ParenthesizedExpression,
// so we must skip it explicitly to align. SatisfiesExpression and other
// wrappers are intentionally left alone — upstream's switch lists only
// TSAsExpression and TSNonNullExpression, so anything else falls through to
// the default `return null` arm.
func getIdentifier(node *ast.Node) *ast.Node {
	node = ast.SkipParentheses(node)
	if node == nil {
		return nil
	}
	switch node.Kind {
	case ast.KindIdentifier:
		return node
	case ast.KindAsExpression:
		return getIdentifier(node.AsAsExpression().Expression)
	case ast.KindNonNullExpression:
		return getIdentifier(node.AsNonNullExpression().Expression)
	}
	return nil
}

// isReferenceFromParameter reports whether `id` resolves to a parameter
// binding. Upstream uses ESLint's scope manager
// (`resolved.defs.at(0)?.type === DefinitionType.Parameter`); tsgo exposes
// the same fact via TypeChecker symbol resolution. We mirror upstream's
// "first definition only" check by inspecting only Declarations[0], so
// pathological cases involving declaration-merging or overload chains line
// up byte-for-byte with upstream's decision.
func isReferenceFromParameter(ctx rule.RuleContext, id *ast.Node) bool {
	if ctx.TypeChecker == nil {
		return false
	}
	sym := ctx.TypeChecker.GetSymbolAtLocation(id)
	if sym == nil || len(sym.Declarations()) == 0 {
		return false
	}
	return sym.Declarations()[0].Kind == ast.KindParameter
}

// constructorHasParameterPropertyNamed reports whether the constructor's
// parameter list contains a parameter-property declaration whose binding
// identifier matches `name`. tsgo encodes parameter properties as
// KindParameter nodes carrying a public/private/protected/readonly modifier
// (recognized via ast.IsParameterPropertyDeclaration); the binding name is
// the parameter's `Name()`. Default-valued parameter properties
// (`public foo = 1`) still have an Identifier as Name (the default lives in
// Initializer), so a single Identifier check covers both shapes ESLint
// distinguishes via Identifier vs AssignmentPattern.
func constructorHasParameterPropertyNamed(constructorNode *ast.Node, name string) bool {
	for _, param := range constructorNode.Parameters() {
		if !ast.IsParameterPropertyDeclaration(param, constructorNode) {
			continue
		}
		nameNode := param.Name()
		if nameNode == nil || !ast.IsIdentifier(nameNode) {
			continue
		}
		if nameNode.AsIdentifier().Text == name {
			return true
		}
	}
	return false
}
