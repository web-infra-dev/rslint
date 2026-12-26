package utils

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

type syntaxStepKind uint8

const (
	syntaxStepNames syntaxStepKind = iota
	syntaxStepLocalDefault
	syntaxStepStar
	syntaxStepNamed
	syntaxStepExportEquals
	syntaxStepNamespaceExportDecl
)

type syntaxModuleRef struct {
	specifier        string
	attributes       modules.ImportAttributes
	hasStringLiteral bool
}

type syntaxImport struct {
	ref           syntaxModuleRef
	namespaceName string
}

type syntaxStep struct {
	kind             syntaxStepKind
	names            []string
	local            string
	specs            []exportSpec
	fromModule       bool
	reexportIdx      int32
	docStmtIdx       int32
	isNamespaceOnly  bool
	hasUnnamedExport bool
	setsDefaultDoc   bool
}

// fileExportSyntax holds pure syntax-only export and re-export facts for one
// immutable SourceFile. It contains zero *ast.SourceFile, *ast.Node, or
// file.Text() slices and no Program-dependent resolution state, so shared
// SourceFiles across ParseCache Programs reuse it safely.
//
// Documentation scanning (fileExportDocs) and default-import text checks
// (defaultImportAvailable) are intentionally kept out of this struct and
// extracted lazily only when their respective rules query them.
type fileExportSyntax struct {
	steps                     []syntaxStep
	imports                   []syntaxImport
	reexports                 []syntaxModuleRef
	isDeclarationFile         bool
	hasAuthoredExternalModule bool
	hasRuntimeDynamicImport   bool
	hasExportEquals           bool
}

func (s *fileExportSyntax) hasExportMapModuleSyntax() bool {
	return s != nil && (s.hasAuthoredExternalModule || s.hasRuntimeDynamicImport)
}

func (s *fileExportSyntax) hasLocalIdentExport() bool {
	for i := range s.steps {
		step := &s.steps[i]
		switch step.kind {
		case syntaxStepLocalDefault:
			if step.local != "" {
				return true
			}
		case syntaxStepNamed:
			if !step.fromModule {
				for _, spec := range step.specs {
					if spec.LocalIdent != "" {
						return true
					}
				}
			}
		}
	}
	return false
}

// fileExportRecord pairs a file's detached syntax summary with Program-scoped
// per-file metadata, syntactic-error status, and per-specifier resolution modes.
// It holds zero *ast.SourceFile, *ast.Node, or file.Text() references.
type fileExportRecord struct {
	syntax                  *fileExportSyntax
	pathKey                 tspath.PathKey
	fileName                string
	rootedFileName          tspath.RootedFilePath
	metadata                ast.SourceFileMetaData
	hasSyntacticDiagnostics bool
	importModes             []core.ResolutionMode
	reexportModes           []core.ResolutionMode
}

func (r *fileExportRecord) reexportMode(idx int32) core.ResolutionMode {
	if r == nil || idx < 0 || int(idx) >= len(r.reexportModes) {
		return core.ResolutionModeNone
	}
	return r.reexportModes[idx]
}

func (r *fileExportRecord) importMode(idx int) core.ResolutionMode {
	if r == nil || idx < 0 || idx >= len(r.importModes) {
		return core.ResolutionModeNone
	}
	return r.importModes[idx]
}

var exportSyntaxKey = ast.NewSourceFileDataKey[*fileExportSyntax]()

type fileExportRecordKind struct{}

func exportSyntaxFor(file *ast.SourceFile) *fileExportSyntax {
	return file.GetOrComputeData(exportSyntaxKey, extractFileExportSyntax)
}

func fileExportRecordFor(sourceProgram *program.Program, pathKey tspath.PathKey) *fileExportRecord {
	if !sourceProgram.IsValid() || pathKey == "" {
		return nil
	}
	rec, ok := program.CachedUniverseFile(sourceProgram, fileExportRecordKind{}, pathKey, extractFileExportRecord)
	if !ok {
		return nil
	}
	return rec
}

