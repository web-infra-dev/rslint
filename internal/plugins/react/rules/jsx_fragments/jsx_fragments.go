package jsx_fragments

import (
	_ "embed"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed jsx_fragments.schema.json
var schemaJSON []byte

const (
	modeSyntax  = "syntax"
	modeElement = "element"
)

var JsxFragmentsRule = rule.Rule{
	Name:   "react/jsx-fragments",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if ctx.SourceFile == nil || ctx.SourceFile.LanguageVariant != core.LanguageVariantJSX {
			return nil
		}
		return runJsxFragments(ctx, options)
	},
}

func runJsxFragments(ctx rule.RuleContext, options []any) rule.RuleListeners {
	mode := parseMode(options)
	settings := reactutil.GetReactSettings(ctx)
	reactVersionTooOld := settings.VersionLessThan(16, 2, 0)
	reactPragma := settings.EffectivePragma(ctx)
	fragmentPragma := settings.Fragment

	reportVersionTooOld := func(node *ast.Node) {
		ctx.ReportNode(node, rule.RuleMessage{
			Id: "fragmentsNotSupported",
			Description: "Fragments are only supported starting from React v16.2. " +
				"Please disable the `react/jsx-fragments` rule in `eslint` settings or upgrade your version of React.",
		})
	}

	// In element mode on React >= 16.2, only shorthand JSX fragments can
	// report; standard JSX elements never need inspection or import scanning.
	if !reactVersionTooOld && mode == modeElement {
		return rule.RuleListeners{
			ast.KindJsxFragment: func(node *ast.Node) {
				preferPragmaMsg := preferPragmaMessage(reactPragma, fragmentPragma)
				fragment := node.AsJsxFragment()
				if fragment.OpeningFragment == nil || fragment.ClosingFragment == nil {
					ctx.ReportNode(node, preferPragmaMsg)
					return
				}
				ctx.ReportNodeWithDeferredFixes(node, preferPragmaMsg, func() []rule.RuleFix {
					openTag, closeTag := elementFragmentTags(reactPragma, fragmentPragma)
					return []rule.RuleFix{
						rule.RuleFixReplace(ctx.SourceFile, fragment.OpeningFragment, openTag),
						rule.RuleFixReplace(ctx.SourceFile, fragment.ClosingFragment, closeTag),
					}
				})
			},
		}
	}

	matcher := newFragmentMatcher(ctx, reactPragma, fragmentPragma)
	preferFragmentMsg := rule.RuleMessage{
		Id:          "preferFragment",
		Description: "Prefer fragment shorthand over " + reactPragma + "." + fragmentPragma,
		Data: map[string]string{
			"react":    reactPragma,
			"fragment": fragmentPragma,
		},
	}

	// Track variable bindings initialized to `<pragma>`, `<pragma>.<fragment>`,
	// or `require('react')`. Deferring resolution to EndOfFile avoids running
	// scope analysis (VariableDefinitionLookup.First) on unrelated JSX tags
	// (including intrinsic HTML tags like <div> / <span>) and avoids buffering
	// unmatched tags, while still handling hoisted/later declarations in exact
	// source report order.
	var candidateVarFragmentNames map[string]bool
	var candidates []*ast.Node
	sawUnmatchedIdent := false
	hasHoistedVarAlias := false

	onVariableDecl := func(node *ast.Node) {
		vd := node.AsVariableDeclaration()
		if vd.Initializer == nil || !matcher.initializerRefersToReactFragment(vd.Initializer) {
			return
		}
		utils.CollectBindingNames(vd.Name(), func(_ *ast.Node, name string) {
			if candidateVarFragmentNames == nil {
				candidateVarFragmentNames = map[string]bool{}
			}
			if !candidateVarFragmentNames[name] {
				candidateVarFragmentNames[name] = true
				if sawUnmatchedIdent {
					hasHoistedVarAlias = true
				}
			}
		})
	}

	onStandardElement := func(node *ast.Node) {
		opening := openingElement(node)
		if opening == nil {
			return
		}
		if !reactVersionTooOld && len(reactutil.GetJsxElementAttributes(opening)) > 0 {
			return
		}
		if matcher.isConfirmedFragment(opening) {
			if !hasHoistedVarAlias {
				candidates = append(candidates, node)
			}
			return
		}
		tagName := reactutil.GetJsxTagName(opening)
		if tagName != nil && tagName.Kind == ast.KindIdentifier {
			if candidateVarFragmentNames[tagName.AsIdentifier().Text] {
				if !hasHoistedVarAlias {
					candidates = append(candidates, node)
				}
			} else {
				sawUnmatchedIdent = true
			}
		}
	}

	reportStandardElement := func(node *ast.Node) {
		if reactVersionTooOld {
			reportVersionTooOld(node)
			return
		}
		ctx.ReportNodeWithDeferredFixes(node, preferFragmentMsg, func() []rule.RuleFix {
			return fixesToShort(ctx.SourceFile, node)
		})
	}

	checkElement := func(node *ast.Node) {
		opening := openingElement(node)
		if opening == nil {
			return
		}
		if !reactVersionTooOld && len(reactutil.GetJsxElementAttributes(opening)) > 0 {
			return
		}
		if matcher.isConfirmedFragment(opening) {
			reportStandardElement(node)
			return
		}
		if len(candidateVarFragmentNames) == 0 {
			return
		}
		tagName := reactutil.GetJsxTagName(opening)
		if tagName != nil && tagName.Kind == ast.KindIdentifier &&
			candidateVarFragmentNames[tagName.AsIdentifier().Text] &&
			matcher.refersToReactFragment(tagName) {
			reportStandardElement(node)
		}
	}

	onEndOfFile := func(*ast.Node) {
		if hasHoistedVarAlias {
			var walk ast.Visitor
			walk = func(n *ast.Node) bool {
				if n == nil {
					return false
				}
				switch n.Kind {
				case ast.KindJsxFragment:
					if reactVersionTooOld {
						reportVersionTooOld(n)
					}
				case ast.KindJsxElement, ast.KindJsxSelfClosingElement:
					checkElement(n)
				}
				n.ForEachChild(walk)
				return false
			}
			ctx.SourceFile.AsNode().ForEachChild(walk)
			return
		}
		for _, node := range candidates {
			if node.Kind == ast.KindJsxFragment {
				reportVersionTooOld(node)
				continue
			}
			checkElement(node)
		}
	}

	listeners := rule.RuleListeners{
		ast.KindVariableDeclaration:   onVariableDecl,
		ast.KindJsxElement:            onStandardElement,
		ast.KindJsxSelfClosingElement: onStandardElement,
		ast.KindEndOfFile:             onEndOfFile,
	}
	if reactVersionTooOld {
		listeners[ast.KindJsxFragment] = func(node *ast.Node) {
			if !hasHoistedVarAlias {
				candidates = append(candidates, node)
			}
		}
	}
	return listeners
}

