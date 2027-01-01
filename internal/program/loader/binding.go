package loader

import (
	"fmt"
	"reflect"
	"slices"
	"sort"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/config/target"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// LoadResult is the complete Program input for one lint generation. It carries
// the unified Program sequence, lint projection, source/target path mappings,
// and requested frozen root identities; compiler and parser assembly details
// remain private to the loader. Its slices and maps are immutable after LoadCLI
// or LoadAPI returns.
type LoadResult struct {
	compilerPrograms       []*compiler.Program
	Programs               []*lintprogram.Program
	TargetsByProgram       [][]string
	LintTargetBySourcePath map[string]target.File
	// ProgramRootIdentities is the optional immutable projection requested by
	// ProjectBuildRequest.IncludeProgramRootIdentities.
	ProgramRootIdentities []string
}

func rootedFilePathsToStrings(paths []tspath.RootedFilePath) []string {
	result := make([]string, len(paths))
	for i, path := range paths {
		result[i] = path.AsString()
	}
	return result
}

func authoritativePath(filePath string, fsys vfs.FS) string {
	filePath = tspath.NormalizePath(filePath)
	if realPath := hostfs.VFSRealpath(fsys, filePath); realPath != "" {
		return tspath.NormalizePath(realPath)
	}
	return filePath
}

func canonicalPathID(filePath string, fsys vfs.FS) string {
	return exactPathID(authoritativePath(filePath, fsys))
}

// seedCanonicalTargetIdentityHints records source-path hints and the set of
// physical identities already frozen by target planning. Canonical
// self-identities are seeded first so a lexical alias cannot overwrite a path
// that is itself another target's identity.
func seedCanonicalTargetIdentityHints(
	targets []target.File,
	canonicalBySourcePath map[string]string,
	targetCanonicalIDs map[string]struct{},
) {
	for _, target := range targets {
		if target.CanonicalPath == "" {
			continue
		}
		canonicalID := exactPathID(target.CanonicalPath)
		targetCanonicalIDs[canonicalID] = struct{}{}
		canonicalBySourcePath[canonicalID] = canonicalID
	}
	for _, target := range targets {
		if target.Path == "" || target.CanonicalPath == "" {
			continue
		}
		sourcePathID := exactPathID(target.Path)
		if _, isCanonicalTarget := targetCanonicalIDs[sourcePathID]; !isCanonicalTarget {
			canonicalBySourcePath[sourcePathID] = exactPathID(target.CanonicalPath)
		}
	}
}

func storeSourceTargetMapping(
	mapping map[string]target.File,
	sourcePath string,
	canonicalSourcePath string,
	target target.File,
) {
	if mapping == nil {
		return
	}
	mapping[exactPathID(sourcePath)] = target
	if canonicalSourcePath != "" {
		mapping[exactPathID(canonicalSourcePath)] = target
	}
}

func exactProgramSourceFile(program *compiler.Program, targetPath string) *ast.SourceFile {
	// Keep canonical fallback in the target-aware batch index below. This
	// shared lookup accepts only the exact lexical source, including when the
	// compiler itself indexes sources case-insensitively.
	return hostfs.NewProgramSourceLookup(program, nil).SourceFileForCandidate(targetPath, "")
}

// programFileIndex joins lint targets to Program sources by exact physical
// path. It is scoped to one binding pass and builds the governing config's
// Program indexes only after one of them misses an exact lexical lookup.
// Canonical target identities established during discovery are reused before
// consulting the filesystem, and unknown source paths are resolved at most once
// across all Programs in the pass.
type programFileIndex struct {
	programs               []*compiler.Program
	targets                []target.File
	fsys                   vfs.FS
	singleThreaded         bool
	initialized            bool
	builtByProgram         []bool
	sourcesByProgram       []map[string]*ast.SourceFile
	targetCanonicalIDs     map[string]struct{}
	targetCanonicalDirKeys map[string]struct{}
	canonicalBySourcePath  map[string]string
	directoryIdentities    map[string]programDirectoryIdentity
}

func newProgramFileIndex(
	programs []*compiler.Program,
	targets []target.File,
	fsys vfs.FS,
	singleThreaded bool,
) *programFileIndex {
	return &programFileIndex{
		programs:       programs,
		targets:        targets,
		fsys:           fsys,
		singleThreaded: singleThreaded,
	}
}

func (index *programFileIndex) initialize() {
	if index.initialized {
		return
	}
	index.initialized = true
	index.builtByProgram = make([]bool, len(index.programs))
	index.sourcesByProgram = make([]map[string]*ast.SourceFile, len(index.programs))
	index.targetCanonicalIDs = make(map[string]struct{}, len(index.targets))
	index.canonicalBySourcePath = make(map[string]string, len(index.targets)*2)
	seedCanonicalTargetIdentityHints(
		index.targets,
		index.canonicalBySourcePath,
		index.targetCanonicalIDs,
	)
	if index.fsys != nil {
		cs := index.fsys.CaseSensitivity()
		index.targetCanonicalDirKeys = make(map[string]struct{}, len(index.targetCanonicalIDs))
		for _, target := range index.targets {
			if target.CanonicalPath == "" {
				continue
			}
			dir := tspath.GetDirectoryPath(tspath.NormalizePath(target.CanonicalPath))
			index.targetCanonicalDirKeys[cs.Canonicalize(exactPathID(dir))] = struct{}{}
		}
	}
	index.targets = nil
}

func (index *programFileIndex) sourceFile(
	programIndexes []int,
	programIndex int,
	canonicalTarget string,
) *ast.SourceFile {
	if index == nil || index.fsys == nil || canonicalTarget == "" ||
		programIndex < 0 || programIndex >= len(index.programs) {
		return nil
	}
	index.initialize()
	if !index.builtByProgram[programIndex] {
		index.buildPrograms(programIndexes)
	}
	return index.sourcesByProgram[programIndex][exactPathID(canonicalTarget)]
}

type programSourceMembership struct {
	programIndex int
	sourceIndex  int
	canonicalID  string
	sourceFile   *ast.SourceFile
}

const linearRegularFileScanLimit = 8

type programDirectoryIdentity struct {
	canonicalPath    string
	entries          vfs.Entries
	regularFiles     map[string]string
	skipNonTargetDir bool
}

func newProgramDirectoryIdentity(canonicalPath string, entries vfs.Entries, cs tspath.CaseSensitivity) programDirectoryIdentity {
	if entries.Symlinks != nil && len(entries.Files) > linearRegularFileScanLimit {
		return programDirectoryIdentity{
			canonicalPath: canonicalPath,
			regularFiles:  buildRegularFilesIndex(entries, cs),
		}
	}
	return programDirectoryIdentity{
		canonicalPath: canonicalPath,
		entries:       entries,
	}
}

func buildRegularFilesIndex(entries vfs.Entries, cs tspath.CaseSensitivity) map[string]string {
	regular := make(map[string]string, len(entries.Files))
	for _, entryName := range entries.Files {
		if entryName == "" {
			continue
		}
		key := cs.Canonicalize(entryName)
		if existing, exists := regular[key]; exists {
			if existing != entryName {
				regular[key] = ""
			}
			continue
		}
		if _, isSymlink := entries.Symlinks[entryName]; isSymlink {
			regular[key] = ""
			continue
		}
		regular[key] = entryName
	}
	return regular
}

func (d programDirectoryIdentity) regularFileName(fileName string, cs tspath.CaseSensitivity) (string, bool) {
	if d.regularFiles != nil {
		match := d.regularFiles[cs.Canonicalize(fileName)]
		return match, match != ""
	}
	return regularFileNameFromEntries(d.entries, fileName, cs)
}

func regularFileNameFromEntries(entries vfs.Entries, fileName string, cs tspath.CaseSensitivity) (string, bool) {
	if entries.Symlinks == nil {
		return "", false
	}
	canonicalFileName := cs.Canonicalize(fileName)
	match := ""
	for _, entryName := range entries.Files {
		if cs.Canonicalize(entryName) != canonicalFileName {
			continue
		}
		if match != "" && match != entryName {
			return "", false
		}
		match = entryName
	}
	if match == "" {
		return "", false
	}
	if _, isSymlink := entries.Symlinks[match]; isSymlink {
		return "", false
	}
	// GetAccessibleEntries supplies the filesystem's actual casing. Once its
	// complete metadata proves this entry is regular, realpath(file) is exactly
	// realpath(parent) joined with this name.
	return match, true
}

func (index *programFileIndex) canonicalSourcePathIDs(sourcePaths []string) []string {
	canonicalIDs := make([]string, len(sourcePaths))
	if len(sourcePaths) == 0 {
		return canonicalIDs
	}
	if index.directoryIdentities == nil {
		index.directoryIdentities = make(map[string]programDirectoryIdentity)
	}

	sourceIndexesByDirectoryID := make(map[string][]int)
	directoryPathByID := make(map[string]string)
	for i, sourcePath := range sourcePaths {
		directoryPath := tspath.GetDirectoryPath(sourcePath)
		directoryID := exactPathID(directoryPath)
		directoryPathByID[directoryID] = directoryPath
		sourceIndexesByDirectoryID[directoryID] = append(sourceIndexesByDirectoryID[directoryID], i)
	}

	directoryIDs := make([]string, 0, len(sourceIndexesByDirectoryID))
	for directoryID := range sourceIndexesByDirectoryID {
		directoryIDs = append(directoryIDs, directoryID)
	}
	sort.Strings(directoryIDs)
	pendingIdentities := make([]programDirectoryIdentity, len(directoryIDs))
	hasPendingIdentity := make([]bool, len(directoryIDs))
	cs := index.fsys.CaseSensitivity()
	work := core.NewWorkGroup(core.WorkGroupConcurrency(index.singleThreaded))
	queueSource := func(sourceIndex int, directory programDirectoryIdentity) {
		work.Queue(func() {
			sourcePath := sourcePaths[sourceIndex]
			fileName, regular := directory.regularFileName(
				tspath.GetBaseFileName(sourcePath),
				cs,
			)
			if regular {
				canonicalIDs[sourceIndex] = exactPathID(
					tspath.CombinePaths(directory.canonicalPath, fileName),
				)
			} else {
				canonicalIDs[sourceIndex] = canonicalPathID(sourcePath, index.fsys)
			}
		})
	}
	for directoryIndex, directoryID := range directoryIDs {
		sourceIndexes := sourceIndexesByDirectoryID[directoryID]
		directory, cached := index.directoryIdentities[directoryID]
		if len(sourceIndexes) == 1 && !cached {
			sourceIndex := sourceIndexes[0]
			work.Queue(func() {
				canonicalIDs[sourceIndex] = canonicalPathID(sourcePaths[sourceIndex], index.fsys)
			})
			continue
		}
		if cached {
			if directory.skipNonTargetDir {
				for _, sourceIndex := range sourceIndexes {
					if _, regular := directory.regularFileName(
						tspath.GetBaseFileName(sourcePaths[sourceIndex]),
						cs,
					); regular {
						continue
					}
					idx := sourceIndex
					work.Queue(func() {
						canonicalIDs[idx] = canonicalPathID(sourcePaths[idx], index.fsys)
					})
				}
				continue
			}
			for _, sourceIndex := range sourceIndexes {
				queueSource(sourceIndex, directory)
			}
		} else {
			work.Queue(func() {
				directoryPath := directoryPathByID[directoryID]
				var entries vfs.Entries
				if rootedDir, ok := tspath.TryRootedPathFromAbsolute(directoryPath); ok {
					entries = index.fsys.GetAccessibleEntries(tspath.RootedDirectoryPathFromPath(rootedDir))
				}
				canonicalPath := authoritativePath(directoryPath, index.fsys)
				directory = newProgramDirectoryIdentity(
					canonicalPath,
					entries,
					cs,
				)
				if index.targetCanonicalDirKeys != nil &&
					entries.Symlinks != nil && len(entries.Symlinks) == 0 && len(entries.Files) > 0 &&
					exactPathID(canonicalPath) == directoryID {
					if _, hasTargetDir := index.targetCanonicalDirKeys[cs.Canonicalize(directoryID)]; !hasTargetDir {
						directory.skipNonTargetDir = true
						pendingIdentities[directoryIndex] = directory
						hasPendingIdentity[directoryIndex] = true
						// Every entry proved regular by GetAccessibleEntries has
						// canonical parent directory == directoryPath, which holds
						// no unmatched target; skip per-file path combination and
						// worker queuing while keeping fallback for unlisted entries.
						for _, sourceIndex := range sourceIndexes {
							if _, regular := directory.regularFileName(
								tspath.GetBaseFileName(sourcePaths[sourceIndex]),
								cs,
							); regular {
								continue
							}
							idx := sourceIndex
							work.Queue(func() {
								canonicalIDs[idx] = canonicalPathID(sourcePaths[idx], index.fsys)
							})
						}
						return
					}
				}
				pendingIdentities[directoryIndex] = directory
				hasPendingIdentity[directoryIndex] = true
				// Queue per-file work before the directory task returns. A
				// WorkGroup permits nested Queue calls until RunAndWait has
				// returned, retaining file-level parallelism without a second
				// directory-to-file barrier.
				for _, sourceIndex := range sourceIndexes {
					queueSource(sourceIndex, directory)
				}
			})
		}
	}
	work.RunAndWait()
	for i, resolved := range hasPendingIdentity {
		if resolved {
			index.directoryIdentities[directoryIDs[i]] = pendingIdentities[i]
		}
	}
	return canonicalIDs
}

func (index *programFileIndex) buildPrograms(programIndexes []int) {
	sourceIndexByPath := make(map[string]int)
	var sourcePathIDs []string
	var sourcePaths []string
	var memberships []programSourceMembership

	for _, programIndex := range programIndexes {
		if programIndex < 0 || programIndex >= len(index.programs) ||
			index.builtByProgram[programIndex] {
			continue
		}
		index.builtByProgram[programIndex] = true

		program := index.programs[programIndex]
		if program == nil {
			continue
		}
		for _, sourceFile := range program.GetSourceFiles() {
			sourcePath := tspath.NormalizePath(sourceFile.FileName().AsString())
			sourcePathID := exactPathID(sourcePath)
			canonicalID, known := index.canonicalBySourcePath[sourcePathID]
			sourceIndex := -1
			if !known {
				var pending bool
				sourceIndex, pending = sourceIndexByPath[sourcePathID]
				if !pending {
					sourceIndex = len(sourcePaths)
					sourceIndexByPath[sourcePathID] = sourceIndex
					sourcePathIDs = append(sourcePathIDs, sourcePathID)
					sourcePaths = append(sourcePaths, sourcePath)
				}
			}
			memberships = append(memberships, programSourceMembership{
				programIndex: programIndex,
				sourceIndex:  sourceIndex,
				canonicalID:  canonicalID,
				sourceFile:   sourceFile,
			})
		}
	}

	canonicalIDs := index.canonicalSourcePathIDs(sourcePaths)
	for i, sourcePathID := range sourcePathIDs {
		index.canonicalBySourcePath[sourcePathID] = canonicalIDs[i]
	}

	for _, membership := range memberships {
		canonicalID := membership.canonicalID
		if membership.sourceIndex >= 0 {
			canonicalID = canonicalIDs[membership.sourceIndex]
		}
		if _, isTarget := index.targetCanonicalIDs[canonicalID]; !isTarget {
			continue
		}
		sources := index.sourcesByProgram[membership.programIndex]
		if sources == nil {
			sources = make(map[string]*ast.SourceFile)
			index.sourcesByProgram[membership.programIndex] = sources
		}
		existing := sources[canonicalID]
		if existing == nil || membership.sourceFile.FileName() < existing.FileName() {
			sources[canonicalID] = membership.sourceFile
		}
	}
}

func groupUnboundTargets(
	targets []target.File,
	currentDirectory string,
	cs tspath.CaseSensitivity,
) [][]target.File {
	if len(targets) == 0 {
		return nil
	}

	groups := make([][]target.File, 0, 1)
	keysByGroup := make([]map[tspath.PathKey]struct{}, 0, 1)
	for _, target := range targets {
		key := hostfs.PathKey(target.Path, currentDirectory, cs)
		groupIndex := -1
		for i, keys := range keysByGroup {
			if _, exists := keys[key]; !exists {
				groupIndex = i
				break
			}
		}
		if groupIndex == -1 {
			groupIndex = len(groups)
			groups = append(groups, nil)
			keysByGroup = append(keysByGroup, make(map[tspath.PathKey]struct{}))
		}
		groups[groupIndex] = append(groups[groupIndex], target)
		keysByGroup[groupIndex][key] = struct{}{}
	}
	return groups
}

func orderedProgramIndexesForConfig(set ProjectSet, configDir string) []int {
	configDirID := exactPathID(configDir)
	indexes := make([]int, 0, len(set.compilerPrograms))
	for i := range set.compilerPrograms {
		if i < len(set.configOrders) {
			if _, ok := set.configOrders[i][configDirID]; ok {
				indexes = append(indexes, i)
			}
		}
	}
	sort.SliceStable(indexes, func(i, j int) bool {
		left := set.configOrders[indexes[i]][configDirID]
		right := set.configOrders[indexes[j]][configDirID]
		if left != right {
			return left < right
		}
		return indexes[i] < indexes[j]
	})
	return indexes
}

func (s *Session) appendCompatibilityProgramsWithOptions(
	binding *LoadResult,
	groups [][]target.File,
	currentDirectory string,
	singleThreaded bool,
	snapshotMode unboundSnapshotMode,
	sharedFSCaches *sharedFSCacheState,
) error {
	if len(groups) == 0 {
		return nil
	}
	for _, group := range groups {
		rootFileNames := make([]string, 0, len(group))
		for _, target := range group {
			rootFileNames = append(rootFileNames, target.Path)
		}
		var fsLease sharedFSCacheLease
		if sharedFSCaches != nil {
			_, fsLease = s.beginSharedFSCache(sharedFSCaches)
		}
		compilerProgram, err := s.context.createCompatibilityProgramWithSnapshots(
			singleThreaded,
			currentDirectory,
			lintprogram.SourceOnlyCompilerOptions(),
			rootFileNames,
			snapshotMode,
		)
		sharedFS := fsLease.commit(s, compilerProgram)
		if err != nil {
			return fmt.Errorf("create Program for %d lint target(s): %w", len(rootFileNames), err)
		}
		if compilerProgram == nil {
			return fmt.Errorf("create Program for %d lint target(s): no Program returned", len(group))
		}
		programIndex := len(binding.compilerPrograms)
		binding.compilerPrograms = append(binding.compilerPrograms, compilerProgram)
		sourceProgram, err := lintprogram.NewFromBoundSources(compilerProgram, compilerProgram.SourceFiles())
		if err != nil {
			return fmt.Errorf("adapt source-only Program: %w", err)
		}
		if sharedFS != nil {
			sourceProgram = sourceProgram.WithSharedFSCache(sharedFS)
		}
		binding.Programs = append(binding.Programs, sourceProgram)
		binding.TargetsByProgram = append(binding.TargetsByProgram, nil)
		for _, target := range group {
			sourceFile := exactProgramSourceFile(compilerProgram, target.Path)
			if sourceFile == nil {
				return fmt.Errorf("program did not contain lint target %q", target.Path)
			}
			sourcePath := sourceFile.FileName().AsString()
			binding.TargetsByProgram[programIndex] = append(binding.TargetsByProgram[programIndex], sourcePath)
			storeSourceTargetMapping(binding.LintTargetBySourcePath, sourcePath, target.CanonicalPath, target)
		}
	}
	return nil
}

func finalizeResult(binding *LoadResult) {
	for i := range binding.TargetsByProgram {
		sort.Strings(binding.TargetsByProgram[i])
		if i < len(binding.Programs) && binding.Programs[i] != nil && binding.Programs[i].HasReclaimableCheckerPool() {
			binding.Programs[i].ConfigureReclaimableTargets(len(binding.TargetsByProgram[i]), binding.TargetsByProgram[i])
		}
	}
	if len(binding.LintTargetBySourcePath) == 0 {
		binding.LintTargetBySourcePath = nil
	}
}

// LoadAPI preserves the API's compatibility Program admission behavior while
// returning only unified Programs to the caller.
func (s *Session) LoadAPI(
	set ProjectSet,
	plan target.Plan,
	currentDirectory string,
	singleThreaded bool,
) (LoadResult, error) {
	if err := s.validate(); err != nil {
		return LoadResult{}, err
	}
	binding, unbound := s.bindTargetsToProjects(set, plan, singleThreaded)
	cs := hostfs.VFSCaseSensitivity(s.FS())
	groups := groupUnboundTargets(unbound, currentDirectory, cs)
	sharedFSCaches := s.sharedFSCacheForProjectSet(set, len(groups))
	defer sharedFSCaches.release()
	if err := s.appendCompatibilityProgramsWithOptions(&binding, groups, currentDirectory, singleThreaded, unboundSnapshotsReadWrite, sharedFSCaches); err != nil {
		return LoadResult{}, err
	}
	if s.reuseASTsEnabled() {
		s.retainPrograms(binding.Programs)
	}
	finalizeResult(&binding)
	return binding, nil
}

func allRootsSupportedByParser(targets []target.File, cs tspath.CaseSensitivity) bool {
	options := lintprogram.SourceOnlyCompilerOptions()
	supportedExtensions := tsoptions.GetSupportedExtensionsWithJsonIfResolveJsonModule(options, tspath.AllSupportedExtensions)
	for _, target := range targets {
		if !tspath.HasExtension(target.Path) {
			return false
		}
		fileName := cs.Canonicalize(target.Path)
		supported := false
		for _, extensions := range supportedExtensions {
			if tspath.FileExtensionIsOneOf(fileName, extensions) {
				supported = true
				break
			}
		}
		if !supported {
			return false
		}
	}
	return true
}

// batchResolverCache shares one AST-free *lintprogram.SharedResolver across
// sibling non-universe source-only batches bound to the same filesystem,
// generation/invalidation epoch, current directory, and compiler options,
// avoiding repeated package.json walks and node_modules resolutions across
// 192-file batches while rotating cleanly on InvalidateSourceSnapshots and
// in-generation Session.FS() writes without retaining *sourceGeneration.
type batchResolverCache struct {
	mu         sync.Mutex
	version    batchResolverVersion
	minVersion batchResolverVersion
	fs         vfs.FS
	cwd        tspath.RootedDirectoryPath
	options    *core.CompilerOptions
	resolver   *lintprogram.SharedResolver
	closed     bool
}

func isComparableFS(fs vfs.FS) bool {
	return fs != nil && reflect.ValueOf(fs).Comparable()
}

func sameComparableFS(left, right vfs.FS) bool {
	if left == nil || right == nil {
		return left == right
	}
	leftVal, rightVal := reflect.ValueOf(left), reflect.ValueOf(right)
	if leftVal.Type() != rightVal.Type() {
		return false
	}
	if !leftVal.Comparable() || !rightVal.Comparable() {
		return false
	}
	return left == right
}

func cloneCompilerOptionsForCache(options *core.CompilerOptions) *core.CompilerOptions {
	if options == nil {
		return nil
	}
	cloned := options.Clone()
	cloned.CustomConditions = slices.Clone(options.CustomConditions)
	cloned.Lib = slices.Clone(options.Lib)
	cloned.ModuleSuffixes = slices.Clone(options.ModuleSuffixes)
	cloned.Plugins = slices.Clone(options.Plugins)
	cloned.RootDirs = slices.Clone(options.RootDirs)
	cloned.TypeRoots = slices.Clone(options.TypeRoots)
	cloned.Types = slices.Clone(options.Types)
	if options.Paths != nil {
		paths := options.Paths.Clone()
		for k, v := range options.Paths.Entries() {
			paths.Set(k, slices.Clone(v))
		}
		cloned.Paths = paths
	}
	if options.MaxNodeModuleJsDepth != nil {
		depth := *options.MaxNodeModuleJsDepth
		cloned.MaxNodeModuleJsDepth = &depth
	}
	if options.Checkers != nil {
		checkers := *options.Checkers
		cloned.Checkers = &checkers
	}
	return cloned
}

func (c *batchResolverCache) get(
	host compiler.CompilerHost,
	options *core.CompilerOptions,
	version batchResolverVersion,
) *lintprogram.SharedResolver {
	if c == nil || host == nil || options == nil || version.writeInFlight() {
		return nil
	}
	fs := host.FS()
	var cwd tspath.RootedDirectoryPath
	if h, ok := host.(interface {
		GetCurrentDirectory() tspath.RootedDirectoryPath
	}); ok {
		cwd = h.GetCurrentDirectory()
	}
	if isNilFS(fs) || cwd == "" || !isComparableFS(fs) {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	if version.olderThan(c.minVersion) {
		// Do not regress the shared cache to an older generation or write
		// epoch under concurrent Load() + InvalidateSourceSnapshots()/WriteFile().
		return nil
	}
	if c.resolver != nil && c.version == version && sameComparableFS(c.fs, fs) && c.cwd == cwd && options.Equals(c.options) {
		return c.resolver
	}
	clonedOptions := cloneCompilerOptionsForCache(options)
	built, err := lintprogram.NewSharedResolver(lintprogram.SharedResolverOptions{
		FS:               fs,
		CurrentDirectory: cwd.AsString(),
		CompilerOptions:  clonedOptions,
	})
	if err != nil {
		return nil
	}
	c.version = version
	c.minVersion = c.minVersion.mergeMax(version)
	c.fs = fs
	c.cwd = cwd
	c.options = clonedOptions
	c.resolver = built
	return built
}

// evict removes resolver if it is still the active cached entry and advances
// minVersion to observed so concurrent batches carrying an older version
// cannot repopulate the shared cache after an overlapping write or
// InvalidateSourceSnapshots().
func (c *batchResolverCache) evict(resolver *lintprogram.SharedResolver, observed batchResolverVersion) {
	if c == nil || resolver == nil {
		return
	}
	c.mu.Lock()
	c.minVersion = c.minVersion.mergeMax(observed)
	if c.resolver == resolver {
		c.version = batchResolverVersion{}
		c.fs = nil
		c.cwd = ""
		c.options = nil
		c.resolver = nil
	}
	c.mu.Unlock()
}

func (c *batchResolverCache) release() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.version = batchResolverVersion{}
	c.minVersion = batchResolverVersion{}
	c.fs = nil
	c.cwd = ""
	c.options = nil
	c.resolver = nil
	c.closed = true
	c.mu.Unlock()
}

// sharedFSCacheState shares one AST-free *lintprogram.SharedFSCache across
// sibling Programs (configured projects, streamed unbound batches, and
// compatibility programs) constructed while observing the same immutable
// filesystem generation. It rotates cleanly on InvalidateSourceSnapshots and
// in-generation Session.FS() writes, refuses sharing while a write is in
// flight, and drops all references once released.
type sharedFSCacheState struct {
	mu         sync.Mutex
	version    batchResolverVersion
	minVersion batchResolverVersion
	fs         vfs.FS
	cache      *lintprogram.SharedFSCache
	closed     bool
}

func (c *sharedFSCacheState) get(
	fs vfs.FS,
	version batchResolverVersion,
) *lintprogram.SharedFSCache {
	if c == nil || isNilFS(fs) || !isComparableFS(fs) || version.writeInFlight() {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	if version.olderThan(c.minVersion) {
		// Do not regress the shared cache to an older generation or write
		// epoch under concurrent Load() + InvalidateSourceSnapshots()/WriteFile().
		return nil
	}
	if c.cache != nil && c.version == version && sameComparableFS(c.fs, fs) {
		return c.cache
	}
	built := lintprogram.NewSharedFSCache()
	c.version = version
	c.minVersion = c.minVersion.mergeMax(version)
	c.fs = fs
	c.cache = built
	return built
}

// evict removes cache if it is still active (or superseded by observed) and
// advances minVersion to observed so concurrent loads carrying an older
// version cannot repopulate the shared cache after an overlapping write or
// InvalidateSourceSnapshots().
func (c *sharedFSCacheState) evict(cache *lintprogram.SharedFSCache, observed batchResolverVersion) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.minVersion = c.minVersion.mergeMax(observed)
	if (cache != nil && c.cache == cache) || (c.cache != nil && c.version.olderThan(c.minVersion)) {
		c.version = batchResolverVersion{}
		c.fs = nil
		c.cache = nil
	}
	c.mu.Unlock()
}

func (c *sharedFSCacheState) release() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.version = batchResolverVersion{}
	c.minVersion = batchResolverVersion{}
	c.fs = nil
	c.cache = nil
	c.closed = true
	c.mu.Unlock()
}

