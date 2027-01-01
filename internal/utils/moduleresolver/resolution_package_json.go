package moduleresolver

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/tailscale/hujson"
	"github.com/web-infra-dev/rslint/internal/program"
)

// Only these options affect the JSON handed to tsgo. MainFields has three
// modes: retain main, remove main, or install the lazy main-field target.
// The actual field selection still belongs to the request's resolver.
type packageJSONKey struct {
	path, conditions            string
	ignoreExports, nodeExports  bool
	mainFields, mainFieldTarget bool
}

// packageJSON is immutable and owns no Program or filesystem. Its imports tree
// and exact keys are read-only metadata for replaying each request's bookkeeping.
type packageJSON struct {
	text                string
	invalid             bool
	name                string
	hasName, hasExports bool
	imports             *hujson.Object
	exportsKeys         map[string]bool
}

type packageJSONCacheKey struct{}

type packageJSONCacheEntry struct {
	once sync.Once
	done atomic.Bool
	pkg  atomic.Pointer[packageJSON]
}

type packageJSONCache struct {
	entries sync.Map // packageJSONKey -> *packageJSONCacheEntry
}

func packageJSONCacheFor(p *program.Program) *packageJSONCache {
	if !p.IsValid() {
		return nil
	}
	return program.CachedByFS(p, packageJSONCacheKey{}, func() *packageJSONCache {
		return &packageJSONCache{}
	})
}

func encodeConditionsKey(conditions []string) string {
	if conditions == nil {
		return "null"
	}
	if len(conditions) == 0 {
		return "[]"
	}
	totalLen := 2 + len(conditions) - 1
	for _, cond := range conditions {
		totalLen += len(cond) + 2
		for i := range len(cond) {
			b := cond[i]
			if b < 0x20 || b >= 0x7f || b == '"' || b == '\\' || b == '<' || b == '>' || b == '&' {
				encoded, _ := json.Marshal(conditions) //nolint:errchkjson // A string slice always has a JSON encoding.
				return string(encoded)
			}
		}
	}
	var buf strings.Builder
	buf.Grow(totalLen)
	buf.WriteByte('[')
	for i, cond := range conditions {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteByte('"')
		buf.WriteString(cond)
		buf.WriteByte('"')
	}
	buf.WriteByte(']')
	return buf.String()
}

func (f *nodeResolutionFS) packageJSONCacheKey(physical string) packageJSONKey {
	return packageJSONKey{
		path: physical, conditions: f.conditionsKey,
		ignoreExports: f.options.IgnoreExports, nodeExports: f.options.NodeExports,
		mainFields: f.options.MainFields != nil, mainFieldTarget: len(f.options.MainFields) != 0,
	}
}

func (f *nodeResolutionFS) hasCachedPackageJSON(physical string) bool {
	if f.packageCache == nil {
		return false
	}
	cached, ok := f.packageCache.entries.Load(f.packageJSONCacheKey(physical))
	if !ok {
		return false
	}
	entry, ok := cached.(*packageJSONCacheEntry)
	return ok && entry.pkg.Load() != nil
}

func (f *nodeResolutionFS) loadCachedPackageJSON(physical string) (*packageJSON, bool) {
	key := f.packageJSONCacheKey(physical)
	for {
		if cached, ok := f.packageCache.entries.Load(key); ok {
			if entry, ok := cached.(*packageJSONCacheEntry); ok {
				if pkg := entry.pkg.Load(); pkg != nil {
					return pkg, true
				}
			}
		}
		actual, _ := f.packageCache.entries.LoadOrStore(key, &packageJSONCacheEntry{})
		entry, _ := actual.(*packageJSONCacheEntry)
		entry.once.Do(func() {
			completed := false
			defer func() {
				if !completed {
					f.packageCache.entries.CompareAndDelete(key, entry)
				}
			}()
			text, ok := f.baseReadFile(physical)
			if !ok {
				f.packageCache.entries.CompareAndDelete(key, entry)
				completed = true
				entry.done.Store(true)
				return
			}
			entry.pkg.Store(transformPackageJSON(text, f.options))
			completed = true
			entry.done.Store(true)
		})
		if !entry.done.Load() {
			// Winning initializer panicked and removed entry; retry cleanly.
			continue
		}
		pkg := entry.pkg.Load()
		if pkg == nil {
			f.packageCache.entries.CompareAndDelete(key, entry)
			return nil, false
		}
		return pkg, true
	}
}

