package prefer_readonly

import (
	_ "embed"
	"fmt"
	"sort"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

//go:embed prefer_readonly.schema.json
var schemaJSON []byte

func messagePreferReadonly(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "preferReadonly",
		Description: fmt.Sprintf("Member '%s' is never reassigned; mark it as `readonly`.", name),
	}
}

type options struct {
	onlyInlineLambdas bool
}

func parseOptions(rawOpts []any) options {
	opts := options{onlyInlineLambdas: false}
	if len(rawOpts) == 0 {
		return opts
	}

	optsMap, _ := rawOpts[0].(map[string]interface{})
	if v, ok := optsMap["onlyInlineLambdas"].(bool); ok {
		opts.onlyInlineLambdas = v
	}
	return opts
}

const (
	outsideConstructor        = -1
	directlyInsideConstructor = 0
)

type typeToClassRelation int

const (
	relationNone             typeToClassRelation = iota
	relationClass            typeToClassRelation = iota
	relationInstance         typeToClassRelation = iota
	relationClassAndInstance typeToClassRelation = iota
)

type classScope struct {
	checker                                    *checker.Checker
	classNode                                  *ast.Node
	classType                                  *checker.Type
	classTypeResolved                          bool
	onlyInlineLambdas                          bool
	constructorScopeDepth                      int
	memberVariableModifications                *utils.Set[string]
	memberVariableWithConstructorModifications *utils.Set[string]
	staticVariableModifications                *utils.Set[string]
	privateModifiableMembers                   map[string]*ast.Node
	privateModifiableStatics                   map[string]*ast.Node
}

func (cs *classScope) scanClassMembers(classNode *ast.Node) {
	// Scan class members for property declarations and constructor parameter
	// properties upfront so member-name gating sees parameter properties even
	// when a method precedes the constructor in source order, and classes with
	// zero modifiable private members allocate no maps or type lookups.
	for _, member := range classNode.Members() {
		if ast.IsPropertyDeclaration(member) {
			cs.addDeclaredVariable(member)
		} else if ast.IsConstructorDeclaration(member) {
			funcData := member.FunctionLikeData()
			if funcData != nil && funcData.Parameters != nil {
				for _, param := range funcData.Parameters.Nodes {
					if ast.GetCombinedModifierFlags(param)&ast.ModifierFlagsPrivate != 0 {
						cs.addDeclaredVariable(param)
					}
				}
			}
		}
	}
}

func (cs *classScope) hasModifiableMembers() bool {
	return len(cs.privateModifiableMembers) > 0 || len(cs.privateModifiableStatics) > 0
}

func (cs *classScope) needsModificationCheck(name string) bool {
	if cs.privateModifiableMembers[name] != nil &&
		(cs.memberVariableModifications == nil || !cs.memberVariableModifications.Has(name)) {
		return true
	}
	return cs.privateModifiableStatics[name] != nil &&
		(cs.staticVariableModifications == nil || !cs.staticVariableModifications.Has(name))
}

func (cs *classScope) getClassType() *checker.Type {
	if !cs.classTypeResolved {
		cs.classTypeResolved = true
		classType := cs.checker.GetTypeAtLocation(cs.classNode)
		if classType != nil && utils.IsIntersectionType(classType) {
			parts := utils.IntersectionTypeParts(classType)
			if len(parts) > 0 {
				classType = parts[0]
			}
		}
		cs.classType = classType
	}
	return cs.classType
}

func (cs *classScope) addDeclaredVariable(node *ast.Node) {
	flags := ast.GetCombinedModifierFlags(node)

	// Must be private (either `private` keyword or `#` private field)
	nameNode := getPropertyName(node)
	isPrivateField := nameNode != nil && nameNode.Kind == ast.KindPrivateIdentifier
	isPrivateKeyword := flags&ast.ModifierFlagsPrivate != 0

	if !isPrivateKeyword && !isPrivateField {
		return
	}

	// Skip if already readonly
	if flags&ast.ModifierFlagsReadonly != 0 {
		return
	}

	// Skip accessor properties
	if flags&ast.ModifierFlagsAccessor != 0 {
		return
	}

	// Skip computed property names (non-private identifiers)
	if nameNode != nil && nameNode.Kind == ast.KindComputedPropertyName {
		return
	}

	// Check onlyInlineLambdas option
	if cs.onlyInlineLambdas {
		initializer := getInitializer(node)
		if initializer != nil && !ast.IsArrowFunction(initializer) {
			return
		}
	}

	name := getNameText(nameNode)
	if name == "" {
		return
	}

	if flags&ast.ModifierFlagsStatic != 0 {
		if cs.privateModifiableStatics == nil {
			cs.privateModifiableStatics = make(map[string]*ast.Node)
		}
		cs.privateModifiableStatics[name] = node
	} else {
		if cs.privateModifiableMembers == nil {
			cs.privateModifiableMembers = make(map[string]*ast.Node)
		}
		cs.privateModifiableMembers[name] = node
	}
}

