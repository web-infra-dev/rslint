package hostfs

import (
	"fmt"
	"math"

	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

var typeScriptConfigFileNames = [2]string{"tsconfig.json", "jsconfig.json"}

type searchBoundaryKey struct {
	directory     string
	rootDirectory string
}

type dirEntry struct {
	dir           string
	exactID       string
	parentDir     string
	parent        *dirEntry
	isNodeModules bool
	atRoot        bool
	slots         [2]*configEntry
}

type configFlags uint8

const (
	configDisableRedirect configFlags = 1 << iota
	configDisableRefLoad
	configDisableSolution
)

const (
	projectRefChunkSize          = 32
	maxDiscoveryRedirectEntries  = 4096
	maxDiscoveryRedirectFiles    = 262144
	maxDiscoveryRefIndexFiles    = 524288
	minRefIndexRefs              = 4
	minRefIndexQueries           = 2
	redirectVisitedIndexMinCount = 4
)

// missingConfigEntry is a read-only sentinel stored in cached reference and
// directory slots once a path has been probed and found absent.
var missingConfigEntry configEntry

type projectRef struct {
	path  tspath.PathKey
	entry *configEntry
}

type redirectFrame struct {
	entry *configEntry
	index int
}

// redirectSearch tracks an incremental DFS over configs reachable from one
// containing config (excluding itself) for source-redirect checks.
type redirectSearch struct {
	stack             []redirectFrame
	seen              map[tspath.PathKey]bool
	visited           []*configEntry
	visitedFiles      map[tspath.PathKey]struct{}
	visitedFilesTotal int
	visitedChecks     int
	indexedVisited    int
	complete          bool
}

// refOwnerIndex lazily indexes immediate project references for configs with
// many references once queried repeatedly, avoiding O(targets * references).
type refOwnerIndex struct {
	indexedCount       int
	owners             map[tspath.PathKey]int32
	extraOwners        map[tspath.PathKey][]int32
	nonLeafRefs        []int32
	indexedNonLeafSeen map[tspath.PathKey]struct{}
}

// configRefState holds project-reference and redirect-search state only for
// configs that declare references, keeping leaf configEntry values compact.
type configRefState struct {
	lookupPath       tspath.PathKey
	rawRefs          []tspath.RootedFilePath
	firstRef         projectRef
	refChunks        [][]projectRef
	refCount         int
	redirect         *redirectSearch
	refIndex         *refOwnerIndex
	refQueries       uint8
	redirectQueried  bool
	redirectDisabled bool
}

type configEntry struct {
	parsed     *tsoptions.ParsedCommandLine
	filePaths  *collections.Set[tspath.PathKey]
	configPath tspath.PathKey
	refs       *configRefState
	flags      configFlags
}

func (e *configEntry) rawRefPaths() []tspath.RootedFilePath {
	if e.refs == nil {
		return nil
	}
	if e.refs.rawRefs == nil {
		e.refs.rawRefs = e.parsed.ResolvedProjectReferencePaths()
	}
	return e.refs.rawRefs
}

func (e *configEntry) refAt(d *TypeScriptProjectDiscovery, index int) *projectRef {
	r := e.refs
	if index < r.refCount {
		if index == 0 {
			return &r.firstRef
		}
		rem := index - 1
		return &r.refChunks[rem/projectRefChunkSize][rem%projectRefChunkSize]
	}
	rawRefs := e.rawRefPaths()
	for r.refCount <= index {
		if r.refCount == 0 {
			r.firstRef = projectRef{path: d.path(rawRefs[0].AsString())}
			r.refCount = 1
			continue
		}
		rem := r.refCount - 1
		chunkIdx := rem / projectRefChunkSize
		slotIdx := rem % projectRefChunkSize
		if slotIdx == 0 {
			chunkLen := min(projectRefChunkSize, len(rawRefs)-r.refCount)
			r.refChunks = append(r.refChunks, make([]projectRef, chunkLen))
		}
		r.refChunks[chunkIdx][slotIdx] = projectRef{
			path: d.path(rawRefs[r.refCount].AsString()),
		}
		r.refCount++
	}
	if index == 0 {
		return &r.firstRef
	}
	rem := index - 1
	return &r.refChunks[rem/projectRefChunkSize][rem%projectRefChunkSize]
}

// TypeScriptProjectDiscovery searches parsed config roots in one filesystem
// generation. It never reads source files or constructs Programs. The caller
// owns config parsing and constructs the selected project through its existing
// Program loader. Calls are sequential.
type TypeScriptProjectDiscovery struct {
	fs                  vfs.FS
	caseSensitivity     tspath.CaseSensitivity
	parseConfig         func(string) (*tsoptions.ParsedCommandLine, error)
	configs             map[tspath.PathKey]*configEntry
	lastDir             *dirEntry
	dirs                map[string]*dirEntry
	hasLastBoundary     bool
	lastBoundaryKey     searchBoundaryKey
	lastBoundary        string
	boundaries          map[searchBoundaryKey]string
	seenGen             map[tspath.PathKey]uint32
	searchGen           uint32
	redirectSeenGen     map[tspath.PathKey]uint32
	redirectGen         uint32
	redirectStack       []redirectFrame
	redirectEntries     int
	redirectFileEntries int
	refIndexEntries     int
}

func NewTypeScriptProjectDiscovery(
	fs vfs.FS,
	parseConfig func(string) (*tsoptions.ParsedCommandLine, error),
) *TypeScriptProjectDiscovery {
	caseSensitivity := tspath.CaseInsensitive
	if fs != nil {
		caseSensitivity = fs.CaseSensitivity()
	}
	return &TypeScriptProjectDiscovery{
		fs:              fs,
		caseSensitivity: caseSensitivity,
		parseConfig:     parseConfig,
		configs:         make(map[tspath.PathKey]*configEntry),
	}
}

func (d *TypeScriptProjectDiscovery) path(name string) tspath.PathKey {
	return PathKey(name, "", d.caseSensitivity)
}

func (d *TypeScriptProjectDiscovery) configByPath(name string, key tspath.PathKey) (*configEntry, error) {
	if entry, known := d.configs[key]; known {
		return entry, nil
	}
	rooted, ok := tspath.TryRootedFilePathFromAbsolute(name)
	if !ok || !d.fs.FileExists(rooted) {
		d.configs[key] = nil
		return nil, nil //nolint:nilnil // No config at this location is a normal search miss.
	}
	parsed, err := d.parseConfig(name)
	if err != nil {
		return nil, fmt.Errorf("parse TypeScript project %q: %w", name, err)
	}
	if parsed == nil {
		return nil, fmt.Errorf("parse TypeScript project %q: no parsed config returned", name)
	}
	options := parsed.CompilerOptions()
	configPath := key
	if configName := parsed.ConfigName(); configName != "" && configName.AsString() != name {
		configPath = d.path(configName.AsString())
	}
	var flags configFlags
	if options != nil {
		if options.DisableSourceOfProjectReferenceRedirect.IsTrue() {
			flags |= configDisableRedirect
		}
		if options.DisableReferencedProjectLoad.IsTrue() {
			flags |= configDisableRefLoad
		}
		if options.DisableSolutionSearching.IsTrue() {
			flags |= configDisableSolution
		}
	}
	var refs *configRefState
	if len(parsed.ProjectReferences()) > 0 {
		refs = &configRefState{lookupPath: key}
	}
	entry := &configEntry{
		parsed:     parsed,
		filePaths:  parsed.FilePaths(),
		configPath: configPath,
		refs:       refs,
		flags:      flags,
	}
	d.configs[key] = entry
	return entry, nil
}

func (d *TypeScriptProjectDiscovery) loadRef(name string, ref *projectRef) (*configEntry, error) {
	if ref.entry != nil {
		if ref.entry == &missingConfigEntry {
			return nil, nil //nolint:nilnil // Cached missing reference.
		}
		return ref.entry, nil
	}
	entry, err := d.configByPath(name, ref.path)
	if err != nil {
		return nil, err
	}
	if entry == nil {
		ref.entry = &missingConfigEntry
		return nil, nil //nolint:nilnil // Missing reference is a normal search miss.
	}
	ref.entry = entry
	return entry, nil
}

func (d *TypeScriptProjectDiscovery) dirEntry(dir string) *dirEntry {
	if d.lastDir != nil && d.lastDir.dir == dir {
		return d.lastDir
	}
	if entry, ok := d.dirs[dir]; ok {
		d.lastDir = entry
		return entry
	}
	parentDir := tspath.GetDirectoryPath(dir)
	entry := &dirEntry{
		dir:           dir,
		exactID:       ExactPathID(dir),
		parentDir:     parentDir,
		isNodeModules: tspath.GetBaseFileName(string(d.path(dir))) == "node_modules",
		atRoot:        parentDir == dir,
	}
	if d.lastDir != nil {
		if d.dirs == nil {
			d.dirs = make(map[string]*dirEntry, 4)
			d.dirs[d.lastDir.dir] = d.lastDir
		}
		d.dirs[dir] = entry
	}
	d.lastDir = entry
	return entry
}

func (d *TypeScriptProjectDiscovery) parentDir(entry *dirEntry) *dirEntry {
	if entry.parent == nil && !entry.atRoot {
		entry.parent = d.dirEntry(entry.parentDir)
	}
	return entry.parent
}

func (d *TypeScriptProjectDiscovery) dirSlotConfig(dir *dirEntry, index int) (*configEntry, error) {
	slot := dir.slots[index]
	if slot != nil {
		if slot == &missingConfigEntry {
			return nil, nil //nolint:nilnil // Cached absent config slot.
		}
		return slot, nil
	}
	name := tspath.ResolvePath(dir.dir, typeScriptConfigFileNames[index])
	entry, err := d.configByPath(name, d.path(name))
	if err != nil {
		return nil, err
	}
	if entry == nil {
		dir.slots[index] = &missingConfigEntry
		return nil, nil //nolint:nilnil // No config at this location is a normal search miss.
	}
	dir.slots[index] = entry
	return entry, nil
}

type probeSlotState uint8

const (
	probeSlotUnknown probeSlotState = iota
	probeSlotMissing
	probeSlotExists
)

// ConfigProbeCursor tracks a position along one target's ancestor config walk
// so a caller can discover the nearest existing config path and (only if that
// config does not resolve the target) advance to the next existing ancestor
// config without probing shadowed ancestors eagerly.
type ConfigProbeCursor struct {
	dir             *dirEntry
	slot            int
	boundaryExactID string
	done            bool
}

// ConfigProber speculatively probes ancestor config existence without mutating
// TypeScriptProjectDiscovery's authoritative directory slots or case-folded
// config cache. Ordered Find calls remain the sole writers to authoritative
// config hits and misses.
type ConfigProber struct {
	discovery *TypeScriptProjectDiscovery
	fs        vfs.FS
	entriesFS AccessibleDirectoryEntriesFS
	slots     map[*dirEntry][2]probeSlotState
}

// NewConfigProber returns a speculative config prober sharing d's directory
// and boundary tables while keeping existence probes isolated from d's
// authoritative config caches. If probeFS is nil, d's filesystem is used.
func (d *TypeScriptProjectDiscovery) NewConfigProber(probeFS vfs.FS) *ConfigProber {
	if probeFS == nil {
		probeFS = d.fs
	}
	var entriesFS AccessibleDirectoryEntriesFS
	if candidate, ok := probeFS.(AccessibleDirectoryEntriesFS); ok && !hasVirtualTSConfigFile(probeFS) {
		entriesFS = candidate
	}
	return &ConfigProber{
		discovery: d,
		fs:        probeFS,
		entriesFS: entriesFS,
		slots:     make(map[*dirEntry][2]probeSlotState),
	}
}

// hasVirtualTSConfigFile reports whether any OverlayVFS layer in fsys overlays
// a tsconfig.json or jsconfig.json file. When one is present, direct FileExists
// probes remain necessary so realpath-aliased virtual configs are never missed
// by a lexical directory listing.
func hasVirtualTSConfigFile(fsys vfs.FS) bool {
	for fsys != nil {
		switch current := fsys.(type) {
		case *OverlayVFS:
			if current == nil {
				return false
			}
			for virtualPath := range current.VirtualFiles {
				base := tspath.CaseInsensitive.Canonicalize(tspath.GetBaseFileName(virtualPath))
				if base == typeScriptConfigFileNames[0] || base == typeScriptConfigFileNames[1] {
					return true
				}
			}
			fsys = current.fs
			continue
		case *bundledBOMSourceFS:
			if current == nil {
				return false
			}
			fsys = current.base
			continue
		case *cachedBOMSourceFS:
			if current == nil {
				return false
			}
			fsys = current.FS
			continue
		case *bomTrackingDiskFS:
			if current == nil {
				return false
			}
			fsys = current.FS
			continue
		}
		if provider, ok := fsys.(SourceSnapshotFSProvider); ok {
			next := provider.SourceSnapshotFS()
			if next == nil || next == fsys {
				return false
			}
			fsys = next
			continue
		}
		return false
	}
	return false
}

func hasConfigEntryName(files []string, symlinks map[string]struct{}, target string, useCaseSensitive bool) bool {
	for _, name := range files {
		if name == target || (!useCaseSensitive && tspath.CaseInsensitive.Canonicalize(name) == target) {
			return true
		}
	}
	if len(symlinks) == 0 {
		return false
	}
	if _, ok := symlinks[target]; ok {
		return true
	}
	if useCaseSensitive {
		return false
	}
	for name := range symlinks {
		if tspath.CaseInsensitive.Canonicalize(name) == target {
			return true
		}
	}
	return false
}

// Start initializes a cursor at fileName's directory bounded by rootDirectory,
// matching Find's exact ancestor and symlink boundary rules.
func (p *ConfigProber) Start(fileName, rootDirectory string) ConfigProbeCursor {
	if p == nil || p.discovery == nil {
		return ConfigProbeCursor{done: true}
	}
	fileName = tspath.NormalizePath(fileName)
	directory := tspath.GetDirectoryPath(fileName)
	return ConfigProbeCursor{
		dir:             p.discovery.dirEntry(directory),
		boundaryExactID: p.discovery.searchBoundary(directory, rootDirectory),
	}
}

func (p *ConfigProber) dirSlotExists(dir *dirEntry, index int) (string, bool) {
	states := p.slots[dir]
	switch states[index] {
	case probeSlotMissing:
		return "", false
	case probeSlotExists:
		return tspath.ResolvePath(dir.dir, typeScriptConfigFileNames[index]), true
	}
	if p.entriesFS != nil && states[0] == probeSlotUnknown && states[1] == probeSlotUnknown {
		if rootedDir, ok := RootedDirectoryPath(dir.dir); ok {
			entries := p.entriesFS.GetAccessibleEntriesWithCompleteness(rootedDir)
			if entries.IsComplete() {
				useCaseSensitive := VFSCaseSensitive(p.fs)
				for i, cfgName := range typeScriptConfigFileNames {
					if !hasConfigEntryName(entries.Files, entries.Symlinks, cfgName, useCaseSensitive) {
						states[i] = probeSlotMissing
					}
				}
				p.slots[dir] = states
				if states[index] == probeSlotMissing {
					return "", false
				}
			}
		}
	}
	name := tspath.ResolvePath(dir.dir, typeScriptConfigFileNames[index])
	rooted, ok := tspath.TryRootedFilePathFromAbsolute(name)
	if !ok || p.fs == nil || !p.fs.FileExists(rooted) {
		states[index] = probeSlotMissing
		p.slots[dir] = states
		return "", false
	}
	states[index] = probeSlotExists
	p.slots[dir] = states
	return name, true
}

// Next advances cursor to the next existing tsconfig.json or jsconfig.json
// within its boundary without parsing any config or updating authoritative
// discovery caches. Returns "" when no further configs exist along the walk.
func (p *ConfigProber) Next(cursor *ConfigProbeCursor) string {
	if p == nil || p.discovery == nil || cursor == nil || cursor.done || cursor.dir == nil {
		return ""
	}
	for {
		for cursor.slot < len(typeScriptConfigFileNames) {
			idx := cursor.slot
			cursor.slot++
			if name, ok := p.dirSlotExists(cursor.dir, idx); ok {
				return name
			}
		}
		if cursor.dir.exactID == cursor.boundaryExactID || cursor.dir.isNodeModules || cursor.dir.atRoot {
			cursor.done = true
			cursor.dir = nil
			return ""
		}
		cursor.dir = p.discovery.parentDir(cursor.dir)
		cursor.slot = 0
	}
}

func (d *TypeScriptProjectDiscovery) searchBoundary(directory, rootDirectory string) string {
	key := searchBoundaryKey{directory: directory, rootDirectory: rootDirectory}
	if d.hasLastBoundary && d.lastBoundaryKey == key {
		return d.lastBoundary
	}
	if boundary, ok := d.boundaries[key]; ok {
		d.lastBoundaryKey = key
		d.lastBoundary = boundary
		return boundary
	}
	boundary, contains := DirectorySearchBoundary(
		DirectoryIdentity{LexicalPath: directory},
		DirectoryIdentity{LexicalPath: tspath.GetNormalizedAbsolutePath(rootDirectory, "")},
		d.fs,
	)
	if !contains {
		// External targets retain TypeScript's own-ancestor search behavior.
		boundary = tspath.GetPathComponents(directory)[0]
	}
	exactBoundary := ExactPathID(boundary)
	if d.hasLastBoundary {
		if d.boundaries == nil {
			d.boundaries = make(map[searchBoundaryKey]string, 4)
			d.boundaries[d.lastBoundaryKey] = d.lastBoundary
		}
		d.boundaries[key] = exactBoundary
	}
	d.lastBoundaryKey = key
	d.lastBoundary = exactBoundary
	d.hasLastBoundary = true
	return exactBoundary
}

// isReferencedRoot identifies source redirects from config metadata. A cycle
// back to the containing config is not a redirect away from that config.
func (d *TypeScriptProjectDiscovery) isReferencedRoot(entry *configEntry, file tspath.PathKey) (bool, error) {
	r := entry.refs
	if r == nil {
		return false, nil
	}
	st := r.redirect
	if st == nil {
		// Avoid retaining per-config visited slices on configs queried only
		// once (e.g. single-file editor lookups or one-file-per-project chains)
		// and bound total cached redirect entries across the discovery instance.
		if !r.redirectQueried || r.redirectDisabled || d.redirectEntries >= maxDiscoveryRedirectEntries {
			r.redirectQueried = true
			return d.isReferencedRootUncached(entry, file)
		}
		seen := map[tspath.PathKey]bool{entry.configPath: true}
		if r.lookupPath != entry.configPath {
			seen[r.lookupPath] = true
		}
		st = &redirectSearch{
			stack: []redirectFrame{{entry: entry, index: 0}},
			seen:  seen,
		}
		r.redirect = st
	}
	if d.redirectVisitedHas(st, file) {
		return true, nil
	}
	if st.complete {
		return false, nil
	}
	for len(st.stack) > 0 {
		top := &st.stack[len(st.stack)-1]
		rawRefs := top.entry.rawRefPaths()
		if top.index >= len(rawRefs) {
			st.stack = st.stack[:len(st.stack)-1]
			continue
		}
		ref := top.entry.refAt(d, top.index)
		if st.seen[ref.path] {
			top.index++
			continue
		}
		child, err := d.loadRef(rawRefs[top.index].AsString(), ref)
		if err != nil {
			if len(st.visited) == 0 {
				r.redirect = nil
			}
			return false, err
		}
		top.index++
		// Missing configs are already cached in d.configs and ref.entry; do not
		// retain them in per-project seen maps outside maxDiscoveryRedirectEntries.
		if child == nil {
			continue
		}
		if child.configPath != ref.path && st.seen[child.configPath] {
			continue
		}
		st.seen[ref.path] = true
		if child.configPath != ref.path {
			st.seen[child.configPath] = true
		}
		if d.redirectEntries >= maxDiscoveryRedirectEntries {
			// Budget reached: disable redirect caching for this config and
			// finish draining the current DFS stack without retaining entries.
			d.redirectEntries -= len(st.visited)
			d.redirectFileEntries -= len(st.visitedFiles)
			r.redirect = nil
			r.redirectDisabled = true
			if child.filePaths.Has(file) {
				return true, nil
			}
			if child.refs != nil {
				st.stack = append(st.stack, redirectFrame{entry: child, index: 0})
			}
			return d.drainRedirectSearch(st.stack, st.seen, file)
		}
		st.visited = append(st.visited, child)
		st.visitedFilesTotal += child.filePaths.Len()
		d.redirectEntries++
		if child.refs != nil {
			st.stack = append(st.stack, redirectFrame{entry: child, index: 0})
		}
		if child.filePaths.Has(file) {
			for len(st.stack) > 0 {
				last := &st.stack[len(st.stack)-1]
				if last.index == 0 || last.index < len(last.entry.rawRefPaths()) {
					break
				}
				st.stack = st.stack[:len(st.stack)-1]
			}
			if len(st.stack) == 0 {
				st.complete = true
				st.stack = nil
				st.seen = nil
			}
			return true, nil
		}
	}
	st.complete = true
	st.stack = nil
	st.seen = nil
	return false, nil
}

func (d *TypeScriptProjectDiscovery) redirectVisitedHas(st *redirectSearch, file tspath.PathKey) bool {
	if st.visitedFiles != nil {
		if _, ok := st.visitedFiles[file]; ok {
			return true
		}
		if st.indexedVisited < len(st.visited) {
			d.indexRedirectVisited(st)
			if _, ok := st.visitedFiles[file]; ok {
				return true
			}
		}
		for _, cfg := range st.visited[st.indexedVisited:] {
			if cfg.filePaths.Has(file) {
				return true
			}
		}
		return false
	}
	if len(st.visited) > redirectVisitedIndexMinCount && st.visitedFilesTotal > 0 && st.visitedChecks >= st.visitedFilesTotal {
		d.indexRedirectVisited(st)
		if st.visitedFiles != nil {
			if _, ok := st.visitedFiles[file]; ok {
				return true
			}
			for _, cfg := range st.visited[st.indexedVisited:] {
				if cfg.filePaths.Has(file) {
					return true
				}
			}
			return false
		}
	}
	for i, cfg := range st.visited {
		if cfg.filePaths.Has(file) {
			st.visitedChecks += i + 1
			return true
		}
	}
	st.visitedChecks += len(st.visited)
	return false
}

func (d *TypeScriptProjectDiscovery) indexRedirectVisited(st *redirectSearch) {
	if st.visitedFiles == nil {
		if d.redirectFileEntries+st.visitedFilesTotal > maxDiscoveryRedirectFiles {
			return
		}
		st.visitedFiles = make(map[tspath.PathKey]struct{}, st.visitedFilesTotal)
	}
	for st.indexedVisited < len(st.visited) {
		cfg := st.visited[st.indexedVisited]
		if d.redirectFileEntries+cfg.filePaths.Len() > maxDiscoveryRedirectFiles {
			return
		}
		before := len(st.visitedFiles)
		for p := range cfg.filePaths.Keys() {
			st.visitedFiles[p] = struct{}{}
		}
		d.redirectFileEntries += len(st.visitedFiles) - before
		st.indexedVisited++
	}
}

func (d *TypeScriptProjectDiscovery) drainRedirectSearch(
	stack []redirectFrame,
	seen map[tspath.PathKey]bool,
	file tspath.PathKey,
) (bool, error) {
	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		rawRefs := top.entry.rawRefPaths()
		if top.index >= len(rawRefs) {
			stack = stack[:len(stack)-1]
			continue
		}
		ref := top.entry.refAt(d, top.index)
		if seen[ref.path] {
			top.index++
			continue
		}
		child, err := d.loadRef(rawRefs[top.index].AsString(), ref)
		if err != nil {
			return false, err
		}
		top.index++
		if child == nil {
			continue
		}
		if child.configPath != ref.path && seen[child.configPath] {
			continue
		}
		if child.filePaths.Has(file) {
			return true, nil
		}
		if child.refs != nil {
			seen[ref.path] = true
			if child.configPath != ref.path {
				seen[child.configPath] = true
			}
			stack = append(stack, redirectFrame{entry: child, index: 0})
		}
	}
	return false, nil
}

