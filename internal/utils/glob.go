package utils

import (
	//nolint:depguard // Neither dialect the guard names is the one read here.
	"github.com/bmatcuk/doublestar/v4"
)

// MatchGlob reports whether path matches the doublestar glob pattern.
//
// Configuration path matching in internal/config still uses doublestar, while
// rules match globs with minimatch3 or gitignore.
func MatchGlob(pattern, path string) bool {
	return doublestar.MatchUnvalidated(pattern, path)
}
