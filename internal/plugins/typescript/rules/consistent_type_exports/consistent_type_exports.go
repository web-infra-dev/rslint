package consistent_type_exports

import (
	_ "embed"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed consistent_type_exports.schema.json
var schemaJSON []byte

type ConsistentTypeExportsOptions struct {
	FixMixedExportsWithInlineTypeSpecifier bool `json:"fixMixedExportsWithInlineTypeSpecifier"`
}

// ConsistentTypeExportsRule enforces consistent type exports.
var ConsistentTypeExportsRule = rule.CreateRule(rule.Rule{
	Name:             "consistent-type-exports",
	Schema:           rule.NewSchema(schemaJSON),
	RequiresTypeInfo: true,
	Run:              run,
})

func parseOptions(options []any) ConsistentTypeExportsOptions {
	opts := ConsistentTypeExportsOptions{}
	if len(options) != 0 {
		optMap, _ := options[0].(map[string]any)
		opts.FixMixedExportsWithInlineTypeSpecifier, _ = optMap["fixMixedExportsWithInlineTypeSpecifier"].(bool)
	}
	return opts
}

func typeOverValueMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "typeOverValue",
		Description: "All exports in the declaration are only used as types. Use `export type`.",
	}
}

// reachesContentMapperFailureStub reports whether root itself is an unavailable
// content-mapper failure stub or transitively re-exports runtime values from
// one through value `export *`, namespace/named/local re-exports, `export import`,
// `export =`, or `export default`. Skipping type-only conversion prevents
// destructive autofixes when a content mapper cannot run without `--runExternalCode`.
func reachesContentMapperFailureStub(tc *checker.Checker, p *program.Program, root *ast.SourceFile) bool {
	if root == nil {
		return false
	}
	if root.IsContentMapperFailureStub() {
		return true
	}
	if p == nil || p.ContentMapperResolutionFor(nil) == nil {
		return false
	}
	visited := map[*ast.SourceFile]struct{}{root: {}}
	queue := []*ast.SourceFile{root}
	enqueue := func(target *ast.SourceFile) bool {
		if target == nil {
			return false
		}
		if target.IsContentMapperFailureStub() {
			return true
		}
		if _, seen := visited[target]; !seen {
			visited[target] = struct{}{}
			queue = append(queue, target)
		}
		return false
	}
	enqueueAll := func(targets []*ast.SourceFile) bool {
		for _, target := range targets {
			if enqueue(target) {
				return true
			}
		}
		return false
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur.Statements == nil {
			continue
		}
		for _, stmt := range cur.Statements.Nodes {
			switch stmt.Kind {
			case ast.KindExportAssignment:
				assign := stmt.AsExportAssignment()
				if assign.Expression != nil && enqueueAll(exportValueExprTargets(tc, p, cur, assign.Expression)) {
					return true
				}
			case ast.KindImportEqualsDeclaration:
				importDecl := stmt.AsImportEqualsDeclaration()
				if !ast.HasSyntacticModifier(stmt, ast.ModifierFlagsExport) || importDecl.IsTypeOnly {
					continue
				}
				if tc != nil {
					if _, known, lastAlias := isSymbolTypeBased(tc, tc.GetSymbolAtLocation(importDecl.Name())); !known {
						if enqueueAll(aliasTargetFiles(tc, p, lastAlias)) {
							return true
						}
					}
				} else if owner, spec := moduleSpecifierOfAliasDecl(stmt); owner != nil && spec != nil {
					if target := resolveModuleSpecifierTarget(p, owner, spec); target != nil && target.IsContentMapperFailureStub() {
						return true
					}
				}
			case ast.KindExportDeclaration:
				decl := stmt.AsExportDeclaration()
				if decl.IsTypeOnly {
					continue
				}
				if decl.ModuleSpecifier == nil {
					if tc != nil && decl.ExportClause != nil && decl.ExportClause.Kind == ast.KindNamedExports {
						for _, elem := range decl.ExportClause.AsNamedExports().Elements.Nodes {
							if elem.IsTypeOnly() {
								continue
							}
							if _, known, lastAlias := isSymbolTypeBased(tc, tc.GetSymbolAtLocation(elem.Name())); !known && lastAlias != nil {
								if enqueueAll(aliasTargetFiles(tc, p, lastAlias)) {
									return true
								}
							}
						}
					}
					continue
				}
				if !ast.IsStringLiteralLike(decl.ModuleSpecifier) {
					continue
				}
				followChain := false
				checkDirectStub := false
				if decl.ExportClause == nil {
					followChain = true
				} else if decl.ExportClause.Kind == ast.KindNamespaceExport {
					checkDirectStub = true
					if tc != nil {
						if _, known, _ := isSymbolTypeBased(tc, tc.GetSymbolAtLocation(decl.ExportClause.Name())); !known {
							followChain = true
						}
					}
				} else if decl.ExportClause.Kind == ast.KindNamedExports {
					for _, elem := range decl.ExportClause.AsNamedExports().Elements.Nodes {
						if elem.IsTypeOnly() {
							continue
						}
						checkDirectStub = true
						if tc != nil {
							if _, known, lastAlias := isSymbolTypeBased(tc, tc.GetSymbolAtLocation(elem.Name())); !known {
								followChain = true
								if enqueueAll(aliasTargetFiles(tc, p, lastAlias)) {
									return true
								}
								break
							}
						}
					}
				}
				if !followChain && !checkDirectStub {
					continue
				}
				target := resolveModuleSpecifierTarget(p, cur, decl.ModuleSpecifier)
				if target == nil {
					continue
				}
				if target.IsContentMapperFailureStub() {
					return true
				}
				if followChain {
					enqueue(target)
				}
			}
		}
	}
	return false
}