func (d *TypeScriptProjectDiscovery) resetRedirectStack() {
	clear(d.redirectStack[:cap(d.redirectStack)])
	d.redirectStack = d.redirectStack[:0]
}

func (d *TypeScriptProjectDiscovery) isReferencedRootUncached(entry *configEntry, file tspath.PathKey) (bool, error) {
	if d.redirectSeenGen == nil {
		d.redirectSeenGen = make(map[tspath.PathKey]uint32)
	} else if d.redirectGen == math.MaxUint32 {
		clear(d.redirectSeenGen)
		d.redirectGen = 0
	}
	d.redirectGen++
	gen := d.redirectGen
	d.redirectSeenGen[entry.configPath] = gen
	if entry.refs.lookupPath != entry.configPath {
		d.redirectSeenGen[entry.refs.lookupPath] = gen
	}
	d.redirectStack = append(d.redirectStack[:0], redirectFrame{entry: entry, index: 0})
	defer d.resetRedirectStack()
	for len(d.redirectStack) > 0 {
		top := &d.redirectStack[len(d.redirectStack)-1]
		rawRefs := top.entry.rawRefPaths()
		if top.index >= len(rawRefs) {
			d.redirectStack = d.redirectStack[:len(d.redirectStack)-1]
			continue
		}
		ref := top.entry.refAt(d, top.index)
		if d.redirectSeenGen[ref.path] == gen {
			top.index++
			continue
		}
		child, err := d.loadRef(rawRefs[top.index].AsString(), ref)
		if err != nil {
			return false, err
		}
		top.index++
		if child == nil {
			continue
		}
		if child.configPath != ref.path && d.redirectSeenGen[child.configPath] == gen {
			continue
		}
		if child.filePaths.Has(file) {
			return true, nil
		}
		if child.refs != nil {
			d.redirectSeenGen[ref.path] = gen
			if child.configPath != ref.path {
				d.redirectSeenGen[child.configPath] = gen
			}
			d.redirectStack = append(d.redirectStack, redirectFrame{entry: child, index: 0})
		}
	}
	return false, nil
}

