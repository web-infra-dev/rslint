package no_deprecated

import (
	_ "embed"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

//go:embed no_deprecated.schema.json
var schemaJSON []byte

var deprecatedReasonPattern = regexp.MustCompile(`(?s)@deprecated\s*([\s\S]*?)\*/`)

const (
	declarationReasonSearchWindowBytes = 512
	maxAliasDeprecationDepth           = 64
	maxPooledIndexedDeclarations       = 4096
	maxCheckerCacheEntries             = 262144
)

type noDeprecatedProgramCacheKey struct{}

// noDeprecatedProgramCache holds immutable per-Program AST metadata derived
// from source files and declaration nodes. It never strongly references
// Program, compiler.Program, or Checker.
type noDeprecatedProgramCache struct {
	fileHasDepText sync.Map // *ast.SourceFile -> bool
	declDep        sync.Map // *ast.Node -> bool
}

func getNoDeprecatedProgramCache(ctx *rule.RuleContext) *noDeprecatedProgramCache {
	p := program.FromContext(ctx)
	if !p.IsValid() {
		return nil
	}
	return program.Cached(p, noDeprecatedProgramCacheKey{}, func() *noDeprecatedProgramCache {
		return &noDeprecatedProgramCache{}
	})
}

func (c *noDeprecatedProgramCache) fileHasDeprecatedText(sf *ast.SourceFile) bool {
	if sf == nil {
		return false
	}
	if c == nil {
		return hasDeprecatedText(sf.Text())
	}
	if stored, ok := c.fileHasDepText.Load(sf); ok {
		if v, ok := stored.(bool); ok {
			return v
		}
	}
	has := hasDeprecatedText(sf.Text())
	c.fileHasDepText.Store(sf, has)
	return has
}

type depKind uint8

const (
	depUnknown    depKind = iota // not cached
	depNone                      // neither alias chain nor target is deprecated
	depAliasClean                // alias chain is clean and reaches target; target not yet checked
	depTarget                    // alias chain is clean; target is deprecated
	depAlias                     // an alias in the chain is deprecated
)

type depEntry struct {
	kind   depKind
	reason string
}

type sigDepStatus uint8

const (
	sigDepEmpty            sigDepStatus = iota // 0 candidate signatures
	sigDepNone                                 // >=1 signatures, none deprecated, zero func/method decls
	sigDepNoneFuncOrMethod                     // >=1 signatures, none deprecated, all decls are func/method
	sigDepNoneMixed                            // >=1 signatures, none deprecated, mix of func/method and non-func/method decls
	sigDepHasDeprecated                        // >=1 candidate signature is deprecated -> must run Tier 2
)

type jsxNamespaceInfo struct {
	hasLibraryManagedAttributes bool
	intrinsicAttrsHasDeprecated bool
}

// noDeprecatedCheckerCache holds per-*checker.Checker lock-free memo tables.
// Each *checker.Checker is exclusively owned by one goroutine during lintFile,
// so plain Go maps are data-race-free. Entries never reference *checker.Checker
// or *checker.Type (which embeds a *checker.Checker pointer), allowing GC to
// collect retired checkers and trigger runtime.AddCleanup deletion.
type noDeprecatedCheckerCache struct {
	aliasDep          map[*ast.Symbol]depEntry
	typeCallSigs      map[checker.TypeId]sigDepStatus
	typeConstructSigs map[checker.TypeId]sigDepStatus
	jsxNamespaces     map[*ast.Symbol]jsxNamespaceInfo
}

var noDeprecatedCheckerCaches sync.Map // weak.Pointer[checker.Checker] -> *noDeprecatedCheckerCache

func getNoDeprecatedCheckerCache(tc *checker.Checker) *noDeprecatedCheckerCache {
	if tc == nil {
		return nil
	}
	key := weak.Make(tc)
	if stored, ok := noDeprecatedCheckerCaches.Load(key); ok {
		if cache, ok := stored.(*noDeprecatedCheckerCache); ok {
			return cache
		}
	}
	cache := &noDeprecatedCheckerCache{
		aliasDep:          make(map[*ast.Symbol]depEntry, 64),
		typeCallSigs:      make(map[checker.TypeId]sigDepStatus, 32),
		typeConstructSigs: make(map[checker.TypeId]sigDepStatus, 16),
		jsxNamespaces:     make(map[*ast.Symbol]jsxNamespaceInfo, 4),
	}
	if stored, loaded := noDeprecatedCheckerCaches.LoadOrStore(key, cache); loaded {
		if existing, ok := stored.(*noDeprecatedCheckerCache); ok {
			return existing
		}
		return cache
	}
	runtime.AddCleanup(tc, func(dead weak.Pointer[checker.Checker]) {
		noDeprecatedCheckerCaches.Delete(dead)
	}, key)
	return cache
}

func (c *noDeprecatedCheckerCache) setAliasDep(sym *ast.Symbol, entry depEntry) {
	if len(c.aliasDep) >= maxCheckerCacheEntries {
		clear(c.aliasDep)
	}
	c.aliasDep[sym] = entry
}

func (c *noDeprecatedCheckerCache) setTypeCallSig(typeID checker.TypeId, status sigDepStatus) {
	if len(c.typeCallSigs) >= maxCheckerCacheEntries {
		clear(c.typeCallSigs)
	}
	c.typeCallSigs[typeID] = status
}

func (c *noDeprecatedCheckerCache) setTypeConstructSig(typeID checker.TypeId, status sigDepStatus) {
	if len(c.typeConstructSigs) >= maxCheckerCacheEntries {
		clear(c.typeConstructSigs)
	}
	c.typeConstructSigs[typeID] = status
}

func (c *noDeprecatedCheckerCache) setJsxNamespaceInfo(ns *ast.Symbol, info jsxNamespaceInfo) {
	if len(c.jsxNamespaces) >= maxCheckerCacheEntries {
		clear(c.jsxNamespaces)
	}
	c.jsxNamespaces[ns] = info
}

var indexedDeclarationsPool = sync.Pool{
	New: func() any {
		buf := make([]*ast.Node, 0, 64)
		return &buf
	},
}

type sourceDeprecationLookupKind uint8

const (
	sourceDeprecationAny sourceDeprecationLookupKind = iota
	sourceDeprecationVariable
	sourceDeprecationStructuralProperty
	sourceDeprecationMethod
	sourceDeprecationFunction
	sourceDeprecationProperty
)

type sourceDeprecationLookupKey struct {
	kind          sourceDeprecationLookupKind
	name          string
	argCount      int
	matchArgCount bool
}

type sourceDeprecationInfo struct {
	isDeprecated bool
	reason       string
}

// hasDeprecatedText reports whether source text may contain a JSDoc
// `@deprecated` tag, including unicode-escaped JSDoc tag names.
// Only local-file AST/JSDoc indexing and local-declaration checks may be gated
// on this check — never cross-file symbol deprecation lookups.
func hasDeprecatedText(text string) bool {
	return strings.Contains(text, "@deprecated") ||
		(strings.Contains(text, "/**") && strings.Contains(text, "@") && strings.Contains(text, "\\u"))
}

type sourceDeprecationState struct {
	typeChecker            *checker.Checker
	sourceFile             *ast.SourceFile
	progCache              *noDeprecatedProgramCache
	checkerCache           *noDeprecatedCheckerCache
	hasDeprecatedText      bool
	hasFirstLookup         bool
	firstLookupKey         sourceDeprecationLookupKey
	firstLookupInfo        sourceDeprecationInfo
	indexed                bool
	declsByName            map[string][]*ast.Node
	deprecatedDecls        map[*ast.Node]struct{}
	reasonMemo             map[*ast.Node]string
	sourceDeprecationCache map[sourceDeprecationLookupKey]sourceDeprecationInfo

	// 1-entry per-file cache for JSX element props lookup.
	lastJsxElement       *ast.Node
	lastJsxFastPropsType *checker.Type
	lastJsxFastIsFunc    bool
	lastJsxHasContext    bool
	lastJsxContextType   *checker.Type
}

func newSourceDeprecationState(typeChecker *checker.Checker, sourceFile *ast.SourceFile) *sourceDeprecationState {
	return newSourceDeprecationStateWithCaches(typeChecker, sourceFile, nil, nil)
}

func newSourceDeprecationStateWithCaches(
	typeChecker *checker.Checker,
	sourceFile *ast.SourceFile,
	progCache *noDeprecatedProgramCache,
	checkerCache *noDeprecatedCheckerCache,
) *sourceDeprecationState {
	hasDeprecated := false
	if sourceFile != nil {
		if progCache != nil {
			hasDeprecated = progCache.fileHasDeprecatedText(sourceFile)
		} else {
			hasDeprecated = hasDeprecatedText(sourceFile.Text())
		}
	}
	return &sourceDeprecationState{
		typeChecker:       typeChecker,
		sourceFile:        sourceFile,
		progCache:         progCache,
		checkerCache:      checkerCache,
		hasDeprecatedText: hasDeprecated,
	}
}

func (s *sourceDeprecationState) isJsdocHostDeprecated(target *ast.Node) bool {
	if target == nil || target.Flags&(ast.NodeFlagsHasJSDoc|ast.NodeFlagsPossiblyContainsDeprecatedTag) == 0 {
		return false
	}
	if sf := ast.GetSourceFileOfNode(target); sf != nil {
		if sf == s.sourceFile {
			if !s.hasDeprecatedText {
				return false
			}
		} else if s.progCache != nil {
			if !s.progCache.fileHasDeprecatedText(sf) {
				return false
			}
		} else if !hasDeprecatedText(sf.Text()) {
			return false
		}
	}
	return isDeclarationDeprecatedTarget(target, s.progCache)
}

func (s *sourceDeprecationState) isDeclarationDeprecated(node *ast.Node) bool {
	if node == nil {
		return false
	}
	if s == nil {
		return isDeclarationDeprecatedWithCache(node, nil)
	}
	secondary := secondaryJsdocNodeForDeclaration(node)
	primaryHasJSDoc := node.Flags&(ast.NodeFlagsHasJSDoc|ast.NodeFlagsPossiblyContainsDeprecatedTag) != 0
	secondaryHasJSDoc := secondary != nil && secondary.Flags&(ast.NodeFlagsHasJSDoc|ast.NodeFlagsPossiblyContainsDeprecatedTag) != 0
	if !primaryHasJSDoc && !secondaryHasJSDoc {
		return false
	}
	if s.deprecatedDecls != nil {
		if _, ok := s.deprecatedDecls[node]; ok {
			return true
		}
	}
	deprecated := (primaryHasJSDoc && s.isJsdocHostDeprecated(node)) ||
		(secondaryHasJSDoc && s.isJsdocHostDeprecated(secondary))
	if deprecated {
		if s.deprecatedDecls == nil {
			s.deprecatedDecls = make(map[*ast.Node]struct{})
		}
		s.deprecatedDecls[node] = struct{}{}
	}
	return deprecated
}

func (s *sourceDeprecationState) getTypeCallSigStatus(tc *checker.Checker, t *checker.Type) sigDepStatus {
	if tc == nil || t == nil {
		return sigDepEmpty
	}
	typeID := t.Id()
	if s != nil && s.checkerCache != nil && typeID != 0 {
		if status, ok := s.checkerCache.typeCallSigs[typeID]; ok {
			return status
		}
	}
	sigs := tc.GetSignaturesOfType(t, checker.SignatureKindCall)
	status := evaluateSignaturesDepStatus(sigs, s)
	if s != nil && s.checkerCache != nil && typeID != 0 {
		s.checkerCache.setTypeCallSig(typeID, status)
	}
	return status
}

func (s *sourceDeprecationState) getTypeConstructSigStatus(tc *checker.Checker, t *checker.Type) sigDepStatus {
	if tc == nil || t == nil {
		return sigDepEmpty
	}
	typeID := t.Id()
	if s != nil && s.checkerCache != nil && typeID != 0 {
		if status, ok := s.checkerCache.typeConstructSigs[typeID]; ok {
			return status
		}
	}
	sigs := tc.GetSignaturesOfType(t, checker.SignatureKindConstruct)
	status := evaluateSignaturesDepStatus(sigs, s)
	if s != nil && s.checkerCache != nil && typeID != 0 {
		s.checkerCache.setTypeConstructSig(typeID, status)
	}
	return status
}

func (s *sourceDeprecationState) deprecatedReasonFromDeclaration(node *ast.Node) string {
	if node == nil {
		return ""
	}
	if s == nil {
		return deprecatedReasonFromDeclaration(nil, node)
	}
	if s.reasonMemo != nil {
		if reason, ok := s.reasonMemo[node]; ok {
			return reason
		}
	}
	reason := deprecatedReasonFromDeclaration(s.typeChecker, node)
	if s.reasonMemo == nil {
		s.reasonMemo = make(map[*ast.Node]string)
	}
	s.reasonMemo[node] = reason
	return reason
}

type callLikeDeprecationInfo struct {
	checked                        bool
	callLikeNode                   *ast.Node
	isDeprecated                   bool
	reason                         string
	resolvedNonDeprecatedSignature bool
}

func buildDeprecatedMessage(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "deprecated",
		Description: "`" + name + "` is deprecated.",
	}
}

func buildDeprecatedWithReasonMessage(name string, reason string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "deprecatedWithReason",
		Description: "`" + name + "` is deprecated. " + reason,
	}
}

func isNodeCalleeOfParent(node *ast.Node) bool {
	if node == nil || node.Parent == nil {
		return false
	}
	switch node.Parent.Kind {
	case ast.KindNewExpression:
		newExpr := node.Parent.AsNewExpression()
		return newExpr != nil && newExpr.Expression == node
	case ast.KindCallExpression:
		callExpr := node.Parent.AsCallExpression()
		return callExpr != nil && callExpr.Expression == node
	case ast.KindTaggedTemplateExpression:
		taggedTemplate := node.Parent.AsTaggedTemplateExpression()
		return taggedTemplate != nil && taggedTemplate.Tag == node
	case ast.KindJsxOpeningElement:
		jsxOpening := node.Parent.AsJsxOpeningElement()
		return jsxOpening != nil && jsxOpening.TagName == node
	case ast.KindJsxSelfClosingElement:
		jsxSelfClosing := node.Parent.AsJsxSelfClosingElement()
		return jsxSelfClosing != nil && jsxSelfClosing.TagName == node
	default:
		return false
	}
}

func getCallLikeNode(node *ast.Node) *ast.Node {
	callee := node
	for callee != nil && callee.Parent != nil {
		if callee.Parent.Kind == ast.KindPropertyAccessExpression {
			parentAccess := callee.Parent.AsPropertyAccessExpression()
			if parentAccess == nil || parentAccess.Name() == nil || parentAccess.Name().AsNode() != callee {
				break
			}
			callee = callee.Parent
			continue
		}
		if callee.Parent.Kind == ast.KindParenthesizedExpression {
			callee = callee.Parent
			continue
		}
		break
	}
	if isNodeCalleeOfParent(callee) {
		return callee
	}
	return nil
}