func (cs *classScope) addVariableModification(propAccess *ast.PropertyAccessExpression, name string) {
	modifierType := cs.checker.GetTypeAtLocation(propAccess.Expression)

	relation := cs.getTypeToClassRelation(modifierType)

	if relation == relationInstance && cs.constructorScopeDepth == directlyInsideConstructor {
		isDirectThis := propAccess.Expression != nil && propAccess.Expression.Kind == ast.KindThisKeyword
		isDelete := propAccess.AsNode().Parent != nil && propAccess.AsNode().Parent.Kind == ast.KindDeleteExpression
		if !isDelete && (isDirectThis || !typeContainsNonThisTypeParameter(modifierType)) {
			if cs.memberVariableWithConstructorModifications == nil {
				cs.memberVariableWithConstructorModifications = utils.NewSetWithSizeHint[string](4)
			}
			cs.memberVariableWithConstructorModifications.Add(name)
			if !isDirectThis &&
				cs.privateModifiableStatics[name] != nil &&
				(cs.staticVariableModifications == nil || !cs.staticVariableModifications.Has(name)) {
				cs.addVariableModificationByPropertySymbol(propAccess, name, false, true)
			}
			return
		}
	}

	if relation == relationInstance || relation == relationClassAndInstance {
		if cs.memberVariableModifications == nil {
			cs.memberVariableModifications = utils.NewSetWithSizeHint[string](4)
		}
		cs.memberVariableModifications.Add(name)
	}
	if relation == relationClass || relation == relationClassAndInstance {
		if cs.staticVariableModifications == nil {
			cs.staticVariableModifications = utils.NewSetWithSizeHint[string](4)
		}
		cs.staticVariableModifications.Add(name)
	}

	needsInstance := relation != relationInstance &&
		relation != relationClassAndInstance &&
		cs.privateModifiableMembers[name] != nil &&
		(cs.memberVariableModifications == nil || !cs.memberVariableModifications.Has(name))
	needsStatic := relation != relationClass &&
		relation != relationClassAndInstance &&
		cs.privateModifiableStatics[name] != nil &&
		(cs.staticVariableModifications == nil || !cs.staticVariableModifications.Has(name))
	if needsInstance || needsStatic {
		cs.addVariableModificationByPropertySymbol(propAccess, name, needsInstance, needsStatic)
	}
}

func (cs *classScope) addVariableModificationByPropertySymbol(
	propAccess *ast.PropertyAccessExpression,
	name string,
	checkInstance bool,
	checkStatic bool,
) {
	propSym := cs.checker.GetSymbolAtLocation(propAccess.AsNode())
	if propSym == nil {
		return
	}
	if checkInstance && symbolHasDeclaration(propSym, cs.privateModifiableMembers[name]) {
		isDelete := propAccess.AsNode().Parent != nil && propAccess.AsNode().Parent.Kind == ast.KindDeleteExpression
		if !isDelete &&
			cs.constructorScopeDepth == directlyInsideConstructor &&
			propAccess.Expression != nil &&
			propAccess.Expression.Kind == ast.KindThisKeyword {
			if cs.memberVariableWithConstructorModifications == nil {
				cs.memberVariableWithConstructorModifications = utils.NewSetWithSizeHint[string](4)
			}
			cs.memberVariableWithConstructorModifications.Add(name)
		} else {
			if cs.memberVariableModifications == nil {
				cs.memberVariableModifications = utils.NewSetWithSizeHint[string](4)
			}
			cs.memberVariableModifications.Add(name)
		}
	}
	if checkStatic && symbolHasDeclaration(propSym, cs.privateModifiableStatics[name]) {
		if cs.staticVariableModifications == nil {
			cs.staticVariableModifications = utils.NewSetWithSizeHint[string](4)
		}
		cs.staticVariableModifications.Add(name)
	}
}

