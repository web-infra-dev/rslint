package no_param_reassign

import (
	"cmp"
	_ "embed"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
)

//go:embed no_param_reassign.schema.json
var schemaJSON []byte

type parsedOptions struct {
	props                               bool
	ignorePropertyModificationsFor      map[string]struct{}
	ignorePropertyModificationsForRegex []*esregexp.RegExp
}

var defaultOptions = parsedOptions{props: false}

func parseOptions(ctx rule.RuleContext, options []any) parsedOptions {
	if len(options) == 0 {
		return defaultOptions
	}
	return rule.CachedByOptions(ctx, options, func() parsedOptions {
		opts := parsedOptions{props: false}
		optsMap, _ := options[0].(map[string]interface{})
		if props, ok := optsMap["props"].(bool); ok {
			opts.props = props
		}
		if arr, ok := optsMap["ignorePropertyModificationsFor"].([]interface{}); ok && len(arr) > 0 {
			opts.ignorePropertyModificationsFor = make(map[string]struct{}, len(arr))
			for _, v := range arr {
				if s, ok := v.(string); ok {
					opts.ignorePropertyModificationsFor[s] = struct{}{}
				}
			}
		}
		if arr, ok := optsMap["ignorePropertyModificationsForRegex"].([]interface{}); ok {
			for _, v := range arr {
				if s, ok := v.(string); ok {
					// ECMAScript + Unicode flags mirror ESLint's `new RegExp(pattern, 'u')`,
					// so patterns using lookaround, backreferences, or `\p{...}` behave the
					// same as upstream (Go's RE2 supports none of those). An unparsable
					// pattern is rejected up front by the schema's `format: "regex"`, so
					// the compile-error branch here is only defensive.
					if re, err := esregexp.Compile(s, "u"); err == nil {
						opts.ignorePropertyModificationsForRegex = append(opts.ignorePropertyModificationsForRegex, re)
					}
				}
			}
		}
		return opts
	})
}

func buildAssignmentMessage(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "assignmentToFunctionParam",
		Description: "Assignment to function parameter '" + name + "'.",
	}
}

func buildPropAssignmentMessage(name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "assignmentToFunctionParamProp",
		Description: "Assignment to property of function parameter '" + name + "'.",
	}
}

// isPropWalkStopNode marks the edge of the expression context around a
// parameter reference. The walk in isModifyingProp continues upward through
// expressions and halts once it hits a statement, declaration, or function
// boundary — mirroring ESLint's stopNodePattern. ForIn/ForOf are intentionally
// excluded so the walk can still inspect their initializer position.
func isPropWalkStopNode(node *ast.Node) bool {
	if node == nil {
		return true
	}
	switch node.Kind {
	case ast.KindForInStatement, ast.KindForOfStatement:
		return false
	case ast.KindSourceFile, ast.KindModuleBlock:
		return true
	case ast.KindVariableDeclaration,
		ast.KindParameter,
		ast.KindPropertyDeclaration,
		ast.KindBindingElement,
		ast.KindClassStaticBlockDeclaration:
		return true
	}
	if ast.IsFunctionLikeDeclaration(node) {
		return true
	}
	return ast.IsStatement(node)
}

