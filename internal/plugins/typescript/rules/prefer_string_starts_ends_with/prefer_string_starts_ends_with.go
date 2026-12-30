package prefer_string_starts_ends_with

import (
	_ "embed"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/regexputil"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

//go:embed prefer_string_starts_ends_with.schema.json
var schemaJSON []byte

func buildPreferStartsWithMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "preferStartsWith",
		Description: "Use 'String#startsWith' method instead.",
	}
}

func buildPreferEndsWithMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "preferEndsWith",
		Description: "Use the 'String#endsWith' method instead.",
	}
}

type Options struct {
	AllowSingleElementEquality string
}

func parseOptions(options []any) Options {
	opts := Options{
		AllowSingleElementEquality: "never",
	}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if value, ok := optsMap["allowSingleElementEquality"].(string); ok {
		opts.AllowSingleElementEquality = value
	}
	return opts
}

// callInfo holds parsed call expression info
type callInfo struct {
	object     *ast.Node
	methodName string
	args       []*ast.Node
	isOptional bool
}

// regexpInfo holds parsed regex info
type regexpInfo struct {
	text          string
	isStart       bool
	fixSafetyNode *ast.Node
}

type regExpBindingSafety uint8

const (
	regExpBindingSafe regExpBindingSafety = iota
	regExpBindingNoFix
	regExpBindingInvalid
)

// ruleHelper encapsulates all helper functions that depend on RuleContext
type ruleHelper struct {
	ctx                        rule.RuleContext
	allowSingleElementEquality bool
	escapeCache                map[*ast.Symbol]bool
	escapeRefScans             int
	firstImpureStmtPosCache    map[*ast.Node]int
	firstImpureDeclPosCache    map[*ast.Node]int
	precedingStmtChecks        int
	moduleCycleRiskChecked     bool
	moduleCycleRisk            bool
}

func (h *ruleHelper) isStringType(node *ast.Node) bool {
	t := utils.GetConstrainedTypeAtLocation(h.ctx.TypeChecker, node)
	return utils.IsStringTypeName(h.ctx.TypeChecker, t)
}

func (h *ruleHelper) getNodeText(node *ast.Node) string {
	r := utils.TrimNodeTextRange(h.ctx.SourceFile, node)
	return h.ctx.SourceFile.Text()[r.Pos():r.End()]
}

func (h *ruleHelper) isSameNode(a, b *ast.Node) bool {
	if a == nil || b == nil {
		return false
	}
	return h.getNodeText(a) == h.getNodeText(b)
}

func isNumber(node *ast.Node, value int) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindNumericLiteral:
		n := node.AsNumericLiteral()
		if n == nil {
			return false
		}
		v, err := strconv.Atoi(n.Text)
		return err == nil && v == value
	case ast.KindPrefixUnaryExpression:
		unary := node.AsPrefixUnaryExpression()
		if unary == nil {
			return false
		}
		if unary.Operator == ast.KindPlusToken {
			return isNumber(unary.Operand, value)
		}
		if unary.Operator == ast.KindMinusToken {
			return isNumber(unary.Operand, -value)
		}
	}
	return false
}

func isNegativeOp(op ast.Kind) bool {
	return op == ast.KindExclamationEqualsToken || op == ast.KindExclamationEqualsEqualsToken
}

func isCharacter(node *ast.Node) bool {
	if node == nil {
		return false
	}
	n := ast.SkipParentheses(node)
	if n.Kind == ast.KindStringLiteral {
		lit := n.AsStringLiteral()
		if lit == nil {
			return false
		}
		// Check JavaScript string length (UTF-16 code units), not Unicode code points.
		// Characters above U+FFFF need 2 UTF-16 code units (surrogate pairs).
		return jsStringLength(lit.Text) == 1
	}
	return false
}

