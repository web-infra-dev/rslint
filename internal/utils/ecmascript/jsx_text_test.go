// cspell:ignore pener

package ecmascript

import (
	"slices"
	"testing"
	"unicode/utf8"
)

func TestJSXTextTokenValuesEqual(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		left, right string
		want        bool
	}{
		{name: "identical raw", left: "plain text", right: "plain text", want: true},
		{name: "named entity", left: "&amp;", right: "&", want: true},
		{name: "decimal entity", left: "&#65;", right: "A", want: true},
		{name: "hex entity", left: "&#x41;", right: "A", want: true},
		{name: "uppercase hex marker is invalid", left: "&#X41;", right: "A", want: false},
		{name: "semicolon is required", left: "&amp", right: "&", want: false},
		{name: "tenth unit may be semicolon", left: "&#00000000;", right: "\x00", want: true},
		{name: "largest decimal at tenth unit", left: "&#99999999;", right: "\uE0FF", want: true},
		{name: "largest hex at tenth unit", left: "&#xFFFFFFF;", right: "\uFFFF", want: true},
		{name: "semicolon after tenth unit is too late", left: "&#000000000;", right: "\x00", want: false},
		{name: "invalid decimal digits stay raw", left: "&#12a;", right: "\f", want: false},
		{name: "invalid hex digits stay raw", left: "&#x1g;", right: "\x01", want: false},
		{name: "invalid entity resumes after ampersand", left: "&bogus;&amp;", right: "&bogus;&", want: true},
		{name: "adjacent ampersands", left: "&&amp;", right: "&&", want: true},
		{name: "source CRLF folds", left: "left\r\nright", right: "left\nright", want: true},
		{name: "lone source CR remains", left: "left\rright", right: "left\nright", want: false},
		{name: "entity CR does not fold", left: "&#13;\n", right: "\r\n", want: false},
		{name: "fromCharCode truncates astral numeric entity", left: "&#x1F4A9;", right: "\uF4A9", want: true},
		{name: "single astral numeric entity is not the astral character", left: "&#x1F4A9;", right: "💩", want: false},
		{name: "surrogate entity pair equals astral character", left: "&#xD83D;&#xDCA9;", right: "💩", want: true},
		{name: "lone surrogate preserves its code unit", left: "&#xD83D;", right: "&#55357;", want: true},
		{name: "different lone surrogates differ", left: "&#xD83D;", right: "&#xD83E;", want: false},
		{name: "numeric NUL", left: "a&#0;b", right: "a\x00b", want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := JSXTextTokenValuesEqual(tt.left, tt.right); got != tt.want {
				t.Errorf("JSXTextTokenValuesEqual(%q, %q) = %v, want %v", tt.left, tt.right, got, tt.want)
			}
		})
	}
}

