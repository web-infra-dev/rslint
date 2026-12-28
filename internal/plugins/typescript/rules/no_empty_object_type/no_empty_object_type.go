package no_empty_object_type

import (
	_ "embed"
	"fmt"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
)

//go:embed no_empty_object_type.schema.json
var schemaJSON []byte

type NoEmptyObjectTypeOptions struct {
	AllowInterfaces  string
	AllowObjectTypes string
	AllowWithName    string
}

type parsedOptions struct {
	NoEmptyObjectTypeOptions
	allowWithNameTester *esregexp.RegExp
}

var defaultParsedOptions = parsedOptions{
	NoEmptyObjectTypeOptions: NoEmptyObjectTypeOptions{
		AllowInterfaces:  "never",
		AllowObjectTypes: "never",
	},
}

func parseOptions(options []any) parsedOptions {
	opts := defaultParsedOptions
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]interface{})
	if v, ok := optsMap["allowInterfaces"].(string); ok {
		opts.AllowInterfaces = v
	}
	if v, ok := optsMap["allowObjectTypes"].(string); ok {
		opts.AllowObjectTypes = v
	}
	if v, ok := optsMap["allowWithName"].(string); ok {
		opts.AllowWithName = v
		if v != "" {
			opts.allowWithNameTester, _ = esregexp.Compile(v, "u")
		}
	}
	return opts
}

func buildNoEmptyInterfaceMessage(option string) rule.RuleMessage {
	return rule.RuleMessage{
		Id: "noEmptyInterface",
		Description: "An empty interface declaration allows any non-nullish value, including literals like `0` and `\"\"`.\n" +
			"- If that's what you want, disable this lint rule with an inline comment or configure the '" + option + "' rule option.\n" +
			"- If you want a type meaning \"any object\", you probably want `object` instead.\n" +
			"- If you want a type meaning \"any value\", you probably want `unknown` instead.",
		Data: map[string]string{"option": option},
	}
}

func buildNoEmptyInterfaceWithSuperMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noEmptyInterfaceWithSuper",
		Description: "An interface declaring no members is equivalent to its supertype.",
	}
}

func buildNoEmptyObjectMessage(option string) rule.RuleMessage {
	return rule.RuleMessage{
		Id: "noEmptyObject",
		Description: "The `{}` (\"empty object\") type allows any non-nullish value, including literals like `0` and `\"\"`.\n" +
			"- If that's what you want, disable this lint rule with an inline comment or configure the '" + option + "' rule option.\n" +
			"- If you want a type meaning \"any object\", you probably want `object` instead.\n" +
			"- If you want a type meaning \"any value\", you probably want `unknown` instead.",
		Data: map[string]string{"option": option},
	}
}

func buildReplaceEmptyInterfaceMessage(replacement string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "replaceEmptyInterface",
		Description: fmt.Sprintf("Replace empty interface with `%s`.", replacement),
		Data:        map[string]string{"replacement": replacement},
	}
}

func buildReplaceEmptyInterfaceWithSuperMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "replaceEmptyInterfaceWithSuper",
		Description: "Replace empty interface with a type alias.",
	}
}

func buildReplaceEmptyObjectTypeMessage(replacement string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "replaceEmptyObjectType",
		Description: fmt.Sprintf("Replace `{}` with `%s`.", replacement),
		Data:        map[string]string{"replacement": replacement},
	}
}

// getExtendsClause returns the single `extends` heritage clause of an
// interface (or nil if absent).
func getExtendsClause(interfaceDecl *ast.InterfaceDeclaration) *ast.HeritageClause {
	if interfaceDecl.HeritageClauses == nil {
		return nil
	}
	for _, clause := range interfaceDecl.HeritageClauses.Nodes {
		heritageClause := clause.AsHeritageClause()
		if heritageClause == nil {
			continue
		}
		if heritageClause.Token == ast.KindExtendsKeyword {
			return heritageClause
		}
	}
	return nil
}

// isMergedWithOtherDeclaration reports whether an interface participates in
// TypeScript declaration merging with another interface or a class. Replacing
// one declaration with a type alias would make the resulting program invalid,
// so those diagnostics must not carry replacement suggestions.
//
// The binder handles ordinary same-file bindings without a checker lookup and
// naturally distinguishes unrelated lexical bindings. The checker fallback is
// still required for global and ambient bindings assembled across source files.
func isMergedWithOtherDeclaration(ctx rule.RuleContext, node *ast.Node, nameNode *ast.Node) bool {
	if node == nil || nameNode == nil {
		return false
	}
	binderSymbol := node.Symbol()
	if hasOtherInterfaceOrClassDeclaration(binderSymbol, node) {
		return true
	}
	if ctx.TypeChecker == nil {
		return false
	}
	return hasOtherInterfaceOrClassDeclaration(ctx.TypeChecker.GetSymbolAtLocation(nameNode), node)
}