func extractFileExportRecord(view program.UniverseFileView) *fileExportRecord {
	file := view.File
	syntax := exportSyntaxFor(file)
	rec := &fileExportRecord{
		syntax:                  syntax,
		pathKey:                 view.PathKey,
		fileName:                file.FileName().AsString(),
		rootedFileName:          file.FileName(),
		metadata:                view.Metadata,
		hasSyntacticDiagnostics: view.HasSyntacticDiagnostics,
	}
	wantImports := len(syntax.imports) > 0
	wantReexports := len(syntax.reexports) > 0
	if file.Statements != nil && (wantImports || wantReexports) {
		if wantImports {
			rec.importModes = make([]core.ResolutionMode, 0, len(syntax.imports))
		}
		if wantReexports {
			rec.reexportModes = make([]core.ResolutionMode, 0, len(syntax.reexports))
		}
		for _, stmt := range file.Statements.Nodes {
			if wantImports {
				if decl, ok := importDeclarationWithClause(stmt); ok {
					rec.importModes = append(rec.importModes, resolutionModeForNode(view.ResolutionMode, decl.ModuleSpecifier))
					continue
				}
			}
			if wantReexports {
				if spec, ok := exportDeclarationReexportSpecifier(stmt); ok {
					rec.reexportModes = append(rec.reexportModes, resolutionModeForNode(view.ResolutionMode, spec))
				}
			}
		}
	}
	return rec
}

func resolutionModeForNode(modeFn func(*ast.StringLiteralLike) core.ResolutionMode, specifier *ast.Node) core.ResolutionMode {
	if modeFn == nil || specifier == nil || !ast.IsStringLiteralLike(specifier) {
		return core.ResolutionModeNone
	}
	return modeFn(specifier)
}

func extractFileExportSyntax(file *ast.SourceFile) *fileExportSyntax {
	hasAuthored := hasAuthoredExternalModule(file)
	// SubtreeFacts walks the full AST lazily on first access; only inspect it
	// when no authored import/export declaration already establishes module syntax.
	hasRuntimeDyn := false
	if !hasAuthored {
		hasRuntimeDyn = hasRuntimeDynamicImport(file)
	}
	syntax := &fileExportSyntax{
		isDeclarationFile:         file.IsDeclarationFile,
		hasAuthoredExternalModule: hasAuthored,
		hasRuntimeDynamicImport:   hasRuntimeDyn,
	}

	importCount := 0
	if file.Statements != nil {
		for stmtIdx, stmt := range file.Statements.Nodes {
			if stmt == nil {
				continue
			}
			if isExportedDeclaration(stmt) {
				if names := exportedDeclarationNames(stmt); len(names) > 0 {
					syntax.steps = append(syntax.steps, syntaxStep{
						kind:        syntaxStepNames,
						names:       names,
						reexportIdx: -1,
						docStmtIdx:  int32(stmtIdx),
					})
				}
				continue
			}

			switch stmt.Kind {
			case ast.KindImportDeclaration:
				if _, ok := importDeclarationWithClause(stmt); ok {
					importCount++
				}
			case ast.KindExportAssignment:
				assignment := stmt.AsExportAssignment()
				if !assignment.IsExportEquals {
					syntax.steps = append(syntax.steps, syntaxStep{
						kind:        syntaxStepLocalDefault,
						local:       referencedIdentifierText(assignment.Expression),
						reexportIdx: -1,
						docStmtIdx:  int32(stmtIdx),
					})
				} else {
					syntax.hasExportEquals = true
					step := extractTypeScriptExportStep(file, int32(stmtIdx), assignment.Expression, true)
					syntax.steps = append(syntax.steps, step)
				}
			case ast.KindNamespaceExportDeclaration:
				step := extractTypeScriptExportStep(file, int32(stmtIdx), stmt.Name(), false)
				syntax.steps = append(syntax.steps, step)
			case ast.KindExportDeclaration:
				syntax.appendExportDeclaration(stmt.AsExportDeclaration())
			}
		}

		// Only collect clause-bearing imports when a local identifier export
		// could reference a namespace import. Most files export declarations
		// directly and never need import specifiers or resolution modes.
		if importCount > 0 && syntax.hasLocalIdentExport() {
			syntax.imports = make([]syntaxImport, 0, importCount)
			for _, stmt := range file.Statements.Nodes {
				if decl, ok := importDeclarationWithClause(stmt); ok {
					syntax.imports = append(syntax.imports, syntaxImport{
						ref:           newSyntaxModuleRef(decl.ModuleSpecifier),
						namespaceName: importNamespaceName(decl),
					})
				}
			}
		}
	}
	syntax.detach()
	return syntax
}

