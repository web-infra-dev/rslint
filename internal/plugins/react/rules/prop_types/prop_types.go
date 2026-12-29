package prop_types

import (
	_ "embed"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	scopeAnalysis "github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

//go:embed prop_types.schema.json
var schemaJSON []byte

type options struct {
	ignore, customValidators []string
	skipUndeclared           bool
}
type propType struct {
	children                           map[string]propType
	union                              []propType
	unionSource                        *ast.Node
	any, open, invalid, shared, sealed bool
}
type use struct {
	node  *ast.Node
	names []string
}
type propAlias struct {
	path           []string
	crossClassSafe bool
}
type component struct {
	node             *ast.Node
	binding          *ast.Symbol
	declared         map[string]propType
	used             []use
	declaredBlock    bool
	ignoreValidation bool
}

type componentDeclarationEvent struct {
	source         *ast.Node
	typeNode       *ast.Node
	component      *component
	declaration    propDeclaration
	propNames      []string
	validator      propType
	replaceOpacity bool
	final          bool
}

type initializerResolver func(*ast.Node) (*ast.Node, bool)

type propDeclaration struct {
	props  map[string]propType
	opaque bool
}

func concreteDeclaration(props map[string]propType) propDeclaration {
	return propDeclaration{props: props}
}

func opaqueDeclaration() propDeclaration {
	return propDeclaration{props: map[string]propType{}, opaque: true}
}

func applyDeclared(c *component, declared propDeclaration, replaceOpacity bool) {
	if c == nil {
		return
	}
	if replaceOpacity {
		c.ignoreValidation = declared.opaque
	} else if declared.opaque {
		c.ignoreValidation = true
	}
	if len(c.declared) == 0 && declared.props != nil {
		c.declared = declared.props
		return
	}
	// Complete declarations accumulate distinct top-level props, but a later
	// declaration replaces the validator for the same prop as a whole. In
	// particular, two successive shapes must not retain each other's children.
	for name, value := range declared.props {
		c.declared[name] = value
	}
}

type componentKey struct {
	name    string
	binding *ast.Symbol
	scope   *ast.Node
}

var defaultOptions options

func getOptions(ctx rule.RuleContext, raw []any) options {
	if len(raw) == 0 {
		return defaultOptions
	}
	return rule.CachedByOptions(ctx, raw, func() options {
		return parseOptions(raw)
	})
}

func parseOptions(raw []any) options {
	o := options{}
	if len(raw) == 0 {
		return o
	}
	m, _ := raw[0].(map[string]interface{})
	for _, key := range []string{"ignore", "customValidators"} {
		if a, ok := m[key].([]interface{}); ok {
			for _, v := range a {
				if s, ok := v.(string); ok {
					if key == "ignore" {
						o.ignore = append(o.ignore, s)
					} else {
						o.customValidators = append(o.customValidators, s)
					}
				}
			}
		}
	}
	o.skipUndeclared, _ = m["skipUndeclared"].(bool)
	return o
}

func unwrap(n *ast.Node) *ast.Node { return reactutil.SkipExpressionWrappers(n) }

type validatorCacheKey struct {
	node                *ast.Node
	nested              bool
	hasCustomValidators bool
}

type validatorCache map[validatorCacheKey]propType

// markShared flags a cached validator's children map tree for copy-on-write
// isolation before it is stored in validatorCache or returned to callers.
// Already-shared subtrees are skipped in O(1) so diamond DAGs stay linear.
func markShared(pt propType) propType {
	if pt.children == nil || pt.shared {
		return pt
	}
	for k, child := range pt.children {
		if child.children != nil && !child.shared {
			pt.children[k] = markShared(child)
		}
	}
	pt.shared = true
	return pt
}

func propMap(n *ast.Node, customValidators []string, resolve initializerResolver, cache validatorCache) (map[string]propType, bool) {
	m, ok, _ := propMapSeen(n, customValidators, map[*ast.Node]int{}, 0, 0, resolve, cache)
	return m, ok
}

func propMapSeen(n *ast.Node, customValidators []string, seen map[*ast.Node]int, stackDepth, compositeDepth int, resolve initializerResolver, cache validatorCache) (map[string]propType, bool, int) {
	n = unwrap(n)
	if n == nil {
		return nil, false, math.MaxInt
	}
	if n.Kind == ast.KindObjectLiteralExpression {
		out := map[string]propType{}
		minCycle := math.MaxInt
		for _, p := range n.AsObjectLiteralExpression().Properties.Nodes {
			if p == nil {
				continue
			}
			if p.Kind == ast.KindSpreadAssignment {
				continue
			}
			var name, value *ast.Node
			switch p.Kind {
			case ast.KindPropertyAssignment:
				pa := p.AsPropertyAssignment()
				name, value = pa.Name(), pa.Initializer
			case ast.KindShorthandPropertyAssignment:
				name, value = p.AsShorthandPropertyAssignment().Name(), p.AsShorthandPropertyAssignment().Name()
			case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
				name = p.Name()
				value = p
			default:
				continue
			}
			k := reactutil.StaticPropertyName(name)
			if k == "" && name != nil && name.Kind == ast.KindComputedPropertyName {
				k = reactutil.StaticPropertyName(name.AsComputedPropertyName().Expression)
			}
			if k == "" {
				continue
			}
			validator, childCycle := validatorTypeSeen(value, customValidators, seen, stackDepth, compositeDepth, resolve, cache)
			if childCycle < minCycle {
				minCycle = childCycle
			}
			if validator.invalid {
				out["__INVALID_VALIDATOR__"] = validator
				continue
			}
			out[k] = validator
		}
		return out, true, minCycle
	}
	return nil, false, math.MaxInt
}

func validatorType(n *ast.Node, customValidators []string, resolve initializerResolver, cache validatorCache) propType {
	pt, _ := validatorTypeSeen(n, customValidators, map[*ast.Node]int{}, 0, 0, resolve, cache)
	return pt
}

func validatorTypeSeen(n *ast.Node, customValidators []string, seen map[*ast.Node]int, stackDepth, compositeDepth int, resolve initializerResolver, cache validatorCache) (propType, int) {
	n = unwrap(n)
	if n == nil {
		return propType{any: true}, math.MaxInt
	}
	if n.Kind == ast.KindIdentifier {
		var initializer *ast.Node
		if resolve != nil {
			initializer, _ = resolve(n)
		}
		if initializer != nil && unwrap(initializer) != n {
			key := validatorCacheKey{
				node:                initializer,
				nested:              compositeDepth > 0,
				hasCustomValidators: len(customValidators) > 0,
			}
			if cache != nil {
				if cached, ok := cache[key]; ok {
					return cached, math.MaxInt
				}
			}
			if d, active := seen[initializer]; active {
				if compositeDepth == 0 {
					// Plain alias cycles still declare the containing prop upstream.
					// Structured recursive validators fail the whole validator instead.
					return propType{open: true}, d
				}
				return propType{invalid: true}, d
			}
			myDepth := stackDepth + 1
			seen[initializer] = myDepth
			pt, minCycle := validatorTypeSeen(initializer, customValidators, seen, myDepth, compositeDepth, resolve, cache)
			delete(seen, initializer)
			if minCycle >= myDepth && cache != nil {
				pt = markShared(pt)
				cache[key] = pt
				if minCycle == math.MaxInt {
					cache[validatorCacheKey{
						node:                initializer,
						nested:              !key.nested,
						hasCustomValidators: key.hasCustomValidators,
					}] = pt
				}
			}
			return pt, minCycle
		}
		return propType{open: true}, math.MaxInt
	}
	if n.Kind == ast.KindPropertyAccessExpression && reactutil.StaticPropertyName(n.AsPropertyAccessExpression().Name()) == "isRequired" {
		return validatorTypeSeen(n.AsPropertyAccessExpression().Expression, customValidators, seen, stackDepth, compositeDepth, resolve, cache)
	}
	if n.Kind != ast.KindCallExpression {
		// Primitive and broad validators (for example PropTypes.object and
		// PropTypes.string) validate any property read beneath the prop.
		return propType{open: true}, math.MaxInt
	}
	call := n.AsCallExpression()
	callee := unwrap(call.Expression)
	name := ""
	if callee != nil && callee.Kind == ast.KindPropertyAccessExpression {
		name = reactutil.StaticPropertyName(callee.AsPropertyAccessExpression().Name())
		if object := unwrap(callee.AsPropertyAccessExpression().Expression); object != nil && object.Kind == ast.KindIdentifier && slices.Contains(customValidators, object.AsIdentifier().Text) {
			return propType{open: true}, math.MaxInt
		}
	}
	if name == "shape" || name == "exact" {
		if call.Arguments != nil && len(call.Arguments.Nodes) > 0 {
			if m, ok, minCycle := propMapSeen(call.Arguments.Nodes[0], customValidators, seen, stackDepth, compositeDepth+1, resolve, cache); ok {
				if m["__INVALID_VALIDATOR__"].invalid {
					return propType{invalid: true}, minCycle
				}
				return propType{children: m}, minCycle
			}
		}
	}
	if name == "objectOf" || name == "arrayOf" {
		if call.Arguments != nil && len(call.Arguments.Nodes) > 0 {
			pt, minCycle := validatorTypeSeen(call.Arguments.Nodes[0], customValidators, seen, stackDepth, compositeDepth+1, resolve, cache)
			return propType{children: map[string]propType{"__ANY_KEY__": pt}}, minCycle
		}
	}
	if name == "oneOfType" && call.Arguments != nil && len(call.Arguments.Nodes) > 0 {
		argument := unwrap(call.Arguments.Nodes[0])
		if argument != nil && argument.Kind == ast.KindArrayLiteralExpression {
			var union []propType
			minCycle := math.MaxInt
			for _, candidate := range argument.AsArrayLiteralExpression().Elements.Nodes {
				if candidate != nil && candidate.Kind != ast.KindOmittedExpression {
					pt, childCycle := validatorTypeSeen(candidate, customValidators, seen, stackDepth, compositeDepth+1, resolve, cache)
					if childCycle < minCycle {
						minCycle = childCycle
					}
					union = append(union, pt)
				}
			}
			if len(union) > 0 {
				return propType{union: union, unionSource: n}, minCycle
			}
		}
	}
	// Calls whose structure this port does not model (instanceOf, oneOf, or a
	// dynamic shape argument) are broad validators upstream.
	return propType{open: true}, math.MaxInt
}

func declared(n *ast.Node, customValidators []string, propWrappers []reactutil.PropWrapperEntry, resolve initializerResolver, cache validatorCache) (propDeclaration, bool) {
	return declaredSeen(n, customValidators, propWrappers, map[*ast.Node]bool{}, resolve, cache)
}

func declaredSeen(n *ast.Node, customValidators []string, propWrappers []reactutil.PropWrapperEntry, seen map[*ast.Node]bool, resolve initializerResolver, cache validatorCache) (propDeclaration, bool) {
	n = unwrap(n)
	if n == nil {
		// A propTypes class field without an initializer is still a declaration,
		// but it declares no runtime validators (including with skipUndeclared).
		return concreteDeclaration(map[string]propType{}), true
	}
	if n.Kind == ast.KindIdentifier {
		if seen[n] {
			return concreteDeclaration(map[string]propType{}), true
		}
		seen[n] = true
		defer delete(seen, n)
		var initializer *ast.Node
		var found bool
		if resolve != nil {
			initializer, found = resolve(n)
		}
		if initializer != nil && initializer != n {
			return declaredSeen(initializer, customValidators, propWrappers, seen, resolve, cache)
		}
		if found {
			return concreteDeclaration(map[string]propType{}), true
		}
		return opaqueDeclaration(), true
	}
	if n.Kind == ast.KindCallExpression && reactutil.IsPropWrapperCall(n, propWrappers) {
		call := n.AsCallExpression()
		if call.Arguments != nil && len(call.Arguments.Nodes) > 0 {
			return declaredSeen(call.Arguments.Nodes[0], customValidators, propWrappers, seen, resolve, cache)
		}
	}
	if n.Kind == ast.KindPropertyAccessExpression {
		// External declarations are commonly accessed through a namespace, such
		// as `RcSlider.propTypes`; upstream leaves those declarations opaque.
		return opaqueDeclaration(), true
	}
	if n.Kind == ast.KindObjectLiteralExpression {
		// Runtime spreads make this declaration opaque for its own component,
		// but must not install an any-key validator that can satisfy a nested
		// component through ancestor lookup.
		props, ok := propMap(n, customValidators, resolve, cache)
		declaration := concreteDeclaration(props)
		for _, property := range n.AsObjectLiteralExpression().Properties.Nodes {
			if property != nil && property.Kind == ast.KindSpreadAssignment {
				declaration.opaque = true
				break
			}
		}
		return declaration, ok
	}
	if n.Kind == ast.KindCallExpression {
		// An unconfigured propTypes factory call does not make the declaration
		// opaque upstream: it leaves an explicitly empty validator table.
		return concreteDeclaration(map[string]propType{}), true
	}
	// Conditional, logical, null, function, array, and other unsupported full
	// declarations are opaque. Statically transparent TS wrappers were already
	// removed by unwrap above and intentionally retain rslint's existing detail.
	return opaqueDeclaration(), true
}

func visibleTypeAlias(use *ast.Node, candidates []*ast.Node) *ast.Node {
	visible := visibleTypeAliases(use, candidates)
	if len(visible) == 0 {
		return nil
	}
	return visible[0]
}

func visibleTypeAliases(use *ast.Node, candidates []*ast.Node) []*ast.Node {
	bestDepth := -1
	var visible []*ast.Node
	for _, candidate := range candidates {
		if candidate == nil {
			continue
		}
		declarationScope := typeDeclarationScope(candidate)
		if declarationScope == nil {
			continue
		}
		for scope, depth := use, 0; scope != nil; scope, depth = scope.Parent, depth+1 {
			if scope.Kind != ast.KindBlock && scope.Kind != ast.KindSourceFile && scope.Kind != ast.KindModuleBlock {
				continue
			}
			if declarationScope == scope {
				if bestDepth < 0 || depth < bestDepth {
					bestDepth = depth
					visible = []*ast.Node{candidate}
				} else if depth == bestDepth {
					visible = append(visible, candidate)
				}
				break
			}
		}
	}
	return visible
}

func typeDeclarationScope(n *ast.Node) *ast.Node {
	for parent := n.Parent; parent != nil; parent = parent.Parent {
		switch parent.Kind {
		case ast.KindBlock, ast.KindSourceFile, ast.KindModuleBlock:
			return parent
		}
	}
	return nil
}

func addDeclaredPropRightToLeft(dst map[string]propType, name string, value propType) {
	existing, ok := dst[name]
	if !ok {
		dst[name] = value
		return
	}
	if existing.children == nil || existing.sealed {
		// A higher-precedence non-shape prop (or a non-shape separator) already
		// shadows any lower-precedence declaration for this key.
		return
	}
	if value.children == nil {
		// A lower-precedence non-shape prop prevents anything further left from
		// merging into this higher-precedence shape, matching left-to-right replacement.
		existing.sealed = true
		dst[name] = existing
		return
	}
	// Both declarations are shapes: merge lower-precedence children beneath
	// higher-precedence ones (first-write-wins), copying on write if shared.
	target := existing.children
	if existing.shared {
		target = maps.Clone(existing.children)
		existing.children = target
		existing.shared = false
		dst[name] = existing
	}
	for childName, childVal := range value.children {
		addDeclaredPropRightToLeft(target, childName, childVal)
	}
}

func collectDeclaredTypeMembers(members *ast.TypeElementList, aliases map[string][]*ast.Node, aliasesBySymbol map[*ast.Symbol]*ast.Node, target map[string]propType) {
	if members == nil {
		return
	}
	for i := len(members.Nodes) - 1; i >= 0; i-- {
		member := members.Nodes[i]
		if member == nil {
			continue
		}
		switch member.Kind {
		case ast.KindPropertySignature:
			property := member.AsPropertySignatureDeclaration()
			if property != nil {
				if name := reactutil.StaticPropertyName(property.Name()); name != "" {
					if property.Type != nil {
						addDeclaredPropRightToLeft(target, name, propTypeFromType(property.Type.AsNode(), aliases, aliasesBySymbol))
					} else {
						// TypeScript permits a property signature without an annotation.
						// It is still a declared prop, but its nested shape is unknown.
						addDeclaredPropRightToLeft(target, name, propType{open: true})
					}
				}
			}
		case ast.KindMethodSignature:
			if name := reactutil.StaticPropertyName(member.AsMethodSignatureDeclaration().Name()); name != "" {
				addDeclaredPropRightToLeft(target, name, propType{open: true})
			}
		}
	}
}

func collectReturnTypeObjectDeclaration(object *ast.Node, aliases map[string][]*ast.Node, aliasesBySymbol map[*ast.Symbol]*ast.Node, active map[*ast.Node]int, done map[*ast.Node]bool, stackDepth int, resolve initializerResolver, vCache validatorCache, target map[string]propType, opaque *bool) (bool, int) {
	props, ok := propMap(object, nil, resolve, vCache)
	if !ok {
		return false, math.MaxInt
	}
	minCycle := math.MaxInt
	properties := object.AsObjectLiteralExpression().Properties.Nodes
	for i := len(properties) - 1; i >= 0; i-- {
		property := properties[i]
		if property == nil || property.Kind != ast.KindSpreadAssignment {
			continue
		}
		// ReturnType keeps statically known generic spread properties, while
		// the spread still makes its owning component opaque. Keeping those two
		// facts separate prevents opacity from satisfying nested components.
		*opaque = true
		expression := unwrap(property.AsSpreadAssignment().Expression)
		if expression == nil || expression.Kind != ast.KindCallExpression {
			continue
		}
		typeArguments := expression.AsCallExpression().TypeArguments
		if typeArguments == nil {
			continue
		}
		for j := len(typeArguments.Nodes) - 1; j >= 0; j-- {
			_, childCycle := collectDeclaredType(typeArguments.Nodes[j], aliases, aliasesBySymbol, active, done, stackDepth, resolve, vCache, target, opaque)
			if childCycle < minCycle {
				minCycle = childCycle
			}
		}
	}
	for name, val := range props {
		addDeclaredPropRightToLeft(target, name, val)
	}
	return true, minCycle
}

func collectReturnTypeDeclaration(query *ast.Node, aliases map[string][]*ast.Node, aliasesBySymbol map[*ast.Symbol]*ast.Node, active map[*ast.Node]int, done map[*ast.Node]bool, stackDepth int, resolve initializerResolver, vCache validatorCache, target map[string]propType, opaque *bool) (bool, int) {
	if query == nil {
		return false, math.MaxInt
	}
	if query.Kind == ast.KindFunctionType {
		return collectDeclaredType(query.AsFunctionTypeNode().Type.AsNode(), aliases, aliasesBySymbol, active, done, stackDepth, resolve, vCache, target, opaque)
	}
	if query.Kind != ast.KindTypeQuery {
		return false, math.MaxInt
	}
	expr := query.AsTypeQueryNode().ExprName
	if expr == nil || expr.Kind != ast.KindIdentifier {
		return false, math.MaxInt
	}
	var initializer *ast.Node
	var found bool
	if resolve != nil {
		initializer, found = resolve(expr)
	}
	if initializer == nil {
		return found, math.MaxInt
	}
	initializer = unwrap(initializer)
	if initializer == nil || (initializer.Kind != ast.KindArrowFunction && initializer.Kind != ast.KindFunctionExpression) {
		return found, math.MaxInt
	}
	body := unwrap(initializer.Body())
	if body != nil && body.Kind == ast.KindBlock {
		block := body.AsBlock()
		if block == nil || block.Statements == nil {
			return true, math.MaxInt
		}
		body = unwrap(reactutil.LastReturnedExpression(block.Statements.Nodes))
	}
	if body == nil {
		return true, math.MaxInt
	}
	if body.Kind == ast.KindObjectLiteralExpression {
		return collectReturnTypeObjectDeclaration(body, aliases, aliasesBySymbol, active, done, stackDepth, resolve, vCache, target, opaque)
	}
	if body.Kind == ast.KindCallExpression {
		typeArguments := body.AsCallExpression().TypeArguments
		if typeArguments == nil || len(typeArguments.Nodes) == 0 {
			return false, math.MaxInt
		}
		minCycle := math.MaxInt
		for i := len(typeArguments.Nodes) - 1; i >= 0; i-- {
			_, childCycle := collectDeclaredType(typeArguments.Nodes[i], aliases, aliasesBySymbol, active, done, stackDepth, resolve, vCache, target, opaque)
			if childCycle < minCycle {
				minCycle = childCycle
			}
		}
		return true, minCycle
	}
	return true, math.MaxInt
}

func resolveDeclaredType(n *ast.Node, aliases map[string][]*ast.Node, aliasesBySymbol map[*ast.Symbol]*ast.Node, resolve initializerResolver, vCache validatorCache) (propDeclaration, bool) {
	// Walk the type DAG right-to-left with first-write-only semantics into a
	// single destination map. Completed higher-precedence nodes are skipped in
	// O(1), keeping both linear intersection chains and diamond DAGs O(V + E)
	// time and O(V) memory without retaining cloned ancestor maps.
	props := map[string]propType{}
	var opaque bool
	ok, _ := collectDeclaredType(n, aliases, aliasesBySymbol, map[*ast.Node]int{}, map[*ast.Node]bool{}, 0, resolve, vCache, props, &opaque)
	if !ok {
		return propDeclaration{}, false
	}
	return propDeclaration{props: props, opaque: opaque}, true
}

func collectDeclaredType(n *ast.Node, aliases map[string][]*ast.Node, aliasesBySymbol map[*ast.Symbol]*ast.Node, active map[*ast.Node]int, done map[*ast.Node]bool, stackDepth int, resolve initializerResolver, vCache validatorCache, target map[string]propType, opaque *bool) (ok bool, minCycle int) {
	if n == nil {
		return false, math.MaxInt
	}
	if d, isActive := active[n]; isActive {
		*opaque = true
		return true, d
	}
	if cachedOK, isDone := done[n]; isDone {
		return cachedOK, math.MaxInt
	}
	myDepth := stackDepth + 1
	active[n] = myDepth
	minCycle = math.MaxInt
	defer func() {
		delete(active, n)
		if minCycle >= myDepth {
			done[n] = ok
		}
	}()
	switch n.Kind {
	case ast.KindTypeLiteral:
		collectDeclaredTypeMembers(n.AsTypeLiteralNode().Members, aliases, aliasesBySymbol, target)
		return true, math.MaxInt
	case ast.KindInterfaceDeclaration:
		decl := n.AsInterfaceDeclaration()
		if decl.HeritageClauses != nil {
			clauses := decl.HeritageClauses.Nodes
			for i := len(clauses) - 1; i >= 0; i-- {
				clause := clauses[i]
				if clause == nil || clause.Kind != ast.KindHeritageClause {
					continue
				}
				heritages := clause.AsHeritageClause().Types.Nodes
				for j := len(heritages) - 1; j >= 0; j-- {
					heritage := heritages[j]
					if heritage != nil && heritage.Kind == ast.KindTypeReference {
						entry := heritage.AsTypeReferenceNode()
						var baseOK bool
						var childCycle int
						if name := reactutil.EntityNameRightmost(entry.TypeName); name != nil && name.AsIdentifier().Text == "ReturnType" && entry.TypeArguments != nil && len(entry.TypeArguments.Nodes) == 1 {
							baseOK, childCycle = collectReturnTypeDeclaration(entry.TypeArguments.Nodes[0], aliases, aliasesBySymbol, active, done, myDepth, resolve, vCache, target, opaque)
						} else {
							baseOK, childCycle = collectDeclaredType(entry.TypeName, aliases, aliasesBySymbol, active, done, myDepth, resolve, vCache, target, opaque)
						}
						if childCycle < minCycle {
							minCycle = childCycle
						}
						if !baseOK {
							// Imported base interfaces such as React.HTMLAttributes are
							// intentionally opaque, so their additional props are valid.
							*opaque = true
						}
					}
				}
			}
		}
		collectDeclaredTypeMembers(decl.Members, aliases, aliasesBySymbol, target)
		return true, minCycle
	case ast.KindTypeAliasDeclaration:
		return collectDeclaredType(n.AsTypeAliasDeclaration().Type, aliases, aliasesBySymbol, active, done, myDepth, resolve, vCache, target, opaque)
	case ast.KindTypeReference:
		ref := n.AsTypeReferenceNode()
		if propsType := reactutil.ReactGenericArgument(ref.TypeName, ref.TypeArguments, func(node *ast.Node) *ast.Symbol {
			if node == nil {
				return nil
			}
			return node.Symbol()
		}); propsType != nil {
			prevChildren, hadChildren := target["children"]
			addDeclaredPropRightToLeft(target, "children", propType{open: true})
			childOK, childCycle := collectDeclaredType(propsType, aliases, aliasesBySymbol, active, done, myDepth, resolve, vCache, target, opaque)
			if !childOK {
				if hadChildren {
					target["children"] = prevChildren
				} else {
					delete(target, "children")
				}
			}
			return childOK, childCycle
		}
		// Non-React qualified references are external/opaque upstream. In
		// particular, Models.Props must not fall back to a visible local Props.
		if ref.TypeName != nil && ref.TypeName.Kind == ast.KindQualifiedName {
			*opaque = true
			return true, math.MaxInt
		}
		if ref.TypeName != nil && reactutil.EntityNameRightmost(ref.TypeName) != nil && reactutil.EntityNameRightmost(ref.TypeName).AsIdentifier().Text == "ReturnType" && ref.TypeArguments != nil && len(ref.TypeArguments.Nodes) == 1 {
			if rtOK, childCycle := collectReturnTypeDeclaration(ref.TypeArguments.Nodes[0], aliases, aliasesBySymbol, active, done, myDepth, resolve, vCache, target, opaque); rtOK {
				return true, childCycle
			}
		}
		name := reactutil.EntityNameRightmost(n.AsTypeReferenceNode().TypeName)
		if name != nil {
			// TypeScript declaration merging exposes one symbol for every interface
			// declaration. Preserve all same-name interface members, as upstream does.
			visible := visibleTypeAliases(n, aliases[name.AsIdentifier().Text])
			var interfaces []*ast.Node
			for _, candidate := range visible {
				if candidate != nil && candidate.Kind == ast.KindInterfaceDeclaration {
					interfaces = append(interfaces, candidate)
				}
			}
			if len(interfaces) > 1 {
				for i := len(interfaces) - 1; i >= 0; i-- {
					_, childCycle := collectDeclaredType(interfaces[i], aliases, aliasesBySymbol, active, done, myDepth, resolve, vCache, target, opaque)
					if childCycle < minCycle {
						minCycle = childCycle
					}
				}
				return true, minCycle
			}
			if len(visible) == 1 {
				return collectDeclaredType(visible[0], aliases, aliasesBySymbol, active, done, myDepth, resolve, vCache, target, opaque)
			}
			if symbol := name.Symbol(); symbol != nil {
				if declaration := aliasesBySymbol[symbol]; declaration != nil {
					return collectDeclaredType(declaration, aliases, aliasesBySymbol, active, done, myDepth, resolve, vCache, target, opaque)
				}
			}
			if declaration := visibleTypeAlias(n, aliases[name.AsIdentifier().Text]); declaration != nil {
				return collectDeclaredType(declaration, aliases, aliasesBySymbol, active, done, myDepth, resolve, vCache, target, opaque)
			}
		}
		// Imported or otherwise unresolved annotations are opaque upstream and
		// must not be treated as if no declaration were present.
		*opaque = true
		return true, math.MaxInt
	case ast.KindIdentifier:
		if symbol := n.Symbol(); symbol != nil {
			if declaration := aliasesBySymbol[symbol]; declaration != nil {
				return collectDeclaredType(declaration, aliases, aliasesBySymbol, active, done, myDepth, resolve, vCache, target, opaque)
			}
		}
		if declaration := visibleTypeAlias(n, aliases[n.AsIdentifier().Text]); declaration != nil {
			return collectDeclaredType(declaration, aliases, aliasesBySymbol, active, done, myDepth, resolve, vCache, target, opaque)
		}
		*opaque = true
		return true, math.MaxInt
	case ast.KindParenthesizedType:
		return collectDeclaredType(n.AsParenthesizedTypeNode().Type, aliases, aliasesBySymbol, active, done, myDepth, resolve, vCache, target, opaque)
	case ast.KindIntersectionType:
		parts := n.AsIntersectionTypeNode().Types.Nodes
		found := false
		for i := len(parts) - 1; i >= 0; i-- {
			partOK, childCycle := collectDeclaredType(parts[i], aliases, aliasesBySymbol, active, done, myDepth, resolve, vCache, target, opaque)
			if childCycle < minCycle {
				minCycle = childCycle
			}
			if partOK {
				found = true
			}
		}
		return found, minCycle
	case ast.KindUnionType:
		// A property present in any member of a union is a declared prop. This
		// is deliberately merged like an intersection: prop-types only decides
		// whether a read has a declaration, not which discriminated branch is
		// active at runtime.
		parts := n.AsUnionTypeNode().Types.Nodes
		found := false
		for i := len(parts) - 1; i >= 0; i-- {
			partOK, childCycle := collectDeclaredType(parts[i], aliases, aliasesBySymbol, active, done, myDepth, resolve, vCache, target, opaque)
			if childCycle < minCycle {
				minCycle = childCycle
			}
			if partOK {
				found = true
			}
		}
		return found, minCycle
	default:
		*opaque = true
		return true, math.MaxInt
	}
}

func propTypeFromType(n *ast.Node, aliases map[string][]*ast.Node, aliasesBySymbol map[*ast.Symbol]*ast.Node) propType {
	// Upstream validates TypeScript props at the declared property boundary only.
	return propType{open: true}
}

func collectComponentTypeDeclaration(n *ast.Node, aliases map[string][]*ast.Node, aliasesBySymbol map[*ast.Symbol]*ast.Node) {
	name := n.Name()
	if name == nil || name.Kind != ast.KindIdentifier {
		return
	}
	aliases[name.AsIdentifier().Text] = append(aliases[name.AsIdentifier().Text], n)
	if symbol := name.Symbol(); symbol != nil {
		aliasesBySymbol[symbol] = n
	}
	if symbol := n.Symbol(); symbol != nil {
		aliasesBySymbol[symbol] = n
	}
}

// extendsComponent accepts the pragma-independent `Foo.Component` form and
// JSDoc's explicit component marker, both of which eslint-plugin-react treats
// as React component classes.
func extendsComponent(class *ast.Node) bool {
	if class == nil {
		return false
	}
	for _, doc := range class.JSDoc(nil) {
		jd := doc.AsJSDoc()
		if jd == nil || jd.Tags == nil {
			continue
		}
		for _, tag := range jd.Tags.Nodes {
			if ast.IsJSDocAugmentsTag(tag) {
				aug := tag.AsJSDocAugmentsTag()
				if aug != nil && jsDocComponentName(aug.ClassName) {
					return true
				}
			}
		}
	}
	var clauses *ast.HeritageClauseList
	switch class.Kind {
	case ast.KindClassDeclaration:
		clauses = class.AsClassDeclaration().HeritageClauses
	case ast.KindClassExpression:
		clauses = class.AsClassExpression().HeritageClauses
	}
	if clauses == nil {
		return false
	}
	for _, clause := range clauses.Nodes {
		if clause == nil || clause.Kind != ast.KindHeritageClause {
			continue
		}
		for _, typ := range clause.AsHeritageClause().Types.Nodes {
			if typ != nil && typ.Kind == ast.KindExpressionWithTypeArguments && jsDocComponentName(typ.AsExpressionWithTypeArguments().Expression) {
				return true
			}
		}
	}
	return false
}

func jsDocComponentName(node *ast.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindExpressionWithTypeArguments:
		return jsDocComponentName(node.AsExpressionWithTypeArguments().Expression)
	case ast.KindTypeReference:
		return jsDocComponentName(node.AsTypeReferenceNode().TypeName)
	case ast.KindQualifiedName:
		right := node.AsQualifiedName().Right
		return right != nil && right.Kind == ast.KindIdentifier && (right.AsIdentifier().Text == "Component" || right.AsIdentifier().Text == "PureComponent")
	case ast.KindPropertyAccessExpression:
		return reactutil.StaticPropertyName(node.AsPropertyAccessExpression().Name()) == "Component" || reactutil.StaticPropertyName(node.AsPropertyAccessExpression().Name()) == "PureComponent"
	case ast.KindIdentifier:
		return node.AsIdentifier().Text == "Component" || node.AsIdentifier().Text == "PureComponent"
	}
	return false
}

