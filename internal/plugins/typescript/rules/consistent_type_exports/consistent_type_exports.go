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

type hasContentMapperFailureStubKey struct{}

// programHasContentMapperFailureStub reports whether the program loaded at
// least one unavailable content-mapper failure stub (when `--runExternalCode`
// is disabled). When true, the type checker can erase runtime export types
// through arbitrary type queries, `import type`, ambient globals, or re-exports,
// so unclassified exports must not be converted to type-only or dropped.
func programHasContentMapperFailureStub(p *program.Program) bool {
	if p == nil || p.ContentMapperResolutionFor(nil) == nil {
		return false
	}
	return program.Cached(p, hasContentMapperFailureStubKey{}, func() bool {
		for _, sf := range p.SourceFiles() {
			if sf.IsContentMapperFailureStub() {
				return true
			}
		}
		return false
	})
}

type exportSurfaceKind uint8

const (
	exportSurfaceNone exportSurfaceKind = iota
	exportSurfaceReexportOnly
	exportSurfaceLocalValue
)

// starExportMayHideContentMapperValue reports whether a star export target with
// zero checker-visible value properties may still expose runtime values whose
// types were erased by an unavailable content-mapper stub. Modules whose export
// surface is strictly pure types still report `typeOverValue`.
func starExportMayHideContentMapperValue(
	tc *checker.Checker,
	p *program.Program,
	origin *ast.SourceFile,
	specifier *ast.StringLiteralLike,
	source *ast.SourceFile,
) bool {
	visited := map[*ast.SourceFile]struct{}{}
	queue := make([]*ast.SourceFile, 0, 2)
	enqueue := func(sf *ast.SourceFile) bool {
		if sf == nil {
			return false
		}
		if sf.IsContentMapperFailureStub() {
			return true
		}
		if _, seen := visited[sf]; !seen {
			visited[sf] = struct{}{}
			queue = append(queue, sf)
		}
		return false
	}
	if enqueue(source) {
		return true
	}
	if modeTarget, isStub := resolveModuleTargetOrStub(p, origin, specifier); isStub || enqueue(modeTarget) {
		return true
	}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		surface := rootExportSurface(tc, cur)
		if surface == exportSurfaceNone {
			continue
		}
		if surface == exportSurfaceLocalValue {
			return true
		}
		for _, spec := range cur.Imports() {
			if spec == nil || spec.Parent == nil {
				continue
			}
			switch spec.Parent.Kind {
			case ast.KindExportDeclaration:
				if !exportDeclarationHasRuntimeEdge(tc, spec.Parent.AsExportDeclaration()) {
					continue
				}
			case ast.KindExternalModuleReference:
				importEq := spec.Parent.Parent
				if importEq == nil || !ast.IsImportEqualsDeclaration(importEq) ||
					!ast.HasSyntacticModifier(importEq, ast.ModifierFlagsExport) ||
					importEq.AsImportEqualsDeclaration().IsTypeOnly {
					continue
				}
				if tc != nil {
					if isType, known := isSymbolTypeBased(tc, tc.GetSymbolAtLocation(importEq.AsImportEqualsDeclaration().Name())); known && isType {
						continue
					}
				}
			default:
				continue
			}
			target, isStub := resolveModuleTargetOrStub(p, cur, spec)
			if isStub || enqueue(target) {
				return true
			}
		}
	}
	return false
}

// rootExportSurface classifies how sf can expose runtime exports whose members
// may be hidden by an unavailable content-mapper stub: none (pure types only),
// only via direct `export ... from` / `export import ... = require(...)` edges,
// or via local value exports (`export =`, `export default`, local unresolved
// `export { ... }`, CommonJS exports, or instantiated `export namespace`).
func rootExportSurface(tc *checker.Checker, sf *ast.SourceFile) exportSurfaceKind {
	if sf == nil {
		return exportSurfaceNone
	}
	if hasCommonJSExportAssignment(sf) {
		return exportSurfaceLocalValue
	}
	if sf.Statements == nil {
		return exportSurfaceNone
	}
	return statementsExportSurface(tc, sf.Statements.Nodes)
}

