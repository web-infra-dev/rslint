package no_restricted_syntax

import (
	"maps"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/languages/js/estree"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// A selector can match only if its positive requirements occur somewhere
// in the file. Keep AND/OR structure intact so alternatives never borrow
// each other's names or need expansion into a product of clauses. ESTree
// still decides actual matches, order and locations.
type fileTriggers struct {
	kinds map[ast.Kind]*condition
	names map[string]*condition
	root  *condition
	slots int
}

// Indexes used only while compiling a configuration. The published plan
// retains the connected conditions, without either construction index.
type triggerCompiler struct {
	*fileTriggers
	byType map[estree.TypeID]*condition
	pairs  map[[2]*condition]*condition
}

// A nil condition is always satisfied. An impossible branch has no
// native representation, for example a JSDoc-only ESTree type.
var impossible = &condition{}

type condition struct {
	slot            int
	required        int
	inputs, parents []*condition
}

func (p *triggerCompiler) both(a, b *condition) *condition {
	if a == impossible || b == impossible {
		return impossible
	}
	if a == nil || a == b {
		return b
	}
	if b == nil {
		return a
	}
	// Share nested requirements such as CallExpression AND client.
	// Factoring alternatives can now compare entire prefixes by identity.
	key := [2]*condition{a, b}
	if c := p.pairs[key]; c != nil {
		return c
	}
	c := &condition{required: 2, inputs: []*condition{a, b}}
	p.pairs[key] = c
	return c
}

// Factor common requirements before wiring listeners. With many banned
// callee names, seeing a call then wakes just one OR of name alternatives.
func (p *triggerCompiler) anyOf(children []*condition) *condition {
	if len(children) < 2 {
		return oneOf(children)
	}
	alternatives := make(map[*condition]bool, len(children))
	for _, c := range children {
		if c == nil {
			return nil
		}
		if c != impossible {
			alternatives[c] = true
		}
	}

	// Factor shared prefixes and then shared suffixes. A separate
	// selector in the same rule must not prevent either kind of sharing.
	var inputs []*condition
	prefixes := make(map[*condition][]*condition)
	for c := range alternatives {
		if c.required != 2 {
			inputs = append(inputs, c)
			continue
		}
		left, right := c.inputs[0], c.inputs[1]
		// A OR (A AND B) needs only the listener for A.
		if !alternatives[left] && !alternatives[right] {
			prefixes[left] = append(prefixes[left], right)
		}
	}
	suffixes := make(map[*condition][]*condition)
	for left, group := range prefixes {
		right := p.anyOf(group)
		suffixes[right] = append(suffixes[right], left)
	}
	for right, group := range suffixes {
		inputs = append(inputs, p.both(p.anyOf(group), right))
	}
	return oneOf(inputs)
}

func oneOf(children []*condition) *condition {
	switch len(children) {
	case 0:
		return impossible
	case 1:
		return children[0]
	}
	return &condition{required: 1, inputs: children}
}

// Simplification can discard a whole alternative. Only publish the
// leaves that feed the final condition to the file's listener map.
func (p *fileTriggers) bind(root *condition) {
	if root == nil {
		*p = fileTriggers{}
		return
	}
	p.root = root
	p.connect(root, nil)
	unused := func(c *condition) bool { return c != root && len(c.parents) == 0 }
	maps.DeleteFunc(p.names, func(_ string, c *condition) bool { return unused(c) })
	maps.DeleteFunc(p.kinds, func(_ ast.Kind, c *condition) bool { return unused(c) })
}

// A leaf with one OR parent needs no counter. Deduplicate shared
// leaves too, so a common kind cannot wake every parent repeatedly.
func (p *fileTriggers) connect(c *condition, parent *condition) {
	if parent != nil {
		c.parents = append(c.parents, parent)
	}
	if c.slot != 0 {
		return
	}
	if parent == nil || parent.required > 1 || len(c.inputs) > 0 || len(c.parents) > 1 {
		p.slots++
		c.slot = p.slots
	}
	for _, child := range c.inputs {
		p.connect(child, c)
	}
	c.inputs = nil
}

func (p *triggerCompiler) alternatives(selectors []selector, targets *typeSet) *condition {
	children := make([]*condition, 0, len(selectors))
	for _, sel := range selectors {
		children = append(children, p.compile(sel, targets))
	}
	return p.anyOf(children)
}

func (p *triggerCompiler) compile(sel selector, targets *typeSet) *condition {
	switch v := sel.(type) {
	case subjectSelector:
		return p.compile(v.Inner, targets)
	case identifierSelector:
		// Match the case-insensitive selector here. candidateTypes already
		// accounts for ESLint's case-sensitive listener registration.
		if v.Wildcard {
			return nil
		}
		if v.TypeID == estree.UnknownType {
			return impossible
		}
		if targets != nil && !targets.all {
			if _, ok := targets.types[v.TypeID]; !ok {
				return impossible
			}
		}
		if trigger, ok := p.byType[v.TypeID]; ok {
			return trigger
		}
		kinds, known := estree.TriggerKinds(v.TypeID)
		if !known {
			return nil
		}
		children := make([]*condition, 0, len(kinds))
		for _, k := range kinds {
			if p.kinds[k] == nil {
				p.kinds[k] = &condition{required: 1}
			}
			children = append(children, p.kinds[k])
		}
		trigger := oneOf(children)
		p.byType[v.TypeID] = trigger
		return trigger
	case compoundSelector:
		return p.both(p.compile(v.Left, targets), p.compile(v.Right, targets))
	case combinatorSelector:
		// Only the matched endpoint is constrained by the listener set.
		if hasReverseSiblingSubject(v) {
			targets = nil
		}
		return p.both(p.compile(v.Left, nil), p.compile(v.Right, targets))
	case classSelector:
		return p.compile(v.Inner, targets)
	case relativeSelector:
		return p.compile(v.Inner, targets)
	case attrSelector:
		inner := p.compile(v.Inner, targets)
		name, ok := extractAttrRequiredIdent(v)
		if !ok {
			return inner
		}
		if p.names[name] == nil {
			p.names[name] = &condition{required: 1}
		}
		return p.both(inner, p.names[name])
	case combinedPseudo:
		return p.both(p.compile(v.Inner, targets), p.compile(v.Pseudo, targets))
	case pseudoSelector:
		switch v.Name {
		case "has":
			return p.alternatives(v.Args, nil)
		case "is", "matches":
			return p.alternatives(v.Args, targets)
		}
	case unionSelector:
		return p.alternatives(v.Selectors, targets)
	}
	return nil
}

func (c *condition) observe(counts []int) {
	if c == nil {
		return
	}
	if c.slot != 0 {
		if counts[c.slot] == c.required {
			return
		}
		counts[c.slot]++
		if counts[c.slot] < c.required {
			return
		}
	}
	for _, parent := range c.parents {
		parent.observe(counts)
	}
}

// The target types determine when diagnostics are emitted relative to
// other rules at the same offset. Filtering must not move that event to a
// later identifier, nor defer a selector without a native trigger.
func (plan *rulePlan) listeners(sf *ast.SourceFile, evaluate func()) rule.RuleListeners {
	if plan.empty {
		return nil
	}
	if plan.triggerKinds == nil {
		if plan.triggers.mayMatch(sf, nil) {
			evaluate()
		}
		return nil
	}

	// Test all selectors together once, at the first candidate.
	listeners := make(rule.RuleListeners, len(plan.triggerKinds))
	listen := func(n *ast.Node) {
		if evaluate == nil {
			return
		}
		if plan.triggers.mayMatch(sf, n) {
			evaluate()
		}
		evaluate = nil
	}
	for kind := range plan.triggerKinds {
		listeners[kind] = listen
	}
	return listeners
}

// Stop as soon as any alternative is satisfied. Names are read from
// cooked identifier tokens, never from source text or string literals.
func (p *fileTriggers) mayMatch(sf *ast.SourceFile, trigger *ast.Node) bool {
	if p.root == nil || trigger != nil && p.kinds[trigger.Kind] == p.root {
		return true
	}
	var counts []int
	observe := func(n *ast.Node) bool {
		kind := p.kinds[n.Kind]
		var name *condition
		switch n.Kind {
		case ast.KindIdentifier:
			name = p.names[n.AsIdentifier().Text]
		case ast.KindPrivateIdentifier:
			name = p.names[strings.TrimPrefix(n.AsPrivateIdentifier().Text, "#")]
		}
		if kind == nil && name == nil {
			return false
		}
		if counts == nil {
			counts = make([]int, p.slots+1)
		}
		kind.observe(counts)
		name.observe(counts)
		return counts[p.root.slot] == p.root.required
	}
	// A listener may itself satisfy an entire alternative. Check it
	// before walking the prefix of a file with a late first candidate.
	if trigger != nil && observe(trigger) {
		return true
	}
	var visit ast.Visitor
	visit = func(n *ast.Node) bool {
		if expression := utils.JSDocTypeCastExpression(n); expression != nil {
			return visit(expression)
		}
		if utils.IsJSDocCommentSyntax(n) {
			return false
		}
		return observe(n) || n.ForEachChild(visit)
	}
	return sf.ForEachChild(visit)
}

func extractAttrRequiredIdent(a attrSelector) (string, bool) {
	if a.Op != attrEqual || len(a.Path) == 0 {
		return "", false
	}
	last := a.Path[len(a.Path)-1]
	if last.special != pathNormal || last.index != -1 || last.raw != "name" {
		return "", false
	}
	expected, ok := exactStringValue(a.Value)
	// esquery also compares the stringified values of missing fields,
	// nulls and node objects, none of which require a source identifier.
	if !ok || expected == "undefined" || expected == "null" || expected == "[object Object]" {
		return "", false
	}
	return expected, estree.RequiresIdentifier(expected)
}
