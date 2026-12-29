package config

import (
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

type effectiveConfigPlan struct {
	mergedConfig *MergedConfig
	enabledRules []rule.ConfiguredRule
}

// ResolvedFileConfig is the immutable result of evaluating one frozen lint
// target against a flat config. A nil MergedConfig means no config entry
// selected the target; GloballyIgnored distinguishes the case where linting
// must be skipped entirely from the case where syntax diagnostics still apply.
type ResolvedFileConfig struct {
	MergedConfig    *MergedConfig
	EnabledRules    []rule.ConfiguredRule
	GloballyIgnored bool
}

type configTargetResolution struct {
	plan            *effectiveConfigPlan
	globallyIgnored bool
}

type configTargetCacheKey struct {
	path                string
	canonicalPath       string
	canonicalParentPath string
}

// FileConfigResolver resolves config and rules for one immutable config root.
// It interns files with the same exact matched-entry shape for the resolver's
// lifetime and is safe for concurrent use by native and plugin lint workers.
type FileConfigResolver struct {
	config             RslintConfig
	configDirectory    string
	catalog            *ruleruntime.Catalog
	fsys               vfs.FS
	targetResolverOnce sync.Once
	targetResolver     *configTargetResolver
	matchSource        *targetMatchSource

	filePlans  publishOnceCache[configTargetCacheKey, *configTargetResolution]
	shapePlans publishOnceCache[configMatchKey, *effectiveConfigPlan]
	// Compatibility is checked once per discovery matcher, never per file.
	matchSources publishOnceCache[*targetMatchSource, bool]
}

// NewFileConfigResolver creates a per-run resolver for one config root.
func NewFileConfigResolver(
	config RslintConfig,
	cwd string,
	catalog *ruleruntime.Catalog,
) *FileConfigResolver {
	return NewFileConfigResolverWithFS(config, cwd, nil, catalog)
}

// NewFileConfigResolverWithFS creates a resolver that keeps lexical and
// canonical target identity together while matching authored path bases.
func NewFileConfigResolverWithFS(
	config RslintConfig,
	cwd string,
	fsys vfs.FS,
	catalog *ruleruntime.Catalog,
) *FileConfigResolver {
	return newFileConfigResolver(
		config,
		cwd,
		catalog,
		newConfigTargetResolver(config, cwd, fsys),
	)
}

// NewFileConfigResolverWithPathSpaces evaluates config against an existing
// path-space generation. It rejects an incomplete snapshot instead of silently
// observing the filesystem again. Compilation of the fallback targetResolver
// is deferred until the first resolution miss where a discovery TargetMatch
// cannot be reused.
func NewFileConfigResolverWithPathSpaces(
	config RslintConfig,
	configDirectory string,
	fsys vfs.FS,
	pathSpaces *PathSpaceSnapshot,
	catalog *ruleruntime.Catalog,
	gitPolicy *GitPolicy,
) (*FileConfigResolver, error) {
	if err := validateConfigPathSpaces(config, configDirectory, pathSpaces); err != nil {
		return nil, err
	}
	resolver := newFileConfigResolver(
		config,
		configDirectory,
		catalog,
		nil,
	)
	resolver.fsys = fsys
	resolver.matchSource = &targetMatchSource{
		config:           config,
		configDirectory:  normalizeAuthoredBase(configDirectory),
		pathSpaces:       pathSpaces,
		gitPolicy:        gitPolicy,
		useCaseSensitive: hostfs.VFSCaseSensitive(fsys),
		hasFS:            fsys != nil,
	}
	return resolver, nil
}

func (r *FileConfigResolver) getTargetResolver() *configTargetResolver {
	r.targetResolverOnce.Do(func() {
		if r.targetResolver != nil {
			return
		}
		var frozenBases map[string]configTargetBase
		var gitPolicy *GitPolicy
		if r.matchSource != nil {
			if r.matchSource.pathSpaces != nil {
				frozenBases = r.matchSource.pathSpaces.bases
			}
			gitPolicy = r.matchSource.gitPolicy
		}
		r.targetResolver = newConfigTargetResolverWithBases(
			r.config,
			r.configDirectory,
			r.fsys,
			frozenBases,
			gitPolicy,
		)
	})
	return r.targetResolver
}

func newFileConfigResolver(
	config RslintConfig,
	configDirectory string,
	catalog *ruleruntime.Catalog,
	targetResolver *configTargetResolver,
) *FileConfigResolver {
	if catalog == nil {
		panic("rule catalog is required")
	}
	return &FileConfigResolver{
		config:          config,
		configDirectory: configDirectory,
		catalog:         catalog,
		targetResolver:  targetResolver,
	}
}

// ConfigForFile returns the merged config for filePath, caching nil misses.
// The returned value is shared immutable resolver state and must be read-only.
func (r *FileConfigResolver) ConfigForFile(filePath string) *MergedConfig {
	return r.ConfigForTarget(filePath, "")
}

// ConfigForTarget returns the merged config for one stable lint-target
// identity. The resolver projects the lexical and canonical paths into every
// entry's authored path space; callers must not pre-project them to one config
// directory.
func (r *FileConfigResolver) ConfigForTarget(filePath string, canonicalPath string) *MergedConfig {
	plan := r.planForTarget(filePath, canonicalPath)
	if plan == nil {
		return nil
	}
	return plan.mergedConfig
}

// EnabledRulesForFile returns cached enabled rules and their merged config.
// Both returned values are shared immutable resolver state and must be read-only.
func (r *FileConfigResolver) EnabledRulesForFile(filePath string) ([]rule.ConfiguredRule, *MergedConfig) {
	return r.EnabledRulesForTarget(filePath, "")
}

// EnabledRulesForTarget is EnabledRulesForFile with the canonical identity
// frozen during target discovery.
func (r *FileConfigResolver) EnabledRulesForTarget(filePath string, canonicalPath string) ([]rule.ConfiguredRule, *MergedConfig) {
	plan := r.planForTarget(filePath, canonicalPath)
	if plan == nil {
		return nil, nil
	}
	return plan.enabledRules, plan.mergedConfig
}

// ResolveTarget evaluates a complete target identity once. Callers that pass
// a CanonicalParentPath avoid every later filesystem lookup needed to
// distinguish a leaf symlink from an aliased directory tree.
func (r *FileConfigResolver) ResolveTarget(
	target PathIdentity,
) ResolvedFileConfig {
	return r.ResolveTargetWithMatch(target, nil)
}

// ResolveTargetWithMatch reuses a discovery decision only for the same complete
// target identity, owner and path-space generation with compatible selection
// inputs. A nil or incompatible match uses ordinary matching. Effective config
// and rule plans always belong to this resolver's final configuration.
func (r *FileConfigResolver) ResolveTargetWithMatch(target PathIdentity, match *TargetMatch) ResolvedFileConfig {
	resolution := r.resolutionForTarget(target, match)
	if resolution == nil {
		return ResolvedFileConfig{}
	}
	result := ResolvedFileConfig{GloballyIgnored: resolution.globallyIgnored}
	if resolution.plan != nil {
		result.MergedConfig = resolution.plan.mergedConfig
		result.EnabledRules = resolution.plan.enabledRules
	}
	return result
}

func (r *FileConfigResolver) planForFile(filePath string) *effectiveConfigPlan {
	return r.planForTarget(filePath, "")
}

func (r *FileConfigResolver) planForTarget(filePath string, canonicalPath string) *effectiveConfigPlan {
	resolution := r.resolutionForTarget(PathIdentity{
		Path:          filePath,
		CanonicalPath: canonicalPath,
	}, nil)
	if resolution == nil {
		return nil
	}
	return resolution.plan
}

func (r *FileConfigResolver) resolutionForTarget(
	target PathIdentity,
	match *TargetMatch,
) *configTargetResolution {
	key := configTargetCacheKey{
		path:                tspath.NormalizePath(target.Path),
		canonicalPath:       tspath.NormalizePath(target.CanonicalPath),
		canonicalParentPath: tspath.NormalizePath(target.CanonicalParentPath),
	}
	if resolution, ok := r.filePlans.load(key); ok {
		return resolution
	}
	return r.filePlans.getOrInit(key, func() *configTargetResolution {
		identity := PathIdentity{
			Path:                key.path,
			CanonicalPath:       key.canonicalPath,
			CanonicalParentPath: key.canonicalParentPath,
		}
		decision, reused := r.reuseTargetMatch(identity, match)
		if !reused {
			decision = r.getTargetResolver().resolveTarget(identity)
		}
		resolution := &configTargetResolution{
			globallyIgnored: decision.globallyIgnored,
		}
		if !decision.matched || !decision.selected || decision.globallyIgnored {
			return resolution
		}

		if plan, ok := r.shapePlans.load(decision.key); ok {
			resolution.plan = plan
			return resolution
		}
		resolution.plan = r.shapePlans.getOrInit(decision.key, func() *effectiveConfigPlan {
			mergedConfig := r.config.mergeConfigEntries(decision.key, r.configDirectory)
			return &effectiveConfigPlan{
				mergedConfig: mergedConfig,
				enabledRules: ConfiguredRules(r.catalog, mergedConfig),
			}
		})
		return resolution
	})
}