func jsStringLength(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func isStringLiteral(node *ast.Node) bool {
	return node != nil && node.Kind == ast.KindStringLiteral
}

func getStringLength(node *ast.Node) int {
	if node == nil {
		return -1
	}
	if node.Kind == ast.KindStringLiteral {
		lit := node.AsStringLiteral()
		if lit == nil {
			return -1
		}
		// Match JS semantics: string length is UTF-16 code units.
		return jsStringLength(lit.Text)
	}
	return -1
}

func (h *ruleHelper) isLengthProperty(node *ast.Node, obj *ast.Node) bool {
	if node == nil {
		return false
	}
	if node.Kind == ast.KindPropertyAccessExpression {
		propAccess := node.AsPropertyAccessExpression()
		if propAccess == nil {
			return false
		}
		return propAccess.Name().Text() == "length" && h.isSameNode(propAccess.Expression, obj)
	}
	return false
}

func (h *ruleHelper) isLengthExpression(node *ast.Node, search *ast.Node) bool {
	strLen := getStringLength(search)
	if strLen >= 0 && isNumber(node, strLen) {
		return true
	}
	return h.isLengthProperty(node, search)
}

func (h *ruleHelper) isLastIndexExpression(node *ast.Node, obj *ast.Node) bool {
	if node == nil {
		return false
	}
	if node.Kind == ast.KindBinaryExpression {
		binary := node.AsBinaryExpression()
		if binary == nil {
			return false
		}
		return binary.OperatorToken.Kind == ast.KindMinusToken &&
			isNumber(binary.Right, 1) &&
			h.isLengthProperty(binary.Left, obj)
	}
	return false
}

func (h *ruleHelper) isLengthAheadOfEnd(node *ast.Node, search *ast.Node, parent *ast.Node) bool {
	if node == nil {
		return false
	}
	if node.Kind == ast.KindPrefixUnaryExpression {
		unary := node.AsPrefixUnaryExpression()
		if unary != nil && unary.Operator == ast.KindMinusToken {
			return h.isLengthExpression(unary.Operand, search)
		}
	}
	if node.Kind == ast.KindBinaryExpression {
		binary := node.AsBinaryExpression()
		if binary != nil && binary.OperatorToken.Kind == ast.KindMinusToken {
			return h.isLengthProperty(binary.Left, parent) &&
				h.isLengthExpression(binary.Right, search)
		}
	}
	return false
}

func getCallInfo(node *ast.Node) (callInfo, bool) {
	if node == nil || node.Kind != ast.KindCallExpression {
		return callInfo{}, false
	}
	callExpr := node.AsCallExpression()
	if callExpr == nil {
		return callInfo{}, false
	}

	expr := callExpr.Expression
	if expr == nil || expr.Kind != ast.KindPropertyAccessExpression {
		return callInfo{}, false
	}

	propAccess := expr.AsPropertyAccessExpression()
	if propAccess == nil {
		return callInfo{}, false
	}

	var args []*ast.Node
	if callExpr.Arguments != nil {
		args = callExpr.Arguments.Nodes
	}

	return callInfo{
		object:     propAccess.Expression,
		methodName: propAccess.Name().Text(),
		args:       args,
		isOptional: callExpr.QuestionDotToken != nil || propAccess.QuestionDotToken != nil,
	}, true
}

func parseRegExpPattern(pattern string, flags string) (string, bool, bool) {
	if !regexputil.IsValidRegexFlags(flags) || strings.ContainsAny(flags, "im") || strings.ContainsAny(flags, "gy") {
		return "", false, false
	}

	return extractAnchoredStaticString(pattern, regexputil.ParseRegexFlags(flags).UV())
}

func isPrimitiveType(tc *checker.Checker, node *ast.Node) bool {
	t := utils.GetConstrainedTypeAtLocation(tc, node)
	if t == nil {
		return false
	}
	const primitiveFlags = checker.TypeFlagsStringLike |
		checker.TypeFlagsNumberLike |
		checker.TypeFlagsBooleanLike |
		checker.TypeFlagsBigIntLike |
		checker.TypeFlagsESSymbolLike |
		checker.TypeFlagsNull |
		checker.TypeFlagsUndefined |
		checker.TypeFlagsVoid
	parts := utils.UnionTypeParts(t)
	if len(parts) == 0 {
		return false
	}
	for _, part := range parts {
		if !utils.IsTypeFlagSet(part, primitiveFlags) {
			return false
		}
	}
	return true
}

func isExportedVarDecl(decl *ast.Node) bool {
	if decl == nil || decl.Kind != ast.KindVariableDeclaration {
		return false
	}
	declList := decl.Parent
	if declList == nil || declList.Kind != ast.KindVariableDeclarationList {
		return false
	}
	varStmt := declList.Parent
	return varStmt != nil && varStmt.Kind == ast.KindVariableStatement &&
		varStmt.ModifierFlags()&ast.ModifierFlagsExport != 0
}

func (h *ruleHelper) isGuaranteedESMFile() bool {
	prog := program.FromContext(&h.ctx)
	if prog == nil || h.ctx.SourceFile == nil {
		return false
	}
	opts := prog.Options()
	if opts == nil {
		return false
	}
	switch opts.GetEmitModuleKind() {
	case core.ModuleKindAMD, core.ModuleKindUMD, core.ModuleKindSystem, core.ModuleKindNone:
		return false
	}
	fileName := h.ctx.SourceFile.VirtualFileName()
	if fileName == "" {
		fileName = h.ctx.SourceFile.FileName()
	}
	if fileName.ExtensionIsOneOf([]string{tspath.ExtensionCjs, tspath.ExtensionCts}) {
		return false
	}
	format := ast.GetEmitModuleFormatOfFileWorker(fileName, opts, prog.SourceFileMetadata(h.ctx.SourceFile))
	return format.IsNonNodeESM() || format == core.ModuleKindPreserve
}

func (h *ruleHelper) isMutableExportedVarDecl(decl *ast.Node) bool {
	if !isExportedVarDecl(decl) {
		return false
	}
	varStmt := decl.Parent.Parent
	if varStmt.Parent == nil || varStmt.Parent.Kind != ast.KindSourceFile {
		return true
	}
	return !h.isGuaranteedESMFile()
}

func isNonComputedStaticPropName(name *ast.Node) bool {
	switch name.Kind {
	case ast.KindIdentifier, ast.KindStringLiteral, ast.KindNumericLiteral, ast.KindBigIntLiteral, ast.KindNoSubstitutionTemplateLiteral:
		return true
	default:
		return false
	}
}

func (h *ruleHelper) isSafeRegExpScalarDestructuring(pattern *ast.Node) bool {
	bp := pattern.AsBindingPattern()
	if bp == nil || bp.Elements == nil {
		return false
	}
	for _, elem := range bp.Elements.Nodes {
		be := elem.AsBindingElement()
		if be == nil || be.DotDotDotToken != nil {
			return false
		}
		if be.Name() == nil || be.Name().Kind != ast.KindIdentifier {
			return false
		}
		propNode := be.PropertyName
		if propNode == nil {
			propNode = be.Name()
		}
		propName, ok := utils.GetStaticPropertyName(propNode)
		if !ok || !isRegExpScalarProperty(propName) {
			return false
		}
		if !isPrimitiveType(h.ctx.TypeChecker, be.Name()) {
			return false
		}
	}
	return true
}

func isRegExpScalarProperty(name string) bool {
	switch name {
	case "source", "flags", "global", "ignoreCase", "multiline",
		"dotAll", "sticky", "unicode", "unicodeSets", "hasIndices", "lastIndex":
		return true
	default:
		return false
	}
}

func (h *ruleHelper) cacheEscapeResult(sym *ast.Symbol, escapes bool) {
	if h.escapeCache == nil {
		h.escapeCache = make(map[*ast.Symbol]bool, 4)
	}
	h.escapeCache[sym] = escapes
}

// regExpBindingEscapes reports whether any runtime reference to sym (or any
// direct variable-declaration alias of sym) can mutate or escape the RegExp
// object (e.g. reassignment RHS, function call argument, array/object storage,
// or property write). Completed results are cached per symbol on ruleHelper.
func (h *ruleHelper) regExpBindingEscapes(sym *ast.Symbol) bool {
	if sym == nil || h.ctx.Refs == nil {
		return true
	}
	if cached, ok := h.escapeCache[sym]; ok {
		return cached
	}
	escapes, _ := h.computeRegExpBindingEscapes(sym, make(map[*ast.Symbol]bool, 2))
	return escapes
}

func (h *ruleHelper) computeRegExpBindingEscapes(sym *ast.Symbol, visiting map[*ast.Symbol]bool) (escapes bool, hitCycle bool) {
	if sym == nil || h.ctx.Refs == nil {
		return true, false
	}
	if cached, ok := h.escapeCache[sym]; ok {
		return cached, false
	}
	if visiting[sym] {
		return false, true
	}
	visiting[sym] = true
	defer delete(visiting, sym)

	for _, decl := range sym.Declarations() {
		if isExportedVarDecl(decl) {
			h.cacheEscapeResult(sym, true)
			return true, false
		}
	}

	h.escapeRefScans++
	cycled := false
	for _, ref := range h.ctx.Refs.References(sym) {
		if ref == nil || ast.IsPartOfTypeNode(ref) || ast.IsPartOfTypeQuery(ref) {
			continue
		}
		if ref.Parent != nil && ref.Parent.Kind == ast.KindVariableDeclaration && ref.Parent.Name() == ref {
			continue
		}
		if utils.IsWriteReference(ref) {
			h.cacheEscapeResult(sym, true)
			return true, false
		}
		outer := utils.OutermostTransparentExpression(ref)
		parent := outer.Parent
		if parent == nil {
			h.cacheEscapeResult(sym, true)
			return true, false
		}

		// Safe: `<re>.test(...)` / `<re>?.test(...)` / `<re>['test'](...)` call receiver,
		// or non-write read of a built-in scalar RegExp property (e.g. `re.source`,
		// `re['source']`, `re.ignoreCase`).
		if parent.Kind == ast.KindPropertyAccessExpression || parent.Kind == ast.KindElementAccessExpression {
			if utils.AccessExpressionObject(parent) == outer {
				if propName, ok := utils.AccessExpressionStaticName(parent); ok {
					if propName == "test" {
						callee := utils.OutermostTransparentExpression(parent)
						if callee.Parent != nil && callee.Parent.Kind == ast.KindCallExpression &&
							callee.Parent.AsCallExpression().Expression == callee {
							continue
						}
					} else if isRegExpScalarProperty(propName) && isPrimitiveType(h.ctx.TypeChecker, parent) {
						accessOuter := utils.OutermostTransparentExpression(parent)
						if !utils.IsWriteReference(parent) &&
							(accessOuter.Parent == nil || accessOuter.Parent.Kind != ast.KindDeleteExpression) {
							continue
						}
					}
				}
			}
			h.cacheEscapeResult(sym, true)
			return true, false
		}

		// Safe: `<string>.match(<re>)` argument.
		if parent.Kind == ast.KindCallExpression {
			if ci, ok := getCallInfo(parent); ok && ci.methodName == "match" && len(ci.args) == 1 && ci.args[0] == outer && h.isStringType(ci.object) {
				continue
			}
			h.cacheEscapeResult(sym, true)
			return true, false
		}

		// Safe: global `new RegExp(<re>, ...)` first argument.
		if parent.Kind == ast.KindNewExpression {
			newExpr := parent.AsNewExpression()
			callee := utils.ESTreeCallCallee(newExpr.Expression)
			if callee != nil && ast.IsIdentifier(callee) && callee.Text() == "RegExp" &&
				h.ctx.Refs.IsGlobalNameReference(callee, "RegExp", ast.SymbolFlagsAll) &&
				newExpr.Arguments != nil && len(newExpr.Arguments.Nodes) >= 1 && newExpr.Arguments.Nodes[0] == outer {
				continue
			}
			h.cacheEscapeResult(sym, true)
			return true, false
		}

		// Safe: direct alias `const/let/var alias = <re>` whose own references
		// do not escape, or flat object destructuring of built-in scalar RegExp
		// properties (e.g. `const { source, flags } = re`).
		if parent.Kind == ast.KindVariableDeclaration {
			vd := parent.AsVariableDeclaration()
			if vd != nil && vd.Initializer == outer && vd.Name() != nil {
				switch vd.Name().Kind {
				case ast.KindIdentifier:
					if !isExportedVarDecl(parent) {
						aliasSym := h.ctx.TypeChecker.GetSymbolAtLocation(vd.Name())
						if aliasSym != nil {
							aliasEscapes, aliasCycled := h.computeRegExpBindingEscapes(aliasSym, visiting)
							if !aliasEscapes {
								cycled = cycled || aliasCycled
								continue
							}
						}
					}
				case ast.KindObjectBindingPattern:
					if h.isSafeRegExpScalarDestructuring(vd.Name()) {
						continue
					}
				}
			}
			h.cacheEscapeResult(sym, true)
			return true, false
		}

		h.cacheEscapeResult(sym, true)
		return true, false
	}
	if !cycled {
		h.cacheEscapeResult(sym, false)
	}
	return false, cycled
}

const noImpurePos = int(^uint(0) >> 1)

func isExecutionScope(node *ast.Node) bool {
	return ast.IsFunctionLike(node) ||
		node.Kind == ast.KindClassStaticBlockDeclaration ||
		node.Kind == ast.KindClassDeclaration ||
		node.Kind == ast.KindClassExpression ||
		node.Kind == ast.KindModuleDeclaration ||
		node.Kind == ast.KindSourceFile
}

func executionScopeOf(node *ast.Node) *ast.Node {
	for cur := node.Parent; cur != nil; cur = cur.Parent {
		if isExecutionScope(cur) {
			return cur
		}
	}
	return nil
}

// outermostNestedScope returns the outermost execution scope strictly inside
// declScope that encloses cur, or nil when cur is in declScope itself.
func outermostNestedScope(declScope, cur *ast.Node) *ast.Node {
	var outermost *ast.Node
	for node := cur.Parent; node != nil && node != declScope; node = node.Parent {
		if isExecutionScope(node) {
			outermost = node
		}
	}
	return outermost
}

func isTypeOnlyImportDeclaration(stmt *ast.Node) bool {
	imp := stmt.AsImportDeclaration()
	if imp == nil || imp.ImportClause == nil {
		return false
	}
	clause := imp.ImportClause.AsImportClause()
	return clause != nil && clause.PhaseModifier == ast.KindTypeKeyword
}

func isRuntimeReExportDeclaration(stmt *ast.Node) bool {
	exp := stmt.AsExportDeclaration()
	return exp != nil && exp.ModuleSpecifier != nil && !exp.IsTypeOnly
}

func (h *ruleHelper) exportDeclExposesHoistedFunction(stmt *ast.Node) bool {
	exp := stmt.AsExportDeclaration()
	if exp == nil || exp.ModuleSpecifier != nil || exp.IsTypeOnly || exp.ExportClause == nil || exp.ExportClause.Kind != ast.KindNamedExports {
		return false
	}
	named := exp.ExportClause.AsNamedExports()
	if named == nil || named.Elements == nil {
		return false
	}
	for _, elem := range named.Elements.Nodes {
		spec := elem.AsExportSpecifier()
		if spec == nil || spec.IsTypeOnly {
			continue
		}
		local := spec.PropertyName
		if local == nil {
			local = spec.Name()
		}
		if local == nil {
			continue
		}
		var sym *ast.Symbol
		if h.ctx.Refs != nil {
			sym = h.ctx.Refs.Resolve(local)
		}
		if sym == nil {
			sym = h.ctx.TypeChecker.GetSymbolAtLocation(local)
			if sym != nil && sym.Flags()&ast.SymbolFlagsAlias != 0 {
				sym = h.ctx.TypeChecker.GetAliasedSymbol(sym)
			}
		}
		if sym == nil {
			continue
		}
		for _, decl := range sym.Declarations() {
			if decl != nil && decl.Kind == ast.KindFunctionDeclaration {
				return true
			}
		}
	}
	return false
}

// hasModuleCycleRisk reports whether the current SourceFile has both a runtime
// module dependency (import or re-export, which ESM evaluates before the
// module body) and an exported hoisted FunctionDeclaration that an imported
// module could invoke during a circular import before top-level initializers run.
func (h *ruleHelper) hasModuleCycleRisk() bool {
	if h.moduleCycleRiskChecked {
		return h.moduleCycleRisk
	}
	h.moduleCycleRiskChecked = true
	if h.ctx.SourceFile == nil || h.ctx.SourceFile.Statements == nil {
		return false
	}
	hasRuntimeDep := false
	hasExportedHoistedFn := false
	for _, stmt := range h.ctx.SourceFile.Statements.Nodes {
		switch stmt.Kind {
		case ast.KindImportDeclaration:
			if !isTypeOnlyImportDeclaration(stmt) {
				hasRuntimeDep = true
			}
		case ast.KindExportDeclaration:
			if isRuntimeReExportDeclaration(stmt) {
				hasRuntimeDep = true
			} else if h.exportDeclExposesHoistedFunction(stmt) {
				hasExportedHoistedFn = true
			}
		case ast.KindFunctionDeclaration:
			if ast.HasSyntacticModifier(stmt, ast.ModifierFlagsExport) {
				hasExportedHoistedFn = true
			}
		}
		if hasRuntimeDep && hasExportedHoistedFn {
			h.moduleCycleRisk = true
			return true
		}
	}
	return false
}

func (h *ruleHelper) firstImpureStmtPos(block *ast.Node) int {
	if pos, ok := h.firstImpureStmtPosCache[block]; ok {
		return pos
	}
	pos := noImpurePos
	inPrologue := true
	for _, stmt := range block.Statements() {
		h.precedingStmtChecks++
		if inPrologue && ast.IsPrologueDirective(stmt) {
			continue
		}
		inPrologue = false
		if !h.isPurePrecedingStatement(stmt) {
			pos = stmt.Pos()
			break
		}
	}
	if h.firstImpureStmtPosCache == nil {
		h.firstImpureStmtPosCache = make(map[*ast.Node]int, 4)
	}
	h.firstImpureStmtPosCache[block] = pos
	return pos
}

func (h *ruleHelper) firstImpureDeclPos(declList *ast.Node) int {
	if pos, ok := h.firstImpureDeclPosCache[declList]; ok {
		return pos
	}
	pos := noImpurePos
	if list := declList.AsVariableDeclarationList(); list != nil && list.Declarations != nil {
		for _, d := range list.Declarations.Nodes {
			vd := d.AsVariableDeclaration()
			if vd == nil || vd.Name() == nil || vd.Name().Kind != ast.KindIdentifier || !h.isPurePrecedingExpr(vd.Initializer) {
				pos = d.Pos()
				break
			}
		}
	}
	if h.firstImpureDeclPosCache == nil {
		h.firstImpureDeclPosCache = make(map[*ast.Node]int, 4)
	}
	h.firstImpureDeclPosCache[declList] = pos
	return pos
}

func (h *ruleHelper) isPurePrecedingExpr(node *ast.Node) bool {
	if node == nil {
		return true
	}
	node = utils.SkipAssertionsAndParens(node)
	if node == nil {
		return true
	}
	switch node.Kind {
	case ast.KindStringLiteral,
		ast.KindNumericLiteral,
		ast.KindBigIntLiteral,
		ast.KindRegularExpressionLiteral,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindNullKeyword,
		ast.KindNoSubstitutionTemplateLiteral,
		ast.KindFunctionExpression,
		ast.KindArrowFunction:
		return true
	case ast.KindPrefixUnaryExpression:
		unary := node.AsPrefixUnaryExpression()
		switch unary.Operator {
		case ast.KindExclamationToken:
			return h.isPurePrecedingExpr(unary.Operand)
		case ast.KindPlusToken, ast.KindMinusToken, ast.KindTildeToken:
			return isPrimitiveType(h.ctx.TypeChecker, unary.Operand) && h.isPurePrecedingExpr(unary.Operand)
		}
		return false
	case ast.KindNewExpression:
		newExpr := node.AsNewExpression()
		callee := utils.ESTreeCallCallee(newExpr.Expression)
		if callee == nil || !ast.IsIdentifier(callee) || callee.Text() != "RegExp" ||
			h.ctx.Refs == nil || !h.ctx.Refs.IsGlobalNameReference(callee, "RegExp", ast.SymbolFlagsAll) {
			return false
		}
		if newExpr.Arguments != nil {
			for _, arg := range newExpr.Arguments.Nodes {
				unwrapped := utils.SkipAssertionsAndParens(arg)
				if unwrapped == nil ||
					(unwrapped.Kind != ast.KindRegularExpressionLiteral && !isPrimitiveType(h.ctx.TypeChecker, arg)) ||
					!h.isPurePrecedingExpr(arg) {
					return false
				}
			}
		}
		return true
	case ast.KindArrayLiteralExpression:
		arr := node.AsArrayLiteralExpression()
		if arr == nil || arr.Elements == nil {
			return true
		}
		for _, elem := range arr.Elements.Nodes {
			if elem.Kind == ast.KindOmittedExpression {
				continue
			}
			if elem.Kind == ast.KindSpreadElement || !h.isPurePrecedingExpr(elem) {
				return false
			}
		}
		return true
	case ast.KindObjectLiteralExpression:
		obj := node.AsObjectLiteralExpression()
		if obj == nil || obj.Properties == nil {
			return true
		}
		for _, prop := range obj.Properties.Nodes {
			switch prop.Kind {
			case ast.KindPropertyAssignment:
				pa := prop.AsPropertyAssignment()
				if pa == nil || pa.Name() == nil || !isNonComputedStaticPropName(pa.Name()) || !h.isPurePrecedingExpr(pa.Initializer) {
					return false
				}
			case ast.KindShorthandPropertyAssignment:
				spa := prop.AsShorthandPropertyAssignment()
				if spa == nil || spa.ObjectAssignmentInitializer != nil || !h.isPurePrecedingExpr(spa.Name()) {
					return false
				}
			default:
				return false
			}
		}
		return true
	case ast.KindIdentifier:
		if node.Text() == "undefined" && h.ctx.Refs != nil && h.ctx.Refs.IsGlobalNameReference(node, "undefined", ast.SymbolFlagsAll) {
			return true
		}
		if node.Flags&ast.NodeFlagsInWithStatement != 0 {
			return false
		}
		var sym *ast.Symbol
		if node.Parent != nil && node.Parent.Kind == ast.KindShorthandPropertyAssignment {
			sym = h.ctx.TypeChecker.GetShorthandAssignmentValueSymbol(node.Parent)
		} else {
			sym = h.ctx.TypeChecker.GetSymbolAtLocation(node)
		}
		if sym == nil || len(sym.Declarations()) != 1 {
			return false
		}
		decl := sym.Declarations()[0]
		return decl != nil && (decl.Kind == ast.KindVariableDeclaration || decl.Kind == ast.KindParameter) &&
			decl.Flags&ast.NodeFlagsAmbient == 0 && !h.isMutableExportedVarDecl(decl) &&
			ast.GetSourceFileOfNode(decl) == h.ctx.SourceFile && decl.End() <= node.Pos()
	}
	return false
}

func (h *ruleHelper) isPurePrecedingStatement(stmt *ast.Node) bool {
	if stmt == nil {
		return true
	}
	if stmt.Flags&ast.NodeFlagsAmbient != 0 || ast.HasSyntacticModifier(stmt, ast.ModifierFlagsAmbient) {
		return true
	}
	switch stmt.Kind {
	case ast.KindFunctionDeclaration,
		ast.KindEmptyStatement,
		ast.KindInterfaceDeclaration,
		ast.KindTypeAliasDeclaration,
		ast.KindImportDeclaration,
		ast.KindExportDeclaration:
		return true
	case ast.KindVariableStatement:
		varStmt := stmt.AsVariableStatement()
		if varStmt == nil || varStmt.DeclarationList == nil ||
			ast.IsVarUsing(varStmt.DeclarationList) || ast.IsVarAwaitUsing(varStmt.DeclarationList) {
			return false
		}
		declList := varStmt.DeclarationList.AsVariableDeclarationList()
		if declList == nil || declList.Declarations == nil {
			return true
		}
		for _, d := range declList.Declarations.Nodes {
			vd := d.AsVariableDeclaration()
			if vd == nil || vd.Name() == nil || vd.Name().Kind != ast.KindIdentifier || !h.isPurePrecedingExpr(vd.Initializer) {
				return false
			}
		}
		return true
	}
	return false
}

// mayBeReadBeforeInitAcrossScope reports whether a reference `cur` inside a
// nested function/class/static-block can execute before `decl` initializes
// (for example, a hoisted function called earlier in `decl`'s block or via a
// circular ESM import).
func (h *ruleHelper) mayBeReadBeforeInitAcrossScope(decl, cur *ast.Node) bool {
	declScope := executionScopeOf(decl)
	closure := outermostNestedScope(declScope, cur)
	if closure == nil {
		return false
	}
	declList := decl.Parent
	if declList == nil || declList.Kind != ast.KindVariableDeclarationList {
		return true
	}
	varStmt := declList.Parent
	if varStmt == nil || varStmt.Kind != ast.KindVariableStatement {
		return true
	}
	declBlock := varStmt.Parent
	if declBlock == nil {
		return true
	}
	switch declBlock.Kind {
	case ast.KindBlock, ast.KindSourceFile, ast.KindModuleBlock:
	default:
		return true
	}
	if !ast.IsNodeDescendantOf(closure, declBlock) {
		return true
	}

	// Non-hoisted closures (arrows, function expressions, classes) created after
	// `decl` inside `declBlock` cannot exist before `decl` initializes.
	if closure.Kind != ast.KindFunctionDeclaration && decl.End() <= closure.Pos() {
		return false
	}

	// A hoisted FunctionDeclaration in a module with a runtime import/re-export
	// and an exported hoisted function can be invoked during a circular import
	// before top-level initializers run.
	if declBlock.Kind == ast.KindSourceFile && h.hasModuleCycleRisk() {
		return true
	}

	if h.firstImpureDeclPos(declList) < decl.Pos() {
		return true
	}
	return h.firstImpureStmtPos(declBlock) < varStmt.Pos()
}

// classifyRegExpBinding separates genuinely non-static/unreadable bindings
// (regExpBindingInvalid: suppress diagnostic) from statically resolvable
// bindings whose autofix safety is uncertain (regExpBindingNoFix: report
// diagnostic but withhold autofix). When checkFixSafety is false, only
// invalidity checks run so diagnostics-only and suppressed runs skip reference
// escape scans and preceding-statement checks.
func (h *ruleHelper) classifyRegExpBinding(node *ast.Node, visited map[*ast.Symbol]bool, checkFixSafety bool) regExpBindingSafety {
	safety := regExpBindingSafe
	cur := utils.SkipAssertionsAndParens(node)
	for cur != nil && cur.Kind == ast.KindIdentifier {
		if cur.Flags&ast.NodeFlagsInWithStatement != 0 {
			return regExpBindingInvalid
		}
		sym := h.ctx.TypeChecker.GetSymbolAtLocation(cur)
		if sym == nil || len(sym.Declarations()) != 1 || visited[sym] {
			return safety
		}
		decl := sym.Declarations()[0]
		if decl == nil || decl.Kind != ast.KindVariableDeclaration || decl.Flags&ast.NodeFlagsAmbient != 0 {
			return safety
		}
		if ast.GetSourceFileOfNode(decl) != h.ctx.SourceFile || decl.End() > cur.Pos() {
			return regExpBindingInvalid
		}
		if declList := decl.Parent; declList != nil && declList.Kind == ast.KindVariableDeclarationList &&
			!ast.IsVarConstLike(declList) && !ast.IsVarLet(declList) {
			container := declList.Parent
			if container != nil && container.Kind == ast.KindVariableStatement {
				container = container.Parent
				if container != nil && container.Kind == ast.KindIfStatement {
					return regExpBindingInvalid
				}
			}
			if container == nil || !ast.IsNodeDescendantOf(cur, container) {
				return regExpBindingInvalid
			}
		}
		if checkFixSafety {
			if h.isMutableExportedVarDecl(decl) ||
				h.mayBeReadBeforeInitAcrossScope(decl, cur) ||
				(!isPrimitiveType(h.ctx.TypeChecker, cur) && h.regExpBindingEscapes(sym)) {
				return regExpBindingNoFix
			}
		}
		varDecl := decl.AsVariableDeclaration()
		if varDecl == nil || varDecl.Initializer == nil {
			return safety
		}
		if visited == nil {
			visited = make(map[*ast.Symbol]bool, 2)
		}
		visited[sym] = true
		cur = utils.SkipAssertionsAndParens(varDecl.Initializer)
	}
	if cur != nil {
		if childSafety := h.classifyExprBindings(cur, visited, checkFixSafety); childSafety > safety {
			safety = childSafety
		}
	}
	return safety
}

func (h *ruleHelper) classifyExprBindings(node *ast.Node, visited map[*ast.Symbol]bool, checkFixSafety bool) regExpBindingSafety {
	if node == nil || ast.IsTypeNode(node) {
		return regExpBindingSafe
	}
	if node.Kind == ast.KindIdentifier {
		if utils.IsNonReferenceIdentifier(node) {
			return regExpBindingSafe
		}
		return h.classifyRegExpBinding(node, visited, checkFixSafety)
	}
	safety := regExpBindingSafe
	node.ForEachChild(func(child *ast.Node) bool {
		childSafety := h.classifyExprBindings(child, visited, checkFixSafety)
		if childSafety > safety {
			safety = childSafety
		}
		return safety == regExpBindingInvalid || (checkFixSafety && safety == regExpBindingNoFix)
	})
	return safety
}

// isRegExpBindingFixSafe reports whether a previously validated non-literal
// RegExp binding node is safe to autofix. Called only inside deferred autofix
// callbacks after resolveRegExpFromNode has already rejected invalid bindings.
func (h *ruleHelper) isRegExpBindingFixSafe(node *ast.Node) bool {
	return h.classifyRegExpBinding(node, nil, true) == regExpBindingSafe
}

func (h *ruleHelper) resolveRegExpFromNode(node *ast.Node) *regexpInfo {
	if unwrapped := utils.SkipAssertionsAndParens(node); unwrapped != nil && unwrapped.Kind == ast.KindRegularExpressionLiteral {
		pattern, flags := utils.ExtractRegexPatternAndFlags(unwrapped.Text())
		text, isStart, ok := parseRegExpPattern(pattern, flags)
		if !ok || !regexputil.IsValidRegexPattern(pattern, regexputil.ParseRegexFlags(flags)) {
			return nil
		}
		return &regexpInfo{text: text, isStart: isStart}
	}

	pattern, flags, ok := rulectx.For(h.ctx).EvalRegExp(node)
	if !ok {
		return nil
	}

	text, isStart, ok := parseRegExpPattern(pattern, flags)
	if !ok {
		return nil
	}

	if h.classifyRegExpBinding(node, nil, false) == regExpBindingInvalid {
		return nil
	}

	return &regexpInfo{text: text, isStart: isStart, fixSafetyNode: node}
}

func escapeStringForJs(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, w := ecmascript.DecodeStringRune(s[i:])
		if w == 0 {
			break
		}
		i += w
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\u2028':
			b.WriteString(`\u2028`)
		case '\u2029':
			b.WriteString(`\u2029`)
		default:
			if r < 0x20 || (r >= 0xD800 && r <= 0xDFFF) {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func appendCodePointUnits(units []uint16, r rune) []uint16 {
	if r > 0xFFFF {
		hi, lo := utf16.EncodeRune(r)
		return append(units, uint16(hi), uint16(lo))
	}
	return append(units, uint16(r))
}

func isRegExpUnicodeIdentityEscapable(r rune) bool {
	switch r {
	case '^', '$', '\\', '.', '*', '+', '?', '(', ')', '[', ']', '{', '}', '|', '/':
		return true
	default:
		return false
	}
}

func extractAnchoredStaticString(pattern string, unicode bool) (string, bool, bool) {
	if pattern == "" {
		return "", false, false
	}
	if unicode {
		pattern = ecmascript.CombineSurrogatePairs(pattern)
	}

	var units []uint16
	hasStart := false
	hasEnd := false
	i := 0
	if pattern[0] == '^' {
		hasStart = true
		i = 1
	}

	for i < len(pattern) {
		ch := pattern[i]
		switch ch {
		case '$':
			if hasStart || i != len(pattern)-1 {
				return "", false, false
			}
			hasEnd = true
			i++
		case '.', '*', '+', '?', '|', '(', ')', '[', ']', '{', '}', '^':
			return "", false, false
		case '\\':
			if i+1 >= len(pattern) {
				return "", false, false
			}
			next := pattern[i+1]
			switch next {
			case 'd', 'D', 'w', 'W', 's', 'S', 'b', 'B', 'p', 'P', 'k',
				'1', '2', '3', '4', '5', '6', '7', '8', '9':
				return "", false, false
			case 'n':
				units = append(units, '\n')
				i += 2
			case 'r':
				units = append(units, '\r')
				i += 2
			case 't':
				units = append(units, '\t')
				i += 2
			case 'f':
				units = append(units, '\f')
				i += 2
			case 'v':
				units = append(units, '\v')
				i += 2
			case '0':
				if i+2 < len(pattern) && pattern[i+2] >= '0' && pattern[i+2] <= '9' {
					return "", false, false
				}
				units = append(units, 0)
				i += 2
			case 'c':
				if i+2 < len(pattern) && ((pattern[i+2] >= 'a' && pattern[i+2] <= 'z') || (pattern[i+2] >= 'A' && pattern[i+2] <= 'Z')) {
					units = append(units, uint16(pattern[i+2]%32))
					i += 3
				} else if unicode {
					return "", false, false
				} else {
					// Annex B: outside a character class, `\c` not followed by an ASCII
					// letter is a literal backslash, leaving `c` to be read next.
					units = append(units, '\\')
					i++
				}
			case 'x':
				if i+3 < len(pattern) && utils.IsHexDigit(pattern[i+2]) && utils.IsHexDigit(pattern[i+3]) {
					units = append(units, uint16(utils.ParseHexUint(pattern[i+2:i+4])))
					i += 4
				} else if unicode {
					return "", false, false
				} else {
					units = append(units, 'x')
					i += 2
				}
			case 'u':
				if i+2 < len(pattern) && pattern[i+2] == '{' {
					if !unicode {
						return "", false, false
					}
					closeRel := strings.IndexByte(pattern[i+3:], '}')
					if closeRel <= 0 {
						return "", false, false
					}
					hex := pattern[i+3 : i+3+closeRel]
					if !utils.AllHexDigits(hex) {
						return "", false, false
					}
					trimmed := strings.TrimLeft(hex, "0")
					if len(trimmed) > 6 {
						return "", false, false
					}
					var cp uint32
					if trimmed != "" {
						cp = utils.ParseHexUint(trimmed)
					}
					if cp > 0x10FFFF || (cp >= 0xD800 && cp <= 0xDFFF) {
						return "", false, false
					}
					units = appendCodePointUnits(units, rune(cp))
					i = i + 3 + closeRel + 1
				} else if i+5 < len(pattern) && utils.AllHexDigits(pattern[i+2:i+6]) {
					unit := uint16(utils.ParseHexUint(pattern[i+2 : i+6]))
					if unicode && unit >= 0xD800 && unit <= 0xDFFF {
						if unit <= 0xDBFF &&
							i+11 < len(pattern) &&
							pattern[i+6] == '\\' && pattern[i+7] == 'u' &&
							utils.AllHexDigits(pattern[i+8:i+12]) {
							low := uint16(utils.ParseHexUint(pattern[i+8 : i+12]))
							if low >= 0xDC00 && low <= 0xDFFF {
								units = append(units, unit, low)
								i += 12
								continue
							}
						}
						return "", false, false
					}
					units = append(units, unit)
					i += 6
				} else if unicode {
					return "", false, false
				} else {
					units = append(units, 'u')
					i += 2
				}
			default:
				r, w := ecmascript.DecodeStringRune(pattern[i+1:])
				if w == 0 {
					return "", false, false
				}
				if unicode && !isRegExpUnicodeIdentityEscapable(r) {
					return "", false, false
				}
				units = appendCodePointUnits(units, r)
				i += 1 + w
			}
		default:
			r, w := ecmascript.DecodeStringRune(pattern[i:])
			if w == 0 || (unicode && r >= 0xD800 && r <= 0xDFFF) {
				return "", false, false
			}
			units = appendCodePointUnits(units, r)
			i += w
		}
	}

	if hasStart == hasEnd {
		return "", false, false
	}
	return ecmascript.StringFromCodeUnits(units), hasStart, true
}

func needsParentheses(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindIdentifier, ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateExpression, ast.KindCallExpression, ast.KindPropertyAccessExpression,
		ast.KindElementAccessExpression:
		return false
	}
	return true
}

func enclosingLeadingPosition(sourceFile *ast.SourceFile, node *ast.Node) (inExprStmt bool, inConciseArrowBody bool) {
	nodeStart := utils.TrimNodeTextRange(sourceFile, node).Pos()
	prev := node
	for current := node.Parent; current != nil; prev, current = current, current.Parent {
		if current.Kind == ast.KindParenthesizedExpression {
			return false, false
		}
		if current.Kind == ast.KindExpressionStatement {
			return nodeStart == utils.TrimNodeTextRange(sourceFile, current).Pos(), false
		}
		if current.Kind == ast.KindArrowFunction {
			body := current.AsArrowFunction().Body
			return false, body == prev && nodeStart == utils.TrimNodeTextRange(sourceFile, body).Pos()
		}
		if !ast.IsExpression(current) {
			return false, false
		}
	}
	return false, false
}

func needsLeadingTokenParens(sourceFile *ast.SourceFile, node *ast.Node, replacement string) bool {
	inExprStmt, inConciseArrowBody := enclosingLeadingPosition(sourceFile, node)
	if !inExprStmt && !inConciseArrowBody {
		return false
	}

	s := scanner.NewScanner()
	s.SetText(replacement)
	first := s.Scan()
	if inConciseArrowBody {
		return first == ast.KindOpenBraceToken
	}

	switch first {
	case ast.KindOpenBraceToken, ast.KindFunctionKeyword, ast.KindClassKeyword, ast.KindAtToken:
		return true
	case ast.KindAsyncKeyword:
		return s.Scan() == ast.KindFunctionKeyword && !s.HasPrecedingLineBreak()
	case ast.KindLetKeyword:
		return s.Scan() == ast.KindOpenBracketToken
	}
	return false
}

var PreferStringStartsEndsWithRule = rule.CreateRule(rule.Rule{
	Name:             "prefer-string-starts-ends-with",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)

		h := &ruleHelper{
			ctx:                        ctx,
			allowSingleElementEquality: opts.AllowSingleElementEquality == "always",
		}

		return rule.RuleListeners{
			ast.KindBinaryExpression: func(node *ast.Node) {
				binary := node.AsBinaryExpression()
				if binary == nil {
					return
				}

				op := binary.OperatorToken.Kind

				switch op {
				case ast.KindEqualsEqualsToken, ast.KindEqualsEqualsEqualsToken,
					ast.KindExclamationEqualsToken, ast.KindExclamationEqualsEqualsToken:
				default:
					return
				}

				left := binary.Left
				right := binary.Right

				switch left.Kind {
				case ast.KindElementAccessExpression:
					if !h.allowSingleElementEquality {
						h.checkElementAccess(left, right, op)
					}
				case ast.KindCallExpression:
					ci, ok := getCallInfo(left)
					if !ok {
						return
					}
					switch ci.methodName {
					case "charAt":
						if !h.allowSingleElementEquality {
							h.checkCharAt(left, right, op, ci)
						}
					case "indexOf":
						h.checkIndexOf(left, right, op, ci)
					case "lastIndexOf":
						h.checkLastIndexOf(left, right, op, ci)
					case "match":
						h.checkMatch(left, right, op, ci)
					case "slice", "substring":
						h.checkSliceSubstring(left, right, op, ci)
					}
				}
			},

			ast.KindCallExpression: func(node *ast.Node) {
				h.checkRegExpTest(node)
			},
		}
	},
})

