// Package lint resolves already-selected lint targets against their governing
// configuration. It resolves frozen targets before Program construction and
// joins the same configuration to source paths after Program binding.
package lint

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"sort"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
)

// Resolver maps Program source paths back to their selected lint targets and
// resolves the effective configuration owned by those targets.
type Resolver struct {
	configsByOwner       map[string]config.RslintConfig
	config               config.RslintConfig
	configDirectory      string
	defaultRootDirectory string
	targetsBySourcePath  map[string]target.File
	fsys                 vfs.FS
	singleResolver       *config.FileConfigResolver
	resolversByOwnerPath map[string]*config.FileConfigResolver
}

// ResolverOptions contains one request's frozen configuration and source-path
// binding. Catalog and PathSpaces must belong to the same config generation.
type ResolverOptions struct {
	ConfigsByOwner  map[string]config.RslintConfig
	Config          config.RslintConfig
	ConfigDirectory string
	// DefaultRootDirectory is the invocation cwd. It must not be inferred from
	// ConfigDirectory, which may instead be a synthetic matching/path base.
	DefaultRootDirectory string
	Catalog              *ruleruntime.Catalog
	TargetsBySourcePath  map[string]target.File
	// SourceMappingsIncludeCanonicalPaths indicates that Program binding
	// already supplied both lexical and canonical source keys, so normalization
	// needs no filesystem IO.
	SourceMappingsIncludeCanonicalPaths bool
	GitPolicy                           *config.GitPolicy
	PathSpaces                          *config.PathSpaceSnapshot
	FS                                  vfs.FS
}

// NewResolver creates a request-scoped source/config resolver.
func NewResolver(options ResolverOptions) *Resolver {
	if options.Catalog == nil {
		panic("rule catalog is required")
	}
	if options.PathSpaces == nil {
		panic("path-space snapshot is required")
	}
	resolver := &Resolver{
		configsByOwner:       options.ConfigsByOwner,
		config:               options.Config,
		configDirectory:      options.ConfigDirectory,
		defaultRootDirectory: options.DefaultRootDirectory,
		targetsBySourcePath: normalizeSourceTargetMappings(
			options.TargetsBySourcePath,
			options.FS,
			options.SourceMappingsIncludeCanonicalPaths,
		),
		fsys: options.FS,
	}
	newFileResolver := func(entries config.RslintConfig, configDirectory string) *config.FileConfigResolver {
		fileResolver, err := config.NewFileConfigResolverWithPathSpaces(
			entries,
			configDirectory,
			options.FS,
			options.PathSpaces,
			options.Catalog,
			options.GitPolicy,
		)
		if err != nil {
			panic(err)
		}
		return fileResolver
	}
	if options.ConfigsByOwner == nil {
		resolver.singleResolver = newFileResolver(options.Config, options.ConfigDirectory)
		return resolver
	}
	resolver.resolversByOwnerPath = make(map[string]*config.FileConfigResolver, len(options.ConfigsByOwner)*2)
	ownerDirectories := make([]string, 0, len(options.ConfigsByOwner))
	literalOwners := make(map[string]struct{}, len(options.ConfigsByOwner))
	for ownerDirectory := range options.ConfigsByOwner {
		ownerDirectories = append(ownerDirectories, ownerDirectory)
		literalOwners[config.ExactPathID(ownerDirectory)] = struct{}{}
	}
	sort.Strings(ownerDirectories)
	for _, ownerDirectory := range ownerDirectories {
		fileResolver := newFileResolver(options.ConfigsByOwner[ownerDirectory], ownerDirectory)
		resolver.resolversByOwnerPath[config.ExactPathID(ownerDirectory)] = fileResolver
		physicalDirectory, _ := options.PathSpaces.PhysicalDirectory(ownerDirectory)
		canonicalOwner := config.ExactPathID(physicalDirectory)
		if _, isLiteralOwner := literalOwners[canonicalOwner]; !isLiteralOwner {
			resolver.resolversByOwnerPath[canonicalOwner] = fileResolver
		}
	}
	return resolver
}

// WithSourceMappings adds one Program generation's source binding without
// rebuilding configuration resolvers or changing their frozen path spaces.
func (resolver *Resolver) WithSourceMappings(
	mapping map[string]target.File,
	fsys vfs.FS,
	canonicalKeysPresent bool,
) *Resolver {
	bound := *resolver
	bound.targetsBySourcePath = normalizeSourceTargetMappings(mapping, fsys, canonicalKeysPresent)
	bound.fsys = fsys
	return &bound
}

// WithFrozenSourceMappings binds an immutable, already-normalized source
// mapping (whose keys are config.ExactPathID values covering both lexical and
// canonical paths and whose target fields are normalized) without cloning or
// re-normalizing the map. Callers must not mutate mapping after passing it.
func (resolver *Resolver) WithFrozenSourceMappings(
	mapping map[string]target.File,
	fsys vfs.FS,
) *Resolver {
	bound := *resolver
	bound.targetsBySourcePath = mapping
	bound.fsys = fsys
	return &bound
}

