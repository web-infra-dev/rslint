package scope

import (
	"math"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils"
)

const (
	maxScopeChunkSize = 32
	maxVarChunkSize   = 32
	maxRefChunkSize   = 64
)

// MayIntroduceScope reports whether node can own a nested scope entry in
// Manager.Acquire's block index (matching every non-global scope pushed by
// Build, including PropertyDeclaration whose initializer owns a
// KindClassFieldInitializer scope).
func MayIntroduceScope(node *ast.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindFunctionDeclaration,
		ast.KindFunctionExpression,
		ast.KindArrowFunction,
		ast.KindMethodDeclaration,
		ast.KindConstructor,
		ast.KindGetAccessor,
		ast.KindSetAccessor,
		ast.KindFunctionType,
		ast.KindConstructorType,
		ast.KindCallSignature,
		ast.KindConstructSignature,
		ast.KindMethodSignature,
		ast.KindMappedType,
		ast.KindConditionalType,
		ast.KindClassDeclaration,
		ast.KindClassExpression,
		ast.KindPropertyDeclaration,
		ast.KindClassStaticBlockDeclaration,
		ast.KindInterfaceDeclaration,
		ast.KindTypeAliasDeclaration,
		ast.KindJSTypeAliasDeclaration,
		ast.KindEnumDeclaration,
		ast.KindModuleDeclaration,
		ast.KindBlock,
		ast.KindForStatement,
		ast.KindForInStatement,
		ast.KindForOfStatement,
		ast.KindCatchClause,
		ast.KindSwitchStatement,
		ast.KindWithStatement:
		return true
	}
	return false
}

// builder walks the AST twice per scope: a hoisting pass that records the
// declarations belonging to the scope, then a visiting pass that descends into
// the children which open nested scopes.
type builder struct {
	manager           *Manager
	collectReferences bool
	isJSFile          bool
	pruneJSDoc        bool
	mayHaveVar        bool
	referenceNames    map[string]struct{}

	scopeChunk    []Scope
	varChunk      []Variable
	firstVarChunk []Variable
	varChunks     [][]Variable
	refChunk      []Reference
	totalVars     int
}

func (b *builder) skipJSDoc(node *ast.Node) bool {
	return b.pruneJSDoc && utils.IsJSDocCommentSyntax(node)
}

func (b *builder) push(kind Kind, block *ast.Node, parent *Scope) *Scope {
	if len(b.scopeChunk) == 0 {
		// Allocate 1 each for the first two scopes (avoiding slack in tiny
		// 1- or 2-scope files), then double geometrically (2, 4, 8, 16, 32).
		b.scopeChunk = make([]Scope, min(max(len(b.manager.Scopes), 1), maxScopeChunkSize))
	}
	s := &b.scopeChunk[0]
	b.scopeChunk = b.scopeChunk[1:]
	s.Kind = kind
	s.Block = block
	s.Parent = parent
	if parent != nil && parent.GlobalAugmentation {
		s.GlobalAugmentation = true
	}
	b.manager.Scopes = append(b.manager.Scopes, s)
	return s
}

func (b *builder) addVar(s *Scope, v Variable) {
	if len(b.varChunk) == 0 {
		chunk := make([]Variable, min(max(b.totalVars, 2), maxVarChunkSize))
		if b.firstVarChunk == nil {
			b.firstVarChunk = chunk
		} else {
			b.varChunks = append(b.varChunks, chunk)
		}
		b.varChunk = chunk
	}
	slot := &b.varChunk[0]
	b.varChunk = b.varChunk[1:]
	*slot = v
	slot.Scope = s
	s.varCount++
	b.totalVars++
}

func hasDuplicateVarNames(vars []*Variable) bool {
	for i := 1; i < len(vars); i++ {
		name := vars[i].Name
		for j := range i {
			if vars[j].Name == name {
				return true
			}
		}
	}
	return false
}

func (b *builder) finalizeVars() {
	if b.totalVars > 0 {
		slab := make([]*Variable, b.totalVars)
		offset := 0
		for _, s := range b.manager.Scopes {
			if n := int(s.varCount); n > 0 {
				s.Vars = slab[offset : offset : offset+n]
				offset += n
			}
		}
		remaining := b.totalVars
		appendChunk := func(chunk []Variable) {
			count := min(len(chunk), remaining)
			for i := range count {
				v := &chunk[i]
				v.Scope.Vars = append(v.Scope.Vars, v)
			}
			remaining -= count
		}
		appendChunk(b.firstVarChunk)
		for _, chunk := range b.varChunks {
			appendChunk(chunk)
		}
		for _, s := range b.manager.Scopes {
			if len(s.Vars) > smallScopeMapThreshold || hasDuplicateVarNames(s.Vars) {
				s.buildByName()
			}
		}
	}
	// Precompute lookupParent in parent-before-child pre-order so resolveName
	// skips empty intermediate scopes (blocks, arrows, class field initializers)
	// that hold neither declarations nor an implicit `arguments` binding.
	for _, s := range b.manager.Scopes {
		s.hasLookupParent = true
		if s.Parent == nil {
			continue
		}
		if len(s.Parent.Vars) > 0 || s.Parent.hasImplicitArguments() {
			s.lookupParent = s.Parent
		} else {
			s.lookupParent = s.Parent.lookupParent
		}
	}
}

func (b *builder) visitExpressionList(nodes []*ast.Node, parent *Scope) {
	for _, child := range nodes {
		b.visitExpression(child, parent)
	}
}

func (b *builder) visitExpressionChildren(node *ast.Node, parent *Scope) {
	node.ForEachChild(func(child *ast.Node) bool {
		b.visitExpression(child, parent)
		return false
	})
}

// reference records `id` as a read/write of whatever binding it resolves to.
// Declaration names, member names, labels, and other non-reference identifier
// positions are filtered out by isReferenceIdentifier.
func (b *builder) reference(id *ast.Node, s *Scope) {
	if !b.collectReferences {
		return
	}
	if !isReferenceIdentifier(id, b.manager.SourceFile) {
		return
	}
	space := ESLintReferenceSpace(id)
	if !b.pruneJSDoc && ast.IsPartOfTypeQuery(id) {
		// In TypeScript's JSDoc mode, `typeof X` resolves X in value space
		// (matching TypeScript's checker), unlike ESLint's type-only space.
		space = ReferenceValue
	}
	b.addReference(id, s, space, nil)
}

func (b *builder) addReference(id *ast.Node, s *Scope, space ReferenceSpace, patternTarget *ast.Node) {
	if !b.collectReferences || id == nil || s == nil {
		return
	}
	if b.referenceNames != nil {
		if _, relevant := b.referenceNames[id.AsIdentifier().Text]; !relevant {
			return
		}
	}
	if len(b.refChunk) == 0 {
		b.refChunk = make([]Reference, min(len(b.manager.References)+1, maxRefChunkSize))
	}
	ref := &b.refChunk[0]
	b.refChunk = b.refChunk[1:]
	*ref = Reference{
		Identifier:       id,
		From:             s,
		isValueReference: space.IncludesValue(),
		isTypeReference:  space.IncludesType(),
	}
	s.refCount++
	b.manager.References = append(b.manager.References, ref)
	if patternTarget != nil {
		if b.manager.PatternTargets == nil {
			b.manager.PatternTargets = make(map[*ast.Node]*ast.Node)
		}
		b.manager.PatternTargets[id] = patternTarget
	}
}

func (b *builder) buildProgram(sf *ast.SourceFile) *Scope {
	global := b.push(KindGlobal, sf.AsNode(), nil)
	if sf.Statements == nil {
		return global
	}
	// First pass: hoist var / function / class / import names into the global scope.
	b.hoistStatements(sf.Statements.Nodes, global)
	// Second pass: walk children that introduce nested scopes.
	for _, stmt := range sf.Statements.Nodes {
		b.visitStatement(stmt, global)
	}
	b.finalizeVars()
	return global
}

// hoistStatements collects declarations that belong to the enclosing
// variable scope (var / function / class / enum / interface / type /
// namespace / import). Block-scoped declarations (let/const/class inside
// a nested block) are collected in visitBlock.
func (b *builder) hoistStatements(statements []*ast.Node, s *Scope) {
	for _, stmt := range statements {
		b.hoistStatement(stmt, s, false)
	}
}