// isModifyingProp walks up from a parameter reference to decide whether the
// reference participates in a property modification (assignment, update,
// delete, or for-in/of target). Ported from ESLint's isModifyingProp.
func isModifyingProp(ident *ast.Node) bool {
	node := ident
	parent := node.Parent
	for parent != nil && !isPropWalkStopNode(parent) {
		switch parent.Kind {
		case ast.KindBinaryExpression:
			binary := parent.AsBinaryExpression()
			if binary != nil && binary.OperatorToken != nil && ast.IsAssignmentOperator(binary.OperatorToken.Kind) {
				return binary.Left == node
			}

		case ast.KindPrefixUnaryExpression:
			pf := parent.AsPrefixUnaryExpression()
			if pf != nil && (pf.Operator == ast.KindPlusPlusToken || pf.Operator == ast.KindMinusMinusToken) {
				return true
			}

		case ast.KindPostfixUnaryExpression:
			pf := parent.AsPostfixUnaryExpression()
			if pf != nil && (pf.Operator == ast.KindPlusPlusToken || pf.Operator == ast.KindMinusMinusToken) {
				return true
			}

		case ast.KindDeleteExpression:
			return true

		case ast.KindForInStatement, ast.KindForOfStatement:
			stmt := parent.AsForInOrOfStatement()
			if stmt != nil && stmt.Initializer == node {
				return true
			}
			// Initializer is somewhere else: this statement bounds the walk.
			return false

		case ast.KindCallExpression:
			// `foo(bar.x).y = 0` — bar is an argument, not the callee.
			call := parent.AsCallExpression()
			if call != nil && call.Expression != node {
				return false
			}

		case ast.KindPropertyAccessExpression:
			// `obj[bar].x = 0` — bar cannot appear as the Name side of a
			// property access; if it did (private identifier case), stop.
			pa := parent.AsPropertyAccessExpression()
			if pa != nil && pa.Name() == node {
				return false
			}

		case ast.KindElementAccessExpression:
			// `cache[bar] = 0` — bar is the computed key, not the target.
			ea := parent.AsElementAccessExpression()
			if ea != nil && ea.ArgumentExpression == node {
				return false
			}

		case ast.KindPropertyAssignment:
			// `({bar: ...})` — bar is the key position, not a write.
			pa := parent.AsPropertyAssignment()
			if pa != nil && pa.Name() == node {
				return false
			}

		case ast.KindShorthandPropertyAssignment:
			// `({bar} = ...)` is a direct reassignment, already handled by
			// IsWriteReference; never treat it as a property modification.
			return false

		case ast.KindConditionalExpression:
			// `(bar ? a : b).x = 0` — bar in the test position is only read.
			ce := parent.AsConditionalExpression()
			if ce != nil && ce.Condition == node {
				return false
			}
		}

		node = parent
		parent = node.Parent
	}
	return false
}

// isSameBinding returns true when the given identifier resolves to the same
// binding as one of the given parameter declarations.
//
// With TypeChecker: compares symbols by ValueDeclaration rather than by
// pointer — TypeScript creates two distinct symbols for `public`/`private`
// parameter properties (one for the local parameter, one for the class
// field), and both symbols share the same Parameter declaration. Pointer
// comparison would miss that.
//
// Without TypeChecker: falls back to a scope walk — the reference refers to
// the parameter unless an intermediate scope introduces its own binding with
// the same name.
func isSameBinding(ident *ast.Node, binding *paramBinding, fn *ast.Node, ctx rule.RuleContext) bool {
	if ctx.TypeChecker != nil {
		if !binding.symbolResolved {
			binding.symbol = ctx.TypeChecker.GetSymbolAtLocation(binding.ident)
			binding.symbolResolved = true
		}
		paramSymbol := binding.symbol
		if paramSymbol == nil {
			return !utils.IsNameShadowedBetween(ident, fn, binding.name)
		}
		refSym := utils.GetReferenceSymbol(ident, ctx.TypeChecker)
		if refSym == nil {
			return false
		}
		if refSym == paramSymbol {
			return true
		}
		// Parameter properties: two symbols share a Parameter decl.
		return binding.decl != nil && refSym.ValueDeclaration() == binding.decl
	}
	return !utils.IsNameShadowedBetween(ident, fn, binding.name)
}

func isIgnoredPropertyAssignment(opts parsedOptions, name string) bool {
	if _, ok := opts.ignorePropertyModificationsFor[name]; ok {
		return true
	}
	for _, re := range opts.ignorePropertyModificationsForRegex {
		if re.TestOrTimeout(name) {
			return true
		}
	}
	return false
}

// paramBinding holds the bits needed to decide whether an identifier elsewhere
// in the function refers to this parameter in the fallback walk when RefStore
// or a binder symbol is unavailable. The symbol is resolved lazily on the first
// possible write; most functions never need it.
type paramBinding struct {
	ident                   *ast.Node
	name                    string
	decl                    *ast.Node // `ident.Parent` — Parameter or BindingElement
	symbol                  *ast.Symbol
	symbolResolved          bool
	ignorePropertyMutations bool
}

