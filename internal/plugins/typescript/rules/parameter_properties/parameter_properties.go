package parameter_properties

import (
	_ "embed"
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed parameter_properties.schema.json
var schemaJSON []byte

// Modifier values that match the ESLint option schema:
// "readonly", "private", "protected", "public",
// "private readonly", "protected readonly", "public readonly"

type allowedModifier uint8

const (
	allowedReadonly allowedModifier = 1 << iota
	allowedPrivate
	allowedProtected
	allowedPublic
	allowedPrivateReadonly
	allowedProtectedReadonly
	allowedPublicReadonly
)

type options struct {
	allow  allowedModifier
	prefer string
}

func parseOptions(rawOpts []any) options {
	o := options{prefer: "class-property"}
	if len(rawOpts) == 0 {
		return o
	}
	optsMap, _ := rawOpts[0].(map[string]interface{})
	if allow, ok := optsMap["allow"].([]interface{}); ok {
		for _, a := range allow {
			if s, ok := a.(string); ok {
				switch s {
				case "readonly":
					o.allow |= allowedReadonly
				case "private":
					o.allow |= allowedPrivate
				case "protected":
					o.allow |= allowedProtected
				case "public":
					o.allow |= allowedPublic
				case "private readonly":
					o.allow |= allowedPrivateReadonly
				case "protected readonly":
					o.allow |= allowedProtectedReadonly
				case "public readonly":
					o.allow |= allowedPublicReadonly
				}
			}
		}
	}
	if prefer, ok := optsMap["prefer"].(string); ok {
		o.prefer = prefer
	}
	return o
}

func (o options) allows(node *ast.Node) bool {
	if o.allow == 0 {
		return false
	}

	// Callers pass only parameter or property declarations, for which direct
	// modifier flags are identical to combined modifier flags.
	flags := node.ModifierFlags()
	readonly := flags&ast.ModifierFlagsReadonly != 0
	var modifier allowedModifier
	if flags&ast.ModifierFlagsPublic != 0 {
		if readonly {
			modifier = allowedPublicReadonly
		} else {
			modifier = allowedPublic
		}
	} else if flags&ast.ModifierFlagsProtected != 0 {
		if readonly {
			modifier = allowedProtectedReadonly
		} else {
			modifier = allowedProtected
		}
	} else if flags&ast.ModifierFlagsPrivate != 0 {
		if readonly {
			modifier = allowedPrivateReadonly
		} else {
			modifier = allowedPrivate
		}
	} else if readonly {
		modifier = allowedReadonly
	}
	return o.allow&modifier != 0
}

func buildPreferClassPropertyMessage(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "preferClassProperty",
		Description: "Property " + name + " should be declared as a class property.",
	}
}

func buildPreferParameterPropertyMessage(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "preferParameterProperty",
		Description: "Property " + name + " should be declared as a parameter property.",
	}
}

// propertyNodes tracks the three pieces that must all exist for a
// "prefer parameter-property" violation: the class property declaration,
// a matching constructor parameter, and a leading `this.X = X` assignment.
type propertyNodes struct {
	classProperty         *ast.Node
	constructorParameter  *ast.Node
	constructorAssignment bool
}

