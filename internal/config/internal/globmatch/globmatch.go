package globmatch

import (
	"strings"
	"unicode/utf8"

	"github.com/bmatcuk/doublestar/v4"
)

// Kind identifies the compiled fast-path strategy for a normalized doublestar pattern.
type Kind uint8

const (
	KindUnprepared Kind = iota
	KindFallback
	KindAny
	KindAnyNonEmpty
	KindLiteral
	KindSubtree
	KindStarSuffix
	KindStarPrefix
	KindAnyDepthSuffix
	KindAnyDepthBasename
	KindAnyDepthBasenamePrefix
	KindDirAnyDepthBasename
	KindDirAnyDepthSuffix
	KindAnyDepthSubtree
	KindAnyDepthDirSuffix
)

// Compiled precompiles common normalized doublestar patterns into
// zero-allocation string checks with exact doublestar.MatchUnvalidated parity.
type Compiled struct {
	pattern     string
	kind        Kind
	suffixStart int // first byte after the final wildcard segment
}

// Kind returns the compiled match strategy.
func (g Compiled) Kind() Kind {
	return g.kind
}

// IsLiteralPathText reports whether s contains no glob metacharacters and no
// replacement runes. Backslashes are allowed so callers can classify raw path
// inputs before normalization.
func IsLiteralPathText(s string) bool {
	return !strings.ContainsAny(s, "*?[]{}") && !strings.ContainsRune(s, utf8.RuneError)
}

// IsExactDoublestarLiteral reports whether s can be compared by byte equality
// with exact doublestar.MatchUnvalidated parity. Invalid UTF-8 and U+FFFD are
// excluded because doublestar decodes runes.
func IsExactDoublestarLiteral(s string) bool {
	return !strings.ContainsRune(s, '\\') && IsLiteralPathText(s)
}

// Compile classifies normalizedPattern into a zero-allocation matcher.
func Compile(normalizedPattern string) Compiled {
	kind, split := Classify(normalizedPattern)
	return Compiled{pattern: normalizedPattern, kind: kind, suffixStart: split}
}

// FromClassified reconstructs a Compiled matcher from compact caller storage.
func FromClassified(normalizedPattern string, kind Kind, suffixStart int) Compiled {
	return Compiled{pattern: normalizedPattern, kind: kind, suffixStart: suffixStart}
}

