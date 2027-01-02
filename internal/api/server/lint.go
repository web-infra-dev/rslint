package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	api "github.com/web-infra-dev/rslint/internal/api"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/discovery"
	configLint "github.com/web-infra-dev/rslint/internal/config/lint"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/linter"
	lintLoader "github.com/web-infra-dev/rslint/internal/linter/loader"
	"github.com/web-infra-dev/rslint/internal/program/loader"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rules"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
)

func (h *Handler) handleLint(ctx context.Context, req api.LintRequest, dispatch linter.EslintPluginDispatcher, requester api.Requester) (*api.LintResponse, error) {

	// Resolve the working directory WITHOUT os.Chdir: this is a long-lived,
	// reused --api process, so mutating the process-global cwd would leak
	// across requests (and race a future concurrent mode). Everything
	// downstream (resolveRequestPath / config resolution / CreateCompilerHost /
	// CreateProgram) takes this directory explicitly, so a local var suffices.
	currentDirectory := req.WorkingDirectory
	if currentDirectory == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("error getting current directory: %w", err)
		}
		currentDirectory = cwd
	}
	currentDirectory = tspath.NormalizePath(currentDirectory)

	// Create filesystem (shared with CLI and LSP).
	fs := projectfs.NewCachedDiskFS()
	programBaseFS := fs
	var allowedFiles []string
	seenAllowedFiles := make(map[string]struct{})

	resolveRequestPath := func(filePath string) string {
		if tspath.PathIsAbsolute(filePath) {
			return tspath.NormalizePath(filePath)
		}
		return tspath.ResolvePath(currentDirectory, filePath)
	}
	if req.Patterns != nil && (req.Files != nil || req.CanonicalFiles != nil || req.FileScanDirectories != nil ||
		(req.ConfigDiscovery != nil && (req.ConfigDiscovery.Directories != nil || req.ConfigDiscovery.ExplicitFiles != nil))) {
		return nil, errors.New("patterns and exact-file expansion metadata are mutually exclusive")
	}
	if len(req.CanonicalFiles) > 0 && len(req.CanonicalFiles) != len(req.Files) {
		return nil, errors.New("canonicalFiles must be parallel to files")
	}
	canonicalPaths := make(map[string]string, len(req.CanonicalFiles))
	for index, canonicalPath := range req.CanonicalFiles {
		filePath := resolveRequestPath(req.Files[index])
		canonicalPath = resolveRequestPath(canonicalPath)
		canonicalPaths[rslintconfig.ExactPathID(filePath)] = canonicalPath
		canonicalPaths[rslintconfig.ExactPathID(canonicalPath)] = canonicalPath
	}

	addAllowedFile := func(filePath string) string {
		normalizedPath := resolveRequestPath(filePath)
		if _, exists := seenAllowedFiles[normalizedPath]; exists {
			return normalizedPath
		}
		seenAllowedFiles[normalizedPath] = struct{}{}
		allowedFiles = append(allowedFiles, normalizedPath)
		return normalizedPath
	}

	if req.Files != nil || req.Patterns != nil {
		allowedFiles = make([]string, 0, len(req.Files)+len(req.FileContents))
		for _, filePath := range req.Files {
			addAllowedFile(filePath)
		}
	}
	// Apply file contents if provided. Resolve collisions in a single pass
	// without sorting unique overlays or indexing req.Files unless a collision
	// actually occurs: exact `req.Files` spellings win first, then
	// already-normalized paths, then lexicographical raw key order.
	var directFileContents map[string]string
	if len(req.FileContents) > 0 {
		if allowedFiles == nil {
			allowedFiles = make([]string, 0, len(req.FileContents))
		}
		var exactRequestedFiles map[string]struct{}
		rankForKey := func(rawKey string, normalized string) int {
			if len(req.Files) > 0 && exactRequestedFiles == nil {
				exactRequestedFiles = make(map[string]struct{}, len(req.Files))
				for _, filePath := range req.Files {
					exactRequestedFiles[filePath] = struct{}{}
				}
			}
			if _, isExactRequest := exactRequestedFiles[rawKey]; isExactRequest {
				return 0
			}
			if rawKey == normalized {
				return 1
			}
			return 2
		}
		directFileContents = make(map[string]string, len(req.FileContents))
		winningRawKey := make(map[string]string, len(req.FileContents))
		for k, v := range req.FileContents {
			normalizedPath := resolveRequestPath(k)
			// Preserve the low-level IPC contract: when Files is omitted,
			// FileContents supplies the in-memory target set. When Files is
			// present, FileContents is overlay-only dependency/config data and
			// must not widen the explicit lint target set.
			if req.Files == nil && req.Patterns == nil {
				addAllowedFile(normalizedPath)
			}
			if prevKey, exists := winningRawKey[normalizedPath]; exists {
				newRank := rankForKey(k, normalizedPath)
				prevRank := rankForKey(prevKey, normalizedPath)
				if newRank > prevRank || (newRank == prevRank && k >= prevKey) {
					continue
				}
			}
			directFileContents[normalizedPath] = v
			winningRawKey[normalizedPath] = k
		}
	}

	if len(req.Config) > 0 && req.ConfigDiscovery != nil {
		return nil, errors.New("config and configDiscovery are mutually exclusive")
	}

	// Config is the current low-level already-resolved config. High-level native
	// API callers instead send ConfigDiscovery: Go discovers ownership and asks
	// the host to evaluate only the staged candidate frontier.
	var rslintConfig rslintconfig.RslintConfig
	if len(req.Config) > 0 {
		if err := json.Unmarshal(req.Config, &rslintConfig); err != nil {
			return nil, fmt.Errorf("invalid config: %w", err)
		}
		if err := rslintconfig.ValidateConfig(rslintConfig); err != nil {
			return nil, fmt.Errorf("invalid config: %w", err)
		}
	}
	configDirectory := req.ConfigDirectory
	if configDirectory == "" {
		configDirectory = currentDirectory
	}
	configDirectory = tspath.NormalizePath(configDirectory)
	// Inline API config has no module directory. Its matching/path base can
	// differ from the invocation cwd and must not become the discovery root.
	if len(rslintConfig) > 0 {
		rslintConfig = rslintconfig.ConfigWithResolvedBasePaths(
			rslintConfig,
			configDirectory,
		)
	}
	if len(directFileContents) > 0 {
		// Clone before addEquivalentFileContentPaths mutates the map in place so
		// directFileContents keeps only caller-supplied keys for program overlay
		// construction and binding reconciliation.
		discoveryFileContents := maps.Clone(directFileContents)
		addEquivalentFileContentPaths(discoveryFileContents, configDirectory, currentDirectory, fs, canonicalPaths)
		fs = hostfs.NewTypedOverlayVFS(fs, discoveryFileContents).Snapshot()
	}
	var inputDirectories, globRoots []string
	scanDirectories := make(map[string][]string)
	if req.Patterns != nil {
		// Raw patterns enumerate the request's filesystem. FileContents remains
		// a read overlay, including unselected dependencies and virtual exact
		// targets; it does not add entries to the pattern-search namespace.
		selection, err := target.SelectInputs(ctx, programBaseFS, currentDirectory, req.Patterns)
		if err != nil {
			return nil, fmt.Errorf("select lint inputs: %w", err)
		}
		allowedFiles = selection.Files
		inputDirectories, globRoots = selection.Directories, selection.GlobRoots
		scanDirectories = selection.ScanDirectories
	}
	if req.FileScanDirectories != nil && len(req.FileScanDirectories) != len(req.Files) {
		return nil, errors.New("fileScanDirectories must be parallel to files")
	}
	explicitFiles := make(map[string]bool)
	seenGlobRoots := make(map[string]bool)
	// Duplicate exact paths contribute a union of scan entries. A literal
	// occurrence still overrides every scanned occurrence below.
	type scanEntry struct{ file, root string }
	seenScanEntries := make(map[scanEntry]bool)
	for index, path := range req.Files {
		path = resolveRequestPath(path)
		if req.FileScanDirectories != nil {
			if req.FileScanDirectories[index] == nil {
				explicitFiles[path] = true
			} else {
				roots := scanDirectories[path]
				if roots == nil {
					// Empty means no scan origins; nil would borrow every containing root.
					roots = make([]string, 0, len(req.FileScanDirectories[index]))
				}
				for _, root := range req.FileScanDirectories[index] {
					root = resolveRequestPath(root)
					entry := scanEntry{path, root}
					if !seenScanEntries[entry] {
						seenScanEntries[entry] = true
						roots = append(roots, root)
					}
					if !seenGlobRoots[root] {
						seenGlobRoots[root] = true
						globRoots = append(globRoots, root)
					}
				}
				scanDirectories[path] = roots
			}
		}
	}
	identityFS := fs
	if len(canonicalPaths) > 0 {
		fs = &canonicalPathVFS{FS: fs, canonicalPaths: canonicalPaths}
	}
	var (
		configMap              map[string]rslintconfig.RslintConfig
		configTargetScopes     map[string]target.OwnerScope
		catalogPlugins         []rslintconfig.EslintPluginEntry
		pluginConfigKeyByOwner map[string]string
		gitPolicy              *rslintconfig.GitPolicy
		pathSpaces             *rslintconfig.PathSpaceSnapshot
	)
	var targetFiles []rslintconfig.PathIdentity
	if allowedFiles != nil {
		targetFiles = make([]rslintconfig.PathIdentity, 0, len(allowedFiles))
		for _, path := range allowedFiles {
			identity := rslintconfig.FreezeFileIdentity(path, identityFS)
			if canonicalPath := canonicalPaths[rslintconfig.ExactPathID(path)]; canonicalPath != "" {
				// The host's file hint is independent of the containing directory.
				identity.CanonicalPath = canonicalPath
			}
			targetFiles = append(targetFiles, identity)
		}
	}
	targetDirectories := rslintconfig.ResolveDirectoryIdentities(inputDirectories, fs)
	discoveryDirectories := append([]rslintconfig.DirectoryIdentity(nil), targetDirectories...)
	discoveryDirectories = append(discoveryDirectories, rslintconfig.ResolveDirectoryIdentities(globRoots, fs)...)
	var recursiveDirectories []rslintconfig.DirectoryIdentity
	limitDirectoryWalk := len(globRoots) > 0
	if limitDirectoryWalk {
		recursiveDirectories = targetDirectories
	}
	if req.ConfigDiscovery != nil {
		for _, directory := range req.ConfigDiscovery.Directories {
			discoveryDirectories = append(discoveryDirectories, rslintconfig.ResolveDirectoryIdentities([]string{resolveRequestPath(directory)}, fs)...)
		}
		limitDirectoryWalk = limitDirectoryWalk || len(req.ConfigDiscovery.Directories) > 0
		if len(req.ConfigDiscovery.ExplicitFiles) > 0 {
			if len(req.ConfigDiscovery.ExplicitFiles) != len(req.Files) {
				return nil, errors.New("configDiscovery.explicitFiles must be parallel to files")
			}
			if req.FileScanDirectories == nil {
				for index, path := range req.Files {
					path = resolveRequestPath(path)
					if req.ConfigDiscovery.ExplicitFiles[index] {
						explicitFiles[path] = true
					} else {
						scanDirectories[path] = nil
					}
				}
			}
		}
	}
	for path := range explicitFiles {
		delete(scanDirectories, path)
	}
	var discoveryFiles []discovery.DiscoveryFile
	if targetFiles != nil {
		discoveryFiles = make([]discovery.DiscoveryFile, 0, len(targetFiles))
	}
	for _, identity := range targetFiles {
		roots, scanned := scanDirectories[identity.Path]
		discoveryFiles = append(discoveryFiles, discovery.DiscoveryFile{
			PathIdentity: identity, Explicit: !scanned, ScanDirectories: roots,
		})
	}
	if req.ConfigDiscovery == nil && (req.Patterns != nil || req.FileScanDirectories != nil) {
		// Inline arrays use the same discovery scope without a module loader.
		catalog, err := discovery.LoadExplicitConfig(ctx, fs, nil, discovery.ExplicitConfigRequest{
			CWD:                       currentDirectory,
			Config:                    append(rslintconfig.RslintConfig{}, rslintConfig...),
			ConfigDirectory:           configDirectory,
			TargetFiles:               discoveryFiles,
			TargetDirectories:         discoveryDirectories,
			RecursiveDirectories:      recursiveDirectories,
			LimitDirectoryWalkToFiles: limitDirectoryWalk,
		})
		if err != nil {
			return nil, fmt.Errorf("resolve inline config inputs: %w", err)
		}
		gitPolicy, pathSpaces, targetFiles = catalog.GitPolicy, catalog.PathSpaces, catalog.TargetFiles
	}
	if configDiscovery := req.ConfigDiscovery; configDiscovery != nil {
		if requester == nil {
			return nil, errors.New("configDiscovery requires a bidirectional API host")
		}
		var overrideConfig rslintconfig.RslintConfig
		if len(configDiscovery.OverrideConfig) > 0 {
			if err := json.Unmarshal(configDiscovery.OverrideConfig, &overrideConfig); err != nil {
				return nil, fmt.Errorf("invalid configDiscovery.overrideConfig: %w", err)
			}
			if err := rslintconfig.ValidateConfig(overrideConfig); err != nil {
				return nil, fmt.Errorf("invalid configDiscovery.overrideConfig: %w", err)
			}
			overrideConfig = rslintconfig.ConfigWithAuthoredPathBase(overrideConfig, currentDirectory)
		}
		discoveryRequest := discovery.ConfigDiscoveryRequest{
			CWD:                       currentDirectory,
			Files:                     discoveryFiles,
			Directories:               discoveryDirectories,
			RecursiveDirectories:      recursiveDirectories,
			FallbackConfig:            rslintconfig.ConfigWithResolvedBasePaths(overrideConfig, currentDirectory),
			Fresh:                     true,
			LimitDirectoryWalkToFiles: limitDirectoryWalk,
			ImplicitCWD:               allowedFiles == nil && len(discoveryDirectories) == 0,
		}

		loader := &apiConfigModuleLoader{
			requester:      requester,
			overrideConfig: overrideConfig,
		}
		var configCatalog *discovery.ConfigCatalog
		var err error
		if configDiscovery.ExplicitConfigPath != "" {
			configCatalog, err = discovery.LoadExplicitConfig(
				ctx,
				fs,
				loader,
				discovery.ExplicitConfigRequest{
					CWD:                       currentDirectory,
					ConfigPath:                resolveRequestPath(configDiscovery.ExplicitConfigPath),
					TargetFiles:               discoveryRequest.Files,
					TargetDirectories:         discoveryRequest.Directories,
					RecursiveDirectories:      discoveryRequest.RecursiveDirectories,
					LimitDirectoryWalkToFiles: discoveryRequest.LimitDirectoryWalkToFiles,
					Fresh:                     true,
				},
			)
		} else {
			configCatalog, err = discovery.DiscoverAutomatic(ctx, fs, loader, discoveryRequest)
		}
		if err != nil {
			return nil, fmt.Errorf("discover config catalog: %w", err)
		}
		if failure := configCatalog.AllConfigsFailedError(); failure != nil {
			return nil, fmt.Errorf("discover config catalog: %w", failure)
		}
		gitPolicy = configCatalog.GitPolicy
		pathSpaces = configCatalog.PathSpaces
		targetFiles = configCatalog.TargetFiles
		if targetFiles == nil {
			targetDirectories = configCatalog.TargetDirectories
		}
		if len(configCatalog.Failures) > 0 {
			printConfigDiscoveryFailures(configCatalog.Failures)
		}
		if len(configCatalog.EslintPlugins) > 0 {
			if capabilityRequester, ok := requester.(api.PeerCapabilityRequester); ok &&
				!capabilityRequester.PeerSupportsCapability(api.CapabilityReversePluginLint) {
				return nil, errors.New("API peer does not advertise reversePluginLint capability required by discovered ESLint plugins")
			}
		}

		if len(configCatalog.Configs) > 0 {
			configDirectories := configCatalog.ConfigDirectories()
			if len(configDirectories) == 1 && configCatalog.Explicit {
				// overrideConfigFile is invocation-wide. A hierarchical config map
				// would have no owner for a requested file outside cwd and would
				// incorrectly drop it, even though explicit flat-config semantics say
				// the selected module governs the complete supplied target set.
				configDirectory = configDirectories[0]
				rslintConfig = append(rslintconfig.RslintConfig(nil), configCatalog.Configs[configDirectory]...)
				pluginConfigKeyByOwner = map[string]string{configDirectory: configDirectory}
			} else {
				configMap = make(map[string]rslintconfig.RslintConfig, len(configCatalog.Configs))
				pluginConfigKeyByOwner = make(map[string]string, len(configCatalog.Configs))
			}
			for ownerDirectory, entries := range configCatalog.Configs {
				if configMap == nil {
					continue
				}
				configMap[ownerDirectory] = append(rslintconfig.RslintConfig(nil), entries...)
				pluginConfigKeyByOwner[ownerDirectory] = ownerDirectory
			}
			if configMap != nil {
				configTargetScopes = configCatalog.Scopes
			}
		} else {
			// No JS candidate is a valid API state: lint with override entries (or
			// syntax-only with an empty config).
			rslintConfig = rslintconfig.ConfigWithResolvedBasePaths(
				overrideConfig,
				currentDirectory,
			)
			configDirectory = currentDirectory
		}
		catalogPlugins = configCatalog.EslintPlugins
	}

	if gitPolicy == nil {
		if targetFiles == nil {
			targetDirectories = rslintconfig.ResolveDirectoryIdentities([]string{currentDirectory}, fs)
		}
		gitPolicy = rslintconfig.CollectGitPolicy(rslintConfig, configDirectory, fs, targetFiles, targetDirectories)
	}
	pluginEntries := append([]rslintconfig.EslintPluginEntry(nil), catalogPlugins...)
	for _, plugin := range req.EslintPlugins {
		pluginEntries = append(pluginEntries, rslintconfig.EslintPluginEntry{
			Prefix:    plugin.Prefix,
			RuleNames: append([]string(nil), plugin.RuleNames...),
		})
	}
	ruleCatalog, shadowedPluginRules := rules.All().ForESLintPlugins(pluginEntries)
	var optionErrors []rslintconfig.ResolvedRuleOptionsError
	configMap, rslintConfig, optionErrors = rslintconfig.ValidateResolvedRuleOptions(configMap, rslintConfig, ruleCatalog)
	if len(optionErrors) > 0 {
		messages := make([]string, len(optionErrors))
		for index, optionError := range optionErrors {
			messages[index] = optionError.Error()
		}
		return nil, fmt.Errorf("invalid rule options:\n%s", strings.Join(messages, "\n"))
	}
	reportShadowedPluginRules(shadowedPluginRules)

	responsePathBase := configDirectory
	if req.ConfigDiscovery != nil {
		// ConfigDiscovery is the high-level API: request and response paths use
		// WorkingDirectory even when an explicitly selected config lives elsewhere.
		// The low-level Config API keeps its ConfigDirectory-relative contract.
		responsePathBase = currentDirectory
	}
	var responsePathBaseDir tspath.RootedDirectoryPath
	if rootedBase, ok := tspath.TryRootedPathFromAbsolute(responsePathBase); ok {
		responsePathBaseDir = tspath.RootedDirectoryPathFromPath(rootedBase)
	}

	// Resolve the exact lint target set and load one unified Program sequence.
	// Selected files outside configured projects (the typical lintText/lintFiles
	// in-memory file) are represented by source-only Programs. Native discovery
	// can supply a hierarchical
	// configMap; low-level config and explicit overrideConfigFile requests remain
	// invocation-wide single-config paths.
	// The --api path never runs the type-check phase (RunLinterOptions.TypeCheck
	// stays false), so there is no per-program type-check skip mask to build.
	if pathSpaces != nil {
		configsForBases := configMap
		if configsForBases == nil {
			configsForBases = map[string]rslintconfig.RslintConfig{configDirectory: rslintConfig}
		}
		pathSpaces = pathSpaces.WithConfigBases(configsForBases, fs)
	}
	targetPlan, err := target.Resolve(target.Request{
		ConfigMap:       configMap,
		Config:          rslintConfig,
		ConfigDirectory: configDirectory,
		ScanRoot:        currentDirectory,
		OwnerScopes:     configTargetScopes,
		FS:              fs,
		Files:           targetFiles,
		ScanDirectories: scanDirectories,
		Directories:     targetDirectories,
		GitPolicy:       gitPolicy,
		PathSpaces:      pathSpaces,
	})
	if err != nil {
		return nil, fmt.Errorf("resolve lint targets: %w", err)
	}
	configResolver := configLint.NewResolver(configLint.ResolverOptions{
		ConfigsByOwner:       configMap,
		Config:               rslintConfig,
		ConfigDirectory:      configDirectory,
		DefaultRootDirectory: currentDirectory,
		Catalog:              ruleCatalog,
		PathSpaces:           targetPlan.PathSpaces(),
		GitPolicy:            targetPlan.GitPolicy(),
		FS:                   fs,
	})
	projectPolicies, err := configResolver.ProjectPolicies(targetPlan.Files, false)
	if err != nil {
		return nil, err
	}
	projectConfigs := configMap
	if projectConfigs == nil {
		projectConfigs = map[string]rslintconfig.RslintConfig{configDirectory: rslintConfig}
	}
	projectRequest := loader.ProjectBuildRequest{
		Configs:                       projectConfigs,
		Targets:                       targetPlan,
		Policies:                      projectPolicies,
		Scope:                         loader.Targeted,
		OneShot:                       !req.Fix,
		RightSizeCheckerPools:         true,
		ReclaimCheckers:               true,
		LazyModuleResolutionForTarget: configResolver.LazyModuleResolutionPredicate(),
	}
	if !req.IncludeEncodedSourceFiles {
		projectRequest.SkipSourceBinding = configResolver.SkipSourceBindingPredicate()
	}
	// Keep exact request buffers above physical IO projection, including when
	// callers supply different contents under two spellings of the same file.
	// Discovery uses its composed view; Program caches see this final view.
	frozenSourceFS, err := loader.WithFrozenIO(programBaseFS, targetPlan.PathSpaces(), targetPlan.Files)
	if err != nil {
		return nil, err
	}
	if len(canonicalPaths) > 0 {
		frozenSourceFS = &canonicalPathVFS{FS: frozenSourceFS, canonicalPaths: canonicalPaths}
	}
	var initialOverlay programOverlay
	var overlayBuilt bool
	var initialOverlayFS *hostfs.OverlayVFS
	sourceFS := frozenSourceFS
	if len(directFileContents) > 0 {
		initialOverlay = buildProgramOverlay(
			directFileContents,
			targetPlan.Files,
			programBaseFS,
			configDirectory,
			currentDirectory,
			canonicalPaths,
			req.Fix,
		)
		overlayBuilt = true
		if len(initialOverlay.files) > 0 {
			initialOverlayFS = hostfs.NewTypedOverlayVFS(frozenSourceFS, initialOverlay.files)
			if req.Fix {
				initialOverlay.readTracker = newTrackingOverlayVFS(initialOverlayFS, frozenSourceFS)
				initialOverlayFS = initialOverlay.readTracker.OverlayVFS
				sourceFS = initialOverlay.readTracker
			} else {
				initialOverlayFS = initialOverlayFS.Snapshot()
				sourceFS = initialOverlayFS
			}
		}
	}
	if h != nil && h.wrapSourceFS != nil {
		sourceFS = h.wrapSourceFS(sourceFS)
	}
	var programSession *loader.Session
	if req.Fix {
		programSession = loader.NewOverlaySession(sourceFS)
		programSession.EnableASTReuse()
	} else {
		programSession = loader.NewSession(sourceFS)
	}
	var releaseProgramSessionOnce sync.Once
	releaseProgramSession := func() {
		releaseProgramSessionOnce.Do(func() {
			programSession.ReleaseBuildCache()
			programSession.InvalidateSourceSnapshots()
		})
	}
	defer releaseProgramSession()
	// A plain API lint only needs type information when at least one target is
	// selected. The stable target/config plan is reused while each source
	// snapshot gets a fresh request-local Program generation.
	buildBindingFor := func(session *loader.Session, buildReq loader.ProjectBuildRequest, plan target.Plan, retainCache bool, invalidateSnapshots bool) (loader.LoadResult, error) {
		if !retainCache {
			defer func() {
				session.ReleaseBuildCache()
				if invalidateSnapshots {
					session.InvalidateSourceSnapshots()
				}
			}()
		}
		projects, buildErr := session.BuildProjects(buildReq)
		if buildErr != nil {
			return loader.LoadResult{}, buildErr
		}
		return session.LoadCLI(projects, plan, configDirectory, false)
	}
	buildBinding := func(session *loader.Session) (loader.LoadResult, error) {
		return buildBindingFor(session, projectRequest, targetPlan, true, false)
	}

	var resolvePluginCwd func() (string, error)
	if len(pluginEntries) > 0 {
		var pluginCwdOnce sync.Once
		var pluginCwd string
		var pluginCwdErr error
		resolvePluginCwd = func() (string, error) {
			pluginCwdOnce.Do(func() {
				pluginCwd, pluginCwdErr = resolvePluginWorkingDirectory(req.WorkingDirectory)
				if pluginCwdErr != nil {
					pluginCwdErr = fmt.Errorf("error resolving working directory %q: %w", req.WorkingDirectory, pluginCwdErr)
				}
			})
			return pluginCwd, pluginCwdErr
		}
		if pluginConfigKeyByOwner == nil {
			wireConfigDirectory := req.PluginConfigDirectory
			if wireConfigDirectory == "" {
				wireConfigDirectory = req.ConfigDirectory
			}
			if wireConfigDirectory == "" {
				wireConfigDirectory = configDirectory
			}
			pluginConfigKeyByOwner = map[string]string{configDirectory: wireConfigDirectory}
		}
		if dispatch == nil {
			dispatch = linter.EslintPluginDispatchFunc(func(context.Context, linter.EslintPluginLintRequest) (*linter.EslintPluginLintResult, error) {
				return nil, errors.New("bidirectional pluginLint transport is unavailable")
			})
		}
	}
	var initialSourcePathsByTarget map[string][]string
	var initialReconciledTargets map[string]struct{}
	var recordedInitialTargets bool
	recordInitialTargetSources := func(
		binding loader.LoadResult,
		targetPathForSourcePath func(string) string,
	) {
		for _, sourcePaths := range binding.TargetsByProgram {
			for _, sourcePath := range sourcePaths {
				normSource := tspath.NormalizePath(sourcePath)
				normTarget := tspath.NormalizePath(targetPathForSourcePath(sourcePath))
				if normSource == normTarget {
					continue
				}
				// Targets reconciled with a project-local override keep their
				// competing sourcePath untouched in the shared overlay so other
				// projects continue seeing their own dependency buffer across
				// autofix rounds.
				if _, locallyReconciled := initialReconciledTargets[rslintconfig.ExactPathID(normTarget)]; locallyReconciled {
					continue
				}
				if initialSourcePathsByTarget == nil {
					initialSourcePathsByTarget = make(map[string][]string)
				}
				initialSourcePathsByTarget[normTarget] = append(initialSourcePathsByTarget[normTarget], normSource)
			}
		}
	}
	generationForBinding := func(binding loader.LoadResult, generationFS vfs.FS) linter.Generation {
		if h != nil && h.onGenerationBinding != nil {
			h.onGenerationBinding(len(binding.Programs))
		}
		if h != nil && h.onGenerationPrograms != nil {
			h.onGenerationPrograms(binding.Programs)
		}
		fileConfigResolver := configResolver.WithFrozenSourceMappings(binding.LintTargetBySourcePath, generationFS)
		targetPathForSourcePath := func(sourcePath string) string {
			if lintTarget, bound := fileConfigResolver.TargetForSourcePath(sourcePath); bound {
				return lintTarget.Path
			}
			return sourcePath
		}
		if req.Fix && !recordedInitialTargets {
			recordedInitialTargets = true
			recordInitialTargetSources(binding, targetPathForSourcePath)
		}
		var plugin *linter.PluginGeneration
		if len(pluginEntries) > 0 {
			plugin = &linter.PluginGeneration{
				ResolveCwd: resolvePluginCwd,
				ConfigForFile: eslintPluginConfigResolver{
					lintResolver:           fileConfigResolver,
					pluginConfigKeyByOwner: pluginConfigKeyByOwner,
				}.resolve,
			}
		}
		return linter.Generation{
			Native: linter.NativeGeneration{
				Programs:         binding.Programs,
				TargetsByProgram: binding.TargetsByProgram,
				SingleThreaded:   false, // Don't use single-threaded mode for IPC
				Cwd:              currentDirectory,
				RulesForFile: func(sourceFile *ast.SourceFile) []rule.ConfiguredRule {
					return fileConfigResolver.EnabledRulesForSourcePath(sourceFile.FileName().AsString())
				},
			},
			Target: linter.TargetProjection{
				Path: targetPathForSourcePath,
				ReadText: func(path string, source ast.SourceFileLike) (string, error) {
					return utils.RestoreSourceBOM(generationFS, path, source.Text())
				},
			},
			Plugin: plugin,
		}
	}
	reconcileBinding := func(
		session *loader.Session,
		baseOverlay *hostfs.OverlayVFS,
		readSnapshot func(string) (string, bool),
		readTracker *trackingOverlayVFS,
		binding loader.LoadResult,
		currentDirect map[string]string,
	) (loader.LoadResult, map[string]struct{}, error) {
		if len(currentDirect) == 0 {
			return binding, nil, nil
		}
		sessionFS := session.FS()
		var selectedDirect map[string]struct{}
		var reconciledTargets map[string]struct{}
		for programIndex := range binding.Programs {
			mismatches := findMismatchedProgramTargets(
				binding,
				programIndex,
				currentDirect,
				targetPlan.Files,
				&selectedDirect,
				initialOverlay.protectedCanonical,
				sessionFS,
				len(req.Files) > 0,
			)
			if len(mismatches) == 0 {
				continue
			}
			programTargets := make([]target.File, 0, len(binding.TargetsByProgram[programIndex]))
			seenTarget := make(map[string]struct{}, len(binding.TargetsByProgram[programIndex]))
			for _, sourcePath := range binding.TargetsByProgram[programIndex] {
				lintTarget, ok := binding.LintTargetBySourcePath[sourcePath]
				if !ok {
					lintTarget, ok = target.LookupSourceTarget(binding.LintTargetBySourcePath, sourcePath, sessionFS)
				}
				if !ok {
					continue
				}
				id := rslintconfig.ExactPathID(lintTarget.Path)
				if _, dup := seenTarget[id]; dup {
					continue
				}
				seenTarget[id] = struct{}{}
				programTargets = append(programTargets, lintTarget)
			}
			if len(programTargets) == 0 {
				continue
			}
			if readSnapshot == nil {
				readSnapshot = session.SnapshotReader()
			}
			localFS := newScopedOverrideVFS(
				frozenSourceFS,
				baseOverlay,
				readSnapshot,
				readTracker,
				mismatches,
				currentDirect,
			)
			localSession := session.NewReadThroughASTSession(localFS)
			subPlan := targetPlan
			subPlan.Files = programTargets
			subReq := projectRequest
			subReq.Targets = subPlan
			if h != nil && h.onReconcileRebuild != nil {
				h.onReconcileRebuild()
			}
			reconciled, reconcileErr := func() (loader.LoadResult, error) {
				defer localFS.detachSnapshotReader(sessionFS)
				return buildBindingFor(localSession, subReq, subPlan, false, true)
			}()
			if reconcileErr != nil {
				return loader.LoadResult{}, nil, reconcileErr
			}
			if len(reconciled.Programs) > 0 {
				if h != nil && h.onReconcileProgram != nil {
					h.onReconcileProgram(binding.Programs[programIndex], reconciled.Programs[0])
				}
				originalProgramCount := len(binding.Programs)
				binding.Programs[programIndex] = reconciled.Programs[0]
				binding.TargetsByProgram[programIndex] = reconciled.TargetsByProgram[0]
				for extraIndex := 1; extraIndex < len(reconciled.Programs); extraIndex++ {
					binding.Programs = append(binding.Programs, reconciled.Programs[extraIndex])
					binding.TargetsByProgram = append(binding.TargetsByProgram, reconciled.TargetsByProgram[extraIndex])
				}
				if binding.LintTargetBySourcePath == nil {
					binding.LintTargetBySourcePath = make(map[string]target.File, len(reconciled.LintTargetBySourcePath))
				}
				exactReconciled := make(map[string]struct{}, len(reconciled.LintTargetBySourcePath))
				for _, sourcePaths := range reconciled.TargetsByProgram {
					for _, sourcePath := range sourcePaths {
						exactReconciled[rslintconfig.ExactPathID(sourcePath)] = struct{}{}
					}
				}
				exactOther := make(map[string]struct{})
				for otherIdx, sourcePaths := range binding.TargetsByProgram {
					if otherIdx == programIndex || otherIdx >= originalProgramCount {
						continue
					}
					for _, sourcePath := range sourcePaths {
						exactOther[rslintconfig.ExactPathID(sourcePath)] = struct{}{}
					}
				}
				for key, lintTarget := range reconciled.LintTargetBySourcePath {
					if _, isReconciledExact := exactReconciled[key]; !isReconciledExact {
						if _, isOtherExact := exactOther[key]; isOtherExact {
							continue
						}
					}
					binding.LintTargetBySourcePath[key] = lintTarget
				}
			}
			if reconciledTargets == nil {
				reconciledTargets = make(map[string]struct{}, len(mismatches))
			}
			for _, targetBuf := range mismatches {
				reconciledTargets[rslintconfig.ExactPathID(targetBuf.path)] = struct{}{}
			}
		}
		return binding, reconciledTargets, nil
	}
	provider := &apiGenerationProvider{
		initial: func(context.Context) (linter.Generation, error) {
			if !req.Fix {
				defer releaseProgramSession()
			}
			binding, err := buildBinding(programSession)
			if err != nil {
				return linter.Generation{}, err
			}
			if h != nil && h.beforeReconcileInitial != nil {
				h.beforeReconcileInitial()
			}
			binding, reconciledTargets, err := reconcileBinding(programSession, initialOverlayFS, nil, initialOverlay.readTracker, binding, directFileContents)
			if err != nil {
				return linter.Generation{}, err
			}
			initialReconciledTargets = reconciledTargets
			return generationForBinding(binding, programSession.FS()), nil
		},
		rebuild: func(ctx context.Context, snapshot linter.SourceSnapshot) (linter.Generation, error) {
			if err := ctx.Err(); err != nil {
				return linter.Generation{}, err
			}
			files := snapshot.Files()
			overrides := make(map[string]string, len(files))
			for _, file := range files {
				overrides[tspath.NormalizePath(file.Path)] = file.Text
			}
			if !overlayBuilt {
				protectedCanonical, hasDistinct := buildProtectedCanonical(targetPlan.Files, canonicalPaths)
				initialOverlay = programOverlay{
					protectedCanonical:            protectedCanonical,
					hasDistinctProtectedCanonical: hasDistinct,
				}
				overlayBuilt = true
			}
			roundFiles := initialOverlay.applyOverrides(
				overrides,
				initialSourcePathsByTarget,
				initialOverlayFS,
				programBaseFS,
				frozenSourceFS,
				configDirectory,
				currentDirectory,
			)
			roundOverlayFS := hostfs.NewTypedOverlayVFS(frozenSourceFS, roundFiles)
			roundSession := programSession.WithOverlay(roundOverlayFS)
			roundBinding, rebuildErr := buildBinding(roundSession)
			if rebuildErr != nil {
				return linter.Generation{}, rebuildErr
			}
			if len(initialReconciledTargets) > 0 {
				roundDirect := maps.Clone(directFileContents)
				if roundDirect == nil {
					roundDirect = make(map[string]string, len(overrides))
				}
				for targetPath, text := range overrides {
					if existingKey, _, ok := lookupDirectFileContent(roundDirect, targetPath); ok && existingKey != targetPath {
						roundDirect[existingKey] = text
					}
					roundDirect[targetPath] = text
				}
				roundBinding, _, rebuildErr = reconcileBinding(roundSession, roundOverlayFS, nil, nil, roundBinding, roundDirect)
				if rebuildErr != nil {
					return linter.Generation{}, rebuildErr
				}
			}
			if err := ctx.Err(); err != nil {
				return linter.Generation{}, err
			}
			return generationForBinding(roundBinding, roundSession.FS()), nil
		},
	}
	if !req.Fix {
		provider.loads = func(ctx context.Context) ([]linter.GenerationLoad, error) {
			planReq := projectRequest
			if len(directFileContents) > 0 {
				planReq.RetainBuildCache = true
			}
			loads, err := programSession.PlanLoads(planReq, configDirectory, false)
			if err != nil {
				return nil, err
			}
			if len(directFileContents) > 0 && len(loads) > 0 {
				var beforeReconcile func()
				if h != nil {
					beforeReconcile = h.beforeReconcileLoad
				}
				wrapLoadsWithReconciliation(
					loads,
					programSession,
					beforeReconcile,
					func(binding loader.LoadResult, snapshotReader func(string) (string, bool)) (loader.LoadResult, error) {
						reconciled, _, loadErr := reconcileBinding(
							programSession,
							initialOverlayFS,
							snapshotReader,
							nil,
							binding,
							directFileContents,
						)
						return reconciled, loadErr
					},
				)
			}
			if len(loads) > 0 {
				var remaining atomic.Int32
				remaining.Store(int32(len(loads)))
				for index := range loads {
					loadFn := loads[index].Load
					var finished atomic.Bool
					loads[index].Load = func() (loader.LoadResult, error) {
						defer func() {
							if !finished.Swap(true) && remaining.Add(-1) == 0 {
								releaseProgramSession()
							}
						}()
						return loadFn()
					}
				}
			}
			return lintLoader.GenerationLoads(loads, programSession.FS(), generationForBinding), nil
		}
	}

	demand := linter.ArtifactDemand{
		Native:      rule.EditDemandAll,
		Plugin:      rule.EditDemandAll,
		LintedFiles: true,
		SourceFiles: req.IncludeEncodedSourceFiles,
	}
	policy := linter.ObservationPolicy{
		Demand:        demand,
		Plugin:        linter.PluginConcurrentJoined,
		PluginFailure: linter.PluginKeepPartialWithSynthetic,
	}
	var pipelineRequest linter.PipelineRequest
	if req.Fix {
		pipelineRequest = linter.NewAutofixRequest(
			provider,
			policy,
			linter.AutofixPolicy{
				StableRuleSets:       true,
				VerifyAfterLastRound: true,
				VerificationDemand:   demand,
			},
			dispatch,
		)
	} else {
		pipelineRequest = linter.NewLintRequest(provider, policy, dispatch)
	}
	pipelineResult, err := linter.RunPipeline(ctx, pipelineRequest)
	releaseProgramSession()
	for _, pluginRecord := range pipelineResult.PluginOutcomes() {
		reportEslintPluginDispatchOutcome(linter.EslintPluginDispatchOutcome{
			Notices:       pluginRecord.Notices,
			DispatchError: pluginRecord.DispatchError,
		})
	}
	if err != nil {
		var loadError *linter.GenerationLoadError
		if _, fixing := pipelineResult.AppliedFixes(); !fixing && errors.As(err, &loadError) {
			return nil, loadError.Err
		}
		return nil, fmt.Errorf("error running linter: %w", err)
	}
	diagnostics, complete := pipelineResult.Observation.TakeCompleteDiagnostics()
	if !complete {
		return nil, errors.New("error running linter: API lint returned an incomplete observation")
	}
	lintResult := pipelineResult.Observation.Native.Lint

	// The shared result uses absolute stable target identities. Copy it into the
	// API's caller-visible relative path space only after all producers joined.
	for index := range diagnostics {
		diagnostics[index].FilePath = tspath.ConvertToRelativePath(diagnostics[index].FilePath, responsePathBaseDir, tspath.CaseSensitive)
	}

	// Track every selected target, including syntax-error and zero-rule files,
	// from the prepared plan rather than diagnostic/GetRules side effects.
	sourceFiles := make(map[string]*ast.SourceFile, len(pipelineResult.Observation.Native.Files))
	for _, lintedFile := range pipelineResult.Observation.Native.Files {
		responsePath := tspath.ConvertToRelativePath(lintedFile.Path, responsePathBaseDir, tspath.CaseSensitive)
		sourceFiles[responsePath] = lintedFile.SourceFile
	}

	// The core applies every bounded round to request-local memory and returns a
	// final observation over the resulting source. This adapter maps every
	// successfully fixed file's complete final source into Output; the JS API
	// keeps ownership of any later physical persistence.
	var output map[string]string
	if req.Fix {
		applied, ok := pipelineResult.AppliedFixes()
		if !ok {
			return nil, errors.New("error running linter: API fix did not return an in-memory result")
		}
		if len(applied.FinalSources) > 0 {
			output = make(map[string]string, len(applied.FinalSources))
			for _, source := range applied.FinalSources {
				output[tspath.ConvertToRelativePath(source.Path, responsePathBaseDir, tspath.CaseSensitive)] = source.Text
			}
		}
		if len(output) == 0 {
			output = nil
		}
	}

	linter.StableSortDiagnosticsByFileAndStart(diagnostics)
	diagnosticProjection := projectLintDiagnostics(diagnostics)

	// The files actually linted (target discovery already excluded global
	// ignores and gitignore entries). sourceFiles comes from the prepared plan's
	// complete selected-file projection under each caller-visible target path,
	// relative to configDirectory. This keeps
	// Diagnostic.FilePath, LintedFiles, Output, and EncodedSourceFiles in one path
	// space even when a Program represents a requested symlink target by a
	// different source-file path. Sorted for a deterministic response.
	lintedFiles := make([]string, 0, len(sourceFiles))
	for filePath := range sourceFiles {
		lintedFiles = append(lintedFiles, filePath)
	}
	sort.Strings(lintedFiles)

	// Create response
	response := &api.LintResponse{
		Diagnostics:         diagnosticProjection.diagnostics,
		ErrorCount:          diagnosticProjection.errorCount,
		WarningCount:        diagnosticProjection.warningCount,
		FixableErrorCount:   diagnosticProjection.fixableErrorCount,
		FixableWarningCount: diagnosticProjection.fixableWarningCount,
		// FileCount mirrors the unique caller-visible LintedFiles result set.
		FileCount:   len(lintedFiles),
		RuleCount:   len(lintResult.ExecutedRules),
		LintedFiles: lintedFiles,
		Output:      output,
	}
	// Only include encoded source files if requested
	if req.IncludeEncodedSourceFiles {
		encodedSourceFiles := make(map[string]api.ByteArray)
		for filePath, sourceFile := range sourceFiles {
			encoded, err := api.EncodeAST(sourceFile)

			if err != nil {
				// Log error but don't fail the entire request
				fmt.Fprintf(os.Stderr, "warning: failed to encode source file %s: %v\n", filePath, err)
				continue
			}
			encodedSourceFiles[filePath] = encoded
		}
		response.EncodedSourceFiles = encodedSourceFiles
	}
	return response, nil
}