type typeScriptProjectSearch struct {
	discovery *TypeScriptProjectDiscovery
	file      tspath.PathKey
	fallback  *tsoptions.ParsedCommandLine
	gen       uint32
}

func (q *typeScriptProjectSearch) ensureGen() {
	if q.gen != 0 {
		return
	}
	d := q.discovery
	if d.seenGen == nil {
		d.seenGen = make(map[tspath.PathKey]uint32)
	} else if d.searchGen == math.MaxUint32 {
		clear(d.seenGen)
		d.searchGen = 0
	}
	d.searchGen++
	q.gen = d.searchGen
}

func (q *typeScriptProjectSearch) isSeen(path tspath.PathKey) bool {
	return q.gen != 0 && q.discovery.seenGen[path] == q.gen
}

func (q *typeScriptProjectSearch) markSeen(path tspath.PathKey) {
	q.ensureGen()
	q.discovery.seenGen[path] = q.gen
}

func (q *typeScriptProjectSearch) direct(cfg *configEntry) (*tsoptions.ParsedCommandLine, error) {
	if !cfg.filePaths.Has(q.file) {
		return nil, nil //nolint:nilnil // Imports do not make a lint target a configured root.
	}
	if cfg.flags&configDisableRedirect != 0 {
		return cfg.parsed, nil
	}
	redirected, err := q.discovery.isReferencedRoot(cfg, q.file)
	if err != nil {
		return nil, err
	}
	if !redirected {
		return cfg.parsed, nil
	}
	if q.fallback == nil {
		q.fallback = cfg.parsed
	}
	return nil, nil //nolint:nilnil // Prefer the referenced project's own compiler options.
}