func (h *ruleHelper) checkElementAccess(left, right *ast.Node, op ast.Kind) {
	ea := left.AsElementAccessExpression()
	if ea == nil || ea.Expression == nil || ea.ArgumentExpression == nil {
		return
	}
	obj := ea.Expression
	arg := ea.ArgumentExpression

	isStart := isNumber(arg, 0)
	if !isStart && !h.isLastIndexExpression(arg, obj) {
		return
	}
	if !h.isStringType(obj) {
		return
	}

	if isStart {
		h.reportStartsWith(left.Parent, obj, ea.QuestionDotToken != nil, right, op)
		return
	}
	h.reportEndsWith(left.Parent, obj, ea.QuestionDotToken != nil, right, op)
}

func (h *ruleHelper) checkCharAt(left, right *ast.Node, op ast.Kind, ci callInfo) {
	if len(ci.args) != 1 {
		return
	}
	obj := ci.object
	arg := ci.args[0]

	isStart := isNumber(arg, 0)
	if !isStart && !h.isLastIndexExpression(arg, obj) {
		return
	}
	if !h.isStringType(obj) {
		return
	}

	if isStart {
		h.reportStartsWith(left.Parent, obj, ci.isOptional, right, op)
		return
	}
	h.reportEndsWith(left.Parent, obj, ci.isOptional, right, op)
}