func hasOtherInterfaceOrClassDeclaration(symbol *ast.Symbol, node *ast.Node) bool {
	if symbol == nil {
		return false
	}
	for _, decl := range symbol.Declarations() {
		if decl != node && (decl.Kind == ast.KindClassDeclaration || decl.Kind == ast.KindInterfaceDeclaration) {
			return true
		}
	}
	return false
}

func canSuggestInterfaceReplacement(ctx rule.RuleContext, node *ast.Node, nameNode *ast.Node) bool {
	if ast.HasSyntacticModifier(node, ast.ModifierFlagsExport) && ast.HasSyntacticModifier(node, ast.ModifierFlagsDefault) {
		return false
	}
	return !isMergedWithOtherDeclaration(ctx, node, nameNode)
}

// typeParametersText returns the bracketed type-parameter clause text
// (`<T, U>`) or empty string when no type parameters are present. The
// brackets are located via tsgo's scanner rather than by ±1 on the inner
// element ranges so that whitespace / line breaks / trailing commas
// between `<`, the parameters, and `>` are preserved verbatim.
//
// tsgo's `parseDelimitedList` consumes the trailing comma (when present) and
// returns a NodeList whose End() points at `>`'s `TokenFullStart`, so we can
// safely scan from there to find `>` itself — there is no risk of the
// scanner returning the comma's range.
func typeParametersText(ctx rule.RuleContext, interfaceDecl *ast.InterfaceDeclaration) string {
	if interfaceDecl.TypeParameters == nil || len(interfaceDecl.TypeParameters.Nodes) == 0 {
		return ""
	}
	ltRange := scanner.GetRangeOfTokenAtPosition(ctx.SourceFile, interfaceDecl.Name().End())
	gtRange := scanner.GetRangeOfTokenAtPosition(ctx.SourceFile, interfaceDecl.TypeParameters.End())
	return ctx.SourceFile.Text()[ltRange.Pos():gtRange.End()]
}

// interfaceFixRange returns the source range to replace when rewriting an
// `interface` declaration to a `type` alias. The range starts at the
// `interface` keyword (not the first modifier and not any leading trivia),
// which mirrors typescript-eslint's TSInterfaceDeclaration.range[0]
// convention: modifiers AND any trivia between modifiers and the `interface`
// keyword (e.g. `export /* doc */ interface Foo`) are preserved verbatim by
// being outside the replace range.
func interfaceFixRange(ctx rule.RuleContext, interfaceDecl *ast.InterfaceDeclaration, node *ast.Node) core.TextRange {
	pos := utils.TrimNodeTextRange(ctx.SourceFile, node).Pos()
	if modifiers := interfaceDecl.Modifiers(); modifiers != nil && len(modifiers.Nodes) > 0 {
		last := modifiers.Nodes[len(modifiers.Nodes)-1]
		pos = scanner.GetRangeOfTokenAtPosition(ctx.SourceFile, last.End()).Pos()
	}
	return core.NewTextRange(pos, node.End())
}

