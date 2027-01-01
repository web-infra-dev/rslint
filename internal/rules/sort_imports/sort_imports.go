package sort_imports

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

//go:embed sort_imports.schema.json
var schemaJSON []byte

type memberSyntax uint8

const (
	syntaxNone memberSyntax = iota
	syntaxAll
	syntaxMultiple
	syntaxSingle
)

var syntaxNames = [4]string{
	syntaxNone:     "none",
	syntaxAll:      "all",
	syntaxMultiple: "multiple",
	syntaxSingle:   "single",
}

func parseMemberSyntax(name string) (memberSyntax, bool) {
	switch name {
	case "none":
		return syntaxNone, true
	case "all":
		return syntaxAll, true
	case "multiple":
		return syntaxMultiple, true
	case "single":
		return syntaxSingle, true
	default:
		return 0, false
	}
}

type options struct {
	ignoreCase            bool
	ignoreDeclarationSort bool
	ignoreMemberSort      bool
	allowSeparatedGroups  bool
	syntaxRank            [4]int
}

var defaultOptions = options{
	syntaxRank: [4]int{
		syntaxNone:     0,
		syntaxAll:      1,
		syntaxMultiple: 2,
		syntaxSingle:   3,
	},
}

func getOptions(ctx rule.RuleContext, raw []any) options {
	if len(raw) == 0 {
		return defaultOptions
	}
	return rule.CachedByOptions(ctx, raw, func() options {
		return parseOptions(raw)
	})
}

func parseOptions(raw []any) options {
	opts := defaultOptions
	if len(raw) == 0 {
		return opts
	}
	m, _ := raw[0].(map[string]any)
	if value, ok := m["ignoreCase"].(bool); ok {
		opts.ignoreCase = value
	}
	if value, ok := m["ignoreDeclarationSort"].(bool); ok {
		opts.ignoreDeclarationSort = value
	}
	if value, ok := m["ignoreMemberSort"].(bool); ok {
		opts.ignoreMemberSort = value
	}
	if value, ok := m["allowSeparatedGroups"].(bool); ok {
		opts.allowSeparatedGroups = value
	}
	if values, ok := m["memberSyntaxSortOrder"].([]any); ok && len(values) == 4 {
		ranks := [4]int{-1, -1, -1, -1}
		for i, value := range values {
			name, ok := value.(string)
			if !ok {
				return opts
			}
			syntax, valid := parseMemberSyntax(name)
			if !valid {
				return opts
			}
			if ranks[syntax] == -1 {
				ranks[syntax] = i
			}
		}
		opts.syntaxRank = ranks
	}
	return opts
}

type importMember struct {
	node *ast.Node
	name string
}

// declarationSortInfo extracts the syntax bucket and first local binding name
// of an ImportDeclaration without allocating a slice.
func declarationSortInfo(node *ast.Node) (memberSyntax, string, bool) {
	declaration := node.AsImportDeclaration()
	if declaration == nil || declaration.ImportClause == nil {
		return syntaxNone, "", false
	}
	clause := declaration.ImportClause.AsImportClause()
	if clause == nil {
		return syntaxNone, "", false
	}

	var firstName string
	count := 0
	firstIsNamespace := false

	if name := clause.Name(); name != nil && name.Kind == ast.KindIdentifier {
		firstName = name.AsIdentifier().Text
		count = 1
	}

	if clause.NamedBindings != nil {
		switch clause.NamedBindings.Kind {
		case ast.KindNamespaceImport:
			if ns := clause.NamedBindings.AsNamespaceImport(); ns != nil {
				if name := ns.Name(); name != nil && name.Kind == ast.KindIdentifier {
					if count == 0 {
						firstName = name.AsIdentifier().Text
						firstIsNamespace = true
					}
					count++
				}
			}
		case ast.KindNamedImports:
			named := clause.NamedBindings.AsNamedImports()
			if named != nil && named.Elements != nil {
				for _, element := range named.Elements.Nodes {
					specifier := element.AsImportSpecifier()
					if specifier == nil {
						continue
					}
					name := specifier.Name()
					if name == nil || name.Kind != ast.KindIdentifier {
						continue
					}
					if count == 0 {
						firstName = name.AsIdentifier().Text
					}
					count++
					if count >= 2 {
						break
					}
				}
			}
		}
	}

	if count == 0 {
		return syntaxNone, "", false
	}
	if firstIsNamespace {
		return syntaxAll, firstName, true
	}
	if count == 1 {
		return syntaxSingle, firstName, true
	}
	return syntaxMultiple, firstName, true
}

func sortableName(name string, ignoreCase bool) string {
	if ignoreCase {
		return ecmascript.StringToLowerCase(name)
	}
	return name
}

func namedImportMembers(node *ast.Node) ([]importMember, *ast.Node) {
	declaration := node.AsImportDeclaration()
	if declaration == nil || declaration.ImportClause == nil {
		return nil, nil
	}
	clause := declaration.ImportClause.AsImportClause()
	if clause == nil || clause.NamedBindings == nil || clause.NamedBindings.Kind != ast.KindNamedImports {
		return nil, nil
	}
	namedNode := clause.NamedBindings
	named := namedNode.AsNamedImports()
	if named == nil || named.Elements == nil || len(named.Elements.Nodes) < 2 {
		return nil, namedNode
	}
	members := make([]importMember, 0, len(named.Elements.Nodes))
	for _, element := range named.Elements.Nodes {
		specifier := element.AsImportSpecifier()
		if specifier == nil {
			continue
		}
		name := specifier.Name()
		if name == nil || name.Kind != ast.KindIdentifier {
			continue
		}
		members = append(members, importMember{node: element, name: name.AsIdentifier().Text})
	}
	return members, namedNode
}

