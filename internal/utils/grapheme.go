package utils

import (
	"unicode/utf8"

	"github.com/rivo/uniseg"
)

// GraphemeCount returns the number of Unicode grapheme clusters (UAX #29) in s.
func GraphemeCount(s string) int {
	// Under UAX #29, the only multi-byte grapheme cluster composed solely of
	// ASCII bytes is CR+LF (`\r\n`, rule GB3). Every other pure-ASCII string
	// without `\r` has exactly one grapheme cluster per byte.
	for i := range len(s) {
		b := s[i]
		if b >= utf8.RuneSelf || b == '\r' {
			return uniseg.GraphemeClusterCount(s)
		}
	}
	return len(s)
}