func typeContainsNonThisTypeParameter(t *checker.Type) bool {
	return typeContainsNonThisTypeParameterVisited(t, nil, nil)
}

func typeContainsNonThisTypeParameterVisited(t, prev *checker.Type, visited map[*checker.Type]struct{}) bool {
	if t == nil || t == prev {
		return false
	}
	if visited != nil {
		if _, seen := visited[t]; seen {
			return false
		}
	}
	if t.Flags()&checker.TypeFlagsTypeParameter != 0 {
		return !t.AsTypeParameter().IsThisType()
	}
	if utils.IsIntersectionType(t) {
		nextVisited := markVisitedType(t, prev, visited)
		if visited != nil {
			defer delete(visited, t)
		}
		for _, subType := range utils.IntersectionTypeParts(t) {
			if typeContainsNonThisTypeParameterVisited(subType, t, nextVisited) {
				return true
			}
		}
		return false
	}
	if utils.IsUnionType(t) {
		nextVisited := markVisitedType(t, prev, visited)
		if visited != nil {
			defer delete(visited, t)
		}
		for _, subType := range utils.UnionTypeParts(t) {
			if typeContainsNonThisTypeParameterVisited(subType, t, nextVisited) {
				return true
			}
		}
		return false
	}
	return false
}

func symbolHasDeclaration(sym *ast.Symbol, decl *ast.Node) bool {
	if sym == nil || decl == nil {
		return false
	}
	if sym.ValueDeclaration() == decl {
		return true
	}
	for _, d := range sym.Declarations() {
		if d == decl {
			return true
		}
	}
	return false
}

func (cs *classScope) enterConstructor() {
	cs.constructorScopeDepth = directlyInsideConstructor
}

func (cs *classScope) enterNonConstructor() {
	if cs.constructorScopeDepth != outsideConstructor {
		cs.constructorScopeDepth++
	}
}

func (cs *classScope) exitConstructor() {
	cs.constructorScopeDepth = outsideConstructor
}

func (cs *classScope) exitNonConstructor() {
	if cs.constructorScopeDepth != outsideConstructor {
		cs.constructorScopeDepth--
	}
}

func (cs *classScope) finalizeUnmodifiedPrivateNonReadonlys() []*ast.Node {
	if !cs.hasModifiableMembers() {
		return nil
	}
	if cs.memberVariableModifications != nil {
		for name := range cs.memberVariableModifications.Keys() {
			delete(cs.privateModifiableMembers, name)
		}
	}
	if cs.staticVariableModifications != nil {
		for name := range cs.staticVariableModifications.Keys() {
			delete(cs.privateModifiableStatics, name)
		}
	}

	total := len(cs.privateModifiableMembers) + len(cs.privateModifiableStatics)
	if total == 0 {
		return nil
	}
	result := make([]*ast.Node, 0, total)
	for _, node := range cs.privateModifiableMembers {
		result = append(result, node)
	}
	for _, node := range cs.privateModifiableStatics {
		result = append(result, node)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Pos() < result[j].Pos() })
	return result
}

func (cs *classScope) memberHasConstructorModifications(name string) bool {
	return cs.memberVariableWithConstructorModifications != nil &&
		cs.memberVariableWithConstructorModifications.Has(name)
}

func (cs *classScope) getTypeToClassRelation(t *checker.Type) typeToClassRelation {
	return cs.getTypeToClassRelationVisited(t, nil, nil)
}

func markVisitedType(t, prev *checker.Type, visited map[*checker.Type]struct{}) map[*checker.Type]struct{} {
	if visited != nil {
		visited[t] = struct{}{}
		return visited
	}
	if prev == nil {
		return nil
	}
	v := make(map[*checker.Type]struct{}, 4)
	v[prev] = struct{}{}
	v[t] = struct{}{}
	return v
}