// Classify returns the match strategy and, for directory patterns with a final
// wildcard or basename segment, the byte offset where its literal suffix begins.
func Classify(normalizedPattern string) (Kind, int) {
	if normalizedPattern == "**" {
		return KindAny, 0
	}
	if normalizedPattern == "**/**" {
		return KindAnyNonEmpty, 0
	}
	if IsExactDoublestarLiteral(normalizedPattern) {
		return KindLiteral, 0
	}
	if strings.HasPrefix(normalizedPattern, "**/*") {
		suffix := normalizedPattern[4:]
		if strings.IndexByte(suffix, '/') < 0 && IsExactDoublestarLiteral(suffix) {
			return KindAnyDepthSuffix, 0
		}
	}
	if strings.HasPrefix(normalizedPattern, "**/") {
		rest := normalizedPattern[3:]
		if rest != "" && strings.IndexByte(rest, '/') < 0 {
			if IsExactDoublestarLiteral(rest) {
				return KindAnyDepthBasename, 0
			}
			if strings.HasSuffix(rest, "*") {
				prefix := rest[:len(rest)-1]
				if prefix != "" && IsExactDoublestarLiteral(prefix) {
					return KindAnyDepthBasenamePrefix, 0
				}
			}
		}
		if strings.HasSuffix(rest, "/**") {
			lit := rest[:len(rest)-3]
			if lit != "" && !strings.HasPrefix(lit, "/") && !strings.HasSuffix(lit, "/") && IsExactDoublestarLiteral(lit) {
				return KindAnyDepthSubtree, 0
			}
		}
		if idx := strings.Index(rest, "/**/*"); idx > 0 {
			lit := rest[:idx]
			suffix := rest[idx+5:]
			if !strings.HasPrefix(lit, "/") && !strings.HasSuffix(lit, "/") && strings.IndexByte(suffix, '/') < 0 &&
				IsExactDoublestarLiteral(lit) && IsExactDoublestarLiteral(suffix) {
				return KindAnyDepthDirSuffix, len("**/") + idx + len("/**/*")
			}
		}
	}
	if strings.HasPrefix(normalizedPattern, "*") {
		suffix := normalizedPattern[1:]
		if strings.IndexByte(suffix, '/') < 0 && IsExactDoublestarLiteral(suffix) {
			return KindStarSuffix, 0
		}
	}
	if strings.HasSuffix(normalizedPattern, "*") {
		prefix := normalizedPattern[:len(normalizedPattern)-1]
		if prefix != "" && strings.IndexByte(prefix, '/') < 0 && IsExactDoublestarLiteral(prefix) {
			return KindStarPrefix, 0
		}
	}
	if strings.HasSuffix(normalizedPattern, "/**") {
		prefix := normalizedPattern[:len(normalizedPattern)-3]
		if prefix != "" && !strings.HasSuffix(prefix, "/") && IsExactDoublestarLiteral(prefix) {
			return KindSubtree, 0
		}
	}
	if idx := strings.Index(normalizedPattern, "/**/*"); idx > 0 {
		prefix := normalizedPattern[:idx]
		suffix := normalizedPattern[idx+5:]
		if !strings.HasSuffix(prefix, "/") && strings.IndexByte(suffix, '/') < 0 &&
			IsExactDoublestarLiteral(prefix) && IsExactDoublestarLiteral(suffix) {
			return KindDirAnyDepthSuffix, idx + len("/**/*")
		}
	}
	if idx := strings.Index(normalizedPattern, "/**/"); idx > 0 {
		prefix := normalizedPattern[:idx]
		base := normalizedPattern[idx+4:]
		if !strings.HasSuffix(prefix, "/") && base != "" && strings.IndexByte(base, '/') < 0 &&
			IsExactDoublestarLiteral(prefix) && IsExactDoublestarLiteral(base) {
			return KindDirAnyDepthBasename, idx + len("/**/")
		}
	}
	return KindFallback, 0
}

// Match reports whether candidate matches the compiled pattern.
func (g Compiled) Match(candidate string) bool {
	pattern := g.pattern
	switch g.kind {
	case KindAny:
		return true
	case KindAnyNonEmpty:
		return len(candidate) > 0
	case KindLiteral:
		return candidate == pattern
	case KindSubtree:
		prefix := pattern[:len(pattern)-len("/**")]
		return candidate == prefix || (len(candidate) > len(prefix) && candidate[len(prefix)] == '/' && strings.HasPrefix(candidate, prefix))
	case KindStarSuffix:
		return strings.IndexByte(candidate, '/') < 0 && strings.HasSuffix(candidate, pattern[1:])
	case KindStarPrefix:
		return strings.IndexByte(candidate, '/') < 0 && strings.HasPrefix(candidate, pattern[:len(pattern)-1])
	case KindAnyDepthSuffix:
		return len(candidate) > 0 && strings.HasSuffix(candidate, pattern[len("**/*"):])
	case KindAnyDepthBasename:
		base := pattern[len("**/"):]
		return candidate == base || (len(candidate) > len(base) && candidate[len(candidate)-len(base)-1] == '/' && strings.HasSuffix(candidate, base))
	case KindAnyDepthBasenamePrefix:
		prefix := pattern[len("**/") : len(pattern)-1]
		lastSlash := strings.LastIndexByte(candidate, '/')
		return strings.HasPrefix(candidate[lastSlash+1:], prefix)
	case KindDirAnyDepthBasename:
		prefix, base := pattern[:g.suffixStart-len("/**/")], pattern[g.suffixStart:]
		return len(candidate) > len(prefix)+len(base) &&
			candidate[len(prefix)] == '/' &&
			candidate[len(candidate)-len(base)-1] == '/' &&
			strings.HasPrefix(candidate, prefix) &&
			strings.HasSuffix(candidate, base)
	case KindDirAnyDepthSuffix:
		prefix, suffix := pattern[:g.suffixStart-len("/**/*")], pattern[g.suffixStart:]
		return len(candidate) > len(prefix)+1 && candidate[len(prefix)] == '/' && strings.HasPrefix(candidate, prefix) &&
			strings.HasSuffix(candidate[len(prefix)+1:], suffix)
	case KindAnyDepthSubtree:
		// Keep the slashes around the directory so a single substring
		// search handles both segment boundaries, including overlaps.
		dir := pattern[len("**") : len(pattern)-len("**")]
		return candidate == dir[1:len(dir)-1] || strings.HasSuffix(candidate, dir[:len(dir)-1]) ||
			containsDirectory(candidate, dir)
	case KindAnyDepthDirSuffix:
		dir, suffix := pattern[len("**"):g.suffixStart-len("**/*")], pattern[g.suffixStart:]
		// Leave at least one byte after the directory, even for an empty suffix.
		end := len(candidate) - max(1, len(suffix))
		return end >= len(dir)-1 && strings.HasSuffix(candidate, suffix) &&
			containsDirectory(candidate[:end], dir)
	default:
		return doublestar.MatchUnvalidated(pattern, candidate)
	}
}