// sharedFSCacheLease tracks one generation-guarded SharedFSCache acquisition
// across a Program build and evicts the cache if the session's filesystem
// generation, write version, or effective compiler FS changes before completion.
type sharedFSCacheLease struct {
	state         *sharedFSCacheState
	genBefore     *sourceGeneration
	versionBefore batchResolverVersion
	fs            vfs.FS
	cache         *lintprogram.SharedFSCache
}

func (c *sharedFSCacheState) begin(
	gen *sourceGeneration,
	version batchResolverVersion,
	fs vfs.FS,
) sharedFSCacheLease {
	if c == nil || gen == nil || !gen.tracksWrites() {
		return sharedFSCacheLease{}
	}
	if version.writeInFlight() {
		c.evict(nil, version)
		return sharedFSCacheLease{}
	}
	return sharedFSCacheLease{
		state:         c,
		genBefore:     gen,
		versionBefore: version,
		fs:            fs,
		cache:         c.get(fs, version),
	}
}

func (s *Session) beginSharedFSCache(state *sharedFSCacheState) (*sourceGeneration, sharedFSCacheLease) {
	gen := s.refreshSnapshots()
	if state == nil || gen == nil {
		return gen, sharedFSCacheLease{}
	}
	return gen, state.begin(gen, gen.resolverVersion(), gen.compilerFS())
}