func (cs *classScope) getTypeToClassRelationVisited(t, prev *checker.Type, visited map[*checker.Type]struct{}) typeToClassRelation {
	if t == nil || t == prev {
		return relationNone
	}
	if visited != nil {
		if _, seen := visited[t]; seen {
			return relationNone
		}
	}

	if utils.IsIntersectionType(t) {
		nextVisited := markVisitedType(t, prev, visited)
		if visited != nil {
			defer delete(visited, t)
		}
		result := relationNone
		for _, subType := range utils.IntersectionTypeParts(t) {
			subResult := cs.getTypeToClassRelationVisited(subType, t, nextVisited)
			switch subResult {
			case relationClass:
				if result == relationInstance {
					return relationClassAndInstance
				}
				result = relationClass
			case relationInstance:
				if result == relationClass {
					return relationClassAndInstance
				}
				result = relationInstance
			}
		}
		return result
	}

	if utils.IsUnionType(t) {
		parts := utils.UnionTypeParts(t)
		if len(parts) == 0 {
			return relationNone
		}
		nextVisited := markVisitedType(t, prev, visited)
		if visited != nil {
			defer delete(visited, t)
		}
		return cs.getTypeToClassRelationVisited(parts[0], t, nextVisited)
	}

	if t.Symbol() == nil || !typeIsOrHasBaseType(cs.checker, t, cs.getClassType()) {
		return relationNone
	}

	if utils.IsObjectType(t) && isObjectFlagAnonymous(t) {
		return relationClass
	}

	return relationInstance
}

func typeIsOrHasBaseType(ch *checker.Checker, t *checker.Type, baseType *checker.Type) bool {
	if t == nil || baseType == nil {
		return false
	}
	return typeIsOrHasBaseTypeVisited(ch, t, baseType, baseType.Symbol(), nil, nil, nil, nil)
}

func typeIsOrHasBaseTypeVisited(
	ch *checker.Checker,
	t *checker.Type,
	baseType *checker.Type,
	baseSym *ast.Symbol,
	prevSym *ast.Symbol,
	prevType *checker.Type,
	visitedSymbols map[*ast.Symbol]struct{},
	visitedTypes map[*checker.Type]struct{},
) bool {
	if t == nil {
		return false
	}
	if t == baseType {
		return true
	}
	// Compare by symbol identity - handles cases where 'this' type
	// and class type are different objects representing the same class
	tSym := t.Symbol()
	if tSym != nil && baseSym != nil && tSym == baseSym {
		return true
	}
	// Only class/interface types have resolved base types
	if !utils.IsObjectType(t) || t.ObjectFlags()&checker.ObjectFlagsClassOrInterface == 0 {
		return false
	}
	if tSym != nil {
		if tSym == prevSym {
			return false
		}
		if visitedSymbols != nil {
			if _, seen := visitedSymbols[tSym]; seen {
				return false
			}
		}
	} else {
		if t == prevType {
			return false
		}
		if visitedTypes != nil {
			if _, seen := visitedTypes[t]; seen {
				return false
			}
		}
	}

	baseTypes := ch.GetBaseTypes(t)
	if len(baseTypes) == 0 {
		return false
	}

	nextPrevSym := prevSym
	nextPrevType := prevType
	if tSym != nil {
		if visitedSymbols != nil {
			visitedSymbols[tSym] = struct{}{}
		} else if prevSym != nil {
			visitedSymbols = make(map[*ast.Symbol]struct{}, 4)
			visitedSymbols[prevSym] = struct{}{}
			visitedSymbols[tSym] = struct{}{}
		}
		nextPrevSym = tSym
	} else {
		if visitedTypes != nil {
			visitedTypes[t] = struct{}{}
		} else if prevType != nil {
			visitedTypes = make(map[*checker.Type]struct{}, 4)
			visitedTypes[prevType] = struct{}{}
			visitedTypes[t] = struct{}{}
		}
		nextPrevType = t
	}

	for _, bt := range baseTypes {
		if typeIsOrHasBaseTypeVisited(ch, bt, baseType, baseSym, nextPrevSym, nextPrevType, visitedSymbols, visitedTypes) {
			return true
		}
	}
	return false
}

func isObjectFlagAnonymous(t *checker.Type) bool {
	return t.ObjectFlags()&checker.ObjectFlagsAnonymous != 0
}

