package ecmascript

import (
	"math"
	"math/big"
	"strconv"
	"strings"
	"testing"
)

// Every expectation here is what `String(n)` answers in JavaScript.
func TestNumberToString(t *testing.T) {
	tests := []struct {
		name  string
		value float64
		want  string
	}{
		{name: "zero", value: 0, want: "0"},
		// JavaScript writes a negative zero without its sign; Go writes "-0".
		{name: "negative zero", value: math.Copysign(0, -1), want: "0"},
		{name: "one", value: 1, want: "1"},
		{name: "minus one", value: -1, want: "-1"},
		{name: "max safe integer", value: 1<<53 - 1, want: "9007199254740991"},
		{name: "min safe integer", value: -(1<<53 - 1), want: "-9007199254740991"},
		{name: "fraction", value: 1.25, want: "1.25"},
		{name: "last small fixed", value: 1e-6, want: "0.000001"},
		{name: "first small exponential", value: 1e-7, want: "1e-7"},
		{name: "small fraction", value: 1.2e-7, want: "1.2e-7"},
		{name: "large", value: 1e15, want: "1000000000000000"},
		// The decimal point sits in the twenty-first place here and the
		// twenty-second one below, which is where JavaScript switches.
		{name: "last fixed", value: 1e20, want: "100000000000000000000"},
		{name: "first exponential", value: 1e21, want: "1e+21"},
		{name: "first exponential negative", value: -1e21, want: "-1e+21"},
		{name: "many significant digits", value: 1.2345678901234569e23, want: "1.2345678901234569e+23"},
		// Past 2^53 the shortest run of digits that reads back the same is
		// shorter than the whole number.
		{name: "past 2^53", value: 9223372036854774096, want: "9223372036854774000"},
		{name: "fraction", value: 1.5, want: "1.5"},
		{name: "fraction with several digits", value: 123.456, want: "123.456"},
		{name: "below one", value: 0.5, want: "0.5"},
		// The decimal point sits in the sixth place behind the digits here and
		// the seventh one below, which is where JavaScript switches.
		{name: "last fixed fraction", value: 1e-6, want: "0.000001"},
		{name: "first small exponential", value: 1e-7, want: "1e-7"},
		{name: "first small exponential negative", value: -1e-7, want: "-1e-7"},
		{name: "small with several digits", value: 1.25e-7, want: "1.25e-7"},
		{name: "not a number", value: math.NaN(), want: "NaN"},
		{name: "infinity", value: math.Inf(1), want: "Infinity"},
		{name: "negative infinity", value: math.Inf(-1), want: "-Infinity"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := NumberToString(test.value); got != test.want {
				t.Errorf("NumberToString(%v) = %q, want %q", test.value, got, test.want)
			}
		})
	}
}

func TestStringToNumber(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  float64
		ok    bool
	}{
		{name: "empty", value: "", want: 0, ok: true},
		{name: "ECMAScript whitespace", value: "\uFEFF\u00A01\u2029", want: 1, ok: true},
		{name: "negative zero", value: "-0", want: math.Copysign(0, -1), ok: true},
		{name: "decimal", value: "1.25", want: 1.25, ok: true},
		{name: "exponent", value: "1e2", want: 100, ok: true},
		{name: "hex", value: "0x10", want: 16, ok: true},
		{name: "octal", value: "0o10", want: 8, ok: true},
		{name: "binary", value: "0b10", want: 2, ok: true},
		{name: "positive infinity", value: "+Infinity", want: math.Inf(1), ok: true},
		{name: "overflow", value: "1e9999", want: math.Inf(1), ok: true},
		{name: "underflow", value: "1e-400", want: 0, ok: true},
		{name: "malformed overflow", value: "1e9999x", ok: false},
		{name: "not a number", value: "NaN", ok: false},
		{name: "Go infinity", value: "Inf", ok: false},
		{name: "case-folded infinity", value: "infinity", ok: false},
		{name: "signed hex", value: "-0x10", ok: false},
		{name: "positive signed hex", value: "+0x10", ok: false},
		{name: "sign after hex prefix", value: "0x+10", ok: false},
		{name: "hex float", value: "0x1p2", ok: false},
		{name: "numeric separator", value: "1_000", ok: false},
		{name: "text", value: "value", ok: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, ok := StringToNumber(test.value)
			if ok != test.ok {
				t.Fatalf("StringToNumber(%q) ok = %v, want %v", test.value, ok, test.ok)
			}
			if ok && math.Float64bits(got) != math.Float64bits(test.want) {
				t.Errorf("StringToNumber(%q) = %v, want %v", test.value, got, test.want)
			}
		})
	}
}