func (l sharedFSCacheLease) active() bool {
	return l.cache != nil
}

func (l sharedFSCacheLease) commitWithSnapshot(
	afterGen *sourceGeneration,
	afterVersion batchResolverVersion,
	fsMismatch bool,
) *lintprogram.SharedFSCache {
	if l.cache == nil {
		return nil
	}
	if afterGen != l.genBefore || afterVersion != l.versionBefore || fsMismatch {
		l.state.evict(l.cache, afterVersion)
		return nil
	}
	return l.cache
}

func (l sharedFSCacheLease) commit(s *Session, cp *compiler.Program) *lintprogram.SharedFSCache {
	if l.cache == nil {
		return nil
	}
	afterGen := s.refreshSnapshots()
	afterVersion := afterGen.resolverVersion()
	fsMismatch := cp != nil && (cp.Host() == nil || !sameComparableFS(cp.Host().FS(), l.fs))
	return l.commitWithSnapshot(afterGen, afterVersion, fsMismatch)
}

func (s *Session) sharedFSCacheForProjectSet(set ProjectSet, unboundGroupCount int) *sharedFSCacheState {
	if unboundGroupCount <= 0 {
		return nil
	}
	if set.fsCache != nil {
		gen := s.refreshSnapshots()
		if gen != nil && gen.tracksWrites() {
			version := gen.resolverVersion()
			fs := gen.compilerFS()
			if !version.writeInFlight() && version == set.fsCacheVersion && sameComparableFS(fs, set.fsCacheFS) {
				return &sharedFSCacheState{
					version:    version,
					minVersion: version,
					fs:         fs,
					cache:      set.fsCache,
				}
			}
		}
	}
	if unboundGroupCount > 1 {
		return &sharedFSCacheState{}
	}
	return nil
}