func (h *ruleHelper) checkIndexOf(left, right *ast.Node, op ast.Kind, ci callInfo) {
	if len(ci.args) != 1 || !isNumber(right, 0) {
		return
	}

	if !h.isStringType(ci.object) {
		return
	}

	h.ctx.ReportNodeWithDeferredFixes(left.Parent, buildPreferStartsWithMessage(), func() []rule.RuleFix {
		objText := h.getNodeText(ci.object)
		optChain := ""
		if ci.isOptional {
			optChain = "?"
		}
		argText := h.getNodeText(ci.args[0])
		fixText := h.buildFixText(objText, optChain, "startsWith", argText, op)
		nodeRange := utils.TrimNodeTextRange(h.ctx.SourceFile, left.Parent)
		return []rule.RuleFix{rule.RuleFixReplaceRange(nodeRange, fixText)}
	})
}

func (h *ruleHelper) checkLastIndexOf(left, right *ast.Node, op ast.Kind, ci callInfo) {
	if len(ci.args) != 1 || right.Kind != ast.KindBinaryExpression {
		return
	}
	rightBinary := right.AsBinaryExpression()
	if rightBinary == nil || rightBinary.OperatorToken.Kind != ast.KindMinusToken {
		return
	}

	if !h.isLengthProperty(rightBinary.Left, ci.object) || !h.isLengthExpression(rightBinary.Right, ci.args[0]) {
		return
	}

	if !h.isStringType(ci.object) {
		return
	}

	h.ctx.ReportNodeWithDeferredFixes(left.Parent, buildPreferEndsWithMessage(), func() []rule.RuleFix {
		objText := h.getNodeText(ci.object)
		optChain := ""
		if ci.isOptional {
			optChain = "?"
		}
		argText := h.getNodeText(ci.args[0])
		fixText := h.buildFixText(objText, optChain, "endsWith", argText, op)
		nodeRange := utils.TrimNodeTextRange(h.ctx.SourceFile, left.Parent)
		return []rule.RuleFix{rule.RuleFixReplaceRange(nodeRange, fixText)}
	})
}