func getReportedNodeName(node *ast.Node) string {
	if node == nil {
		return ""
	}
	if node.Kind == ast.KindSuperKeyword {
		return "super"
	}
	if node.Kind == ast.KindPrivateIdentifier {
		privateIdentifier := node.AsPrivateIdentifier()
		if privateIdentifier != nil {
			return "#" + strings.TrimPrefix(privateIdentifier.Text, "#")
		}
	}
	return node.Text()
}

// secondaryJsdocNodeForDeclaration returns the enclosing statement node that
// may host JSDoc for node when JSDoc is attached to the statement rather than
// the declaration itself:
//   - the first VariableDeclaration in a VariableStatement
//   - a BinaryExpression assignment declaration whose parent is an ExpressionStatement
func secondaryJsdocNodeForDeclaration(node *ast.Node) *ast.Node {
	if node == nil || node.Parent == nil {
		return nil
	}
	switch node.Kind {
	case ast.KindVariableDeclaration:
		if node.Parent.Kind == ast.KindVariableDeclarationList &&
			node.Parent.Parent != nil &&
			node.Parent.Parent.Kind == ast.KindVariableStatement {
			declList := node.Parent.AsVariableDeclarationList()
			if declList != nil && declList.Declarations != nil &&
				len(declList.Declarations.Nodes) > 0 &&
				declList.Declarations.Nodes[0] == node {
				return node.Parent.Parent
			}
		}
	case ast.KindBinaryExpression:
		if node.Parent.Kind == ast.KindExpressionStatement && node.Parent.Expression() == node {
			return node.Parent
		}
	}
	return nil
}

func getJsDocDeprecationFromNode(typeChecker *checker.Checker, node *ast.Node) string {
	reason, _ := getJsDocDeprecationTagFromNode(typeChecker, node)
	return reason
}

func getJsDocDeprecationTagFromHost(typeChecker *checker.Checker, target *ast.Node) (string, bool) {
	if target == nil || target.Flags&ast.NodeFlagsHasJSDoc == 0 {
		return "", false
	}
	if tagNode := ast.GetJSDocDeprecatedTag(target); tagNode != nil {
		if deprecatedTag := tagNode.AsJSDocDeprecatedTag(); deprecatedTag != nil {
			return ecmascript.StringTrim(jsDocCommentText(typeChecker, deprecatedTag.Comment)), true
		}
		return "", true
	}
	return "", false
}

func getJsDocDeprecationTagFromNode(typeChecker *checker.Checker, node *ast.Node) (string, bool) {
	if node == nil {
		return "", false
	}
	if reason, found := getJsDocDeprecationTagFromHost(typeChecker, node); found {
		return reason, true
	}
	if secondary := secondaryJsdocNodeForDeclaration(node); secondary != nil {
		return getJsDocDeprecationTagFromHost(typeChecker, secondary)
	}
	return "", false
}

func jsDocCommentText(typeChecker *checker.Checker, comment *ast.NodeList) string {
	if comment == nil {
		return ""
	}
	if len(comment.Nodes) == 1 && comment.Nodes[0].Kind == ast.KindJSDocText {
		return comment.Nodes[0].Text()
	}
	var text strings.Builder
	for _, commentNode := range comment.Nodes {
		switch commentNode.Kind {
		case ast.KindJSDocText:
			text.WriteString(commentNode.Text())
		case ast.KindJSDocLink, ast.KindJSDocLinkCode, ast.KindJSDocLinkPlain:
			text.WriteString(formatJSDocLink(typeChecker, commentNode))
		}
	}
	return text.String()
}

// formatJSDocLink mirrors TypeScript's buildLinkParts followed by
// displayPartsToString, including its intentionally observable spacing.
func formatJSDocLink(typeChecker *checker.Checker, link *ast.Node) string {
	if link == nil {
		return ""
	}
	linkKind := "link"
	switch link.Kind {
	case ast.KindJSDocLinkCode:
		linkKind = "linkcode"
	case ast.KindJSDocLinkPlain:
		linkKind = "linkplain"
	}
	prefix := "{@" + linkKind + " "

	linkText := link.Text()
	nameNode := link.Name()
	if nameNode == nil {
		return prefix + linkText + "}"
	}

	suffix := jsDocLinkNameEnd(linkText)
	name := scanner.GetTextOfNode(nameNode) + linkText[:suffix]
	remainingText := skipJSDocLinkSeparator(linkText[suffix:])
	if jsDocLinkTargetExists(typeChecker, nameNode) {
		return prefix + name + remainingText + "}"
	}

	separator := ""
	if suffix == 0 || (suffix < len(linkText) && linkText[suffix] == '|' && !strings.HasSuffix(name, " ")) {
		separator = " "
	}
	return prefix + name + separator + remainingText + "}"
}

func jsDocLinkTargetExists(typeChecker *checker.Checker, name *ast.Node) bool {
	if typeChecker == nil || name == nil {
		return false
	}
	symbol := typeChecker.GetSymbolAtLocation(name)
	if symbol == nil {
		return false
	}
	symbol = typeChecker.SkipAlias(symbol)
	if symbol == nil {
		return false
	}
	for _, target := range typeChecker.GetRootSymbols(symbol) {
		if target != nil && (target.ValueDeclaration() != nil || len(target.Declarations()) > 0) {
			return true
		}
	}
	return false
}

func jsDocLinkNameEnd(text string) int {
	if strings.HasPrefix(text, "://") {
		if separator := strings.IndexByte(text, '|'); separator >= 0 {
			return separator
		}
		return len(text)
	}
	if strings.HasPrefix(text, "()") {
		return 2
	}
	if len(text) == 0 || text[0] != '<' {
		return 0
	}
	depth := 0
	for index, character := range text {
		switch character {
		case '<':
			depth++
		case '>':
			depth--
		}
		if depth == 0 {
			return index + 1
		}
	}
	return 0
}

func skipJSDocLinkSeparator(text string) string {
	if len(text) == 0 || text[0] != '|' {
		return text
	}
	index := 1
	for index < len(text) && text[index] == ' ' {
		index++
	}
	return text[index:]
}

func nodeJSDocTriviaContainsDeprecated(target *ast.Node, onTriviaScan func(*ast.Node)) bool {
	if target == nil || target.Flags&ast.NodeFlagsHasJSDoc == 0 {
		return false
	}
	sourceFile := ast.GetSourceFileOfNode(target)
	if sourceFile == nil {
		return true
	}
	if onTriviaScan != nil {
		onTriviaScan(target)
	}
	text := sourceFile.Text()
	pos := target.Pos()
	if pos < 0 || pos >= len(text) {
		return false
	}
	triviaEnd := min(scanner.SkipTrivia(text, pos), target.End(), len(text))
	return triviaEnd > pos && hasDeprecatedText(text[pos:triviaEnd])
}

func mayHostHaveDeprecatedDeclaration(target *ast.Node, node *ast.Node, isPrimary bool, onTriviaScan func(*ast.Node)) bool {
	if target == nil {
		return false
	}
	if target.Flags&(ast.NodeFlagsPossiblyContainsDeprecatedTag|ast.NodeFlagsReparsed) != 0 ||
		(isPrimary && node.Kind != ast.KindVariableDeclaration && ast.GetCombinedNodeFlags(node)&ast.NodeFlagsPossiblyContainsDeprecatedTag != 0) ||
		(ast.IsInJSFile(target) && target.Flags&ast.NodeFlagsHasJSDoc != 0) {
		return true
	}
	return nodeJSDocTriviaContainsDeprecated(target, onTriviaScan)
}

func mayHaveDeprecatedDeclaration(node *ast.Node, onTriviaScan func(*ast.Node)) bool {
	if node == nil {
		return false
	}
	if mayHostHaveDeprecatedDeclaration(node, node, true, onTriviaScan) {
		return true
	}
	if secondary := secondaryJsdocNodeForDeclaration(node); secondary != nil {
		return mayHostHaveDeprecatedDeclaration(secondary, node, false, onTriviaScan)
	}
	return false
}

func isDeclarationDeprecatedTarget(target *ast.Node, progCache *noDeprecatedProgramCache) bool {
	if progCache != nil {
		if stored, ok := progCache.declDep.Load(target); ok {
			if deprecated, ok := stored.(bool); ok {
				return deprecated
			}
		}
	}
	// Bypass the leading-trivia scan for reparsed JSDoc declarations
	// (@typedef/@callback whose Pos() sits inside the comment) and JS files
	// (where tsgo parses JSDoc eagerly during parse, so GetJSDocDeprecatedTag
	// does not trigger lazy JSDoc parsing).
	if target.Flags&(ast.NodeFlagsPossiblyContainsDeprecatedTag|ast.NodeFlagsReparsed) == 0 &&
		!ast.IsInJSFile(target) &&
		!nodeJSDocTriviaContainsDeprecated(target, nil) {
		if progCache != nil {
			progCache.declDep.Store(target, false)
		}
		return false
	}
	deprecated := ast.GetJSDocDeprecatedTag(target) != nil
	if progCache != nil {
		progCache.declDep.Store(target, deprecated)
	}
	return deprecated
}

func isJsdocHostDeprecatedWithCache(target *ast.Node, progCache *noDeprecatedProgramCache) bool {
	if target == nil || target.Flags&(ast.NodeFlagsHasJSDoc|ast.NodeFlagsPossiblyContainsDeprecatedTag) == 0 {
		return false
	}
	if sf := ast.GetSourceFileOfNode(target); sf != nil {
		if progCache != nil {
			if !progCache.fileHasDeprecatedText(sf) {
				return false
			}
		} else if !hasDeprecatedText(sf.Text()) {
			return false
		}
	}
	return isDeclarationDeprecatedTarget(target, progCache)
}

func isDeclarationDeprecatedWithCache(node *ast.Node, progCache *noDeprecatedProgramCache) bool {
	if node == nil {
		return false
	}
	if isJsdocHostDeprecatedWithCache(node, progCache) {
		return true
	}
	if secondary := secondaryJsdocNodeForDeclaration(node); secondary != nil {
		return isJsdocHostDeprecatedWithCache(secondary, progCache)
	}
	return false
}

func isDeclarationDeprecated(_ *checker.Checker, node *ast.Node) bool {
	return isDeclarationDeprecatedWithCache(node, nil)
}

func getJsDocDeprecationUncached(typeChecker *checker.Checker, symbol *ast.Symbol, state *sourceDeprecationState) (bool, string) {
	if typeChecker == nil || symbol == nil {
		return false, ""
	}
	isDeclDeprecated := func(decl *ast.Node) bool {
		if state != nil {
			return state.isDeclarationDeprecated(decl)
		}
		return isDeclarationDeprecated(typeChecker, decl)
	}
	declReason := func(decl *ast.Node) string {
		if state != nil {
			return state.deprecatedReasonFromDeclaration(decl)
		}
		return deprecatedReasonFromDeclaration(typeChecker, decl)
	}
	for _, decl := range symbol.Declarations() {
		if decl == nil || decl.Kind == ast.KindBindingElement {
			continue
		}
		if isDeclDeprecated(decl) {
			return true, declReason(decl)
		}
	}
	if valueDecl := symbol.ValueDeclaration(); valueDecl != nil {
		if valueDecl.Kind != ast.KindBindingElement &&
			isDeclDeprecated(valueDecl) {
			return true, declReason(valueDecl)
		}
	}
	return false, ""
}

func getJsDocDeprecation(typeChecker *checker.Checker, symbol *ast.Symbol, state *sourceDeprecationState) (bool, string) {
	if typeChecker == nil || symbol == nil {
		return false, ""
	}
	if state != nil && state.checkerCache != nil && symbol.Flags()&ast.SymbolFlagsAlias == 0 {
		if entry, ok := state.checkerCache.aliasDep[symbol]; ok {
			if entry.kind == depTarget {
				return true, entry.reason
			}
			return false, ""
		}
		isDeprecated, reason := getJsDocDeprecationUncached(typeChecker, symbol, state)
		if isDeprecated {
			state.checkerCache.setAliasDep(symbol, depEntry{kind: depTarget, reason: reason})
		} else {
			state.checkerCache.setAliasDep(symbol, depEntry{kind: depNone})
		}
		return isDeprecated, reason
	}
	return getJsDocDeprecationUncached(typeChecker, symbol, state)
}

func searchForDeprecationInAliasesChain(
	typeChecker *checker.Checker,
	symbol *ast.Symbol,
	checkDeprecationsOfAliasedSymbol bool,
	state *sourceDeprecationState,
) (bool, string) {
	if typeChecker == nil || symbol == nil {
		return false, ""
	}
	if symbol.Flags()&ast.SymbolFlagsAlias == 0 {
		if checkDeprecationsOfAliasedSymbol {
			return getJsDocDeprecation(typeChecker, symbol, state)
		}
		return false, ""
	}
	var cache *noDeprecatedCheckerCache
	if state != nil {
		cache = state.checkerCache
	}
	if cache != nil {
		if entry, ok := cache.aliasDep[symbol]; ok {
			switch entry.kind {
			case depNone:
				return false, ""
			case depAlias:
				return true, entry.reason
			case depTarget:
				if checkDeprecationsOfAliasedSymbol {
					return true, entry.reason
				}
				return false, ""
			case depAliasClean:
				if !checkDeprecationsOfAliasedSymbol {
					return false, ""
				}
				targetSymbol := typeChecker.GetAliasedSymbol(symbol)
				isDeprecated, reason := getJsDocDeprecation(typeChecker, targetSymbol, state)
				if isDeprecated {
					cache.setAliasDep(symbol, depEntry{kind: depTarget, reason: reason})
				} else {
					cache.setAliasDep(symbol, depEntry{kind: depNone})
				}
				return isDeprecated, reason
			}
		}
	}
	origSymbol := symbol
	targetSymbol := typeChecker.GetAliasedSymbol(symbol)
	reachedTarget := false
	for depth := 0; symbol != nil && symbol.Flags()&ast.SymbolFlagsAlias != 0 && depth < maxAliasDeprecationDepth; depth++ {
		if symbol == targetSymbol {
			reachedTarget = true
			break
		}
		if isDeprecated, reason := getJsDocDeprecationUncached(typeChecker, symbol, state); isDeprecated {
			if cache != nil {
				cache.setAliasDep(origSymbol, depEntry{kind: depAlias, reason: reason})
			}
			return true, reason
		}
		if len(symbol.Declarations()) == 0 {
			break
		}
		immediateAliasedSymbol := typeChecker.GetImmediateAliasedSymbol(symbol)
		if immediateAliasedSymbol == nil || immediateAliasedSymbol == symbol {
			break
		}
		symbol = immediateAliasedSymbol
		if symbol == targetSymbol {
			reachedTarget = true
			break
		}
	}
	if !reachedTarget {
		if cache != nil {
			cache.setAliasDep(origSymbol, depEntry{kind: depNone})
		}
		return false, ""
	}
	if !checkDeprecationsOfAliasedSymbol {
		if cache != nil {
			cache.setAliasDep(origSymbol, depEntry{kind: depAliasClean})
		}
		return false, ""
	}
	isDeprecated, reason := getJsDocDeprecation(typeChecker, targetSymbol, state)
	if cache != nil {
		if isDeprecated {
			cache.setAliasDep(origSymbol, depEntry{kind: depTarget, reason: reason})
		} else {
			cache.setAliasDep(origSymbol, depEntry{kind: depNone})
		}
	}
	return isDeprecated, reason
}

