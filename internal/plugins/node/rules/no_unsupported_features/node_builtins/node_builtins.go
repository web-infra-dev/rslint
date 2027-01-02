package node_builtins

import (
	"cmp"
	_ "embed"
	"maps"
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/node/nodeutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/npmsemver"
	"github.com/web-infra-dev/rslint/internal/utils/referencetracker"
)

//go:embed node_builtins.schema.json
var schemaJSON []byte

type builtinNode struct{ parent, text uint16 }
type builtinFeature struct {
	node, supported, experimental uint16
	kind                          uint8
}
type builtinAlias struct{ parent, text, target uint16 }

// Releases in the pinned table are sorted newest first by the generator.
var parsedBuiltinVersions = func() []npmsemver.Range {
	ranges := make([]npmsemver.Range, len(builtinVersions))
	for i, releases := range builtinVersions {
		if releases == "" {
			continue
		}
		versions := strings.Split(releases, ",")
		parsed, ok := npmsemver.Parse("^" + strings.Join(versions, " || ^") + " || >=" + versions[0])
		if !ok {
			panic("invalid node builtin version range: " + releases)
		}
		ranges[i] = parsed
	}
	return ranges
}()

var builtinVersionLabels = func() []string {
	labels := make([]string, len(builtinVersions))
	for i, releases := range builtinVersions {
		if releases != "" {
			labels[i] = versionLabel(releases)
		}
	}
	return labels
}()

// builtinNodeCanonicalNames stores the normalized (node:-stripped) dotted path
// for every node in the static tree, used to filter ignored APIs at compile time.
var (
	builtinNodeCanonicalNames     []string
	builtinNodeChildren           [][]uint16
	builtinCyclePrefixes          []string
	allNodeBuiltinGlobalPreFilter []string
	allNodeBuiltinModules         map[string]struct{}
)

func init() {
	rawPaths := make([]string, len(builtinNodes))
	rawPaths[2] = "import.meta"
	builtinNodeCanonicalNames = make([]string, len(builtinNodes))
	builtinNodeCanonicalNames[2] = "import.meta"
	builtinNodeChildren = make([][]uint16, len(builtinNodes))
	globalRoots := map[string]struct{}{
		"require": {},
		"process": {},
	}
	allNodeBuiltinModules = map[string]struct{}{}
	for i := 3; i < len(builtinNodes); i++ {
		node := builtinNodes[i]
		builtinNodeChildren[node.parent] = append(builtinNodeChildren[node.parent], uint16(i))
		parentPath := rawPaths[node.parent]
		text := builtinTexts[node.text]
		if parentPath == "" {
			rawPaths[i] = text
		} else {
			rawPaths[i] = parentPath + "." + text
		}
		builtinNodeCanonicalNames[i] = strings.TrimPrefix(rawPaths[i], "node:")
		switch node.parent {
		case 0:
			globalRoots[text] = struct{}{}
		case 1:
			allNodeBuiltinModules[text] = struct{}{}
		}
	}
	seenPrefixes := map[string]struct{}{}
	for _, alias := range builtinAliases {
		switch alias.parent {
		case 0:
			globalRoots[builtinTexts[alias.text]] = struct{}{}
		case 1:
			allNodeBuiltinModules[builtinTexts[alias.text]] = struct{}{}
		}
		prefix := builtinNodeCanonicalNames[alias.parent] + "." + builtinTexts[alias.text]
		if _, exists := seenPrefixes[prefix]; !exists {
			seenPrefixes[prefix] = struct{}{}
			builtinCyclePrefixes = append(builtinCyclePrefixes, prefix)
		}
	}
	for _, g := range referencetracker.GlobalObjectNames {
		delete(globalRoots, g)
	}
	allNodeBuiltinGlobalPreFilter = make([]string, 0, len(referencetracker.GlobalObjectNames)+len(globalRoots))
	allNodeBuiltinGlobalPreFilter = append(allNodeBuiltinGlobalPreFilter, referencetracker.GlobalObjectNames[:]...)
	allNodeBuiltinGlobalPreFilter = append(allNodeBuiltinGlobalPreFilter, slices.Sorted(maps.Keys(globalRoots))...)
}