func exportValueExprTargets(tc *checker.Checker, p *program.Program, cur *ast.SourceFile, expr *ast.Node) []*ast.SourceFile {
	var seen collections.Set[*ast.Symbol]
	return exportValueExprTargetsSeen(tc, p, cur, expr, &seen)
}

func exportValueExprTargetsSeen(tc *checker.Checker, p *program.Program, cur *ast.SourceFile, expr *ast.Node, seen *collections.Set[*ast.Symbol]) []*ast.SourceFile {
	expr = ast.SkipParentheses(expr)
	if expr == nil {
		return nil
	}
	if ast.IsCallExpression(expr) {
		call := expr.AsCallExpression()
		if ast.IsIdentifier(call.Expression) && call.Expression.Text() == "require" &&
			call.Arguments != nil && len(call.Arguments.Nodes) == 1 && ast.IsStringLiteralLike(call.Arguments.Nodes[0]) {
			if target := resolveModuleSpecifierTarget(p, cur, call.Arguments.Nodes[0]); target != nil {
				return []*ast.SourceFile{target}
			}
		}
		return nil
	}
	if tc == nil {
		return nil
	}
	sym := tc.GetSymbolAtLocation(expr)
	if sym == nil || tc.IsUnknownSymbol(sym) {
		// For `export = mid.title` or `export import x = mid.title`, the member
		// symbol is missing on an unavailable stub; inspect the receiver instead.
		if ast.IsPropertyAccessExpression(expr) {
			return exportValueExprTargetsSeen(tc, p, cur, expr.AsPropertyAccessExpression().Expression, seen)
		}
		if ast.IsQualifiedName(expr) {
			return exportValueExprTargetsSeen(tc, p, cur, expr.AsQualifiedName().Left, seen)
		}
		return nil
	}
	return unresolvedOrModuleSymbolTargetsSeen(tc, p, sym, seen)
}

func unresolvedOrModuleSymbolTargetsSeen(tc *checker.Checker, p *program.Program, sym *ast.Symbol, seen *collections.Set[*ast.Symbol]) []*ast.SourceFile {
	var lastAlias *ast.Symbol
	for sym != nil && !tc.IsUnknownSymbol(sym) {
		for _, decl := range sym.Declarations() {
			if ast.IsTypeOnlyImportOrExportDeclaration(decl) {
				return nil
			}
		}
		if sym.Flags()&ast.SymbolFlagsValue != 0 {
			var targets []*ast.SourceFile
			for _, decl := range sym.Declarations() {
				if ast.IsSourceFile(decl) {
					targets = append(targets, decl.AsSourceFile())
				}
			}
			return targets
		}
		if sym.Flags()&ast.SymbolFlagsAlias == 0 {
			return nil
		}
		if !seen.AddIfAbsent(sym) {
			return nil
		}
		lastAlias = sym
		sym = tc.GetImmediateAliasedSymbol(sym)
	}
	return aliasTargetFilesSeen(tc, p, lastAlias, seen)
}

func aliasTargetFiles(tc *checker.Checker, p *program.Program, alias *ast.Symbol) []*ast.SourceFile {
	var seen collections.Set[*ast.Symbol]
	if alias != nil {
		seen.Add(alias)
	}
	return aliasTargetFilesSeen(tc, p, alias, &seen)
}