func setDeclaredExisting(m map[string]propType, names []string, value propType) bool {
	if len(names) == 0 {
		return true
	}
	if len(names) == 1 {
		m[names[0]] = value
		return true
	}
	p, ok := m[names[0]]
	if !ok {
		return false
	}
	if p.children == nil {
		// A broad validator already permits every nested read. eslint-plugin-react
		// currently throws while applying this assignment; keeping the broad
		// declaration is the useful, non-crashing interpretation.
		return true
	}
	// Copy-on-write only once when the shape map is still shared with vCache;
	// subsequent sibling assignments mutate the component-owned map in O(1).
	target := p.children
	if p.shared {
		target = maps.Clone(p.children)
	}
	if !setDeclaredExisting(target, names[1:], value) {
		return false
	}
	if p.shared {
		p.children = target
		p.shared = false
		m[names[0]] = p
	}
	return true
}

func addDestructured(c *component, pattern *ast.Node, prefix []string, aliases map[*ast.Symbol]propAlias, recordIntermediate bool) {
	if c == nil || pattern == nil || pattern.Kind != ast.KindObjectBindingPattern {
		return
	}
	for _, e := range pattern.AsBindingPattern().Elements.Nodes {
		if e == nil || e.Kind != ast.KindBindingElement {
			continue
		}
		be := e.AsBindingElement()
		if be.DotDotDotToken != nil {
			continue
		}
		// A dynamic computed key has no statically knowable prop name. ESLint
		// does not turn its local binding into a validation requirement.
		if be.PropertyName != nil && be.PropertyName.Kind == ast.KindComputedPropertyName {
			break
		}
		key := reactutil.StaticPropertyName(be.PropertyName)
		if key == "" {
			key = reactutil.StaticPropertyName(be.Name())
		}
		if key == "" || be.Name() == nil {
			continue
		}
		path := append(append([]string{}, prefix...), key)
		// Every direct binding is a prop use. Function parameters and the special
		// lifecycle/setState destructuring paths also use intermediate objects.
		report := be.Name()
		if be.PropertyName != nil {
			report = be.PropertyName
		}
		if be.Name().Kind != ast.KindObjectBindingPattern || recordIntermediate {
			appendUse(c, report, path)
		}
		if be.Name().Kind == ast.KindIdentifier {
			if symbol := utils.BindingNameSymbol(be.Name()); symbol != nil {
				aliases[symbol] = propAlias{path: path, crossClassSafe: len(path) > 0}
			}
		} else if be.Name().Kind == ast.KindObjectBindingPattern {
			addDestructured(c, be.Name(), path, aliases, recordIntermediate)
		}
	}
}