func TestNumberParseInt(t *testing.T) {
	for _, test := range []struct {
		text  string
		radix int32
		want  float64
	}{
		{"10px", 0, 10}, {"1e2", 0, 1}, {"0x10", 0, 16}, {"0X10", 16, 16},
		{"0x10", 10, 0}, {"0b10", 0, 0}, {"010", 0, 10}, {"11", 2, 3},
		{"z!", 36, 35}, {"+FF", 16, 255}, {"\uFEFF -0x10", 0, -16},
		{"-0", 10, math.Copysign(0, -1)}, {"9007199254740993", 10, 9007199254740992},
		{"", 0, math.NaN()}, {"0x", 0, math.NaN()}, {"+", 10, math.NaN()},
		{"\u008510", 0, math.NaN()}, {"10", 1, math.NaN()}, {"10", 37, math.NaN()},
	} {
		got := NumberParseInt(test.text, test.radix)
		if math.IsNaN(test.want) {
			if !math.IsNaN(got) {
				t.Errorf("NumberParseInt(%q, %d) = %v, want NaN", test.text, test.radix, got)
			}
		} else if math.Float64bits(got) != math.Float64bits(test.want) {
			t.Errorf("NumberParseInt(%q, %d) = %v, want %v", test.text, test.radix, got, test.want)
		}
	}
}

func TestNumberParseFloat(t *testing.T) {
	for _, test := range []struct {
		text string
		want float64
	}{
		{"3.14", 3.14},
		{"3.14px", 3.14},
		{"\uFEFF \t\n-12.5e+2rest", -1250},
		{".5", 0.5},
		{"5.", 5},
		{"+5.e-1", 0.5},
		{"1e", 1},
		{"1e+", 1},
		{"1e+x", 1},
		{"1_000", 1},
		{"0x10", 0},
		{"-0x10", math.Copysign(0, -1)},
		{"-0", math.Copysign(0, -1)},
		{"-0.0", math.Copysign(0, -1)},
		{"-1e-500", math.Copysign(0, -1)},
		{"1e500", math.Inf(1)},
		{"-1e500", math.Inf(-1)},
		{"Infinity", math.Inf(1)},
		{"+Infinity!", math.Inf(1)},
		{"-Infinity123", math.Inf(-1)},
		{"infinity", math.NaN()},
		{"Inf", math.NaN()},
		{"NaN", math.NaN()},
		{"bad", math.NaN()},
		{"", math.NaN()},
		{".", math.NaN()},
		{"+.", math.NaN()},
		{".e1", math.NaN()},
		{"\u00851.5", math.NaN()},
	} {
		got := NumberParseFloat(test.text)
		if math.IsNaN(test.want) {
			if !math.IsNaN(got) {
				t.Errorf("NumberParseFloat(%q) = %v, want NaN", test.text, got)
			}
		} else if math.Float64bits(got) != math.Float64bits(test.want) {
			t.Errorf("NumberParseFloat(%q) = %v, want %v", test.text, got, test.want)
		}
	}
}

