package projectfs

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// ProgramSourceLookup resolves a filesystem target to the exact source file in
// one Program. Its canonical source index is built lazily and lives for the
// owning Program generation.
type ProgramSourceLookup struct {
	program             *compiler.Program
	fs                  vfs.FS
	canonicalIndexBuilt bool
	canonicalSources    map[string]*ast.SourceFile
}

// NewProgramSourceLookup creates an exact source lookup for one Program.
func NewProgramSourceLookup(program *compiler.Program, fs vfs.FS) *ProgramSourceLookup {
	return &ProgramSourceLookup{program: program, fs: fs}
}

// UpdateProgramForReusedGraph preserves path identities after a source edit.
// The caller must have received a reused graph from Program.UpdateProgram:
// membership and resolution are unchanged, but source objects may be replaced.
func (lookup *ProgramSourceLookup) UpdateProgramForReusedGraph(program *compiler.Program, fs vfs.FS) {
	lookup.fs = fs
	if lookup.program == program {
		return
	}
	lookup.program = program
	for canonicalID, sourceFile := range lookup.canonicalSources {
		lookup.canonicalSources[canonicalID] = program.GetSourceFileByPath(sourceFile.PathKey())
	}
}

func canonicalSourcePathID(filePath string, fs vfs.FS) string {
	filePath = tspath.NormalizePath(filePath)
	if fs != nil {
		if rooted, ok := tspath.TryRootedPathFromAbsolute(filePath); ok {
			if realPath := fs.Realpath(rooted); realPath != "" {
				filePath = tspath.NormalizePath(realPath.AsString())
			}
		}
	}
	return hostfs.ExactPathID(filePath)
}

// SourceFileForCandidate validates a Program lookup against the target's exact
// canonical identity. This rejects a case-folded lookup that returned a
// different physical file.
func (lookup *ProgramSourceLookup) SourceFileForCandidate(candidate string, canonicalTarget string) *ast.SourceFile {
	if lookup == nil || lookup.program == nil || candidate == "" {
		return nil
	}
	candidate = tspath.NormalizePath(candidate)
	rootedCandidate, ok := tspath.TryRootedFilePathFromAbsolute(candidate)
	if !ok {
		return nil
	}
	sourceFile := lookup.program.GetSourceFile(rootedCandidate)
	if sourceFile == nil {
		return nil
	}
	if hostfs.ExactPathID(sourceFile.FileName().AsString()) == hostfs.ExactPathID(candidate) {
		return sourceFile
	}
	if canonicalTarget == "" {
		return nil
	}
	if canonicalSourcePathID(sourceFile.FileName().AsString(), lookup.fs) == canonicalSourcePathID(canonicalTarget, lookup.fs) {
		return sourceFile
	}
	return nil
}

// CanonicalSourceFile finds a Program source by physical filesystem identity.
// The index is created only after direct candidate lookups miss.
func (lookup *ProgramSourceLookup) CanonicalSourceFile(canonicalPath string) *ast.SourceFile {
	if lookup == nil || lookup.program == nil || lookup.fs == nil || canonicalPath == "" {
		return nil
	}
	return lookup.canonicalSourceFileByID(canonicalSourcePathID(canonicalPath, lookup.fs), nil)
}

func (lookup *ProgramSourceLookup) canonicalSourceFileByID(canonicalID string, indexFS func() vfs.FS) *ast.SourceFile {
	if lookup == nil || lookup.program == nil || lookup.fs == nil || canonicalID == "" {
		return nil
	}
	if !lookup.canonicalIndexBuilt {
		fs := lookup.fs
		if indexFS != nil {
			fs = indexFS()
		}
		lookup.canonicalIndexBuilt = true
		lookup.canonicalSources = make(map[string]*ast.SourceFile)
		for _, sourceFile := range lookup.program.GetSourceFiles() {
			canonicalID := canonicalSourcePathID(sourceFile.FileName().AsString(), fs)
			existing := lookup.canonicalSources[canonicalID]
			if existing == nil || sourceFile.FileName() < existing.FileName() {
				lookup.canonicalSources[canonicalID] = sourceFile
			}
		}
	}
	return lookup.canonicalSources[canonicalID]
}

// SourceFileForTarget resolves a caller-visible path using a canonical target
// identity that was frozen by an earlier discovery/snapshot boundary. It never
// performs another filesystem identity lookup for either spelling, so source
// selection cannot observe a different generation from config selection.
func (lookup *ProgramSourceLookup) SourceFileForTarget(filePath string, canonicalPath string) *ast.SourceFile {
	if lookup == nil || lookup.program == nil || filePath == "" {
		return nil
	}
	filePath = tspath.NormalizePath(filePath)
	if sourceFile := lookup.SourceFileForCandidate(filePath, ""); sourceFile != nil {
		return sourceFile
	}
	if canonicalPath == "" {
		return nil
	}
	canonicalPath = tspath.NormalizePath(canonicalPath)
	canonicalID := hostfs.ExactPathID(canonicalPath)
	if rootedFile, ok := tspath.TryRootedFilePathFromAbsolute(filePath); ok {
		if sourceFile := lookup.program.GetSourceFile(rootedFile); sourceFile != nil &&
			canonicalSourcePathID(sourceFile.FileName().AsString(), lookup.fs) == canonicalID {
			return sourceFile
		}
	}
	if hostfs.ExactPathID(canonicalPath) != hostfs.ExactPathID(filePath) {
		if rootedCanonical, ok := tspath.TryRootedFilePathFromAbsolute(canonicalPath); ok {
			if sourceFile := lookup.program.GetSourceFile(rootedCanonical); sourceFile != nil &&
				canonicalSourcePathID(sourceFile.FileName().AsString(), lookup.fs) == canonicalID {
				return sourceFile
			}
		}
	}
	return lookup.canonicalSourceFileByID(canonicalID, nil)
}

// SourceFileForPath resolves a lexical filesystem path through exact and
// canonical Program source identities. indexFS is called only to build a cold
// canonical source index. Its view must preserve the Program's frozen overlay
// mapping and is not retained; nil uses the lookup's own filesystem.
func (lookup *ProgramSourceLookup) SourceFileForPath(filePath string, indexFS func() vfs.FS) *ast.SourceFile {
	if lookup == nil || lookup.program == nil || filePath == "" {
		return nil
	}
	filePath = tspath.NormalizePath(filePath)
	if sourceFile := lookup.SourceFileForCandidate(filePath, ""); sourceFile != nil {
		return sourceFile
	}

	canonicalPath := filePath
	if lookup.fs != nil {
		if rooted, ok := tspath.TryRootedPathFromAbsolute(filePath); ok {
			if realPath := lookup.fs.Realpath(rooted); realPath != "" {
				canonicalPath = tspath.NormalizePath(realPath.AsString())
			}
		}
	}
	if sourceFile := lookup.SourceFileForCandidate(filePath, canonicalPath); sourceFile != nil {
		return sourceFile
	}
	if hostfs.ExactPathID(canonicalPath) != hostfs.ExactPathID(filePath) {
		if sourceFile := lookup.SourceFileForCandidate(canonicalPath, canonicalPath); sourceFile != nil {
			return sourceFile
		}
	}
	return lookup.canonicalSourceFileByID(canonicalSourcePathID(canonicalPath, lookup.fs), indexFS)
}
