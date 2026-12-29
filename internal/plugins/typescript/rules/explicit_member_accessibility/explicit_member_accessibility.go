package explicit_member_accessibility

import (
	_ "embed"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed explicit_member_accessibility.schema.json
var schemaJSON []byte

type accessibilityLevel string

const (
	levelExplicit accessibilityLevel = "explicit"
	levelNoPublic accessibilityLevel = "no-public"
	levelOff      accessibilityLevel = "off"
)

type overrides struct {
	accessors           accessibilityLevel
	constructors        accessibilityLevel
	methods             accessibilityLevel
	parameterProperties accessibilityLevel
	properties          accessibilityLevel
}

type options struct {
	accessibility      accessibilityLevel
	ignoredMethodNames map[string]struct{}
	overrides          overrides
	ctorCheck          accessibilityLevel
	accessorCheck      accessibilityLevel
	methodCheck        accessibilityLevel
	propCheck          accessibilityLevel
	paramPropCheck     accessibilityLevel
	allOff             bool
}

var defaultOptions = options{
	accessibility:  levelExplicit,
	ctorCheck:      levelExplicit,
	accessorCheck:  levelExplicit,
	methodCheck:    levelExplicit,
	propCheck:      levelExplicit,
	paramPropCheck: levelExplicit,
}

func parseOptions(rawOpts []any) options {
	opts := defaultOptions
	if len(rawOpts) == 0 {
		return opts
	}
	optsMap, _ := rawOpts[0].(map[string]interface{})
	if v, ok := optsMap["accessibility"].(string); ok {
		opts.accessibility = accessibilityLevel(v)
	}
	if v, ok := optsMap["ignoredMethodNames"].([]interface{}); ok && len(v) > 0 {
		ignored := make(map[string]struct{}, len(v))
		for _, n := range v {
			if s, ok := n.(string); ok {
				ignored[s] = struct{}{}
			}
		}
		if len(ignored) > 0 {
			opts.ignoredMethodNames = ignored
		}
	}
	if ov, ok := optsMap["overrides"].(map[string]interface{}); ok {
		if v, ok := ov["accessors"].(string); ok {
			opts.overrides.accessors = accessibilityLevel(v)
		}
		if v, ok := ov["constructors"].(string); ok {
			opts.overrides.constructors = accessibilityLevel(v)
		}
		if v, ok := ov["methods"].(string); ok {
			opts.overrides.methods = accessibilityLevel(v)
		}
		if v, ok := ov["parameterProperties"].(string); ok {
			opts.overrides.parameterProperties = accessibilityLevel(v)
		}
		if v, ok := ov["properties"].(string); ok {
			opts.overrides.properties = accessibilityLevel(v)
		}
	}
	opts.ctorCheck = resolveCheck(opts.accessibility, opts.overrides.constructors)
	opts.accessorCheck = resolveCheck(opts.accessibility, opts.overrides.accessors)
	opts.methodCheck = resolveCheck(opts.accessibility, opts.overrides.methods)
	opts.propCheck = resolveCheck(opts.accessibility, opts.overrides.properties)
	opts.paramPropCheck = resolveCheck(opts.accessibility, opts.overrides.parameterProperties)
	opts.allOff = opts.ctorCheck == levelOff && opts.accessorCheck == levelOff &&
		opts.methodCheck == levelOff && opts.propCheck == levelOff && opts.paramPropCheck == levelOff
	return opts
}

func resolveCheck(base, override accessibilityLevel) accessibilityLevel {
	if override != "" {
		return override
	}
	return base
}

func buildMissingAccessibilityMessage(nodeType, name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "missingAccessibility",
		Description: "Missing accessibility modifier on " + nodeType + " " + name + ".",
	}
}

func buildUnwantedPublicAccessibilityMessage(nodeType, name string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unwantedPublicAccessibility",
		Description: "Public accessibility modifier on " + nodeType + " " + name + ".",
	}
}

func buildAddExplicitAccessibilityMessage(accessibility string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "addExplicitAccessibility",
		Description: "Add '" + accessibility + "' accessibility modifier",
	}
}

// requiresQuoting reports whether the given name must be quoted to be a valid
// JavaScript property identifier (e.g. contains spaces or special chars).
// Mirrors the upstream `requiresQuoting` in @typescript-eslint/type-utils,
// which asks the TypeScript compiler — `ts.isIdentifierStart` and
// `ts.isIdentifierPart` — so this asks tsgo's scanner rather than deciding
// what a letter is on its own.
func requiresQuoting(s string) bool {
	if s == "" {
		return true
	}
	for index, r := range s {
		// Upstream reads one UTF-16 code unit at a time, and neither half of a
		// surrogate pair is an identifier character, so a name holding one has
		// to be quoted.
		if r > 0xFFFF {
			return true
		}
		if index == 0 {
			if !scanner.IsIdentifierStart(r) {
				return true
			}
		} else if !scanner.IsIdentifierPart(r) {
			return true
		}
	}
	return false
}