func addThisPropsDestructured(c *component, pattern *ast.Node, aliases map[*ast.Symbol]propAlias) bool {
	if c == nil || pattern == nil || pattern.Kind != ast.KindObjectBindingPattern {
		return false
	}
	for _, e := range pattern.AsBindingPattern().Elements.Nodes {
		if e == nil || e.Kind != ast.KindBindingElement {
			continue
		}
		be := e.AsBindingElement()
		key := reactutil.StaticPropertyName(be.PropertyName)
		if key == "" {
			key = reactutil.StaticPropertyName(be.Name())
		}
		if key != "props" || be.Name() == nil {
			continue
		}
		switch be.Name().Kind {
		case ast.KindObjectBindingPattern:
			addDestructured(c, be.Name(), nil, aliases, true)
		case ast.KindIdentifier:
			if symbol := utils.BindingNameSymbol(be.Name()); symbol != nil {
				aliases[symbol] = propAlias{}
			}
		}
		return true
	}
	return false
}

func componentUsesClassProps(c *component) bool {
	if c == nil || c.node == nil {
		return false
	}
	return c.node.Kind == ast.KindClassDeclaration || c.node.Kind == ast.KindClassExpression || c.node.Kind == ast.KindObjectLiteralExpression
}

func commonPropsName(name string) bool {
	return name == "props" || name == "nextProps" || name == "prevProps"
}

