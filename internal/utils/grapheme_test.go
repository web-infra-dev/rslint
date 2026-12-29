package utils

import (
	"testing"

	"github.com/rivo/uniseg"
)

func TestGraphemeCount(t *testing.T) {
	t.Run("exhaustive_ascii_single_bytes", func(t *testing.T) {
		for b := range 128 {
			s := string([]byte{byte(b)})
			if got, want := GraphemeCount(s), uniseg.GraphemeClusterCount(s); got != want {
				t.Fatalf("GraphemeCount(%q) = %d, want %d", s, got, want)
			}
		}
	})

	t.Run("exhaustive_ascii_pairs", func(t *testing.T) {
		var buf [2]byte
		for a := range 128 {
			buf[0] = byte(a)
			for b := range 128 {
				buf[1] = byte(b)
				s := string(buf[:])
				if got, want := GraphemeCount(s), uniseg.GraphemeClusterCount(s); got != want {
					t.Fatalf("GraphemeCount(%q) = %d, want %d", s, got, want)
				}
			}
		}
	})

	cases := []struct {
		name string
		s    string
		want int
	}{
		{name: "empty", s: "", want: 0},
		{name: "ascii_identifier", s: "userConfigurationService", want: 24},
		{name: "ascii_digits_symbols", s: "$foo_123#*09", want: 12},
		{name: "lf_only", s: "a\nb\n", want: 4},
		{name: "cr_only", s: "a\rb\r", want: 4},
		{name: "crlf", s: "a\r\nb\r\n", want: 4},
		{name: "mixed_crlf", s: "\r\n\n\r\r\n", want: 4},
		{name: "combining_mark", s: "e\u0301", want: 1},
		{name: "accented_latin", s: "café", want: 4},
		{name: "zwj_emoji_family", s: "👨‍👩‍👧‍👦", want: 1},
		{name: "regional_flag", s: "🇺🇸", want: 1},
		{name: "keycap_sequence", s: "1\ufe0f\u20e3", want: 1},
		{name: "ascii_then_combining", s: "foo\u0301bar", want: 6},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := GraphemeCount(tc.s)
			unisegWant := uniseg.GraphemeClusterCount(tc.s)
			if got != tc.want || got != unisegWant {
				t.Fatalf("GraphemeCount(%q) = %d, want %d (uniseg=%d)", tc.s, got, tc.want, unisegWant)
			}
		})
	}

	t.Run("ascii_zero_allocs", func(t *testing.T) {
		allocs := testing.AllocsPerRun(100, func() {
			if GraphemeCount("userConfigurationService") != 24 {
				t.Fatal("unexpected grapheme count")
			}
		})
		if allocs != 0 {
			t.Fatalf("GraphemeCount(ASCII) allocs = %v, want 0", allocs)
		}
	})
}
