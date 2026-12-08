package utils

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

// wrapWildcardTypeRootsHost wraps host with a stateless UTF-16 directory sorter
// for effective typeRoots when compilerOptions.types includes "*". Sorting and
// deduplicating typeRoot directory listings in JS UTF-16 code-unit order matches
// TypeScript 6.0 across osvfs (UTF-8) and OverlayVFS (map iteration order), and
// remains active across Program.UpdateProgram rebuilds that reuse program.Host().
func wrapWildcardTypeRootsHost(config *tsoptions.ParsedCommandLine, host compiler.CompilerHost) compiler.CompilerHost {
	if config == nil || host == nil {
		return host
	}
	opts := config.CompilerOptions()
	if opts == nil || !opts.UsesWildcardTypes() {
		return host
	}
	origFS := host.FS()
	if origFS == nil {
		return host
	}
	if _, already := host.(*utf16TypeRootHost); already {
		return host
	}
	currDir := host.GetCurrentDirectory()
	typeRoots, _ := opts.GetEffectiveTypeRoots(currDir)
	if len(typeRoots) == 0 {
		return host
	}
	caseSensitive := origFS.UseCaseSensitiveFileNames()
	rootSet := make(map[tspath.Path]bool, len(typeRoots))
	for _, root := range typeRoots {
		norm := tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(root))
		rootSet[tspath.ToPath(norm, currDir, caseSensitive)] = true
	}
	return &utf16TypeRootHost{
		CompilerHost:  host,
		origFS:        origFS,
		currDir:       currDir,
		caseSensitive: caseSensitive,
		rootSet:       rootSet,
		fs: &utf16TypeRootFS{
			FS:            origFS,
			currDir:       currDir,
			caseSensitive: caseSensitive,
			rootSet:       rootSet,
		},
	}
}

type utf16TypeRootHost struct {
	compiler.CompilerHost
	origFS        vfs.FS
	currDir       string
	caseSensitive bool
	rootSet       map[tspath.Path]bool
	fs            *utf16TypeRootFS
}

func (h *utf16TypeRootHost) FS() vfs.FS {
	if cur := h.CompilerHost.FS(); cur != h.origFS {
		if cur == nil {
			return nil
		}
		return &utf16TypeRootFS{
			FS:            cur,
			currDir:       h.currDir,
			caseSensitive: h.caseSensitive,
			rootSet:       h.rootSet,
		}
	}
	return h.fs
}

type utf16TypeRootFS struct {
	vfs.FS
	currDir       string
	caseSensitive bool
	rootSet       map[tspath.Path]bool
}

func (f *utf16TypeRootFS) ReadSourceBOM(path string) (bool, error) {
	return ReadSourceBOM(f.FS, path)
}

func (f *utf16TypeRootFS) GetAccessibleEntries(dir string) vfs.Entries {
	entries := f.FS.GetAccessibleEntries(dir)
	if len(entries.Directories) <= 1 {
		return entries
	}
	norm := tspath.RemoveTrailingDirectorySeparator(tspath.NormalizePath(dir))
	if !f.rootSet[tspath.ToPath(norm, f.currDir, f.caseSensitive)] {
		return entries
	}
	dirs := slices.Clone(entries.Directories)
	slices.SortFunc(dirs, ecmascript.CompareStrings)
	dirs = slices.Compact(dirs)
	return vfs.Entries{
		Files:       entries.Files,
		Directories: dirs,
	}
}
