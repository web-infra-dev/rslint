package referencetracker

import (
	"cmp"
	"maps"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/cfg"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

// Trace describes the reads, calls and constructors a rule needs.
// Read mirrors eslint-utils' READ event, including member assignment targets
// and destructuring elements. Callbacks own filtering and diagnostics.
type Trace struct {
	Properties            map[string]*Trace
	Read, Call, Construct func(*ast.Node)
	// IgnoreCall excludes calls before they become ordered events.
	IgnoreCall func(*ast.Node) bool
	// Write marks a possibly modified global or member. Unlike a diagnostic,
	// this is idempotent and does not need replay on converging paths.
	Write func()
}

// A read or a write to the binding itself is handled at the entry point.
func (value *Trace) followsValue() bool {
	return value != nil && (value.Call != nil || value.Construct != nil || len(value.Properties) != 0)
}

const maxSelectiveNameScans = 2

// NameSet is an immutable, goroutine-safe set of identifier names used to
// preload a fixed global table in one filtered pass without allocating a
// per-file copy or indexing unrelated local identifiers.
type NameSet struct {
	names map[string]struct{}
}

// NewNameSet compiles names into an immutable NameSet.
func NewNameSet(names ...string) *NameSet {
	if len(names) == 0 {
		return &NameSet{}
	}
	set := make(map[string]struct{}, len(names))
	for _, name := range names {
		if name != "" {
			set[name] = struct{}{}
		}
	}
	return &NameSet{names: set}
}

// globalNameIndex selectively collects reference-position identifiers for only
// the identifier names rules ask about, instead of indexing every identifier
// in a file. When scopeanalysis already cached a complete scope.Manager for the
// file, it reads references and module declarations directly from that graph
// without re-walking the AST. After maxSelectiveNameScans distinct AST passes,
// it finishes indexing the remaining names in one sweep so preset runs avoid
// repeated full-AST walks.
type globalNameIndex struct {
	ctx             rule.RuleContext
	sourceFile      *ast.SourceFile
	refsByName      map[string][]*ast.Node
	scannedSets     []*NameSet
	blockNamespaces map[string][]*ast.Node
	allIndexed      bool
	hasModuleDecl   bool
	scannedDecls    bool
	scans           int
}

func newGlobalNameIndex(ctx rule.RuleContext) *globalNameIndex {
	return &globalNameIndex{
		ctx:        ctx.FileScoped(),
		sourceFile: ctx.SourceFile,
	}
}

func (idx *globalNameIndex) cachedScopeReferences() *scope.Manager {
	if idx == nil || idx.sourceFile == nil {
		return nil
	}
	// In JS/JSX files, scope.Manager deliberately excludes JSX closing tag
	// identifiers (matching Espree). Fall back to the filtered AST walk there
	// so reference candidates remain identical to !IsNonReferenceIdentifier.
	if ast.IsSourceFileJS(idx.sourceFile) && idx.sourceFile.LanguageVariant == core.LanguageVariantJSX {
		return nil
	}
	return scopeanalysis.CachedCompleteReferences(idx.ctx)
}

func (idx *globalNameIndex) recordModuleDecl(n *ast.Node) {
	idx.hasModuleDecl = true
	if idx.scannedDecls || utils.IsQualifiedNamespaceSegment(n) {
		return
	}
	nameNode := n.Name()
	if nameNode == nil || nameNode.Kind != ast.KindIdentifier {
		return
	}
	block := utils.LexicalBlockOfNamespace(n)
	if block == nil {
		return
	}
	if idx.blockNamespaces == nil {
		idx.blockNamespaces = make(map[string][]*ast.Node)
	}
	name := nameNode.Text()
	if existing := idx.blockNamespaces[name]; len(existing) == 0 || existing[len(existing)-1] != block {
		idx.blockNamespaces[name] = append(existing, block)
	}
}

func (idx *globalNameIndex) recordModuleDeclsFromScope(manager *scope.Manager) {
	if idx.scannedDecls || manager == nil {
		return
	}
	for _, s := range manager.Scopes {
		if s.Kind == scope.KindModule && s.Block != nil && s.Block.Kind == ast.KindModuleDeclaration {
			idx.recordModuleDecl(s.Block)
		}
	}
	idx.scannedDecls = true
}

func (idx *globalNameIndex) ensureModuleDecls() {
	if idx == nil || idx.scannedDecls || idx.sourceFile == nil {
		return
	}
	if manager := idx.cachedScopeReferences(); manager != nil {
		idx.recordModuleDeclsFromScope(manager)
		return
	}
	var walk ast.Visitor
	walk = func(n *ast.Node) bool {
		if n.Kind == ast.KindModuleDeclaration {
			idx.recordModuleDecl(n)
		}
		n.ForEachChild(walk)
		return false
	}
	walk(idx.sourceFile.AsNode())
	idx.scannedDecls = true
}

func (idx *globalNameIndex) isNameInScannedSets(name string) bool {
	for _, s := range idx.scannedSets {
		if _, ok := s.names[name]; ok {
			return true
		}
	}
	return false
}

func (idx *globalNameIndex) isNameIndexed(name string) bool {
	if idx.allIndexed {
		return true
	}
	if idx.refsByName != nil {
		if _, ok := idx.refsByName[name]; ok {
			return true
		}
	}
	return idx.isNameInScannedSets(name)
}

func (idx *globalNameIndex) indexSingleFromScope(manager *scope.Manager, target string) {
	var found []*ast.Node
	outOfOrder := false
	for _, ref := range manager.References {
		id := ref.Identifier
		if id == nil || id.Kind != ast.KindIdentifier || id.AsIdentifier().Text != target {
			continue
		}
		if utils.IsNonReferenceIdentifier(id) {
			continue
		}
		if len(found) > 0 && found[len(found)-1].Pos() > id.Pos() {
			outOfOrder = true
		}
		found = append(found, id)
	}
	if outOfOrder {
		slices.SortFunc(found, func(a, b *ast.Node) int {
			return cmp.Compare(a.Pos(), b.Pos())
		})
	}
	if idx.refsByName == nil {
		idx.refsByName = make(map[string][]*ast.Node, 1)
	}
	idx.refsByName[target] = found
	idx.recordModuleDeclsFromScope(manager)
}

func (idx *globalNameIndex) indexFilteredFromScope(manager *scope.Manager, want map[string]struct{}) {
	var outOfOrder map[string]struct{}
	for _, ref := range manager.References {
		id := ref.Identifier
		if id == nil || id.Kind != ast.KindIdentifier {
			continue
		}
		text := id.AsIdentifier().Text
		if _, ok := want[text]; !ok {
			continue
		}
		if utils.IsNonReferenceIdentifier(id) {
			continue
		}
		if idx.refsByName == nil {
			idx.refsByName = make(map[string][]*ast.Node, 4)
		}
		prev := idx.refsByName[text]
		if len(prev) > 0 && prev[len(prev)-1].Pos() > id.Pos() {
			if outOfOrder == nil {
				outOfOrder = make(map[string]struct{}, 1)
			}
			outOfOrder[text] = struct{}{}
		}
		idx.refsByName[text] = append(prev, id)
	}
	for name := range outOfOrder {
		slices.SortFunc(idx.refsByName[name], func(a, b *ast.Node) int {
			return cmp.Compare(a.Pos(), b.Pos())
		})
	}
	idx.recordModuleDeclsFromScope(manager)
}

func isAssignmentPatternTarget(outer *ast.Node) bool {
	target := ast.GetAssignmentTarget(outer)
	return target != nil && (ast.IsDestructuringAssignment(target) ||
		ast.IsForInOrOfStatement(target) ||
		utils.IsDefaultValueInDestructuringAssignment(target))
}

func (idx *globalNameIndex) isIndexableASTIdentifier(n *ast.Node, isJSWithJSX, inPatternType bool) bool {
	if utils.IsNonReferenceIdentifier(n) {
		return false
	}
	if inPatternType || isJSWithJSX {
		return true
	}
	return scope.IsReferenceIdentifierInFile(idx.sourceFile, n)
}

// walkIndexAST traverses idx.sourceFile in source order with the same
// syntactic exclusions as scope.Builder (JSDoc comment syntax, JS JSDoc casts,
// ImportType non-type-argument syntax, and signature/property type annotations
// inside assignment-pattern assertions), keeping the direct AST scan and the
// cached scope.Manager bridge identical.
func (idx *globalNameIndex) walkIndexAST(onIdent func(n *ast.Node, isJSWithJSX, inPatternType bool)) {
	isJS := ast.IsSourceFileJS(idx.sourceFile)
	isJSWithJSX := isJS && idx.sourceFile.LanguageVariant == core.LanguageVariantJSX
	var walk ast.Visitor
	var walkAssignmentPatternType func(*ast.Node)
	walkAssignmentPatternType = func(node *ast.Node) {
		if node == nil {
			return
		}
		if node.Kind <= ast.KindLastToken {
			if node.Kind == ast.KindIdentifier {
				onIdent(node, isJSWithJSX, true)
			}
			return
		}
		var annotation *ast.Node
		switch node.Kind {
		case ast.KindParameter, ast.KindPropertySignature, ast.KindMethodSignature,
			ast.KindFunctionType, ast.KindConstructorType, ast.KindCallSignature,
			ast.KindConstructSignature, ast.KindIndexSignature, ast.KindTypePredicate:
			annotation = node.Type()
		case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
			walk(node)
			return
		case ast.KindCallExpression:
			call := node.AsCallExpression()
			walkAssignmentPatternType(call.Expression)
			if call.Arguments != nil {
				for _, argument := range call.Arguments.Nodes {
					walk(argument)
				}
			}
			return
		}
		node.ForEachChild(func(child *ast.Node) bool {
			if child != annotation {
				walkAssignmentPatternType(child)
			}
			return false
		})
	}
	walk = func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		if isJS && (n.Kind == ast.KindParenthesizedExpression ||
			n.Kind == ast.KindAsExpression ||
			n.Kind == ast.KindSatisfiesExpression) {
			if unwrapped := utils.JSDocTypeCastExpression(n); unwrapped != nil {
				walk(unwrapped)
				return false
			}
		}
		if utils.IsJSDocCommentSyntax(n) {
			return false
		}
		switch n.Kind {
		case ast.KindIdentifier:
			onIdent(n, isJSWithJSX, false)
			return false
		case ast.KindModuleDeclaration:
			idx.recordModuleDecl(n)
		case ast.KindImportType:
			if it := n.AsImportTypeNode(); it != nil && it.TypeArguments != nil {
				for _, arg := range it.TypeArguments.Nodes {
					walk(arg)
				}
			}
			return false
		case ast.KindParenthesizedExpression, ast.KindNonNullExpression,
			ast.KindAsExpression, ast.KindTypeAssertionExpression, ast.KindSatisfiesExpression:
			// Unwrap outer-expression wrapper chains (matching OEKParentheses|OEKAssertions)
			// iteratively so assignment-pattern context is checked at most once per chain
			// in O(1) parent steps instead of O(depth^2), while preserving source order.
			var chainBuf [16]*ast.Node
			chain := chainBuf[:0]
			cur := n
			for cur != nil {
				if isJS && (cur.Kind == ast.KindParenthesizedExpression ||
					cur.Kind == ast.KindAsExpression ||
					cur.Kind == ast.KindSatisfiesExpression) {
					if unwrapped := utils.JSDocTypeCastExpression(cur); unwrapped != nil {
						cur = unwrapped
						continue
					}
				}
				if utils.IsJSDocCommentSyntax(cur) {
					cur = nil
					break
				}
				switch cur.Kind {
				case ast.KindParenthesizedExpression, ast.KindNonNullExpression:
					cur = cur.Expression()
					continue
				case ast.KindAsExpression, ast.KindTypeAssertionExpression, ast.KindSatisfiesExpression:
					chain = append(chain, cur)
					cur = cur.Expression()
					continue
				}
				break
			}
			if len(chain) == 0 {
				walk(cur)
				return false
			}
			walkType := func(t *ast.Node) { walk(t) }
			if isAssignmentPatternTarget(n) {
				walkType = walkAssignmentPatternType
			}
			// Preserve source order: prefix <T> types outer-to-inner, innermost
			// expression, then postfix as/satisfies types inner-to-outer.
			for _, wrapper := range chain {
				if wrapper.Kind == ast.KindTypeAssertionExpression {
					walkType(wrapper.Type())
				}
			}
			walk(cur)
			for i := len(chain) - 1; i >= 0; i-- {
				if chain[i].Kind != ast.KindTypeAssertionExpression {
					walkType(chain[i].Type())
				}
			}
			return false
		}
		n.ForEachChild(walk)
		return false
	}
	walk(idx.sourceFile.AsNode())
	idx.scannedDecls = true
}