// Helper functions

func getPropertyName(node *ast.Node) *ast.Node {
	if ast.IsPropertyDeclaration(node) {
		return node.AsPropertyDeclaration().Name()
	}
	if ast.IsParameterDeclaration(node) {
		return node.AsParameterDeclaration().Name()
	}
	return nil
}

func getInitializer(node *ast.Node) *ast.Node {
	if ast.IsPropertyDeclaration(node) {
		return node.AsPropertyDeclaration().Initializer
	}
	if ast.IsParameterDeclaration(node) {
		return node.AsParameterDeclaration().Initializer
	}
	return nil
}

func getTypeAnnotation(node *ast.Node) *ast.Node {
	if ast.IsPropertyDeclaration(node) {
		return node.AsPropertyDeclaration().Type
	}
	if ast.IsParameterDeclaration(node) {
		return node.AsParameterDeclaration().Type
	}
	return nil
}

func getNameText(nameNode *ast.Node) string {
	if nameNode == nil {
		return ""
	}
	if nameNode.Kind == ast.KindIdentifier {
		return nameNode.AsIdentifier().Text
	}
	if nameNode.Kind == ast.KindPrivateIdentifier {
		return nameNode.Text()
	}
	return ""
}

func getNameDisplayText(ctx rule.RuleContext, nameNode *ast.Node) string {
	if nameNode == nil {
		return ""
	}
	text := ecmascript.StringTrim(ctx.SourceFile.Text()[nameNode.Pos():nameNode.End()])
	return text
}

func isDestructuringAssignment(node *ast.Node) bool {
	current := node.Parent
	for current != nil {
		parent := current.Parent
		if parent == nil {
			break
		}

		if ast.IsObjectLiteralExpression(parent) ||
			ast.IsArrayLiteralExpression(parent) ||
			ast.IsSpreadAssignment(parent) ||
			(ast.IsSpreadElement(parent) && parent.Parent != nil && ast.IsArrayLiteralExpression(parent.Parent)) {
			current = parent
		} else if ast.IsBinaryExpression(parent) && !ast.IsPropertyAccessExpression(current) {
			bin := parent.AsBinaryExpression()
			return bin.Left == current && bin.OperatorToken.Kind == ast.KindEqualsToken
		} else {
			break
		}
	}
	return false
}