func buildMemberFix(ctx rule.RuleContext, members []importMember, namedNode *ast.Node, ignoreCase bool) []rule.RuleFix {
	if len(members) < 2 || namedNode == nil {
		return nil
	}
	ranges := make([]core.TextRange, len(members))
	for i, member := range members {
		ranges[i] = utils.TrimNodeTextRange(ctx.SourceFile, member.node)
	}
	namedRange := utils.TrimNodeTextRange(ctx.SourceFile, namedNode)
	if namedComments := ctx.Comments.InRange(namedRange.Pos(), namedRange.End()); len(namedComments) > 0 {
		gapStart := namedRange.Pos()
		for _, memberRange := range ranges {
			if utils.HasCommentInSpan(namedComments, gapStart, memberRange.Pos()) {
				return nil
			}
			gapStart = memberRange.End()
		}
		if utils.HasCommentInSpan(namedComments, gapStart, namedRange.End()) {
			return nil
		}
	}
	sorted := slices.Clone(members)
	slices.SortStableFunc(sorted, func(a, b importMember) int {
		comparison := ecmascript.CompareStrings(sortableName(a.name, ignoreCase), sortableName(b.name, ignoreCase))
		if comparison != 0 {
			return comparison
		}
		// Upstream's comparator returns -1 rather than 0 for equal sortable
		// names. V8 consequently places the later case-equivalent specifier
		// first whenever some other inversion causes the fix to run.
		if a.node.Pos() > b.node.Pos() {
			return -1
		}
		return 1
	})
	text := ctx.SourceFile.Text()
	var replacement strings.Builder
	replacement.Grow(ranges[len(ranges)-1].End() - ranges[0].Pos())
	for i, member := range sorted {
		r := utils.TrimNodeTextRange(ctx.SourceFile, member.node)
		replacement.WriteString(text[r.Pos():r.End()])
		if i+1 < len(ranges) {
			replacement.WriteString(text[ranges[i].End():ranges[i+1].Pos()])
		}
	}
	return []rule.RuleFix{rule.RuleFixReplaceRange(core.NewTextRange(ranges[0].Pos(), ranges[len(ranges)-1].End()), replacement.String())}
}

// SortImportsRule enforces ordering between import declarations and within
// named import member lists.
// https://eslint.org/docs/latest/rules/sort-imports
var SortImportsRule = rule.Rule{
	Name:   "sort-imports",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, rawOptions []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifierInContext(ctx, "import") {
			return nil
		}
		opts := getOptions(ctx, rawOptions)
		if opts.ignoreDeclarationSort && opts.ignoreMemberSort {
			return nil
		}

		ruleCtx := ctx
		var previousDeclaration *ast.Node
		var previousSyntax memberSyntax
		var previousIndex int
		var previousFirstName string
		var previousHasFirst bool
		var lineMap []core.TextPos

		return rule.RuleListeners{
			ast.KindImportDeclaration: func(node *ast.Node) {
				if !opts.ignoreDeclarationSort {
					currentSyntax, rawFirstName, currentHasFirst := declarationSortInfo(node)
					currentIndex := opts.syntaxRank[currentSyntax]
					currentFirstName := ""
					if currentHasFirst {
						currentFirstName = sortableName(rawFirstName, opts.ignoreCase)
					}

					if previousDeclaration != nil && opts.allowSeparatedGroups {
						if lineMap == nil {
							lineMap = ruleCtx.SourceFile.ECMALineMap()
						}
						previousEndLine := scanner.ComputeLineOfPosition(lineMap, previousDeclaration.End())
						currentStartLine := scanner.ComputeLineOfPosition(lineMap, utils.TrimNodeTextRange(ruleCtx.SourceFile, node).Pos())
						if currentStartLine-previousEndLine > 1 {
							previousDeclaration = nil
						}
					}
					if previousDeclaration != nil {
						if currentIndex != previousIndex {
							if currentIndex < previousIndex {
								ruleCtx.ReportNode(node, rule.RuleMessage{Id: "unexpectedSyntaxOrder", Description: fmt.Sprintf("Expected '%s' syntax before '%s' syntax.", syntaxNames[currentSyntax], syntaxNames[previousSyntax])})
							}
						} else if previousHasFirst && currentHasFirst && ecmascript.CompareStrings(currentFirstName, previousFirstName) < 0 {
							ruleCtx.ReportNode(node, rule.RuleMessage{Id: "sortImportsAlphabetically", Description: "Imports should be sorted alphabetically."})
						}
					}
					previousDeclaration = node
					previousSyntax = currentSyntax
					previousIndex = currentIndex
					previousFirstName = currentFirstName
					previousHasFirst = currentHasFirst
				}

				if opts.ignoreMemberSort {
					return
				}
				namedMembers, namedNode := namedImportMembers(node)
				firstUnsorted := -1
				for i := 1; i < len(namedMembers); i++ {
					if ecmascript.CompareStrings(sortableName(namedMembers[i-1].name, opts.ignoreCase), sortableName(namedMembers[i].name, opts.ignoreCase)) > 0 {
						firstUnsorted = i
						break
					}
				}
				if firstUnsorted == -1 {
					return
				}
				member := namedMembers[firstUnsorted]
				ruleCtx.ReportNodeWithDeferredFixes(member.node, rule.RuleMessage{Id: "sortMembersAlphabetically", Description: fmt.Sprintf("Member '%s' of the import declaration should be sorted alphabetically.", member.name)}, func() []rule.RuleFix {
					return buildMemberFix(ruleCtx, namedMembers, namedNode, opts.ignoreCase)
				})
			},
		}
	},
}