// getMemberName returns the diagnostic-friendly member name, matching upstream
// getNameFromMember in @typescript-eslint/eslint-plugin/util/misc.ts.
//
// tsgo's AST differs from ESLint's ESTree in two ways relevant here:
//   - ConstructorDeclaration has no Name() — ESLint synthesizes an Identifier
//     "constructor" as the key.
//   - A computed property name `[x]` is wrapped in a ComputedPropertyName node
//     in tsgo, whereas ESLint exposes the inner expression directly as
//     `member.key`. We unwrap to match.
func getMemberName(sf *ast.SourceFile, member *ast.Node) string {
	if member.Kind == ast.KindConstructor {
		return "constructor"
	}
	nameNode := member.Name()
	if nameNode == nil {
		return ""
	}
	if nameNode.Kind == ast.KindComputedPropertyName {
		expr := nameNode.AsComputedPropertyName().Expression
		if expr != nil {
			nameNode = expr
		}
	}
	switch nameNode.Kind {
	case ast.KindIdentifier:
		return nameNode.AsIdentifier().Text
	case ast.KindPrivateIdentifier:
		return "#" + nameNode.AsPrivateIdentifier().Text
	case ast.KindStringLiteral:
		text := nameNode.AsStringLiteral().Text
		if requiresQuoting(text) {
			return `"` + text + `"`
		}
		return text
	case ast.KindNumericLiteral:
		text := nameNode.AsNumericLiteral().Text
		if requiresQuoting(text) {
			return `"` + text + `"`
		}
		return text
	case ast.KindBigIntLiteral:
		// Upstream's `${member.key.value}` for a BigInt literal coerces
		// to the decimal string without the `n` suffix. tsgo stores the
		// raw text including `n`, so strip it.
		text := nameNode.AsBigIntLiteral().Text
		text = strings.TrimSuffix(text, "n")
		if requiresQuoting(text) {
			return `"` + text + `"`
		}
		return text
	}
	r := utils.TrimNodeTextRange(sf, nameNode)
	return sf.Text()[r.Pos():r.End()]
}

// memberHeadStart is the position to use as the start of the report range
// when emitting `missingAccessibility`. It matches upstream getMemberHeadLoc:
// the position of the first non-decorator modifier, or — when only decorators
// are present (or no modifiers at all) — the position of the next token.
func memberHeadStart(sf *ast.SourceFile, node *ast.Node) int {
	mods := node.Modifiers()
	if mods != nil {
		var lastDecoratorEnd = -1
		hasJSDocModifier := false
		for _, m := range mods.Nodes {
			if utils.IsJSDocSyntaxNode(m) {
				hasJSDocModifier = true
				continue
			}
			if m.Kind == ast.KindDecorator {
				lastDecoratorEnd = m.End()
				continue
			}
			return utils.TrimNodeTextRange(sf, m).Pos()
		}
		if lastDecoratorEnd >= 0 {
			return scanner.SkipTrivia(sf.Text(), lastDecoratorEnd)
		}
		if hasJSDocModifier {
			return scanner.SkipTrivia(sf.Text(), node.Pos())
		}
	}
	return utils.TrimNodeTextRange(sf, node).Pos()
}

// methodOrPropertyHeadEnd is the position of the end of the head range
// (the end of the member key for methods/properties, or the end of the
// `constructor` keyword for constructors).
func methodOrPropertyHeadEnd(sf *ast.SourceFile, node *ast.Node) int {
	if node.Kind == ast.KindConstructor {
		// Compute position of the `constructor` keyword: it is the next token
		// after any modifiers. Then add the length of the keyword.
		text := sf.Text()
		ctorStart := memberHeadStart(sf, node)
		if mods := node.Modifiers(); mods != nil {
			for _, modifier := range mods.Nodes {
				if !utils.IsJSDocSyntaxNode(modifier) {
					ctorStart = scanner.SkipTrivia(text, modifier.End())
				}
			}
		}
		return ctorStart + len("constructor")
	}
	if name := node.Name(); name != nil {
		return name.End()
	}
	return node.End()
}

// findPublicKeyword locates the `public` modifier on a class member or parameter
// property and returns its keyword range and source end. The latter lets the
// autofix range remain deferred until a consumer requests fixes.
func findPublicKeyword(sf *ast.SourceFile, node *ast.Node) (kwRange core.TextRange, keywordEnd int, ok bool) {
	mods := node.Modifiers()
	if mods == nil {
		return core.TextRange{}, 0, false
	}
	for _, m := range mods.Nodes {
		if utils.IsJSDocSyntaxNode(m) || m.Kind != ast.KindPublicKeyword {
			continue
		}
		return utils.TrimNodeTextRange(sf, m), m.End(), true
	}
	return core.TextRange{}, 0, false
}

