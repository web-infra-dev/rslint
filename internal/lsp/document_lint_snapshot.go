package lsp

import (
	"net/url"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"

	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/rules"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// documentLintSnapshot freezes every config-sensitive fact for one editor
// operation. Owner selection, project selection, Go rules, plugin rules,
// and fixes must all consume this same target/config pair; none may rediscover
// the target identity from the filesystem mid-operation.
type documentLintSnapshot struct {
	target                target.File
	config                config.RslintConfig
	resolvedConfig        config.ResolvedFileConfig
	pathSpaces            *config.PathSpaceSnapshot
	gitPolicy             *config.GitPolicy
	ruleCatalog           *ruleruntime.Catalog
	configResolved        bool
	projectPolicy         config.ProjectPolicy
	projectPolicyError    error
	defaultRootDirectory  string
	typeScriptConfigPaths []string
	configKey             string
	pluginGeneration      string
	unavailable           bool
}

func (s *Server) currentRuleCatalog() *ruleruntime.Catalog {
	if s == nil || s.ruleCatalog == nil {
		panic("LSP rule catalog is not initialized")
	}
	return s.ruleCatalog
}

func resolveDocumentLintSnapshotConfig(
	snapshot documentLintSnapshot,
	fs vfs.FS,
) documentLintSnapshot {
	if snapshot.ruleCatalog == nil {
		panic("document lint snapshot requires a rule catalog")
	}
	if snapshot.pathSpaces == nil {
		panic("document lint snapshot requires a path-space snapshot")
	}
	resolver, err := config.NewFileConfigResolverWithPathSpaces(
		snapshot.config,
		snapshot.target.ConfigDirectory,
		fs,
		snapshot.pathSpaces,
		snapshot.ruleCatalog,
		snapshot.gitPolicy,
	)
	if err != nil {
		panic(err)
	}
	snapshot.resolvedConfig = resolver.ResolveTarget(snapshot.target.Identity())
	snapshot.configResolved = true
	return resolveDocumentLintSnapshotProjects(snapshot, fs)
}

func resolveDocumentLintSnapshotProjects(
	snapshot documentLintSnapshot,
	fs vfs.FS,
) documentLintSnapshot {
	snapshot.projectPolicy, snapshot.projectPolicyError = config.ResolveProjectPolicy(snapshot.resolvedConfig, snapshot.defaultRootDirectory)
	snapshot.typeScriptConfigPaths = nil
	if snapshot.projectPolicyError != nil {
		return snapshot
	}
	snapshot.typeScriptConfigPaths, snapshot.projectPolicyError = config.ResolveProjectPaths(snapshot.projectPolicy, fs)
	return snapshot
}

func isLintableScriptFile(uri lsproto.DocumentUri) bool {
	return config.IsSupportedLintFile(uriToPath(uri))
}

func uriToPath(uri lsproto.DocumentUri) string {
	// Convert file:// URI to file path using net/url for proper percent-decoding.
	// Handles spaces (%20), CJK characters, and other encoded chars in paths.
	// file:///home/user       → /home/user  (Unix)
	// file:///C:/Users        → C:/Users    (Windows — same drive spelling as tsgo)
	// file:///path%20name/f   → /path name/f
	uriStr := string(uri)
	if uriStr == "" {
		return ""
	}
	u, err := url.ParseRequestURI(uriStr)
	if err != nil {
		return uriStr // fallback: return as-is for non-URI strings
	}
	p := u.Path
	if u.Host != "" {
		return "//" + u.Host + p
	}
	if len(p) >= 3 && p[0] == '/' && tspath.IsVolumeCharacter(p[1]) && p[2] == ':' {
		return p[1:]
	}
	return p
}
func lspFilesystemPathID(filePath string, fs vfs.FS) string {
	filePath = tspath.NormalizePath(filePath)
	caseSensitive := true
	if fs != nil {
		caseSensitive = fs.CaseSensitivity().IsCaseSensitive()
		if rooted, ok := tspath.TryRootedPathFromAbsolute(filePath); ok {
			if realPath := fs.Realpath(rooted); realPath != "" {
				filePath = tspath.NormalizePath(realPath.AsString())
			}
		}
	}
	return lspLexicalPathID(filePath, caseSensitive)
}

func lspTargetIdentity(filePath string, fs vfs.FS) target.File {
	return target.File{
		PathIdentity: config.FreezeFileIdentity(filePath, fs),
	}
}

func lspConfigTarget(filePath string, configDirectory string, fs vfs.FS) target.File {
	target := lspTargetIdentity(filePath, fs)
	target.ConfigDirectory = tspath.NormalizePath(configDirectory)
	return target
}

func isDefaultExcludedLintPath(filePath string, cwd string, fs vfs.FS) bool {
	useCaseSensitive := true
	if fs != nil {
		useCaseSensitive = fs.CaseSensitivity().IsCaseSensitive()
	}
	return config.IsDefaultExcludedPath(filePath, cwd, useCaseSensitive)
}

type documentConfigSelection struct {
	entries       config.RslintConfig
	resolved      config.ResolvedFileConfig
	pathSpaces    *config.PathSpaceSnapshot
	gitPolicy     *config.GitPolicy
	unavailable   bool
	ruleCatalog   *ruleruntime.Catalog
	directory     string
	configKey     string
	configMissing bool
}

func (s *Server) selectDocumentConfig(lintFile target.File) documentConfigSelection {
	jsRuleCatalog := s.currentRuleCatalog()
	if s.configDiscoveryActive && s.gitPolicy == nil {
		// The handshake has started, but no transaction has committed. A failed
		// first refresh must not silently resume live bootstrap observations.
		return documentConfigSelection{directory: s.cwd, ruleCatalog: jsRuleCatalog, configMissing: true, unavailable: true}
	}
	gitPolicy := s.gitPolicy
	gitDirectory := lspGitDirectory(lintFile.Identity())
	evaluationFS := s.fs
	jsOwnerIndex := s.jsConfigOwnerIndex
	jsFileConfigResolvers := s.jsFileConfigResolvers
	if s.gitPolicy == nil {
		// The target identity was frozen before entering this function. Bootstrap
		// config evaluation now gets its own short-lived filesystem generation so
		// owner selection, Git collection, and authored path bases cannot observe
		// different config-directory aliases within one document operation.
		if s.fs != nil {
			evaluationFS = newConfigSnapshotFS(bundled.WrapFS(cachedvfs.From(s.fs)))
		}
		if len(s.jsConfigs) > 0 {
			jsOwnerIndex = target.NewOwnerIndex(s.jsConfigs, evaluationFS)
		}
	}
	evaluateKnownConfig := func(
		entries config.RslintConfig,
		configDirectory string,
		ownerIndex *target.OwnerIndex,
		fileConfigResolver *config.FileConfigResolver,
		catalog *ruleruntime.Catalog,
	) (config.RslintConfig, config.ResolvedFileConfig, *config.PathSpaceSnapshot, bool) {
		configDirectory = tspath.NormalizePath(configDirectory)
		if s.gitPolicy == nil {
			gitPolicy = config.CollectGitPolicy(entries, configDirectory, evaluationFS, []config.PathIdentity{lintFile.Identity()}, nil)
			ownerIndex = nil
			fileConfigResolver = nil
		}
		if ownerIndex == nil {
			ownerIndex = target.NewOwnerIndex(
				map[string]config.RslintConfig{configDirectory: entries},
				evaluationFS,
			)
		}
		if _, ok := ownerIndex.PathSpaces().PhysicalDirectory(configDirectory); !ok {
			return nil, config.ResolvedFileConfig{}, ownerIndex.PathSpaces(), false
		}
		if !gitPolicy.CoversDirectory(gitDirectory) {
			return entries, config.ResolvedFileConfig{}, ownerIndex.PathSpaces(), false
		}
		if fileConfigResolver == nil {
			if s.gitPolicy != nil {
				panic("committed config snapshot is missing its file config resolver")
			}
			var err error
			fileConfigResolver, err = config.NewFileConfigResolverWithPathSpaces(
				entries,
				configDirectory,
				evaluationFS,
				ownerIndex.PathSpaces(),
				catalog,
				gitPolicy,
			)
			if err != nil {
				panic(err)
			}
		}
		return entries, fileConfigResolver.ResolveTarget(lintFile.Identity()), ownerIndex.PathSpaces(), true
	}

	if len(s.jsConfigs) > 0 {
		if s.configRefreshConfigPath != "" {
			configKey := tspath.GetDirectoryPath(
				tspath.NormalizePath(s.configRefreshConfigPath),
			)
			if entries, active := s.jsConfigs[configKey]; active {
				entries, resolved, pathSpaces, ok := evaluateKnownConfig(
					entries,
					configKey,
					jsOwnerIndex,
					jsFileConfigResolvers[configKey],
					jsRuleCatalog,
				)
				return documentConfigSelection{
					entries:       entries,
					resolved:      resolved,
					pathSpaces:    pathSpaces,
					gitPolicy:     gitPolicy,
					unavailable:   !gitPolicy.CoversDirectory(gitDirectory),
					ruleCatalog:   jsRuleCatalog,
					directory:     configKey,
					configKey:     configKey,
					configMissing: !ok,
				}
			}
		} else if jsOwnerIndex != nil {
			configKey, owned := jsOwnerIndex.Resolve(lintFile.Identity())
			if owned {
				entries := s.jsConfigs[configKey]
				entries, resolved, pathSpaces, ok := evaluateKnownConfig(
					entries,
					configKey,
					jsOwnerIndex,
					jsFileConfigResolvers[configKey],
					jsRuleCatalog,
				)
				return documentConfigSelection{
					entries:       entries,
					resolved:      resolved,
					pathSpaces:    pathSpaces,
					gitPolicy:     gitPolicy,
					unavailable:   !gitPolicy.CoversDirectory(gitDirectory),
					ruleCatalog:   jsRuleCatalog,
					directory:     configKey,
					configKey:     configKey,
					configMissing: !ok,
				}
			}
		}
	}

	configDirectory := tspath.NormalizePath(s.cwd)
	goRuleCatalog := rules.All()
	entries, resolved, pathSpaces, ok := evaluateKnownConfig(
		s.fallbackConfig,
		configDirectory,
		s.fallbackConfigOwnerIndex,
		s.fallbackFileConfigResolver,
		goRuleCatalog,
	)
	return documentConfigSelection{
		entries:       entries,
		resolved:      resolved,
		pathSpaces:    pathSpaces,
		gitPolicy:     gitPolicy,
		unavailable:   !gitPolicy.CoversDirectory(gitDirectory),
		ruleCatalog:   goRuleCatalog,
		directory:     configDirectory,
		configMissing: !ok,
	}
}

// documentLintSnapshot resolves one immutable target identity, then derives
// its owner, config, and TypeScript projects from that same identity. This is
// the only production entry from an editor URI into lint configuration.
func (s *Server) documentLintSnapshot(uri lsproto.DocumentUri) documentLintSnapshot {
	target := lspTargetIdentity(uriToPath(uri), s.fs)
	selection := s.selectDocumentConfig(target)
	target.ConfigDirectory = selection.directory
	_, unavailable := s.jsUnavailableConfigs[selection.configKey]
	snapshot := documentLintSnapshot{
		target:               target,
		config:               selection.entries,
		resolvedConfig:       selection.resolved,
		pathSpaces:           selection.pathSpaces,
		gitPolicy:            selection.gitPolicy,
		ruleCatalog:          selection.ruleCatalog,
		configResolved:       !selection.configMissing,
		configKey:            selection.configKey,
		pluginGeneration:     s.eslintPluginConfigGeneration,
		defaultRootDirectory: s.documentWorkspaceDirectory(target, selection.pathSpaces),
		unavailable:          selection.unavailable || selection.configKey != "" && unavailable,
	}
	if snapshot.configResolved {
		snapshot = resolveDocumentLintSnapshotProjects(snapshot, s.fs)
	}
	return snapshot
}

// documentWorkspaceDirectory freezes the nearest workspace's equivalent search
// boundary in the document's lexical tree. Later lint and fix operations never
// need to resolve the workspace alias again. Config ownership is independent.
//
//nolint:staticcheck // Older LSP clients supply rootUri/rootPath instead of workspaceFolders.
func (s *Server) documentWorkspaceDirectory(file target.File, pathSpaces *config.PathSpaceSnapshot) string {
	roots := []string{s.cwd}
	if params := s.initializeParams; params != nil {
		if params.WorkspaceFolders != nil && params.WorkspaceFolders.WorkspaceFolders != nil {
			roots = nil
			for _, folder := range *params.WorkspaceFolders.WorkspaceFolders {
				roots = append(roots, uriToPath(lsproto.DocumentUri(folder.Uri)))
			}
		} else if params.RootUri.DocumentUri != nil {
			roots = []string{uriToPath(*params.RootUri.DocumentUri)}
		} else if params.RootPath != nil && params.RootPath.String != nil {
			roots = []string{*params.RootPath.String}
		}
	}
	// Share directory observations across candidates for this operation only.
	fs := s.fs
	if fs != nil {
		fs = cachedvfs.From(fs)
	}
	directory := hostfs.DirectoryIdentity{LexicalPath: tspath.GetDirectoryPath(file.Path), CanonicalPath: file.CanonicalParentPath}
	selected, depth := "", 0
	for _, root := range roots {
		root = tspath.NormalizePath(root)
		if root == "" {
			continue
		}
		physical, _ := pathSpaces.PhysicalDirectory(root)
		boundary, contains := hostfs.DirectorySearchBoundary(directory, hostfs.DirectoryIdentity{LexicalPath: root, CanonicalPath: physical}, fs)
		if !contains {
			continue
		}
		if candidateDepth := len(tspath.GetPathComponents(boundary)); candidateDepth > depth {
			selected, depth = boundary, candidateDepth
		}
	}
	if selected != "" {
		return selected
	}
	return directory.LexicalPath
}

// getConfigForURI is retained for package-level helpers and tests. Production
// lint operations use documentLintSnapshot so config and project ownership
// cannot be resolved in separate filesystem observations.
func (s *Server) getConfigForURI(uri lsproto.DocumentUri) (config.RslintConfig, string, bool) {
	target := lspTargetIdentity(uriToPath(uri), s.fs)
	selection := s.selectDocumentConfig(target)
	return selection.entries, selection.directory, selection.configKey != ""
}

func (s *Server) getLintConfigForURI(uri lsproto.DocumentUri) (config.RslintConfig, string, bool) {
	snapshot := s.documentLintSnapshot(uri)
	return snapshot.config, snapshot.target.ConfigDirectory, snapshot.configKey != ""
}

func (s *Server) isUnavailableConfigForURI(uri lsproto.DocumentUri) bool {
	return s.documentLintSnapshot(uri).unavailable
}

func lspGitDirectory(identity config.PathIdentity) string {
	if identity.CanonicalParentPath != "" {
		return identity.CanonicalParentPath
	}
	return tspath.GetDirectoryPath(identity.Path)
}

// nearestJSConfigKey returns the nearest supplied JS/TS config directory for
// uri. Matching uses normalized filesystem paths instead of URI identity;
// lexical ownership is tried before a realpath fallback.
func (s *Server) nearestJSConfigKey(uri lsproto.DocumentUri) (string, bool) {
	return s.jsConfigKeyForTarget(lspTargetIdentity(uriToPath(uri), s.fs))
}

func (s *Server) jsConfigKeyForTarget(target target.File) (string, bool) {
	if len(s.jsConfigs) == 0 {
		return "", false
	}
	// An explicitly selected config governs every editor target, while its
	// directory remains the base for files/ignores matching. Ancestry
	// models automatic config discovery, not this invocation-wide scope.
	if s.configRefreshConfigPath != "" {
		configDir := tspath.GetDirectoryPath(tspath.NormalizePath(s.configRefreshConfigPath))
		_, active := s.jsConfigs[configDir]
		return configDir, active
	}
	if s.jsConfigOwnerIndex == nil {
		return "", false
	}
	configDir, _ := s.jsConfigOwnerIndex.Resolve(target.Identity())
	if configDir == "" {
		return "", false
	}
	_, active := s.jsConfigs[configDir]
	return configDir, active
}
