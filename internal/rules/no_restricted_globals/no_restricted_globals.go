package no_restricted_globals

import (
	_ "embed"
	"fmt"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed no_restricted_globals.schema.json
var schemaJSON []byte

// https://eslint.org/docs/latest/rules/no-restricted-globals

var defaultGlobalObjects = []string{"globalThis", "self", "window"}

// globalEntry records the optional custom message configured for a
// restricted global name.
type globalEntry struct {
	hasMessage bool
	message    string
}

const maxTextScanNames = 8

type sourceBindingState uint8

const (
	// Declaration state (whether ctx.Globals.Access(name).IsDeclared() is true).
	// Zero value means declaration has not been checked yet (large-set lazy path).
	bindingDeclChecked sourceBindingState = 1 << iota
	bindingDeclared
)

// parsedConfig holds immutable rule configuration shared across files via
// rule.CachedByOptions. Per-file global declaration and shadowing states live
// separately inside each Run invocation.
type parsedConfig struct {
	restrictedGlobals map[string]globalEntry
	checkGlobalObject bool
	globalObjects     map[string]int
	globalObjectNames []string
}

func parseOptions(ctx rule.RuleContext, optionsList []any) parsedConfig {
	if len(optionsList) == 0 {
		return parsedConfig{}
	}
	return rule.CachedByOptions(ctx, optionsList, func() parsedConfig {
		isGlobalsObject := false
		var globalsObjectMap map[string]interface{}
		if m, ok := optionsList[0].(map[string]interface{}); ok {
			if _, has := m["globals"]; has {
				isGlobalsObject = true
				globalsObjectMap = m
			}
		}

		var rawGlobals []interface{}
		checkGlobalObject := false
		var userGlobalObjects []string
		if isGlobalsObject {
			if g, ok := globalsObjectMap["globals"].([]interface{}); ok {
				rawGlobals = g
			}
			if b, ok := globalsObjectMap["checkGlobalObject"].(bool); ok {
				checkGlobalObject = b
			}
			if list, ok := globalsObjectMap["globalObjects"].([]interface{}); ok {
				for _, item := range list {
					if s, ok := item.(string); ok {
						userGlobalObjects = append(userGlobalObjects, s)
					}
				}
			}
		} else {
			rawGlobals = optionsList
		}

		restrictedGlobals := make(map[string]globalEntry, len(rawGlobals))
		for _, item := range rawGlobals {
			switch v := item.(type) {
			case string:
				if v == "" {
					continue
				}
				restrictedGlobals[v] = globalEntry{}
			case map[string]interface{}:
				name, _ := v["name"].(string)
				if name == "" {
					continue
				}
				if msg, ok := v["message"].(string); ok {
					restrictedGlobals[name] = globalEntry{hasMessage: true, message: msg}
				} else {
					restrictedGlobals[name] = globalEntry{}
				}
			}
		}

		var globalObjects map[string]int
		var globalObjectNames []string
		if checkGlobalObject {
			capHint := len(defaultGlobalObjects) + len(userGlobalObjects)
			globalObjects = make(map[string]int, capHint)
			globalObjectNames = make([]string, 0, capHint)
			addGlobalObject := func(name string) {
				if _, exists := globalObjects[name]; exists {
					return
				}
				globalObjects[name] = len(globalObjectNames)
				globalObjectNames = append(globalObjectNames, name)
			}
			for _, name := range defaultGlobalObjects {
				addGlobalObject(name)
			}
			for _, name := range userGlobalObjects {
				addGlobalObject(name)
			}
		}

		return parsedConfig{
			restrictedGlobals: restrictedGlobals,
			checkGlobalObject: checkGlobalObject,
			globalObjects:     globalObjects,
			globalObjectNames: globalObjectNames,
		}
	})
}

// sourceMayUseRestrictedGlobal cheaply skips files that cannot reference any
// configured restricted global when the candidate set is small enough for a
// zero-allocation batched text scan. Large sets (e.g. confusing-browser-globals
// or many custom globalObjects) skip upfront full-file scans and rely directly
// on the shared linter identifier pass.
func sourceMayUseRestrictedGlobal(
	sourceFile *ast.SourceFile,
	restrictedGlobals map[string]globalEntry,
) bool {
	if sourceFile == nil || sourceFile.AsNode().Kind != ast.KindSourceFile {
		return true
	}
	if len(restrictedGlobals) > maxTextScanNames {
		return true
	}
	var buf [maxTextScanNames]string
	n := 0
	for name := range restrictedGlobals {
		buf[n] = name
		n++
	}
	return utils.SourceFileMayHaveAnyIdentifier(sourceFile, buf[:n]...)
}

// globalObjectTracker holds per-file declaration state for configured global
// objects (e.g. window, self, globalThis). On small candidate sets it is
// allocated only when at least one configured global object may appear and is
// declared; on large sets it resolves ctx.Globals.Access lazily on the first
// matching identifier reference.
type globalObjectTracker struct {
	globals           rule.Globals
	globalObjects     map[string]int
	globalObjectNames []string
	stateBuf          [maxTextScanNames]sourceBindingState
	bindingStates     []sourceBindingState
}

func newGlobalObjectTracker(
	ctx rule.RuleContext,
	cfg parsedConfig,
	initialStates []sourceBindingState,
) *globalObjectTracker {
	tracker := &globalObjectTracker{
		globals:           ctx.Globals,
		globalObjects:     cfg.globalObjects,
		globalObjectNames: cfg.globalObjectNames,
	}
	if len(initialStates) > 0 {
		states := tracker.ensureBindingStates()
		copy(states, initialStates)
	}
	return tracker
}

func (t *globalObjectTracker) ensureBindingStates() []sourceBindingState {
	if t.bindingStates == nil {
		n := len(t.globalObjectNames)
		if n <= len(t.stateBuf) {
			t.bindingStates = t.stateBuf[:n]
		} else {
			t.bindingStates = make([]sourceBindingState, n)
		}
	}
	return t.bindingStates
}

func (t *globalObjectTracker) isKnownUndeclared(idx int) bool {
	if t.bindingStates == nil {
		return false
	}
	s := t.bindingStates[idx]
	return s&bindingDeclChecked != 0 && s&bindingDeclared == 0
}

func (t *globalObjectTracker) isDeclared(name string, idx int) bool {
	states := t.ensureBindingStates()
	s := states[idx]
	if s&bindingDeclChecked == 0 {
		s |= bindingDeclChecked
		if t.globals.Access(name).IsDeclared() {
			s |= bindingDeclared
		}
		states[idx] = s
	}
	return s&bindingDeclared != 0
}

// isPrevChildIndependentScope reports whether utils.IsShadowed starting from
// any direct child of scope depends solely on (scope, name) and never inspects
// which direct child was entered from.
func isPrevChildIndependentScope(scope *ast.Node) bool {
	if scope == nil {
		return false
	}
	switch scope.Kind {
	case ast.KindSourceFile,
		ast.KindBlock,
		ast.KindModuleBlock,
		ast.KindClassStaticBlockDeclaration,
		ast.KindCaseBlock,
		ast.KindCatchClause,
		ast.KindEnumDeclaration,
		ast.KindForStatement,
		ast.KindForInStatement,
		ast.KindForOfStatement:
		return true
	default:
		return false
	}
}

// isScopeRelevantParent reports whether node is inspected by utils.IsShadowed
// during its parent walk. Any ancestor outside this set is a pure expression
// or statement node that utils.IsShadowed skips without side effects.
func isScopeRelevantParent(node *ast.Node) bool {
	if isPrevChildIndependentScope(node) {
		return true
	}
	switch node.Kind {
	case ast.KindClassDeclaration, ast.KindClassExpression, ast.KindParameter:
		return true
	default:
		return ast.IsFunctionLikeDeclaration(node)
	}
}

type shadowCacheKey struct {
	anchor *ast.Node
	name   string
}

// shadowLookupCache path-compresses chains of non-scope expression/statement
// ancestors up to the nearest scope-relevant parent and memoizes
// utils.IsShadowedInFile per (scope anchor, name), keeping deep expression
// chains (e.g. left-associative sums), chained callbacks, and
// many-scope/many-name files O(N).
type shadowLookupCache struct {
	sf                 *ast.SourceFile
	bound              bool
	forLoopFuncChecked bool
	mayHaveForLoopFunc bool
	anchorByNode       map[*ast.Node]*ast.Node
	shadowByAnchor     map[shadowCacheKey]bool
	// Instrumentation counters for tests; incremented only in enclosingAnchor / fallback.
	anchorSteps   int
	fallbackCalls int
}

func newShadowLookupCache(sf *ast.SourceFile) shadowLookupCache {
	return shadowLookupCache{
		sf:    sf,
		bound: sf != nil && sf.IsBound() && len(sf.Diagnostics()) == 0,
	}
}

func (c *shadowLookupCache) fileMayHaveForLoopFunc() bool {
	if !c.forLoopFuncChecked {
		c.forLoopFuncChecked = true
		c.mayHaveForLoopFunc = c.sf != nil &&
			utils.SourceFileMayHaveIdentifier(c.sf, "for") &&
			utils.SourceFileMayHaveIdentifier(c.sf, "function")
	}
	return c.mayHaveForLoopFunc
}

func (c *shadowLookupCache) enclosingAnchor(node *ast.Node) *ast.Node {
	var pathBuf [8]*ast.Node
	path := pathBuf[:0]
	cur := node
	for cur.Parent != nil && !isScopeRelevantParent(cur.Parent) {
		if c.anchorByNode != nil {
			if cached, ok := c.anchorByNode[cur]; ok {
				cur = cached
				break
			}
		}
		c.anchorSteps++
		path = append(path, cur)
		cur = cur.Parent
	}
	if len(path) > 0 {
		if c.anchorByNode == nil {
			c.anchorByNode = make(map[*ast.Node]*ast.Node, max(8, len(path)))
		}
		for _, visited := range path {
			c.anchorByNode[visited] = cur
		}
	}
	return cur
}

// callbackDelegateOuter reports an enclosing ArrowFunction or FunctionExpression
// whose own local bindings and name cannot shadow name and whose outer parent
// does not depend on crossedScope (i.e. not a Decorator, Parameter, or
// ClassExpression), allowing the lookup to reuse the path-compressed outer
// scope cache instead of re-walking chained outer calls.
func (c *shadowLookupCache) callbackDelegateOuter(cur *ast.Node, name string) *ast.Node {
	if !c.bound || cur == nil || cur.Parent == nil {
		return nil
	}
	parent := cur.Parent
	var fn *ast.Node
	switch parent.Kind {
	case ast.KindArrowFunction, ast.KindFunctionExpression:
		fn = parent
	case ast.KindBlock:
		// Body block of an arrow or function expression: its locals live on fn
		// (unless a non-block-scoped for-loop hoists an unbraced function decl).
		if parent.Parent == nil || (parent.Parent.Kind != ast.KindArrowFunction && parent.Parent.Kind != ast.KindFunctionExpression) {
			return nil
		}
		if parent.Locals().Get(name) != nil || c.fileMayHaveForLoopFunc() {
			return nil
		}
		fn = parent.Parent
	default:
		return nil
	}
	if fn.Kind == ast.KindFunctionExpression {
		if n := fn.Name(); n != nil && n.Kind == ast.KindIdentifier && n.AsIdentifier().Text == name {
			return nil
		}
	}
	if utils.BoundContainerMayHaveBinding(fn, name) {
		return nil
	}
	outerAnchor := c.enclosingAnchor(fn)
	if outerAnchor.Kind == ast.KindDecorator || outerAnchor.Parent == nil {
		return nil
	}
	outerParent := outerAnchor.Parent
	if isPrevChildIndependentScope(outerParent) ||
		((outerParent.Kind == ast.KindArrowFunction || outerParent.Kind == ast.KindFunctionExpression) && outerAnchor.Kind != ast.KindParameter) {
		return fn
	}
	return nil
}

func (c *shadowLookupCache) isShadowed(node *ast.Node, name string) bool {
	cur := c.enclosingAnchor(node)
	cacheAnchor := cur
	if isPrevChildIndependentScope(cur.Parent) {
		cacheAnchor = cur.Parent
	}
	key := shadowCacheKey{anchor: cacheAnchor, name: name}
	if c.shadowByAnchor != nil {
		if shadowed, ok := c.shadowByAnchor[key]; ok {
			return shadowed
		}
	} else {
		c.shadowByAnchor = make(map[shadowCacheKey]bool, 4)
	}
	if outer := c.callbackDelegateOuter(cur, name); outer != nil {
		shadowed := c.isShadowed(outer, name)
		c.shadowByAnchor[key] = shadowed
		return shadowed
	}
	c.fallbackCalls++
	shadowed := utils.IsShadowedInFile(c.sf, cur, name)
	c.shadowByAnchor[key] = shadowed
	return shadowed
}

func buildListeners(
	ctx rule.RuleContext,
	cfg parsedConfig,
	initialStates []sourceBindingState,
	needTracker bool,
) rule.RuleListeners {
	report := func(node *ast.Node, name string, entry globalEntry) {
		if entry.hasMessage {
			ctx.ReportNode(node, rule.RuleMessage{
				Id:          "customMessage",
				Description: fmt.Sprintf("Unexpected use of '%s'. %s", name, entry.message),
			})
		} else {
			ctx.ReportNode(node, rule.RuleMessage{
				Id:          "defaultMessage",
				Description: fmt.Sprintf("Unexpected use of '%s'.", name),
			})
		}
	}

	var tracker *globalObjectTracker
	if needTracker {
		tracker = newGlobalObjectTracker(ctx, cfg, initialStates)
	}
	shadowCache := newShadowLookupCache(ctx.SourceFile)

	return rule.RuleListeners{
		ast.KindIdentifier: func(node *ast.Node) {
			name := node.AsIdentifier().Text
			entry, restricted := cfg.restrictedGlobals[name]
			globalIdx := -1
			if tracker != nil {
				if idx, ok := tracker.globalObjects[name]; ok && !tracker.isKnownUndeclared(idx) {
					globalIdx = idx
				}
			}
			if !restricted && globalIdx < 0 {
				return
			}
			if shouldSkip(node) {
				return
			}

			shadowedChecked := false
			shadowed := false
			checkShadowed := func() bool {
				if !shadowedChecked {
					shadowed = shadowCache.isShadowed(node, name)
					shadowedChecked = true
				}
				return shadowed
			}

			// Direct reference to a restricted global identifier. ESLint's own
			// "declared elsewhere" and "through" branches only require that the
			// reference resolves to global scope, never that the name is a
			// recognized global — so a configured global (even one set to
			// `off`) can't suppress this rule, and "not locally shadowed" is
			// the only check needed here.
			if restricted && !isInTypeContext(node) && !checkShadowed() {
				report(node, name, entry)
			}

			// checkGlobalObject: `window.foo`, `self['foo']`, `globalThis.foo`, ...
			// Match the accessed property against restrictedGlobals before
			// checking declarations or walking scopes so unrestricted member
			// accesses (e.g. `window.innerWidth`) do zero scope work.
			if globalIdx >= 0 {
				if propNode, propName, propEntry, ok := resolveRestrictedGlobalObjectAccess(node, name, cfg.restrictedGlobals); ok &&
					tracker.isDeclared(name, globalIdx) &&
					!checkShadowed() {
					report(propNode, propName, propEntry)
				}
			}
		},
	}
}

var NoRestrictedGlobalsRule = rule.Rule{
	Name:   "no-restricted-globals",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		cfg := parseOptions(ctx, options)

		// If no globals are restricted, there's nothing to check.
		if len(cfg.restrictedGlobals) == 0 {
			return nil
		}

		var stateBuf [maxTextScanNames]sourceBindingState
		var initialStates []sourceBindingState
		needTracker := false
		canScanUpfront := len(cfg.restrictedGlobals)+len(cfg.globalObjectNames) <= maxTextScanNames

		if cfg.checkGlobalObject && len(cfg.globalObjectNames) > 0 {
			if canScanUpfront {
				initialStates = stateBuf[:len(cfg.globalObjectNames)]
				for idx, name := range cfg.globalObjectNames {
					if utils.SourceFileMayHaveIdentifier(ctx.SourceFile, name) && ctx.Globals.Access(name).IsDeclared() {
						initialStates[idx] = bindingDeclChecked | bindingDeclared
						needTracker = true
					} else {
						initialStates[idx] = bindingDeclChecked
					}
				}
			} else {
				// Exceeds the upfront scan cap: avoid per-name full-file scans
				// and eager ctx.Globals.Access calls; resolve declarations
				// lazily when matching identifiers are visited.
				needTracker = true
			}
		}

		if canScanUpfront && !needTracker && !sourceMayUseRestrictedGlobal(ctx.SourceFile, cfg.restrictedGlobals) {
			return nil
		}

		return buildListeners(ctx, cfg, initialStates, needTracker)
	},
}