func stripQuotes(text string) string {
	text = ecmascript.StringTrim(text)
	if len(text) >= 2 {
		if (strings.HasPrefix(text, "'") && strings.HasSuffix(text, "'")) ||
			(strings.HasPrefix(text, "\"") && strings.HasSuffix(text, "\"")) ||
			(strings.HasPrefix(text, "`") && strings.HasSuffix(text, "`")) {
			return text[1 : len(text)-1]
		}
	}
	return text
}

func normalizeComparableName(text string) string {
	return strings.TrimPrefix(stripQuotes(text), "#")
}

func cleanupDeprecatedReason(text string) string {
	text = ecmascript.StringTrim(text)
	if text == "" {
		return ""
	}
	text = strings.TrimPrefix(text, ":")
	text = ecmascript.StringTrim(text)
	text = strings.TrimSuffix(text, "*/")
	text = ecmascript.StringTrim(text)
	lines := strings.Split(text, "\n")
	parts := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := ecmascript.StringTrim(line)
		trimmed = strings.TrimPrefix(trimmed, "*")
		trimmed = ecmascript.StringTrim(trimmed)
		if trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return ecmascript.StringTrim(strings.Join(parts, "\n"))
}

func deprecatedReasonFromDeclaration(typeChecker *checker.Checker, declaration *ast.Node) string {
	if declaration == nil {
		return ""
	}
	if reason, found := getJsDocDeprecationTagFromNode(typeChecker, declaration); found {
		return reason
	}
	sourceFile := ast.GetSourceFileOfNode(declaration)
	if sourceFile == nil {
		return ""
	}
	text := sourceFile.Text()
	if text == "" {
		return ""
	}

	start := declaration.Pos()
	if start < 0 || start > len(text) {
		return ""
	}
	windowStart := start - declarationReasonSearchWindowBytes
	if windowStart < 0 {
		windowStart = 0
	}
	windowEnd := declaration.End()
	if windowEnd < start {
		windowEnd = start
	}
	if windowEnd > len(text) {
		windowEnd = len(text)
	}
	snippet := text[windowStart:windowEnd]
	if !strings.Contains(snippet, "@deprecated") {
		return ""
	}
	matches := deprecatedReasonPattern.FindAllStringSubmatch(snippet, -1)
	if len(matches) == 0 {
		return ""
	}
	lastMatch := matches[len(matches)-1]
	if len(lastMatch) < 2 {
		return ""
	}
	return cleanupDeprecatedReason(lastMatch[1])
}

// parseAllowSpecifiers decodes the `allow` option — type specifiers written
// either in the string shorthand or in object form.
func parseAllowSpecifiers(options []any) []typeutil.TypeOrValueSpecifier {
	if len(options) == 0 {
		return nil
	}
	optsMap, _ := options[0].(map[string]any)
	return typeutil.ParseTypeOrValueSpecifiers(optsMap["allow"])
}

func walkAst(node *ast.Node, visitor func(*ast.Node) bool) bool {
	if node == nil {
		return false
	}
	if visitor(node) {
		return true
	}
	return node.ForEachChild(func(child *ast.Node) bool {
		return walkAst(child, visitor)
	})
}

func nodeNameText(node *ast.Node) string {
	if node == nil {
		return ""
	}
	switch node.Kind {
	case ast.KindIdentifier:
		identifier := node.AsIdentifier()
		if identifier == nil {
			return ""
		}
		return identifier.Text
	case ast.KindPrivateIdentifier:
		privateIdentifier := node.AsPrivateIdentifier()
		if privateIdentifier == nil {
			return ""
		}
		return "#" + privateIdentifier.Text
	case ast.KindStringLiteral:
		stringLiteral := node.AsStringLiteral()
		if stringLiteral == nil {
			return ""
		}
		return stringLiteral.Text
	case ast.KindNumericLiteral:
		numericLiteral := node.AsNumericLiteral()
		if numericLiteral == nil {
			return ""
		}
		return numericLiteral.Text
	case ast.KindComputedPropertyName:
		computedPropertyName := node.AsComputedPropertyName()
		if computedPropertyName == nil || computedPropertyName.Expression == nil {
			return ""
		}
		return nodeNameText(computedPropertyName.Expression)
	case ast.KindBindingElement:
		bindingElement := node.AsBindingElement()
		if bindingElement == nil || bindingElement.Name() == nil {
			return ""
		}
		return nodeNameText(bindingElement.Name())
	case ast.KindSuperKeyword:
		return "super"
	case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
		// Binding patterns do not represent a single declaration name.
		return ""
	default:
		// Avoid calling Node.Text on unsupported kinds (for example binding patterns),
		// which can panic in typescript-go internals.
		return ""
	}
}

func isImportPhaseCallCallee(node *ast.Node) bool {
	return node != nil &&
		node.Kind == ast.KindMetaProperty &&
		node.AsMetaProperty().Name() != nil &&
		ast.IsImportPhaseMetaProperty(node) &&
		node.Parent != nil &&
		ast.IsCallExpression(node.Parent) &&
		node.Parent.Expression() == node
}

func symbolAtLocation(typeChecker *checker.Checker, node *ast.Node) *ast.Symbol {
	if typeChecker == nil || node == nil {
		return nil
	}
	if !isImportPhaseCallCallee(node) {
		if symbol := typeChecker.GetSymbolAtLocation(node); symbol != nil {
			return symbol
		}
	}
	switch node.Kind {
	case ast.KindPropertyAccessExpression:
		access := node.AsPropertyAccessExpression()
		if access != nil && access.Name() != nil {
			if symbol := typeChecker.GetSymbolAtLocation(access.Name()); symbol != nil {
				return symbol
			}
		}
	case ast.KindElementAccessExpression:
		access := node.AsElementAccessExpression()
		if access != nil && access.ArgumentExpression != nil {
			if symbol := typeChecker.GetSymbolAtLocation(access.ArgumentExpression); symbol != nil {
				return symbol
			}
		}
	case ast.KindJsxOpeningElement:
		opening := node.AsJsxOpeningElement()
		if opening != nil && opening.TagName != nil {
			if symbol := typeChecker.GetSymbolAtLocation(opening.TagName); symbol != nil {
				return symbol
			}
		}
	case ast.KindJsxClosingElement:
		closing := node.AsJsxClosingElement()
		if closing != nil && closing.TagName != nil {
			if symbol := typeChecker.GetSymbolAtLocation(closing.TagName); symbol != nil {
				return symbol
			}
		}
	case ast.KindJsxSelfClosingElement:
		selfClosing := node.AsJsxSelfClosingElement()
		if selfClosing != nil && selfClosing.TagName != nil {
			if symbol := typeChecker.GetSymbolAtLocation(selfClosing.TagName); symbol != nil {
				return symbol
			}
		}
	}
	for parent := node.Parent; parent != nil; parent = parent.Parent {
		if isImportPhaseCallCallee(parent) {
			continue
		}
		if symbol := typeChecker.GetSymbolAtLocation(parent); symbol != nil {
			return symbol
		}
		if parent.Kind == ast.KindPropertyAccessExpression {
			access := parent.AsPropertyAccessExpression()
			if access != nil && access.Name() != nil {
				if symbol := typeChecker.GetSymbolAtLocation(access.Name()); symbol != nil {
					return symbol
				}
			}
		}
	}
	return nil
}

func isJsxIntrinsicTagName(tagName *ast.Node) bool {
	if tagName == nil {
		return false
	}
	return (tagName.Kind == ast.KindIdentifier && scanner.IsIntrinsicJsxName(tagName.Text())) ||
		tagName.Kind == ast.KindJsxNamespacedName
}

func evaluateSignaturesDepStatus(sigs []*checker.Signature, state *sourceDeprecationState) sigDepStatus {
	if len(sigs) == 0 {
		return sigDepEmpty
	}
	hasFuncOrMethod := false
	hasNonFuncOrMethod := false
	for _, sig := range sigs {
		if sig == nil {
			hasNonFuncOrMethod = true
			continue
		}
		decl := sig.Declaration()
		if decl == nil {
			hasNonFuncOrMethod = true
			continue
		}
		if state != nil {
			if state.isDeclarationDeprecated(decl) {
				return sigDepHasDeprecated
			}
		} else if isDeclarationDeprecated(nil, decl) {
			return sigDepHasDeprecated
		}
		switch decl.Kind {
		case ast.KindFunctionDeclaration, ast.KindMethodDeclaration, ast.KindMethodSignature:
			hasFuncOrMethod = true
		default:
			hasNonFuncOrMethod = true
		}
	}
	if hasFuncOrMethod && hasNonFuncOrMethod {
		return sigDepNoneMixed
	}
	if hasFuncOrMethod {
		return sigDepNoneFuncOrMethod
	}
	return sigDepNone
}

func jsxTypeCandidateSigStatus(tc *checker.Checker, t *checker.Type, state *sourceDeprecationState, depth int) sigDepStatus {
	if tc == nil || t == nil {
		return sigDepEmpty
	}
	if depth > 8 {
		return sigDepHasDeprecated
	}
	if utils.IsTypeFlagSet(t, checker.TypeFlagsString|checker.TypeFlagsStringLiteral) {
		return sigDepNone
	}
	constructStatus := state.getTypeConstructSigStatus(tc, t)
	if constructStatus != sigDepEmpty {
		return constructStatus
	}
	callStatus := state.getTypeCallSigStatus(tc, t)
	if callStatus != sigDepEmpty {
		return callStatus
	}
	apparent := tc.GetApparentType(t)
	if apparent != nil && utils.IsUnionType(apparent) {
		hasFuncOrMethod := false
		hasNonFuncOrMethod := false
		for _, member := range apparent.AsUnionType().Types() {
			switch jsxTypeCandidateSigStatus(tc, member, state, depth+1) {
			case sigDepHasDeprecated:
				return sigDepHasDeprecated
			case sigDepNoneMixed:
				return sigDepNoneMixed
			case sigDepNoneFuncOrMethod:
				hasFuncOrMethod = true
			case sigDepNone:
				hasNonFuncOrMethod = true
			}
		}
		if hasFuncOrMethod && hasNonFuncOrMethod {
			return sigDepNoneMixed
		}
		if hasFuncOrMethod {
			return sigDepNoneFuncOrMethod
		}
		if hasNonFuncOrMethod {
			return sigDepNone
		}
	}
	return sigDepEmpty
}

func getCallLikeDeprecation(ctx rule.RuleContext, callLikeNode *ast.Node, state *sourceDeprecationState) (bool, string, bool) {
	if ctx.TypeChecker == nil || callLikeNode == nil || callLikeNode.Parent == nil {
		return false, "", false
	}
	callParent := callLikeNode.Parent
	exprNode := ast.SkipParentheses(callLikeNode)
	if exprNode == nil {
		return false, "", false
	}

	// Step 1: Symbol & alias chain check first (matches upstream priority so
	// deprecated re-export aliases report their own reason and skip signature resolution).
	var symbol *ast.Symbol
	if !isImportPhaseCallCallee(exprNode) {
		symbol = ctx.TypeChecker.GetSymbolAtLocation(exprNode)
	}
	var aliasedSymbol *ast.Symbol
	isFuncOrMethod := false
	if symbol != nil {
		aliasedSymbol = symbol
		if symbol.Flags()&ast.SymbolFlagsAlias != 0 {
			aliasedSymbol = ctx.TypeChecker.GetAliasedSymbol(symbol)
		}
		if aliasedSymbol != nil && len(aliasedSymbol.Declarations()) > 0 && aliasedSymbol.Declarations()[0] != nil {
			switch aliasedSymbol.Declarations()[0].Kind {
			case ast.KindMethodDeclaration, ast.KindFunctionDeclaration, ast.KindMethodSignature:
				isFuncOrMethod = true
			}
		}
		if isDeprecated, reason := searchForDeprecationInAliasesChain(ctx.TypeChecker, symbol, !isFuncOrMethod, state); isDeprecated {
			return true, reason, false
		}
	}

	// Step 2 (Tier 1): Callee-type candidate signature pre-check — always consult
	// GetTypeAtLocation(exprNode) so control-flow narrowing (type guards, asserts,
	// `in`, etc.) that adds a deprecated signature is never bypassed, while skipping
	// Checker_getResolvedSignature whenever zero candidate signatures are deprecated
	// and all candidates agree on resolvedNonDeprecatedSignature.
	switch callParent.Kind {
	case ast.KindJsxOpeningElement, ast.KindJsxSelfClosingElement:
		if isJsxIntrinsicTagName(exprNode) {
			// createSignatureForJSXIntrinsic always has Declaration() == nil.
			return false, "", false
		}
		exprType := ctx.TypeChecker.GetTypeAtLocation(exprNode)
		switch jsxTypeCandidateSigStatus(ctx.TypeChecker, exprType, state, 0) {
		case sigDepHasDeprecated, sigDepNoneMixed:
			// Fall through to Tier 2.
		case sigDepNoneFuncOrMethod:
			return false, "", true
		default:
			return false, "", false
		}

	case ast.KindCallExpression:
		if exprNode.Kind == ast.KindSuperKeyword {
			superType := ctx.TypeChecker.GetTypeAtLocation(exprNode)
			switch state.getTypeConstructSigStatus(ctx.TypeChecker, superType) {
			case sigDepHasDeprecated, sigDepNoneMixed:
				// Fall through to Tier 2.
			case sigDepNoneFuncOrMethod:
				return false, "", true
			default:
				return false, "", false
			}
		} else {
			rawType := ctx.TypeChecker.GetTypeAtLocation(exprNode)
			var calleeType *checker.Type
			if rawType != nil {
				calleeType = ctx.TypeChecker.GetNonNullableType(rawType)
			}
			callStatus := state.getTypeCallSigStatus(ctx.TypeChecker, calleeType)
			switch callStatus {
			case sigDepHasDeprecated, sigDepNoneMixed:
				// Fall through to Tier 2 for overload disambiguation.
			case sigDepEmpty:
				if isFuncOrMethod && aliasedSymbol != nil {
					isDeprecated, reason := getJsDocDeprecation(ctx.TypeChecker, aliasedSymbol, state)
					return isDeprecated, reason, false
				}
				return false, "", false
			case sigDepNoneFuncOrMethod:
				return false, "", true
			default:
				return false, "", false
			}
		}

	case ast.KindTaggedTemplateExpression:
		rawType := ctx.TypeChecker.GetTypeAtLocation(exprNode)
		var calleeType *checker.Type
		if rawType != nil {
			calleeType = ctx.TypeChecker.GetNonNullableType(rawType)
		}
		callStatus := state.getTypeCallSigStatus(ctx.TypeChecker, calleeType)
		switch callStatus {
		case sigDepHasDeprecated, sigDepNoneMixed:
			// Fall through to Tier 2.
		case sigDepEmpty:
			if isFuncOrMethod && aliasedSymbol != nil {
				isDeprecated, reason := getJsDocDeprecation(ctx.TypeChecker, aliasedSymbol, state)
				return isDeprecated, reason, false
			}
			return false, "", false
		case sigDepNoneFuncOrMethod:
			return false, "", true
		default:
			return false, "", false
		}

	case ast.KindNewExpression:
		rawType := ctx.TypeChecker.GetTypeAtLocation(exprNode)
		var exprType *checker.Type
		if rawType != nil {
			exprType = ctx.TypeChecker.GetNonNullableType(rawType)
		}
		constructStatus := state.getTypeConstructSigStatus(ctx.TypeChecker, exprType)
		switch constructStatus {
		case sigDepHasDeprecated, sigDepNoneMixed:
			// Fall through to Tier 2.
		case sigDepEmpty:
			callStatus := state.getTypeCallSigStatus(ctx.TypeChecker, exprType)
			switch callStatus {
			case sigDepHasDeprecated, sigDepNoneMixed:
				// Fall through to Tier 2.
			case sigDepEmpty:
				if isFuncOrMethod && aliasedSymbol != nil {
					isDeprecated, reason := getJsDocDeprecation(ctx.TypeChecker, aliasedSymbol, state)
					return isDeprecated, reason, false
				}
				return false, "", false
			case sigDepNoneFuncOrMethod:
				return false, "", true
			default:
				return false, "", false
			}
		case sigDepNoneFuncOrMethod:
			return false, "", true
		default:
			return false, "", false
		}
	}

	// Step 3 (Tier 2): Overload disambiguation — runs only when >= 1 candidate
	// signature is deprecated or non-deprecated candidates mix func/method and
	// non-func/method declaration kinds.
	signature := checker.Checker_getResolvedSignature(ctx.TypeChecker, callParent, nil, checker.CheckModeNormal)
	if signature == nil {
		return false, "", false
	}
	signatureDecl := signature.Declaration()
	signatureDeprecated := false
	if signatureDecl != nil {
		if state != nil {
			signatureDeprecated = state.isDeclarationDeprecated(signatureDecl)
		} else {
			signatureDeprecated = isDeclarationDeprecated(ctx.TypeChecker, signatureDecl)
		}
	}
	resolvedNonDeprecatedSignature := signatureDecl != nil &&
		(signatureDecl.Kind == ast.KindFunctionDeclaration ||
			signatureDecl.Kind == ast.KindMethodDeclaration ||
			signatureDecl.Kind == ast.KindMethodSignature) &&
		!signatureDeprecated
	if signatureDeprecated {
		reason := getJsDocDeprecationFromNode(ctx.TypeChecker, signatureDecl)
		return true, reason, false
	}
	if signatureDecl == nil && isFuncOrMethod && aliasedSymbol != nil {
		isDeprecated, reason := getJsDocDeprecation(ctx.TypeChecker, aliasedSymbol, state)
		return isDeprecated, reason, false
	}
	return false, "", resolvedNonDeprecatedSignature
}