// addNamedDecl records a declaration whose binding name is the Name() child
// of `stmt` (covers function, class, interface, type alias, enum, namespace,
// import-equals). Returns without adding when the statement has no identifier
// name (for example anonymous default exports and ambient-module strings).
func (b *builder) addNamedDecl(stmt *ast.Node, s *Scope, kind DefKind, isValue bool) {
	n := stmt.Name()
	if n == nil || n.Kind != ast.KindIdentifier {
		return
	}
	// NodeFlagsAmbient also covers declarations nested in `declare namespace`
	// and declarations parsed from a .d.ts file, where no local `declare`
	// modifier is present.
	isAmbient := ast.HasSyntacticModifier(stmt, ast.ModifierFlagsAmbient) || utils.IsInAmbientContext(stmt)
	b.addVar(s, Variable{
		Name:            n.AsIdentifier().Text,
		ID:              n,
		DefNode:         stmt,
		Parent:          stmt.Parent,
		Kind:            kind,
		IsValueBinding:  isValue,
		DeclareModifier: isAmbient,
	})
}

// hoistStatement records the declarations introduced by `stmt` into scope
// `s`. When `blockScope` is true, only block-scoped bindings (let/const/
// class/function/type/enum/namespace) are added — var is assumed to have
// been hoisted to an outer variable scope. Otherwise, every binding kind
// (including var) is added and the function's child statements are scanned
// for nested `var` declarations that also hoist to this scope.
func (b *builder) hoistStatement(stmt *ast.Node, s *Scope, blockScope bool) {
	if stmt == nil || b.skipJSDoc(stmt) {
		return
	}
	switch stmt.Kind {
	case ast.KindVariableStatement:
		vs := stmt.AsVariableStatement()
		if vs == nil || vs.DeclarationList == nil {
			return
		}
		isVar := utils.IsVarKeyword(vs.DeclarationList)
		if blockScope && isVar {
			return
		}
		declareMod := ast.HasSyntacticModifier(stmt, ast.ModifierFlagsAmbient)
		b.collectVariableDeclarations(vs.DeclarationList, s, declareMod)
		return
	case ast.KindFunctionDeclaration:
		b.addNamedDecl(stmt, s, DefFunctionName, true)
		return
	case ast.KindClassDeclaration:
		b.addNamedDecl(stmt, s, DefClassName, true)
		return
	case ast.KindInterfaceDeclaration, ast.KindTypeAliasDeclaration, ast.KindJSTypeAliasDeclaration:
		b.addNamedDecl(stmt, s, DefType, false)
		return
	case ast.KindEnumDeclaration:
		b.addNamedDecl(stmt, s, DefEnumName, true)
		return
	case ast.KindModuleDeclaration:
		// `declare global { ... }` reopens the global scope rather than binding
		// a namespace called `global`. Ambient `declare module 'str' { ... }`
		// uses a string-literal name and doesn't bind a variable either —
		// addNamedDecl skips that one automatically.
		if !ast.IsGlobalScopeAugmentation(stmt) && !utils.IsQualifiedNamespaceSegment(stmt) {
			b.addNamedDecl(stmt, s, DefNamespaceName, true)
		}
		return
	case ast.KindImportDeclaration:
		if !blockScope {
			b.collectImport(stmt, s)
		}
		return
	case ast.KindImportEqualsDeclaration:
		if !blockScope {
			b.addNamedDecl(stmt, s, DefImport, true)
		}
		return
	case ast.KindExpressionStatement, ast.KindReturnStatement, ast.KindThrowStatement,
		ast.KindExportAssignment, ast.KindExportDeclaration, ast.KindNamespaceExportDeclaration,
		ast.KindEmptyStatement, ast.KindDebuggerStatement,
		ast.KindBreakStatement, ast.KindContinueStatement, ast.KindJSImportDeclaration:
		return
	case ast.KindForStatement:
		fs := stmt.AsForStatement()
		if !blockScope && fs != nil && fs.Initializer != nil && fs.Initializer.Kind == ast.KindVariableDeclarationList && utils.IsVarKeyword(fs.Initializer) {
			b.collectVariableDeclarations(fs.Initializer, s, false)
		}
	case ast.KindForInStatement, ast.KindForOfStatement:
		fs := stmt.AsForInOrOfStatement()
		if !blockScope && fs != nil && fs.Initializer != nil && fs.Initializer.Kind == ast.KindVariableDeclarationList && utils.IsVarKeyword(fs.Initializer) {
			b.collectVariableDeclarations(fs.Initializer, s, false)
		}
	}
	b.hoistFunctionsThroughScopeLessStatement(stmt, s)

	if blockScope || !b.mayHaveVar {
		return
	}
	// For variable-scope hoisting, recurse into statement containers to collect
	// nested `var` declarations without descending into expressions or scope
	// boundaries (function / class / module bodies).
	b.hoistVarOnlyChildren(stmt, s)
}

// hoistFunctionsThroughScopeLessStatement adds function declarations nested
// under statements that create no lexical scope of their own. TSESTree puts
// those declarations in the nearest scope that already exists. A braced body
// stops the walk because visitBlock gives it its own scope; a for loop with a
// let/const initializer similarly owns a scope and is handled by visitFor*.
func (b *builder) hoistFunctionsThroughScopeLessStatement(stmt *ast.Node, s *Scope) {
	if stmt == nil {
		return
	}
	switch stmt.Kind {
	case ast.KindIfStatement:
		ifStmt := stmt.AsIfStatement()
		if ifStmt != nil {
			b.hoistScopeLessFunction(ifStmt.ThenStatement, s)
			b.hoistScopeLessFunction(ifStmt.ElseStatement, s)
		}
	case ast.KindLabeledStatement:
		if labeled := stmt.AsLabeledStatement(); labeled != nil {
			b.hoistScopeLessFunction(labeled.Statement, s)
		}
	case ast.KindWhileStatement:
		if whileStmt := stmt.AsWhileStatement(); whileStmt != nil {
			b.hoistScopeLessFunction(whileStmt.Statement, s)
		}
	case ast.KindDoStatement:
		if doStmt := stmt.AsDoStatement(); doStmt != nil {
			b.hoistScopeLessFunction(doStmt.Statement, s)
		}
	case ast.KindForStatement:
		forStmt := stmt.AsForStatement()
		if forStmt != nil && !hasBlockScopedForInitializer(forStmt.Initializer) {
			b.hoistScopeLessFunction(forStmt.Statement, s)
		}
	case ast.KindForInStatement, ast.KindForOfStatement:
		forInOrOf := stmt.AsForInOrOfStatement()
		if forInOrOf != nil && !hasBlockScopedForInitializer(forInOrOf.Initializer) {
			b.hoistScopeLessFunction(forInOrOf.Statement, s)
		}
	}
}

func hasBlockScopedForInitializer(initializer *ast.Node) bool {
	return initializer != nil && initializer.Kind == ast.KindVariableDeclarationList &&
		!utils.IsVarKeyword(initializer)
}

func (b *builder) hoistScopeLessFunction(stmt *ast.Node, s *Scope) {
	if stmt == nil || b.skipJSDoc(stmt) {
		return
	}
	if stmt.Kind == ast.KindFunctionDeclaration {
		b.addNamedDecl(stmt, s, DefFunctionName, true)
		return
	}
	b.hoistFunctionsThroughScopeLessStatement(stmt, s)
}