// references checks immediate references before their subtrees. Disabling
// reference loading stops this discovery step regardless of earlier requests;
// discovery does not reproduce the TypeScript server's warm-project state.
func (q *typeScriptProjectSearch) references(cfg *configEntry) (*tsoptions.ParsedCommandLine, error) {
	if cfg.flags&configDisableRefLoad != 0 || cfg.refs == nil {
		return nil, nil //nolint:nilnil // The config explicitly stops reference discovery or has no references.
	}
	rawRefs := cfg.rawRefPaths()
	if len(rawRefs) >= minRefIndexRefs {
		if cfg.refs.refQueries+1 >= minRefIndexQueries {
			return q.referencesIndexed(cfg, rawRefs)
		}
		cfg.refs.refQueries++
	}
	var childrenBuf [8]*configEntry
	children := childrenBuf[:0]
	for i, name := range rawRefs {
		ref := cfg.refAt(q.discovery, i)
		if q.isSeen(ref.path) {
			continue
		}
		child, err := q.discovery.loadRef(name.AsString(), ref)
		if err != nil {
			return nil, err
		}
		if child == nil {
			continue
		}
		if child.configPath != ref.path && q.isSeen(child.configPath) {
			continue
		}
		// Leaf configs cannot recurse or form cycles, and direct(child) is a
		// side-effect-free membership check; skip recording them in seenGen.
		if child.refs != nil {
			q.markSeen(ref.path)
			if child.configPath != ref.path {
				q.markSeen(child.configPath)
			}
		}
		if selected, err := q.direct(child); err != nil || selected != nil {
			return selected, err
		}
		if child.flags&configDisableRefLoad == 0 && child.refs != nil {
			children = append(children, child)
		}
	}
	for _, child := range children {
		if selected, err := q.references(child); err != nil || selected != nil {
			return selected, err
		}
	}
	return nil, nil //nolint:nilnil // No referenced config directly includes this target.
}