func getCallLikeDeprecationInfo(ctx rule.RuleContext, node *ast.Node, state *sourceDeprecationState) callLikeDeprecationInfo {
	callLikeNode := getCallLikeNode(node)
	if callLikeNode == nil {
		return callLikeDeprecationInfo{checked: true}
	}
	isDeprecated, reason, resolvedNonDeprecatedSignature := getCallLikeDeprecation(ctx, callLikeNode, state)
	return callLikeDeprecationInfo{
		checked:                        true,
		callLikeNode:                   callLikeNode,
		isDeprecated:                   isDeprecated,
		reason:                         reason,
		resolvedNonDeprecatedSignature: resolvedNonDeprecatedSignature,
	}
}

func findExportSymbol(tc *checker.Checker, container *ast.Symbol, name string, meaning ast.SymbolFlags) *ast.Symbol {
	if tc == nil || container == nil {
		return nil
	}
	container = tc.GetMergedSymbol(tc.SkipAlias(container))
	if container == nil {
		return nil
	}
	if exports := container.Exports(); exports != nil {
		if sym := exports.Get(name); sym != nil {
			resolved := tc.GetMergedSymbol(tc.SkipAlias(sym))
			if resolved != nil && resolved.Flags()&meaning != 0 {
				return resolved
			}
		}
	}
	if container.Flags()&ast.SymbolFlagsModule != 0 {
		for _, sym := range tc.GetExportsOfModule(container) {
			if sym == nil || sym.Name() != name {
				continue
			}
			resolved := tc.GetMergedSymbol(tc.SkipAlias(sym))
			if resolved != nil && resolved.Flags()&meaning != 0 {
				return resolved
			}
		}
	}
	return nil
}

// resolveActiveJsxNamespace mirrors tsgo's Checker.getJsxNamespaceAt for
// classic JSX modes. In automatic JSX runtime modes (react-jsx / react-jsxdev /
// @jsxImportSource), tsgo resolves the JSX namespace from an implicit external
// runtime import, so this returns (nil, false) to defer safely to
// Checker_getContextualType.
func resolveActiveJsxNamespace(ctx rule.RuleContext, elementNode *ast.Node) (*ast.Symbol, bool) {
	tc := ctx.TypeChecker
	if tc == nil || elementNode == nil {
		return nil, false
	}
	p := program.FromContext(&ctx)
	if !p.IsValid() || p.Options() == nil {
		return nil, false
	}
	opts := p.Options()
	if ctx.SourceFile == nil || ast.GetJSXImplicitImportBase(opts, ctx.SourceFile) != "" {
		return nil, false
	}
	namespaceName := tc.GetJsxNamespace(elementNode)
	if namespaceName != "" {
		if resolvedNs := tc.ResolveName(namespaceName, elementNode, ast.SymbolFlagsNamespace, false); resolvedNs != nil {
			if candidate := findExportSymbol(tc, resolvedNs, "JSX", ast.SymbolFlagsNamespace); candidate != nil {
				return candidate, true
			}
		}
	}
	if globalJSX := tc.GetGlobalSymbol("JSX", ast.SymbolFlagsNamespace, nil); globalJSX != nil {
		return tc.GetMergedSymbol(tc.SkipAlias(globalJSX)), true
	}
	return nil, true
}

func getJsxNamespaceInfo(tc *checker.Checker, ns *ast.Symbol, state *sourceDeprecationState) jsxNamespaceInfo {
	if tc == nil || ns == nil {
		return jsxNamespaceInfo{}
	}
	if state != nil && state.checkerCache != nil {
		if info, ok := state.checkerCache.jsxNamespaces[ns]; ok {
			return info
		}
	}
	info := jsxNamespaceInfo{
		hasLibraryManagedAttributes: findExportSymbol(tc, ns, "LibraryManagedAttributes", ast.SymbolFlagsType) != nil,
	}
	if iaSym := findExportSymbol(tc, ns, "IntrinsicAttributes", ast.SymbolFlagsType); iaSym != nil {
		iaType := tc.GetDeclaredTypeOfSymbol(iaSym)
		if iaType == nil ||
			utils.IsTypeFlagSet(iaType, checker.TypeFlagsAny|checker.TypeFlagsUnknown|checker.TypeFlagsNever|checker.TypeFlagsUnion|checker.TypeFlagsConditional|checker.TypeFlagsTypeParameter|checker.TypeFlagsIndexedAccess|checker.TypeFlagsSubstitution) ||
			(checker.Type_flags(iaType)&checker.TypeFlagsObject != 0 &&
				checker.Type_objectFlags(iaType)&(checker.ObjectFlagsMapped|checker.ObjectFlagsReverseMapped) != 0) {
			info.intrinsicAttrsHasDeprecated = true
		} else {
			for _, indexInfo := range checker.Checker_getIndexInfosOfType(tc, iaType) {
				if indexInfo != nil && indexInfo.Declaration() != nil {
					if state != nil {
						if state.isDeclarationDeprecated(indexInfo.Declaration()) {
							info.intrinsicAttrsHasDeprecated = true
							break
						}
					} else if isDeclarationDeprecated(tc, indexInfo.Declaration()) {
						info.intrinsicAttrsHasDeprecated = true
						break
					}
				}
			}
			if !info.intrinsicAttrsHasDeprecated {
				for _, prop := range tc.GetPropertiesOfType(iaType) {
					if dep, _ := searchForDeprecationInAliasesChain(tc, prop, true, state); dep {
						info.intrinsicAttrsHasDeprecated = true
						break
					}
				}
			}
		}
	}
	if state != nil && state.checkerCache != nil {
		state.checkerCache.setJsxNamespaceInfo(ns, info)
	}
	return info
}

func resolveFastJsxPropsType(ctx rule.RuleContext, elementNode *ast.Node, tagName *ast.Node, state *sourceDeprecationState) (*checker.Type, bool) {
	tc := ctx.TypeChecker
	// Both intrinsic elements and function components flow through tsgo's
	// getJsxPropsTypeFromCallSignature, which applies JSX.LibraryManagedAttributes
	// and intersects JSX.IntrinsicAttributes. Only take the direct fast path when
	// the active JSX namespace is resolved, defines no LibraryManagedAttributes,
	// and has zero deprecated IntrinsicAttributes properties.
	ns, known := resolveActiveJsxNamespace(ctx, elementNode)
	if !known {
		return nil, false
	}
	nsInfo := getJsxNamespaceInfo(tc, ns, state)
	if nsInfo.hasLibraryManagedAttributes || nsInfo.intrinsicAttrsHasDeprecated {
		return nil, false
	}
	if isJsxIntrinsicTagName(tagName) {
		sym := tc.GetSymbolAtLocation(tagName)
		if sym != nil && sym.CheckFlags()&ast.CheckFlagsIndexSymbol == 0 {
			return checker.Checker_getTypeOfSymbol(tc, sym), false
		}
		return nil, false
	}
	tagType := tc.GetTypeAtLocation(tagName)
	if tagType == nil || utils.IsTypeFlagSet(tagType, checker.TypeFlagsString|checker.TypeFlagsStringLiteral|checker.TypeFlagsAny|checker.TypeFlagsUnknown) {
		return nil, false
	}
	if len(tc.GetSignaturesOfType(tagType, checker.SignatureKindConstruct)) != 0 {
		return nil, false
	}
	callSigs := tc.GetSignaturesOfType(tagType, checker.SignatureKindCall)
	if len(callSigs) != 1 || callSigs[0] == nil {
		return nil, false
	}
	sig := callSigs[0]
	params := sig.Parameters()
	if len(params) == 0 || params[0] == nil || (sig.HasRestParameter() && len(params) == 1) {
		return nil, false
	}
	firstParamType := checker.Checker_getTypeOfSymbol(tc, params[0])
	if firstParamType == nil {
		return nil, false
	}
	if checker.Type_flags(firstParamType)&checker.TypeFlagsObject == 0 {
		return nil, false
	}
	if checker.Type_objectFlags(firstParamType)&(checker.ObjectFlagsMapped|checker.ObjectFlagsReverseMapped|checker.ObjectFlagsContainsIntersections) != 0 {
		return nil, false
	}
	return firstParamType, true
}

func getJsxAttributeDeprecation(ctx rule.RuleContext, elementNode *ast.Node, propertyName string, state *sourceDeprecationState) (bool, string) {
	if ctx.TypeChecker == nil || elementNode == nil || propertyName == "" {
		return false, ""
	}
	var tagName *ast.Node
	switch elementNode.Kind {
	case ast.KindJsxSelfClosingElement:
		tagName = elementNode.AsJsxSelfClosingElement().TagName
	case ast.KindJsxOpeningElement:
		tagName = elementNode.AsJsxOpeningElement().TagName
	}
	if tagName == nil {
		return false, ""
	}

	var fastPropsType *checker.Type
	var fastIsFunc bool
	if state != nil {
		if state.lastJsxElement != elementNode {
			state.lastJsxElement = elementNode
			state.lastJsxFastPropsType, state.lastJsxFastIsFunc = resolveFastJsxPropsType(ctx, elementNode, tagName, state)
			state.lastJsxHasContext = false
			state.lastJsxContextType = nil
		}
		fastPropsType = state.lastJsxFastPropsType
		fastIsFunc = state.lastJsxFastIsFunc
	} else {
		fastPropsType, fastIsFunc = resolveFastJsxPropsType(ctx, elementNode, tagName, state)
	}

	if fastPropsType != nil {
		if prop := checker.Checker_getPropertyOfType(ctx.TypeChecker, fastPropsType, propertyName); prop != nil {
			if !fastIsFunc || prop.CheckFlags()&ast.CheckFlagsSynthetic == 0 {
				return getJsDocDeprecation(ctx.TypeChecker, prop, state)
			}
		}
	}

	var contextualType *checker.Type
	if state != nil {
		if !state.lastJsxHasContext {
			state.lastJsxContextType = checker.Checker_getContextualType(ctx.TypeChecker, tagName, checker.ContextFlagsNone)
			state.lastJsxHasContext = true
		}
		contextualType = state.lastJsxContextType
	} else {
		contextualType = checker.Checker_getContextualType(ctx.TypeChecker, tagName, checker.ContextFlagsNone)
	}
	if contextualType == nil {
		return false, ""
	}
	symbol := checker.Checker_getPropertyOfType(ctx.TypeChecker, contextualType, propertyName)
	return getJsDocDeprecation(ctx.TypeChecker, symbol, state)
}

func getBindingPatternSourceType(ctx rule.RuleContext, bindingPattern *ast.Node, seen map[*ast.Node]bool) *checker.Type {
	if ctx.TypeChecker == nil || bindingPattern == nil {
		return nil
	}
	current := bindingPattern
	for current != nil {
		if seen[current] {
			return nil
		}
		seen[current] = true
		switch current.Kind {
		case ast.KindVariableDeclaration:
			varDecl := current.AsVariableDeclaration()
			if varDecl == nil {
				return nil
			}
			if varDecl.Type != nil {
				return utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, varDecl.Type)
			}
			if varDecl.Initializer != nil {
				return utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, varDecl.Initializer)
			}
			return nil
		case ast.KindParameter:
			parameter := current.AsParameterDeclaration()
			if parameter == nil {
				return nil
			}
			if parameter.Type != nil {
				return utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, parameter.Type)
			}
			if parameter.Initializer != nil {
				return utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, parameter.Initializer)
			}
			return nil
		case ast.KindBindingElement:
			bindingElem := current.AsBindingElement()
			if bindingElem == nil {
				return nil
			}
			if current.Parent == nil {
				return nil
			}
			parentPattern := current.Parent
			if (bindingElem.Initializer != nil || parentPattern.Kind == ast.KindArrayBindingPattern) && bindingElem.Name() != nil {
				if bindingType := utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, bindingElem.Name()); bindingType != nil {
					return bindingType
				}
			}
			parentSourceType := getBindingPatternSourceType(ctx, parentPattern, seen)
			if parentSourceType == nil {
				return nil
			}
			propertyName := bindingElementPropertyName(bindingElem)
			if propertyName == "" {
				return nil
			}
			property := checker.Checker_getPropertyOfType(ctx.TypeChecker, parentSourceType, propertyName)
			if property == nil {
				return nil
			}
			propType := ctx.TypeChecker.GetTypeOfSymbolAtLocation(property, current)
			if constraint := checker.Checker_getBaseConstraintOfType(ctx.TypeChecker, propType); constraint != nil {
				return constraint
			}
			return propType
		case ast.KindObjectBindingPattern:
			current = current.Parent
			continue
		}
		current = current.Parent
	}
	return nil
}

