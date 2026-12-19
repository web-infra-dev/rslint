package moduleresolver

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

const syntheticPathAliasPrefix = "\x00rslint-path-alias:"

type noSyntheticAliasFallbackFS struct {
	vfs.FS
}

func (f noSyntheticAliasFallbackFS) FileExists(path tspath.RootedFilePath) bool {
	if strings.Contains(path.AsString(), syntheticPathAliasPrefix) {
		return false
	}
	return f.FS.FileExists(path)
}

func (f noSyntheticAliasFallbackFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	if strings.Contains(path.AsString(), syntheticPathAliasPrefix) {
		return false
	}
	return f.FS.DirectoryExists(path)
}

func (f noSyntheticAliasFallbackFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	if strings.Contains(path.AsString(), syntheticPathAliasPrefix) {
		return "", false
	}
	return f.FS.ReadFile(path)
}

func (f noSyntheticAliasFallbackFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	if strings.Contains(path.AsString(), syntheticPathAliasPrefix) {
		return vfs.Entries{}
	}
	return f.FS.GetAccessibleEntries(path)
}

// IsNodeModulesPathCandidate reports whether an expanded paths candidate points
// inside a `/node_modules/` directory sequence where tsgo's shouldResolveSymlink
// dereferences symlinks when resolving non-relative paths aliases.
func IsNodeModulesPathCandidate(candidate string) bool {
	trimmed := candidate
	if len(trimmed) > tspath.GetRootLength(trimmed) {
		trimmed = tspath.RemoveTrailingDirectorySeparator(trimmed)
	}
	rooted, ok := tspath.TryRootedFilePathFromAbsolute(trimmed)
	return ok && (rooted.ContainsLowercaseDirectorySequence("/node_modules/") || strings.HasSuffix(trimmed, "/node_modules"))
}

// ResolveNodeModulesPathCandidate resolves an expanded paths candidate under
// `/node_modules/` through a single wildcard non-relative paths alias (`*`) so
// tsgo's shouldResolveSymlink / loadedPath dereferences symlinked packages
// before evaluating ContentMapperFileMatcher and ProjectReferenceSources
// without triggering tsgo's explicit-extension substitution shortcut or
// mangling literal `*` characters in candidate.
func ResolveNodeModulesPathCandidate(
	fsys vfs.FS,
	currentDirectory string,
	options *core.CompilerOptions,
	contentMappers *module.ContentMapperResolution,
	candidate string,
	containingFile tspath.RootedFilePath,
	mode core.ResolutionMode,
) *module.ResolvedModule {
	var cloned *core.CompilerOptions
	if options != nil {
		cloned = options.Clone()
	} else {
		cloned = &core.CompilerOptions{}
	}
	paths := &collections.OrderedMap[string, []string]{}
	paths.Set(syntheticPathAliasPrefix+"*", []string{"*"})
	cloned.Paths = paths
	cloned.PathsBasePath = ""
	cloned.RootDirs = nil
	cloned.TraceResolution = core.TSFalse
	resolver := module.NewResolver(module.ResolverOptions{
		Host:            &nodeResolutionHost{fs: noSyntheticAliasFallbackFS{FS: fsys}, cwd: rootedDirOrRoot(currentDirectory)},
		CompilerOptions: cloned,
		ContentMappers:  contentMappers,
	})
	resolved, _, _ := resolver.ResolveModuleName(syntheticPathAliasPrefix+candidate, containingFile, mode, nil)
	return resolved
}

// PathAliasResolver probes compiler paths independently of package lookup.
// Its lazy TypeScript resolver belongs to one rule invocation.
type PathAliasResolver struct {
	program    *program.Program
	configPath string
	patterns   *module.ParsedPatterns
	resolver   *module.DefaultResolver
}

func NewPathAliasResolver(p *program.Program) *PathAliasResolver {
	return &PathAliasResolver{program: p}
}

// HasAliasAt reports whether the selected paths pattern resolves a candidate
// name in the original reference's context, including resolution-mode attributes.
// A missing substitution does not suppress ordinary package lookup.
func (r *PathAliasResolver) HasAliasAt(sourceFile *ast.SourceFile, name string, source modules.Source) bool {
	p := r.program
	if !p.OwnsSourceFile(sourceFile) || source.Specifier() == nil || !ast.IsStringLiteralLike(source.Specifier()) {
		return false
	}
	redirect, options, containingPath := p.ResolutionProjectFor(sourceFile)
	if options == nil {
		options = p.Options()
	}
	if options == nil || options.Paths == nil || options.Paths.Size() == 0 {
		return false
	}
	configPath := options.ConfigFilePath.AsString()
	if redirect != nil && redirect.CompilerOptions() != nil {
		if cfg := redirect.ConfigName().AsString(); cfg != "" {
			configPath = cfg
		}
	}
	if r.patterns == nil || r.configPath != configPath {
		r.configPath = configPath
		r.patterns = module.TryParsePatterns(options.Paths)
		r.resolver = nil
	}
	pattern := module.MatchPatternOrExact(r.patterns, name)
	if !pattern.IsValid() {
		return false
	}
	activeFS := p.ResolutionFS()
	if activeFS == nil {
		activeFS = p.FS()
	}
	contentMappers := p.ContentMapperResolutionFor(redirect)
	if r.resolver == nil {
		// Mapped targets must not reapply paths or rootDirs. Only a successful
		// substitution from the selected pattern establishes an alias.
		aliasOptions := options.Clone()
		aliasOptions.Paths = nil
		aliasOptions.RootDirs = nil
		aliasOptions.TraceResolution = core.TSFalse
		r.resolver = module.NewResolver(module.ResolverOptions{
			Host:            &nodeResolutionHost{fs: activeFS, cwd: rootedDirOrRoot(p.CurrentDirectory())},
			CompilerOptions: aliasOptions,
			ContentMappers:  contentMappers,
		})
	}
	fileName := sourceFile.FileName()
	if containingPath != "" {
		if rooted, ok := tspath.TryRootedFilePathFromAbsolute(containingPath); ok {
			fileName = rooted
		}
	}
	if options.PreserveSymlinks != core.TSTrue {
		if realPath := activeFS.Realpath(fileName.AsPath()); realPath != "" {
			fileName = tspath.RootedFilePathFromPath(realPath)
		}
	}
	mode := p.GetModeForUsageLocation(sourceFile, source.Specifier())
	base := options.GetPathsBasePath(rootedDirOrRoot(p.CurrentDirectory()))
	for _, target := range options.Paths.GetOrZero(pattern.Text) {
		candidate := tspath.ResolvePath(base.AsString(), strings.Replace(target, "*", pattern.MatchedText(name), 1))
		var resolved *module.ResolvedModule
		if options.PreserveSymlinks != core.TSTrue && IsNodeModulesPathCandidate(candidate) {
			resolved = ResolveNodeModulesPathCandidate(activeFS, p.CurrentDirectory(), options, contentMappers, candidate, fileName, mode)
		} else {
			resolved, _, _ = r.resolver.ResolveModuleName(candidate, fileName, mode, nil)
		}
		if resolved.IsResolved() {
			return true
		}
	}
	return false
}