func statementsExportSurface(tc *checker.Checker, stmts []*ast.Node) exportSurfaceKind {
	surface := exportSurfaceNone
	for _, stmt := range stmts {
		switch stmt.Kind {
		case ast.KindExportAssignment:
			if !isKnownPureTypeExpr(tc, stmt.AsExportAssignment().Expression) {
				return exportSurfaceLocalValue
			}
		case ast.KindImportEqualsDeclaration:
			importDecl := stmt.AsImportEqualsDeclaration()
			if !ast.HasSyntacticModifier(stmt, ast.ModifierFlagsExport) || importDecl.IsTypeOnly {
				continue
			}
			if tc == nil {
				if importDecl.ModuleReference != nil && ast.IsExternalModuleReference(importDecl.ModuleReference) {
					surface = max(surface, exportSurfaceReexportOnly)
				} else {
					return exportSurfaceLocalValue
				}
				continue
			}
			if _, known := isSymbolTypeBased(tc, tc.GetSymbolAtLocation(importDecl.Name())); !known {
				if importDecl.ModuleReference != nil && ast.IsExternalModuleReference(importDecl.ModuleReference) {
					surface = max(surface, exportSurfaceReexportOnly)
				} else {
					return exportSurfaceLocalValue
				}
			}
		case ast.KindExportDeclaration:
			decl := stmt.AsExportDeclaration()
			if decl.IsTypeOnly {
				continue
			}
			if decl.ExportClause == nil {
				surface = max(surface, exportSurfaceReexportOnly)
				continue
			}
			if decl.ExportClause.Kind == ast.KindNamespaceExport {
				if tc == nil {
					surface = max(surface, exportSurfaceReexportOnly)
					continue
				}
				if _, known := isSymbolTypeBased(tc, tc.GetSymbolAtLocation(decl.ExportClause.Name())); !known {
					surface = max(surface, exportSurfaceReexportOnly)
				}
				continue
			}
			if decl.ExportClause.Kind == ast.KindNamedExports {
				for _, elem := range decl.ExportClause.AsNamedExports().Elements.Nodes {
					if elem.IsTypeOnly() {
						continue
					}
					if tc == nil {
						if decl.ModuleSpecifier != nil {
							surface = max(surface, exportSurfaceReexportOnly)
						} else {
							return exportSurfaceLocalValue
						}
						break
					}
					if _, known := isSymbolTypeBased(tc, tc.GetSymbolAtLocation(elem.Name())); !known {
						if decl.ModuleSpecifier != nil {
							surface = max(surface, exportSurfaceReexportOnly)
						} else {
							return exportSurfaceLocalValue
						}
						break
					}
				}
			}
		case ast.KindModuleDeclaration:
			if !ast.HasSyntacticModifier(stmt, ast.ModifierFlagsExport) ||
				ast.GetModuleInstanceState(stmt) == ast.ModuleInstanceStateNonInstantiated {
				continue
			}
			body := stmt.Body()
			for body != nil && ast.IsModuleDeclaration(body) {
				body = body.Body()
			}
			if body != nil && ast.IsModuleBlock(body) && body.Statements() != nil {
				if statementsExportSurface(tc, body.Statements()) != exportSurfaceNone {
					return exportSurfaceLocalValue
				}
			}
		}
	}
	return surface
}

func hasCommonJSExportAssignment(sf *ast.SourceFile) bool {
	if sf == nil || sf.CommonJSModuleIndicator == nil || !ast.IsInJSFile(sf.AsNode()) {
		return false
	}
	found := false
	var visit func(*ast.Node) bool
	visit = func(n *ast.Node) bool {
		switch ast.GetAssignmentDeclarationKind(n) {
		case ast.JSDeclarationKindModuleExports,
			ast.JSDeclarationKindExportsProperty,
			ast.JSDeclarationKindObjectDefinePropertyExports:
			found = true
			return true
		}
		return n.ForEachChild(visit)
	}
	sf.AsNode().ForEachChild(visit)
	return found
}

func isKnownPureTypeExpr(tc *checker.Checker, expr *ast.Node) bool {
	if tc == nil || expr == nil {
		return false
	}
	sym := tc.GetSymbolAtLocation(ast.SkipParentheses(expr))
	if sym == nil || tc.IsUnknownSymbol(sym) {
		return false
	}
	isType, known := isSymbolTypeBased(tc, sym)
	return known && isType
}

func exportDeclarationHasRuntimeEdge(tc *checker.Checker, decl *ast.ExportDeclaration) bool {
	if decl == nil || decl.IsTypeOnly {
		return false
	}
	if decl.ExportClause == nil || decl.ExportClause.Kind == ast.KindNamespaceExport {
		return true
	}
	if decl.ExportClause.Kind == ast.KindNamedExports {
		for _, elem := range decl.ExportClause.AsNamedExports().Elements.Nodes {
			if elem.IsTypeOnly() {
				continue
			}
			if tc == nil {
				return true
			}
			if isType, known := isSymbolTypeBased(tc, tc.GetSymbolAtLocation(elem.Name())); !known || !isType {
				return true
			}
		}
	}
	return false
}