func getDeprecationReason(
	ctx rule.RuleContext,
	node *ast.Node,
	callLikeDeprecation callLikeDeprecationInfo,
	state *sourceDeprecationState,
) (bool, string) {
	if ctx.TypeChecker == nil || node == nil {
		return false, ""
	}
	if !callLikeDeprecation.checked {
		callLikeDeprecation = getCallLikeDeprecationInfo(ctx, node, state)
	}
	if callLikeDeprecation.callLikeNode != nil {
		return callLikeDeprecation.isDeprecated, callLikeDeprecation.reason
	}
	if node.Parent != nil && node.Parent.Kind == ast.KindJsxAttribute && node.Kind != ast.KindSuperKeyword {
		if jsxAttr := node.Parent.AsJsxAttribute(); jsxAttr != nil && jsxAttr.Name() == node &&
			node.Parent.Parent != nil && node.Parent.Parent.Parent != nil {
			return getJsxAttributeDeprecation(ctx, node.Parent.Parent.Parent, node.Text(), state)
		}
	}
	if node.Parent != nil && node.Kind != ast.KindSuperKeyword {
		parent := node.Parent
		if parent.Kind == ast.KindBindingElement {
			bindingElement := parent.AsBindingElement()
			if bindingElement != nil && bindingElement.DotDotDotToken == nil {
				isBindingTarget := bindingElement.Name() == node ||
					(bindingElement.PropertyName != nil && bindingElement.PropertyName == node)
				if isBindingTarget {
					bindingPattern := parent.Parent
					if bindingPattern != nil && bindingPattern.Kind == ast.KindObjectBindingPattern {
						sourceType := getBindingPatternSourceType(ctx, bindingPattern, map[*ast.Node]bool{})
						if sourceType == nil {
							sourceType = utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, bindingPattern)
						}
						if sourceType != nil {
							bindingNode := node
							if bindingElement.PropertyName != nil {
								bindingNode = bindingElement.PropertyName
							}
							propertyName := bindingElementPropertyName(bindingElement)
							if propertyName == "" && bindingElement.PropertyName != nil {
								if resolvedName, ok := elementAccessPropertyName(ctx, bindingElement.PropertyName); ok {
									propertyName = resolvedName
								}
							}
							if propertyName == "" {
								propertyName = node.Text()
							}
							if propertyName != "" {
								property := checker.Checker_getPropertyOfType(ctx.TypeChecker, sourceType, propertyName)
								if isDeprecated, reason := getJsDocDeprecation(ctx.TypeChecker, property, state); isDeprecated {
									return true, reason
								}
								if propertySymbol := ctx.TypeChecker.GetSymbolAtLocation(bindingNode); propertySymbol != nil {
									if propertySymbol.ValueDeclaration() != nil && propertySymbol.ValueDeclaration().Kind == ast.KindBindingElement {
										propertySymbol = nil
									}
									if isDeprecated, reason := searchForDeprecationInAliasesChain(ctx.TypeChecker, propertySymbol, true, state); isDeprecated {
										return true, reason
									}
									if isDeprecated, reason := getJsDocDeprecation(ctx.TypeChecker, propertySymbol, state); isDeprecated {
										return true, reason
									}
								}
								if property != nil {
									if isDeprecated, reason := searchForDeprecationInAliasesChain(ctx.TypeChecker, property, true, state); isDeprecated {
										return true, reason
									}
								}
							}
						}
					}
				}
			}
		}
		if parent.Kind == ast.KindShorthandPropertyAssignment && parent.Name() == node && parent.Parent != nil {
			// Check the shorthand property's own deprecation first (matching upstream
			// priority when both the property and referenced value are deprecated).
			parentType := ctx.TypeChecker.GetTypeAtLocation(parent.Parent)
			if parentType != nil {
				propertySymbol := ctx.TypeChecker.GetSymbolAtLocation(node)
				property := checker.Checker_getPropertyOfType(ctx.TypeChecker, parentType, node.Text())
				if isDeprecated, reason := searchForDeprecationInAliasesChain(ctx.TypeChecker, propertySymbol, true, state); isDeprecated {
					return true, reason
				}
				if isDeprecated, reason := getJsDocDeprecation(ctx.TypeChecker, property, state); isDeprecated {
					return true, reason
				}
				if isDeprecated, reason := getJsDocDeprecation(ctx.TypeChecker, propertySymbol, state); isDeprecated {
					return true, reason
				}
			}
			valueSym := ctx.TypeChecker.ResolveName(node.Text(), node, ast.SymbolFlagsValue|ast.SymbolFlagsAlias, false)
			if valueSym != nil {
				valueSym = ctx.TypeChecker.GetMergedSymbol(valueSym)
			} else {
				valueSym = ctx.TypeChecker.GetShorthandAssignmentValueSymbol(parent)
			}
			if isDeprecated, reason := searchForDeprecationInAliasesChain(ctx.TypeChecker, valueSym, true, state); isDeprecated {
				return true, reason
			}
			return false, ""
		}
	}
	return searchForDeprecationInAliasesChain(ctx.TypeChecker, ctx.TypeChecker.GetSymbolAtLocation(node), true, state)
}

func isWithinJsxClosingElement(node *ast.Node, pos int, end int) bool {
	for current := node; current != nil; current = current.Parent {
		switch current.Kind {
		case ast.KindJsxClosingElement:
			closingElement := current.AsJsxClosingElement()
			return closingElement != nil &&
				closingElement.TagName != nil &&
				closingElement.TagName.Pos() == pos &&
				closingElement.TagName.End() == end
		case ast.KindIdentifier,
			ast.KindThisKeyword,
			ast.KindPrivateIdentifier,
			ast.KindJsxNamespacedName,
			ast.KindPropertyAccessExpression:
			continue
		default:
			return false
		}
	}
	return false
}

func symbolIsDeprecated(typeChecker *checker.Checker, symbol *ast.Symbol, state *sourceDeprecationState) bool {
	if typeChecker == nil || symbol == nil {
		return false
	}
	isDeprecated, _ := getJsDocDeprecation(typeChecker, symbol, state)
	return isDeprecated
}

func resolvedSymbolIsDeprecated(typeChecker *checker.Checker, symbol *ast.Symbol, state *sourceDeprecationState) bool {
	isDeprecated, _ := searchForDeprecationInAliasesChain(typeChecker, symbol, true, state)
	return isDeprecated
}

func bindingElementPropertyName(bindingElement *ast.BindingElement) string {
	if bindingElement == nil {
		return ""
	}
	if bindingElement.PropertyName != nil {
		switch bindingElement.PropertyName.Kind {
		case ast.KindIdentifier:
			return bindingElement.PropertyName.AsIdentifier().Text
		case ast.KindStringLiteral:
			return bindingElement.PropertyName.AsStringLiteral().Text
		case ast.KindNumericLiteral:
			return bindingElement.PropertyName.Text()
		}
	}
	if bindingElement.Name() != nil && bindingElement.Name().Kind == ast.KindIdentifier {
		return bindingElement.Name().AsIdentifier().Text
	}
	return ""
}

func elementAccessPropertyName(ctx rule.RuleContext, argument *ast.Node) (string, bool) {
	name, _, ok := elementAccessPropertyNameAndType(ctx, argument)
	return name, ok
}

func elementAccessPropertyNameAndType(ctx rule.RuleContext, argument *ast.Node) (string, *checker.Type, bool) {
	if ctx.TypeChecker == nil || argument == nil {
		return "", nil, false
	}
	propertyType := ctx.TypeChecker.GetTypeAtLocation(argument)
	if propertyType == nil {
		return "", nil, false
	}
	flags := checker.Type_flags(propertyType)
	if flags&(checker.TypeFlagsStringLiteral|checker.TypeFlagsNumberLiteral|checker.TypeFlagsBigIntLiteral) == 0 {
		return "", propertyType, false
	}
	literalType := propertyType.AsLiteralType()
	if literalType == nil {
		return "", propertyType, false
	}
	if flags&checker.TypeFlagsStringLiteral != 0 {
		value, ok := literalType.Value().(string)
		return value, propertyType, ok
	}
	if flags&checker.TypeFlagsNumberLiteral != 0 {
		return checker.ValueToString(literalType.Value()), propertyType, true
	}
	if flags&checker.TypeFlagsBigIntLiteral != 0 {
		// Upstream applies String() to TypeScript's PseudoBigInt object.
		return "[object Object]", propertyType, true
	}
	return "", propertyType, false
}

func isPropertyLikeDeclaration(node *ast.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindPropertyDeclaration,
		ast.KindPropertySignature,
		ast.KindMethodDeclaration,
		ast.KindMethodSignature,
		ast.KindGetAccessor,
		ast.KindSetAccessor:
		return true
	default:
		return false
	}
}

func declarationNameNode(node *ast.Node) *ast.Node {
	if node == nil {
		return nil
	}
	if node.Kind == ast.KindVariableDeclaration {
		variableDeclaration := node.AsVariableDeclaration()
		if variableDeclaration == nil {
			return nil
		}
		return variableDeclaration.Name()
	}
	return node.Name()
}

func (s *sourceDeprecationState) streamLookup(
	kind sourceDeprecationLookupKind,
	targetName string,
	argCount int,
	matchArgCount bool,
	propertyOnly bool,
) (bool, string) {
	if s == nil || s.typeChecker == nil || s.sourceFile == nil || !s.hasDeprecatedText || targetName == "" {
		return false, ""
	}
	root := s.sourceFile.AsNode()

	switch kind {
	case sourceDeprecationAny:
		found := false
		reason := ""
		walkAst(root, func(node *ast.Node) bool {
			if node == nil || (propertyOnly && !isPropertyLikeDeclaration(node)) {
				return false
			}
			nameNode := declarationNameNode(node)
			if nameNode == nil || normalizeComparableName(nodeNameText(nameNode)) != targetName {
				return false
			}
			if !s.isDeclarationDeprecated(node) {
				return false
			}
			found = true
			if reason == "" {
				reason = s.deprecatedReasonFromDeclaration(node)
			}
			return reason != ""
		})
		return found, reason

	case sourceDeprecationVariable:
		found := false
		reason := ""
		walkAst(root, func(node *ast.Node) bool {
			if node == nil || node.Kind != ast.KindVariableDeclaration {
				return false
			}
			nameNode := declarationNameNode(node)
			if nameNode == nil || normalizeComparableName(nodeNameText(nameNode)) != targetName {
				return false
			}
			if !s.isDeclarationDeprecated(node) {
				return false
			}
			found = true
			if reason == "" {
				reason = s.deprecatedReasonFromDeclaration(node)
			}
			return reason != ""
		})
		return found, reason

	case sourceDeprecationStructuralProperty:
		found := false
		allDeprecated := true
		reason := ""
		walkAst(root, func(node *ast.Node) bool {
			if node == nil || (node.Kind != ast.KindPropertyAssignment &&
				node.Kind != ast.KindPropertySignature &&
				node.Kind != ast.KindPropertyDeclaration) {
				return false
			}
			nameNode := declarationNameNode(node)
			if nameNode == nil || normalizeComparableName(nodeNameText(nameNode)) != targetName {
				return false
			}
			found = true
			if !s.isDeclarationDeprecated(node) {
				allDeprecated = false
				return false
			}
			if reason == "" {
				reason = s.deprecatedReasonFromDeclaration(node)
			}
			return reason != ""
		})
		return found && allDeprecated, reason

	case sourceDeprecationMethod:
		sigFound := false
		sigAllDeprecated := true
		sigReason := ""
		bodyFound := false
		bodyAllDeprecated := true
		bodyReason := ""
		walkAst(root, func(node *ast.Node) bool {
			if node == nil || (node.Kind != ast.KindMethodDeclaration && node.Kind != ast.KindMethodSignature) {
				return false
			}
			if matchArgCount && len(node.Parameters()) != argCount {
				return false
			}
			nameNode := declarationNameNode(node)
			if nameNode == nil || normalizeComparableName(nodeNameText(nameNode)) != targetName {
				return false
			}
			if node.Body() == nil {
				sigFound = true
				if !s.isDeclarationDeprecated(node) {
					sigAllDeprecated = false
				} else if sigReason == "" {
					sigReason = s.deprecatedReasonFromDeclaration(node)
				}
			} else {
				bodyFound = true
				if !s.isDeclarationDeprecated(node) {
					bodyAllDeprecated = false
				} else if bodyReason == "" {
					bodyReason = s.deprecatedReasonFromDeclaration(node)
				}
			}
			return false
		})
		if sigFound {
			return sigAllDeprecated, sigReason
		}
		return bodyFound && bodyAllDeprecated, bodyReason

	case sourceDeprecationFunction:
		sigFound := false
		sigAllDeprecated := true
		sigReason := ""
		bodyFound := false
		bodyAllDeprecated := true
		bodyReason := ""
		walkAst(root, func(node *ast.Node) bool {
			if node == nil || node.Kind != ast.KindFunctionDeclaration {
				return false
			}
			if matchArgCount && len(node.Parameters()) != argCount {
				return false
			}
			nameNode := declarationNameNode(node)
			if nameNode == nil || normalizeComparableName(nodeNameText(nameNode)) != targetName {
				return false
			}
			if node.Body() == nil {
				sigFound = true
				if !s.isDeclarationDeprecated(node) {
					sigAllDeprecated = false
				} else if sigReason == "" {
					sigReason = s.deprecatedReasonFromDeclaration(node)
				}
			} else {
				bodyFound = true
				if !s.isDeclarationDeprecated(node) {
					bodyAllDeprecated = false
				} else if bodyReason == "" {
					bodyReason = s.deprecatedReasonFromDeclaration(node)
				}
			}
			return false
		})
		if sigFound {
			return sigAllDeprecated, sigReason
		}
		return bodyFound && bodyAllDeprecated, bodyReason

	case sourceDeprecationProperty:
		found := false
		allDeprecated := true
		reason := ""
		walkAst(root, func(node *ast.Node) bool {
			if node == nil || !isPropertyLikeDeclaration(node) {
				return false
			}
			nameNode := declarationNameNode(node)
			if nameNode == nil || normalizeComparableName(nodeNameText(nameNode)) != targetName {
				return false
			}
			found = true
			if !s.isDeclarationDeprecated(node) {
				allDeprecated = false
				return false
			}
			if reason == "" {
				reason = s.deprecatedReasonFromDeclaration(node)
			}
			return reason != ""
		})
		return found && allDeprecated, reason
	}
	return false, ""
}

func (s *sourceDeprecationState) ensureIndexed() {
	s.ensureIndexedWithObserver(nil)
}

