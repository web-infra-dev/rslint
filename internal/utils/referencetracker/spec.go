package referencetracker

import (
	"maps"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// EventKind identifies the reference events a TraceSpec subscribes to and emits.
// Mutation/write tracking remains on Tracker.TrackGlobalWrites.
type EventKind uint8

const (
	EventRead EventKind = 1 << iota
	EventCall
	EventConstruct
)

// Event describes one matched reference emitted during a TraceSpec traversal.
type Event[T any] struct {
	Kind  EventKind
	Node  *ast.Node
	Value T
	// Path holds the property-path segments traversed from the entry root.
	// Its backing array is reused across events; copy it if retaining it.
	Path []string
}

// TraceSpec is an immutable, goroutine-safe descriptor node for reference
// tracking. Rules with large static API tables build a TraceSpec graph once
// (for example at package init) and share it concurrently across files by
// binding it to a per-file SpecTracker.
//
// After construction, TraceSpec and its Properties maps must not be mutated.
// Cyclic property graphs (such as self-referential module namespaces) are safe
// to traverse because AST depth is finite and alias cycles are broken per
// variable binding.
type TraceSpec[T any] struct {
	Properties map[string]*TraceSpec[T]
	Events     EventKind
	Value      T
	// Transparent omits this node's incoming property key from Event.Path
	// (for example, a global-object root or a synthetic ESM namespace "default"
	// alias pointing back to the module export).
	Transparent bool
}

func (spec *TraceSpec[T]) followsValue() bool {
	return spec != nil && (spec.Events&(EventCall|EventConstruct) != 0 || len(spec.Properties) != 0)
}

// GlobalTraceSpec is an immutable, pre-sorted global root table compiled once
// from a map of global names to TraceSpec nodes and shared across files.
type GlobalTraceSpec[T any] struct {
	root       TraceSpec[T]
	names      []string
	preloadSet *NameSet
}

// NewGlobalTraceSpec compiles globals into an immutable GlobalTraceSpec with
// pre-sorted traversal and preload order. The input map is copied so later
// edits by the caller cannot race with concurrent traversals.
func NewGlobalTraceSpec[T any](globals map[string]*TraceSpec[T]) *GlobalTraceSpec[T] {
	if len(globals) == 0 {
		return &GlobalTraceSpec[T]{}
	}
	cloned := make(map[string]*TraceSpec[T], len(globals))
	for name, spec := range globals {
		if name != "" && spec != nil {
			cloned[name] = spec
		}
	}
	if len(cloned) == 0 {
		return &GlobalTraceSpec[T]{}
	}
	names := slices.Sorted(maps.Keys(cloned))
	preload := make([]string, 0, len(names)+len(GlobalObjectNames))
	preload = append(preload, names...)
	preload = append(preload, GlobalObjectNames[:]...)
	return &GlobalTraceSpec[T]{
		root:       TraceSpec[T]{Properties: cloned, Transparent: true},
		names:      names,
		preloadSet: NewNameSet(preload...),
	}
}

type pathEdge struct {
	parent uint32
	name   string
}

type specStateKey[T any] struct {
	spec   *TraceSpec[T]
	pathID uint32
}

// SpecTracker traverses immutable TraceSpec graphs using a file-scoped Tracker
// and delivers matched events to a single per-file callback. A SpecTracker is
// private to one file/rule run and must not be shared across goroutines, while
// the TraceSpec graphs it reads are read-only and safe to share concurrently.
type SpecTracker[T any] struct {
	tracker    *Tracker
	onEvent    func(Event[T])
	ignoreCall func(*ast.Node, T) bool
	aliasState aliasTracker[*TraceSpec[T]]
	limiter    callLimiter[specStateKey[T]]
	path       []string
	pathBuf    [8]string
	pathIDs    map[pathEdge]uint32
}

// NewSpecTracker creates a per-file spec runner backed by tracker.
func NewSpecTracker[T any](tracker *Tracker, onEvent func(Event[T])) *SpecTracker[T] {
	st := &SpecTracker[T]{
		tracker: tracker,
		onEvent: onEvent,
	}
	st.path = st.pathBuf[:0]
	return st
}

// SetIgnoreCall configures a predicate that excludes calls before they become
// ordered events or count toward the underlying tracker's call limit. Changing
// the predicate clears cached alias-walk memoization so previously ignored
// aliases are re-evaluated under the new filter.
func (st *SpecTracker[T]) SetIgnoreCall(ignore func(*ast.Node, T) bool) {
	if st != nil {
		st.ignoreCall = ignore
		st.aliasState.clearMemo()
	}
}

func (st *SpecTracker[T]) currentPathID() uint32 {
	if len(st.path) == 0 {
		return 0
	}
	if st.pathIDs == nil {
		st.pathIDs = make(map[pathEdge]uint32)
	}
	var id uint32
	for _, seg := range st.path {
		edge := pathEdge{parent: id, name: seg}
		next, ok := st.pathIDs[edge]
		if !ok {
			next = uint32(len(st.pathIDs)) + 1
			st.pathIDs[edge] = next
		}
		id = next
	}
	return id
}

// beginPathFrame starts an empty path frame sliced from the tail of st.path's
// spare capacity. This isolates re-entrant traversals (e.g. TrackExpression
// called from inside onEvent) so they cannot clobber the outer frame's prefix
// while still reusing the inline pathBuf without heap allocation.
func (st *SpecTracker[T]) beginPathFrame() []string {
	saved := st.path
	st.path = st.path[len(st.path):len(st.path)]
	return saved
}

// TrackGlobals follows all unmodified configured globals in globals and their
// global-object properties.
func (st *SpecTracker[T]) TrackGlobals(globals *GlobalTraceSpec[T]) {
	if st == nil || st.tracker == nil || globals == nil || len(globals.names) == 0 {
		return
	}
	savedPath := st.beginPathFrame()
	defer func() { st.path = savedPath }()

	st.tracker.PreloadGlobalSet(globals.preloadSet)
	if !st.tracker.HasAnyIndexedCandidates() {
		return
	}
	for _, name := range globals.names {
		st.trackGlobal(name, globals.root.Properties[name])
	}
	for _, name := range GlobalObjectNames {
		st.trackGlobal(name, &globals.root)
	}
}

// TrackGlobal follows one unmodified configured global.
func (st *SpecTracker[T]) TrackGlobal(name string, spec *TraceSpec[T]) {
	if st == nil || st.tracker == nil || spec == nil {
		return
	}
	savedPath := st.beginPathFrame()
	defer func() { st.path = savedPath }()

	st.trackGlobal(name, spec)
}

func (st *SpecTracker[T]) trackGlobal(name string, spec *TraceSpec[T]) {
	if spec == nil || !st.tracker.ctx.Globals.Access(name).IsDeclared() {
		return
	}
	var first *ast.Node
	var rest []*ast.Node
	for _, reference := range st.tracker.names.refsForName(name) {
		if utils.IsWriteReference(reference) {
			if st.tracker.isGlobalReference(reference) {
				return
			}
			continue
		}
		if st.tracker.aliases == replacementAliases &&
			(reference.Flags&ast.NodeFlagsInWithStatement != 0 || st.tracker.blockCopies.Affects(reference, name)) {
			continue
		}
		if canIgnoreRef(reference, spec.Properties, spec.Events&EventRead != 0, spec.Events&EventCall != 0, spec.Events&EventConstruct != 0, false) {
			continue
		}
		if !st.tracker.isGlobalReference(reference) {
			continue
		}
		if first == nil {
			first = reference
		} else {
			rest = append(rest, reference)
		}
	}
	if first == nil {
		return
	}
	if !spec.Transparent {
		st.path = append(st.path, name)
		defer func() { st.path = st.path[:len(st.path)-1] }()
	}
	if spec.Events&EventRead != 0 {
		st.emit(EventRead, first, spec)
	}
	st.trackExpression(first, spec)
	for _, reference := range rest {
		if spec.Events&EventRead != 0 {
			st.emit(EventRead, reference, spec)
		}
		st.trackExpression(reference, spec)
	}
}

// TrackExpression follows a known value from an expression. Optional rootPath
// segments seed Event.Path for descendant events.
func (st *SpecTracker[T]) TrackExpression(node *ast.Node, spec *TraceSpec[T], rootPath ...string) {
	if st == nil || st.tracker == nil || node == nil || !spec.followsValue() {
		return
	}
	savedPath := st.beginPathFrame()
	if len(rootPath) > 0 {
		st.path = append(st.path, rootPath...)
	}
	defer func() { st.path = savedPath }()

	st.trackExpression(node, spec)
}

// TrackBinding follows a known value assigned to an identifier or pattern.
// Optional rootPath segments seed Event.Path for descendant events.
func (st *SpecTracker[T]) TrackBinding(node *ast.Node, spec *TraceSpec[T], rootPath ...string) {
	if st == nil || st.tracker == nil || node == nil || !spec.followsValue() {
		return
	}
	savedPath := st.beginPathFrame()
	if len(rootPath) > 0 {
		st.path = append(st.path, rootPath...)
	}
	defer func() { st.path = savedPath }()

	st.trackBinding(node, spec)
}

func (st *SpecTracker[T]) emit(kind EventKind, node *ast.Node, spec *TraceSpec[T]) {
	if st.onEvent == nil {
		return
	}
	st.aliasState.markProductive()
	st.onEvent(Event[T]{
		Kind:  kind,
		Node:  node,
		Value: spec.Value,
		Path:  st.path[:len(st.path):len(st.path)],
	})
}

func (st *SpecTracker[T]) invoke(node *ast.Node, spec *TraceSpec[T]) {
	kind := EventConstruct
	if ast.IsCallExpression(node) {
		kind = EventCall
	}
	if spec.Events&kind == 0 {
		return
	}
	if kind == EventCall && st.ignoreCall != nil && st.ignoreCall(node, spec.Value) {
		return
	}
	if st.tracker.callLimit != 0 && !st.limiter.allow(st.tracker.callLimit, node, specStateKey[T]{spec: spec, pathID: st.currentPathID()}) {
		st.aliasState.markLimitSuppressed()
		return
	}
	st.emit(kind, node, spec)
}

func (st *SpecTracker[T]) trackExpression(node *ast.Node, spec *TraceSpec[T]) {
	if node == nil || !spec.followsValue() {
		return
	}
	var ok bool
	node, ok = st.tracker.advancePassThrough(node)
	if !ok {
		return
	}
	parent := node.Parent
	if parent == nil {
		return
	}

	if object, property := utils.MemberExpressionParts(parent); object == node {
		if utils.IsInJsxTagName(parent) {
			return
		}
		if name, ok := st.tracker.resolveMemberPropertyName(parent, property); ok {
			if next := spec.Properties[name]; next != nil {
				if !next.Transparent {
					st.path = append(st.path, name)
				}
				if next.Events&EventRead != 0 {
					st.emit(EventRead, parent, next)
				}
				st.trackExpression(parent, next)
				if !next.Transparent {
					st.path = st.path[:len(st.path)-1]
				}
			}
		}
		return
	}

	switch parent.Kind {
	case ast.KindCallExpression, ast.KindNewExpression:
		if parent.Expression() == node {
			st.invoke(parent, spec)
		}
	case ast.KindBinaryExpression:
		if st.tracker.aliases != possibleAliases {
			return
		}
		binary := parent.AsBinaryExpression()
		if binary != nil && binary.Right == node && binary.OperatorToken != nil && ast.IsAssignmentOperator(binary.OperatorToken.Kind) {
			st.trackBinding(binary.Left, spec)
			if !utils.IsDefaultValueInDestructuringAssignment(parent) {
				st.trackExpression(parent, spec)
			}
		}
	case ast.KindVariableDeclaration, ast.KindParameter, ast.KindBindingElement:
		if st.tracker.aliases != possibleAliases && parent.Kind != ast.KindVariableDeclaration {
			return
		}
		if parent.Initializer() == node {
			st.trackBinding(parent.Name(), spec)
		}
	case ast.KindShorthandPropertyAssignment:
		if st.tracker.aliases != possibleAliases {
			return
		}
		property := parent.AsShorthandPropertyAssignment()
		if property.ObjectAssignmentInitializer == node {
			st.trackBinding(property.Name(), spec)
		}
	}
}

func (st *SpecTracker[T]) trackBinding(node *ast.Node, spec *TraceSpec[T]) {
	node = ast.SkipParentheses(node)
	if node == nil || !spec.followsValue() {
		return
	}
	switch node.Kind {
	case ast.KindIdentifier:
		st.trackIdentifier(node, spec)
	case ast.KindObjectBindingPattern, ast.KindObjectLiteralExpression:
		for _, element := range ast.GetElementsOfBindingOrAssignmentPattern(node) {
			target := ast.GetTargetOfBindingOrAssignmentElement(element)
			if ast.GetRestIndicatorOfBindingOrAssignmentElement(element) != nil {
				continue
			}
			propertyName := ast.TryGetPropertyNameOfBindingOrAssignmentElement(element)
			if propertyName == nil {
				continue
			}
			if name, ok := st.tracker.staticPropertyName(propertyName); ok {
				if next := spec.Properties[name]; next != nil {
					if !next.Transparent {
						st.path = append(st.path, name)
					}
					if next.Events&EventRead != 0 {
						st.emit(EventRead, element, next)
					}
					st.trackBinding(target, next)
					if !next.Transparent {
						st.path = st.path[:len(st.path)-1]
					}
				}
			}
		}
	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		if binary != nil && binary.OperatorToken != nil && binary.OperatorToken.Kind == ast.KindEqualsToken {
			st.trackBinding(binary.Left, spec)
		}
	}
}

func (st *SpecTracker[T]) trackIdentifier(identifier *ast.Node, spec *TraceSpec[T]) {
	key, ok := st.tracker.resolveBindingKey(identifier)
	if !ok || key == (variableKey{}) {
		return
	}
	var pathID func() uint32
	if st.tracker.callLimit != 0 {
		pathID = st.currentPathID
	}
	st.aliasState.trackVariable(
		key,
		spec,
		pathID,
		true,
		func() []*ast.Node { return st.tracker.references(key, identifier, nil) },
		func(reference *ast.Node) { st.trackExpression(reference, spec) },
	)
}
