package class_literal_property_style

import (
	_ "embed"
	"fmt"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

//go:embed class_literal_property_style.schema.json
var schemaJSON []byte

type memberNameKind uint8

const (
	memberNameNone memberNameKind = iota
	memberNameStatic
	memberNamePrivate
	memberNameSymbol
	memberNameStableBinding
)

type memberNameKey struct {
	kind   memberNameKind
	name   string
	symbol any
	decl   *ast.Node
}

func (k memberNameKey) valid() bool {
	switch k.kind {
	case memberNameStatic, memberNamePrivate:
		return k.name != ""
	case memberNameSymbol:
		return k.symbol != nil
	case memberNameStableBinding:
		return k.decl != nil
	default:
		return false
	}
}

type propertiesInfo struct {
	classNode  *ast.Node
	excludeSet map[memberNameKey]bool
	properties []*ast.Node
}

func buildPreferFieldStyleMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "preferFieldStyle",
		Description: "Literals should be exposed using readonly fields.",
	}
}

func buildPreferFieldStyleSuggestionMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "preferFieldStyleSuggestion",
		Description: "Replace the literals with readonly fields.",
	}
}

func buildPreferGetterStyleMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "preferGetterStyle",
		Description: "Literals should be exposed using getters.",
	}
}

func buildPreferGetterStyleSuggestionMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "preferGetterStyleSuggestion",
		Description: "Replace the literals with getters.",
	}
}

func printNodeModifiers(node *ast.Node, final string) string {
	var modifiers []string

	flags := ast.GetCombinedModifierFlags(node)

	if flags&ast.ModifierFlagsPublic != 0 {
		modifiers = append(modifiers, "public")
	} else if flags&ast.ModifierFlagsPrivate != 0 {
		modifiers = append(modifiers, "private")
	} else if flags&ast.ModifierFlagsProtected != 0 {
		modifiers = append(modifiers, "protected")
	}

	if flags&ast.ModifierFlagsStatic != 0 {
		modifiers = append(modifiers, "static")
	}

	modifiers = append(modifiers, final)

	result := strings.Join(modifiers, " ")
	if result != "" {
		result += " "
	}
	return result
}

func isSupportedLiteral(node *ast.Node) bool {
	if node == nil {
		return false
	}

	switch node.Kind {
	case ast.KindStringLiteral, ast.KindNumericLiteral, ast.KindBigIntLiteral,
		ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword:
		return true
	case ast.KindTemplateExpression:
		// Only support template literals with no interpolation
		template := node.AsTemplateExpression()
		return template != nil && len(template.TemplateSpans.Nodes) == 0
	case ast.KindNoSubstitutionTemplateLiteral:
		return true
	case ast.KindTaggedTemplateExpression:
		// Support tagged template expressions only with no interpolation
		tagged := node.AsTaggedTemplateExpression()
		if tagged.Template.Kind == ast.KindNoSubstitutionTemplateLiteral {
			return true
		}
		if tagged.Template.Kind == ast.KindTemplateExpression {
			template := tagged.Template.AsTemplateExpression()
			return template != nil && len(template.TemplateSpans.Nodes) == 0
		}
		return false
	default:
		return false
	}
}

func getStaticMemberAccessValue(ctx rule.RuleContext, node *ast.Node) memberNameKey {
	// Get the name of a class member
	var nameNode *ast.Node

	if ast.IsPropertyDeclaration(node) {
		nameNode = node.AsPropertyDeclaration().Name()
	} else if ast.IsMethodDeclaration(node) {
		nameNode = node.AsMethodDeclaration().Name()
	} else if ast.IsGetAccessorDeclaration(node) {
		nameNode = node.AsGetAccessorDeclaration().Name()
	} else if ast.IsSetAccessorDeclaration(node) {
		nameNode = node.AsSetAccessorDeclaration().Name()
	} else {
		return memberNameKey{}
	}

	if nameNode == nil {
		return memberNameKey{}
	}

	return extractPropertyName(ctx, nameNode)
}