func resolveModuleTargetOrStub(p *program.Program, cur *ast.SourceFile, specifier *ast.StringLiteralLike) (*ast.SourceFile, bool) {
	if p == nil || cur == nil || specifier == nil || !ast.IsStringLiteralLike(specifier) {
		return nil, false
	}
	if resolved := p.GetResolvedModuleFromModuleSpecifier(cur, specifier); resolved != nil && resolved.IsResolved() {
		if sf := p.GetSourceFileForResolvedModule(resolved.ResolvedFileName.AsString()); sf != nil {
			return sf, sf.IsContentMapperFailureStub()
		}
		if resolved.ResolvedUsingExtraExtensions {
			return nil, true
		}
	}
	if resolved := p.ResolveModuleName(specifier.Text(), cur.FileName().AsString(), core.ResolutionModeNone); resolved != nil && resolved.IsResolved() {
		if sf := p.GetSourceFileForResolvedModule(resolved.ResolvedFileName.AsString()); sf != nil {
			return sf, sf.IsContentMapperFailureStub()
		}
		if resolved.ResolvedUsingExtraExtensions {
			return nil, true
		}
	}
	return nil, false
}

// Resolve one alias at a time: an intermediate type-only import or export can
// hide a value even when the final symbol is a class or another runtime value.
func isSymbolTypeBased(typeChecker *checker.Checker, symbol *ast.Symbol) (isType, known bool) {
	var seen collections.Set[*ast.Symbol]
	for symbol != nil && !typeChecker.IsUnknownSymbol(symbol) {
		for _, declaration := range symbol.Declarations() {
			if ast.IsTypeOnlyImportOrExportDeclaration(declaration) {
				return true, true
			}
		}
		if symbol.Flags()&ast.SymbolFlagsValue != 0 {
			return false, true
		}
		if symbol.Flags()&ast.SymbolFlagsAlias == 0 {
			return true, true
		}
		// Immediate aliases can form cycles. Resolving the final symbol first
		// would lose type-only imports whose module cannot be resolved.
		next := typeChecker.GetImmediateAliasedSymbol(symbol)
		// A terminal target cannot cycle; avoid allocating a set for the common
		// single-hop export of a local type or value.
		if next != nil && next.Flags()&ast.SymbolFlagsAlias != 0 && !seen.AddIfAbsent(symbol) {
			return false, false
		}
		symbol = next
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
			if declaration.ModuleSpecifier != nil && !ast.IsStringLiteral(declaration.ModuleSpecifier) {
				return
			}
			prog := program.FromContext(&ctx)
			if declaration.ExportClause == nil || declaration.ExportClause.Kind == ast.KindNamespaceExport {
				if declaration.ModuleSpecifier == nil {
					return
				}
				// Use the Program's resolved source, not a raw exports table: star
				// exports and type-only star re-exports are resolved by the checker.
				// Upstream resolves without a usage mode, including in NodeNext
				// files; the import/require-specific cached resolution can differ.
				resolved := prog.ResolveModuleName(declaration.ModuleSpecifier.Text(), ctx.SourceFile.FileName().AsString(), core.ResolutionModeNone)
				if resolved == nil {
					return
				}
				source := prog.GetSourceFileForResolvedModule(resolved.ResolvedFileName.AsString())
				if source == nil {
					return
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
				if programHasContentMapperFailureStub(prog) && starExportMayHideContentMapperValue(ctx.TypeChecker, prog, ctx.SourceFile, declaration.ModuleSpecifier, source) {
					return
				}
				ctx.ReportNodeWithDeferredFixes(node, typeOverValueMessage(), func() []rule.RuleFix {
					exportToken, _ := utils.TokenAtOrAfter(ctx.SourceFile, node.Pos())
					asterisk, _ := utils.TokenAtOrAfter(ctx.SourceFile, exportToken.End)
					return []rule.RuleFix{rule.RuleFixReplaceRange(core.NewTextRange(asterisk.Start, asterisk.Start), "type ")}
				})
				return
			}

			hasMapperFailure := programHasContentMapperFailureStub(prog)
			var typeSpecifiers []*ast.Node
			hasValue := false
			for _, specifier := range declaration.ExportClause.AsNamedExports().Elements.Nodes {
				if specifier.IsTypeOnly() {
					continue
				}
				isType, known := isSymbolTypeBased(ctx.TypeChecker, ctx.TypeChecker.GetSymbolAtLocation(specifier.Name()))
				if !known {
					if hasMapperFailure {
						hasValue = true
					}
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
				return fixSeparateExports(ctx, node, typeSpecifiers, hasMapperFailure)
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

func fixSeparateExports(ctx rule.RuleContext, node *ast.Node, typeSpecifiers []*ast.Node, preserveUnknown bool) []rule.RuleFix {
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
		} else if isType, known := isSymbolTypeBased(ctx.TypeChecker, ctx.TypeChecker.GetSymbolAtLocation(specifier.Name())); (!known && preserveUnknown) || (known && !isType) {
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