func (q *typeScriptProjectSearch) tryIndexedRef(cfg *configEntry, idx int) (*tsoptions.ParsedCommandLine, error) {
	ref := cfg.refAt(q.discovery, idx)
	child := ref.entry
	if child.refs == nil {
		// Leaf config: never marked in seenGen, never redirects, cannot error.
		return child.parsed, nil
	}
	if q.isSeen(ref.path) || (child.configPath != ref.path && q.isSeen(child.configPath)) {
		return nil, nil //nolint:nilnil // Already visited in this search.
	}
	return q.direct(child)
}

func (idx *refOwnerIndex) advance(index, total int) {
	idx.indexedCount = index + 1
	if idx.indexedCount == total {
		idx.indexedNonLeafSeen = nil
	}
}

func (d *TypeScriptProjectDiscovery) indexImmediateRef(
	cfg *configEntry,
	idx *refOwnerIndex,
	index int,
	ref *projectRef,
	child *configEntry,
) bool {
	r := cfg.refs
	if len(idx.indexedNonLeafSeen) > 0 {
		if _, seen := idx.indexedNonLeafSeen[ref.path]; seen {
			idx.advance(index, len(r.rawRefs))
			return true
		}
		if child.configPath != ref.path {
			if _, seen := idx.indexedNonLeafSeen[child.configPath]; seen {
				idx.advance(index, len(r.rawRefs))
				return true
			}
		}
	}
	if d.refIndexEntries+child.filePaths.Len() > maxDiscoveryRefIndexFiles {
		return false
	}
	if child.refs != nil {
		if idx.indexedNonLeafSeen == nil {
			idx.indexedNonLeafSeen = make(map[tspath.PathKey]struct{})
		}
		idx.indexedNonLeafSeen[ref.path] = struct{}{}
		if child.configPath != ref.path {
			idx.indexedNonLeafSeen[child.configPath] = struct{}{}
		}
		idx.nonLeafRefs = append(idx.nonLeafRefs, int32(index))
	}
	if child.filePaths.Len() > 0 {
		if idx.owners == nil {
			hint := min(len(r.rawRefs)*child.filePaths.Len(), 1024)
			if hint < child.filePaths.Len() {
				hint = child.filePaths.Len()
			}
			idx.owners = make(map[tspath.PathKey]int32, hint)
		}
		idx32 := int32(index)
		for p := range child.filePaths.Keys() {
			if firstIdx, exists := idx.owners[p]; !exists {
				idx.owners[p] = idx32
				d.refIndexEntries++
			} else {
				firstEntry := cfg.refAt(d, int(firstIdx)).entry
				if firstEntry.refs == nil {
					continue
				}
				extras := idx.extraOwners[p]
				if len(extras) > 0 && cfg.refAt(d, int(extras[len(extras)-1])).entry.refs == nil {
					continue
				}
				if idx.extraOwners == nil {
					idx.extraOwners = make(map[tspath.PathKey][]int32)
				}
				idx.extraOwners[p] = append(extras, idx32)
				d.refIndexEntries++
			}
		}
	}
	idx.advance(index, len(r.rawRefs))
	return true
}