func importDeclarationWithClause(stmt *ast.Node) (*ast.ImportDeclaration, bool) {
	if stmt == nil || stmt.Kind != ast.KindImportDeclaration {
		return nil, false
	}
	decl := stmt.AsImportDeclaration()
	if decl == nil || decl.ImportClause == nil {
		return nil, false
	}
	return decl, true
}

func exportDeclarationReexportSpecifier(stmt *ast.Node) (*ast.Node, bool) {
	if stmt == nil || stmt.Kind != ast.KindExportDeclaration {
		return nil, false
	}
	exportDecl := stmt.AsExportDeclaration()
	if exportDecl == nil || exportDecl.ModuleSpecifier == nil {
		return nil, false
	}
	if exportDecl.ExportClause == nil {
		return exportDecl.ModuleSpecifier, true
	}
	if exportDecl.ExportClause.Kind == ast.KindNamedExports {
		namedExports := exportDecl.ExportClause.AsNamedExports()
		if namedExports != nil && namedExports.Elements != nil {
			return exportDecl.ModuleSpecifier, true
		}
	}
	return nil, false
}

func newSyntaxModuleRef(specifier *ast.Node) syntaxModuleRef {
	if specifier == nil {
		return syntaxModuleRef{}
	}
	ref := syntaxModuleRef{
		attributes: modules.SourceFromSpecifier(specifier).Attributes(),
	}
	if ast.IsStringLiteralLike(specifier) {
		ref.specifier = specifier.Text()
		ref.hasStringLiteral = true
	}
	return ref
}

func extractTypeScriptExportStep(
	file *ast.SourceFile,
	stmtIdx int32,
	expression *ast.Node,
	isExportEquals bool,
) syntaxStep {
	step := syntaxStep{
		kind:           syntaxStepNamespaceExportDecl,
		reexportIdx:    -1,
		docStmtIdx:     stmtIdx,
		setsDefaultDoc: typeScriptExportSetsDefaultDoc(file, expression),
	}
	if isExportEquals {
		step.kind = syntaxStepExportEquals
		if name, ok := exportAssignmentReferencedIdentifier(expression); ok {
			if kind, found := sourceFileExportAssignmentLocalDeclarationKind(file, name); found && kind == exportAssignmentLocalDeclarationModule {
				step.isNamespaceOnly = true
			}
		}
	}
	forEachNamespaceAssignmentMember(file, expression, func(member *ast.Node) bool {
		if memberNames := namespaceAssignmentMemberNames(member); len(memberNames) > 0 {
			step.names = append(step.names, memberNames...)
			return true
		}
		if member.Kind == ast.KindModuleDeclaration && !isSimpleNamespaceDeclaration(member) {
			step.hasUnnamedExport = true
		}
		return true
	})
	return step
}