func aliasTargetFilesSeen(tc *checker.Checker, p *program.Program, alias *ast.Symbol, seen *collections.Set[*ast.Symbol]) []*ast.SourceFile {
	if alias == nil || p == nil {
		return nil
	}
	var targets []*ast.SourceFile
	for _, decl := range alias.Declarations() {
		if owner, spec := moduleSpecifierOfAliasDecl(decl); owner != nil && spec != nil {
			if target := resolveModuleSpecifierTarget(p, owner, spec); target != nil {
				targets = append(targets, target)
			}
			continue
		}
		if decl != nil && !ast.IsTypeOnlyImportOrExportDeclaration(decl) && ast.IsImportEqualsDeclaration(decl) {
			if ref := decl.AsImportEqualsDeclaration().ModuleReference; ref != nil && !ast.IsExternalModuleReference(ref) {
				targets = append(targets, exportValueExprTargetsSeen(tc, p, ast.GetSourceFileOfNode(decl), ref, seen)...)
			}
		}
	}
	return targets
}

func moduleSpecifierOfAliasDecl(decl *ast.Node) (*ast.SourceFile, *ast.StringLiteralLike) {
	if decl == nil || ast.IsTypeOnlyImportOrExportDeclaration(decl) {
		return nil, nil
	}
	var spec *ast.Node
	switch decl.Kind {
	case ast.KindExportSpecifier:
		if decl.Parent != nil && decl.Parent.Parent != nil && ast.IsExportDeclaration(decl.Parent.Parent) {
			exportDecl := decl.Parent.Parent.AsExportDeclaration()
			if !exportDecl.IsTypeOnly {
				spec = exportDecl.ModuleSpecifier
			}
		}
	case ast.KindNamespaceExport:
		if decl.Parent != nil && ast.IsExportDeclaration(decl.Parent) {
			exportDecl := decl.Parent.AsExportDeclaration()
			if !exportDecl.IsTypeOnly {
				spec = exportDecl.ModuleSpecifier
			}
		}
	case ast.KindImportSpecifier:
		if decl.Parent != nil && decl.Parent.Parent != nil && decl.Parent.Parent.Parent != nil && ast.IsImportDeclaration(decl.Parent.Parent.Parent) {
			spec = decl.Parent.Parent.Parent.AsImportDeclaration().ModuleSpecifier
		}
	case ast.KindImportClause:
		if decl.Parent != nil && ast.IsImportDeclaration(decl.Parent) {
			spec = decl.Parent.AsImportDeclaration().ModuleSpecifier
		}
	case ast.KindNamespaceImport:
		if decl.Parent != nil && decl.Parent.Parent != nil && ast.IsImportDeclaration(decl.Parent.Parent) {
			spec = decl.Parent.Parent.AsImportDeclaration().ModuleSpecifier
		}
	case ast.KindImportEqualsDeclaration:
		if ref := decl.AsImportEqualsDeclaration().ModuleReference; ref != nil && ast.IsExternalModuleReference(ref) {
			spec = ref.Expression()
		}
	}
	if spec == nil || !ast.IsStringLiteralLike(spec) {
		return nil, nil
	}
	return ast.GetSourceFileOfNode(decl), spec
}

func resolveModuleSpecifierTarget(p *program.Program, cur *ast.SourceFile, specifier *ast.StringLiteralLike) *ast.SourceFile {
	if p == nil || cur == nil || specifier == nil || !ast.IsStringLiteralLike(specifier) {
		return nil
	}
	if resolved := p.GetResolvedModuleFromModuleSpecifier(cur, specifier); resolved != nil && resolved.IsResolved() {
		if sf := p.GetSourceFileForResolvedModule(resolved.ResolvedFileName.AsString()); sf != nil {
			return sf
		}
	}
	if resolved := p.ResolveModuleName(specifier.Text(), cur.FileName().AsString(), core.ResolutionModeNone); resolved != nil && resolved.IsResolved() {
		return p.GetSourceFileForResolvedModule(resolved.ResolvedFileName.AsString())
	}
	return nil
}

func aliasReachesContentMapperFailureStub(tc *checker.Checker, p *program.Program, alias *ast.Symbol) bool {
	if alias == nil || p == nil || p.ContentMapperResolutionFor(nil) == nil {
		return false
	}
	for _, target := range aliasTargetFiles(tc, p, alias) {
		if reachesContentMapperFailureStub(tc, p, target) {
			return true
		}
	}
	return false
}