var ParameterPropertiesRule = rule.CreateRule(rule.Rule{
	Name:   "parameter-properties",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, rawOptions []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "constructor") {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		opts := parseOptions(rawOptions)

		if opts.prefer == "class-property" {
			return rule.RuleListeners{
				ast.KindParameter: func(node *ast.Node) {
					// This is equivalent to IsParameterPropertyDeclaration for a
					// KindParameter listener, ordered to reject non-constructor
					// parameters before reading their modifier flags.
					if node.Parent == nil ||
						node.Parent.Kind != ast.KindConstructor ||
						node.ModifierFlags()&ast.ModifierFlagsParameterPropertyModifier == 0 {
						return
					}

					param := node.AsParameterDeclaration()
					if param == nil {
						return
					}

					// Skip rest parameters (e.g., private ...name: string[])
					if param.DotDotDotToken != nil {
						return
					}

					// Skip destructured parameters (e.g., private [test]: [string])
					nameNode := node.Name()
					if nameNode == nil || nameNode.Kind != ast.KindIdentifier {
						return
					}

					if opts.allows(node) {
						return
					}

					paramName := nameNode.AsIdentifier().Text
					ruleCtx.ReportNode(node, buildPreferClassPropertyMessage(paramName))
				},
			}
		}

		// typeAnnotationsMatch checks that both nodes either lack type annotations or
		// have identical annotation text. ESLint compares getText(TSTypeAnnotation)
		// which includes leading trivia (whitespace after the colon). We use
		// GetSourceTextOfNodeFromSourceFile with includeTrivia=true to preserve
		// the same trivia-sensitive comparison — TrimmedNodeText would strip the
		// trivia and falsely match cases like ":  string" vs ": string".
		typeAnnotationsMatch := func(classProp *ast.Node, ctorParam *ast.Node) bool {
			propType := classProp.AsPropertyDeclaration().Type
			paramType := ctorParam.AsParameterDeclaration().Type

			if propType == nil || paramType == nil {
				return propType == paramType
			}

			return scanner.GetSourceTextOfNodeFromSourceFile(ruleCtx.SourceFile, propType, true) ==
				scanner.GetSourceTextOfNodeFromSourceFile(ruleCtx.SourceFile, paramType, true)
		}

		type pendingViolation struct {
			classEnd int
			classPos int
			name     string
			node     *ast.Node
		}
		var pending []pendingViolation

		checkClass := func(node *ast.Node) {
			members := node.Members()
			if len(members) == 0 {
				return
			}

			var propertyNodesByName map[string]*propertyNodes
			hasConstructorWithBody := false
			for _, member := range members {
				switch member.Kind {
				case ast.KindConstructor:
					if ctor := member.AsConstructorDeclaration(); ctor != nil && ctor.Body != nil {
						hasConstructorWithBody = true
					}
				case ast.KindPropertyDeclaration:
					propDecl := member.AsPropertyDeclaration()
					if propDecl == nil {
						continue
					}
					nameNode := propDecl.Name()
					if nameNode == nil || nameNode.Kind != ast.KindIdentifier {
						continue
					}
					// Skip properties with initializers
					if propDecl.Initializer != nil {
						continue
					}
					// Skip if modifier is in allow list
					if opts.allows(member) {
						continue
					}
					if propertyNodesByName == nil {
						propertyNodesByName = make(map[string]*propertyNodes)
					}
					name := nameNode.AsIdentifier().Text
					nodes := propertyNodesByName[name]
					if nodes == nil {
						nodes = &propertyNodes{}
						propertyNodesByName[name] = nodes
					}
					nodes.classProperty = member
				}
			}
			if !hasConstructorWithBody || len(propertyNodesByName) == 0 {
				return
			}

			for _, member := range members {
				if member.Kind != ast.KindConstructor {
					continue
				}
				constructor := member.AsConstructorDeclaration()
				if constructor == nil {
					continue
				}

				// Record plain constructor parameters (not parameter properties).
				// In ESLint's AST, TSParameterProperty is a separate node type that
				// doesn't match Identifier, so parameter properties are naturally skipped.
				// In Go's AST there is no separate kind — we must explicitly skip them.
				var params []*ast.Node
				if constructor.Parameters != nil {
					params = constructor.Parameters.Nodes
				}
				for _, param := range params {
					if param.Kind != ast.KindParameter {
						continue
					}
					// Skip parameter properties (already have a modifier)
					if ast.IsParameterPropertyDeclaration(param, member) {
						continue
					}
					paramDecl := param.AsParameterDeclaration()
					if paramDecl == nil {
						continue
					}
					// Skip rest parameters — ESLint's RestElement !== Identifier.
					if paramDecl.DotDotDotToken != nil {
						continue
					}
					// Skip parameters with default values — ESLint's AssignmentPattern !== Identifier.
					if paramDecl.Initializer != nil {
						continue
					}
					nameNode := param.Name()
					if nameNode == nil || nameNode.Kind != ast.KindIdentifier {
						continue
					}
					if nodes := propertyNodesByName[nameNode.AsIdentifier().Text]; nodes != nil {
						nodes.constructorParameter = param
					}
				}

				// Scan leading statements of the form `this.X = Y` (where Y is an identifier).
				// Stop at the first non-matching statement, matching ESLint's break behavior.
				if constructor.Body == nil {
					continue
				}
				statements := constructor.Body.Statements()
				for _, stmt := range statements {
					if stmt.Kind != ast.KindExpressionStatement {
						break
					}
					expr := stmt.Expression()
					if expr == nil || expr.Kind != ast.KindBinaryExpression {
						break
					}
					binExpr := expr.AsBinaryExpression()
					// ESLint checks for AssignmentExpression which covers all assignment
					// operators (=, +=, -=, etc.), not just plain =.
					if !ast.IsAssignmentOperator(binExpr.OperatorToken.Kind) {
						break
					}
					// Left side must be this.X — ESLint checks MemberExpression which
					// covers both PropertyAccessExpression (this.x) and
					// ElementAccessExpression (this[x]) with an Identifier argument.
					left := binExpr.Left
					if left.Kind == ast.KindPropertyAccessExpression {
						propAccess := left.AsPropertyAccessExpression()
						if propAccess.Expression.Kind != ast.KindThisKeyword {
							break
						}
						if propAccess.Name().Kind != ast.KindIdentifier {
							break
						}
					} else if left.Kind == ast.KindElementAccessExpression {
						elemAccess := left.AsElementAccessExpression()
						if elemAccess.Expression.Kind != ast.KindThisKeyword {
							break
						}
						if elemAccess.ArgumentExpression == nil || elemAccess.ArgumentExpression.Kind != ast.KindIdentifier {
							break
						}
					} else {
						break
					}
					// Right side must be an identifier
					right := binExpr.Right
					if right.Kind != ast.KindIdentifier {
						break
					}
					rightName := right.AsIdentifier().Text
					if nodes := propertyNodesByName[rightName]; nodes != nil {
						nodes.constructorAssignment = true
					}
				}
			}

			classEnd, classPos := node.End(), node.Pos()
			for name, nodes := range propertyNodesByName {
				if nodes.classProperty != nil &&
					nodes.constructorAssignment &&
					nodes.constructorParameter != nil &&
					typeAnnotationsMatch(nodes.classProperty, nodes.constructorParameter) {
					pending = append(pending, pendingViolation{
						classEnd: classEnd,
						classPos: classPos,
						name:     name,
						node:     nodes.classProperty,
					})
				}
			}
		}

		return rule.RuleListeners{
			ast.KindClassDeclaration: checkClass,
			ast.KindClassExpression:  checkClass,
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				if len(pending) == 0 {
					return
				}
				if len(pending) > 1 {
					// Preserve exact class-exit (post-order) emission order for
					// nested classes, and document order within each class.
					sort.Slice(pending, func(i, j int) bool {
						a, b := pending[i], pending[j]
						if a.classEnd != b.classEnd {
							return a.classEnd < b.classEnd
						}
						if a.classPos != b.classPos {
							return a.classPos > b.classPos
						}
						return a.node.Pos() < b.node.Pos()
					})
				}
				for _, v := range pending {
					ruleCtx.ReportNode(v.node, buildPreferParameterPropertyMessage(v.name))
				}
				pending = nil
			},
		}
	},
})