func (f *nodeResolutionFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	name := path.AsString()
	physical := f.physical(name)
	if !strings.HasSuffix(name, "/package.json") {
		return f.baseReadFile(physical)
	}
	if f.options.NodeMain && f.resolver.mainTarget {
		// Node's LOAD_AS_DIRECTORY tries a main target as a file, then uses
		// LOAD_INDEX. Nested package metadata does not participate, even when
		// it is malformed. Hide it from tsgo without reading or caching it.
		return "{}", f.baseFileExists(physical)
	}
	if f.options.NoSelfReference &&
		tspath.ComparePaths(physical, tspath.CombinePaths(f.base, "package.json"), f.CaseSensitivity()) == 0 {
		return "{}", f.baseFileExists(physical)
	}
	// Keep the exact underlying read path: realpath or case folding could
	// merge distinct overlay entries. Failed reads remain uncached.
	var pkg *packageJSON
	if f.packageCache != nil {
		var ok bool
		pkg, ok = f.loadCachedPackageJSON(physical)
		if !ok {
			return "", false
		}
	} else {
		text, ok := f.baseReadFile(physical)
		if !ok {
			return "", false
		}
		pkg = transformPackageJSON(text, f.options)
	}
	if pkg.invalid {
		f.unresolved = true
		f.failure = Result{Error: "Invalid package.json at " + physical, terminal: true}
		return "", false
	}
	if pkg.imports != nil && f.importsFile == "" && strings.HasPrefix(f.request, "#") {
		f.recordImports(pkg.imports, physical)
	}
	request := f.request
	if f.importsTarget != "" {
		request = f.importsTarget
	}
	packageName, _ := module.ParsePackageName(request)
	selfReference := pkg.hasName && pkg.name == packageName
	if pkg.hasExports && (selfReference || strings.HasSuffix(name, "/"+packageName+"/package.json")) {
		f.exportsFile, f.exportsKeys = physical, pkg.exportsKeys
	}
	return pkg.text, true
}

// Transform once per path and options in a Program generation. Matching an
// imports request and recording its exports owner happen only in ReadFile.
func transformPackageJSON(text string, options Options) *packageJSON {
	if !json.Valid([]byte(text)) {
		return &packageJSON{invalid: true}
	}
	value, err := hujson.Parse([]byte(text))
	if err != nil {
		return &packageJSON{text: text}
	}
	result := &packageJSON{}
	if object, ok := value.Value.(*hujson.Object); ok {
		// Record package name before allowlist filtering so ReadFile can still
		// identify self-references even when name is omitted from the JSON
		// handed to tsgo.
		if name := value.Find("/name"); name != nil {
			if literal, ok := name.Value.(hujson.Literal); ok && literal.Kind() == '"' {
				result.name, result.hasName = literal.String(), true
			}
		}
		// Under NoDtsResolution: TSTrue, tsgo only reads exports, imports,
		// main, type, and (only when exports is active) name. Keeping a strict
		// allowlist strips dependencies, devDependencies, peerDependencies,
		// version, scripts, typesVersions, and other unrelated fields, avoiding
		// serialization/re-parsing overhead and tsgo's unused peerDependencies
		// lookup pass.
		object.Members = slices.DeleteFunc(object.Members, func(member hujson.ObjectMember) bool {
			switch nodePackageMemberName(member) {
			case "exports", "imports":
				return options.IgnoreExports
			case "main":
				return options.MainFields != nil
			case "type", "name":
				return false
			default:
				return true
			}
		})
		if imports := value.Find("/imports"); imports != nil {
			filterNodeConditions(imports, options.Conditions)
			markNodeImportTargets(imports, options)
			result.imports, _ = imports.Value.(*hujson.Object)
		}
		for i := range object.Members {
			member := &object.Members[i]
			key := nodePackageMemberName(*member)
			if key == "main" || key == "exports" {
				if key == "exports" {
					if literal, ok := member.Value.Value.(hujson.Literal); ok && (string(literal) == "null" || string(literal) == "false" || string(literal) == `""`) {
						continue
					}
					result.hasExports = true
					result.exportsKeys = nodeExactKeys(member.Value)
					filterNodeConditions(&member.Value, options.Conditions)
					if !prepareNodeExports(&member.Value, options) {
						// A blocked selection must retain an exports map: a bare
						// null field permits tsgo's legacy main/index fallback.
						member.Value.Value = &hujson.Object{Members: []hujson.ObjectMember{{
							Name: hujson.Value{Value: hujson.String(".")}, Value: hujson.Value{Value: hujson.Literal("null")},
						}}}
					}
				}
				suffix := nodeTargetSuffix
				if key == "exports" {
					suffix = nodeExportSuffix
				}
				markNodeTargets(&member.Value, suffix)
			}
		}
		if !result.hasExports {
			object.Members = slices.DeleteFunc(object.Members, func(member hujson.ObjectMember) bool {
				return nodePackageMemberName(member) == "name"
			})
		}
		if len(options.MainFields) != 0 {
			object.Members = append(object.Members, hujson.ObjectMember{
				Name:  hujson.Value{Value: hujson.String("main")},
				Value: hujson.Value{Value: hujson.String("./" + nodeMainTarget + nodeTargetSuffix)},
			})
		}
	}
	result.text = string(value.Pack())
	return result
}