func TestStringToBigInt(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  string
		ok    bool
	}{
		{name: "empty", value: "", want: "0", ok: true},
		{name: "whitespace", value: " \t\n", want: "0", ok: true},
		{name: "decimal leading zero", value: "010", want: "10", ok: true},
		{name: "decimal invalid octal digit", value: "08", want: "8", ok: true},
		{name: "signed decimal", value: "+10", want: "10", ok: true},
		{name: "negative decimal", value: "-10", want: "-10", ok: true},
		{name: "hex", value: "0x10", want: "16", ok: true},
		{name: "octal", value: "0o10", want: "8", ok: true},
		{name: "binary", value: "0b10", want: "2", ok: true},
		{name: "positive signed hex", value: "+0x10", ok: false},
		{name: "negative signed hex", value: "-0x10", ok: false},
		{name: "positive signed octal", value: "+0o10", ok: false},
		{name: "negative signed octal", value: "-0o10", ok: false},
		{name: "positive signed binary", value: "+0b10", ok: false},
		{name: "negative signed binary", value: "-0b10", ok: false},
		{name: "positive sign after hex prefix", value: "0x+10", ok: false},
		{name: "negative sign after hex prefix", value: "0x-10", ok: false},
		{name: "positive sign after octal prefix", value: "0o+10", ok: false},
		{name: "negative sign after binary prefix", value: "0b-10", ok: false},
		{name: "double positive sign", value: "++10", ok: false},
		{name: "positive negative signs", value: "+-10", ok: false},
		{name: "negative positive signs", value: "-+10", ok: false},
		{name: "double negative sign", value: "--10", ok: false},
		{name: "sign only", value: "+", ok: false},
		{name: "bare prefix", value: "0x", ok: false},
		{name: "numeric separator", value: "1_000", ok: false},
		{name: "BigInt suffix", value: "10n", ok: false},
		{name: "decimal point", value: "1.0", ok: false},
		{name: "exponent", value: "1e2", ok: false},
		{name: "text", value: "value", ok: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, ok := StringToBigInt(test.value)
			if ok != test.ok {
				t.Fatalf("StringToBigInt(%q) ok = %v, want %v", test.value, ok, test.ok)
			}
			if ok && got.String() != test.want {
				t.Errorf("StringToBigInt(%q) = %s, want %s", test.value, got, test.want)
			}
		})
	}
}