// hoistVarOnly walks a statement subtree and only hoists `var` declarations
// (into the enclosing function/module/global scope). Only statement containers
// are traversed; expressions and nested variable-scope boundaries (functions,
// classes, modules) cannot declare a hoisted `var` in `s`.
func (b *builder) hoistVarOnly(node *ast.Node, s *Scope) {
	if node == nil || b.skipJSDoc(node) {
		return
	}
	switch node.Kind {
	case ast.KindVariableStatement:
		vs := node.AsVariableStatement()
		if vs != nil && vs.DeclarationList != nil && utils.IsVarKeyword(vs.DeclarationList) {
			declareMod := ast.HasSyntacticModifier(node, ast.ModifierFlagsAmbient)
			b.collectVariableDeclarations(vs.DeclarationList, s, declareMod)
		}
		return
	case ast.KindForStatement:
		fs := node.AsForStatement()
		if fs == nil {
			return
		}
		if fs.Initializer != nil && fs.Initializer.Kind == ast.KindVariableDeclarationList && utils.IsVarKeyword(fs.Initializer) {
			b.collectVariableDeclarations(fs.Initializer, s, false)
		}
		b.hoistVarOnly(fs.Statement, s)
		return
	case ast.KindForInStatement, ast.KindForOfStatement:
		fs := node.AsForInOrOfStatement()
		if fs == nil {
			return
		}
		if fs.Initializer != nil && fs.Initializer.Kind == ast.KindVariableDeclarationList && utils.IsVarKeyword(fs.Initializer) {
			b.collectVariableDeclarations(fs.Initializer, s, false)
		}
		b.hoistVarOnly(fs.Statement, s)
		return
	}
	b.hoistVarOnlyChildren(node, s)
}

func (b *builder) hoistVarOnlyChildren(stmt *ast.Node, s *Scope) {
	switch stmt.Kind {
	case ast.KindBlock:
		if blk := stmt.AsBlock(); blk != nil && blk.Statements != nil {
			for _, child := range blk.Statements.Nodes {
				b.hoistVarOnly(child, s)
			}
		}
	case ast.KindIfStatement:
		if ifStmt := stmt.AsIfStatement(); ifStmt != nil {
			b.hoistVarOnly(ifStmt.ThenStatement, s)
			b.hoistVarOnly(ifStmt.ElseStatement, s)
		}
	case ast.KindWhileStatement:
		if ws := stmt.AsWhileStatement(); ws != nil {
			b.hoistVarOnly(ws.Statement, s)
		}
	case ast.KindDoStatement:
		if ds := stmt.AsDoStatement(); ds != nil {
			b.hoistVarOnly(ds.Statement, s)
		}
	case ast.KindForStatement:
		if fs := stmt.AsForStatement(); fs != nil {
			b.hoistVarOnly(fs.Statement, s)
		}
	case ast.KindForInStatement, ast.KindForOfStatement:
		if fs := stmt.AsForInOrOfStatement(); fs != nil {
			b.hoistVarOnly(fs.Statement, s)
		}
	case ast.KindTryStatement:
		if ts := stmt.AsTryStatement(); ts != nil {
			b.hoistVarOnly(ts.TryBlock, s)
			b.hoistVarOnly(ts.CatchClause, s)
			b.hoistVarOnly(ts.FinallyBlock, s)
		}
	case ast.KindCatchClause:
		if cc := stmt.AsCatchClause(); cc != nil {
			b.hoistVarOnly(cc.Block, s)
		}
	case ast.KindSwitchStatement:
		if sw := stmt.AsSwitchStatement(); sw != nil && sw.CaseBlock != nil {
			b.hoistVarOnlyChildren(sw.CaseBlock, s)
		}
	case ast.KindCaseBlock:
		if cb := stmt.AsCaseBlock(); cb != nil && cb.Clauses != nil {
			for _, clause := range cb.Clauses.Nodes {
				if clause != nil {
					b.hoistVarOnlyChildren(clause, s)
				}
			}
		}
	case ast.KindCaseClause, ast.KindDefaultClause:
		if c := stmt.CaseOrDefaultClauseData(); c != nil && c.Statements != nil {
			for _, child := range c.Statements.Nodes {
				b.hoistVarOnly(child, s)
			}
		}
	case ast.KindLabeledStatement:
		if ls := stmt.AsLabeledStatement(); ls != nil {
			b.hoistVarOnly(ls.Statement, s)
		}
	case ast.KindWithStatement:
		if ws := stmt.AsWithStatement(); ws != nil {
			b.hoistVarOnly(ws.Statement, s)
		}
	}
}

// collectVariableDeclarations walks a VariableDeclarationList and adds each
// binding identifier to the given scope. For destructuring patterns, the
// innermost BindingElement is stored as `DefNode` so that a rule can reach
// the initializer/default of that specific binding site later.
func (b *builder) collectVariableDeclarations(declList *ast.Node, s *Scope, declareMod bool) {
	utils.ForEachVariableDeclarationBinding(declList, func(declaration *ast.Node, identifier *ast.Node, name string) {
		defNode := declaration
		for parent := identifier.Parent; parent != nil && parent != declaration; parent = parent.Parent {
			if parent.Kind == ast.KindBindingElement {
				defNode = parent
				break
			}
		}
		b.addVar(s, Variable{
			Name:            name,
			ID:              identifier,
			DefNode:         defNode,
			Parent:          defNode.Parent,
			Kind:            DefVariable,
			IsValueBinding:  true,
			DeclareModifier: declareMod,
		})
	})
}

func (b *builder) collectImport(node *ast.Node, s *Scope) {
	importDecl := node.AsImportDeclaration()
	if importDecl == nil || importDecl.ImportClause == nil {
		return
	}
	clause := importDecl.ImportClause.AsImportClause()
	if clause == nil {
		return
	}
	isTypeImport := importDecl.ImportClause.IsTypeOnly()
	// Default import.
	if clause.Name() != nil && clause.Name().Kind == ast.KindIdentifier {
		b.addVar(s, Variable{
			Name:             clause.Name().AsIdentifier().Text,
			ID:               clause.Name(),
			DefNode:          node,
			Parent:           node.Parent,
			Kind:             DefImport,
			IsValueBinding:   !isTypeImport,
			IsTypeOnlyImport: isTypeImport,
		})
	}
	if clause.NamedBindings == nil {
		return
	}
	switch clause.NamedBindings.Kind {
	case ast.KindNamespaceImport:
		ns := clause.NamedBindings.AsNamespaceImport()
		if ns != nil && ns.Name() != nil && ns.Name().Kind == ast.KindIdentifier {
			b.addVar(s, Variable{
				Name:             ns.Name().AsIdentifier().Text,
				ID:               ns.Name(),
				DefNode:          node,
				Parent:           node.Parent,
				Kind:             DefImport,
				IsValueBinding:   !isTypeImport,
				IsTypeOnlyImport: isTypeImport,
			})
		}
	case ast.KindNamedImports:
		named := clause.NamedBindings.AsNamedImports()
		if named == nil || named.Elements == nil {
			return
		}
		for _, elem := range named.Elements.Nodes {
			if elem == nil {
				continue
			}
			spec := elem.AsImportSpecifier()
			if spec == nil || spec.Name() == nil || spec.Name().Kind != ast.KindIdentifier {
				continue
			}
			specTypeOnly := spec.IsTypeOnly || isTypeImport
			b.addVar(s, Variable{
				Name:             spec.Name().AsIdentifier().Text,
				ID:               spec.Name(),
				DefNode:          node,
				Parent:           node.Parent,
				Kind:             DefImport,
				IsValueBinding:   !specTypeOnly,
				IsTypeOnlyImport: specTypeOnly,
			})
		}
	}
}

