package no_restricted_syntax

import (
	_ "embed"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/languages/js/estree"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

//go:embed no_restricted_syntax.schema.json
var schemaJSON []byte

var estreeBuilderPool = sync.Pool{
	New: func() any {
		return new(estree.Builder)
	},
}

// NoRestrictedSyntaxRule is the rslint port of ESLint's `no-restricted-syntax`.
//
// Configuration mirrors ESLint: the rule accepts a list of selector strings or
// `{ selector, message? }` objects. Selectors are evaluated against a scoped
// read-only TSESTree projected by internal/languages/js/estree so every JS,
// JSX, and TypeScript ESTree node, field, and parent-child relation matches
// upstream ESLint + @typescript-eslint/parser semantics.
//
// https://eslint.org/docs/latest/rules/no-restricted-syntax
var NoRestrictedSyntaxRule = rule.Rule{
	Name:   "no-restricted-syntax",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		return runNoRestrictedSyntax(ctx, options, nil)
	},
}

func runNoRestrictedSyntax(ctx rule.RuleContext, options []any, guardVisits *int) rule.RuleListeners {
	plan := cachedRulePlanForSlice(options)
	if plan.empty {
		return nil
	}
	if plan.hasUnconstrainedEager {
		evaluateFile(ctx, plan)
		return nil
	}
	guardedSatisfied := false
	if len(plan.eagerGroups) > 0 {
		var scan fileGuardScan
		matched := plan.evalFileGuards(ctx.SourceFile, plan.eagerGroups, &scan)
		if guardVisits != nil {
			*guardVisits += scan.visits
		}
		if matched {
			evaluateFile(ctx, plan)
			return nil
		}
		// evalFileGuards returned false, so scan completed a full AST walk of
		// ctx.SourceFile. Reuse presentKinds and seenIdentifiers directly for
		// guardedGroups without walking ctx.SourceFile a second time.
		if len(plan.guardedGroups) > 0 {
			if !anyGroupMatches(plan.guardedGroups, &scan.presentKinds, scan.seenIdentifiers) {
				if len(plan.unconstrainedTriggerKinds) == 0 {
					return nil
				}
				return registerUnconstrainedTriggers(ctx, plan, plan.unconstrainedTriggerKinds)
			}
			guardedSatisfied = true
		}
	}
	if len(plan.unconstrainedTriggerKinds) == 0 && len(plan.guardedTriggerKinds) == 0 {
		return nil
	}
	if guardedSatisfied {
		return registerUnconstrainedTriggers(ctx, plan, plan.unconstrainedTriggerKinds, plan.guardedTriggerKinds)
	}
	return registerPlanTriggers(ctx, plan, guardVisits)
}

func registerUnconstrainedTriggers(ctx rule.RuleContext, plan *rulePlan, kindSlices ...[]ast.Kind) rule.RuleListeners {
	total := 0
	for _, s := range kindSlices {
		total += len(s)
	}
	if total == 0 {
		return nil
	}
	listeners := make(rule.RuleListeners, total)
	ran := false
	trigger := func(*ast.Node) {
		if ran {
			return
		}
		ran = true
		evaluateFile(ctx, plan)
	}
	for _, s := range kindSlices {
		for _, kind := range s {
			listeners[kind] = trigger
		}
	}
	return listeners
}

func registerPlanTriggers(ctx rule.RuleContext, plan *rulePlan, guardVisits *int) rule.RuleListeners {
	if len(plan.guardedTriggerKinds) == 0 {
		return registerUnconstrainedTriggers(ctx, plan, plan.unconstrainedTriggerKinds)
	}
	ran := false
	totalKinds := len(plan.unconstrainedTriggerKinds) + len(plan.guardedTriggerKinds)
	listeners := make(rule.RuleListeners, totalKinds)

	if len(plan.unconstrainedTriggerKinds) > 0 {
		unconstrainedTrigger := func(*ast.Node) {
			if ran {
				return
			}
			ran = true
			evaluateFile(ctx, plan)
		}
		for _, kind := range plan.unconstrainedTriggerKinds {
			listeners[kind] = unconstrainedTrigger
		}
	}

	guardChecked := false
	guardTrigger := func(*ast.Node) {
		if ran || guardChecked {
			return
		}
		guardChecked = true
		var scan fileGuardScan
		matched := plan.evalFileGuards(ctx.SourceFile, plan.guardedGroups, &scan)
		if guardVisits != nil {
			*guardVisits += scan.visits
		}
		if !matched {
			return
		}
		ran = true
		evaluateFile(ctx, plan)
	}
	for _, kind := range plan.guardedTriggerKinds {
		listeners[kind] = guardTrigger
	}

	return listeners
}

func evaluateFile(ctx rule.RuleContext, plan *rulePlan) {
	builder, ok := estreeBuilderPool.Get().(*estree.Builder)
	if !ok {
		builder = new(estree.Builder)
	}
	defer func() {
		builder.Reset()
		estreeBuilderPool.Put(builder)
	}()
	_ = builder.WithTree(ctx.SourceFile, estree.TreeOptions{
		SourceType: ctx.LanguageOptions.EffectiveSourceType(),
		TSESTree:   ctx.TypeServicesEnabled,
	}, func(tree *estree.Tree) {
		walkTree(tree, plan, &ctx)
	})
}

type walkFrame struct {
	id      estree.NodeID
	exiting bool
}

func walkTree(tree *estree.Tree, plan *rulePlan, ctx *rule.RuleContext) {
	root := tree.Root()
	if root == estree.NoNode {
		return
	}
	var memo *evalMemo
	if plan.hasMemo {
		memo = &evalMemo{}
	}
	var stackBuf [64]walkFrame
	var childBuf [32]estree.NodeID
	stack := append(stackBuf[:0], walkFrame{id: root})
	for len(stack) > 0 {
		frame := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		tid := tree.Type(frame.id)
		if frame.exiting {
			plan.exit[tid].evaluate(tree, frame.id, ctx, memo)
			continue
		}
		if bucket := plan.enter[tid]; bucket != nil {
			bucket.evaluate(tree, frame.id, ctx, memo)
		}
		if plan.exit[tid] != nil {
			stack = append(stack, walkFrame{id: frame.id, exiting: true})
		}
		children := tree.AppendChildren(frame.id, childBuf[:0])
		for i := len(children) - 1; i >= 0; i-- {
			stack = append(stack, walkFrame{id: children[i]})
		}
	}
}

// ruleEntry is a parsed option entry: the original selector string,
// the compiled selector tree, and the message (custom or default).
type ruleEntry struct {
	selector string
	compiled selector
	message  string
	exit     bool
}

func (e ruleEntry) formatMessage() string {
	return e.message
}

const (
	maxCachedRulePlans = 64
	kindBitsetWords    = (int(ast.KindCount) + 63) / 64
)

type kindBitset [kindBitsetWords]uint64

func (b *kindBitset) set(k ast.Kind) {
	if k < 0 {
		return
	}
	if w := int(k) >> 6; w < len(b) {
		b[w] |= uint64(1) << (uint(k) & 63)
	}
}

func (b *kindBitset) has(k ast.Kind) bool {
	if k < 0 {
		return false
	}
	w := int(k) >> 6
	return w < len(b) && (b[w]&(uint64(1)<<(uint(k)&63))) != 0
}