func comparableDeclarationName(nameNode *ast.Node) string {
	if nameNode == nil {
		return ""
	}
	if nameNode.Kind == ast.KindIdentifier {
		identifier := nameNode.AsIdentifier()
		if identifier == nil {
			return ""
		}
		return identifier.Text
	}
	return normalizeComparableName(nodeNameText(nameNode))
}

func (s *sourceDeprecationState) ensureIndexedWithObserver(onTriviaScan func(*ast.Node)) {
	if s.indexed {
		return
	}
	s.indexed = true
	if s.sourceFile == nil || !s.hasDeprecatedText {
		return
	}
	// Single-pass AST walk: collect named declaration nodes alongside the set
	// of names that have at least one potentially deprecated declaration, then
	// retain sibling declarations only for those names.
	bufPtr, _ := indexedDeclarationsPool.Get().(*[]*ast.Node)
	if bufPtr == nil {
		buf := make([]*ast.Node, 0, 64)
		bufPtr = &buf
	}
	declarations := (*bufPtr)[:0]
	defer func() {
		clear(declarations)
		if cap(declarations) <= maxPooledIndexedDeclarations {
			*bufPtr = declarations[:0]
			indexedDeclarationsPool.Put(bufPtr)
		}
	}()
	var singleDeprecatedName string
	var deprecatedNames map[string]struct{}
	root := s.sourceFile.AsNode()
	walkAst(root, func(node *ast.Node) bool {
		if node == nil {
			return false
		}
		nameNode := declarationNameNode(node)
		if nameNode == nil {
			return false
		}
		declarations = append(declarations, node)
		if !mayHaveDeprecatedDeclaration(node, onTriviaScan) {
			return false
		}
		key := comparableDeclarationName(nameNode)
		if key == "" {
			return false
		}
		if singleDeprecatedName == "" {
			singleDeprecatedName = key
		} else if singleDeprecatedName != key {
			if deprecatedNames == nil {
				deprecatedNames = make(map[string]struct{}, 4)
				deprecatedNames[singleDeprecatedName] = struct{}{}
			}
			deprecatedNames[key] = struct{}{}
		}
		return false
	})
	if singleDeprecatedName == "" {
		return
	}
	if deprecatedNames == nil {
		var matched []*ast.Node
		for _, node := range declarations {
			if comparableDeclarationName(declarationNameNode(node)) == singleDeprecatedName {
				matched = append(matched, node)
			}
		}
		if len(matched) > 0 {
			s.declsByName = map[string][]*ast.Node{singleDeprecatedName: matched}
		}
		return
	}
	declsByName := make(map[string][]*ast.Node, len(deprecatedNames))
	for _, node := range declarations {
		key := comparableDeclarationName(declarationNameNode(node))
		if key == "" {
			continue
		}
		if _, ok := deprecatedNames[key]; !ok {
			continue
		}
		declsByName[key] = append(declsByName[key], node)
	}
	s.declsByName = declsByName
}

func (s *sourceDeprecationState) deprecatedInfoByTargetName(targetName string, propertyOnly bool) (bool, string) {
	if s == nil || s.typeChecker == nil || s.sourceFile == nil || !s.hasDeprecatedText || targetName == "" {
		return false, ""
	}
	if !propertyOnly {
		return s.lookup(sourceDeprecationAny, targetName, 0, false)
	}
	if s.indexed {
		return s.deprecatedInfoFromNodes(s.declsByName[targetName], true)
	}
	return s.streamLookup(sourceDeprecationAny, targetName, 0, false, true)
}

func (s *sourceDeprecationState) deprecatedInfoFromNodes(nodes []*ast.Node, propertyOnly bool) (bool, string) {
	found := false
	reason := ""
	for _, node := range nodes {
		if propertyOnly && !isPropertyLikeDeclaration(node) {
			continue
		}
		if !s.isDeclarationDeprecated(node) {
			continue
		}
		found = true
		if reason == "" {
			reason = s.deprecatedReasonFromDeclaration(node)
		}
		if reason != "" {
			break
		}
	}
	return found, reason
}

func (s *sourceDeprecationState) deprecatedVariableInfoFromNodes(nodes []*ast.Node) (bool, string) {
	found := false
	reason := ""
	for _, node := range nodes {
		if node.Kind != ast.KindVariableDeclaration {
			continue
		}
		if !s.isDeclarationDeprecated(node) {
			continue
		}
		found = true
		if reason == "" {
			reason = s.deprecatedReasonFromDeclaration(node)
		}
		if reason != "" {
			break
		}
	}
	return found, reason
}

func (s *sourceDeprecationState) deprecatedStructuralPropertyInfoFromNodes(nodes []*ast.Node) (bool, string) {
	found := false
	allDeprecated := true
	reason := ""
	for _, node := range nodes {
		if node.Kind != ast.KindPropertyAssignment &&
			node.Kind != ast.KindPropertySignature &&
			node.Kind != ast.KindPropertyDeclaration {
			continue
		}
		found = true
		if !s.isDeclarationDeprecated(node) {
			allDeprecated = false
			continue
		}
		if reason == "" {
			reason = s.deprecatedReasonFromDeclaration(node)
		}
		if reason != "" {
			break
		}
	}
	return found && allDeprecated, reason
}

func (s *sourceDeprecationState) deprecatedMethodInfoFromNodes(nodes []*ast.Node, argCount int, matchArgCount bool) (bool, string) {
	sigFound := false
	sigAllDeprecated := true
	sigReason := ""
	bodyFound := false
	bodyAllDeprecated := true
	bodyReason := ""
	for _, node := range nodes {
		if node.Kind != ast.KindMethodDeclaration && node.Kind != ast.KindMethodSignature {
			continue
		}
		if matchArgCount && len(node.Parameters()) != argCount {
			continue
		}
		if node.Body() == nil {
			sigFound = true
			if !s.isDeclarationDeprecated(node) {
				sigAllDeprecated = false
			} else if sigReason == "" {
				sigReason = s.deprecatedReasonFromDeclaration(node)
			}
		} else {
			bodyFound = true
			if !s.isDeclarationDeprecated(node) {
				bodyAllDeprecated = false
			} else if bodyReason == "" {
				bodyReason = s.deprecatedReasonFromDeclaration(node)
			}
		}
	}
	if sigFound {
		return sigAllDeprecated, sigReason
	}
	return bodyFound && bodyAllDeprecated, bodyReason
}

func (s *sourceDeprecationState) deprecatedFunctionInfoFromNodes(nodes []*ast.Node, argCount int, matchArgCount bool) (bool, string) {
	sigFound := false
	sigAllDeprecated := true
	sigReason := ""
	bodyFound := false
	bodyAllDeprecated := true
	bodyReason := ""
	for _, node := range nodes {
		if node.Kind != ast.KindFunctionDeclaration {
			continue
		}
		if matchArgCount && len(node.Parameters()) != argCount {
			continue
		}
		if node.Body() == nil {
			sigFound = true
			if !s.isDeclarationDeprecated(node) {
				sigAllDeprecated = false
			} else if sigReason == "" {
				sigReason = s.deprecatedReasonFromDeclaration(node)
			}
		} else {
			bodyFound = true
			if !s.isDeclarationDeprecated(node) {
				bodyAllDeprecated = false
			} else if bodyReason == "" {
				bodyReason = s.deprecatedReasonFromDeclaration(node)
			}
		}
	}
	if sigFound {
		return sigAllDeprecated, sigReason
	}
	return bodyFound && bodyAllDeprecated, bodyReason
}

func (s *sourceDeprecationState) deprecatedPropertyInfoFromNodes(nodes []*ast.Node) (bool, string) {
	found := false
	allDeprecated := true
	reason := ""
	for _, node := range nodes {
		if !isPropertyLikeDeclaration(node) {
			continue
		}
		found = true
		if !s.isDeclarationDeprecated(node) {
			allDeprecated = false
			continue
		}
		if reason == "" {
			reason = s.deprecatedReasonFromDeclaration(node)
		}
		if reason != "" {
			break
		}
	}
	return found && allDeprecated, reason
}

func (s *sourceDeprecationState) lookup(kind sourceDeprecationLookupKind, name string, argCount int, matchArgCount bool) (bool, string) {
	if s == nil || s.typeChecker == nil || s.sourceFile == nil || !s.hasDeprecatedText || name == "" {
		return false, ""
	}
	if s.indexed && len(s.declsByName) == 0 {
		return false, ""
	}
	targetName := normalizeComparableName(name)
	if targetName == "" {
		return false, ""
	}
	if !matchArgCount {
		argCount = 0
	}
	key := sourceDeprecationLookupKey{
		kind:          kind,
		name:          targetName,
		argCount:      argCount,
		matchArgCount: matchArgCount,
	}
	if !s.hasFirstLookup {
		var info sourceDeprecationInfo
		info.isDeprecated, info.reason = s.streamLookup(kind, targetName, argCount, matchArgCount, false)
		s.hasFirstLookup = true
		s.firstLookupKey = key
		s.firstLookupInfo = info
		return info.isDeprecated, info.reason
	}
	if s.firstLookupKey == key {
		return s.firstLookupInfo.isDeprecated, s.firstLookupInfo.reason
	}
	if s.sourceDeprecationCache != nil {
		if info, ok := s.sourceDeprecationCache[key]; ok {
			return info.isDeprecated, info.reason
		}
	}
	s.ensureIndexed()
	nodes := s.declsByName[targetName]
	if len(nodes) == 0 {
		return false, ""
	}
	info := sourceDeprecationInfo{}
	switch kind {
	case sourceDeprecationAny:
		info.isDeprecated, info.reason = s.deprecatedInfoFromNodes(nodes, false)
	case sourceDeprecationVariable:
		info.isDeprecated, info.reason = s.deprecatedVariableInfoFromNodes(nodes)
	case sourceDeprecationStructuralProperty:
		info.isDeprecated, info.reason = s.deprecatedStructuralPropertyInfoFromNodes(nodes)
	case sourceDeprecationMethod:
		info.isDeprecated, info.reason = s.deprecatedMethodInfoFromNodes(nodes, argCount, matchArgCount)
	case sourceDeprecationFunction:
		info.isDeprecated, info.reason = s.deprecatedFunctionInfoFromNodes(nodes, argCount, matchArgCount)
	case sourceDeprecationProperty:
		info.isDeprecated, info.reason = s.deprecatedPropertyInfoFromNodes(nodes)
	}
	if s.sourceDeprecationCache == nil {
		s.sourceDeprecationCache = make(map[sourceDeprecationLookupKey]sourceDeprecationInfo)
	}
	s.sourceDeprecationCache[key] = info
	return info.isDeprecated, info.reason
}

func shouldUseDeprecatedVariableSourceFallback(node *ast.Node) bool {
	if node == nil || node.Parent == nil {
		return false
	}
	switch node.Parent.Kind {
	case ast.KindPropertyAccessExpression:
		access := node.Parent.AsPropertyAccessExpression()
		return access == nil || access.Name() == nil || access.Name().AsNode() != node
	case ast.KindElementAccessExpression, ast.KindJsxAttribute, ast.KindMetaProperty:
		return false
	default:
		return true
	}
}

const maxIndexSignatureResolutionDepth = 8

// objectTypeResolvesTargetForFallback reports whether accessing propertyName on
// objectType resolves to an applicable index signature (e.g. Record<string, T>,
// `{ [k: string]: T }`, `{ [k: number]: T }`, template-literal index signatures,
// and unions/intersections thereof) or a concrete member on its non-nullable
// form. Used strictly to suppress unrelated file-wide name fallbacks — never to
// emit new deprecation diagnostics.
func objectTypeResolvesTargetForFallback(
	tc *checker.Checker,
	objectType *checker.Type,
	propertyName string,
	keyType *checker.Type,
) bool {
	if tc == nil || objectType == nil || propertyName == "" {
		return false
	}
	if keyType != nil && !utils.IsTypeFlagSet(keyType, checker.TypeFlagsStringLike|checker.TypeFlagsNumberLike) {
		return false
	}
	return objectTypeResolvesTargetRec(tc, objectType, propertyName, 0)
}

func objectTypeResolvesTargetRec(
	tc *checker.Checker,
	t *checker.Type,
	propertyName string,
	depth int,
) bool {
	if tc == nil || t == nil || propertyName == "" || depth > maxIndexSignatureResolutionDepth {
		return false
	}
	if utils.IsTypeFlagSet(t, checker.TypeFlagsAny|checker.TypeFlagsUnknown|checker.TypeFlagsNever) {
		return false
	}
	nonNull := tc.GetNonNullableType(t)
	if nonNull == nil || utils.IsTypeFlagSet(nonNull, checker.TypeFlagsAny|checker.TypeFlagsUnknown|checker.TypeFlagsNever) {
		return false
	}

	if utils.IsTypeParameter(nonNull) {
		if constraint := tc.GetBaseConstraintOfType(nonNull); constraint != nil && constraint != nonNull {
			return objectTypeResolvesTargetRec(tc, constraint, propertyName, depth+1)
		}
		return false
	}

	if utils.IsUnionType(nonNull) {
		parts := nonNull.AsUnionType().Types()
		if len(parts) == 0 {
			return false
		}
		for _, part := range parts {
			if !objectTypeResolvesTargetRec(tc, part, propertyName, depth+1) {
				return false
			}
		}
		return true
	}

	if checker.Checker_getPropertyOfType(tc, nonNull, propertyName) != nil {
		return true
	}

	if utils.IsIntersectionType(nonNull) {
		for _, part := range nonNull.Types() {
			if objectTypeResolvesTargetRec(tc, part, propertyName, depth+1) {
				return true
			}
		}
		return false
	}

	return checker.Checker_getApplicableIndexInfoForName(tc, nonNull, propertyName) != nil
}

func propertyAccessShouldSkipSourceFallback(
	ctx rule.RuleContext,
	access *ast.PropertyAccessExpression,
	name string,
) bool {
	if ctx.TypeChecker == nil || access == nil || access.Expression == nil {
		return false
	}
	rawObjectType := ctx.TypeChecker.GetTypeAtLocation(access.Expression)
	if rawObjectType != nil && (utils.IsTypeAnyType(rawObjectType) || utils.IsTypeUnknownType(rawObjectType)) {
		return true
	}
	objectType := utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, access.Expression)
	if objectType != nil && (utils.IsTypeAnyType(objectType) || utils.IsTypeUnknownType(objectType)) {
		return true
	}
	return objectTypeResolvesTargetForFallback(ctx.TypeChecker, objectType, name, nil)
}

func bindingElementSourceAndPropertyName(ctx rule.RuleContext, declaration *ast.Node) (*checker.Type, string, bool) {
	if ctx.TypeChecker == nil || declaration == nil || declaration.Kind != ast.KindBindingElement || declaration.Parent == nil {
		return nil, "", false
	}
	bindingElement := declaration.AsBindingElement()
	if bindingElement == nil || bindingElement.DotDotDotToken != nil {
		return nil, "", false
	}
	bindingPattern := declaration.Parent
	if bindingPattern.Kind != ast.KindObjectBindingPattern {
		return nil, "", false
	}
	sourceType := getBindingPatternSourceType(ctx, bindingPattern, map[*ast.Node]bool{})
	if sourceType == nil {
		sourceType = utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, bindingPattern)
	}
	if sourceType == nil {
		return nil, "", false
	}
	propertyName := bindingElementPropertyName(bindingElement)
	if propertyName == "" {
		return nil, "", false
	}
	return sourceType, propertyName, true
}