// ResolveTarget evaluates an already-selected target under its frozen owner.
// The boolean reports owner availability; a nil merged config is a valid miss.
func (resolver *Resolver) ResolveTarget(file target.File) (config.ResolvedFileConfig, bool) {
	if resolver.singleResolver != nil {
		return resolver.singleResolver.ResolveTargetWithMatch(file.Identity(), file.Match()), true
	}
	fileResolver := resolver.resolversByOwnerPath[config.ExactPathID(file.ConfigDirectory)]
	if fileResolver == nil {
		return config.ResolvedFileConfig{}, false
	}
	return fileResolver.ResolveTargetWithMatch(file.Identity(), file.Match()), true
}

type cachedProjectPolicy struct {
	policy        config.ProjectPolicy
	hasPluginRule bool
}

func hasEslintPluginRule(rules []rule.ConfiguredRule) bool {
	for _, configured := range rules {
		if configured.IsEslintPluginRule {
			return true
		}
	}
	return false
}

// ProjectPolicies projects the same final config used by lint rules. Every
// target has an entry: a zero policy requests no project and must not inherit
// another target's declarations during Program binding. File configuration is
// resolved concurrently unless singleThreaded is set; policy projection and
// errors retain the input order.
func (resolver *Resolver) ProjectPolicies(files []target.File, singleThreaded bool) (map[target.File]config.ProjectPolicy, error) {
	policies, _, err := resolver.ResolveProjectPolicies(files, singleThreaded)
	return policies, err
}

// ResolveProjectPolicies resolves per-target project policies alongside the
// count of targets that enable at least one ESLint plugin rule.
func (resolver *Resolver) ResolveProjectPolicies(
	files []target.File,
	singleThreaded bool,
) (map[target.File]config.ProjectPolicy, int, error) {
	policies := make(map[target.File]config.ProjectPolicy, len(files))
	resolvedPolicies := make(map[*config.MergedConfig]cachedProjectPolicy)
	pluginTargetCount := 0
	var configs []projectTargetConfig
	if workers := min(runtime.GOMAXPROCS(0), len(files)); !singleThreaded && workers > 1 {
		configs = resolver.resolveProjectTargetConfigs(files, workers)
	}
	for index, file := range files {
		var resolved config.ResolvedFileConfig
		var ok bool
		if configs == nil {
			resolved, ok = resolver.ResolveTarget(file)
		} else {
			if configs[index].panicValue != nil {
				panic(configs[index].panicValue)
			}
			resolved, ok = configs[index].resolved, configs[index].available
		}
		if !ok {
			return nil, 0, fmt.Errorf("%s: missing governing configuration", file.Path)
		}
		entry, cached := resolvedPolicies[resolved.MergedConfig]
		if !cached {
			policy, err := config.ResolveProjectPolicy(resolved, resolver.defaultRootDirectory)
			if err != nil {
				return nil, 0, fmt.Errorf("%s: %w", file.Path, err)
			}
			entry = cachedProjectPolicy{
				policy:        policy,
				hasPluginRule: hasEslintPluginRule(resolved.EnabledRules),
			}
			resolvedPolicies[resolved.MergedConfig] = entry
		}
		policies[file] = entry.policy
		if entry.hasPluginRule {
			pluginTargetCount++
		}
	}
	return policies, pluginTargetCount, nil
}

type projectTargetConfig struct {
	resolved   config.ResolvedFileConfig
	available  bool
	panicValue any
}

func (resolver *Resolver) resolveProjectTargetConfigs(files []target.File, workers int) []projectTargetConfig {
	configs := make([]projectTargetConfig, len(files))
	var next atomic.Int64
	var firstPanic atomic.Int64
	firstPanic.Store(math.MaxInt64)
	work := core.NewWorkGroup(0)
	for range workers {
		work.Queue(func() {
			index := -1
			completed := false
			defer func() {
				if completed || index < 0 || index >= len(files) {
					return
				}
				// Replay failures on the caller only when it reaches this file,
				// so a later panic cannot hide an earlier configuration error.
				value := recover()
				if value == nil {
					value = errors.New("file configuration worker exited without a panic value")
				}
				configs[index].panicValue = value
				for prev := firstPanic.Load(); int64(index) < prev; prev = firstPanic.Load() {
					if firstPanic.CompareAndSwap(prev, int64(index)) {
						break
					}
				}
			}()
			for {
				index = int(next.Add(1) - 1)
				if index >= len(files) || int64(index) > firstPanic.Load() {
					break
				}
				configs[index].resolved, configs[index].available = resolver.ResolveTarget(files[index])
			}
			completed = true
		})
	}
	work.RunAndWait()
	return configs
}