// visitStatement recurses into nodes that may create nested scopes.
func (b *builder) visitStatement(stmt *ast.Node, parent *Scope) {
	if stmt == nil || b.skipJSDoc(stmt) {
		return
	}
	switch stmt.Kind {
	case ast.KindFunctionDeclaration:
		b.visitFunctionLike(stmt, parent)
		return
	case ast.KindClassDeclaration:
		b.visitClass(stmt, parent, false)
		return
	case ast.KindInterfaceDeclaration, ast.KindTypeAliasDeclaration, ast.KindJSTypeAliasDeclaration:
		b.visitTypeDecl(stmt, parent)
	case ast.KindEnumDeclaration:
		b.visitEnum(stmt, parent)
	case ast.KindModuleDeclaration:
		b.visitModuleDecl(stmt, parent)
	case ast.KindBlock:
		b.visitBlock(stmt, parent)
	case ast.KindForStatement:
		b.visitForStatement(stmt, parent)
	case ast.KindForInStatement, ast.KindForOfStatement:
		b.visitForInOrOf(stmt, parent)
	case ast.KindIfStatement:
		ifStmt := stmt.AsIfStatement()
		if ifStmt != nil {
			b.visitExpression(ifStmt.Expression, parent)
			b.visitStatement(ifStmt.ThenStatement, parent)
			b.visitStatement(ifStmt.ElseStatement, parent)
		}
	case ast.KindWhileStatement:
		ws := stmt.AsWhileStatement()
		if ws != nil {
			b.visitExpression(ws.Expression, parent)
			b.visitStatement(ws.Statement, parent)
		}
	case ast.KindDoStatement:
		ds := stmt.AsDoStatement()
		if ds != nil {
			b.visitExpression(ds.Expression, parent)
			b.visitStatement(ds.Statement, parent)
		}
	case ast.KindTryStatement:
		ts := stmt.AsTryStatement()
		if ts != nil {
			b.visitStatement(ts.TryBlock, parent)
			if ts.CatchClause != nil {
				b.visitCatch(ts.CatchClause, parent)
			}
			b.visitStatement(ts.FinallyBlock, parent)
		}
	case ast.KindSwitchStatement:
		sw := stmt.AsSwitchStatement()
		if sw != nil {
			b.visitExpression(sw.Expression, parent)
			b.visitSwitchCases(sw, parent)
		}
	case ast.KindLabeledStatement:
		ls := stmt.AsLabeledStatement()
		if ls != nil {
			b.visitStatement(ls.Statement, parent)
		}
	case ast.KindReturnStatement:
		if rs := stmt.AsReturnStatement(); rs != nil {
			b.visitExpression(rs.Expression, parent)
		}
	case ast.KindThrowStatement:
		if ts := stmt.AsThrowStatement(); ts != nil {
			b.visitExpression(ts.Expression, parent)
		}
	case ast.KindExpressionStatement:
		if es := stmt.AsExpressionStatement(); es != nil {
			b.visitExpression(es.Expression, parent)
		}
	case ast.KindVariableStatement:
		vs := stmt.AsVariableStatement()
		if vs != nil && vs.DeclarationList != nil {
			b.visitVarDeclList(vs.DeclarationList, parent)
		}
	case ast.KindExportAssignment:
		ea := stmt.AsExportAssignment()
		if ea != nil {
			if !b.pruneJSDoc && ea.Type != nil {
				b.visitExpression(ea.Type, parent)
			}
			b.visitExpression(ea.Expression, parent)
		}
	case ast.KindExportDeclaration:
		b.visitExportDeclaration(stmt, parent)
	case ast.KindNamespaceExportDeclaration:
		// `export as namespace Name` reads the exported value. Keep the
		// scope-manager view consistent with IsReferenceIdentifier instead of
		// letting the generic statement walk discard its identifier child.
		b.reference(stmt.Name(), parent)
	case ast.KindEmptyStatement, ast.KindDebuggerStatement,
		ast.KindBreakStatement, ast.KindContinueStatement:
		// Leaf statements with no nested scopes or binding references
		// (break/continue labels are not lexical bindings).
		return
	case ast.KindImportDeclaration, ast.KindJSImportDeclaration:
		// Bindings only; nothing to reference and no new scopes.
	case ast.KindImportEqualsDeclaration:
		// `import Z = A.B.C` references the left-most name of the qualified
		// module reference; `import Z = require('m')` references nothing.
		if ied := stmt.AsImportEqualsDeclaration(); ied != nil && ied.ModuleReference != nil &&
			ied.ModuleReference.Kind != ast.KindExternalModuleReference {
			b.visitExpression(ied.ModuleReference, parent)
		}
	case ast.KindWithStatement:
		ws := stmt.AsWithStatement()
		if ws != nil {
			b.visitExpression(ws.Expression, parent)
			b.visitStatement(ws.Statement, b.push(KindWith, stmt, parent))
		}
	default:
		// Catch-all — traverse children.
		stmt.ForEachChild(func(child *ast.Node) bool {
			b.visitStatement(child, parent)
			return false
		})
	}
}

// visitExportDeclaration records the local name of each `export { local as
// exported }` specifier as a reference. Re-exports (`export { x } from 'm'`)
// name a binding in the other module, so they reference nothing here.
func (b *builder) visitExportDeclaration(stmt *ast.Node, parent *Scope) {
	decl := stmt.AsExportDeclaration()
	if decl == nil || decl.ModuleSpecifier != nil || decl.ExportClause == nil {
		return
	}
	if decl.ExportClause.Kind != ast.KindNamedExports {
		return
	}
	named := decl.ExportClause.AsNamedExports()
	if named == nil || named.Elements == nil {
		return
	}
	for _, elem := range named.Elements.Nodes {
		spec := elem.AsExportSpecifier()
		if spec == nil {
			continue
		}
		local := spec.PropertyName
		if local == nil {
			local = spec.Name()
		}
		if local != nil && local.Kind == ast.KindIdentifier {
			b.reference(local, parent)
		}
	}
}

// visitVarDeclList walks a VariableDeclarationList so that any nested
// function/class/conditional-type scopes in type annotations, initializers,
// or destructuring defaults get created.
func (b *builder) visitVarDeclList(declList *ast.Node, parent *Scope) {
	list := declList.AsVariableDeclarationList()
	if list == nil || list.Declarations == nil {
		return
	}
	for _, decl := range list.Declarations.Nodes {
		vd := decl.AsVariableDeclaration()
		if vd == nil {
			continue
		}
		if vd.Type != nil {
			b.visitExpression(vd.Type, parent)
		}
		if vd.Initializer != nil {
			b.visitExpression(vd.Initializer, parent)
		}
		if vd.Name() != nil {
			b.visitBindingPattern(vd.Name(), parent)
		}
	}
}

// visitBindingPattern recurses into destructuring defaults that may contain
// function / class expressions creating nested scopes, and into computed
// property keys of object patterns.
func (b *builder) visitBindingPattern(pattern *ast.Node, parent *Scope) {
	if pattern == nil || !ast.IsBindingPattern(pattern) {
		return
	}
	bp := pattern.AsBindingPattern()
	if bp == nil || bp.Elements == nil {
		return
	}
	for _, child := range bp.Elements.Nodes {
		if child == nil || child.Kind != ast.KindBindingElement {
			continue
		}
		be := child.AsBindingElement()
		if be == nil {
			continue
		}
		if be.PropertyName != nil && be.PropertyName.Kind == ast.KindComputedPropertyName {
			if cpn := be.PropertyName.AsComputedPropertyName(); cpn != nil {
				b.visitExpression(cpn.Expression, parent)
			}
		}
		if be.Initializer != nil {
			b.visitExpression(be.Initializer, parent)
		}
		if be.Name() != nil && ast.IsBindingPattern(be.Name()) {
			b.visitBindingPattern(be.Name(), parent)
		}
	}
}

