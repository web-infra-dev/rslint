package utils

import (
	"strings"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	rslint_utils "github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

// Deprecation is immutable documentation metadata shared by export-map readers.
type Deprecation struct{ Description string }

// exportDocFacts captures the AST-free documentation outcome of a declaration's
// leading comment block across both supported docstyle formats so any consumer's
// `import/docstyle` ordering (e.g. ["jsdoc","tomdoc"], ["tomdoc","jsdoc"], or
// []) resolves identically without retaining *ast.SourceFile or *ast.Node.
type exportDocFacts struct {
	hasJSDoc  bool
	jsdocDep  *Deprecation
	hasTomDoc bool
	tomdocDep *Deprecation
}

func (f exportDocFacts) hasDeprecation() bool {
	return f.jsdocDep != nil || f.tomdocDep != nil
}

func (f exportDocFacts) resolve(styles []string) *Deprecation {
	if !f.hasDeprecation() {
		return nil
	}
	var dep *Deprecation
	seenJSDoc := false
	seenTomDoc := false
	for _, style := range styles {
		switch style {
		case "jsdoc":
			if seenJSDoc {
				continue
			}
			seenJSDoc = true
			if f.hasJSDoc {
				dep = f.jsdocDep
			}
		case "tomdoc":
			if seenTomDoc {
				continue
			}
			seenTomDoc = true
			if f.hasTomDoc {
				dep = f.tomdocDep
			}
		}
	}
	return dep
}

// exportDocRef identifies an export's defining statement without scanning
// comments or retaining AST nodes. Documentation is extracted lazily per file
// only when a consumer such as import/no-deprecated asks for it.
type exportDocRef struct {
	pathKey   tspath.PathKey
	name      string
	stmtIdx   int32
	isDefault bool
}

type stmtDocEntry struct {
	uniform    exportDocFacts
	members    map[string]exportDocFacts
	defaultDoc exportDocFacts
}

func (e stmtDocEntry) hasDeprecation() bool {
	return e.uniform.hasDeprecation() || e.defaultDoc.hasDeprecation() || len(e.members) > 0
}

// fileExportDocs holds all detached deprecation documentation for one source
// file, extracted lazily via program.CachedUniverseFile only when a rule reads
// ExportMap.Deprecation / ExportMeta.Deprecation / ExportMap.DefaultDeprecation.
// It contains zero *ast.SourceFile, *ast.Node, or file.Text() slices.
type fileExportDocs struct {
	fileName     string
	hasSyntaxErr bool
	moduleDep    *Deprecation
	byStmt       map[int32]stmtDocEntry
}

func (d *fileExportDocs) lookup(ref exportDocRef) exportDocFacts {
	if d == nil || ref.stmtIdx < 0 || len(d.byStmt) == 0 {
		return exportDocFacts{}
	}
	entry, ok := d.byStmt[ref.stmtIdx]
	if !ok {
		return exportDocFacts{}
	}
	if ref.isDefault {
		return entry.defaultDoc
	}
	if entry.uniform.hasDeprecation() {
		return entry.uniform
	}
	return entry.members[ref.name]
}

func (d *fileExportDocs) detach() {
	var seenDeps map[*Deprecation]*Deprecation
	totalBytes := 0
	accountDep := func(dep *Deprecation) {
		if dep == nil {
			return
		}
		if seenDeps == nil {
			seenDeps = make(map[*Deprecation]*Deprecation)
		}
		if _, exists := seenDeps[dep]; exists {
			return
		}
		seenDeps[dep] = nil
		totalBytes += len(dep.Description)
	}
	accountFacts := func(f exportDocFacts) {
		accountDep(f.jsdocDep)
		accountDep(f.tomdocDep)
	}

	accountDep(d.moduleDep)
	for _, entry := range d.byStmt {
		accountFacts(entry.uniform)
		accountFacts(entry.defaultDoc)
		for name, facts := range entry.members {
			if name != defaultExportName {
				totalBytes += len(name)
			}
			accountFacts(facts)
		}
	}
	if totalBytes == 0 && d.moduleDep == nil && len(d.byStmt) == 0 {
		return
	}

	arena := newStringArena(totalBytes)
	detachDep := func(dep *Deprecation) *Deprecation {
		if dep == nil {
			return nil
		}
		if detached := seenDeps[dep]; detached != nil {
			return detached
		}
		detached := &Deprecation{Description: arena.intern(dep.Description)}
		seenDeps[dep] = detached
		return detached
	}
	detachFacts := func(f exportDocFacts) exportDocFacts {
		f.jsdocDep = detachDep(f.jsdocDep)
		f.tomdocDep = detachDep(f.tomdocDep)
		return f
	}

	d.moduleDep = detachDep(d.moduleDep)
	for stmtIdx, entry := range d.byStmt {
		entry.uniform = detachFacts(entry.uniform)
		entry.defaultDoc = detachFacts(entry.defaultDoc)
		if len(entry.members) > 0 {
			detachedMembers := make(map[string]exportDocFacts, len(entry.members))
			for name, facts := range entry.members {
				detachedMembers[arena.intern(name)] = detachFacts(facts)
			}
			entry.members = detachedMembers
		}
		d.byStmt[stmtIdx] = entry
	}
}

type fileExportDocsKind struct{}

func fileExportDocsFor(sourceProgram *program.Program, pathKey tspath.PathKey) *fileExportDocs {
	if !sourceProgram.IsValid() || pathKey == "" {
		return nil
	}
	docs, ok := program.CachedUniverseFile(sourceProgram, fileExportDocsKind{}, pathKey, extractFileExportDocs)
	if !ok {
		return nil
	}
	return docs
}

func extractFileExportDocs(view program.UniverseFileView) *fileExportDocs {
	file := view.File
	docs := &fileExportDocs{
		fileName:     file.FileName().AsString(),
		hasSyntaxErr: view.HasSyntacticDiagnostics,
	}
	if view.HasSyntacticDiagnostics {
		return docs
	}
	docScanner := newExportDocScanner(file)
	if docScanner == nil {
		return docs
	}
	docs.moduleDep = docScanner.moduleDeprecation()
	if file.Statements != nil {
		for stmtIdx, stmt := range file.Statements.Nodes {
			if stmt == nil {
				continue
			}
			var entry stmtDocEntry
			if isExportedDeclaration(stmt) {
				entry = captureExportDeclarationDocEntry(docScanner, stmt)
			} else {
				switch stmt.Kind {
				case ast.KindExportAssignment:
					assignment := stmt.AsExportAssignment()
					if !assignment.IsExportEquals {
						entry.uniform = docScanner.captureFacts(stmt)
					} else {
						entry = captureTypeScriptExportDocEntry(file, docScanner, stmt, assignment.Expression)
					}
				case ast.KindNamespaceExportDeclaration:
					entry = captureTypeScriptExportDocEntry(file, docScanner, stmt, stmt.Name())
				}
			}
			if entry.hasDeprecation() {
				if docs.byStmt == nil {
					docs.byStmt = make(map[int32]stmtDocEntry)
				}
				docs.byStmt[int32(stmtIdx)] = entry
			}
		}
	}
	docs.detach()
	return docs
}

// Deprecation reads a module's first @module block, independently of docstyle.
func (m *ExportMap) Deprecation(ctx rule.RuleContext) *Deprecation {
	if m == nil || m.docPathKey == "" {
		return nil
	}
	docs := fileExportDocsFor(program.FromContext(&ctx), m.docPathKey)
	if docs == nil || docs.moduleDep == nil || !exportDocumentationAvailable(ctx, docs.fileName, docs.hasSyntaxErr) {
		return nil
	}
	return docs.moduleDep
}

// Deprecation reads export documentation using this consumer's import/docstyle.
func (m *ExportMeta) Deprecation(ctx rule.RuleContext) *Deprecation {
	if m == nil || m.doc.pathKey == "" {
		return nil
	}
	docs := fileExportDocsFor(program.FromContext(&ctx), m.doc.pathKey)
	if docs == nil || !exportDocumentationAvailable(ctx, docs.fileName, docs.hasSyntaxErr) {
		return nil
	}
	facts := docs.lookup(m.doc)
	if !facts.hasDeprecation() {
		return nil
	}
	return facts.resolve(SettingsFor(ctx).docStyles)
}

func exportDocumentationAvailable(ctx rule.RuleContext, fileName string, hasSyntaxErr bool) bool {
	return !hasSyntaxErr && SettingsFor(ctx).isExportExtensionAllowed(fileName) && program.FromContext(&ctx).IsValid()
}

// DefaultDeprecation includes documentation on TypeScript export assignments
// whose synthetic default is deliberately excluded from ordinary Names/Size.
func (m *ExportMap) DefaultDeprecation(ctx rule.RuleContext) *Deprecation {
	if m == nil {
		return nil
	}
	if meta := m.Get(defaultExportName); meta != nil {
		return meta.Deprecation(ctx)
	}
	return (&ExportMeta{doc: m.defaultDoc}).Deprecation(ctx)
}

type commentSliceKey struct {
	first, end int
}

// exportDocScanner is a transient per-file comment scanner used only while
// extracting lazy detached fileExportDocs. It is discarded before caching.
type exportDocScanner struct {
	file        *ast.SourceFile
	comments    []*ast.CommentRange
	rangeCache  map[commentSliceKey]exportDocFacts
	hasJSDocDep bool
}

func newExportDocScanner(file *ast.SourceFile) *exportDocScanner {
	text := file.Text()
	hasJSDocDep := strings.Contains(text, "@deprecated")
	hasTomDocDep := strings.Contains(text, "Deprecated:")
	if !hasJSDocDep && !hasTomDocDep {
		return nil
	}
	return &exportDocScanner{
		file:        file,
		comments:    rslint_utils.CollectSourceFileComments(file),
		hasJSDocDep: hasJSDocDep,
	}
}

func (s *exportDocScanner) commentText(c *ast.CommentRange) string {
	text := s.file.Text()[c.Pos():c.End()]
	if c.Kind == ast.KindMultiLineCommentTrivia {
		if len(text) >= 4 && strings.HasSuffix(text, "*/") {
			return text[2 : len(text)-2]
		}
		if len(text) >= 2 {
			return text[2:]
		}
		return ""
	}
	if len(text) >= 2 {
		return text[2:]
	}
	return ""
}

func (s *exportDocScanner) moduleDeprecation() *Deprecation {
	if s == nil || !s.hasJSDocDep {
		return nil
	}
	// Module docs are always JSDoc, regardless of import/docstyle. The first
	// block containing @module wins, even if it has no @deprecated tag.
	for _, c := range s.comments {
		if c.Kind != ast.KindMultiLineCommentTrivia {
			continue
		}
		dep, module := parseExportDoc(s.commentText(c))
		if module {
			return dep
		}
	}
	return nil
}

// Upstream captureDoc stops at the first node with any leading comments, even
// when those comments contain no documentation. This differs from tsgo's JSDoc
// inheritance, and also accepts ordinary block comments and TomDoc line comments.
func (s *exportDocScanner) captureFacts(nodes ...*ast.Node) exportDocFacts {
	if s == nil {
		return exportDocFacts{}
	}
	for _, node := range nodes {
		if node == nil {
			continue
		}
		start := rslint_utils.TrimNodeTextRange(s.file, node).Pos()
		end := sortCommentEnd(s.comments, start)
		first := end
		cursor := start
		for first > 0 {
			c := s.comments[first-1]
			if ecmascript.StringTrim(s.file.Text()[c.End():cursor]) != "" {
				break
			}
			cursor = c.Pos()
			first--
		}
		if first == end {
			continue
		}
		key := commentSliceKey{first: first, end: end}
		if cached, ok := s.rangeCache[key]; ok {
			return cached
		}
		comments := s.comments[first:end]
		var facts exportDocFacts
		for _, c := range comments {
			if c.Kind == ast.KindMultiLineCommentTrivia {
				facts.hasJSDoc = true
				facts.jsdocDep, _ = parseExportDoc(s.commentText(c))
			}
		}
		var lines []string
		for _, c := range comments {
			line := ecmascript.StringTrim(s.commentText(c))
			if line == "" {
				break
			}
			lines = append(lines, line)
		}
		text := strings.Join(lines, " ")
		for _, status := range []string{"Public:", "Internal:", "Deprecated:"} {
			if !strings.HasPrefix(text, status) {
				continue
			}
			description := strings.TrimLeftFunc(text[len(status):], ecmascript.IsWhiteSpaceOrLineTerminator)
			if nl := strings.IndexAny(description, "\r\n\u2028\u2029"); nl >= 0 {
				description = description[:nl]
			}
			if description != "" {
				facts.hasTomDoc = true
				facts.tomdocDep = nil
				if status == "Deprecated:" {
					facts.tomdocDep = &Deprecation{Description: description}
				}
			}
		}
		if s.rangeCache == nil {
			s.rangeCache = make(map[commentSliceKey]exportDocFacts)
		}
		s.rangeCache[key] = facts
		return facts
	}
	return exportDocFacts{}
}

func sortCommentEnd(comments []*ast.CommentRange, pos int) int {
	// Binary search avoids rescanning the file's preceding comments per export.
	lo, hi := 0, len(comments)
	for lo < hi {
		mid := (lo + hi) / 2
		if comments[mid].End() <= pos {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

func captureExportDeclarationDocEntry(docScanner *exportDocScanner, stmt *ast.Node) stmtDocEntry {
	var entry stmtDocEntry
	if stmt.Kind == ast.KindVariableStatement && !ast.HasSyntacticModifier(stmt, ast.ModifierFlagsDefault) {
		declList := stmt.AsVariableStatement().DeclarationList
		if declList == nil || !ast.IsVariableDeclarationList(declList) {
			return entry
		}
		decls := declList.AsVariableDeclarationList().Declarations.Nodes
		if len(decls) == 1 {
			if decl := decls[0]; decl != nil {
				entry.uniform = docScanner.captureFacts(decl, stmt)
			}
			return entry
		}
		for _, decl := range decls {
			if decl == nil {
				continue
			}
			facts := docScanner.captureFacts(decl, stmt)
			rslint_utils.CollectBindingNames(decl.Name(), func(_ *ast.Node, name string) {
				if facts.hasDeprecation() {
					if entry.members == nil {
						entry.members = make(map[string]exportDocFacts)
					}
					entry.members[name] = facts
				} else if entry.members != nil {
					delete(entry.members, name)
				}
			})
		}
		return entry
	}
	entry.uniform = docScanner.captureFacts(stmt)
	return entry
}

func matchesTypeScriptExportDecl(decl *ast.Node, name string) bool {
	if decl == nil || isExportedDeclaration(decl) {
		return false
	}
	switch decl.Kind {
	case ast.KindVariableStatement:
		for _, variable := range decl.AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
			if variable != nil && variable.Name() != nil && variable.Name().Kind == ast.KindIdentifier && variable.Name().Text() == name {
				return true
			}
		}
	case ast.KindClassDeclaration, ast.KindEnumDeclaration, ast.KindTypeAliasDeclaration, ast.KindInterfaceDeclaration:
		return decl.Name() != nil && decl.Name().Text() == name
	case ast.KindModuleDeclaration:
		return decl.Name() != nil && decl.Name().Kind == ast.KindIdentifier && decl.Name().Text() == name
	case ast.KindFunctionDeclaration:
		// Upstream only includes TSDeclareFunction, not runtime functions.
		return decl.Body() == nil && decl.Name() != nil && decl.Name().Text() == name
	}
	return false
}

func typeScriptExportSetsDefaultDoc(file *ast.SourceFile, expression *ast.Node) bool {
	if file == nil || file.Statements == nil {
		return false
	}
	name := referencedIdentifierText(expression)
	found := false
	for _, decl := range file.Statements.Nodes {
		if !matchesTypeScriptExportDecl(decl, name) {
			continue
		}
		found = true
		if decl.Kind != ast.KindModuleDeclaration {
			return true
		}
	}
	return !found
}

func captureTypeScriptExportDocEntry(
	file *ast.SourceFile,
	docScanner *exportDocScanner,
	export *ast.Node,
	expression *ast.Node,
) stmtDocEntry {
	var entry stmtDocEntry
	if docScanner == nil || file.Statements == nil {
		return entry
	}
	name := referencedIdentifierText(expression)
	found := false
	for _, decl := range file.Statements.Nodes {
		if !matchesTypeScriptExportDecl(decl, name) {
			continue
		}
		found = true
		if decl.Kind != ast.KindModuleDeclaration {
			entry.defaultDoc = docScanner.captureFacts(decl)
			continue
		}
		body := decl.AsModuleDeclaration().Body
		if body == nil || body.Kind != ast.KindModuleBlock {
			continue
		}
		for _, member := range body.AsModuleBlock().Statements.Nodes {
			if member == nil {
				continue
			}
			nodes := []*ast.Node{member}
			if member.Kind == ast.KindVariableStatement {
				// Upstream checks the namespace, the VariableDeclaration, then the
				// export statement. The declaration starts at `declare` when present.
				declaration := member.AsVariableStatement().DeclarationList
				if modifiers := member.Modifiers(); modifiers != nil {
					for _, modifier := range modifiers.Nodes {
						if modifier.Kind == ast.KindDeclareKeyword {
							declaration = modifier
							break
						}
					}
				}
				nodes = []*ast.Node{decl, declaration, member}
			}
			facts := docScanner.captureFacts(nodes...)
			for _, memberName := range namespaceAssignmentMemberNames(member) {
				if facts.hasDeprecation() {
					if entry.members == nil {
						entry.members = make(map[string]exportDocFacts)
					}
					entry.members[memberName] = facts
				} else if entry.members != nil {
					delete(entry.members, memberName)
				}
			}
		}
	}
	if !found {
		entry.defaultDoc = docScanner.captureFacts(export)
	}
	return entry
}

// Only the @module and @deprecated tags affect this rule. Use ECMAScript
// whitespace for Doctrine's unwrap and description operations. Unlike Doctrine,
// malformed unrelated type tags do not terminate this metadata extraction.
func parseExportDoc(text string) (*Deprecation, bool) {
	type tag struct {
		title      string
		start, end int
	}
	var tags []tag
	var unwrapped strings.Builder
	for len(text) > 0 {
		line, separator := text, ""
		if end := strings.IndexAny(text, "\r\n\u2028\u2029"); end >= 0 {
			_, size := utf8.DecodeRuneInString(text[end:])
			if text[end] == '\r' && end+1 < len(text) && text[end+1] == '\n' {
				size++
			}
			line, separator, text = text[:end], text[end:end+size], text[end+size:]
		} else {
			text = ""
		}
		line = strings.TrimLeftFunc(line, ecmascript.IsWhiteSpaceOrLineTerminator)
		if strings.HasPrefix(line, "*") {
			line = line[1:]
			if r, size := utf8.DecodeRuneInString(line); size > 0 && ecmascript.IsWhiteSpaceOrLineTerminator(r) {
				line = line[size:]
			}
		}
		content := strings.TrimLeftFunc(line, ecmascript.IsWhiteSpaceOrLineTerminator)
		start := unwrapped.Len() + len(line) - len(content)
		if strings.HasPrefix(content, "@") {
			end := 1
			for end < len(content) && ((content[end] >= 'a' && content[end] <= 'z') || (content[end] >= 'A' && content[end] <= 'Z') || (content[end] >= '0' && content[end] <= '9')) {
				end++
			}
			tags = append(tags, tag{title: content[1:end], start: start, end: start + end})
		}
		unwrapped.WriteString(line)
		unwrapped.WriteString(separator)
	}
	text = unwrapped.String()
	var dep *Deprecation
	module := false
	for i, current := range tags {
		if current.title == "module" {
			module = true
		}
		if current.title != "deprecated" || dep != nil {
			continue
		}
		end := len(text)
		if i+1 < len(tags) {
			end = tags[i+1].start
		}
		description := ecmascript.StringTrim(text[current.end:end])
		if len(description) > 1 && description[0] == '-' {
			r, size := utf8.DecodeRuneInString(description[1:])
			if ecmascript.IsWhiteSpaceOrLineTerminator(r) {
				description = description[1+size:]
			}
		}
		dep = &Deprecation{Description: description}
	}
	return dep, module
}
