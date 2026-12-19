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

type exportSurfaceKind uint8

const (
	exportSurfaceNone exportSurfaceKind = iota
	exportSurfaceReexportOnly
	exportSurfaceLocalValue
)

// reachesContentMapperFailureStub reports whether root itself is an unavailable
// content-mapper failure stub or has a runtime export surface whose runtime
// dependency closure reaches one (without `--runExternalCode`). Walking the
// runtime import closure avoids brittle AST matching across arbitrary wrapper
// expressions (`satisfies`, `as`, local variables, helper calls, etc.).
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
	surface := rootExportSurface(tc, root)
	if surface == exportSurfaceNone {
		return false
	}
	visited := map[*ast.SourceFile]struct{}{root: {}}
	queue := []*ast.SourceFile{root}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		curSurface := surface
		if cur != root {
			curSurface = anyRuntimeExportSurface(tc, cur)
			if curSurface == exportSurfaceNone {
				continue
			}
		}
		targets, foundStub := runtimeDependencyTargets(tc, p, cur, curSurface == exportSurfaceReexportOnly)
		if foundStub {
			return true
		}
		for _, target := range targets {
			if target == nil {
				continue
			}
			if target.IsContentMapperFailureStub() {
				return true
			}
			if _, seen := visited[target]; !seen {
				visited[target] = struct{}{}
				queue = append(queue, target)
			}
		}
	}
	return false
}