// visitExpression walks an expression to discover nested function/class
// expressions and other scope-creating constructs, recording every identifier
// that reads a binding along the way.
func (b *builder) visitExpression(expr *ast.Node, parent *Scope) {
	for expr != nil {
		// All tokens (<= KindLastToken) are AST leaves with zero children in
		// tsgo's ForEachChild; only Identifier can record a binding reference.
		if expr.Kind <= ast.KindLastToken {
			if expr.Kind == ast.KindIdentifier && b.collectReferences && !b.skipJSDoc(expr) {
				b.reference(expr, parent)
			}
			return
		}
		if b.isJSFile && b.pruneJSDoc {
			if expr.Kind == ast.KindParenthesizedExpression ||
				expr.Kind == ast.KindAsExpression ||
				expr.Kind == ast.KindSatisfiesExpression {
				if unwrapped := utils.JSDocTypeCastExpression(expr); unwrapped != nil {
					expr = unwrapped
					continue
				}
			}
		}
		if b.skipJSDoc(expr) {
			return
		}
		switch expr.Kind {
		// Reachable non-token AST leaves with zero children in tsgo's
		// ForEachChild, plus MetaProperty (`new.target`, `import.meta`) whose
		// only child is a non-reference identifier.
		case ast.KindThisType, ast.KindOmittedExpression,
			ast.KindJSDocAllType, ast.KindJSDocText,
			ast.KindMetaProperty:
			return

		// Scope-creating constructs.
		case ast.KindFunctionExpression, ast.KindArrowFunction:
			b.visitFunctionLike(expr, parent)
			return
		case ast.KindMethodDeclaration, ast.KindConstructor,
			ast.KindGetAccessor, ast.KindSetAccessor:
			// Object-literal shorthand methods (and accessors) also need their
			// own function scope. Class-body members are already processed by
			// visitClass, so we only get here for the object-literal case.
			b.visitFunctionLike(expr, parent)
			return
		case ast.KindClassExpression:
			b.visitClass(expr, parent, true)
			return
		case ast.KindMappedType:
			b.visitMappedType(expr, parent)
			return
		case ast.KindInferType:
			b.visitInferType(expr, parent)
			return
		case ast.KindFunctionType, ast.KindConstructorType,
			ast.KindCallSignature, ast.KindConstructSignature,
			ast.KindMethodSignature:
			b.visitFunctionType(expr, parent)
			return
		case ast.KindConditionalType:
			b.visitConditionalType(expr, parent)
			return
		case ast.KindAsExpression, ast.KindTypeAssertionExpression, ast.KindSatisfiesExpression:
			// A top-level assignment assertion visits its annotation as a type.
			// Inside a destructuring pattern, scope-manager's PatternVisitor instead
			// treats identifiers in that annotation as assignment targets. When
			// IncludeJSDoc retains JavaScript JSDoc cast wrappers, keep their
			// annotations in type space rather than treating them as TS assertions.
			if b.pruneJSDoc || !utils.IsJSDocTypeCastWrapper(expr) {
				outer := expr
				for outer.Parent != nil && ast.IsOuterExpression(outer.Parent, ast.OEKParentheses|ast.OEKAssertions) && outer.Parent.Expression() == outer {
					outer = outer.Parent
				}
				if target := ast.GetAssignmentTarget(outer); target != nil &&
					(ast.IsDestructuringAssignment(target) || ast.IsForInOrOfStatement(target) || utils.IsDefaultValueInDestructuringAssignment(target)) {
					b.visitExpression(expr.Expression(), parent)
					b.visitAssignmentPatternType(expr.Type(), parent, expr)
					return
				}
			}
			b.visitExpressionChildren(expr, parent)
			return

		// Hot single-child wrappers and non-reference member projections —
		// tail-loop directly without ForEachChild dispatch.
		case ast.KindParenthesizedExpression:
			expr = expr.AsParenthesizedExpression().Expression
		case ast.KindPropertyAccessExpression:
			expr = expr.AsPropertyAccessExpression().Expression
		case ast.KindQualifiedName:
			expr = expr.AsQualifiedName().Left
		case ast.KindJsxAttribute:
			// JsxAttribute names (Identifier or JsxNamespacedName) never bind or
			// reference lexical variables; only the initializer can.
			expr = expr.AsJsxAttribute().Initializer
		case ast.KindJsxExpression:
			expr = expr.AsJsxExpression().Expression

		// Hot composite expression, type, and JSX nodes — preserve exact
		// ForEachChild order while bypassing ForEachChild dispatch and
		// punctuation tokens.
		case ast.KindBinaryExpression:
			be := expr.AsBinaryExpression()
			if mods := be.Modifiers(); mods != nil {
				b.visitExpressionList(mods.Nodes, parent)
			}
			b.visitExpression(be.Left, parent)
			if be.Type != nil {
				b.visitExpression(be.Type, parent)
			}
			expr = be.Right
		case ast.KindCallExpression:
			ce := expr.AsCallExpression()
			b.visitExpression(ce.Expression, parent)
			if ce.TypeArguments != nil {
				b.visitExpressionList(ce.TypeArguments.Nodes, parent)
			}
			if ce.Arguments != nil {
				b.visitExpressionList(ce.Arguments.Nodes, parent)
			}
			return
		case ast.KindElementAccessExpression:
			eae := expr.AsElementAccessExpression()
			b.visitExpression(eae.Expression, parent)
			expr = eae.ArgumentExpression
		case ast.KindArrayLiteralExpression:
			if ale := expr.AsArrayLiteralExpression(); ale.Elements != nil {
				b.visitExpressionList(ale.Elements.Nodes, parent)
			}
			return
		case ast.KindObjectLiteralExpression:
			if ole := expr.AsObjectLiteralExpression(); ole.Properties != nil {
				b.visitExpressionList(ole.Properties.Nodes, parent)
			}
			return
		case ast.KindPropertyAssignment:
			pa := expr.AsPropertyAssignment()
			if mods := pa.Modifiers(); mods != nil {
				b.visitExpressionList(mods.Nodes, parent)
			}
			if name := pa.Name(); name != nil && name.Kind > ast.KindLastToken {
				b.visitExpression(name, parent)
			}
			if pa.Type != nil {
				b.visitExpression(pa.Type, parent)
			}
			expr = pa.Initializer
		case ast.KindTypeReference:
			tr := expr.AsTypeReferenceNode()
			b.visitExpression(tr.TypeName, parent)
			if tr.TypeArguments != nil {
				b.visitExpressionList(tr.TypeArguments.Nodes, parent)
			}
			return
		case ast.KindImportType:
			// Argument, Attributes, and Qualifier name external module syntax
			// rather than local bindings or scopes; only TypeArguments remain
			// local type references / nested scopes.
			if it := expr.AsImportTypeNode(); it != nil && it.TypeArguments != nil {
				b.visitExpressionList(it.TypeArguments.Nodes, parent)
			}
			return
		case ast.KindJsxElement:
			je := expr.AsJsxElement()
			b.visitExpression(je.OpeningElement, parent)
			if je.Children != nil {
				b.visitExpressionList(je.Children.Nodes, parent)
			}
			expr = je.ClosingElement
		case ast.KindJsxOpeningElement:
			jo := expr.AsJsxOpeningElement()
			b.visitExpression(jo.TagName, parent)
			if jo.TypeArguments != nil {
				b.visitExpressionList(jo.TypeArguments.Nodes, parent)
			}
			expr = jo.Attributes
		case ast.KindJsxSelfClosingElement:
			js := expr.AsJsxSelfClosingElement()
			b.visitExpression(js.TagName, parent)
			if js.TypeArguments != nil {
				b.visitExpressionList(js.TypeArguments.Nodes, parent)
			}
			expr = js.Attributes
		case ast.KindJsxAttributes:
			if ja := expr.AsJsxAttributes(); ja.Properties != nil {
				b.visitExpressionList(ja.Properties.Nodes, parent)
			}
			return
		default:
			b.visitExpressionChildren(expr, parent)
			return
		}
	}
}

// visitAssignmentPatternType preserves PatternVisitor's value-space traversal
// of a type assertion nested in an assignment pattern. Type annotations on
// signatures and properties have ESTree TSTypeAnnotation wrappers, which that
// visitor skips. These patterns introduce neither type bindings nor scopes.
func (b *builder) visitAssignmentPatternType(node *ast.Node, s *Scope, target *ast.Node) {
	if node == nil {
		return
	}
	if node.Kind <= ast.KindLastToken {
		if node.Kind == ast.KindIdentifier {
			b.addReference(node, s, ReferenceValue, target)
		}
		return
	}
	var annotation *ast.Node
	switch node.Kind {
	case ast.KindParameter, ast.KindPropertySignature, ast.KindMethodSignature,
		ast.KindFunctionType, ast.KindConstructorType, ast.KindCallSignature,
		ast.KindConstructSignature, ast.KindIndexSignature, ast.KindTypePredicate:
		annotation = node.Type()
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		b.visitExpression(node, s)
		return
	case ast.KindCallExpression:
		call := node.AsCallExpression()
		b.visitAssignmentPatternType(call.Expression, s, target)
		if call.Arguments != nil {
			for _, argument := range call.Arguments.Nodes {
				b.visitExpression(argument, s)
			}
		}
		return
	}
	node.ForEachChild(func(child *ast.Node) bool {
		if child != annotation {
			b.visitAssignmentPatternType(child, s, target)
		}
		return false
	})
}