func (idx *globalNameIndex) indexFilteredFromAST(want map[string]struct{}) {
	idx.walkIndexAST(func(n *ast.Node, isJSWithJSX, inPatternType bool) {
		text := n.AsIdentifier().Text
		if _, ok := want[text]; ok && idx.isIndexableASTIdentifier(n, isJSWithJSX, inPatternType) {
			if idx.refsByName == nil {
				idx.refsByName = make(map[string][]*ast.Node, 4)
			}
			idx.refsByName[text] = append(idx.refsByName[text], n)
		}
	})
}

func (idx *globalNameIndex) ensureNameSet(set *NameSet) {
	if idx == nil || idx.sourceFile == nil || idx.allIndexed || set == nil || len(set.names) == 0 {
		return
	}
	if slices.Contains(idx.scannedSets, set) {
		return
	}
	want := set.names
	if len(idx.refsByName) > 0 || len(idx.scannedSets) > 0 {
		var missing map[string]struct{}
		for name := range set.names {
			if idx.isNameIndexed(name) {
				continue
			}
			if missing == nil {
				missing = make(map[string]struct{}, len(set.names))
			}
			missing[name] = struct{}{}
		}
		if len(missing) == 0 {
			idx.scannedSets = append(idx.scannedSets, set)
			return
		}
		want = missing
	}
	if idx.scans >= maxSelectiveNameScans {
		idx.indexAllRemaining()
		return
	}
	if manager := idx.cachedScopeReferences(); manager != nil {
		idx.scans++
		idx.indexFilteredFromScope(manager, want)
		idx.scannedSets = append(idx.scannedSets, set)
		return
	}
	idx.scans++
	idx.indexFilteredFromAST(want)
	idx.scannedSets = append(idx.scannedSets, set)
}

