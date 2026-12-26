// Package packagejson reads package metadata through an immutable Program.
// Dependency, publication and runtime-version policies belong to its callers.
package packagejson

import (
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/program"
)

// Package is an immutable JSON object from one Program generation.
type Package struct {
	directory string
	text      string
	data      map[string]any
}

type packageEntryKey string

type packageEntry struct {
	directory string
	text      string
	ok        bool

	decodeOnce sync.Once
	decoded    atomic.Bool
	pkg        *Package
}

func readEntry(p *program.Program, directory string) *packageEntry {
	if p.FS() == nil {
		return nil
	}
	directory = strings.Clone(tspath.ResolvePath(p.CurrentDirectory(), directory))
	return program.CachedByUniverse(p, packageEntryKey(directory), func() *packageEntry {
		pkgPath, ok := tspath.TryRootedFilePathFromAbsolute(tspath.ResolvePath(directory, "package.json"))
		if !ok {
			return &packageEntry{directory: directory}
		}
		text, ok := p.FS().ReadFile(pkgPath)
		return &packageEntry{directory: directory, text: text, ok: ok}
	})
}

func (e *packageEntry) decode() *Package {
	e.decodeOnce.Do(func() {
		if e.ok {
			var data map[string]any
			if json.Unmarshal([]byte(e.text), &data) == nil && data != nil {
				e.pkg = &Package{directory: e.directory, text: e.text, data: data}
			}
		}
		e.decoded.Store(true)
	})
	return e.pkg
}

// ReadText reads raw package.json text in directory without decoding its JSON
// fields. Missing files are cached as ok=false for the Program generation.
func ReadText(p *program.Program, directory string) (string, bool) {
	entry := readEntry(p, directory)
	if entry == nil {
		return "", false
	}
	return entry.text, entry.ok
}

// ReadOrText returns an already-decoded Package when Read has previously
// decoded directory in this Program (decoded=true; pkg is nil for missing or
// invalid manifests). Otherwise decoded is false and text/ok carry the cached
// raw file contents without decoding JSON fields.
func ReadOrText(p *program.Program, directory string) (pkg *Package, decoded bool, text string, ok bool) {
	entry := readEntry(p, directory)
	if entry == nil {
		return nil, false, "", false
	}
	if entry.decoded.Load() {
		return entry.pkg, true, entry.text, entry.ok
	}
	return nil, false, entry.text, entry.ok
}

// Read reads package.json in directory. Missing files, malformed JSON and
// non-object roots return nil. The result, including failures, is cached.
func Read(p *program.Program, directory string) *Package {
	entry := readEntry(p, directory)
	if entry == nil {
		return nil
	}
	return entry.decode()
}

// FindNearest reads the closest package.json to a source file. An invalid
// nearest file returns nil; it does not change which package owns the source.
func FindNearest(p *program.Program, fileName string) *Package {
	return findNearest(p, fileName, false)
}

// FindNearestValid skips invalid package objects and continues to parent
// packages. This is the lookup policy used by eslint-plugin-n.
func FindNearestValid(p *program.Program, fileName string) *Package {
	return findNearest(p, fileName, true)
}

func findNearest(p *program.Program, fileName string, skipInvalid bool) *Package {
	if p.FS() == nil {
		return nil
	}
	fileName = tspath.ResolvePath(p.CurrentDirectory(), fileName)
	for directory := tspath.GetDirectoryPath(fileName); directory != ""; {
		directory = p.NearestPackageJSONDirectory(directory)
		if directory == "" {
			return nil
		}
		pkg := Read(p, directory)
		if pkg != nil || !skipInvalid {
			return pkg
		}
		parent := tspath.GetDirectoryPath(directory)
		if parent == directory {
			return nil
		}
		directory = parent
	}
	return nil
}

// Directory returns the normalized directory containing package.json.
func (pkg *Package) Directory() string { return pkg.directory }

// Text returns the original JSON for consumers that decode their own schema.
func (pkg *Package) Text() string { return pkg.text }

// Field reads a property path. Missing properties and non-object parents
// return nil. Returned objects and arrays are shared and must not be modified.
func (pkg *Package) Field(names ...string) any {
	var value any = pkg.data
	for _, name := range names {
		object, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		value = object[name]
	}
	return value
}