// resolveRestrictedGlobalObjectAccess walks up a chain of member accesses
// rooted at a global-object identifier (e.g. `window` in `window.window.foo()`,
// which tsgo represents as nested PropertyAccessExpressions), skipping repeated
// self-access hops, and returns the accessed property node and entry if its
// static name is restricted. Mirrors ESLint's `astUtils.getVariableByName` +
// reference walk in the rule's `Program:exit` handler.
func resolveRestrictedGlobalObjectAccess(
	node *ast.Node,
	globalObjectName string,
	restrictedGlobals map[string]globalEntry,
) (*ast.Node, string, globalEntry, bool) {
	parent := ast.WalkUpParenthesizedExpressions(node.Parent)
	for utils.IsSpecificMemberAccess(parent, "", globalObjectName) ||
		(utils.IsHeritageQualifiedName(parent) && parent.AsQualifiedName().Right.Text() == globalObjectName) {
		parent = ast.WalkUpParenthesizedExpressions(parent.Parent)
	}

	propName, propNode, ok := staticMemberProperty(parent)
	if !ok {
		return nil, "", globalEntry{}, false
	}
	entry, restricted := restrictedGlobals[propName]
	if !restricted {
		return nil, "", globalEntry{}, false
	}
	return propNode, propName, entry, true
}