func (idx *globalNameIndex) ensureNames(names []string) {
	if idx == nil || idx.sourceFile == nil || idx.allIndexed || len(names) == 0 {
		return
	}
	var firstMissing string
	var missingSet map[string]struct{}
	for _, name := range names {
		if name == "" || idx.isNameIndexed(name) {
			continue
		}
		if firstMissing == "" {
			firstMissing = name
		} else if name != firstMissing {
			if missingSet == nil {
				missingSet = map[string]struct{}{firstMissing: {}}
			}
			missingSet[name] = struct{}{}
		}
	}
	if firstMissing == "" {
		return
	}
	if idx.scans >= maxSelectiveNameScans {
		idx.indexAllRemaining()
		return
	}
	if manager := idx.cachedScopeReferences(); manager != nil {
		idx.scans++
		if missingSet == nil {
			idx.indexSingleFromScope(manager, firstMissing)
			return
		}
		if idx.refsByName == nil {
			idx.refsByName = make(map[string][]*ast.Node, len(missingSet))
		}
		for name := range missingSet {
			idx.refsByName[name] = nil
		}
		idx.indexFilteredFromScope(manager, missingSet)
		return
	}
	idx.scans++
	if idx.refsByName == nil {
		capHint := 1
		if missingSet != nil {
			capHint = len(missingSet)
		}
		idx.refsByName = make(map[string][]*ast.Node, capHint)
	}
	if missingSet == nil {
		var found []*ast.Node
		idx.walkIndexAST(func(n *ast.Node, isJSWithJSX, inPatternType bool) {
			if n.AsIdentifier().Text == firstMissing && idx.isIndexableASTIdentifier(n, isJSWithJSX, inPatternType) {
				found = append(found, n)
			}
		})
		idx.refsByName[firstMissing] = found
		return
	}

	for name := range missingSet {
		idx.refsByName[name] = nil
	}
	idx.indexFilteredFromAST(missingSet)
}

func (idx *globalNameIndex) indexAllRemaining() {
	if idx.allIndexed || idx.sourceFile == nil {
		return
	}
	alreadyScanned := idx.refsByName
	all := make(map[string][]*ast.Node, len(alreadyScanned)+64)
	for k, v := range alreadyScanned {
		all[k] = v
	}
	hasAlreadyScanned := len(alreadyScanned) > 0 || len(idx.scannedSets) > 0
	isAlreadyDone := func(text string) bool {
		if !hasAlreadyScanned {
			return false
		}
		if _, done := alreadyScanned[text]; done {
			return true
		}
		return idx.isNameInScannedSets(text)
	}
	if manager := idx.cachedScopeReferences(); manager != nil {
		var outOfOrder map[string]struct{}
		for _, ref := range manager.References {
			id := ref.Identifier
			if id == nil || id.Kind != ast.KindIdentifier {
				continue
			}
			text := id.AsIdentifier().Text
			if isAlreadyDone(text) || utils.IsNonReferenceIdentifier(id) {
				continue
			}
			prev := all[text]
			if len(prev) > 0 && prev[len(prev)-1].Pos() > id.Pos() {
				if outOfOrder == nil {
					outOfOrder = make(map[string]struct{}, 1)
				}
				outOfOrder[text] = struct{}{}
			}
			all[text] = append(prev, id)
		}
		for name := range outOfOrder {
			slices.SortFunc(all[name], func(a, b *ast.Node) int {
				return cmp.Compare(a.Pos(), b.Pos())
			})
		}
		idx.recordModuleDeclsFromScope(manager)
		idx.refsByName = all
		idx.allIndexed = true
		return
	}
	idx.walkIndexAST(func(n *ast.Node, isJSWithJSX, inPatternType bool) {
		text := n.AsIdentifier().Text
		if isAlreadyDone(text) {
			return
		}
		if idx.isIndexableASTIdentifier(n, isJSWithJSX, inPatternType) {
			all[text] = append(all[text], n)
		}
	})
	idx.refsByName = all
	idx.allIndexed = true
}

func (idx *globalNameIndex) refsForName(name string) []*ast.Node {
	if idx == nil || name == "" {
		return nil
	}
	if idx.refsByName != nil {
		if refs, ok := idx.refsByName[name]; ok {
			return refs
		}
	}
	if idx.allIndexed || idx.isNameInScannedSets(name) {
		return nil
	}
	if idx.ctx.SourceFile != nil {
		if !utils.SourceFileMayHaveIdentifierInContext(idx.ctx, name) {
			return nil
		}
	} else if !utils.SourceFileMayHaveIdentifier(idx.sourceFile, name) {
		return nil
	}
	idx.ensureNames([]string{name})
	return idx.refsByName[name]
}

func (idx *globalNameIndex) refsForPresentName(name string) []*ast.Node {
	if idx == nil || name == "" || idx.allIndexed || idx.isNameInScannedSets(name) {
		return nil
	}
	idx.ensureNames([]string{name})
	return idx.refsByName[name]
}

const bindingResolutionMeaning = ast.SymbolFlagsValue | ast.SymbolFlagsAlias | ast.SymbolFlagsNamespace

// Most bindings have a unique symbol. Use the lexical owner for globals,
// block namespaces and implicit arguments.
type variableKey struct {
	symbol *ast.Symbol
	owner  *ast.Node
	name   string
}

type aliasTrace[S comparable] struct {
	variableKey
	spec S
}

// An alias stays blocked after a walk with no remaining events. A path cut
// short by a cycle can become productive again when its successor unblocks.
// For path-aware call limits, a walk that produced no events only because its
// path hit the call limit records that path in blockedPaths rather than
// marking the binding universally blocked for all paths.
type aliasWalk[S comparable] struct {
	spec            S
	references      []*ast.Node
	active          bool
	blocked         bool
	blockedPaths    map[uint32]struct{}
	limitSuppressed bool
	waiting         []*aliasWalk[S]
	receiverCycle   bool
}

func (walk *aliasWalk[S]) addWaiter(caller *aliasWalk[S]) {
	if caller != nil && (len(walk.waiting) == 0 || walk.waiting[len(walk.waiting)-1] != caller) {
		walk.waiting = append(walk.waiting, caller)
	}
}

// Reopen callers that could not finish while this binding was active.
// A productive path releases all its dependents. If only the receiver changed
// or a path-scoped limit suppressed this walk, keep its own result, do not
// mutate callers still active on the stack, and keep dependencies on other
// active cycles.
func (walk *aliasWalk[S]) releaseCallers(productive bool) {
	var seen map[*aliasWalk[S]]bool
	if !productive {
		seen = map[*aliasWalk[S]]bool{walk: true}
	}
	pending := walk.waiting
	walk.waiting = nil
	for len(pending) > 0 {
		caller := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if caller == walk || seen[caller] {
			continue
		}
		if !productive && caller.active {
			seen[caller] = true
			walk.addWaiter(caller)
			pending = append(pending, caller.waiting...)
			continue
		}
		caller.blocked = false
		clear(caller.blockedPaths)
		caller.limitSuppressed = false
		pending = append(pending, caller.waiting...)
		if seen != nil {
			seen[caller] = true
		} else {
			caller.waiting = caller.waiting[:0]
		}
	}
}

type aliasTracker[S comparable] struct {
	variableStack map[variableKey]*aliasWalk[S]
	memo          map[aliasTrace[S]]*aliasWalk[S]
	refs          map[variableKey][]*ast.Node
	current       *aliasWalk[S]
}

func (at *aliasTracker[S]) markProductive() {
	if at.current != nil {
		at.current.blocked = false
		at.current.limitSuppressed = false
	}
}

func (at *aliasTracker[S]) markLimitSuppressed() {
	if at.current != nil {
		at.current.limitSuppressed = true
	}
}

func (at *aliasTracker[S]) clearMemo() {
	clear(at.memo)
}

