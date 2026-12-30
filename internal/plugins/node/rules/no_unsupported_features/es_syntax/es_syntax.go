// cspell:ignore arraybuffers
package es_syntax

import (
	"cmp"
	_ "embed"
	"maps"
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/node/nodeutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/npmsemver"
	"github.com/web-infra-dev/rslint/internal/utils/referencetracker"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

//go:embed es_syntax.schema.json
var schemaJSON []byte

type featureSet [4]uint64

func (s *featureSet) set(id int) {
	s[id>>6] |= 1 << (uint(id) & 63)
}

func (s featureSet) has(id int) bool {
	return s[id>>6]&(1<<(uint(id)&63)) != 0
}

func (s featureSet) hasAny(mask featureSet) bool {
	return (s[0]&mask[0] | s[1]&mask[1] | s[2]&mask[2] | s[3]&mask[3]) != 0
}

func (s featureSet) isEmpty() bool {
	return (s[0] | s[1] | s[2] | s[3]) == 0
}

func maskOf(ids ...int) featureSet {
	var s featureSet
	for _, id := range ids {
		s.set(id)
	}
	return s
}

func unionMask(masks ...featureSet) featureSet {
	var s featureSet
	for _, m := range masks {
		s[0] |= m[0]
		s[1] |= m[1]
		s[2] |= m[2]
		s[3] |= m[3]
	}
	return s
}

type parsedRange struct {
	r  npmsemver.Range
	ok bool
}

type syntaxKindRule struct {
	kind           ast.Kind
	mask           featureSet
	needsPrototype bool
}

var (
	featAccessorProperties                   int
	featArbitraryModuleNamespaceNames        int
	featArrowFunctions                       int
	featAsyncFunctions                       int
	featAsyncIteration                       int
	featBigInt                               int
	featBinaryNumericLiterals                int
	featBlockScopedFunctions                 int
	featBlockScopedVariables                 int
	featClassFields                          int
	featClassStaticBlock                     int
	featClasses                              int
	featComputedProperties                   int
	featDefaultParameters                    int
	featDestructuring                        int
	featDynamicImport                        int
	featErrorCause                           int
	featExponentialOperators                 int
	featExportNSFrom                         int
	featForOfLoops                           int
	featFunctionDeclsInIfWithoutBlock        int
	featGenerators                           int
	featHashbang                             int
	featImportMeta                           int
	featInitializersInForIn                  int
	featJSONSuperset                         int
	featKeywordProperties                    int
	featLabelledFunctionDeclarations         int
	featLegacyObjectPrototypeAccessorMethods int
	featLogicalAssignmentOperators           int
	featMalformedTemplateLiterals            int
	featModules                              int
	featNewTarget                            int
	featNullishCoalescingOperators           int
	featNumericSeparators                    int
	featObjectSuperProperties                int
	featOctalNumericLiterals                 int
	featOptionalCatchBinding                 int
	featOptionalChaining                     int
	featPrivateIn                            int
	featPropertyShorthands                   int
	featRegexpDFlag                          int
	featRegexpLookbehindAssertions           int
	featRegexpNamedCaptureGroups             int
	featRegexpSFlag                          int
	featRegexpUFlag                          int
	featRegexpUnicodePropertyEscapes2019     int
	featRegexpUnicodePropertyEscapes2020     int
	featRegexpUnicodePropertyEscapes2021     int
	featRegexpUnicodePropertyEscapes2022     int
	featRegexpUnicodePropertyEscapes2023     int
	featRegexpUnicodePropertyEscapes         int
	featRegexpVFlag                          int
	featRegexpYFlag                          int
	featResizableAndGrowableArrayBuffers     int
	featRestParameters                       int
	featRestSpreadProperties                 int
	featShadowCatchParam                     int
	featSpreadElements                       int
	featSubclassingBuiltins                  int
	featTemplateLiterals                     int
	featTopLevelAwait                        int
	featTrailingCommas                       int
	featTrailingFunctionCommas               int
	featUnicodeCodepointEscapes              int

	allRegexpMask         featureSet
	regexpGroupMask       featureSet
	regexpUnicodePropMask featureSet

	featureCamelNames    []string
	featureNoNames       []string
	parsedFeatureSupport map[string]parsedRange
	syntaxKindRules      []syntaxKindRule
	regexpFeatureTable   []regexpFeatureEntry
)

type regexpFeatureEntry struct {
	featureIdx int
	flag       byte // 0 if pattern feature
	isPattern  bool
}

func init() {
	if len(features) > len(featureSet{})*64 {
		panic("es_syntax: features exceed bitset capacity")
	}
	byName := make(map[string]int, len(features))
	featureCamelNames = make([]string, len(features))
	featureNoNames = make([]string, len(features))
	parsedFeatureSupport = make(map[string]parsedRange)

	parseRaw := func(raw string) {
		if raw == "" {
			return
		}
		if _, exists := parsedFeatureSupport[raw]; !exists {
			r, ok := npmsemver.Parse(raw)
			parsedFeatureSupport[raw] = parsedRange{r: r, ok: ok}
		}
	}

	for i, f := range features {
		byName[f.name] = i
		featureCamelNames[i] = camelName(f.name)
		featureNoNames[i] = "no-" + f.name
		parseRaw(f.supported)
		parseRaw(f.sloppy)
	}

	must := func(name string) int {
		idx, ok := byName[name]
		if !ok {
			panic("es_syntax: missing feature " + name)
		}
		return idx
	}

	featAccessorProperties = must("accessor-properties")
	featArbitraryModuleNamespaceNames = must("arbitrary-module-namespace-names")
	featArrowFunctions = must("arrow-functions")
	featAsyncFunctions = must("async-functions")
	featAsyncIteration = must("async-iteration")
	featBigInt = must("bigint")
	featBinaryNumericLiterals = must("binary-numeric-literals")
	featBlockScopedFunctions = must("block-scoped-functions")
	featBlockScopedVariables = must("block-scoped-variables")
	featClassFields = must("class-fields")
	featClassStaticBlock = must("class-static-block")
	featClasses = must("classes")
	featComputedProperties = must("computed-properties")
	featDefaultParameters = must("default-parameters")
	featDestructuring = must("destructuring")
	featDynamicImport = must("dynamic-import")
	featErrorCause = must("error-cause")
	featExponentialOperators = must("exponential-operators")
	featExportNSFrom = must("export-ns-from")
	featForOfLoops = must("for-of-loops")
	featFunctionDeclsInIfWithoutBlock = must("function-declarations-in-if-statement-clauses-without-block")
	featGenerators = must("generators")
	featHashbang = must("hashbang")
	featImportMeta = must("import-meta")
	featInitializersInForIn = must("initializers-in-for-in")
	featJSONSuperset = must("json-superset")
	featKeywordProperties = must("keyword-properties")
	featLabelledFunctionDeclarations = must("labelled-function-declarations")
	featLegacyObjectPrototypeAccessorMethods = must("legacy-object-prototype-accessor-methods")
	featLogicalAssignmentOperators = must("logical-assignment-operators")
	featMalformedTemplateLiterals = must("malformed-template-literals")
	featModules = must("modules")
	featNewTarget = must("new-target")
	featNullishCoalescingOperators = must("nullish-coalescing-operators")
	featNumericSeparators = must("numeric-separators")
	featObjectSuperProperties = must("object-super-properties")
	featOctalNumericLiterals = must("octal-numeric-literals")
	featOptionalCatchBinding = must("optional-catch-binding")
	featOptionalChaining = must("optional-chaining")
	featPrivateIn = must("private-in")
	featPropertyShorthands = must("property-shorthands")
	featRegexpDFlag = must("regexp-d-flag")
	featRegexpLookbehindAssertions = must("regexp-lookbehind-assertions")
	featRegexpNamedCaptureGroups = must("regexp-named-capture-groups")
	featRegexpSFlag = must("regexp-s-flag")
	featRegexpUFlag = must("regexp-u-flag")
	featRegexpUnicodePropertyEscapes2019 = must("regexp-unicode-property-escapes-2019")
	featRegexpUnicodePropertyEscapes2020 = must("regexp-unicode-property-escapes-2020")
	featRegexpUnicodePropertyEscapes2021 = must("regexp-unicode-property-escapes-2021")
	featRegexpUnicodePropertyEscapes2022 = must("regexp-unicode-property-escapes-2022")
	featRegexpUnicodePropertyEscapes2023 = must("regexp-unicode-property-escapes-2023")
	featRegexpUnicodePropertyEscapes = must("regexp-unicode-property-escapes")
	featRegexpVFlag = must("regexp-v-flag")
	featRegexpYFlag = must("regexp-y-flag")
	featResizableAndGrowableArrayBuffers = must("resizable-and-growable-arraybuffers")
	featRestParameters = must("rest-parameters")
	featRestSpreadProperties = must("rest-spread-properties")
	featShadowCatchParam = must("shadow-catch-param")
	featSpreadElements = must("spread-elements")
	featSubclassingBuiltins = must("subclassing-builtins")
	featTemplateLiterals = must("template-literals")
	featTopLevelAwait = must("top-level-await")
	featTrailingCommas = must("trailing-commas")
	featTrailingFunctionCommas = must("trailing-function-commas")
	featUnicodeCodepointEscapes = must("unicode-codepoint-escapes")

	regexpGroupMask = maskOf(featRegexpLookbehindAssertions, featRegexpNamedCaptureGroups)
	regexpUnicodePropMask = maskOf(
		featRegexpUnicodePropertyEscapes2019,
		featRegexpUnicodePropertyEscapes2020,
		featRegexpUnicodePropertyEscapes2021,
		featRegexpUnicodePropertyEscapes2022,
		featRegexpUnicodePropertyEscapes2023,
		featRegexpUnicodePropertyEscapes,
	)
	allRegexpMask = unionMask(
		regexpGroupMask,
		regexpUnicodePropMask,
		maskOf(featRegexpDFlag, featRegexpSFlag, featRegexpUFlag, featRegexpVFlag, featRegexpYFlag),
	)

	// Build regexpFeatureTable in exact features slice order to preserve
	// upstream same-location diagnostic ordering.
	for i, f := range features {
		if !allRegexpMask.has(i) {
			continue
		}
		var flag byte
		isPattern := regexpPatternFeature(f.name)
		if !isPattern && strings.HasPrefix(f.name, "regexp-") && strings.HasSuffix(f.name, "-flag") && len(f.name) == len("regexp-x-flag") {
			flag = f.name[len("regexp-")]
		}
		regexpFeatureTable = append(regexpFeatureTable, regexpFeatureEntry{
			featureIdx: i,
			flag:       flag,
			isPattern:  isPattern,
		})
	}

	funcMask := maskOf(
		featAsyncFunctions,
		featGenerators,
		featAsyncIteration,
		featDefaultParameters,
		featRestParameters,
		featTrailingFunctionCommas,
	)
	propMask := maskOf(featComputedProperties, featKeywordProperties)
	modulesMask := maskOf(featModules)

	syntaxKindRules = []syntaxKindRule{
		{kind: ast.KindArrowFunction, mask: unionMask(funcMask, maskOf(featArrowFunctions))},
		{kind: ast.KindFunctionDeclaration, mask: unionMask(funcMask, modulesMask, maskOf(featBlockScopedFunctions, featFunctionDeclsInIfWithoutBlock, featLabelledFunctionDeclarations))},
		{kind: ast.KindFunctionExpression, mask: funcMask},
		{kind: ast.KindMethodDeclaration, mask: unionMask(funcMask, propMask, maskOf(featPropertyShorthands, featClassFields))},
		{kind: ast.KindGetAccessor, mask: unionMask(funcMask, propMask, maskOf(featAccessorProperties, featClassFields))},
		{kind: ast.KindSetAccessor, mask: unionMask(funcMask, propMask, maskOf(featAccessorProperties, featClassFields))},
		{kind: ast.KindConstructor, mask: funcMask},

		{kind: ast.KindNumericLiteral, mask: maskOf(featBinaryNumericLiterals, featOctalNumericLiterals, featNumericSeparators)},
		{kind: ast.KindBigIntLiteral, mask: maskOf(featBigInt, featNumericSeparators)},
		{kind: ast.KindStringLiteral, mask: maskOf(featUnicodeCodepointEscapes, featJSONSuperset)},
		{kind: ast.KindRegularExpressionLiteral, mask: allRegexpMask},
		{kind: ast.KindIdentifier, mask: maskOf(featUnicodeCodepointEscapes, featLegacyObjectPrototypeAccessorMethods)},
		{kind: ast.KindPrivateIdentifier, mask: maskOf(featClassFields, featPrivateIn)},

		{kind: ast.KindVariableStatement, mask: modulesMask},
		{kind: ast.KindVariableDeclarationList, mask: maskOf(featBlockScopedVariables)},
		{kind: ast.KindVariableDeclaration, mask: maskOf(featInitializersInForIn)},
		{kind: ast.KindBindingElement, mask: unionMask(propMask, maskOf(featRestSpreadProperties))},

		{kind: ast.KindClassDeclaration, mask: maskOf(featModules, featClasses)},
		{kind: ast.KindClassExpression, mask: maskOf(featClasses)},
		{kind: ast.KindClassStaticBlockDeclaration, mask: maskOf(featClassStaticBlock)},
		{kind: ast.KindPropertyDeclaration, mask: maskOf(featClassFields)},

		{kind: ast.KindPropertyAssignment, mask: propMask},
		{kind: ast.KindShorthandPropertyAssignment, mask: propMask},

		{kind: ast.KindObjectBindingPattern, mask: maskOf(featDestructuring, featTrailingCommas)},
		{kind: ast.KindArrayBindingPattern, mask: maskOf(featDestructuring, featTrailingCommas)},
		{kind: ast.KindObjectLiteralExpression, mask: maskOf(featDestructuring, featTrailingCommas, featPropertyShorthands)},
		{kind: ast.KindArrayLiteralExpression, mask: maskOf(featDestructuring, featTrailingCommas, featSpreadElements)},

		{kind: ast.KindForOfStatement, mask: maskOf(featForOfLoops, featAsyncIteration, featTopLevelAwait)},
		{kind: ast.KindAwaitExpression, mask: maskOf(featTopLevelAwait)},
		{kind: ast.KindCatchClause, mask: maskOf(featOptionalCatchBinding, featShadowCatchParam)},

		{kind: ast.KindBinaryExpression, mask: maskOf(featExponentialOperators, featNullishCoalescingOperators, featLogicalAssignmentOperators)},
		{kind: ast.KindCallExpression, mask: maskOf(featSpreadElements, featDynamicImport, featTrailingFunctionCommas, featOptionalChaining)},
		{kind: ast.KindNewExpression, mask: maskOf(featSpreadElements, featDynamicImport, featTrailingFunctionCommas)},
		{kind: ast.KindPropertyAccessExpression, mask: maskOf(featOptionalChaining, featKeywordProperties, featLegacyObjectPrototypeAccessorMethods), needsPrototype: true},
		{kind: ast.KindElementAccessExpression, mask: maskOf(featOptionalChaining, featLegacyObjectPrototypeAccessorMethods), needsPrototype: true},

		{kind: ast.KindSpreadAssignment, mask: maskOf(featRestSpreadProperties)},
		{kind: ast.KindMetaProperty, mask: maskOf(featNewTarget, featImportMeta)},
		{kind: ast.KindSuperKeyword, mask: maskOf(featObjectSuperProperties)},

		{kind: ast.KindNoSubstitutionTemplateLiteral, mask: maskOf(featTemplateLiterals, featMalformedTemplateLiterals, featUnicodeCodepointEscapes)},
		{kind: ast.KindTemplateExpression, mask: maskOf(featTemplateLiterals, featMalformedTemplateLiterals)},
		{kind: ast.KindTemplateHead, mask: maskOf(featUnicodeCodepointEscapes)},
		{kind: ast.KindTemplateMiddle, mask: maskOf(featUnicodeCodepointEscapes)},
		{kind: ast.KindTemplateTail, mask: maskOf(featUnicodeCodepointEscapes)},
		{kind: ast.KindTaggedTemplateExpression, mask: maskOf(featTemplateLiterals)},

		{kind: ast.KindImportDeclaration, mask: maskOf(featModules, featArbitraryModuleNamespaceNames)},
		{kind: ast.KindExportDeclaration, mask: maskOf(featModules, featExportNSFrom, featArbitraryModuleNamespaceNames)},
		{kind: ast.KindExportAssignment, mask: modulesMask},

		{kind: ast.KindTypeAliasDeclaration, mask: modulesMask},
		{kind: ast.KindInterfaceDeclaration, mask: modulesMask},
		{kind: ast.KindEnumDeclaration, mask: modulesMask},
		{kind: ast.KindModuleDeclaration, mask: modulesMask},
		{kind: ast.KindImportEqualsDeclaration, mask: modulesMask},
	}
}

type builtinSpecVal struct {
	readFeatures  []int
	regexpCall    bool
	resizableAB   bool
	errorCauseIdx int // 0 = none, 1 = Error..URIError, 2 = AggregateError
}

// esSyntaxPlan is an immutable, goroutine-safe plan compiled for a configured
// Node version range (and optional ignores). It is cached by version.Raw()
// when no ignores are configured.
type esSyntaxPlan struct {
	enabled           featureSet
	strictSupported   featureSet
	prototypes        map[string][]int
	activeKinds       []ast.Kind
	builtinsSpec      *referencetracker.GlobalTraceSpec[*builtinSpecVal]
	builtinsPreFilter []string
	hasAnyRegexp      bool
	hasRegexpGroup    bool
	hasRegexpUnicode  bool
}

type syntaxPlanCacheKey struct {
	versionRaw string
	ignoresKey string
}

const maxCachedSyntaxPlansPerGen = 64

var syntaxPlanCache = utils.NewRotatingCache[syntaxPlanCacheKey, *esSyntaxPlan](maxCachedSyntaxPlansPerGen)

func getSyntaxPlan(version npmsemver.Range, ignores []any) *esSyntaxPlan {
	key := syntaxPlanCacheKey{
		versionRaw: version.Raw(),
		ignoresKey: nodeutil.NormalizeIgnoreKey(ignores),
	}
	if cached, ok := syntaxPlanCache.Get(key); ok {
		return cached
	}
	var ignored map[string]struct{}
	if key.ignoresKey != "" {
		ignored = nodeutil.IgnoreSet(ignores)
	}
	plan := compileSyntaxPlan(version, ignored)
	key.versionRaw = strings.Clone(key.versionRaw)
	actual, _ := syntaxPlanCache.LoadOrStore(key, plan)
	return actual
}

func compileSyntaxPlan(version npmsemver.Range, ignored map[string]struct{}) *esSyntaxPlan {
	plan := &esSyntaxPlan{}
	supported := make(map[string]bool, len(parsedFeatureSupport))
	supports := func(raw string) bool {
		if value, ok := supported[raw]; ok {
			return value
		}
		pr := parsedFeatureSupport[raw]
		value := pr.ok && version.IsSubsetOfRange(pr.r)
		supported[raw] = value
		return value
	}

	isIgnored := func(name string) bool {
		_, ok := ignored[name]
		return ok
	}

	var prototypes map[string][]int
	for index, f := range features {
		if len(ignored) > 0 && (isIgnored(f.name) || isIgnored(featureNoNames[index]) || isIgnored(featureCamelNames[index]) || slices.ContainsFunc(f.aliases, isIgnored)) {
			continue
		}
		required := f.supported
		if f.sloppy != "" {
			required = f.sloppy
		}
		if !supports(required) {
			plan.enabled.set(index)
			if f.sloppy != "" && supports(f.supported) {
				plan.strictSupported.set(index)
			}
			for _, prototype := range f.prototypes {
				for _, name := range prototype.properties {
					if prototypes == nil {
						prototypes = make(map[string][]int)
					}
					indices := prototypes[name]
					if len(indices) == 0 || indices[len(indices)-1] != index {
						prototypes[name] = append(indices, index)
					}
				}
			}
		}
	}
	if plan.enabled.isEmpty() {
		return plan
	}
	plan.prototypes = prototypes
	plan.hasAnyRegexp = plan.enabled.hasAny(allRegexpMask)
	plan.hasRegexpGroup = plan.enabled.hasAny(regexpGroupMask)
	plan.hasRegexpUnicode = plan.enabled.hasAny(regexpUnicodePropMask)

	hasPrototypes := len(plan.prototypes) > 0
	for _, ruleDef := range syntaxKindRules {
		if plan.enabled.hasAny(ruleDef.mask) || (ruleDef.needsPrototype && hasPrototypes) {
			plan.activeKinds = append(plan.activeKinds, ruleDef.kind)
		}
	}

	plan.builtinsSpec, plan.builtinsPreFilter = compileBuiltinsSpec(plan)
	return plan
}

func compileBuiltinsSpec(plan *esSyntaxPlan) (*referencetracker.GlobalTraceSpec[*builtinSpecVal], []string) {
	globals := map[string]*referencetracker.TraceSpec[*builtinSpecVal]{}
	ensurePath := func(path string) *referencetracker.TraceSpec[*builtinSpecVal] {
		properties := globals
		var spec *referencetracker.TraceSpec[*builtinSpecVal]
		for _, part := range strings.Split(path, ".") {
			spec = properties[part]
			if spec == nil {
				spec = &referencetracker.TraceSpec[*builtinSpecVal]{
					Properties: map[string]*referencetracker.TraceSpec[*builtinSpecVal]{},
				}
				properties[part] = spec
			}
			properties = spec.Properties
		}
		return spec
	}
	ensureValue := func(spec *referencetracker.TraceSpec[*builtinSpecVal]) *builtinSpecVal {
		if spec.Value == nil {
			spec.Value = &builtinSpecVal{}
		}
		return spec.Value
	}

	for idx, f := range features {
		if !plan.enabled.has(idx) || len(f.reads) == 0 {
			continue
		}
		for _, path := range f.reads {
			spec := ensurePath(path)
			spec.Events |= referencetracker.EventRead
			val := ensureValue(spec)
			val.readFeatures = append(val.readFeatures, idx)
		}
	}

	if plan.hasAnyRegexp {
		spec := ensurePath("RegExp")
		spec.Events |= referencetracker.EventCall | referencetracker.EventConstruct
		ensureValue(spec).regexpCall = true
	}

	if plan.enabled.has(featResizableAndGrowableArrayBuffers) {
		for _, name := range []string{"ArrayBuffer", "SharedArrayBuffer"} {
			spec := ensurePath(name)
			spec.Events |= referencetracker.EventConstruct
			ensureValue(spec).resizableAB = true
		}
	}

	if plan.enabled.has(featErrorCause) {
		for _, name := range []string{"Error", "EvalError", "RangeError", "ReferenceError", "SyntaxError", "TypeError", "URIError", "AggregateError"} {
			spec := ensurePath(name)
			spec.Events |= referencetracker.EventConstruct | referencetracker.EventRead
			if name == "AggregateError" {
				ensureValue(spec).errorCauseIdx = 2
			} else {
				ensureValue(spec).errorCauseIdx = 1
			}
		}
	}

	if len(globals) == 0 {
		return nil, nil
	}
	preFilter := make([]string, 0, len(referencetracker.GlobalObjectNames)+len(globals))
	preFilter = append(preFilter, referencetracker.GlobalObjectNames[:]...)
	preFilter = append(preFilter, slices.Sorted(maps.Keys(globals))...)
	return referencetracker.NewGlobalTraceSpec(globals), preFilter
}

// https://github.com/eslint-community/eslint-plugin-n/blob/v18.3.0/lib/rules/no-unsupported-features/es-syntax.js
var ESSyntaxRule = rule.Rule{
	Name:   "node/no-unsupported-features/es-syntax",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		var opts map[string]any
		if len(options) > 0 {
			opts, _ = options[0].(map[string]any)
		}
		version := nodeutil.ConfiguredNodeVersion(ctx, opts)
		ignores, _ := opts["ignores"].([]any)
		plan := getSyntaxPlan(version, ignores)
		if plan.enabled.isEmpty() {
			return nil
		}
		check := &syntaxChecker{
			ctx:         ctx,
			version:     version.Raw(),
			plan:        plan,
			reportOrder: -1,
		}
		listeners := make(rule.RuleListeners, len(plan.activeKinds)+1)
		for _, kind := range plan.activeKinds {
			listeners[kind] = check.visit
		}
		listeners[rule.ListenerOnExit(ast.KindEndOfFile)] = func(*ast.Node) {
			check.checkBuiltins()
			if check.has(featHashbang) {
				text := check.ctx.SourceFile.Text()
				if shebang := scanner.GetShebang(text); shebang != "" {
					// ESLint treats hashbangs terminated by U+2028/U+2029 as line comments.
					if rest := text[len(shebang):]; !strings.HasPrefix(rest, "\u2028") && !strings.HasPrefix(rest, "\u2029") {
						check.reportRangeOrdered(featHashbang, check.ctx.SourceFile.AsNode(), core.NewTextRange(0, len(shebang)), len(features)+3)
					}
				}
			}
			slices.SortStableFunc(check.diagnostics, func(a, b syntaxDiagnostic) int {
				return cmp.Or(cmp.Compare(a.loc.Pos(), b.loc.Pos()), cmp.Compare(a.order, b.order))
			})
			for _, diagnostic := range check.diagnostics {
				check.ctx.ReportRange(diagnostic.loc, diagnostic.message)
			}
		}
		return listeners
	},
}