// visitMappedType creates a scope holding the `[K in T]` type parameter, so
// that references to `K` in the template/value position resolve to it instead
// of leaking outward.
func (b *builder) visitMappedType(node *ast.Node, outer *Scope) {
	mapped := node.AsMappedTypeNode()
	if mapped == nil {
		return
	}
	mappedScope := b.push(KindType, node, outer)
	if mapped.TypeParameter != nil {
		if tp := mapped.TypeParameter.AsTypeParameterDeclaration(); tp != nil &&
			tp.Name() != nil && tp.Name().Kind == ast.KindIdentifier {
			b.addVar(mappedScope, Variable{
				Name:           tp.Name().AsIdentifier().Text,
				ID:             tp.Name(),
				DefNode:        mapped.TypeParameter,
				Parent:         mapped.TypeParameter.Parent,
				Kind:           DefTypeParameter,
				IsValueBinding: false,
			})
		}
	}
	b.visitExpressionChildren(node, mappedScope)
}

// visitConditionalType creates a scope for the conditional type so that
// `infer X` clauses in the extends-position introduce a binding visible to
// nested types and to the true branch. ESLint/typescript-eslint reports an
// inner `infer X` shadowing an outer one within the same conditional chain.
func (b *builder) visitConditionalType(node *ast.Node, outer *Scope) {
	cond := node.AsConditionalTypeNode()
	if cond == nil {
		return
	}
	condScope := b.push(KindType, node, outer)
	if cond.CheckType != nil {
		// In TypeScript's type checker, `CheckType` is outside the conditional's
		// `infer` scope (`Model extends Promise<infer Model> ? ...`), whereas
		// eslint-scope visits all three leading branches in `condScope`.
		if !b.pruneJSDoc {
			b.visitExpression(cond.CheckType, outer)
		} else {
			b.visitExpression(cond.CheckType, condScope)
		}
	}
	if cond.ExtendsType != nil {
		b.visitExpression(cond.ExtendsType, condScope)
	}
	if cond.TrueType != nil {
		b.visitExpression(cond.TrueType, condScope)
	}
	if cond.FalseType != nil {
		b.visitExpression(cond.FalseType, outer)
	}
}

// visitInferType binds an inferred parameter in the current type scope.
// Function and mapped types nested in a conditional type delegate the binding
// to that conditional scope, so its true branch can reference the inference.
// Defining it during the ordinary walk also handles a nested conditional's
// false branch, which is visited in its enclosing scope.
func (b *builder) visitInferType(node *ast.Node, current *Scope) {
	parameter := node.AsInferTypeNode().TypeParameter
	if parameter == nil {
		return
	}
	target := current
	for target != nil && (target.Kind == KindFunctionType || target.Block.Kind == ast.KindMappedType) {
		target = target.Parent
	}
	if target == nil || target.Block.Kind != ast.KindConditionalType {
		target = current
	}
	b.addNamedDecl(parameter, target, DefTypeParameter, false)
	b.visitExpression(parameter.AsTypeParameterDeclaration().Constraint, current)
}

// visitFunctionType handles TS function/construct types and call/construct
// signatures. Parameters introduce bindings that may trigger (or be filtered
// out by) rule-specific type-parameter exceptions.
func (b *builder) visitFunctionType(node *ast.Node, outer *Scope) {
	// A method signature's computed key is evaluated in the enclosing scope.
	// Only its type parameters, parameters, and return type belong to the
	// function-type scope.
	if ast.IsMethodSignatureDeclaration(node) {
		if name := node.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
			if cpn := name.AsComputedPropertyName(); cpn != nil {
				b.visitExpression(cpn.Expression, outer)
			}
		}
	}

	s := b.push(KindFunctionType, node, outer)
	b.addTypeParameters(node, s)
	b.addParameters(node, s, false)
	for _, param := range node.Parameters() {
		if param != nil && !b.skipJSDoc(param) {
			b.visitExpression(param, s)
		}
	}
	b.visitExpression(node.Type(), s)
}

// addTypeParameters records `function f<T>` / `class C<T>` / `type X<T>`
// generic names into `s`. Each type parameter is a type-only binding. The
// constraint and default of every parameter are evaluated in `s` too, so that
// `<T extends U, U = V>` sees its siblings.
func (b *builder) addTypeParameters(node *ast.Node, s *Scope) {
	for _, tp := range node.TypeParameters() {
		if tp == nil || b.skipJSDoc(tp) {
			continue
		}
		tpDecl := tp.AsTypeParameterDeclaration()
		if tpDecl == nil || tpDecl.Name() == nil || tpDecl.Name().Kind != ast.KindIdentifier {
			continue
		}
		b.addVar(s, Variable{
			Name:           tpDecl.Name().AsIdentifier().Text,
			ID:             tpDecl.Name(),
			DefNode:        tp,
			Parent:         tp.Parent,
			Kind:           DefTypeParameter,
			IsValueBinding: false,
		})
		b.visitExpression(tpDecl.Constraint, s)
		b.visitExpression(tpDecl.DefaultType, s)
	}
}

// addParameters records the binding identifiers from each parameter of
// `node` into `s`, optionally recursing into each parameter's type
// annotation and initializer so that nested function types create scopes.
func (b *builder) addParameters(node *ast.Node, s *Scope, recurseAnnotations bool) {
	for _, param := range node.Parameters() {
		if param == nil || b.skipJSDoc(param) {
			continue
		}
		// The `this` pseudo-parameter declares no binding, but its type
		// annotation is a real type reference and still has to be walked.
		pn := param.Name()
		isThisParameter := pn != nil && pn.Kind == ast.KindIdentifier && pn.AsIdentifier().Text == "this"
		if recurseAnnotations {
			paramDecl := param.AsParameterDeclaration()
			if paramDecl != nil {
				if mods := paramDecl.Modifiers(); mods != nil {
					// Parameter decorators (`@dec x: T`) run at class-definition time,
					// in the enclosing class scope (s.Parent for methods). Fall back
					// to `s` for standalone functions (decorators there are illegal
					// in TS but shouldn't crash).
					decScope := s
					if s.Parent != nil {
						decScope = s.Parent
					}
					for _, mod := range mods.Nodes {
						if mod.Kind == ast.KindDecorator {
							b.visitExpression(mod, decScope)
						}
					}
				}
				if paramDecl.Type != nil {
					b.visitExpression(paramDecl.Type, s)
				}
				if paramDecl.Initializer != nil {
					b.visitExpression(paramDecl.Initializer, s)
				}
			}
		}
		if isThisParameter || pn == nil {
			continue
		}
		if recurseAnnotations && ast.IsBindingPattern(pn) {
			b.visitBindingPattern(pn, s)
		}
		utils.CollectBindingNames(pn, func(id *ast.Node, name string) {
			b.addVar(s, Variable{
				Name:           name,
				ID:             id,
				DefNode:        param,
				Parent:         param.Parent,
				Kind:           DefParameter,
				IsValueBinding: true,
			})
		})
	}
}

// visitFunctionLike handles FunctionDeclaration, FunctionExpression,
// ArrowFunction, MethodDeclaration, Constructor, Get/SetAccessor.
func (b *builder) visitFunctionLike(node *ast.Node, outer *Scope) {
	// Computed method/accessor name (`[expr]`) is evaluated in the enclosing
	// scope (class body or object literal context). Walk it before pushing
	// the function's own scope so that references inside the key expression
	// resolve against the right scope.
	if name := node.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
		if cpn := name.AsComputedPropertyName(); cpn != nil && cpn.Expression != nil {
			b.visitExpression(cpn.Expression, outer)
		}
	}

	// Function expression with a name → intermediate scope holding just
	// the function's own name.
	fnExprScope := outer
	if node.Kind == ast.KindFunctionExpression {
		if n := node.Name(); n != nil && n.Kind == ast.KindIdentifier {
			innerFnName := b.push(KindFunctionExprName, node, outer)
			b.addVar(innerFnName, Variable{
				Name:           n.AsIdentifier().Text,
				ID:             n,
				DefNode:        node,
				Parent:         node.Parent,
				Kind:           DefFnExprName,
				IsValueBinding: true,
			})
			fnExprScope = innerFnName
		}
	}

	fnScope := b.push(KindFunction, node, fnExprScope)
	// Define value parameters before type parameters, matching
	// @typescript-eslint/scope-manager so a parameter sharing a name with a
	// generic type parameter (`function f<T>(a, T)`) keeps DefParameter first
	// and preserves parameter order.
	b.addParameters(node, fnScope, true)
	b.addTypeParameters(node, fnScope)
	if retType := node.Type(); retType != nil {
		b.visitExpression(retType, fnScope)
	}
	// When IncludeJSDoc is enabled, a JSDoc `@type {(x: T) => U}` on a
	// function declaration is reparsed into `FullSignature`. That standalone
	// signature evaluates in `fnExprScope` (outside the implementation's
	// parameters, while keeping a named function expression's own name visible).
	if !b.pruneJSDoc {
		if fnData := node.FunctionLikeData(); fnData != nil && fnData.FullSignature != nil {
			b.visitExpression(fnData.FullSignature, fnExprScope)
		}
	}

	// Body.
	body := node.Body()
	if body == nil {
		fnScope.bodyPos = scopeNoBody
		return
	}
	if pos := body.Pos(); pos >= 0 && pos < math.MaxInt32 {
		fnScope.bodyPos = int32(pos) + 1
	}
	if body.Kind == ast.KindBlock {
		block := body.AsBlock()
		if block != nil && block.Statements != nil {
			b.hoistStatements(block.Statements.Nodes, fnScope)
			for _, stmt := range block.Statements.Nodes {
				b.visitStatement(stmt, fnScope)
			}
		}
	} else {
		// Arrow expression body.
		b.visitExpression(body, fnScope)
	}
}