func (at *aliasTracker[S]) trackVariable(
	key variableKey,
	spec S,
	pathID func() uint32,
	cacheRefsByKey bool,
	loadRefs func() []*ast.Node,
	visit func(*ast.Node),
) {
	parent := at.current
	if active := at.variableStack[key]; active != nil {
		if active != parent {
			active.addWaiter(parent)
			// A property can lead back to its receiver (e.g. g.RegExp).
			// This blocks the other trace only until the receiver returns.
			if active.spec != spec {
				active.receiverCycle = true
			}
		}
		return
	}
	if at.variableStack == nil {
		at.variableStack = make(map[variableKey]*aliasWalk[S])
		at.memo = make(map[aliasTrace[S]]*aliasWalk[S])
	}
	pair := aliasTrace[S]{key, spec}
	walk := at.memo[pair]
	if walk == nil {
		var refs []*ast.Node
		if cacheRefsByKey {
			var cached bool
			refs, cached = at.refs[key]
			if !cached {
				refs = loadRefs()
				if at.refs == nil {
					at.refs = make(map[variableKey][]*ast.Node)
				}
				at.refs[key] = refs
			}
		} else {
			refs = loadRefs()
		}
		walk = &aliasWalk[S]{spec: spec, references: refs}
		at.memo[pair] = walk
	}
	if walk.blocked {
		if parent != nil && parent.blocked {
			walk.addWaiter(parent)
		}
		return
	}
	var pid uint32
	hasPID := false
	if pathID != nil && len(walk.blockedPaths) > 0 {
		pid = pathID()
		hasPID = true
		if _, deadForPath := walk.blockedPaths[pid]; deadForPath {
			if parent != nil && parent.blocked {
				parent.limitSuppressed = true
				walk.addWaiter(parent)
			}
			return
		}
	}

	walk.active = true
	walk.blocked = true
	walk.limitSuppressed = false
	at.variableStack[key] = walk
	at.current = walk
	for _, reference := range walk.references {
		visit(reference)
	}
	at.current = parent
	delete(at.variableStack, key)
	walk.active = false

	productive := !walk.blocked
	suppressed := walk.limitSuppressed
	walk.limitSuppressed = false
	pathScopedSuppress := !productive && suppressed && pathID != nil
	if pathScopedSuppress {
		// Dead only for this path's exhausted call-limit quota; keep other paths open.
		walk.blocked = false
		if !hasPID {
			pid = pathID()
		}
		if walk.blockedPaths == nil {
			walk.blockedPaths = make(map[uint32]struct{}, 1)
		}
		walk.blockedPaths[pid] = struct{}{}
	}
	if productive || walk.receiverCycle || pathScopedSuppress {
		walk.releaseCallers(productive)
		walk.receiverCycle = false
	}
	if parent != nil && parent.blocked {
		if productive {
			parent.blocked = false
		} else {
			if suppressed {
				parent.limitSuppressed = true
			}
			walk.addWaiter(parent)
		}
	}
}

type callSite[S comparable] struct {
	node *ast.Node
	spec S
}

type callLimiter[S comparable] struct {
	reports map[callSite[S]]int
}

func (l *callLimiter[S]) allow(limit int, node *ast.Node, spec S) bool {
	if limit == 0 {
		return true
	}
	if l.reports == nil {
		l.reports = make(map[callSite[S]]int)
	}
	site := callSite[S]{node, spec}
	if l.reports[site] == limit {
		return false
	}
	l.reports[site]++
	return true
}

type aliasPolicy uint8

const (
	possibleAliases aliasPolicy = iota
	declaredAliases
	replacementAliases
)

// Tracker follows flow-insensitive aliases and static properties. Active
// bindings prevent cycles without suppressing reports from independent paths.
// Mutable traversal state is private to a single tracker.
type Tracker struct {
	ctx               rule.RuleContext
	names             *globalNameIndex
	propertyEvaluator *staticeval.StaticStringEvaluator
	aliasState        aliasTracker[*Trace]
	callLimit         int
	limiter           callLimiter[*Trace]
	writes            *writeTracker
	aliases           aliasPolicy
	blockCopies       scopeanalysis.BlockFunctionCopies
	localUseRanges    map[*ast.Node]core.TextRange
}

// Preserve ordinary upstream duplicates without expanding exponentially many
// alias paths into identical diagnostics at a single call site.
const maxCallPaths = 64

func (tracker *Tracker) invoke(node *ast.Node, value *Trace) {
	callback := value.Construct
	if ast.IsCallExpression(node) {
		callback = value.Call
		if value.IgnoreCall != nil && value.IgnoreCall(node) {
			return
		}
	}
	if callback == nil {
		return
	}
	if !tracker.limiter.allow(tracker.callLimit, node, value) {
		return
	}
	tracker.emit(callback, node)
}

func (tracker *Tracker) emit(callback func(*ast.Node), node *ast.Node) {
	if callback != nil {
		tracker.aliasState.markProductive()
		callback(node)
	}
}

type referenceNamesKey struct{}

// GlobalObjectNames are the conventional global-object identifiers followed by
// ESLint's ReferenceTracker in upstream order.
var GlobalObjectNames = [...]string{"global", "globalThis", "self", "window"}

// SourceMayUseGlobal checks the declared roots that can reach name, including
// global objects with computed properties that do not spell the name directly.
func SourceMayUseGlobal(ctx rule.RuleContext, name string) bool {
	var candidates [len(GlobalObjectNames) + 1]string
	n := 0
	if name != "" {
		candidates[n] = name
		n++
	}
	for _, root := range GlobalObjectNames {
		if root != name {
			candidates[n] = root
			n++
		}
	}
	return utils.SourceFileMayHaveMatchingIdentifierInContext(ctx, candidates[:n], func(candidate string) bool {
		return ctx.Globals.Access(candidate).IsDeclared()
	})
}

// New follows API aliases using existing name and symbol indexes.
// The linter supplies ctx.Refs; the selective name index is shared across consumers per file.
func New(ctx rule.RuleContext) *Tracker {
	names := rule.CachedByFile(ctx, referenceNamesKey{}, func() *globalNameIndex {
		return newGlobalNameIndex(ctx)
	})
	return &Tracker{ctx: ctx, names: names}
}

// NewForReports follows ordered calls and constructors with bounded duplicates.
// General-purpose trackers can have callbacks that continue the traversal.
func NewForReports(ctx rule.RuleContext) *Tracker {
	tracker := New(ctx)
	tracker.callLimit = maxCallPaths
	return tracker
}

// NewForStableReads follows unwritten aliases with a direct initializer.
// A read can merit a diagnostic even when its execution order is unknown.
func NewForStableReads(ctx rule.RuleContext) *Tracker {
	tracker := New(ctx)
	tracker.aliases = declaredAliases
	return tracker
}

// NewForReplacement additionally requires that lookup and initialization
// cannot supply a different value, including along intermediate aliases.
func NewForReplacement(ctx rule.RuleContext) *Tracker {
	tracker := New(ctx)
	tracker.aliases = replacementAliases
	tracker.blockCopies = scopeanalysis.BlockFunctions(ctx)
	return tracker
}

// PreloadGlobals indexes requested names in a single filtered pass without
// per-name source text scans or waking lazy globals for absent names.
func (tracker *Tracker) PreloadGlobals(names ...string) {
	if tracker == nil || tracker.names == nil || tracker.names.allIndexed || len(names) == 0 {
		return
	}
	tracker.names.ensureNames(names)
}

// PreloadGlobalSet indexes every name in set in a single filtered pass without
// copying set or inserting unrelated local identifiers into the index.
func (tracker *Tracker) PreloadGlobalSet(set *NameSet) {
	if tracker == nil || tracker.names == nil || tracker.names.allIndexed || set == nil || len(set.names) == 0 {
		return
	}
	tracker.names.ensureNameSet(set)
}