func (b *kindBitset) orWith(other *kindBitset) {
	for i := range b {
		b[i] |= other[i]
	}
}

func (b *kindBitset) intersects(other *kindBitset) bool {
	for i := range b {
		if b[i]&other[i] != 0 {
			return true
		}
	}
	return false
}

type identWordMask struct {
	word int
	mask uint64
}

// kindGuardedGroup pairs an AST trigger-kind set (or matchAllKinds for eager
// entries) with the identifier clauses of all selectors sharing that exact
// trigger-kind set, preventing an unrelated AST kind + unrelated identifier in
// the same file from cross-triggering ESTree construction.
type kindGuardedGroup struct {
	kinds           kindBitset
	matchAllKinds   bool
	singleIdentMask []uint64
	multiClauses    [][]identWordMask
}

type rulePlan struct {
	enter                     []*ruleBucket
	exit                      []*ruleBucket
	triggerKinds              []ast.Kind
	unconstrainedTriggerKinds []ast.Kind
	guardedTriggerKinds       []ast.Kind
	requiredIdentIDs          map[string]int
	numIdentWords             int
	eagerGroups               []kindGuardedGroup
	guardedGroups             []kindGuardedGroup
	hasUnconstrainedEager     bool
	eager                     bool
	empty                     bool
	hasMemo                   bool
}

type rulePlanSliceKey struct {
	// Holding *any keeps the options slice backing array live so its address
	// cannot be recycled for an unrelated configuration.
	first  *any
	length int
}

var emptyRulePlan = &rulePlan{empty: true}

var rulePlanSliceCache = struct {
	sync.RWMutex
	entries map[rulePlanSliceKey]*rulePlan
	keys    [maxCachedRulePlans]rulePlanSliceKey
	next    int
}{
	entries: make(map[rulePlanSliceKey]*rulePlan, maxCachedRulePlans),
}

var rulePlanCache = struct {
	sync.RWMutex
	entries map[string]*rulePlan
	order   []string
}{
	entries: make(map[string]*rulePlan),
	order:   make([]string, 0, maxCachedRulePlans),
}

func optionsCacheKey(options []any) (string, bool) {
	var sb strings.Builder
	for _, item := range options {
		switch x := item.(type) {
		case string:
			sb.WriteByte('S')
			sb.WriteString(strconv.Itoa(len(x)))
			sb.WriteByte(':')
			sb.WriteString(x)
		case map[string]any:
			sel, _ := x["selector"].(string)
			msg, _ := x["message"].(string)
			sb.WriteByte('O')
			sb.WriteString(strconv.Itoa(len(sel)))
			sb.WriteByte(':')
			sb.WriteString(sel)
			sb.WriteByte(':')
			sb.WriteString(strconv.Itoa(len(msg)))
			sb.WriteByte(':')
			sb.WriteString(msg)
		default:
			return "", false
		}
	}
	return sb.String(), true
}

func cachedRulePlanForSlice(options []any) *rulePlan {
	if len(options) == 0 {
		return emptyRulePlan
	}
	key := rulePlanSliceKey{
		first:  &options[0],
		length: len(options),
	}
	rulePlanSliceCache.RLock()
	plan, ok := rulePlanSliceCache.entries[key]
	rulePlanSliceCache.RUnlock()
	if ok {
		return plan
	}

	plan = cachedRulePlan(options)
	rulePlanSliceCache.Lock()
	if existing, ok := rulePlanSliceCache.entries[key]; ok {
		rulePlanSliceCache.Unlock()
		return existing
	}
	if len(rulePlanSliceCache.entries) == maxCachedRulePlans {
		delete(rulePlanSliceCache.entries, rulePlanSliceCache.keys[rulePlanSliceCache.next])
	}
	rulePlanSliceCache.entries[key] = plan
	rulePlanSliceCache.keys[rulePlanSliceCache.next] = key
	rulePlanSliceCache.next = (rulePlanSliceCache.next + 1) % maxCachedRulePlans
	rulePlanSliceCache.Unlock()
	return plan
}

func cachedRulePlan(options []any) *rulePlan {
	if len(options) == 0 {
		return emptyRulePlan
	}
	key, cacheable := optionsCacheKey(options)
	if !cacheable {
		return buildRulePlan(options)
	}

	rulePlanCache.RLock()
	plan := rulePlanCache.entries[key]
	rulePlanCache.RUnlock()
	if plan != nil {
		return plan
	}

	plan = buildRulePlan(options)
	rulePlanCache.Lock()
	if cached := rulePlanCache.entries[key]; cached != nil {
		rulePlanCache.Unlock()
		return cached
	}
	if len(rulePlanCache.order) == maxCachedRulePlans {
		oldest := rulePlanCache.order[0]
		delete(rulePlanCache.entries, oldest)
		copy(rulePlanCache.order, rulePlanCache.order[1:])
		rulePlanCache.order[len(rulePlanCache.order)-1] = key
	} else {
		rulePlanCache.order = append(rulePlanCache.order, key)
	}
	rulePlanCache.entries[key] = plan
	rulePlanCache.Unlock()
	return plan
}

type typeSet struct {
	all   bool
	types map[estree.TypeID]struct{}
}

func newTypeSet() *typeSet {
	return &typeSet{types: make(map[estree.TypeID]struct{})}
}

func (s *typeSet) clone() *typeSet {
	if s.all {
		return &typeSet{all: true}
	}
	cp := make(map[estree.TypeID]struct{}, len(s.types))
	for id := range s.types {
		cp[id] = struct{}{}
	}
	return &typeSet{types: cp}
}

func (s *typeSet) markAll() {
	s.all = true
	s.types = nil
}

func (s *typeSet) add(id estree.TypeID) {
	if s.all || id == estree.UnknownType {
		return
	}
	s.types[id] = struct{}{}
}

func (s *typeSet) unionWith(other *typeSet) {
	if s.all {
		return
	}
	if other.all {
		s.markAll()
		return
	}
	for id := range other.types {
		s.types[id] = struct{}{}
	}
}

func (s *typeSet) intersectWith(other *typeSet) {
	if other.all {
		return
	}
	if s.all {
		s.all = false
		s.types = make(map[estree.TypeID]struct{}, len(other.types))
		for id := range other.types {
			s.types[id] = struct{}{}
		}
		return
	}
	for id := range s.types {
		if _, ok := other.types[id]; !ok {
			delete(s.types, id)
		}
	}
}

