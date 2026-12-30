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

// NewPathAliasCandidateResolver constructs a reusable module.DefaultResolver
// configured with a single wildcard non-relative paths alias (`*`) backed by
// noSyntheticAliasFallbackFS. Resolving `syntheticPathAliasPrefix + candidate`
// runs tsgo's exact paths loader without falling through to node_modules or
// typeRoots, while preserving non-relative `shouldResolveSymlink` / `loadedPath`
// behavior for any target landing under `/node_modules/` (directly or via
// package.json main/types/typesVersions), avoiding tsgo's explicit-extension
// substitution shortcut, and preserving literal `*` characters in candidate.
func NewPathAliasCandidateResolver(
	fsys vfs.FS,
	currentDirectory string,
	options *core.CompilerOptions,
	contentMappers *module.ContentMapperResolution,
) *module.DefaultResolver {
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
	return module.NewResolver(module.ResolverOptions{
		Host:            &nodeResolutionHost{fs: noSyntheticAliasFallbackFS{FS: fsys}, cwd: rootedDirOrRoot(currentDirectory)},
		CompilerOptions: cloned,
		ContentMappers:  contentMappers,
	})
}

// ResolvePathAliasCandidate resolves an already-expanded paths candidate using
// a resolver created by NewPathAliasCandidateResolver.
func ResolvePathAliasCandidate(
	resolver *module.DefaultResolver,
	candidate string,
	containingFile tspath.RootedFilePath,
	mode core.ResolutionMode,
) *module.ResolvedModule {
	resolved, _, _ := resolver.ResolveModuleName(syntheticPathAliasPrefix+candidate, containingFile, mode, nil)
	return resolved
}

type parsedPathAliasPatternsKey struct{ configPath string }
type pathAliasCandidateResolverKey struct{ configPath string }

// PathAliasResolver probes compiler paths independently of package lookup.
type PathAliasResolver struct {
	program *program.Program
}

func NewPathAliasResolver(p *program.Program) *PathAliasResolver {
	return &PathAliasResolver{program: p}
}

// HasAliasAt reports whether the selected paths pattern resolves a candidate
// name in the original reference's context, including resolution-mode attributes.
// A missing substitution does not suppress ordinary package lookup.
func (r *PathAliasResolver) HasAliasAt(sourceFile *ast.SourceFile, name string, source modules.Source) bool {
	if r == nil {
		return false
	}
	return HasPathAliasAt(r.program, sourceFile, name, source)
}

// HasPathAliasAt reports whether the selected paths pattern resolves a candidate
// name in the original reference's context, reusing program-cached parsed
// patterns and path-alias candidate resolvers across files.
func HasPathAliasAt(p *program.Program, sourceFile *ast.SourceFile, name string, source modules.Source) bool {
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
	patterns := program.Cached(p, parsedPathAliasPatternsKey{configPath: configPath}, func() *module.ParsedPatterns {
		return module.TryParsePatterns(options.Paths)
	})
	pattern := module.MatchPatternOrExact(patterns, name)
	if !pattern.IsValid() {
		return false
	}
	activeFS := p.ResolutionFS()
	if activeFS == nil {
		activeFS = p.FS()
	}
	resolver := program.Cached(p, pathAliasCandidateResolverKey{configPath: configPath}, func() *module.DefaultResolver {
		// Mapped targets must not reapply user paths or rootDirs. Using the
		// wildcard synthetic alias keeps r.name non-relative so tsgo's
		// shouldResolveSymlink / loadedPath matches tsc even when a target
		// directory's package.json redirects into symlinked node_modules.
		return NewPathAliasCandidateResolver(activeFS, p.CurrentDirectory(), options, p.ContentMapperResolutionFor(redirect))
	})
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
		if resolved := ResolvePathAliasCandidate(resolver, candidate, fileName, mode); resolved.IsResolved() {
			return true
		}
	}
	return false
}