func (q *typeScriptProjectSearch) referencesIndexed(
	cfg *configEntry,
	rawRefs []tspath.RootedFilePath,
) (*tsoptions.ParsedCommandLine, error) {
	d := q.discovery
	r := cfg.refs
	idx := r.refIndex
	if idx == nil {
		idx = &refOwnerIndex{}
		r.refIndex = idx
	}
	indexed := idx.indexedCount

	if indexed > 0 && idx.owners != nil {
		if firstIdx, ok := idx.owners[q.file]; ok {
			if selected, err := q.tryIndexedRef(cfg, int(firstIdx)); err != nil || selected != nil {
				return selected, err
			}
			for _, extraIdx := range idx.extraOwners[q.file] {
				if selected, err := q.tryIndexedRef(cfg, int(extraIdx)); err != nil || selected != nil {
					return selected, err
				}
			}
		}
	}

	if indexed == len(rawRefs) && len(idx.nonLeafRefs) == 0 {
		return nil, nil //nolint:nilnil // All immediate refs are indexed leaves and none own this target.
	}

	var childrenBuf [8]*configEntry
	children := childrenBuf[:0]
	for _, refIdx := range idx.nonLeafRefs {
		ref := cfg.refAt(d, int(refIdx))
		child := ref.entry
		if q.isSeen(ref.path) || (child.configPath != ref.path && q.isSeen(child.configPath)) {
			continue
		}
		q.markSeen(ref.path)
		if child.configPath != ref.path {
			q.markSeen(child.configPath)
		}
		if child.flags&configDisableRefLoad == 0 {
			children = append(children, child)
		}
	}

	canIndex := true
	for i := indexed; i < len(rawRefs); i++ {
		ref := cfg.refAt(d, i)
		if ref.path == cfg.configPath || ref.path == r.lookupPath {
			if canIndex {
				idx.advance(i, len(rawRefs))
			}
			continue
		}
		if q.isSeen(ref.path) {
			if canIndex {
				if entry, known := d.configs[ref.path]; known {
					if entry == nil {
						ref.entry = &missingConfigEntry
						idx.advance(i, len(rawRefs))
					} else {
						ref.entry = entry
						if !d.indexImmediateRef(cfg, idx, i, ref, entry) {
							canIndex = false
						}
					}
				} else {
					canIndex = false
				}
			}
			continue
		}
		child, err := d.loadRef(rawRefs[i].AsString(), ref)
		if err != nil {
			return nil, err
		}
		if child == nil {
			if canIndex {
				idx.advance(i, len(rawRefs))
			}
			continue
		}
		if canIndex {
			if !d.indexImmediateRef(cfg, idx, i, ref, child) {
				canIndex = false
			}
		}
		if child.configPath != ref.path && q.isSeen(child.configPath) {
			continue
		}
		if child.refs != nil {
			q.markSeen(ref.path)
			if child.configPath != ref.path {
				q.markSeen(child.configPath)
			}
		}
		if selected, err := q.direct(child); err != nil || selected != nil {
			return selected, err
		}
		if child.flags&configDisableRefLoad == 0 && child.refs != nil {
			children = append(children, child)
		}
	}

	for _, child := range children {
		if selected, err := q.references(child); err != nil || selected != nil {
			return selected, err
		}
	}
	return nil, nil //nolint:nilnil // No referenced config directly includes this target.
}