func extractPropertyName(ctx rule.RuleContext, nameNode *ast.Node) memberNameKey {
	if nameNode == nil {
		return memberNameKey{}
	}

	switch nameNode.Kind {
	case ast.KindComputedPropertyName:
		computed := nameNode.AsComputedPropertyName()
		if computed == nil {
			return memberNameKey{}
		}
		return extractPropertyNameFromExpression(ctx, computed.Expression)
	case ast.KindPrivateIdentifier:
		return memberNameKey{
			kind: memberNamePrivate,
			name: nameNode.AsPrivateIdentifier().Text,
		}
	case ast.KindIdentifier:
		return memberNameKey{
			kind: memberNameStatic,
			name: nameNode.AsIdentifier().Text,
		}
	default:
		if name, ok := utils.GetStaticPropertyName(nameNode); ok {
			return memberNameKey{
				kind: memberNameStatic,
				name: name,
			}
		}
	}

	return memberNameKey{}
}

// isVarDeclaredInLoop reports whether decl is a `var` VariableDeclaration
// nested inside an iteration statement within its enclosing variable scope.
// Because `var` is function/module/static-block scoped rather than
// per-iteration block scoped, re-executing its initializer across iterations
// mutates the same binding before deferred code (such as a class constructor)
// runs.
func isVarDeclaredInLoop(decl *ast.Node) bool {
	if decl == nil || decl.Kind != ast.KindVariableDeclaration {
		return false
	}
	declList := decl.Parent
	if declList == nil || declList.Kind != ast.KindVariableDeclarationList {
		return false
	}
	if ast.IsVarConst(declList) || ast.IsVarLet(declList) || ast.IsVarUsing(declList) || ast.IsVarAwaitUsing(declList) {
		return false
	}
	for cur := declList.Parent; cur != nil; cur = cur.Parent {
		if ast.IsIterationStatement(cur, false) {
			return true
		}
		if ast.IsFunctionLike(cur) ||
			cur.Kind == ast.KindClassStaticBlockDeclaration ||
			cur.Kind == ast.KindModuleBlock ||
			cur.Kind == ast.KindSourceFile {
			return false
		}
	}
	return false
}

// resolveConstBindingDecl returns the unique lexical `const` declaration node
// bound to expr (either a VariableDeclaration or a destructured BindingElement
// owned by a `const` VariableDeclarationList), or nil if expr is not a
// reference to a same-file `const` binding (or crosses a `with` scope).
func resolveConstBindingDecl(ctx rule.RuleContext, expr *ast.Node) *ast.Node {
	if expr == nil || expr.Kind != ast.KindIdentifier {
		return nil
	}
	sym := ctx.Refs.ResolveInFile(expr)
	if sym == nil || utils.CrossesWithScope(expr, sym) {
		return nil
	}
	decls := sym.Declarations()
	if len(decls) != 1 {
		return nil
	}
	decl := decls[0]
	if decl == nil {
		return nil
	}
	varDecl := decl
	for varDecl != nil && (varDecl.Kind == ast.KindBindingElement ||
		varDecl.Kind == ast.KindObjectBindingPattern ||
		varDecl.Kind == ast.KindArrayBindingPattern) {
		varDecl = varDecl.Parent
	}
	if varDecl == nil || varDecl.Kind != ast.KindVariableDeclaration {
		return nil
	}
	declList := varDecl.Parent
	if declList == nil || declList.Kind != ast.KindVariableDeclarationList {
		return nil
	}
	if !ast.IsVarConst(declList) || ast.IsVarUsing(declList) || ast.IsVarAwaitUsing(declList) {
		return nil
	}
	return decl
}

