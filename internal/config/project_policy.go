package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

// ProjectDeclaration is an immutable explicit project value together with the
// literal directory where its patterns were authored. It contains no expanded
// paths or Program state and is shared by targets with the same merged config.
type ProjectDeclaration struct {
	Patterns      ProjectPaths
	BaseDirectory string
}

// ProjectPolicy projects Program-selection and source-universe coherence
// requirements from an already resolved target config. The zero value requests
// no TypeScript project and permits independent source-only root batching.
type ProjectPolicy struct {
	ExplicitProject *ProjectDeclaration
	// ServiceRootDirectory is the resolved absolute root for an enabled
	// project service. An empty value means service discovery is disabled.
	ServiceRootDirectory   string
	DefaultProjectDisabled bool
	ProjectDisabled        bool
	// TSConfigRootDirOverride rebases ordinary project declarations only when
	// an explicit root survives configuration merging. Omission and null leave
	// their authored bases intact; they do not copy the service default here.
	TSConfigRootDirOverride string
	// RequiresCrossFileAST reports whether any non-type-aware enabled rule for
	// this target inspects sibling SourceFile ASTs across its Program.
	RequiresCrossFileAST bool
}

// HasProjectOptions identifies options that make program-wide type checking
// depend on selected targets. Plain project declarations need no target scan
// for that mode; ordinary lint always resolves each target's ProjectPolicy.
func HasProjectOptions(entries RslintConfig) bool {
	for _, entry := range entries {
		if entry.LanguageOptions == nil || entry.LanguageOptions.ParserOptions == nil {
			continue
		}
		options := entry.LanguageOptions.ParserOptions
		if options.ProjectService != nil || options.TsconfigRootDir != nil || options.rootDirSet ||
			options.ProjectDisabled || options.projectAutomatic {
			return true
		}
	}
	return false
}

// ResolveProjectPolicy projects the same effective config used for rules and
// plugins. defaultRootDirectory is the invocation cwd, or the document's
// workspace context in LSP. It is independent of config location and matching
// bases and is resolved here before service consumers run.
func ResolveProjectPolicy(resolved ResolvedFileConfig, defaultRootDirectory string) (ProjectPolicy, error) {
	var policy ProjectPolicy
	for _, enabled := range resolved.EnabledRules {
		if enabled.RequiresCrossFileAST && !enabled.RequiresTypeInfo {
			policy.RequiresCrossFileAST = true
			break
		}
	}
	merged := resolved.MergedConfig
	if merged == nil || merged.LanguageOptions == nil || merged.LanguageOptions.ParserOptions == nil {
		return policy, nil
	}
	options := merged.LanguageOptions.ParserOptions
	policy.ExplicitProject = merged.project
	serviceEnabled := options.ProjectService != nil && *options.ProjectService
	if options.ProjectService != nil {
		policy.DefaultProjectDisabled = !serviceEnabled
	}
	if options.TsconfigRootDir != nil {
		root := *options.TsconfigRootDir
		absolute := filepath.IsAbs(root)
		if runtime.GOOS == "windows" {
			absolute = absolute && len(root) >= 2 && root[1] == ':' &&
				((root[0] >= 'a' && root[0] <= 'z') || (root[0] >= 'A' && root[0] <= 'Z'))
		}
		if !absolute {
			return ProjectPolicy{}, fmt.Errorf("parserOptions.tsconfigRootDir must be an absolute path: %q", root)
		}
		policy.TSConfigRootDirOverride = tspath.NormalizePath(filepath.Clean(root))
	} else if options.rootDirInvalid != nil {
		return ProjectPolicy{}, errors.New("parserOptions.tsconfigRootDir must be an absolute path string")
	}
	if serviceEnabled {
		policy.ServiceRootDirectory = policy.TSConfigRootDirOverride
		if policy.ServiceRootDirectory == "" {
			if defaultRootDirectory == "" {
				return ProjectPolicy{}, errors.New("project service requires a default root directory")
			}
			policy.ServiceRootDirectory = tspath.NormalizePath(defaultRootDirectory)
		}
	}
	if serviceEnabled && (options.Project != nil || options.projectAutomatic) {
		return ProjectPolicy{}, errors.New("enabling parserOptions.project does nothing when projectService is enabled; remove project or set projectService to false")
	}
	if options.projectAutomatic {
		return ProjectPolicy{}, errors.New("parserOptions.project: true is not supported; use projectService: true for automatic discovery")
	}
	policy.ProjectDisabled = options.ProjectDisabled && !serviceEnabled
	return policy, nil
}

type declaredProjectEntry struct {
	baseDirectory string
	patterns      []string
}

type declaredProjectOwner struct {
	configDirectory string
	entries         []declaredProjectEntry
}

// DeclaredProjectsSnapshot freezes the exact project-declaration inputs read by
// AllDeclared project planning without retaining caller maps, slices, or rule
// closures.
type DeclaredProjectsSnapshot struct {
	owners []declaredProjectOwner
}

func snapshotDeclaredProjectOwner(configDirectory string, entries RslintConfig) declaredProjectOwner {
	owner := declaredProjectOwner{configDirectory: configDirectory}
	for _, entry := range entries {
		if entry.LanguageOptions == nil ||
			entry.LanguageOptions.ParserOptions == nil ||
			entry.LanguageOptions.ParserOptions.Project == nil {
			continue
		}
		owner.entries = append(owner.entries, declaredProjectEntry{
			baseDirectory: configEntryBaseDirectory(entry, configDirectory),
			patterns:      slices.Clone([]string(entry.LanguageOptions.ParserOptions.Project)),
		})
	}
	return owner
}

// SnapshotDeclaredProjects captures a value-comparable projection of the
// explicit project declarations across configs.
func SnapshotDeclaredProjects(configs map[string]RslintConfig) DeclaredProjectsSnapshot {
	if len(configs) == 0 {
		return DeclaredProjectsSnapshot{}
	}
	dirs := make([]string, 0, len(configs))
	for dir := range configs {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	owners := make([]declaredProjectOwner, len(dirs))
	for i, dir := range dirs {
		owners[i] = snapshotDeclaredProjectOwner(dir, configs[dir])
	}
	return DeclaredProjectsSnapshot{owners: owners}
}

// Equal reports whether configs declares the exact same project inputs as s.
func (s DeclaredProjectsSnapshot) Equal(configs map[string]RslintConfig) bool {
	if len(s.owners) != len(configs) {
		return false
	}
	for _, saved := range s.owners {
		entries, ok := configs[saved.configDirectory]
		if !ok {
			return false
		}
		current := snapshotDeclaredProjectOwner(saved.configDirectory, entries)
		if len(saved.entries) != len(current.entries) {
			return false
		}
		for i := range saved.entries {
			if saved.entries[i].baseDirectory != current.entries[i].baseDirectory ||
				!slices.Equal(saved.entries[i].patterns, current.entries[i].patterns) {
				return false
			}
		}
	}
	return true
}