// Resolve one alias at a time: an intermediate type-only import or export can
// hide a value even when the final symbol is a class or another runtime value.
func isSymbolTypeBased(typeChecker *checker.Checker, symbol *ast.Symbol) (isType, known bool, lastAlias *ast.Symbol) {
	var seen collections.Set[*ast.Symbol]
	for symbol != nil && !typeChecker.IsUnknownSymbol(symbol) {
		for _, declaration := range symbol.Declarations() {
			if ast.IsTypeOnlyImportOrExportDeclaration(declaration) {
				return true, true, nil
			}
		}
		if symbol.Flags()&ast.SymbolFlagsValue != 0 {
			return false, true, nil
		}
		if symbol.Flags()&ast.SymbolFlagsAlias == 0 {
			return true, true, nil
		}
		lastAlias = symbol
		// Immediate aliases can form cycles. Resolving the final symbol first
		// would lose type-only imports whose module cannot be resolved.
		next := typeChecker.GetImmediateAliasedSymbol(symbol)
		// A terminal target cannot cycle; avoid allocating a set for the common
		// single-hop export of a local type or value.
		if next != nil && next.Flags()&ast.SymbolFlagsAlias != 0 && !seen.AddIfAbsent(symbol) {
			return false, false, nil
		}
		symbol = next
	}
	return false, false, lastAlias
}

func classifyExportSymbol(tc *checker.Checker, p *program.Program, symbol *ast.Symbol) (isType, known bool) {
	isType, known, lastAlias := isSymbolTypeBased(tc, symbol)
	if known || lastAlias == nil {
		return isType, known
	}
	if aliasReachesContentMapperFailureStub(tc, p, lastAlias) {
		return false, true
	}
	return false, false
}

func run(ctx rule.RuleContext, options []any) rule.RuleListeners {
	opts := parseOptions(options)
	return rule.RuleListeners{
		ast.KindExportDeclaration: func(node *ast.Node) {
			declaration := node.AsExportDeclaration()
			if declaration.IsTypeOnly {
				return
			}
			if declaration.ExportClause == nil || declaration.ExportClause.Kind == ast.KindNamespaceExport {
				if declaration.ModuleSpecifier == nil {
					return
				}
				// Use the Program's resolved source, not a raw exports table: star
				// exports and type-only star re-exports are resolved by the checker.
				// Upstream resolves without a usage mode, including in NodeNext
				// files; the import/require-specific cached resolution can differ.
				prog := program.FromContext(&ctx)
				resolved := prog.ResolveModuleName(declaration.ModuleSpecifier.Text(), ctx.SourceFile.FileName().AsString(), core.ResolutionModeNone)
				if resolved == nil {
					return
				}
				source := prog.GetSourceFileForResolvedModule(resolved.ResolvedFileName.AsString())
				if source == nil || reachesContentMapperFailureStub(ctx.TypeChecker, prog, source) {
					return
				}
				if prog.ContentMapperResolutionFor(nil) != nil {
					if modeTarget := resolveModuleSpecifierTarget(prog, ctx.SourceFile, declaration.ModuleSpecifier); modeTarget != nil && modeTarget != source && reachesContentMapperFailureStub(ctx.TypeChecker, prog, modeTarget) {
						return
					}
				}
				symbol := ctx.TypeChecker.GetSymbolAtLocation(source.AsNode())
				if symbol == nil {
					return
				}
				moduleType := ctx.TypeChecker.GetTypeOfSymbol(symbol)
				for _, property := range ctx.TypeChecker.GetPropertiesOfType(moduleType) {
					// GetPropertyOfType excludes values reached through export type *.
					if ctx.TypeChecker.GetPropertyOfType(moduleType, property.Name()) != nil {
						return
					}
				}
				ctx.ReportNodeWithDeferredFixes(node, typeOverValueMessage(), func() []rule.RuleFix {
					exportToken, _ := utils.TokenAtOrAfter(ctx.SourceFile, node.Pos())
					asterisk, _ := utils.TokenAtOrAfter(ctx.SourceFile, exportToken.End)
					return []rule.RuleFix{rule.RuleFixReplaceRange(core.NewTextRange(asterisk.Start, asterisk.Start), "type ")}
				})
				return
			}

			prog := program.FromContext(&ctx)
			var typeSpecifiers []*ast.Node
			hasValue := false
			for _, specifier := range declaration.ExportClause.AsNamedExports().Elements.Nodes {
				if specifier.IsTypeOnly() {
					continue
				}
				isType, known := classifyExportSymbol(ctx.TypeChecker, prog, ctx.TypeChecker.GetSymbolAtLocation(specifier.Name()))
				if !known {
					continue
				}
				if isType {
					typeSpecifiers = append(typeSpecifiers, specifier)
				} else {
					hasValue = true
				}
			}
			if len(typeSpecifiers) == 0 {
				return
			}
			if !hasValue {
				ctx.ReportNodeWithDeferredFixes(node, typeOverValueMessage(), func() []rule.RuleFix {
					return fixExportType(ctx.SourceFile, node)
				})
				return
			}

			names := make([]string, 0, len(typeSpecifiers))
			for _, specifier := range typeSpecifiers {
				names = append(names, specifier.PropertyNameOrName().Text())
			}
			exportNames := names[0]
			message := rule.RuleMessage{Id: "singleExportIsType"}
			if len(names) == 1 {
				message.Description = "Type export " + exportNames + " is not a value and should be exported using `export type`."
			} else {
				exportNames = strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
				message.Id = "multipleExportsAreTypes"
				message.Description = "Type exports " + exportNames + " are not values and should be exported using `export type`."
			}
			message.Data = map[string]string{"exportNames": exportNames}
			ctx.ReportNodeWithDeferredFixes(node, message, func() []rule.RuleFix {
				if opts.FixMixedExportsWithInlineTypeSpecifier {
					fixes := make([]rule.RuleFix, 0, len(typeSpecifiers))
					for _, specifier := range typeSpecifiers {
						fixes = append(fixes, rule.RuleFixInsertBefore(ctx.SourceFile, specifier, "type "))
					}
					return fixes
				}
				return fixSeparateExports(ctx, prog, node, typeSpecifiers)
			})
		},
	}
}