func (h *ruleHelper) checkMatch(left, right *ast.Node, op ast.Kind, ci callInfo) {
	if len(ci.args) != 1 || !utils.IsNullLiteral(right) {
		return
	}

	var info *regexpInfo
	if unwrapped := utils.SkipAssertionsAndParens(ci.args[0]); unwrapped != nil && unwrapped.Kind == ast.KindRegularExpressionLiteral {
		info = h.resolveRegExpFromNode(unwrapped)
		if info == nil || !h.isStringType(ci.object) {
			return
		}
	} else {
		if !h.isStringType(ci.object) {
			return
		}
		info = h.resolveRegExpFromNode(ci.args[0])
		if info == nil {
			return
		}
	}

	var msg rule.RuleMessage
	if info.isStart {
		msg = buildPreferStartsWithMessage()
	} else {
		msg = buildPreferEndsWithMessage()
	}

	h.ctx.ReportNodeWithDeferredFixes(left.Parent, msg, func() []rule.RuleFix {
		if info.fixSafetyNode != nil && !h.isRegExpBindingFixSafe(info.fixSafetyNode) {
			return nil
		}

		objText := h.getNodeText(ci.object)
		optChain := ""
		if ci.isOptional {
			optChain = "?"
		}

		var fixText string
		// === null means NOT matching, so we negate
		if info.isStart {
			if isNegativeOp(op) {
				fixText = fmt.Sprintf("%s%s.startsWith(%s)", objText, optChain, escapeStringForJs(info.text))
			} else {
				fixText = fmt.Sprintf("!%s%s.startsWith(%s)", objText, optChain, escapeStringForJs(info.text))
			}
		} else {
			if isNegativeOp(op) {
				fixText = fmt.Sprintf("%s%s.endsWith(%s)", objText, optChain, escapeStringForJs(info.text))
			} else {
				fixText = fmt.Sprintf("!%s%s.endsWith(%s)", objText, optChain, escapeStringForJs(info.text))
			}
		}

		nodeRange := utils.TrimNodeTextRange(h.ctx.SourceFile, left.Parent)
		return []rule.RuleFix{rule.RuleFixReplaceRange(nodeRange, fixText)}
	})
}

