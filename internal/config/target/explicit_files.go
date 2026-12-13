package target

import (
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// ExplicitFileOutcome records the target-selection facts needed by a caller
// that reports skipped literal files. Ignored, Exists, and Supported are
// deliberately independent: the CLI reports an ignored path first, then a
// missing path, then an unsupported file type, so presentation can preserve
// that priority without re-reading the filesystem or re-running config
// ownership after the lint plan is frozen.
type ExplicitFileOutcome struct {
	Path      string
	Ignored   bool
	Exists    bool
	Supported bool
}

type explicitLintTarget struct {
	target    File
	supported bool
	exists    bool
	ignored   bool
	evaluated bool
	scanned   bool
	selected  bool
}

type explicitLintTargetSet struct {
	byPath         map[tspath.PathKey]*explicitLintTarget
	requestedPaths []string
}

func (target *explicitLintTarget) selectedBy(
	configDirectory string,
	scanRoot string,
	useCaseSensitive bool,
	matcher rslintconfig.TargetMatcher,
) bool {
	if !target.evaluated {
		match := matcher.MatchFile(target.target.Identity())
		target.selected = !target.scanned || match.Selected()
		target.target.ConfigDirectory = tspath.NormalizePath(configDirectory)
		target.ignored = match.GloballyIgnored() || rslintconfig.IsDefaultExcludedPath(
			target.target.Path,
			scanRoot,
			useCaseSensitive,
		)
		if target.supported && target.exists && !target.ignored {
			target.target.match = new(rslintconfig.TargetMatch)
			*target.target.match = match
		}
		target.evaluated = true
	}
	return target.supported && target.exists && !target.ignored && target.selected
}

func newExplicitLintTargetSet(
	files []rslintconfig.PathIdentity,
	fsys vfs.FS,
) *explicitLintTargetSet {
	if files == nil {
		return nil
	}
	set := &explicitLintTargetSet{
		byPath:         make(map[tspath.PathKey]*explicitLintTarget, len(files)),
		requestedPaths: make([]string, 0, len(files)),
	}
	for _, identity := range files {
		filePath := tspath.NormalizePath(identity.Path)
		set.requestedPaths = append(set.requestedPaths, filePath)
		pathID := hostfs.PathKey(filePath, "", tspath.CaseSensitive)
		if _, exists := set.byPath[pathID]; exists {
			continue
		}
		exists := true
		if fsys != nil {
			physicalPath := identity.CanonicalPath
			if physicalPath == "" {
				physicalPath = filePath
			}
			exists = hostfs.VFSFileExists(fsys, tspath.NormalizePath(physicalPath))
		}
		set.byPath[pathID] = &explicitLintTarget{
			target:    File{PathIdentity: identity},
			supported: rslintconfig.IsSupportedLintFile(filePath),
			exists:    exists,
		}
	}
	return set
}

func (set *explicitLintTargetSet) targetsForIdentities(files []rslintconfig.PathIdentity) []*explicitLintTarget {
	if files == nil {
		return nil
	}
	paths := make([]string, len(files))
	for index, file := range files {
		paths[index] = file.Path
	}
	return set.targetsForPaths(paths)
}

func (set *explicitLintTargetSet) targetsForPaths(filePaths []string) []*explicitLintTarget {
	if filePaths == nil {
		return nil
	}
	targets := make([]*explicitLintTarget, 0, len(filePaths))
	seen := make(map[tspath.PathKey]struct{}, len(filePaths))
	for _, filePath := range filePaths {
		pathID := hostfs.PathKey(tspath.NormalizePath(filePath), "", tspath.CaseSensitive)
		if _, exists := seen[pathID]; exists {
			continue
		}
		seen[pathID] = struct{}{}
		if target := set.byPath[pathID]; target != nil {
			targets = append(targets, target)
		}
	}
	return targets
}

func (set *explicitLintTargetSet) outcomes(scanRoot string, useCaseSensitive bool, gitPolicy *rslintconfig.GitPolicy) []ExplicitFileOutcome {
	if set == nil || len(set.requestedPaths) == 0 {
		return nil
	}
	outcomes := make([]ExplicitFileOutcome, 0, len(set.requestedPaths))
	for _, filePath := range set.requestedPaths {
		target := set.byPath[hostfs.PathKey(filePath, "", tspath.CaseSensitive)]
		if target == nil || target.scanned {
			continue
		}
		ignored := target.ignored
		if !target.evaluated {
			// No config owns this literal. Default exclusions and the captured
			// Git rules still apply, without admitting the file as a lint target.
			ignored = rslintconfig.IsDefaultExcludedPath(filePath, scanRoot, useCaseSensitive) ||
				gitPolicy.IgnoresFile(target.target.Identity())
		}
		outcomes = append(outcomes, ExplicitFileOutcome{
			Path:      filePath,
			Ignored:   ignored,
			Exists:    target.exists,
			Supported: target.supported,
		})
	}
	return outcomes
}