// MatchSplit behaves like Match when the caller has already computed
// lastSlash = strings.LastIndexByte(candidate, '/') and
// baseName = candidate[lastSlash+1:], avoiding repeated scans across rule loops.
func (g Compiled) MatchSplit(candidate, baseName string, lastSlash int) bool {
	pattern := g.pattern
	switch g.kind {
	case KindAny:
		return true
	case KindAnyNonEmpty:
		return len(candidate) > 0
	case KindLiteral:
		return candidate == pattern
	case KindSubtree:
		prefix := pattern[:len(pattern)-len("/**")]
		return candidate == prefix || (len(candidate) > len(prefix) && candidate[len(prefix)] == '/' && strings.HasPrefix(candidate, prefix))
	case KindStarSuffix:
		return lastSlash < 0 && strings.HasSuffix(candidate, pattern[1:])
	case KindStarPrefix:
		return lastSlash < 0 && strings.HasPrefix(candidate, pattern[:len(pattern)-1])
	case KindAnyDepthSuffix:
		return len(candidate) > 0 && strings.HasSuffix(baseName, pattern[len("**/*"):])
	case KindAnyDepthBasename:
		return baseName == pattern[len("**/"):]
	case KindAnyDepthBasenamePrefix:
		return strings.HasPrefix(baseName, pattern[len("**/"):len(pattern)-1])
	case KindDirAnyDepthBasename:
		prefix, base := pattern[:g.suffixStart-len("/**/")], pattern[g.suffixStart:]
		return baseName == base && len(candidate) > len(prefix) && candidate[len(prefix)] == '/' && strings.HasPrefix(candidate, prefix)
	case KindDirAnyDepthSuffix:
		prefix, suffix := pattern[:g.suffixStart-len("/**/*")], pattern[g.suffixStart:]
		return len(candidate) > len(prefix)+1 && candidate[len(prefix)] == '/' &&
			strings.HasPrefix(candidate, prefix) && strings.HasSuffix(baseName, suffix)
	case KindAnyDepthSubtree:
		dir := pattern[len("**") : len(pattern)-len("**")]
		return candidate == dir[1:len(dir)-1] || strings.HasSuffix(candidate, dir[:len(dir)-1]) ||
			containsDirectory(candidate, dir)
	case KindAnyDepthDirSuffix:
		dir, suffix := pattern[len("**"):g.suffixStart-len("**/*")], pattern[g.suffixStart:]
		end := len(candidate) - max(1, len(suffix))
		return end >= len(dir)-1 && strings.HasSuffix(baseName, suffix) &&
			containsDirectory(candidate[:end], dir)
	default:
		return doublestar.MatchUnvalidated(pattern, candidate)
	}
}

// dir includes its leading and trailing slash. At the root only the
// trailing slash is present in the path.
func containsDirectory(path, dir string) bool {
	return strings.HasPrefix(path, dir[1:]) || strings.Contains(path, dir)
}