var PreferReadonlyRule = rule.CreateRule(rule.Rule{
	Name:             "prefer-readonly",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, rawOpts []any) rule.RuleListeners {
		if ctx.TypeChecker == nil ||
			!utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "class") ||
			(ctx.SourceFile != nil && strings.IndexByte(ctx.SourceFile.Text(), '#') < 0 &&
				!utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "private")) {
			return nil
		}

		opts := parseOptions(rawOpts)
		var classScopeStack []classScope

		handlePropertyAccessExpression := func(node *ast.Node, propAccess *ast.PropertyAccessExpression, parent *ast.Node, cs *classScope) {
			nameNode := propAccess.Name()
			if nameNode == nil {
				return
			}
			name := nameNode.Text()
			if !cs.needsModificationCheck(name) {
				return
			}

			if ast.IsBinaryExpression(parent) {
				bin := parent.AsBinaryExpression()
				if bin.Left == node && ast.IsAssignmentOperator(bin.OperatorToken.Kind) {
					cs.addVariableModification(propAccess, name)
				}
				return
			}

			if parent.Kind == ast.KindDeleteExpression || isDestructuringAssignment(node) {
				cs.addVariableModification(propAccess, name)
				return
			}

			switch parent.Kind {
			case ast.KindPostfixUnaryExpression:
				unary := parent.AsPostfixUnaryExpression()
				if unary != nil && (unary.Operator == ast.KindPlusPlusToken || unary.Operator == ast.KindMinusMinusToken) {
					cs.addVariableModification(propAccess, name)
				}
			case ast.KindPrefixUnaryExpression:
				unary := parent.AsPrefixUnaryExpression()
				if unary != nil && (unary.Operator == ast.KindPlusPlusToken || unary.Operator == ast.KindMinusMinusToken) {
					cs.addVariableModification(propAccess, name)
				}
			}
		}

		enterNonConstructor := func(_ *ast.Node) {
			if len(classScopeStack) > 0 {
				classScopeStack[len(classScopeStack)-1].enterNonConstructor()
			}
		}
		exitNonConstructor := func(_ *ast.Node) {
			if len(classScopeStack) > 0 {
				classScopeStack[len(classScopeStack)-1].exitNonConstructor()
			}
		}

		enterClass := func(node *ast.Node) {
			classScopeStack = append(classScopeStack, classScope{
				checker:               ctx.TypeChecker,
				classNode:             node,
				onlyInlineLambdas:     opts.onlyInlineLambdas,
				constructorScopeDepth: outsideConstructor,
			})
			classScopeStack[len(classScopeStack)-1].scanClassMembers(node)
		}
		exitClass := func(_ *ast.Node) {
			if len(classScopeStack) == 0 {
				return
			}
			cs := classScopeStack[len(classScopeStack)-1]
			classScopeStack = classScopeStack[:len(classScopeStack)-1]
			if cs.hasModifiableMembers() {
				reportViolations(ctx, &cs)
			}
		}

		listeners := rule.RuleListeners{
			ast.KindClassDeclaration:                      enterClass,
			ast.KindClassExpression:                       enterClass,
			rule.ListenerOnExit(ast.KindClassDeclaration): exitClass,
			rule.ListenerOnExit(ast.KindClassExpression):  exitClass,

			// Enter/exit constructors and functions
			ast.KindConstructor: func(_ *ast.Node) {
				if len(classScopeStack) > 0 {
					classScopeStack[len(classScopeStack)-1].enterConstructor()
				}
			},
			rule.ListenerOnExit(ast.KindConstructor): func(_ *ast.Node) {
				if len(classScopeStack) > 0 {
					classScopeStack[len(classScopeStack)-1].exitConstructor()
				}
			},

			ast.KindArrowFunction:                            enterNonConstructor,
			rule.ListenerOnExit(ast.KindArrowFunction):       exitNonConstructor,
			ast.KindFunctionDeclaration:                      enterNonConstructor,
			rule.ListenerOnExit(ast.KindFunctionDeclaration): exitNonConstructor,
			ast.KindFunctionExpression:                       enterNonConstructor,
			rule.ListenerOnExit(ast.KindFunctionExpression):  exitNonConstructor,
			ast.KindMethodDeclaration:                        enterNonConstructor,
			rule.ListenerOnExit(ast.KindMethodDeclaration):   exitNonConstructor,
			ast.KindGetAccessor:                              enterNonConstructor,
			rule.ListenerOnExit(ast.KindGetAccessor):         exitNonConstructor,
			ast.KindSetAccessor:                              enterNonConstructor,
			rule.ListenerOnExit(ast.KindSetAccessor):         exitNonConstructor,

			// Track member access expressions
			ast.KindPropertyAccessExpression: func(node *ast.Node) {
				if len(classScopeStack) == 0 {
					return
				}
				cs := &classScopeStack[len(classScopeStack)-1]
				if !cs.hasModifiableMembers() {
					return
				}
				propAccess := node.AsPropertyAccessExpression()
				if propAccess == nil || node.Parent == nil {
					return
				}
				handlePropertyAccessExpression(node, propAccess, node.Parent, cs)
			},
		}

		return listeners
	},
})

func reportViolations(ctx rule.RuleContext, cs *classScope) {
	violations := cs.finalizeUnmodifiedPrivateNonReadonlys()

	for _, violatingNode := range violations {
		nameNode := getPropertyName(violatingNode)
		if nameNode == nil {
			continue
		}

		nameText := getNameDisplayText(ctx, nameNode)

		// Build the report range: from start of member to end of name
		memberRange := getMemberHeadRange(ctx, violatingNode, nameNode)

		ctx.ReportRangeWithDeferredFixes(memberRange, messagePreferReadonly(nameText), func() []rule.RuleFix {
			return buildFixes(ctx, cs, violatingNode, nameNode)
		})
	}
}

func getMemberHeadRange(ctx rule.RuleContext, node *ast.Node, nameNode *ast.Node) core.TextRange {
	trimmed := utils.TrimNodeTextRange(ctx.SourceFile, node)
	nameEnd := nameNode.End()
	return trimmed.WithEnd(nameEnd)
}