func publicRemovalRange(sf *ast.SourceFile, kwRange core.TextRange, keywordEnd int) core.TextRange {
	text := sf.Text()
	end := keywordEnd
	for end < len(text) {
		c := text[end]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			end++
			continue
		}
		break
	}
	return core.NewTextRange(kwRange.Pos(), end)
}

// accessibilityOf returns the explicit accessibility keyword represented by
// modifier flags, or "" when no accessibility modifier is present.
func accessibilityOf(flags ast.ModifierFlags) string {
	if flags&ast.ModifierFlagsPublic != 0 {
		return "public"
	}
	if flags&ast.ModifierFlagsPrivate != 0 {
		return "private"
	}
	if flags&ast.ModifierFlagsProtected != 0 {
		return "protected"
	}
	return ""
}

// missingAccessibilitySuggestions returns the three "Add 'public/private/protected' "
// suggestion fixes at a previously resolved member-head position.
func missingAccessibilitySuggestions(insertPos int) []rule.RuleSuggestion {
	insertRange := core.NewTextRange(insertPos, insertPos)
	build := func(accessibility string) rule.RuleSuggestion {
		return rule.RuleSuggestion{
			Message:  buildAddExplicitAccessibilityMessage(accessibility),
			FixesArr: []rule.RuleFix{rule.RuleFixReplaceRange(insertRange, accessibility+" ")},
		}
	}
	return []rule.RuleSuggestion{build("public"), build("private"), build("protected")}
}

func memberNodeType(kind ast.Kind) string {
	switch kind {
	case ast.KindGetAccessor:
		return "get property accessor"
	case ast.KindSetAccessor:
		return "set property accessor"
	default:
		return "method definition"
	}
}

// isClassMember reports whether the given node is a direct member of a class
// declaration / class expression. Several listener kinds (KindMethodDeclaration,
// KindGetAccessor, KindSetAccessor, KindPropertyDeclaration) also fire for
// object literal members in tsgo, but the upstream rule only inspects class
// members (its ESTree selectors are MethodDefinition / PropertyDefinition,
// neither of which exists for object literals or interfaces).
func isClassMember(node *ast.Node) bool {
	if node.Parent == nil {
		return false
	}
	switch node.Parent.Kind {
	case ast.KindClassDeclaration, ast.KindClassExpression:
		return true
	}
	return false
}