func bindingElementHasResolvedNonDeprecatedProperty(ctx rule.RuleContext, declaration *ast.Node, state *sourceDeprecationState) bool {
	sourceType, propertyName, ok := bindingElementSourceAndPropertyName(ctx, declaration)
	if !ok {
		return false
	}
	property := checker.Checker_getPropertyOfType(ctx.TypeChecker, sourceType, propertyName)
	if property == nil {
		return false
	}
	// Module namespace properties can be export aliases. Upstream checks the
	// export alias's own JSDoc here rather than merging tags from the aliased
	// function's overload declarations. A deprecated re-export still reports,
	// while an unannotated re-export of mixed overloads does not.
	if property.Flags()&ast.SymbolFlagsAlias != 0 {
		return !symbolIsDeprecated(ctx.TypeChecker, property, state)
	}
	return !resolvedSymbolIsDeprecated(ctx.TypeChecker, property, state)
}

func bindingElementResolvesForFallback(ctx rule.RuleContext, declaration *ast.Node, state *sourceDeprecationState) bool {
	sourceType, propertyName, ok := bindingElementSourceAndPropertyName(ctx, declaration)
	if !ok {
		return false
	}
	if rawType := ctx.TypeChecker.GetTypeAtLocation(declaration.Parent); rawType != nil &&
		(utils.IsTypeAnyType(rawType) || utils.IsTypeUnknownType(rawType)) {
		return true
	}
	if utils.IsTypeAnyType(sourceType) || utils.IsTypeUnknownType(sourceType) {
		return true
	}
	if property := checker.Checker_getPropertyOfType(ctx.TypeChecker, sourceType, propertyName); property != nil {
		if property.Flags()&ast.SymbolFlagsAlias != 0 {
			return !symbolIsDeprecated(ctx.TypeChecker, property, state)
		}
		return !resolvedSymbolIsDeprecated(ctx.TypeChecker, property, state)
	}
	return objectTypeResolvesTargetForFallback(ctx.TypeChecker, sourceType, propertyName, nil)
}

func propertyAccessHasResolvedNonDeprecatedProperty(ctx rule.RuleContext, node *ast.Node, state *sourceDeprecationState) bool {
	if ctx.TypeChecker == nil || node == nil {
		return false
	}
	var access *ast.PropertyAccessExpression
	if node.Kind == ast.KindPropertyAccessExpression {
		access = node.AsPropertyAccessExpression()
	} else if isPropertyAccessName(node) {
		access = node.Parent.AsPropertyAccessExpression()
	}
	if access == nil || access.Expression == nil || access.Name() == nil {
		return false
	}
	objectType := utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, access.Expression)
	if objectType == nil {
		return false
	}
	property := checker.Checker_getPropertyOfType(ctx.TypeChecker, objectType, access.Name().Text())
	if property == nil {
		return false
	}
	return !resolvedSymbolIsDeprecated(ctx.TypeChecker, property, state)
}

func hasResolvedNonDeprecatedAccessTarget(
	ctx rule.RuleContext,
	node *ast.Node,
	callLikeDeprecation callLikeDeprecationInfo,
	state *sourceDeprecationState,
) bool {
	if ctx.TypeChecker == nil || ctx.SourceFile == nil || node == nil {
		return false
	}
	if !callLikeDeprecation.checked {
		callLikeDeprecation = getCallLikeDeprecationInfo(ctx, node, state)
	}
	if callLikeDeprecation.callLikeNode != nil {
		if callLikeDeprecation.isDeprecated {
			return false
		}
		if callLikeDeprecation.resolvedNonDeprecatedSignature {
			return true
		}
	}
	if propertyAccessHasResolvedNonDeprecatedProperty(ctx, node, state) {
		return true
	}
	bindingDeclaration := node
	if bindingDeclaration.Kind != ast.KindBindingElement && bindingDeclaration.Parent != nil && bindingDeclaration.Parent.Kind == ast.KindBindingElement {
		bindingDeclaration = bindingDeclaration.Parent
	}
	if bindingElementHasResolvedNonDeprecatedProperty(ctx, bindingDeclaration, state) {
		return true
	}
	// References to a destructured variable resolve to the local binding symbol,
	// not to the source object's property. Follow that symbol back to its binding
	// element so an unrelated deprecated property with the same name cannot win
	// through the source-wide fallback.
	symbol := ctx.TypeChecker.GetSymbolAtLocation(node)
	if symbol != nil {
		for _, declaration := range symbol.Declarations() {
			if declaration != nil && declaration.Kind == ast.KindBindingElement &&
				bindingElementHasResolvedNonDeprecatedProperty(ctx, declaration, state) {
				return true
			}
		}
		if valueDecl := symbol.ValueDeclaration(); valueDecl != nil && valueDecl.Kind == ast.KindBindingElement &&
			bindingElementHasResolvedNonDeprecatedProperty(ctx, valueDecl, state) {
			return true
		}
	}
	return false
}

// hasResolvedNonDeprecatedTarget returns true when the checker has resolved the
// identifier to a concrete non-deprecated declaration. A source-wide lookup by
// name is only safe when resolution failed: otherwise an unrelated type with a
// deprecated member of the same name can be mistaken for the resolved target.
func hasResolvedNonDeprecatedTarget(ctx rule.RuleContext, node *ast.Node, state *sourceDeprecationState) bool {
	if propertyAccessHasResolvedNonDeprecatedProperty(ctx, node, state) {
		return true
	}
	if isBindingElementNameOrProperty(node) && bindingElementResolvesForFallback(ctx, node.Parent, state) {
		return true
	}
	var symbol *ast.Symbol
	if node.Parent != nil && node.Parent.Kind == ast.KindShorthandPropertyAssignment && node.Parent.Name() == node {
		symbol = ctx.TypeChecker.ResolveName(node.Text(), node, ast.SymbolFlagsValue|ast.SymbolFlagsAlias, false)
		if symbol != nil {
			symbol = ctx.TypeChecker.GetMergedSymbol(symbol)
		} else {
			symbol = ctx.TypeChecker.GetShorthandAssignmentValueSymbol(node.Parent)
		}
	} else {
		symbol = ctx.TypeChecker.GetSymbolAtLocation(node)
	}
	if symbol == nil {
		return false
	}
	allowCrossFileDeclaration := isPropertyAccessName(node)
	checkDecl := func(decl *ast.Node) bool {
		if decl == nil || decl.Kind == ast.KindShorthandPropertyAssignment {
			return false
		}
		if decl.Kind == ast.KindBindingElement {
			if be := decl.AsBindingElement(); be != nil && be.DotDotDotToken != nil {
				return true
			}
			if decl.Parent != nil && decl.Parent.Kind == ast.KindArrayBindingPattern {
				if state != nil {
					return !state.isDeclarationDeprecated(decl)
				}
				return !isDeclarationDeprecated(ctx.TypeChecker, decl)
			}
			return bindingElementResolvesForFallback(ctx, decl, state)
		}
		declSourceFile := ast.GetSourceFileOfNode(decl)
		if declSourceFile == nil {
			return false
		}
		if declSourceFile != ctx.SourceFile {
			// Virtual-file programs can expose a second SourceFile instance for
			// a declaration in the current logical file. Preserve the existing
			// source fallback for that case; only a property access resolved to a
			// genuinely different file is conclusive cross-file evidence.
			if !allowCrossFileDeclaration || declSourceFile.FileName() == ctx.SourceFile.FileName() {
				return false
			}
		}
		// If the resolved declaration is deprecated, let the normal detection
		// path (or, if necessary, its source fallback) report it.
		if state != nil {
			if state.isDeclarationDeprecated(decl) {
				return false
			}
		} else if isDeclarationDeprecated(ctx.TypeChecker, decl) {
			return false
		}
		return true
	}
	for _, decl := range symbol.Declarations() {
		if checkDecl(decl) {
			return true
		}
	}
	return checkDecl(symbol.ValueDeclaration())
}

func isPropertyAccessName(node *ast.Node) bool {
	if node == nil || node.Parent == nil || node.Parent.Kind != ast.KindPropertyAccessExpression {
		return false
	}
	access := node.Parent.AsPropertyAccessExpression()
	return access != nil && access.Name() != nil && access.Name().AsNode() == node
}

func isBindingElementNameOrProperty(node *ast.Node) bool {
	if node == nil || node.Parent == nil || node.Parent.Kind != ast.KindBindingElement {
		return false
	}
	bindingElement := node.Parent.AsBindingElement()
	if bindingElement == nil {
		return false
	}
	return bindingElement.Name() == node || bindingElement.PropertyName == node
}

func isPropertyAccessCalleeName(node *ast.Node) bool {
	if !isPropertyAccessName(node) || node.Parent.Parent == nil {
		return false
	}
	if node.Parent.Parent.Kind != ast.KindCallExpression {
		return false
	}
	callExpression := node.Parent.Parent.AsCallExpression()
	return callExpression != nil && callExpression.Expression == node.Parent
}

func propertyAccessCallArgCount(node *ast.Node) (int, bool) {
	if !isPropertyAccessCalleeName(node) {
		return 0, false
	}
	callExpression := node.Parent.Parent.AsCallExpression()
	if callExpression == nil || callExpression.Arguments == nil {
		return 0, true
	}
	return len(callExpression.Arguments.Nodes), true
}

func callArgCountForIdentifierCallee(node *ast.Node) (int, bool) {
	if node == nil || node.Parent == nil || node.Parent.Kind != ast.KindCallExpression {
		return 0, false
	}
	callExpression := node.Parent.AsCallExpression()
	if callExpression == nil || callExpression.Expression != node {
		return 0, false
	}
	if callExpression.Arguments == nil {
		return 0, true
	}
	return len(callExpression.Arguments.Nodes), true
}

func isIdentifierTaggedTemplateTag(node *ast.Node) bool {
	if node == nil || node.Parent == nil || node.Parent.Kind != ast.KindTaggedTemplateExpression {
		return false
	}
	taggedTemplate := node.Parent.AsTaggedTemplateExpression()
	return taggedTemplate != nil && taggedTemplate.Tag == node
}

