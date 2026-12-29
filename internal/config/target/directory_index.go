package target

import (
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

type configDirectoryIndex struct {
	configKeyByPath          map[string]string
	caseFoldedConfigKeys     map[tspath.PathKey][]string
	canonicalConfigKeyByPath map[string]string
	ambiguousCanonicalPaths  map[string]struct{}
	normalizedByKey          map[string]string
	canonicalByKey           map[string]string
	childrenByKey            map[string][]string
}

func newConfigDirectoryIndexWithPathSpaces(
	configMap map[string]rslintconfig.RslintConfig,
	fsys vfs.FS,
	pathSpaces *rslintconfig.PathSpaceSnapshot,
) *configDirectoryIndex {
	index := &configDirectoryIndex{
		configKeyByPath:          make(map[string]string, len(configMap)),
		caseFoldedConfigKeys:     make(map[tspath.PathKey][]string, len(configMap)),
		canonicalConfigKeyByPath: make(map[string]string, len(configMap)),
		ambiguousCanonicalPaths:  make(map[string]struct{}),
		normalizedByKey:          make(map[string]string, len(configMap)),
		canonicalByKey:           make(map[string]string, len(configMap)),
		childrenByKey:            make(map[string][]string, len(configMap)),
	}
	configKeys := make([]string, 0, len(configMap))
	for configKey := range configMap {
		configKeys = append(configKeys, configKey)
	}
	sort.Strings(configKeys)
	for _, configKey := range configKeys {
		normalized := tspath.NormalizePath(configKey)
		for len(normalized) > tspath.GetRootLength(normalized) && tspath.HasTrailingDirectorySeparator(normalized) {
			normalized = tspath.RemoveTrailingDirectorySeparator(normalized)
		}
		index.normalizedByKey[configKey] = normalized
		pathID := rslintconfig.ExactPathID(normalized)
		if _, exists := index.configKeyByPath[pathID]; !exists {
			index.configKeyByPath[pathID] = configKey
		}
		foldedPathID := hostfs.PathKey(normalized, "", tspath.CaseInsensitive)
		index.caseFoldedConfigKeys[foldedPathID] = append(index.caseFoldedConfigKeys[foldedPathID], configKey)

		canonical, frozen := pathSpaces.PhysicalDirectory(normalized)
		if !frozen {
			panic("config owner is missing from path-space snapshot: " + normalized)
		}
		index.canonicalByKey[configKey] = canonical
		canonicalID := rslintconfig.ExactPathID(canonical)
		if _, ambiguous := index.ambiguousCanonicalPaths[canonicalID]; ambiguous {
			continue
		}
		if existing, exists := index.canonicalConfigKeyByPath[canonicalID]; !exists {
			index.canonicalConfigKeyByPath[canonicalID] = configKey
		} else if existing != configKey {
			// Lexical aliases remain independently addressable. A physical-path
			// fallback cannot choose between them, so leave it unresolved instead
			// of silently assigning the file to the first map entry.
			delete(index.canonicalConfigKeyByPath, canonicalID)
			index.ambiguousCanonicalPaths[canonicalID] = struct{}{}
		}
	}

	for _, configKey := range configKeys {
		normalized := index.normalizedByKey[configKey]
		if parentKey, ok := index.nearestLexicalConfigAncestor(normalized, fsys); ok {
			index.addChildBoundary(parentKey, normalized)
		}
	}
	for configKey := range index.childrenByKey {
		sort.Strings(index.childrenByKey[configKey])
	}
	return index
}

func (index *configDirectoryIndex) nearestLexicalConfigAncestor(
	configDir string,
	fsys vfs.FS,
) (string, bool) {
	current := tspath.GetDirectoryPath(configDir)
	for current != "" && current != configDir {
		if configKey, ok := index.configKeyForLexicalDirectory(current, fsys); ok {
			return configKey, true
		}
		next := tspath.GetDirectoryPath(current)
		if next == current {
			break
		}
		current = next
	}
	return "", false
}

func (index *configDirectoryIndex) addChildBoundary(configKey string, boundary string) {
	boundary = tspath.NormalizePath(boundary)
	for _, existing := range index.childrenByKey[configKey] {
		if existing == boundary {
			return
		}
	}
	index.childrenByKey[configKey] = append(index.childrenByKey[configKey], boundary)
}

func (index *configDirectoryIndex) childConfigDirs(configKey string) []string {
	if index == nil {
		return nil
	}
	return index.childrenByKey[configKey]
}

// nearestConfigForIdentity resolves a frozen target without consulting the
// filesystem. Construction is the only phase that receives one. Exact lexical
// ancestry wins first. A native-case spelling is accepted only when the
// target's frozen physical parent reaches the candidate's frozen physical
// directory at the same ancestor depth. Physical containing-directory ancestry
// precedes the final fallback to the leaf file's destination.
func (index *configDirectoryIndex) nearestConfigForIdentity(
	identity rslintconfig.PathIdentity,
) (string, bool) {
	if index == nil {
		return "", false
	}
	filePath := tspath.NormalizePath(identity.Path)
	canonicalParent := tspath.NormalizePath(identity.CanonicalParentPath)
	if canonicalParent == "" && identity.CanonicalPath != "" {
		canonicalParent = tspath.GetDirectoryPath(tspath.NormalizePath(identity.CanonicalPath))
	}
	for lexicalDirectory := tspath.GetDirectoryPath(filePath); lexicalDirectory != ""; {
		if configKey, ok := index.configKeyByPath[rslintconfig.ExactPathID(lexicalDirectory)]; ok {
			return configKey, true
		}
		if canonicalParent != "" {
			candidates := index.caseFoldedConfigKeys[hostfs.PathKey(lexicalDirectory, "", tspath.CaseInsensitive)]
			for _, configKey := range candidates {
				if rslintconfig.ExactPathID(canonicalParent) ==
					rslintconfig.ExactPathID(index.canonicalByKey[configKey]) {
					return configKey, true
				}
			}
		}

		nextLexical := tspath.GetDirectoryPath(lexicalDirectory)
		if nextLexical == lexicalDirectory {
			break
		}
		lexicalDirectory = nextLexical
		if canonicalParent != "" {
			nextCanonical := tspath.GetDirectoryPath(canonicalParent)
			if nextCanonical == canonicalParent {
				canonicalParent = ""
			} else {
				canonicalParent = nextCanonical
			}
		}
	}
	canonicalDirectory := tspath.GetDirectoryPath(tspath.NormalizePath(identity.CanonicalPath))
	if directory := tspath.NormalizePath(identity.CanonicalParentPath); directory != "" && directory != canonicalDirectory {
		if configKey, found := index.nearestConfigInPathSpace(directory, index.canonicalConfigKeyByPath); found {
			return configKey, true
		}
	}
	return index.nearestConfigInPathSpace(
		canonicalDirectory,
		index.canonicalConfigKeyByPath,
	)
}

// nearestConfigForDirectory resolves the nearest owner for non-symlink files
// directly inside (lexicalDirectory, canonicalParent). It matches
// nearestConfigForIdentity for every file whose canonical directory equals
// canonicalParent.
func (index *configDirectoryIndex) nearestConfigForDirectory(
	lexicalDirectory string,
	canonicalParent string,
) (string, bool) {
	if index == nil {
		return "", false
	}
	lexicalDirectory = tspath.NormalizePath(lexicalDirectory)
	if len(lexicalDirectory) > tspath.GetRootLength(lexicalDirectory) {
		lexicalDirectory = tspath.RemoveTrailingDirectorySeparator(lexicalDirectory)
	}
	canonicalParent = tspath.NormalizePath(canonicalParent)
	if len(canonicalParent) > tspath.GetRootLength(canonicalParent) {
		canonicalParent = tspath.RemoveTrailingDirectorySeparator(canonicalParent)
	}
	origCanonicalParent := canonicalParent
	for current := lexicalDirectory; current != ""; {
		if configKey, ok := index.configKeyByPath[rslintconfig.ExactPathID(current)]; ok {
			return configKey, true
		}
		if canonicalParent != "" {
			candidates := index.caseFoldedConfigKeys[hostfs.PathKey(current, "", tspath.CaseInsensitive)]
			for _, configKey := range candidates {
				if rslintconfig.ExactPathID(canonicalParent) ==
					rslintconfig.ExactPathID(index.canonicalByKey[configKey]) {
					return configKey, true
				}
			}
		}

		nextLexical := tspath.GetDirectoryPath(current)
		if nextLexical == current {
			break
		}
		current = nextLexical
		if canonicalParent != "" {
			nextCanonical := tspath.GetDirectoryPath(canonicalParent)
			if nextCanonical == canonicalParent {
				canonicalParent = ""
			} else {
				canonicalParent = nextCanonical
			}
		}
	}
	if origCanonicalParent == "" {
		return "", false
	}
	return index.nearestConfigInPathSpace(
		origCanonicalParent,
		index.canonicalConfigKeyByPath,
	)
}

func (index *configDirectoryIndex) configKeyForLexicalDirectory(
	directory string,
	fsys vfs.FS,
) (string, bool) {
	if index == nil {
		return "", false
	}
	if configKey, ok := index.configKeyByPath[rslintconfig.ExactPathID(directory)]; ok {
		return configKey, true
	}
	if fsys == nil {
		return "", false
	}
	candidates := index.caseFoldedConfigKeys[hostfs.PathKey(directory, "", tspath.CaseInsensitive)]
	if len(candidates) == 0 {
		return "", false
	}
	canonicalDirectory := hostfs.VFSRealpath(fsys, directory)
	if canonicalDirectory == "" {
		return "", false
	}
	canonicalDirectory = tspath.NormalizePath(canonicalDirectory)
	for _, configKey := range candidates {
		if pathsEqual(canonicalDirectory, index.canonicalByKey[configKey], true) {
			return configKey, true
		}
	}
	return "", false
}

func (index *configDirectoryIndex) nearestConfigInPathSpace(
	directory string,
	configKeyByPath map[string]string,
) (string, bool) {
	current := directory
	for current != "" {
		if configKey, ok := configKeyByPath[rslintconfig.ExactPathID(current)]; ok {
			return configKey, true
		}
		next := tspath.GetDirectoryPath(current)
		if next == current {
			break
		}
		current = next
	}
	return "", false
}