// rootExportSurface classifies how sf can forward runtime exports whose members
// may be hidden by an unavailable content-mapper stub: none, only via direct
// `export ... from` / `export import ... = require(...)` edges, or via local
// value scope (`export =`, `export default`, local `export { ... }`, CommonJS
// exports, or instantiated `export namespace`).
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
			if _, known, _ := isSymbolTypeBased(tc, tc.GetSymbolAtLocation(importDecl.Name())); !known {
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
				if _, known, _ := isSymbolTypeBased(tc, tc.GetSymbolAtLocation(decl.ExportClause.Name())); !known {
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
					if _, known, _ := isSymbolTypeBased(tc, tc.GetSymbolAtLocation(elem.Name())); !known {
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

// anyRuntimeExportSurface classifies whether a transitive dependency module
// exports runtime values directly/locally or only via re-export edges.
func anyRuntimeExportSurface(tc *checker.Checker, sf *ast.SourceFile) exportSurfaceKind {
	if sf == nil {
		return exportSurfaceNone
	}
	if hasCommonJSExportAssignment(sf) {
		return exportSurfaceLocalValue
	}
	if sf.Statements == nil {
		return exportSurfaceNone
	}
	surface := exportSurfaceNone
	for _, stmt := range sf.Statements.Nodes {
		switch stmt.Kind {
		case ast.KindExportDeclaration:
			decl := stmt.AsExportDeclaration()
			if exportDeclarationHasRuntimeEdge(tc, decl) {
				if decl.ModuleSpecifier != nil {
					surface = max(surface, exportSurfaceReexportOnly)
				} else {
					return exportSurfaceLocalValue
				}
			}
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
			if isType, known, _ := isSymbolTypeBased(tc, tc.GetSymbolAtLocation(importDecl.Name())); !known || !isType {
				if importDecl.ModuleReference != nil && ast.IsExternalModuleReference(importDecl.ModuleReference) {
					surface = max(surface, exportSurfaceReexportOnly)
				} else {
					return exportSurfaceLocalValue
				}
			}
		case ast.KindModuleDeclaration:
			if ast.HasSyntacticModifier(stmt, ast.ModifierFlagsExport) &&
				ast.GetModuleInstanceState(stmt) != ast.ModuleInstanceStateNonInstantiated {
				return exportSurfaceLocalValue
			}
		case ast.KindInterfaceDeclaration, ast.KindTypeAliasDeclaration:
			continue
		default:
			if ast.HasSyntacticModifier(stmt, ast.ModifierFlagsExport) {
				return exportSurfaceLocalValue
			}
		}
	}
	return surface
}

func isKnownPureTypeExpr(tc *checker.Checker, expr *ast.Node) bool {
	if tc == nil || expr == nil {
		return false
	}
	sym := tc.GetSymbolAtLocation(ast.SkipParentheses(expr))
	if sym == nil || tc.IsUnknownSymbol(sym) {
		return false
	}
	isType, known, _ := isSymbolTypeBased(tc, sym)
	return known && isType
}

func runtimeDependencyTargets(tc *checker.Checker, p *program.Program, cur *ast.SourceFile, reexportOnly bool) ([]*ast.SourceFile, bool) {
	if cur == nil || p == nil {
		return nil, false
	}
	var targets []*ast.SourceFile
	for _, spec := range cur.Imports() {
		if spec == nil || spec.Parent == nil {
			continue
		}
		switch spec.Parent.Kind {
		case ast.KindImportDeclaration:
			if reexportOnly || !importClauseHasRuntimeBinding(tc, spec.Parent.AsImportDeclaration().ImportClause) {
				continue
			}
		case ast.KindExportDeclaration:
			if !exportDeclarationHasRuntimeEdge(tc, spec.Parent.AsExportDeclaration()) {
				continue
			}
		case ast.KindExternalModuleReference:
			importEq := spec.Parent.Parent
			if importEq != nil && ast.IsImportEqualsDeclaration(importEq) {
				decl := importEq.AsImportEqualsDeclaration()
				if decl.IsTypeOnly {
					continue
				}
				if reexportOnly && !ast.HasSyntacticModifier(importEq, ast.ModifierFlagsExport) {
					continue
				}
				if tc != nil {
					if isType, known, _ := isSymbolTypeBased(tc, tc.GetSymbolAtLocation(decl.Name())); known && isType {
						continue
					}
				}
			} else if reexportOnly {
				continue
			}
		case ast.KindCallExpression:
			if reexportOnly {
				continue
			}
			// Dynamic `import('...')` or JS `require('...')` runtime call.
		default:
			// Skip type-space imports such as `import('...').Type`.
			continue
		}
		target, isStub := resolveModuleTargetOrStub(p, cur, spec)
		if isStub {
			return nil, true
		}
		if target != nil {
			targets = append(targets, target)
		}
	}
	// SourceFile.Imports omits bare `require('...')` calls in non-JS files.
	if !reexportOnly && !ast.IsInJSFile(cur.AsNode()) && strings.Contains(cur.Text(), "require") {
		foundStub := false
		var visit func(*ast.Node) bool
		visit = func(n *ast.Node) bool {
			if ast.IsCallExpression(n) {
				call := n.AsCallExpression()
				if ast.IsIdentifier(call.Expression) && call.Expression.Text() == "require" &&
					call.Arguments != nil && len(call.Arguments.Nodes) == 1 && ast.IsStringLiteralLike(call.Arguments.Nodes[0]) {
					target, isStub := resolveModuleTargetOrStub(p, cur, call.Arguments.Nodes[0])
					if isStub {
						foundStub = true
						return true
					}
					if target != nil {
						targets = append(targets, target)
					}
				}
			}
			return n.ForEachChild(visit)
		}
		cur.AsNode().ForEachChild(visit)
		if foundStub {
			return nil, true
		}
	}
	return targets, false
}

func importClauseHasRuntimeBinding(tc *checker.Checker, clause *ast.Node) bool {
	if clause == nil {
		return false
	}
	ic := clause.AsImportClause()
	if ic.IsTypeOnly() {
		return false
	}
	if ic.Name() != nil {
		if tc == nil {
			return true
		}
		if isType, known, _ := isSymbolTypeBased(tc, tc.GetSymbolAtLocation(ic.Name())); !known || !isType {
			return true
		}
	}
	if ic.NamedBindings == nil {
		return false
	}
	if ic.NamedBindings.Kind == ast.KindNamespaceImport {
		return true
	}
	if ic.NamedBindings.Kind == ast.KindNamedImports {
		for _, elem := range ic.NamedBindings.AsNamedImports().Elements.Nodes {
			if elem.IsTypeOnly() {
				continue
			}
			if tc == nil {
				return true
			}
			if isType, known, _ := isSymbolTypeBased(tc, tc.GetSymbolAtLocation(elem.Name())); !known || !isType {
				return true
			}
		}
	}
	return false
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
			if isType, known, _ := isSymbolTypeBased(tc, tc.GetSymbolAtLocation(elem.Name())); !known || !isType {
				return true
			}
		}
	}
	return false
}

func entityNameTargetFilesSeen(tc *checker.Checker, p *program.Program, name *ast.Node, seen *collections.Set[*ast.Symbol]) ([]*ast.SourceFile, bool) {
	if tc == nil || name == nil {
		return nil, false
	}
	// Step from the full qualified name toward its left prefix, stopping at
	// the first resolved symbol so intermediate type-only namespaces (e.g.
	// `export type * as ns`) and namespace re-exports (`N.c`) are preserved.
	var sym *ast.Symbol
	cur := name
	for cur != nil {
		s := tc.GetSymbolAtLocation(cur)
		if s != nil && !tc.IsUnknownSymbol(s) {
			sym = s
			break
		}
		if !ast.IsQualifiedName(cur) {
			break
		}
		cur = cur.AsQualifiedName().Left
	}
	if sym == nil && cur != nil && ast.IsIdentifier(cur) {
		ident := cur.Text()
		for container := cur; container != nil; container = container.Parent {
			if locals := container.Locals(); locals != nil {
				if s := locals.Get(ident); s != nil {
					sym = s
					break
				}
			}
		}
	}
	var lastAlias *ast.Symbol
	for sym != nil && !tc.IsUnknownSymbol(sym) {
		for _, decl := range sym.Declarations() {
			if ast.IsTypeOnlyImportOrExportDeclaration(decl) {
				return nil, false
			}
		}
		if sym.Flags()&ast.SymbolFlagsValue != 0 {
			var targets []*ast.SourceFile
			for _, decl := range sym.Declarations() {
				if owner := ast.GetSourceFileOfNode(decl); owner != nil {
					targets = append(targets, owner)
				}
			}
			return targets, false
		}
		if sym.Flags()&ast.SymbolFlagsAlias == 0 || !seen.AddIfAbsent(sym) {
			return nil, false
		}
		lastAlias = sym
		sym = tc.GetImmediateAliasedSymbol(sym)
	}
	return aliasTargetFilesSeen(tc, p, lastAlias, seen)
}

func aliasTargetFiles(tc *checker.Checker, p *program.Program, alias *ast.Symbol) ([]*ast.SourceFile, bool) {
	var seen collections.Set[*ast.Symbol]
	if alias != nil {
		seen.Add(alias)
	}
	return aliasTargetFilesSeen(tc, p, alias, &seen)
}

func aliasTargetFilesSeen(tc *checker.Checker, p *program.Program, alias *ast.Symbol, seen *collections.Set[*ast.Symbol]) ([]*ast.SourceFile, bool) {
	if alias == nil || p == nil {
		return nil, false
	}
	var targets []*ast.SourceFile
	for _, decl := range alias.Declarations() {
		if decl == nil || ast.IsTypeOnlyImportOrExportDeclaration(decl) {
			continue
		}
		if owner, spec := moduleSpecifierOfAliasDecl(decl); owner != nil && spec != nil {
			target, isStub := resolveModuleTargetOrStub(p, owner, spec)
			if isStub {
				return nil, true
			}
			if target != nil {
				targets = append(targets, target)
			}
			continue
		}
		if ast.IsImportEqualsDeclaration(decl) {
			if ref := decl.AsImportEqualsDeclaration().ModuleReference; ref != nil && !ast.IsExternalModuleReference(ref) {
				refTargets, isStub := entityNameTargetFilesSeen(tc, p, ref, seen)
				if isStub {
					return nil, true
				}
				targets = append(targets, refTargets...)
			}
			continue
		}
		switch decl.Kind {
		case ast.KindExportAssignment,
			ast.KindBinaryExpression,
			ast.KindVariableDeclaration,
			ast.KindBindingElement,
			ast.KindPropertyAssignment,
			ast.KindShorthandPropertyAssignment:
			if owner := ast.GetSourceFileOfNode(decl); owner != nil {
				targets = append(targets, owner)
			}
		}
	}
	return targets, false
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

func aliasReachesContentMapperFailureStub(tc *checker.Checker, p *program.Program, alias *ast.Symbol) bool {
	if alias == nil || p == nil || p.ContentMapperResolutionFor(nil) == nil {
		return false
	}
	targets, foundStub := aliasTargetFiles(tc, p, alias)
	if foundStub {
		return true
	}
	for _, target := range targets {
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
					if modeTarget, isStub := resolveModuleTargetOrStub(prog, ctx.SourceFile, declaration.ModuleSpecifier); isStub || (modeTarget != nil && modeTarget != source && reachesContentMapperFailureStub(ctx.TypeChecker, prog, modeTarget)) {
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
	preserveUnknown := prog != nil && prog.ContentMapperResolutionFor(nil) != nil
	// Materialize the remaining specifiers only when an autofix is requested.
	// Upstream puts inferred types before existing inline type specifiers.
	for _, specifier := range declaration.ExportClause.AsNamedExports().Elements.Nodes {
		if specifier.IsTypeOnly() {
			typeNames = append(typeNames, specifierText(ctx.SourceFile, specifier))
		} else if isType, known := classifyExportSymbol(ctx.TypeChecker, prog, ctx.TypeChecker.GetSymbolAtLocation(specifier.Name())); (!known && preserveUnknown) || (known && !isType) {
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