func (b *builder) visitDecorators(mods *ast.ModifierList, s *Scope) {
	if mods == nil {
		return
	}
	for _, mod := range mods.Nodes {
		if mod.Kind == ast.KindDecorator {
			b.visitExpression(mod, s)
		}
	}
}

func (b *builder) visitClass(node *ast.Node, outer *Scope, isExpression bool) {
	// Class-level decorators run BEFORE the class is defined — in the outer
	// scope. Any references inside them (e.g. `@((t) => { const x = 1; })`)
	// must resolve against outer bindings.
	b.visitDecorators(node.Modifiers(), outer)

	classScope := b.push(KindClass, node, outer)
	// Inner scope always holds the class name (for both declarations and
	// expressions — ESLint's scope model duplicates the name here).
	if n := node.Name(); n != nil && n.Kind == ast.KindIdentifier {
		_ = isExpression
		b.addVar(classScope, Variable{
			Name:           n.AsIdentifier().Text,
			ID:             n,
			DefNode:        node,
			Parent:         node.Parent,
			Kind:           DefClassInnerName,
			IsValueBinding: true,
		})
	}
	b.addTypeParameters(node, classScope)

	// Heritage clauses (`extends`, `implements`): expressions here are
	// evaluated when the class is defined and can contain IIFEs/arrows whose
	// body may shadow outer bindings. Walk them inside classScope so that
	// class type parameters remain visible to type arguments.
	if classData := node.ClassLikeData(); classData != nil && classData.HeritageClauses != nil {
		for _, clause := range classData.HeritageClauses.Nodes {
			if clause == nil || b.skipJSDoc(clause) {
				continue
			}
			if hc := clause.AsHeritageClause(); hc != nil && hc.Types != nil {
				for _, t := range hc.Types.Nodes {
					b.visitExpression(t, classScope)
				}
			}
		}
	}

	for _, member := range node.Members() {
		if member == nil || b.skipJSDoc(member) {
			continue
		}
		// Member decorators evaluate when the class is defined; use classScope
		// so that class type parameters remain visible.
		b.visitDecorators(member.Modifiers(), classScope)
		switch member.Kind {
		case ast.KindMethodDeclaration, ast.KindConstructor,
			ast.KindGetAccessor, ast.KindSetAccessor:
			// visitFunctionLike handles the computed-name (if any) itself.
			b.visitFunctionLike(member, classScope)
		case ast.KindPropertyDeclaration:
			// Properties don't go through visitFunctionLike — walk the
			// computed key and the type annotation here.
			if memberName := member.Name(); memberName != nil && memberName.Kind == ast.KindComputedPropertyName {
				if cpn := memberName.AsComputedPropertyName(); cpn != nil && cpn.Expression != nil {
					b.visitExpression(cpn.Expression, classScope)
				}
			}
			if memberType := member.Type(); memberType != nil {
				b.visitExpression(memberType, classScope)
			}
			// A field initializer is its own execution context: eslint-scope
			// materializes a `class-field-initializer` scope for it.
			if init := member.Initializer(); init != nil {
				b.visitExpression(init, b.push(KindClassFieldInitializer, init, classScope))
			}
		case ast.KindIndexSignature:
			// `[key: string]: T` — the key type and the result type are both
			// evaluated in the class scope. The key itself binds nothing.
			for _, param := range member.Parameters() {
				if paramDecl := param.AsParameterDeclaration(); paramDecl != nil {
					b.visitExpression(paramDecl.Type, classScope)
				}
			}
			b.visitExpression(member.Type(), classScope)
		case ast.KindClassStaticBlockDeclaration:
			sb := member.AsClassStaticBlockDeclaration()
			if sb != nil && sb.Body != nil && sb.Body.Kind == ast.KindBlock {
				// Static block is its own variable scope for `var` purposes.
				staticScope := b.push(KindClassStaticBlock, member, classScope)
				block := sb.Body.AsBlock()
				if block != nil && block.Statements != nil {
					b.hoistStatements(block.Statements.Nodes, staticScope)
					for _, stmt := range block.Statements.Nodes {
						b.visitStatement(stmt, staticScope)
					}
				}
			}
		}
	}
}

func (b *builder) hasTypeParameters(node *ast.Node) bool {
	for _, tp := range node.TypeParameters() {
		if tp != nil && !b.skipJSDoc(tp) {
			return true
		}
	}
	return false
}

func (b *builder) visitTypeDecl(node *ast.Node, outer *Scope) {
	// typescript-eslint only introduces a type scope for generic declarations.
	// Without type parameters, references in the type belong to the outer scope.
	typeScope := outer
	if b.hasTypeParameters(node) {
		typeScope = b.push(KindType, node, outer)
		b.addTypeParameters(node, typeScope)
	}
	// Recurse into type body / heritage / members to discover FunctionType
	// and similar type-level scopes.
	switch node.Kind {
	case ast.KindInterfaceDeclaration:
		if iface := node.AsInterfaceDeclaration(); iface != nil {
			if iface.HeritageClauses != nil {
				for _, clause := range iface.HeritageClauses.Nodes {
					b.visitExpression(clause, typeScope)
				}
			}
			if iface.Members != nil {
				for _, member := range iface.Members.Nodes {
					b.visitExpression(member, typeScope)
				}
			}
		}
	case ast.KindTypeAliasDeclaration, ast.KindJSTypeAliasDeclaration:
		if ta := node.AsTypeAliasDeclaration(); ta != nil {
			b.visitExpression(ta.Type, typeScope)
		}
	}
}

func (b *builder) visitEnum(node *ast.Node, outer *Scope) {
	enumScope := b.push(KindBlock, node, outer)
	ed := node.AsEnumDeclaration()
	if ed == nil || ed.Members == nil {
		return
	}
	// Enum members are bindings in the enum's inner scope. An outer
	// declaration with the same name is reported as shadowed by the member.
	for _, m := range ed.Members.Nodes {
		if m == nil {
			continue
		}
		em := m.AsEnumMember()
		if em == nil || em.Name() == nil {
			continue
		}
		// TS resolves a string-literal member name to a real name, so `enum E {
		// "a" = 1, b = a }` reads the member. The literal declares no
		// identifier though, which keeps rules from reporting at it.
		if name := em.Name(); name.Kind == ast.KindIdentifier || name.Kind == ast.KindStringLiteral {
			b.addVar(enumScope, Variable{
				Name:           name.Text(),
				ID:             name,
				DefNode:        m,
				Parent:         m.Parent,
				Kind:           DefEnumMember,
				IsValueBinding: true,
				Anonymous:      name.Kind != ast.KindIdentifier,
			})
		} else if name.Kind == ast.KindComputedPropertyName {
			if cpn := name.AsComputedPropertyName(); cpn != nil && cpn.Expression != nil {
				b.visitExpression(cpn.Expression, enumScope)
			}
		}
		if em.Initializer != nil {
			b.visitExpression(em.Initializer, enumScope)
		}
	}
}