// extractPropertyNameFromExpression mirrors upstream's getStaticMemberAccessValue
// for computed keys: literal expressions fast-path directly, general
// expressions (including lexically-scoped identifier references and well-known
// / registry Symbols) are resolved via staticeval, and references to a same-file
// stable binding (`const`, or `let`/`var` with no write references) that
// staticeval cannot fold fall back to declaration identity so paired
// getters/setters and constructor-assigned readonly fields never emit
// compile-breaking TS2300/TS2540 suggestions while shadowed or reassigned
// bindings remain distinct.
func extractPropertyNameFromExpression(ctx rule.RuleContext, expr *ast.Node) memberNameKey {
	expr = ast.SkipParentheses(expr)
	if expr == nil {
		return memberNameKey{}
	}

	if name, ok := utils.GetStaticExpressionValue(expr); ok {
		return memberNameKey{
			kind: memberNameStatic,
			name: name,
		}
	}

	evaluator := rulectx.For(ctx)
	if name, ok := evaluator.EvalToString(expr); ok {
		return memberNameKey{
			kind: memberNameStatic,
			name: name,
		}
	}
	if val, ok := evaluator.EvalValue(expr); ok &&
		staticeval.IsPrimitiveStaticValue(val) &&
		!staticeval.IsStringCoerciblePrimitive(val) {
		if key, ok := staticeval.StaticValueSameValueZeroKey(val); ok {
			return memberNameKey{
				kind:   memberNameSymbol,
				symbol: key,
			}
		}
	}
	if expr.Kind == ast.KindIdentifier {
		if init, ok := evaluator.ResolveIdentifierInitializer(expr); ok && init != nil && init.Parent != nil {
			return memberNameKey{
				kind: memberNameStableBinding,
				decl: init.Parent,
			}
		}
		if decl := resolveConstBindingDecl(ctx, expr); decl != nil {
			return memberNameKey{
				kind: memberNameStableBinding,
				decl: decl,
			}
		}
	}

	return memberNameKey{}
}

func isStaticMemberAccessOfValue(ctx rule.RuleContext, node *ast.Node, name memberNameKey) bool {
	return getStaticMemberAccessValue(ctx, node) == name
}

func formatMemberNameText(sourceFile *ast.SourceFile, nameNode *ast.Node) string {
	if nameNode.Kind == ast.KindComputedPropertyName {
		if computed := nameNode.AsComputedPropertyName(); computed != nil && computed.Expression != nil {
			return "[" + utils.TrimmedNodeText(sourceFile, computed.Expression) + "]"
		}
	}
	return utils.TrimmedNodeText(sourceFile, nameNode)
}

// isAssignee mirrors upstream's util/isAssignee, accounting for tsgo's explicit
// ParenthesizedExpression wrappers and array/object literal destructuring
// assignment targets.
func isAssignee(node *ast.Node) bool {
	if node == nil {
		return false
	}
	node = utils.OutermostParenthesizedExpression(node)
	parent := node.Parent
	if parent == nil {
		return false
	}

	switch parent.Kind {
	case ast.KindBinaryExpression:
		bin := parent.AsBinaryExpression()
		return bin != nil && bin.OperatorToken != nil &&
			ast.IsAssignmentOperator(bin.OperatorToken.Kind) &&
			bin.Left == node
	case ast.KindDeleteExpression:
		return parent.AsDeleteExpression().Expression == node
	case ast.KindPostfixUnaryExpression:
		postfix := parent.AsPostfixUnaryExpression()
		return postfix != nil &&
			(postfix.Operator == ast.KindPlusPlusToken || postfix.Operator == ast.KindMinusMinusToken) &&
			postfix.Operand == node
	case ast.KindPrefixUnaryExpression:
		prefix := parent.AsPrefixUnaryExpression()
		return prefix != nil &&
			(prefix.Operator == ast.KindPlusPlusToken || prefix.Operator == ast.KindMinusMinusToken) &&
			prefix.Operand == node
	case ast.KindArrayLiteralExpression, ast.KindSpreadElement:
		return isAssignee(parent)
	case ast.KindPropertyAssignment:
		prop := parent.AsPropertyAssignment()
		return prop != nil && prop.Initializer == node &&
			parent.Parent != nil && parent.Parent.Kind == ast.KindObjectLiteralExpression &&
			isAssignee(parent.Parent)
	case ast.KindSpreadAssignment:
		spread := parent.AsSpreadAssignment()
		return spread != nil && spread.Expression == node &&
			parent.Parent != nil && parent.Parent.Kind == ast.KindObjectLiteralExpression &&
			isAssignee(parent.Parent)
	case ast.KindNonNullExpression, ast.KindAsExpression, ast.KindTypeAssertionExpression, ast.KindSatisfiesExpression:
		return parent.Expression() == node && isAssignee(parent)
	}

	return false
}

func isFunction(node *ast.Node) bool {
	if node == nil {
		return false
	}

	return ast.IsFunctionDeclaration(node) ||
		ast.IsFunctionExpression(node) ||
		ast.IsArrowFunction(node) ||
		ast.IsMethodDeclaration(node) ||
		ast.IsGetAccessorDeclaration(node) ||
		ast.IsSetAccessorDeclaration(node) ||
		ast.IsConstructorDeclaration(node)
}