func normalizeSourceTargetMappings(
	mapping map[string]target.File,
	fsys vfs.FS,
	canonicalKeysPresent bool,
) map[string]target.File {
	if len(mapping) == 0 {
		return mapping
	}
	initialCap := len(mapping)
	if !canonicalKeysPresent {
		initialCap *= 2
	}
	normalized := make(map[string]target.File, initialCap)
	for sourcePath, lintTarget := range mapping {
		lintTarget.Path = tspath.NormalizePath(lintTarget.Path)
		lintTarget.CanonicalPath = tspath.NormalizePath(lintTarget.CanonicalPath)
		lintTarget.CanonicalParentPath = tspath.NormalizePath(lintTarget.CanonicalParentPath)
		lintTarget.ConfigDirectory = tspath.NormalizePath(lintTarget.ConfigDirectory)
		normalizedPath := config.ExactPathID(sourcePath)
		normalized[normalizedPath] = lintTarget
		if !canonicalKeysPresent {
			normalized[canonicalPathID(normalizedPath, fsys)] = lintTarget
		}
	}
	return normalized
}

func authoritativePath(filePath string, fsys vfs.FS) string {
	filePath = tspath.NormalizePath(filePath)
	if fsys != nil {
		if rooted, ok := tspath.TryRootedPathFromAbsolute(filePath); ok {
			if realPath := fsys.Realpath(rooted); realPath != "" {
				return tspath.NormalizePath(realPath.AsString())
			}
		}
	}
	return filePath
}

func canonicalPathID(filePath string, fsys vfs.FS) string {
	return config.ExactPathID(authoritativePath(filePath, fsys))
}

// TargetForSourcePath returns the selected lint target represented by a
// Program source path. It never infers a new owner from the source path.
func (resolver *Resolver) TargetForSourcePath(sourcePath string) (target.File, bool) {
	if resolver == nil {
		return target.File{}, false
	}
	return target.LookupSourceTarget(resolver.targetsBySourcePath, sourcePath, resolver.fsys)
}

// ResolveSourcePath returns the target's governing owner and effective config.
// An unbound source is rejected in multi-config mode and uses the invocation-
// wide config in single-config mode.
func (resolver *Resolver) ResolveSourcePath(
	sourcePath string,
) (string, config.ResolvedFileConfig, bool) {
	lintTarget, bound := resolver.TargetForSourcePath(sourcePath)
	if !bound {
		lintTarget.Path = tspath.NormalizePath(sourcePath)
	}
	if resolver.configsByOwner != nil {
		if bound {
			resolved, ok := resolver.ResolveTarget(lintTarget)
			return lintTarget.ConfigDirectory, resolved, ok
		}
		return "", config.ResolvedFileConfig{}, false
	}
	resolved, ok := resolver.ResolveTarget(lintTarget)
	return resolver.configDirectory, resolved, ok
}

// EnabledRulesForSourcePath returns the complete configured rule set. Program
// capability filtering remains the lint planner's responsibility.
func (resolver *Resolver) EnabledRulesForSourcePath(sourcePath string) []rule.ConfiguredRule {
	_, resolved, ok := resolver.ResolveSourcePath(sourcePath)
	if !ok {
		return nil
	}
	return resolved.EnabledRules
}

// TargetRuleAbsencePredicate returns a concurrency-safe target predicate
// reporting whether every enabled rule on a target fails disallows, memoized
// per merged configuration.
func (resolver *Resolver) TargetRuleAbsencePredicate(disallows func(rule.ConfiguredRule) bool) func(target.File) bool {
	if resolver == nil || disallows == nil {
		return nil
	}
	var disallowedByMerged collections.SyncMap[*config.MergedConfig, bool]
	return func(file target.File) bool {
		resolved, ok := resolver.ResolveTarget(file)
		if !ok {
			return false
		}
		if resolved.MergedConfig == nil {
			return true
		}
		if disallowed, found := disallowedByMerged.Load(resolved.MergedConfig); found {
			return !disallowed
		}
		disallowed := false
		for _, configured := range resolved.EnabledRules {
			if disallows(configured) {
				disallowed = true
				break
			}
		}
		disallowedByMerged.Store(resolved.MergedConfig, disallowed)
		return !disallowed
	}
}

// LazyModuleResolutionPredicate returns a concurrency-safe target predicate
// reporting whether a target has zero enabled native Go rules declaring
// RequiresModuleResolution, allowing source-only root batches composed solely
// of such targets to defer direct module resolution.
func (resolver *Resolver) LazyModuleResolutionPredicate() func(target.File) bool {
	return resolver.TargetRuleAbsencePredicate(func(configured rule.ConfiguredRule) bool {
		return !configured.IsEslintPluginRule && configured.RequiresModuleResolution
	})
}

// SkipSourceBindingPredicate returns a concurrency-safe target predicate
// reporting whether a target has zero native Go rules configured (such as pure
// JS-plugin-only or zero-rule targets), allowing source-only root batches that
// contain only such targets to skip binder.BindSourceFile.
func (resolver *Resolver) SkipSourceBindingPredicate() func(target.File) bool {
	return resolver.TargetRuleAbsencePredicate(func(configured rule.ConfiguredRule) bool {
		return !configured.IsEslintPluginRule
	})
}