// candidateTypes computes the exact ESLint nodeTypes dispatch set for sel.
// Selectors whose rightmost host is constrained to specific ESTree type names
// receive only those TypeIDs; unconstrained selectors (`*`, attributes, `:not`,
// `:has`, `:nth-child`, node classes) receive all=true.
func candidateTypes(sel selector) *typeSet {
	switch v := sel.(type) {
	case subjectSelector:
		return candidateTypes(v.Inner)
	case identifierSelector:
		s := newTypeSet()
		if v.Wildcard {
			s.markAll()
		} else if v.ExactTypeID != estree.UnknownType {
			s.add(v.ExactTypeID)
		}
		return s
	case compoundSelector:
		left := candidateTypes(v.Left)
		left.intersectWith(candidateTypes(v.Right))
		return left
	case classSelector:
		return candidateTypes(v.Inner)
	case attrSelector:
		return candidateTypes(v.Inner)
	case combinatorSelector:
		return candidateTypes(v.Right)
	case pseudoSelector:
		switch v.Name {
		case "is", "matches":
			s := newTypeSet()
			for _, arg := range v.Args {
				s.unionWith(candidateTypes(arg))
			}
			return s
		case "function":
			if v.ExactFunction {
				return classTypeSet(isFunctionType)
			}
			s := newTypeSet()
			s.markAll()
			return s
		default:
			// Match ESLint's analyzeSelector: only `:function` narrows
			// candidate node types; `:statement`, `:declaration`, `:expression`,
			// `:pattern`, `:not`, `:has`, and `:nth-*` must visit every node
			// type so reverse sibling subjects like `!A ~ :declaration` match
			// both sides identically to upstream ESLint.
			s := newTypeSet()
			s.markAll()
			return s
		}
	case combinedPseudo:
		left := candidateTypes(v.Inner)
		right := candidateTypes(v.Pseudo)
		left.intersectWith(right)
		return left
	case unionSelector:
		s := newTypeSet()
		for _, child := range v.Selectors {
			s.unionWith(candidateTypes(child))
		}
		return s
	}
	return newTypeSet()
}

func classTypeSet(table []bool) *typeSet {
	s := newTypeSet()
	for i, ok := range table {
		if ok {
			s.add(estree.TypeID(i))
		}
	}
	return s
}

func assignMemoIDs(sel selector, next *uint32) selector {
	switch v := sel.(type) {
	case subjectSelector:
		v.Inner = assignMemoIDs(v.Inner, next)
		return v
	case compoundSelector:
		v.Left = assignMemoIDs(v.Left, next)
		v.Right = assignMemoIDs(v.Right, next)
		return v
	case classSelector:
		v.Inner = assignMemoIDs(v.Inner, next)
		return v
	case attrSelector:
		v.Inner = assignMemoIDs(v.Inner, next)
		return v
	case combinatorSelector:
		v.Left = assignMemoIDs(v.Left, next)
		v.Right = assignMemoIDs(v.Right, next)
		switch v.Kind {
		case combDescendant:
			*next++
			v.memoID = *next
		case combSibling:
			*next++
			v.memoID = *next
			*next++ // reserve memoID+1 for reverse sibling direction
		}
		return v
	case relativeSelector:
		v.Inner = assignMemoIDs(v.Inner, next)
		return v
	case combinedPseudo:
		v.Inner = assignMemoIDs(v.Inner, next)
		v.Pseudo = assignPseudoMemoIDs(v.Pseudo, next)
		return v
	case pseudoSelector:
		return assignPseudoMemoIDs(v, next)
	case unionSelector:
		selectors := make([]selector, len(v.Selectors))
		for i, child := range v.Selectors {
			selectors[i] = assignMemoIDs(child, next)
		}
		v.Selectors = selectors
		return v
	}
	return sel
}

func assignPseudoMemoIDs(v pseudoSelector, next *uint32) pseudoSelector {
	if len(v.Args) > 0 {
		args := make([]selector, len(v.Args))
		for i, arg := range v.Args {
			args[i] = assignMemoIDs(arg, next)
		}
		v.Args = args
	}
	if v.Name == "has" {
		*next++
		v.memoID = *next
	}
	return v
}

func buildRulePlan(options []any) *rulePlan {
	entries := parseRuleOptions(options)
	entries = deduplicateRuleEntries(entries)
	sortRuleEntries(entries)
	if len(entries) == 0 {
		return emptyRulePlan
	}

	var memoCounter uint32
	for i := range entries {
		entries[i].compiled = assignMemoIDs(entries[i].compiled, &memoCounter)
	}

	type parsedEntryTrigger struct {
		guard        identGuard
		triggerKinds []ast.Kind
		eager        bool
	}

	typeCount := estree.TypeCount()
	enterPerType := make([][]ruleEntry, typeCount)
	exitPerType := make([][]ruleEntry, typeCount)
	hasAny := false
	parsedTriggers := make([]parsedEntryTrigger, 0, len(entries))

	for _, entry := range entries {
		targets := candidateTypes(entry.compiled)
		perType := enterPerType
		if entry.exit {
			perType = exitPerType
		}
		if targets.all {
			hasAny = true
			for i := range typeCount {
				perType[i] = append(perType[i], entry)
			}
		} else {
			for tid := range targets.types {
				hasAny = true
				perType[tid] = append(perType[tid], entry)
			}
		}
		if !targets.all && len(targets.types) == 0 {
			continue
		}

		for _, branch := range extractTriggerBranches(entry.compiled) {
			effectiveTargets := branch.targets.clone()
			effectiveTargets.intersectWith(targets)
			if effectiveTargets.all {
				parsedTriggers = append(parsedTriggers, parsedEntryTrigger{
					guard: branch.guard,
					eager: true,
				})
				continue
			}
			if len(effectiveTargets.types) == 0 {
				continue
			}
			entryEager := false
			var entryKinds []ast.Kind
			seenEntryKind := make(map[ast.Kind]struct{}, len(effectiveTargets.types))
			for tid := range effectiveTargets.types {
				if !entryEager {
					kinds, ok := estree.TriggerKinds(tid)
					if !ok {
						entryEager = true
						entryKinds = nil
					} else {
						for _, k := range kinds {
							if _, exists := seenEntryKind[k]; !exists {
								seenEntryKind[k] = struct{}{}
								entryKinds = append(entryKinds, k)
							}
						}
					}
				}
			}
			if entryEager || len(entryKinds) > 0 {
				parsedTriggers = append(parsedTriggers, parsedEntryTrigger{
					guard:        branch.guard,
					triggerKinds: entryKinds,
					eager:        entryEager,
				})
			}
		}
	}

	if !hasAny || len(parsedTriggers) == 0 {
		return emptyRulePlan
	}

	isConstrained := make([]bool, len(parsedTriggers))
	hasUnconstrainedEager := false
	for i := range parsedTriggers {
		et := &parsedTriggers[i]
		if isGuardConstrained(et.guard) {
			isConstrained[i] = true
		} else if et.eager {
			hasUnconstrainedEager = true
		}
	}

	var (
		identIDs                  map[string]int
		numIdentWords             int
		unconstrainedTriggerKinds []ast.Kind
		guardedTriggerKinds       []ast.Kind
		eagerGroups               []kindGuardedGroup
		guardedGroups             []kindGuardedGroup
	)
	if !hasUnconstrainedEager {
		unconstrainedSet := make(map[ast.Kind]struct{})
		for i := range parsedTriggers {
			et := &parsedTriggers[i]
			if et.eager || isConstrained[i] {
				continue
			}
			for _, k := range et.triggerKinds {
				if _, exists := unconstrainedSet[k]; !exists {
					unconstrainedSet[k] = struct{}{}
					unconstrainedTriggerKinds = append(unconstrainedTriggerKinds, k)
				}
			}
		}

		type pendingGroup struct {
			kinds         kindBitset
			matchAllKinds bool
			guard         identGuard
		}
		var pendingEager []pendingGroup
		var pendingGuarded []pendingGroup
		guardedSet := make(map[ast.Kind]struct{})
		for i := range parsedTriggers {
			et := &parsedTriggers[i]
			if !isConstrained[i] {
				continue
			}
			if et.eager {
				pendingEager = append(pendingEager, pendingGroup{
					matchAllKinds: true,
					guard:         et.guard,
				})
				continue
			}
			contributedGuardedKind := false
			var entryKindBits kindBitset
			for _, k := range et.triggerKinds {
				if _, isUnconstrained := unconstrainedSet[k]; isUnconstrained {
					continue
				}
				entryKindBits.set(k)
				contributedGuardedKind = true
				if _, exists := guardedSet[k]; !exists {
					guardedSet[k] = struct{}{}
					guardedTriggerKinds = append(guardedTriggerKinds, k)
				}
			}
			if contributedGuardedKind {
				pendingGuarded = append(pendingGuarded, pendingGroup{
					kinds: entryKindBits,
					guard: et.guard,
				})
			}
		}

		if len(pendingEager) > 0 || len(pendingGuarded) > 0 {
			identIDs = make(map[string]int)
			for i := range pendingEager {
				registerIdentGuardNames(pendingEager[i].guard, identIDs)
			}
			for i := range pendingGuarded {
				registerIdentGuardNames(pendingGuarded[i].guard, identIDs)
			}
			numIdentWords = (len(identIDs) + 63) / 64
			for i := range pendingEager {
				eagerGroups = mergeIntoGuardedGroup(eagerGroups, kindBitset{}, true, pendingEager[i].guard, identIDs, numIdentWords)
			}
			for i := range pendingGuarded {
				pg := &pendingGuarded[i]
				guardedGroups = mergeIntoGuardedGroup(guardedGroups, pg.kinds, false, pg.guard, identIDs, numIdentWords)
			}
		}
	}
	eager := hasUnconstrainedEager || len(eagerGroups) > 0
	var triggerKinds []ast.Kind
	if !eager {
		triggerKinds = slices.Concat(unconstrainedTriggerKinds, guardedTriggerKinds)
	}

	plan := &rulePlan{
		enter:                     make([]*ruleBucket, typeCount),
		exit:                      make([]*ruleBucket, typeCount),
		triggerKinds:              triggerKinds,
		unconstrainedTriggerKinds: unconstrainedTriggerKinds,
		guardedTriggerKinds:       guardedTriggerKinds,
		requiredIdentIDs:          identIDs,
		numIdentWords:             numIdentWords,
		eagerGroups:               eagerGroups,
		guardedGroups:             guardedGroups,
		hasUnconstrainedEager:     hasUnconstrainedEager,
		eager:                     eager,
		hasMemo:                   memoCounter > 0,
	}
	for i := range typeCount {
		if len(enterPerType[i]) > 0 {
			bucket := buildRuleBucket(enterPerType[i])
			plan.enter[i] = &bucket
		}
		if len(exitPerType[i]) > 0 {
			bucket := buildRuleBucket(exitPerType[i])
			plan.exit[i] = &bucket
		}
	}
	return plan
}