// estreeKeyName mirrors ESTree's `node.key.name`: identifier keys (including
// a computed identifier) have a name, while string/numeric literal keys do not.
func estreeKeyName(name *ast.Node) string {
	if name == nil {
		return ""
	}
	if name.Kind == ast.KindComputedPropertyName {
		name = ast.SkipParentheses(name.AsComputedPropertyName().Expression)
	}
	return reactutil.EsTreeName(name)
}

func lifecycleFunctionName(fn *ast.Node) string {
	if fn == nil {
		return ""
	}
	if fn.Kind == ast.KindConstructor {
		return "constructor"
	}
	if fn.Kind == ast.KindMethodDeclaration || fn.Kind == ast.KindGetAccessor || fn.Kind == ast.KindSetAccessor {
		return estreeKeyName(fn.Name())
	}
	if fn.Kind != ast.KindArrowFunction && fn.Kind != ast.KindFunctionExpression {
		return ""
	}
	parent := reactutil.SkipExpressionWrappersUp(fn)
	if parent == nil {
		return ""
	}
	switch parent.Kind {
	case ast.KindPropertyAssignment, ast.KindPropertyDeclaration:
		return estreeKeyName(parent.Name())
	}
	return ""
}

func isLifecycleFunction(fn *ast.Node, checkAsyncSafe bool) bool {
	if fn != nil && fn.Kind == ast.KindConstructor {
		return true
	}
	switch lifecycleFunctionName(fn) {
	case "componentWillReceiveProps", "shouldComponentUpdate", "componentWillUpdate", "componentDidUpdate":
		return true
	case "getDerivedStateFromProps", "getSnapshotBeforeUpdate", "UNSAFE_componentWillReceiveProps", "UNSAFE_componentWillUpdate":
		return checkAsyncSafe
	}
	return false
}