// Keep listener construction outside Run so ctx does not escape when all
// member checks are disabled by options.
func buildListeners(ctx rule.RuleContext, opts options) rule.RuleListeners {
	sf := ctx.SourceFile
	isJSFile := ast.IsSourceFileJS(sf)

	ctorCheck := opts.ctorCheck
	accessorCheck := opts.accessorCheck
	methodCheck := opts.methodCheck
	propCheck := opts.propCheck
	paramPropCheck := opts.paramPropCheck

	reportMissingAccessibility := func(textRange core.TextRange, nodeType, name string) {
		msg := buildMissingAccessibilityMessage(nodeType, name)
		if isJSFile {
			// TypeScript accessibility modifiers are invalid syntax in JS files
			// (TS8009), so preserve the diagnostic without TS-only suggestions.
			ctx.ReportRange(textRange, msg)
			return
		}
		ctx.ReportRangeWithDeferredSuggestions(
			textRange,
			msg,
			func() []rule.RuleSuggestion {
				return missingAccessibilitySuggestions(textRange.Pos())
			},
		)
	}

	checkMethod := func(node *ast.Node) {
		var check accessibilityLevel
		switch node.Kind {
		case ast.KindMethodDeclaration:
			check = methodCheck
		case ast.KindConstructor:
			check = ctorCheck
		case ast.KindGetAccessor, ast.KindSetAccessor:
			check = accessorCheck
		default:
			check = methodCheck
		}
		if check == levelOff {
			return
		}
		if !isClassMember(node) {
			return
		}
		nameNode := node.Name()
		if nameNode != nil && nameNode.Kind == ast.KindPrivateIdentifier {
			return
		}

		accessibility := accessibilityOf(utils.ESTreeModifierFlags(node))
		switch check {
		case levelNoPublic:
			if accessibility != "public" {
				return
			}
		case levelExplicit:
			if accessibility != "" {
				return
			}
		default:
			return
		}
		methodName := getMemberName(sf, node)
		if _, ignored := opts.ignoredMethodNames[methodName]; ignored {
			return
		}
		nodeType := memberNodeType(node.Kind)

		if check == levelNoPublic {
			kwRange, keywordEnd, ok := findPublicKeyword(sf, node)
			if !ok {
				return
			}
			ctx.ReportRangeWithDeferredFixes(
				kwRange,
				buildUnwantedPublicAccessibilityMessage(nodeType, methodName),
				func() []rule.RuleFix {
					return []rule.RuleFix{rule.RuleFixRemoveRange(publicRemovalRange(sf, kwRange, keywordEnd))}
				},
			)
			return
		}
		start := memberHeadStart(sf, node)
		end := methodOrPropertyHeadEnd(sf, node)
		reportMissingAccessibility(core.NewTextRange(start, end), nodeType, methodName)
	}

	checkProperty := func(node *ast.Node) {
		if propCheck == levelOff {
			return
		}
		if !isClassMember(node) {
			return
		}
		nameNode := node.Name()
		if nameNode != nil && nameNode.Kind == ast.KindPrivateIdentifier {
			return
		}

		accessibility := accessibilityOf(utils.ESTreeModifierFlags(node))
		switch propCheck {
		case levelNoPublic:
			if accessibility != "public" {
				return
			}
		case levelExplicit:
			if accessibility != "" {
				return
			}
		default:
			return
		}
		propertyName := getMemberName(sf, node)
		const nodeType = "class property"

		if propCheck == levelNoPublic {
			kwRange, keywordEnd, ok := findPublicKeyword(sf, node)
			if !ok {
				return
			}
			ctx.ReportRangeWithDeferredFixes(
				kwRange,
				buildUnwantedPublicAccessibilityMessage(nodeType, propertyName),
				func() []rule.RuleFix {
					return []rule.RuleFix{rule.RuleFixRemoveRange(publicRemovalRange(sf, kwRange, keywordEnd))}
				},
			)
			return
		}
		start := memberHeadStart(sf, node)
		end := methodOrPropertyHeadEnd(sf, node)
		reportMissingAccessibility(core.NewTextRange(start, end), nodeType, propertyName)
	}

	checkParameterProperty := func(node *ast.Node) {
		if paramPropCheck == levelOff || node.Parent == nil || node.Parent.Kind != ast.KindConstructor {
			return
		}
		modifierFlags := node.ModifierFlags()
		if modifierFlags&ast.ModifierFlagsParameterPropertyModifier == 0 {
			return
		}
		paramName := node.Name()
		if paramName == nil || paramName.Kind != ast.KindIdentifier {
			return
		}
		const nodeType = "parameter property"
		nodeName := paramName.AsIdentifier().Text
		accessibility := accessibilityOf(modifierFlags)

		switch paramPropCheck {
		case levelExplicit:
			if accessibility != "" {
				return
			}
			start := memberHeadStart(sf, node)
			end := paramName.End()
			reportMissingAccessibility(core.NewTextRange(start, end), nodeType, nodeName)
		case levelNoPublic:
			// Upstream only flags `public readonly` parameter properties under
			// no-public. A bare `public x` parameter would lose its parameter-
			// property semantics if `public` were removed, so it is left alone.
			if accessibility != "public" || modifierFlags&ast.ModifierFlagsReadonly == 0 {
				return
			}
			kwRange, keywordEnd, ok := findPublicKeyword(sf, node)
			if !ok {
				return
			}
			ctx.ReportRangeWithDeferredFixes(
				kwRange,
				buildUnwantedPublicAccessibilityMessage(nodeType, nodeName),
				func() []rule.RuleFix {
					return []rule.RuleFix{rule.RuleFixRemoveRange(publicRemovalRange(sf, kwRange, keywordEnd))}
				},
			)
		}
	}

	listeners := make(rule.RuleListeners, 6)
	if methodCheck != levelOff {
		listeners[ast.KindMethodDeclaration] = checkMethod
	}
	if ctorCheck != levelOff {
		listeners[ast.KindConstructor] = checkMethod
	}
	if accessorCheck != levelOff {
		listeners[ast.KindGetAccessor] = checkMethod
		listeners[ast.KindSetAccessor] = checkMethod
	}
	if propCheck != levelOff {
		listeners[ast.KindPropertyDeclaration] = checkProperty
	}
	if paramPropCheck != levelOff {
		listeners[ast.KindParameter] = checkParameterProperty
	}
	return listeners
}

var ExplicitMemberAccessibilityRule = rule.CreateRule(rule.Rule{
	Name:   "explicit-member-accessibility",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, rawOptions []any) rule.RuleListeners {
		var opts options
		if len(rawOptions) == 0 {
			opts = defaultOptions
		} else {
			opts = rule.CachedByOptions(ctx, rawOptions, func() options {
				return parseOptions(rawOptions)
			})
		}
		if opts.allOff {
			return nil
		}
		return buildListeners(ctx, opts)
	},
})