// Keep listener construction outside Run so ctx does not escape when both
// interface and object-type checks are disabled by options.
func buildListeners(ctx rule.RuleContext, opts parsedOptions) rule.RuleListeners {
	allowWithNameTester := opts.allowWithNameTester
	listeners := rule.RuleListeners{}

	if opts.AllowInterfaces != "always" {
		listeners[ast.KindInterfaceDeclaration] = func(node *ast.Node) {
			interfaceDecl := node.AsInterfaceDeclaration()
			if interfaceDecl == nil {
				return
			}
			nameNode := interfaceDecl.Name()
			if nameNode == nil {
				return
			}
			if allowWithNameTester != nil {
				if id := nameNode.AsIdentifier(); id != nil && allowWithNameTester.TestOrTimeout(id.Text) {
					return
				}
			}

			if interfaceDecl.Members != nil && len(interfaceDecl.Members.Nodes) > 0 {
				return
			}

			extendClause := getExtendsClause(interfaceDecl)
			extendCount := 0
			if extendClause != nil && extendClause.Types != nil {
				extendCount = len(extendClause.Types.Nodes)
			}

			if extendCount == 1 && opts.AllowInterfaces == "with-single-extends" {
				return
			}
			if extendCount > 1 {
				return
			}

			if extendCount == 0 {
				ctx.ReportNodeWithDeferredSuggestions(nameNode, buildNoEmptyInterfaceMessage("allowInterfaces"), func() []rule.RuleSuggestion {
					if !canSuggestInterfaceReplacement(ctx, node, nameNode) {
						return nil
					}
					nameText := utils.TrimmedNodeText(ctx.SourceFile, nameNode)
					typeParam := typeParametersText(ctx, interfaceDecl)
					fixRange := interfaceFixRange(ctx, interfaceDecl, node)
					suggestions := make([]rule.RuleSuggestion, 0, 2)
					for _, replacement := range []string{"object", "unknown"} {
						suggestions = append(suggestions, rule.RuleSuggestion{
							Message: buildReplaceEmptyInterfaceMessage(replacement),
							FixesArr: []rule.RuleFix{
								rule.RuleFixReplaceRange(fixRange, fmt.Sprintf("type %s%s = %s", nameText, typeParam, replacement)),
							},
						})
					}
					return suggestions
				})
				return
			}

			// extendCount == 1 here.
			ctx.ReportNodeWithDeferredSuggestions(nameNode, buildNoEmptyInterfaceWithSuperMessage(), func() []rule.RuleSuggestion {
				if !canSuggestInterfaceReplacement(ctx, node, nameNode) {
					return nil
				}
				nameText := utils.TrimmedNodeText(ctx.SourceFile, nameNode)
				typeParam := typeParametersText(ctx, interfaceDecl)
				fixRange := interfaceFixRange(ctx, interfaceDecl, node)
				extendedTypeText := utils.TrimmedNodeText(ctx.SourceFile, extendClause.Types.Nodes[0])
				return []rule.RuleSuggestion{{
					Message: buildReplaceEmptyInterfaceWithSuperMessage(),
					FixesArr: []rule.RuleFix{
						rule.RuleFixReplaceRange(fixRange, fmt.Sprintf("type %s%s = %s", nameText, typeParam, extendedTypeText)),
					},
				}}
			})
		}
	}

	if opts.AllowObjectTypes != "always" {
		listeners[ast.KindTypeLiteral] = func(node *ast.Node) {
			typeLiteral := node.AsTypeLiteralNode()
			if typeLiteral == nil {
				return
			}
			if typeLiteral.Members != nil && len(typeLiteral.Members.Nodes) > 0 {
				return
			}
			// TSESTree omits type parentheses, so unwrap ParenthesizedType before
			// checking enclosing intersection or type-alias contexts.
			parent := node.Parent
			for parent != nil && parent.Kind == ast.KindParenthesizedType {
				parent = parent.Parent
			}
			if parent != nil && parent.Kind == ast.KindIntersectionType {
				return
			}
			if allowWithNameTester != nil && parent != nil && parent.Kind == ast.KindTypeAliasDeclaration {
				typeAlias := parent.AsTypeAliasDeclaration()
				if typeAlias != nil {
					aliasName := typeAlias.Name()
					if aliasName != nil {
						if id := aliasName.AsIdentifier(); id != nil && allowWithNameTester.TestOrTimeout(id.Text) {
							return
						}
					}
				}
			}

			ctx.ReportNodeWithDeferredSuggestions(node, buildNoEmptyObjectMessage("allowObjectTypes"), func() []rule.RuleSuggestion {
				suggestions := make([]rule.RuleSuggestion, 0, 2)
				for _, replacement := range []string{"object", "unknown"} {
					suggestions = append(suggestions, rule.RuleSuggestion{
						Message: buildReplaceEmptyObjectTypeMessage(replacement),
						FixesArr: []rule.RuleFix{
							rule.RuleFixReplace(ctx.SourceFile, node, replacement),
						},
					})
				}
				return suggestions
			})
		}
	}

	return listeners
}

var NoEmptyObjectTypeRule = rule.CreateRule(rule.Rule{
	Name:   "no-empty-object-type",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		var opts parsedOptions
		if len(options) == 0 {
			opts = defaultParsedOptions
		} else {
			opts = rule.CachedByOptions(ctx, options, func() parsedOptions {
				return parseOptions(options)
			})
		}

		if opts.AllowInterfaces == "always" && opts.AllowObjectTypes == "always" {
			return nil
		}
		return buildListeners(ctx, opts)
	},
})