var NoDeprecatedRule = rule.CreateRule(rule.Rule{
	Name:             "no-deprecated",
	RequiresTypeInfo: true,
	Schema:           rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if ctx.TypeChecker == nil || ctx.SourceFile == nil {
			return rule.RuleListeners{}
		}
		allowSpecifiers := parseAllowSpecifiers(options)
		progCache := getNoDeprecatedProgramCache(&ctx)
		checkerCache := getNoDeprecatedCheckerCache(ctx.TypeChecker)
		state := newSourceDeprecationStateWithCaches(ctx.TypeChecker, ctx.SourceFile, progCache, checkerCache)
		lookupSourceDeprecation := state.lookup
		lastCallLikeDeprecation := callLikeDeprecationInfo{}
		callLikeDeprecationForNode := func(node *ast.Node) callLikeDeprecationInfo {
			callLikeNode := getCallLikeNode(node)
			if callLikeNode == nil {
				return callLikeDeprecationInfo{checked: true}
			}
			if lastCallLikeDeprecation.checked && lastCallLikeDeprecation.callLikeNode == callLikeNode {
				return lastCallLikeDeprecation
			}
			isDeprecated, reason, resolvedNonDeprecatedSignature := getCallLikeDeprecation(ctx, callLikeNode, state)
			lastCallLikeDeprecation = callLikeDeprecationInfo{
				checked:                        true,
				callLikeNode:                   callLikeNode,
				isDeprecated:                   isDeprecated,
				reason:                         reason,
				resolvedNonDeprecatedSignature: resolvedNonDeprecatedSignature,
			}
			return lastCallLikeDeprecation
		}
		// A reference is allowed when the type at that location matches a
		// specifier, or when the referenced value itself does — an export whose
		// type carries a different name is only reachable through the latter.
		isAllowed := func(node *ast.Node) bool {
			if len(allowSpecifiers) == 0 || node == nil {
				return false
			}
			nodeType := ctx.TypeChecker.GetTypeAtLocation(node)
			return typeutil.TypeMatchesSomeSpecifier(nodeType, allowSpecifiers, nil, program.FromContext(&ctx)) ||
				typeutil.ValueMatchesSomeSpecifier(node, allowSpecifiers, program.FromContext(&ctx), nodeType)
		}
		// A computed access names no value of its own, so only the type carrying
		// the deprecated property can be allowed there. That type is the one
		// written at the receiver: a specifier matches the type parameter of a
		// generic receiver, not the constraint the property comes from.
		isObjectTypeAllowed := func(expression *ast.Node) bool {
			if len(allowSpecifiers) == 0 || expression == nil {
				return false
			}
			objectType := ctx.TypeChecker.GetTypeAtLocation(expression)
			return typeutil.TypeMatchesSomeSpecifier(objectType, allowSpecifiers, nil, program.FromContext(&ctx))
		}
		// Determine if an identifier is part of a declaration (not a usage).
		isDeclaration := func(node *ast.Node) bool {
			parent := node.Parent
			if parent == nil {
				return false
			}
			switch parent.Kind {
			case ast.KindBindingElement:
				bindingElement := parent.AsBindingElement()
				if bindingElement == nil {
					return false
				}
				if bindingElement.DotDotDotToken != nil && bindingElement.Name() == node {
					return true
				}
				if bindingElement.PropertyName != nil && bindingElement.PropertyName == node {
					return false
				}
				if bindingElement.Name() == node {
					if parent.Parent != nil && parent.Parent.Kind == ast.KindArrayBindingPattern {
						return true
					}
					if bindingElement.PropertyName == nil {
						return false
					}
					if bindingElement.PropertyName.Kind == ast.KindIdentifier {
						return true
					}
					// A computed key carries no text of its own. When it folds
					// to a constant the rename check still applies; when it
					// does not, the local name cannot be a reference to the
					// property it came from, so it is a declaration.
					propertyName, known := utils.GetStaticPropertyName(bindingElement.PropertyName)
					if !known {
						return true
					}
					return propertyName != node.Text()
				}
				return false
			case ast.KindClassExpression,
				ast.KindVariableDeclaration,
				ast.KindEnumMember,
				ast.KindClassDeclaration,
				ast.KindMethodDeclaration,
				ast.KindPropertyDeclaration,
				ast.KindGetAccessor,
				ast.KindSetAccessor,
				ast.KindFunctionDeclaration,
				ast.KindInterfaceDeclaration,
				ast.KindTypeAliasDeclaration,
				ast.KindParameter,
				ast.KindFunctionExpression,
				ast.KindEnumDeclaration,
				ast.KindModuleDeclaration,
				ast.KindMethodSignature,
				ast.KindPropertySignature,
				ast.KindTypeParameter,
				ast.KindImportEqualsDeclaration,
				ast.KindImportAttribute:
				return parent.Name() == node
			case ast.KindPropertyAssignment:
				propAssign := parent.AsPropertyAssignment()
				if propAssign == nil {
					return false
				}
				if propAssign.Initializer == node {
					return false
				}
				return parent.Parent != nil && parent.Parent.Kind == ast.KindObjectLiteralExpression
			case ast.KindArrowFunction,
				ast.KindLabeledStatement,
				ast.KindBreakStatement,
				ast.KindContinueStatement:
				return true
			default:
				return false
			}
		}
		isInsideImport := func(node *ast.Node) bool {
			for current := node; current != nil; current = current.Parent {
				kind := current.Kind
				if kind == ast.KindImportDeclaration {
					return true
				}
				if kind == ast.KindSourceFile ||
					kind == ast.KindBlock ||
					kind == ast.KindFunctionDeclaration ||
					kind == ast.KindFunctionExpression ||
					kind == ast.KindArrowFunction ||
					kind == ast.KindClassDeclaration ||
					kind == ast.KindClassExpression {
					return false
				}
			}
			return false
		}
		var reportedRanges map[core.TextRange]struct{}
		claimRange := func(diagnosticRange core.TextRange) bool {
			if _, reported := reportedRanges[diagnosticRange]; reported {
				return false
			}
			if reportedRanges == nil {
				reportedRanges = make(map[core.TextRange]struct{})
			}
			reportedRanges[diagnosticRange] = struct{}{}
			return true
		}
		checkIdentifier := func(node *ast.Node) {
			if node == nil {
				return
			}
			if isDeclaration(node) || isInsideImport(node) {
				return
			}
			name := getReportedNodeName(node)
			reportName := name
			callDeprecation := callLikeDeprecationForNode(node)
			isDeprecated, reason := getDeprecationReason(ctx, node, callDeprecation, state)
			allowanceChecked := isDeprecated
			if allowanceChecked && isAllowed(node) {
				return
			}
			resolvedNonDeprecated := !isDeprecated && callDeprecation.resolvedNonDeprecatedSignature
			if isDeprecated && isBindingElementNameOrProperty(node) {
				resolvedNonDeprecated = hasResolvedNonDeprecatedAccessTarget(ctx, node, callDeprecation, state)
				if resolvedNonDeprecated {
					isDeprecated = false
					reason = ""
				}
			}
			if !isDeprecated && !resolvedNonDeprecated && state.hasDeprecatedText {
				resolvedNonDeprecated = hasResolvedNonDeprecatedTarget(ctx, node, state)
				if !resolvedNonDeprecated {
					if shouldUseDeprecatedVariableSourceFallback(node) {
						isDeprecated, reason = lookupSourceDeprecation(sourceDeprecationVariable, name, 0, false)
					}
					if !isDeprecated && isPropertyAccessName(node) {
						isDeprecated, reason = lookupSourceDeprecation(sourceDeprecationStructuralProperty, name, 0, false)
						if !isDeprecated {
							argCount, matchArgCount := propertyAccessCallArgCount(node)
							isDeprecated, reason = lookupSourceDeprecation(sourceDeprecationMethod, name, argCount, matchArgCount)
						}
					}
					if !isDeprecated && isBindingElementNameOrProperty(node) {
						isDeprecated, reason = lookupSourceDeprecation(sourceDeprecationProperty, name, 0, false)
					}
					if !isDeprecated {
						argCount, matchArgCount := callArgCountForIdentifierCallee(node)
						if matchArgCount {
							isDeprecated, reason = lookupSourceDeprecation(sourceDeprecationFunction, name, argCount, true)
						} else if isIdentifierTaggedTemplateTag(node) {
							isDeprecated, reason = lookupSourceDeprecation(sourceDeprecationFunction, name, 0, false)
						}
					}
				}
			}
			if !isDeprecated {
				return
			}
			if !allowanceChecked && isAllowed(node) {
				return
			}
			trimmedRange := utils.TrimNodeTextRange(ctx.SourceFile, node)
			diagnosticRange := core.NewTextRange(trimmedRange.Pos(), trimmedRange.End())
			if !claimRange(diagnosticRange) {
				return
			}
			symbol := symbolAtLocation(ctx.TypeChecker, node)
			if symbol == nil {
				symbol = ctx.TypeChecker.GetSymbolAtLocation(node)
			}
			if symbol != nil && symbol.ValueDeclaration() != nil && symbol.ValueDeclaration().Kind == ast.KindBindingElement {
				symbol = nil
			}
			message := buildDeprecatedMessage(reportName)
			if reason != "" {
				message = buildDeprecatedWithReasonMessage(reportName, reason)
			} else if symbol != nil {
				for _, declaration := range symbol.Declarations() {
					if declaration == nil {
						continue
					}
					if reasonFromDecl := state.deprecatedReasonFromDeclaration(declaration); reasonFromDecl != "" {
						message = buildDeprecatedWithReasonMessage(reportName, reasonFromDecl)
						break
					}
				}
			}
			if message.Id != "deprecatedWithReason" {
				if _, reasonByName := lookupSourceDeprecation(sourceDeprecationAny, name, 0, false); reasonByName != "" {
					message = buildDeprecatedWithReasonMessage(reportName, reasonByName)
				}
			}
			ctx.ReportRange(diagnosticRange, message)
		}
		return rule.RuleListeners{
			ast.KindIdentifier: func(node *ast.Node) {
				identifier := node.AsIdentifier()
				if identifier == nil {
					return
				}
				if node.Parent == nil {
					return
				}
				// Property access names are handled once in KindPropertyAccessExpression
				// to avoid duplicate symbol, call-like, and fallback lookups.
				if isPropertyAccessName(node) {
					return
				}
				if node.Parent.Kind == ast.KindJsxNamespacedName {
					return
				}
				if node.Parent.Kind == ast.KindJsxAttribute {
					jsxAttr := node.Parent.AsJsxAttribute()
					if jsxAttr == nil || jsxAttr.Name() != node {
						return
					}
				}
				// Avoid duplicate reports on declarations and import/export boilerplate.
				if isWithinJsxClosingElement(node, node.Pos(), node.End()) {
					return
				}
				if node.Parent.Kind == ast.KindExportDeclaration || node.Parent.Kind == ast.KindNamespaceExport {
					return
				}
				if node.Parent.Kind == ast.KindMetaProperty && node.Parent.AsMetaProperty().Name() != nil && ast.IsImportPhaseMetaProperty(node.Parent) {
					return
				}
				if node.Parent.Kind == ast.KindExportSpecifier {
					exportSpec := node.Parent.AsExportSpecifier()
					if exportSpec != nil {
						isPropertyName := exportSpec.PropertyName != nil && exportSpec.PropertyName.AsNode() == node
						if isPropertyName {
							return
						}
						if state.hasDeprecatedText && state.isDeclarationDeprecated(node.Parent) {
							return
						}
					}
				}
				checkIdentifier(node)
			},
			ast.KindPrivateIdentifier: func(node *ast.Node) {
				if isPropertyAccessName(node) || isDeclaration(node) {
					return
				}
				checkIdentifier(node)
			},
			ast.KindSuperKeyword: checkIdentifier,
			ast.KindElementAccessExpression: func(node *ast.Node) {
				elementAccess := node.AsElementAccessExpression()
				if elementAccess == nil || elementAccess.Expression == nil || elementAccess.ArgumentExpression == nil {
					return
				}
				propertyName, keyType, ok := elementAccessPropertyNameAndType(ctx, elementAccess.ArgumentExpression)
				if !ok || propertyName == "" {
					return
				}
				rawObjectType := ctx.TypeChecker.GetTypeAtLocation(elementAccess.Expression)
				objectType := utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, elementAccess.Expression)
				var propertySymbol *ast.Symbol
				if objectType != nil {
					propertySymbol = checker.Checker_getPropertyOfType(ctx.TypeChecker, objectType, propertyName)
				}
				isDeprecated := symbolIsDeprecated(ctx.TypeChecker, propertySymbol, state)
				sourceDeprecated, sourceReason := false, ""
				if !isDeprecated && propertySymbol == nil && state.hasDeprecatedText && objectType != nil && rawObjectType != nil &&
					!utils.IsTypeAnyType(rawObjectType) && !utils.IsTypeUnknownType(rawObjectType) &&
					!utils.IsTypeAnyType(objectType) && !utils.IsTypeUnknownType(objectType) &&
					!objectTypeResolvesTargetForFallback(ctx.TypeChecker, objectType, propertyName, keyType) {
					sourceDeprecated, sourceReason = lookupSourceDeprecation(sourceDeprecationStructuralProperty, propertyName, 0, false)
				}
				if !isDeprecated && !sourceDeprecated {
					return
				}
				if isObjectTypeAllowed(elementAccess.Expression) {
					return
				}
				trimmedRange := utils.TrimNodeTextRange(ctx.SourceFile, elementAccess.ArgumentExpression)
				diagnosticRange := core.NewTextRange(trimmedRange.Pos(), trimmedRange.End())
				if !claimRange(diagnosticRange) {
					return
				}
				message := buildDeprecatedMessage(propertyName)
				if propertySymbol != nil {
					for _, declaration := range propertySymbol.Declarations() {
						if reason := state.deprecatedReasonFromDeclaration(declaration); reason != "" {
							message = buildDeprecatedWithReasonMessage(propertyName, reason)
							break
						}
					}
				}
				if message.Id != "deprecatedWithReason" && sourceReason != "" {
					message = buildDeprecatedWithReasonMessage(propertyName, sourceReason)
				}
				ctx.ReportRange(diagnosticRange, message)
			},
			ast.KindPropertyAccessExpression: func(node *ast.Node) {
				access := node.AsPropertyAccessExpression()
				if access == nil || access.Name() == nil {
					return
				}
				nameNode := access.Name()
				isPrivate := nameNode.Kind == ast.KindPrivateIdentifier
				name := getReportedNodeName(nameNode)
				if !isPrivate && isInsideImport(nameNode) {
					return
				}
				// Skip reporting on the LHS of a CommonJS or JS property assignment
				// declaration that itself is one of the resolved symbol's declarations
				// and carries the @deprecated tag (e.g., /** @deprecated */ Foo.bar = 1;).
				if !isPrivate && node.Parent != nil && node.Parent.Kind == ast.KindBinaryExpression {
					if bin := node.Parent.AsBinaryExpression(); bin != nil && bin.Left == node &&
						ast.GetAssignmentDeclarationKind(node.Parent) != ast.JSDeclarationKindNone &&
						state.hasDeprecatedText && state.isDeclarationDeprecated(node.Parent) {
						if sym := ctx.TypeChecker.GetSymbolAtLocation(nameNode); sym != nil && slices.Contains(sym.Declarations(), node.Parent) {
							return
						}
					}
				}

				callDeprecation := callLikeDeprecationForNode(nameNode)
				var propertySymbol *ast.Symbol
				isDeprecated := false
				resolvedByIndexSignature := false
				reason := ""

				if isPrivate {
					if callDeprecation.callLikeNode != nil && callDeprecation.isDeprecated {
						reason = callDeprecation.reason
						if isAllowed(nameNode) {
							return
						}
					} else {
						if !callDeprecation.isDeprecated && callDeprecation.resolvedNonDeprecatedSignature {
							return
						}
						propertySymbol = ctx.TypeChecker.GetSymbolAtLocation(nameNode)
						if !symbolIsDeprecated(ctx.TypeChecker, propertySymbol, state) {
							return
						}
						if isAllowed(nameNode) {
							return
						}
						if hasResolvedNonDeprecatedAccessTarget(ctx, nameNode, callDeprecation, state) {
							return
						}
						_, reason = getDeprecationReason(ctx, nameNode, callDeprecation, state)
					}
				} else {
					resolvedNonDeprecated := callDeprecation.resolvedNonDeprecatedSignature
					if callDeprecation.callLikeNode != nil {
						isDeprecated = callDeprecation.isDeprecated
						reason = callDeprecation.reason
						if !isDeprecated && !resolvedNonDeprecated {
							propertySymbol = ctx.TypeChecker.GetSymbolAtLocation(nameNode)
							if propDeprecated, propReason := getJsDocDeprecation(ctx.TypeChecker, propertySymbol, state); propDeprecated &&
								!hasResolvedNonDeprecatedAccessTarget(ctx, nameNode, callDeprecation, state) {
								isDeprecated = true
								reason = propReason
							}
						}
					} else {
						propertySymbol = ctx.TypeChecker.GetSymbolAtLocation(nameNode)
						isDeprecated, reason = searchForDeprecationInAliasesChain(ctx.TypeChecker, propertySymbol, true, state)
					}
					if propertySymbol != nil && propertySymbol.CheckFlags()&ast.CheckFlagsIndexSymbol != 0 {
						resolvedByIndexSignature = true
					}

					allowanceChecked := isDeprecated
					if allowanceChecked && isAllowed(nameNode) {
						return
					}
					if !isDeprecated && !resolvedNonDeprecated && state.hasDeprecatedText {
						if !propertyAccessShouldSkipSourceFallback(ctx, access, name) &&
							!hasResolvedNonDeprecatedTarget(ctx, nameNode, state) {
							isDeprecated, reason = lookupSourceDeprecation(sourceDeprecationStructuralProperty, name, 0, false)
							if !isDeprecated {
								argCount, matchArgCount := propertyAccessCallArgCount(nameNode)
								isDeprecated, reason = lookupSourceDeprecation(sourceDeprecationMethod, name, argCount, matchArgCount)
							}
						}
					}
					if !isDeprecated {
						return
					}
					if !allowanceChecked && isAllowed(nameNode) {
						return
					}
				}

				trimmedRange := utils.TrimNodeTextRange(ctx.SourceFile, nameNode)
				diagnosticRange := core.NewTextRange(trimmedRange.Pos(), trimmedRange.End())
				if !claimRange(diagnosticRange) {
					return
				}
				message := buildDeprecatedMessage(name)
				if reason != "" {
					message = buildDeprecatedWithReasonMessage(name, reason)
				} else if !resolvedByIndexSignature {
					if propertySymbol == nil {
						propertySymbol = symbolAtLocation(ctx.TypeChecker, nameNode)
						if propertySymbol == nil {
							propertySymbol = ctx.TypeChecker.GetSymbolAtLocation(nameNode)
						}
					}
					if propertySymbol != nil && propertySymbol.ValueDeclaration() != nil && propertySymbol.ValueDeclaration().Kind == ast.KindBindingElement {
						propertySymbol = nil
					}
					if propertySymbol != nil {
						for _, declaration := range propertySymbol.Declarations() {
							if reasonFromDecl := state.deprecatedReasonFromDeclaration(declaration); reasonFromDecl != "" {
								message = buildDeprecatedWithReasonMessage(name, reasonFromDecl)
								break
							}
						}
					}
				}
				if message.Id != "deprecatedWithReason" && !resolvedByIndexSignature {
					if _, reasonByName := lookupSourceDeprecation(sourceDeprecationAny, name, 0, false); reasonByName != "" {
						message = buildDeprecatedWithReasonMessage(name, reasonByName)
					}
				}
				ctx.ReportRange(diagnosticRange, message)
			},
		}
	},
})