func (h *ruleHelper) checkSliceSubstring(left, right *ast.Node, op ast.Kind, ci callInfo) {
	argCount := len(ci.args)
	if argCount != 1 && argCount != 2 {
		return
	}

	isSlice := ci.methodName == "slice"

	// startsWith: s.slice(0, N) === 'bar' or s.substring(0, N) === 'bar'
	if argCount == 2 && isNumber(ci.args[0], 0) {
		if !h.isLengthExpression(ci.args[1], right) || !h.isStringType(ci.object) {
			return
		}

		isLooseEquality := op == ast.KindEqualsEqualsToken || op == ast.KindExclamationEqualsToken
		if isLooseEquality && !isStringLiteral(right) {
			h.ctx.ReportNode(left.Parent, buildPreferStartsWithMessage())
			return
		}

		h.ctx.ReportNodeWithDeferredFixes(left.Parent, buildPreferStartsWithMessage(), func() []rule.RuleFix {
			objText := h.getNodeText(ci.object)
			optChain := ""
			if ci.isOptional {
				optChain = "?"
			}
			rightText := h.getNodeText(right)
			fixText := h.buildFixText(objText, optChain, "startsWith", rightText, op)
			nodeRange := utils.TrimNodeTextRange(h.ctx.SourceFile, left.Parent)
			return []rule.RuleFix{rule.RuleFixReplaceRange(nodeRange, fixText)}
		})
		return
	}

	// endsWith patterns
	if argCount == 1 {
		if !h.isLengthAheadOfEnd(ci.args[0], right, ci.object) || !h.isStringType(ci.object) {
			return
		}
		if !isSlice {
			// s.substring(-3) === 'bar' (probable mistake, report but don't fix)
			h.ctx.ReportNode(left.Parent, buildPreferEndsWithMessage())
			return
		}
		h.ctx.ReportNodeWithDeferredFixes(left.Parent, buildPreferEndsWithMessage(), func() []rule.RuleFix {
			objText := h.getNodeText(ci.object)
			optChain := ""
			if ci.isOptional {
				optChain = "?"
			}
			rightText := h.getNodeText(right)
			fixText := h.buildFixText(objText, optChain, "endsWith", rightText, op)
			nodeRange := utils.TrimNodeTextRange(h.ctx.SourceFile, left.Parent)
			return []rule.RuleFix{rule.RuleFixReplaceRange(nodeRange, fixText)}
		})
		return
	}

	// argCount == 2: s.slice(s.length - 3, s.length) === 'bar' or s.substring(s.length - 3, s.length) === 'bar'
	if !h.isLengthProperty(ci.args[1], ci.object) ||
		!h.isLengthAheadOfEnd(ci.args[0], right, ci.object) ||
		!h.isStringType(ci.object) {
		return
	}

	h.ctx.ReportNodeWithDeferredFixes(left.Parent, buildPreferEndsWithMessage(), func() []rule.RuleFix {
		objText := h.getNodeText(ci.object)
		optChain := ""
		if ci.isOptional {
			optChain = "?"
		}
		rightText := h.getNodeText(right)
		fixText := h.buildFixText(objText, optChain, "endsWith", rightText, op)
		nodeRange := utils.TrimNodeTextRange(h.ctx.SourceFile, left.Parent)
		return []rule.RuleFix{rule.RuleFixReplaceRange(nodeRange, fixText)}
	})
}