func fileHasStaticNodeBuiltinImport(ctx rule.RuleContext) bool {
	for _, stmt := range ctx.SourceFile.Statements.Nodes {
		if stmt.Kind != ast.KindImportDeclaration && stmt.Kind != ast.KindExportDeclaration {
			continue
		}
		source := ast.GetExternalModuleName(stmt)
		if source != nil && source.Kind == ast.KindStringLiteral {
			if _, ok := allNodeBuiltinModules[source.Text()]; ok {
				return true
			}
		}
	}
	return false
}

type builtinAvail struct {
	id    string
	label string
	order int
}

type builtinSpecValue struct {
	read, call, construct builtinAvail
}

type compiledBuiltinSpecs struct {
	globals          *referencetracker.GlobalTraceSpec[*builtinSpecValue]
	globalPreFilter  []string
	modules          *nodeutil.ModuleTraceSpec[*builtinSpecValue]
	importMeta       *referencetracker.TraceSpec[*builtinSpecValue]
	deepCycleIgnores map[string]struct{}
}

func (c *compiledBuiltinSpecs) isEmpty() bool {
	return c.globals == nil && c.modules.IsEmpty() && c.importMeta == nil
}

type builtinSpecCacheKey struct {
	versionRaw        string
	allowExperimental bool
	ignoresKey        string
}

const maxCachedBuiltinSpecsPerGen = 64

var builtinSpecCache = utils.NewRotatingCache[builtinSpecCacheKey, *compiledBuiltinSpecs](maxCachedBuiltinSpecsPerGen)

func getCompiledBuiltinSpecs(version npmsemver.Range, allowExperimental bool, ignores []any) *compiledBuiltinSpecs {
	key := builtinSpecCacheKey{
		versionRaw:        version.Raw(),
		allowExperimental: allowExperimental,
		ignoresKey:        nodeutil.NormalizeIgnoreKey(ignores),
	}
	if cached, ok := builtinSpecCache.Get(key); ok {
		return cached
	}
	var ignored map[string]struct{}
	if key.ignoresKey != "" {
		ignored = nodeutil.IgnoreSet(ignores)
	}
	compiled := compileBuiltinSpecs(version, allowExperimental, ignored)
	key.versionRaw = strings.Clone(key.versionRaw)
	actual, _ := builtinSpecCache.LoadOrStore(key, compiled)
	return actual
}