// HasAnyIndexedCandidates reports whether the file's shared name index has
// recorded at least one identifier name. Callers that preload a NameSet can
// use this to return immediately when zero matching identifiers exist.
func (tracker *Tracker) HasAnyIndexedCandidates() bool {
	return tracker != nil && tracker.names != nil && len(tracker.names.refsByName) > 0
}

func (tracker *Tracker) globalReferenceCandidates(name string) []*ast.Node {
	if tracker == nil || name == "" {
		return nil
	}
	if idx := tracker.names; idx != nil {
		if idx.refsByName != nil {
			if refs, ok := idx.refsByName[name]; ok {
				if len(refs) == 0 || !tracker.ctx.Globals.Access(name).IsDeclared() {
					return nil
				}
				return refs
			}
		}
		if idx.allIndexed || idx.isNameInScannedSets(name) {
			return nil
		}
	}
	if !utils.SourceFileMayHaveIdentifierInContext(tracker.ctx, name) {
		return nil
	}
	if !tracker.ctx.Globals.Access(name).IsDeclared() {
		return nil
	}
	return tracker.names.refsForPresentName(name)
}

// HasGlobalReferenceCandidates reports whether the file contains any
// reference-position identifier for declared global name.
func (tracker *Tracker) HasGlobalReferenceCandidates(name string) bool {
	return len(tracker.globalReferenceCandidates(name)) > 0
}

// HasGlobalObjectCandidate reports whether any reference-position identifier
// for declared global-object name could potentially reach one of the property
// names in watchedProperties (either via a matching static property access or
// via aliasing, destructuring, element access, etc.). Returns false when every
// occurrence is an unwatched static property access or type-only reference.
func (tracker *Tracker) HasGlobalObjectCandidate(name string, watchedProperties map[string]bool) bool {
	for _, ref := range tracker.globalReferenceCandidates(name) {
		if !isUnwatchedStaticPropertyRead(ref, watchedProperties) {
			return true
		}
	}
	return false
}

func isUnwatchedStaticPropertyRead(ref *ast.Node, watchedProperties map[string]bool) bool {
	parent := ref.Parent
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindPropertyAccessExpression:
		pae := parent.AsPropertyAccessExpression()
		if pae != nil && pae.Expression == ref {
			name := pae.Name()
			return name == nil || name.Kind != ast.KindIdentifier || !watchedProperties[name.Text()]
		}
	case ast.KindTypeReference, ast.KindTypeQuery:
		return true
	case ast.KindQualifiedName:
		if !utils.IsHeritageQualifiedName(parent) {
			return true
		}
		qn := parent.AsQualifiedName()
		return qn != nil && qn.Left == ref && (qn.Right == nil || !watchedProperties[qn.Right.Text()])
	}
	return false
}

// GlobalCallCounts counts up to maxCallPaths per invocation. Both RegExp rules use
// the same read-only result and inspect each call once before reporting.
func GlobalCallCounts(ctx rule.RuleContext, name string) map[*ast.Node]int {
	type callsKey struct {
		name    string
		globals rule.Globals
	}
	return rule.CachedByFile(ctx, callsKey{name, ctx.Globals}, func() map[*ast.Node]int {
		var calls map[*ast.Node]int
		record := func(node *ast.Node) {
			if calls == nil {
				calls = make(map[*ast.Node]int)
			}
			calls[node]++
		}
		NewForReports(ctx).TrackGlobals(map[string]*Trace{name: {Call: record, Construct: record}})
		return calls
	})
}

// TrackGlobals follows unmodified configured globals and their global-object properties.
func (tracker *Tracker) TrackGlobals(globals map[string]*Trace) {
	tracker.trackGlobals(&Trace{Properties: globals})
}

func (tracker *Tracker) trackGlobals(globalObject *Trace) {
	globals := globalObject.Properties
	if len(globals) == 0 {
		return
	}
	sortedNames := slices.Sorted(maps.Keys(globals))
	preload := make([]string, 0, len(sortedNames)+len(GlobalObjectNames))
	preload = append(preload, sortedNames...)
	preload = append(preload, GlobalObjectNames[:]...)
	tracker.PreloadGlobals(preload...)

	for _, name := range sortedNames {
		tracker.TrackGlobal(name, globals[name])
	}
	for _, name := range GlobalObjectNames {
		tracker.TrackGlobal(name, globalObject)
	}
}