func TestNumberParseIEEE754RoundingBoundaries(t *testing.T) {
	bigToFloat := func(digits string, base int, sign float64) float64 {
		integer, ok := new(big.Int).SetString(digits, base)
		if !ok {
			t.Fatalf("big.Int.SetString(%q, %d) failed", digits, base)
		}
		number, _ := new(big.Float).SetInt(integer).Float64()
		return math.Copysign(number, sign)
	}

	// Test IEEE-754 round-to-nearest ties-to-even across every bit width 53..63
	// (including MaxUint64 = 2^64-1) and bases 2, 8, 10, 16, 36.
	var boundaryUint64s []uint64
	boundaryUint64s = append(boundaryUint64s, 0, 1, (1<<53)-1, 1<<53)
	for shift := uint(53); shift <= 63; shift++ {
		ulp := uint64(1) << (shift - 52)
		half := ulp >> 1
		baseVal := uint64(1) << shift
		// Even mantissa tie (baseVal + half) and odd mantissa tie (baseVal + ulp + half).
		for _, center := range []uint64{baseVal + half, baseVal + ulp + half} {
			boundaryUint64s = append(boundaryUint64s, center-1, center, center+1)
		}
		// Upper end of the exponent range near 2^(shift+1) - 1.
		top := (uint64(1)<<shift - 1) | (uint64(1) << shift)
		topTie := top - (half - 1)
		boundaryUint64s = append(boundaryUint64s, topTie-1, topTie, topTie+1, top-1, top)
	}

	for _, u := range boundaryUint64s {
		for _, base := range []int{2, 8, 10, 16, 36} {
			digits := strconv.FormatUint(u, base)
			for _, sign := range []struct {
				prefix string
				val    float64
			}{{"", 1}, {"+", 1}, {"-", -1}} {
				want := bigToFloat(digits, base, sign.val)
				got := NumberParseInt(sign.prefix+digits, int32(base))
				if math.Float64bits(got) != math.Float64bits(want) {
					t.Errorf("NumberParseInt(%q, %d) = %x (%v), want %x (%v)",
						sign.prefix+digits, base, math.Float64bits(got), got, math.Float64bits(want), want)
				}
			}
			// Non-decimal StringToNumber (0b, 0o, 0x) including leading zeros.
			var prefix string
			switch base {
			case 2:
				prefix = "0b"
			case 8:
				prefix = "0o"
			case 16:
				prefix = "0x"
			default:
				continue
			}
			want := bigToFloat(digits, base, 1)
			for _, literal := range []string{prefix + digits, prefix + "0000" + digits} {
				got, ok := StringToNumber(literal)
				if !ok || math.Float64bits(got) != math.Float64bits(want) {
					t.Errorf("StringToNumber(%q) = (%x, %v), want (%x, true)",
						literal, math.Float64bits(got), ok, math.Float64bits(want))
				}
			}
		}
	}

	// Values beyond MaxUint64 must fall back to big.Int/big.Float cleanly,
	// including overflow-to-Inf and malformed oversized strings.
	overflowDigits := []struct {
		digits string
		base   int
		prefix string
	}{
		{"18446744073709551616", 10, ""},
		{"18446744073709552640", 10, ""},
		{"18446744073709552641", 10, ""},
		{"10000000000000000", 16, "0x"},
		{"10000000000000400", 16, "0x"},
		{"10000000000000401", 16, "0x"},
		{"2000000000000000000000", 8, "0o"},
		{"1" + strings.Repeat("0", 64), 2, "0b"},
		{strings.Repeat("f", 300), 16, "0x"},
		{strings.Repeat("9", 400), 10, ""},
		{strings.Repeat("z", 20), 36, ""},
	}
	for _, tc := range overflowDigits {
		wantPos := bigToFloat(tc.digits, tc.base, 1)
		wantNeg := bigToFloat(tc.digits, tc.base, -1)
		if got := NumberParseInt(tc.digits, int32(tc.base)); math.Float64bits(got) != math.Float64bits(wantPos) {
			t.Errorf("NumberParseInt(%q, %d) = %v, want %v", tc.digits, tc.base, got, wantPos)
		}
		if got := NumberParseInt("-"+tc.digits, int32(tc.base)); math.Float64bits(got) != math.Float64bits(wantNeg) {
			t.Errorf("NumberParseInt(-%q, %d) = %v, want %v", tc.digits, tc.base, got, wantNeg)
		}
		if tc.prefix != "" {
			if got, ok := StringToNumber(tc.prefix + tc.digits); !ok || math.Float64bits(got) != math.Float64bits(wantPos) {
				t.Errorf("StringToNumber(%q) = (%v, %v), want (%v, true)", tc.prefix+tc.digits, got, ok, wantPos)
			}
		}
	}
	// Oversized non-decimal with trailing invalid digit must still return false.
	for _, bad := range []string{
		"0x" + strings.Repeat("f", 40) + "z",
		"0o" + strings.Repeat("7", 40) + "8",
		"0b" + strings.Repeat("1", 100) + "2",
	} {
		if _, ok := StringToNumber(bad); ok {
			t.Errorf("StringToNumber(%q) unexpectedly succeeded", bad)
		}
	}
}

func BenchmarkNumberParse(b *testing.B) {
	b.Run("NumberParseInt_dec", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = NumberParseInt("1234567890", 10)
		}
	})
	b.Run("NumberParseInt_hex", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = NumberParseInt("0xdeadbeef", 0)
		}
	})
	b.Run("NumberParseInt_uint64_boundary", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = NumberParseInt("18446744073709551615", 10)
		}
	})
	b.Run("StringToNumber_hex", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, _ = StringToNumber("0xdeadbeef")
		}
	})
	b.Run("StringToNumber_bin", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, _ = StringToNumber("0b1010101010101010")
		}
	})
}