func fixExportType(source *ast.SourceFile, node *ast.Node) []rule.RuleFix {
	exportToken, _ := utils.TokenAtOrAfter(source, node.Pos())
	fixes := []rule.RuleFix{rule.RuleFixReplaceRange(core.NewTextRange(exportToken.End, exportToken.End), " type")}
	for _, specifier := range node.AsExportDeclaration().ExportClause.AsNamedExports().Elements.Nodes {
		if specifier.IsTypeOnly() {
			typeToken, _ := utils.TokenAtOrAfter(source, specifier.Pos())
			end := scanner.SkipTriviaEx(source.Text(), typeToken.End, &scanner.SkipTriviaOptions{StopAtComments: true})
			fixes = append(fixes, rule.RuleFixRemoveRange(core.NewTextRange(typeToken.Start, end)))
		}
	}
	return fixes
}

func fixSeparateExports(ctx rule.RuleContext, prog *program.Program, node *ast.Node, typeSpecifiers []*ast.Node) []rule.RuleFix {
	declaration := node.AsExportDeclaration()
	typeNames := make([]string, 0, len(typeSpecifiers))
	for _, specifier := range typeSpecifiers {
		typeNames = append(typeNames, specifierText(ctx.SourceFile, specifier))
	}
	var valueNames []string
	// Materialize the remaining specifiers only when an autofix is requested.
	// Upstream puts inferred types before existing inline type specifiers.
	for _, specifier := range declaration.ExportClause.AsNamedExports().Elements.Nodes {
		if specifier.IsTypeOnly() {
			typeNames = append(typeNames, specifierText(ctx.SourceFile, specifier))
		} else if isType, known := classifyExportSymbol(ctx.TypeChecker, prog, ctx.TypeChecker.GetSymbolAtLocation(specifier.Name())); known && !isType {
			valueNames = append(valueNames, specifierText(ctx.SourceFile, specifier))
		}
	}
	exportText := "export type { " + strings.Join(typeNames, ", ") + " }"
	if declaration.ModuleSpecifier != nil && declaration.ModuleSpecifier.Text() != "" {
		source := "'" + declaration.ModuleSpecifier.Text() + "'"
		if strings.ContainsAny(declaration.ModuleSpecifier.Text(), "'\\\r\n") {
			// Reuse the parsed literal rather than interpreting its escapes again
			// or introducing an unescaped quote in the new export declaration.
			source = utils.TrimmedNodeText(ctx.SourceFile, declaration.ModuleSpecifier)
		}
		exportText += " from " + source
	}
	return []rule.RuleFix{
		rule.RuleFixReplaceRange(utils.BracedNodeInnerRange(ctx.SourceFile, declaration.ExportClause), " "+strings.Join(valueNames, ", ")+" "),
		rule.RuleFixInsertBefore(ctx.SourceFile, node, exportText+";\n"),
	}
}

func specifierText(source *ast.SourceFile, specifier *ast.Node) string {
	nameText := func(name *ast.Node) string {
		if ast.IsStringLiteral(name) {
			return utils.TrimmedNodeText(source, name)
		}
		return name.Text()
	}
	local := nameText(specifier.PropertyNameOrName())
	exported := nameText(specifier.Name())
	if local != exported {
		return local + " as " + exported
	}
	return local
}