// TrackGlobal follows one unmodified configured global. Callers may select
// their own global-object roots and traversal order.
func (tracker *Tracker) TrackGlobal(name string, value *Trace) {
	if value == nil {
		return
	}
	refs := tracker.globalReferenceCandidates(name)
	if len(refs) == 0 {
		return
	}
	var first *ast.Node
	var rest []*ast.Node
	for _, reference := range refs {
		// Deleting a global name can remove the corresponding property.
		// Keep the reference visible to diagnostic-only walks.
		if utils.IsWriteReference(reference) || value.Write != nil && isDeleteTarget(reference) {
			if tracker.isGlobalReference(reference) {
				if value.Write != nil {
					value.Write()
				}
				return
			}
			continue
		}
		// A with object or a legacy block function can supply a different value.
		if tracker.aliases == replacementAliases &&
			(reference.Flags&ast.NodeFlagsInWithStatement != 0 || tracker.blockCopies.Affects(reference, name)) {
			continue
		}
		if canIgnoreRef(reference, value.Properties, value.Read != nil, value.Call != nil, value.Construct != nil, value.Write != nil) {
			continue
		}
		if !tracker.isGlobalReference(reference) {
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
	tracker.emit(value.Read, first)
	tracker.TrackExpression(first, value)
	for _, reference := range rest {
		tracker.emit(value.Read, reference)
		tracker.TrackExpression(reference, value)
	}
}

// canIgnoreRef reports whether a non-write reference cannot produce any
// callback or alias flow under the watched property map and event flags,
// allowing TrackGlobal to skip scope resolution for common non-matching shapes
// such as `Math.max(...)`, `window.setTimeout(...)`, `new Error(...)`,
// `String(x)`, or `x: Array<T>`.
func canIgnoreRef[V comparable](ref *ast.Node, props map[string]V, hasRead, hasCall, hasConstruct, hasWrite bool) bool {
	// An unlisted property can hold a method installed on this receiver.
	if hasRead || hasWrite && len(props) != 0 {
		return false
	}
	parent := ref.Parent
	if parent == nil {
		return true
	}
	switch parent.Kind {
	case ast.KindPropertyAccessExpression:
		pae := parent.AsPropertyAccessExpression()
		if pae != nil && pae.Expression == ref {
			if len(props) == 0 {
				return true
			}
			name := pae.Name()
			var zero V
			return name == nil || name.Kind != ast.KindIdentifier || props[name.Text()] == zero
		}
	case ast.KindElementAccessExpression:
		eae := parent.AsElementAccessExpression()
		if eae != nil && eae.Expression == ref && len(props) == 0 {
			return true
		}
	case ast.KindCallExpression:
		if parent.AsCallExpression().Expression == ref && !hasCall {
			return true
		}
	case ast.KindNewExpression:
		if parent.AsNewExpression().Expression == ref && !hasConstruct {
			return true
		}
	case ast.KindTypeReference, ast.KindTypeQuery:
		return true
	case ast.KindQualifiedName:
		return len(props) == 0 || !utils.IsHeritageQualifiedName(parent)
	}
	return false
}

// advancePassThrough walks upward through expression wrappers that preserve a
// reference value. Returns false when the tracker's alias policy forbids
// traversing through an encountered wrapper.
func (tracker *Tracker) advancePassThrough(node *ast.Node) (*ast.Node, bool) {
	for node.Parent != nil && referenceValuePassesThrough(node, node.Parent) {
		if tracker.aliases != possibleAliases &&
			!ast.IsOuterExpression(node.Parent, ast.OEKParentheses|ast.OEKAssertions|ast.OEKExpressionsWithTypeArguments) {
			return nil, false
		}
		node = node.Parent
	}
	return node, true
}

func (tracker *Tracker) resolveMemberPropertyName(parent, property *ast.Node) (string, bool) {
	if parent.Kind == ast.KindElementAccessExpression {
		return tracker.propertyNames().EvalAccessExpressionName(parent)
	}
	if property != nil {
		return utils.GetStaticPropertyName(property)
	}
	return "", false
}

func (tracker *Tracker) resolveBindingKey(identifier *ast.Node) (variableKey, bool) {
	if utils.IsDeclarationIdentifier(identifier) {
		return variableKey{symbol: utils.BindingNameSymbol(identifier)}, true
	}
	if tracker.aliases != possibleAliases {
		return variableKey{}, false
	}
	// Upstream looks up the nearest lexical variable for an assignment
	// target, including a type parameter. Reads use value resolution.
	return tracker.resolveVariableKey(identifier, bindingResolutionMeaning|ast.SymbolFlagsType), true
}

// TrackExpression follows a known value from an expression. It does not emit
// a Read for the seed itself; module adapters own those import/load events.
func (tracker *Tracker) TrackExpression(node *ast.Node, value *Trace) {
	if node == nil || !value.followsValue() {
		return
	}
	var ok bool
	node, ok = tracker.advancePassThrough(node)
	if !ok {
		return
	}
	parent := node.Parent
	if parent == nil {
		return
	}

	if tracker.writes != nil && value.Write != nil {
		if tracker.escapesReceiver(node, value) {
			value.Write()
			return
		}
		if coercesReceiver(node, parent) {
			tracker.recordConversion(value)
		}
	}

	if object, property := utils.MemberExpressionParts(parent); object == node {
		if utils.IsInJsxTagName(parent) {
			return
		}
		name, ok := tracker.resolveMemberPropertyName(parent, property)
		if value.Write != nil {
			switch {
			case utils.IsWriteReference(parent) || isDeleteTarget(parent):
				tracker.recordMember(value, name, ok, memberWritten)
			case tracker.writes != nil && isMethodCall(parent):
				tracker.recordMethodCall(value, name, ok, parent)
			}
		}
		// Recording a possible call on the receiver does not account for
		// its result. An unknown key can also read any tracked member.
		if !ok && value.Write != nil {
			for _, child := range value.Properties {
				tracker.trackProjection(parent, child)
			}
		}
		if next := tracker.memberTrace(value, name, ok); next != nil {
			tracker.emit(next.Read, parent)
			tracker.TrackExpression(parent, next)
		}
		return
	}

	// Collect function values before dispatching indirect calls.
	if writes := tracker.writes; writes != nil {
		if fn := writes.functions[value]; fn != nil {
			writes.callees[node] = append(writes.callees[node], fn)
		}
	}

	switch parent.Kind {
	case ast.KindCallExpression, ast.KindNewExpression:
		if parent.Expression() == node {
			tracker.invoke(parent, value)
		} else if tracker.writes != nil {
			tracker.checkUse(node, value, receiverUse)
		}
	case ast.KindArrayLiteralExpression, ast.KindPropertyAssignment, ast.KindSpreadElement, ast.KindSpreadAssignment:
		if tracker.writes != nil {
			tracker.checkUse(node, value, receiverUse)
		}
	case ast.KindBinaryExpression:
		if tracker.aliases != possibleAliases {
			return
		}
		binary := parent.AsBinaryExpression()
		if binary != nil && binary.Right == node && binary.OperatorToken != nil && ast.IsAssignmentOperator(binary.OperatorToken.Kind) {
			tracker.TrackBinding(binary.Left, value)
			if !utils.IsDefaultValueInDestructuringAssignment(parent) {
				tracker.TrackExpression(parent, value)
			}
		}
	case ast.KindVariableDeclaration, ast.KindParameter, ast.KindBindingElement:
		if tracker.aliases != possibleAliases && parent.Kind != ast.KindVariableDeclaration {
			return
		}
		if parent.Initializer() == node {
			tracker.TrackBinding(parent.Name(), value)
		}
	case ast.KindShorthandPropertyAssignment:
		if tracker.aliases != possibleAliases {
			return
		}
		property := parent.AsShorthandPropertyAssignment()
		if tracker.writes != nil && property.Name() == node {
			tracker.checkUse(node, value, receiverUse)
		} else if property.ObjectAssignmentInitializer == node {
			tracker.TrackBinding(property.Name(), value)
		}
	}
}

// TrackBinding follows a known value assigned to an identifier or pattern.
// Import adapters may seed a declaration name through this same entry point.
func (tracker *Tracker) TrackBinding(node *ast.Node, value *Trace) {
	tracker.trackBinding(node, value, receiverUse)
}

func (tracker *Tracker) trackBinding(node *ast.Node, value *Trace, kind valueUse) {
	if tracker.writes != nil {
		node = utils.SkipAssertionsAndParens(node)
	} else {
		node = ast.SkipParentheses(node)
	}
	if node == nil || !value.followsValue() {
		return
	}
	switch node.Kind {
	case ast.KindIdentifier:
		tracker.trackIdentifier(node, value, kind)
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		if tracker.writes != nil && value.Write != nil {
			tracker.trackStore(utils.AccessExpressionObject(node), value, containerUse)
		}
	case ast.KindObjectBindingPattern, ast.KindObjectLiteralExpression:
		for _, element := range ast.GetElementsOfBindingOrAssignmentPattern(node) {
			target := ast.GetTargetOfBindingOrAssignmentElement(element)
			if ast.GetRestIndicatorOfBindingOrAssignmentElement(element) != nil {
				if tracker.writes != nil && value.Write != nil {
					tracker.trackBinding(target, value, copiedUse)
				}
				continue
			}
			propertyName := ast.TryGetPropertyNameOfBindingOrAssignmentElement(element)
			if propertyName == nil {
				continue
			}
			name, ok := tracker.staticPropertyName(propertyName)
			if !ok && value.Write != nil {
				for _, child := range value.Properties {
					tracker.TrackBinding(target, child)
				}
			}
			if next := tracker.memberTrace(value, name, ok); next != nil {
				tracker.emit(next.Read, element)
				tracker.TrackBinding(target, next)
			}
		}
	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		if binary != nil && binary.OperatorToken != nil && binary.OperatorToken.Kind == ast.KindEqualsToken {
			tracker.trackBinding(binary.Left, value, kind)
		}
	}
}

func (tracker *Tracker) trackIdentifier(identifier *ast.Node, value *Trace, kind valueUse) {
	key, ok := tracker.resolveBindingKey(identifier)
	if !ok {
		return
	}
	if tracker.writes != nil && tracker.aliases == possibleAliases {
		tracker.followBinding(key, identifier, value, kind)
	} else if key != (variableKey{}) {
		tracker.trackVariable(key, identifier, value)
	}
}

func (tracker *Tracker) resolveVariableKey(identifier *ast.Node, meaning ast.SymbolFlags) variableKey {
	// Writes affect the runtime binding. Type parameters and erased
	// namespaces can shadow an ESLint variable without intercepting a write.
	var symbol *ast.Symbol
	if tracker.writes != nil {
		symbol = tracker.ctx.Refs.ResolveInFile(identifier)
	} else {
		symbol = tracker.ctx.Refs.ResolveInFileWithMeaning(identifier, meaning)
	}
	name := identifier.AsIdentifier().Text
	// A type-only namespace can merge with the local proxy for an
	// exported variable. Its reads are indexed under the exported value.
	if symbol != nil && symbol.Flags()&ast.SymbolFlagsValue == 0 {
		if exported := symbol.ExportSymbol(); exported != nil && exported.Flags()&ast.SymbolFlagsValue != 0 {
			symbol = exported
		}
	}
	if name == "arguments" && symbol != nil && len(symbol.Declarations()) == 0 {
		// Only non-arrow functions introduce arguments. Computed method
		// names are evaluated outside the method's parameter and body scopes.
		for n := identifier; n.Parent != nil; n = n.Parent {
			fn := n.Parent
			if ast.IsFunctionLikeDeclaration(fn) && !ast.IsArrowFunction(fn) &&
				(n == fn.Body() || n.Kind == ast.KindParameter) {
				return variableKey{owner: fn, name: name}
			}
		}
	}
	// A write without a local binding can escape through a global property.
	if tracker.writes != nil {
		return variableKey{symbol: symbol}
	}
	if tracker.names != nil {
		tracker.names.ensureModuleDecls()
		if blocks := tracker.names.blockNamespaces[name]; len(blocks) > 0 {
			if nsBlock := innermostEnclosingBlock(blocks, identifier); nsBlock != nil {
				bindingScope := symbolBindingScope(symbol, name)
				if bindingScope == nil || ast.IsNodeDescendantOf(nsBlock.Parent, bindingScope) {
					return variableKey{owner: nsBlock, name: name}
				}
			}
		}
	}
	if symbol == nil && tracker.ctx.Globals.Access(name).IsDeclared() && tracker.isGlobalReference(identifier) {
		return variableKey{owner: tracker.ctx.SourceFile.AsNode(), name: name}
	}
	return variableKey{symbol: symbol}
}

// replacementScope returns the region where the alias initializer is definite.
// The caller has already verified that identifier is a declaration name.
func (tracker *Tracker) replacementScope(identifier *ast.Node, key variableKey, allowWrite func(*ast.Node) bool, refs []*ast.Node) *ast.Node {
	// A script var can be reassigned through a property of the global
	// object without a single write reference to its identifier.
	if tracker.aliases == replacementAliases && tracker.isScriptProperty(key.symbol) {
		return nil
	}
	declaration := identifier.Parent
	for _, other := range key.symbol.Declarations() {
		if other != declaration && utils.LexicalBlockOfNamespace(other) == nil &&
			ast.GetMeaningFromDeclaration(other)&ast.SemanticMeaningValue != 0 {
			return nil
		}
	}
	for declaration.Kind == ast.KindBindingElement {
		if declaration.Initializer() != nil {
			return nil
		}
		declaration = declaration.Parent.Parent
	}
	if declaration.Kind != ast.KindVariableDeclaration || declaration.Initializer() == nil {
		return nil
	}
	for _, ref := range refs {
		if !utils.IsWriteReference(ref) {
			continue
		}
		if tracker.resolveVariableKey(ref, bindingResolutionMeaning) != key {
			continue
		}
		if ref.Pos() < declaration.End() || allowWrite == nil || !allowWrite(ref) {
			return nil
		}
	}
	return initializerScope(declaration)
}

func initializerScope(declaration *ast.Node) *ast.Node {
	stmt := declaration.Parent.Parent
	if declaration.Parent.Flags&ast.NodeFlagsBlockScoped != 0 {
		// A switch can enter another clause without running this initializer.
		if ast.IsVariableStatement(stmt) {
			return stmt.Parent
		}
		return stmt
	}
	// A plain block runs unconditionally within its enclosing list. A var
	// initializer inside a branch, loop body or switch clause may be skipped.
	for ast.IsBlock(stmt.Parent) {
		stmt = stmt.Parent
	}
	switch stmt.Parent.Kind {
	case ast.KindSourceFile, ast.KindModuleBlock, ast.KindCaseClause, ast.KindDefaultClause:
		return stmt.Parent
	}
	return stmt
}

// CanReplaceRead checks the global names introduced by an edit and the keys
// and binding it removes. A known key can still run code, as in (i++, "NaN").
func (tracker *Tracker) CanReplaceRead(expr *ast.Node, globals ...string) bool {
	for _, name := range globals {
		if tracker.blockCopies.Affects(expr, name) ||
			!tracker.ctx.Refs.IsGlobalNameReference(expr, name, ast.SymbolFlagsValue|ast.SymbolFlagsAlias) {
			return false
		}
	}
	const wrappers = ast.OEKParentheses | ast.OEKAssertions | ast.OEKExpressionsWithTypeArguments
	ref := ast.SkipOuterExpressions(expr, wrappers)
	for ast.IsAccessExpression(ref) {
		if ast.IsElementAccessExpression(ref) && !isLiteralStringKey(ref.AsElementAccessExpression().ArgumentExpression) {
			return false
		}
		ref = ast.SkipOuterExpressions(ref.Expression(), wrappers)
	}
	if !ast.IsIdentifier(ref) {
		return false
	}
	symbol := tracker.resolveVariableKey(ref, bindingResolutionMeaning).symbol
	return symbol == nil || symbol.ValueDeclaration() != nil &&
		tracker.initializedAt(ast.GetRootDeclaration(symbol.ValueDeclaration()), ref)
}

// Even unary + or template interpolation can invoke user-defined conversions.
func isLiteralStringKey(key *ast.Node) bool {
	key = utils.SkipAssertionsAndParens(key)
	if utils.IsPlusBinaryExpression(key) {
		binary := key.AsBinaryExpression()
		return isLiteralStringKey(binary.Left) && isLiteralStringKey(binary.Right)
	}
	return ast.IsStringLiteralLike(key)
}

// Passing a local function as a callback is safe if every use follows
// initialization. A later switch clause can skip the initializer entirely.
func (tracker *Tracker) initializedAt(decl, ref *ast.Node) bool {
	root := cfg.RootOf(decl)
	for fn := cfg.RootOf(ref); fn != nil && fn != root; fn = cfg.RootOf(fn) {
		hoisted := ast.IsFunctionDeclaration(fn) && ast.IsNodeDescendantOf(decl, fn.Parent)
		if hoisted || fn.End() <= decl.Pos() && cfg.RootOf(fn) == root {
			afterInit := initializerScope(decl).Loc.WithPos(decl.End())
			return tracker.localUseRange(fn).ContainedBy(afterInit)
		}
	}
	return ref.Pos() >= decl.End()
}

// Scan references once even when a function reads many captured aliases.
func (tracker *Tracker) localUseRange(fn *ast.Node) core.TextRange {
	if uses, ok := tracker.localUseRanges[fn]; ok {
		return uses
	}
	root := cfg.RootOf(fn)
	uses := core.UndefinedTextRange()
	for _, ref := range tracker.localFunctionReferences(fn) {
		if ast.IsExportSpecifier(ref.Parent) || !cfg.RunsSynchronouslyIn(ref, root) {
			uses = core.UndefinedTextRange()
			break
		}
		if !uses.IsValid() {
			uses = ref.Loc
		} else {
			uses = core.NewTextRange(min(uses.Pos(), ref.Pos()), max(uses.End(), ref.End()))
		}
	}
	if tracker.localUseRanges == nil {
		tracker.localUseRanges = make(map[*ast.Node]core.TextRange)
	}
	tracker.localUseRanges[fn] = uses
	return uses
}

// Global and exported bindings can also be reached as properties. A
// non-strict function can use arguments to call itself or change parameters.
func (tracker *Tracker) localFunctionReferences(fn *ast.Node) []*ast.Node {
	decl := fn
	if ast.IsFunctionExpression(fn) || ast.IsArrowFunction(fn) {
		decl = utils.OutermostTransparentExpression(fn).Parent
		if !ast.IsVariableDeclaration(decl) || !ast.IsIdentifier(decl.Name()) {
			return nil
		}
	} else if !ast.IsFunctionDeclaration(fn) {
		return nil
	}
	ctx := tracker.ctx
	if decl.Name() == nil || ast.GetCombinedModifierFlags(decl)&ast.ModifierFlagsExport != 0 ||
		!ctx.Refs.HasNonGlobalProgramScope() && ctx.SourceFile.Locals.Get(decl.Name().Text()) == decl.Symbol() {
		return nil
	}
	if fn.Body() == nil || !ast.IsArrowFunction(fn) && !utils.IsInStrictModeWithSourceType(fn.Body(), ctx.SourceFile, ctx.LanguageOptions.EffectiveSourceType()) {
		return nil
	}
	refs := ctx.Refs.References(decl.Symbol())
	// A named expression can call itself through a separate inner binding.
	if ast.IsFunctionExpression(fn) && fn.Name() != nil {
		refs = slices.Concat(refs, ctx.Refs.References(fn.Symbol()))
	}
	return refs
}

func (tracker *Tracker) trackVariable(key variableKey, identifier *ast.Node, value *Trace) {
	tracker.aliasState.trackVariable(
		key,
		value,
		nil,
		tracker.writes == nil,
		func() []*ast.Node { return tracker.referencesForTrace(key, identifier, value) },
		func(reference *ast.Node) { tracker.TrackExpression(reference, value) },
	)
}

func (tracker *Tracker) referencesForTrace(key variableKey, identifier *ast.Node, value *Trace) []*ast.Node {
	var allowWrite func(*ast.Node) bool
	if tracker.writes != nil {
		allowWrite = func(ref *ast.Node) bool { return tracker.trackBoundSources(ref, value) }
	}
	return tracker.references(key, identifier, allowWrite)
}

func (tracker *Tracker) references(key variableKey, identifier *ast.Node, allowWrite func(*ast.Node) bool) []*ast.Node {
	// Non-instantiated namespaces lack SymbolFlagsValue (so RefStore.References
	// does not index expression reads for them), and block-nested namespaces
	// hoisted or detached by tsgo's binder are not cleanly indexed under one
	// RefStore symbol. Fall back to the selective name index in both cases.
	useRefStore := key.owner == nil &&
		key.symbol.Flags()&(ast.SymbolFlagsValue|ast.SymbolFlagsAlias) != 0
	var references []*ast.Node
	if useRefStore {
		references = tracker.ctx.Refs.References(key.symbol)
	} else {
		references = tracker.names.refsForName(identifier.Text())
	}
	// Check the original references before filtering out writes for traversal.
	var scope, decl *ast.Node
	if tracker.aliases != possibleAliases {
		scope = tracker.replacementScope(identifier, key, allowWrite, references)
		if scope == nil {
			return nil
		}
		decl = ast.GetRootDeclaration(identifier.Parent)
	}
	if tracker.names != nil {
		tracker.names.ensureModuleDecls()
	}
	checkKey := !useRefStore ||
		key.symbol.Flags()&ast.SymbolFlagsModule != 0 ||
		tracker.names == nil ||
		tracker.names.hasModuleDecl

	var reads []*ast.Node
	for _, reference := range references {
		if ast.IsWriteOnlyAccess(reference) || scope != nil && !ast.IsNodeDescendantOf(reference, scope) {
			continue
		}
		if checkKey && tracker.resolveVariableKey(reference, bindingResolutionMeaning) != key {
			continue
		}
		switch tracker.aliases {
		case declaredAliases:
			// An earlier callback body may run later. A synchronous read
			// before the initializer cannot see this value.
			if reference.Pos() < decl.End() && cfg.RunsSynchronouslyIn(reference, cfg.RootOf(decl)) {
				continue
			}
		case replacementAliases:
			// An early var read can silently pass undefined to another alias.
			if utils.CrossesWithScope(reference, key.symbol) || tracker.blockCopies.Affects(reference, reference.Text()) ||
				(decl.Parent.Flags&ast.NodeFlagsBlockScoped == 0 || reference.Pos() < decl.End()) && !tracker.initializedAt(decl, reference) {
				continue
			}
		}
		reads = append(reads, reference)
	}
	return reads
}

func innermostEnclosingBlock(blocks []*ast.Node, location *ast.Node) *ast.Node {
	var best *ast.Node
	for _, block := range blocks {
		if !ast.IsNodeDescendantOf(location, block) {
			continue
		}
		if best == nil || block.Pos() > best.Pos() || (block.Pos() == best.Pos() && block.End() < best.End()) {
			best = block
		}
	}
	return best
}

func symbolBindingScope(symbol *ast.Symbol, name string) *ast.Node {
	if symbol == nil || len(symbol.Declarations()) == 0 {
		return nil
	}
	decl := symbol.Declarations()[0]
	if (decl.Kind == ast.KindFunctionExpression || decl.Kind == ast.KindClassExpression) &&
		decl.Symbol() == symbol {
		return decl
	}
	for cur := decl.Parent; cur != nil; cur = cur.Parent {
		if locals := cur.Locals(); locals != nil && locals.Get(name) == symbol {
			return cur
		}
		if owner := cur.Symbol(); owner != nil && owner.Exports() != nil {
			if owner.Exports().Get(name) == symbol || owner.Exports().Get(ast.InternalSymbolNameDefault) == symbol {
				return cur
			}
		}
	}
	return nil
}

func (tracker *Tracker) staticPropertyName(node *ast.Node) (string, bool) {
	if node != nil && (node.Kind == ast.KindComputedPropertyName || node.Kind == ast.KindNoSubstitutionTemplateLiteral) {
		return tracker.propertyNames().EvalPropertyName(node)
	}
	return utils.GetStaticPropertyName(node)
}

func (tracker *Tracker) propertyNames() *staticeval.StaticStringEvaluator {
	if tracker.propertyEvaluator == nil {
		if tracker.aliases != possibleAliases {
			tracker.propertyEvaluator = staticeval.NewStaticStringEvaluatorForLiteralKeys()
		} else {
			tracker.propertyEvaluator = staticeval.NewStaticStringEvaluatorWithoutScope()
		}
	}
	return tracker.propertyEvaluator
}

func (tracker *Tracker) isGlobalReference(identifier *ast.Node) bool {
	if tracker.ctx.Refs != nil {
		return tracker.ctx.Refs.IsGlobalReference(identifier)
	}
	return !utils.IsShadowed(identifier, identifier.Text())
}

func referenceValuePassesThrough(node *ast.Node, parent *ast.Node) bool {
	if ast.IsOuterExpression(parent, ast.OEKParentheses|ast.OEKAssertions|ast.OEKExpressionsWithTypeArguments) {
		return parent.Expression() == node
	}
	if parent.Kind == ast.KindConditionalExpression {
		conditional := parent.AsConditionalExpression()
		return conditional.WhenTrue == node || conditional.WhenFalse == node
	}
	if parent.Kind == ast.KindBinaryExpression {
		binary := parent.AsBinaryExpression()
		if binary == nil || binary.OperatorToken == nil {
			return false
		}
		if ast.IsLogicalOrCoalescingBinaryOperator(binary.OperatorToken.Kind) {
			return binary.Left == node || binary.Right == node
		}
		return binary.OperatorToken.Kind == ast.KindCommaToken && binary.Right == node
	}
	return false
}