type syntaxDiagnostic struct {
	loc     core.TextRange
	message rule.RuleMessage
	order   int
}

type syntaxChecker struct {
	ctx             rule.RuleContext
	version         string
	plan            *esSyntaxPlan
	reportOrder     int
	diagnostics     []syntaxDiagnostic
	evaluator       *staticeval.StaticStringEvaluator
	expressionTypes map[*ast.Node]string
}

func (c *syntaxChecker) has(featID int) bool {
	return c.plan.enabled.has(featID)
}

func camelName(name string) string {
	parts := strings.Split(name, "-")
	for i := 1; i < len(parts); i++ {
		if len(parts[i]) > 0 && parts[i][0] >= 'a' && parts[i][0] <= 'z' {
			parts[i] = string(parts[i][0]-'a'+'A') + parts[i][1:]
		}
	}
	return strings.Join(parts, "")
}

func (c *syntaxChecker) report(featID int, node *ast.Node) {
	c.reportOrdered(featID, node, c.reportOrder)
}

func (c *syntaxChecker) reportOrdered(featID int, node *ast.Node, order int) {
	if node != nil && c.plan.enabled.has(featID) {
		node = ast.SkipParentheses(node)
		c.reportRangeOrdered(featID, node, utils.NodeTextRangeSkippingDecorators(c.ctx.SourceFile, node), order)
	}
}