type ruleBucket struct {
	entries  []ruleEntry
	dispatch *stringAttrDispatch
}

const maxDispatchDepth = 4

type stringAttrDispatch struct {
	path            []pathSegment
	singleValue     string
	singleHits      []int
	byValue         map[string][]int
	fallback        []int
	next            *stringAttrDispatch
	hasNonStringKey bool
}

type dispatchAttr struct {
	path  []pathSegment
	key   string
	value string
}

type dispatchStat struct {
	path   []pathSegment
	count  int
	values map[string]struct{}
}

func buildRuleBucket(entries []ruleEntry) ruleBucket {
	bucket := ruleBucket{entries: entries}
	if len(entries) < 2 {
		return bucket
	}
	indices := make([]int, len(entries))
	for i := range indices {
		indices[i] = i
	}
	bucket.dispatch = buildStringDispatch(entries, indices, 0)
	return bucket
}

func buildStringDispatch(entries []ruleEntry, indices []int, depth int) *stringAttrDispatch {
	if len(indices) < 2 || depth >= maxDispatchDepth {
		return nil
	}

	stats := make(map[string]*dispatchStat)
	for _, entryIdx := range indices {
		attrs := collectDispatchAttrs(entries[entryIdx].compiled, nil)
		for index, attr := range attrs {
			duplicate := false
			for previous := range index {
				if attrs[previous].key == attr.key {
					duplicate = true
					break
				}
			}
			if duplicate {
				continue
			}
			stat := stats[attr.key]
			if stat == nil {
				stat = &dispatchStat{
					path:   attr.path,
					values: make(map[string]struct{}),
				}
				stats[attr.key] = stat
			}
			stat.count++
			stat.values[attr.value] = struct{}{}
		}
	}

	bestKey := ""
	bestCount, bestValues := 0, 0
	for key, stat := range stats {
		valueCount := len(stat.values)
		if stat.count > bestCount ||
			(stat.count == bestCount && valueCount > bestValues) ||
			(stat.count == bestCount && valueCount == bestValues && (bestKey == "" || key < bestKey)) {
			bestKey = key
			bestCount = stat.count
			bestValues = valueCount
		}
	}
	if bestCount < 2 {
		return nil
	}

	dispatch := &stringAttrDispatch{
		path:     stats[bestKey].path,
		fallback: make([]int, 0, len(indices)-bestCount),
	}
	for value := range stats[bestKey].values {
		if couldMatchNonString(value) {
			dispatch.hasNonStringKey = true
			break
		}
	}
	if bestValues == 1 {
		for value := range stats[bestKey].values {
			dispatch.singleValue = value
		}
		dispatch.singleHits = make([]int, 0, bestCount)
	} else {
		dispatch.byValue = make(map[string][]int, bestValues)
	}

	for _, entryIdx := range indices {
		value, ok := dispatchValueForPath(entries[entryIdx].compiled, bestKey)
		if !ok {
			dispatch.fallback = append(dispatch.fallback, entryIdx)
			continue
		}
		if dispatch.byValue == nil {
			dispatch.singleHits = append(dispatch.singleHits, entryIdx)
		} else {
			dispatch.byValue[value] = append(dispatch.byValue[value], entryIdx)
		}
	}
	if len(dispatch.fallback) >= 2 {
		if next := buildStringDispatch(entries, dispatch.fallback, depth+1); next != nil {
			dispatch.next = next
			dispatch.fallback = nil
		}
	}
	return dispatch
}

// couldMatchNonString reports whether expected could match valueAsString on
// any non-string, non-BigInt ValueKind (undefined, null, bool, number, RegExp,
// node/object, or list).
func couldMatchNonString(s string) bool {
	if s == "" || s == "undefined" || s == "null" || s == "true" || s == "false" || s == "NaN" || s == "Infinity" || s == "-Infinity" {
		return true
	}
	if s[0] == '/' || s[0] == '[' || s[0] == '-' || (s[0] >= '0' && s[0] <= '9') {
		return true
	}
	return strings.IndexByte(s, ',') >= 0
}