func isInsideLifecycle(ident *ast.Node, c *component, checkAsyncSafe bool) bool {
	for current := ident.Parent; current != nil && current != c.node; current = current.Parent {
		if ast.IsFunctionLike(current) && isLifecycleFunction(current, checkAsyncSafe) {
			return true
		}
	}
	return false
}

func estreeFirstMemberName(root *ast.Node) string {
	member := reactutil.SkipExpressionWrappersUp(root)
	receiver, name, ok := reactutil.PropMemberIdentifier(member)
	if ok && receiver == unwrap(root) {
		return name
	}
	return ""
}

func propsPath(root *ast.Node, names []string, c *component, aliases map[*ast.Symbol]propAlias, resolve func(*ast.Node) *ast.Symbol, checkAsyncSafe bool) ([]string, bool) {
	root = unwrap(root)
	if root == nil || c == nil {
		return nil, false
	}
	if crossesNonReactClass(root, c) {
		if root.Kind == ast.KindIdentifier {
			if len(aliases) > 0 && resolve != nil {
				if alias, ok := aliases[resolve(root)]; ok && alias.crossClassSafe {
					return append(append([]string{}, alias.path...), names...), true
				}
			}
			if root.AsIdentifier().Text == "props" && len(names) > 0 {
				return names, true
			}
		}
		return nil, false
	}
	if root.Kind == ast.KindThisKeyword {
		if !componentUsesClassProps(c) || len(names) == 0 || estreeFirstMemberName(root) != "props" {
			return nil, false
		}
		return names[1:], true
	}
	if root.Kind != ast.KindIdentifier {
		return nil, false
	}
	if len(aliases) > 0 && resolve != nil {
		if alias, ok := aliases[resolve(root)]; ok {
			return append(append([]string{}, alias.path...), names...), true
		}
	}
	name := root.AsIdentifier().Text
	if !componentUsesClassProps(c) {
		if name == "props" {
			return names, true
		}
		return nil, false
	}
	if commonPropsName(name) && isInsideLifecycle(root, c, checkAsyncSafe) {
		return names, true
	}
	if isSetStatePropsParameter(root, c) {
		return names, true
	}
	return nil, false
}

func isSetStatePropsParameter(ident *ast.Node, c *component) bool {
	if ident == nil || ident.Kind != ast.KindIdentifier || c == nil {
		return false
	}
	for current := ident.Parent; current != nil && current != c.node; current = current.Parent {
		if !ast.IsFunctionLike(current) || !isSetStateCallback(current) {
			continue
		}
		params := reactutil.FunctionParameters(current)
		if len(params) >= 2 && params[1] != nil && params[1].Kind == ast.KindParameter && functionParameterName(params[1]) == ident.AsIdentifier().Text {
			return true
		}
	}
	return false
}

func isSetStateCallback(fn *ast.Node) bool {
	call := reactutil.SkipExpressionWrappersUp(fn)
	if call == nil || call.Kind != ast.KindCallExpression {
		return false
	}
	invocation := call.AsCallExpression()
	if invocation.Arguments == nil || len(invocation.Arguments.Nodes) == 0 || unwrap(invocation.Arguments.Nodes[0]) != fn {
		return false
	}
	_, name, ok := reactutil.PropMemberIdentifier(invocation.Expression)
	return ok && name == "setState"
}