type paramReport struct {
	node     *ast.Node
	name     string
	isDirect bool
}

// checkSymbolReferences inspects every reference returned by ctx.Refs for a
// parameter symbol and appends any direct reassignments or (when opts.props is
// enabled) property modifications to reports.
func checkSymbolReferences(
	refs []*ast.Node,
	name string,
	opts parsedOptions,
	reports []paramReport,
) []paramReport {
	ignorePropChecked := false
	ignoreProp := false
	for _, ref := range refs {
		if ast.IsPartOfTypeNode(ref) || ast.IsPartOfTypeQuery(ref) {
			continue
		}
		if utils.IsWriteReference(ref) {
			reports = append(reports, paramReport{node: ref, name: name, isDirect: true})
			continue
		}
		if !opts.props {
			continue
		}
		if !ignorePropChecked {
			ignoreProp = isIgnoredPropertyAssignment(opts, name)
			ignorePropChecked = true
		}
		if !ignoreProp && isModifyingProp(ref) {
			reports = append(reports, paramReport{node: ref, name: name, isDirect: false})
		}
	}
	return reports
}

const seenInlineCap = 16

// paramSymbolSet deduplicates parameter symbols across plain and destructured
// parameters. Up to seenInlineCap unique symbols stay in an inline stack buffer
// with zero heap allocation; larger parameter lists promote to a hash set so
// wide destructuring remains O(N).
type paramSymbolSet struct {
	inline [seenInlineCap]*ast.Symbol
	count  int
	set    map[*ast.Symbol]struct{}
}

func (s *paramSymbolSet) add(sym *ast.Symbol) bool {
	if s.set != nil {
		if _, exists := s.set[sym]; exists {
			return false
		}
		s.set[sym] = struct{}{}
		return true
	}
	for i := range s.count {
		if s.inline[i] == sym {
			return false
		}
	}
	if s.count < len(s.inline) {
		s.inline[s.count] = sym
		s.count++
		return true
	}
	s.set = make(map[*ast.Symbol]struct{}, len(s.inline)*2)
	for _, existing := range s.inline {
		s.set[existing] = struct{}{}
	}
	s.set[sym] = struct{}{}
	return true
}

func checkDestructuredParam(
	nameNode *ast.Node,
	opts parsedOptions,
	ctx rule.RuleContext,
	seen *paramSymbolSet,
	reports []paramReport,
	fallbackBindings []paramBinding,
) ([]paramReport, []paramBinding) {
	utils.CollectBindingNames(nameNode, func(ident *ast.Node, name string) {
		if ctx.Refs != nil {
			if sym := utils.BindingNameSymbol(ident); sym != nil {
				if !seen.add(sym) {
					return
				}
				if refs := ctx.Refs.References(sym); len(refs) > 0 {
					reports = checkSymbolReferences(refs, name, opts, reports)
				}
				return
			}
		}
		fallbackBindings = append(fallbackBindings, paramBinding{
			ident:                   ident,
			name:                    name,
			decl:                    ident.Parent,
			ignorePropertyMutations: opts.props && isIgnoredPropertyAssignment(opts, name),
		})
	})
	return reports, fallbackBindings
}