func (c *syntaxChecker) reportRange(featID int, node *ast.Node, loc core.TextRange) {
	c.reportRangeOrdered(featID, node, loc, c.reportOrder)
}

func (c *syntaxChecker) reportRangeOrdered(featID int, node *ast.Node, loc core.TextRange, order int) {
	if !c.plan.enabled.has(featID) {
		return
	}
	f := features[featID]
	supported := f.supported
	if f.sloppy != "" {
		if utils.IsInStrictModeWithSourceType(node, c.ctx.SourceFile, c.ctx.LanguageOptions.EffectiveSourceType()) {
			if c.plan.strictSupported.has(featID) {
				return
			}
		} else {
			supported = f.sloppy
		}
	}
	id := "not-supported-till"
	message := "'" + f.name + "' is not supported until Node.js " + supported + "."
	if supported == "<0" {
		id = "not-supported-yet"
		message = "'" + f.name + "' is not supported in Node.js."
	}
	c.diagnostics = append(c.diagnostics, syntaxDiagnostic{loc, rule.RuleMessage{Id: id, Description: message + " The configured version range is '" + c.version + "'."}, order})
}

func (c *syntaxChecker) static() *staticeval.StaticStringEvaluator {
	if c.evaluator == nil {
		c.evaluator = staticeval.NewStaticStringEvaluatorWithReferenceResolver(nil, c.ctx.SourceFile, c.ctx.Refs)
		c.evaluator.GlobalAccess = c.ctx.Globals.Access
	}
	return c.evaluator
}