// staticMemberProperty extracts the statically-known property name and its
// reporting node from a member access (`obj.prop` or `obj['prop']`),
// unwrapping parentheses first.
func staticMemberProperty(node *ast.Node) (string, *ast.Node, bool) {
	node = ast.SkipParentheses(node)
	if node == nil {
		return "", nil, false
	}
	switch node.Kind {
	case ast.KindQualifiedName:
		if utils.IsHeritageQualifiedName(node) {
			name := node.AsQualifiedName().Right
			return name.Text(), name, true
		}
	case ast.KindPropertyAccessExpression:
		name := node.AsPropertyAccessExpression().Name()
		propName, ok := utils.GetStaticPropertyName(name)
		if !ok {
			return "", nil, false
		}
		return propName, name, true
	case ast.KindElementAccessExpression:
		arg := ast.SkipParentheses(node.AsElementAccessExpression().ArgumentExpression)
		val, ok := utils.GetStaticExpressionValue(arg)
		if !ok {
			return "", nil, false
		}
		return val, arg, true
	}
	return "", nil, false
}

// shouldSkip reports whether node occupies a "name" position (declaration
// name, member/property name, label, or the original name in an aliased
// import/re-export specifier) rather than a genuine value-reference
// position that ESLint's scope analysis would surface as a variable
// reference.
func shouldSkip(node *ast.Node) bool {
	parent := node.Parent
	if parent == nil {
		return true
	}
	// Member names are a frequent collision with common restricted names such
	// as `name` and `length`, and checking them does not require the broader
	// declaration-name classification below.
	if parent.Kind == ast.KindPropertyAccessExpression &&
		parent.AsPropertyAccessExpression().Name() == node {
		return true
	}
	if parent.Kind == ast.KindQualifiedName && parent.AsQualifiedName().Right == node {
		return true
	}

	// Skip declaration names (var/let/const/function/class/enum/import/
	// parameter names, and member names: methods, properties, accessors,
	// signatures, object-literal keys). ShorthandPropertyAssignment names
	// (`{foo}`) are declaration-shaped but also read the outer binding, so
	// they must NOT be skipped.
	if ast.IsDeclarationName(node) && parent.Kind != ast.KindShorthandPropertyAssignment {
		return true
	}

	// Skip the destructuring source key ({key: newName} -> skip "key"); the
	// binding target "newName" is a declaration, handled above.
	if parent.Kind == ast.KindBindingElement && parent.PropertyName() == node {
		return true
	}

	// Skip the original name in aliased imports (import { Original as Alias }
	// -> skip "Original"); it names a module export, not a scope reference.
	if parent.Kind == ast.KindImportSpecifier && parent.PropertyName() == node {
		return true
	}

	// Skip the original name in re-export aliases (export { Original as
	// Alias } from 'module'). Without `from`, `export { X as Y }` reads the
	// local X, so only skip when it's an actual re-export.
	if parent.Kind == ast.KindExportSpecifier && parent.PropertyName() == node &&
		utils.IsReExportSpecifier(parent) {
		return true
	}

	// Skip label identifiers; labels are a separate namespace from variables.
	if parent.Kind == ast.KindLabeledStatement ||
		parent.Kind == ast.KindBreakStatement ||
		parent.Kind == ast.KindContinueStatement {
		return true
	}

	// Skip lowercase/hyphenated JSX tag names (`<foo />`, `<foo-bar />`):
	// these name an intrinsic HTML element, not a variable reference, and
	// are never added as a scope reference. A capitalized tag name (`<Foo />`)
	// *is* a reference to a component variable and must not be skipped.
	if isJsxIntrinsicTagName(node, parent) {
		return true
	}

	return false
}