var defaultPreferPragmaMsg = rule.RuleMessage{
	Id:          "preferPragma",
	Description: "Prefer React.Fragment over fragment shorthand",
	Data: map[string]string{
		"react":    "React",
		"fragment": "Fragment",
	},
}

func preferPragmaMessage(reactPragma, fragmentPragma string) rule.RuleMessage {
	if reactPragma == "React" && fragmentPragma == "Fragment" {
		return defaultPreferPragmaMsg
	}
	return rule.RuleMessage{
		Id:          "preferPragma",
		Description: "Prefer " + reactPragma + "." + fragmentPragma + " over fragment shorthand",
		Data: map[string]string{
			"react":    reactPragma,
			"fragment": fragmentPragma,
		},
	}
}

func elementFragmentTags(reactPragma, fragmentPragma string) (string, string) {
	if reactPragma == "React" && fragmentPragma == "Fragment" {
		return "<React.Fragment>", "</React.Fragment>"
	}
	return "<" + reactPragma + "." + fragmentPragma + ">", "</" + reactPragma + "." + fragmentPragma + ">"
}

func parseMode(options []any) string {
	if len(options) == 0 {
		return modeSyntax
	}
	if mode, ok := options[0].(string); ok && (mode == modeSyntax || mode == modeElement) {
		return mode
	}
	return modeSyntax
}

