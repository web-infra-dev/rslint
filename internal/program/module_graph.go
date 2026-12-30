package program

import (
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

// ModuleReferenceKind and ModuleReferenceKinds use the shared syntax collector.
type ModuleReferenceKind = modules.ReferenceKind
type ModuleReferenceKinds = modules.ReferenceKinds

const (
	ModuleReferenceImport        = modules.ModuleReferenceImport
	ModuleReferenceExport        = modules.ModuleReferenceExport
	ModuleReferenceDynamicImport = modules.ModuleReferenceDynamicImport
	ModuleReferenceRequire       = modules.ModuleReferenceRequire
	ModuleReferenceAMD           = modules.ModuleReferenceAMD
	ESModuleReferences           = modules.ESModuleReferences
	CommonJSReferences           = modules.CommonJSReferences
	AMDReferences                = modules.AMDReferences
	AllModuleReferences          = modules.AllModuleReferences
)

// ModuleReference is one module specifier written in a file, with the file it
// names already resolved.
type ModuleReference struct {
	// Specifier is the string literal holding the module name.
	Specifier *ast.Node
	// Declaration is the syntax the specifier belongs to: the import or
	// export declaration, or the call expression.
	Declaration *ast.Node
	// From is the file the specifier was written in.
	From *ast.SourceFile
	// Target is the file it names, nil when nothing in the Program answers
	// for it. A specifier can resolve to a path the Program never materialized, in
	// which case ResolvedPath is set and Target is not.
	Target *ast.SourceFile
	// ResolvedPath is the path the specifier resolves to, empty when it
	// resolves nowhere.
	ResolvedPath string
	source       modules.Source
	Kind         ModuleReferenceKind
	// TypeOnly reports that the syntax cannot survive into emitted
	// JavaScript: `import type`, `export type *`, and a named import clause
	// whose every specifier is type-only.
	TypeOnly bool
}

// Text is the module name as written.
func (reference ModuleReference) Text() string {
	if reference.Specifier == nil {
		return ""
	}
	return reference.Specifier.Text()
}

// Path is the file the reference names: the runtime's file for it when there
// is one, and otherwise the path it resolved to. Empty when it resolves
// nowhere.
func (reference ModuleReference) Path() string {
	if reference.Target != nil {
		return reference.Target.FileName().AsString()
	}
	return reference.ResolvedPath
}

// Dynamic reports whether the reference is an `import()` call, which defers
// loading rather than requiring the module up front.
func (reference ModuleReference) Dynamic() bool {
	return reference.Kind == ModuleReferenceDynamicImport
}

// Source returns the shared authored request behind this resolved reference.
func (reference ModuleReference) Source() modules.Source {
	return reference.source
}

// ModuleFileIdentity identifies one file in the source universe without
// exposing or retaining its *ast.SourceFile.
type ModuleFileIdentity struct {
	PathKey  tspath.PathKey
	FileName string
}

// ModuleEdge is one resolved module reference detached from AST nodes and
// source text buffers so cross-file dependency graphs never pin SourceFiles.
type ModuleEdge struct {
	TargetPathKey tspath.PathKey
	ResolvedPath  string
	SpecifierText string
	// Line is the 1-based ECMAScript line number of the specifier node.
	Line       int32
	Kind       ModuleReferenceKind
	TypeOnly   bool
	Attributes modules.ImportAttributes
}

// Dynamic reports whether the edge is an `import()` call.
func (edge ModuleEdge) Dynamic() bool {
	return edge.Kind == ModuleReferenceDynamicImport
}

// ModuleGraph answers which modules each file of one Program references and
// what they resolve to. Resolved edges are derived once per immutable Program
// generation however many rules, files, or lint passes ask for them. Their
// syntax-only half follows an exact SourceFile across editor Programs; resolved
// targets always remain local to the Program generation.
//
// It reports what the syntax says and nothing more. Which of these references
// a rule treats as a dependency — whether type-only imports count, whether
// anything under node_modules counts — is the rule's own question.
type ModuleGraph struct {
	program *Program
}

// moduleReferencesCacheKey pairs a file with the syntaxes the caller asked about, which
// is what decides the answer.
type moduleReferencesCacheKey struct {
	file  *ast.SourceFile
	kinds ModuleReferenceKinds
}

type universeFilesCacheKey struct{}

type moduleEdgesCacheKey struct {
	kinds ModuleReferenceKinds
}

// ModuleGraph returns a lightweight view over module references in p. The
// view owns no source state: identity, resolution and cache lifetime all remain
// properties of the Program generation.
func (p *Program) ModuleGraph() ModuleGraph {
	if !p.IsValid() {
		return ModuleGraph{}
	}
	return ModuleGraph{program: p}
}

// Files returns every file of the source set in its stable input order. A
// file's position in this slice is stable for the lifetime of the graph, so
// callers that need a dense numbering can adopt it. The result is read-only.
func (graph ModuleGraph) Files() []*ast.SourceFile {
	if graph.program == nil {
		return nil
	}
	return graph.program.SourceFiles()
}

// UniverseFiles returns the path identity and normalized file name of every
// file in the source universe in stable input order without exposing or
// retaining *ast.SourceFile handles. The result is read-only.
func (graph ModuleGraph) UniverseFiles() []ModuleFileIdentity {
	if graph.program == nil {
		return nil
	}
	if files := graph.program.source.universeFiles(); files != nil {
		return files
	}
	return CachedByUniverse(graph.program, universeFilesCacheKey{}, func() []ModuleFileIdentity {
		files := graph.program.SourceFiles()
		if len(files) == 0 {
			return nil
		}
		identities := make([]ModuleFileIdentity, len(files))
		for i, file := range files {
			if file == nil {
				continue
			}
			identities[i] = ModuleFileIdentity{
				PathKey:  file.PathKey(),
				FileName: file.FileName().AsString(),
			}
		}
		return identities
	})
}

// FileReferences returns the detached module edges written by pathKey in the
// selected syntaxes, in source order. Every string and import attribute is
// detached from the file's AST and source text. The result is read-only.
func (graph ModuleGraph) FileReferences(pathKey tspath.PathKey, kinds ModuleReferenceKinds) []ModuleEdge {
	if graph.program == nil || pathKey == "" || kinds == 0 {
		return nil
	}
	edges, ok := CachedUniverseFile(graph.program, moduleEdgesCacheKey{kinds: kinds}, pathKey, func(view UniverseFileView) []ModuleEdge {
		if kinds&(1<<ModuleReferenceDynamicImport) != 0 && view.File.Flags&ast.NodeFlagsPossiblyContainsDynamicImport != 0 {
			view.EnsureBound()
		}
		return graph.resolveEdges(view, modules.Collect(view.File, kinds))
	})
	if !ok {
		return nil
	}
	return edges
}

// References returns the module references file writes in the selected
// syntaxes, in source order. The result is shared with every other caller and
// must not be modified.
func (graph ModuleGraph) References(file *ast.SourceFile, kinds ModuleReferenceKinds) []ModuleReference {
	if graph.program == nil || !graph.program.OwnsSourceFile(file) || kinds == 0 {
		return nil
	}

	key := moduleReferencesCacheKey{file: file, kinds: kinds}
	return Cached(graph.program, key, func() []ModuleReference {
		return graph.resolveAll(file, modules.Collect(file, kinds))
	})
}

type moduleStringArena struct {
	buf []byte
}

func newModuleStringArena(size int) moduleStringArena {
	if size <= 0 {
		return moduleStringArena{}
	}
	return moduleStringArena{buf: make([]byte, 0, size)}
}

func (a *moduleStringArena) intern(s string) string {
	if s == "" {
		return ""
	}
	if len(a.buf)+len(s) > cap(a.buf) {
		a.buf = make([]byte, 0, max(cap(a.buf)*2, len(s)))
	}
	start := len(a.buf)
	a.buf = append(a.buf, s...)
	return unsafe.String(&a.buf[start], len(s))
}

// ecmaPrefixLineCursor computes 0-based ECMAScript line numbers by scanning
// only up to the furthest queried byte offset in text while queries remain
// monotonic, avoiding full-file line-map scans and allocations when specifiers
// sit near the top of a file.
//
// On the first backward query (pos < c.pos), it switches permanently to the
// file's cached ECMAScript line map so repeated out-of-order references (such
// as nested AMD and CommonJS calls) stay linear rather than rescanning from
// byte 0 quadratically. It matches scanner.GetECMALineOfPosition identically
// for LF, CR, CRLF, U+2028 (LS), and U+2029 (PS), including mid-terminator and
// out-of-bounds positions.
type ecmaPrefixLineCursor struct {
	file         ast.SourceFileLike
	text         string
	lineStarts   []core.TextPos
	pos          int
	line         int
	scannedBytes int
}

func (c *ecmaPrefixLineCursor) lineOfPosition(pos int) int {
	if pos < 0 {
		return -1
	}
	if c.lineStarts != nil {
		return scanner.ComputeLineOfPosition(c.lineStarts, pos)
	}
	text := c.text
	textLen := len(text)
	if pos > textLen {
		pos = textLen
	}
	if pos < c.pos {
		if c.file != nil {
			c.lineStarts = scanner.GetECMALineStarts(c.file)
		} else {
			c.lineStarts = core.ComputeECMALineStarts(text)
		}
		return scanner.ComputeLineOfPosition(c.lineStarts, pos)
	}
	startPos := c.pos
	i := startPos
	line := c.line
	for i < pos {
		switch text[i] {
		case '\n':
			line++
			i++
		case '\r':
			if i+1 < textLen && text[i+1] == '\n' {
				if i+2 > pos {
					c.scannedBytes += i - startPos
					c.pos = i
					c.line = line
					return line
				}
				i += 2
			} else {
				i++
			}
			line++
		case 0xE2:
			if i+2 < textLen && text[i+1] == 0x80 && (text[i+2] == 0xA8 || text[i+2] == 0xA9) {
				if i+3 > pos {
					c.scannedBytes += i - startPos
					c.pos = i
					c.line = line
					return line
				}
				i += 3
				line++
				continue
			}
			i++
		default:
			i++
		}
	}
	c.scannedBytes += i - startPos
	c.pos = i
	c.line = line
	return line
}

func (graph ModuleGraph) resolveEdges(view UniverseFileView, specifiers []modules.Source) []ModuleEdge {
	file := view.File
	count := 0
	for i := range specifiers {
		specifier := ast.SkipParentheses(specifiers[i].Specifier())
		if specifier != nil && ast.IsStringLiteralLike(specifier) {
			count++
		}
	}
	if count == 0 {
		return nil
	}
	edges := make([]ModuleEdge, 0, count)
	lineCursor := ecmaPrefixLineCursor{file: file, text: file.Text()}
	arenaBytes := 0
	for i := range specifiers {
		source := &specifiers[i]
		specifier := ast.SkipParentheses(source.Specifier())
		if specifier == nil || !ast.IsStringLiteralLike(specifier) {
			continue
		}
		specText := specifier.Text()
		target := graph.program.resolveOwnedModuleTarget(file, specText, view.ResolutionMode(specifier))
		resolvedPath := target.ResolvedPath
		if target.TargetFileName != "" {
			resolvedPath = target.TargetFileName
		}
		line := lineCursor.lineOfPosition(specifier.Pos())
		attrs := source.Attributes()
		arenaBytes += len(specText) + len(resolvedPath) + len(attrs.Key())*2
		edges = append(edges, ModuleEdge{
			TargetPathKey: target.TargetPathKey,
			ResolvedPath:  resolvedPath,
			SpecifierText: specText,
			Line:          int32(line + 1),
			Kind:          source.Kind(),
			TypeOnly:      source.TypeOnly(),
			Attributes:    attrs,
		})
	}
	arena := newModuleStringArena(arenaBytes)
	for i := range edges {
		edges[i].SpecifierText = arena.intern(edges[i].SpecifierText)
		edges[i].ResolvedPath = arena.intern(edges[i].ResolvedPath)
		edges[i].Attributes = edges[i].Attributes.Detached(arena.intern)
	}
	return edges
}

// resolveAll turns what a file writes into what it references, which is the
// half of the answer only this Program can give.
func (graph ModuleGraph) resolveAll(file *ast.SourceFile, specifiers []modules.Source) []ModuleReference {
	count := 0
	for i := range specifiers {
		specifier := ast.SkipParentheses(specifiers[i].Specifier())
		if specifier != nil && ast.IsStringLiteralLike(specifier) {
			count++
		}
	}
	if count == 0 {
		return nil
	}
	references := make([]ModuleReference, 0, count)
	for i := range specifiers {
		source := &specifiers[i]
		specifier := ast.SkipParentheses(source.Specifier())
		if specifier == nil || !ast.IsStringLiteralLike(specifier) {
			continue
		}
		resolvedSource := source.WithSpecifier(specifier)
		resolvedPath, target, _ := graph.program.resolveOwnedModuleNameAt(file, specifier.Text(), specifier)
		references = append(references, ModuleReference{
			Specifier:    specifier,
			Declaration:  source.Declaration(),
			From:         file,
			Target:       target,
			ResolvedPath: resolvedPath,
			source:       resolvedSource,
			Kind:         source.Kind(),
			TypeOnly:     source.TypeOnly(),
		})
	}
	return references
}