func (b *builder) visitModuleDecl(node *ast.Node, outer *Scope) {
	md := node.AsModuleDeclaration()
	if md == nil {
		return
	}
	// `declare global { ... }` — treat as continuation of the enclosing global
	// scope. Any bindings inside are conceptually global and the scopes under
	// it are marked so shadowing checks are skipped.
	if ast.IsGlobalScopeAugmentation(node) {
		augScope := b.push(KindModule, node, outer)
		augScope.GlobalAugmentation = true
		if md.Body != nil {
			b.walkModuleBlock(md.Body, augScope)
		}
		return
	}
	// TSESTree represents A.B.C as one qualified namespace declaration.
	moduleScope := outer
	if node.Parent == nil || node.Parent.Kind != ast.KindModuleDeclaration {
		moduleScope = b.push(KindModule, node, outer)
	}
	// Inherit the global-augmentation flag from the parent chain.
	if outer != nil && outer.GlobalAugmentation {
		moduleScope.GlobalAugmentation = true
	}
	if md.Body == nil {
		return
	}
	if md.Body.Kind == ast.KindModuleDeclaration {
		// Nested namespace chain: `namespace A.B.C { }` — unwrap.
		b.visitModuleDecl(md.Body, moduleScope)
		return
	}
	b.walkModuleBlock(md.Body, moduleScope)
}

func (b *builder) walkModuleBlock(body *ast.Node, s *Scope) {
	if body == nil {
		return
	}
	if body.Kind == ast.KindModuleBlock {
		mb := body.AsModuleBlock()
		if mb != nil && mb.Statements != nil {
			b.hoistStatements(mb.Statements.Nodes, s)
			for _, stmt := range mb.Statements.Nodes {
				b.visitStatement(stmt, s)
			}
		}
	}
}

func (b *builder) visitBlock(block *ast.Node, outer *Scope) {
	parent := block.Parent
	// If this block is the body of a function-like, it has already been processed by visitFunctionLike.
	if parent != nil {
		switch parent.Kind {
		case ast.KindFunctionDeclaration, ast.KindFunctionExpression,
			ast.KindArrowFunction, ast.KindMethodDeclaration,
			ast.KindConstructor, ast.KindGetAccessor, ast.KindSetAccessor,
			ast.KindClassStaticBlockDeclaration:
			return
		case ast.KindCatchClause:
			// Handled in visitCatch.
			return
		}
	}
	s := b.push(KindBlock, block, outer)
	blk := block.AsBlock()
	if blk == nil || blk.Statements == nil {
		return
	}
	// Block-scoped declarations (let/const/class/function-in-strict/type/...) live at this block.
	for _, stmt := range blk.Statements.Nodes {
		b.hoistStatement(stmt, s, true)
	}
	// Vars were already collected by the enclosing variable scope's first
	// pass. Recurse without adding them a second time.
	for _, stmt := range blk.Statements.Nodes {
		b.visitStatement(stmt, s)
	}
}

// forInitScope handles a for/for-in/for-of initializer. A let/const
// initializer introduces a new block scope wrapping the loop body; otherwise
// the initializer stays in `outer`. Returns the scope the loop body lives in.
func (b *builder) forInitScope(forNode *ast.Node, initializer *ast.Node, outer *Scope) *Scope {
	if initializer != nil && initializer.Kind == ast.KindVariableDeclarationList && !utils.IsVarKeyword(initializer) {
		forScope := b.push(KindBlock, forNode, outer)
		b.collectVariableDeclarations(initializer, forScope, false)
		b.visitVarDeclList(initializer, forScope)
		return forScope
	}
	if initializer != nil {
		if initializer.Kind == ast.KindVariableDeclarationList {
			b.visitVarDeclList(initializer, outer)
		} else {
			b.visitExpression(initializer, outer)
		}
	}
	return outer
}

func (b *builder) visitForStatement(stmt *ast.Node, outer *Scope) {
	fs := stmt.AsForStatement()
	if fs == nil {
		return
	}
	body := b.forInitScope(stmt, fs.Initializer, outer)
	if body != outer {
		b.hoistScopeLessFunction(fs.Statement, body)
	}
	if fs.Condition != nil {
		b.visitExpression(fs.Condition, body)
	}
	if fs.Incrementor != nil {
		b.visitExpression(fs.Incrementor, body)
	}
	if fs.Statement != nil {
		b.visitStatement(fs.Statement, body)
	}
}

func (b *builder) visitForInOrOf(stmt *ast.Node, outer *Scope) {
	fs := stmt.AsForInOrOfStatement()
	if fs == nil {
		return
	}
	body := b.forInitScope(stmt, fs.Initializer, outer)
	if body != outer {
		b.hoistScopeLessFunction(fs.Statement, body)
	}
	// The iterated expression is evaluated while a `let`/`const` loop binding is
	// still in its temporal dead zone, so it resolves against the loop scope —
	// eslint-scope models this with a throwaway TDZ scope around the right-hand
	// side. `var` loop bindings hoist out, leaving `body == outer`.
	if fs.Expression != nil {
		b.visitExpression(fs.Expression, body)
	}
	if fs.Statement != nil {
		b.visitStatement(fs.Statement, body)
	}
}

func (b *builder) visitCatch(node *ast.Node, outer *Scope) {
	cc := node.AsCatchClause()
	if cc == nil {
		return
	}
	catchScope := b.push(KindCatch, node, outer)
	if cc.VariableDeclaration != nil {
		vd := cc.VariableDeclaration.AsVariableDeclaration()
		if vd != nil && vd.Name() != nil {
			utils.CollectBindingNames(vd.Name(), func(id *ast.Node, name string) {
				b.addVar(catchScope, Variable{
					Name:           name,
					ID:             id,
					DefNode:        cc.VariableDeclaration,
					Parent:         node,
					Kind:           DefCatch,
					IsValueBinding: true,
				})
			})
			// Destructuring defaults (`catch ({ message = x })`) and type
			// annotations (`catch (e: MyUnknown)`) are evaluated in the catch
			// scope.
			b.visitBindingPattern(vd.Name(), catchScope)
			if vd.Type != nil {
				b.visitExpression(vd.Type, catchScope)
			}
		}
	}
	if cc.Block != nil && cc.Block.Kind == ast.KindBlock {
		// The catch block is a BlockStatement whose direct parent is this CatchClause.
		// We treat it as nested: create an extra block scope for its body.
		bodyScope := b.push(KindBlock, cc.Block, catchScope)
		blk := cc.Block.AsBlock()
		if blk != nil && blk.Statements != nil {
			for _, stmt := range blk.Statements.Nodes {
				b.hoistStatement(stmt, bodyScope, true)
			}
			for _, stmt := range blk.Statements.Nodes {
				b.visitStatement(stmt, bodyScope)
			}
		}
	}
}

func (b *builder) visitSwitchCases(sw *ast.SwitchStatement, outer *Scope) {
	if sw.CaseBlock == nil {
		return
	}
	cb := sw.CaseBlock.AsCaseBlock()
	if cb == nil || cb.Clauses == nil {
		return
	}
	// Switch introduces a block scope for its clauses.
	switchScope := b.push(KindBlock, sw.AsNode(), outer)
	// First: hoist block-level declarations across all clauses.
	for _, clause := range cb.Clauses.Nodes {
		if clause == nil {
			continue
		}
		c := clause.CaseOrDefaultClauseData()
		if c == nil || c.Statements == nil {
			continue
		}
		for _, s := range c.Statements.Nodes {
			b.hoistStatement(s, switchScope, true)
		}
	}
	// Vars were already collected by the enclosing variable scope's first
	// pass. Recurse into statements without duplicating their definitions.
	for _, clause := range cb.Clauses.Nodes {
		if clause == nil {
			continue
		}
		if clause.Kind == ast.KindCaseClause {
			if expr := clause.AsCaseClause().Expression; expr != nil {
				b.visitExpression(expr, switchScope)
			}
		}
		c := clause.CaseOrDefaultClauseData()
		if c == nil {
			continue
		}
		if c.Statements != nil {
			for _, s := range c.Statements.Nodes {
				b.visitStatement(s, switchScope)
			}
		}
	}
}