func (s *fileExportSyntax) appendExportDeclaration(exportDecl *ast.ExportDeclaration) {
	if exportDecl == nil {
		return
	}

	if exportDecl.ExportClause == nil {
		if exportDecl.ModuleSpecifier == nil {
			return
		}
		idx := int32(len(s.reexports))
		s.reexports = append(s.reexports, newSyntaxModuleRef(exportDecl.ModuleSpecifier))
		s.steps = append(s.steps, syntaxStep{
			kind:        syntaxStepStar,
			fromModule:  true,
			reexportIdx: idx,
			docStmtIdx:  -1,
		})
		return
	}

	switch exportDecl.ExportClause.Kind {
	case ast.KindNamedExports:
		namedExports := exportDecl.ExportClause.AsNamedExports()
		if namedExports == nil || namedExports.Elements == nil {
			return
		}
		reexportIdx := int32(-1)
		fromModule := exportDecl.ModuleSpecifier != nil
		if fromModule {
			reexportIdx = int32(len(s.reexports))
			s.reexports = append(s.reexports, newSyntaxModuleRef(exportDecl.ModuleSpecifier))
		}
		step := syntaxStep{
			kind:        syntaxStepNamed,
			fromModule:  fromModule,
			reexportIdx: reexportIdx,
			docStmtIdx:  -1,
		}
		for _, spec := range namedExports.Elements.Nodes {
			if spec == nil || spec.Kind != ast.KindExportSpecifier {
				continue
			}
			specifier := spec.AsExportSpecifier()
			exportedName, ok := moduleExportName(specifier.Name())
			if !ok {
				continue
			}
			sourceName := specifier.PropertyName
			if sourceName == nil {
				sourceName = specifier.Name()
			}
			localName, localOK := moduleExportName(sourceName)
			step.specs = append(step.specs, exportSpec{
				Exported:   exportedName,
				Local:      localName,
				LocalOK:    localOK,
				LocalIdent: referencedIdentifierText(sourceName),
			})
		}
		s.steps = append(s.steps, step)
	case ast.KindNamespaceExport:
		namespaceExport := exportDecl.ExportClause.AsNamespaceExport()
		if namespaceExport == nil || namespaceExport.Name() == nil {
			return
		}
		name, ok := moduleExportName(namespaceExport.Name())
		if !ok {
			return
		}
		s.steps = append(s.steps, syntaxStep{
			kind:        syntaxStepNames,
			names:       []string{name},
			reexportIdx: -1,
			docStmtIdx:  -1,
		})
	}
}

func (s *fileExportSyntax) detach() {
	totalBytes := 0
	for i := range s.imports {
		totalBytes += len(s.imports[i].ref.specifier) + len(s.imports[i].namespaceName) + len(s.imports[i].ref.attributes.Key())*2
	}
	for i := range s.reexports {
		totalBytes += len(s.reexports[i].specifier) + len(s.reexports[i].attributes.Key())*2
	}
	for i := range s.steps {
		step := &s.steps[i]
		for _, name := range step.names {
			if name != defaultExportName {
				totalBytes += len(name)
			}
		}
		if step.local != defaultExportName {
			totalBytes += len(step.local)
		}
		for j := range step.specs {
			if step.specs[j].Exported != defaultExportName {
				totalBytes += len(step.specs[j].Exported)
			}
			if step.specs[j].Local != defaultExportName {
				totalBytes += len(step.specs[j].Local)
			}
			if step.specs[j].LocalIdent != defaultExportName {
				totalBytes += len(step.specs[j].LocalIdent)
			}
		}
	}

	arena := newStringArena(totalBytes)
	for i := range s.imports {
		s.imports[i].ref.specifier = arena.intern(s.imports[i].ref.specifier)
		s.imports[i].ref.attributes = s.imports[i].ref.attributes.Detached(arena.intern)
		s.imports[i].namespaceName = arena.intern(s.imports[i].namespaceName)
	}
	for i := range s.reexports {
		s.reexports[i].specifier = arena.intern(s.reexports[i].specifier)
		s.reexports[i].attributes = s.reexports[i].attributes.Detached(arena.intern)
	}
	for i := range s.steps {
		step := &s.steps[i]
		for j := range step.names {
			step.names[j] = arena.intern(step.names[j])
		}
		step.local = arena.intern(step.local)
		for j := range step.specs {
			step.specs[j].Exported = arena.intern(step.specs[j].Exported)
			step.specs[j].Local = arena.intern(step.specs[j].Local)
			step.specs[j].LocalIdent = arena.intern(step.specs[j].LocalIdent)
		}
	}
}