func (s *Session) rootBatchCompilerHost(
	cwd string,
	snapshotMode unboundSnapshotMode,
	cacheASTs bool,
) (*sourceGeneration, compiler.CompilerHost, batchResolverVersion, bool) {
	g := s.refreshSnapshots()
	host := s.context.compilerHostForGeneration(g, cwd)
	if cacheASTs {
		host = hostfs.WithCompilerCaches(host, s.context.parseCache, g.sources)
	} else {
		switch snapshotMode {
		case unboundSnapshotsReadWrite:
			host = hostfs.WithSourceSnapshots(host, g.sources)
		case unboundSnapshotsReadOnly:
			host = hostfs.WithReadOnlySourceSnapshots(host, g.sources)
		}
	}
	return g, host, g.resolverVersion(), g.tracksWrites()
}

func alwaysAllowTarget(target.File) bool {
	return true
}

// allTargetsSatisfyForGroup reports whether every target in group—and any
// target mapped to its exact source path in lintTargetBySourcePath—satisfies
// predicate. Returns false whenever predicate is nil, group is empty, or any
// target returns false.
func allTargetsSatisfyForGroup(
	group []target.File,
	lintTargetBySourcePath map[string]target.File,
	predicate func(target.File) bool,
) bool {
	if predicate == nil || len(group) == 0 {
		return false
	}
	for _, file := range group {
		if !predicate(file) {
			return false
		}
		if len(lintTargetBySourcePath) > 0 {
			if mapped, ok := lintTargetBySourcePath[exactPathID(file.Path)]; ok && mapped != file && !predicate(mapped) {
				return false
			}
		}
	}
	return true
}