func collectDispatchAttrs(sel selector, attrs []dispatchAttr) []dispatchAttr {
	switch value := sel.(type) {
	case subjectSelector:
		return collectDispatchAttrs(value.Inner, attrs)
	case compoundSelector:
		attrs = collectDispatchAttrs(value.Left, attrs)
		return collectDispatchAttrs(value.Right, attrs)
	case attrSelector:
		attrs = collectDispatchAttrs(value.Inner, attrs)
		if value.Op == attrEqual && canDispatchPath(value.Path) {
			if expected, ok := exactStringValue(value.Value); ok {
				attrs = append(attrs, dispatchAttr{
					path:  value.Path,
					key:   pathKey(value.Path),
					value: expected,
				})
			}
		}
	case classSelector:
		return collectDispatchAttrs(value.Inner, attrs)
	case combinatorSelector:
		if hasReverseSiblingSubject(value) {
			return attrs
		}
		return collectDispatchAttrs(value.Right, attrs)
	case combinedPseudo:
		return collectDispatchAttrs(value.Inner, attrs)
	}
	return attrs
}

func canDispatchPath(path []pathSegment) bool {
	if len(path) == 0 {
		return false
	}
	for _, seg := range path {
		if seg.special == pathLength || seg.index >= 0 {
			return false
		}
	}
	last := path[len(path)-1]
	return last.raw == "name" || last.raw == "operator" || last.raw == "kind" || last.raw == "value" || last.special == pathType
}

func pathKey(path []pathSegment) string {
	if len(path) == 1 {
		return path[0].raw
	}
	var sb strings.Builder
	for i, seg := range path {
		if i > 0 {
			sb.WriteByte(0)
		}
		sb.WriteString(seg.raw)
	}
	return sb.String()
}

func exactStringValue(value attrValue) (string, bool) {
	switch value.Kind {
	case attrValueString:
		return value.Str, true
	case attrValueIdent:
		return value.Ident, true
	default:
		return "", false
	}
}

func dispatchValueForPath(sel selector, targetKey string) (string, bool) {
	for _, attr := range collectDispatchAttrs(sel, nil) {
		if attr.key == targetKey {
			return attr.value, true
		}
	}
	return "", false
}

func (d *stringAttrDispatch) lookup(tree *estree.Tree, id estree.NodeID) []int {
	val := lookupAttrPath(tree, id, d.path)
	var key string
	switch val.Kind {
	case estree.ValueString, estree.ValueBigInt:
		key = val.Str
	default:
		if !d.hasNonStringKey {
			return nil
		}
		key = valueAsString(tree, val)
	}
	if d.byValue == nil {
		if key == d.singleValue {
			return d.singleHits
		}
		return nil
	}
	return d.byValue[key]
}

func (bucket *ruleBucket) evaluate(tree *estree.Tree, id estree.NodeID, ctx *rule.RuleContext, memo *evalMemo) {
	d := bucket.dispatch
	if d == nil {
		for index := range bucket.entries {
			bucket.matchEntry(index, tree, id, ctx, memo)
		}
		return
	}

	if d.next == nil {
		hits := d.lookup(tree, id)
		if len(d.fallback) == 0 {
			for _, index := range hits {
				bucket.matchEntry(index, tree, id, ctx, memo)
			}
			return
		}
		if len(hits) == 0 {
			for _, index := range d.fallback {
				bucket.matchEntry(index, tree, id, ctx, memo)
			}
			return
		}
		// Merge fallback and hits in ESLint specificity order.
		left, right := 0, 0
		for left < len(d.fallback) || right < len(hits) {
			var index int
			switch {
			case right == len(hits):
				index = d.fallback[left]
				left++
			case left == len(d.fallback):
				index = hits[right]
				right++
			case d.fallback[left] < hits[right]:
				index = d.fallback[left]
				left++
			default:
				index = hits[right]
				right++
			}
			bucket.matchEntry(index, tree, id, ctx, memo)
		}
		return
	}

	var matchedBuf [16]int
	matched := matchedBuf[:0]
	for cur := d; cur != nil; cur = cur.next {
		matched = append(matched, cur.lookup(tree, id)...)
		matched = append(matched, cur.fallback...)
	}
	if len(matched) > 1 {
		slices.Sort(matched)
	}
	for _, index := range matched {
		bucket.matchEntry(index, tree, id, ctx, memo)
	}
}

func (bucket *ruleBucket) matchEntry(index int, tree *estree.Tree, id estree.NodeID, ctx *rule.RuleContext, memo *evalMemo) {
	entry := &bucket.entries[index]
	if matchesSelector(entry.compiled, tree, id, estree.NoNode, memo) {
		ctx.ReportRange(tree.Range(id), rule.RuleMessage{
			Id:          "restrictedSyntax",
			Description: entry.message,
		})
	}
}

func deduplicateRuleEntries(entries []ruleEntry) []ruleEntry {
	if len(entries) < 2 {
		return entries
	}
	positions := make(map[string]int, len(entries))
	result := make([]ruleEntry, 0, len(entries))
	for _, entry := range entries {
		if index, ok := positions[entry.selector]; ok {
			result[index] = entry
			continue
		}
		positions[entry.selector] = len(result)
		result = append(result, entry)
	}
	return result
}

type selectorSpecificity struct {
	attributes  int
	identifiers int
}

func sortRuleEntries(entries []ruleEntry) {
	if len(entries) < 2 {
		return
	}
	specificities := make(map[string]selectorSpecificity, len(entries))
	for _, entry := range entries {
		specificities[entry.selector] = analyzeSelectorSpecificity(entry.compiled)
	}
	sort.Slice(entries, func(left, right int) bool {
		a := specificities[entries[left].selector]
		b := specificities[entries[right].selector]
		if a.attributes != b.attributes {
			return a.attributes < b.attributes
		}
		if a.identifiers != b.identifiers {
			return a.identifiers < b.identifiers
		}
		return ecmascript.CompareStrings(entries[left].selector, entries[right].selector) < 0
	})
}

func analyzeSelectorSpecificity(sel selector) selectorSpecificity {
	var result selectorSpecificity
	var visit func(selector)
	visit = func(current selector) {
		switch value := current.(type) {
		case subjectSelector:
			visit(value.Inner)
		case identifierSelector:
			if !value.Wildcard {
				result.identifiers++
			}
		case compoundSelector:
			visit(value.Left)
			visit(value.Right)
		case attrSelector:
			visit(value.Inner)
			result.attributes++
		case classSelector:
			visit(value.Inner)
			result.attributes++
		case combinatorSelector:
			visit(value.Left)
			visit(value.Right)
		case combinedPseudo:
			visit(value.Inner)
			visitPseudoSpecificity(value.Pseudo, &result, visit)
		case pseudoSelector:
			visitPseudoSpecificity(value, &result, visit)
		case unionSelector:
			for _, child := range value.Selectors {
				visit(child)
			}
		}
	}
	visit(sel)
	return result
}

func visitPseudoSpecificity(value pseudoSelector, result *selectorSpecificity, visit func(selector)) {
	switch value.Name {
	case "is", "matches", "not":
		for _, child := range value.Args {
			visit(child)
		}
	case "nth-child", "nth-last-child":
		result.attributes++
		// ESLint deliberately does not include selectors nested inside :has().
	}
}