func TestDecodeJSXEntities(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, raw, want string
	}{
		{name: "named entity", raw: "no&amp;pener", want: "no&pener"},
		{name: "hex entity", raw: "no&#x6f;pener", want: "noopener"},
		{name: "invalid entity", raw: "no&#xZZ;pener", want: "no&#xZZ;pener"},
		{name: "adjacent surrogate entities", raw: "&#xD83D;&#xDE00;", want: "😀"},
		{name: "lone surrogate entity uses replacement rune", raw: "&#xD83D;", want: "�"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := DecodeJSXEntities(tt.raw); got != tt.want {
				t.Errorf("DecodeJSXEntities(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

func TestProjectedJSXValuesPreserveCodeUnitsAndSourceNewlines(t *testing.T) {
	raw := "&amp;amp;\r\n&#13;\n&#xD800;"
	text := StringCodeUnits(DecodeJSXText(raw))
	attribute := StringCodeUnits(DecodeJSXAttribute(raw))
	wantText := []uint16{'&', 'a', 'm', 'p', ';', '\n', '\r', '\n', 0xd800}
	wantAttribute := []uint16{'&', 'a', 'm', 'p', ';', '\r', '\n', '\r', '\n', 0xd800}
	if !slices.Equal(text, wantText) || !slices.Equal(attribute, wantAttribute) {
		t.Fatalf("JSX values = %x/%x", text, attribute)
	}
}

func TestDecodeJSXFastPathsAndSurrogates(t *testing.T) {
	high := StringFromCodeUnits([]uint16{0xD83D})
	low := StringFromCodeUnits([]uint16{0xDE00})
	replacement := string(utf8.RuneError)

	for _, tc := range []struct {
		name          string
		raw           string
		wantEntities  string
		wantText      string
		wantAttribute string
	}{
		{name: "empty", raw: "", wantEntities: "", wantText: "", wantAttribute: ""},
		{name: "plain ASCII", raw: "noopener noreferrer", wantEntities: "noopener noreferrer", wantText: "noopener noreferrer", wantAttribute: "noopener noreferrer"},
		{name: "plain UTF-8 with astral", raw: "你好 😀 мир", wantEntities: "你好 😀 мир", wantText: "你好 😀 мир", wantAttribute: "你好 😀 мир"},
		{name: "CRLF without entities", raw: "line1\r\nline2", wantEntities: "line1\r\nline2", wantText: "line1\nline2", wantAttribute: "line1\r\nline2"},
		{name: "lone CR without entities", raw: "line1\rline2", wantEntities: "line1\rline2", wantText: "line1\rline2", wantAttribute: "line1\rline2"},
		{name: "WTF-8 lone surrogate", raw: "a" + high + "b", wantEntities: "a" + replacement + "b", wantText: "a" + high + "b", wantAttribute: "a" + high + "b"},
		{name: "WTF-8 surrogate pair", raw: "a" + high + low + "b", wantEntities: "a😀b", wantText: "a😀b", wantAttribute: "a😀b"},
		{name: "invalid UTF-8 byte", raw: "a\xFFb", wantEntities: "a" + replacement + "b", wantText: "a" + replacement + "b", wantAttribute: "a" + replacement + "b"},
		{name: "invalid UTF-8 with entity", raw: "\xFF&amp;", wantEntities: replacement + "&", wantText: replacement + "&", wantAttribute: replacement + "&"},
		{name: "unterminated ampersand", raw: "a & b", wantEntities: "a & b", wantText: "a & b", wantAttribute: "a & b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DecodeJSXEntities(tc.raw); got != tc.wantEntities {
				t.Errorf("DecodeJSXEntities(%q) = %q, want %q", tc.raw, got, tc.wantEntities)
			}
			if got := DecodeJSXText(tc.raw); got != tc.wantText {
				t.Errorf("DecodeJSXText(%q) = %q, want %q", tc.raw, got, tc.wantText)
			}
			if got := DecodeJSXAttribute(tc.raw); got != tc.wantAttribute {
				t.Errorf("DecodeJSXAttribute(%q) = %q, want %q", tc.raw, got, tc.wantAttribute)
			}
		})
	}
}

func TestDecodeJSXZeroAllocFastPath(t *testing.T) {
	for _, raw := range []string{"plain ASCII text", "你好 😀 valid UTF-8"} {
		if allocs := testing.AllocsPerRun(100, func() { _ = DecodeJSXEntities(raw) }); allocs != 0 {
			t.Errorf("DecodeJSXEntities(%q) allocs = %v, want 0", raw, allocs)
		}
		if allocs := testing.AllocsPerRun(100, func() { _ = DecodeJSXText(raw) }); allocs != 0 {
			t.Errorf("DecodeJSXText(%q) allocs = %v, want 0", raw, allocs)
		}
		if allocs := testing.AllocsPerRun(100, func() { _ = DecodeJSXAttribute(raw) }); allocs != 0 {
			t.Errorf("DecodeJSXAttribute(%q) allocs = %v, want 0", raw, allocs)
		}
	}
	if allocs := testing.AllocsPerRun(100, func() { _ = DecodeJSXAttribute("line1\r\nline2") }); allocs != 0 {
		t.Errorf("DecodeJSXAttribute(CRLF) allocs = %v, want 0", allocs)
	}
}

func BenchmarkDecodeJSX(b *testing.B) {
	plainASCII := "noopener noreferrer external link label"
	plainUTF8 := "你好世界 😀 plain JSX content without entities"
	withEntity := "no&amp;pener noreferrer"

	b.Run("Entities_plainASCII", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = DecodeJSXEntities(plainASCII)
		}
	})
	b.Run("Entities_plainUTF8", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = DecodeJSXEntities(plainUTF8)
		}
	})
	b.Run("Entities_withEntity", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = DecodeJSXEntities(withEntity)
		}
	})
	b.Run("Text_plainASCII", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = DecodeJSXText(plainASCII)
		}
	})
	b.Run("Text_plainUTF8", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = DecodeJSXText(plainUTF8)
		}
	})
	b.Run("Attribute_plainASCII", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = DecodeJSXAttribute(plainASCII)
		}
	})
}