func (s *Session) appendRootPrograms(
	binding *LoadResult,
	groups [][]target.File,
	currentDirectory string,
	singleThreaded bool,
) error {
	return s.appendRootProgramsWithOptions(binding, groups, currentDirectory, singleThreaded, unboundSnapshotsReadWrite, false, nil, nil, nil)
}

func (s *Session) appendRootProgramsWithOptions(
	binding *LoadResult,
	groups [][]target.File,
	currentDirectory string,
	singleThreaded bool,
	snapshotMode unboundSnapshotMode,
	lazyModuleResolution bool,
	lazyModuleResolutionForTarget func(target.File) bool,
	skipSourceBinding func(target.File) bool,
	sharedFSCaches *sharedFSCacheState,
) error {
	cacheASTs := s.reuseASTsEnabled()
	// Keep each case-collision group's resolver isolated so case-folded package
	// scopes cannot leak between groups partitioned by groupUnboundTargets.
	for _, group := range groups {
		sort.Slice(group, func(left, right int) bool {
			return group[left].Path < group[right].Path
		})
		lazyResolution := lazyModuleResolution || allTargetsSatisfyForGroup(group, binding.LintTargetBySourcePath, lazyModuleResolutionForTarget)
		skipBinding := allTargetsSatisfyForGroup(group, binding.LintTargetBySourcePath, skipSourceBinding)
		if err := s.appendSortedRootGroupWithCache(binding, group, nil, nil, sharedFSCaches, nil, currentDirectory, singleThreaded, snapshotMode, cacheASTs, lazyResolution, skipBinding); err != nil {
			return err
		}
	}
	return nil
}