func functionParameterName(param *ast.Node) string {
	name := param.AsParameterDeclaration().Name()
	if name == nil || name.Kind != ast.KindIdentifier {
		return ""
	}
	return name.AsIdentifier().Text
}

func isGeneratorFunction(n *ast.Node) bool {
	if n == nil {
		return false
	}
	switch n.Kind {
	case ast.KindFunctionDeclaration:
		return n.AsFunctionDeclaration().AsteriskToken != nil
	case ast.KindFunctionExpression:
		return n.AsFunctionExpression().AsteriskToken != nil
	case ast.KindMethodDeclaration:
		return n.AsMethodDeclaration().AsteriskToken != nil
	}
	return false
}

func componentFor(node *ast.Node, byNode map[*ast.Node]*component) *component {
	for current := node; current != nil; current = current.Parent {
		if c := byNode[current]; c != nil {
			return c
		}
	}
	return nil
}

func crossesNonReactClass(node *ast.Node, c *component) bool {
	if c == nil || c.node == nil || (c.node.Kind != ast.KindClassDeclaration && c.node.Kind != ast.KindClassExpression) {
		return false
	}
	enclosing := reactutil.EnclosingClass(node)
	return enclosing != nil && enclosing != c.node
}

func parenthesizedCreateClassComponent(node *ast.Node, byNode map[*ast.Node]*component) *component {
	for current := node; current != nil; current = current.Parent {
		if !ast.IsFunctionLike(current) {
			continue
		}
		parent := current.Parent
		parenthesized := false
		for parent != nil && parent.Kind == ast.KindParenthesizedExpression {
			parenthesized = true
			parent = parent.Parent
		}
		if !parenthesized || parent == nil || parent.Kind != ast.KindPropertyAssignment {
			continue
		}
		if c := byNode[parent.Parent]; c != nil && c.node.Kind == ast.KindObjectLiteralExpression {
			return c
		}
	}
	return nil
}

func usageComponent(node *ast.Node, byNode map[*ast.Node]*component, pragma, createClass string) *component {
	// ES6 ownership stops at the first enclosing class. A non-React class
	// therefore blocks an outer React class, while a registered class (including
	// JSDoc and pragma-independent forms) owns the use immediately.
	blockedByClass := false
	for current := node.Parent; current != nil; current = current.Parent {
		if current.Kind != ast.KindClassDeclaration && current.Kind != ast.KindClassExpression {
			continue
		}
		if c := byNode[current]; c != nil {
			return c
		}
		blockedByClass = true
		break
	}
	// The shared helper preserves createReactClass's scope walk, which may cross
	// a non-React class after the ES6 lookup above has stopped.
	if owner := reactutil.GetParentReactComponentScopeBased(node, pragma, createClass); owner != nil {
		if c := byNode[owner]; c != nil {
			return c
		}
	}
	if c := parenthesizedCreateClassComponent(node, byNode); c != nil {
		return c
	}
	// Functional components are the final arm of upstream's owner lookup.
	// Reusing the components already classified during collection avoids
	// repeating JSX-return analysis for every member access.
	for current := node.Parent; current != nil; current = current.Parent {
		if c := byNode[current]; c != nil && !componentUsesClassProps(c) {
			return c
		}
	}
	// Upstream's free component lookup is reached here only after the ES6
	// lookup stopped at a non-React class. propsPath narrows that fallback to a
	// direct textual `props.x` use.
	if blockedByClass {
		return componentFor(node.Parent, byNode)
	}
	return nil
}

func appendUse(c *component, node *ast.Node, names []string) {
	if c != nil && len(names) > 0 {
		c.used = append(c.used, use{node: node, names: names})
	}
}

// memberReportNode matches the ESTree MemberExpression report range used by
// eslint-plugin-react: diagnostics attach to the terminal property, rather
// than to the complete member chain.
func memberReportNode(n *ast.Node) *ast.Node {
	n = unwrap(n)
	if n == nil {
		return n
	}
	switch n.Kind {
	case ast.KindPropertyAccessExpression:
		return n.AsPropertyAccessExpression().Name()
	case ast.KindElementAccessExpression:
		return n.AsElementAccessExpression().ArgumentExpression
	default:
		return n
	}
}

func isAssignmentTarget(n *ast.Node) bool {
	for n != nil && n.Parent != nil {
		parent := n.Parent
		switch parent.Kind {
		case ast.KindPropertyAccessExpression:
			if parent.AsPropertyAccessExpression().Expression == n {
				n = parent
				continue
			}
		case ast.KindElementAccessExpression:
			if parent.AsElementAccessExpression().Expression == n {
				n = parent
				continue
			}
		case ast.KindParenthesizedExpression, ast.KindAsExpression, ast.KindSatisfiesExpression, ast.KindNonNullExpression, ast.KindTypeAssertionExpression:
			n = parent
			continue
		case ast.KindBinaryExpression:
			binary := parent.AsBinaryExpression()
			return binary.OperatorToken != nil && ast.IsAssignmentOperator(binary.OperatorToken.Kind) && binary.Left == n
		}
		return false
	}
	return false
}

type unionCheckKey struct {
	source       *ast.Node
	remainingLen int
}

func isDeclared(m map[string]propType, names []string) bool {
	return isDeclaredVisited(m, names, nil)
}

func isDeclaredVisited(m map[string]propType, names []string, visited map[unionCheckKey]struct{}) bool {
	if len(names) == 0 {
		return true
	}
	p, ok := m[names[0]]
	if !ok {
		p, ok = m["__ANY_KEY__"]
	}
	if !ok {
		return names[0] == "__COMPUTED_PROP__"
	}
	return propTypeDeclares(p, names[1:], visited)
}

func propTypeDeclares(p propType, remaining []string, visited map[unionCheckKey]struct{}) bool {
	if p.invalid {
		return false
	}
	if len(remaining) == 0 || p.any || p.open {
		return true
	}
	if len(p.union) > 0 {
		if p.unionSource != nil {
			key := unionCheckKey{source: p.unionSource, remainingLen: len(remaining)}
			if visited != nil {
				if _, seen := visited[key]; seen {
					return false
				}
			} else {
				visited = make(map[unionCheckKey]struct{}, 4)
			}
			visited[key] = struct{}{}
		}
		for _, candidate := range p.union {
			if propTypeDeclares(candidate, remaining, visited) {
				return true
			}
		}
	}
	if p.children == nil {
		return false
	}
	return isDeclaredVisited(p.children, remaining, visited)
}

func reportName(names []string) string {
	return strings.ReplaceAll(strings.Join(names, "."), ".__COMPUTED_PROP__", "[]")
}

func isObjectPrototypeProperty(name string) bool {
	switch name {
	case "__defineGetter__", "__defineSetter__", "hasOwnProperty", "__lookupGetter__", "__lookupSetter__",
		"isPrototypeOf", "propertyIsEnumerable", "toString", "valueOf", "__proto__", "toLocaleString", "constructor":
		return true
	}
	return false
}

