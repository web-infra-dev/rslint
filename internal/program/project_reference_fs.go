package program

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
)

type resolutionFSKey struct{}

// projectReferenceDtsData snapshots the immutable project-reference output
// declaration map in memory without performing filesystem I/O or retaining
// *compiler.Program.
type projectReferenceDtsData struct {
	outputDtsToSource map[tspath.Path]string
	dtsDirectories    []tspath.Path
	currentDirectory  string
	caseSensitive     bool
}

type knownDirectoryLink struct {
	real     string
	realPath tspath.Path
}

// projectReferenceDtsFakingVfs mirrors tsgo's projectReferenceDtsFakingVfs so
// filtered secondary TypeScript resolutions preserve declaration-to-source
// redirects for un-emitted referenced composite projects.
type projectReferenceDtsFakingVfs struct {
	vfs.FS
	data                *projectReferenceDtsData
	knownDirectoryLinks collections.SyncMap[tspath.Path, knownDirectoryLink]
	// Keyed by exact normalized absolute path so case-insensitive filesystems
	// preserve the caller's requested spelling across import orderings.
	knownFileLinks collections.SyncMap[string, string]
}

var _ vfs.FS = (*projectReferenceDtsFakingVfs)(nil)

func (b *compilerBackend) projectReferenceDtsData() *projectReferenceDtsData {
	if b.raw == nil || b.raw.Host() == nil || b.raw.Host().FS() == nil {
		return nil
	}
	if opts := b.raw.Options(); opts != nil && opts.DisableSourceOfProjectReferenceRedirect.IsTrue() {
		return nil
	}
	cwd := b.raw.Host().GetCurrentDirectory()
	caseSensitive := b.raw.Host().FS().UseCaseSensitiveFileNames()
	var outputDtsToSource map[tspath.Path]string
	var dtsDirectories []tspath.Path
	var seenDirs map[tspath.Path]struct{}
	activeChecked := false
	active := false
	b.raw.RangeResolvedProjectReference(func(_ tspath.Path, config *tsoptions.ParsedCommandLine, _ *tsoptions.ParsedCommandLine, _ int) bool {
		if config == nil {
			return true
		}
		if !activeChecked {
			for sourcePath := range config.SourceToProjectReference() {
				activeChecked = true
				active = b.raw.IsSourceFromProjectReference(sourcePath)
				break
			}
			if activeChecked && !active {
				return false
			}
		}
		for outputPath, entry := range config.OutputDtsToProjectReference() {
			if entry == nil || entry.Source == "" {
				continue
			}
			if outputDtsToSource == nil {
				outputDtsToSource = make(map[tspath.Path]string)
			}
			outputDtsToSource[outputPath] = entry.Source
		}
		if refOpts := config.CompilerOptions(); refOpts != nil {
			declDir := refOpts.DeclarationDir
			if declDir == "" {
				declDir = refOpts.OutDir
			}
			if declDir != "" {
				dirPath := tspath.ToPath(declDir, cwd, caseSensitive)
				if seenDirs == nil {
					seenDirs = make(map[tspath.Path]struct{})
				}
				if _, ok := seenDirs[dirPath]; !ok {
					seenDirs[dirPath] = struct{}{}
					dtsDirectories = append(dtsDirectories, dirPath)
				}
			}
		}
		return true
	})
	if !active || len(outputDtsToSource) == 0 {
		return nil
	}
	return &projectReferenceDtsData{
		outputDtsToSource: outputDtsToSource,
		dtsDirectories:    dtsDirectories,
		currentDirectory:  cwd,
		caseSensitive:     caseSensitive,
	}
}

func (s *parsedBackend) projectReferenceDtsData() *projectReferenceDtsData { return nil }

func (fs *projectReferenceDtsFakingVfs) toPath(path string) tspath.Path {
	return tspath.ToPath(path, fs.data.currentDirectory, fs.data.caseSensitive)
}

func (fs *projectReferenceDtsFakingVfs) FileExists(path string) bool {
	if fs.FS.FileExists(path) {
		return true
	}
	if !tspath.IsDeclarationFileName(path) {
		return false
	}
	return fs.fileOrDirectoryExistsUsingSource(path, true)
}

func (fs *projectReferenceDtsFakingVfs) DirectoryExists(path string) bool {
	if fs.FS.DirectoryExists(path) {
		fs.handleDirectoryCouldBeSymlink(path)
		return true
	}
	return fs.fileOrDirectoryExistsUsingSource(path, false)
}