func openingElement(node *ast.Node) *ast.Node {
	if node == nil {
		return nil
	}
	switch node.Kind {
	case ast.KindJsxElement:
		return node.AsJsxElement().OpeningElement
	case ast.KindJsxSelfClosingElement:
		return node
	default:
		return nil
	}
}

func fixesToShort(sourceFile *ast.SourceFile, node *ast.Node) []rule.RuleFix {
	switch node.Kind {
	case ast.KindJsxElement:
		element := node.AsJsxElement()
		if element.OpeningElement == nil || element.ClosingElement == nil {
			return nil
		}
		return []rule.RuleFix{
			rule.RuleFixReplace(sourceFile, element.OpeningElement, "<>"),
			rule.RuleFixReplace(sourceFile, element.ClosingElement, "</>"),
		}
	case ast.KindJsxSelfClosingElement:
		return []rule.RuleFix{
			rule.RuleFixReplace(sourceFile, node, "<></>"),
		}
	default:
		return nil
	}
}

type fragmentMatcher struct {
	ctx                rule.RuleContext
	reactPragma        string
	fragmentPragma     string
	fragmentHasDot     bool
	dottedFragmentName string
	fragmentNames      map[string]bool
	definitions        *reactutil.VariableDefinitionLookup
}

func newFragmentMatcher(ctx rule.RuleContext, reactPragma, fragmentPragma string) *fragmentMatcher {
	m := &fragmentMatcher{
		ctx:            ctx,
		reactPragma:    reactPragma,
		fragmentPragma: fragmentPragma,
		fragmentHasDot: strings.ContainsRune(fragmentPragma, '.'),
	}
	if m.fragmentHasDot {
		m.dottedFragmentName = reactPragma + "." + fragmentPragma
	}
	// Mirrors upstream's file-level `fragmentNames` set. It deliberately
	// tracks import aliases by text and not by scope, so a later shadowing
	// binding with the same JSX tag name still matches the import path.
	if ctx.SourceFile != nil && ctx.SourceFile.Statements != nil {
		m.collectImportFragmentNames(ctx.SourceFile.Statements.Nodes)
	}
	return m
}

func (m *fragmentMatcher) isConfirmedFragment(opening *ast.Node) bool {
	tagName := reactutil.GetJsxTagName(opening)
	if tagName == nil {
		return false
	}
	switch tagName.Kind {
	case ast.KindIdentifier:
		return m.fragmentNames[tagName.AsIdentifier().Text]
	case ast.KindPropertyAccessExpression:
		if m.fragmentHasDot {
			return reactutil.GetJsxElementTypeString(tagName) == m.dottedFragmentName
		}
		pa := tagName.AsPropertyAccessExpression()
		name := pa.Name()
		if name == nil || name.Kind != ast.KindIdentifier || name.AsIdentifier().Text != m.fragmentPragma {
			return false
		}
		switch pa.Expression.Kind {
		case ast.KindIdentifier:
			return pa.Expression.AsIdentifier().Text == m.reactPragma
		case ast.KindThisKeyword:
			return m.reactPragma == "this"
		}
		return false
	}
	return false
}

func (m *fragmentMatcher) collectImportFragmentNames(statements []*ast.Node) {
	for _, stmt := range statements {
		if stmt == nil {
			continue
		}
		switch stmt.Kind {
		case ast.KindImportDeclaration:
			m.collectImportDeclaration(stmt)
		case ast.KindModuleDeclaration:
			body := stmt.AsModuleDeclaration().Body
			for body != nil && body.Kind == ast.KindModuleDeclaration {
				body = body.AsModuleDeclaration().Body
			}
			if body != nil && body.Kind == ast.KindModuleBlock {
				if block := body.AsModuleBlock(); block != nil && block.Statements != nil {
					m.collectImportFragmentNames(block.Statements.Nodes)
				}
			}
		}
	}
}