var PropTypesRule = rule.Rule{
	Name: "react/prop-types", Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, raw []any) rule.RuleListeners {
		o := getOptions(ctx, raw)
		pragma := reactutil.GetReactPragmaFromContext(ctx)
		scopes := scopeAnalysis.For(ctx)
		createClass := reactutil.GetReactCreateClass(ctx.Settings)
		checkAsyncSafe := !reactutil.ReactVersionLessThan(ctx.Settings, 16, 3, 0)
		wrappers := reactutil.GetComponentWrapperFunctions(ctx.Settings, pragma)
		propWrappers := reactutil.GetPropWrapperFunctions(ctx.Settings)
		resolveSymbol := func(identifier *ast.Node) *ast.Symbol {
			if identifier == nil || identifier.Kind != ast.KindIdentifier {
				return nil
			}
			if ctx.Refs != nil {
				return ctx.Refs.Resolve(identifier)
			}
			return utils.GetReferenceSymbol(identifier, ctx.TypeChecker)
		}
		resolveInitializer := func(identifier *ast.Node) (*ast.Node, bool) {
			if symbol := resolveSymbol(identifier); symbol != nil {
				declaration := symbol.ValueDeclaration()
				if declaration == nil && len(symbol.Declarations()) > 0 {
					declaration = symbol.Declarations()[0]
				}
				if declaration != nil && declaration.Kind == ast.KindVariableDeclaration {
					return declaration.AsVariableDeclaration().Initializer, true
				}
			}
			initializer := reactutil.ResolveIdentifierInitializer(identifier, ctx.TypeChecker, scopes)
			return initializer, initializer != nil
		}
		var typeAliases map[string][]*ast.Node
		var typeAliasesBySymbol map[*ast.Symbol]*ast.Node
		var comps []*component
		var byNode map[*ast.Node]*component
		var byComponentKey map[componentKey]*component
		var aliases map[*ast.Symbol]propAlias
		var declarationEvents []componentDeclarationEvent
		vCache := validatorCache{}
		queueDeclaration := func(source *ast.Node, c *component, declaration propDeclaration, replaceOpacity, final bool) {
			if source != nil && c != nil {
				declarationEvents = append(declarationEvents, componentDeclarationEvent{
					source: source, component: c, declaration: declaration, replaceOpacity: replaceOpacity, final: final,
				})
			}
		}
		queueRuntimeDeclaration := func(source *ast.Node, c *component, expression *ast.Node) {
			declaration, ok := declared(expression, o.customValidators, propWrappers, resolveInitializer, vCache)
			if !ok {
				declaration = opaqueDeclaration()
			}
			queueDeclaration(source, c, declaration, false, false)
		}
		registerComponent := func(c *component, name string) {
			if name == "" {
				return
			}
			if byComponentKey == nil {
				byComponentKey = map[componentKey]*component{}
			}
			if c.binding != nil {
				byComponentKey[componentKey{name: name, binding: c.binding}] = c
			} else {
				byComponentKey[componentKey{name: name, scope: reactutil.ComponentScope(c.node)}] = c
			}
		}
		lookupComponent := func(root *ast.Node, name string) *component {
			if root == nil || root.Kind != ast.KindIdentifier || len(byComponentKey) == 0 {
				return nil
			}
			if symbol := resolveSymbol(root); symbol != nil {
				return byComponentKey[componentKey{name: name, binding: symbol}]
			}
			return byComponentKey[componentKey{name: name, scope: reactutil.ComponentScope(root)}]
		}
		var propTypeAssignments []*ast.Node
		queuePropTypeAssignment := func(assignment *ast.Node) {
			binary := assignment.AsBinaryExpression()
			root, names, ok := reactutil.PropAssignmentNames(binary.Left)
			if !ok || root == nil || root.Kind != ast.KindIdentifier {
				return
			}
			propTypesIndex := slices.Index(names, "propTypes")
			if propTypesIndex < 0 {
				return
			}
			componentParts := append([]string{root.AsIdentifier().Text}, names[:propTypesIndex]...)
			componentName := strings.Join(componentParts, ".")
			c := lookupComponent(root, componentName)
			if c == nil {
				return
			}
			propNames := names[propTypesIndex+1:]
			if len(propNames) == 0 {
				queueRuntimeDeclaration(assignment, c, binary.Right)
			} else {
				declarationEvents = append(declarationEvents, componentDeclarationEvent{
					source: assignment, component: c, propNames: propNames,
					validator: validatorType(binary.Right, o.customValidators, resolveInitializer, vCache),
				})
			}
		}
		newComponent := func(node *ast.Node) *component {
			if byNode == nil {
				byNode = map[*ast.Node]*component{}
			}
			if aliases == nil {
				aliases = map[*ast.Symbol]propAlias{}
			}
			c := &component{node: node, declared: map[string]propType{}}
			comps = append(comps, c)
			byNode[node] = c
			c.binding = reactutil.ComponentBinding(node, resolveSymbol)
			if name := strings.Join(reactutil.ComponentTarget(node), "."); name != "" {
				registerComponent(c, name)
			}
			if node.Kind == ast.KindFunctionExpression || node.Kind == ast.KindClassExpression {
				if name := node.Name(); name != nil && name.Kind == ast.KindIdentifier {
					if symbol := utils.BindingNameSymbol(name); symbol != nil {
						if byComponentKey == nil {
							byComponentKey = map[componentKey]*component{}
						}
						innerName := name.AsIdentifier().Text
						byComponentKey[componentKey{name: innerName, binding: symbol}] = c
						// Keep the historical text fallback for an unresolved reference to
						// an expression's inner name, but constrain it to the declaration
						// scope so unrelated blocks cannot claim the declaration.
						byComponentKey[componentKey{name: innerName, scope: reactutil.ComponentScope(node)}] = c
					}
				}
			}
			return c
		}
		findUsageComponent := func(node *ast.Node) *component {
			if len(comps) == 0 {
				return nil
			}
			return usageComponent(node, byNode, pragma, createClass)
		}
		visitTypeDeclaration := func(n *ast.Node) {
			if typeAliases == nil {
				typeAliases = map[string][]*ast.Node{}
				typeAliasesBySymbol = map[*ast.Symbol]*ast.Node{}
			}
			collectComponentTypeDeclaration(n, typeAliases, typeAliasesBySymbol)
		}
		visitClass := func(n *ast.Node) {
			if reactutil.ExtendsReactComponent(n, pragma) || extendsComponent(n) {
				c := newComponent(n)
				propsType := reactutil.ClassPropsType(n)
				if propsType != nil {
					declarationEvents = append(declarationEvents, componentDeclarationEvent{
						source: propsType, typeNode: propsType, component: c,
						final: n.Kind == ast.KindClassExpression,
					})
				}
			}
		}
		visitFunctionLike := func(n *ast.Node) {
			isAccessor := n.Kind == ast.KindGetAccessor || n.Kind == ast.KindSetAccessor
			if !isAccessor && !isGeneratorFunction(n) && reactutil.IsStatelessReactComponentWithWrappers(n, pragma, ctx.TypeChecker, wrappers, scopes) {
				c := newComponent(n)
				ps := n.Parameters()
				if len(ps) > 0 && ps[0].Kind == ast.KindParameter {
					parameter := ps[0].AsParameterDeclaration()
					name := parameter.Name()
					if name != nil && name.Kind == ast.KindObjectBindingPattern {
						addDestructured(findUsageComponent(name), name, nil, aliases, true)
					}
					propsType, isForwardRef, typedForwardRef := reactutil.FunctionComponentTypeDetails(n, resolveSymbol)
					if typedForwardRef {
						if propsType == nil {
							queueDeclaration(n, c, concreteDeclaration(map[string]propType{}), true, false)
						} else {
							declarationEvents = append(declarationEvents, componentDeclarationEvent{
								source: n, typeNode: propsType, component: c,
								declaration: propDeclaration{opaque: true},
							})
						}
					} else if parameter.Type != nil {
						propsType := parameter.Type.AsNode()
						declarationEvents = append(declarationEvents, componentDeclarationEvent{
							source: propsType, typeNode: propsType, component: c,
						})
					} else if !isForwardRef {
						componentType := reactutil.ComponentTypeAnnotation(n)
						if reactutil.ReactFunctionComponentArgument(componentType, resolveSymbol) != nil {
							declarationEvents = append(declarationEvents, componentDeclarationEvent{
								source: componentType, typeNode: componentType, component: c,
							})
						}
					}
				}
			}
			if c := findUsageComponent(n); c != nil {
				params := reactutil.FunctionParameters(n)
				if len(params) > 0 && params[0] != nil && params[0].Kind == ast.KindParameter {
					if pattern := params[0].AsParameterDeclaration().Name(); pattern != nil && pattern.Kind == ast.KindObjectBindingPattern && isLifecycleFunction(n, checkAsyncSafe) {
						addDestructured(c, pattern, nil, aliases, true)
					}
				}
				// The second parameter of the first callback passed to any
				// `.setState` member is the current props object upstream.
				if len(params) >= 2 && params[1] != nil && params[1].Kind == ast.KindParameter && isSetStateCallback(n) {
					if pattern := params[1].AsParameterDeclaration().Name(); pattern != nil && pattern.Kind == ast.KindObjectBindingPattern {
						addDestructured(c, pattern, nil, aliases, true)
					}
				}
			}
			if n.Kind == ast.KindGetAccessor && len(byNode) > 0 {
				ga := n.AsGetAccessorDeclaration()
				if ast.HasSyntacticModifier(n, ast.ModifierFlagsStatic) && reactutil.StaticPropertyName(ga.Name()) == "propTypes" {
					if c := componentFor(n.Parent, byNode); c != nil {
						if expression, found := reactutil.LastDirectReturnedExpression(ga.Body); found {
							queueRuntimeDeclaration(n, c, expression)
						}
					}
				}
			}
		}
		visitMemberAccess := func(n *ast.Node) {
			if len(comps) == 0 || isAssignmentTarget(n) {
				return
			}
			root, names, ok := reactutil.PropMemberNames(n)
			if !ok || root == nil || len(names) == 0 {
				return
			}
			c := findUsageComponent(n)
			if path, ok := propsPath(root, names, c, aliases, resolveSymbol, checkAsyncSafe); ok {
				// The dynamic element itself is not a prop use; a surrounding
				// static member still retains the full path for declaration-time
				// computed-key handling.
				if n.Kind == ast.KindElementAccessExpression && len(path) > 0 && path[len(path)-1] == "__COMPUTED_PROP__" {
					return
				}
				appendUse(c, memberReportNode(n), path)
			}
		}

		return rule.RuleListeners{
			ast.KindTypeAliasDeclaration: visitTypeDeclaration,
			ast.KindInterfaceDeclaration: visitTypeDeclaration,
			ast.KindClassDeclaration:     visitClass,
			ast.KindClassExpression:      visitClass,
			ast.KindObjectLiteralExpression: func(n *ast.Node) {
				if reactutil.IsCreateReactClassObjectArg(n, pragma, createClass) {
					newComponent(n)
				}
			},
			ast.KindFunctionDeclaration: visitFunctionLike,
			ast.KindFunctionExpression:  visitFunctionLike,
			ast.KindArrowFunction:       visitFunctionLike,
			ast.KindMethodDeclaration:   visitFunctionLike,
			ast.KindConstructor:         visitFunctionLike,
			ast.KindGetAccessor:         visitFunctionLike,
			ast.KindSetAccessor:         visitFunctionLike,
			ast.KindPropertyAssignment: func(n *ast.Node) {
				if len(byNode) == 0 {
					return
				}
				pa := n.AsPropertyAssignment()
				if reactutil.StaticPropertyName(pa.Name()) == "propTypes" {
					if c := componentFor(n.Parent, byNode); c != nil {
						queueRuntimeDeclaration(n, c, pa.Initializer)
					}
				}
			},
			ast.KindPropertyDeclaration: func(n *ast.Node) {
				if len(byNode) == 0 {
					return
				}
				pd := n.AsPropertyDeclaration()
				if reactutil.StaticPropertyName(pd.Name()) == "props" && !ast.HasSyntacticModifier(n, ast.ModifierFlagsStatic) {
					if c := componentFor(n.Parent, byNode); c != nil && pd.Type != nil {
						propsType := pd.Type.AsNode()
						declarationEvents = append(declarationEvents, componentDeclarationEvent{
							source: propsType, typeNode: propsType, component: c,
						})
					}
				}
				if reactutil.StaticPropertyName(pd.Name()) == "propTypes" {
					if c := componentFor(n.Parent, byNode); c != nil {
						queueRuntimeDeclaration(n, c, pd.Initializer)
					}
				}
			},
			ast.KindVariableDeclaration: func(n *ast.Node) {
				if len(comps) == 0 {
					return
				}
				vd := n.AsVariableDeclaration()
				if vd.Name() == nil {
					return
				}
				if root, names, ok := reactutil.PropMemberNames(vd.Initializer); ok && root != nil {
					if c := findUsageComponent(n); c != nil {
						if root.Kind == ast.KindThisKeyword && len(names) == 0 && vd.Name().Kind == ast.KindObjectBindingPattern {
							addThisPropsDestructured(c, vd.Name(), aliases)
						}
						handledLifecycleDestructuring := false
						if crossesNonReactClass(n, c) && len(names) == 0 && vd.Name().Kind == ast.KindObjectBindingPattern && root.Kind == ast.KindIdentifier && commonPropsName(root.AsIdentifier().Text) && isInsideLifecycle(root, c, checkAsyncSafe) {
							addDestructured(c, vd.Name(), nil, aliases, true)
							handledLifecycleDestructuring = true
						}
						if path, ok := propsPath(root, names, c, aliases, resolveSymbol, checkAsyncSafe); ok && !handledLifecycleDestructuring {
							switch vd.Name().Kind {
							case ast.KindObjectBindingPattern:
								addDestructured(c, vd.Name(), path, aliases, true)
							case ast.KindIdentifier:
								if len(path) > 0 || componentUsesClassProps(c) {
									if symbol := utils.BindingNameSymbol(vd.Name()); symbol != nil {
										crossClassSafe := len(names) > 0
										aliases[symbol] = propAlias{path: path, crossClassSafe: crossClassSafe}
									}
								}
							}
						}
					}
				}
			},
			ast.KindBinaryExpression: func(n *ast.Node) {
				b := n.AsBinaryExpression()
				left := unwrap(b.Left)
				if b.OperatorToken != nil && b.OperatorToken.Kind == ast.KindEqualsToken && left != nil && (left.Kind == ast.KindPropertyAccessExpression || left.Kind == ast.KindElementAccessExpression) {
					root, names, ok := reactutil.PropAssignmentNames(b.Left)
					if ok && root != nil && root.Kind == ast.KindIdentifier {
						propTypesIndex := slices.Index(names, "propTypes")
						if propTypesIndex < 0 {
							return
						}
						propTypeAssignments = append(propTypeAssignments, n)
					}
				}
			},
			ast.KindPropertyAccessExpression: visitMemberAccess,
			ast.KindElementAccessExpression:  visitMemberAccess,
			ast.KindEndOfFile: func(_ *ast.Node) {
				if len(comps) == 0 {
					return
				}
				// Resolve component types only after the linter walk has collected all
				// declarations. This preserves support for declarations after components
				// without a second full-file traversal.
				resolvedEvents := declarationEvents[:0]
				for _, event := range declarationEvents {
					if event.typeNode != nil {
						declaration, ok := resolveDeclaredType(event.typeNode, typeAliases, typeAliasesBySymbol, resolveInitializer, vCache)
						if !ok {
							if !event.declaration.opaque {
								continue
							}
							declaration = opaqueDeclaration()
						}
						event.declaration = declaration
						event.typeNode = nil
						event.replaceOpacity = true
					}
					resolvedEvents = append(resolvedEvents, event)
				}
				declarationEvents = resolvedEvents
				// Components and their bindings are now complete, so every assignment can
				// be associated exactly once, including assignments before a declaration.
				for _, assignmentNode := range propTypeAssignments {
					queuePropTypeAssignment(assignmentNode)
				}
				slices.SortStableFunc(declarationEvents, func(a, b componentDeclarationEvent) int {
					if a.final != b.final {
						if a.final {
							return 1
						}
						return -1
					}
					return a.source.Pos() - b.source.Pos()
				})
				for _, event := range declarationEvents {
					if len(event.propNames) > 0 {
						if !setDeclaredExisting(event.component.declared, event.propNames, event.validator) {
							// A nested propTypes assignment would itself fail at runtime when
							// its parent validator has not been declared. Upstream abandons
							// validation for the component rather than inventing that path.
							event.component.ignoreValidation = true
						}
					} else {
						applyDeclared(event.component, event.declaration, event.replaceOpacity)
					}
					event.component.declaredBlock = true
				}
				isDeclaredInComponentChain := func(c *component, names []string) bool {
					for current := c.node; current != nil; current = current.Parent {
						if owner := byNode[current]; owner != nil && isDeclared(owner.declared, names) {
							return true
						}
					}
					return false
				}
				for _, c := range comps {
					if len(c.used) == 0 || c.ignoreValidation || !c.declaredBlock && o.skipUndeclared {
						continue
					}
					slices.SortFunc(c.used, func(a, b use) int {
						if position := a.node.Pos() - b.node.Pos(); position != 0 {
							return position
						}
						return len(a.names) - len(b.names)
					})
					for _, u := range c.used {
						name := u.names[0]
						if isObjectPrototypeProperty(u.names[len(u.names)-1]) || slices.Contains(o.ignore, name) {
							continue
						}
						if !isDeclaredInComponentChain(c, u.names) {
							displayName := reportName(u.names)
							ctx.ReportNode(u.node, rule.RuleMessage{Id: "missingPropType", Description: fmt.Sprintf("'%s' is missing in props validation", displayName), Data: map[string]string{"name": displayName}})
						}
					}
				}
			},
		}
	},
}
