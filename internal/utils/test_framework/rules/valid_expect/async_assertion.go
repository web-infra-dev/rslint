// Package valid_expect holds the framework-neutral async-assertion machinery
// shared by jest/valid-expect and rstest/valid-expect: walking out of a chained
// .then/.catch/.finally, spotting a Promise.all([...]) wrapper, deciding
// whether the result is awaited or returned, and generating safe async/await
// autofixes.
//
// Only the parts whose correctness does not depend on the framework live here.
// The rules keep their own bodies: how a broken chain's reason is derived, what
// counts as an excess expect argument and which matcher shapes exist all differ
// between jest and rstest, and merging those would mean framework branches
// inside a shared body.
package valid_expect

import (
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/nodebuilder"
	"github.com/microsoft/TypeScript/tsc/shim/printer"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	internalUtils "github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
	testFramework "github.com/web-infra-dev/rslint/internal/utils/test_framework"
)

type consumeFlags uint8

const (
	consumeViaReturn  consumeFlags = 1 << iota // bare `return x` (not `return await x`)
	consumeNonFinally                          // chained via `.then`/`.catch` or `Promise.allSettled([x])`
)

type consumeSite struct {
	stmtIdx int
	flags   consumeFlags
}

type blockAwaitSummary struct {
	stmtIndex     map[*ast.Node]int
	nextEarlyExit []int
	bySym         map[*ast.Symbol][]consumeSite
	byName        map[string][]consumeSite
}

type arrayPureSuffixInfo struct {
	elemIndex           map[*ast.Node]int
	minPureIdx          int
	allowStandaloneBare bool
}

type syncFnReturnSummary struct {
	unrelatedCount   int
	unrelatedOnly    *ast.Node
	valueReturnCount int
}

const (
	typeShadowPromise uint8 = 1 << iota
	typeShadowGlobalThis
	valueShadowPromise
	valueShadowGlobalThis
	// topLevelRuntimePromiseCollision marks declarations named `Promise` that
	// collide with TypeScript's downlevel `__awaiter` helper under
	// `target < ES2017` (TS2529).
	topLevelRuntimePromiseCollision
)

type callResultObserveMode uint8

const (
	callResultDiscarded callResultObserveMode = iota
	callResultObservedAnnotated
	callResultObservedInvoked
	callResultObservedInvokedStrictParams
	callResultObservedInferred
)

type overloadTableKey struct {
	calleeType     *checker.Type
	callChainFlags checker.SignatureFlags
	argCount       int
	typeArgCount   int
	argIdx         int
	hasSpread      bool
}

type indexedOverload struct {
	sig   *checker.Signature
	order int
}

type overloadSummary struct {
	allEquivalent           bool
	firstDiffOrder          int
	allVoidEquivalent       bool
	firstVoidDiffOrder      int
	allAnyDepEquivalent     bool
	firstAnyDepDiffOrder    int
	allVoidAnyDepEquivalent bool
	firstVoidAnyDepDiff     int
}

type overloadList struct {
	entries               []indexedOverload
	relaxedSummaries      map[callResultObserveMode]*overloadSummary
	computedParamDiffs    bool
	firstStrictParamDiff  []int
	firstStrictCbDiff     int
	firstStrictCbVoidDiff int
}

type literalParamGroupKey struct {
	paramType *checker.Type
	optional  bool
}

type literalParamGroup struct {
	list *overloadList
}

type overloadTable struct {
	orderOf           map[*checker.Signature]int
	uniqueDeclOrder   map[*ast.Node]int
	allSurviving      *overloadList
	discIdx           int
	byLiteral         map[*checker.Type][]*literalParamGroup
	minLiteralOrder   int
	literalEntryCount int
	fallback          *overloadList
}

type scopeTPSet struct {
	tps map[*checker.Type]struct{}
}

type enclosingScopeTPNode struct {
	parent *enclosingScopeTPNode
	set    *scopeTPSet
}

type cachedTypeSigTPs struct {
	set      *scopeTPSet
	rootNode *enclosingScopeTPNode
}

const (
	frameworkExportTest uint8 = 1 << iota
	frameworkExportHook
	frameworkExportExpect
	frameworkExportJestGlobalsTest
)

type cachedFrameworkNamespace struct {
	spec         string
	isImportMeta bool
	ok           bool
}

type scopeTrieEdge struct {
	parent uint32
	name   string
}

type observableTypeCompareMode uint8

const (
	// observableTypeAnnotated ignores `@internal` and `.d.ts` emit identity
	// because an explicit type annotation already fixes the emitted declaration.
	observableTypeAnnotated observableTypeCompareMode = iota
	// observableTypeDefault checks structural/nominal identity plus `@internal`
	// emit safety (so contextual parameters and directly invoked callables
	// cannot leak stripped `@internal` types), while allowing equivalent
	// non-`@internal` non-generic parameter aliases.
	observableTypeDefault
	// observableTypeStrictEmit additionally verifies identical `.d.ts` output
	// through tsgo's `NodeBuilder` for unannotated observed return types.
	observableTypeStrictEmit
)

type observableTypePairKey struct {
	a    *checker.Type
	b    *checker.Type
	mode observableTypeCompareMode
}

type emitFingerprintKey struct {
	t         *checker.Type
	scopeNode *ast.Node
}

type emitSymbolAccessKey struct {
	sym       *ast.Symbol
	scopeNode *ast.Node
	meaning   ast.SymbolFlags
}

type cachedSameFileNamespaces struct {
	scopes []*ast.Node
	ok     bool
}

type emittedTypeFingerprint struct {
	text     string
	symbols  []*ast.Symbol
	hadError bool
}

// AsyncAssertionResolver caches per-file lookup state for resolving whether an
// async assertion is awaited/returned and whether an autofix is safe.
type AsyncAssertionResolver struct {
	ctx                                   rule.RuleContext
	sourceFile                            *ast.SourceFile
	typeChecker                           *checker.Checker
	compilerOptions                       *core.CompilerOptions
	refs                                  *rule.RefStore
	staticStrings                         *staticeval.StaticStringEvaluator
	disallowBuiltinToResolveReject        bool
	checkedFileExtend                     bool
	fileHasExtend                         bool
	checkedGlobalPromiseType              bool
	globalPromiseType                     *checker.Type
	checkedGlobalPromiseLikeType          bool
	globalPromiseLikeType                 *checker.Type
	checkedGlobalPromiseValue             bool
	hasGlobalPromiseValue                 bool
	blockAwaitCache                       map[*ast.Block]*blockAwaitSummary
	arrayPureSuffixCache                  map[*ast.Node]*arrayPureSuffixInfo
	syncFnReturnCache                     map[*ast.Node]syncFnReturnSummary
	typeShadowCache                       map[*ast.Node]uint8
	sameFileRuntimeValueCache             map[*ast.Symbol]bool
	sameFileAnyValueCache                 map[*ast.Symbol]bool
	singleSameFileValueCache              map[*ast.Symbol]*ast.Node
	symbolTypedConstCache                 map[*ast.Symbol]bool
	checkedSourceOnlyAmbient              bool
	sourceOnlyAmbientGlobals              map[string]bool
	sourceOnlyAmbientWindowProps          map[string]bool
	sourceOnlyAmbientWindowAll            bool
	sourceOnlyAmbientWorkerProps          map[string]bool
	sourceOnlyAmbientWorkerAll            bool
	sourceOnlyAmbientGlobalObjProps       map[string]bool
	sourceOnlyAmbientGlobalObjAll         bool
	sourceOnlyAmbientPromiseCtor          bool
	sourceOnlyAmbientPromiseMethods       map[string]bool
	sourceOnlyAmbientPromiseAllMethods    bool
	sourceOnlyAmbientImportMetaRstest     bool
	sourceOnlyAmbientRequireAll           bool
	sourceOnlyAmbientRequireSpecs         map[string]bool
	sourceOnlyAmbientJestGlobalEach       bool
	sourceOnlyAmbientJestModuleEach       bool
	sourceOnlyAmbientJestGlobalFailing    bool
	sourceOnlyAmbientJestModuleFailing    bool
	sourceOnlyAmbientJestGlobalConcurrent bool
	sourceOnlyAmbientJestModuleConcurrent bool
	sourceOnlyAugmentedModuleValues       map[string]map[string]bool
	sourceOnlyAugmentedModuleAll          map[string]bool
	sourceOnlyAugmentedCreateRequire      bool
	modulePrivateInterfacesChecked        bool
	modulePrivateInterfaces               map[string][]*ast.InterfaceDeclaration
	scopeTrie                             map[scopeTrieEdge]uint32
	scopeDeclaredNames                    map[uint32]map[string]bool
	moduleScopeRoots                      map[string]uint32
	ambientModuleTypeNames                map[string]bool
	frameworkExportFlagsCache             map[*ast.Symbol]uint8
	frameworkNamespaceCache               map[*ast.Symbol]cachedFrameworkNamespace
	sourceOnlyRequireSafeCache            map[*ast.Symbol]bool
	moduleRequireLoaderCache              map[*ast.Symbol]bool
	validAwaitedTypeCache                 map[*checker.Type]bool
	overloadTableCache                    map[overloadTableKey]*overloadTable
	typeSigTPsCache                       map[*checker.Type]cachedTypeSigTPs
	enclosingScopeTPsCache                map[*ast.Node]*enclosingScopeTPNode
	enclosingFnHasReturnTypeCache         map[*ast.Node]bool
	declInternalCache                     map[*ast.Node]bool
	symbolInternalCache                   map[*ast.Symbol]bool
	memberDeclDeprecatedCache             map[*ast.Node]bool
	memberSymbolDeprecatedCache           map[*ast.Symbol]bool
	observableTypeEqualCache              map[observableTypePairKey]bool
	emitNodeBuilder                       *checker.NodeBuilder
	emitPrinter                           *printer.Printer
	emitFingerprintCache                  map[emitFingerprintKey]emittedTypeFingerprint
	emitSymbolAccessCache                 map[emitSymbolAccessKey]bool
	checkedFileHasSameFileNamespace       bool
	fileHasSameFileNS                     bool
	symbolSameFileNamespacesCache         map[*ast.Symbol]cachedSameFileNamespaces
	typeSameFileNamespacesCache           map[*checker.Type]cachedSameFileNamespaces
	typeUnionCursorCache                  map[*checker.Type]unionNonSkippedCursor
	sameFileNSTarjan                      *sameFileNSTarjanState
}

// NewAsyncAssertionResolver creates a per-file resolver backed by ctx.
func NewAsyncAssertionResolver(ctx rule.RuleContext) *AsyncAssertionResolver {
	var compilerOptions *core.CompilerOptions
	if ctx.TypeChecker != nil {
		if prog := program.FromContext(&ctx); prog != nil {
			compilerOptions = prog.Options()
		}
	}
	return &AsyncAssertionResolver{
		ctx:             ctx.FileScoped(),
		sourceFile:      ctx.SourceFile,
		typeChecker:     ctx.TypeChecker,
		compilerOptions: compilerOptions,
		refs:            ctx.Refs,
	}
}

// DisableBuiltinToResolveReject tells the resolver that bare `toResolve()` /
// `toReject()` matchers are not built-in in this framework (e.g. Rstest).
func (r *AsyncAssertionResolver) DisableBuiltinToResolveReject() {
	if r != nil {
		r.disallowBuiltinToResolveReject = true
	}
}

func (r *AsyncAssertionResolver) staticStringEvaluator() *staticeval.StaticStringEvaluator {
	if r == nil || r.sourceFile == nil {
		return nil
	}
	if r.staticStrings == nil {
		r.staticStrings = rulectx.ForWithCallEscapes(r.ctx)
	}
	return r.staticStrings
}

func (r *AsyncAssertionResolver) resolveSymbol(ident *ast.Node) *ast.Symbol {
	if r == nil || ident == nil || ident.Kind != ast.KindIdentifier {
		return nil
	}
	if r.refs != nil {
		if sym := r.refs.Resolve(ident); sym != nil {
			return sym
		}
	}
	if r.typeChecker != nil {
		return r.typeChecker.GetSymbolAtLocation(ident)
	}
	return nil
}

func isSameFileValueDecl(decl *ast.Node, sf *ast.SourceFile, includeAmbient bool) bool {
	if decl == nil || decl.Kind == ast.KindSourceFile {
		return false
	}
	if sf != nil && ast.GetSourceFileOfNode(decl) != sf {
		return false
	}
	if !includeAmbient && (decl.Flags&ast.NodeFlagsAmbient != 0 || ast.HasSyntacticModifier(decl, ast.ModifierFlagsAmbient)) {
		return false
	}
	switch decl.Kind {
	case ast.KindInterfaceDeclaration, ast.KindTypeAliasDeclaration, ast.KindTypeParameter:
		return false
	case ast.KindImportSpecifier, ast.KindNamespaceImport, ast.KindImportClause, ast.KindImportDeclaration:
		return !ast.IsTypeOnlyImportDeclaration(decl)
	case ast.KindImportEqualsDeclaration:
		return !decl.AsImportEqualsDeclaration().IsTypeOnly
	case ast.KindModuleDeclaration:
		return ast.GetModuleInstanceState(decl) == ast.ModuleInstanceStateInstantiated
	case ast.KindVariableDeclaration:
		if !includeAmbient && decl.Parent != nil && decl.Parent.Parent != nil &&
			ast.HasSyntacticModifier(decl.Parent.Parent, ast.ModifierFlagsAmbient) {
			return false
		}
	}
	return true
}

func isSameFileRuntimeValueDecl(decl *ast.Node, sf *ast.SourceFile) bool {
	return isSameFileValueDecl(decl, sf, false)
}

func (r *AsyncAssertionResolver) hasSameFileValueDecl(sym *ast.Symbol, includeAmbient bool) bool {
	if sym == nil {
		return false
	}
	if r != nil {
		if includeAmbient {
			if cached, ok := r.sameFileAnyValueCache[sym]; ok {
				return cached
			}
		} else if cached, ok := r.sameFileRuntimeValueCache[sym]; ok {
			return cached
		}
	}
	var sf *ast.SourceFile
	if r != nil {
		sf = r.sourceFile
	}
	found := false
	for _, decl := range sym.Declarations() {
		if isSameFileValueDecl(decl, sf, includeAmbient) {
			found = true
			break
		}
	}
	if r != nil {
		if includeAmbient {
			if r.sameFileAnyValueCache == nil {
				r.sameFileAnyValueCache = map[*ast.Symbol]bool{}
			}
			r.sameFileAnyValueCache[sym] = found
		} else {
			if r.sameFileRuntimeValueCache == nil {
				r.sameFileRuntimeValueCache = map[*ast.Symbol]bool{}
			}
			r.sameFileRuntimeValueCache[sym] = found
		}
	}
	return found
}

func (r *AsyncAssertionResolver) hasSameFileRuntimeValueDecl(sym *ast.Symbol) bool {
	return r.hasSameFileValueDecl(sym, false)
}

func recordDeclaredBindingNames(name *ast.Node, out map[string]bool) {
	if name == nil || out == nil {
		return
	}
	internalUtils.CollectBindingNames(name, func(_ *ast.Node, text string) {
		out[text] = true
	})
}

func isSymbolTypedConstExpr(r *AsyncAssertionResolver, expr *ast.Node) bool {
	u := internalUtils.SkipAssertionsAndParens(expr)
	if u == nil || u.Kind != ast.KindIdentifier {
		return false
	}
	sym := r.resolveSymbol(u)
	if sym == nil {
		return false
	}
	if r != nil && r.symbolTypedConstCache != nil {
		if cached, ok := r.symbolTypedConstCache[sym]; ok {
			return cached
		}
	}
	res := false
	for _, decl := range sym.Declarations() {
		if decl == nil || decl.Kind != ast.KindVariableDeclaration {
			continue
		}
		vd := decl.AsVariableDeclaration()
		if vd == nil || vd.Type == nil {
			continue
		}
		t := vd.Type
		for t != nil && t.Kind == ast.KindParenthesizedType {
			t = t.AsParenthesizedTypeNode().Type
		}
		if t == nil {
			continue
		}
		if t.Kind == ast.KindSymbolKeyword ||
			(t.Kind == ast.KindTypeOperator && t.AsTypeOperatorNode() != nil &&
				t.AsTypeOperatorNode().Type != nil &&
				t.AsTypeOperatorNode().Type.Kind == ast.KindSymbolKeyword) {
			res = true
			break
		}
	}
	if r != nil {
		if r.symbolTypedConstCache == nil {
			r.symbolTypedConstCache = map[*ast.Symbol]bool{}
		}
		r.symbolTypedConstCache[sym] = res
	}
	return res
}

func (r *AsyncAssertionResolver) evalInterfaceMemberName(name *ast.Node) (prop string, isStatic bool, isUnknownDynamic bool) {
	if name == nil {
		return "", false, false
	}
	if prop, ok := internalUtils.GetStaticPropertyName(name); ok {
		return prop, true, false
	}
	if name.Kind != ast.KindComputedPropertyName {
		return "", false, false
	}
	expr := name.AsComputedPropertyName().Expression
	if expr == nil {
		return "", false, false
	}
	if ev := r.staticStringEvaluator(); ev != nil {
		if str, kind := ev.EvalStringValue(expr); kind == staticeval.StaticEvalString {
			return str, true, false
		} else if kind == staticeval.StaticEvalNonString {
			// Known non-string key (e.g. `Symbol.toStringTag`, `Symbol('x')`,
			// numeric/boolean constant) cannot collide with string member names
			// like `test`, `then`, `catch`, `finally`, `Promise`, or `rstest`.
			return "", false, false
		}
	}
	if isSymbolTypedConstExpr(r, expr) {
		return "", false, false
	}
	return "", false, true
}

func (r *AsyncAssertionResolver) recordNamespaceValueMembers(stmts []*ast.Node, out map[string]bool) {
	for _, stmt := range stmts {
		if stmt == nil {
			continue
		}
		switch stmt.Kind {
		case ast.KindFunctionDeclaration, ast.KindClassDeclaration, ast.KindEnumDeclaration:
			if name := stmt.Name(); name != nil && name.Kind == ast.KindIdentifier {
				out[name.AsIdentifier().Text] = true
			}
		case ast.KindVariableStatement:
			if vs := stmt.AsVariableStatement(); vs != nil && vs.DeclarationList != nil {
				for _, decl := range vs.DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
					if decl != nil {
						recordDeclaredBindingNames(decl.Name(), out)
					}
				}
			}
		case ast.KindModuleDeclaration:
			if ast.GetModuleInstanceState(stmt) == ast.ModuleInstanceStateInstantiated {
				if name := stmt.Name(); name != nil && name.Kind == ast.KindIdentifier {
					out[name.AsIdentifier().Text] = true
				}
			}
		}
	}
}

var ambientGlobalObjectTargetProps = []string{
	"test", "it", "fit", "xit",
	"beforeEach", "afterEach", "beforeAll", "afterAll",
	"Promise", "expect",
}

var ambientPromiseStaticTargetMethods = []string{
	"resolve", "reject", "all", "allSettled", "race", "any", "try",
}

var ambientPromiseInstanceTargetMethods = []string{
	"then", "catch", "finally",
}

var ambientTestModifierNames = []string{
	"only", "skip", "concurrent", "sequential", "failing", "fails",
	"each", "for", "skipIf", "runIf",
}

func indexSignatureParamType(member *ast.Node) *ast.Node {
	if member == nil || member.Kind != ast.KindIndexSignature {
		return nil
	}
	params := member.Parameters()
	if len(params) == 0 || params[0] == nil {
		return nil
	}
	return params[0].Type()
}

func moduleBodyStatements(mod *ast.ModuleDeclaration) []*ast.Node {
	if mod == nil || mod.Body == nil {
		return nil
	}
	switch mod.Body.Kind {
	case ast.KindModuleBlock:
		if mb := mod.Body.AsModuleBlock(); mb != nil && mb.Statements != nil {
			return mb.Statements.Nodes
		}
	case ast.KindModuleDeclaration:
		return []*ast.Node{mod.Body}
	}
	return nil
}

func isPlausibleJSNumberString(s string) bool {
	if s == "" {
		return false
	}
	if s == "NaN" || s == "Infinity" || s == "-Infinity" {
		return true
	}
	i := 0
	if s[0] == '-' || s[0] == '+' {
		i++
		if i >= len(s) {
			return false
		}
	}
	digits := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
		digits++
	}
	if i < len(s) && s[i] == '.' {
		i++
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
			digits++
		}
	}
	if digits == 0 {
		return false
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		expDigits := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
			expDigits++
		}
		if expDigits == 0 {
			return false
		}
	}
	return i == len(s)
}

func isPlausibleJSBigIntString(s string) bool {
	if s == "" {
		return false
	}
	i := 0
	if s[0] == '-' {
		i++
		if i >= len(s) {
			return false
		}
	}
	for ; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func stringMayMatchTemplateSpanType(s string, spanType *ast.Node, depth int) bool {
	if depth > 8 || spanType == nil {
		return true
	}
	for spanType != nil && spanType.Kind == ast.KindParenthesizedType {
		spanType = spanType.AsParenthesizedTypeNode().Type
	}
	if spanType == nil {
		return true
	}
	switch spanType.Kind {
	case ast.KindStringKeyword:
		return true
	case ast.KindNeverKeyword:
		return false
	case ast.KindNumberKeyword:
		return isPlausibleJSNumberString(s)
	case ast.KindBigIntKeyword:
		return isPlausibleJSBigIntString(s)
	case ast.KindBooleanKeyword:
		return s == "true" || s == "false"
	case ast.KindNullKeyword:
		return s == "null"
	case ast.KindUndefinedKeyword:
		return s == "undefined"
	case ast.KindLiteralType:
		lit := spanType.AsLiteralTypeNode()
		if lit == nil || lit.Literal == nil {
			return false
		}
		if str, ok := internalUtils.GetStaticStringLiteralValue(lit.Literal); ok {
			return s == str
		}
		switch lit.Literal.Kind {
		case ast.KindTrueKeyword:
			return s == "true"
		case ast.KindFalseKeyword:
			return s == "false"
		case ast.KindNullKeyword:
			return s == "null"
		case ast.KindNumericLiteral:
			return isPlausibleJSNumberString(s)
		case ast.KindBigIntLiteral:
			return isPlausibleJSBigIntString(s)
		case ast.KindPrefixUnaryExpression:
			return isPlausibleJSNumberString(s) || isPlausibleJSBigIntString(s)
		}
		return true
	case ast.KindUnionType:
		ut := spanType.AsUnionTypeNode()
		if ut == nil || ut.Types == nil {
			return false
		}
		for _, member := range ut.Types.Nodes {
			if stringMayMatchTemplateSpanType(s, member, depth+1) {
				return true
			}
		}
		return false
	case ast.KindTemplateLiteralType:
		return typeNodeMayMatchPropertyName(spanType, s, depth+1)
	default:
		return true
	}
}

func matchTemplateLiteralTypeSpans(rem string, spans []*ast.Node, depth int) bool {
	if depth > 8 || len(spans) > 16 {
		return true
	}
	if len(spans) == 0 {
		return rem == ""
	}
	stride := len(rem) + 1
	memo := make([]uint8, (len(spans)+1)*stride)
	var match func(spanIdx int, offset int) bool
	match = func(spanIdx int, offset int) bool {
		key := spanIdx*stride + offset
		if state := memo[key]; state != 0 {
			return state == 2
		}
		res := false
		spanNode := spans[spanIdx]
		if spanNode == nil || spanNode.Kind != ast.KindTemplateLiteralTypeSpan {
			res = true
		} else if span := spanNode.AsTemplateLiteralTypeSpan(); span == nil || span.Literal == nil {
			res = true
		} else {
			lit := span.Literal.Text()
			if spanIdx == len(spans)-1 {
				if strings.HasSuffix(rem[offset:], lit) {
					captured := rem[offset : len(rem)-len(lit)]
					res = stringMayMatchTemplateSpanType(captured, span.Type, depth+1)
				}
			} else {
				maxPos := len(rem) - len(lit)
				for pos := offset; pos <= maxPos; pos++ {
					if lit != "" && !strings.HasPrefix(rem[pos:], lit) {
						continue
					}
					if stringMayMatchTemplateSpanType(rem[offset:pos], span.Type, depth+1) &&
						match(spanIdx+1, pos+len(lit)) {
						res = true
						break
					}
				}
			}
		}
		if res {
			memo[key] = 2
		} else {
			memo[key] = 1
		}
		return res
	}
	return match(0, 0)
}

func typeNodeMayMatchPropertyName(typeNode *ast.Node, target string, depth int) bool {
	if depth > 8 || typeNode == nil {
		return true
	}
	for typeNode != nil && typeNode.Kind == ast.KindParenthesizedType {
		typeNode = typeNode.AsParenthesizedTypeNode().Type
	}
	if typeNode == nil {
		return true
	}
	switch typeNode.Kind {
	case ast.KindStringKeyword:
		return true
	case ast.KindNumberKeyword, ast.KindSymbolKeyword, ast.KindNeverKeyword,
		ast.KindBooleanKeyword, ast.KindBigIntKeyword, ast.KindVoidKeyword,
		ast.KindUndefinedKeyword, ast.KindNullKeyword:
		return false
	case ast.KindLiteralType:
		lit := typeNode.AsLiteralTypeNode()
		if lit == nil || lit.Literal == nil {
			return false
		}
		if s, ok := internalUtils.GetStaticStringLiteralValue(lit.Literal); ok {
			return s == target
		}
		return false
	case ast.KindUnionType:
		ut := typeNode.AsUnionTypeNode()
		if ut == nil || ut.Types == nil {
			return false
		}
		for _, member := range ut.Types.Nodes {
			if typeNodeMayMatchPropertyName(member, target, depth+1) {
				return true
			}
		}
		return false
	case ast.KindTemplateLiteralType:
		tlt := typeNode.AsTemplateLiteralTypeNode()
		if tlt == nil || tlt.Head == nil {
			return true
		}
		head := tlt.Head.Text()
		if !strings.HasPrefix(target, head) {
			return false
		}
		rem := target[len(head):]
		if tlt.TemplateSpans == nil || len(tlt.TemplateSpans.Nodes) == 0 {
			return rem == ""
		}
		return matchTemplateLiteralTypeSpans(rem, tlt.TemplateSpans.Nodes, depth+1)
	default:
		return true
	}
}

func isCallableInterfaceAugmented(iface *ast.InterfaceDeclaration) bool {
	if iface == nil {
		return false
	}
	if iface.HeritageClauses != nil && len(iface.HeritageClauses.Nodes) > 0 {
		return true
	}
	if iface.Members != nil {
		for _, m := range iface.Members.Nodes {
			if m != nil && m.Kind == ast.KindCallSignature {
				return true
			}
		}
	}
	return false
}

var requireRelevantModuleNames = []string{
	"@jest/globals", "@rstest/core", "rstack/test", "vitest", "bun:test",
	"node:module", "module",
}

func (r *AsyncAssertionResolver) recordAmbientRequireInterface(iface *ast.InterfaceDeclaration) {
	if iface == nil {
		return
	}
	if iface.HeritageClauses != nil && len(iface.HeritageClauses.Nodes) > 0 {
		r.sourceOnlyAmbientRequireAll = true
		return
	}
	if iface.Members == nil {
		return
	}
	for _, m := range iface.Members.Nodes {
		if m == nil || m.Kind != ast.KindCallSignature {
			continue
		}
		params := m.Parameters()
		if len(params) > 0 && params[0] != nil {
			if pName := params[0].Name(); pName != nil && pName.Kind == ast.KindIdentifier && pName.AsIdentifier().Text == "this" {
				params = params[1:]
			}
		}
		if len(params) == 0 || params[0] == nil {
			continue
		}
		paramType := params[0].Type()
		if paramType == nil {
			r.sourceOnlyAmbientRequireAll = true
			return
		}
		// A rest parameter on the first slot can accept any specifier.
		if params[0].AsParameterDeclaration() != nil && params[0].AsParameterDeclaration().DotDotDotToken != nil {
			r.sourceOnlyAmbientRequireAll = true
			return
		}
		for _, spec := range requireRelevantModuleNames {
			if typeNodeMayMatchPropertyName(paramType, spec, 0) {
				if r.sourceOnlyAmbientRequireSpecs == nil {
					r.sourceOnlyAmbientRequireSpecs = map[string]bool{}
				}
				r.sourceOnlyAmbientRequireSpecs[spec] = true
			}
		}
	}
}

func disqualifyImportDeclarationNames(stmt *ast.Node, disqualified map[string]bool) {
	imp := stmt.AsImportDeclaration()
	if imp == nil || imp.ImportClause == nil {
		return
	}
	ic := imp.ImportClause.AsImportClause()
	if ic == nil {
		return
	}
	if ic.Name() != nil && ic.Name().Kind == ast.KindIdentifier {
		disqualified[ic.Name().AsIdentifier().Text] = true
	}
	if ic.NamedBindings == nil {
		return
	}
	switch ic.NamedBindings.Kind {
	case ast.KindNamespaceImport:
		if id := ic.NamedBindings.Name(); id != nil && id.Kind == ast.KindIdentifier {
			disqualified[id.AsIdentifier().Text] = true
		}
	case ast.KindNamedImports:
		if ni := ic.NamedBindings.AsNamedImports(); ni != nil && ni.Elements != nil {
			for _, elem := range ni.Elements.Nodes {
				if elem != nil && elem.Name() != nil && elem.Name().Kind == ast.KindIdentifier {
					disqualified[elem.Name().AsIdentifier().Text] = true
				}
			}
		}
	}
}

func disqualifyEntityNameRoot(node *ast.Node, disqualified map[string]bool) {
	for node != nil && node.Kind == ast.KindQualifiedName {
		node = node.AsQualifiedName().Left
	}
	if node != nil && node.Kind == ast.KindIdentifier {
		disqualified[node.AsIdentifier().Text] = true
	}
}

func disqualifyLocalExportDeclaration(stmt *ast.Node, disqualified map[string]bool) {
	ed := stmt.AsExportDeclaration()
	// Re-exports (`export { X } from './other'`) read from the target module
	// and do not export this file's local binding.
	if ed == nil || ed.ModuleSpecifier != nil || ed.ExportClause == nil {
		return
	}
	if ed.ExportClause.Kind == ast.KindNamedExports {
		if ne := ed.ExportClause.AsNamedExports(); ne != nil && ne.Elements != nil {
			for _, elem := range ne.Elements.Nodes {
				if elem == nil || elem.Kind != ast.KindExportSpecifier {
					continue
				}
				es := elem.AsExportSpecifier()
				if es == nil {
					continue
				}
				local := es.PropertyName
				if local == nil {
					local = es.Name()
				}
				if local != nil && local.Kind == ast.KindIdentifier {
					disqualified[local.AsIdentifier().Text] = true
				}
			}
		}
	}
}

func disqualifyExportAssignment(stmt *ast.Node, disqualified map[string]bool) {
	if ea := stmt.AsExportAssignment(); ea != nil && ea.Expression != nil {
		if id := internalUtils.SkipAssertionsAndParens(ea.Expression); id != nil && id.Kind == ast.KindIdentifier {
			disqualified[id.AsIdentifier().Text] = true
		}
	}
}

const (
	scopeRootUnrelated uint32 = 0
	scopeRootGlobal    uint32 = 1
	scopeFirstDynamic  uint32 = 2
)

type moduleScopeIndexState struct {
	trie            map[scopeTrieEdge]uint32
	scopedNames     map[uint32]map[string]bool
	moduleRoots     map[string]uint32
	moduleTypeNames map[string]bool
	disqualified    map[string]bool
	nextID          uint32
}

func (s *moduleScopeIndexState) ensureScopeMap(id uint32) map[string]bool {
	if id == scopeRootUnrelated {
		return nil
	}
	m := s.scopedNames[id]
	if m == nil {
		m = map[string]bool{}
		s.scopedNames[id] = m
	}
	return m
}

func (s *moduleScopeIndexState) moduleRoot(spec string) uint32 {
	if existing, ok := s.moduleRoots[spec]; ok {
		return existing
	}
	id := s.nextID
	s.nextID++
	s.moduleRoots[spec] = id
	return id
}

func (s *moduleScopeIndexState) childScope(parent uint32, name string) uint32 {
	if parent == scopeRootUnrelated {
		return scopeRootUnrelated
	}
	edge := scopeTrieEdge{parent: parent, name: name}
	if existing, ok := s.trie[edge]; ok {
		return existing
	}
	id := s.nextID
	s.nextID++
	s.trie[edge] = id
	return id
}

func (s *moduleScopeIndexState) recordScopeName(scopeID uint32, name string) {
	if name == "" {
		return
	}
	if m := s.ensureScopeMap(scopeID); m != nil {
		m[name] = true
	}
}

func (s *moduleScopeIndexState) recordModuleTypeName(moduleSpec string, name string) {
	if moduleSpec == "" || name == "" {
		return
	}
	s.moduleTypeNames[name] = true
}

func indexNestedDeclarations(
	scopeID uint32,
	moduleSpec string,
	stmts []*ast.Node,
	state *moduleScopeIndexState,
) {
	for _, stmt := range stmts {
		if stmt == nil {
			continue
		}
		switch stmt.Kind {
		case ast.KindInterfaceDeclaration, ast.KindTypeAliasDeclaration, ast.KindClassDeclaration, ast.KindEnumDeclaration:
			if id := stmt.Name(); id != nil && id.Kind == ast.KindIdentifier {
				name := id.AsIdentifier().Text
				state.recordScopeName(scopeID, name)
				state.recordModuleTypeName(moduleSpec, name)
			}
		case ast.KindFunctionDeclaration:
			if id := stmt.Name(); id != nil && id.Kind == ast.KindIdentifier {
				state.recordScopeName(scopeID, id.AsIdentifier().Text)
			}
		case ast.KindVariableStatement:
			if scopeID != scopeRootUnrelated {
				if vs := stmt.AsVariableStatement(); vs != nil && vs.DeclarationList != nil {
					if names := state.ensureScopeMap(scopeID); names != nil {
						for _, decl := range vs.DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
							if decl == nil {
								continue
							}
							recordDeclaredBindingNames(decl.Name(), names)
						}
					}
				}
			}
		case ast.KindImportEqualsDeclaration:
			if id := stmt.Name(); id != nil && id.Kind == ast.KindIdentifier {
				name := id.AsIdentifier().Text
				state.recordScopeName(scopeID, name)
				state.recordModuleTypeName(moduleSpec, name)
			}
			if ie := stmt.AsImportEqualsDeclaration(); ie != nil {
				disqualifyEntityNameRoot(ie.ModuleReference, state.disqualified)
			}
		case ast.KindImportDeclaration:
			if scopeID != scopeRootUnrelated {
				if m := state.ensureScopeMap(scopeID); m != nil {
					disqualifyImportDeclarationNames(stmt, m)
				}
			}
			if moduleSpec != "" {
				disqualifyImportDeclarationNames(stmt, state.moduleTypeNames)
			}
		case ast.KindExportDeclaration:
			if moduleSpec != "" {
				if ed := stmt.AsExportDeclaration(); ed != nil && ed.ExportClause != nil && ed.ExportClause.Kind == ast.KindNamedExports {
					if ne := ed.ExportClause.AsNamedExports(); ne != nil && ne.Elements != nil {
						for _, elem := range ne.Elements.Nodes {
							if elem == nil || elem.Kind != ast.KindExportSpecifier {
								continue
							}
							if es := elem.AsExportSpecifier(); es != nil && es.Name() != nil && es.Name().Kind == ast.KindIdentifier {
								state.recordModuleTypeName(moduleSpec, es.Name().AsIdentifier().Text)
							}
						}
					}
				}
			}
			disqualifyLocalExportDeclaration(stmt, state.disqualified)
		case ast.KindExportAssignment:
			disqualifyExportAssignment(stmt, state.disqualified)
		case ast.KindModuleDeclaration:
			// Walk dotted namespace chains (`namespace A.B.C { ... }`) iteratively
			// using an integer-keyed scope trie so deeply nested namespaces scale
			// in O(N) time and O(1) space per level with zero path-string copies.
			cur := stmt
			curID := scopeID
			curSpec := moduleSpec
			for cur != nil && cur.Kind == ast.KindModuleDeclaration {
				if ast.IsGlobalScopeAugmentation(cur) {
					curID = scopeRootGlobal
					curSpec = ""
				} else if name := cur.Name(); name != nil {
					switch name.Kind {
					case ast.KindStringLiteral:
						curSpec = name.AsStringLiteral().Text
						curID = state.moduleRoot(curSpec)
					case ast.KindIdentifier:
						nsName := name.AsIdentifier().Text
						state.recordScopeName(curID, nsName)
						curID = state.childScope(curID, nsName)
					}
				}
				mod := cur.AsModuleDeclaration()
				if mod == nil || mod.Body == nil {
					cur = nil
					break
				}
				if mod.Body.Kind == ast.KindModuleDeclaration {
					cur = mod.Body
					continue
				}
				if mod.Body.Kind == ast.KindModuleBlock {
					if mb := mod.Body.AsModuleBlock(); mb != nil && mb.Statements != nil {
						indexNestedDeclarations(curID, curSpec, mb.Statements.Nodes, state)
					}
				}
				break
			}
		}
	}
}

func (r *AsyncAssertionResolver) enclosingAmbientScope(iface *ast.InterfaceDeclaration) ([]uint32, string) {
	if r == nil || iface == nil || (len(r.scopeDeclaredNames) == 0 && len(r.ambientModuleTypeNames) == 0) {
		return nil, ""
	}
	var mods []*ast.Node
	for cur := iface.AsNode().Parent; cur != nil; cur = cur.Parent {
		if cur.Kind == ast.KindModuleDeclaration {
			mods = append(mods, cur)
		}
	}
	if len(mods) == 0 {
		return nil, ""
	}
	ids := make([]uint32, 0, len(mods))
	curID := scopeRootUnrelated
	enclosingSpec := ""
	for i := len(mods) - 1; i >= 0; i-- {
		mod := mods[i]
		if ast.IsGlobalScopeAugmentation(mod) {
			curID = scopeRootGlobal
			ids = append(ids, curID)
		} else if name := mod.Name(); name != nil {
			switch name.Kind {
			case ast.KindStringLiteral:
				spec := name.AsStringLiteral().Text
				enclosingSpec = spec
				if rootID, ok := r.moduleScopeRoots[spec]; ok {
					curID = rootID
					ids = append(ids, curID)
				} else {
					curID = scopeRootUnrelated
				}
			case ast.KindIdentifier:
				if curID != scopeRootUnrelated && r.scopeTrie != nil {
					if nextID, ok := r.scopeTrie[scopeTrieEdge{parent: curID, name: name.AsIdentifier().Text}]; ok {
						curID = nextID
						ids = append(ids, curID)
						continue
					}
				}
				curID = scopeRootUnrelated
			}
		}
	}
	return ids, enclosingSpec
}

// ensureModulePrivateInterfaces indexes all top-level unexported interfaces in
// an external module in a single O(N) pass, disqualifying any name that is
// exported (directly, via `export { ... }`, `export default`/`export =`, or
// `export import Alias = Target`), imported, or merged with another top-level
// type/namespace binding. Declarations inside `declare global` and per-specifier
// `declare module '<spec>'` blocks are indexed in an O(1)-per-level namespace
// trie for exact enclosing scopes. Type-space names declared inside ambient
// modules are recorded in `ambientModuleTypeNames` (ignoring value-only
// `const`/`let`/`var`/`function`, `namespace`, and empty `export {}`) so
// source-only mode conservatively shadows any same-name ambient type without
// needing external `.d.ts` resolution or per-body scanning.
func (r *AsyncAssertionResolver) ensureModulePrivateInterfaces() {
	if r == nil || r.modulePrivateInterfacesChecked {
		return
	}
	r.modulePrivateInterfacesChecked = true
	if r.sourceFile == nil || r.sourceFile.Statements == nil || !ast.IsExternalModule(r.sourceFile) {
		return
	}
	candidates := map[string][]*ast.InterfaceDeclaration{}
	state := &moduleScopeIndexState{
		trie:            map[scopeTrieEdge]uint32{},
		scopedNames:     map[uint32]map[string]bool{},
		moduleRoots:     map[string]uint32{},
		moduleTypeNames: map[string]bool{},
		disqualified:    map[string]bool{},
		nextID:          scopeFirstDynamic,
	}
	for _, stmt := range r.sourceFile.Statements.Nodes {
		if stmt == nil {
			continue
		}
		switch stmt.Kind {
		case ast.KindInterfaceDeclaration:
			if id := stmt.Name(); id != nil && id.Kind == ast.KindIdentifier {
				name := id.AsIdentifier().Text
				if ast.HasSyntacticModifier(stmt, ast.ModifierFlagsExport) {
					state.disqualified[name] = true
				} else if iface := stmt.AsInterfaceDeclaration(); iface != nil {
					candidates[name] = append(candidates[name], iface)
				}
			}
		case ast.KindTypeAliasDeclaration, ast.KindClassDeclaration, ast.KindEnumDeclaration:
			if id := stmt.Name(); id != nil && id.Kind == ast.KindIdentifier {
				state.disqualified[id.AsIdentifier().Text] = true
			}
		case ast.KindImportEqualsDeclaration:
			if id := stmt.Name(); id != nil && id.Kind == ast.KindIdentifier {
				state.disqualified[id.AsIdentifier().Text] = true
			}
			if ie := stmt.AsImportEqualsDeclaration(); ie != nil {
				disqualifyEntityNameRoot(ie.ModuleReference, state.disqualified)
			}
		case ast.KindImportDeclaration:
			disqualifyImportDeclarationNames(stmt, state.disqualified)
		case ast.KindExportDeclaration:
			disqualifyLocalExportDeclaration(stmt, state.disqualified)
		case ast.KindExportAssignment:
			disqualifyExportAssignment(stmt, state.disqualified)
		case ast.KindModuleDeclaration:
			if !ast.IsGlobalScopeAugmentation(stmt) {
				if id := stmt.Name(); id != nil && id.Kind == ast.KindIdentifier {
					state.disqualified[id.AsIdentifier().Text] = true
				}
			}
			indexNestedDeclarations(scopeRootUnrelated, "", []*ast.Node{stmt}, state)
		}
	}
	for name := range state.disqualified {
		delete(candidates, name)
	}
	if len(candidates) > 0 {
		r.modulePrivateInterfaces = candidates
	}
	if len(state.trie) > 0 {
		r.scopeTrie = state.trie
	}
	if len(state.scopedNames) > 0 {
		r.scopeDeclaredNames = state.scopedNames
	}
	if len(state.moduleRoots) > 0 {
		r.moduleScopeRoots = state.moduleRoots
	}
	if len(state.moduleTypeNames) > 0 {
		r.ambientModuleTypeNames = state.moduleTypeNames
	}
}

func (r *AsyncAssertionResolver) isShadowedInAmbientScope(name string, scopeIDs []uint32, enclosingSpec string) bool {
	if r == nil {
		return false
	}
	for _, id := range scopeIDs {
		if r.scopeDeclaredNames[id][name] {
			return true
		}
	}
	return enclosingSpec != "" && r.ambientModuleTypeNames[name]
}

func (r *AsyncAssertionResolver) resolveModulePrivateInterfaces(name string) ([]*ast.InterfaceDeclaration, bool) {
	if r == nil {
		return nil, false
	}
	r.ensureModulePrivateInterfaces()
	interfaces := r.modulePrivateInterfaces[name]
	return interfaces, len(interfaces) > 0
}

func interfaceTypeParamNameSet(iface *ast.InterfaceDeclaration) map[string]struct{} {
	if iface == nil || iface.TypeParameters == nil || len(iface.TypeParameters.Nodes) == 0 {
		return nil
	}
	names := make(map[string]struct{}, len(iface.TypeParameters.Nodes))
	for _, tp := range iface.TypeParameters.Nodes {
		if tp != nil && tp.Name() != nil && tp.Name().Kind == ast.KindIdentifier {
			names[tp.Name().AsIdentifier().Text] = struct{}{}
		}
	}
	return names
}

func (r *AsyncAssertionResolver) recordAmbientGlobalObjInterfaceMembers(
	iface *ast.InterfaceDeclaration,
	markAll func(),
	ensureProps func() map[string]bool,
) {
	r.recordAmbientGlobalObjInterfaceMembersDepth(iface, markAll, ensureProps, 0, nil)
}

func (r *AsyncAssertionResolver) recordAmbientGlobalObjInterfaceMembersDepth(
	iface *ast.InterfaceDeclaration,
	markAll func(),
	ensureProps func() map[string]bool,
	depth int,
	visited map[*ast.InterfaceDeclaration]bool,
) {
	if iface == nil {
		return
	}
	if visited != nil && visited[iface] {
		return
	}
	if depth > 4 {
		markAll()
		return
	}
	if visited != nil {
		visited[iface] = true
	}
	if iface.HeritageClauses != nil && len(iface.HeritageClauses.Nodes) > 0 {
		if visited == nil {
			visited = map[*ast.InterfaceDeclaration]bool{}
		}
		visited[iface] = true
		typeParamNames := interfaceTypeParamNameSet(iface)
		r.ensureModulePrivateInterfaces()
		enclosingScopeIDs, enclosingModuleSpec := r.enclosingAmbientScope(iface)
		for _, clauseNode := range iface.HeritageClauses.Nodes {
			if clauseNode == nil || clauseNode.Kind != ast.KindHeritageClause {
				markAll()
				return
			}
			hc := clauseNode.AsHeritageClause()
			if hc == nil || hc.Types == nil || len(hc.Types.Nodes) == 0 {
				markAll()
				return
			}
			for _, typeNode := range hc.Types.Nodes {
				if typeNode == nil || (typeNode.Kind != ast.KindExpressionWithTypeArguments && typeNode.Kind != ast.KindTypeReference) {
					markAll()
					return
				}
				expr := ast.GetHeritageClauseElementName(typeNode)
				if expr == nil || expr.Kind != ast.KindIdentifier {
					markAll()
					return
				}
				baseName := expr.AsIdentifier().Text
				if _, isTypeParam := typeParamNames[baseName]; isTypeParam {
					markAll()
					return
				}
				bases, ok := r.resolveModulePrivateInterfaces(baseName)
				if !ok || r.isShadowedInAmbientScope(baseName, enclosingScopeIDs, enclosingModuleSpec) {
					markAll()
					return
				}
				for _, base := range bases {
					r.recordAmbientGlobalObjInterfaceMembersDepth(base, markAll, ensureProps, depth+1, visited)
				}
			}
		}
	}
	if iface.Members == nil {
		return
	}
	for _, m := range iface.Members.Nodes {
		if m == nil {
			continue
		}
		if m.Kind == ast.KindIndexSignature {
			idxType := indexSignatureParamType(m)
			for _, target := range ambientGlobalObjectTargetProps {
				if typeNodeMayMatchPropertyName(idxType, target, 0) {
					ensureProps()[target] = true
				}
			}
			continue
		}
		prop, isStatic, isUnknownDynamic := r.evalInterfaceMemberName(m.Name())
		if isUnknownDynamic {
			markAll()
			return
		}
		if isStatic && (isTestName(prop) || isHookName(prop) || prop == "Promise" || prop == "expect") {
			ensureProps()[prop] = true
		}
	}
}

func (r *AsyncAssertionResolver) recordAmbientGlobalInterface(stmt *ast.Node) {
	if stmt == nil || stmt.Kind != ast.KindInterfaceDeclaration {
		return
	}
	name := stmt.Name()
	if name == nil || name.Kind != ast.KindIdentifier {
		return
	}
	iface := stmt.AsInterfaceDeclaration()
	if iface == nil {
		return
	}
	hasHeritage := iface.HeritageClauses != nil && len(iface.HeritageClauses.Nodes) > 0
	switch name.AsIdentifier().Text {
	case "PromiseConstructor":
		if hasHeritage {
			r.sourceOnlyAmbientPromiseCtor = true
			return
		}
		if iface.Members != nil {
			for _, m := range iface.Members.Nodes {
				if m == nil {
					continue
				}
				if m.Kind == ast.KindConstructSignature {
					r.sourceOnlyAmbientPromiseCtor = true
					return
				}
				if m.Kind == ast.KindIndexSignature {
					idxType := indexSignatureParamType(m)
					for _, method := range ambientPromiseStaticTargetMethods {
						if typeNodeMayMatchPropertyName(idxType, method, 0) {
							r.sourceOnlyAmbientPromiseCtor = true
							return
						}
					}
					continue
				}
				prop, isStatic, isUnknownDynamic := r.evalInterfaceMemberName(m.Name())
				if isUnknownDynamic || (isStatic && isStandardPromiseStaticMethod(prop)) {
					r.sourceOnlyAmbientPromiseCtor = true
					return
				}
			}
		}
	case "Promise":
		if hasHeritage {
			r.sourceOnlyAmbientPromiseAllMethods = true
			return
		}
		if iface.Members != nil {
			for _, m := range iface.Members.Nodes {
				if m == nil {
					continue
				}
				if m.Kind == ast.KindIndexSignature {
					idxType := indexSignatureParamType(m)
					for _, method := range ambientPromiseInstanceTargetMethods {
						if typeNodeMayMatchPropertyName(idxType, method, 0) {
							if r.sourceOnlyAmbientPromiseMethods == nil {
								r.sourceOnlyAmbientPromiseMethods = map[string]bool{}
							}
							r.sourceOnlyAmbientPromiseMethods[method] = true
						}
					}
					continue
				}
				prop, isStatic, isUnknownDynamic := r.evalInterfaceMemberName(m.Name())
				if isUnknownDynamic {
					r.sourceOnlyAmbientPromiseAllMethods = true
					return
				}
				if isStatic && (prop == "then" || prop == "catch" || prop == "finally") {
					if r.sourceOnlyAmbientPromiseMethods == nil {
						r.sourceOnlyAmbientPromiseMethods = map[string]bool{}
					}
					r.sourceOnlyAmbientPromiseMethods[prop] = true
				}
			}
		}
	case "Window", "EventTarget", "AnimationFrameProvider",
		"GlobalEventHandlers", "WindowEventHandlers",
		"WindowLocalStorage", "WindowOrWorkerGlobalScope", "WindowSessionStorage":
		r.recordAmbientGlobalObjInterfaceMembers(
			iface,
			func() { r.sourceOnlyAmbientWindowAll = true },
			func() map[string]bool {
				if r.sourceOnlyAmbientWindowProps == nil {
					r.sourceOnlyAmbientWindowProps = map[string]bool{}
				}
				return r.sourceOnlyAmbientWindowProps
			},
		)
	case "WorkerGlobalScope", "DedicatedWorkerGlobalScope", "SharedWorkerGlobalScope",
		"ServiceWorkerGlobalScope", "FontFaceSource", "MessageEventTarget":
		r.recordAmbientGlobalObjInterfaceMembers(
			iface,
			func() { r.sourceOnlyAmbientWorkerAll = true },
			func() map[string]bool {
				if r.sourceOnlyAmbientWorkerProps == nil {
					r.sourceOnlyAmbientWorkerProps = map[string]bool{}
				}
				return r.sourceOnlyAmbientWorkerProps
			},
		)
	case "Global", "GlobalThis":
		r.recordAmbientGlobalObjInterfaceMembers(
			iface,
			func() { r.sourceOnlyAmbientGlobalObjAll = true },
			func() map[string]bool {
				if r.sourceOnlyAmbientGlobalObjProps == nil {
					r.sourceOnlyAmbientGlobalObjProps = map[string]bool{}
				}
				return r.sourceOnlyAmbientGlobalObjProps
			},
		)
	case "ImportMeta":
		if hasHeritage {
			r.sourceOnlyAmbientImportMetaRstest = true
			return
		}
		if iface.Members != nil {
			for _, m := range iface.Members.Nodes {
				if m == nil {
					continue
				}
				if m.Kind == ast.KindIndexSignature {
					if typeNodeMayMatchPropertyName(indexSignatureParamType(m), "rstest", 0) {
						r.sourceOnlyAmbientImportMetaRstest = true
						return
					}
					continue
				}
				prop, isStatic, isUnknownDynamic := r.evalInterfaceMemberName(m.Name())
				if isUnknownDynamic || (isStatic && prop == "rstest") {
					r.sourceOnlyAmbientImportMetaRstest = true
					return
				}
			}
		}
	case "NodeRequire":
		r.recordAmbientRequireInterface(iface)
	}
}

func (r *AsyncAssertionResolver) isJestItInterfaceAugmented(iface *ast.InterfaceDeclaration) bool {
	if iface == nil {
		return false
	}
	if isCallableInterfaceAugmented(iface) {
		return true
	}
	if iface.Members == nil {
		return false
	}
	for _, m := range iface.Members.Nodes {
		if m == nil {
			continue
		}
		if m.Kind == ast.KindIndexSignature {
			idxType := indexSignatureParamType(m)
			for _, modName := range ambientTestModifierNames {
				if typeNodeMayMatchPropertyName(idxType, modName, 0) {
					return true
				}
			}
			continue
		}
		prop, isStatic, isUnknownDynamic := r.evalInterfaceMemberName(m.Name())
		if isUnknownDynamic {
			return true
		}
		if isStatic {
			for _, modName := range ambientTestModifierNames {
				if prop == modName {
					return true
				}
			}
		}
	}
	return false
}

func (r *AsyncAssertionResolver) recordAmbientGlobalNamespace(stmt *ast.Node, ensureGlobals func() map[string]bool) {
	if stmt == nil || stmt.Kind != ast.KindModuleDeclaration {
		return
	}
	name := stmt.Name()
	if name == nil || name.Kind != ast.KindIdentifier {
		return
	}
	nsName := name.AsIdentifier().Text
	mod := stmt.AsModuleDeclaration()
	blockStmts := moduleBodyStatements(mod)
	switch nsName {
	case "window":
		if ast.GetModuleInstanceState(stmt) == ast.ModuleInstanceStateInstantiated && len(blockStmts) > 0 {
			if r.sourceOnlyAmbientWindowProps == nil {
				r.sourceOnlyAmbientWindowProps = map[string]bool{}
			}
			r.recordNamespaceValueMembers(blockStmts, r.sourceOnlyAmbientWindowProps)
		}
	case "globalThis", "global", "self":
		if ast.GetModuleInstanceState(stmt) == ast.ModuleInstanceStateInstantiated && len(blockStmts) > 0 {
			if r.sourceOnlyAmbientGlobalObjProps == nil {
				r.sourceOnlyAmbientGlobalObjProps = map[string]bool{}
			}
			r.recordNamespaceValueMembers(blockStmts, r.sourceOnlyAmbientGlobalObjProps)
		}
	case "NodeJS":
		// Type-only namespace augmentations (`NodeJS.Require`, `NodeJS.Global`)
		// affect `createRequire` / `require` and `global` even when non-instantiated.
		for _, child := range blockStmts {
			if child == nil || child.Kind != ast.KindInterfaceDeclaration {
				continue
			}
			cName := child.Name()
			if cName == nil || cName.Kind != ast.KindIdentifier {
				continue
			}
			switch cName.AsIdentifier().Text {
			case "Require":
				r.recordAmbientRequireInterface(child.AsInterfaceDeclaration())
			case "Global":
				r.recordAmbientGlobalInterface(child)
			}
		}
	case "jest":
		// Type-only `@types/jest` namespace augmentations (`jest.It`, `jest.Each`,
		// `jest.Lifecycle`) affect bare global Jest calls without blocking `jest.Matchers<R>`.
		for _, child := range blockStmts {
			if child == nil || child.Kind != ast.KindInterfaceDeclaration {
				continue
			}
			cName := child.Name()
			if cName == nil || cName.Kind != ast.KindIdentifier {
				continue
			}
			switch cName.AsIdentifier().Text {
			case "It", "ItBase", "ItConcurrent", "ItOnly":
				if r.isJestItInterfaceAugmented(child.AsInterfaceDeclaration()) {
					out := ensureGlobals()
					out["test"] = true
					out["it"] = true
					out["fit"] = true
					out["xit"] = true
				}
			case "ItConcurrentBase", "ItConcurrentExtended":
				if r.isJestItInterfaceAugmented(child.AsInterfaceDeclaration()) {
					r.sourceOnlyAmbientJestGlobalConcurrent = true
				}
			case "Each":
				if isCallableInterfaceAugmented(child.AsInterfaceDeclaration()) {
					r.sourceOnlyAmbientJestGlobalEach = true
				}
			case "Failing":
				if r.isJestItInterfaceAugmented(child.AsInterfaceDeclaration()) {
					r.sourceOnlyAmbientJestGlobalFailing = true
				}
			case "Lifecycle":
				if isCallableInterfaceAugmented(child.AsInterfaceDeclaration()) {
					out := ensureGlobals()
					out["beforeEach"] = true
					out["afterEach"] = true
					out["beforeAll"] = true
					out["afterAll"] = true
				}
			}
		}
		if ast.GetModuleInstanceState(stmt) == ast.ModuleInstanceStateInstantiated {
			ensureGlobals()[nsName] = true
		}
	default:
		if ast.GetModuleInstanceState(stmt) == ast.ModuleInstanceStateInstantiated {
			ensureGlobals()[nsName] = true
		}
	}
}

func (r *AsyncAssertionResolver) recordJestTypesStatements(stmts []*ast.Node) {
	ensureJestGlobalsValues := func() map[string]bool {
		if r.sourceOnlyAugmentedModuleValues == nil {
			r.sourceOnlyAugmentedModuleValues = map[string]map[string]bool{}
		}
		if r.sourceOnlyAugmentedModuleValues["@jest/globals"] == nil {
			r.sourceOnlyAugmentedModuleValues["@jest/globals"] = map[string]bool{}
		}
		return r.sourceOnlyAugmentedModuleValues["@jest/globals"]
	}
	markJestGlobalsAll := func() {
		if r.sourceOnlyAugmentedModuleAll == nil {
			r.sourceOnlyAugmentedModuleAll = map[string]bool{}
		}
		r.sourceOnlyAugmentedModuleAll["@jest/globals"] = true
	}
	for _, stmt := range stmts {
		if stmt == nil {
			continue
		}
		switch stmt.Kind {
		case ast.KindModuleDeclaration:
			if name := stmt.Name(); name != nil && name.Kind == ast.KindIdentifier && name.AsIdentifier().Text == "Global" {
				r.recordJestTypesStatements(moduleBodyStatements(stmt.AsModuleDeclaration()))
			}
		case ast.KindInterfaceDeclaration:
			name := stmt.Name()
			if name == nil || name.Kind != ast.KindIdentifier {
				continue
			}
			iface := stmt.AsInterfaceDeclaration()
			switch name.AsIdentifier().Text {
			case "It", "ItBase", "ItConcurrent", "ItOnly":
				if r.isJestItInterfaceAugmented(iface) {
					vals := ensureJestGlobalsValues()
					vals["test"] = true
					vals["it"] = true
				}
			case "ItConcurrentBase", "ItConcurrentExtended":
				if r.isJestItInterfaceAugmented(iface) {
					r.sourceOnlyAmbientJestModuleConcurrent = true
				}
			case "Each":
				if isCallableInterfaceAugmented(iface) {
					r.sourceOnlyAmbientJestModuleEach = true
				}
			case "Failing":
				if r.isJestItInterfaceAugmented(iface) {
					r.sourceOnlyAmbientJestModuleFailing = true
				}
			case "HookBase", "Lifecycle":
				if isCallableInterfaceAugmented(iface) {
					vals := ensureJestGlobalsValues()
					vals["beforeEach"] = true
					vals["afterEach"] = true
					vals["beforeAll"] = true
					vals["afterAll"] = true
				}
			case "TestFrameworkGlobals", "GlobalAdditions":
				r.recordAmbientGlobalObjInterfaceMembers(iface, markJestGlobalsAll, ensureJestGlobalsValues)
			}
		}
	}
}

func (r *AsyncAssertionResolver) recordAmbientGlobalStatements(stmts []*ast.Node, ensureGlobals func() map[string]bool) {
	for _, stmt := range stmts {
		if stmt == nil {
			continue
		}
		switch stmt.Kind {
		case ast.KindFunctionDeclaration, ast.KindClassDeclaration, ast.KindEnumDeclaration:
			if name := stmt.Name(); name != nil && name.Kind == ast.KindIdentifier {
				ensureGlobals()[name.AsIdentifier().Text] = true
			}
		case ast.KindVariableStatement:
			if vs := stmt.AsVariableStatement(); vs != nil && vs.DeclarationList != nil {
				out := ensureGlobals()
				for _, decl := range vs.DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
					if decl != nil {
						recordDeclaredBindingNames(decl.Name(), out)
					}
				}
			}
		case ast.KindModuleDeclaration:
			r.recordAmbientGlobalNamespace(stmt, ensureGlobals)
		case ast.KindInterfaceDeclaration:
			r.recordAmbientGlobalInterface(stmt)
		}
	}
}

func (r *AsyncAssertionResolver) recordAugmentedModuleExports(spec string, mod *ast.ModuleDeclaration) {
	markAll := func() {
		if r.sourceOnlyAugmentedModuleAll == nil {
			r.sourceOnlyAugmentedModuleAll = map[string]bool{}
		}
		r.sourceOnlyAugmentedModuleAll[spec] = true
	}
	ensureValues := func() map[string]bool {
		if r.sourceOnlyAugmentedModuleValues == nil {
			r.sourceOnlyAugmentedModuleValues = map[string]map[string]bool{}
		}
		if r.sourceOnlyAugmentedModuleValues[spec] == nil {
			r.sourceOnlyAugmentedModuleValues[spec] = map[string]bool{}
		}
		return r.sourceOnlyAugmentedModuleValues[spec]
	}
	if mod == nil || mod.Body == nil || mod.Body.Kind != ast.KindModuleBlock {
		markAll()
		return
	}
	mb := mod.Body.AsModuleBlock()
	if mb == nil || mb.Statements == nil {
		return
	}
	for _, stmt := range mb.Statements.Nodes {
		if stmt == nil {
			continue
		}
		switch stmt.Kind {
		case ast.KindFunctionDeclaration, ast.KindClassDeclaration:
			if ast.HasSyntacticModifier(stmt, ast.ModifierFlagsDefault) {
				markAll()
			}
			if name := stmt.Name(); name != nil && name.Kind == ast.KindIdentifier {
				ensureValues()[name.AsIdentifier().Text] = true
			}
		case ast.KindEnumDeclaration:
			if name := stmt.Name(); name != nil && name.Kind == ast.KindIdentifier {
				ensureValues()[name.AsIdentifier().Text] = true
			}
		case ast.KindVariableStatement:
			if vs := stmt.AsVariableStatement(); vs != nil && vs.DeclarationList != nil {
				out := ensureValues()
				for _, decl := range vs.DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
					if decl != nil {
						recordDeclaredBindingNames(decl.Name(), out)
					}
				}
			}
		case ast.KindModuleDeclaration:
			if ast.GetModuleInstanceState(stmt) == ast.ModuleInstanceStateInstantiated {
				if name := stmt.Name(); name != nil && name.Kind == ast.KindIdentifier {
					ensureValues()[name.AsIdentifier().Text] = true
				}
			}
		case ast.KindExportDeclaration:
			ed := stmt.AsExportDeclaration()
			if ed == nil || ed.IsTypeOnly {
				continue
			}
			if ed.ExportClause == nil {
				markAll()
				continue
			}
			switch ed.ExportClause.Kind {
			case ast.KindNamespaceExport:
				if name := ed.ExportClause.Name(); name != nil && name.Kind == ast.KindIdentifier {
					ensureValues()[name.AsIdentifier().Text] = true
				}
			case ast.KindNamedExports:
				ne := ed.ExportClause.AsNamedExports()
				if ne != nil && ne.Elements != nil {
					out := ensureValues()
					for _, elem := range ne.Elements.Nodes {
						if elem == nil || elem.Kind != ast.KindExportSpecifier {
							continue
						}
						es := elem.AsExportSpecifier()
						if es == nil || es.IsTypeOnly {
							continue
						}
						if prop, ok := internalUtils.GetStaticPropertyName(es.Name()); ok {
							out[prop] = true
						}
					}
				}
			}
		case ast.KindExportAssignment:
			markAll()
		case ast.KindInterfaceDeclaration:
			// Pure matcher/type augmentations (e.g. `interface Matchers<T> { toBeReady(): T }`)
			// do not alter test/hook call overloads; only interfaces adding call
			// signatures or test/hook/modifier members can.
			if iface := stmt.AsInterfaceDeclaration(); iface != nil && iface.Members != nil {
				for _, m := range iface.Members.Nodes {
					if m == nil {
						continue
					}
					if m.Kind == ast.KindCallSignature {
						markAll()
						break
					}
					prop, isStatic, isUnknownDynamic := r.evalInterfaceMemberName(m.Name())
					if isUnknownDynamic || (isStatic && isRelevantAugmentedModuleInterfaceMember(spec, prop)) {
						markAll()
						break
					}
				}
			}
		}
	}
}

func isRelevantAugmentedModuleInterfaceMember(spec, prop string) bool {
	if spec == "node:module" || spec == "module" {
		return prop == "createRequire"
	}
	if isTestName(prop) || isHookName(prop) || prop == "expect" {
		return true
	}
	switch prop {
	case "only", "skip", "concurrent", "sequential", "failing", "fails",
		"each", "for", "skipIf", "runIf":
		return true
	}
	return false
}

func recordHoistedScriptVars(node *ast.Node, out map[string]bool, isStrict bool) {
	if node == nil || ast.IsTypeNode(node) {
		return
	}
	if node.Kind == ast.KindFunctionDeclaration {
		// In strict-mode scripts, block-level function declarations are scoped
		// to their enclosing block rather than hoisted to the global object.
		if !isStrict {
			if name := node.Name(); name != nil && name.Kind == ast.KindIdentifier {
				out[name.AsIdentifier().Text] = true
			}
		}
		return
	}
	if testFramework.IsFunction(node) || node.Kind == ast.KindClassDeclaration ||
		node.Kind == ast.KindClassExpression || node.Kind == ast.KindModuleDeclaration {
		return
	}
	if node.Kind == ast.KindVariableDeclarationList {
		if node.Flags&ast.NodeFlagsBlockScoped == 0 {
			for _, decl := range node.AsVariableDeclarationList().Declarations.Nodes {
				if decl != nil {
					recordDeclaredBindingNames(decl.Name(), out)
				}
			}
		}
		return
	}
	node.ForEachChild(func(child *ast.Node) bool {
		recordHoistedScriptVars(child, out, isStrict)
		return false
	})
}

func (r *AsyncAssertionResolver) ensureSourceOnlyAmbientScan() {
	if r == nil || r.typeChecker != nil || r.checkedSourceOnlyAmbient {
		return
	}
	r.checkedSourceOnlyAmbient = true
	if r.sourceFile == nil || r.sourceFile.Statements == nil {
		return
	}
	ensureGlobals := func() map[string]bool {
		if r.sourceOnlyAmbientGlobals == nil {
			r.sourceOnlyAmbientGlobals = map[string]bool{}
		}
		return r.sourceOnlyAmbientGlobals
	}
	isModule := ast.IsExternalModule(r.sourceFile)
	if !isModule {
		isStrictScript := internalUtils.HasUseStrictDirective(r.sourceFile.AsNode())
		for _, stmt := range r.sourceFile.Statements.Nodes {
			if stmt == nil {
				continue
			}
			isAmbient := stmt.Flags&ast.NodeFlagsAmbient != 0 || ast.HasSyntacticModifier(stmt, ast.ModifierFlagsAmbient)
			switch stmt.Kind {
			case ast.KindFunctionDeclaration:
				if name := stmt.Name(); name != nil && name.Kind == ast.KindIdentifier {
					ensureGlobals()[name.AsIdentifier().Text] = true
				}
			case ast.KindClassDeclaration, ast.KindEnumDeclaration:
				if isAmbient {
					if name := stmt.Name(); name != nil && name.Kind == ast.KindIdentifier {
						ensureGlobals()[name.AsIdentifier().Text] = true
					}
				}
			case ast.KindVariableStatement:
				if vs := stmt.AsVariableStatement(); vs != nil && vs.DeclarationList != nil {
					dl := vs.DeclarationList
					if isAmbient || dl.Flags&ast.NodeFlagsBlockScoped == 0 {
						out := ensureGlobals()
						for _, decl := range dl.AsVariableDeclarationList().Declarations.Nodes {
							if decl != nil {
								recordDeclaredBindingNames(decl.Name(), out)
							}
						}
					}
				}
			case ast.KindModuleDeclaration:
				r.recordAmbientGlobalNamespace(stmt, ensureGlobals)
			case ast.KindInterfaceDeclaration:
				r.recordAmbientGlobalInterface(stmt)
			default:
				recordHoistedScriptVars(stmt, ensureGlobals(), isStrictScript)
			}
		}
	}
	for _, stmt := range r.sourceFile.Statements.Nodes {
		if stmt == nil || stmt.Kind != ast.KindModuleDeclaration {
			continue
		}
		mod := stmt.AsModuleDeclaration()
		if mod == nil {
			continue
		}
		if ast.IsGlobalScopeAugmentation(stmt) {
			if stmts := moduleBodyStatements(mod); len(stmts) > 0 {
				r.recordAmbientGlobalStatements(stmts, ensureGlobals)
			}
		}
		if mod.Name() != nil && mod.Name().Kind == ast.KindStringLiteral {
			spec := mod.Name().AsStringLiteral().Text
			// Ambient modules in script files may contain nested `global { ... }` blocks.
			for _, inner := range moduleBodyStatements(mod) {
				if inner != nil && inner.Kind == ast.KindModuleDeclaration && ast.IsGlobalScopeAugmentation(inner) {
					if stmts := moduleBodyStatements(inner.AsModuleDeclaration()); len(stmts) > 0 {
						r.recordAmbientGlobalStatements(stmts, ensureGlobals)
					}
				}
			}
			if spec == "node:module" || spec == "module" {
				r.recordAugmentedModuleExports(spec, mod)
				if r.sourceOnlyAugmentedModuleAll[spec] || r.sourceOnlyAugmentedModuleValues[spec]["createRequire"] {
					r.sourceOnlyAugmentedCreateRequire = true
				}
				continue
			}
			if spec == "@jest/types" || strings.HasPrefix(spec, "@jest/types/") {
				r.recordJestTypesStatements(moduleBodyStatements(mod))
				continue
			}
			for _, m := range testFrameworkModuleNames {
				if spec == m {
					r.recordAugmentedModuleExports(spec, mod)
					break
				}
			}
		}
	}
}

func (r *AsyncAssertionResolver) isSourceOnlyAmbientGlobal(name string) bool {
	if r == nil || r.typeChecker != nil {
		return false
	}
	r.ensureSourceOnlyAmbientScan()
	return r.sourceOnlyAmbientGlobals[name]
}

func (r *AsyncAssertionResolver) isSourceOnlyAmbientWindowProp(name string) bool {
	if r == nil || r.typeChecker != nil {
		return false
	}
	r.ensureSourceOnlyAmbientScan()
	return r.sourceOnlyAmbientWindowAll || r.sourceOnlyAmbientWindowProps[name]
}

func (r *AsyncAssertionResolver) isSourceOnlyAmbientWorkerProp(name string) bool {
	if r == nil || r.typeChecker != nil {
		return false
	}
	r.ensureSourceOnlyAmbientScan()
	return r.sourceOnlyAmbientWorkerAll || r.sourceOnlyAmbientWorkerProps[name]
}

func (r *AsyncAssertionResolver) isSourceOnlyAmbientGlobalObjProp(name string) bool {
	if r == nil || r.typeChecker != nil {
		return false
	}
	r.ensureSourceOnlyAmbientScan()
	return r.sourceOnlyAmbientGlobalObjAll || r.sourceOnlyAmbientGlobalObjProps[name]
}

func (r *AsyncAssertionResolver) isGlobalObjectPropAugmented(objName, prop string) bool {
	if r.isSourceOnlyAmbientGlobal(prop) {
		return true
	}
	// In DOM libs `window` and `self` have type `Window & typeof globalThis`;
	// in WebWorker libs `self` has type `WorkerGlobalScope & typeof globalThis`.
	switch objName {
	case "window":
		return r.isSourceOnlyAmbientWindowProp(prop) || r.isSourceOnlyAmbientGlobalObjProp(prop)
	case "self":
		return r.isSourceOnlyAmbientWindowProp(prop) ||
			r.isSourceOnlyAmbientWorkerProp(prop) ||
			r.isSourceOnlyAmbientGlobalObjProp(prop)
	default:
		return r.isSourceOnlyAmbientGlobalObjProp(prop)
	}
}

func (r *AsyncAssertionResolver) isSourceOnlyAmbientRequireSpec(spec string) bool {
	if r == nil || r.typeChecker != nil {
		return false
	}
	r.ensureSourceOnlyAmbientScan()
	return r.sourceOnlyAmbientRequireAll || r.sourceOnlyAmbientRequireSpecs[spec]
}

func (r *AsyncAssertionResolver) isSourceOnlyAmbientJestGlobalEach() bool {
	if r == nil || r.typeChecker != nil {
		return false
	}
	r.ensureSourceOnlyAmbientScan()
	return r.sourceOnlyAmbientJestGlobalEach
}

func (r *AsyncAssertionResolver) isSourceOnlyAmbientJestModuleEach() bool {
	if r == nil || r.typeChecker != nil {
		return false
	}
	r.ensureSourceOnlyAmbientScan()
	return r.sourceOnlyAmbientJestModuleEach
}

func (r *AsyncAssertionResolver) isSourceOnlyAmbientJestGlobalFailing() bool {
	if r == nil || r.typeChecker != nil {
		return false
	}
	r.ensureSourceOnlyAmbientScan()
	return r.sourceOnlyAmbientJestGlobalFailing
}

func (r *AsyncAssertionResolver) isSourceOnlyAmbientJestModuleFailing() bool {
	if r == nil || r.typeChecker != nil {
		return false
	}
	r.ensureSourceOnlyAmbientScan()
	return r.sourceOnlyAmbientJestModuleFailing
}

func (r *AsyncAssertionResolver) isSourceOnlyAmbientJestGlobalConcurrent() bool {
	if r == nil || r.typeChecker != nil {
		return false
	}
	r.ensureSourceOnlyAmbientScan()
	return r.sourceOnlyAmbientJestGlobalConcurrent
}

func (r *AsyncAssertionResolver) isSourceOnlyAmbientJestModuleConcurrent() bool {
	if r == nil || r.typeChecker != nil {
		return false
	}
	r.ensureSourceOnlyAmbientScan()
	return r.sourceOnlyAmbientJestModuleConcurrent
}

func (r *AsyncAssertionResolver) isSourceOnlyAmbientPromiseCtor() bool {
	if r == nil || r.typeChecker != nil {
		return false
	}
	r.ensureSourceOnlyAmbientScan()
	return r.sourceOnlyAmbientPromiseCtor
}

func (r *AsyncAssertionResolver) isSourceOnlyAmbientPromiseMethod(method string) bool {
	if r == nil || r.typeChecker != nil {
		return false
	}
	r.ensureSourceOnlyAmbientScan()
	return r.sourceOnlyAmbientPromiseAllMethods || r.sourceOnlyAmbientPromiseMethods[method]
}

func (r *AsyncAssertionResolver) isSourceOnlyAmbientImportMetaRstest() bool {
	if r == nil || r.typeChecker != nil {
		return false
	}
	r.ensureSourceOnlyAmbientScan()
	return r.sourceOnlyAmbientImportMetaRstest
}

func (r *AsyncAssertionResolver) isSourceOnlyAugmentedModuleExport(spec, name string) bool {
	if r == nil || r.typeChecker != nil {
		return false
	}
	r.ensureSourceOnlyAmbientScan()
	if r.sourceOnlyAugmentedModuleAll[spec] {
		return true
	}
	if vals := r.sourceOnlyAugmentedModuleValues[spec]; vals != nil {
		return vals[name]
	}
	return false
}

func (r *AsyncAssertionResolver) isSourceOnlyAugmentedCreateRequire() bool {
	if r == nil || r.typeChecker != nil {
		return false
	}
	r.ensureSourceOnlyAmbientScan()
	return r.sourceOnlyAugmentedCreateRequire
}

func (r *AsyncAssertionResolver) singleSameFileValueDecl(sym *ast.Symbol) *ast.Node {
	if sym == nil {
		return nil
	}
	if r != nil && r.singleSameFileValueCache != nil {
		if cached, ok := r.singleSameFileValueCache[sym]; ok {
			return cached
		}
	}
	var sf *ast.SourceFile
	if r != nil {
		sf = r.sourceFile
	}
	var found *ast.Node
	for _, decl := range sym.Declarations() {
		if !isSameFileRuntimeValueDecl(decl, sf) {
			continue
		}
		if found != nil {
			found = nil
			break
		}
		found = decl
	}
	if r != nil {
		if r.singleSameFileValueCache == nil {
			r.singleSameFileValueCache = map[*ast.Symbol]*ast.Node{}
		}
		r.singleSameFileValueCache[sym] = found
	}
	return found
}

func isInsideWithStatement(node *ast.Node) bool {
	for cur := node; cur != nil && cur.Parent != nil; cur = cur.Parent {
		if cur.Parent.Kind == ast.KindWithStatement && cur.Parent.AsWithStatement().Statement == cur {
			return true
		}
	}
	return false
}

func (r *AsyncAssertionResolver) isLocallyShadowed(node *ast.Node, name string) bool {
	if node == nil || name == "" {
		return false
	}
	if isInsideWithStatement(node) {
		return true
	}
	if r != nil && r.refs != nil && node.Kind == ast.KindIdentifier {
		if r.refs.IsGlobalReference(node) {
			return false
		}
		// RefStore.Resolve searches value/alias spaces only; when it returns
		// nil (e.g. script-level `interface Promise` or non-instantiated
		// `namespace Promise`), there is no runtime value binding in this file.
		sym := r.refs.Resolve(node)
		if sym == nil {
			return false
		}
		return r.hasSameFileRuntimeValueDecl(sym)
	}
	return internalUtils.IsShadowed(node, name)
}

func (r *AsyncAssertionResolver) accessStaticNameThroughAssertions(node *ast.Node) (string, bool) {
	if node == nil || !ast.IsAccessExpression(node) {
		return "", false
	}
	if name, ok := internalUtils.AccessExpressionStaticName(node); ok {
		return name, true
	}
	if node.Kind == ast.KindElementAccessExpression {
		arg := internalUtils.SkipAssertionsAndParens(node.AsElementAccessExpression().ArgumentExpression)
		if arg == nil {
			return "", false
		}
		if name, ok := internalUtils.GetStaticStringLiteralValue(arg); ok {
			return name, true
		}
		if ev := r.staticStringEvaluator(); ev != nil {
			return ev.EvalToString(arg)
		}
	}
	return "", false
}

// skipNonAssertingWrappers unwraps parenthesized, `satisfies`, and non-null
// assertion (`!`) expressions without stripping `as` or `<T>` type assertions
// that can override an expression's TypeScript type.
func skipNonAssertingWrappers(node *ast.Node) *ast.Node {
	for node != nil {
		switch node.Kind {
		case ast.KindParenthesizedExpression:
			node = node.AsParenthesizedExpression().Expression
		case ast.KindSatisfiesExpression:
			node = node.AsSatisfiesExpression().Expression
		case ast.KindNonNullExpression:
			node = node.AsNonNullExpression().Expression
		default:
			return node
		}
	}
	return nil
}

func (r *AsyncAssertionResolver) isGlobalThisObjectStrict(node *ast.Node, allowTypeAssertions bool) bool {
	var u *ast.Node
	if allowTypeAssertions {
		u = internalUtils.SkipAssertionsAndParens(node)
	} else {
		u = skipNonAssertingWrappers(node)
	}
	if u == nil || u.Kind != ast.KindIdentifier || u.AsIdentifier().Text != "globalThis" ||
		r.isLocallyShadowed(u, "globalThis") {
		return false
	}
	if !allowTypeAssertions && (r == nil || r.typeChecker == nil) {
		if r.hasSameFileValueDecl(r.resolveSymbol(u), true) || r.isSourceOnlyAmbientGlobal("globalThis") {
			return false
		}
	}
	return true
}

func (r *AsyncAssertionResolver) isGlobalPromiseObject(node *ast.Node) bool {
	return r.isGlobalPromiseObjectDepth(node, 0, true)
}

func (r *AsyncAssertionResolver) isGlobalPromiseObjectDepth(node *ast.Node, depth int, allowTypeAssertions bool) bool {
	if depth > 2 {
		return false
	}
	var u *ast.Node
	if allowTypeAssertions {
		u = internalUtils.SkipAssertionsAndParens(node)
	} else {
		u = skipNonAssertingWrappers(node)
	}
	if u == nil {
		return false
	}
	if !allowTypeAssertions && (r.isSourceOnlyAmbientGlobal("Promise") || r.isSourceOnlyAmbientPromiseCtor()) {
		return false
	}
	if u.Kind == ast.KindIdentifier {
		if u.AsIdentifier().Text == "Promise" && !r.isLocallyShadowed(u, "Promise") {
			if !allowTypeAssertions && (r == nil || r.typeChecker == nil) &&
				r.hasSameFileValueDecl(r.resolveSymbol(u), true) {
				return false
			}
			return true
		}
		if sym := r.resolveSymbol(u); sym != nil {
			if decl := r.singleSameFileValueDecl(sym); decl != nil {
				switch decl.Kind {
				case ast.KindVariableDeclaration:
					if ast.IsVarConst(decl) && !ast.IsVarAwaitUsing(decl) {
						vd := decl.AsVariableDeclaration()
						if !allowTypeAssertions && vd.Type != nil {
							return false
						}
						init := vd.Initializer
						if init != nil && !nodeContains(init, u) {
							return r.isGlobalPromiseObjectDepth(init, depth+1, allowTypeAssertions)
						}
					}
				case ast.KindBindingElement:
					be := decl.AsBindingElement()
					if be != nil && be.DotDotDotToken == nil &&
						decl.Parent != nil && decl.Parent.Kind == ast.KindObjectBindingPattern {
						// Direct destructuring only (`const { Promise: P } = globalThis`),
						// never nested patterns like `const { fake: { Promise: P } } = globalThis`.
						vdNode := decl.Parent.Parent
						if vdNode != nil && vdNode.Kind == ast.KindVariableDeclaration &&
							ast.IsVarConst(vdNode) && !ast.IsVarAwaitUsing(vdNode) {
							vd := vdNode.AsVariableDeclaration()
							if !allowTypeAssertions && (vd.Type != nil || be.Initializer != nil) {
								return false
							}
							if r.isGlobalThisObjectStrict(vd.Initializer, allowTypeAssertions) &&
								(allowTypeAssertions || !r.isSourceOnlyAmbientGlobalObjProp("Promise")) {
								propName := ""
								if be.PropertyName != nil {
									propName, _ = internalUtils.GetStaticPropertyName(be.PropertyName)
								} else if be.Name() != nil && be.Name().Kind == ast.KindIdentifier {
									propName = be.Name().AsIdentifier().Text
								}
								return propName == "Promise"
							}
						}
					}
				}
			}
		}
		return false
	}
	if ast.IsAccessExpression(u) {
		name, ok := r.accessStaticNameThroughAssertions(u)
		return ok && name == "Promise" &&
			(allowTypeAssertions || !r.isSourceOnlyAmbientGlobalObjProp("Promise")) &&
			r.isGlobalThisObjectStrict(internalUtils.AccessExpressionObject(u), allowTypeAssertions)
	}
	return false
}

func nodeContains(ancestor, target *ast.Node) bool {
	return ancestor != nil && target != nil && target.Pos() >= ancestor.Pos() && target.End() <= ancestor.End()
}

func (r *AsyncAssertionResolver) promiseMethodName(call *ast.Node) (string, bool) {
	return r.promiseMethodNameStrict(call, true)
}

func (r *AsyncAssertionResolver) promiseMethodNameStrict(call *ast.Node, allowTypeAssertions bool) (string, bool) {
	if call == nil || call.Kind != ast.KindCallExpression {
		return "", false
	}
	var callee *ast.Node
	if allowTypeAssertions {
		callee = internalUtils.SkipAssertionsAndParens(call.AsCallExpression().Expression)
	} else {
		callee = skipNonAssertingWrappers(call.AsCallExpression().Expression)
	}
	if callee == nil || !ast.IsAccessExpression(callee) {
		return "", false
	}
	if !r.isGlobalPromiseObjectDepth(internalUtils.AccessExpressionObject(callee), 0, allowTypeAssertions) {
		return "", false
	}
	return r.accessStaticNameThroughAssertions(callee)
}

func isStandardPromiseStaticMethod(method string) bool {
	switch method {
	case "resolve", "reject", "all", "allSettled", "race", "any", "try":
		return true
	}
	return false
}

func isNonPromiseWrapperMethod(method string) bool {
	switch method {
	case "try", "withResolvers",
		"bind", "call", "apply",
		"toString", "valueOf", "toLocaleString",
		"hasOwnProperty", "isPrototypeOf", "propertyIsEnumerable",
		"constructor", "prototype":
		return true
	}
	return false
}

func isNonCombinatorPromiseMethod(method string) bool {
	return method == "resolve" || method == "reject" || isNonPromiseWrapperMethod(method)
}

func (r *AsyncAssertionResolver) promiseChainMethodName(node *ast.Node) (string, bool) {
	if node == nil || node.Kind != ast.KindCallExpression {
		return "", false
	}
	callee := internalUtils.SkipAssertionsAndParens(node.AsCallExpression().Expression)
	if callee == nil || !ast.IsAccessExpression(callee) {
		return "", false
	}
	name, ok := r.accessStaticNameThroughAssertions(callee)
	if !ok || (name != "then" && name != "catch" && name != "finally") {
		return "", false
	}
	return name, true
}

func (r *AsyncAssertionResolver) getParentIfPromiseChained(node *ast.Node, onlyFinally bool) *ast.Node {
	for node != nil {
		outer := internalUtils.OutermostTransparentExpression(node)
		if outer == nil || outer.Parent == nil || !ast.IsAccessExpression(outer.Parent) || outer.Parent.Expression() != outer {
			return node
		}
		member := outer.Parent
		name, ok := r.accessStaticNameThroughAssertions(member)
		if !ok {
			return node
		}
		if onlyFinally {
			if name != "finally" {
				return node
			}
		} else if name != "then" && name != "catch" && name != "finally" {
			return node
		}
		memberOuter := internalUtils.OutermostTransparentExpression(member)
		if memberOuter == nil || memberOuter.Parent == nil ||
			memberOuter.Parent.Kind != ast.KindCallExpression ||
			memberOuter.Parent.AsCallExpression().Expression != memberOuter {
			return node
		}
		node = memberOuter.Parent
	}
	return node
}

func isAcceptableReturnNode(child *ast.Node, parent *ast.Node, allowReturn bool) bool {
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindAwaitExpression:
		return parent.AsAwaitExpression().Expression == child
	case ast.KindReturnStatement:
		return allowReturn && parent.AsReturnStatement().Expression == child
	case ast.KindArrowFunction:
		return parent.AsArrowFunction().Body == child
	case ast.KindConditionalExpression:
		cond := parent.AsConditionalExpression()
		if cond == nil || (cond.WhenTrue != child && cond.WhenFalse != child) {
			return false
		}
		outer := internalUtils.OutermostTransparentExpression(parent)
		return isAcceptableReturnNode(outer, outer.Parent, allowReturn)
	default:
		return false
	}
}

func isDirectFirstCallArg(call *ast.Node, arg *ast.Node) bool {
	if call == nil || call.Kind != ast.KindCallExpression {
		return false
	}
	args := call.AsCallExpression().Arguments
	return args != nil && len(args.Nodes) > 0 && args.Nodes[0] == arg
}

// findPromiseWrapperCall reports whether `node` is directly wrapped in a
// `Promise.<combinator>` call (e.g. `Promise.all([node])`, `Promise.race([node])`,
// `Promise.allSettled([node])`, `Promise.any([node])`, `Promise.resolve(node)`,
// or `Promise.reject(node)`). `Promise.resolve([node])`, `Promise.reject([node])`,
// `Promise.try(...)`, and non-combinator methods like `Promise.withResolvers(...)`
// do not await array elements or arguments and are rejected.
func (r *AsyncAssertionResolver) findPromiseWrapperCall(node *ast.Node) (wrapper *ast.Node, insideArray bool, isReject bool) {
	outer := internalUtils.OutermostTransparentExpression(node)
	if outer == nil || outer.Parent == nil {
		return nil, false, false
	}
	if outer.Parent.Kind == ast.KindArrayLiteralExpression {
		arrOuter := internalUtils.OutermostTransparentExpression(outer.Parent)
		if arrOuter != nil && arrOuter.Parent != nil &&
			isDirectFirstCallArg(arrOuter.Parent, arrOuter) {
			call := arrOuter.Parent
			if method, ok := r.promiseMethodName(call); ok && !isNonCombinatorPromiseMethod(method) {
				return call, true, false
			}
		}
		return nil, true, false
	}
	if isDirectFirstCallArg(outer.Parent, outer) {
		call := outer.Parent
		if method, ok := r.promiseMethodName(call); ok {
			switch method {
			case "all", "allSettled", "race", "any":
				return nil, false, false
			case "reject":
				return call, false, true
			default:
				if isNonPromiseWrapperMethod(method) {
					return nil, false, false
				}
				return call, false, false
			}
		}
	}
	return nil, false, false
}

func (r *AsyncAssertionResolver) getBlockAwaitSummary(block *ast.Block) *blockAwaitSummary {
	if r != nil && r.blockAwaitCache != nil {
		if cached, ok := r.blockAwaitCache[block]; ok {
			return cached
		}
	}
	stmts := block.Statements.Nodes
	n := len(stmts)
	summary := &blockAwaitSummary{
		stmtIndex:     make(map[*ast.Node]int, n),
		nextEarlyExit: make([]int, n+1),
		bySym:         map[*ast.Symbol][]consumeSite{},
		byName:        map[string][]consumeSite{},
	}
	summary.nextEarlyExit[n] = n
	for i := n - 1; i >= 0; i-- {
		summary.stmtIndex[stmts[i]] = i
		if statementMayExitEarly(stmts[i]) {
			summary.nextEarlyExit[i] = i
		} else {
			summary.nextEarlyExit[i] = summary.nextEarlyExit[i+1]
		}
	}

	recordIdent := func(expr *ast.Node, stmtIdx int, flags consumeFlags) {
		u := internalUtils.SkipAssertionsAndParens(expr)
		if u == nil || u.Kind != ast.KindIdentifier {
			return
		}
		site := consumeSite{stmtIdx: stmtIdx, flags: flags}
		if sym := r.resolveSymbol(u); sym != nil {
			summary.bySym[sym] = append(summary.bySym[sym], site)
		} else {
			name := u.AsIdentifier().Text
			summary.byName[name] = append(summary.byName[name], site)
		}
	}

	var recordConsumedExpr func(expr *ast.Node, stmtIdx int, baseFlags consumeFlags, depth int)
	recordConsumedExpr = func(expr *ast.Node, stmtIdx int, baseFlags consumeFlags, depth int) {
		if depth > 8 {
			return
		}
		u := internalUtils.SkipAssertionsAndParens(expr)
		if u == nil {
			return
		}
		flags := baseFlags
		for {
			m, ok := r.promiseChainMethodName(u)
			if !ok {
				break
			}
			if m != "finally" {
				flags |= consumeNonFinally
			}
			callee := internalUtils.SkipAssertionsAndParens(u.AsCallExpression().Expression)
			u = internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(callee))
			if u == nil {
				return
			}
		}
		if u.Kind == ast.KindIdentifier {
			recordIdent(u, stmtIdx, flags)
			return
		}
		if method, ok := r.promiseMethodName(u); ok {
			args := u.AsCallExpression().Arguments
			if args == nil || len(args.Nodes) == 0 {
				return
			}
			arg0 := internalUtils.SkipAssertionsAndParens(args.Nodes[0])
			switch method {
			case "resolve":
				recordConsumedExpr(arg0, stmtIdx, flags, depth+1)
			case "all", "allSettled", "race", "any":
				if method == "allSettled" || method == "any" {
					flags |= consumeNonFinally
				}
				if arg0 != nil && arg0.Kind == ast.KindArrayLiteralExpression && arg0.AsArrayLiteralExpression().Elements != nil {
					for _, el := range arg0.AsArrayLiteralExpression().Elements.Nodes {
						recordConsumedExpr(el, stmtIdx, flags, depth+1)
					}
				}
			}
		}
	}

	for i, stmt := range stmts {
		if stmt == nil {
			continue
		}
		switch stmt.Kind {
		case ast.KindExpressionStatement:
			expr := internalUtils.SkipAssertionsAndParens(stmt.AsExpressionStatement().Expression)
			if expr != nil && expr.Kind == ast.KindAwaitExpression {
				recordConsumedExpr(expr.AsAwaitExpression().Expression, i, 0, 0)
			} else if expr != nil && expr.Kind == ast.KindBinaryExpression {
				if bin := expr.AsBinaryExpression(); bin != nil && bin.OperatorToken != nil &&
					bin.OperatorToken.Kind == ast.KindEqualsToken {
					if rhs := internalUtils.SkipAssertionsAndParens(bin.Right); rhs != nil && rhs.Kind == ast.KindAwaitExpression {
						recordConsumedExpr(rhs.AsAwaitExpression().Expression, i, 0, 0)
					}
				}
			}
		case ast.KindVariableStatement:
			if dl := stmt.AsVariableStatement().DeclarationList; dl != nil && dl.AsVariableDeclarationList().Declarations != nil {
				for _, d := range dl.AsVariableDeclarationList().Declarations.Nodes {
					if d == nil || d.AsVariableDeclaration().Initializer == nil {
						continue
					}
					init := internalUtils.SkipAssertionsAndParens(d.AsVariableDeclaration().Initializer)
					if init != nil && init.Kind == ast.KindAwaitExpression {
						recordConsumedExpr(init.AsAwaitExpression().Expression, i, 0, 0)
					}
				}
			}
		case ast.KindReturnStatement:
			ret := stmt.AsReturnStatement()
			if ret != nil && ret.Expression != nil {
				expr := internalUtils.SkipAssertionsAndParens(ret.Expression)
				if expr != nil && expr.Kind == ast.KindAwaitExpression {
					recordConsumedExpr(expr.AsAwaitExpression().Expression, i, 0, 0)
				} else {
					recordConsumedExpr(expr, i, consumeViaReturn, 0)
				}
			}
		}
	}

	if r != nil {
		if r.blockAwaitCache == nil {
			r.blockAwaitCache = map[*ast.Block]*blockAwaitSummary{}
		}
		r.blockAwaitCache[block] = summary
	}
	return summary
}

// isBoundToDirectAwaitedConst reports whether `outermost` is the initializer of
// a `const p = ...` declaration that is directly awaited (or returned when
// !alwaysAwait, or passed into an awaited `Promise.all/race/allSettled/any([p])`)
// in a subsequent top-level statement of the same block with no intervening
// early exit.
func (r *AsyncAssertionResolver) isBoundToDirectAwaitedConst(outermost *ast.Node, alwaysAwait bool, isReject bool) bool {
	if outermost == nil || outermost.Parent == nil || outermost.Parent.Kind != ast.KindVariableDeclaration {
		return false
	}
	vd := outermost.Parent
	if vd.AsVariableDeclaration().Initializer != outermost ||
		!ast.IsVarConst(vd) || ast.IsVarAwaitUsing(vd) {
		return false
	}
	nameNode := vd.Name()
	if nameNode == nil || nameNode.Kind != ast.KindIdentifier {
		return false
	}
	if vd.Parent == nil || vd.Parent.Kind != ast.KindVariableDeclarationList ||
		vd.Parent.Parent == nil || vd.Parent.Parent.Kind != ast.KindVariableStatement ||
		vd.Parent.Parent.Parent == nil || vd.Parent.Parent.Parent.Kind != ast.KindBlock {
		return false
	}
	varStmt := vd.Parent.Parent
	block := varStmt.Parent.AsBlock()
	if block == nil || block.Statements == nil {
		return false
	}
	summary := r.getBlockAwaitSummary(block)
	declIdx, ok := summary.stmtIndex[varStmt]
	if !ok {
		return false
	}
	limit := summary.nextEarlyExit[declIdx+1]
	var sites []consumeSite
	if r != nil && (r.refs != nil || r.typeChecker != nil) {
		if declSym := internalUtils.GetVariableDeclarationSymbol(vd, r.typeChecker); declSym != nil {
			sites = summary.bySym[declSym]
		} else {
			sites = summary.byName[nameNode.AsIdentifier().Text]
		}
	} else {
		sites = summary.byName[nameNode.AsIdentifier().Text]
	}
	for _, site := range sites {
		if site.stmtIdx <= declIdx || site.stmtIdx > limit {
			continue
		}
		if alwaysAwait && site.flags&consumeViaReturn != 0 {
			continue
		}
		if isReject && site.flags&consumeNonFinally != 0 {
			continue
		}
		return true
	}
	return false
}

func statementMayExitEarly(stmt *ast.Node) bool {
	if stmt == nil {
		return false
	}
	found := false
	var visit func(node *ast.Node, inLoop, inSwitch bool)
	visit = func(node *ast.Node, inLoop, inSwitch bool) {
		if node == nil || found || ast.IsTypeNode(node) {
			return
		}
		if node != stmt && (testFramework.IsFunction(node) || node.Kind == ast.KindClassStaticBlockDeclaration) {
			return
		}
		switch node.Kind {
		case ast.KindReturnStatement, ast.KindThrowStatement:
			found = true
			return
		case ast.KindBreakStatement:
			if node.AsBreakStatement().Label != nil || (!inLoop && !inSwitch) {
				found = true
				return
			}
		case ast.KindContinueStatement:
			if node.AsContinueStatement().Label != nil || !inLoop {
				found = true
				return
			}
		case ast.KindForStatement, ast.KindForInStatement, ast.KindForOfStatement, ast.KindWhileStatement, ast.KindDoStatement:
			inLoop = true
		case ast.KindSwitchStatement:
			inSwitch = true
		}
		node.ForEachChild(func(child *ast.Node) bool {
			visit(child, inLoop, inSwitch)
			return found
		})
	}
	visit(stmt, false, false)
	return found
}

func (r *AsyncAssertionResolver) unwrapPromiseWrapperForConsumption(expr *ast.Node, isReject bool) (*ast.Node, bool, bool) {
	wrap, _, wrapReject := r.findPromiseWrapperCall(expr)
	if wrap == nil {
		return nil, isReject, false
	}
	if isReject {
		// `Promise.allSettled` and `Promise.any` swallow rejected inputs
		// without awaiting the inner assertion promise inside `Promise.reject(...)`.
		if m, ok := r.promiseMethodName(wrap); ok && (m == "allSettled" || m == "any") {
			return nil, isReject, false
		}
	}
	nextReject := isReject || wrapReject
	return r.getParentIfPromiseChained(wrap, nextReject), nextReject, true
}

func (r *AsyncAssertionResolver) isExpressionConsumed(node *ast.Node, alwaysAwait bool, isReject bool) bool {
	cur := node
	for depth := 0; depth < 8 && cur != nil; depth++ {
		outer := internalUtils.OutermostTransparentExpression(cur)
		if outer == nil || outer.Parent == nil {
			return false
		}
		if isAcceptableReturnNode(outer, outer.Parent, !alwaysAwait) ||
			r.isBoundToDirectAwaitedConst(outer, alwaysAwait, isReject) {
			return true
		}
		if next, nextReject, ok := r.unwrapPromiseWrapperForConsumption(outer, isReject); ok {
			isReject = nextReject
			cur = next
			continue
		}
		p := outer.Parent
		if p.Kind == ast.KindConditionalExpression {
			cond := p.AsConditionalExpression()
			if cond != nil && (cond.WhenTrue == outer || cond.WhenFalse == outer) {
				next := r.getParentIfPromiseChained(p, isReject)
				if wrapped, nextReject, ok := r.unwrapPromiseWrapperForConsumption(next, isReject); ok {
					isReject = nextReject
					next = wrapped
				}
				cur = next
				continue
			}
		}
		if p.Kind == ast.KindBinaryExpression && internalUtils.IsCommaOperator(p) &&
			p.AsBinaryExpression().Right == outer {
			next := r.getParentIfPromiseChained(p, isReject)
			if wrapped, nextReject, ok := r.unwrapPromiseWrapperForConsumption(next, isReject); ok {
				isReject = nextReject
				next = wrapped
			}
			cur = next
			continue
		}
		return false
	}
	return false
}

// ResolveAsyncAssertionReportNode decides where an async assertion is reported
// and whether it has to be reported at all. assertionNode must be the outermost
// expression of the assertion chain: for a Chai chain carrying several matchers,
// such as expect(p).resolves.to.be.a("string").that.contains("x"), an inner
// matcher's call would be inspected against the wrong parent.
//
// reportNode is the node the report and the await fix apply to. promiseWrapped
// tells the caller to use the Promise-specific message, and insideAssertionArray
// marks a Promise.all([...]) array whose assertions report only once.
func (r *AsyncAssertionResolver) ResolveAsyncAssertionReportNode(
	assertionNode *ast.Node,
	alwaysAwait bool,
) (reportNode *ast.Node, promiseWrapped bool, insideAssertionArray bool, shouldReport bool) {
	if assertionNode == nil {
		return nil, false, false, false
	}

	promiseChainedAssertionNode := r.getParentIfPromiseChained(assertionNode, false)
	reportNode = promiseChainedAssertionNode
	isReject := false
	if promiseCallNode, inArr, rej := r.findPromiseWrapperCall(promiseChainedAssertionNode); promiseCallNode != nil {
		reportNode = r.getParentIfPromiseChained(promiseCallNode, rej)
		promiseWrapped = true
		insideAssertionArray = inArr
		isReject = rej
	} else {
		insideAssertionArray = inArr
	}

	outermost := internalUtils.OutermostTransparentExpression(reportNode)
	if outermost == nil || outermost.Parent == nil || r.isExpressionConsumed(reportNode, alwaysAwait, isReject) {
		return reportNode, promiseWrapped, insideAssertionArray, false
	}

	return reportNode, promiseWrapped, insideAssertionArray, true
}

// ReportAsyncDescriptor reports a floating async assertion and attaches a
// self-contained, atomic autofix when safe. For a synchronous enclosing
// function, every fixable diagnostic carries both `async` and `await` so
// cross-rule fix conflicts can never emit a bare `await` into a sync function.
func (r *AsyncAssertionResolver) ReportAsyncDescriptor(
	ctx rule.RuleContext,
	reportNode *ast.Node,
	msg rule.RuleMessage,
	alwaysAwait bool,
	fnFixable map[*ast.Node]bool,
) {
	ctx.ReportNodeWithDeferredFixes(reportNode, msg, func() []rule.RuleFix {
		fn, ok := r.FindFixableContainingFunctionCached(reportNode, fnFixable)
		if !ok || !r.CanSafelyAwaitFix(reportNode) {
			return nil
		}
		var fixes []rule.RuleFix
		if !IsAsyncFunctionLike(fn) {
			fixes = append(fixes, AsyncInsertFix(ctx.SourceFile, fn))
		}
		fixes = append(fixes, r.AwaitFix(ctx.SourceFile, reportNode, alwaysAwait))
		return fixes
	})
}

// PromiseArrayExceptionKey identifies a Promise.all([...]) call by source range,
// so the assertions inside its array report once between them.
func PromiseArrayExceptionKey(sourceFile *ast.SourceFile, node *ast.Node) string {
	if sourceFile == nil || node == nil {
		return ""
	}
	r := internalUtils.TrimNodeTextRange(sourceFile, node)
	return fmt.Sprintf("%d:%d", r.Pos(), r.End())
}

// IsAsyncFunctionLike reports whether fn already carries the `async` modifier
// (including `async function*` and `async *m()`, unlike `ast.IsAsyncFunction`).
func IsAsyncFunctionLike(fn *ast.Node) bool {
	return fn != nil && ast.HasSyntacticModifier(fn, ast.ModifierFlagsAsync)
}

func functionAsteriskToken(fn *ast.Node) *ast.Node {
	if fn == nil {
		return nil
	}
	switch fn.Kind {
	case ast.KindFunctionDeclaration:
		return fn.AsFunctionDeclaration().AsteriskToken
	case ast.KindFunctionExpression:
		return fn.AsFunctionExpression().AsteriskToken
	case ast.KindMethodDeclaration:
		return fn.AsMethodDeclaration().AsteriskToken
	default:
		return nil
	}
}

// FindFixableContainingFunctionCached returns the enclosing function that can
// safely receive `await` (and `async` if not already async) for node, memoizing
// per-function fixability in fnAllowed.
func (r *AsyncAssertionResolver) FindFixableContainingFunctionCached(node *ast.Node, fnAllowed map[*ast.Node]bool) (*ast.Node, bool) {
	if node == nil {
		return nil, false
	}
	prev := node
	for current := node.Parent; current != nil; prev, current = current, current.Parent {
		switch current.Kind {
		case ast.KindClassStaticBlockDeclaration:
			return nil, false
		case ast.KindPropertyDeclaration:
			if prop := current.AsPropertyDeclaration(); prop != nil && prop.Initializer == prev {
				return nil, false
			}
		case ast.KindParameter:
			return nil, false
		case ast.KindConstructor, ast.KindGetAccessor, ast.KindSetAccessor,
			ast.KindMethodSignature, ast.KindCallSignature, ast.KindConstructSignature,
			ast.KindFunctionType, ast.KindConstructorType:
			if prev.Kind == ast.KindDecorator || prev == current.Name() {
				continue
			}
			return nil, false
		case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction, ast.KindMethodDeclaration:
			if prev.Kind == ast.KindDecorator || prev == current.Name() {
				continue
			}
			if current.Body() != prev {
				return nil, false
			}
			if allowed, cached := fnAllowed[current]; cached {
				if !allowed {
					return nil, false
				}
				if !IsAsyncFunctionLike(current) && r.hasUnrelatedSyncReturn(current, node) {
					return nil, false
				}
				return current, true
			}
			allowed := r.isFunctionSafelyAsyncFixable(current)
			if fnAllowed != nil {
				fnAllowed[current] = allowed
			}
			if !allowed {
				return nil, false
			}
			if !IsAsyncFunctionLike(current) && r.hasUnrelatedSyncReturn(current, node) {
				return nil, false
			}
			return current, true
		}
	}
	return nil, false
}

func skipParensAndNonNull(node *ast.Node) *ast.Node {
	for node != nil {
		switch node.Kind {
		case ast.KindParenthesizedExpression:
			node = node.AsParenthesizedExpression().Expression
		case ast.KindNonNullExpression:
			node = node.AsNonNullExpression().Expression
		default:
			return node
		}
	}
	return nil
}

func (r *AsyncAssertionResolver) unwrapCalleeExpr(node *ast.Node) *ast.Node {
	if r == nil || r.typeChecker == nil {
		// In source-only mode, unwrap parentheses and non-null assertions (`!`,
		// which only remove `null | undefined`), but never `as` / `<T>` /
		// `satisfies` expressions since no TypeChecker can verify the narrowed
		// signature.
		return skipParensAndNonNull(node)
	}
	return internalUtils.SkipAssertionsAndParens(node)
}

func (r *AsyncAssertionResolver) isUnshadowedGlobalIdent(node *ast.Node, expected string) bool {
	u := r.unwrapCalleeExpr(node)
	if u == nil || u.Kind != ast.KindIdentifier || u.AsIdentifier().Text != expected {
		return false
	}
	if isInsideWithStatement(u) {
		return false
	}
	sym := r.resolveSymbol(u)
	// Without a TypeChecker (source-only mode), we cannot inspect custom
	// ambient value declarations (e.g. `declare function test(...)` overloads
	// or `declare global { function test(...) }`), so treat them as shadowing.
	if r.hasSameFileValueDecl(sym, r == nil || r.typeChecker == nil) {
		return false
	}
	if r.isSourceOnlyAmbientGlobal(expected) {
		return false
	}
	return sym != nil || (r != nil && r.refs != nil) || !internalUtils.IsShadowed(u, expected)
}

func (r *AsyncAssertionResolver) globalObjectName(node *ast.Node) (string, bool) {
	u := r.unwrapCalleeExpr(node)
	if u == nil || u.Kind != ast.KindIdentifier {
		return "", false
	}
	name := u.AsIdentifier().Text
	switch name {
	case "globalThis", "window", "global", "self":
		if r.isUnshadowedGlobalIdent(u, name) {
			return name, true
		}
	}
	return "", false
}

var testFrameworkModuleNames = []string{"@jest/globals", "@rstest/core", "rstack/test", "vitest", "bun:test"}

func isTestName(name string) bool {
	switch name {
	case "test", "it", "fit", "xit":
		return true
	}
	return false
}

func isHookName(name string) bool {
	switch name {
	case "beforeEach", "afterEach", "beforeAll", "afterAll":
		return true
	}
	return false
}

func isFrameworkExportedTestName(name string) bool {
	return name == "test" || name == "it"
}

func isFrameworkExportedTestOrHookName(name string) bool {
	return isFrameworkExportedTestName(name) || isHookName(name)
}

func frameworkExportBitForName(name string) uint8 {
	switch {
	case isFrameworkExportedTestName(name):
		return frameworkExportTest
	case isHookName(name):
		return frameworkExportHook
	case name == "expect":
		return frameworkExportExpect
	default:
		return 0
	}
}

func (r *AsyncAssertionResolver) isImportMetaRstestExpr(node *ast.Node) bool {
	if (r == nil || r.typeChecker == nil) && r.isSourceOnlyAmbientImportMetaRstest() {
		return false
	}
	u := r.unwrapCalleeExpr(node)
	if u == nil || !ast.IsAccessExpression(u) {
		return false
	}
	prop, ok := r.accessStaticNameThroughAssertions(u)
	if !ok || prop != "rstest" {
		return false
	}
	obj := r.unwrapCalleeExpr(internalUtils.AccessExpressionObject(u))
	return obj != nil && obj.Kind == ast.KindMetaProperty && obj.AsMetaProperty().KeywordToken == ast.KindImportKeyword
}

func isNodeModuleSpecifier(spec string) bool {
	return spec == "node:module" || spec == "module"
}

func (r *AsyncAssertionResolver) isSourceOnlySafeNodeModuleExpr(expr *ast.Node, depth int) bool {
	if depth > 4 || expr == nil || r == nil {
		return false
	}
	u := skipParensAndNonNull(expr)
	if u == nil {
		return false
	}
	if u.Kind == ast.KindCallExpression {
		call := u.AsCallExpression()
		if call == nil || call.Arguments == nil || len(call.Arguments.Nodes) != 1 {
			return false
		}
		reqIdent := skipParensAndNonNull(call.Expression)
		if reqIdent == nil || reqIdent.Kind != ast.KindIdentifier ||
			reqIdent.AsIdentifier().Text != "require" || isInsideWithStatement(reqIdent) {
			return false
		}
		arg := skipParensAndNonNull(call.Arguments.Nodes[0])
		spec, ok := internalUtils.GetStaticStringLiteralValue(arg)
		if !ok || !isNodeModuleSpecifier(spec) {
			return false
		}
		// Require unshadowed global `require` (no local runtime/ambient binding)
		// to load `node:module` without risking ambient/narrowed overloads.
		return !r.isSourceOnlyAmbientRequireSpec(spec) &&
			!r.hasSameFileValueDecl(r.resolveSymbol(reqIdent), true) &&
			!r.isSourceOnlyAmbientGlobal("require")
	}
	if u.Kind != ast.KindIdentifier {
		return false
	}
	sym := r.resolveSymbol(u)
	if sym == nil {
		return false
	}
	matched := false
	for _, decl := range sym.Declarations() {
		if !isSameFileValueDecl(decl, r.sourceFile, true) {
			continue
		}
		if !isSameFileRuntimeValueDecl(decl, r.sourceFile) {
			return false
		}
		switch decl.Kind {
		case ast.KindNamespaceImport, ast.KindImportClause:
			imp := testFramework.FindImportDeclaration(decl)
			if specifier, ok := testFramework.ImportDeclarationModuleSpecifier(imp); ok && isNodeModuleSpecifier(specifier) {
				matched = true
			} else {
				return false
			}
		case ast.KindImportEqualsDeclaration:
			ie := decl.AsImportEqualsDeclaration()
			if ie != nil && !ie.IsTypeOnly && ie.ModuleReference != nil &&
				ie.ModuleReference.Kind == ast.KindExternalModuleReference {
				if refExpr := ie.ModuleReference.Expression(); refExpr != nil &&
					refExpr.Kind == ast.KindStringLiteral && isNodeModuleSpecifier(refExpr.AsStringLiteral().Text) {
					matched = true
					continue
				}
			}
			return false
		case ast.KindVariableDeclaration:
			vd := decl.AsVariableDeclaration()
			if vd == nil || !ast.IsVarConst(decl) || vd.Type != nil || vd.Initializer == nil ||
				!r.isSourceOnlySafeNodeModuleExpr(vd.Initializer, depth+1) {
				return false
			}
			matched = true
		default:
			return false
		}
	}
	return matched
}

func (r *AsyncAssertionResolver) isSourceOnlySafeCreateRequireExpr(expr *ast.Node, depth int) bool {
	if depth > 4 || expr == nil || r == nil || r.isSourceOnlyAugmentedCreateRequire() {
		return false
	}
	u := skipParensAndNonNull(expr)
	if u == nil {
		return false
	}
	if ast.IsAccessExpression(u) {
		if u.Kind == ast.KindElementAccessExpression {
			arg := skipParensAndNonNull(u.AsElementAccessExpression().ArgumentExpression)
			prop, ok := internalUtils.GetStaticStringLiteralValue(arg)
			if !ok || prop != "createRequire" {
				return false
			}
		} else if prop, ok := internalUtils.AccessExpressionStaticName(u); !ok || prop != "createRequire" {
			return false
		}
		return r.isSourceOnlySafeNodeModuleExpr(internalUtils.AccessExpressionObject(u), depth+1)
	}
	if u.Kind != ast.KindIdentifier {
		return false
	}
	sym := r.resolveSymbol(u)
	if sym == nil {
		return false
	}
	matched := false
	for _, decl := range sym.Declarations() {
		if !isSameFileValueDecl(decl, r.sourceFile, true) {
			continue
		}
		if !isSameFileRuntimeValueDecl(decl, r.sourceFile) {
			return false
		}
		switch decl.Kind {
		case ast.KindImportSpecifier:
			imp := testFramework.FindImportDeclaration(decl)
			if specifier, ok := testFramework.ImportDeclarationModuleSpecifier(imp); ok &&
				isNodeModuleSpecifier(specifier) &&
				testFramework.ImportedSpecifierName(decl) == "createRequire" {
				matched = true
			} else {
				return false
			}
		case ast.KindBindingElement:
			be := decl.AsBindingElement()
			if be == nil || be.DotDotDotToken != nil || be.Initializer != nil ||
				decl.Parent == nil || decl.Parent.Kind != ast.KindObjectBindingPattern ||
				decl.Parent.Parent == nil || decl.Parent.Parent.Kind != ast.KindVariableDeclaration ||
				!ast.IsVarConst(decl.Parent.Parent) {
				return false
			}
			vd := decl.Parent.Parent.AsVariableDeclaration()
			if vd == nil || vd.Type != nil || vd.Initializer == nil {
				return false
			}
			propName := be.PropertyName
			if propName == nil {
				propName = be.Name()
			}
			if prop, ok := internalUtils.GetStaticPropertyName(propName); !ok || prop != "createRequire" {
				return false
			}
			if !r.isSourceOnlySafeNodeModuleExpr(vd.Initializer, depth+1) {
				return false
			}
			matched = true
		case ast.KindVariableDeclaration:
			vd := decl.AsVariableDeclaration()
			if vd == nil || !ast.IsVarConst(decl) || vd.Type != nil || vd.Initializer == nil ||
				!r.isSourceOnlySafeCreateRequireExpr(vd.Initializer, depth+1) {
				return false
			}
			matched = true
		default:
			return false
		}
	}
	return matched
}

func (r *AsyncAssertionResolver) isSourceOnlySafeRequireSymbol(sym *ast.Symbol) bool {
	if sym == nil {
		return !r.isSourceOnlyAmbientGlobal("require")
	}
	if r != nil && r.sourceOnlyRequireSafeCache != nil {
		if cached, ok := r.sourceOnlyRequireSafeCache[sym]; ok {
			return cached
		}
	}
	var sf *ast.SourceFile
	if r != nil {
		sf = r.sourceFile
	}
	safe := true
	runtimeCount := 0
	for _, decl := range sym.Declarations() {
		if !isSameFileValueDecl(decl, sf, true) {
			continue
		}
		if !isSameFileRuntimeValueDecl(decl, sf) {
			// Same-file ambient declaration (`declare function/const/var require`).
			safe = false
			break
		}
		runtimeCount++
		if runtimeCount > 1 || decl.Kind != ast.KindVariableDeclaration || !ast.IsVarConst(decl) {
			safe = false
			break
		}
		vd := decl.AsVariableDeclaration()
		if vd == nil || vd.Type != nil || vd.Initializer == nil {
			safe = false
			break
		}
		init := skipParensAndNonNull(vd.Initializer)
		if init == nil || init.Kind != ast.KindCallExpression {
			safe = false
			break
		}
		initCall := init.AsCallExpression()
		if initCall == nil || !r.isSourceOnlySafeCreateRequireExpr(initCall.Expression, 0) {
			safe = false
			break
		}
	}
	if safe && runtimeCount == 0 && r.isSourceOnlyAmbientGlobal("require") {
		safe = false
	}
	if r != nil {
		if r.sourceOnlyRequireSafeCache == nil {
			r.sourceOnlyRequireSafeCache = map[*ast.Symbol]bool{}
		}
		r.sourceOnlyRequireSafeCache[sym] = safe
	}
	return safe
}

func (r *AsyncAssertionResolver) verifiedModuleRequireSpec(node *ast.Node) (string, bool) {
	u := r.unwrapCalleeExpr(node)
	if u == nil || u.Kind != ast.KindCallExpression {
		return "", false
	}
	call := u.AsCallExpression()
	if call == nil || call.Arguments == nil || len(call.Arguments.Nodes) != 1 {
		return "", false
	}
	arg := r.unwrapCalleeExpr(call.Arguments.Nodes[0])
	spec, ok := internalUtils.GetStaticStringLiteralValue(arg)
	if !ok {
		return "", false
	}
	matchesModule := false
	for _, m := range testFrameworkModuleNames {
		if spec == m {
			matchesModule = true
			break
		}
	}
	if !matchesModule {
		return "", false
	}
	reqIdent := r.unwrapCalleeExpr(call.Expression)
	if reqIdent == nil || reqIdent.Kind != ast.KindIdentifier ||
		reqIdent.AsIdentifier().Text != "require" || isInsideWithStatement(reqIdent) {
		return "", false
	}
	sym := r.resolveSymbol(reqIdent)
	if r == nil || r.typeChecker == nil {
		if r.isSourceOnlyAmbientRequireSpec(spec) || !r.isSourceOnlySafeRequireSymbol(sym) {
			return "", false
		}
	}
	if sym != nil && r != nil {
		if cached, hit := r.moduleRequireLoaderCache[sym]; hit {
			if !cached {
				return "", false
			}
			return spec, true
		}
	}
	valid := testFramework.IsModuleRequireCallModules(u, testFrameworkModuleNames)
	if sym != nil && r != nil {
		if r.moduleRequireLoaderCache == nil {
			r.moduleRequireLoaderCache = map[*ast.Symbol]bool{}
		}
		r.moduleRequireLoaderCache[sym] = valid
	}
	if !valid {
		return "", false
	}
	return spec, true
}

func (r *AsyncAssertionResolver) testFrameworkNamespaceModuleSpec(node *ast.Node) (spec string, isImportMeta bool, ok bool) {
	u := r.unwrapCalleeExpr(node)
	if u == nil {
		return "", false, false
	}
	if r.isImportMetaRstestExpr(u) {
		return "", true, true
	}
	if reqSpec, ok := r.verifiedModuleRequireSpec(u); ok {
		return reqSpec, false, true
	}
	if u.Kind != ast.KindIdentifier || r == nil {
		return "", false, false
	}
	sym := r.resolveSymbol(u)
	if sym == nil {
		return "", false, false
	}
	if r.frameworkNamespaceCache != nil {
		if cached, hit := r.frameworkNamespaceCache[sym]; hit {
			return cached.spec, cached.isImportMeta, cached.ok
		}
	}
	var res cachedFrameworkNamespace
	for _, decl := range sym.Declarations() {
		if decl == nil {
			continue
		}
		switch decl.Kind {
		case ast.KindNamespaceImport, ast.KindImportClause:
			if ast.IsTypeOnlyImportDeclaration(decl) {
				continue
			}
			imp := testFramework.FindImportDeclaration(decl)
			if s, ok := testFramework.ImportDeclarationModuleSpecifier(imp); ok {
				for _, m := range testFrameworkModuleNames {
					if s == m {
						res = cachedFrameworkNamespace{spec: s, ok: true}
						break
					}
				}
			}
		case ast.KindImportEqualsDeclaration:
			if ie := decl.AsImportEqualsDeclaration(); ie != nil && !ie.IsTypeOnly &&
				testFramework.IsImportEqualsOfModules(decl, testFrameworkModuleNames) {
				s := ""
				if ie.ModuleReference != nil && ie.ModuleReference.Kind == ast.KindExternalModuleReference {
					if expr := ie.ModuleReference.Expression(); expr != nil && expr.Kind == ast.KindStringLiteral {
						s = expr.AsStringLiteral().Text
					}
				}
				res = cachedFrameworkNamespace{spec: s, ok: true}
			}
		case ast.KindVariableDeclaration:
			if vd := decl.AsVariableDeclaration(); vd != nil && ast.IsVarConst(decl) {
				if r.typeChecker == nil && vd.Type != nil {
					continue
				}
				if s, ok := r.verifiedModuleRequireSpec(vd.Initializer); ok {
					res = cachedFrameworkNamespace{spec: s, ok: true}
				}
			}
		}
		if res.ok {
			break
		}
	}
	if r.frameworkNamespaceCache == nil {
		r.frameworkNamespaceCache = map[*ast.Symbol]cachedFrameworkNamespace{}
	}
	r.frameworkNamespaceCache[sym] = res
	return res.spec, res.isImportMeta, res.ok
}

func (r *AsyncAssertionResolver) isTestFrameworkNamespaceExprForProp(node *ast.Node, prop string) bool {
	spec, isImportMeta, ok := r.testFrameworkNamespaceModuleSpec(node)
	if !ok {
		return false
	}
	if isImportMeta {
		return true
	}
	return spec == "" || !r.isSourceOnlyAugmentedModuleExport(spec, prop)
}

func (r *AsyncAssertionResolver) frameworkExportFlags(sym *ast.Symbol) uint8 {
	if sym == nil || r == nil {
		return 0
	}
	if r.frameworkExportFlagsCache != nil {
		if cached, ok := r.frameworkExportFlagsCache[sym]; ok {
			return cached
		}
	}
	var flags uint8
	for _, decl := range sym.Declarations() {
		if decl == nil {
			continue
		}
		switch decl.Kind {
		case ast.KindImportSpecifier:
			if ast.IsTypeOnlyImportDeclaration(decl) {
				continue
			}
			imp := testFramework.FindImportDeclaration(decl)
			spec, ok := testFramework.ImportDeclarationModuleSpecifier(imp)
			if !ok {
				continue
			}
			importedName := testFramework.ImportedSpecifierName(decl)
			bit := frameworkExportBitForName(importedName)
			if bit == 0 || r.isSourceOnlyAugmentedModuleExport(spec, importedName) {
				continue
			}
			for _, m := range testFrameworkModuleNames {
				if spec == m {
					flags |= bit
					if bit == frameworkExportTest && spec == "@jest/globals" {
						flags |= frameworkExportJestGlobalsTest
					}
					break
				}
			}
		case ast.KindBindingElement:
			be := decl.AsBindingElement()
			if be == nil || be.DotDotDotToken != nil || be.Initializer != nil ||
				decl.Parent == nil || decl.Parent.Kind != ast.KindObjectBindingPattern ||
				decl.Parent.Parent == nil || decl.Parent.Parent.Kind != ast.KindVariableDeclaration ||
				!ast.IsVarConst(decl.Parent.Parent) {
				continue
			}
			vd := decl.Parent.Parent.AsVariableDeclaration()
			if vd == nil || (r.typeChecker == nil && vd.Type != nil) {
				continue
			}
			propName := be.PropertyName
			if propName == nil {
				propName = be.Name()
			}
			if propName != nil {
				if name, ok := internalUtils.GetStaticPropertyName(propName); ok {
					if bit := frameworkExportBitForName(name); bit != 0 {
						spec, isImportMeta, ok := r.testFrameworkNamespaceModuleSpec(vd.Initializer)
						if ok && (isImportMeta || spec == "" || !r.isSourceOnlyAugmentedModuleExport(spec, name)) {
							flags |= bit
							if bit == frameworkExportTest && !isImportMeta && spec == "@jest/globals" {
								flags |= frameworkExportJestGlobalsTest
							}
						}
					}
				}
			}
		case ast.KindVariableDeclaration:
			if vd := decl.AsVariableDeclaration(); vd != nil && ast.IsVarConst(decl) && vd.Initializer != nil {
				if r.typeChecker == nil && vd.Type != nil {
					continue
				}
				init := r.unwrapCalleeExpr(vd.Initializer)
				if init != nil && ast.IsAccessExpression(init) {
					if name, ok := r.accessStaticNameThroughAssertions(init); ok {
						if bit := frameworkExportBitForName(name); bit != 0 {
							spec, isImportMeta, ok := r.testFrameworkNamespaceModuleSpec(internalUtils.AccessExpressionObject(init))
							if ok && (isImportMeta || spec == "" || !r.isSourceOnlyAugmentedModuleExport(spec, name)) {
								flags |= bit
								if bit == frameworkExportTest && !isImportMeta && spec == "@jest/globals" {
									flags |= frameworkExportJestGlobalsTest
								}
							}
						}
					}
				}
			}
		}
	}
	if r.frameworkExportFlagsCache == nil {
		r.frameworkExportFlagsCache = map[*ast.Symbol]uint8{}
	}
	r.frameworkExportFlagsCache[sym] = flags
	return flags
}

// countNonThisParams counts all declared parameters excluding TypeScript's
// erased `this` parameter. Counting default and rest parameters too prevents
// unsafe autofixes when TS ES5 output emits `function (done)` for defaulted
// callbacks like `(done = () => {}) => ...`.
func countNonThisParams(fn *ast.Node) int {
	count := 0
	for _, param := range fn.Parameters() {
		if param == nil {
			continue
		}
		if name := param.Name(); name != nil && name.Kind == ast.KindIdentifier && name.AsIdentifier().Text == "this" {
			continue
		}
		count++
	}
	return count
}

func hasParamNamedDone(fn *ast.Node) bool {
	for _, param := range fn.Parameters() {
		if param == nil || param.Name() == nil || param.Name().Kind != ast.KindIdentifier {
			continue
		}
		if param.Name().AsIdentifier().Text == "done" {
			return true
		}
	}
	return false
}

func (r *AsyncAssertionResolver) hasUnreferencedSelfName(fn *ast.Node) bool {
	if fn == nil || fn.Kind != ast.KindFunctionExpression || fn.Name() == nil {
		return true
	}
	if r == nil || r.refs == nil {
		return false
	}
	sym := fn.Symbol()
	return sym != nil && len(r.refs.References(sym)) == 0
}

func (r *AsyncAssertionResolver) isGlobalTestName(name string) bool {
	if r != nil && r.disallowBuiltinToResolveReject {
		return isFrameworkExportedTestName(name)
	}
	return isTestName(name)
}

func (r *AsyncAssertionResolver) isGlobalTestOrHookName(name string) bool {
	return r.isGlobalTestName(name) || isHookName(name)
}

func (r *AsyncAssertionResolver) isVerifiedTestOrHookCallee(expr *ast.Node) (isHook bool, ok bool) {
	cur := r.unwrapCalleeExpr(expr)
	if cur == nil {
		return false, false
	}
	sawModifier := false
	sawEach := false
	sawFailing := false
	sawConcurrent := false
	for cur != nil {
		switch {
		case cur.Kind == ast.KindIdentifier:
			name := cur.AsIdentifier().Text
			if sawModifier {
				if r.isGlobalTestName(name) && r.isUnshadowedGlobalIdent(cur, name) {
					if (sawEach && r.isSourceOnlyAmbientJestGlobalEach()) ||
						(sawFailing && r.isSourceOnlyAmbientJestGlobalFailing()) ||
						(sawConcurrent && r.isSourceOnlyAmbientJestGlobalConcurrent()) {
						return false, false
					}
					return false, true
				}
				flags := r.frameworkExportFlags(r.resolveSymbol(cur))
				if flags&frameworkExportTest == 0 {
					return false, false
				}
				if flags&frameworkExportJestGlobalsTest != 0 &&
					((sawEach && r.isSourceOnlyAmbientJestModuleEach()) ||
						(sawFailing && r.isSourceOnlyAmbientJestModuleFailing()) ||
						(sawConcurrent && r.isSourceOnlyAmbientJestModuleConcurrent())) {
					return false, false
				}
				return false, true
			}
			if r.isGlobalTestOrHookName(name) && r.isUnshadowedGlobalIdent(cur, name) {
				return isHookName(name), true
			}
			flags := r.frameworkExportFlags(r.resolveSymbol(cur))
			if flags&(frameworkExportTest|frameworkExportHook) != 0 {
				return flags&frameworkExportHook != 0, true
			}
			return false, false
		case ast.IsAccessExpression(cur):
			prop, ok := r.accessStaticNameThroughAssertions(cur)
			if !ok {
				return false, false
			}
			obj := r.unwrapCalleeExpr(internalUtils.AccessExpressionObject(cur))
			if (!sawModifier && r.isGlobalTestOrHookName(prop)) || (sawModifier && r.isGlobalTestName(prop)) {
				if objName, ok := r.globalObjectName(obj); ok && !r.isGlobalObjectPropAugmented(objName, prop) {
					if (sawEach && r.isSourceOnlyAmbientJestGlobalEach()) ||
						(sawFailing && r.isSourceOnlyAmbientJestGlobalFailing()) ||
						(sawConcurrent && r.isSourceOnlyAmbientJestGlobalConcurrent()) {
						return false, false
					}
					return !sawModifier && isHookName(prop), true
				}
			}
			if (!sawModifier && isFrameworkExportedTestOrHookName(prop)) || (sawModifier && isFrameworkExportedTestName(prop)) {
				if spec, isImportMeta, ok := r.testFrameworkNamespaceModuleSpec(obj); ok &&
					(isImportMeta || spec == "" || !r.isSourceOnlyAugmentedModuleExport(spec, prop)) {
					if !isImportMeta && spec == "@jest/globals" &&
						((sawEach && r.isSourceOnlyAmbientJestModuleEach()) ||
							(sawFailing && r.isSourceOnlyAmbientJestModuleFailing()) ||
							(sawConcurrent && r.isSourceOnlyAmbientJestModuleConcurrent())) {
						return false, false
					}
					return !sawModifier && isHookName(prop), true
				}
			}
			switch prop {
			case "only", "skip", "concurrent", "sequential", "failing", "fails":
				sawModifier = true
				switch prop {
				case "failing":
					sawFailing = true
				case "concurrent":
					sawConcurrent = true
				}
				cur = obj
			default:
				return false, false
			}
		case cur.Kind == ast.KindCallExpression:
			inner := r.unwrapCalleeExpr(cur.AsCallExpression().Expression)
			if inner == nil || !ast.IsAccessExpression(inner) {
				return false, false
			}
			prop, ok := r.accessStaticNameThroughAssertions(inner)
			if !ok {
				return false, false
			}
			switch prop {
			case "each", "for", "skipIf", "runIf":
				sawModifier = true
				if prop == "each" {
					sawEach = true
				}
				cur = r.unwrapCalleeExpr(internalUtils.AccessExpressionObject(inner))
			default:
				return false, false
			}
		case cur.Kind == ast.KindTaggedTemplateExpression:
			tag := r.unwrapCalleeExpr(cur.AsTaggedTemplateExpression().Tag)
			if tag == nil || !ast.IsAccessExpression(tag) {
				return false, false
			}
			prop, ok := r.accessStaticNameThroughAssertions(tag)
			if !ok || (prop != "each" && prop != "for") {
				return false, false
			}
			sawModifier = true
			if prop == "each" {
				sawEach = true
			}
			cur = r.unwrapCalleeExpr(internalUtils.AccessExpressionObject(tag))
		default:
			return false, false
		}
	}
	return false, false
}

func (r *AsyncAssertionResolver) isInlineTestOrHookCallback(fn *ast.Node) bool {
	if fn == nil || (fn.Kind != ast.KindArrowFunction && fn.Kind != ast.KindFunctionExpression) {
		return false
	}
	if !r.hasUnreferencedSelfName(fn) {
		return false
	}
	fnOuter := internalUtils.OutermostParenthesizedExpression(fn)
	if fnOuter == nil || fnOuter.Parent == nil || fnOuter.Parent.Kind != ast.KindCallExpression {
		return false
	}
	call := fnOuter.Parent.AsCallExpression()
	if call == nil || call.Expression == fnOuter || call.Arguments == nil || ast.IsTypeNode(fnOuter) {
		return false
	}
	isHook, ok := r.isVerifiedTestOrHookCallee(call.Expression)
	if !ok {
		return false
	}
	args := call.Arguments.Nodes
	if isHook {
		return len(args) >= 1 && args[0] == fnOuter
	}
	if len(args) >= 2 && args[1] == fnOuter {
		return true
	}
	return r != nil && r.disallowBuiltinToResolveReject && len(args) >= 3 && args[2] == fnOuter &&
		!testFramework.IsFunction(internalUtils.SkipAssertionsAndParens(args[1]))
}

func (r *AsyncAssertionResolver) isInlinePromiseChainCallback(fn *ast.Node) bool {
	if fn == nil || (fn.Kind != ast.KindArrowFunction && fn.Kind != ast.KindFunctionExpression) {
		return false
	}
	if !r.hasUnreferencedSelfName(fn) {
		return false
	}
	fnOuter := internalUtils.OutermostParenthesizedExpression(fn)
	if fnOuter == nil || fnOuter.Parent == nil || fnOuter.Parent.Kind != ast.KindCallExpression {
		return false
	}
	call := fnOuter.Parent.AsCallExpression()
	if call == nil || call.Expression == fnOuter || call.Arguments == nil || ast.IsTypeNode(fnOuter) {
		return false
	}
	method, ok := r.promiseChainMethodName(fnOuter.Parent)
	if !ok {
		return false
	}
	if (r == nil || r.typeChecker == nil) && r.isSourceOnlyAmbientPromiseMethod(method) {
		return false
	}
	args := call.Arguments.Nodes
	switch method {
	case "then":
		if (len(args) < 1 || args[0] != fnOuter) && (len(args) < 2 || args[1] != fnOuter) {
			return false
		}
	case "catch", "finally":
		if len(args) < 1 || args[0] != fnOuter {
			return false
		}
	default:
		return false
	}
	if call.Expression == nil {
		return false
	}
	callee := skipNonAssertingWrappers(call.Expression)
	if callee == nil || !ast.IsAccessExpression(callee) {
		return false
	}
	return r.isNativePromiseReceiverExpr(internalUtils.AccessExpressionObject(callee))
}

func (r *AsyncAssertionResolver) isDoneCallbackFunction(fn *ast.Node) bool {
	if fn == nil || (fn.Kind != ast.KindArrowFunction && fn.Kind != ast.KindFunctionExpression) {
		return false
	}
	if len(fn.Parameters()) == 0 {
		return false
	}
	// In Jest, `test`/`it`/hooks/`test.each` inspect function arity (and TS ES5
	// output emits `function (done)` even for defaulted parameters) to inject a
	// `done` callback that rejects returned Promises. Require zero non-`this`
	// parameters for sync->`async` conversion in Jest.
	if r != nil && !r.disallowBuiltinToResolveReject {
		return countNonThisParams(fn) > 0
	}
	return hasParamNamedDone(fn)
}

func isNonVoidNonPromiseType(tc *checker.Checker, node *ast.Node, t *checker.Type) bool {
	if tc == nil || t == nil {
		return false
	}
	const safeFlags = checker.TypeFlagsVoid | checker.TypeFlagsUndefined |
		checker.TypeFlagsAny | checker.TypeFlagsUnknown
	for _, part := range internalUtils.UnionTypeParts(t) {
		if part != nil && part.Flags()&safeFlags == 0 && !internalUtils.IsThenableType(tc, node, part) {
			return true
		}
	}
	return false
}

func isLiteralNonPromiseExpr(node *ast.Node) bool {
	u := internalUtils.SkipAssertionsAndParens(node)
	if u == nil {
		return false
	}
	switch u.Kind {
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral, ast.KindTemplateExpression,
		ast.KindNumericLiteral, ast.KindBigIntLiteral,
		ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword, ast.KindVoidExpression,
		ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression, ast.KindRegularExpressionLiteral,
		ast.KindPrefixUnaryExpression, ast.KindArrowFunction, ast.KindFunctionExpression:
		return true
	}
	return false
}

func (r *AsyncAssertionResolver) isAllUnionPartsThenableType(node *ast.Node, t *checker.Type) bool {
	if r == nil || r.typeChecker == nil || t == nil {
		return false
	}
	rawParts := internalUtils.UnionTypeParts(t)
	if len(rawParts) == 0 {
		return false
	}
	const nonThenableFlags = checker.TypeFlagsAny | checker.TypeFlagsUnknown | checker.TypeFlagsNever
	for _, rawPart := range rawParts {
		if rawPart == nil || rawPart.Flags()&nonThenableFlags != 0 {
			return false
		}
		apparent := checker.Checker_getApparentType(r.typeChecker, rawPart)
		apparentParts := internalUtils.UnionTypeParts(apparent)
		if len(apparentParts) == 0 {
			return false
		}
		for _, part := range apparentParts {
			if part == nil || part.Flags()&nonThenableFlags != 0 || !internalUtils.IsThenableType(r.typeChecker, node, part) {
				return false
			}
		}
	}
	return true
}

func (r *AsyncAssertionResolver) isNonPromiseResolveArg(arg *ast.Node, depth int) bool {
	if depth > 4 {
		return false
	}
	u := internalUtils.SkipAssertionsAndParens(arg)
	if u == nil || u.Kind == ast.KindSpreadElement {
		return false
	}
	if isLiteralNonPromiseExpr(u) || r.isUnshadowedGlobalIdent(u, "undefined") {
		return true
	}
	if u.Kind == ast.KindIdentifier && r != nil {
		if sym := r.resolveSymbol(u); sym != nil {
			if decl := r.singleSameFileValueDecl(sym); decl != nil && decl.Kind == ast.KindVariableDeclaration &&
				ast.IsVarConst(decl) && !ast.IsVarAwaitUsing(decl) &&
				decl.AsVariableDeclaration().Initializer != nil {
				return r.isNonPromiseResolveArg(decl.AsVariableDeclaration().Initializer, depth+1)
			}
		}
	}
	return false
}

// isFreshNativePromiseStaticCall reports whether `u` is a standard global
// `Promise.<method>(...)` call guaranteed to allocate a brand-new native
// Promise rather than returning an existing Promise argument unchanged.
func (r *AsyncAssertionResolver) isFreshNativePromiseStaticCall(u *ast.Node, allowTypeAssertions bool) bool {
	m, ok := r.promiseMethodNameStrict(u, allowTypeAssertions)
	if !ok || !isStandardPromiseStaticMethod(m) {
		return false
	}
	if m != "resolve" {
		// `Promise.all`/`race`/`allSettled`/`any`/`reject`/`try` always allocate
		// a fresh native Promise.
		return true
	}
	// Per ECMAScript `PromiseResolve`, `Promise.resolve(x)` returns `x`
	// unchanged if `x` is already a Promise (whose `.then()` or `.valueOf()` may
	// be spied or overridden), whereas missing/literal/primitive arguments
	// always allocate a fresh native Promise.
	args := u.AsCallExpression().Arguments
	return args == nil || len(args.Nodes) == 0 || r.isNonPromiseResolveArg(args.Nodes[0], 0)
}

// isNativePromiseReceiverExpr reports whether `expr` syntactically allocates a
// brand-new, unaliased global native `Promise` whose `.then`/`.catch`/`.finally`
// handler is guaranteed by ECMAScript to run asynchronously in a microtask.
//
// Stored variables, factory calls typed as `Promise<T>`, and `expect(...).resolves`
// chains are intentionally excluded because TypeScript's `Promise<T>` admits
// synchronous implementations (e.g. `synchronous-promise`), Promise subclasses
// (`SubPromise.withResolvers()`), and spied `.then` methods, and Jest's
// `.resolves`/`.rejects` preserve the subject's own `.then()` scheduling.
func (r *AsyncAssertionResolver) isNativePromiseReceiverExpr(expr *ast.Node) bool {
	return r.isFreshNativePromiseExprDepth(expr, 0)
}

func (r *AsyncAssertionResolver) isFreshNativePromiseExprDepth(expr *ast.Node, depth int) bool {
	if depth > 8 || expr == nil {
		return false
	}
	// Unwrap parentheses, `satisfies`, and `!` (which preserve the Promise's
	// TypeScript type), but never `as`/`<T>` assertions that can narrow a
	// chained callback signature to a synchronous return type.
	u := skipNonAssertingWrappers(expr)
	if u == nil {
		return false
	}
	// In typed mode, `contextualTypeRejectsAsyncCallback` verifies the exact
	// callback signature even across typed or asserted constructor aliases
	// (e.g. `const Native: { resolve(n: number): CleanupResult } = Promise`).
	// In source-only mode we cannot inspect the narrowed signature, so require
	// a plain, unannotated constructor alias.
	allowAliasTypeAssertions := r != nil && r.typeChecker != nil
	switch u.Kind {
	case ast.KindConditionalExpression:
		cond := u.AsConditionalExpression()
		return cond != nil &&
			r.isFreshNativePromiseExprDepth(cond.WhenTrue, depth+1) &&
			r.isFreshNativePromiseExprDepth(cond.WhenFalse, depth+1)
	case ast.KindNewExpression:
		neExpr := u.AsNewExpression().Expression
		if neExpr == nil || skipNonAssertingWrappers(neExpr) != internalUtils.SkipAssertionsAndParens(neExpr) {
			return false
		}
		return r.isGlobalPromiseObjectDepth(neExpr, 0, allowAliasTypeAssertions)
	case ast.KindCallExpression:
		rawCallee := u.AsCallExpression().Expression
		if rawCallee == nil {
			return false
		}
		callee := skipNonAssertingWrappers(rawCallee)
		if callee == nil || !ast.IsAccessExpression(callee) {
			return false
		}
		obj := internalUtils.AccessExpressionObject(callee)
		if obj != nil && skipNonAssertingWrappers(obj) == internalUtils.SkipAssertionsAndParens(obj) &&
			r.isFreshNativePromiseStaticCall(u, allowAliasTypeAssertions) {
			return true
		}
		if m, ok := r.promiseChainMethodName(u); ok {
			if !allowAliasTypeAssertions && r.isSourceOnlyAmbientPromiseMethod(m) {
				return false
			}
			return r.isFreshNativePromiseExprDepth(obj, depth+1)
		}
	}
	return false
}

func (r *AsyncAssertionResolver) isLikelyAsyncReturnExpr(expr *ast.Node) bool {
	return r.isLikelyAsyncReturnExprDepth(expr, 0)
}

func (r *AsyncAssertionResolver) isLikelyAsyncReturnExprDepth(expr *ast.Node, depth int) bool {
	if depth > 8 {
		return false
	}
	u := internalUtils.SkipAssertionsAndParens(expr)
	if u == nil {
		return true
	}
	if u.Kind == ast.KindConditionalExpression {
		cond := u.AsConditionalExpression()
		return cond != nil &&
			r.isLikelyAsyncReturnExprDepth(cond.WhenTrue, depth+1) &&
			r.isLikelyAsyncReturnExprDepth(cond.WhenFalse, depth+1)
	}
	if u.Kind == ast.KindNewExpression && r.isGlobalPromiseObject(u.AsNewExpression().Expression) {
		return true
	}
	if m, ok := r.promiseMethodName(u); ok && isStandardPromiseStaticMethod(m) {
		return true
	}
	if r != nil && r.typeChecker != nil {
		if t := r.typeChecker.GetTypeAtLocation(u); t != nil {
			if isNonVoidNonPromiseType(r.typeChecker, u, t) {
				return false
			}
			if r.isAllUnionPartsThenableType(u, t) {
				return true
			}
		}
	}
	if _, ok := r.promiseChainMethodName(u); ok {
		callee := internalUtils.SkipAssertionsAndParens(u.AsCallExpression().Expression)
		if callee != nil && ast.IsAccessExpression(callee) {
			return r.isLikelyAsyncReturnExprDepth(internalUtils.AccessExpressionObject(callee), depth+1)
		}
		return false
	}
	if u.Kind == ast.KindCallExpression {
		// Built-in `expect` assertion promises inherit `Object.prototype.valueOf`,
		// which returns the same promise (`expect.poll(read).toBe(42).valueOf()`),
		// whereas `expect.poll(read).toBe.valueOf()` returns the matcher function
		// and custom Promise subclasses may override `valueOf()`. Only unwrap
		// trailing `.valueOf()` here to test whether the receiver is an async
		// `expect` assertion call.
		for u.Kind == ast.KindCallExpression {
			callee := internalUtils.SkipAssertionsAndParens(u.AsCallExpression().Expression)
			if callee != nil && ast.IsAccessExpression(callee) {
				if outerName, ok := r.accessStaticNameThroughAssertions(callee); ok && outerName == "valueOf" {
					u = internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(callee))
					if u == nil {
						return false
					}
					continue
				}
			}
			break
		}
		if u.Kind != ast.KindCallExpression {
			return false
		}
		if r.isFreshNativePromiseStaticCall(u, true) {
			return true
		}
		cur := internalUtils.SkipAssertionsAndParens(u.AsCallExpression().Expression)
		if cur == nil || !ast.IsAccessExpression(cur) {
			return false
		}
		outerName, ok := r.accessStaticNameThroughAssertions(cur)
		if !ok {
			return false
		}
		switch outerName {
		case "bind", "call", "apply", "constructor", "toString", "toLocaleString",
			"hasOwnProperty", "isPrototypeOf", "propertyIsEnumerable",
			"__lookupGetter__", "__lookupSetter__", "__defineGetter__", "__defineSetter__":
			return false
		}
		outerCallee := cur
		allowBuiltinToResolve := r == nil || (!r.disallowBuiltinToResolveReject && !r.fileMayExtendExpect())
		hasExpectRoot := false
		hasExpectAsyncProp := false
		callDepth := 0
		for cur != nil {
			if ast.IsAccessExpression(cur) {
				if name, ok := r.accessStaticNameThroughAssertions(cur); ok {
					switch name {
					case "resolves", "rejects":
						if cur != outerCallee && callDepth == 0 {
							hasExpectAsyncProp = true
						}
					case "poll", "element":
						// `expect.poll(() => x)` returns a synchronous assertion builder;
						// only a direct matcher invoked on it (`expect.poll(() => x).toBe(1)`)
						// returns a Promise.
						if callDepth == 1 {
							hasExpectAsyncProp = true
						}
					case "toResolve", "toReject":
						if allowBuiltinToResolve && callDepth == 0 {
							hasExpectAsyncProp = true
						}
					case "expect":
						if callDepth >= 1 {
							obj := internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(cur))
							if objName, ok := r.globalObjectName(obj); ok && !r.isGlobalObjectPropAugmented(objName, "expect") {
								hasExpectRoot = true
							} else if r.isTestFrameworkNamespaceExprForProp(obj, "expect") {
								hasExpectRoot = true
							}
						}
					}
				}
				cur = internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(cur))
				continue
			}
			if cur.Kind == ast.KindCallExpression {
				callDepth++
				cur = internalUtils.SkipAssertionsAndParens(cur.AsCallExpression().Expression)
				continue
			}
			if cur.Kind == ast.KindIdentifier && callDepth >= 1 &&
				(r.isUnshadowedGlobalIdent(cur, "expect") || r.isFrameworkExpectImport(cur)) {
				hasExpectRoot = true
			}
			break
		}
		if hasExpectRoot && hasExpectAsyncProp {
			return true
		}
	}
	return false
}

func (r *AsyncAssertionResolver) getGlobalGenericType(name string) *checker.Type {
	if r == nil || r.typeChecker == nil {
		return nil
	}
	sym := r.typeChecker.GetGlobalSymbol(name, ast.SymbolFlagsType, nil)
	if sym == nil || sym.Flags()&(ast.SymbolFlagsClass|ast.SymbolFlagsInterface) == 0 {
		return nil
	}
	t := r.typeChecker.GetDeclaredTypeOfSymbol(sym)
	if t == nil || t.ObjectFlags()&checker.ObjectFlagsClassOrInterface == 0 {
		return nil
	}
	if len(t.AsInterfaceType().TypeParameters()) != 1 {
		return nil
	}
	return t
}

func (r *AsyncAssertionResolver) getGlobalPromiseType() *checker.Type {
	if r == nil || r.typeChecker == nil {
		return nil
	}
	if !r.checkedGlobalPromiseType {
		r.checkedGlobalPromiseType = true
		r.globalPromiseType = r.getGlobalGenericType("Promise")
	}
	return r.globalPromiseType
}

func (r *AsyncAssertionResolver) getGlobalPromiseLikeType() *checker.Type {
	if r == nil || r.typeChecker == nil {
		return nil
	}
	if !r.checkedGlobalPromiseLikeType {
		r.checkedGlobalPromiseLikeType = true
		r.globalPromiseLikeType = r.getGlobalGenericType("PromiseLike")
	}
	return r.globalPromiseLikeType
}

func (r *AsyncAssertionResolver) isStrictNullChecksEnabled() bool {
	if r == nil || r.compilerOptions == nil {
		return true
	}
	return r.compilerOptions.GetStrictOptionValue(r.compilerOptions.StrictNullChecks)
}

func (r *AsyncAssertionResolver) hasValidAwaitedType(t *checker.Type) bool {
	if r == nil || r.typeChecker == nil || t == nil {
		return true
	}
	valid, _ := r.hasValidAwaitedTypeDepth(t, 0, nil)
	return valid
}

func (r *AsyncAssertionResolver) hasValidAwaitedTypeDepth(t *checker.Type, depth int, seen map[*checker.Type]bool) (bool, bool) {
	if r == nil || r.typeChecker == nil || t == nil {
		return true, false
	}
	if r.validAwaitedTypeCache != nil {
		if cached, ok := r.validAwaitedTypeCache[t]; ok {
			return cached, false
		}
	}
	if depth > 8 {
		// Depth cap is context-dependent; mark non-cacheable so shallow
		// intermediate types on the unwinding stack are never poisoned.
		return false, true
	}
	tc := r.typeChecker
	nonCacheable := false
	valid := true
	parts := internalUtils.UnionTypeParts(t)
	for _, part := range parts {
		// Primitives (string/number/bigint/boolean/enum/symbol/void/undefined/null),
		// `any`, `unknown`, and `never` are never unwrapped by `await` and cannot
		// have an invalid callable `then` member.
		if part == nil || part.Flags()&(checker.TypeFlagsPrimitive|checker.TypeFlagsNever|checker.TypeFlagsAny|checker.TypeFlagsUnknown) != 0 {
			continue
		}
		if r.validAwaitedTypeCache != nil {
			if cached, ok := r.validAwaitedTypeCache[part]; ok {
				if !cached {
					valid = false
					break
				}
				continue
			}
		}
		if seen[part] {
			return false, true
		}
		partValid := true
		partNonCacheable := false
		if checker.Checker_getAwaitedType(tc, part) == nil {
			partValid = false
		} else if promised := tc.GetPromisedTypeOfPromise(part); promised != nil {
			if promised == part {
				partValid = false
			} else {
				if seen == nil {
					seen = map[*checker.Type]bool{}
				}
				seen[part] = true
				ok, childNonCacheable := r.hasValidAwaitedTypeDepth(promised, depth+1, seen)
				delete(seen, part)
				partValid = ok
				partNonCacheable = childNonCacheable
			}
		}
		if !partNonCacheable {
			if r.validAwaitedTypeCache == nil {
				r.validAwaitedTypeCache = map[*checker.Type]bool{}
			}
			r.validAwaitedTypeCache[part] = partValid
		} else {
			nonCacheable = true
		}
		if !partValid {
			valid = false
			break
		}
	}
	if !nonCacheable {
		if r.validAwaitedTypeCache == nil {
			r.validAwaitedTypeCache = map[*checker.Type]bool{}
		}
		r.validAwaitedTypeCache[t] = valid
	}
	return valid, nonCacheable
}

// hasGlobalPromiseValueSymbol reports whether a global `Promise` value symbol
// (constructor) exists in the current program. TypeScript's
// `createPromiseReturnType` requires it on all targets when inferring an async
// function with no value return expression (TS2468 / TS2705), whereas explicit
// `: Promise<T>` annotations under `target >= ES2015` and async functions with
// a preserved `return <expr>` only require the global `Promise<T>` type.
func (r *AsyncAssertionResolver) hasGlobalPromiseValueSymbol() bool {
	if r == nil || r.typeChecker == nil {
		return true
	}
	if !r.checkedGlobalPromiseValue {
		r.checkedGlobalPromiseValue = true
		r.hasGlobalPromiseValue = r.typeChecker.GetGlobalSymbol("Promise", ast.SymbolFlagsValue, nil) != nil
	}
	return r.hasGlobalPromiseValue
}

// createGeneratedAsyncReturnType uses TypeScript's `createPromiseType` to build
// the exact `Promise<Awaited<fnRetType>>` return type inferred when a sync
// function returning `fnRetType` is marked `async`.
func (r *AsyncAssertionResolver) createGeneratedAsyncReturnType(fnRetType *checker.Type) *checker.Type {
	if r == nil || r.typeChecker == nil {
		return nil
	}
	// Guard with `getGlobalPromiseType()` before calling `Checker_createPromiseType`,
	// which uses `getGlobalPromiseTypeChecked()` internally.
	globalPromise := r.getGlobalPromiseType()
	if globalPromise == nil {
		return nil
	}
	tc := r.typeChecker
	promised := fnRetType
	if promised == nil {
		promised = tc.GetVoidType()
	} else if !r.hasValidAwaitedType(promised) {
		return nil
	}
	asyncRet := checker.Checker_createPromiseType(tc, promised)
	if asyncRet == nil || asyncRet.ObjectFlags()&checker.ObjectFlagsReference == 0 || asyncRet.Target() != globalPromise {
		return nil
	}
	return asyncRet
}

func isOptionalParamSymbol(sym *ast.Symbol) bool {
	if sym == nil {
		return false
	}
	decl := sym.ValueDeclaration()
	if decl == nil || decl.Kind != ast.KindParameter {
		return false
	}
	p := decl.AsParameterDeclaration()
	return p != nil && (p.QuestionToken != nil || p.Initializer != nil)
}

func callbackParamsCompatibleWithSig(tc *checker.Checker, fnSig *checker.Signature, targetSig *checker.Signature) bool {
	if fnSig == nil || targetSig == nil {
		return false
	}
	if len(fnSig.TypeParameters()) > 0 || len(targetSig.TypeParameters()) > 0 ||
		fnSig.ThisParameter() != nil || targetSig.ThisParameter() != nil ||
		fnSig.HasRestParameter() || targetSig.HasRestParameter() {
		return false
	}
	fnParams := fnSig.Parameters()
	targetParams := targetSig.Parameters()
	if checker.Checker_getMinArgumentCount(tc, fnSig) > len(targetParams) {
		return false
	}
	for i, fnParam := range fnParams {
		fnParamType := tc.GetTypeOfSymbol(fnParam)
		if fnParamType == nil {
			return false
		}
		var targetParamType *checker.Type
		if i < len(targetParams) {
			targetParamType = tc.GetTypeOfSymbol(targetParams[i])
			if isOptionalParamSymbol(targetParams[i]) && !isOptionalParamSymbol(fnParam) &&
				!checker.Checker_isTypeAssignableTo(tc, tc.GetUndefinedType(), fnParamType) {
				return false
			}
		} else {
			targetParamType = tc.GetUndefinedType()
		}
		if targetParamType == nil || !checker.Checker_isTypeAssignableTo(tc, targetParamType, fnParamType) {
			return false
		}
	}
	return true
}

func callableTypeHasIncompatibleExtraMembers(tc *checker.Checker, fnType *checker.Type, t *checker.Type) bool {
	if len(tc.GetSignaturesOfType(t, checker.SignatureKindConstruct)) > 0 ||
		len(checker.Checker_getIndexInfosOfType(tc, t)) > 0 {
		return true
	}
	for _, prop := range tc.GetPropertiesOfType(t) {
		if prop == nil {
			continue
		}
		if prop.Flags()&ast.SymbolFlagsOptional == 0 || (fnType != nil && tc.GetPropertyOfType(fnType, prop.Name()) != nil) {
			return true
		}
	}
	return false
}

func (r *AsyncAssertionResolver) contextualReturnAcceptsAsyncFn(fnRetType *checker.Type, targetRetType *checker.Type) bool {
	if r == nil || r.typeChecker == nil || targetRetType == nil {
		return true
	}
	// Bare `void` accepts `() => Promise<...>` via TypeScript's void-returning
	// callback assignability rule, whereas `undefined` and unions like
	// `void | undefined`, `void | Promise<number>`, or `void | (() => void)`
	// require the generated `Promise<...>` return type to be assignable.
	if targetRetType.Flags() == checker.TypeFlagsVoid {
		return true
	}
	asyncRet := r.createGeneratedAsyncReturnType(fnRetType)
	if asyncRet == nil {
		return false
	}
	return checker.Checker_isTypeAssignableTo(r.typeChecker, asyncRet, targetRetType)
}

func (r *AsyncAssertionResolver) callablePartAcceptsAsyncCallback(
	fnType *checker.Type,
	fnSig *checker.Signature,
	fnRetType *checker.Type,
	part *checker.Type,
	sigs []*checker.Signature,
	checkParams bool,
) bool {
	tc := r.typeChecker
	syncMatches := fnType != nil && checker.Checker_isTypeAssignableTo(tc, fnType, part)
	if checkParams && !syncMatches && callableTypeHasIncompatibleExtraMembers(tc, fnType, part) {
		return false
	}
	for _, sig := range sigs {
		if checkParams && !syncMatches && !callbackParamsCompatibleWithSig(tc, fnSig, sig) {
			return false
		}
		retType := checker.Checker_getReturnTypeOfSignature(tc, sig)
		if !r.contextualReturnAcceptsAsyncFn(fnRetType, retType) {
			return false
		}
	}
	return true
}

func (r *AsyncAssertionResolver) contextualTypeRejectsAsyncCallback(
	fnType *checker.Type,
	fnSig *checker.Signature,
	fnRetType *checker.Type,
	ctxType *checker.Type,
) bool {
	if r == nil || r.typeChecker == nil || ctxType == nil {
		return false
	}
	tc := r.typeChecker
	const permissiveFlags = checker.TypeFlagsAny | checker.TypeFlagsUnknown
	parts := internalUtils.UnionTypeParts(ctxType)
	// When `ctxType` is a union of callback types (e.g.
	// `((v: 'ready') => void | (() => void)) | ((v: string) => void | object)`),
	// check parameter compatibility so an arm `fn` cannot accept (`string` into
	// `'ready'`) cannot rescue an arm whose return type rejects `Promise<void>`.
	checkParams := fnSig != nil && len(parts) > 1
	hasCallSig := false
	for _, part := range parts {
		if part == nil {
			continue
		}
		if part.Flags()&permissiveFlags != 0 {
			return false
		}
		sigs := internalUtils.GetCallSignatures(tc, part)
		if len(sigs) == 0 {
			continue
		}
		hasCallSig = true
		if r.callablePartAcceptsAsyncCallback(fnType, fnSig, fnRetType, part, sigs, checkParams) {
			return false
		}
	}
	return hasCallSig
}

const nonEnumUnitLiteralFlags = checker.TypeFlagsStringLiteral |
	checker.TypeFlagsNumberLiteral |
	checker.TypeFlagsBigIntLiteral |
	checker.TypeFlagsBooleanLiteral |
	checker.TypeFlagsNull |
	checker.TypeFlagsUndefined

func canonicalUnitType(tc *checker.Checker, t *checker.Type) *checker.Type {
	if t == nil {
		return nil
	}
	if t.Flags()&checker.TypeFlagsUndefined != 0 {
		return tc.GetUndefinedType()
	}
	if t.Flags()&checker.TypeFlagsNull != 0 {
		return tc.GetNullType()
	}
	if t.Flags()&checker.TypeFlagsLiteral != 0 {
		if reg := checker.LiteralType_regularType(t.AsLiteralType()); reg != nil {
			return reg
		}
	}
	return t
}

func isNonEnumUnitLiteralPart(t *checker.Type) bool {
	return t != nil && t.Flags()&nonEnumUnitLiteralFlags != 0 && t.Flags()&checker.TypeFlagsEnumLike == 0
}

// paramTypeNeverAcceptsFunction reports whether `t` cannot accept any inline
// arrow/function expression (e.g. primitives, `timeout?: number`, or
// non-callable options interfaces like `TestOptions`). It only inspects
// `fnType`'s apparent property names (invariant across inline functions in the
// same program), so its result is cache-safe per overload summary key.
func paramTypeNeverAcceptsFunction(tc *checker.Checker, fnType *checker.Type, t *checker.Type) bool {
	if t == nil {
		return false
	}
	const callableOrDeferredFlags = checker.TypeFlagsAny | checker.TypeFlagsUnknown |
		checker.TypeFlagsNonPrimitive | checker.TypeFlagsTypeParameter |
		checker.TypeFlagsConditional | checker.TypeFlagsIndexedAccess |
		checker.TypeFlagsSubstitution
	const primitiveNonFunctionFlags = checker.TypeFlagsStringLike | checker.TypeFlagsNumberLike |
		checker.TypeFlagsBigIntLike | checker.TypeFlagsBooleanLike | checker.TypeFlagsESSymbolLike |
		checker.TypeFlagsVoid | checker.TypeFlagsUndefined | checker.TypeFlagsNull | checker.TypeFlagsNever
	parts := internalUtils.UnionTypeParts(t)
	if len(parts) == 0 {
		return false
	}
	for _, part := range parts {
		if part == nil {
			continue
		}
		if part.Flags()&callableOrDeferredFlags != 0 ||
			checker.Checker_couldContainTypeVariables(tc)(part) {
			return false
		}
		if part.Flags()&primitiveNonFunctionFlags != 0 {
			continue
		}
		if tc.IsEmptyAnonymousObjectType(part) ||
			len(internalUtils.GetCallSignatures(tc, part)) > 0 ||
			len(tc.GetSignaturesOfType(part, checker.SignatureKindConstruct)) > 0 ||
			len(checker.Checker_getIndexInfosOfType(tc, part)) > 0 {
			return false
		}
		props := tc.GetPropertiesOfType(part)
		if len(props) == 0 || fnType == nil {
			return false
		}
		hasRequiredMissing := false
		hasAnyShared := false
		for _, prop := range props {
			if prop == nil {
				continue
			}
			existsOnFn := tc.GetPropertyOfType(fnType, prop.Name()) != nil
			if !existsOnFn && prop.Flags()&ast.SymbolFlagsOptional == 0 {
				hasRequiredMissing = true
				break
			}
			if existsOnFn {
				hasAnyShared = true
			}
		}
		// Only apply the weak-type shortcut (`!hasAnyShared`) to plain object
		// types; intersections like `object & { foo?: number }` are not weak
		// types in TypeScript (`relater.go:isWeakType`) and accept functions.
		if hasRequiredMissing || (!hasAnyShared && part.Flags()&checker.TypeFlagsObject != 0) {
			continue
		}
		return false
	}
	return true
}

func minRequiredTypeArgs(sig *checker.Signature) int {
	if sig == nil {
		return 0
	}
	decl := sig.Declaration()
	if decl == nil {
		return 0
	}
	count := 0
	for _, tp := range decl.TypeParameters() {
		if tp != nil && tp.Kind == ast.KindTypeParameter && tp.AsTypeParameterDeclaration().DefaultType == nil {
			count++
		}
	}
	return count
}

func strictParamBit(mask uint64, idx int) bool {
	if idx < 0 || idx >= 64 {
		return true
	}
	return mask&(uint64(1)<<uint(idx)) != 0
}

func (r *AsyncAssertionResolver) overloadSiblingParamsIdentical(
	sig *checker.Signature,
	resolvedSig *checker.Signature,
	argCount int,
	argIdx int,
	strictParamMask uint64,
) bool {
	if argCount <= 1 {
		return true
	}
	if len(sig.TypeParameters()) > 0 || len(resolvedSig.TypeParameters()) > 0 {
		return false
	}
	tc := r.typeChecker
	sigParams := sig.Parameters()
	resParams := resolvedSig.Parameters()
	for j := range argCount {
		if j == argIdx {
			continue
		}
		if j >= len(sigParams) || j >= len(resParams) {
			return false
		}
		if (sig.HasRestParameter() && j == len(sigParams)-1) ||
			(resolvedSig.HasRestParameter() && j == len(resParams)-1) {
			return false
		}
		p1 := tc.GetTypeOfSymbol(sigParams[j])
		p2 := tc.GetTypeOfSymbol(resParams[j])
		if p1 == nil || p2 == nil ||
			isOptionalParamSymbol(sigParams[j]) != isOptionalParamSymbol(resParams[j]) {
			return false
		}
		if strictParamBit(strictParamMask, j) {
			if !r.typesObservablyIdenticalStrictEmit(p1, p2) {
				return false
			}
		} else if !r.typesObservablyIdenticalForAnnotated(p1, p2) {
			return false
		}
	}
	return true
}

func fnHasExplicitThisParam(fn *ast.Node) bool {
	if fn == nil {
		return false
	}
	for _, p := range fn.Parameters() {
		if p == nil || p.Kind != ast.KindParameter {
			continue
		}
		if name := p.Name(); name != nil && name.Kind == ast.KindIdentifier && name.AsIdentifier().Text == "this" {
			return p.Type() != nil
		}
	}
	return false
}

func fnBodyUsesThis(body *ast.Node) bool {
	if body == nil {
		return false
	}
	found := false
	var walk func(n *ast.Node) bool
	walk = func(n *ast.Node) bool {
		if n == nil || found {
			return true
		}
		if n.Kind == ast.KindThisKeyword {
			found = true
			return true
		}
		switch n.Kind {
		case ast.KindFunctionDeclaration, ast.KindFunctionExpression,
			ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor,
			ast.KindConstructor, ast.KindClassDeclaration, ast.KindClassExpression:
			// Non-arrow functions and classes establish their own `this` binding.
			return false
		}
		n.ForEachChild(walk)
		return found
	}
	body.ForEachChild(walk)
	return found
}

func fnBlockHasValueReturn(body *ast.Node) bool {
	if body == nil {
		return false
	}
	found := false
	var walk func(n *ast.Node) bool
	walk = func(n *ast.Node) bool {
		if n == nil || found {
			return true
		}
		if n.Kind == ast.KindReturnStatement {
			if rs := n.AsReturnStatement(); rs != nil && rs.Expression != nil {
				found = true
				return true
			}
			return false
		}
		if ast.IsFunctionLike(n) || n.Kind == ast.KindClassDeclaration || n.Kind == ast.KindClassExpression {
			return false
		}
		n.ForEachChild(walk)
		return found
	}
	body.ForEachChild(walk)
	return found
}

func fnMayObserveContextualParams(fn *ast.Node) bool {
	u := ast.SkipParentheses(fn)
	if u == nil || (u.Kind != ast.KindArrowFunction && u.Kind != ast.KindFunctionExpression) {
		return true
	}
	for _, p := range u.Parameters() {
		if p == nil || p.Type() == nil {
			return true
		}
	}
	return u.Kind == ast.KindFunctionExpression && !fnHasExplicitThisParam(u) && fnBodyUsesThis(u.Body())
}

// argMayObserveContextualType reports whether `arg` can receive an inferred
// contextual type from its overload parameter and leak it into an emitted
// declaration (e.g. `v => { exports.current = v }` or `{ onDone: v => ... }`).
// Pure literals, already-declared identifiers, non-`const` assertions, pure
// data object/array literals, and fully-annotated/zero-arg void callbacks
// return false so benign option literals and unused callbacks stay fixable.
func (r *AsyncAssertionResolver) argMayObserveContextualType(arg *ast.Node, depth int) bool {
	if arg == nil || depth > 8 {
		return true
	}
	u := ast.SkipParentheses(arg)
	if u == nil {
		return true
	}
	if u.Kind == ast.KindAsExpression || u.Kind == ast.KindTypeAssertionExpression {
		if typeNode := u.Type(); typeNode != nil && !ast.IsConstTypeReference(typeNode) {
			return false
		}
		return true
	}
	if u.Kind == ast.KindIdentifier || u.Kind == ast.KindThisKeyword || r.isLiteralSiblingArg(u) {
		return false
	}
	switch u.Kind {
	case ast.KindNonNullExpression:
		return r.argMayObserveContextualType(u.AsNonNullExpression().Expression, depth+1)
	case ast.KindPropertyAccessExpression:
		return r.argMayObserveContextualType(u.AsPropertyAccessExpression().Expression, depth+1)
	case ast.KindElementAccessExpression:
		ea := u.AsElementAccessExpression()
		return r.argMayObserveContextualType(ea.Expression, depth+1) ||
			r.argMayObserveContextualType(ea.ArgumentExpression, depth+1)
	case ast.KindConditionalExpression:
		ce := u.AsConditionalExpression()
		return r.argMayObserveContextualType(ce.WhenTrue, depth+1) ||
			r.argMayObserveContextualType(ce.WhenFalse, depth+1)
	case ast.KindBinaryExpression:
		be := u.AsBinaryExpression()
		if be != nil && be.OperatorToken != nil {
			switch be.OperatorToken.Kind {
			case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken, ast.KindQuestionQuestionToken:
				return r.argMayObserveContextualType(be.Left, depth+1) ||
					r.argMayObserveContextualType(be.Right, depth+1)
			}
		}
		return true
	case ast.KindObjectLiteralExpression:
		ol := u.AsObjectLiteralExpression()
		if ol == nil || ol.Properties == nil {
			return false
		}
		for _, prop := range ol.Properties.Nodes {
			if prop == nil {
				continue
			}
			switch prop.Kind {
			case ast.KindShorthandPropertyAssignment:
				continue
			case ast.KindPropertyAssignment:
				pa := prop.AsPropertyAssignment()
				if pa == nil || pa.Name() == nil || pa.Name().Kind == ast.KindComputedPropertyName {
					return true
				}
				if r.argMayObserveContextualType(pa.Initializer, depth+1) {
					return true
				}
			default:
				return true
			}
		}
		return false
	case ast.KindArrayLiteralExpression:
		al := u.AsArrayLiteralExpression()
		if al == nil || al.Elements == nil {
			return false
		}
		for _, elem := range al.Elements.Nodes {
			if elem == nil || elem.Kind == ast.KindOmittedExpression {
				continue
			}
			if elem.Kind == ast.KindSpreadElement || r.argMayObserveContextualType(elem, depth+1) {
				return true
			}
		}
		return false
	case ast.KindArrowFunction, ast.KindFunctionExpression:
		if fnMayObserveContextualParams(u) {
			return true
		}
		body := u.Body()
		if body == nil {
			return true
		}
		if body.Kind == ast.KindBlock {
			return fnBlockHasValueReturn(body)
		}
		return r.argMayObserveContextualType(body, depth+1)
	}
	return true
}

func (r *AsyncAssertionResolver) strictParamMaskForCall(args []*ast.Node, argIdx int) uint64 {
	var mask uint64
	for j, arg := range args {
		if j >= 64 {
			return ^uint64(0)
		}
		var strict bool
		if j == argIdx {
			strict = fnMayObserveContextualParams(arg)
		} else {
			strict = r.argMayObserveContextualType(arg, 0)
		}
		if strict {
			mask |= uint64(1) << uint(j)
		}
	}
	return mask
}

func (r *AsyncAssertionResolver) isLiteralSiblingArg(arg *ast.Node) bool {
	u := internalUtils.SkipAssertionsAndParens(arg)
	if u == nil {
		return false
	}
	switch u.Kind {
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindNumericLiteral, ast.KindBigIntLiteral,
		ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword:
		return true
	case ast.KindPrefixUnaryExpression:
		op := u.AsPrefixUnaryExpression()
		if op != nil && (op.Operator == ast.KindMinusToken || op.Operator == ast.KindPlusToken) && op.Operand != nil {
			k := op.Operand.Kind
			return k == ast.KindNumericLiteral || k == ast.KindBigIntLiteral
		}
	}
	return r.isUnshadowedGlobalIdent(u, "undefined")
}

func (r *AsyncAssertionResolver) isContextInsensitiveSiblingArg(arg *ast.Node) bool {
	return r.isContextInsensitiveSiblingArgDepth(arg, 0)
}

func (r *AsyncAssertionResolver) isContextInsensitiveSiblingArgDepth(arg *ast.Node, depth int) bool {
	if arg == nil || depth > 8 {
		return false
	}
	u := ast.SkipParentheses(arg)
	if u == nil {
		return false
	}
	if u.Kind == ast.KindAsExpression || u.Kind == ast.KindTypeAssertionExpression {
		if typeNode := u.Type(); typeNode != nil && !ast.IsConstTypeReference(typeNode) {
			return true
		}
	}
	if u.Kind == ast.KindIdentifier || u.Kind == ast.KindThisKeyword || r.isLiteralSiblingArg(u) {
		return true
	}
	switch u.Kind {
	case ast.KindNonNullExpression:
		if nn := u.AsNonNullExpression(); nn != nil {
			return r.isContextInsensitiveSiblingArgDepth(nn.Expression, depth+1)
		}
	case ast.KindPropertyAccessExpression:
		if pa := u.AsPropertyAccessExpression(); pa != nil {
			return r.isContextInsensitiveSiblingArgDepth(pa.Expression, depth+1)
		}
	case ast.KindElementAccessExpression:
		if ea := u.AsElementAccessExpression(); ea != nil {
			return r.isContextInsensitiveSiblingArgDepth(ea.Expression, depth+1) &&
				r.isContextInsensitiveSiblingArgDepth(ea.ArgumentExpression, depth+1)
		}
	}
	return false
}

const maxPerCallOverloadProbe = 16

func (r *AsyncAssertionResolver) resolvedSigStaysSubtypeAfterAsync(
	resolvedSig *checker.Signature,
	args []*ast.Node,
	argIdx int,
	typeArgCount int,
	fnType *checker.Type,
	fnRetType *checker.Type,
) bool {
	if resolvedSig == nil || fnType == nil || resolvedSig.ThisParameter() != nil {
		return false
	}
	if len(resolvedSig.TypeParameters()) > 0 {
		return false
	}
	if target := resolvedSig.Target(); target != nil && len(target.TypeParameters()) > 0 && typeArgCount == 0 {
		return false
	}
	tc := r.typeChecker
	resParams := resolvedSig.Parameters()
	asyncRet := r.createGeneratedAsyncReturnType(fnRetType)
	for j, arg := range args {
		if arg == nil || j >= len(resParams) || (resolvedSig.HasRestParameter() && j == len(resParams)-1) {
			return false
		}
		resParamType := tc.GetTypeOfSymbol(resParams[j])
		if resParamType == nil {
			return false
		}
		if j != argIdx {
			argType := tc.GetTypeAtLocation(arg)
			if argType == nil || !checker.Checker_isTypeSubtypeOf(tc, argType, resParamType) {
				return false
			}
			continue
		}
		cbSubtype := false
		for _, part := range internalUtils.UnionTypeParts(resParamType) {
			if part == nil {
				continue
			}
			if part.Flags()&(checker.TypeFlagsAny|checker.TypeFlagsUnknown) != 0 {
				cbSubtype = true
				break
			}
			if !checker.Checker_isTypeSubtypeOf(tc, fnType, part) {
				continue
			}
			sigs := internalUtils.GetCallSignatures(tc, part)
			allRetSubtype := true
			for _, sig := range sigs {
				retType := checker.Checker_getReturnTypeOfSignature(tc, sig)
				if retType == nil || retType.Flags()&(checker.TypeFlagsVoid|checker.TypeFlagsAny) != 0 {
					continue
				}
				if asyncRet == nil || !checker.Checker_isTypeSubtypeOf(tc, asyncRet, retType) {
					allRetSubtype = false
					break
				}
			}
			if allRetSubtype {
				cbSubtype = true
				break
			}
		}
		if !cbSubtype {
			return false
		}
	}
	return true
}

func hasImplicitIndexSignature(tc *checker.Checker, t *checker.Type) bool {
	if t == nil {
		return false
	}
	if t.Flags()&checker.TypeFlagsIntersection != 0 {
		parts := t.Types()
		if len(parts) == 0 {
			return false
		}
		for _, part := range parts {
			if !hasImplicitIndexSignature(tc, part) {
				return false
			}
		}
		return true
	}
	if sym := t.Symbol(); sym != nil &&
		sym.Flags()&(ast.SymbolFlagsObjectLiteral|ast.SymbolFlagsTypeLiteral|ast.SymbolFlagsEnum|ast.SymbolFlagsValueModule) != 0 &&
		sym.Flags()&ast.SymbolFlagsClass == 0 &&
		len(internalUtils.GetCallSignatures(tc, t)) == 0 &&
		len(tc.GetSignaturesOfType(t, checker.SignatureKindConstruct)) == 0 {
		return true
	}
	return t.ObjectFlags()&(checker.ObjectFlagsJSLiteral|checker.ObjectFlagsObjectRestType) != 0
}

func signatureAccessibility(sig *checker.Signature) ast.ModifierFlags {
	if sig == nil || sig.Declaration() == nil {
		return 0
	}
	return sig.Declaration().ModifierFlags() & ast.ModifierFlagsNonPublicAccessibilityModifier
}

func signatureIsMethodLike(sig *checker.Signature) bool {
	if sig == nil || sig.Declaration() == nil {
		return false
	}
	switch sig.Declaration().Kind {
	case ast.KindMethodDeclaration, ast.KindMethodSignature, ast.KindConstructor:
		return true
	}
	return false
}

func isConcreteMappedType(tc *checker.Checker, t *checker.Type) bool {
	if t == nil || t.ObjectFlags()&checker.ObjectFlagsMapped == 0 {
		return false
	}
	constraint := checker.Checker_getConstraintTypeFromMappedType(tc, t)
	if constraint == nil || checker.Checker_couldContainTypeVariables(tc)(constraint) {
		return false
	}
	if nameType := checker.Checker_getNameTypeFromMappedType(tc, t); nameType != nil &&
		checker.Checker_couldContainTypeVariables(tc)(nameType) {
		return false
	}
	return true
}

func isGenericTypeAlias(tc *checker.Checker, alias *checker.TypeAlias) bool {
	if alias == nil || alias.Symbol() == nil {
		return false
	}
	return len(alias.TypeArguments()) > 0 ||
		len(tc.GetLocalTypeParametersOfClassOrInterfaceOrTypeAlias(alias.Symbol())) > 0
}

type observableTypeComparator struct {
	tc            *checker.Checker
	resolver      *AsyncAssertionResolver
	checkInternal bool
	active        map[[2]*checker.Type]struct{}
	steps         int
}

func (c *observableTypeComparator) declHasInternalAnnotation(decl *ast.Node) bool {
	if decl == nil {
		return false
	}
	if c.resolver != nil {
		return c.resolver.cachedDeclHasInternalAnnotation(decl)
	}
	return declHasInternalAnnotation(decl)
}

func (c *observableTypeComparator) memberDeclIsDeprecated(decl *ast.Node) bool {
	if decl == nil {
		return false
	}
	if c.resolver != nil {
		return c.resolver.cachedMemberDeclIsDeprecated(decl)
	}
	return memberDeclIsDeprecated(decl)
}

func (c *observableTypeComparator) symbolHasInternalAnnotation(sym *ast.Symbol) bool {
	if sym == nil {
		return false
	}
	if c.resolver != nil {
		return c.resolver.cachedSymbolHasInternalAnnotation(sym)
	}
	for _, decl := range sym.Declarations() {
		if declHasInternalAnnotation(decl) {
			return true
		}
	}
	return sym.ValueDeclaration() != nil && declHasInternalAnnotation(sym.ValueDeclaration())
}

func (c *observableTypeComparator) memberSymbolIsDeprecated(sym *ast.Symbol) bool {
	if sym == nil {
		return false
	}
	if c.resolver != nil {
		return c.resolver.cachedMemberSymbolIsDeprecated(sym)
	}
	for _, decl := range sym.Declarations() {
		if decl != nil && decl.Kind != ast.KindBindingElement && memberDeclIsDeprecated(decl) {
			return true
		}
	}
	return sym.ValueDeclaration() != nil &&
		sym.ValueDeclaration().Kind != ast.KindBindingElement &&
		memberDeclIsDeprecated(sym.ValueDeclaration())
}

// isPureInlineTypeMember reports whether `decl` is a structural member or
// signature inside an anonymous inline type expression (not owned by a named
// `TypeAliasDeclaration`, `InterfaceDeclaration`, `ClassDeclaration`, or
// `ClassExpression`). tsgo's `NodeBuilder` always synthesizes such members
// structurally without referencing them by name, so `stripInternal` never
// strips them differently across two identical inline overloads.
func isPureInlineTypeMember(decl *ast.Node) bool {
	if decl == nil {
		return false
	}
	switch decl.Kind {
	case ast.KindPropertySignature, ast.KindMethodSignature,
		ast.KindIndexSignature, ast.KindCallSignature, ast.KindConstructSignature,
		ast.KindFunctionType, ast.KindConstructorType, ast.KindTypeLiteral:
	default:
		return false
	}
	for cur := decl.Parent; cur != nil; cur = cur.Parent {
		switch cur.Kind {
		case ast.KindTypeAliasDeclaration, ast.KindInterfaceDeclaration,
			ast.KindClassDeclaration, ast.KindClassExpression:
			return false
		case ast.KindFunctionDeclaration, ast.KindFunctionExpression,
			ast.KindArrowFunction, ast.KindMethodDeclaration,
			ast.KindVariableDeclaration, ast.KindSourceFile, ast.KindModuleBlock:
			return true
		}
	}
	return false
}

func symbolIsPureInlineTypeMember(sym *ast.Symbol) bool {
	if sym == nil || len(sym.Declarations()) == 0 {
		return false
	}
	for _, d := range sym.Declarations() {
		if !isPureInlineTypeMember(d) {
			return false
		}
	}
	return sym.ValueDeclaration() == nil || isPureInlineTypeMember(sym.ValueDeclaration())
}

// symbolsInternalEmitCompatible reports whether switching emitted declaration
// references from `symA` to `symB` is safe under `stripInternal: true`. Two
// distinct named symbols where either carries `@internal` are incompatible even
// when both are `@internal`, because a downstream consumer may synthesize one
// inline while referencing the other by name (where `stripInternal` drops the
// declaration or member). Pure inline anonymous type members are always
// synthesized structurally and only need matching `@internal` status.
func (c *observableTypeComparator) symbolsInternalEmitCompatible(symA *ast.Symbol, symB *ast.Symbol) bool {
	if symA == symB {
		return true
	}
	if symbolIsPureInlineTypeMember(symA) && symbolIsPureInlineTypeMember(symB) {
		return c.symbolHasInternalAnnotation(symA) == c.symbolHasInternalAnnotation(symB)
	}
	return !c.symbolHasInternalAnnotation(symA) && !c.symbolHasInternalAnnotation(symB)
}

func (c *observableTypeComparator) declsInternalEmitCompatible(declA *ast.Node, declB *ast.Node) bool {
	if declA == declB {
		return true
	}
	if isPureInlineTypeMember(declA) && isPureInlineTypeMember(declB) {
		return c.declHasInternalAnnotation(declA) == c.declHasInternalAnnotation(declB)
	}
	return !c.declHasInternalAnnotation(declA) && !c.declHasInternalAnnotation(declB)
}

func nominalObjectSymbol(t *checker.Type) *ast.Symbol {
	if t == nil {
		return nil
	}
	sym := t.Symbol()
	if sym == nil {
		return nil
	}
	if sym.Flags()&(ast.SymbolFlagsClass|ast.SymbolFlagsInterface|ast.SymbolFlagsModule|ast.SymbolFlagsEnum) != 0 {
		return sym
	}
	return nil
}

func (c *observableTypeComparator) equalTypes(a *checker.Type, b *checker.Type) bool {
	if a == b {
		return a != nil
	}
	if a == nil || b == nil || !checker.Checker_isTypeIdenticalTo(c.tc, a, b) {
		return false
	}
	pair := [2]*checker.Type{a, b}
	if _, seen := c.active[pair]; seen {
		return true
	}
	c.steps++
	if c.steps > 256 {
		return false
	}
	if c.active == nil {
		c.active = map[[2]*checker.Type]struct{}{}
	}
	c.active[pair] = struct{}{}
	defer delete(c.active, pair)

	// Generic type aliases carry observable phantom type arguments everywhere
	// (e.g. `type Box<T> = { id: number }` lets callers recover `T`). Non-generic
	// alias identity in emitted `.d.ts` files is checked by tsgo's `NodeBuilder`
	// in `typesHaveIdenticalDeclarationEmit`; when `checkInternal` is enabled,
	// any distinct `@internal` alias is rejected so emitted declarations and
	// contextual parameters cannot leak a stripped alias.
	aliasA := a.Alias()
	aliasB := b.Alias()
	if c.checkInternal {
		var aliasSymA, aliasSymB *ast.Symbol
		if aliasA != nil {
			aliasSymA = aliasA.Symbol()
		}
		if aliasB != nil {
			aliasSymB = aliasB.Symbol()
		}
		if !c.symbolsInternalEmitCompatible(aliasSymA, aliasSymB) {
			return false
		}
	}
	genA := isGenericTypeAlias(c.tc, aliasA)
	genB := isGenericTypeAlias(c.tc, aliasB)
	if genA != genB {
		return false
	}
	if genA {
		if aliasA.Symbol() != aliasB.Symbol() {
			return false
		}
		argsA := aliasA.TypeArguments()
		argsB := aliasB.TypeArguments()
		if len(argsA) != len(argsB) {
			return false
		}
		for i := range argsA {
			if !c.equalTypes(argsA[i], argsB[i]) {
				return false
			}
		}
	}

	if (a.Flags()|b.Flags())&checker.TypeFlagsInstantiable != 0 {
		return false
	}

	unionA := a.Flags()&checker.TypeFlagsUnion != 0
	unionB := b.Flags()&checker.TypeFlagsUnion != 0
	if unionA != unionB {
		return false
	}
	if unionA {
		return c.equalSetsUnordered(a.Types(), b.Types())
	}

	interA := a.Flags()&checker.TypeFlagsIntersection != 0
	interB := b.Flags()&checker.TypeFlagsIntersection != 0
	if interA != interB {
		return false
	}
	if interA {
		if c.equalSlicesOrdered(a.Types(), b.Types()) {
			return true
		}
		// Intersection order is observable whenever the intersection itself or
		// any merged property/index signature carries call or construct
		// signatures (`(A & B)()` resolves `A`'s signatures before `B`'s, and
		// `ReturnType` inspects the last signature). Pure data intersections
		// like `Data & Info` and `Info & Data` are commutative.
		if len(internalUtils.GetCallSignatures(c.tc, a)) > 0 ||
			len(internalUtils.GetCallSignatures(c.tc, b)) > 0 ||
			len(c.tc.GetSignaturesOfType(a, checker.SignatureKindConstruct)) > 0 ||
			len(c.tc.GetSignaturesOfType(b, checker.SignatureKindConstruct)) > 0 {
			return false
		}
		if !c.equalSetsUnordered(a.Types(), b.Types()) {
			return false
		}
		return c.equalObjectPropertiesAndIndexInfos(a, b)
	}

	// Generic type references (interfaces, classes, tuples, Promise, Array) also
	// carry observable type arguments (e.g. `interface Ticket<T> { id: number }`
	// or `interface Task<Tag> extends PromiseLike<number> {}`).
	refA := a.ObjectFlags()&checker.ObjectFlagsReference != 0
	refB := b.ObjectFlags()&checker.ObjectFlagsReference != 0
	if refA != refB {
		return false
	}
	if refA {
		if a.Target() != b.Target() && (!checker.IsTupleType(a) || !checker.IsTupleType(b)) {
			return false
		}
		argsA := c.tc.GetTypeArguments(a)
		argsB := c.tc.GetTypeArguments(b)
		if len(argsA) != len(argsB) {
			return false
		}
		for i := range argsA {
			if !c.equalTypes(argsA[i], argsB[i]) {
				return false
			}
		}
		return true
	}

	objA := a.Flags()&checker.TypeFlagsObject != 0
	objB := b.Flags()&checker.TypeFlagsObject != 0
	if objA != objB {
		return false
	}
	if objA {
		if (a.ObjectFlags()|b.ObjectFlags())&checker.ObjectFlagsReverseMapped != 0 {
			return false
		}
		mappedA := a.ObjectFlags()&checker.ObjectFlagsMapped != 0
		mappedB := b.ObjectFlags()&checker.ObjectFlagsMapped != 0
		if mappedA || mappedB {
			if !mappedA || !mappedB || !isConcreteMappedType(c.tc, a) || !isConcreteMappedType(c.tc, b) {
				return false
			}
			if c.memberSymbolIsDeprecated(a.Symbol()) != c.memberSymbolIsDeprecated(b.Symbol()) {
				return false
			}
		}
		// Distinct nominal object symbols (classes, interfaces, class constructors,
		// module/namespace objects such as `typeof import(...)` or `typeof AsyncAPI`,
		// and enums) carry distinct nominal identity and metadata.
		if nominalObjectSymbol(a) != nominalObjectSymbol(b) {
			return false
		}
		if c.checkInternal && !c.symbolsInternalEmitCompatible(a.Symbol(), b.Symbol()) {
			return false
		}
		classOrIfaceA := a.ObjectFlags()&checker.ObjectFlagsClassOrInterface != 0
		classOrIfaceB := b.ObjectFlags()&checker.ObjectFlagsClassOrInterface != 0
		if classOrIfaceA != classOrIfaceB {
			return false
		}
		if hasImplicitIndexSignature(c.tc, a) != hasImplicitIndexSignature(c.tc, b) {
			return false
		}
		if classOrIfaceA {
			if !c.equalSlicesOrdered(checker.Checker_getBaseTypes(c.tc, a), checker.Checker_getBaseTypes(c.tc, b)) {
				return false
			}
		}
		if !c.equalObjectPropertiesAndIndexInfos(a, b) {
			return false
		}
		if !c.equalSignatures(internalUtils.GetCallSignatures(c.tc, a), internalUtils.GetCallSignatures(c.tc, b)) {
			return false
		}
		if !c.equalSignatures(c.tc.GetSignaturesOfType(a, checker.SignatureKindConstruct), c.tc.GetSignaturesOfType(b, checker.SignatureKindConstruct)) {
			return false
		}
	}
	return true
}

func (c *observableTypeComparator) equalObjectPropertiesAndIndexInfos(a *checker.Type, b *checker.Type) bool {
	propsA := c.tc.GetPropertiesOfType(a)
	propsB := c.tc.GetPropertiesOfType(b)
	if len(propsA) != len(propsB) || len(propsA) > 64 {
		return false
	}
	for _, propA := range propsA {
		if propA == nil {
			continue
		}
		propB := c.tc.GetPropertyOfType(b, propA.Name())
		if propB == nil || (propA.Flags()&ast.SymbolFlagsOptional != 0) != (propB.Flags()&ast.SymbolFlagsOptional != 0) {
			return false
		}
		readA := c.tc.GetTypeOfSymbol(propA)
		readB := c.tc.GetTypeOfSymbol(propB)
		if !c.equalTypes(readA, readB) {
			return false
		}
		if propA != propB {
			if c.tc.IsReadonlySymbol(propA) != c.tc.IsReadonlySymbol(propB) ||
				(c.checkInternal && !c.symbolsInternalEmitCompatible(propA, propB)) ||
				c.memberSymbolIsDeprecated(propA) != c.memberSymbolIsDeprecated(propB) {
				return false
			}
			writeA := checker.Checker_getWriteTypeOfSymbol(c.tc, propA)
			writeB := checker.Checker_getWriteTypeOfSymbol(c.tc, propB)
			if (writeA != readA || writeB != readB) && !c.equalTypes(writeA, writeB) {
				return false
			}
		}
	}
	idxA := checker.Checker_getIndexInfosOfType(c.tc, a)
	idxB := checker.Checker_getIndexInfosOfType(c.tc, b)
	if len(idxA) != len(idxB) {
		return false
	}
	if len(idxA) > 0 {
		if len(idxA) > 16 {
			for i, ia := range idxA {
				ib := idxB[i]
				if ia == nil || ib == nil || ia.IsReadonly() != ib.IsReadonly() ||
					(c.checkInternal && !c.declsInternalEmitCompatible(ia.Declaration(), ib.Declaration())) ||
					c.memberDeclIsDeprecated(ia.Declaration()) != c.memberDeclIsDeprecated(ib.Declaration()) ||
					!c.equalTypes(ia.KeyType(), ib.KeyType()) || !c.equalTypes(ia.ValueType(), ib.ValueType()) {
					return false
				}
			}
			return true
		}
		used := make([]bool, len(idxB))
		matchIdx := make([]int, len(idxA))
		for i, ia := range idxA {
			matched := false
			for j, ib := range idxB {
				if used[j] || ia == nil || ib == nil || ia.IsReadonly() != ib.IsReadonly() ||
					(c.checkInternal && !c.declsInternalEmitCompatible(ia.Declaration(), ib.Declaration())) ||
					c.memberDeclIsDeprecated(ia.Declaration()) != c.memberDeclIsDeprecated(ib.Declaration()) {
					continue
				}
				if c.equalTypes(ia.KeyType(), ib.KeyType()) && c.equalTypes(ia.ValueType(), ib.ValueType()) {
					used[j] = true
					matchIdx[i] = j
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		}
		// In TypeScript / tsgo (`findApplicableIndexInfo` + `resolveIntersectionTypeMembers`),
		// only the plain `string` index signature is segregated from `applicableInfos`;
		// any two non-`string` index signatures (`number`, `symbol`, template literals)
		// preserve their declaration order across downstream intersections (`T & C`), so
		// require their relative order to match whenever the type can be observed.
		for i := range idxA {
			for j := i + 1; j < len(idxA); j++ {
				if matchIdx[i] < matchIdx[j] {
					continue
				}
				if !indexKeyTypesMayOverlap(idxA[i].KeyType(), idxA[j].KeyType()) {
					continue
				}
				return false
			}
		}
	}
	return true
}

func indexKeyTypesMayOverlap(k1 *checker.Type, k2 *checker.Type) bool {
	if k1 == nil || k2 == nil {
		return true
	}
	s1 := k1.Flags()&checker.TypeFlagsString != 0
	s2 := k2.Flags()&checker.TypeFlagsString != 0
	return s1 == s2
}

func (c *observableTypeComparator) equalSetsUnordered(aList []*checker.Type, bList []*checker.Type) bool {
	if len(aList) == 0 || len(bList) == 0 {
		return len(aList) == len(bList)
	}
	if len(aList) == len(bList) {
		allAligned := true
		for i := range aList {
			if !c.equalTypes(aList[i], bList[i]) {
				allAligned = false
				break
			}
		}
		if allAligned {
			return true
		}
	}
	if len(aList) > 16 || len(bList) > 16 {
		return false
	}
	bMatched := make([]bool, len(bList))
	for _, aItem := range aList {
		found := false
		for j, bItem := range bList {
			if c.equalTypes(aItem, bItem) {
				bMatched[j] = true
				found = true
			}
		}
		if !found {
			return false
		}
	}
	for _, ok := range bMatched {
		if !ok {
			return false
		}
	}
	return true
}

func (c *observableTypeComparator) equalSlicesOrdered(aList []*checker.Type, bList []*checker.Type) bool {
	if len(aList) != len(bList) {
		return false
	}
	for i := range aList {
		if !c.equalTypes(aList[i], bList[i]) {
			return false
		}
	}
	return true
}

func (c *observableTypeComparator) equalSignatures(sigsA []*checker.Signature, sigsB []*checker.Signature) bool {
	if len(sigsA) != len(sigsB) {
		return false
	}
	for i := range sigsA {
		sa := sigsA[i]
		sb := sigsB[i]
		if sa == sb {
			continue
		}
		if sa == nil || sb == nil || len(sa.TypeParameters()) > 0 || len(sb.TypeParameters()) > 0 {
			return false
		}
		accA := signatureAccessibility(sa)
		accB := signatureAccessibility(sb)
		if (sa.Flags()&checker.SignatureFlagsAbstract) != (sb.Flags()&checker.SignatureFlagsAbstract) ||
			accA != accB || (accA != 0 && sa.Declaration() != sb.Declaration()) ||
			signatureIsMethodLike(sa) != signatureIsMethodLike(sb) ||
			c.memberDeclIsDeprecated(sa.Declaration()) != c.memberDeclIsDeprecated(sb.Declaration()) ||
			(c.checkInternal && !c.declsInternalEmitCompatible(sa.Declaration(), sb.Declaration())) {
			return false
		}
		if c.tc.GetTypePredicateOfSignature(sa) != nil || c.tc.GetTypePredicateOfSignature(sb) != nil {
			return false
		}
		thisA := sa.ThisParameter()
		thisB := sb.ThisParameter()
		if (thisA != nil) != (thisB != nil) {
			return false
		}
		if thisA != nil && !c.equalTypes(c.tc.GetTypeOfSymbol(thisA), c.tc.GetTypeOfSymbol(thisB)) {
			return false
		}
		if sa.HasRestParameter() != sb.HasRestParameter() ||
			checker.Checker_getMinArgumentCount(c.tc, sa) != checker.Checker_getMinArgumentCount(c.tc, sb) {
			return false
		}
		paramsA := sa.Parameters()
		paramsB := sb.Parameters()
		if len(paramsA) != len(paramsB) {
			return false
		}
		for k := range paramsA {
			if isOptionalParamSymbol(paramsA[k]) != isOptionalParamSymbol(paramsB[k]) {
				return false
			}
			if !c.equalTypes(c.tc.GetTypeOfSymbol(paramsA[k]), c.tc.GetTypeOfSymbol(paramsB[k])) {
				return false
			}
		}
		if !c.equalTypes(checker.Checker_getReturnTypeOfSignature(c.tc, sa), checker.Checker_getReturnTypeOfSignature(c.tc, sb)) {
			return false
		}
	}
	return true
}

const declarationEmitNodeBuilderFlags = nodebuilder.FlagsWriteClassExpressionAsTypeLiteral |
	nodebuilder.FlagsUseTypeOfFunction |
	nodebuilder.FlagsUseStructuralFallback |
	nodebuilder.FlagsAllowEmptyTuple |
	nodebuilder.FlagsGenerateNamesForShadowedTypeParams |
	nodebuilder.FlagsNoTruncation

type declarationEmitTracker struct {
	resolver *AsyncAssertionResolver
	tc       *checker.Checker
	symbols  []*ast.Symbol
	hadError bool
}

var _ nodebuilder.SymbolTracker = (*declarationEmitTracker)(nil)

func (r *AsyncAssertionResolver) cachedIsSymbolEmitAccessible(
	symbol *ast.Symbol,
	enclosingDeclaration *ast.Node,
	meaning ast.SymbolFlags,
) bool {
	if symbol == nil || r == nil || r.typeChecker == nil {
		return true
	}
	key := emitSymbolAccessKey{sym: symbol, scopeNode: enclosingDeclaration, meaning: meaning}
	if r.emitSymbolAccessCache != nil {
		if cached, ok := r.emitSymbolAccessCache[key]; ok {
			return cached
		}
	}
	res := r.typeChecker.IsSymbolAccessible(symbol, enclosingDeclaration, meaning, false /*shouldComputeAliasesToMakeVisible*/)
	accessible := res.Accessibility == printer.SymbolAccessibilityAccessible ||
		res.Accessibility == printer.SymbolAccessibilityNotResolved
	if r.emitSymbolAccessCache == nil {
		r.emitSymbolAccessCache = map[emitSymbolAccessKey]bool{}
	}
	r.emitSymbolAccessCache[key] = accessible
	return accessible
}

func (t *declarationEmitTracker) TrackSymbol(symbol *ast.Symbol, enclosingDeclaration *ast.Node, meaning ast.SymbolFlags) bool {
	if symbol == nil || symbol.Flags()&ast.SymbolFlagsTypeParameter != 0 {
		return false
	}
	t.symbols = append(t.symbols, symbol)
	if t.resolver != nil {
		if !t.resolver.cachedIsSymbolEmitAccessible(symbol, enclosingDeclaration, meaning) {
			t.hadError = true
			return true
		}
		return false
	}
	if t.tc != nil {
		res := t.tc.IsSymbolAccessible(symbol, enclosingDeclaration, meaning, false /*shouldComputeAliasesToMakeVisible*/)
		if res.Accessibility != printer.SymbolAccessibilityAccessible &&
			res.Accessibility != printer.SymbolAccessibilityNotResolved {
			t.hadError = true
			return true
		}
	}
	return false
}

func (t *declarationEmitTracker) ReportInaccessibleThisError()                { t.hadError = true }
func (t *declarationEmitTracker) ReportPrivateInBaseOfClassExpression(string) { t.hadError = true }
func (t *declarationEmitTracker) ReportInaccessibleUniqueSymbolError()        { t.hadError = true }
func (t *declarationEmitTracker) ReportCyclicStructureError()                 { t.hadError = true }
func (t *declarationEmitTracker) ReportLikelyUnsafeImportRequiredError(string, string) {
	t.hadError = true
}
func (t *declarationEmitTracker) ReportTruncationError() { t.hadError = true }

// cspell:disable-next-line
func (t *declarationEmitTracker) ReportNonlocalAugmentation(*ast.SourceFile, *ast.Symbol, *ast.Symbol) {
	t.hadError = true
}
func (t *declarationEmitTracker) ReportNonSerializableProperty(string) { t.hadError = true }
func (t *declarationEmitTracker) ReportInferenceFallback(*ast.Node)    { t.hadError = true }
func (t *declarationEmitTracker) PushErrorFallbackNode(*ast.Node)      {}
func (t *declarationEmitTracker) PopErrorFallbackNode()                {}

func (fp emittedTypeFingerprint) equal(other emittedTypeFingerprint) bool {
	return fp.hadError == other.hadError &&
		fp.text == other.text &&
		slices.Equal(fp.symbols, other.symbols)
}

func stmtsContainIdentifierNamespace(stmts []*ast.Node) bool {
	for _, stmt := range stmts {
		if stmt == nil || stmt.Kind != ast.KindModuleDeclaration {
			continue
		}
		cur := stmt
		for cur != nil && cur.Kind == ast.KindModuleDeclaration {
			if !ast.IsGlobalScopeAugmentation(cur) {
				if name := cur.Name(); name != nil && name.Kind == ast.KindIdentifier {
					return true
				}
			}
			mod := cur.AsModuleDeclaration()
			if mod == nil || mod.Body == nil {
				break
			}
			if mod.Body.Kind == ast.KindModuleDeclaration {
				cur = mod.Body
				continue
			}
			if mod.Body.Kind == ast.KindModuleBlock {
				if mb := mod.Body.AsModuleBlock(); mb != nil && mb.Statements != nil &&
					stmtsContainIdentifierNamespace(mb.Statements.Nodes) {
					return true
				}
			}
			break
		}
	}
	return false
}

func (r *AsyncAssertionResolver) fileHasSameFileNamespace() bool {
	if r == nil || r.sourceFile == nil {
		return false
	}
	if !r.checkedFileHasSameFileNamespace {
		r.checkedFileHasSameFileNamespace = true
		if r.sourceFile.Statements != nil {
			r.fileHasSameFileNS = stmtsContainIdentifierNamespace(r.sourceFile.Statements.Nodes)
		}
	}
	return r.fileHasSameFileNS
}

func sameFileDeclaringNamespaceOfDecl(decl *ast.Node, sf *ast.SourceFile) *ast.Node {
	if decl == nil || sf == nil || ast.GetSourceFileOfNode(decl) != sf {
		return nil
	}
	for cur := decl.Parent; cur != nil; cur = cur.Parent {
		if cur.Kind == ast.KindModuleDeclaration {
			if ast.IsGlobalScopeAugmentation(cur) {
				return nil
			}
			if name := cur.Name(); name != nil && name.Kind == ast.KindIdentifier {
				return cur
			}
			return nil
		}
	}
	return nil
}

const maxSameFileNamespaceScopes = 8

func (r *AsyncAssertionResolver) symbolSameFileNamespaces(sym *ast.Symbol) cachedSameFileNamespaces {
	if sym == nil || r == nil || r.sourceFile == nil {
		return cachedSameFileNamespaces{ok: true}
	}
	if r.symbolSameFileNamespacesCache != nil {
		if cached, ok := r.symbolSameFileNamespacesCache[sym]; ok {
			return cached
		}
	}
	var scopes []*ast.Node
	ok := true
	add := func(decl *ast.Node) bool {
		ns := sameFileDeclaringNamespaceOfDecl(decl, r.sourceFile)
		if ns == nil || slices.Contains(scopes, ns) {
			return true
		}
		if len(scopes) >= maxSameFileNamespaceScopes {
			ok = false
			return false
		}
		scopes = append(scopes, ns)
		return true
	}
	for _, decl := range sym.Declarations() {
		if !add(decl) {
			break
		}
	}
	if ok {
		add(sym.ValueDeclaration())
	}
	res := cachedSameFileNamespaces{scopes: scopes, ok: ok}
	if !ok {
		res.scopes = nil
	}
	if r.symbolSameFileNamespacesCache == nil {
		r.symbolSameFileNamespacesCache = map[*ast.Symbol]cachedSameFileNamespaces{}
	}
	r.symbolSameFileNamespacesCache[sym] = res
	return res
}

func appendNamespaceScopesLimited(src []*ast.Node, dst *[]*ast.Node) bool {
	for _, ns := range src {
		if ns == nil || slices.Contains(*dst, ns) {
			continue
		}
		if len(*dst) >= maxSameFileNamespaceScopes {
			return false
		}
		*dst = append(*dst, ns)
	}
	return true
}

const sameFileNamespaceSkipFlags = checker.TypeFlagsStringOrNumberLiteral |
	checker.TypeFlagsBigIntLiteral |
	checker.TypeFlagsBooleanLike |
	checker.TypeFlagsString |
	checker.TypeFlagsNumber |
	checker.TypeFlagsBigInt |
	checker.TypeFlagsVoid |
	checker.TypeFlagsUndefined |
	checker.TypeFlagsNull |
	checker.TypeFlagsNever |
	checker.TypeFlagsAny |
	checker.TypeFlagsUnknown |
	checker.TypeFlagsESSymbol

const maxSameFileNamespaceSteps = 256

type sameFileNSTarjanEntry struct {
	t               *checker.Type
	scopes          []*ast.Node
	entrySteps      int
	unionFirstNS    int
	unionLastNS     int
	unionNonSkipped int
	unionScanned    int
	ok              bool
}

var rawUnionMemberReadCounter atomic.Pointer[atomic.Int64]

// WithRawUnionMemberReadCounterForTest attaches a counter for raw
// union/intersection member reads during same-file namespace traversal and
// returns a reader plus cleanup function. Intended for deterministic tests only.
func WithRawUnionMemberReadCounterForTest() (reads func() int64, cleanup func()) {
	var counter atomic.Int64
	prev := rawUnionMemberReadCounter.Swap(&counter)
	return counter.Load, func() {
		rawUnionMemberReadCounter.Store(prev)
	}
}

type sameFileNSTarjanState struct {
	resolver         *AsyncAssertionResolver
	nextIndex        int
	steps            int
	preLimitStackLen int
	aborted          bool
	index            map[*checker.Type]int
	lowLink          map[*checker.Type]int
	onStack          map[*checker.Type]bool
	stack            []sameFileNSTarjanEntry
}

func (s *sameFileNSTarjanState) reset(r *AsyncAssertionResolver) {
	s.resolver = r
	s.nextIndex = 0
	s.steps = 0
	s.preLimitStackLen = 0
	s.aborted = false
	clear(s.index)
	clear(s.lowLink)
	clear(s.onStack)
	s.stack = s.stack[:0]
}

// unionNonSkippedCursor lazily remembers how much of a union/intersection's
// `t.Types()` slice was already scanned when an enclosing Tarjan DFS aborted
// before the union completed or exceeded its own step budget.
//
// Only unions that actually skipped primitive/literal arms record a cursor;
// unions whose scanned members are all non-skipped need no filter. No member
// slice is scanned or copied during abort cleanup: on a subsequent visit,
// contiguous non-skipped spans zero-copy alias `raw[firstNS:lastNS+1:lastNS+1]`,
// and only non-contiguous spans allocate a filtered slice.
type unionNonSkippedCursor struct {
	parts   []*checker.Type
	firstNS int
	lastNS  int
	nonSkip int
	scanned int
	built   bool
}

// visit runs Tarjan's SCC DFS from `t` to collect all same-file declaring
// `ModuleDeclaration` scopes reachable from `t` in O(V + E), caching the exact
// result for every member of each completed SCC (including recursive unions and
// cyclic diamonds) in `resolver.typeSameFileNamespacesCache`. When `steps`
// exceeds `maxSameFileNamespaceSteps` while pre-limit ancestors remain active
// on the stack, the DFS continues only until the deepest pre-limit ancestor
// exceeds its own `maxSameFileNamespaceSteps` budget (or completes its SCC),
// and each active node stops exploring additional siblings as soon as its own
// subtree exceeds `maxSameFileNamespaceSteps`.
func (s *sameFileNSTarjanState) visit(t *checker.Type) {
	if s.aborted || t == nil {
		return
	}
	// Primitive and unit-literal types (including members of wide unions such
	// as `keyof HTMLElementEventMap`) cannot carry declaring namespaces.
	if t.Flags()&sameFileNamespaceSkipFlags != 0 && t.Alias() == nil {
		return
	}
	r := s.resolver
	if r.typeSameFileNamespacesCache != nil {
		if _, cached := r.typeSameFileNamespacesCache[t]; cached {
			return
		}
	}
	if _, visited := s.index[t]; visited {
		return
	}
	s.steps++
	if s.steps > maxSameFileNamespaceSteps {
		if s.preLimitStackLen <= 1 || s.steps > s.stack[s.preLimitStackLen-1].entrySteps+maxSameFileNamespaceSteps {
			s.aborted = true
			return
		}
	}
	entrySteps := s.steps
	idx := s.nextIndex
	s.nextIndex++
	s.index[t] = idx
	s.lowLink[t] = idx
	s.onStack[t] = true
	stackPos := len(s.stack)
	s.stack = append(s.stack, sameFileNSTarjanEntry{
		t:            t,
		entrySteps:   entrySteps,
		unionFirstNS: -1,
		unionLastNS:  -1,
		ok:           true,
	})
	if entrySteps <= maxSameFileNamespaceSteps {
		s.preLimitStackLen = len(s.stack)
	}

	tc := r.typeChecker
	var localScopes []*ast.Node
	localOK := true

	mergeSym := func(sym *ast.Symbol) bool {
		if sym == nil || !localOK {
			return localOK
		}
		res := r.symbolSameFileNamespaces(sym)
		if !res.ok || !appendNamespaceScopesLimited(res.scopes, &localScopes) {
			localOK = false
			return false
		}
		return true
	}
	mergeChild := func(child *checker.Type) bool {
		if s.aborted || child == nil || !localOK {
			return !s.aborted && localOK
		}
		if child.Flags()&sameFileNamespaceSkipFlags != 0 && child.Alias() == nil {
			return true
		}
		if r.typeSameFileNamespacesCache != nil {
			if cached, ok := r.typeSameFileNamespacesCache[child]; ok {
				if !cached.ok || !appendNamespaceScopesLimited(cached.scopes, &localScopes) {
					localOK = false
					return false
				}
				return true
			}
		}
		if childIdx, visited := s.index[child]; visited {
			if s.onStack[child] && childIdx < s.lowLink[t] {
				s.lowLink[t] = childIdx
			}
			return true
		}
		s.visit(child)
		if s.aborted {
			return false
		}
		if childLow := s.lowLink[child]; childLow < s.lowLink[t] {
			s.lowLink[t] = childLow
		}
		if !s.onStack[child] {
			if cached, ok := r.typeSameFileNamespacesCache[child]; ok {
				if !cached.ok || !appendNamespaceScopesLimited(cached.scopes, &localScopes) {
					localOK = false
					return false
				}
			}
		}
		if s.steps-entrySteps+1 > maxSameFileNamespaceSteps {
			localOK = false
			return false
		}
		return true
	}

	if mergeSym(t.Symbol()) {
		if alias := t.Alias(); alias != nil && mergeSym(alias.Symbol()) {
			for _, arg := range alias.TypeArguments() {
				if !mergeChild(arg) {
					break
				}
			}
		}
	}
	if !s.aborted && localOK {
		switch {
		case t.Flags()&(checker.TypeFlagsUnion|checker.TypeFlagsIntersection) != 0:
			raw := t.Types()
			var cursor unionNonSkippedCursor
			hasCursor := false
			if r.typeUnionCursorCache != nil {
				cursor, hasCursor = r.typeUnionCursorCache[t]
			}
			if hasCursor {
				dirty := false
				if !cursor.built {
					cursor.built = true
					dirty = true
					if cursor.firstNS >= 0 {
						if cursor.lastNS-cursor.firstNS+1 == cursor.nonSkip {
							cursor.parts = raw[cursor.firstNS : cursor.lastNS+1 : cursor.lastNS+1]
						} else {
							if c := rawUnionMemberReadCounter.Load(); c != nil {
								c.Add(int64(cursor.lastNS - cursor.firstNS + 1))
							}
							parts := make([]*checker.Type, 0, cursor.nonSkip)
							for j := cursor.firstNS; j <= cursor.lastNS; j++ {
								p := raw[j]
								if p != nil && (p.Flags()&sameFileNamespaceSkipFlags == 0 || p.Alias() != nil) {
									parts = append(parts, p)
								}
							}
							cursor.parts = parts
						}
					}
				}
				for _, part := range cursor.parts {
					if !mergeChild(part) {
						break
					}
				}
				if !s.aborted && localOK && cursor.scanned < len(raw) {
					startScanned := cursor.scanned
					for i := cursor.scanned; i < len(raw); i++ {
						part := raw[i]
						cursor.scanned = i + 1
						dirty = true
						if part == nil || (part.Flags()&sameFileNamespaceSkipFlags != 0 && part.Alias() == nil) {
							continue
						}
						cursor.parts = append(cursor.parts, part)
						if !mergeChild(part) {
							break
						}
					}
					if c := rawUnionMemberReadCounter.Load(); c != nil && cursor.scanned > startScanned {
						c.Add(int64(cursor.scanned - startScanned))
					}
				}
				if dirty {
					r.typeUnionCursorCache[t] = cursor
				}
			} else {
				firstNS := -1
				lastNS := -1
				nonSkipped := 0
				scanned := len(raw)
				for i, part := range raw {
					if part == nil || (part.Flags()&sameFileNamespaceSkipFlags != 0 && part.Alias() == nil) {
						continue
					}
					if firstNS < 0 {
						firstNS = i
					}
					lastNS = i
					nonSkipped++
					if !mergeChild(part) {
						scanned = i + 1
						break
					}
				}
				if c := rawUnionMemberReadCounter.Load(); c != nil && scanned > 0 {
					c.Add(int64(scanned))
				}
				s.stack[stackPos].unionFirstNS = firstNS
				s.stack[stackPos].unionLastNS = lastNS
				s.stack[stackPos].unionNonSkipped = nonSkipped
				s.stack[stackPos].unionScanned = scanned
			}
		case t.ObjectFlags()&checker.ObjectFlagsReference != 0:
			for _, arg := range tc.GetTypeArguments(t) {
				if !mergeChild(arg) {
					break
				}
			}
		case t.ObjectFlags()&checker.ObjectFlagsClassOrInterface != 0:
			// Nominal classes/interfaces do not expand structural members here.
		case t.Flags()&checker.TypeFlagsObject != 0:
			props := tc.GetPropertiesOfType(t)
			if len(props) > 64 {
				localOK = false
			} else {
				for _, prop := range props {
					if !mergeSym(prop) {
						break
					}
					readType := tc.GetTypeOfSymbol(prop)
					if !mergeChild(readType) {
						break
					}
					if writeType := checker.Checker_getWriteTypeOfSymbol(tc, prop); writeType != nil && writeType != readType {
						if !mergeChild(writeType) {
							break
						}
					}
				}
			}
			walkSig := func(sig *checker.Signature) bool {
				if sig == nil || s.aborted || !localOK {
					return !s.aborted && localOK
				}
				if ns := sameFileDeclaringNamespaceOfDecl(sig.Declaration(), r.sourceFile); ns != nil {
					if !appendNamespaceScopesLimited([]*ast.Node{ns}, &localScopes) {
						localOK = false
						return false
					}
				}
				if thisParam := sig.ThisParameter(); thisParam != nil {
					if !mergeChild(tc.GetTypeOfSymbol(thisParam)) {
						return false
					}
				}
				for _, p := range sig.Parameters() {
					if !mergeChild(tc.GetTypeOfSymbol(p)) {
						return false
					}
				}
				if !mergeChild(checker.Checker_getReturnTypeOfSignature(tc, sig)) {
					return false
				}
				if tp := tc.GetTypePredicateOfSignature(sig); tp != nil && tp.Type() != nil {
					if !mergeChild(tp.Type()) {
						return false
					}
				}
				return true
			}
			if !s.aborted && localOK {
				for _, sig := range internalUtils.GetCallSignatures(tc, t) {
					if !walkSig(sig) {
						break
					}
				}
			}
			if !s.aborted && localOK {
				for _, sig := range tc.GetSignaturesOfType(t, checker.SignatureKindConstruct) {
					if !walkSig(sig) {
						break
					}
				}
			}
			if !s.aborted && localOK {
				for _, info := range checker.Checker_getIndexInfosOfType(tc, t) {
					if info != nil && !mergeChild(info.ValueType()) {
						break
					}
				}
			}
		}
	}

	s.stack[stackPos].ok = localOK
	if s.aborted {
		return
	}
	s.stack[stackPos].scopes = localScopes

	if s.lowLink[t] == idx {
		var sccScopes []*ast.Node
		sccOK := s.steps-entrySteps+1 <= maxSameFileNamespaceSteps
		for i := stackPos; i < len(s.stack); i++ {
			entry := s.stack[i]
			if !entry.ok || (sccOK && !appendNamespaceScopesLimited(entry.scopes, &sccScopes)) {
				sccOK = false
			}
			delete(s.onStack, entry.t)
		}
		res := cachedSameFileNamespaces{scopes: sccScopes, ok: sccOK}
		if !sccOK {
			res.scopes = nil
		}
		if r.typeSameFileNamespacesCache == nil {
			r.typeSameFileNamespacesCache = map[*checker.Type]cachedSameFileNamespaces{}
		}
		for i := stackPos; i < len(s.stack); i++ {
			r.typeSameFileNamespacesCache[s.stack[i].t] = res
			if r.typeUnionCursorCache != nil {
				delete(r.typeUnionCursorCache, s.stack[i].t)
			}
		}
		s.stack = s.stack[:stackPos]
		if s.preLimitStackLen > stackPos {
			s.preLimitStackLen = stackPos
		}
	}
}

func (r *AsyncAssertionResolver) sameFileDeclaringNamespacesOfType(t *checker.Type) cachedSameFileNamespaces {
	if t == nil || (t.Flags()&sameFileNamespaceSkipFlags != 0 && t.Alias() == nil) {
		return cachedSameFileNamespaces{ok: true}
	}
	if r.typeSameFileNamespacesCache != nil {
		if cached, ok := r.typeSameFileNamespacesCache[t]; ok {
			return cached
		}
	}
	state := r.sameFileNSTarjan
	if state == nil {
		state = &sameFileNSTarjanState{
			index:   map[*checker.Type]int{},
			lowLink: map[*checker.Type]int{},
			onStack: map[*checker.Type]bool{},
		}
		r.sameFileNSTarjan = state
	}
	state.reset(r)
	state.visit(t)
	if !state.aborted {
		if cached, ok := r.typeSameFileNamespacesCache[t]; ok {
			return cached
		}
	}
	res := cachedSameFileNamespaces{ok: false}
	if r.typeSameFileNamespacesCache == nil {
		r.typeSameFileNamespacesCache = map[*checker.Type]cachedSameFileNamespaces{}
	}
	if state.aborted {
		for _, entry := range state.stack {
			if !entry.ok || state.steps-entry.entrySteps+1 > maxSameFileNamespaceSteps {
				r.typeSameFileNamespacesCache[entry.t] = res
				if r.typeUnionCursorCache != nil {
					delete(r.typeUnionCursorCache, entry.t)
				}
				continue
			}
			// Preserve scan bounds for any union/intersection still on the
			// stack that actually skipped primitive/literal arms (whether the
			// abort happened inside the union itself or in a sibling property
			// of an enclosing unfinished cycle). Materializing `parts` is
			// deferred until a subsequent visit so single-use unions pay zero
			// extra reads and retain zero copied slices.
			if entry.unionNonSkipped < entry.unionScanned {
				if _, exists := r.typeUnionCursorCache[entry.t]; !exists {
					if r.typeUnionCursorCache == nil {
						r.typeUnionCursorCache = map[*checker.Type]unionNonSkippedCursor{}
					}
					r.typeUnionCursorCache[entry.t] = unionNonSkippedCursor{
						firstNS: entry.unionFirstNS,
						lastNS:  entry.unionLastNS,
						nonSkip: entry.unionNonSkipped,
						scanned: entry.unionScanned,
					}
				}
			}
		}
	}
	r.typeSameFileNamespacesCache[t] = res
	if r.typeUnionCursorCache != nil {
		delete(r.typeUnionCursorCache, t)
	}
	return res
}

// emitTypeFingerprint delegates declaration-emit serialization to tsgo's own
// `NodeBuilder` + `Printer` with `DeclarationTransformer`'s flags and a
// read-only `SymbolTracker`, reusing one builder/printer per resolver and
// caching printed text, tracked symbols, and accessibility/error status.
func (r *AsyncAssertionResolver) emitTypeFingerprint(t *checker.Type, scopeNode *ast.Node) emittedTypeFingerprint {
	if r == nil || r.typeChecker == nil || t == nil {
		return emittedTypeFingerprint{hadError: true}
	}
	if scopeNode == nil && r.sourceFile != nil {
		scopeNode = r.sourceFile.AsNode()
	}
	key := emitFingerprintKey{t: t, scopeNode: scopeNode}
	if r.emitFingerprintCache != nil {
		if cached, ok := r.emitFingerprintCache[key]; ok {
			return cached
		}
	}
	if r.emitNodeBuilder == nil {
		emitCtx := printer.NewEmitContext()
		r.emitNodeBuilder = checker.NewNodeBuilder(r.typeChecker, emitCtx)
		r.emitPrinter = printer.NewPrinter(printer.PrinterOptions{
			RemoveComments:        true,
			OmitTrailingSemicolon: true,
			NeverAsciiEscape:      true,
		}, printer.PrintHandlers{}, emitCtx)
	}
	defer r.emitNodeBuilder.EmitContext().Factory.ReleaseArenas()
	tracker := &declarationEmitTracker{resolver: r, tc: r.typeChecker}
	typeNode := r.emitNodeBuilder.TypeToTypeNode(
		t,
		scopeNode,
		declarationEmitNodeBuilderFlags,
		nodebuilder.InternalFlagsAllowUnresolvedNames,
		tracker,
	)
	fp := emittedTypeFingerprint{
		symbols:  tracker.symbols,
		hadError: tracker.hadError || typeNode == nil,
	}
	if typeNode != nil {
		w, put := printer.GetSingleLineStringWriter()
		defer put()
		var sf *ast.SourceFile
		if scopeNode != nil {
			sf = ast.GetSourceFileOfNode(scopeNode)
		}
		r.emitPrinter.Write(typeNode, sf, w, nil)
		fp.text = w.String()
	}
	if r.emitFingerprintCache == nil {
		r.emitFingerprintCache = map[emitFingerprintKey]emittedTypeFingerprint{}
	}
	r.emitFingerprintCache[key] = fp
	return fp
}

// typesHaveIdenticalDeclarationEmit checks via tsgo's `NodeBuilder` whether `a`
// and `b` serialize to the exact same `.d.ts` type text, referenced symbols,
// and accessibility/error status at file scope and inside any same-file
// namespace declaring symbols referenced by `a` or `b` (so values returned from
// helpers or setters into an exported same-file namespace still catch
// namespace-private `typeof` / `@internal` divergence without inspecting
// inaccessible private names inside external imported namespaces).
func (r *AsyncAssertionResolver) typesHaveIdenticalDeclarationEmit(a *checker.Type, b *checker.Type) bool {
	if a == b {
		return a != nil
	}
	if r == nil || r.typeChecker == nil || a == nil || b == nil {
		return false
	}
	fileScope := r.sourceFile.AsNode()
	if !r.emitTypeFingerprint(a, fileScope).equal(r.emitTypeFingerprint(b, fileScope)) {
		return false
	}
	if !r.fileHasSameFileNamespace() {
		return true
	}
	nsA := r.sameFileDeclaringNamespacesOfType(a)
	if !nsA.ok {
		return false
	}
	nsB := r.sameFileDeclaringNamespacesOfType(b)
	if !nsB.ok {
		return false
	}
	var checked map[*ast.Node]struct{}
	for _, list := range [][]*ast.Node{nsA.scopes, nsB.scopes} {
		for _, nsScope := range list {
			if checked != nil {
				if _, seen := checked[nsScope]; seen {
					continue
				}
			} else if len(nsA.scopes) > 0 && len(nsB.scopes) > 0 {
				checked = map[*ast.Node]struct{}{}
			}
			if checked != nil {
				checked[nsScope] = struct{}{}
			}
			if !r.emitTypeFingerprint(a, nsScope).equal(r.emitTypeFingerprint(b, nsScope)) {
				return false
			}
		}
	}
	return true
}

func (r *AsyncAssertionResolver) typesObservablyIdenticalWithMode(
	a *checker.Type,
	b *checker.Type,
	mode observableTypeCompareMode,
) bool {
	if a == b {
		return a != nil
	}
	if r == nil || r.typeChecker == nil || a == nil || b == nil {
		return false
	}
	key := observableTypePairKey{a: a, b: b, mode: mode}
	if r.observableTypeEqualCache != nil {
		if cached, ok := r.observableTypeEqualCache[key]; ok {
			return cached
		}
		if cached, ok := r.observableTypeEqualCache[observableTypePairKey{a: b, b: a, mode: mode}]; ok {
			return cached
		}
	}
	cmp := observableTypeComparator{
		tc:            r.typeChecker,
		resolver:      r,
		checkInternal: mode != observableTypeAnnotated,
	}
	var eq bool
	if mode == observableTypeStrictEmit {
		eq = cmp.equalTypes(a, b) && r.typesHaveIdenticalDeclarationEmit(a, b)
	} else {
		eq = cmp.equalTypes(a, b)
	}
	if r.observableTypeEqualCache == nil {
		r.observableTypeEqualCache = map[observableTypePairKey]bool{}
	}
	r.observableTypeEqualCache[key] = eq
	return eq
}

// typesObservablyIdenticalForAnnotated compares types when an explicit type
// annotation already fixes the emitted `.d.ts` declaration, so `@internal`
// tags and `.d.ts` alias formatting cannot affect consumers.
func (r *AsyncAssertionResolver) typesObservablyIdenticalForAnnotated(a *checker.Type, b *checker.Type) bool {
	return r.typesObservablyIdenticalWithMode(a, b, observableTypeAnnotated)
}

// typesObservablyIdentical reports whether `a` and `b` are structurally
// identical AND preserve nominal targets/object symbols, generic aliases and
// their type arguments, and member metadata (`readonly`, `@internal`,
// `@deprecated`). Observed unannotated declaration-emit surfaces use
// `typesObservablyIdenticalStrictEmit`, which additionally verifies identical
// `.d.ts` output through tsgo's `NodeBuilder`.
func (r *AsyncAssertionResolver) typesObservablyIdentical(a *checker.Type, b *checker.Type) bool {
	return r.typesObservablyIdenticalWithMode(a, b, observableTypeDefault)
}

func (r *AsyncAssertionResolver) typesObservablyIdenticalStrictEmit(a *checker.Type, b *checker.Type) bool {
	return r.typesObservablyIdenticalWithMode(a, b, observableTypeStrictEmit)
}

func (r *AsyncAssertionResolver) typeSetsObservablyIdentical(aList []*checker.Type, bList []*checker.Type) bool {
	if r == nil || r.typeChecker == nil {
		return false
	}
	cmp := observableTypeComparator{tc: r.typeChecker, resolver: r}
	return cmp.equalSetsUnordered(aList, bList)
}

func isNodeInside(node *ast.Node, ancestor *ast.Node) bool {
	if node == nil || ancestor == nil {
		return false
	}
	if ast.GetSourceFileOfNode(node) != ast.GetSourceFileOfNode(ancestor) {
		return false
	}
	if ancestor.Pos() > node.Pos() || node.End() > ancestor.End() {
		return false
	}
	for cur := node.Parent; cur != nil; cur = cur.Parent {
		if cur == ancestor {
			return true
		}
	}
	return false
}

func scopeNodeContains(node *enclosingScopeTPNode, tp *checker.Type) bool {
	for cur := node; cur != nil; cur = cur.parent {
		if cur.set != nil {
			if _, ok := cur.set.tps[tp]; ok {
				return true
			}
		}
	}
	return false
}

func (r *AsyncAssertionResolver) getTypeSigTypeParams(t *checker.Type) cachedTypeSigTPs {
	if r == nil || r.typeChecker == nil || t == nil {
		return cachedTypeSigTPs{}
	}
	if r.typeSigTPsCache != nil {
		if cached, ok := r.typeSigTPsCache[t]; ok {
			return cached
		}
	}
	tc := r.typeChecker
	var tps map[*checker.Type]struct{}
	addSigs := func(part *checker.Type) {
		if part == nil {
			return
		}
		for _, sig := range internalUtils.GetCallSignatures(tc, part) {
			if sig == nil {
				continue
			}
			for _, tp := range sig.TypeParameters() {
				if tp == nil {
					continue
				}
				if tps == nil {
					tps = map[*checker.Type]struct{}{}
				}
				tps[tp] = struct{}{}
			}
		}
	}
	addSigs(t)
	if t.Flags()&checker.TypeFlagsUnion != 0 {
		for _, uPart := range t.Types() {
			addSigs(uPart)
			if uPart != nil && uPart.Flags()&checker.TypeFlagsIntersection != 0 {
				for _, iPart := range uPart.Types() {
					addSigs(iPart)
				}
			}
		}
	} else if t.Flags()&checker.TypeFlagsIntersection != 0 {
		for _, iPart := range t.Types() {
			addSigs(iPart)
		}
	}
	var entry cachedTypeSigTPs
	if len(tps) > 0 {
		shared := &scopeTPSet{tps: tps}
		entry = cachedTypeSigTPs{
			set:      shared,
			rootNode: &enclosingScopeTPNode{set: shared},
		}
	}
	if r.typeSigTPsCache == nil {
		r.typeSigTPsCache = map[*checker.Type]cachedTypeSigTPs{}
	}
	r.typeSigTPsCache[t] = entry
	return entry
}

func (r *AsyncAssertionResolver) extendScopeTypeParamsForFn(
	acc *enclosingScopeTPNode,
	fn *ast.Node,
) *enclosingScopeTPNode {
	if r == nil || r.typeChecker == nil || fn == nil {
		return acc
	}
	tc := r.typeChecker
	// Attach any shared contextual-type parameter set by pointer without
	// copying, so many functions sharing one overloaded generic interface
	// allocate O(1) total instead of copying the set per function.
	if ast.IsArrowFunction(fn) || ast.IsFunctionExpression(fn) || ast.IsObjectLiteralMethod(fn) {
		if ctxType := checker.Checker_getApparentTypeOfContextualType(tc, fn, checker.ContextFlagsSignature); ctxType != nil {
			cached := r.getTypeSigTypeParams(ctxType)
			if cached.set != nil {
				if acc == nil {
					acc = cached.rootNode
				} else if acc.set != cached.set {
					acc = &enclosingScopeTPNode{parent: acc, set: cached.set}
				}
			}
		}
	}
	var extra map[*checker.Type]struct{}
	addMissing := func(slice []*checker.Type) {
		for _, tp := range slice {
			if tp == nil || scopeNodeContains(acc, tp) {
				continue
			}
			if extra == nil {
				extra = map[*checker.Type]struct{}{}
			}
			extra[tp] = struct{}{}
		}
	}
	if sig := tc.GetSignatureFromDeclaration(fn); sig != nil {
		addMissing(sig.TypeParameters())
	}
	if ast.IsArrowFunction(fn) || ast.IsFunctionExpression(fn) || ast.IsObjectLiteralMethod(fn) {
		if fnType := tc.GetTypeAtLocation(fn); fnType != nil {
			for _, sig := range internalUtils.GetCallSignatures(tc, fnType) {
				if sig != nil {
					addMissing(sig.TypeParameters())
				}
			}
		}
	}
	if len(extra) > 0 {
		acc = &enclosingScopeTPNode{parent: acc, set: &scopeTPSet{tps: extra}}
	}
	return acc
}

func (r *AsyncAssertionResolver) getEnclosingScopeTypeParams(fn *ast.Node) *enclosingScopeTPNode {
	if r == nil || fn == nil {
		return nil
	}
	if r.enclosingScopeTPsCache != nil {
		if cached, ok := r.enclosingScopeTPsCache[fn]; ok {
			return cached
		}
	}
	var chain []*ast.Node
	var base *enclosingScopeTPNode
	for cur := fn; cur != nil; {
		if r.enclosingScopeTPsCache != nil {
			if cached, ok := r.enclosingScopeTPsCache[cur]; ok {
				base = cached
				break
			}
		}
		chain = append(chain, cur)
		var next *ast.Node
		for p := cur.Parent; p != nil; p = p.Parent {
			if ast.IsFunctionLike(p) {
				next = p
				break
			}
		}
		cur = next
	}
	if r.enclosingScopeTPsCache == nil {
		r.enclosingScopeTPsCache = map[*ast.Node]*enclosingScopeTPNode{}
	}
	acc := base
	for i := len(chain) - 1; i >= 0; i-- {
		cur := chain[i]
		acc = r.extendScopeTypeParamsForFn(acc, cur)
		r.enclosingScopeTPsCache[cur] = acc
	}
	return acc
}

// anyTargetTypeParamInEnclosingScope reports whether any type parameter of
// `target` is lexically or contextually in scope at `callNode` (either because
// `callNode` is inside `target.Declaration()` or inside an enclosing
// function-like node whose own or contextual call signature shares a type
// parameter pointer with `target`, e.g. `const wrap: Runner = (t, cb) => ...`).
func (r *AsyncAssertionResolver) anyTargetTypeParamInEnclosingScope(
	callNode *ast.Node,
	target *checker.Signature,
	targetTPs []*checker.Type,
) bool {
	if callNode == nil || target == nil || len(targetTPs) == 0 {
		return false
	}
	if isNodeInside(callNode, target.Declaration()) {
		return true
	}
	var nearestFn *ast.Node
	for cur := callNode.Parent; cur != nil; cur = cur.Parent {
		if ast.IsFunctionLike(cur) {
			nearestFn = cur
			break
		}
	}
	if nearestFn == nil {
		return false
	}
	scopeNode := r.getEnclosingScopeTypeParams(nearestFn)
	if scopeNode == nil {
		return false
	}
	for _, ttp := range targetTPs {
		if scopeNodeContains(scopeNode, ttp) {
			return true
		}
	}
	return false
}

// isTransparentPromiseAlias reports whether `alias` is a one-parameter generic
// type alias that passes its single type parameter straight through to
// `Promise<T>` or `PromiseLike<T>` (e.g. `type Future<T> = PromiseLike<T>`),
// with no extra phantom parameters or wrappers.
func (r *AsyncAssertionResolver) isTransparentPromiseAlias(alias *checker.TypeAlias) bool {
	if alias == nil || alias.Symbol() == nil {
		return false
	}
	tc := r.typeChecker
	params := tc.GetLocalTypeParametersOfClassOrInterfaceOrTypeAlias(alias.Symbol())
	if len(params) != 1 || params[0] == nil {
		return false
	}
	declared := checker.Checker_getDeclaredTypeOfSymbol(tc, alias.Symbol())
	if declared == nil || declared.ObjectFlags()&checker.ObjectFlagsReference == 0 {
		return false
	}
	target := declared.Target()
	if target == nil || (target != r.getGlobalPromiseType() && target != r.getGlobalPromiseLikeType()) {
		return false
	}
	declaredArgs := tc.GetTypeArguments(declared)
	return len(declaredArgs) == 1 && declaredArgs[0] == params[0]
}

func (r *AsyncAssertionResolver) promisedWrapArg(t *checker.Type) *checker.Type {
	if t == nil || t.ObjectFlags()&checker.ObjectFlagsReference == 0 {
		return nil
	}
	if alias := t.Alias(); isGenericTypeAlias(r.typeChecker, alias) && !r.isTransparentPromiseAlias(alias) {
		return nil
	}
	target := t.Target()
	if target == nil || (target != r.getGlobalPromiseType() && target != r.getGlobalPromiseLikeType()) {
		return nil
	}
	typeArgs := r.typeChecker.GetTypeArguments(t)
	if len(typeArgs) != 1 {
		return nil
	}
	return typeArgs[0]
}

// genericCallInferenceChangesOnAsync reports whether converting `fn` to `async`
// could change the inferred type arguments of a generic call signature (e.g.
// `then<R>(cb: () => R, fail: null): Promise<R>` changing `R` from `void` to
// `Promise<void>` -> TS2322). Standard Promise-unwrapping signatures like
// `Promise.prototype.then<TResult1 = T>(onfulfilled?: (v: T) => TResult1 | PromiseLike<TResult1>)`
// remain safe when the awaited result matches the already-inferred `TResult1`.
func (r *AsyncAssertionResolver) genericCallInferenceChangesOnAsync(
	callNode *ast.Node,
	resolvedSig *checker.Signature,
	argIdx int,
	typeArgCount int,
	fnRetType *checker.Type,
) bool {
	if r == nil || r.typeChecker == nil || resolvedSig == nil {
		return false
	}
	target := resolvedSig.Target()
	if target == nil {
		return false
	}
	targetTPs := target.TypeParameters()
	// Supplying any explicit type argument disables TypeScript type-argument
	// inference completely (omitted trailing parameters take their defaults).
	if len(targetTPs) == 0 || typeArgCount > 0 {
		return false
	}
	tc := r.typeChecker
	asyncRet := r.createGeneratedAsyncReturnType(fnRetType)
	if asyncRet == nil {
		return true
	}
	// Fast path: if `fnRetType` and `asyncRet` are already identical even under
	// strict emit identity (including the common `Promise<void> == Promise<void>`
	// pointer-equal case), skip all enclosing-scope and predicate checks.
	if fnRetType != nil && r.typesObservablyIdenticalStrictEmit(fnRetType, asyncRet) {
		return false
	}
	const primitiveOrNullishFlags = checker.TypeFlagsStringLike | checker.TypeFlagsNumberLike |
		checker.TypeFlagsBigIntLike | checker.TypeFlagsBooleanLike | checker.TypeFlagsESSymbolLike |
		checker.TypeFlagsVoid | checker.TypeFlagsUndefined | checker.TypeFlagsNull | checker.TypeFlagsNever
	isNonInstantiablePrimitive := func(t *checker.Type) bool {
		return t != nil && t.Flags()&primitiveOrNullishFlags != 0 && t.Flags()&checker.TypeFlagsInstantiable == 0
	}
	checkedStrictEmit := false
	cachedStrictEmit := false
	needsStrictEmit := func() bool {
		if checkedStrictEmit {
			return cachedStrictEmit
		}
		checkedStrictEmit = true
		resultDiscarded := isCallResultDiscarded(callNode)
		isAssertsPred := func(tp *checker.TypePredicate) bool {
			return tp != nil && (tp.Kind() == checker.TypePredicateKindAssertsIdentifier || tp.Kind() == checker.TypePredicateKindAssertsThis)
		}
		tpTarget := tc.GetTypePredicateOfSignature(target)
		tpRes := tc.GetTypePredicateOfSignature(resolvedSig)
		if tpTarget != nil || tpRes != nil {
			// Ordinary boolean type guards (`value is R`) perform no narrowing
			// when discarded; truthiness assertions (`asserts value` with nil
			// type) narrow independently of `R`.
			if !resultDiscarded || isAssertsPred(tpTarget) || isAssertsPred(tpRes) {
				if tpTarget == nil || tpRes == nil || tpTarget.Kind() != tpRes.Kind() {
					cachedStrictEmit = true
					return true
				}
				if tpTarget.Type() != nil || tpRes.Type() != nil {
					tPred := tpTarget.Type()
					rPred := tpRes.Type()
					if tPred == nil || rPred == nil {
						cachedStrictEmit = true
						return true
					}
					if tPred != rPred || !isNonInstantiablePrimitive(tPred) {
						if r.anyTargetTypeParamInEnclosingScope(callNode, target, targetTPs) ||
							!r.typesObservablyIdenticalStrictEmit(tPred, rPred) {
							cachedStrictEmit = true
							return true
						}
					}
				}
			}
		}
		if !resultDiscarded && !r.isCallResultExplicitlyAnnotated(callNode) {
			tRet := checker.Checker_getReturnTypeOfSignature(tc, target)
			rRet := checker.Checker_getReturnTypeOfSignature(tc, resolvedSig)
			if tRet == nil || rRet == nil {
				cachedStrictEmit = true
				return true
			}
			if tRet != rRet || !isNonInstantiablePrimitive(tRet) {
				if r.anyTargetTypeParamInEnclosingScope(callNode, target, targetTPs) ||
					!r.typesObservablyIdenticalStrictEmit(tRet, rRet) {
					cachedStrictEmit = true
					return true
				}
			}
		}
		return false
	}
	sameReturnType := func(a *checker.Type, b *checker.Type) bool {
		if r.typesObservablyIdenticalStrictEmit(a, b) {
			return true
		}
		if needsStrictEmit() {
			return false
		}
		return r.typesObservablyIdenticalForAnnotated(a, b)
	}
	if fnRetType != nil && sameReturnType(fnRetType, asyncRet) {
		return false
	}
	targetParams := target.Parameters()
	resParams := resolvedSig.Parameters()
	if argIdx < 0 || argIdx >= len(targetParams) || argIdx >= len(resParams) ||
		(target.HasRestParameter() && argIdx == len(targetParams)-1) {
		return true
	}
	targetParamType := tc.GetTypeOfSymbol(targetParams[argIdx])
	resParamType := tc.GetTypeOfSymbol(resParams[argIdx])
	if targetParamType == nil || resParamType == nil {
		return true
	}
	// When none of `target.TypeParameters()` are in scope at `callNode`
	// (neither lexically inside `target.Declaration()` nor via an enclosing
	// contextually-typed generic function), comparing the declared and
	// instantiated parameter types with `typesObservablyIdentical` tells us
	// exactly whether the callback parameter depends on any type parameter of
	// `target` (including phantom type arguments like `Task<T>` vs
	// `Task<'ready'>`, without producing false positives on anonymous
	// `{ id: number }` or outer type params like `items: T[]`).
	if r.anyTargetTypeParamInEnclosingScope(callNode, target, targetTPs) {
		return true
	}
	if r.typesObservablyIdentical(targetParamType, resParamType) {
		return false
	}
	asyncTypeArgs := tc.GetTypeArguments(asyncRet)
	if len(asyncTypeArgs) != 1 || asyncTypeArgs[0] == nil {
		return true
	}
	promisedType := asyncTypeArgs[0]
	var targetCallable []*checker.Type
	for _, part := range internalUtils.UnionTypeParts(targetParamType) {
		if part == nil {
			continue
		}
		if part.Flags()&(checker.TypeFlagsAny|checker.TypeFlagsUnknown|checker.TypeFlagsTypeParameter) != 0 {
			return true
		}
		if len(internalUtils.GetCallSignatures(tc, part)) > 0 {
			targetCallable = append(targetCallable, part)
		}
	}
	var resCallable []*checker.Type
	for _, part := range internalUtils.UnionTypeParts(resParamType) {
		if part == nil {
			continue
		}
		if len(internalUtils.GetCallSignatures(tc, part)) > 0 {
			resCallable = append(resCallable, part)
		}
	}
	if len(targetCallable) == 0 || len(targetCallable) != len(resCallable) {
		return true
	}
	for idx, tPart := range targetCallable {
		tSigs := internalUtils.GetCallSignatures(tc, tPart)
		rSigs := internalUtils.GetCallSignatures(tc, resCallable[idx])
		if len(tSigs) != 1 || len(rSigs) != 1 || len(tSigs[0].TypeParameters()) > 0 {
			return true
		}
		// Reject if any callback parameter (or `this` parameter) depends on a
		// type parameter of `target` (exact check via declared vs
		// instantiated identity).
		tThis := tSigs[0].ThisParameter()
		rThis := rSigs[0].ThisParameter()
		if (tThis != nil) != (rThis != nil) {
			return true
		}
		if tThis != nil && !r.typesObservablyIdentical(tc.GetTypeOfSymbol(tThis), tc.GetTypeOfSymbol(rThis)) {
			return true
		}
		tCbParams := tSigs[0].Parameters()
		rCbParams := rSigs[0].Parameters()
		if len(tCbParams) != len(rCbParams) {
			return true
		}
		for i := range tCbParams {
			tp := tc.GetTypeOfSymbol(tCbParams[i])
			rp := tc.GetTypeOfSymbol(rCbParams[i])
			if tp == nil || rp == nil || !r.typesObservablyIdentical(tp, rp) {
				return true
			}
		}
		tRet := checker.Checker_getReturnTypeOfSignature(tc, tSigs[0])
		rRet := checker.Checker_getReturnTypeOfSignature(tc, rSigs[0])
		if tRet == nil || rRet == nil {
			return true
		}
		// Require `tRet` to consist solely of a single `target` type parameter `U`
		// and at least one `PromiseLike<U>` / `Promise<U>` wrapper arm.
		var inferredTP *checker.Type
		hasPromiseWrap := false
		for _, arm := range internalUtils.UnionTypeParts(tRet) {
			if arm == nil {
				return true
			}
			if arm.Flags()&checker.TypeFlagsTypeParameter != 0 {
				inTarget := false
				for _, tp := range targetTPs {
					if arm == tp {
						inTarget = true
						break
					}
				}
				if !inTarget || (inferredTP != nil && inferredTP != arm) {
					return true
				}
				inferredTP = arm
				continue
			}
			if arg := r.promisedWrapArg(arm); arg != nil && arg.Flags()&checker.TypeFlagsTypeParameter != 0 {
				inTarget := false
				for _, tp := range targetTPs {
					if arg == tp {
						inTarget = true
						break
					}
				}
				if !inTarget || (inferredTP != nil && inferredTP != arg) {
					return true
				}
				inferredTP = arg
				hasPromiseWrap = true
				continue
			}
			return true
		}
		if inferredTP == nil || !hasPromiseWrap {
			return true
		}
		// Verify that `U` was already inferred to the exact `promisedType`
		// produced by `async` (catching e.g. `Promise<Promise<number>>`
		// collapsing to `Promise<number>`, or `Task<number>` against `R | Promise<R>`).
		if promisedType.Flags()&checker.TypeFlagsAny != 0 && rRet.Flags()&checker.TypeFlagsAny != 0 {
			continue
		}
		matchedWrap := false
		for _, arm := range internalUtils.UnionTypeParts(rRet) {
			if arg := r.promisedWrapArg(arm); arg != nil {
				if !sameReturnType(arg, promisedType) {
					return true
				}
				matchedWrap = true
			}
		}
		if !matchedWrap {
			return true
		}
	}
	return false
}

// overloadCallbackParamPureSingleSig extracts the sole non-generic,
// non-predicate call signature from a pure function type (ignoring `null` /
// `undefined` union arms since an inline function literal never matches them).
func overloadCallbackParamPureSingleSig(tc *checker.Checker, t *checker.Type) *checker.Signature {
	if t == nil {
		return nil
	}
	var callable *checker.Type
	for _, part := range internalUtils.UnionTypeParts(t) {
		if part == nil || part.Flags()&checker.TypeFlagsNullable != 0 {
			continue
		}
		if callable != nil {
			return nil
		}
		callable = part
	}
	if callable == nil || callable.Flags()&checker.TypeFlagsObject == 0 {
		return nil
	}
	if len(tc.GetPropertiesOfType(callable)) > 0 ||
		len(checker.Checker_getIndexInfosOfType(tc, callable)) > 0 ||
		len(tc.GetSignaturesOfType(callable, checker.SignatureKindConstruct)) > 0 {
		return nil
	}
	sigs := internalUtils.GetCallSignatures(tc, callable)
	if len(sigs) != 1 || sigs[0] == nil || len(sigs[0].TypeParameters()) > 0 ||
		tc.GetTypePredicateOfSignature(sigs[0]) != nil {
		return nil
	}
	return sigs[0]
}

func (r *AsyncAssertionResolver) signatureThisAndParamsIdentical(a *checker.Signature, b *checker.Signature, strictEmit bool) bool {
	if a == nil || b == nil {
		return false
	}
	tc := r.typeChecker
	cmpType := r.typesObservablyIdenticalForAnnotated
	if strictEmit {
		cmpType = r.typesObservablyIdenticalStrictEmit
	}
	thisA := a.ThisParameter()
	thisB := b.ThisParameter()
	if (thisA != nil) != (thisB != nil) {
		return false
	}
	if thisA != nil {
		tA := tc.GetTypeOfSymbol(thisA)
		tB := tc.GetTypeOfSymbol(thisB)
		if tA == nil || tB == nil || !cmpType(tA, tB) {
			return false
		}
	}
	if a.HasRestParameter() != b.HasRestParameter() ||
		checker.Checker_getMinArgumentCount(tc, a) != checker.Checker_getMinArgumentCount(tc, b) {
		return false
	}
	paramsA := a.Parameters()
	paramsB := b.Parameters()
	if len(paramsA) != len(paramsB) {
		return false
	}
	for i := range paramsA {
		if isOptionalParamSymbol(paramsA[i]) != isOptionalParamSymbol(paramsB[i]) {
			return false
		}
		tA := tc.GetTypeOfSymbol(paramsA[i])
		tB := tc.GetTypeOfSymbol(paramsB[i])
		if tA == nil || tB == nil || !cmpType(tA, tB) {
			return false
		}
	}
	return true
}

func (r *AsyncAssertionResolver) typesSameAwaitedReturnSet(a *checker.Type, b *checker.Type) bool {
	if r.typesObservablyIdentical(a, b) {
		return true
	}
	if r == nil || r.typeChecker == nil || a == nil || b == nil {
		return false
	}
	if isGenericTypeAlias(r.typeChecker, a.Alias()) || isGenericTypeAlias(r.typeChecker, b.Alias()) {
		return false
	}
	return r.typeSetsObservablyIdentical(internalUtils.UnionTypeParts(a), internalUtils.UnionTypeParts(b))
}

func (r *AsyncAssertionResolver) allArmsBaseOrPromisedBase(t *checker.Type, base *checker.Type) bool {
	if t == nil || base == nil {
		return false
	}
	tc := r.typeChecker
	parts := internalUtils.UnionTypeParts(t)
	if len(parts) == 0 {
		return false
	}
	var rawParts []*checker.Type
	for _, part := range parts {
		if part == nil {
			return false
		}
		if arg := r.promisedWrapArg(part); arg != nil {
			if !r.typesSameAwaitedReturnSet(arg, base) {
				return false
			}
			continue
		}
		rawParts = append(rawParts, part)
	}
	if len(rawParts) == 0 {
		return true
	}
	if isGenericTypeAlias(tc, base.Alias()) {
		return len(rawParts) == 1 && r.typesObservablyIdentical(rawParts[0], base)
	}
	return r.typeSetsObservablyIdentical(rawParts, internalUtils.UnionTypeParts(base))
}

func (r *AsyncAssertionResolver) overloadCallbackParamCompatibleForAsync(
	symA *ast.Symbol,
	symB *ast.Symbol,
	allowAnyCbReturn bool,
	strictCbParams bool,
) bool {
	if symA == nil || symB == nil {
		return false
	}
	tc := r.typeChecker
	pA := tc.GetTypeOfSymbol(symA)
	pB := tc.GetTypeOfSymbol(symB)
	if pA == nil || pB == nil {
		return false
	}
	if isOptionalParamSymbol(symA) == isOptionalParamSymbol(symB) {
		if strictCbParams {
			if r.typesObservablyIdenticalStrictEmit(pA, pB) {
				return true
			}
		} else if r.typesObservablyIdenticalForAnnotated(pA, pB) {
			return true
		}
	}
	sigA := overloadCallbackParamPureSingleSig(tc, pA)
	sigB := overloadCallbackParamPureSingleSig(tc, pB)
	if sigA == nil || sigB == nil || !r.signatureThisAndParamsIdentical(sigA, sigB, strictCbParams) {
		return false
	}
	if allowAnyCbReturn {
		return true
	}
	retA := checker.Checker_getReturnTypeOfSignature(tc, sigA)
	retB := checker.Checker_getReturnTypeOfSignature(tc, sigB)
	if retA == nil || retB == nil {
		return false
	}
	awaitedA := checker.Checker_getAwaitedType(tc, retA)
	awaitedB := checker.Checker_getAwaitedType(tc, retB)
	if awaitedA == nil || awaitedB == nil || !r.typesSameAwaitedReturnSet(awaitedA, awaitedB) {
		return false
	}
	return r.allArmsBaseOrPromisedBase(retA, awaitedA) && r.allArmsBaseOrPromisedBase(retB, awaitedB)
}

func isCallResultDiscarded(callNode *ast.Node) bool {
	cur := internalUtils.OutermostParenthesizedExpression(callNode)
	for cur != nil && cur.Parent != nil {
		p := cur.Parent
		switch p.Kind {
		case ast.KindExpressionStatement, ast.KindVoidExpression:
			return true
		case ast.KindForStatement:
			fs := p.AsForStatement()
			return fs != nil && (fs.Initializer == cur || fs.Incrementor == cur)
		case ast.KindBinaryExpression:
			bin := p.AsBinaryExpression()
			if bin == nil {
				return false
			}
			if internalUtils.IsCommaOperator(p) {
				if bin.Left == cur {
					return true
				}
				cur = internalUtils.OutermostParenthesizedExpression(p)
				continue
			}
			if bin.Right == cur && bin.OperatorToken != nil {
				switch bin.OperatorToken.Kind {
				case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken, ast.KindQuestionQuestionToken:
					cur = internalUtils.OutermostParenthesizedExpression(p)
					continue
				}
			}
			return false
		case ast.KindConditionalExpression:
			cond := p.AsConditionalExpression()
			if cond != nil && (cond.WhenTrue == cur || cond.WhenFalse == cur) {
				cur = internalUtils.OutermostParenthesizedExpression(p)
				continue
			}
			return false
		default:
			return false
		}
	}
	return false
}

func (r *AsyncAssertionResolver) enclosingFunctionHasReturnType(node *ast.Node) bool {
	if node == nil {
		return false
	}
	if r != nil && r.enclosingFnHasReturnTypeCache != nil {
		if cached, ok := r.enclosingFnHasReturnTypeCache[node]; ok {
			return cached
		}
	}
	var visited []*ast.Node
	result := false
	for cur := node; cur != nil; cur = cur.Parent {
		if r != nil && r.enclosingFnHasReturnTypeCache != nil {
			if cached, ok := r.enclosingFnHasReturnTypeCache[cur]; ok {
				result = cached
				break
			}
		}
		if ast.IsFunctionLike(cur) {
			result = cur.Type() != nil
			break
		}
		visited = append(visited, cur)
	}
	if r != nil && len(visited) > 0 {
		if r.enclosingFnHasReturnTypeCache == nil {
			r.enclosingFnHasReturnTypeCache = map[*ast.Node]bool{}
		}
		for _, anc := range visited {
			r.enclosingFnHasReturnTypeCache[anc] = result
		}
	}
	return result
}

func (r *AsyncAssertionResolver) isCallResultExplicitlyAnnotated(callNode *ast.Node) bool {
	cur := internalUtils.OutermostParenthesizedExpression(callNode)
	for cur != nil && cur.Parent != nil {
		p := cur.Parent
		switch p.Kind {
		case ast.KindVariableDeclaration:
			vd := p.AsVariableDeclaration()
			return vd != nil && vd.Initializer == cur && vd.Type != nil
		case ast.KindPropertyDeclaration:
			pd := p.AsPropertyDeclaration()
			return pd != nil && pd.Initializer == cur && pd.Type != nil
		case ast.KindParameter:
			param := p.AsParameterDeclaration()
			return param != nil && param.Initializer == cur && param.Type != nil
		case ast.KindAsExpression:
			return p.AsAsExpression() != nil && p.AsAsExpression().Expression == cur
		case ast.KindReturnStatement:
			return r.enclosingFunctionHasReturnType(p.Parent)
		case ast.KindArrowFunction:
			af := p.AsArrowFunction()
			return af != nil && af.Body == cur && af.Type != nil
		case ast.KindBinaryExpression:
			bin := p.AsBinaryExpression()
			if bin == nil {
				return false
			}
			if internalUtils.IsCommaOperator(p) && bin.Right == cur {
				cur = internalUtils.OutermostParenthesizedExpression(p)
				continue
			}
			if bin.Right == cur && bin.OperatorToken != nil {
				switch bin.OperatorToken.Kind {
				case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken, ast.KindQuestionQuestionToken:
					cur = internalUtils.OutermostParenthesizedExpression(p)
					continue
				}
			}
			return false
		case ast.KindConditionalExpression:
			cond := p.AsConditionalExpression()
			if cond != nil && (cond.WhenTrue == cur || cond.WhenFalse == cur) {
				cur = internalUtils.OutermostParenthesizedExpression(p)
				continue
			}
			return false
		default:
			return false
		}
	}
	return false
}

func directInvocationOuterCall(callNode *ast.Node) *ast.CallExpression {
	outer := internalUtils.OutermostParenthesizedExpression(callNode)
	if outer == nil || outer.Parent == nil || outer.Parent.Kind != ast.KindCallExpression {
		return nil
	}
	outerCall := outer.Parent.AsCallExpression()
	if outerCall == nil || outerCall.Expression != outer {
		return nil
	}
	return outerCall
}

func (r *AsyncAssertionResolver) callResultObserveModeOf(callNode *ast.Node) callResultObserveMode {
	if isCallResultDiscarded(callNode) {
		return callResultDiscarded
	}
	if r.isCallResultExplicitlyAnnotated(callNode) {
		return callResultObservedAnnotated
	}
	if outerCall := directInvocationOuterCall(callNode); outerCall != nil {
		if outerCall.Arguments != nil {
			for _, arg := range outerCall.Arguments.Nodes {
				if r.argMayObserveContextualType(arg, 0) {
					return callResultObservedInvokedStrictParams
				}
			}
		}
		return callResultObservedInvoked
	}
	return callResultObservedInferred
}

var internalAnnotationCommentFactory = &ast.NodeFactory{}

func declHasOwnInternalAnnotationInFile(decl *ast.Node, sf *ast.SourceFile) bool {
	if decl == nil || sf == nil || !ast.IsParseTreeNode(decl) {
		return false
	}
	text := sf.Text()
	for _, jsdoc := range decl.JSDoc(sf) {
		if jsdoc != nil && jsdoc.Pos() >= 0 && jsdoc.End() <= len(text) &&
			strings.Contains(text[jsdoc.Pos():jsdoc.End()], "@internal") {
			return true
		}
	}
	for commentRange := range scanner.GetLeadingCommentRanges(internalAnnotationCommentFactory, text, decl.Pos()) {
		if strings.Contains(text[commentRange.Pos():commentRange.End()], "@internal") {
			return true
		}
	}
	return false
}

// enclosingInternalDeclarationParent returns the immediately enclosing
// declaration container whose `@internal` JSDoc tag causes tsgo's
// `DeclarationTransformer` (`stripInternal: true`) to strip `decl` along with
// its container, without climbing out of an inline return `TypeLiteral` into
// an enclosing function declaration.
func enclosingInternalDeclarationParent(decl *ast.Node) *ast.Node {
	if decl == nil || decl.Parent == nil {
		return nil
	}
	p := decl.Parent
	switch decl.Kind {
	case ast.KindArrowFunction, ast.KindFunctionExpression:
		if p.Kind == ast.KindVariableDeclaration &&
			p.AsVariableDeclaration() != nil &&
			p.AsVariableDeclaration().Initializer == decl {
			return p
		}
		if p.Kind == ast.KindPropertyDeclaration &&
			p.AsPropertyDeclaration() != nil &&
			p.AsPropertyDeclaration().Initializer == decl {
			return p
		}
		return nil
	case ast.KindTypeLiteral:
		if alias := ast.WalkUpParenthesizedTypes(p); alias != nil && alias.Kind == ast.KindTypeAliasDeclaration {
			return alias
		}
		return nil
	case ast.KindVariableDeclaration:
		if p.Kind == ast.KindVariableDeclarationList && p.Parent != nil && p.Parent.Kind == ast.KindVariableStatement {
			return p.Parent
		}
		return nil
	case ast.KindExportSpecifier:
		if p.Kind == ast.KindNamedExports && p.Parent != nil && p.Parent.Kind == ast.KindExportDeclaration {
			return p.Parent
		}
		return nil
	case ast.KindParameter:
		if p.Kind == ast.KindConstructor && ast.IsParameterPropertyDeclaration(decl, p) {
			return p
		}
		return nil
	case ast.KindMethodDeclaration, ast.KindMethodSignature,
		ast.KindPropertyDeclaration, ast.KindPropertySignature,
		ast.KindGetAccessor, ast.KindSetAccessor,
		ast.KindConstructor, ast.KindEnumMember,
		ast.KindIndexSignature, ast.KindCallSignature, ast.KindConstructSignature:
		switch p.Kind {
		case ast.KindClassDeclaration, ast.KindClassExpression,
			ast.KindInterfaceDeclaration, ast.KindEnumDeclaration,
			ast.KindTypeLiteral:
			return p
		}
		return nil
	}
	if p.Kind == ast.KindModuleBlock && p.Parent != nil && p.Parent.Kind == ast.KindModuleDeclaration {
		return p.Parent
	}
	if decl.Kind == ast.KindModuleDeclaration && p.Kind == ast.KindModuleDeclaration {
		return p
	}
	return nil
}

func declHasInternalAnnotation(decl *ast.Node) bool {
	if decl == nil || !ast.IsParseTreeNode(decl) {
		return false
	}
	sf := ast.GetSourceFileOfNode(decl)
	if sf == nil {
		return false
	}
	for cur := decl; cur != nil; cur = enclosingInternalDeclarationParent(cur) {
		if declHasOwnInternalAnnotationInFile(cur, sf) {
			return true
		}
	}
	return false
}

// memberDeclIsDeprecated checks whether a property/index/signature declaration
// itself carries `@deprecated` (plus an enclosing `VariableStatement` for
// `VariableDeclaration`, or `ExportDeclaration` for `ExportSpecifier`) without
// walking up into an enclosing overload signature like
// `/** @deprecated */ declare function test(...): { status: string }`.
func memberDeclIsDeprecated(decl *ast.Node) bool {
	if decl == nil {
		return false
	}
	if ast.GetJSDocDeprecatedTag(decl) != nil {
		return true
	}
	if decl.Parent != nil && decl.Parent.Parent != nil {
		if decl.Kind == ast.KindVariableDeclaration && decl.Parent.Parent.Kind == ast.KindVariableStatement {
			return ast.GetJSDocDeprecatedTag(decl.Parent.Parent) != nil
		}
		if decl.Kind == ast.KindExportSpecifier && decl.Parent.Parent.Kind == ast.KindExportDeclaration {
			return ast.GetJSDocDeprecatedTag(decl.Parent.Parent) != nil
		}
	}
	return false
}

func (r *AsyncAssertionResolver) cachedDeclHasInternalAnnotation(decl *ast.Node) bool {
	if decl == nil || !ast.IsParseTreeNode(decl) {
		return false
	}
	if r != nil && r.declInternalCache != nil {
		if cached, ok := r.declInternalCache[decl]; ok {
			return cached
		}
	}
	sf := ast.GetSourceFileOfNode(decl)
	if sf == nil {
		return false
	}
	var chain []*ast.Node
	res := false
	for cur := decl; cur != nil; cur = enclosingInternalDeclarationParent(cur) {
		if r != nil && r.declInternalCache != nil {
			if cached, ok := r.declInternalCache[cur]; ok {
				res = cached
				break
			}
		}
		chain = append(chain, cur)
		if declHasOwnInternalAnnotationInFile(cur, sf) {
			res = true
			break
		}
	}
	if r != nil && len(chain) > 0 {
		if r.declInternalCache == nil {
			r.declInternalCache = map[*ast.Node]bool{}
		}
		for _, n := range chain {
			r.declInternalCache[n] = res
		}
	}
	return res
}

func (r *AsyncAssertionResolver) cachedSymbolHasInternalAnnotation(sym *ast.Symbol) bool {
	if sym == nil {
		return false
	}
	if r != nil && r.symbolInternalCache != nil {
		if cached, ok := r.symbolInternalCache[sym]; ok {
			return cached
		}
	}
	res := false
	for _, decl := range sym.Declarations() {
		if r.cachedDeclHasInternalAnnotation(decl) {
			res = true
			break
		}
	}
	if !res && sym.ValueDeclaration() != nil {
		res = r.cachedDeclHasInternalAnnotation(sym.ValueDeclaration())
	}
	if r != nil {
		if r.symbolInternalCache == nil {
			r.symbolInternalCache = map[*ast.Symbol]bool{}
		}
		r.symbolInternalCache[sym] = res
	}
	return res
}

func (r *AsyncAssertionResolver) cachedMemberDeclIsDeprecated(decl *ast.Node) bool {
	if decl == nil {
		return false
	}
	if r != nil && r.memberDeclDeprecatedCache != nil {
		if cached, ok := r.memberDeclDeprecatedCache[decl]; ok {
			return cached
		}
	}
	res := memberDeclIsDeprecated(decl)
	if r != nil {
		if r.memberDeclDeprecatedCache == nil {
			r.memberDeclDeprecatedCache = map[*ast.Node]bool{}
		}
		r.memberDeclDeprecatedCache[decl] = res
	}
	return res
}

func (r *AsyncAssertionResolver) cachedMemberSymbolIsDeprecated(sym *ast.Symbol) bool {
	if sym == nil {
		return false
	}
	if r != nil && r.memberSymbolDeprecatedCache != nil {
		if cached, ok := r.memberSymbolDeprecatedCache[sym]; ok {
			return cached
		}
	}
	res := false
	for _, decl := range sym.Declarations() {
		if decl != nil && decl.Kind != ast.KindBindingElement && r.cachedMemberDeclIsDeprecated(decl) {
			res = true
			break
		}
	}
	if !res && sym.ValueDeclaration() != nil && sym.ValueDeclaration().Kind != ast.KindBindingElement {
		res = r.cachedMemberDeclIsDeprecated(sym.ValueDeclaration())
	}
	if r != nil {
		if r.memberSymbolDeprecatedCache == nil {
			r.memberSymbolDeprecatedCache = map[*ast.Symbol]bool{}
		}
		r.memberSymbolDeprecatedCache[sym] = res
	}
	return res
}

func signatureIsDeprecated(tc *checker.Checker, sig *checker.Signature) bool {
	if sig == nil {
		return false
	}
	decl := sig.Declaration()
	if decl == nil {
		return false
	}
	if ast.GetJSDocDeprecatedTag(decl) != nil {
		return true
	}
	return tc != nil && tc.IsDeprecatedDeclaration(decl)
}

func (r *AsyncAssertionResolver) overloadSignaturesSameOutcome(
	cand *checker.Signature,
	resolved *checker.Signature,
	argCount int,
	argIdx int,
	allowAnyCbReturn bool,
	resultMode callResultObserveMode,
	strictParamMask uint64,
	ignoreDeprecation bool,
) bool {
	tc := r.typeChecker
	if cand == nil || resolved == nil || len(cand.TypeParameters()) > 0 || len(resolved.TypeParameters()) > 0 {
		return false
	}
	if tc.GetTypePredicateOfSignature(cand) != nil || tc.GetTypePredicateOfSignature(resolved) != nil {
		return false
	}
	if !ignoreDeprecation && signatureIsDeprecated(tc, cand) && !signatureIsDeprecated(tc, resolved) {
		// Never switch from a non-deprecated overload onto a `@deprecated` one,
		// while still allowing edits that move off a deprecated sync overload
		// onto a supported async overload.
		return false
	}
	thisA := cand.ThisParameter()
	thisB := resolved.ThisParameter()
	if (thisA != nil) != (thisB != nil) {
		return false
	}
	if thisA != nil {
		tA := tc.GetTypeOfSymbol(thisA)
		tB := tc.GetTypeOfSymbol(thisB)
		if tA == nil || tB == nil || !r.typesObservablyIdentical(tA, tB) {
			return false
		}
	}
	retA := checker.Checker_getReturnTypeOfSignature(tc, cand)
	retB := checker.Checker_getReturnTypeOfSignature(tc, resolved)
	if retA == nil || retB == nil {
		return false
	}
	switch resultMode {
	case callResultDiscarded:
		// When the call's return value is syntactically discarded (e.g. a
		// standalone `test("...", () => { ... });` expression statement), no
		// downstream expression can observe nominal aliases, intersection order,
		// or index-signature declaration order on the return type; only
		// control-flow (`never`) and TypeScript identity matter.
		if (retA.Flags()|retB.Flags())&checker.TypeFlagsNever != 0 ||
			!checker.Checker_isTypeIdenticalTo(tc, retA, retB) {
			return false
		}
	case callResultObservedAnnotated:
		if !r.typesObservablyIdenticalForAnnotated(retA, retB) {
			return false
		}
	case callResultObservedInvoked, callResultObservedInvokedStrictParams:
		strictOuterParams := resultMode == callResultObservedInvokedStrictParams
		if strictOuterParams {
			if !r.typesObservablyIdentical(retA, retB) {
				return false
			}
		} else if !r.typesObservablyIdenticalForAnnotated(retA, retB) {
			return false
		}
		sigsA := internalUtils.GetCallSignatures(tc, retA)
		sigsB := internalUtils.GetCallSignatures(tc, retB)
		if len(sigsA) == 0 || len(sigsA) != len(sigsB) {
			if !r.typesObservablyIdenticalStrictEmit(retA, retB) {
				return false
			}
		} else {
			for i := range sigsA {
				if strictOuterParams && !r.signatureThisAndParamsIdentical(sigsA[i], sigsB[i], true) {
					return false
				}
				if !r.typesObservablyIdenticalStrictEmit(
					checker.Checker_getReturnTypeOfSignature(tc, sigsA[i]),
					checker.Checker_getReturnTypeOfSignature(tc, sigsB[i]),
				) {
					return false
				}
			}
		}
	default:
		if !r.typesObservablyIdenticalStrictEmit(retA, retB) {
			return false
		}
	}
	paramsA := cand.Parameters()
	paramsB := resolved.Parameters()
	if argIdx < 0 || argIdx >= len(paramsA) || argIdx >= len(paramsB) ||
		(cand.HasRestParameter() && argIdx == len(paramsA)-1) ||
		(resolved.HasRestParameter() && argIdx == len(paramsB)-1) {
		return false
	}
	if !r.overloadCallbackParamCompatibleForAsync(paramsA[argIdx], paramsB[argIdx], allowAnyCbReturn, strictParamBit(strictParamMask, argIdx)) {
		return false
	}
	return r.overloadSiblingParamsIdentical(cand, resolved, argCount, argIdx, strictParamMask)
}

func (r *AsyncAssertionResolver) summarizeOverloadList(
	entries []indexedOverload,
	argCount int,
	argIdx int,
	hasSpread bool,
	resultMode callResultObserveMode,
	strictParamMask uint64,
) *overloadSummary {
	sum := &overloadSummary{
		firstDiffOrder:       -1,
		firstVoidDiffOrder:   -1,
		firstAnyDepDiffOrder: -1,
		firstVoidAnyDepDiff:  -1,
	}
	if len(entries) == 0 {
		sum.allEquivalent = true
		sum.allVoidEquivalent = true
		sum.allAnyDepEquivalent = true
		sum.allVoidAnyDepEquivalent = true
		return sum
	}
	if hasSpread {
		sum.firstDiffOrder = entries[0].order
		sum.firstVoidDiffOrder = entries[0].order
		sum.firstAnyDepDiffOrder = entries[0].order
		sum.firstVoidAnyDepDiff = entries[0].order
		return sum
	}
	first := entries[0].sig
	if !r.overloadSignaturesSameOutcome(first, first, argCount, argIdx, true, resultMode, strictParamMask, true) {
		sum.firstDiffOrder = entries[0].order
		sum.firstVoidDiffOrder = entries[0].order
		sum.firstAnyDepDiffOrder = entries[0].order
		sum.firstVoidAnyDepDiff = entries[0].order
		return sum
	}
	firstDep := signatureIsDeprecated(r.typeChecker, first)
	for k := 1; k < len(entries); k++ {
		depDiffers := signatureIsDeprecated(r.typeChecker, entries[k].sig) != firstDep
		if sum.firstAnyDepDiffOrder < 0 && !r.overloadSignaturesSameOutcome(entries[k].sig, first, argCount, argIdx, false, resultMode, strictParamMask, true) {
			sum.firstAnyDepDiffOrder = entries[k].order
			if sum.firstDiffOrder < 0 {
				sum.firstDiffOrder = entries[k].order
			}
			if sum.firstVoidAnyDepDiff < 0 && !r.overloadSignaturesSameOutcome(entries[k].sig, first, argCount, argIdx, true, resultMode, strictParamMask, true) {
				sum.firstVoidAnyDepDiff = entries[k].order
				if sum.firstVoidDiffOrder < 0 {
					sum.firstVoidDiffOrder = entries[k].order
				}
			}
		} else if sum.firstVoidAnyDepDiff < 0 && !r.overloadSignaturesSameOutcome(entries[k].sig, first, argCount, argIdx, true, resultMode, strictParamMask, true) {
			sum.firstVoidAnyDepDiff = entries[k].order
			if sum.firstVoidDiffOrder < 0 {
				sum.firstVoidDiffOrder = entries[k].order
			}
		}
		if depDiffers {
			if sum.firstDiffOrder < 0 {
				sum.firstDiffOrder = entries[k].order
			}
			if sum.firstVoidDiffOrder < 0 {
				sum.firstVoidDiffOrder = entries[k].order
			}
		}
		if sum.firstDiffOrder >= 0 && sum.firstVoidDiffOrder >= 0 &&
			sum.firstAnyDepDiffOrder >= 0 && sum.firstVoidAnyDepDiff >= 0 {
			return sum
		}
	}
	if sum.firstDiffOrder < 0 {
		sum.allEquivalent = true
	}
	if sum.firstVoidDiffOrder < 0 {
		sum.allVoidEquivalent = true
	}
	if sum.firstAnyDepDiffOrder < 0 {
		sum.allAnyDepEquivalent = true
	}
	if sum.firstVoidAnyDepDiff < 0 {
		sum.allVoidAnyDepEquivalent = true
	}
	return sum
}

func (sum *overloadSummary) equivalenceFor(allowAnyCbReturn bool, resolvedDeprecated bool) (allEq bool, firstDiff int) {
	if resolvedDeprecated {
		if allowAnyCbReturn {
			return sum.allVoidAnyDepEquivalent, sum.firstVoidAnyDepDiff
		}
		return sum.allAnyDepEquivalent, sum.firstAnyDepDiffOrder
	}
	if allowAnyCbReturn {
		return sum.allVoidEquivalent, sum.firstVoidDiffOrder
	}
	return sum.allEquivalent, sum.firstDiffOrder
}

// ensureFirstStrictParamDiffs scans `list.entries` once per `*overloadList` to
// record the earliest candidate order where each parameter position `j < 64`
// diverges from `entries[0]` under strict declaration-emit comparison
// (separately tracking `allowAnyCbReturn` false/true for the callback slot).
// Call sites with arbitrary `strictParamMask` bit combinations can then derive
// the exact first differing order in O(min(argCount, 64)) without rescanning
// the overload list.
func (list *overloadList) ensureFirstStrictParamDiffs(r *AsyncAssertionResolver, argCount int, argIdx int) {
	if list.computedParamDiffs {
		return
	}
	list.computedParamDiffs = true
	list.firstStrictCbDiff = -1
	list.firstStrictCbVoidDiff = -1
	n := min(argCount, 64)
	if n <= 0 || len(list.entries) <= 1 || r == nil || r.typeChecker == nil {
		return
	}
	tc := r.typeChecker
	first := list.entries[0].sig
	if first == nil || len(first.TypeParameters()) > 0 {
		return
	}
	firstParams := first.Parameters()
	firstTypes := make([]*checker.Type, n)
	firstOpt := make([]bool, n)
	firstValid := make([]bool, n)
	diffs := make([]int, n)
	unresolved := 0
	for j := range n {
		diffs[j] = -1
		if j == argIdx {
			continue
		}
		if j < len(firstParams) && (!first.HasRestParameter() || j != len(firstParams)-1) {
			if p0 := tc.GetTypeOfSymbol(firstParams[j]); p0 != nil {
				firstTypes[j] = p0
				firstOpt[j] = isOptionalParamSymbol(firstParams[j])
				firstValid[j] = true
			}
		}
		unresolved++
	}
	trackCb := argIdx >= 0 && argIdx < n
	firstCbValid := trackCb && argIdx < len(firstParams) && (!first.HasRestParameter() || argIdx != len(firstParams)-1)
	if trackCb {
		unresolved += 2
	}
	for k := 1; k < len(list.entries) && unresolved > 0; k++ {
		sig := list.entries[k].sig
		order := list.entries[k].order
		if sig == nil || sig == first || len(sig.TypeParameters()) > 0 {
			continue
		}
		params := sig.Parameters()
		if trackCb && (list.firstStrictCbDiff < 0 || list.firstStrictCbVoidDiff < 0) {
			cbValid := firstCbValid && argIdx < len(params) && (!sig.HasRestParameter() || argIdx != len(params)-1)
			if !cbValid {
				if list.firstStrictCbDiff < 0 {
					list.firstStrictCbDiff = order
					unresolved--
				}
				if list.firstStrictCbVoidDiff < 0 {
					list.firstStrictCbVoidDiff = order
					unresolved--
				}
			} else if params[argIdx] != firstParams[argIdx] {
				if list.firstStrictCbDiff < 0 && !r.overloadCallbackParamCompatibleForAsync(params[argIdx], firstParams[argIdx], false, true) {
					list.firstStrictCbDiff = order
					unresolved--
				}
				if list.firstStrictCbVoidDiff < 0 && !r.overloadCallbackParamCompatibleForAsync(params[argIdx], firstParams[argIdx], true, true) {
					list.firstStrictCbVoidDiff = order
					unresolved--
				}
			}
		}
		for j := range n {
			if j == argIdx || diffs[j] >= 0 {
				continue
			}
			if !firstValid[j] || j >= len(params) || (sig.HasRestParameter() && j == len(params)-1) {
				diffs[j] = order
				unresolved--
				continue
			}
			pk := tc.GetTypeOfSymbol(params[j])
			if pk == nil || isOptionalParamSymbol(params[j]) != firstOpt[j] {
				diffs[j] = order
				unresolved--
				continue
			}
			if pk != firstTypes[j] && !r.typesObservablyIdenticalStrictEmit(pk, firstTypes[j]) {
				diffs[j] = order
				unresolved--
			}
		}
	}
	list.firstStrictParamDiff = diffs
}

// equivalenceFor queries whether all relevant entries in `list` are equivalent
// for `(resultMode, strictParamMask)` in O(min(argCount, 64)) after at most one
// relaxed pass per `resultMode` and one per-parameter strict-diff pass per
// `*overloadList`.
func (list *overloadList) equivalenceFor(
	r *AsyncAssertionResolver,
	argCount int,
	argIdx int,
	hasSpread bool,
	resultMode callResultObserveMode,
	strictParamMask uint64,
	allowAnyCbReturn bool,
	resolvedDeprecated bool,
	checkAllCandidates bool,
	resolvedOrder int,
) (allEq bool, firstDiff int) {
	if list == nil || len(list.entries) == 0 {
		return true, -1
	}
	if hasSpread {
		return false, list.entries[0].order
	}
	relaxedSum := list.relaxedSummaries[resultMode]
	if relaxedSum == nil {
		relaxedSum = r.summarizeOverloadList(list.entries, argCount, argIdx, false, resultMode, 0)
		if list.relaxedSummaries == nil {
			list.relaxedSummaries = map[callResultObserveMode]*overloadSummary{}
		}
		list.relaxedSummaries[resultMode] = relaxedSum
	}
	relAllEq, relFirstDiff := relaxedSum.equivalenceFor(allowAnyCbReturn, resolvedDeprecated)
	if strictParamMask == 0 {
		return relAllEq, relFirstDiff
	}
	if !relAllEq && (checkAllCandidates || resolvedOrder < 0 || relFirstDiff < 0 || resolvedOrder > relFirstDiff) {
		return relAllEq, relFirstDiff
	}
	list.ensureFirstStrictParamDiffs(r, argCount, argIdx)
	firstDiff = relFirstDiff
	updateFirstDiff := func(order int) {
		if order >= 0 && (firstDiff < 0 || order < firstDiff) {
			firstDiff = order
		}
	}
	if argIdx >= 0 && argIdx < len(list.firstStrictParamDiff) && strictParamBit(strictParamMask, argIdx) {
		if allowAnyCbReturn {
			updateFirstDiff(list.firstStrictCbVoidDiff)
		} else {
			updateFirstDiff(list.firstStrictCbDiff)
		}
	}
	for j, order := range list.firstStrictParamDiff {
		if j == argIdx || order < 0 {
			continue
		}
		if strictParamBit(strictParamMask, j) {
			updateFirstDiff(order)
		}
	}
	return firstDiff < 0, firstDiff
}

func (r *AsyncAssertionResolver) buildOverloadTable(
	key overloadTableKey,
	callSigs []*checker.Signature,
	fnType *checker.Type,
) *overloadTable {
	tc := r.typeChecker
	reordered := checker.Checker_reorderCandidates(tc, callSigs, key.callChainFlags)
	table := &overloadTable{
		orderOf:         make(map[*checker.Signature]int, len(reordered)),
		uniqueDeclOrder: make(map[*ast.Node]int, len(reordered)),
		discIdx:         -1,
		minLiteralOrder: -1,
	}
	var surviving []indexedOverload
	for i, sig := range reordered {
		if sig == nil {
			continue
		}
		if _, exists := table.orderOf[sig]; !exists {
			table.orderOf[sig] = i
		}
		if decl := sig.Declaration(); decl != nil {
			if _, exists := table.uniqueDeclOrder[decl]; !exists {
				table.uniqueDeclOrder[decl] = i
			} else {
				table.uniqueDeclOrder[decl] = -1
			}
		}
		if key.typeArgCount > 0 {
			tp := sig.TypeParameters()
			if key.typeArgCount > len(tp) || key.typeArgCount < minRequiredTypeArgs(sig) {
				continue
			}
		}
		params := sig.Parameters()
		if !key.hasSpread {
			if key.argCount < checker.Checker_getMinArgumentCount(tc, sig) {
				continue
			}
			if key.argCount > len(params) && !sig.HasRestParameter() {
				continue
			}
			if len(sig.TypeParameters()) == 0 && key.argIdx < len(params) &&
				(!sig.HasRestParameter() || key.argIdx != len(params)-1) {
				if paramTypeNeverAcceptsFunction(tc, fnType, tc.GetTypeOfSymbol(params[key.argIdx])) {
					continue
				}
			}
		}
		surviving = append(surviving, indexedOverload{sig: sig, order: i})
	}
	if len(surviving) == 0 {
		return table
	}
	table.allSurviving = &overloadList{entries: surviving}
	// Index literal-discriminated candidates ONCE per callee shape by grouping
	// overloads that share the same `(paramType, optional)` type BEFORE
	// inspecting union members (avoiding O(overloads * unionWidth) CPU and
	// memory when overloads share a union alias or have many wide unions).
	if !key.hasSpread && key.argCount > 1 {
		maxLinks := max(4096, 8*len(surviving))
		unitLiteralCache := map[*checker.Type]bool{}
		bestIdx := -1
		bestDistinct := 0
		bestMaxBucket := 0
		bestCovered := 0
		for j := range key.argCount {
			if j == key.argIdx {
				continue
			}
			groupSizes := map[literalParamGroupKey]int{}
			var colGroupOrder []literalParamGroupKey
			for _, entry := range surviving {
				sig := entry.sig
				if len(sig.TypeParameters()) > 0 {
					continue
				}
				params := sig.Parameters()
				if j >= len(params) || (sig.HasRestParameter() && j == len(params)-1) {
					continue
				}
				paramType := tc.GetTypeOfSymbol(params[j])
				if paramType == nil || (paramType.Flags()&checker.TypeFlagsUnion == 0 && !isNonEnumUnitLiteralPart(paramType)) {
					continue
				}
				gk := literalParamGroupKey{
					paramType: paramType,
					optional:  isOptionalParamSymbol(params[j]),
				}
				if groupSizes[gk] == 0 {
					colGroupOrder = append(colGroupOrder, gk)
				}
				groupSizes[gk]++
			}
			if len(colGroupOrder) == 0 {
				continue
			}
			bucketCounts := map[*checker.Type]int{}
			maxBucket := 0
			covered := 0
			scannedParts := 0
			totalLinks := 0
			tooWide := false
			for _, gk := range colGroupOrder {
				count := groupSizes[gk]
				parts := internalUtils.UnionTypeParts(gk.paramType)
				isLit, known := unitLiteralCache[gk.paramType]
				if !known {
					if len(parts) == 0 {
						unitLiteralCache[gk.paramType] = false
						continue
					}
					isLit = true
					for _, part := range parts {
						scannedParts++
						if scannedParts > maxLinks {
							tooWide = true
							break
						}
						if !isNonEnumUnitLiteralPart(part) {
							isLit = false
							break
						}
					}
					if tooWide {
						break
					}
					unitLiteralCache[gk.paramType] = isLit
				}
				if !isLit {
					continue
				}
				covered += count
				hasUndef := false
				for _, part := range parts {
					if unit := canonicalUnitType(tc, part); unit != nil {
						if unit.Flags()&checker.TypeFlagsUndefined != 0 {
							hasUndef = true
						}
						totalLinks++
						if totalLinks > maxLinks {
							tooWide = true
							break
						}
						bucketCounts[unit] += count
						if bucketCounts[unit] > maxBucket {
							maxBucket = bucketCounts[unit]
						}
					}
				}
				if tooWide {
					break
				}
				if !hasUndef && gk.optional {
					undef := tc.GetUndefinedType()
					totalLinks++
					if totalLinks > maxLinks {
						tooWide = true
						break
					}
					bucketCounts[undef] += count
					if bucketCounts[undef] > maxBucket {
						maxBucket = bucketCounts[undef]
					}
				}
			}
			if tooWide || covered == 0 {
				continue
			}
			distinct := len(bucketCounts)
			if bestIdx < 0 ||
				distinct > bestDistinct ||
				(distinct == bestDistinct && (maxBucket < bestMaxBucket || (maxBucket == bestMaxBucket && covered > bestCovered))) {
				bestIdx = j
				bestDistinct = distinct
				bestMaxBucket = maxBucket
				bestCovered = covered
			}
		}
		if bestIdx >= 0 {
			table.discIdx = bestIdx
			table.byLiteral = map[*checker.Type][]*literalParamGroup{}
			groupMap := map[literalParamGroupKey]*literalParamGroup{}
			var groupOrder []literalParamGroupKey
			var fallbackEntries []indexedOverload
			for _, entry := range surviving {
				sig := entry.sig
				if len(sig.TypeParameters()) == 0 {
					params := sig.Parameters()
					if bestIdx < len(params) && (!sig.HasRestParameter() || bestIdx != len(params)-1) {
						paramType := tc.GetTypeOfSymbol(params[bestIdx])
						if unitLiteralCache[paramType] {
							if table.minLiteralOrder < 0 || entry.order < table.minLiteralOrder {
								table.minLiteralOrder = entry.order
							}
							table.literalEntryCount++
							gk := literalParamGroupKey{
								paramType: paramType,
								optional:  isOptionalParamSymbol(params[bestIdx]),
							}
							grp := groupMap[gk]
							if grp == nil {
								grp = &literalParamGroup{list: &overloadList{}}
								groupMap[gk] = grp
								groupOrder = append(groupOrder, gk)
							}
							grp.list.entries = append(grp.list.entries, entry)
							continue
						}
					}
				}
				fallbackEntries = append(fallbackEntries, entry)
			}
			for _, gk := range groupOrder {
				grp := groupMap[gk]
				hasUndef := false
				for _, part := range internalUtils.UnionTypeParts(gk.paramType) {
					if unit := canonicalUnitType(tc, part); unit != nil {
						if unit.Flags()&checker.TypeFlagsUndefined != 0 {
							hasUndef = true
						}
						table.byLiteral[unit] = append(table.byLiteral[unit], grp)
					}
				}
				if !hasUndef && gk.optional {
					undef := tc.GetUndefinedType()
					table.byLiteral[undef] = append(table.byLiteral[undef], grp)
				}
			}
			table.fallback = &overloadList{entries: fallbackEntries}
			return table
		}
	}
	table.fallback = table.allSurviving
	return table
}

func (r *AsyncAssertionResolver) overloadListHasConflict(
	list *overloadList,
	resolvedKey *checker.Signature,
	resolvedOrder int,
	resolvedDeprecated bool,
	checkAllCandidates bool,
	args []*ast.Node,
	argIdx int,
	skipIdx int,
	hasSpread bool,
	allowAnyCbReturn bool,
	resultMode callResultObserveMode,
	strictParamMask uint64,
) bool {
	if list == nil || len(list.entries) == 0 {
		return false
	}
	if !checkAllCandidates && resolvedOrder >= 0 && list.entries[0].order >= resolvedOrder {
		return false
	}
	allEq, firstDiff := list.equivalenceFor(r, len(args), argIdx, hasSpread, resultMode, strictParamMask, allowAnyCbReturn, resolvedDeprecated, checkAllCandidates, resolvedOrder)
	if !hasSpread && (allEq || (!checkAllCandidates && resolvedOrder >= 0 && firstDiff >= 0 && resolvedOrder <= firstDiff)) {
		if r.overloadSignaturesSameOutcome(list.entries[0].sig, resolvedKey, len(args), argIdx, allowAnyCbReturn, resultMode, strictParamMask, false) {
			return false
		}
	}
	if len(list.entries) > maxPerCallOverloadProbe {
		return true
	}
	for _, entry := range list.entries {
		if entry.sig == nil || entry.sig == resolvedKey || (resolvedOrder >= 0 && entry.order == resolvedOrder) {
			continue
		}
		if !checkAllCandidates && resolvedOrder >= 0 && entry.order >= resolvedOrder {
			break
		}
		if !hasSpread && r.overloadSignaturesSameOutcome(entry.sig, resolvedKey, len(args), argIdx, allowAnyCbReturn, resultMode, strictParamMask, false) {
			continue
		}
		if hasSpread || !r.candidateRejectedByLiteralSibling(entry.sig, args, argIdx, skipIdx) {
			return true
		}
	}
	return false
}

func (r *AsyncAssertionResolver) candidateRejectedByLiteralSibling(
	sig *checker.Signature,
	args []*ast.Node,
	argIdx int,
	skipIdx int,
) bool {
	if len(sig.TypeParameters()) > 0 {
		return false
	}
	tc := r.typeChecker
	params := sig.Parameters()
	for j, arg := range args {
		if j == argIdx || j == skipIdx || arg == nil || j >= len(params) {
			continue
		}
		if sig.HasRestParameter() && j == len(params)-1 {
			break
		}
		if !r.isContextInsensitiveSiblingArg(arg) {
			continue
		}
		argType := tc.GetTypeAtLocation(arg)
		paramType := tc.GetTypeOfSymbol(params[j])
		if argType == nil || paramType == nil {
			continue
		}
		if isOptionalParamSymbol(params[j]) && argType.Flags()&checker.TypeFlagsUndefined != 0 {
			continue
		}
		if !checker.Checker_isTypeAssignableTo(tc, argType, paramType) {
			return true
		}
	}
	return false
}

// overloadSelectionChangesOnAsync reports whether converting `fnParen` to
// `async` could cause an overloaded call expression to resolve to a different
// overload (either reordered earlier by TypeScript's `reorderCandidates`, or
// winning the subtype pass when a sibling argument is `any`) with a different
// return type or different sibling parameter types.
func (r *AsyncAssertionResolver) overloadSelectionChangesOnAsync(
	fnParen *ast.Node,
	fnType *checker.Type,
	fnRetType *checker.Type,
	allowAnyCbReturn bool,
) bool {
	if r == nil || r.typeChecker == nil || fnParen == nil || fnParen.Parent == nil ||
		fnParen.Parent.Kind != ast.KindCallExpression {
		return false
	}
	callNode := fnParen.Parent
	call := callNode.AsCallExpression()
	if call == nil || call.Arguments == nil {
		return false
	}
	args := call.Arguments.Nodes
	argIdx := -1
	hasSpread := false
	for i, arg := range args {
		if arg == fnParen {
			argIdx = i
		}
		if arg != nil && arg.Kind == ast.KindSpreadElement {
			hasSpread = true
		}
	}
	if argIdx < 0 {
		return false
	}
	tc := r.typeChecker
	calleeType := tc.GetTypeAtLocation(call.Expression)
	if calleeType == nil {
		return false
	}
	var callChainFlags checker.SignatureFlags
	if ast.IsOptionalChain(callNode) {
		if nonNull := tc.GetNonNullableType(calleeType); nonNull != nil && nonNull != calleeType {
			if ast.IsOutermostOptionalChain(callNode) {
				callChainFlags = checker.SignatureFlagsIsOuterCallChain
			} else {
				callChainFlags = checker.SignatureFlagsIsInnerCallChain
			}
			calleeType = nonNull
		}
	}
	callSigs := internalUtils.GetCallSignatures(tc, calleeType)
	if len(callSigs) == 0 {
		return false
	}
	resolvedSig := checker.Checker_getResolvedSignature(tc, callNode, nil, checker.CheckModeNormal)
	if resolvedSig == nil {
		return false
	}
	typeArgCount := 0
	if call.TypeArguments != nil {
		typeArgCount = len(call.TypeArguments.Nodes)
	}
	if r.genericCallInferenceChangesOnAsync(callNode, resolvedSig, argIdx, typeArgCount, fnRetType) {
		return true
	}
	if len(callSigs) <= 1 {
		return false
	}
	// If `resolvedSig` does not remain a `subtypeRelation` (Pass 1) winner
	// after `fn` becomes `async`, a later overload could win Pass 1 (or win
	// Pass 2 via `reorderCandidates`).
	checkAllCandidates := hasSpread || !r.resolvedSigStaysSubtypeAfterAsync(resolvedSig, args, argIdx, typeArgCount, fnType, fnRetType)
	// Unwrap call-site generic instantiations (`Target()` with type parameters)
	// while keeping instantiated generic-interface members distinct (e.g.
	// `Cleanup<A, B> & Cleanup<C, D>` share a non-generic `Target()`).
	resolvedKey := resolvedSig
	if target := resolvedSig.Target(); target != nil && len(target.TypeParameters()) > 0 {
		resolvedKey = target
	}
	resultMode := r.callResultObserveModeOf(callNode)
	strictParamMask := r.strictParamMaskForCall(args, argIdx)
	key := overloadTableKey{
		calleeType:     calleeType,
		callChainFlags: callChainFlags,
		argCount:       len(args),
		typeArgCount:   typeArgCount,
		argIdx:         argIdx,
		hasSpread:      hasSpread,
	}
	var table *overloadTable
	if r.overloadTableCache != nil {
		table = r.overloadTableCache[key]
	}
	if table == nil {
		table = r.buildOverloadTable(key, callSigs, fnType)
		if r.overloadTableCache == nil {
			r.overloadTableCache = map[overloadTableKey]*overloadTable{}
		}
		r.overloadTableCache[key] = table
	}
	resolvedOrder, ok := table.orderOf[resolvedKey]
	if !ok {
		if decl := resolvedKey.Declaration(); decl != nil {
			if idx, exists := table.uniqueDeclOrder[decl]; exists && idx >= 0 {
				resolvedOrder = idx
				ok = true
			}
		}
	}
	if !ok {
		resolvedOrder = -1
	}
	if !checkAllCandidates && resolvedOrder == 0 {
		return false
	}
	if table.allSurviving == nil || len(table.allSurviving.entries) == 0 {
		return false
	}
	// Fast path: if every relevant candidate in the entire overload table shares
	// the exact same return type, `this` parameter, sibling parameter types, and
	// compatible callback parameter shape as `resolvedKey`, switching between
	// them cannot change typing (even for computed arguments like
	// `test(getTitle(), ...)` or large equivalent buckets).
	resolvedDeprecated := signatureIsDeprecated(tc, resolvedKey)
	allSurvivingEq, allSurvivingFirstDiff := table.allSurviving.equivalenceFor(r, len(args), argIdx, hasSpread, resultMode, strictParamMask, allowAnyCbReturn, resolvedDeprecated, checkAllCandidates, resolvedOrder)
	if !hasSpread && (allSurvivingEq || (!checkAllCandidates && resolvedOrder >= 0 && allSurvivingFirstDiff >= 0 && resolvedOrder <= allSurvivingFirstDiff)) {
		if r.overloadSignaturesSameOutcome(table.allSurviving.entries[0].sig, resolvedKey, len(args), argIdx, allowAnyCbReturn, resultMode, strictParamMask, false) {
			return false
		}
	}
	if r.overloadListHasConflict(table.fallback, resolvedKey, resolvedOrder, resolvedDeprecated, checkAllCandidates, args, argIdx, -1, hasSpread, allowAnyCbReturn, resultMode, strictParamMask) {
		return true
	}
	if table.discIdx >= 0 && len(table.byLiteral) > 0 &&
		(checkAllCandidates || resolvedOrder < 0 || table.minLiteralOrder < resolvedOrder) {
		discArg := args[table.discIdx]
		if !r.isContextInsensitiveSiblingArg(discArg) {
			if checkAllCandidates && table.literalEntryCount == 1 && table.minLiteralOrder == resolvedOrder {
				return false
			}
			return true
		}
		argType := tc.GetTypeAtLocation(discArg)
		if argType == nil {
			return true
		}
		argParts := internalUtils.UnionTypeParts(argType)
		if len(argParts) > maxPerCallOverloadProbe {
			return true
		}
		strictNull := r.isStrictNullChecksEnabled()
		for _, part := range argParts {
			if part == nil {
				continue
			}
			if !strictNull && part.Flags()&checker.TypeFlagsNullable != 0 {
				return true
			}
			if isNonEnumUnitLiteralPart(part) {
				groups := table.byLiteral[canonicalUnitType(tc, part)]
				if len(groups) > maxPerCallOverloadProbe {
					return true
				}
				for _, grp := range groups {
					if r.overloadListHasConflict(grp.list, resolvedKey, resolvedOrder, resolvedDeprecated, checkAllCandidates, args, argIdx, table.discIdx, hasSpread, allowAnyCbReturn, resultMode, strictParamMask) {
						return true
					}
				}
				continue
			}
			// Non-literal primitive types (`string`, `number`, `bigint`, `symbol`)
			// are never assignable to unit literal parameters.
			const nonMatchingPrimitives = checker.TypeFlagsString | checker.TypeFlagsNumber |
				checker.TypeFlagsBigInt | checker.TypeFlagsESSymbol
			if part.Flags()&nonMatchingPrimitives != 0 {
				continue
			}
			// `any`, `never`, `void`, enums, generics, or objects could match a literal arm.
			if checkAllCandidates && table.literalEntryCount == 1 && table.minLiteralOrder == resolvedOrder {
				continue
			}
			return true
		}
	}
	return false
}

func (r *AsyncAssertionResolver) hasNonPromiseSyncReturnType(fn *ast.Node) bool {
	if fn == nil {
		return false
	}
	// Check explicit typed variable annotation: `const cb: () => number = () => { ... }`.
	fnOuter := internalUtils.OutermostTransparentExpression(fn)
	if fnOuter != nil && fnOuter.Parent != nil && fnOuter.Parent.Kind == ast.KindVariableDeclaration &&
		fnOuter.Parent.AsVariableDeclaration().Initializer == fnOuter {
		if vdType := fnOuter.Parent.AsVariableDeclaration().Type; vdType != nil && vdType.Kind == ast.KindFunctionType {
			if r.hasNonPromiseReturnTypeAnnotation(vdType) {
				return true
			}
		}
	}
	// Check inferred return type, contextual callback parameter type, and
	// overload stability when TypeChecker is available.
	if r != nil && r.typeChecker != nil {
		var fnType *checker.Type
		var fnSig *checker.Signature
		var fnRetType *checker.Type
		if ft := r.typeChecker.GetTypeAtLocation(fn); ft != nil {
			fnType = ft
			for _, sig := range internalUtils.GetCallSignatures(r.typeChecker, ft) {
				retType := checker.Checker_getReturnTypeOfSignature(r.typeChecker, sig)
				if isNonVoidNonPromiseType(r.typeChecker, fn, retType) {
					return true
				}
				if !r.hasValidAwaitedType(retType) {
					return true
				}
				if fnSig == nil {
					fnSig = sig
					fnRetType = retType
				}
			}
		}
		if fnParen := internalUtils.OutermostParenthesizedExpression(fn); fnParen != nil {
			if ctxType := checker.Checker_getContextualType(r.typeChecker, fnParen, checker.ContextFlagsNone); ctxType != nil {
				if r.contextualTypeRejectsAsyncCallback(fnType, fnSig, fnRetType, ctxType) {
					return true
				}
			}
			noValueReturn := fn.Body() != nil && fn.Body().Kind == ast.KindBlock &&
				r.getSyncFnReturnSummary(fn).valueReturnCount == 0
			if r.overloadSelectionChangesOnAsync(fnParen, fnType, fnRetType, noValueReturn) {
				return true
			}
		}
	}
	return false
}

func (r *AsyncAssertionResolver) getSyncFnReturnSummary(fn *ast.Node) syncFnReturnSummary {
	if fn == nil {
		return syncFnReturnSummary{}
	}
	if r != nil && r.syncFnReturnCache != nil {
		if cached, ok := r.syncFnReturnCache[fn]; ok {
			return cached
		}
	}
	var summary syncFnReturnSummary
	body := fn.Body()
	if body != nil && body.Kind == ast.KindBlock {
		var visit func(*ast.Node)
		visit = func(node *ast.Node) {
			if node == nil || ast.IsTypeNode(node) {
				return
			}
			if node != body && (testFramework.IsFunction(node) || node.Kind == ast.KindClassStaticBlockDeclaration) {
				return
			}
			if node.Kind == ast.KindReturnStatement {
				ret := node.AsReturnStatement()
				if ret == nil || ret.Expression == nil {
					return
				}
				summary.valueReturnCount++
				if !r.isLikelyAsyncReturnExpr(ret.Expression) {
					summary.unrelatedCount++
					if summary.unrelatedCount == 1 {
						summary.unrelatedOnly = ret.Expression
					}
				}
				return
			}
			node.ForEachChild(func(child *ast.Node) bool {
				visit(child)
				return summary.unrelatedCount > 1 && summary.valueReturnCount > 0
			})
		}
		visit(body)
	}
	if r != nil {
		if r.syncFnReturnCache == nil {
			r.syncFnReturnCache = map[*ast.Node]syncFnReturnSummary{}
		}
		r.syncFnReturnCache[fn] = summary
	}
	return summary
}

// hasUnrelatedSyncReturn reports whether a synchronous function returns a
// non-async value other than `reportNode` itself (e.g. `return 1` or
// `return Promise.withResolvers()`), which adding `async` would wrap in a Promise.
func (r *AsyncAssertionResolver) hasUnrelatedSyncReturn(fn *ast.Node, reportNode *ast.Node) bool {
	summary := r.getSyncFnReturnSummary(fn)
	return summary.unrelatedCount > 1 ||
		(summary.unrelatedCount == 1 && internalUtils.SkipAssertionsAndParens(summary.unrelatedOnly) != internalUtils.SkipAssertionsAndParens(reportNode))
}

func (r *AsyncAssertionResolver) hasRequiredGlobalPromiseBindingsForAsync(fn *ast.Node) bool {
	if r == nil || r.typeChecker == nil {
		return true
	}
	if r.getGlobalPromiseType() == nil {
		return false
	}
	if r.hasGlobalPromiseValueSymbol() {
		return true
	}
	// With a global `Promise<T>` interface but no global `Promise` value
	// constructor (e.g. `lib: ["ES5"]`), TypeScript only requires the
	// constructor value when:
	// - an explicit return annotation is lowered to ES5 (`target < ES2015`, TS2705), or
	// - an unannotated block-bodied async function has no value-return expression
	//   (`createPromiseReturnType`, TS2468/TS2705). Expression-bodied arrow
	//   functions always use `createPromiseType` and do not need the constructor.
	if fn.Type() != nil {
		return !r.needsES5AsyncReturnCtorCheck()
	}
	if body := fn.Body(); body != nil && body.Kind != ast.KindBlock {
		return true
	}
	return r.getSyncFnReturnSummary(fn).valueReturnCount > 0
}

func (r *AsyncAssertionResolver) isFunctionSafelyAsyncFixable(fn *ast.Node) bool {
	if ast.HasSyntacticModifier(fn, ast.ModifierFlagsAsync) {
		return true
	}
	// Only convert synchronous inline callbacks in positions where the runtime
	// itself awaits returned Promises and turns synchronous throws into
	// rejections (direct test/hook callbacks and direct native-Promise chain
	// callbacks). Standalone sync helpers, custom matchers, methods, and
	// arbitrary callbacks remain report-only until marked `async`.
	if fn.Kind != ast.KindArrowFunction && fn.Kind != ast.KindFunctionExpression {
		return false
	}
	if functionAsteriskToken(fn) != nil {
		return false
	}
	if !r.hasRequiredGlobalPromiseBindingsForAsync(fn) {
		return false
	}
	if r.hasTopLevelPromiseCollisionForDownlevelAsync() {
		return false
	}
	if r.hasExplicitNonPromiseReturnType(fn) {
		return false
	}
	if r.hasNonPromiseSyncReturnType(fn) {
		return false
	}
	if containsIdentifierNamedAwait(fn) {
		return false
	}
	if isInsideWithStatement(fn) {
		return false
	}
	if r.isInlinePromiseChainCallback(fn) {
		return true
	}
	if r.isDoneCallbackFunction(fn) {
		return false
	}
	return r.isInlineTestOrHookCallback(fn)
}

func containsIdentifierNamedAwait(fn *ast.Node) bool {
	if fn.Kind == ast.KindFunctionExpression || fn.Kind == ast.KindFunctionDeclaration {
		if n := fn.Name(); n != nil && n.Kind == ast.KindIdentifier && n.AsIdentifier().Text == "await" {
			return true
		}
	}
	found := false
	var visit func(*ast.Node)
	visit = func(node *ast.Node) {
		if node == nil || found {
			return
		}
		if node != fn {
			switch node.Kind {
			case ast.KindFunctionDeclaration:
				if n := node.Name(); n != nil && n.Kind == ast.KindIdentifier && n.AsIdentifier().Text == "await" {
					found = true
				}
				return
			case ast.KindFunctionExpression:
				return
			case ast.KindArrowFunction:
				// ArrowParameters inherit [+Await] from the enclosing function,
				// so `(x = await) => x` becomes a syntax error if the outer
				// function becomes `async`.
				for _, param := range node.Parameters() {
					visit(param)
				}
				return
			case ast.KindMethodDeclaration, ast.KindConstructor, ast.KindGetAccessor, ast.KindSetAccessor:
				if mods := node.Modifiers(); mods != nil {
					for _, mod := range mods.Nodes {
						if mod != nil && mod.Kind == ast.KindDecorator {
							visit(mod)
						}
					}
				}
				if name := node.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
					visit(name)
				}
				return
			case ast.KindTypeReference, ast.KindInterfaceDeclaration, ast.KindTypeAliasDeclaration:
				return
			}
		}
		if node.Kind == ast.KindIdentifier && node.AsIdentifier().Text == "await" {
			parent := node.Parent
			if parent != nil {
				switch parent.Kind {
				case ast.KindPropertyAccessExpression:
					if parent.AsPropertyAccessExpression().Name() == node {
						return
					}
				case ast.KindPropertyAssignment, ast.KindMethodDeclaration, ast.KindPropertyDeclaration,
					ast.KindGetAccessor, ast.KindSetAccessor:
					if parent.Name() == node {
						return
					}
				case ast.KindBindingElement:
					if parent.AsBindingElement().PropertyName == node {
						return
					}
				}
			}
			found = true
			return
		}
		node.ForEachChild(func(child *ast.Node) bool {
			visit(child)
			return found
		})
	}
	for _, param := range fn.Parameters() {
		visit(param)
	}
	visit(fn.Body())
	return found
}

func (r *AsyncAssertionResolver) containerTypeShadowFlags(cur *ast.Node) uint8 {
	if r != nil && r.typeShadowCache != nil {
		if flags, ok := r.typeShadowCache[cur]; ok {
			return flags
		}
	}
	var stmts []*ast.Node
	switch cur.Kind {
	case ast.KindBlock:
		if cur.AsBlock().Statements != nil {
			stmts = cur.AsBlock().Statements.Nodes
		}
	case ast.KindCaseBlock:
		if clauses := cur.AsCaseBlock().Clauses; clauses != nil {
			for _, clause := range clauses.Nodes {
				if clause == nil {
					continue
				}
				if cc := clause.CaseOrDefaultClauseData(); cc != nil && cc.Statements != nil {
					stmts = append(stmts, cc.Statements.Nodes...)
				}
			}
		}
	case ast.KindModuleBlock:
		if cur.AsModuleBlock().Statements != nil {
			stmts = cur.AsModuleBlock().Statements.Nodes
		}
	case ast.KindSourceFile:
		if cur.AsSourceFile().Statements != nil {
			stmts = cur.AsSourceFile().Statements.Nodes
		}
	}
	var flags uint8
	markType := func(n *ast.Node) {
		if n == nil || n.Kind != ast.KindIdentifier {
			return
		}
		switch n.AsIdentifier().Text {
		case "Promise":
			flags |= typeShadowPromise
		case "globalThis":
			flags |= typeShadowGlobalThis
		}
	}
	var markValue func(*ast.Node, bool)
	markValue = func(n *ast.Node, runtimePromiseCollision bool) {
		if n == nil {
			return
		}
		switch n.Kind {
		case ast.KindIdentifier:
			switch n.AsIdentifier().Text {
			case "Promise":
				flags |= valueShadowPromise
				if runtimePromiseCollision {
					flags |= topLevelRuntimePromiseCollision
				}
			case "globalThis":
				flags |= valueShadowGlobalThis
			}
		case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
			if elems := n.AsBindingPattern().Elements; elems != nil {
				for _, el := range elems.Nodes {
					if el != nil && el.Kind == ast.KindBindingElement {
						markValue(el.Name(), runtimePromiseCollision)
					}
				}
			}
		}
	}
	isScriptSourceFile := cur.Kind == ast.KindSourceFile && !ast.IsExternalModule(cur.AsSourceFile())
	for _, stmt := range stmts {
		if stmt == nil {
			continue
		}
		isAmbient := stmt.Flags&ast.NodeFlagsAmbient != 0 || ast.HasSyntacticModifier(stmt, ast.ModifierFlagsAmbient)
		isAmbientGlobal := isAmbient && isScriptSourceFile
		switch stmt.Kind {
		case ast.KindInterfaceDeclaration, ast.KindTypeAliasDeclaration:
			// Without a TypeChecker, source-only mode cannot know whether a
			// top-level `interface Promise<T>` without imports/exports is a
			// script global augmentation or a module-local shadow (e.g. under
			// `moduleDetection: "force"` or `NodeNext` + `"type": "module"`).
			// `declare global { interface Promise<T> }` lives inside a `global`
			// module block rather than as a top-level `Promise` declaration.
			markType(stmt.Name())
		case ast.KindClassDeclaration, ast.KindEnumDeclaration:
			markType(stmt.Name())
			if !isAmbientGlobal {
				markValue(stmt.Name(), !isAmbient)
			}
		case ast.KindModuleDeclaration:
			markType(stmt.Name())
			if !isAmbientGlobal && ast.GetModuleInstanceState(stmt) != ast.ModuleInstanceStateNonInstantiated {
				markValue(stmt.Name(), !isAmbient && ast.GetModuleInstanceState(stmt) == ast.ModuleInstanceStateInstantiated)
			}
		case ast.KindFunctionDeclaration:
			if !isAmbientGlobal {
				markValue(stmt.Name(), !isAmbient)
			}
		case ast.KindVariableStatement:
			if !isAmbientGlobal {
				if dl := stmt.AsVariableStatement().DeclarationList; dl != nil && dl.AsVariableDeclarationList().Declarations != nil {
					for _, d := range dl.AsVariableDeclarationList().Declarations.Nodes {
						if d != nil {
							markValue(d.Name(), !isAmbient)
						}
					}
				}
			}
		case ast.KindImportEqualsDeclaration:
			markType(stmt.Name())
			markValue(stmt.Name(), !stmt.AsImportEqualsDeclaration().IsTypeOnly)
		case ast.KindImportDeclaration:
			clause := stmt.AsImportDeclaration().ImportClause
			if clause == nil {
				continue
			}
			isTypeOnlyClause := clause.AsImportClause().IsTypeOnly()
			markType(clause.AsImportClause().Name())
			markValue(clause.AsImportClause().Name(), !isTypeOnlyClause)
			if nb := clause.AsImportClause().NamedBindings; nb != nil {
				switch nb.Kind {
				case ast.KindNamespaceImport:
					markType(nb.Name())
					// TypeScript's `needCollisionCheckForIdentifier` exempts
					// `ImportClause`, `ImportEqualsDeclaration`, and `ImportSpecifier`
					// when type-only, but NOT `NamespaceImport`, so even
					// `import type * as Promise from '...'` triggers TS2529 under ES5 emit.
					markValue(nb.Name(), true)
				case ast.KindNamedImports:
					if elems := nb.AsNamedImports().Elements; elems != nil {
						for _, el := range elems.Nodes {
							if el != nil {
								markType(el.Name())
								markValue(el.Name(), !isTypeOnlyClause && !el.AsImportSpecifier().IsTypeOnly)
							}
						}
					}
				}
			}
		}
	}
	// Hoisted `var` declarations inside nested control-flow statements shadow
	// the entire enclosing function/module/script scope.
	isVarScope := cur.Kind == ast.KindSourceFile || cur.Kind == ast.KindModuleBlock ||
		(cur.Kind == ast.KindBlock && cur.Parent != nil &&
			(testFramework.IsFunction(cur.Parent) || cur.Parent.Kind == ast.KindClassStaticBlockDeclaration))
	if isVarScope {
		var walkHoistedVars func(*ast.Node)
		walkHoistedVars = func(n *ast.Node) {
			if n == nil || ast.IsTypeNode(n) {
				return
			}
			if n != cur && (testFramework.IsFunction(n) || n.Kind == ast.KindClassDeclaration ||
				n.Kind == ast.KindClassExpression || n.Kind == ast.KindClassStaticBlockDeclaration ||
				n.Kind == ast.KindModuleDeclaration) {
				return
			}
			if n.Kind == ast.KindVariableDeclarationList && !ast.IsVarLet(n) && !ast.IsVarConst(n) &&
				!ast.IsVarUsing(n) && !ast.IsVarAwaitUsing(n) {
				isAmbientVar := n.Parent != nil && n.Parent.Kind == ast.KindVariableStatement &&
					(n.Parent.Flags&ast.NodeFlagsAmbient != 0 || ast.HasSyntacticModifier(n.Parent, ast.ModifierFlagsAmbient))
				if (!isAmbientVar || !isScriptSourceFile) && n.AsVariableDeclarationList().Declarations != nil {
					for _, d := range n.AsVariableDeclarationList().Declarations.Nodes {
						if d != nil {
							markValue(d.Name(), !isAmbientVar)
						}
					}
				}
				return
			}
			n.ForEachChild(func(child *ast.Node) bool {
				walkHoistedVars(child)
				return false
			})
		}
		for _, stmt := range stmts {
			if stmt != nil {
				walkHoistedVars(stmt)
			}
		}
	}
	if r != nil {
		if r.typeShadowCache == nil {
			r.typeShadowCache = map[*ast.Node]uint8{}
		}
		r.typeShadowCache[cur] = flags
	}
	return flags
}

// emitScriptTarget returns tsgo's effective emit script target from the
// program's CompilerOptions, or `ScriptTargetNone` in source-only mode where
// no tsconfig-backed TypeChecker is available.
func (r *AsyncAssertionResolver) emitScriptTarget() core.ScriptTarget {
	if r == nil || r.typeChecker == nil || r.compilerOptions == nil {
		return core.ScriptTargetNone
	}
	return r.compilerOptions.GetEmitScriptTarget()
}

// needsES5AsyncReturnCtorCheck reports whether downlevel ES5 async emit could
// use the return-type annotation's entity name as the runtime constructor
// passed to `__awaiter` (TS1055 / wrong runtime constructor).
func (r *AsyncAssertionResolver) needsES5AsyncReturnCtorCheck() bool {
	return r.emitScriptTarget() < core.ScriptTargetES2015
}

// hasTopLevelPromiseCollisionForDownlevelAsync mirrors TypeScript's
// `checkCollisionWithGlobalPromiseInGeneratedCode` (TS2529): when emitting
// downlevel async functions (`target < ES2017`, or unknown target in
// source-only mode), a top-level `Promise` declaration collides with the
// compiler-reserved `Promise` identifier used by `__awaiter`.
func (r *AsyncAssertionResolver) hasTopLevelPromiseCollisionForDownlevelAsync() bool {
	if r == nil || r.sourceFile == nil {
		return false
	}
	if r.emitScriptTarget() >= core.ScriptTargetES2017 {
		return false
	}
	return r.containerTypeShadowFlags(r.sourceFile.AsNode())&topLevelRuntimePromiseCollision != 0
}

func bindingNameContains(n *ast.Node, name string) bool {
	if n == nil {
		return false
	}
	switch n.Kind {
	case ast.KindIdentifier:
		return n.AsIdentifier().Text == name
	case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
		if elems := n.AsBindingPattern().Elements; elems != nil {
			for _, el := range elems.Nodes {
				if el != nil && el.Kind == ast.KindBindingElement && bindingNameContains(el.Name(), name) {
					return true
				}
			}
		}
	}
	return false
}

func (r *AsyncAssertionResolver) isLocallyShadowedValueForAnnotation(fn *ast.Node, ident *ast.Node, name string) bool {
	if ident == nil {
		return false
	}
	var wantFlag uint8
	switch name {
	case "Promise":
		wantFlag = valueShadowPromise
	case "globalThis":
		wantFlag = valueShadowGlobalThis
	default:
		return false
	}
	// Declarations inside `fn`'s own body (e.g. `const Promise = 1` or
	// hoisted `var Promise = 1`) are in scope for ES5 `__awaiter(..., Promise, ...)`.
	if fn != nil {
		if body := fn.Body(); body != nil && body.Kind == ast.KindBlock {
			if r.containerTypeShadowFlags(body)&wantFlag != 0 {
				return true
			}
		}
	}
	for cur := ident.Parent; cur != nil; cur = cur.Parent {
		switch cur.Kind {
		case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction,
			ast.KindMethodDeclaration, ast.KindConstructor, ast.KindGetAccessor, ast.KindSetAccessor:
			for _, param := range cur.Parameters() {
				if param != nil && bindingNameContains(param.Name(), name) {
					return true
				}
			}
			if cur.Kind == ast.KindFunctionExpression {
				if n := cur.Name(); n != nil && n.Kind == ast.KindIdentifier && n.AsIdentifier().Text == name {
					return true
				}
			}
		case ast.KindClassExpression:
			if n := cur.Name(); n != nil && n.Kind == ast.KindIdentifier && n.AsIdentifier().Text == name {
				return true
			}
		case ast.KindCatchClause:
			if vd := cur.AsCatchClause().VariableDeclaration; vd != nil && bindingNameContains(vd.Name(), name) {
				return true
			}
		case ast.KindForStatement, ast.KindForInStatement, ast.KindForOfStatement:
			if init := cur.Initializer(); init != nil && init.Kind == ast.KindVariableDeclarationList &&
				init.AsVariableDeclarationList().Declarations != nil {
				for _, d := range init.AsVariableDeclarationList().Declarations.Nodes {
					if d != nil && bindingNameContains(d.Name(), name) {
						return true
					}
				}
			}
		case ast.KindBlock, ast.KindCaseBlock, ast.KindModuleBlock, ast.KindSourceFile:
			if r.containerTypeShadowFlags(cur)&wantFlag != 0 {
				return true
			}
		}
	}
	return false
}

func (r *AsyncAssertionResolver) isLocallyShadowedTypeIdent(ident *ast.Node, name string) bool {
	if ident == nil || ident.Kind != ast.KindIdentifier || ident.AsIdentifier().Text != name {
		return true
	}
	var wantFlag uint8
	switch name {
	case "Promise":
		wantFlag = typeShadowPromise
	case "globalThis":
		wantFlag = typeShadowGlobalThis
	default:
		return false
	}
	for cur := ident.Parent; cur != nil; cur = cur.Parent {
		switch cur.Kind {
		case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction,
			ast.KindMethodDeclaration, ast.KindMethodSignature, ast.KindCallSignature,
			ast.KindConstructSignature, ast.KindFunctionType, ast.KindConstructorType,
			ast.KindClassDeclaration, ast.KindClassExpression,
			ast.KindInterfaceDeclaration, ast.KindTypeAliasDeclaration:
			for _, tp := range cur.TypeParameters() {
				if tp != nil && tp.Name() != nil && tp.Name().Kind == ast.KindIdentifier && tp.Name().AsIdentifier().Text == name {
					return true
				}
			}
		}
		if cur.Kind == ast.KindClassExpression {
			if n := cur.Name(); n != nil && n.Kind == ast.KindIdentifier && n.AsIdentifier().Text == name {
				return true
			}
		}
		switch cur.Kind {
		case ast.KindBlock, ast.KindCaseBlock, ast.KindModuleBlock, ast.KindSourceFile:
			if r.containerTypeShadowFlags(cur)&wantFlag != 0 {
				return true
			}
		}
	}
	return false
}

func (r *AsyncAssertionResolver) hasNonPromiseReturnTypeAnnotation(fn *ast.Node) bool {
	if fn == nil {
		return false
	}
	retType := fn.Type()
	if retType == nil {
		return false
	}
	// Under `target >= ES2015`, TypeScript does not emit the annotation's entity
	// name as `__awaiter`'s Promise constructor (no TS1055), so type aliases
	// like `type Task<T> = Promise<T>` compile and run safely as long as the
	// resolved type is a global `Promise<T>` reference with a valid awaited type.
	if !r.needsES5AsyncReturnCtorCheck() {
		if globalPromise := r.getGlobalPromiseType(); globalPromise != nil {
			t := r.typeChecker.GetTypeFromTypeNode(retType)
			return t == nil || t.ObjectFlags()&checker.ObjectFlagsReference == 0 ||
				t.Target() != globalPromise || !r.hasValidAwaitedType(t)
		}
	}
	if retType.Kind != ast.KindTypeReference {
		return true
	}
	ref := retType.AsTypeReferenceNode()
	if ref == nil || ref.TypeName == nil {
		return true
	}
	// Under `target < ES2015` (ES5) or source-only mode (unknown target),
	// require a direct syntactic reference to unshadowed `Promise<...>` or
	// `globalThis.Promise<...>` because ES5 downlevel emit passes the
	// annotation's entity name to `__awaiter` (TS1055 / wrong runtime ctor).
	var checkIdent *ast.Node
	var checkName string
	switch ref.TypeName.Kind {
	case ast.KindIdentifier:
		if ref.TypeName.AsIdentifier().Text != "Promise" {
			return true
		}
		checkIdent = ref.TypeName
		checkName = "Promise"
	case ast.KindQualifiedName:
		qn := ref.TypeName.AsQualifiedName()
		if qn == nil || qn.Left == nil || qn.Left.Kind != ast.KindIdentifier ||
			qn.Left.AsIdentifier().Text != "globalThis" ||
			qn.Right == nil || qn.Right.Text() != "Promise" {
			return true
		}
		checkIdent = qn.Left
		checkName = "globalThis"
	default:
		return true
	}
	if r.isLocallyShadowedValueForAnnotation(fn, checkIdent, checkName) {
		return true
	}
	// In typed ES5 mode, mirror TypeScript's `checkAsyncFunctionReturnType`
	// (TS1064 / TS1058 / TS1062) in O(1).
	if r != nil && r.typeChecker != nil {
		if globalPromise := r.getGlobalPromiseType(); globalPromise != nil {
			t := r.typeChecker.GetTypeFromTypeNode(retType)
			return t == nil || t.ObjectFlags()&checker.ObjectFlagsReference == 0 ||
				t.Target() != globalPromise || !r.hasValidAwaitedType(t)
		}
	}
	return r.isLocallyShadowedTypeIdent(checkIdent, checkName)
}

func (r *AsyncAssertionResolver) hasExplicitNonPromiseReturnType(fn *ast.Node) bool {
	if r.hasNonPromiseReturnTypeAnnotation(fn) {
		return true
	}
	// Check overload signatures on the same symbol so adding `async` never
	// breaks `function f(x: number): void; function f(x: number) { ... }`.
	if sym := fn.Symbol(); sym != nil && len(sym.Declarations()) > 1 {
		for _, decl := range sym.Declarations() {
			if decl != nil && decl != fn && r.hasNonPromiseReturnTypeAnnotation(decl) {
				return true
			}
		}
	}
	return false
}

func needsLeadingSpace(text string, pos int) bool {
	if pos <= 0 || pos > len(text) {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(text[:pos])
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '$'
}

// AsyncInsertFix marks the function containing an async assertion as async.
func AsyncInsertFix(sourceFile *ast.SourceFile, fn *ast.Node) rule.RuleFix {
	text := sourceFile.Text()
	var pos int
	switch fn.Kind {
	case ast.KindFunctionDeclaration:
		pos = internalUtils.FindFunctionKeywordPos(sourceFile, fn)
	case ast.KindMethodDeclaration:
		if asterisk := functionAsteriskToken(fn); asterisk != nil {
			pos = scanner.SkipTrivia(text, asterisk.Pos())
		} else if fn.Name() != nil {
			pos = scanner.SkipTrivia(text, fn.Name().Pos())
		} else {
			pos = internalUtils.GetFunctionHeadLoc(sourceFile, fn).Pos()
		}
	default:
		pos = internalUtils.TrimNodeTextRange(sourceFile, fn).Pos()
	}
	insertion := "async "
	if needsLeadingSpace(text, pos) {
		insertion = " async "
	}
	return rule.RuleFixReplaceRange(core.NewTextRange(pos, pos), insertion)
}

func (r *AsyncAssertionResolver) fileMayExtendExpect() bool {
	if r == nil || r.sourceFile == nil {
		return false
	}
	if r.checkedFileExtend {
		return r.fileHasExtend
	}
	r.checkedFileExtend = true
	found := false
	isExtendOrEquality := func(s string) bool {
		return s == "extend" || s == "addEqualityTesters"
	}
	ev := r.staticStringEvaluator()
	var visit func(*ast.Node)
	visit = func(node *ast.Node) {
		if node == nil || found || ast.IsTypeNode(node) {
			return
		}
		switch node.Kind {
		case ast.KindIdentifier:
			if isExtendOrEquality(node.AsIdentifier().Text) {
				found = true
				return
			}
		case ast.KindStringLiteral:
			if isExtendOrEquality(node.AsStringLiteral().Text) {
				found = true
				return
			}
		case ast.KindNoSubstitutionTemplateLiteral:
			if isExtendOrEquality(node.Text()) {
				found = true
				return
			}
		case ast.KindElementAccessExpression:
			if arg := node.AsElementAccessExpression().ArgumentExpression; arg != nil && ev != nil {
				if folded, ok := ev.EvalToString(arg); ok && isExtendOrEquality(folded) {
					found = true
					return
				}
			}
		case ast.KindComputedPropertyName:
			if expr := node.AsComputedPropertyName().Expression; expr != nil && ev != nil {
				if folded, ok := ev.EvalToString(expr); ok && isExtendOrEquality(folded) {
					found = true
					return
				}
			}
		}
		node.ForEachChild(func(child *ast.Node) bool {
			visit(child)
			return found
		})
	}
	visit(r.sourceFile.AsNode())
	r.fileHasExtend = found
	return found
}

func (r *AsyncAssertionResolver) isPurePrimitiveLiteral(node *ast.Node) bool {
	node = internalUtils.SkipAssertionsAndParens(node)
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindNumericLiteral, ast.KindBigIntLiteral,
		ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword, ast.KindUndefinedKeyword:
		return true
	case ast.KindIdentifier:
		return node.AsIdentifier().Text == "undefined" && !r.isLocallyShadowed(node, "undefined")
	}
	return false
}

func (r *AsyncAssertionResolver) isPurePromiseLiteralArg(arg *ast.Node, depth int) bool {
	if depth > 3 {
		return false
	}
	u := internalUtils.SkipAssertionsAndParens(arg)
	if u == nil || u.Kind != ast.KindCallExpression {
		return false
	}
	if m, ok := r.promiseMethodName(u); !ok || (m != "resolve" && m != "reject") {
		return false
	}
	if args := u.AsCallExpression().Arguments; args != nil {
		for _, a := range args.Nodes {
			if !r.isPurePrimitiveLiteral(a) && !r.isPurePromiseLiteralArg(a, depth+1) {
				return false
			}
		}
	}
	return true
}

func isPureBuiltinAsyncMatcherName(name string) bool {
	switch name {
	case "toBe", "toEqual", "toStrictEqual",
		"toBeDefined", "toBeUndefined", "toBeNull",
		"toBeTruthy", "toBeFalsy", "toBeNaN",
		"toBeCloseTo", "toBeGreaterThan", "toBeGreaterThanOrEqual",
		"toBeLessThan", "toBeLessThanOrEqual",
		"toContain", "toContainEqual", "toHaveLength", "toMatch",
		"toMatchObject", "toHaveProperty", "toBeInstanceOf",
		"toHaveBeenCalled", "toHaveBeenCalledTimes", "toHaveBeenCalledWith",
		"toHaveBeenLastCalledWith", "toHaveBeenNthCalledWith",
		"toHaveReturned", "toHaveReturnedTimes", "toHaveReturnedWith",
		"toHaveLastReturnedWith", "toHaveNthReturnedWith":
		return true
	}
	return false
}

func (r *AsyncAssertionResolver) isFrameworkExpectImport(ident *ast.Node) bool {
	if ident == nil || ident.Kind != ast.KindIdentifier || r == nil {
		return false
	}
	return r.frameworkExportFlags(r.resolveSymbol(ident))&frameworkExportExpect != 0
}

// isPureFollowingArrayExpect reports whether an array element evaluated after
// an async assertion is a trivially pure built-in literal `expect(Promise.resolve/reject(<primitive>))`
// assertion (or, for Jest's standalone unread single-statement `const assertions = [...]`
// upstream fixtures, zero-arg `toResolve()`/`toReject()`). This keeps autofix
// safe without trying to prove arbitrary sibling expressions side-effect-free.
func (r *AsyncAssertionResolver) isPureFollowingArrayExpect(elem *ast.Node, allowStandaloneBare bool) bool {
	if r.fileMayExtendExpect() {
		return false
	}
	u := internalUtils.SkipAssertionsAndParens(elem)
	if u == nil || u.Kind != ast.KindCallExpression {
		return false
	}
	args := u.AsCallExpression().Arguments
	if args != nil {
		for _, a := range args.Nodes {
			if !r.isPurePrimitiveLiteral(a) {
				return false
			}
		}
	}
	outerCallee := internalUtils.SkipAssertionsAndParens(u.AsCallExpression().Expression)
	if outerCallee == nil || !ast.IsAccessExpression(outerCallee) {
		return false
	}
	matcherName, hasMatcher := r.accessStaticNameThroughAssertions(outerCallee)
	if !hasMatcher {
		return false
	}
	isBareAsync := (matcherName == "toResolve" || matcherName == "toReject") && (args == nil || len(args.Nodes) == 0)
	hasAsyncModifier := false
	cur := outerCallee
	for cur != nil {
		if ast.IsAccessExpression(cur) {
			if cur.Kind == ast.KindElementAccessExpression && !r.isPurePrimitiveLiteral(cur.AsElementAccessExpression().ArgumentExpression) {
				return false
			}
			if cur != outerCallee {
				modName, ok := r.accessStaticNameThroughAssertions(cur)
				if !ok {
					return false
				}
				switch modName {
				case "resolves", "rejects":
					hasAsyncModifier = true
				case "not":
				default:
					return false
				}
			}
			cur = internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(cur))
			continue
		}
		if cur.Kind == ast.KindCallExpression {
			headCallee := internalUtils.SkipAssertionsAndParens(cur.AsCallExpression().Expression)
			if headCallee == nil || headCallee.Kind != ast.KindIdentifier || headCallee.AsIdentifier().Text != "expect" {
				return false
			}
			if r.isLocallyShadowed(headCallee, "expect") && !r.isFrameworkExpectImport(headCallee) {
				return false
			}
			headArgs := cur.AsCallExpression().Arguments
			if headArgs == nil || len(headArgs.Nodes) != 1 || !r.isPurePromiseLiteralArg(headArgs.Nodes[0], 0) {
				return false
			}
			if hasAsyncModifier && isPureBuiltinAsyncMatcherName(matcherName) {
				return true
			}
			return allowStandaloneBare && isBareAsync
		}
		return false
	}
	return false
}

func (r *AsyncAssertionResolver) isStandaloneUnreadSingleStmtArray(arr *ast.Node) bool {
	if r == nil || r.disallowBuiltinToResolveReject || arr == nil || arr.Kind != ast.KindArrayLiteralExpression {
		return false
	}
	outerArr := internalUtils.OutermostTransparentExpression(arr)
	vd := outerArr.Parent
	if vd == nil || vd.Kind != ast.KindVariableDeclaration || vd.AsVariableDeclaration().Initializer != outerArr {
		return false
	}
	name := vd.Name()
	if name == nil || name.Kind != ast.KindIdentifier || r.isBindingReadOrExported(vd, name) {
		return false
	}
	declList := vd.Parent
	if declList == nil || declList.Kind != ast.KindVariableDeclarationList ||
		ast.IsVarUsing(declList) || ast.IsVarAwaitUsing(declList) ||
		declList.AsVariableDeclarationList().Declarations == nil ||
		len(declList.AsVariableDeclarationList().Declarations.Nodes) != 1 ||
		declList.Parent == nil || declList.Parent.Kind != ast.KindVariableStatement {
		return false
	}
	varStmt := declList.Parent
	block := varStmt.Parent
	return block != nil && block.Kind == ast.KindBlock &&
		block.Parent != nil && testFramework.IsFunction(block.Parent) &&
		block.AsBlock().Statements != nil && len(block.AsBlock().Statements.Nodes) == 1 &&
		block.AsBlock().Statements.Nodes[0] == varStmt
}

func (r *AsyncAssertionResolver) getArrayPureSuffixInfo(arr *ast.Node) *arrayPureSuffixInfo {
	if r != nil && r.arrayPureSuffixCache != nil {
		if cached, ok := r.arrayPureSuffixCache[arr]; ok {
			return cached
		}
	}
	elems := arr.AsArrayLiteralExpression().Elements.Nodes
	allowStandaloneBare := r.isStandaloneUnreadSingleStmtArray(arr)
	elemIndex := make(map[*ast.Node]int, len(elems))
	for i, el := range elems {
		elemIndex[el] = i
	}
	minPureIdx := len(elems)
	for j := len(elems) - 1; j >= 0; j-- {
		if !r.isPureFollowingArrayExpect(elems[j], allowStandaloneBare) {
			break
		}
		minPureIdx = j
	}
	info := &arrayPureSuffixInfo{
		elemIndex:           elemIndex,
		minPureIdx:          minPureIdx,
		allowStandaloneBare: allowStandaloneBare,
	}
	if r != nil {
		if r.arrayPureSuffixCache == nil {
			r.arrayPureSuffixCache = map[*ast.Node]*arrayPureSuffixInfo{}
		}
		r.arrayPureSuffixCache[arr] = info
	}
	return info
}

func isVarShadowedByEnclosingCatch(vd *ast.Node, name string) bool {
	if vd == nil || vd.Parent == nil || vd.Parent.Flags&ast.NodeFlagsBlockScoped != 0 {
		return false
	}
	for cur := vd.Parent; cur != nil; cur = cur.Parent {
		if testFramework.IsFunction(cur) || cur.Kind == ast.KindClassStaticBlockDeclaration {
			return false
		}
		if cur.Kind == ast.KindCatchClause {
			cc := cur.AsCatchClause()
			if cc != nil && cc.VariableDeclaration != nil {
				matched := false
				internalUtils.CollectBindingNames(cc.VariableDeclaration.Name(), func(_ *ast.Node, n string) {
					if n == name {
						matched = true
					}
				})
				if matched {
					return true
				}
			}
		}
	}
	return false
}

func (r *AsyncAssertionResolver) isBindingReadOrExported(vd *ast.Node, ident *ast.Node) bool {
	if vd == nil || ident == nil || ident.Kind != ast.KindIdentifier {
		return true
	}
	if vd.Parent != nil && vd.Parent.Parent != nil && vd.Parent.Parent.Kind == ast.KindVariableStatement &&
		ast.HasSyntacticModifier(vd.Parent.Parent, ast.ModifierFlagsExport) {
		return true
	}
	name := ident.AsIdentifier().Text
	// Annex B `catch (e) { var e = ...; e.then(...) }`: references inside the
	// catch block resolve to the catch binding rather than the hoisted `var`.
	if isVarShadowedByEnclosingCatch(vd, name) {
		return true
	}
	if r != nil && r.refs != nil {
		if sym := internalUtils.GetVariableDeclarationSymbol(vd, r.typeChecker); sym != nil {
			for _, ref := range r.refs.References(sym) {
				if ref != nil && ref != ident {
					return true
				}
			}
			return false
		}
	}
	// Fallback when RefStore is unavailable: scan the enclosing scope for any
	// other identifier with the same name (including `typeof name` type queries).
	scope := ast.GetContainingFunction(vd)
	if scope == nil {
		if r != nil && r.sourceFile != nil {
			scope = r.sourceFile.AsNode()
		} else {
			return true
		}
	}
	read := false
	var visit func(*ast.Node)
	visit = func(n *ast.Node) {
		if n == nil || read {
			return
		}
		if ast.IsTypeNode(n) && n.Kind != ast.KindTypeQuery {
			return
		}
		if n.Kind == ast.KindIdentifier && n != ident && n.AsIdentifier().Text == name {
			if n.Parent != nil && n.Parent.Kind == ast.KindPropertyAccessExpression && n.Parent.AsPropertyAccessExpression().Name() == n {
				return
			}
			read = true
			return
		}
		n.ForEachChild(func(child *ast.Node) bool {
			visit(child)
			return read
		})
	}
	visit(scope)
	return read
}

func isInsideTryWithCatchOrAbruptFinally(node *ast.Node) bool {
	for current := node; current != nil; current = current.Parent {
		if testFramework.IsFunction(current) || current.Kind == ast.KindClassStaticBlockDeclaration {
			return false
		}
		if current.Parent != nil && current.Parent.Kind == ast.KindTryStatement {
			tryStmt := current.Parent.AsTryStatement()
			if tryStmt == nil {
				continue
			}
			if tryStmt.TryBlock == current {
				if tryStmt.CatchClause != nil {
					return true
				}
				if tryStmt.FinallyBlock != nil && statementMayExitEarly(tryStmt.FinallyBlock) {
					return true
				}
			} else if tryStmt.CatchClause == current {
				if tryStmt.FinallyBlock != nil && statementMayExitEarly(tryStmt.FinallyBlock) {
					return true
				}
			}
		}
	}
	return false
}

func (r *AsyncAssertionResolver) isGlobalPromiseMemberChainCall(call *ast.Node) bool {
	if call == nil || call.Kind != ast.KindCallExpression {
		return false
	}
	cur := internalUtils.SkipAssertionsAndParens(call.AsCallExpression().Expression)
	depth := 0
	for cur != nil && ast.IsAccessExpression(cur) && depth < 4 {
		seg, ok := r.accessStaticNameThroughAssertions(cur)
		if !ok || isNonCombinatorPromiseMethod(seg) {
			return false
		}
		cur = internalUtils.SkipAssertionsAndParens(internalUtils.AccessExpressionObject(cur))
		depth++
		if r.isGlobalPromiseObject(cur) {
			return true
		}
	}
	return false
}

func (r *AsyncAssertionResolver) isLocallyDeclaredCallee(call *ast.Node) bool {
	if call == nil || call.Kind != ast.KindCallExpression {
		return true
	}
	callee := internalUtils.SkipAssertionsAndParens(call.AsCallExpression().Expression)
	if callee == nil || callee.Kind != ast.KindIdentifier {
		return true
	}
	// Any resolved symbol (including ambient `declare function wrap(...)` or
	// local/imported helpers) may enforce Promise parameter types or invoke
	// `.then()` on its argument; only allow completely undeclared identifiers
	// (such as `foo(...)` in upstream Jest fixtures).
	if r.resolveSymbol(callee) != nil {
		return true
	}
	return internalUtils.IsShadowed(callee, callee.AsIdentifier().Text)
}

func isSingleElementArrayLiteral(node *ast.Node) bool {
	u := internalUtils.SkipAssertionsAndParens(node)
	return u != nil && u.Kind == ast.KindArrayLiteralExpression &&
		u.AsArrayLiteralExpression().Elements != nil &&
		len(u.AsArrayLiteralExpression().Elements.Nodes) == 1
}

func isArrayLiteralExpr(node *ast.Node) bool {
	u := internalUtils.SkipAssertionsAndParens(node)
	return u != nil && u.Kind == ast.KindArrayLiteralExpression
}

func (r *AsyncAssertionResolver) isInsideGlobalPromiseCombinatorArray(call *ast.Node) bool {
	callOuter := internalUtils.OutermostTransparentExpression(call)
	if callOuter == nil || callOuter.Parent == nil || callOuter.Parent.Kind != ast.KindArrayLiteralExpression {
		return false
	}
	arr := callOuter.Parent
	if arr.AsArrayLiteralExpression().Elements == nil || len(arr.AsArrayLiteralExpression().Elements.Nodes) != 1 {
		return false
	}
	arrOuter := internalUtils.OutermostTransparentExpression(arr)
	if arrOuter == nil || arrOuter.Parent == nil || !isDirectFirstCallArg(arrOuter.Parent, arrOuter) {
		return false
	}
	args := arrOuter.Parent.AsCallExpression().Arguments
	if args == nil || len(args.Nodes) != 1 {
		return false
	}
	m, ok := r.promiseMethodName(arrOuter.Parent)
	return ok && (m == "all" || m == "allSettled" || m == "race" || m == "any")
}

// CanSafelyAwaitFix reports whether inserting `await` at node preserves the
// test's control flow, syntax validity, and sibling evaluation order.
//
// Rather than attempting to prove arbitrary sibling expressions side-effect-free,
// autofix is restricted to structurally safe positions (direct statements,
// direct returns, conditional branches, unread sole/last non-using variable
// declarations, and final array elements — plus pure literal built-in async
// expect arrays and global Promise combinators for upstream compatibility). All
// other positions still report the diagnostic without emitting an autofix.
func (r *AsyncAssertionResolver) CanSafelyAwaitFix(node *ast.Node) bool {
	if node == nil {
		return false
	}
	outer := internalUtils.OutermostTransparentExpression(node)
	if outer == nil || outer.Parent == nil {
		return false
	}
	if isInsideTryWithCatchOrAbruptFinally(outer) {
		return false
	}
	// An unhandled `Promise.reject(...)` is only safe to await directly as a
	// standalone statement or return value.
	if u := internalUtils.SkipAssertionsAndParens(outer); u != nil {
		if m, ok := r.promiseMethodName(u); ok && m == "reject" {
			return (outer.Parent.Kind == ast.KindExpressionStatement && outer.Parent.AsExpressionStatement().Expression == outer) ||
				(outer.Parent.Kind == ast.KindReturnStatement && outer.Parent.AsReturnStatement().Expression == outer)
		}
	}
	return r.isSafeAwaitPosition(outer, outer, false)
}

func (r *AsyncAssertionResolver) isSafeAwaitPosition(reportOuter *ast.Node, cur *ast.Node, wrappedValue bool) bool {
	if cur == nil || cur.Parent == nil {
		return false
	}
	parent := cur.Parent
	switch parent.Kind {
	case ast.KindExpressionStatement:
		return parent.AsExpressionStatement().Expression == cur
	case ast.KindReturnStatement:
		return !wrappedValue && parent.AsReturnStatement().Expression == cur
	case ast.KindAwaitExpression:
		return parent.AsAwaitExpression().Expression == cur &&
			r.isSafeAwaitPosition(reportOuter, internalUtils.OutermostTransparentExpression(parent), wrappedValue)
	case ast.KindConditionalExpression:
		cond := parent.AsConditionalExpression()
		if cond == nil || (cond.WhenTrue != cur && cond.WhenFalse != cur) {
			return false
		}
		return r.isSafeAwaitPosition(reportOuter, internalUtils.OutermostTransparentExpression(parent), wrappedValue)
	case ast.KindVariableDeclaration:
		vd := parent.AsVariableDeclaration()
		if vd == nil || vd.Initializer != cur || vd.Type != nil {
			return false
		}
		name := vd.Name()
		if name == nil || name.Kind != ast.KindIdentifier || r.isBindingReadOrExported(parent, name) {
			return false
		}
		declList := parent.Parent
		if declList == nil || declList.Kind != ast.KindVariableDeclarationList ||
			ast.IsVarUsing(declList) || ast.IsVarAwaitUsing(declList) ||
			declList.AsVariableDeclarationList().Declarations == nil {
			return false
		}
		decls := declList.AsVariableDeclarationList().Declarations.Nodes
		if len(decls) == 0 || decls[len(decls)-1] != parent {
			return false
		}
		return declList.Parent != nil && declList.Parent.Kind == ast.KindVariableStatement
	case ast.KindCallExpression:
		args := parent.AsCallExpression().Arguments
		if args == nil || len(args.Nodes) != 1 || args.Nodes[0] != cur {
			return false
		}
		// Inserting `await` inside a call argument delays invoking the callee
		// and changes the argument value from a Promise to undefined. Restrict
		// to single-argument global `Promise.resolve([...])`, single-element
		// pure literal `Promise.<combinator>([foo(...)])`, and upstream Jest's
		// `Promise.all.x([...])` literal-expect arrays.
		if m, isPromise := r.promiseMethodName(parent); isPromise {
			switch m {
			case "resolve":
				if !isArrayLiteralExpr(cur) {
					return false
				}
				return r.isSafeAwaitPosition(reportOuter, internalUtils.OutermostTransparentExpression(parent), true)
			case "all", "allSettled", "race", "any":
				if !isSingleElementArrayLiteral(cur) || !r.isPureFollowingArrayExpect(reportOuter, false) {
					return false
				}
				return r.isSafeAwaitPosition(reportOuter, internalUtils.OutermostTransparentExpression(parent), true)
			default:
				if isNonCombinatorPromiseMethod(m) || !isArrayLiteralExpr(cur) || !r.isPureFollowingArrayExpect(reportOuter, false) {
					return false
				}
				return r.isSafeAwaitPosition(reportOuter, internalUtils.OutermostTransparentExpression(parent), true)
			}
		}
		if !r.isPureFollowingArrayExpect(reportOuter, false) {
			return false
		}
		if r.isGlobalPromiseMemberChainCall(parent) && isArrayLiteralExpr(cur) {
			return r.isSafeAwaitPosition(reportOuter, internalUtils.OutermostTransparentExpression(parent), true)
		}
		if cur == reportOuter && !r.isLocallyDeclaredCallee(parent) && r.isInsideGlobalPromiseCombinatorArray(parent) {
			return r.isSafeAwaitPosition(reportOuter, internalUtils.OutermostTransparentExpression(parent), true)
		}
		return false
	case ast.KindArrayLiteralExpression:
		arr := parent.AsArrayLiteralExpression()
		if arr == nil || arr.Elements == nil {
			return false
		}
		info := r.getArrayPureSuffixInfo(parent)
		idx, ok := info.elemIndex[cur]
		if !ok {
			return false
		}
		if idx < len(arr.Elements.Nodes)-1 {
			if cur == reportOuter {
				if idx < info.minPureIdx {
					return false
				}
			} else if idx+1 < info.minPureIdx || !r.isPureFollowingArrayExpect(reportOuter, info.allowStandaloneBare) {
				return false
			}
		}
		return r.isSafeAwaitPosition(reportOuter, internalUtils.OutermostTransparentExpression(parent), true)
	default:
		return false
	}
}

func isTerminalFunctionReturn(ret *ast.Node) bool {
	if ret == nil || ret.Kind != ast.KindReturnStatement || ret.Parent == nil || ret.Parent.Kind != ast.KindBlock {
		return false
	}
	block := ret.Parent
	if block.Parent == nil || !testFramework.IsFunction(block.Parent) {
		return false
	}
	stmts := block.AsBlock().Statements
	return stmts != nil && len(stmts.Nodes) > 0 && stmts.Nodes[len(stmts.Nodes)-1] == ret
}

func hasOtherValueReturn(fn *ast.Node, terminalRet *ast.Node) bool {
	body := fn.Body()
	if body == nil {
		return false
	}
	found := false
	var visit func(*ast.Node)
	visit = func(node *ast.Node) {
		if node == nil || found || ast.IsTypeNode(node) {
			return
		}
		if node != body && (testFramework.IsFunction(node) || node.Kind == ast.KindClassStaticBlockDeclaration) {
			return
		}
		if node.Kind == ast.KindReturnStatement && node != terminalRet {
			if ret := node.AsReturnStatement(); ret != nil && ret.Expression != nil {
				found = true
				return
			}
		}
		node.ForEachChild(func(child *ast.Node) bool {
			visit(child)
			return found
		})
	}
	visit(body)
	return found
}

func (r *AsyncAssertionResolver) isSafeTerminalReturnStrip(ret *ast.Node, expr *ast.Node) bool {
	if !isTerminalFunctionReturn(ret) {
		return false
	}
	fn := ret.Parent.Parent
	if fn == nil || fn.Type() != nil {
		return false
	}
	// Stripping the sole value `return` when no global `Promise` constructor
	// value exists (`lib: ["ES5"]`) would force TypeScript's
	// `createPromiseReturnType` -> TS2468/TS2705; preserve `return await` instead.
	if r != nil && r.typeChecker != nil && !r.hasGlobalPromiseValueSymbol() {
		return false
	}
	if fn.Kind != ast.KindArrowFunction && fn.Kind != ast.KindFunctionExpression {
		return false
	}
	// Only strip terminal `return` in test/hook callbacks (whose resolved value
	// is discarded by the runner). Promise-chain handlers must keep `return await`
	// so callers observing the chained Promise value (e.g. Rstest Chai assertions)
	// receive the original resolved value.
	if !r.isInlineTestOrHookCallback(fn) || hasOtherValueReturn(fn, ret) {
		return false
	}
	// Preserve explicit type assertions on returned expressions (`return expect(...) as Promise<T>`)
	// so stripping `return` cannot alter the callback's inferred return type.
	for cur := expr; cur != nil; {
		if cur.Kind == ast.KindParenthesizedExpression {
			cur = cur.AsParenthesizedExpression().Expression
			continue
		}
		if cur.Kind == ast.KindAsExpression || cur.Kind == ast.KindTypeAssertionExpression {
			return false
		}
		if inner, ok := internalUtils.TransparentExpression(cur); ok {
			cur = inner
			continue
		}
		break
	}
	unwrapped := internalUtils.SkipAssertionsAndParens(expr)
	if _, isPromiseWrapper := r.promiseMethodName(unwrapped); isPromiseWrapper {
		return false
	}
	if _, isChain := r.promiseChainMethodName(unwrapped); isChain {
		return false
	}
	// Stripping `return` changes the callback's async return type from
	// `Promise<Awaited<expr>>` (e.g. Rstest's `Promise<Assertion>`) to
	// `Promise<void>`. Without a TypeChecker (source-only mode), we cannot
	// prove that `Promise<void>` satisfies the callback's contextual/generic
	// return type or preserves overload selection, so preserve `return await`.
	if r == nil || r.typeChecker == nil {
		return false
	}
	if fnParen := internalUtils.OutermostParenthesizedExpression(fn); fnParen != nil {
		tc := r.typeChecker
		var fnType *checker.Type
		var fnSig *checker.Signature
		if ft := tc.GetTypeAtLocation(fn); ft != nil {
			fnType = ft
			if sigs := internalUtils.GetCallSignatures(tc, ft); len(sigs) > 0 {
				fnSig = sigs[0]
			}
		}
		voidType := tc.GetVoidType()
		if ctxType := checker.Checker_getContextualType(tc, fnParen, checker.ContextFlagsNone); ctxType != nil {
			if r.contextualTypeRejectsAsyncCallback(fnType, fnSig, voidType, ctxType) {
				return false
			}
		}
		if r.overloadSelectionChangesOnAsync(fnParen, fnType, voidType, true) {
			return false
		}
	}
	return true
}

func insertAwaitBefore(sourceFile *ast.SourceFile, node *ast.Node) rule.RuleFix {
	text := sourceFile.Text()
	pos := internalUtils.TrimNodeTextRange(sourceFile, node).Pos()
	insertion := "await "
	if needsLeadingSpace(text, pos) {
		insertion = " await "
	}
	return rule.RuleFixReplaceRange(core.NewTextRange(pos, pos), insertion)
}

func wrapAwaitWithParens(sourceFile *ast.SourceFile, node *ast.Node) rule.RuleFix {
	text := sourceFile.Text()
	r := internalUtils.TrimNodeTextRange(sourceFile, node)
	prefix := "await ("
	if needsLeadingSpace(text, r.Pos()) {
		prefix = " await ("
	}
	return rule.RuleFixReplaceRange(r, prefix+text[r.Pos():r.End()]+")")
}

// AwaitFix awaits an async assertion, replacing a terminal `return` in a void
// callback with `await` when returning it is not accepted. Early returns and
// value-returning helpers keep `return await` to preserve control flow and
// return values.
func (r *AsyncAssertionResolver) AwaitFix(sourceFile *ast.SourceFile, node *ast.Node, alwaysAwait bool) rule.RuleFix {
	outer := internalUtils.OutermostTransparentExpression(node)
	if alwaysAwait && outer.Parent != nil && outer.Parent.Kind == ast.KindReturnStatement {
		ret := outer.Parent
		retRange := internalUtils.TrimNodeTextRange(sourceFile, ret)
		outerRange := internalUtils.TrimNodeTextRange(sourceFile, outer)
		if r.isSafeTerminalReturnStrip(ret, outer) {
			text := sourceFile.Text()
			retKeywordEnd := retRange.Pos() + len("return")
			between := ""
			if retKeywordEnd <= outerRange.Pos() && outerRange.Pos() <= len(text) {
				between = text[retKeywordEnd:outerRange.Pos()]
			}
			if between == "" {
				between = " "
			}
			if outer.Kind == ast.KindAsExpression || outer.Kind == ast.KindSatisfiesExpression {
				return rule.RuleFixReplaceRange(
					core.NewTextRange(retRange.Pos(), outerRange.End()),
					"await"+between+"("+text[outerRange.Pos():outerRange.End()]+")",
				)
			}
			return rule.RuleFixReplaceRange(core.NewTextRange(retRange.Pos(), outerRange.Pos()), "await"+between)
		}
		if outer.Kind == ast.KindAsExpression || outer.Kind == ast.KindSatisfiesExpression {
			return wrapAwaitWithParens(sourceFile, outer)
		}
		return insertAwaitBefore(sourceFile, outer)
	}
	if outer != internalUtils.OutermostParenthesizedExpression(node) {
		if outer.Kind == ast.KindAsExpression || outer.Kind == ast.KindSatisfiesExpression {
			return wrapAwaitWithParens(sourceFile, outer)
		}
		return insertAwaitBefore(sourceFile, outer)
	}
	return insertAwaitBefore(sourceFile, node)
}