func (fs *projectReferenceDtsFakingVfs) Realpath(path string) string {
	absolutePath := tspath.GetNormalizedAbsolutePath(path, fs.data.currentDirectory)
	if result, ok := fs.knownFileLinks.Load(absolutePath); ok {
		return result
	}
	filePath := fs.toPath(path)
	if tspath.IsDeclarationFileName(path) && strings.Contains(string(filePath), "/node_modules/") && !fs.FS.FileExists(path) {
		if fs.fileOrDirectoryExistsUsingSource(path, true) {
			if result, ok := fs.knownFileLinks.Load(absolutePath); ok {
				return result
			}
		}
	}
	return fs.FS.Realpath(path)
}

func (fs *projectReferenceDtsFakingVfs) handleDirectoryCouldBeSymlink(directory string) {
	if tspath.ContainsIgnoredPath(directory) {
		return
	}
	rawPath := fs.toPath(directory)
	if !strings.Contains(string(rawPath), "/node_modules/") {
		return
	}
	directoryPath := tspath.Path(tspath.EnsureTrailingDirectorySeparator(string(rawPath)))
	if _, ok := fs.knownDirectoryLinks.Load(directoryPath); ok {
		return
	}
	realDirectory := fs.FS.Realpath(directory)
	if realDirectory == "" || realDirectory == directory {
		return
	}
	realPath := tspath.Path(tspath.EnsureTrailingDirectorySeparator(string(fs.toPath(realDirectory))))
	if realPath == directoryPath {
		return
	}
	fs.knownDirectoryLinks.Store(directoryPath, knownDirectoryLink{
		real:     tspath.EnsureTrailingDirectorySeparator(realDirectory),
		realPath: realPath,
	})
}

func (fs *projectReferenceDtsFakingVfs) fileOrDirectoryExistsUsingSource(fileOrDirectory string, isFile bool) bool {
	check := fs.directoryExistsIfProjectReferenceDeclDir
	if isFile {
		check = fs.fileExistsIfProjectReferenceDts
	}
	if result := check(fileOrDirectory); result != core.TSUnknown {
		return result == core.TSTrue
	}

	fileOrDirectoryPath := fs.toPath(fileOrDirectory)
	if !strings.Contains(string(fileOrDirectoryPath), "/node_modules/") {
		return false
	}
	if packageRoot := module.ParseNodeModuleFromPath(fileOrDirectory, true /*isFolder*/); packageRoot != "" {
		fs.handleDirectoryCouldBeSymlink(packageRoot)
	}
	if fs.knownDirectoryLinks.Size() == 0 {
		return false
	}
	absolutePath := tspath.GetNormalizedAbsolutePath(fileOrDirectory, fs.data.currentDirectory)
	if isFile {
		if _, ok := fs.knownFileLinks.Load(absolutePath); ok {
			return true
		}
	}

	var exists bool
	fs.knownDirectoryLinks.Range(func(directoryPath tspath.Path, link knownDirectoryLink) bool {
		relative, hasPrefix := strings.CutPrefix(string(fileOrDirectoryPath), string(directoryPath))
		if !hasPrefix {
			return true
		}
		if exists = check(string(link.realPath) + relative).IsTrue(); exists {
			if isFile {
				tail := relative
				if len(absolutePath) >= len(directoryPath) {
					tail = absolutePath[len(directoryPath):]
				}
				fs.knownFileLinks.Store(absolutePath, link.real+tail)
			}
			return false
		}
		return true
	})
	return exists
}

func (fs *projectReferenceDtsFakingVfs) fileExistsIfProjectReferenceDts(file string) core.Tristate {
	if source, ok := fs.data.outputDtsToSource[fs.toPath(file)]; ok {
		if fs.FS.FileExists(source) {
			return core.TSTrue
		}
		return core.TSFalse
	}
	return core.TSUnknown
}

func (fs *projectReferenceDtsFakingVfs) directoryExistsIfProjectReferenceDeclDir(dir string) core.Tristate {
	dirPath := fs.toPath(dir)
	for _, declDirPath := range fs.data.dtsDirectories {
		if dirPath.ContainsPath(declDirPath) || declDirPath.ContainsPath(dirPath) {
			return core.TSTrue
		}
	}
	return core.TSUnknown
}

// ResolutionFS returns a cached filesystem view preserving TypeScript's
// project-reference declaration-to-source redirection when active. When no
// project-reference declaration redirects apply, it returns p.FS() unchanged.
func (p *Program) ResolutionFS() vfs.FS {
	if !p.IsValid() {
		return nil
	}
	baseFS := p.source.fileSystem()
	if baseFS == nil {
		return nil
	}
	return Cached(p, resolutionFSKey{}, func() vfs.FS {
		data := p.source.projectReferenceDtsData()
		if data == nil {
			return baseFS
		}
		return cachedvfs.From(&projectReferenceDtsFakingVfs{
			FS:   baseFS,
			data: data,
		})
	})
}