// parseRuleOptions turns the rule's options — a variadic list of selectors,
// each either a string or a `{ selector, message? }` object — into ruleEntry
// values. Selectors that fail to parse are silently dropped. This is a
// deliberate compatibility divergence from ESLint, whose config validation
// rejects the whole rule configuration for malformed selectors.
func parseRuleOptions(options []any) []ruleEntry {
	var entries []ruleEntry
	for _, item := range options {
		switch x := item.(type) {
		case string:
			entries = append(entries, buildEntryFromString(x))
		case map[string]interface{}:
			if e, ok := buildEntryFromObject(x); ok {
				entries = append(entries, e)
			}
		}
	}
	out := make([]ruleEntry, 0, len(entries))
	for _, e := range entries {
		if e.compiled != nil {
			out = append(out, e)
		}
	}
	return out
}

func buildEntryFromString(sel string) ruleEntry {
	compiled, exit, err := parseRuleSelector(sel)
	if err != nil {
		return ruleEntry{selector: sel}
	}
	return ruleEntry{selector: sel, compiled: compiled, message: defaultRuleMessage(sel), exit: exit}
}

func buildEntryFromObject(m map[string]interface{}) (ruleEntry, bool) {
	rawSel, _ := m["selector"].(string)
	if rawSel == "" {
		return ruleEntry{}, false
	}
	compiled, exit, err := parseRuleSelector(rawSel)
	if err != nil {
		return ruleEntry{}, false
	}
	msg, _ := m["message"].(string)
	if msg == "" {
		msg = defaultRuleMessage(rawSel)
	}
	return ruleEntry{selector: rawSel, compiled: compiled, message: msg, exit: exit}, true
}

func parseRuleSelector(sel string) (selector, bool, error) {
	exit := strings.HasSuffix(sel, ":exit")
	compiled, err := parseSelector(strings.TrimSuffix(sel, ":exit"))
	return compiled, exit, err
}

func defaultRuleMessage(selector string) string {
	return "Using '" + selector + "' is not allowed."
}

type requiredIdent struct {
	name string
}

const maxIdentGuardClauses = 16

// identGuard is a sound over-approximation of exact identifier names that must
// appear as Identifier or PrivateIdentifier AST nodes in SourceFile for a
// selector to match. Single-identifier alternatives are stored directly in
// singles (without DNF clause-expansion limits), while multi-identifier
// conjunctions are stored in clauses. When unconstrained is true, the selector
// cannot be skipped via the AST identifier pre-filter.
type identGuard struct {
	unconstrained bool
	singles       []string
	clauses       [][]requiredIdent
}

func unconstrainedIdentGuard() identGuard {
	return identGuard{unconstrained: true}
}

func singleIdentGuard(req requiredIdent) identGuard {
	return identGuard{singles: []string{req.name}}
}

func (g identGuard) totalAlternatives() int {
	return len(g.singles) + len(g.clauses)
}

func (g identGuard) clauseAt(idx int) []requiredIdent {
	if idx < len(g.singles) {
		return []requiredIdent{{name: g.singles[idx]}}
	}
	return g.clauses[idx-len(g.singles)]
}

func andIdentGuard(a, b identGuard) identGuard {
	if a.unconstrained {
		return b
	}
	if b.unconstrained {
		return a
	}
	totalA := a.totalAlternatives()
	totalB := b.totalAlternatives()
	if totalA == 0 {
		return b
	}
	if totalB == 0 {
		return a
	}
	if len(a.singles) == 1 && len(a.clauses) == 0 && len(b.singles) == 1 && len(b.clauses) == 0 {
		if a.singles[0] == b.singles[0] {
			return a
		}
		return identGuard{
			clauses: [][]requiredIdent{{{name: a.singles[0]}, {name: b.singles[0]}}},
		}
	}
	if totalA*totalB > maxIdentGuardClauses {
		// Sound over-approximation: (A && B) implies both A and B; retain the
		// more selective guard rather than dropping the filter.
		if totalB < totalA {
			return b
		}
		return a
	}
	var outSingles []string
	var outClauses [][]requiredIdent
	for ia := range totalA {
		ca := a.clauseAt(ia)
		for ib := range totalB {
			cb := b.clauseAt(ib)
			merged := make([]requiredIdent, 0, len(ca)+len(cb))
			merged = append(merged, ca...)
			for _, item := range cb {
				dup := false
				for _, existing := range ca {
					if existing.name == item.name {
						dup = true
						break
					}
				}
				if !dup {
					merged = append(merged, item)
				}
			}
			if len(merged) == 1 {
				if !slices.Contains(outSingles, merged[0].name) {
					outSingles = append(outSingles, merged[0].name)
				}
			} else if len(merged) > 1 {
				outClauses = append(outClauses, merged)
			}
		}
	}
	return identGuard{singles: outSingles, clauses: outClauses}
}

func orIdentGuards(children []identGuard) identGuard {
	if len(children) == 0 {
		return unconstrainedIdentGuard()
	}
	if len(children) == 1 {
		return children[0]
	}
	totalSingles := 0
	totalClauses := 0
	for i := range children {
		if children[i].unconstrained {
			return unconstrainedIdentGuard()
		}
		totalSingles += len(children[i].singles)
		totalClauses += len(children[i].clauses)
	}
	if totalClauses > maxIdentGuardClauses {
		return unconstrainedIdentGuard()
	}
	var outSingles []string
	if totalSingles > 0 {
		outSingles = make([]string, 0, totalSingles)
		if totalSingles <= 16 {
			for i := range children {
				for _, name := range children[i].singles {
					if !slices.Contains(outSingles, name) {
						outSingles = append(outSingles, name)
					}
				}
			}
		} else {
			seen := make(map[string]struct{}, totalSingles)
			for i := range children {
				for _, name := range children[i].singles {
					if _, exists := seen[name]; !exists {
						seen[name] = struct{}{}
						outSingles = append(outSingles, name)
					}
				}
			}
		}
	}
	var outClauses [][]requiredIdent
	if totalClauses > 0 {
		outClauses = make([][]requiredIdent, 0, totalClauses)
		for i := range children {
			outClauses = append(outClauses, children[i].clauses...)
		}
	}
	return identGuard{singles: outSingles, clauses: outClauses}
}

type selectorBranch struct {
	targets *typeSet
	guard   identGuard
}

// matchableNodeTypes computes a sound over-approximation of every ESTree TypeID
// on which matchesSelector(sel, tree, id, ...) can possibly return true.
// Unlike candidateTypes (which mirrors ESLint's case-sensitive nodeTypes
// listener registration and rightmost-only combinator dispatch),
// matchableNodeTypes honors case-insensitive identifierSelector.TypeID and
// reverse-direction sibling subjects (`!A ~ B` and `A + !B`) so branch-level
// pre-filtering never drops a branch that can match a node admitted by another
// alternative in the same selector.
func matchableNodeTypes(sel selector) *typeSet {
	switch v := sel.(type) {
	case subjectSelector:
		return matchableNodeTypes(v.Inner)
	case identifierSelector:
		s := newTypeSet()
		if v.Wildcard {
			s.markAll()
		} else if v.TypeID != estree.UnknownType {
			s.add(v.TypeID)
		}
		return s
	case compoundSelector:
		left := matchableNodeTypes(v.Left)
		left.intersectWith(matchableNodeTypes(v.Right))
		return left
	case classSelector:
		return matchableNodeTypes(v.Inner)
	case attrSelector:
		return matchableNodeTypes(v.Inner)
	case combinatorSelector:
		s := matchableNodeTypes(v.Right)
		if hasReverseSiblingSubject(v) {
			s.unionWith(matchableNodeTypes(v.Left))
		}
		return s
	case combinedPseudo:
		left := matchableNodeTypes(v.Inner)
		left.intersectWith(matchablePseudoTypes(v.Pseudo))
		return left
	case pseudoSelector:
		return matchablePseudoTypes(v)
	case unionSelector:
		s := newTypeSet()
		for _, child := range v.Selectors {
			s.unionWith(matchableNodeTypes(child))
		}
		return s
	}
	return newTypeSet()
}

