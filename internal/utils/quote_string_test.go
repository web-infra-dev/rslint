package utils

import (
	"strconv"
	"testing"
)

func TestQuoteString(t *testing.T) {
	// Lone surrogate U+D800 encoded in WTF-8 bytes (0xED 0xA0 0x80).
	loneHighSurrogate := string([]byte{0xED, 0xA0, 0x80})
	// Lone surrogate U+DFFF encoded in WTF-8 bytes (0xED 0xBF 0xBF).
	loneLowSurrogate := string([]byte{0xED, 0xBF, 0xBF})

	tests := []struct {
		name  string
		value string
		quote byte
		want  string
	}{
		{name: "plain single quoted", value: "hello", quote: '\'', want: `'hello'`},
		{name: "plain double quoted", value: "hello", quote: '"', want: `"hello"`},
		{name: "escapes matching single quote only", value: `a'b"c`, quote: '\'', want: `'a\'b"c'`},
		{name: "escapes matching double quote only", value: `a'b"c`, quote: '"', want: `"a'b\"c"`},
		{name: "escapes backslash and control sequences", value: "\\\n\r\t\b\f\v", quote: '\'', want: `'\\\n\r\t\b\f\v'`},
		{name: "escapes NUL and C0/DEL controls", value: "\x00\x01\x1f\x7f", quote: '\'', want: `'\u{0}\u{1}\u{1f}\u{7f}'`},
		{name: "escapes unicode line and paragraph separators", value: "a\u2028b\u2029c", quote: '"', want: `"a\u{2028}b\u{2029}c"`},
		{
			name:  "escapes lone surrogates",
			value: loneHighSurrogate + "x" + loneLowSurrogate,
			quote: '\'',
			want:  `'\u{d800}x\u{` + strconv.FormatUint(0xdfff, 16) + `}'`,
		},
		{name: "preserves printable unicode and emoji", value: "café 🚀", quote: '\'', want: `'café 🚀'`},
		{name: "empty string", value: "", quote: '\'', want: `''`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := QuoteString(tt.value, tt.quote); got != tt.want {
				t.Errorf("QuoteString(%q, %q) = %q, want %q", tt.value, tt.quote, got, tt.want)
			}
		})
	}
}