var ClassLiteralPropertyStyleRule = rule.CreateRule(rule.Rule{
	Name:   "class-literal-property-style",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		style := "fields" // default option
		if len(options) > 0 {
			if s, ok := options[0].(string); ok {
				style = s
			}
		}

		var propertiesInfoStack []*propertiesInfo

		listeners := rule.RuleListeners{}

		// Only add the getter check when style is "fields"
		if style == "fields" {
			listeners[ast.KindGetAccessor] = func(node *ast.Node) {
				// Only check getters inside class bodies — object literal getters use the
				// same KindGetAccessor but are not class members and must be skipped.
				if node.Parent == nil || !ast.IsClassLike(node.Parent) {
					return
				}

				getter := node.AsGetAccessorDeclaration()

				// Skip if getter has override modifier
				if ast.HasSyntacticModifier(node, ast.ModifierFlagsOverride) {
					return
				}

				if getter.Body == nil {
					return
				}

				if !ast.IsBlock(getter.Body) {
					return
				}

				block := getter.Body.AsBlock()
				if block == nil || len(block.Statements.Nodes) == 0 {
					return
				}

				// Check if it's a single return statement with a literal
				if len(block.Statements.Nodes) != 1 {
					return
				}

				stmt := block.Statements.Nodes[0]
				if !ast.IsReturnStatement(stmt) {
					return
				}

				returnStmt := stmt.AsReturnStatement()
				if returnStmt.Expression == nil || !isSupportedLiteral(returnStmt.Expression) {
					return
				}

				name := getStaticMemberAccessValue(ctx, node)

				// Check if there's a corresponding setter
				if name.valid() && node.Parent != nil {
					members := node.Parent.Members()
					for _, member := range members {
						if ast.IsSetAccessorDeclaration(member) && isStaticMemberAccessOfValue(ctx, member, name) {
							return // Skip if there's a setter with the same name
						}
					}
				}

				// Report with suggestion to convert to readonly field
				// For the fix text, we need to get the actual text of the name and value
				nameNode := getter.Name()
				nameText := formatMemberNameText(ctx.SourceFile, nameNode)
				valueText := utils.TrimmedNodeText(ctx.SourceFile, returnStmt.Expression)

				var fixText string
				fixText += printNodeModifiers(node, "readonly")
				fixText += nameText
				fixText += fmt.Sprintf(" = %s;", valueText)

				// Report on the property name (node.key in TypeScript-ESLint)
				// For computed properties, report on the inner expression rather than the bracket
				reportNode := getter.Name()
				if reportNode.Kind == ast.KindComputedPropertyName {
					computed := reportNode.AsComputedPropertyName()
					if computed.Expression != nil {
						reportNode = computed.Expression
					}
				}
				ctx.ReportNodeWithSuggestions(reportNode, buildPreferFieldStyleMessage(),
					rule.RuleSuggestion{
						Message: buildPreferFieldStyleSuggestionMessage(),
						FixesArr: []rule.RuleFix{
							rule.RuleFixReplace(ctx.SourceFile, node, fixText),
						},
					})
			}
		}

		if style == "getters" {
			enterClassBody := func(classNode *ast.Node) {
				propertiesInfoStack = append(propertiesInfoStack, &propertiesInfo{
					classNode:  classNode,
					excludeSet: make(map[memberNameKey]bool),
					properties: []*ast.Node{},
				})
			}

			exitClassBody := func() {
				if len(propertiesInfoStack) == 0 {
					return
				}

				info := propertiesInfoStack[len(propertiesInfoStack)-1]
				propertiesInfoStack = propertiesInfoStack[:len(propertiesInfoStack)-1]

				for _, node := range info.properties {
					property := node.AsPropertyDeclaration()
					if property.Initializer == nil || !isSupportedLiteral(property.Initializer) {
						continue
					}

					name := getStaticMemberAccessValue(ctx, node)
					if name.valid() && info.excludeSet[name] {
						continue
					}

					// Report with suggestion to convert to getter
					// Get the name and value text for the fix
					nameNode := property.Name()
					nameText := formatMemberNameText(ctx.SourceFile, nameNode)
					valueText := utils.TrimmedNodeText(ctx.SourceFile, property.Initializer)

					var fixText string
					fixText += printNodeModifiers(node, "get")
					fixText += nameText
					fixText += fmt.Sprintf("() { return %s; }", valueText)

					// For computed property names, report on the inner expression rather than the bracket
					// For regular property names, report on the property name
					reportNode := property.Name()
					if reportNode.Kind == ast.KindComputedPropertyName {
						computed := reportNode.AsComputedPropertyName()
						if computed.Expression != nil {
							reportNode = computed.Expression
						}
					}

					ctx.ReportNodeWithSuggestions(reportNode, buildPreferGetterStyleMessage(),
						rule.RuleSuggestion{
							Message: buildPreferGetterStyleSuggestionMessage(),
							FixesArr: []rule.RuleFix{
								rule.RuleFixReplace(ctx.SourceFile, node, fixText),
							},
						})
				}
			}

			// Track class declarations and expressions to match TypeScript-ESLint ClassBody behavior
			// Since Go AST doesn't have a separate ClassBody node, use the class nodes themselves
			listeners[ast.KindClassDeclaration] = func(node *ast.Node) {
				enterClassBody(node)
			}
			listeners[rule.ListenerOnExit(ast.KindClassDeclaration)] = func(node *ast.Node) {
				exitClassBody()
			}
			listeners[ast.KindClassExpression] = func(node *ast.Node) {
				enterClassBody(node)
			}
			listeners[rule.ListenerOnExit(ast.KindClassExpression)] = func(node *ast.Node) {
				exitClassBody()
			}

			// ThisExpression pattern matching for constructor exclusions.
			// Matches TypeScript-ESLint: 'MethodDefinition[kind="constructor"] ThisExpression'
			listeners[ast.KindThisKeyword] = func(node *ast.Node) {
				outerThis := utils.OutermostParenthesizedExpression(node)
				memberExpr := outerThis.Parent
				if memberExpr == nil {
					return
				}

				var propKey memberNameKey
				if ast.IsPropertyAccessExpression(memberExpr) {
					propAccess := memberExpr.AsPropertyAccessExpression()
					if propAccess == nil || propAccess.Expression != outerThis {
						return
					}
					propKey = extractPropertyName(ctx, propAccess.Name())
				} else if ast.IsElementAccessExpression(memberExpr) {
					elemAccess := memberExpr.AsElementAccessExpression()
					if elemAccess == nil || elemAccess.Expression != outerThis {
						return
					}
					propKey = extractPropertyNameFromExpression(ctx, elemAccess.ArgumentExpression)
				} else {
					return
				}

				if !propKey.valid() {
					return
				}

				// Walk up to find the nearest containing function or class scope boundary.
				// In tsgo, KindConstructor is itself the function node (unlike ESTree's
				// FunctionExpression inside MethodDefinition[kind="constructor"]).
				parent := memberExpr.Parent
				for parent != nil && !isFunction(parent) && !ast.IsClassLike(parent) && !ast.IsClassStaticBlockDeclaration(parent) {
					parent = parent.Parent
				}

				if parent == nil || !ast.IsConstructorDeclaration(parent) || len(propertiesInfoStack) == 0 {
					return
				}

				info := propertiesInfoStack[len(propertiesInfoStack)-1]
				if info.classNode != parent.Parent {
					return
				}

				if propKey.kind == memberNameStableBinding && isVarDeclaredInLoop(propKey.decl) {
					return
				}

				if isAssignee(memberExpr) {
					info.excludeSet[propKey] = true
				}
			}

			// Track readonly properties
			listeners[ast.KindPropertyDeclaration] = func(node *ast.Node) {
				if !ast.HasSyntacticModifier(node, ast.ModifierFlagsReadonly) {
					return // Not readonly
				}
				if ast.HasSyntacticModifier(node, ast.ModifierFlagsAmbient) {
					return // Declare modifier
				}
				if ast.HasSyntacticModifier(node, ast.ModifierFlagsOverride) {
					return // Override modifier
				}

				if len(propertiesInfoStack) > 0 {
					info := propertiesInfoStack[len(propertiesInfoStack)-1]
					info.properties = append(info.properties, node)
				}
			}
		}

		return listeners
	},
})