// appendSortedRootGroup constructs one source-only root Program from an already
// sorted, case-collision-free slice of targets. Under unboundSnapshotsReadWrite
// (reusable Sessions or mixed plans with pending configured projects), raw
// source bytes are shared through g.sources without retaining bound ASTs; under
// unboundSnapshotsReadOnly, already-captured overlapping snapshots are read
// without inserting new files; under unboundSnapshotsNone, completed batches
// release raw source text along with their ASTs.
func (s *Session) appendSortedRootGroup(
	binding *LoadResult,
	group []target.File,
	universe *lintprogram.RootUniverse,
	sharedResolvers *batchResolverCache,
	sharedFSCaches *sharedFSCacheState,
	knownRootPaths map[tspath.PathKey]string,
	currentDirectory string,
	singleThreaded bool,
	snapshotMode unboundSnapshotMode,
	lazyModuleResolution bool,
	skipBinding bool,
) error {
	return s.appendSortedRootGroupWithCache(
		binding,
		group,
		universe,
		sharedResolvers,
		sharedFSCaches,
		knownRootPaths,
		currentDirectory,
		singleThreaded,
		snapshotMode,
		false,
		lazyModuleResolution,
		skipBinding,
	)
}

func (s *Session) appendSortedRootGroupWithCache(
	binding *LoadResult,
	group []target.File,
	universe *lintprogram.RootUniverse,
	sharedResolvers *batchResolverCache,
	sharedFSCaches *sharedFSCacheState,
	knownRootPaths map[tspath.PathKey]string,
	currentDirectory string,
	singleThreaded bool,
	snapshotMode unboundSnapshotMode,
	cacheASTs bool,
	lazyModuleResolution bool,
	skipBinding bool,
) error {
	rootFileNames := make([]string, len(group))
	for index, target := range group {
		rootFileNames[index] = target.Path
	}
	options := lintprogram.SourceOnlyCompilerOptions()
	var gen *sourceGeneration
	var host compiler.CompilerHost
	var versionBefore batchResolverVersion
	var tracksWrites bool
	if universe == nil || cacheASTs {
		gen, host, versionBefore, tracksWrites = s.rootBatchCompilerHost(currentDirectory, snapshotMode, cacheASTs)
	}
	var sharedResolver *lintprogram.SharedResolver
	var fsLease sharedFSCacheLease
	if universe == nil {
		if sharedResolvers != nil && tracksWrites && !versionBefore.writeInFlight() &&
			!gen.hasCaseInsensitiveOverlayManifest(hostfs.VFSCaseSensitivity(gen.fs())) {
			sharedResolver = sharedResolvers.get(host, options, versionBefore)
		}
		fsLease = sharedFSCaches.begin(gen, versionBefore, host.FS())
	}
	// Resolve imports eagerly during batch construction by default so published
	// Programs stay frozen after Load() returns unless the caller opted into
	// LazyModuleResolution on an immutable filesystem view. If a tracked
	// Session.FS() write or InvalidateSourceSnapshots() overlaps construction,
	// evict the shared resolver and FS cache immediately so stale or mixed
	// entries never leak into sibling batches; callers needing an immutable
	// cross-file snapshot use RootUniverse (whose batches isolate CachedByFS
	// inside universe.cache scoped to rootUniverseSnapshotFS).
	rootProgram, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:        rootFileNames,
		Host:                 host,
		CompilerOptions:      options,
		SingleThreaded:       singleThreaded,
		Universe:             universe,
		SharedResolver:       sharedResolver,
		KnownRootPaths:       knownRootPaths,
		LazyModuleResolution: lazyModuleResolution,
		SkipBinding:          skipBinding && universe == nil,
	})
	var sharedFS *lintprogram.SharedFSCache
	if universe == nil && (sharedResolver != nil || fsLease.active()) {
		afterGen := s.refreshSnapshots()
		afterVersion := afterGen.resolverVersion()
		fsMismatch := fsLease.active() && !sameComparableFS(afterGen.compilerFS(), fsLease.fs)
		if sharedResolver != nil && (afterGen != gen || afterVersion != versionBefore || fsMismatch) {
			sharedResolvers.evict(sharedResolver, afterVersion)
		}
		sharedFS = fsLease.commitWithSnapshot(afterGen, afterVersion, fsMismatch)
	}
	if err != nil {
		return err
	}
	if sharedFS != nil {
		rootProgram = rootProgram.WithSharedFSCache(sharedFS)
	}
	binding.Programs = append(binding.Programs, rootProgram)
	files := rootProgram.SourceFiles()
	targets := make([]string, len(files))
	for index, file := range files {
		targets[index] = file.FileName().AsString()
	}
	binding.TargetsByProgram = append(binding.TargetsByProgram, targets)
	return nil
}