// Find returns a config whose files/include roots contain fileName, or nil
// when the target must use gap linting. rootDirectory bounds ancestor search;
// extends and explicit references can still point outside that directory.
// As in TypeScript's project service, a target outside the root searches its
// own ancestor tree. Directory aliases into the root retain the equivalent
// boundary in the target's lexical path.
func (d *TypeScriptProjectDiscovery) Find(fileName, rootDirectory string) (*tsoptions.ParsedCommandLine, error) {
	fileName = tspath.NormalizePath(fileName)
	query := typeScriptProjectSearch{
		discovery: d,
		file:      d.path(fileName),
	}
	directory := tspath.GetDirectoryPath(fileName)
	boundaryExactID := d.searchBoundary(directory, rootDirectory)
	for dir := d.dirEntry(directory); ; dir = d.parentDir(dir) {
		for i := range typeScriptConfigFileNames {
			cfg, err := d.dirSlotConfig(dir, i)
			if err != nil {
				return nil, err
			}
			if cfg == nil {
				continue
			}
			if selected, err := query.direct(cfg); err != nil || selected != nil {
				return selected, err
			}
			if cfg.refs != nil {
				query.markSeen(cfg.configPath)
				if cfg.refs.lookupPath != cfg.configPath {
					query.markSeen(cfg.refs.lookupPath)
				}
				if selected, err := query.references(cfg); err != nil || selected != nil {
					return selected, err
				}
			}
			if cfg.flags&configDisableSolution != 0 {
				return query.fallback, nil
			}
		}
		if dir.exactID == boundaryExactID || dir.isNodeModules || dir.atRoot {
			return query.fallback, nil
		}
	}
}