func buildFixes(ctx rule.RuleContext, cs *classScope, node *ast.Node, nameNode *ast.Node) []rule.RuleFix {
	var annotation string

	// For property declarations without type annotation but with an initializer
	// that has constructor modifications, we may need to add a type annotation
	// so adding `readonly` does not narrow a literal initializer type.
	if ast.IsPropertyDeclaration(node) {
		typeAnno := getTypeAnnotation(node)
		initializer := getInitializer(node)

		if typeAnno == nil && initializer != nil &&
			(nameNode.Kind == ast.KindIdentifier || nameNode.Kind == ast.KindPrivateIdentifier) {
			identName := nameNode.Text()
			if cs.memberHasConstructorModifications(identName) {
				var violatingType *checker.Type
				if postfix := node.PostfixToken(); postfix != nil && postfix.Kind == ast.KindQuestionToken {
					// Match TypeScript's declaration emitter: exclude the implicit
					// missing type on optional properties so exactOptionalPropertyTypes
					// emits `: T` rather than an explicit `: T | undefined`.
					if sym := ctx.TypeChecker.GetSymbolAtLocation(nameNode); sym != nil {
						violatingType = ctx.TypeChecker.GetNonMissingTypeOfSymbol(sym)
					}
				}
				if violatingType == nil {
					violatingType = ctx.TypeChecker.GetTypeAtLocation(node)
				}
				initializerType := ctx.TypeChecker.GetTypeAtLocation(initializer)

				if violatingType != nil && initializerType != nil &&
					isLiteralType(initializerType) &&
					!isLiteralType(violatingType) &&
					!isLiteralType(ctx.TypeChecker.GetNonNullableType(violatingType)) {
					var ok bool
					annotation, ok = getWidenedTypeAnnotation(ctx.TypeChecker, node, violatingType, initializerType)
					if !ok {
						return nil
					}
				}
			}
		}
	}

	fixes := []rule.RuleFix{rule.RuleFixInsertBefore(ctx.SourceFile, nameNode, "readonly ")}
	if annotation != "" {
		insertAfter := nameNode
		if postfix := node.PostfixToken(); postfix != nil {
			insertAfter = postfix
		}
		fixes = append(fixes, rule.RuleFixInsertAfter(insertAfter, ": "+annotation))
	}
	return fixes
}

func getWidenedTypeAnnotation(
	tc *checker.Checker,
	node *ast.Node,
	violatingType *checker.Type,
	initializerType *checker.Type,
) (string, bool) {
	if violatingType.Flags()&checker.TypeFlagsEnumLike != 0 ||
		initializerType.Flags()&checker.TypeFlagsEnumLike != 0 {
		enumSym := violatingType.Symbol()
		if enumSym == nil {
			if nonNullable := tc.GetNonNullableType(violatingType); nonNullable != nil {
				enumSym = nonNullable.Symbol()
			}
		}
		if enumSym == nil || !tc.IsTypeSymbolAccessible(enumSym, node) {
			return "", false
		}
		annotation := tc.TypeToStringEx(violatingType, node, checker.TypeFormatFlagsNoTruncation, nil)
		if annotation == "" || annotation == "?" ||
			strings.Contains(annotation, "import(") ||
			strings.Contains(annotation, "globalThis.") {
			return "", false
		}
		return annotation, true
	}

	annotation := tc.TypeToString(violatingType)
	if annotation == "" || annotation == "?" {
		return "", false
	}
	return annotation, true
}

// isLiteralType reports whether t is a literal unit type that widens when
// assigned to a non-readonly property and narrows when `readonly` is added:
// string, number, bigint, or boolean literals (including literal enum members,
// which combine TypeFlagsEnumLiteral with StringLiteral/NumberLiteral) and
// computed numeric enum members (TypeFlagsEnum). Enum unions carry
// TypeFlagsUnion | TypeFlagsEnumLiteral without TypeFlagsLiteral or
// TypeFlagsEnum, so they are not treated as literal types.
func isLiteralType(t *checker.Type) bool {
	return t != nil && t.Flags()&(checker.TypeFlagsLiteral|checker.TypeFlagsEnum) != 0
}