// LoadCLI binds targets into one backend-agnostic Program sequence. Supported
// project-external roots use the native parser/binder facade; roots that the
// facade cannot admit retain the compatibility compiler behavior internally.
func (s *Session) LoadCLI(
	set ProjectSet,
	plan target.Plan,
	currentDirectory string,
	singleThreaded bool,
) (LoadResult, error) {
	if err := s.validate(); err != nil {
		return LoadResult{}, err
	}
	binding, unbound := s.bindTargetsToProjects(set, plan, singleThreaded)
	cs := hostfs.VFSCaseSensitivity(s.FS())
	groups := groupUnboundTargets(unbound, currentDirectory, cs)
	sharedFSCaches := s.sharedFSCacheForProjectSet(set, len(groups))
	defer sharedFSCaches.release()
	if !allRootsSupportedByParser(unbound, cs) {
		if err := s.appendCompatibilityProgramsWithOptions(&binding, groups, currentDirectory, singleThreaded, unboundSnapshotsReadWrite, sharedFSCaches); err != nil {
			return LoadResult{}, err
		}
	} else {
		if !s.reuseASTsEnabled() {
			// Project ASTs that were parsed while building broad tsconfigs but retained
			// by no current compiler Program are evicted before root parsing. The root
			// backend shares source snapshots, not bound compiler AST objects.
			s.retainCompilerPrograms(binding.compilerPrograms)
		}
		if err := s.appendRootProgramsWithOptions(&binding, groups, currentDirectory, singleThreaded, unboundSnapshotsReadWrite, set.lazyModuleResolution, set.lazyModuleResolutionForTarget, set.skipSourceBinding, sharedFSCaches); err != nil {
			return LoadResult{}, err
		}
		if s.reuseASTsEnabled() {
			s.retainPrograms(binding.Programs)
		}
		finalizeResult(&binding)
		return binding, nil
	}
	if s.reuseASTsEnabled() {
		s.retainPrograms(binding.Programs)
	} else {
		s.retainCompilerPrograms(binding.compilerPrograms)
	}
	finalizeResult(&binding)
	return binding, nil
}