// resolvePluginWorkingDirectory resolves req.WorkingDirectory into a native
// absolute OS path for ESLint plugins (`PluginGeneration.Cwd`) without altering
// tsgo's normalized `currentDirectory` or response path formatting. Empty input
// returns the kernel's physical cwd (`syscall.Getwd()` on non-Windows, matching
// Node's `process.cwd()` and ESLint's default); explicit absolute paths are
// cleaned verbatim (preserving explicit symlinks and POSIX literal
// backslashes); relative paths anchor at the physical cwd.
func resolvePluginWorkingDirectory(raw string) (string, error) {
	if raw == "" {
		return physicalGetwd()
	}
	if filepath.IsAbs(raw) {
		return filepath.Clean(raw), nil
	}
	base, err := physicalGetwd()
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" {
		if vol := filepath.VolumeName(raw); vol != "" {
			if strings.EqualFold(vol, filepath.VolumeName(base)) {
				return filepath.Join(base, raw[len(vol):]), nil
			}
			return filepath.Abs(raw)
		}
		if len(raw) > 0 && os.IsPathSeparator(raw[0]) {
			if vol := filepath.VolumeName(base); vol != "" {
				return filepath.Clean(vol + raw), nil
			}
		}
	}
	return filepath.Join(base, raw), nil
}