// isJsxIntrinsicTagName reports whether node is the bare-identifier tag name
// of a JSX opening/self-closing/closing element that names an intrinsic
// element (lowercase first letter, or containing a hyphen) rather than a
// component reference.
func isJsxIntrinsicTagName(node *ast.Node, parent *ast.Node) bool {
	var tagName *ast.Node
	switch parent.Kind {
	case ast.KindJsxOpeningElement:
		tagName = parent.AsJsxOpeningElement().TagName
	case ast.KindJsxSelfClosingElement:
		tagName = parent.AsJsxSelfClosingElement().TagName
	case ast.KindJsxClosingElement:
		tagName = parent.AsJsxClosingElement().TagName
	default:
		return false
	}
	return tagName == node && scanner.IsIntrinsicJsxName(node.Text())
}

// isInTypeContext mirrors ESLint's TYPE_NODES check: a restricted-global
// reference is not reported when it names a type instead of a value, i.e.
// its immediate parent is a type reference, a type query (`typeof X` in a
// type position), a qualified type name (`NS.Test`), or a heritage clause
// entry (`implements X` / `interface Y extends X`) — but NOT a class
// `extends` clause, whose superclass expression is evaluated at runtime.
func isInTypeContext(node *ast.Node) bool {
	parent := node.Parent
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindTypeReference, ast.KindTypeQuery:
		return true
	case ast.KindQualifiedName:
		return !utils.IsHeritageQualifiedName(parent)
	case ast.KindExpressionWithTypeArguments:
		return !utils.IsClassExtendsHeritageClause(parent)
	}
	return false
}