func (m *fragmentMatcher) collectImportDeclaration(node *ast.Node) {
	decl := node.AsImportDeclaration()
	if decl.ModuleSpecifier == nil ||
		decl.ModuleSpecifier.Kind != ast.KindStringLiteral ||
		decl.ModuleSpecifier.AsStringLiteral().Text != "react" ||
		decl.ImportClause == nil {
		return
	}
	importClause := decl.ImportClause.AsImportClause()
	if importClause.NamedBindings == nil || importClause.NamedBindings.Kind != ast.KindNamedImports {
		return
	}
	namedImports := importClause.NamedBindings.AsNamedImports()
	if namedImports.Elements == nil {
		return
	}
	for _, specNode := range namedImports.Elements.Nodes {
		spec := specNode.AsImportSpecifier()
		imported := spec.Name()
		if spec.PropertyName != nil {
			imported = spec.PropertyName
		}
		if imported == nil || imported.Kind != ast.KindIdentifier || imported.AsIdentifier().Text != m.fragmentPragma {
			continue
		}
		local := spec.Name()
		if local != nil && local.Kind == ast.KindIdentifier {
			if m.fragmentNames == nil {
				m.fragmentNames = map[string]bool{}
			}
			m.fragmentNames[local.AsIdentifier().Text] = true
		}
	}
}

func (m *fragmentMatcher) refersToReactFragment(ident *ast.Node) bool {
	if ident == nil {
		return false
	}
	if m.definitions == nil {
		m.definitions = reactutil.NewVariableDefinitionLookup(m.ctx)
	}
	definition := m.definitions.First(ident, ident.Text())
	if definition == nil {
		return false
	}
	return m.declarationRefersToReactFragment(definition)
}

func (m *fragmentMatcher) declarationRefersToReactFragment(decl *ast.Node) bool {
	if decl == nil {
		return false
	}
	switch decl.Kind {
	case ast.KindVariableDeclaration:
		return m.initializerRefersToReactFragment(decl.AsVariableDeclaration().Initializer)
	case ast.KindBindingElement:
		root := ast.GetRootDeclaration(decl)
		if root == nil || root.Kind != ast.KindVariableDeclaration {
			return false
		}
		return m.initializerRefersToReactFragment(root.AsVariableDeclaration().Initializer)
	default:
		return false
	}
}

func (m *fragmentMatcher) initializerRefersToReactFragment(init *ast.Node) bool {
	if init == nil {
		return false
	}
	init = ast.SkipParentheses(init)
	if init == nil {
		return false
	}

	if ast.IsOptionalChain(init) {
		return false
	}

	if init.Kind == ast.KindIdentifier && init.AsIdentifier().Text == m.reactPragma {
		return true
	}

	// Match only `<pragma>.<fragment>`, not `require('react').Fragment` or an
	// arbitrary pragma member. Only parentheses are transparent here; upstream
	// does not unwrap TS-only expression wrappers like `as`, `satisfies`, or `!`.
	if init.Kind == ast.KindPropertyAccessExpression {
		access := init.AsPropertyAccessExpression()
		property := access.Name()
		object := ast.SkipParentheses(access.Expression)
		if object != nil &&
			object.Kind == ast.KindIdentifier &&
			object.AsIdentifier().Text == m.reactPragma &&
			property != nil &&
			property.Kind == ast.KindIdentifier &&
			property.AsIdentifier().Text == m.fragmentPragma {
			return true
		}
	}

	return isRequireReactCall(init)
}

func isRequireReactCall(node *ast.Node) bool {
	if node == nil {
		return false
	}
	node = ast.SkipParentheses(node)
	if node == nil || node.Kind != ast.KindCallExpression {
		return false
	}
	if ast.IsOptionalChain(node) {
		return false
	}
	call := node.AsCallExpression()
	callee := ast.SkipParentheses(call.Expression)
	if callee == nil || callee.Kind != ast.KindIdentifier || callee.AsIdentifier().Text != "require" {
		return false
	}
	if call.Arguments == nil || len(call.Arguments.Nodes) == 0 {
		return false
	}
	// Do not use ast.IsRequireCall here: upstream only checks the first
	// argument and therefore accepts unusual calls like require('react', x).
	arg := ast.SkipParentheses(call.Arguments.Nodes[0])
	return arg != nil && arg.Kind == ast.KindStringLiteral && arg.AsStringLiteral().Text == "react"
}