// checkFunction reports reassignments or property modifications that target one
// of fn's parameters. When ctx.Refs and binder symbols are available, it checks
// only references to each parameter symbol (O(refs)) instead of re-walking the
// function's full subtree on every nested function.
func checkFunction(fn *ast.Node, opts parsedOptions, ctx rule.RuleContext) {
	if fn.Body() == nil {
		return
	}
	params := fn.Parameters()
	if len(params) == 0 {
		return
	}

	var reports []paramReport
	var fallbackBindings []paramBinding
	var seen paramSymbolSet
	checkDuplicateSym := len(params) > 1

	for _, param := range params {
		if param == nil || param.Name() == nil {
			continue
		}
		nameNode := param.Name()
		if nameNode.Kind == ast.KindIdentifier {
			name := nameNode.AsIdentifier().Text
			// TypeScript `this` pseudo-parameters are type-only; `this` in
			// expressions is KindThisKeyword, never KindIdentifier.
			if name == "this" {
				continue
			}
			if ctx.Refs != nil {
				if sym := utils.BindingNameSymbol(nameNode); sym != nil {
					if checkDuplicateSym && !seen.add(sym) {
						continue
					}
					if refs := ctx.Refs.References(sym); len(refs) > 0 {
						reports = checkSymbolReferences(refs, name, opts, reports)
					}
					continue
				}
			}
			fallbackBindings = append(fallbackBindings, paramBinding{
				ident:                   nameNode,
				name:                    name,
				decl:                    param,
				ignorePropertyMutations: opts.props && isIgnoredPropertyAssignment(opts, name),
			})
			continue
		}
		reports, fallbackBindings = checkDestructuredParam(
			nameNode, opts, ctx, &seen, reports, fallbackBindings,
		)
	}

	if len(fallbackBindings) > 0 {
		reports = checkFunctionFallback(fn, opts, ctx, fallbackBindings, reports)
	}

	if len(reports) > 1 {
		slices.SortStableFunc(reports, func(a, b paramReport) int {
			return cmp.Compare(a.node.Pos(), b.node.Pos())
		})
	}
	for _, r := range reports {
		if r.isDirect {
			ctx.ReportNode(r.node, buildAssignmentMessage(r.name))
		} else {
			ctx.ReportNode(r.node, buildPropAssignmentMessage(r.name))
		}
	}
}

func checkFunctionFallback(
	fn *ast.Node,
	opts parsedOptions,
	ctx rule.RuleContext,
	fallbackBindings []paramBinding,
	reports []paramReport,
) []paramReport {
	// Skip the declaration identifiers themselves when walking.
	skipSet := make(map[*ast.Node]struct{}, len(fallbackBindings))
	// Avoid binding work for identifiers that cannot name a parameter.
	byName := make(map[string]*paramBinding, len(fallbackBindings))
	for i := range fallbackBindings {
		skipSet[fallbackBindings[i].ident] = struct{}{}
		byName[fallbackBindings[i].name] = &fallbackBindings[i]
	}

	// Guard against reporting the same identifier twice.
	var reported map[*ast.Node]struct{}
	if len(reports) > 0 {
		reported = make(map[*ast.Node]struct{}, len(reports))
		for _, r := range reports {
			reported[r.node] = struct{}{}
		}
	}

	var walk func(*ast.Node)
	walk = func(node *ast.Node) {
		if node == nil {
			return
		}
		if node.Kind == ast.KindIdentifier && !ast.IsPartOfTypeNode(node) && !ast.IsPartOfTypeQuery(node) {
			name := node.AsIdentifier().Text
			if b := byName[name]; b != nil {
				_, skip := skipSet[node]
				_, already := reported[node]
				if !skip && !already {
					isDirectWrite := utils.IsWriteReference(node)
					isPropertyWrite := !isDirectWrite && opts.props &&
						!b.ignorePropertyMutations && isModifyingProp(node)
					if (isDirectWrite || isPropertyWrite) && isSameBinding(node, b, fn, ctx) {
						if reported == nil {
							reported = make(map[*ast.Node]struct{})
						}
						reported[node] = struct{}{}
						reports = append(reports, paramReport{node: node, name: name, isDirect: isDirectWrite})
					}
				}
			}
		}
		node.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return false
		})
	}

	walk(fn)
	return reports
}

var NoParamReassignRule = rule.Rule{
	Name:   "no-param-reassign",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(ctx, options)
		handler := func(node *ast.Node) {
			checkFunction(node, opts, ctx)
		}
		// Cover every function-like declaration kind — plain/arrow/async/
		// generator functions, class methods, constructors, and accessors.
		// Signature-only kinds (MethodSignature, CallSignature, etc.) have
		// no body and are intentionally omitted.
		return rule.RuleListeners{
			ast.KindFunctionDeclaration: handler,
			ast.KindFunctionExpression:  handler,
			ast.KindArrowFunction:       handler,
			ast.KindMethodDeclaration:   handler,
			ast.KindConstructor:         handler,
			ast.KindGetAccessor:         handler,
			ast.KindSetAccessor:         handler,
		}
	},
}