func compileBuiltinSpecs(version npmsemver.Range, allowExperimental bool, ignored map[string]struct{}) *compiledBuiltinSpecs {
	supported := make([]bool, len(builtinVersions))
	for i := 1; i < len(builtinVersions); i++ {
		supported[i] = version.IsSubsetOfRange(parsedBuiltinVersions[i])
	}

	baseValues := make([]builtinSpecValue, len(builtinNodes))
	baseEvents := make([]referencetracker.EventKind, len(builtinNodes))
	for order, feature := range builtinFeatures {
		var avail builtinAvail
		if allowExperimental && feature.experimental != 0 {
			if !supported[feature.experimental] {
				avail = builtinAvail{
					id:    "not-experimental-till",
					label: builtinVersionLabels[feature.experimental],
					order: order,
				}
			}
		} else if feature.supported == 0 {
			avail = builtinAvail{
				id:    "not-supported-yet",
				order: order,
			}
		} else if !supported[feature.supported] {
			avail = builtinAvail{
				id:    "not-supported-till",
				label: builtinVersionLabels[feature.supported],
				order: order,
			}
		}
		idx := feature.node
		switch feature.kind {
		case 0:
			baseValues[idx].read = avail
			if avail.id != "" {
				baseEvents[idx] |= referencetracker.EventRead
			} else {
				baseEvents[idx] &^= referencetracker.EventRead
			}
		case 1:
			baseValues[idx].call = avail
			if avail.id != "" {
				baseEvents[idx] |= referencetracker.EventCall
			} else {
				baseEvents[idx] &^= referencetracker.EventCall
			}
		case 2:
			baseValues[idx].construct = avail
			if avail.id != "" {
				baseEvents[idx] |= referencetracker.EventConstruct
			} else {
				baseEvents[idx] &^= referencetracker.EventConstruct
			}
		}
	}

	values := baseValues
	events := baseEvents
	var deepCycleIgnores map[string]struct{}
	if len(ignored) > 0 {
		values = slices.Clone(baseValues)
		events = slices.Clone(baseEvents)
		for i := 3; i < len(builtinNodes); i++ {
			if events[i] != 0 {
				if _, skip := ignored[builtinNodeCanonicalNames[i]]; skip {
					events[i] = 0
					values[i] = builtinSpecValue{}
				}
			}
		}
		// Retain any ignore entries targeting depth >= 2 cyclic alias paths
		// (e.g. "module.Module.Module.createRequire") for exact runtime matching.
		for name := range ignored {
			for _, prefix := range builtinCyclePrefixes {
				if name == prefix || strings.HasPrefix(name, prefix+".") {
					if deepCycleIgnores == nil {
						deepCycleIgnores = make(map[string]struct{})
					}
					deepCycleIgnores[name] = struct{}{}
					break
				}
			}
		}
	}

	// Build unignored cyclic target subtrees when a depth-1 entry inside a
	// cyclic namespace is ignored (so e.g. ignoring "module.Module.createRequire"
	// suppresses depth-1 callbacks while preserving "module.Module.Module.createRequire").
	var aliasCycleSpecs map[builtinAlias]*referencetracker.TraceSpec[*builtinSpecValue]
	if len(ignored) > 0 {
		for _, alias := range builtinAliases {
			if subtreeHasFilteredEvent(alias.target, baseEvents, events) {
				if cycleSpec := buildUnignoredCycleSpec(alias, baseEvents, baseValues); cycleSpec != nil {
					if aliasCycleSpecs == nil {
						aliasCycleSpecs = make(map[builtinAlias]*referencetracker.TraceSpec[*builtinSpecValue])
					}
					aliasCycleSpecs[alias] = cycleSpec
				}
			}
		}
	}

	active := make([]bool, len(builtinNodes))
	for i := range active {
		active[i] = events[i] != 0
	}
	for alias := range aliasCycleSpecs {
		active[alias.parent] = true
	}
	for changed := true; changed; {
		changed = false
		for i := len(builtinNodes) - 1; i >= 3; i-- {
			if active[i] && !active[builtinNodes[i].parent] {
				active[builtinNodes[i].parent] = true
				changed = true
			}
		}
		for _, alias := range builtinAliases {
			if active[alias.target] && !active[alias.parent] {
				active[alias.parent] = true
				changed = true
			}
		}
	}

	eventCount := 0
	for i := range builtinNodes {
		if active[i] && events[i] != 0 {
			eventCount++
		}
	}
	// Copy only active event values into a compact slice so the full temporary
	// values table can be collected once compiledBuiltinSpecs is cached.
	compactValues := make([]builtinSpecValue, eventCount)
	nextValue := 0
	specs := make([]*referencetracker.TraceSpec[*builtinSpecValue], len(builtinNodes))
	for i := range builtinNodes {
		if active[i] {
			var val *builtinSpecValue
			if events[i] != 0 {
				compactValues[nextValue] = values[i]
				val = &compactValues[nextValue]
				nextValue++
			}
			specs[i] = &referencetracker.TraceSpec[*builtinSpecValue]{
				Events: events[i],
				Value:  val,
			}
		}
	}
	for i := 3; i < len(builtinNodes); i++ {
		if !active[i] {
			continue
		}
		parent := specs[builtinNodes[i].parent]
		if parent.Properties == nil {
			parent.Properties = make(map[string]*referencetracker.TraceSpec[*builtinSpecValue])
		}
		parent.Properties[builtinTexts[builtinNodes[i].text]] = specs[i]
	}
	for _, alias := range builtinAliases {
		if !active[alias.parent] {
			continue
		}
		targetSpec := aliasCycleSpecs[alias]
		if targetSpec == nil {
			if !active[alias.target] {
				continue
			}
			targetSpec = specs[alias.target]
		}
		parent := specs[alias.parent]
		if parent.Properties == nil {
			parent.Properties = make(map[string]*referencetracker.TraceSpec[*builtinSpecValue])
		}
		parent.Properties[builtinTexts[alias.text]] = targetSpec
	}

	compiled := &compiledBuiltinSpecs{deepCycleIgnores: deepCycleIgnores}
	if specs[0] != nil && len(specs[0].Properties) > 0 {
		compiled.globals = referencetracker.NewGlobalTraceSpec(specs[0].Properties)
		preFilter := make([]string, 0, len(referencetracker.GlobalObjectNames)+len(specs[0].Properties))
		preFilter = append(preFilter, referencetracker.GlobalObjectNames[:]...)
		preFilter = append(preFilter, slices.Sorted(maps.Keys(specs[0].Properties))...)
		compiled.globalPreFilter = preFilter
	}
	if specs[1] != nil && len(specs[1].Properties) > 0 {
		// The upstream table explicitly lists supported spellings. Do not
		// synthesize node: aliases for legacy modules absent from that table.
		compiled.modules = nodeutil.NewExactModuleTraceSpec(specs[1].Properties)
	}
	if specs[2] != nil && len(specs[2].Properties) > 0 {
		compiled.importMeta = specs[2]
	}
	return compiled
}