func matchablePseudoTypes(p pseudoSelector) *typeSet {
	switch p.Name {
	case "is", "matches":
		s := newTypeSet()
		for _, arg := range p.Args {
			s.unionWith(matchableNodeTypes(arg))
		}
		return s
	default:
		s := newTypeSet()
		s.markAll()
		return s
	}
}

func extractPseudoBranches(p pseudoSelector) []selectorBranch {
	if p.Name == "is" || p.Name == "matches" {
		var out []selectorBranch
		for _, arg := range p.Args {
			out = append(out, extractTriggerBranches(arg)...)
		}
		return out
	}
	return []selectorBranch{{
		targets: matchablePseudoTypes(p),
		guard:   extractPseudoIdentGuard(p),
	}}
}

func combineConjunctiveBranches(left, right []selectorBranch, whole selector) []selectorBranch {
	if len(left) == 0 || len(right) == 0 {
		return nil
	}
	if len(left) == 1 || len(right) == 1 || len(left)*len(right) <= 64 {
		out := make([]selectorBranch, 0, len(left)*len(right))
		for _, lb := range left {
			for _, rb := range right {
				t := lb.targets.clone()
				t.intersectWith(rb.targets)
				if !t.all && len(t.types) == 0 {
					continue
				}
				out = append(out, selectorBranch{
					targets: t,
					guard:   andIdentGuard(lb.guard, rb.guard),
				})
			}
		}
		return out
	}
	return []selectorBranch{{
		targets: matchableNodeTypes(whole),
		guard:   extractIdentGuard(whole),
	}}
}

// extractTriggerBranches decomposes selector disjunctions (comma selector lists,
// `:matches` / `:is` pseudos, and reverse-direction sibling subjects) into
// per-alternative (matchableNodeTypes, identGuard) pairs so equivalent comma,
// `:matches()`, and separate-entry configurations bind each required-identifier
// guard strictly to its own AST trigger kinds without dropping case-insensitive
// or reverse-sibling matches.
func extractTriggerBranches(sel selector) []selectorBranch {
	switch v := sel.(type) {
	case subjectSelector:
		return extractTriggerBranches(v.Inner)
	case unionSelector:
		var out []selectorBranch
		for _, child := range v.Selectors {
			out = append(out, extractTriggerBranches(child)...)
		}
		return out
	case pseudoSelector:
		return extractPseudoBranches(v)
	case attrSelector:
		inner := extractTriggerBranches(v.Inner)
		if req, ok := extractAttrRequiredIdent(v); ok {
			reqGuard := singleIdentGuard(req)
			for i := range inner {
				inner[i].guard = andIdentGuard(inner[i].guard, reqGuard)
			}
		}
		return inner
	case classSelector:
		return extractTriggerBranches(v.Inner)
	case combinedPseudo:
		return combineConjunctiveBranches(
			extractTriggerBranches(v.Inner),
			extractPseudoBranches(v.Pseudo),
			v,
		)
	case compoundSelector:
		return combineConjunctiveBranches(
			extractTriggerBranches(v.Left),
			extractTriggerBranches(v.Right),
			v,
		)
	case combinatorSelector:
		leftGuard := extractIdentGuard(v.Left)
		right := extractTriggerBranches(v.Right)
		for i := range right {
			right[i].guard = andIdentGuard(leftGuard, right[i].guard)
		}
		if !hasReverseSiblingSubject(v) {
			return right
		}
		rightGuard := extractIdentGuard(v.Right)
		left := extractTriggerBranches(v.Left)
		for i := range left {
			left[i].guard = andIdentGuard(left[i].guard, rightGuard)
		}
		return append(right, left...)
	}
	return []selectorBranch{{
		targets: matchableNodeTypes(sel),
		guard:   extractIdentGuard(sel),
	}}
}

func extractIdentGuard(sel selector) identGuard {
	switch v := sel.(type) {
	case subjectSelector:
		return extractIdentGuard(v.Inner)
	case compoundSelector:
		return andIdentGuard(extractIdentGuard(v.Left), extractIdentGuard(v.Right))
	case classSelector:
		return extractIdentGuard(v.Inner)
	case attrSelector:
		g := extractIdentGuard(v.Inner)
		if req, ok := extractAttrRequiredIdent(v); ok {
			g = andIdentGuard(g, singleIdentGuard(req))
		}
		return g
	case combinatorSelector:
		return andIdentGuard(extractIdentGuard(v.Left), extractIdentGuard(v.Right))
	case relativeSelector:
		return extractIdentGuard(v.Inner)
	case combinedPseudo:
		return andIdentGuard(extractIdentGuard(v.Inner), extractPseudoIdentGuard(v.Pseudo))
	case pseudoSelector:
		return extractPseudoIdentGuard(v)
	case unionSelector:
		if len(v.Selectors) == 0 {
			return unconstrainedIdentGuard()
		}
		guards := make([]identGuard, 0, len(v.Selectors))
		for _, child := range v.Selectors {
			g := extractIdentGuard(child)
			if g.unconstrained {
				return g
			}
			guards = append(guards, g)
		}
		return orIdentGuards(guards)
	default:
		return unconstrainedIdentGuard()
	}
}

func extractPseudoIdentGuard(p pseudoSelector) identGuard {
	switch p.Name {
	case "is", "matches", "has":
		if len(p.Args) == 0 {
			return unconstrainedIdentGuard()
		}
		guards := make([]identGuard, 0, len(p.Args))
		for _, arg := range p.Args {
			g := extractIdentGuard(arg)
			if g.unconstrained {
				return g
			}
			guards = append(guards, g)
		}
		return orIdentGuards(guards)
	default:
		return unconstrainedIdentGuard()
	}
}

func extractAttrRequiredIdent(a attrSelector) (requiredIdent, bool) {
	if a.Op != attrEqual || len(a.Path) == 0 {
		return requiredIdent{}, false
	}
	last := a.Path[len(a.Path)-1]
	if last.special != pathNormal || last.index != -1 || last.raw != "name" {
		return requiredIdent{}, false
	}
	expected, ok := exactStringValue(a.Value)
	if !ok || isExcludedRequiredIdentName(expected) {
		return requiredIdent{}, false
	}
	return requiredIdent{name: expected}, true
}

