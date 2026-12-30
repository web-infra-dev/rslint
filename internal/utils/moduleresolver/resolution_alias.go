package moduleresolver

import (
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

// Alias maps a name to ordered fallbacks, or ignores it. OnlyModule requires
// an exact name; otherwise package paths can match the name as a prefix.
type Alias struct {
	Name       string   `json:"name"`
	Targets    []string `json:"targets"`
	OnlyModule bool     `json:"onlyModule"`
	Ignore     bool     `json:"ignore"`
}

type compiledAlias struct {
	alias      Alias
	isRooted   bool
	normName   string
	pattern    core.Pattern
	isWildcard bool
}

// compiledAliasMatcher indexes an immutable Alias list by exact name,
// slash-delimited prefix, and wildcard first segment so non-matching requests
// avoid linear scans while preserving declaration order and wildcard/rooted
// semantics.
type compiledAliasMatcher struct {
	entries          []compiledAlias
	canMatchRelative bool
	canMatchAbsolute bool
	hasRooted        bool

	exact              map[string][]int
	prefix             map[string][]int
	wildcardByFirstSeg map[string][]int
	generalWildcards   []int

	rootedExact     map[string][]int
	rootedPrefix    map[string][]int
	rootedWildcards []int
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func aliasEntryCanMatch(alias Alias, isRooted, isWildcard bool, pattern core.Pattern) (canRel, canAbs bool) {
	if isRooted {
		return false, true
	}
	if tspath.PathIsRelative(alias.Name) {
		canRel = true
	}
	if !alias.OnlyModule && (alias.Name == "" || (len(alias.Name) == 2 && isASCIIAlpha(alias.Name[0]) && alias.Name[1] == ':')) {
		canAbs = true
	}
	if isWildcard {
		wcPrefix := pattern.Text[:pattern.StarIndex]
		if wcPrefix == "" || tspath.PathIsRelative(wcPrefix) {
			canRel = true
		}
		if wcPrefix == "" || wcPrefix[0] == '/' || wcPrefix[0] == '\\' ||
			(len(wcPrefix) == 1 && isASCIIAlpha(wcPrefix[0])) ||
			(len(wcPrefix) == 2 && isASCIIAlpha(wcPrefix[0]) && wcPrefix[1] == ':') {
			canAbs = true
		}
	}
	return canRel, canAbs
}

func aliasesCanMatch(aliases []Alias) (canRel, canAbs bool) {
	for _, alias := range aliases {
		isRooted := tspath.IsRootedDiskPath(alias.Name)
		var pattern core.Pattern
		var isWildcard bool
		if !alias.OnlyModule && !isRooted {
			pattern = core.TryParsePattern(alias.Name)
			isWildcard = pattern.IsValid() && pattern.StarIndex >= 0
		}
		rel, abs := aliasEntryCanMatch(alias, isRooted, isWildcard, pattern)
		canRel = canRel || rel
		canAbs = canAbs || abs
		if canRel && canAbs {
			return true, true
		}
	}
	return canRel, canAbs
}

func compileAliasMatcher(aliases []Alias) *compiledAliasMatcher {
	if len(aliases) == 0 {
		return nil
	}
	m := &compiledAliasMatcher{
		entries: make([]compiledAlias, len(aliases)),
	}
	for i, alias := range aliases {
		isRooted := tspath.IsRootedDiskPath(alias.Name)
		normName := alias.Name
		if isRooted {
			normName = tspath.NormalizePath(alias.Name)
		}
		var pattern core.Pattern
		var isWildcard bool
		if !alias.OnlyModule {
			pattern = core.TryParsePattern(normName)
			isWildcard = pattern.IsValid() && pattern.StarIndex >= 0
		}
		m.entries[i] = compiledAlias{
			alias:      alias,
			isRooted:   isRooted,
			normName:   normName,
			pattern:    pattern,
			isWildcard: isWildcard,
		}
		rel, abs := aliasEntryCanMatch(alias, isRooted, isWildcard, pattern)
		m.canMatchRelative = m.canMatchRelative || rel
		m.canMatchAbsolute = m.canMatchAbsolute || abs

		if isRooted {
			m.hasRooted = true
			if m.rootedExact == nil {
				m.rootedExact = make(map[string][]int)
			}
			m.rootedExact[normName] = append(m.rootedExact[normName], i)
			if !alias.OnlyModule {
				if m.rootedPrefix == nil {
					m.rootedPrefix = make(map[string][]int)
				}
				m.rootedPrefix[normName] = append(m.rootedPrefix[normName], i)
				if isWildcard {
					m.rootedWildcards = append(m.rootedWildcards, i)
				}
			}
			continue
		}
		if m.exact == nil {
			m.exact = make(map[string][]int, len(aliases))
		}
		m.exact[alias.Name] = append(m.exact[alias.Name], i)
		if !alias.OnlyModule {
			if m.prefix == nil {
				m.prefix = make(map[string][]int, len(aliases))
			}
			m.prefix[alias.Name] = append(m.prefix[alias.Name], i)
			if isWildcard {
				wcPrefix := pattern.Text[:pattern.StarIndex]
				if slash := strings.IndexByte(wcPrefix, '/'); slash > 0 {
					if m.wildcardByFirstSeg == nil {
						m.wildcardByFirstSeg = make(map[string][]int)
					}
					firstSeg := wcPrefix[:slash]
					m.wildcardByFirstSeg[firstSeg] = append(m.wildcardByFirstSeg[firstSeg], i)
				} else {
					m.generalWildcards = append(m.generalWildcards, i)
				}
			}
		}
	}
	return m
}

func (m *compiledAliasMatcher) collectMatches(request string, buf []int) (matches []int, normReq string, isRootedReq bool) {
	if m == nil {
		return nil, "", false
	}
	matches = buf[:0]
	if indices := m.exact[request]; len(indices) > 0 {
		matches = append(matches, indices...)
	}
	if len(m.prefix) > 0 {
		for pos := 0; pos < len(request); {
			rel := strings.IndexByte(request[pos:], '/')
			if rel < 0 {
				break
			}
			slash := pos + rel
			if indices := m.prefix[request[:slash]]; len(indices) > 0 {
				matches = append(matches, indices...)
			}
			pos = slash + 1
		}
	}
	if len(m.wildcardByFirstSeg) > 0 {
		if slash := strings.IndexByte(request, '/'); slash > 0 {
			for _, idx := range m.wildcardByFirstSeg[request[:slash]] {
				if m.entries[idx].pattern.Matches(request) {
					matches = append(matches, idx)
				}
			}
		}
	}
	for _, idx := range m.generalWildcards {
		if m.entries[idx].pattern.Matches(request) {
			matches = append(matches, idx)
		}
	}
	if m.hasRooted && tspath.IsRootedDiskPath(request) {
		isRootedReq = true
		normReq = tspath.NormalizePath(request)
		if indices := m.rootedExact[normReq]; len(indices) > 0 {
			matches = append(matches, indices...)
		}
		if len(m.rootedPrefix) > 0 {
			for pos := 0; pos < len(normReq); {
				rel := strings.IndexByte(normReq[pos:], '/')
				if rel < 0 {
					break
				}
				slash := pos + rel
				if indices := m.rootedPrefix[normReq[:slash]]; len(indices) > 0 {
					matches = append(matches, indices...)
				}
				pos = slash + 1
			}
		}
		for _, idx := range m.rootedWildcards {
			if m.entries[idx].pattern.Matches(normReq) {
				matches = append(matches, idx)
			}
		}
	}
	if len(matches) > 1 {
		slices.Sort(matches)
		matches = slices.Compact(matches)
	}
	return matches, normReq, isRootedReq
}

type nodeResolutionRequest struct {
	name, fileName string
	mainTarget     bool
}

type nodeResolver struct {
	program    *program.Program
	fs         vfs.FS
	fileName   string
	options    Options
	aliases    *compiledAliasMatcher
	fallbacks  *compiledAliasMatcher
	active     map[nodeResolutionRequest]bool
	mainTarget bool
}

func (resolver *nodeResolver) filesystem() vfs.FS {
	if resolver.fs != nil {
		return resolver.fs
	}
	return resolver.program.FS()
}

func (resolver *nodeResolver) aliasesCanMatchRelativeAndAbsolute() (canRel, canAbs bool) {
	if resolver.aliases != nil {
		return resolver.aliases.canMatchRelative, resolver.aliases.canMatchAbsolute
	}
	if len(resolver.options.Aliases) == 0 {
		return false, false
	}
	return aliasesCanMatch(resolver.options.Aliases)
}

func (resolver *nodeResolver) fallbacksCanMatchRelative() bool {
	if resolver.fallbacks != nil {
		return resolver.fallbacks.canMatchRelative
	}
	if len(resolver.options.Fallbacks) == 0 {
		return false
	}
	canRel, _ := aliasesCanMatch(resolver.options.Fallbacks)
	return canRel
}

func (resolver *nodeResolver) resolve(name string) (result Result) {
	if fast, ok := resolver.tryResolvePlainRelativeFile(name); ok {
		return fast
	}
	// A target independently overrides query and fragment. Keep both separate
	// from the filesystem path used by dependency and existence checks.
	if index := strings.IndexAny(name, "?#"); index > 0 && !resolver.mainTarget && !resolver.options.LiteralPaths {
		defer func() {
			if result.Path != "" {
				query, fragment, hasFragment := strings.Cut(result.ResourceSuffix, "#")
				originalQuery, originalFragment, hasOriginalFragment := strings.Cut(name[index:], "#")
				if query == "" {
					query = originalQuery
				}
				if !hasFragment && hasOriginalFragment {
					fragment, hasFragment = originalFragment, true
				}
				result.ResourceSuffix = query
				if hasFragment {
					result.ResourceSuffix += "#" + fragment
				}
			}
		}()
	}
	if len(resolver.options.Aliases) == 0 && len(resolver.options.Fallbacks) == 0 && len(resolver.options.AliasFields) == 0 && len(resolver.options.MainFields) == 0 {
		if modules.IsNodeBuiltin(name) {
			return Result{}
		}
		return resolver.resolveRequest(name)
	}
	key := nodeResolutionRequest{name, resolver.fileName, resolver.mainTarget}
	if resolver.active[key] || len(resolver.active) >= 100 {
		return Result{Error: "Recursive alias while resolving '" + name + "'", recursive: true}
	}
	if resolver.active == nil {
		resolver.active = map[nodeResolutionRequest]bool{}
	}
	resolver.active[key] = true
	defer delete(resolver.active, key)
	request := name
	if index := strings.IndexAny(request, "?#"); index > 0 && !resolver.mainTarget && !resolver.options.LiteralPaths {
		request = request[:index]
	}
	if !resolver.mainTarget {
		defer func() {
			if result.Error != "" && !result.recursive && !result.terminal {
				if fallback, matched := resolver.matchAliases(request, resolver.options.Fallbacks, resolver.fallbacks); matched {
					result = fallback
				}
			}
		}()
		if result, matched := resolver.matchAliases(request, resolver.options.Aliases, resolver.aliases); matched {
			return result
		}
	}

	if modules.IsNodeBuiltin(request) && len(resolver.options.AliasFields) == 0 && len(resolver.options.Fallbacks) == 0 {
		return Result{}
	}
	result = resolver.resolveRequest(name)
	return result
}

func (resolver *nodeResolver) matchAliases(request string, aliases []Alias, compiled *compiledAliasMatcher) (Result, bool) {
	if len(aliases) == 0 {
		return Result{}, false
	}
	if compiled != nil {
		var stackBuf [8]int
		matches, normReq, isRootedReq := compiled.collectMatches(request, stackBuf[:0])
		for _, idx := range matches {
			e := &compiled.entries[idx]
			name, candidate := e.alias.Name, request
			if e.isRooted && isRootedReq {
				name, candidate = e.normName, normReq
			}
			match := candidate == name || !e.alias.OnlyModule && strings.HasPrefix(candidate, name+"/")
			wildcard := e.isWildcard && e.pattern.Matches(candidate)
			if !match && !wildcard {
				continue
			}
			if result, ok := resolver.applyAlias(request, e.alias, name, candidate, match, wildcard, e.pattern); ok {
				return result, true
			}
		}
		return Result{}, false
	}
	for _, alias := range aliases {
		name, candidate := alias.Name, request
		if tspath.IsRootedDiskPath(name) && tspath.IsRootedDiskPath(candidate) {
			name, candidate = tspath.NormalizePath(name), tspath.NormalizePath(candidate)
		}
		match := candidate == name || !alias.OnlyModule && strings.HasPrefix(candidate, name+"/")
		pattern := core.TryParsePattern(name)
		wildcard := !alias.OnlyModule && pattern.IsValid() && pattern.StarIndex >= 0 && pattern.Matches(candidate)
		if !match && !wildcard {
			continue
		}
		if result, ok := resolver.applyAlias(request, alias, name, candidate, match, wildcard, pattern); ok {
			return result, true
		}
	}
	return Result{}, false
}

func (resolver *nodeResolver) applyAlias(request string, alias Alias, name, candidate string, match, wildcard bool, pattern core.Pattern) (Result, bool) {
	if alias.Ignore {
		return Result{}, true
	}
	var last Result
	matched := false
	for _, target := range alias.Targets {
		if match && (candidate == target || strings.HasPrefix(candidate, target+"/")) {
			continue
		}
		if wildcard {
			target = strings.Replace(target, "*", pattern.MatchedText(candidate), 1)
		} else {
			target += strings.TrimPrefix(candidate, name)
		}
		matched = true
		child := *resolver
		child.mainTarget = false
		child.options.FullySpecified = false
		last = child.resolve(target)
		if last.Error == "" || last.recursive || last.terminal {
			return last, true
		}
	}
	if matched {
		if strings.HasPrefix(last.Error, "Can't resolve '") {
			last.Error = "Can't resolve '" + request + "' in '" + tspath.GetDirectoryPath(resolver.fileName) + "'"
		}
		return last, true
	}
	return Result{}, false
}