func subtreeHasFilteredEvent(root uint16, baseEvents, events []referencetracker.EventKind) bool {
	if baseEvents[root] != events[root] {
		return true
	}
	for _, child := range builtinNodeChildren[root] {
		if subtreeHasFilteredEvent(child, baseEvents, events) {
			return true
		}
	}
	return false
}

func buildUnignoredCycleSpec(alias builtinAlias, baseEvents []referencetracker.EventKind, baseValues []builtinSpecValue) *referencetracker.TraceSpec[*builtinSpecValue] {
	var countEvents func(uint16) int
	countEvents = func(idx uint16) int {
		n := 0
		if baseEvents[idx] != 0 {
			n = 1
		}
		for _, child := range builtinNodeChildren[idx] {
			n += countEvents(child)
		}
		return n
	}
	compactValues := make([]builtinSpecValue, countEvents(alias.target))
	nextValue := 0
	var build func(uint16) *referencetracker.TraceSpec[*builtinSpecValue]
	build = func(idx uint16) *referencetracker.TraceSpec[*builtinSpecValue] {
		var props map[string]*referencetracker.TraceSpec[*builtinSpecValue]
		for _, child := range builtinNodeChildren[idx] {
			if childSpec := build(child); childSpec != nil {
				if props == nil {
					props = make(map[string]*referencetracker.TraceSpec[*builtinSpecValue])
				}
				props[builtinTexts[builtinNodes[child].text]] = childSpec
			}
		}
		if baseEvents[idx] == 0 && len(props) == 0 {
			return nil
		}
		var val *builtinSpecValue
		if baseEvents[idx] != 0 {
			compactValues[nextValue] = baseValues[idx]
			val = &compactValues[nextValue]
			nextValue++
		}
		return &referencetracker.TraceSpec[*builtinSpecValue]{
			Events:     baseEvents[idx],
			Value:      val,
			Properties: props,
		}
	}
	root := build(alias.target)
	if root == nil {
		return nil
	}
	if alias.parent == alias.target {
		if root.Properties == nil {
			root.Properties = make(map[string]*referencetracker.TraceSpec[*builtinSpecValue], 1)
		}
		root.Properties[builtinTexts[alias.text]] = root
	}
	return root
}

