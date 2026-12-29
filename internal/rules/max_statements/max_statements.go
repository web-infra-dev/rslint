package max_statements

import (
	_ "embed"
	"fmt"
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed max_statements.schema.json
var schemaJSON []byte

const defaultMax = 10

// MaxStatementsRule enforces a maximum number of statements allowed in
// function blocks.
// https://eslint.org/docs/latest/rules/max-statements
var MaxStatementsRule = rule.Rule{
	Name:   "max-statements",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)

		var counts map[*ast.Node]int
		var owners []*ast.Node
		var ownerCache map[*ast.Node]*ast.Node
		var ownerTrail []*ast.Node
		topLevelCount := 0
		headLocator := utils.NewFunctionHeadRangeLocator(ctx.SourceFile)

		// findEnclosingScopeOwner returns the nearest enclosing body-bearing
		// function or class static block that owns `node` (or nil at top level),
		// skipping member decorators and computed property names because ESTree
		// places them outside the member's FunctionExpression. Intermediate
		// parent nodes are path-compressed into `ownerCache` so long `if / else if`
		// chains stay O(N).
		findEnclosingScopeOwner := func(node *ast.Node) *ast.Node {
			ownerTrail = ownerTrail[:0]
			var owner *ast.Node
			for current := node.Parent; current != nil; {
				if current.Kind == ast.KindClassStaticBlockDeclaration ||
					(isTrackedFunctionKind(current.Kind) && current.Body() != nil) {
					owner = current
					break
				}
				if cached, ok := ownerCache[current]; ok {
					owner = cached
					break
				}
				ownerTrail = append(ownerTrail, current)
				if (current.Kind == ast.KindDecorator || current.Kind == ast.KindComputedPropertyName) &&
					isMemberMetadata(current) {
					current = current.Parent.Parent
					continue
				}
				current = current.Parent
			}
			if len(ownerTrail) > 0 {
				if ownerCache == nil {
					ownerCache = make(map[*ast.Node]*ast.Node, 16)
				}
				for _, n := range ownerTrail {
					ownerCache[n] = owner
				}
			}
			return owner
		}

		report := func(node *ast.Node, count int) {
			if count <= opts.max {
				return
			}
			name := utils.UpperCaseFirstASCII(utils.GetFunctionNameWithKindCore(node))
			ctx.ReportRange(headLocator.Range(node), rule.RuleMessage{
				Id: "exceed",
				Description: fmt.Sprintf(
					"%s has too many statements (%d). Maximum allowed is %d.",
					name, count, opts.max,
				),
			})
		}

		sortPostOrder := func(nodes []*ast.Node) {
			if len(nodes) > 1 {
				sort.Slice(nodes, func(i, j int) bool {
					a, b := nodes[i], nodes[j]
					if a.End() != b.End() {
						return a.End() < b.End()
					}
					return a.Pos() > b.Pos()
				})
			}
		}

		// tsgo wraps a class static block's body in a real Block node (not
		// flattened the way ESTree flattens StaticBlock.body), so attributing
		// every KindBlock's direct statements to its nearest enclosing
		// function/static-block owner reproduces upstream's countStatements
		// without exit listeners.
		countBlock := func(node *ast.Node) {
			block := node.AsBlock()
			if block == nil || block.Statements == nil || len(block.Statements.Nodes) == 0 {
				return
			}
			owner := findEnclosingScopeOwner(node)
			if owner == nil || owner.Kind == ast.KindClassStaticBlockDeclaration {
				return
			}
			if counts == nil {
				counts = make(map[*ast.Node]int, 8)
			}
			if _, seen := counts[owner]; !seen {
				owners = append(owners, owner)
			}
			counts[owner] += len(block.Statements.Nodes)
		}

		flush := func(*ast.Node) {
			if len(owners) == 0 {
				return
			}
			if !opts.ignoreTopLevelFunctions {
				var violations []*ast.Node
				for _, owner := range owners {
					if counts[owner] > opts.max {
						violations = append(violations, owner)
					}
				}
				sortPostOrder(violations)
				for _, owner := range violations {
					report(owner, counts[owner])
				}
				return
			}

			var nestedViolations []*ast.Node
			var topLevelViolations []*ast.Node
			for _, owner := range owners {
				if counts[owner] <= opts.max {
					continue
				}
				if findEnclosingScopeOwner(owner) == nil {
					topLevelViolations = append(topLevelViolations, owner)
				} else {
					nestedViolations = append(nestedViolations, owner)
				}
			}
			sortPostOrder(nestedViolations)
			for _, owner := range nestedViolations {
				report(owner, counts[owner])
			}
			if topLevelCount != 1 {
				sortPostOrder(topLevelViolations)
				for _, owner := range topLevelViolations {
					report(owner, counts[owner])
				}
			}
		}

		listeners := rule.RuleListeners{
			ast.KindBlock:                         countBlock,
			rule.ListenerOnExit(ast.KindEndOfFile): flush,
		}
		if opts.ignoreTopLevelFunctions {
			countTopLevel := func(node *ast.Node) {
				if node.Body() != nil && findEnclosingScopeOwner(node) == nil {
					topLevelCount++
				}
			}
			listeners[ast.KindFunctionDeclaration] = countTopLevel
			listeners[ast.KindFunctionExpression] = countTopLevel
			listeners[ast.KindArrowFunction] = countTopLevel
			listeners[ast.KindMethodDeclaration] = countTopLevel
			listeners[ast.KindGetAccessor] = countTopLevel
			listeners[ast.KindSetAccessor] = countTopLevel
			listeners[ast.KindConstructor] = countTopLevel
		}

		return listeners
	},
}

func isTrackedFunctionKind(kind ast.Kind) bool {
	switch kind {
	case ast.KindFunctionDeclaration,
		ast.KindFunctionExpression,
		ast.KindArrowFunction,
		ast.KindMethodDeclaration,
		ast.KindGetAccessor,
		ast.KindSetAccessor,
		ast.KindConstructor:
		return true
	default:
		return false
	}
}

// isClassMember reports whether node is one of the function-like kinds that
// ESTree models as a `MethodDefinition` (or object-literal `Property`) wrapping
// a `FunctionExpression`, i.e. the kinds whose decorators and computed name
// live outside the function in upstream's AST.
func isClassMember(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
		return true
	default:
		return false
	}
}

// isMemberMetadata reports whether node is a decorator or computed name that
// belongs to a member this rule opened a frame for.
func isMemberMetadata(node *ast.Node) bool {
	parent := node.Parent
	return parent != nil && isClassMember(parent) && parent.Body() != nil
}

type ruleOptions struct {
	max                     int
	ignoreTopLevelFunctions bool
}

func parseOptions(options []any) ruleOptions {
	opts := ruleOptions{max: defaultMax}
	if len(options) == 0 {
		return opts
	}
	opts.max = utils.ResolveLegacyMaxOption(options[0], defaultMax)
	if len(options) < 2 {
		return opts
	}
	m, _ := options[1].(map[string]interface{})
	if v, ok := m["ignoreTopLevelFunctions"].(bool); ok {
		opts.ignoreTopLevelFunctions = v
	}
	return opts
}