func (h *ruleHelper) checkRegExpTest(node *ast.Node) {
	callExpr := node.AsCallExpression()
	if callExpr == nil {
		return
	}

	expr := callExpr.Expression
	if expr == nil || expr.Kind != ast.KindPropertyAccessExpression {
		return
	}
	propAccess := expr.AsPropertyAccessExpression()
	if propAccess == nil || propAccess.Name().Text() != "test" {
		return
	}

	if callExpr.Arguments == nil || len(callExpr.Arguments.Nodes) != 1 {
		return
	}

	regexNode := propAccess.Expression
	testArg := callExpr.Arguments.Nodes[0]
	if testArg.Kind == ast.KindSpreadElement {
		return
	}

	info := h.resolveRegExpFromNode(regexNode)
	if info == nil {
		return
	}

	var msg rule.RuleMessage
	method := "endsWith"
	if info.isStart {
		msg = buildPreferStartsWithMessage()
		method = "startsWith"
	} else {
		msg = buildPreferEndsWithMessage()
	}

	// RegExp#test coerces non-string inputs via ToString, whereas
	// String#startsWith/endsWith throws TypeError on non-strings. Withhold
	// the autofix unless the binding is safe to rewrite and the argument is
	// statically known to be a string.
	h.ctx.ReportNodeWithDeferredFixes(node, msg, func() []rule.RuleFix {
		if !h.isStringType(testArg) {
			return nil
		}
		if info.fixSafetyNode != nil && !h.isRegExpBindingFixSafe(info.fixSafetyNode) {
			return nil
		}

		isOptional := callExpr.QuestionDotToken != nil || propAccess.QuestionDotToken != nil
		argText := h.getNodeText(testArg)

		if needsParentheses(testArg) || needsLeadingTokenParens(h.ctx.SourceFile, node, argText) {
			argText = "(" + argText + ")"
		}

		optChain := ""
		if isOptional {
			optChain = "?"
		}

		fixText := fmt.Sprintf("%s%s.%s(%s)", argText, optChain, method, escapeStringForJs(info.text))
		if utils.NeedsSemicolonBefore(h.ctx.SourceFile, node, fixText) {
			fixText = ";" + fixText
		}
		fixText = utils.SafeReplacementText(h.ctx.SourceFile, node, fixText)

		nodeRange := utils.TrimNodeTextRange(h.ctx.SourceFile, node)
		return []rule.RuleFix{rule.RuleFixReplaceRange(nodeRange, fixText)}
	})
}