// https://github.com/eslint-community/eslint-plugin-n/blob/v18.3.0/lib/rules/no-unsupported-features/node-builtins.js
var NodeBuiltinsRule = rule.Rule{
	Name:   "node/no-unsupported-features/node-builtins",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		var opts map[string]any
		if len(options) > 0 {
			opts, _ = options[0].(map[string]any)
		}
		version, hasExplicit := nodeutil.ExplicitNodeVersion(ctx, opts)
		if !hasExplicit {
			if ctx.SourceFile.Flags&ast.NodeFlagsPossiblyContainsImportMeta == 0 &&
				!nodeutil.MayHaveAnyDeclaredGlobal(ctx, allNodeBuiltinGlobalPreFilter) &&
				!fileHasStaticNodeBuiltinImport(ctx) {
				return nil
			}
			version = nodeutil.ConfiguredNodeVersion(ctx, opts)
		}
		allowExperimental, _ := opts["allowExperimental"].(bool)
		ignores, _ := opts["ignores"].([]any)
		compiled := getCompiledBuiltinSpecs(version, allowExperimental, ignores)
		if compiled.isEmpty() {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		versionRaw := version.Raw()

		type diagnostic struct {
			node    *ast.Node
			message rule.RuleMessage
			order   int
		}
		var diagnostics []diagnostic
		onEvent := func(ev referencetracker.Event[*builtinSpecValue]) {
			var avail builtinAvail
			switch ev.Kind {
			case referencetracker.EventRead:
				avail = ev.Value.read
			case referencetracker.EventCall:
				avail = ev.Value.call
			case referencetracker.EventConstruct:
				avail = ev.Value.construct
			}
			if avail.id == "" || utils.IsJSDocSyntaxNode(ev.Node) {
				return
			}
			name := strings.TrimPrefix(strings.Join(ev.Path, "."), "node:")
			if len(compiled.deepCycleIgnores) > 0 {
				if _, skip := compiled.deepCycleIgnores[name]; skip {
					return
				}
			}
			message := "The '" + name + "' is still an experimental feature"
			switch avail.id {
			case "not-experimental-till":
				message = "The '" + name + "' is not an experimental feature until Node.js " + avail.label + "."
			case "not-supported-till":
				message += " and is not supported until Node.js " + avail.label + "."
			}
			message += " The configured version range is '" + versionRaw + "'."
			diagnostics = append(diagnostics, diagnostic{ev.Node, rule.RuleMessage{Id: avail.id, Description: message}, avail.order})
		}

		var tracker *referencetracker.Tracker
		var specTracker *referencetracker.SpecTracker[*builtinSpecValue]
		ensureSpecTracker := func() *referencetracker.SpecTracker[*builtinSpecValue] {
			if specTracker == nil {
				if tracker == nil {
					tracker = referencetracker.New(ruleCtx)
				}
				specTracker = referencetracker.NewSpecTracker(tracker, onEvent)
			}
			return specTracker
		}

		listeners := rule.RuleListeners{
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				if !compiled.modules.IsEmpty() {
					nodeutil.TrackModuleSpecs(ruleCtx, tracker, compiled.modules, onEvent)
				}
				if compiled.globals != nil && nodeutil.MayHaveAnyDeclaredGlobal(ruleCtx, compiled.globalPreFilter) {
					ensureSpecTracker().TrackGlobals(compiled.globals)
				}
				slices.SortStableFunc(diagnostics, func(a, b diagnostic) int {
					if a.node == b.node && a.node.Kind == ast.KindExportDeclaration {
						return cmp.Compare(a.order, b.order)
					}
					return cmp.Compare(a.node.Pos(), b.node.Pos())
				})
				for _, diagnostic := range diagnostics {
					ruleCtx.ReportNode(diagnostic.node, diagnostic.message)
				}
			},
		}
		if compiled.importMeta != nil && ruleCtx.SourceFile.Flags&ast.NodeFlagsPossiblyContainsImportMeta != 0 {
			listeners[ast.KindMetaProperty] = func(node *ast.Node) {
				if ast.IsImportMeta(node) {
					ensureSpecTracker().TrackExpression(node, compiled.importMeta, "import.meta")
				}
			}
		}
		return listeners
	},
}

func versionLabel(releases string) string {
	latest, backports, hasBackports := strings.Cut(releases, ",")
	if !hasBackports {
		return latest
	}
	return latest + " (backported: ^" + strings.ReplaceAll(backports, ",", ", ^") + ")"
}