func physicalGetwd() (string, error) {
	if runtime.GOOS != "windows" {
		if wd, err := syscall.Getwd(); err == nil && wd != "" {
			return wd, nil
		}
	}
	return os.Getwd()
}

// wrapLoadsWithReconciliation captures session.SnapshotReader() before any
// planned one-shot load runs so local alias reconciliation still observes the
// initial generation's frozen disk snapshots even after the final configured
// load prunes session snapshots, and clears the pinned reader reference once
// all planned loads finish.
func wrapLoadsWithReconciliation(
	loads []loader.ProgramLoad,
	session *loader.Session,
	beforeReconcile func(),
	reconcile func(loader.LoadResult, func(string) (string, bool)) (loader.LoadResult, error),
) *atomic.Pointer[func(string) (string, bool)] {
	if len(loads) == 0 {
		return nil
	}
	pinned := &atomic.Pointer[func(string) (string, bool)]{}
	if session != nil {
		reader := session.SnapshotReader()
		pinned.Store(&reader)
	}
	var remaining atomic.Int32
	remaining.Store(int32(len(loads)))
	for index := range loads {
		loadFn := loads[index].Load
		var finished atomic.Bool
		loads[index].Load = func() (loader.LoadResult, error) {
			defer func() {
				if !finished.Swap(true) && remaining.Add(-1) == 0 {
					pinned.Store(nil)
					if session != nil {
						session.ReleaseBuildCache()
					}
				}
			}()
			binding, loadErr := loadFn()
			if loadErr != nil {
				return loader.LoadResult{}, loadErr
			}
			if beforeReconcile != nil {
				beforeReconcile()
			}
			var snapshotReader func(string) (string, bool)
			if rp := pinned.Load(); rp != nil {
				snapshotReader = *rp
			}
			return reconcile(binding, snapshotReader)
		}
	}
	return pinned
}