func (h *ruleHelper) buildFixText(objText, optChain, method, argText string, op ast.Kind) string {
	if isNegativeOp(op) {
		return fmt.Sprintf("!%s%s.%s(%s)", objText, optChain, method, argText)
	}
	return fmt.Sprintf("%s%s.%s(%s)", objText, optChain, method, argText)
}

func (h *ruleHelper) reportStartsWith(reportNode, obj *ast.Node, isOptional bool, right *ast.Node, op ast.Kind) {
	h.ctx.ReportNodeWithDeferredFixes(reportNode, buildPreferStartsWithMessage(), func() []rule.RuleFix {
		innerRight := ast.SkipParentheses(right)
		if !isCharacter(innerRight) {
			return nil
		}
		optChain := ""
		if isOptional {
			optChain = "?"
		}
		fixText := h.buildFixText(h.getNodeText(obj), optChain, "startsWith", h.getNodeText(innerRight), op)
		nodeRange := utils.TrimNodeTextRange(h.ctx.SourceFile, reportNode)
		return []rule.RuleFix{rule.RuleFixReplaceRange(nodeRange, fixText)}
	})
}

func (h *ruleHelper) reportEndsWith(reportNode, obj *ast.Node, isOptional bool, right *ast.Node, op ast.Kind) {
	h.ctx.ReportNodeWithDeferredFixes(reportNode, buildPreferEndsWithMessage(), func() []rule.RuleFix {
		innerRight := ast.SkipParentheses(right)
		if !isCharacter(innerRight) {
			return nil
		}
		optChain := ""
		if isOptional {
			optChain = "?"
		}
		fixText := h.buildFixText(h.getNodeText(obj), optChain, "endsWith", h.getNodeText(innerRight), op)
		nodeRange := utils.TrimNodeTextRange(h.ctx.SourceFile, reportNode)
		return []rule.RuleFix{rule.RuleFixReplaceRange(nodeRange, fixText)}
	})
}