// isExcludedRequiredIdentName rejects string values that an attribute path
// ending in `.name` can produce in ESTree without a corresponding
// ast.KindIdentifier or ast.KindPrivateIdentifier token in SourceFile:
//   - "" (missing error-recovery identifier)
//   - "null" / "undefined" (esquery path short-circuit or missing field)
//   - "[object Object]" (Node-valued `.name`, e.g. JSXOpeningElement.name)
//   - keyword tokens projected as ESTree Identifier/JSXIdentifier nodes:
//     import.meta ("import"), new.target ("new"), class constructor
//     ("constructor"), TSImportType attributes ("with", "assert"), and
//     JSX <this.Foo /> ("this").
func isExcludedRequiredIdentName(s string) bool {
	switch s {
	case "", "null", "undefined", "[object Object]",
		"import", "new", "constructor", "with", "assert", "this":
		return true
	default:
		return false
	}
}

func isGuardConstrained(guard identGuard) bool {
	if guard.unconstrained || (len(guard.singles) == 0 && len(guard.clauses) == 0) {
		return false
	}
	for _, clause := range guard.clauses {
		if len(clause) == 0 {
			return false
		}
	}
	return true
}

func registerIdentGuardNames(guard identGuard, identIDs map[string]int) {
	for _, name := range guard.singles {
		if _, exists := identIDs[name]; !exists {
			identIDs[name] = len(identIDs)
		}
	}
	for _, clause := range guard.clauses {
		for _, req := range clause {
			if _, exists := identIDs[req.name]; !exists {
				identIDs[req.name] = len(identIDs)
			}
		}
	}
}

func compileMultiIdentClause(clause []requiredIdent, identIDs map[string]int) []identWordMask {
	out := make([]identWordMask, 0, len(clause))
	for _, req := range clause {
		id := identIDs[req.name]
		word := id >> 6
		bit := uint64(1) << (uint(id) & 63)
		merged := false
		for i := range out {
			if out[i].word == word {
				out[i].mask |= bit
				merged = true
				break
			}
		}
		if !merged {
			out = append(out, identWordMask{word: word, mask: bit})
		}
	}
	return out
}

func mergeIntoGuardedGroup(
	groups []kindGuardedGroup,
	kinds kindBitset,
	matchAllKinds bool,
	guard identGuard,
	identIDs map[string]int,
	numIdentWords int,
) []kindGuardedGroup {
	idx := -1
	for i := range groups {
		if groups[i].matchAllKinds == matchAllKinds && groups[i].kinds == kinds {
			idx = i
			break
		}
	}
	if idx < 0 {
		groups = append(groups, kindGuardedGroup{
			kinds:         kinds,
			matchAllKinds: matchAllKinds,
		})
		idx = len(groups) - 1
	}
	g := &groups[idx]
	if len(guard.singles) > 0 {
		if g.singleIdentMask == nil {
			g.singleIdentMask = make([]uint64, numIdentWords)
		}
		for _, name := range guard.singles {
			id := identIDs[name]
			g.singleIdentMask[id>>6] |= uint64(1) << (uint(id) & 63)
		}
	}
	for _, clause := range guard.clauses {
		compiled := compileMultiIdentClause(clause, identIDs)
		if len(compiled) == 1 && (compiled[0].mask&(compiled[0].mask-1)) == 0 {
			if g.singleIdentMask == nil {
				g.singleIdentMask = make([]uint64, numIdentWords)
			}
			g.singleIdentMask[compiled[0].word] |= compiled[0].mask
			continue
		}
		g.multiClauses = append(g.multiClauses, compiled)
	}
	return groups
}

func multiClauseSatisfied(clause []identWordMask, seenIdentifiers []uint64) bool {
	for _, wm := range clause {
		if seenIdentifiers[wm.word]&wm.mask != wm.mask {
			return false
		}
	}
	return true
}

func (g *kindGuardedGroup) matchesFile(presentKinds *kindBitset, seenIdentifiers []uint64) bool {
	if !g.matchAllKinds && !g.kinds.intersects(presentKinds) {
		return false
	}
	for w, mask := range g.singleIdentMask {
		if seenIdentifiers[w]&mask != 0 {
			return true
		}
	}
	for _, clause := range g.multiClauses {
		if multiClauseSatisfied(clause, seenIdentifiers) {
			return true
		}
	}
	return false
}

func anyGroupMatches(groups []kindGuardedGroup, presentKinds *kindBitset, seenIdentifiers []uint64) bool {
	for i := range groups {
		if groups[i].matchesFile(presentKinds, seenIdentifiers) {
			return true
		}
	}
	return false
}

type fileGuardScan struct {
	presentKinds    kindBitset
	stackWords      [4]uint64
	seenIdentifiers []uint64
	visits          int
}

// matchesFileGuards walks only AST nodes in sf (skipping string/numeric literals
// without reading their source bytes and without calling SourceFile.HasIdentifier,
// which would permanently retain a literal+identifier Set on SourceFile),
// stopping immediately as soon as a single-identifier guard and one of its
// trigger kinds are both observed, and otherwise evaluating compound clauses
// once in O(clauses) after the walk.
func (p *rulePlan) matchesFileGuards(sf *ast.SourceFile, groups []kindGuardedGroup) bool {
	var scan fileGuardScan
	return p.evalFileGuards(sf, groups, &scan)
}

func (p *rulePlan) evalFileGuards(sf *ast.SourceFile, groups []kindGuardedGroup, scan *fileGuardScan) bool {
	if len(groups) == 0 || p.numIdentWords == 0 || sf == nil || sf.AsNode().Kind != ast.KindSourceFile {
		return true
	}
	scan.presentKinds = kindBitset{}
	scan.presentKinds.set(ast.KindSourceFile)
	if p.numIdentWords <= len(scan.stackWords) {
		clear(scan.stackWords[:])
		scan.seenIdentifiers = scan.stackWords[:p.numIdentWords]
	} else {
		scan.seenIdentifiers = make([]uint64, p.numIdentWords)
	}

	var pendingKinds kindBitset
	hasPendingKinds := false
	matched := false
	localVisits := 0

	onRequiredIdent := func(name string) bool {
		id, ok := p.requiredIdentIDs[name]
		if !ok {
			return false
		}
		word := id >> 6
		bit := uint64(1) << (uint(id) & 63)
		if scan.seenIdentifiers[word]&bit != 0 {
			return false
		}
		scan.seenIdentifiers[word] |= bit
		for i := range groups {
			g := &groups[i]
			if word < len(g.singleIdentMask) && g.singleIdentMask[word]&bit != 0 {
				if g.matchAllKinds || g.kinds.intersects(&scan.presentKinds) {
					matched = true
					return true
				}
				pendingKinds.orWith(&g.kinds)
				hasPendingKinds = true
			}
		}
		return false
	}

	var visit func(*ast.Node) bool
	visit = func(n *ast.Node) bool {
		localVisits++
		scan.presentKinds.set(n.Kind)
		if hasPendingKinds && pendingKinds.has(n.Kind) {
			matched = true
			return true
		}
		switch n.Kind {
		case ast.KindIdentifier:
			return onRequiredIdent(n.AsIdentifier().Text)
		case ast.KindPrivateIdentifier:
			return onRequiredIdent(strings.TrimPrefix(n.AsPrivateIdentifier().Text, "#"))
		}
		return n.ForEachChild(visit)
	}
	sf.AsNode().ForEachChild(visit)
	scan.visits = localVisits
	if matched {
		return true
	}
	return anyGroupMatches(groups, &scan.presentKinds, scan.seenIdentifiers)
}
