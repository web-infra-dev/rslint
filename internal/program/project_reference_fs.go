package program

import (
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
	outputDtsToSource map[tspath.PathKey]tspath.RootedFilePath
	dtsDirectories    []tspath.PathKey
	caseSensitivity   tspath.CaseSensitivity
}

type knownDirectoryLink struct {
	real     tspath.RootedDirectoryPath
	realPath tspath.PathKey
}

// projectReferenceDtsFakingVfs mirrors tsgo's projectReferenceDtsFakingVfs so
// filtered secondary TypeScript resolutions preserve declaration-to-source
// redirects for un-emitted referenced composite projects.
type projectReferenceDtsFakingVfs struct {
	vfs.FS
	data                *projectReferenceDtsData
	knownDirectoryLinks collections.SyncMap[tspath.PathKey, knownDirectoryLink]
	// Keyed by exact normalized absolute path so case-insensitive filesystems
	// preserve the caller's requested spelling across import orderings.
	knownFileLinks collections.SyncMap[tspath.RootedFilePath, tspath.RootedFilePath]
}

var _ vfs.FS = (*projectReferenceDtsFakingVfs)(nil)

func (b *compilerBackend) projectReferenceDtsData() *projectReferenceDtsData {
	if b.raw == nil || b.raw.Host() == nil || b.raw.Host().FS() == nil {
		return nil
	}
	if opts := b.raw.Options(); opts != nil && opts.DisableSourceOfProjectReferenceRedirect.IsTrue() {
		return nil
	}
	caseSensitivity := b.raw.Host().FS().CaseSensitivity()
	var outputDtsToSource map[tspath.PathKey]tspath.RootedFilePath
	var dtsDirectories []tspath.PathKey
	var seenDirs map[tspath.PathKey]struct{}
	activeChecked := false
	active := false
	b.raw.RangeResolvedProjectReference(func(_ tspath.PathKey, config *tsoptions.ParsedCommandLine, _ *tsoptions.ParsedCommandLine, _ int) bool {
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
				outputDtsToSource = make(map[tspath.PathKey]tspath.RootedFilePath)
			}
			outputDtsToSource[outputPath] = entry.Source
		}
		if refOpts := config.CompilerOptions(); refOpts != nil {
			declDir := refOpts.DeclarationDir
			if declDir == "" {
				declDir = refOpts.OutDir
			}
			if declDir != "" {
				dirPath := caseSensitivity.PathKey(declDir.AsPath())
				if seenDirs == nil {
					seenDirs = make(map[tspath.PathKey]struct{})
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
		caseSensitivity:   caseSensitivity,
	}
}

func (s *parsedBackend) projectReferenceDtsData() *projectReferenceDtsData { return nil }

func (fs *projectReferenceDtsFakingVfs) toPathKey(path tspath.RootedPath) tspath.PathKey {
	return fs.data.caseSensitivity.PathKey(path)
}

func (fs *projectReferenceDtsFakingVfs) FileExists(path tspath.RootedFilePath) bool {
	if fs.FS.FileExists(path) {
		return true
	}
	if !path.IsDeclarationFile() {
		return false
	}
	return fs.fileOrDirectoryExistsUsingSource(path.AsPath(), true)
}

func (fs *projectReferenceDtsFakingVfs) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	if fs.FS.DirectoryExists(path) {
		fs.handleDirectoryCouldBeSymlink(path)
		return true
	}
	return fs.fileOrDirectoryExistsUsingSource(path.AsPath(), false)
}

func (fs *projectReferenceDtsFakingVfs) Realpath(path tspath.RootedPath) tspath.RootedPath {
	file := tspath.RootedFilePathFromPath(path)
	if result, ok := fs.knownFileLinks.Load(file); ok {
		return result.AsPath()
	}
	filePath := fs.toPathKey(path)
	if file.IsDeclarationFile() && filePath.ContainsLowercaseDirectorySequence("/node_modules/") && !fs.FS.FileExists(file) {
		if fs.fileOrDirectoryExistsUsingSource(path, true) {
			if result, ok := fs.knownFileLinks.Load(file); ok {
				return result.AsPath()
			}
		}
	}
	return fs.FS.Realpath(path)
}

func (fs *projectReferenceDtsFakingVfs) handleDirectoryCouldBeSymlink(directory tspath.RootedDirectoryPath) {
	if tspath.ContainsIgnoredDirectory(directory) {
		return
	}
	directoryPath := fs.toPathKey(directory.AsPath())
	if !directoryPath.ContainsLowercaseDirectorySequence("/node_modules/") {
		return
	}
	if _, ok := fs.knownDirectoryLinks.Load(directoryPath); ok {
		return
	}
	realDirectory := tspath.RootedDirectoryPathFromPath(fs.FS.Realpath(directory.AsPath()))
	if realDirectory == "" || realDirectory == directory {
		return
	}
	realPath := fs.toPathKey(realDirectory.AsPath())
	if realPath == directoryPath {
		return
	}
	fs.knownDirectoryLinks.Store(directoryPath, knownDirectoryLink{
		real:     realDirectory,
		realPath: realPath,
	})
}

func (fs *projectReferenceDtsFakingVfs) fileOrDirectoryExistsUsingSource(fileOrDirectory tspath.RootedPath, isFile bool) bool {
	check := fs.directoryExistsIfProjectReferenceDeclDir
	if isFile {
		check = fs.fileExistsIfProjectReferenceDts
	}
	if result := check(fileOrDirectory); result != core.TSUnknown {
		return result == core.TSTrue
	}

	fileOrDirectoryPath := fs.toPathKey(fileOrDirectory)
	if !fileOrDirectoryPath.ContainsLowercaseDirectorySequence("/node_modules/") {
		return false
	}
	var packageRoot tspath.RootedDirectoryPath
	if isFile {
		packageRoot = module.NodeModulePackageRootForFile(tspath.RootedFilePathFromPath(fileOrDirectory))
	} else {
		packageRoot = module.NodeModulePackageRootForDirectory(tspath.RootedDirectoryPathFromPath(fileOrDirectory))
	}
	if packageRoot != "" {
		fs.handleDirectoryCouldBeSymlink(packageRoot)
	}
	if fs.knownDirectoryLinks.Size() == 0 {
		return false
	}
	fileKey := tspath.RootedFilePathFromPath(fileOrDirectory)
	if isFile {
		if _, ok := fs.knownFileLinks.Load(fileKey); ok {
			return true
		}
	}

	var exists bool
	fs.knownDirectoryLinks.Range(func(directoryPath tspath.PathKey, link knownDirectoryLink) bool {
		if directoryPath == fileOrDirectoryPath || !directoryPath.ContainsPath(fileOrDirectoryPath) {
			return true
		}
		dirPrefix := tspath.EnsureTrailingDirectorySeparator(directoryPath.AsString())
		relative, ok := fs.data.caseSensitivity.TrimPrefix(fileOrDirectory.AsString(), dirPrefix)
		if !ok {
			return true
		}
		realTarget := tspath.ToRootedPath(relative, link.real)
		if exists = check(realTarget).IsTrue(); exists {
			if isFile {
				fs.knownFileLinks.Store(fileKey, tspath.RootedFilePathFromPath(realTarget))
			}
			return false
		}
		return true
	})
	return exists
}

func (fs *projectReferenceDtsFakingVfs) fileExistsIfProjectReferenceDts(file tspath.RootedPath) core.Tristate {
	if source, ok := fs.data.outputDtsToSource[fs.toPathKey(file)]; ok {
		if fs.FS.FileExists(source) {
			return core.TSTrue
		}
		return core.TSFalse
	}
	return core.TSUnknown
}

func (fs *projectReferenceDtsFakingVfs) directoryExistsIfProjectReferenceDeclDir(dir tspath.RootedPath) core.Tristate {
	dirPath := fs.toPathKey(dir)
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
	p.noteExternalFSRead()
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
